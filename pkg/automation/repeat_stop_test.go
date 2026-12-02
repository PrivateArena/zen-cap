package automation

import (
	"testing"
	"time"

	"zen-cap/pkg/config"
)

// stopLoopProbeRounds is how many rounds the probe below lets a restarting run take
// before it calls the loop "still going". It has to be more than the one round the
// answer fits in, and small enough that a loop which ignores `action: stop` stays
// cheap — this is the shape of the forever bot the test is about.
const stopLoopProbeRounds = 4

// TestRunRepeatedStopActionEndsTheLoop pins the defect the 2026-12-02 review measured: a script
// whose last step is `action: stop` ("done for today") must take a restarting run out of the loop.
// Before the fix, 50 of 50 rounds reported res.Stopped=true and the loop kept going, because
// runOnce returned nil for a stopped round and RunRepeated could not tell that from a round that
// simply finished. runOnce now surfaces it as errStopRequested and RunRepeated ends cleanly.
//
// The CLI ends the loop from its own side as well (automation_run.go closes Stop on a stopped
// round), so both paths are covered; this test is the central one.
func TestRunRepeatedStopActionEndsTheLoop(t *testing.T) {
	var rounds, stoppedRounds int
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script: Script{Name: "shift", Steps: []Step{
				{Action: "log", Message: "one more round"},
				{Action: "stop", Message: "done for today"},
			}},
			Config:         config.DefaultConfig(),
			Between:        time.Millisecond, // floored to minBetween by RunRepeated
			Stop:           stop,
			StopOnError:    true,
			TargetOverride: newLoopTarget(),
			OnRoundStart: func(int) {
				rounds++
				if rounds >= stopLoopProbeRounds {
					close(stop) // only reached while the loop ignores `action: stop`
				}
			},
			OnResult: func(_ int, res *RunResult, runErr *RunError) {
				if runErr == nil && res != nil && res.Stopped {
					stoppedRounds++
				}
			},
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a run the script ended itself is not an error: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("RunRepeated never returned: a stopped round neither ended the loop nor honoured Stop")
	}

	if rounds != 1 {
		t.Errorf("the loop ran %d rounds; `action: stop` must end it after the first", rounds)
	}
	if stoppedRounds != 1 {
		t.Errorf("OnResult saw %d stopped rounds, want 1", stoppedRounds)
	}
}
