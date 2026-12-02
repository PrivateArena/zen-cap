package automation

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"zen-cap/pkg/target"

	"zen-cap/pkg/config"
)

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

// TestRunRepeatedRetiresTheStopBridge pins the goroutine-leak fix in runOnce: the
// Stop->token bridge used to close its own `finished` channel, which nothing else
// ever closed, so every round that ended without an abort parked its bridge
// goroutine — retaining the whole RepeatOptions — for the life of the process
// (299 leaked after 300 rounds in the 2026-12-02 review).
func TestRunRepeatedRetiresTheStopBridge(t *testing.T) {
	const rounds = 25 // x minBetween: the loop needs 25 restarts to prove per-round retirement
	before := runtime.NumGoroutine()
	stop := make(chan struct{})
	reached := make(chan struct{})
	done := make(chan error, 1)
	n := 0
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script:         Script{Name: "bridge", Steps: []Step{{Action: "log", Message: "x"}}},
			Config:         config.DefaultConfig(),
			Between:        time.Millisecond, // floored to minBetween; irrelevant to the leak
			Stop:           stop,
			TargetOverride: newLoopTarget(),
			OnResult: func(int, *RunResult, *RunError) {
				n++
				if n == rounds {
					close(reached)
				}
			},
		})
	}()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("the loop stopped after %d rounds: %v", n, err)
	case <-time.After(30 * time.Second):
		t.Fatal("rounds did not run")
	}
	// The measurement happens while Stop is still OPEN: closing it would wake every
	// parked bridge and hide the leak — the forever bot never closes Stop between
	// rounds, which is exactly when the leak bites. With the fix, each round's bridge
	// retired when its runOnce returned (a couple of transient goroutines at most);
	// with the leak, `rounds` goroutines park here holding the options.
	deadline := time.Now().Add(2 * time.Second)
	for {
		after := runtime.NumGoroutine()
		if after <= before+5 { // +5: the testing package's own background noise
			break
		}
		if time.Now().After(deadline) {
			close(stop)
			<-done
			t.Fatalf("goroutines before=%d after=%d across %d rounds: the Stop bridge leaks", before, after, rounds)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	if err := <-done; err != nil {
		t.Errorf("stopped loop returned %v", err)
	}
}

// TestRunRepeatedFloorsBetween pins the minBetween clamp: with Between 0 and a fast
// round the CLI hot-spun 986,117 rounds in 3 s (~277/s), hammering X and the log.
func TestRunRepeatedFloorsBetween(t *testing.T) {
	var at []time.Time
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script:         Script{Name: "floor", Steps: []Step{{Action: "log", Message: "x"}}},
			Config:         config.DefaultConfig(),
			Between:        0,
			Stop:           stop,
			TargetOverride: newLoopTarget(),
			OnRoundStart: func(int) {
				at = append(at, time.Now())
				if len(at) == 4 {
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
	case <-time.After(30 * time.Second):
		t.Fatal("loop did not stop")
	}
	// Three gaps between four rounds, each at least the floor. Elapsed can only
	// overshoot (a slow machine), never undershoot, so the assertion is stable; the
	// unclamped code ran all four rounds in microseconds and fails it.
	if elapsed := at[len(at)-1].Sub(at[0]); elapsed < 3*minBetween {
		t.Errorf("4 rounds took %v; Between:0 must be floored to %v per gap", elapsed, minBetween)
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
			// A fake target keeps the round's failure the *script's* failure
			// (the wait_until cannot find its window) rather than the harness's
			// (no display), so the expected error code below is deterministic.
			TargetOverride: newLoopTarget(),
			OnResult: func(round int, res *RunResult, runErr *RunError) {
				seen++
				// Every round must fail, and fail as a failed step: the loop turns
				// "not yet" into "try again", it does not turn it into success or
				// into some other code.
				if runErr == nil {
					t.Errorf("round %d reported success; class %q does not exist", round, "no-such-window-xyz")
				} else if runErr.Code != CodeStepFailed {
					t.Errorf("round %d: code %q, want %q", round, runErr.Code, CodeStepFailed)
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

func TestRunRepeatedOnceRunsOneRoundAndReturns(t *testing.T) {
	// TargetOverride, like its sibling TestRunRepeatedOncePropagatesFailure: a
	// one-step `log` script needs no screen, so this ran only on a machine with a
	// display — the one test guarding the "Once" regression never ran in CI.
	done := make(chan error, 1)
	rounds := 0
	go func() {
		seen := 0
		err := RunRepeated(RepeatOptions{
			Script:         Script{Name: "once", Steps: []Step{{Action: "log", Message: "hi"}}},
			Config:         config.DefaultConfig(),
			TargetOverride: newLoopTarget(),
			Once:           true,
			OnResult:       func(int, *RunResult, *RunError) { seen++ },
			OnRoundStart:   func(int) { rounds++ },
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

// A NON-loop single run used to be tokened `loop:<name>#1` — an id that
// contradicted what the caller asked for (and that GET /automation/abort lists).
// The token names the round kind: `run:<name>` for a one-shot, `loop:<name>#N`
// per round of a loop.
func TestRunTokenNamesRoundKind(t *testing.T) {
	var onceID string
	err := RunRepeated(RepeatOptions{
		Script:         Script{Name: "named", Steps: []Step{{Action: "log", Message: "x"}}},
		Config:         config.DefaultConfig(),
		TargetOverride: newLoopTarget(),
		Once:           true,
		OnResult:       func(_ int, res *RunResult, _ *RunError) { onceID = res.RunID },
	})
	if err != nil {
		t.Fatalf("once run: %v", err)
	}
	if onceID != "run:named" {
		t.Errorf("one-shot token = %q, want %q", onceID, "run:named")
	}

	var ids []string
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script:         Script{Name: "named", Steps: []Step{{Action: "log", Message: "x"}}},
			Config:         config.DefaultConfig(),
			TargetOverride: newLoopTarget(),
			Between:        time.Millisecond,
			Stop:           stop,
			OnRoundStart: func(round int) {
				if round == 2 {
					close(stop)
				}
			},
			OnResult: func(_ int, res *RunResult, _ *RunError) { ids = append(ids, res.RunID) },
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("loop: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("loop did not stop")
	}
	if len(ids) < 1 || ids[0] != "loop:named#1" {
		t.Errorf("loop tokens = %v, want the first to be %q", ids, "loop:named#1")
	}
}
