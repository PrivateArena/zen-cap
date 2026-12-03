package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"strings"
	"sync"
	"syscall"
	"time"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/config"
	"zen-cap/pkg/target"
)

// runOut is where the CLI's own lines go. It is os.Stdout in every real run; a test
// points it at a buffer so "what does the operator actually see" can be pinned
// (the 2026-12-02 review found the same failure printed three times and an abort
// printed as a failure that promised a restart — both only visible in the output).
var runOut io.Writer = os.Stdout

// automationRunTargetOverride is the CLI's test seam, the counterpart of
// RunOptions.TargetOverride: nil in every real run, a mock in tests, so the CLI path
// (StopOnError above all) can be exercised headless instead of asserted in prose.
var automationRunTargetOverride target.Target

// handleAutomationRun runs one YAML script from the terminal, with no picker GUI
// and no hotkey: this is the entry point a shell wrapper (or a systemd unit) uses
// to drive a long-running bot, and the counterpart of the HTTP /automation/exec
// endpoint for scripts that live in automations/.
//
//	zen-cap automation-run Auto_Save_Shopee
//	zen-cap automation-run Auto_Save_Shopee --display :55 --loop
//	zen-cap automation-run ./automations/Image_Clicker_Example.yaml
//
// Ctrl+C (or SIGTERM) aborts the running step and exits 0 — an aborted bot is the
// expected way to end a --loop run, not an error. A second signal exits 130 at once.
// With --loop the script is restarted when it finishes or fails, so a scrcpy window
// that disappears mid-shift brings the bot back rather than ending it. A step that
// fails aborts the round (StopOnError, as `RunScript` always did), and `action: stop`
// ends the loop: the script's own "done for today".
func handleAutomationRun(args []string) error {
	fs := flag.NewFlagSet("automation-run", flag.ContinueOnError)
	var (
		display = fs.String("display", "", "X display to drive (default: $DISPLAY)")
		title   = fs.String("title", "", "override the script's window title selector")
		class   = fs.String("class", "", "override the script's window class selector")
		loop    = fs.Bool("loop", false, "restart the script when it ends, until interrupted")
		quiet   = fs.Bool("quiet", false, "print only the run outcome, not the step trace")
		dryRun  = fs.Bool("dry-run", false, "resolve and validate the script, then stop: no display, no input")
		runTo   = fs.Duration("timeout", 0, "ceiling for one round (0 = none, the historical behaviour)")
		between = fs.Duration("between", 5*time.Second, "with --loop: pause before restarting")
	)
	fs.Usage = func() {
		fmt.Println("Usage: zen-cap automation-run <script name|path.yaml> [flags]")
		fs.PrintDefaults()
	}
	// Accept the script name on either side of the flags: `automation-run Name
	// --display :55` is what people type, but Go's flag package stops parsing at
	// the first positional argument.
	positional, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positional, rest = args[0], args[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	which := positional
	if fs.NArg() > 0 {
		if which != "" {
			return fmt.Errorf("script named twice: %q and %q", which, fs.Arg(0))
		}
		which = fs.Arg(0)
	}
	if which == "" || fs.NArg() > 1 {
		fs.Usage()
		return fmt.Errorf("expected exactly one script name or path")
	}
	// A negative pause is a wrong number in the command line, not a request to
	// clamp: refusing it here keeps RunRepeated's floor for what it is (the 0 case)
	// and tells the user about the typo before any script work happens.
	if *between < 0 {
		return fmt.Errorf("--between must not be negative (got %s)", *between)
	}

	cfg, _, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	script, scriptDir, err := automation.LoadScript(which, cfg.AutomationDir)
	if err != nil {
		return err
	}
	scriptSource := which

	// Command line beats YAML: the same script must be runnable against a
	// different display or device without editing the file.
	if *display != "" || *title != "" || *class != "" {
		if *display != "" {
			if script.Target == nil {
				script.Target = &automation.TargetConfig{Type: "x11"}
			}
			script.Target.Display = *display
		}
		if *title != "" || *class != "" {
			if script.Window == nil {
				script.Window = &automation.WindowTarget{}
			}
			if *title != "" {
				script.Window.Title = *title
			}
			if *class != "" {
				script.Window.Class = *class
			}
		}
	}

	if err := automation.ValidateScript(script); err != nil {
		return fmt.Errorf("script %q is invalid: %w", script.Name, err)
	}

	// The CLI's answer to POST /automation/validate, from the same two calls the
	// endpoint makes (LoadScript + ValidateScript). Useful on a headless box, where
	// "would this run" is otherwise only answerable over HTTP.
	if *dryRun {
		fmt.Fprintf(runOut, "%s: %d steps, valid\n", script.Name, len(automation.FlattenSteps(script.Steps)))
		fmt.Fprintf(runOut, "  file:    %s\n", scriptSource)
		fmt.Fprintf(runOut, "  display: %s\n", orNone(targetDisplay(script)))
		fmt.Fprintf(runOut, "  window:  %s\n", windowSelector(script.Window))
		if *loop {
			fmt.Fprintf(runOut, "  restart: every %s after a round\n", *between)
		}
		if *runTo > 0 {
			fmt.Fprintf(runOut, "  ceiling: %s per round\n", *runTo)
		}
		return nil
	}

	abort := make(chan struct{})
	// stopRun closes abort exactly once. The signal handler below is the only caller
	// now — a round that ended with `action: stop` is retired by RunRepeated itself
	// (repeat.go:140) — but the close stays guarded: two signals arriving back to
	// back would panic the bot in front of the user if the guard were dropped.
	var stopOnce sync.Once
	stopRun := func() { stopOnce.Do(func() { close(abort) }) }

	// One signal starts a clean abort (the current step finishes its input
	// sequence, buttons are released); a second one is a hard exit.
	sigCount := 0
	sigChan := make(chan os.Signal, 2)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for range sigChan {
			sigCount++
			if sigCount > 1 {
				fmt.Fprintln(runOut, "\n[automation-run] second signal: leaving now")
				os.Exit(130)
			}
			fmt.Fprintln(runOut, "\n[automation-run] aborting after the current step...")
			stopRun()
		}
	}()

	logf := func(format string, a ...interface{}) { fmt.Fprintf(runOut, format+"\n", a...) }
	if *quiet {
		logf = func(string, ...interface{}) {}
	}

	// One implementation for "run it" and "keep running it". The flag decides;
	// RunRepeated owns the restart, the abort bridge and the per-round ceiling.
	err = automation.RunRepeated(automation.RepeatOptions{
		Script:    script,
		Config:    cfg,
		ScriptDir: scriptDir,
		// A failing step has always aborted a YAML script (RunScript hard-codes it,
		// engine.go), and RunRepeated deliberately does not default it. Omitting it
		// here made `automation-run` walk past a failed `find_image` and inject the
		// next step's real click on the user's desktop — measured in the 2026-12-02
		// review ("clicks injected=[{42 43 }]"). The CLI is a YAML caller.
		StopOnError: true,
		// The CLI/YAML policy, every round: a script may name the window it is
		// about to restore, and the terminal shows the "(minimized)" target line.
		// The HTTP loop passes MappedOnly instead (api_run.go).
		WindowPolicy: automation.AllowMinimized,
		Once:         !*loop,
		Timeout:      *runTo, // 0 = none, the historical behaviour
		Between:      *between,
		Stop:         abort,
		OnLog:        logf,
		// nil in every real run; see automationRunTargetOverride.
		TargetOverride: automationRunTargetOverride,
		OnRoundStart:   func(int) { roundStarted = time.Now() },
		OnResult: func(round int, res *automation.RunResult, runErr *automation.RunError) {
			// endsLoop is deliberately dropped here: ending the run is RunRepeated's
			// job, not the report callback's. A stopped round (`action: stop`) is
			// converted to errStopRequested by runOnce (repeat.go:225-226) and
			// RunRepeated returns nil on it (repeat.go:140); an aborted round is here
			// because the signal handler above already closed Stop, which RunRepeated
			// checks at repeat.go:135. The caller-side stopRun() that used to live on
			// this spot duplicated both paths — kept only as a report field so
			// TestReportRoundTellsTheTruth can pin what each round *means*.
			lines, _ := reportRound(round, script.Name, time.Since(roundStarted), res, runErr, *loop, *between)
			for _, line := range lines {
				fmt.Fprintln(runOut, line)
			}
		},
	})
	if errors.Is(err, automation.ErrRunaway) {
		// The round reports above tell the operator about every round EXCEPT why the
		// restarting stopped: the guard's sentence goes to the terminal here, in the
		// CLI's own voice, because the last round's line still promised a restart.
		// (cli.go also prints the returned error with the exit status; this line is
		// the one that lands in the log the operator is tailing.)
		fmt.Fprintf(runOut, "[automation-run] loop stopped: %v\n", err)
	}
	// The round report above already said everything there is to say about a round.
	// This error goes back to cli.go, which prints it once with the exit status; adding
	// our own line here is how one failure became three identical reports.
	return err
}

// reportRound is the whole of what the CLI prints for one finished round: the lines,
// plus whether this round ends the run. Returning the lines instead of printing them
// is what makes "the operator is told the truth" a testable claim.
func reportRound(round int, name string, elapsed time.Duration, res *automation.RunResult, runErr *automation.RunError, loop bool, between time.Duration) (lines []string, endsLoop bool) {
	took := elapsed.Round(time.Second)
	label := ""
	if loop {
		// Only a restarting run has rounds worth numbering; a one-shot run is one script.
		label = fmt.Sprintf("round %d: ", round)
	}
	switch {
	case runErr != nil && runErr.Code == automation.CodeAborted:
		// Ctrl+C or POST /automation/abort. RunRepeated returns nil straight after this
		// callback, so the process is about to exit: saying "restarting in 5s" here told
		// the operator the bot was still alive while it was leaving (HEAD's one honest
		// line, restored).
		return []string{fmt.Sprintf("[automation-run] %s%q aborted after %s", label, name, took)}, true
	case runErr != nil && !loop:
		// A one-shot failure *is* the returned error, and cli.go prints it with the exit
		// status. Saying it here too is the duplicate report this removed.
		return nil, false
	case runErr != nil:
		// The loop swallows this error (a round that fails on a missing window is the
		// reason --loop exists), so this line is its only report.
		return []string{
			fmt.Sprintf("[automation-run] %s%q failed after %s: %v", label, name, took, runErr),
			fmt.Sprintf("[automation-run] restarting in %s (Ctrl+C to stop)", between),
		}, false
	case res != nil && res.Stopped:
		// The script ended itself with `action: stop` — "done for today". It is a
		// success, and it is the end: no restart line, and RunRepeated ends the loop
		// on this round (repeat.go:140), so endsLoop is meaning, not a command.
		return []string{fmt.Sprintf("[automation-run] %s%q stopped after %s (action: stop)", label, name, took)}, true
	default:
		steps := 0
		if res != nil {
			steps = len(res.Steps)
		}
		// The trace is capped (maxTrackedResults, run.go): when it was hit, N is a
		// floor, not a total, and an operator who reads "(N steps)" as complete is how
		// a long round gets misdiagnosed as a short one — say which it is.
		trunc := ""
		if res != nil && res.StepsTruncated {
			trunc = ", trace truncated"
		}
		lines = []string{fmt.Sprintf("[automation-run] %s%q finished in %s (%d steps%s)", label, name, took, steps, trunc)}
		if loop {
			// True here: a finished round of a --loop run really is followed by Between
			// and another round.
			lines = append(lines, fmt.Sprintf("[automation-run] restarting in %s (Ctrl+C to stop)", between))
		}
		return lines, false
	}
}

// targetDisplay reads the display a script asks for, if any.
func targetDisplay(script automation.Script) string {
	if script.Target != nil {
		return script.Target.Display
	}
	return ""
}

func orNone(s string) string {
	if s == "" {
		return "(the daemon's $DISPLAY)"
	}
	return s
}

// roundStarted is the wall clock of the current round, for the log line above.
var roundStarted = time.Now()
