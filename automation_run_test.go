package main

import (
	"bytes"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zen-cap/pkg/automation"
)

// TestAutomationRunRefusesNegativeBetween pins the CLI-side validation: a negative
// --between is a typo, not a request to clamp, and it must be answered before any
// script work happens. (The floor itself belongs to RunRepeated and is pinned in
// pkg/automation/repeat_test.go; RunRepeated still clamps, this only refuses.)
func TestAutomationRunRefusesNegativeBetween(t *testing.T) {
	// The script name does not exist on purpose: if the between check were removed,
	// the run would die later with a "no such script" error, and the test would fail
	// for naming the wrong reason instead of launching anything.
	err := handleAutomationRun([]string{"no-such-script-zz", "--between", "-1s"})
	if err == nil {
		t.Fatal("a negative --between was accepted")
	}
	if !strings.Contains(err.Error(), "between") {
		t.Errorf("the error must name the flag, got: %v", err)
	}
}

// recordedCallLimit bounds what the CLI test double keeps. A test that pins a loop
// must not be able to grow the record without limit if the loop it is testing is the
// runaway kind — the AGENTS.md "a test must be unable to hurt the machine" rule.
const recordedCallLimit = 64

// recordingTarget is the CLI's stand-in for target.Target. It records the input it was
// asked to inject, so "step 2 never ran" is a fact a test can read instead of a claim
// in a comment — and it is what lets the StopOnError pin run with no display and no
// pointer moved on the user's desktop.
type recordingTarget struct {
	mu     sync.Mutex
	clicks []string
	typed  []string
	keys   []string
}

func (m *recordingTarget) record(list *[]string, what string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(*list) < recordedCallLimit {
		*list = append(*list, what)
	}
}

func (m *recordingTarget) count(list *[]string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(*list)
}

func (m *recordingTarget) Screenshot() (image.Image, error) {
	return image.NewRGBA(image.Rect(0, 0, 100, 100)), nil
}
func (m *recordingTarget) ScreenSize() (int, int) { return 100, 100 }
func (m *recordingTarget) Click(x, y int, button string) error {
	m.record(&m.clicks, "click")
	return nil
}
func (m *recordingTarget) Move(x, y int) error { return nil }
func (m *recordingTarget) ButtonPress(x, y int, button string) error {
	m.record(&m.clicks, "press")
	return nil
}
func (m *recordingTarget) ButtonRelease(x, y int, button string) error { return nil }
func (m *recordingTarget) Type(text string, delayMs int64) error {
	m.record(&m.typed, text)
	return nil
}
func (m *recordingTarget) Key(keys string) error {
	m.record(&m.keys, keys)
	return nil
}
func (m *recordingTarget) Scroll(x, y, dx, dy int) error { return nil }
func (m *recordingTarget) Close() error                  { return nil }

// writeCLIScript drops a YAML script into a temp dir and returns its path.
func writeCLIScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "probe.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// runAutomationCLI is the CLI path end to end — flags in, printed lines out — with
// the writer swapped for a buffer so what the operator sees is assertable.
func runAutomationCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	old := runOut
	runOut = &buf
	defer func() { runOut = old }()
	err := handleAutomationRun(args)
	return buf.String(), err
}

// useMockTarget points the CLI at a fake target for the duration of one test.
func useMockTarget(t *testing.T) *recordingTarget {
	t.Helper()
	mock := &recordingTarget{}
	old := automationRunTargetOverride
	automationRunTargetOverride = mock
	t.Cleanup(func() { automationRunTargetOverride = old })
	return mock
}

// TestAutomationRunAbortsAtTheFirstFailedStep pins the defect where a failed step
// stopped aborting the run: the CLI used to run scripts through RunScript, which hard-codes
// StopOnError: true ("a failing step has always aborted a YAML script"). The rework
// went through RunRepeated, which refuses to default it, and the CLI forgot to pass
// it — so a `find_image` that could not find its template was followed by the next
// step's real click on the user's desktop (measured: clicks injected=[{42 43 }]).
func TestAutomationRunAbortsAtTheFirstFailedStep(t *testing.T) {
	script := writeCLIScript(t, `
name: Blind Bot
steps:
  - action: find_image
    image: no-such-template.png
    timeout: 50ms
  - action: click
    x: 42
    y: 43
`)
	mock := useMockTarget(t)

	out, err := runAutomationCLI(t, script, "--quiet")

	if err == nil {
		t.Fatalf("a run whose first step failed returned success (output: %q)", out)
	}
	if !strings.Contains(err.Error(), "no-such-template.png") {
		t.Errorf("the failure lost its reason: %v", err)
	}
	// The point of the whole test: the bot that cannot see must not touch the desktop.
	if n := mock.count(&mock.clicks); n != 0 {
		t.Errorf("step 2 injected %d pointer event(s) after the failed find_image: StopOnError is not set on the CLI's RunRepeated call", n)
	}
}

// TestAutomationRunReportsAOneShotFailureOnce pins the other half of the same defect:
// a one-shot failure used to be printed three times (the round report, the
// CLI's own "stopped:" line, and cli.go's log.Fatalf). The CLI now prints nothing of
// its own for it — the returned error is the single report, printed once by the
// command dispatcher with the exit status.
func TestAutomationRunReportsAOneShotFailureOnce(t *testing.T) {
	script := writeCLIScript(t, `
name: Blind Bot
steps:
  - action: find_image
    image: no-such-template.png
    timeout: 50ms
`)
	useMockTarget(t)

	// --quiet so the engine's step trace cannot contribute a line: this test is about
	// the CLI's own report, and the trace is pinned elsewhere.
	out, err := runAutomationCLI(t, script, "--quiet")
	if err == nil {
		t.Fatal("a failed one-shot run must return its error (that is the one report)")
	}
	for _, frag := range []string{"stopped:", "failed after", "no-such-template.png"} {
		if strings.Contains(out, frag) {
			t.Errorf("the CLI printed the failure itself (%q in %q); the returned error is the report", frag, out)
		}
	}
}

// TestReportRoundTellsTheTruth pins the wording the operator reads for each way a round
// can end. The failure it prevents was measured: an aborted run printed
// `round 1: "X" failed after 1s: execution aborted by user` followed by
// `restarting in 2s (Ctrl+C to stop)` while the process was exiting (HEAD printed one
// honest line, `"X" aborted after 1s`).
func TestReportRoundTellsTheTruth(t *testing.T) {
	const name = "Bot"
	aborted := &automation.RunError{Code: automation.CodeAborted, Cause: errors.New("execution aborted by user")}
	boom := &automation.RunError{Code: automation.CodeStepFailed, Cause: errors.New("boom")}

	cases := []struct {
		what    string
		round   int
		loop    bool
		res     *automation.RunResult
		runErr  *automation.RunError
		want    []string
		wantEnd bool
	}{
		{
			what:    "aborted round of a --loop run",
			round:   1,
			loop:    true,
			res:     &automation.RunResult{},
			runErr:  aborted,
			want:    []string{`[automation-run] round 1: "Bot" aborted after 1s`},
			wantEnd: true,
		},
		{
			what:    "aborted one-shot round",
			round:   1,
			loop:    false,
			res:     &automation.RunResult{},
			runErr:  aborted,
			want:    []string{`[automation-run] "Bot" aborted after 1s`},
			wantEnd: true,
		},
		{
			what:   "failed round of a --loop run (the loop swallows it, so this is its report)",
			round:  2,
			loop:   true,
			res:    &automation.RunResult{},
			runErr: boom,
			want: []string{
				`[automation-run] round 2: "Bot" failed after 1s: boom`,
				`[automation-run] restarting in 5s (Ctrl+C to stop)`,
			},
		},
		{
			what:   "failed one-shot round (the returned error is the report)",
			round:  1,
			loop:   false,
			res:    &automation.RunResult{},
			runErr: boom,
			want:   nil,
		},
		{
			what:    "round ended by `action: stop`",
			round:   1,
			loop:    true,
			res:     &automation.RunResult{Stopped: true},
			want:    []string{`[automation-run] round 1: "Bot" stopped after 1s (action: stop)`},
			wantEnd: true,
		},
		{
			what:  "finished round of a --loop run",
			round: 1,
			loop:  true,
			res:   &automation.RunResult{Steps: make([]automation.StepResult, 3)},
			want: []string{
				`[automation-run] round 1: "Bot" finished in 1s (3 steps)`,
				`[automation-run] restarting in 5s (Ctrl+C to stop)`,
			},
		},
		{
			// The trace is capped (maxTrackedResults, run.go): when it was hit, the
			// count is a floor, and printing it as a total is how a long round gets
			// misdiagnosed as a short one. The cases above pin the flip side: an
			// untruncated round must not claim truncation.
			what:  "finished --loop round whose trace was truncated",
			round: 1,
			loop:  true,
			res: &automation.RunResult{
				Steps:          make([]automation.StepResult, 3),
				StepsTruncated: true,
			},
			want: []string{
				`[automation-run] round 1: "Bot" finished in 1s (3 steps, trace truncated)`,
				`[automation-run] restarting in 5s (Ctrl+C to stop)`,
			},
		},
		{
			what:  "finished one-shot round",
			round: 1,
			loop:  false,
			res:   &automation.RunResult{Steps: make([]automation.StepResult, 3)},
			want:  []string{`[automation-run] "Bot" finished in 1s (3 steps)`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.what, func(t *testing.T) {
			lines, endsLoop := reportRound(tc.round, name, time.Second, tc.res, tc.runErr, tc.loop, 5*time.Second)
			if strings.Join(lines, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("lines =\n%q\nwant\n%q", lines, tc.want)
			}
			if endsLoop != tc.wantEnd {
				t.Errorf("endsLoop = %v, want %v", endsLoop, tc.wantEnd)
			}
		})
	}
}

// TestAutomationRunStopActionEndsTheLoop pins the defect "action: stop cannot end a
// loop": a script whose last step says "done for today" must take the bot out of
// --loop, not be restarted forever (measured before the fix: 50/50 rounds reported
// res.Stopped and the loop kept going). RunRepeated owns the end: runOnce turns a
// stopped round into errStopRequested (repeat.go:225-226) and RunRepeated returns nil
// on it (repeat.go:140), so the CLI no longer closes Stop from its report callback.
func TestAutomationRunStopActionEndsTheLoop(t *testing.T) {
	script := writeCLIScript(t, `
name: Shift Done
steps:
  - action: click
    x: 10
    y: 11
  - action: stop
    message: done for today
`)
	mock := useMockTarget(t)

	done := make(chan error, 1)
	go func() {
		err := handleAutomationRun([]string{script, "--loop", "--between", "1ms", "--quiet"})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a run the script ended itself is not a failure: %v", err)
		}
		if n := mock.count(&mock.clicks); n != 1 {
			t.Errorf("the click ran %d times: a stopped round restarted the script", n)
		}
	case <-time.After(15 * time.Second):
		// The recording target caps what it keeps, so the goroutine this leaves behind
		// cannot grow: it is a capped counter, not a 45 GB allocation.
		t.Fatal("a --loop run whose script ends with `action: stop` never returned: the stopped round restarted forever")
	}
}

// TestAutomationRunLoopStopsOnInstantFailures pins the CLI half of the runaway guard:
// `automation-run --loop` on a script that fails instantly (no window to wait for,
// no template to find) used to spin forever — the guard moved into RunRepeated, so
// the loop must now end by itself, return ErrRunaway, and show the operator WHY on
// the terminal, not only in the exit-status line cli.go prints afterwards.
func TestAutomationRunLoopStopsOnInstantFailures(t *testing.T) {
	script := writeCLIScript(t, `
name: Wall Bot
steps:
  - action: wait_until
    wait_for: image
    image: no-such-template.png
    timeout: 50ms
`)
	useMockTarget(t)

	type outcome struct {
		out string
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		// The buffer swap lives inside the goroutine's call, so the 30 s fuse below
		// cannot leave runOut pointed at a dead test's buffer.
		out, err := runAutomationCLI(t, script, "--loop", "--between", "1ms")
		done <- outcome{out, err}
	}()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("--loop on a wall still spins: the runaway guard did not reach the CLI")
	}
	if !errors.Is(got.err, automation.ErrRunaway) {
		t.Fatalf("the guarded loop returned %v, want an ErrRunaway (output:\n%s)", got.err, got.out)
	}
	for _, frag := range []string{"loop stopped", "failed within"} {
		if !strings.Contains(got.out, frag) {
			t.Errorf("the terminal must show the guard's reason (%q missing from output):\n%s", frag, got.out)
		}
	}
}
