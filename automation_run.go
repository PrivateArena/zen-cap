package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"

	"strings"
	"syscall"
	"time"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/config"
)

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
// expected way to end a --loop run, not an error. A second signal exits 130 at once. With --loop the script is restarted when it finishes or fails, so a
// scrcpy window that disappears mid-shift brings the bot back rather than ending it.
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
		fmt.Printf("%s: %d steps, valid\n", script.Name, len(automation.FlattenSteps(script.Steps)))
		fmt.Printf("  file:    %s\n", scriptSource)
		fmt.Printf("  display: %s\n", orNone(targetDisplay(script)))
		fmt.Printf("  window:  %s\n", windowSelector(script.Window))
		if *loop {
			fmt.Printf("  restart: every %s after a round\n", *between)
		}
		if *runTo > 0 {
			fmt.Printf("  ceiling: %s per round\n", *runTo)
		}
		return nil
	}

	abort := make(chan struct{})
	// One signal starts a clean abort (the current step finishes its input
	// sequence, buttons are released); a second one is a hard exit.
	sigCount := 0
	sigChan := make(chan os.Signal, 2)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for range sigChan {
			sigCount++
			if sigCount > 1 {
				fmt.Println("\n[automation-run] second signal: leaving now")
				os.Exit(130)
			}
			fmt.Println("\n[automation-run] aborting after the current step...")
			close(abort)
		}
	}()

	logf := func(format string, a ...interface{}) { fmt.Printf(format+"\n", a...) }
	if *quiet {
		logf = func(string, ...interface{}) {}
	}

	// One implementation for "run it" and "keep running it". The flag decides;
	// RunRepeated owns the restart, the abort bridge and the per-round ceiling.
	err = automation.RunRepeated(automation.RepeatOptions{
		Script:       script,
		Config:       cfg,
		ScriptDir:    scriptDir,
		Once:         !*loop,
		Timeout:      *runTo, // 0 = none, the historical behaviour
		Between:      *between,
		Stop:         abort,
		OnLog:        logf,
		OnRoundStart: func(int) { roundStarted = time.Now() },
		OnResult: func(round int, res *automation.RunResult, runErr *automation.RunError) {
			elapsed := time.Since(roundStarted)
			switch {
			case runErr != nil:
				fmt.Printf("[automation-run] round %d: %q failed after %s: %v\n", round, script.Name, elapsed.Round(time.Second), runErr)
			default:
				fmt.Printf("[automation-run] round %d: %q finished in %s (%d steps)\n", round, script.Name, elapsed.Round(time.Second), len(res.Steps))
			}
			if *loop {
				fmt.Printf("[automation-run] restarting in %s (Ctrl+C to stop)\n", *between)
			}

		},
	})
	if err != nil {
		fmt.Printf("[automation-run] %q stopped: %v\n", script.Name, err)
	}
	return err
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
