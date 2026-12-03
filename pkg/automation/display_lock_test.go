package automation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"zen-cap/pkg/config"
)

// Tests for the cross-process pointer lock (display_lock.go). Everything here is
// headless: the lock directory is redirected to a t.TempDir() through
// SetPointerLockDirForTest, the display names are synthetic (":77…"), and no
// test opens an X connection, spawns a process, or touches $DISPLAY :0/:4444.

func lockTestConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.DefaultConfig()
	// Tests must never wait the production 30 s for a lock someone forgot to
	// release; -1 is the documented "do not queue" answer (a held pointer fails
	// the run instantly). Where a test wants a real wait it says so explicitly.
	cfg.APIPointerLockWaitSeconds = -1
	return cfg
}

// pinTestLockDir redirects the lock directory for the test and restores after.
func pinTestLockDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	restore := SetPointerLockDirForTest(dir)
	t.Cleanup(restore)
	return dir
}

func TestDefaultPointerLockWaitMatchesConfig(t *testing.T) {
	// The two packages each carry the default number (pkg/config cannot import
	// pkg/automation); this is where they meet.
	if got := time.Duration(config.DefaultPointerLockWaitSeconds) * time.Second; got != DefaultPointerLockWait {
		t.Errorf("config default %v, engine default %v — one of them drifted", got, DefaultPointerLockWait)
	}
	if got := pointerLockWait(nil); got != DefaultPointerLockWait {
		t.Errorf("nil config wait = %v, want %v", got, DefaultPointerLockWait)
	}
	// 0 = UNSET (the plain-int zero is indistinguishable from "absent"), so it
	// maps to the default; NEGATIVE = "do not queue" (0 duration); a positive
	// value is the wait.
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: 0}); got != DefaultPointerLockWait {
		t.Errorf("wait(0) = %v, want the default %v (0 means UNSET)", got, DefaultPointerLockWait)
	}
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: -1}); got != 0 {
		t.Errorf("wait(-1) = %v, want 0 (do not queue)", got)
	}
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: -5}); got != 0 {
		t.Errorf("wait(-5) = %v, want 0 (negative means do not queue)", got)
	}
}

func TestPointerLockPathIsSane(t *testing.T) {
	dir := pinTestLockDir(t)
	p := PointerLockPath(":99.0")
	if filepath.Dir(p) != dir {
		t.Errorf("path %v not under the test dir %v", p, dir)
	}
	base := filepath.Base(p)
	if strings.ContainsAny(base, ":/") || !strings.HasPrefix(base, "zen-cap-pointer-") || !strings.HasSuffix(base, ".lock") {
		t.Errorf("file name %q is not sanitised (':' and '/' must not survive)", base)
	}
	long := PointerLockPath(strings.Repeat(":longdisplay", 20))
	if len(filepath.Base(long)) > len("zen-cap-pointer-")+maxPointerLockKeyLen+len(".lock") {
		t.Errorf("an absurd display produced an unbounded file name: %v", long)
	}
}

// TestDisplayLockConflictsAcrossFdsInOneProcess is the proof that the mechanism
// is cross-process, not merely cross-goroutine: flock(2) ownership lives on the
// OPEN FILE DESCRIPTION, not the process — two separate open()s of the same
// file conflict even inside ONE process (which is exactly why a caller that
// already holds the lock must hand it down via HeldDisplayLock instead of
// re-acquiring). Taking the lock from goroutine A and failing to take it from
// goroutine B of the same process therefore demonstrates the same kernel rule
// that blocks a second PROCESS — no second process is needed to test it, and a
// test must never spawn one (AGENTS.md: the self-replication incident).
func TestDisplayLockConflictsAcrossFdsInOneProcess(t *testing.T) {
	pinTestLockDir(t)
	const display = ":77flock"

	acquired := make(chan error, 1)
	hold := make(chan struct{})
	go func() {
		// The holder: its own open(), its own open file description. It keeps
		// the lock until the test signals, then releases (no leaked fd/goroutine).
		l, err := acquireDisplayLock(nil, display, time.Second)
		if err != nil {
			acquired <- err
			return
		}
		acquired <- nil
		<-hold
		l.release()
	}()
	if err := <-acquired; err != nil {
		t.Fatalf("the holder could not acquire: %v", err)
	}
	defer close(hold)

	// The contender: same process, second goroutine, second open(). A
	// per-process lock (fcntl POSIX locks, a mutex) would let this through or
	// deadlock the goroutine; flock answers BUSY, which is the kernel rule that
	// also blocks a second PROCESS. Must time out with the busy error, within a
	// tiny bound, naming the display, the wait and the path.
	start := time.Now()
	_, err := acquireDisplayLock(nil, display, 50*time.Millisecond)
	// The poll loop returns as soon as the NEXT poll would cross the deadline,
	// so a 50 ms wait comes back after one or two 25 ms polls — at least one
	// poll, never near the full deadline-plus.
	if elapsed := time.Since(start); elapsed < pointerLockPollInterval/2 || elapsed > 5*time.Second {
		t.Errorf("busy wait lasted %v; want roughly the 50ms deadline (polled at %v)", elapsed, pointerLockPollInterval)
	}
	var held *PointerLockHeldError
	if !errors.As(err, &held) {
		t.Fatalf("err = %v, want *PointerLockHeldError", err)
	}
	if held.Display != display || !strings.Contains(err.Error(), display) || !strings.Contains(err.Error(), PointerLockPath(display)) {
		t.Errorf("busy error %q must name the display and the lock file", err)
	}
}

func TestDisplayLockAcquireReleaseRoundTrip(t *testing.T) {
	pinTestLockDir(t)
	const display = ":77round"

	release, err := AcquireDisplayLock(context.Background(), display, time.Second)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	// 0600: the lock file carries the holder pid; another user has no business
	// reading it, and the XDG_RUNTIME_DIR default is already mode 0700.
	st, err := os.Stat(PointerLockPath(display))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if st.Mode().Perm() != 0600 {
		t.Errorf("lock file mode %v, want 0600", st.Mode().Perm())
	}
	// The holder wrote pid + display for post-mortems.
	raw, _ := os.ReadFile(PointerLockPath(display))
	if !strings.Contains(string(raw), "pid=") || !strings.Contains(string(raw), display) {
		t.Errorf("lock file content %q does not name the holder pid and display", raw)
	}

	// Held: a second acquirer must time out (same rule as the goroutine test).
	if _, err := acquireDisplayLock(nil, display, 0); err == nil {
		release()
		t.Fatal("acquiring a held lock succeeded; flock did not conflict")
	}

	release()
	release() // idempotent: a double release must not panic or error

	// Released: the next acquirer gets in on the first try, wait 0.
	l2, err := acquireDisplayLock(nil, display, 0)
	if err != nil {
		t.Fatalf("after release, acquire: %v", err)
	}
	l2.release()
}

func TestDisplayLockWaitThenProceeds(t *testing.T) {
	pinTestLockDir(t)
	const display = ":77wait"
	l, err := acquireDisplayLock(nil, display, 0)
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		l.release()
	}()
	start := time.Now()
	l2, err := acquireDisplayLock(nil, display, 2*time.Second)
	if err != nil {
		t.Fatalf("waiting acquire: %v", err)
	}
	defer l2.release()
	if took := time.Since(start); took < 30*time.Millisecond {
		t.Errorf("returned in %v; it should have waited for the holder", took)
	}
}

func TestDisplayLockHonoursContextCancellation(t *testing.T) {
	pinTestLockDir(t)
	const display = ":77cancel"
	l, err := acquireDisplayLock(nil, display, 0)
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	defer l.release()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := AcquireDisplayLock(ctx, display, time.Hour) // would wait forever
		errCh <- err
	}()
	// Give the waiter time to enter the poll loop, then cancel: it must return
	// promptly, not after the hour.
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, errPointerLockAborted) {
			t.Errorf("err = %v, want errPointerLockAborted", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a cancelled pointer-lock wait did not return promptly")
	}

	// No leaked goroutine: the waiter returned, so the count settles back.
	deadline := time.Now().Add(2 * time.Second)
	before := runtime.NumGoroutine()
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("goroutine count stayed at %d (was %d before): the cancelled waiter leaked", runtime.NumGoroutine(), before)
}

// TestEmptyDisplayTakesNoLock pins the policy rule that keeps the headless suite
// honest: no display to serialise, no lock — TestRunStepsLogsWhyItNeverStarted
// (run_test.go) runs under exactly this rule, and a whole `go test` package
// pair must not be able to block each other on a synthetic "default" key.
func TestEmptyDisplayTakesNoLock(t *testing.T) {
	dir := pinTestLockDir(t)
	t.Setenv("DISPLAY", "") // the headless condition, made explicit

	// The run fails on its window selector (as in run_test.go) — the point is
	// that it gets that far and that NO lock file appeared.
	_, runErr := RunSteps(RunOptions{
		Script: Script{
			Name:   "nodisplay",
			Window: &WindowTarget{Class: "no-such-window-xyz-9182"},
			Steps:  []Step{{Action: "wait", Duration: "1ms"}},
		},
		Config:       lockTestConfig(t),
		StrictWindow: true,
	})
	if runErr == nil {
		t.Fatal("the strict selector should still fail the run")
	}
	if runErr.Code == CodePointerBusy {
		t.Errorf("an empty-display run reported %s; it must take no lock at all", CodePointerBusy)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("lock files appeared for a display-less run: %v", entries)
	}
}

// TestTargetOverrideSkipsLock: the fake-target seam injects nothing real, so
// serialising it would make unrelated parallel tests interfere. The proof is
// strong on purpose: a lock is held OUT-OF-BAND on the very display the script
// names, and the run must still proceed — if RunSteps consulted the lock it
// would answer busy (the test config says "do not queue") or hang (30 s default).
func TestTargetOverrideSkipsLock(t *testing.T) {
	pinTestLockDir(t)
	const display = ":77override"
	release, err := AcquireDisplayLock(context.Background(), display, time.Second)
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	defer release()

	mt := newMockTarget(nil)
	_, runErr := RunSteps(RunOptions{
		Script: Script{
			Name:   "faked",
			Target: &TargetConfig{Type: "x11", Display: display},
			Steps:  []Step{{Action: "click", X: 1, Y: 1}},
		},
		Config:         lockTestConfig(t),
		TargetOverride: mt,
	})
	if runErr != nil {
		t.Fatalf("a TargetOverride run must not queue for the pointer: %v", runErr)
	}
	if len(mt.clicks) != 1 {
		t.Errorf("the fake target saw %d clicks, want 1", len(mt.clicks))
	}
}

// TestRunStepsTakesAndReportsBusy: the display-naming run goes through the real
// RunSteps path (no TargetOverride). While another holder has the display, the
// run must answer CodePointerBusy, naming display + wait + lock file (the CLI
// prints this sentence verbatim to the operator). With the lock free, the same
// run proceeds past the lock and fails later on the unreachable display —
// proving the busy answer was the lock, not a blanket refusal.
func TestRunStepsTakesAndReportsBusy(t *testing.T) {
	dir := pinTestLockDir(t)
	t.Setenv("DISPLAY", "")
	const display = ":77busy"

	// Held out-of-band: RunSteps (config: do not queue) must answer busy immediately.
	release, err := AcquireDisplayLock(context.Background(), display, time.Second)
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	_, runErr := RunSteps(RunOptions{
		Script: Script{
			Name:   "busy",
			Target: &TargetConfig{Type: "x11", Display: display},
			Steps:  []Step{{Action: "wait", Duration: "1ms"}},
		},
		Config: lockTestConfig(t),
	})
	if runErr == nil || runErr.Code != CodePointerBusy {
		release()
		t.Fatalf("runErr = %v, want code %s", runErr, CodePointerBusy)
	}
	msg := runErr.Error()
	if !strings.Contains(msg, display) || !strings.Contains(msg, PointerLockPath(display)) || !strings.Contains(msg, "waited") {
		t.Errorf("busy message %q must name the display, the wait and the lock file", msg)
	}
	// The lock file RunSteps would have used is exactly the one the holder made.
	if _, err := os.Stat(filepath.Join(dir, "zen-cap-pointer-_77busy.lock")); err != nil {
		t.Errorf("expected the holder's file in the test dir: %v", err)
	}
	release()

	// Free: the same run gets PAST the lock (and then fails on the X connect,
	// which headless answers with a code that is not pointer_busy).
	_, runErr = RunSteps(RunOptions{
		Script: Script{
			Name:   "free",
			Target: &TargetConfig{Type: "x11", Display: display},
			Steps:  []Step{{Action: "wait", Duration: "1ms"}},
		},
		Config: lockTestConfig(t),
	})
	if runErr != nil && runErr.Code == CodePointerBusy {
		t.Errorf("the lock answered busy while nobody held it: %v", runErr)
	}
}

// TestRunStepsReleaseAfterRun: the lock is gone when RunSteps returns, so the
// next caller is not waiting on a finished run.
func TestRunStepsReleaseAfterRun(t *testing.T) {
	pinTestLockDir(t)
	t.Setenv("DISPLAY", "")
	const display = ":77release"
	opts := RunOptions{
		Script: Script{
			Name:   "rel",
			Target: &TargetConfig{Type: "x11", Display: display},
			Steps:  []Step{{Action: "wait", Duration: "1ms"}},
		},
		Config: lockTestConfig(t),
	}
	RunSteps(opts) // outcome irrelevant: the display is unreachable headless
	l, err := acquireDisplayLock(nil, display, 0)
	if err != nil {
		t.Fatalf("the lock is still held after RunSteps returned: %v", err)
	}
	l.release()
}

// TestRunRepeatedLocksPerRoundAndReleases: through the loop's own seam (runRound
// is a var), prove the three per-round claims: the lock is HELD during a round
// (a second open() conflicts), it is handed DOWN to the round's RunOptions
// (heldLock non-nil — re-acquiring would self-deadlock on flock's per-open-file-
// description rule), and it is RELEASED between rounds (an outside acquirer gets
// in while the loop sleeps for `Between`).
func TestRunRepeatedLocksPerRoundAndReleases(t *testing.T) {
	pinTestLockDir(t)
	t.Setenv("DISPLAY", "")
	const display = ":77loopround"

	old := runRound
	defer func() { runRound = old }()
	rounds := 0
	between := make(chan struct{}, 8)
	runRound = func(opts RepeatOptions, round int) error {
		rounds++
		if opts.heldLock == nil {
			t.Errorf("round %d: RunRepeated did not hand the pointer lock down (self-re-acquire would deadlock)", round)
		}
		// The round must HOLD the display's lock: an independent open() conflicts.
		if l, err := acquireDisplayLock(nil, display, 0); err == nil {
			l.release()
			t.Errorf("round %d: the display lock was not held during the round", round)
		}
		if rounds == 2 {
			close(between) // both claims observed
		}
		return nil
	}

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script: Script{
				Name:   "looplock",
				Target: &TargetConfig{Type: "x11", Display: display},
				Steps:  []Step{{Action: "wait", Duration: "1ms"}},
			},
			Config:  lockTestConfig(t),
			Between: 50 * time.Millisecond,
			Stop:    stop,
		})
	}()

	select {
	case <-between:
	case err := <-done:
		t.Fatalf("loop ended after %d rounds: %v", rounds, err)
	case <-time.After(10 * time.Second):
		t.Fatal("RunRepeated never completed two rounds")
	}
	// Between rounds the loop sleeps on Between: the lock must be free right now.
	l, err := acquireDisplayLock(nil, display, 2*time.Second)
	if err != nil {
		close(stop)
		t.Fatalf("the loop kept the pointer lock between rounds: %v", err)
	}
	l.release()
	close(stop)
	if err := <-done; err != nil {
		t.Errorf("stopped loop returned %v, want nil", err)
	}
}

// TestRunRepeatedBusyRoundIsAFailedRound: another process holds the display.
// A round that could not get the POINTER is a WAIT, not a broken script, so it
// is exempt from the runaway guard (nextInstantFails): the loop keeps its
// rhythm and keeps reporting the starvation, and only an operator (or the
// pointer coming free) ends it. Counting busy rounds the way a broken step is
// counted used to end an all-day `--loop` bot after DefaultInstantFailLimit
// rounds whenever api_pointer_lock_wait_seconds was small (or -1) — starvation
// mistaken for a runaway.
func TestRunRepeatedBusyRoundIsAFailedRound(t *testing.T) {
	pinTestLockDir(t)
	t.Setenv("DISPLAY", "")
	const display = ":77loopbusy"
	release, err := AcquireDisplayLock(context.Background(), display, 30*time.Second)
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	defer release()

	var logs []string
	rounds := make(chan struct{}, 16)
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- RunRepeated(RepeatOptions{
			Script: Script{
				Name:   "starved",
				Target: &TargetConfig{Type: "x11", Display: display},
				Steps:  []Step{{Action: "wait", Duration: "1ms"}},
			},
			Config:  lockTestConfig(t), // do not queue: busy answers come back instantly
			Between: time.Millisecond,  // floored to minBetween (100ms)
			Stop:    stop,
			OnLog: func(f string, args ...interface{}) {
				line := fmt.Sprintf(f, args...)
				logs = append(logs, line)
				// "[Automation] round N failed" is the loop's own per-round line.
				if strings.HasPrefix(line, "[Automation] round ") {
					rounds <- struct{}{}
				}
			},
		})
	}()

	// More than the runaway cap of starved rounds: the loop must still be alive.
	for i := 0; i < DefaultInstantFailLimit+2; i++ {
		select {
		case <-rounds:
		case err := <-done:
			t.Fatalf("the loop ended after %d starved rounds (%v); a busy pointer is a WAIT, "+
				"not a broken script — it must not trip the runaway guard", i+1, err)
		case <-time.After(10 * time.Second):
			t.Fatal("the starved loop never reported a failed round")
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Errorf("the operator-stopped loop returned %v, want nil", err)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "holds the pointer") {
		t.Errorf("the per-round log must tell the terminal operator the pointer was busy:\n%s", joined)
	}
}

// TestForeverLoopYieldsThePointerBetweenActions is the liveness test for the
// defect a coarse lock creates: `forever: true` lives INSIDE a step
// (automations/Auto_Save_Shopee.yaml:93), so a lock taken for the round — or
// for the run — is never handed back, and every other zen-cap injector on that
// display answers pointer_busy for the life of the process. The lock is taken
// per LEAF ACTION, so an outsider can get in while the loop is still running.
//
// The test is two-sided on purpose. First it proves the run really DOES lock
// (an out-of-band open() from inside a leaf action conflicts) — otherwise "the
// outsider got in" would be vacuous, e.g. a fake-target run that takes no lock
// at all. Then it proves the outsider gets in between actions while the loop
// is still running, and that the loop survives the encounter.
//
// Renaming or weakening this test re-opens the bug; the name is the contract.
func TestForeverLoopYieldsThePointerBetweenActions(t *testing.T) {
	pinTestLockDir(t)
	t.Setenv("DISPLAY", "")
	// The loop's leaf actions may queue, but never for the production 30 s.
	defer SetPointerLockWaitForTest(2 * time.Second)()

	const display = ":77foreveryield"

	// A forever loop: log (a leaf action: input/pixels happen, lock taken) then
	// wait (a leaf that must NOT hold the lock across a sleep). This is the shape
	// of a real bot, and the shape that owned the display before.
	token := NewRunToken("forever-yield")
	steps := []Step{{
		Action:  "loop",
		Forever: true,
		Steps: []Step{
			{Action: "log", Message: "tick"},
			{Action: "wait", Duration: "20ms"},
		},
	}}

	var mu sync.Mutex
	heldByLeaf := make(chan error, 1) // the probe from INSIDE a leaf action
	armed := false
	ticks := make(chan int, 4096)
	tickCount := 0

	onLog := func(f string, args ...interface{}) {
		line := fmt.Sprintf(f, args...)
		if strings.Contains(line, "Log: tick") {
			mu.Lock()
			if !armed {
				armed = true
				// Still inside the leaf action: the run owns the pointer, so a
				// second open() of the same file must conflict (flock is per
				// open-file-description, even in one process). If this succeeds,
				// the leaf is NOT locked and the rest of the test proves nothing.
				l, err := acquireDisplayLock(nil, display, 0)
				if err == nil {
					l.release()
					heldByLeaf <- fmt.Errorf("a leaf action ran without holding the pointer lock on %s", display)
				} else {
					heldByLeaf <- nil
				}
			}
			mu.Unlock()
			tickCount++
			select {
			case ticks <- tickCount:
			default:
			}
		}
	}

	mt := newMockTarget(nil)
	done := make(chan *RunError, 1)
	go func() {
		_, runErr := RunSteps(RunOptions{
			Script: Script{
				Name:   "forever",
				Target: &TargetConfig{Type: "x11", Display: display},
				Steps:  steps,
			},
			Config: config.DefaultConfig(),
			Token:  token,
			// The fake target keeps the test headless; the seam re-enables the
			// lock policy it would otherwise exempt (see RunOptions).
			TargetOverride:        mt,
			pointerLockKeyForTest: display,
			OnLog:                 onLog,
			StopOnError:           true,
		})
		done <- runErr
	}()

	// 1. the run really locks during a leaf action.
	select {
	case err := <-heldByLeaf:
		if err != nil {
			token.Cancel()
			<-done
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		token.Cancel()
		<-done
		t.Fatal("the forever loop never reached a leaf action")
	}

	// 2. an outsider takes the pointer while the loop is STILL RUNNING: the lock
	// is yielded between actions. With the coarse (per-run/per-round) lock this
	// wait expires and the test fails.
	outsider, err := AcquireDisplayLock(context.Background(), display, 5*time.Second)
	if err != nil {
		token.Cancel()
		<-done
		t.Fatalf("the forever loop owned the pointer for its whole life: %v", err)
	}
	outsider()

	// 3. the loop is still alive after lending the pointer back: a FRESH tick
	// (the buffer is drained first, so an old one cannot answer this).
	for {
		select {
		case <-ticks:
		default:
			goto fresh
		}
	}
fresh:
	select {
	case <-ticks:
	case <-time.After(5 * time.Second):
		token.Cancel()
		runErr := <-done
		t.Fatalf("the loop stopped after another holder took the pointer: %v", runErr)
	}

	token.Cancel()
	select {
	case runErr := <-done:
		if runErr != nil && runErr.Code == CodePointerBusy {
			t.Errorf("the loop failed with %s instead of queueing for the pointer: %v", CodePointerBusy, runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled forever loop never returned")
	}
}

// TestBusyPointerFailsTheLeafActionNotTheWholeLoop is the other half of the
// forever fix: inside a run, a leaf action that cannot get the pointer fails
// THAT action with code pointer_busy (respecting the configured wait) rather
// than hanging or silently injecting. Here the pointer is taken out-of-band
// while the script is between actions, and the next action must be refused.
func TestBusyPointerFailsTheLeafAction(t *testing.T) {
	pinTestLockDir(t)
	t.Setenv("DISPLAY", "")
	defer SetPointerLockWaitForTest(50 * time.Millisecond)()

	const display = ":77leafbusy"
	steps := []Step{
		// `wait` holds no lock, so the out-of-band holder taken from its log
		// line is still held when the click runs.
		{Action: "wait", Duration: "5ms"},
		{Action: "click", X: 3, Y: 4},
	}

	hold := make(chan func(), 1)
	var once sync.Once
	mt := newMockTarget(nil)
	_, runErr := RunSteps(RunOptions{
		Script: Script{
			Name:   "busy-leaf",
			Target: &TargetConfig{Type: "x11", Display: display},
			Steps:  steps,
		},
		Config:                lockTestConfig(t), // do not queue: a held pointer answers at once
		TargetOverride:        mt,
		pointerLockKeyForTest: display,
		StopOnError:           true,
		OnLog: func(f string, args ...interface{}) {
			if !strings.Contains(fmt.Sprintf(f, args...), "Wait:") {
				return
			}
			once.Do(func() {
				l, err := acquireDisplayLock(nil, display, 0)
				if err != nil {
					t.Errorf("taking the out-of-band lock between actions: %v", err)
					return
				}
				hold <- l.release
			})
		},
	})
	close(hold)
	for rel := range hold {
		defer rel()
	}

	if runErr == nil || runErr.Code != CodePointerBusy {
		t.Fatalf("runErr = %v, want code %s (the action that could not get the pointer)", runErr, CodePointerBusy)
	}
	if !strings.Contains(runErr.Error(), "holds the pointer") {
		t.Errorf("the busy answer must name the holder: %q", runErr.Error())
	}
	if len(mt.clicks) != 0 {
		t.Errorf("the click was injected although the pointer belonged to someone else: %+v", mt.clicks)
	}
}

// TestSetPointerLockWaitForTestCapsTheWait: the hermeticity seam itself — a test
// that reaches the lock path must never be able to wait the production 30 s
// (AGENTS.md). It caps, it does not raise: an answer that is already shorter
// (including "do not queue") is kept.
func TestSetPointerLockWaitForTestCapsTheWait(t *testing.T) {
	if got := pointerLockWait(nil); got != DefaultPointerLockWait {
		t.Fatalf("before the seam: pointerLockWait(nil) = %v, want %v", got, DefaultPointerLockWait)
	}
	restore := SetPointerLockWaitForTest(250 * time.Millisecond)
	if got := pointerLockWait(nil); got != 250*time.Millisecond {
		t.Errorf("the seam did not cap the default wait: %v", got)
	}
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: 30}); got != 250*time.Millisecond {
		t.Errorf("the seam did not cap a configured 30 s wait: %v", got)
	}
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: -1}); got != 0 {
		t.Errorf("the seam raised a do-not-queue answer: %v", got)
	}
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: 1}); got != 250*time.Millisecond {
		t.Errorf("the seam did not cap a configured 1 s wait: %v", got)
	}
	if got := pointerLockWait(&config.Config{APIPointerLockWaitSeconds: 0}); got != 250*time.Millisecond {
		t.Errorf("the seam did not cap an UNSET wait: %v", got)
	}
	restore()
	if got := pointerLockWait(nil); got != DefaultPointerLockWait {
		t.Errorf("after restore: pointerLockWait(nil) = %v, want %v", got, DefaultPointerLockWait)
	}
}

// TestWithPointerLockIsANoOpWhenTheRunHoldsIt pins the re-entrancy rule of the
// per-leaf acquisition: flock conflicts across open file descriptions even
// inside ONE process, so a run that already owns the pointer — the resolve-phase
// lock, or a HeldDisplayLock the caller handed down — must NEVER open the lock
// file a second time for a leaf action: it would wait for its own holder. The
// guard is the *DisplayLock object on the context, never the display name.
func TestWithPointerLockIsANoOpWhenTheRunHoldsIt(t *testing.T) {
	pinTestLockDir(t)
	const display = ":77heldonce"

	held, err := acquireDisplayLock(nil, display, 0)
	if err != nil {
		t.Fatalf("resolve-phase lock: %v", err)
	}
	defer held.release()

	ctx := &ExecContext{pointerKey: display, pointerWait: 50 * time.Millisecond, pointerHeld: held}
	release, lockErr := ctx.withPointerLock()
	if lockErr != nil {
		t.Fatalf("a run that already holds the pointer was told it is busy: %v", lockErr)
	}
	release()
	// The no-op release must not have unlocked the holder: a fresh open() still
	// conflicts with it.
	if l, err2 := acquireDisplayLock(nil, display, 0); err2 == nil {
		l.release()
		t.Error("the leaf's no-op release unlocked the run's own resolve lock")
	}

	// Without the guard the same context WOULD fight its own holder — which is
	// exactly the self-deadlock the field exists to prevent.
	ctx.pointerHeld = nil
	if _, err2 := ctx.withPointerLock(); !pointerBusyErr(err2) {
		t.Errorf("err = %v, want a %s answer from the run's own held lock", err2, CodePointerBusy)
	}
}
