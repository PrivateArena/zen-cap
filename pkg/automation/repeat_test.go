package automation

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"zen-cap/pkg/target"

	"zen-cap/pkg/config"
)

func TestParseRegionFullKeyword(t *testing.T) {
	// Documented as "full" for years; it used to fall through to the coordinate
	// parser and die with a strconv error.
	for _, word := range []string{"full", "FULL", " screen "} {
		x, y, w, h, err := ParseRegion(word, 800, 600)
		if err != nil {
			t.Fatalf("%q: %v", word, err)
		}
		if x != 0 || y != 0 || w != 800 || h != 600 {
			t.Errorf("%q = %d,%d,%d,%d, want the whole 800x600", word, x, y, w, h)
		}
	}
	if _, _, _, _, err := ParseRegion("nope", 800, 600); err == nil {
		t.Error("an unknown region word must still be an error, not the whole screen")
	}
}

func TestAbortReasonDistinguishesTimeoutFromUserAbort(t *testing.T) {
	// A run the watchdog cut short is not one a human stopped, and reporting it as
	// "aborted by user" sends an agent hunting for a request that never came.
	user := NewRunToken("t1")
	user.Cancel()
	if got := abortCode(user); got != CodeAborted {
		t.Errorf("code = %q, want %q", got, CodeAborted)
	}
	if msg := abortCause(user, time.Minute).Error(); !strings.Contains(msg, "aborted") {
		t.Errorf("message = %q", msg)
	}

	watchdog := NewRunToken("t2")
	watchdog.CancelWith(CodeTimeout)
	if got := abortCode(watchdog); got != CodeTimeout {
		t.Errorf("code = %q, want %q", got, CodeTimeout)
	}
	msg := abortCause(watchdog, 45*time.Second).Error()
	if !strings.Contains(msg, "45s") || strings.Contains(msg, "user") {
		t.Errorf("message = %q, want it to name the ceiling and not blame a user", msg)
	}
}

func writeScript(t *testing.T, dir, file, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListStoredScriptsReportsTheBrokenOne(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "Good.yaml", `
name: Good Script
window:
  class: scrcpy
steps:
  - action: wait_until
    wait_for: window
  - action: loop
    count: 2
    steps:
      - action: wait
        duration: 1ms
`)
	writeScript(t, dir, "Inherits.yaml", `
name: Bare Wait
steps:
  - action: wait_until
    wait_for: window
`)
	writeScript(t, dir, "Broken.yaml", "steps: [ this is not a step\n")

	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 3 {
		t.Fatalf("got %d scripts, want 3: %+v", len(sums), sums)
	}
	byName := map[string]ScriptSummary{}
	for _, s := range sums {
		byName[s.Name] = s
	}

	good, ok := byName["Good Script"]
	if !ok {
		t.Fatal("the named script is missing")
	}
	// A loop with one child is two steps of work: the count is what the runner saw.
	if !good.Valid || good.Steps != 3 {
		t.Errorf("good script: valid=%v steps=%d (%v)", good.Valid, good.Steps, good.Error)
	}
	if good.Window == nil || good.Window.Class != "scrcpy" {
		t.Errorf("window selector not carried into the listing: %+v", good.Window)
	}
	// Same rule as a run: with no window block, a bare wait_until is a mistake.
	if inherits := byName["Bare Wait"]; inherits.Valid {
		t.Error("a bare wait_until with no selector should be listed as invalid")
	}
	if broken := byName["Broken"]; broken.Valid || broken.Error == "" {
		t.Error("an unparseable file must be listed with its error, not dropped")
	}

	// LoadScript (the CLI's and the API's loader) agrees with the listing.
	script, scriptDir, err := LoadScript("Good Script", dir)
	if err != nil {
		t.Fatalf("load by name: %v", err)
	}
	if scriptDir != dir || len(script.Steps) != 2 {
		t.Errorf("loaded dir %q steps %d", scriptDir, len(script.Steps))
	}
	if _, _, err := LoadScript(filepath.Join(dir, "Good.yaml"), dir); err != nil {
		t.Errorf("load by path: %v", err)
	}
	if _, _, err := LoadScript("nope", dir); err == nil {
		t.Error("an unknown name must list what does exist")
	} else if !strings.Contains(err.Error(), "Good Script") {
		t.Errorf("error should name the alternatives: %v", err)
	}
}

func TestRunRepeatedRestartsUntilStopped(t *testing.T) {
	cfg := config.DefaultConfig()
	script := Script{
		Name:  "rounds",
		Steps: []Step{{Action: "log", Message: "round"}},
	}
	var starts, results []int
	stop := make(chan struct{})
	rounds := 0
	err := RunRepeated(RepeatOptions{
		Script: script, Config: cfg, ScriptDir: t.TempDir(),
		Between: 5 * time.Millisecond,
		Stop:    stop,
		OnRoundStart: func(round int) {
			starts = append(starts, round)
			rounds++
			if rounds == 3 {
				close(stop) // what Ctrl+C / POST /automation/abort does
			}
		},
		OnResult: func(round int, res *RunResult, runErr *RunError) {
			results = append(results, round)
		},
	})
	if err != nil {
		t.Fatalf("a stopped loop returns nil, got %v", err)
	}
	if len(starts) != 3 {
		t.Fatalf("ran %d rounds, want 3 (starts %v)", len(starts), starts)
	}
	if len(results) != 3 {
		t.Errorf("OnResult saw %v, want one report per round", results)
	}
}

func TestRunRepeatedKeepsGoingAfterAFailure(t *testing.T) {
	// The reason --loop exists: "the window is not there yet" fails a round and must
	// not end the bot.
	cfg := config.DefaultConfig()
	script := Script{
		Name:  "failing",
		Steps: []Step{{Action: "wait_until", WaitFor: "window", Window: &WindowTarget{Class: "no-such-window-xyz"}, Timeout: "10ms"}},
	}
	seen := 0
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		err := RunRepeated(RepeatOptions{
			Script: script, Config: cfg, ScriptDir: t.TempDir(),
			Between: time.Millisecond, Stop: stop,
			OnResult: func(round int, res *RunResult, runErr *RunError) {
				seen++
				if runErr == nil && round > 0 {
					// A round that somehow succeeded: still fine for this test.
					_ = res
				}
				if seen == 4 {
					close(stop)
				}
			},
		})
		if err != nil {
			t.Errorf("stopped loop returned %v", err)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("a failing round stopped the loop")
	}
	if seen < 4 {
		t.Errorf("saw %d rounds, want at least 4 despite every one failing", seen)
	}
}

// Per-round, not cumulative: two short rounds must each get their own ceiling.
func TestRunRepeatedTimeoutIsPerRoundNotCumulative(t *testing.T) {
	rounds := 0
	done := make(chan error, 1)
	stop := make(chan struct{})
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script: Script{Name: "twice", Steps: []Step{
				{Action: "wait", Duration: "300ms"},
			}},
			Config:         config.DefaultConfig(),
			Timeout:        2 * time.Second, // generous: a cumulative ceiling would bite later
			Between:        time.Millisecond,
			Stop:           stop,
			StopOnError:    true,
			TargetOverride: newLoopTarget(),
			OnRoundStart: func(int) {
				rounds++
				if rounds == 3 {
					close(stop)
				}
			},
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("three 300ms rounds under a 2s per-round ceiling failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not finish; rounds may be sharing one deadline")
	}
	if rounds != 3 {
		t.Fatalf("rounds = %d", rounds)
	}
}

// The regression these three guard is real: when the restart logic moved out of
// `automation-run` into RunRepeated, the "run once" decision stayed behind in the
// caller as a print-only flag, and every plain `automation-run <script>` became an
// infinite loop.

// fakeTarget is the package's no-display target (see mockTarget in actions_test.go): a
// loop test must be able to run real steps without an X server, because a test that needs
// a display and fails for the wrong reason proves nothing.
func newLoopTarget() target.Target { return newMockTarget(nil) }

// needDisplay skips a test that cannot run without an X server. A script whose steps need
// no screen at all (one `log` step) still connects: the engine builds the script's default
// x11 target before the first step runs, so headless it fails rather than skipping. That is
// engine behaviour, not something the test should paper over — but the suite is also meant
// to run on a machine with no display, so the dependency is stated out loud here.
func needDisplay(t *testing.T) {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("needs an X display: the engine creates its default x11 target before step 1")
	}
}

func TestRunRepeatedOnceRunsOneRoundAndReturns(t *testing.T) {
	needDisplay(t)
	done := make(chan error, 1)
	rounds := 0
	go func() {
		seen := 0
		err := RunRepeated(RepeatOptions{
			Script:       Script{Name: "once", Steps: []Step{{Action: "log", Message: "hi"}}},
			Config:       config.DefaultConfig(),
			Once:         true,
			OnResult:     func(int, *RunResult, *RunError) { seen++ },
			OnRoundStart: func(int) { rounds++ },
		})
		if seen != 1 {
			done <- fmt.Errorf("Once ran %d rounds, want 1", seen)
			return
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a successful once run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Once:true did not return: the loop is running forever")
	}
}

func TestRunRepeatedOncePropagatesFailure(t *testing.T) {
	err := RunRepeated(RepeatOptions{
		Script: Script{Name: "bad", Steps: []Step{
			{Action: "wait_until", WaitFor: "image", Image: "no-such-template.png", Timeout: "50ms"},
		}},
		Config:         config.DefaultConfig(),
		Once:           true,
		StopOnError:    true,
		TargetOverride: newLoopTarget(),
	})
	if err == nil {
		t.Fatal("a failing round must be the return value of a once run")
	}
	if !strings.Contains(err.Error(), "no-such-template.png") {
		t.Errorf("error lost the reason: %v", err)
	}
}

func TestRunRepeatedGateIsTakenPerRound(t *testing.T) {
	var acquires, releases int
	stop := make(chan struct{})
	gateErr := error(nil)
	rounds := 0
	done := make(chan error, 1)
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script:  Script{Name: "gated", Steps: []Step{{Action: "log", Message: "hi"}}},
			Config:  config.DefaultConfig(),
			Between: 2 * time.Millisecond,
			Stop:    stop,
			Gate: func() (func(), error) {
				acquires++
				return func() { releases++ }, gateErr
			},
			OnRoundStart: func(int) {
				rounds++
				if rounds == 3 {
					close(stop)
				}
			},
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stopped loop returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not stop")
	}
	if rounds != 3 {
		t.Fatalf("rounds = %d, want 3", rounds)
	}
	// The whole point: a bot that holds the pointer for its whole life would make
	// every other caller wait forever.
	if acquires != 3 || releases != 3 {
		t.Errorf("gate taken %d times, released %d, want 3 and 3", acquires, releases)
	}
}

func TestRunRepeatedGateFailureEndsTheLoop(t *testing.T) {
	n := 0
	err := RunRepeated(RepeatOptions{
		Script:         Script{Name: "blocked", Steps: []Step{{Action: "log", Message: "hi"}}},
		Config:         config.DefaultConfig(),
		StopOnError:    true,
		TargetOverride: newLoopTarget(),
		Stop:           make(chan struct{}),
		Gate: func() (func(), error) {
			n++
			if n > 1 {
				return nil, fmt.Errorf("another run holds the pointer")
			}
			return func() {}, nil
		},
		Between: time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "holds the pointer") {
		t.Fatalf("gate failure swallowed: %v", err)
	}
	if n != 2 {
		t.Errorf("gate tried %d times, want it to stop after the second refusal", n)
	}
}

func TestRunRepeatedTimeoutIsPerRound(t *testing.T) {
	start := time.Now()
	err := RunRepeated(RepeatOptions{
		Script:         Script{Name: "slow", Steps: []Step{{Action: "wait", Duration: "30s"}}},
		Config:         config.DefaultConfig(),
		Once:           true,
		StopOnError:    true,
		TargetOverride: newLoopTarget(),
		// A step longer than the ceiling must be cut, and the message must name the
		// ceiling rather than blame a user who never pressed anything.
		Timeout: 200 * time.Millisecond,
	})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("ceiling ignored: took %s", elapsed)
	}
	if err == nil || !strings.Contains(err.Error(), "200ms") {
		t.Fatalf("error = %v, want it to name the 200ms ceiling", err)
	}
}
