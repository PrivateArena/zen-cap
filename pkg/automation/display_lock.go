package automation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"zen-cap/pkg/config"
)

// The cross-process pointer lock.
//
// The in-process input gate (automationAPI.gate) queues HTTP callers inside ONE
// daemon; it cannot see a `zen-cap automation-run --loop` bot in another process,
// a picker run, or a live test. On one X display there is exactly one real
// pointer, and XTEST injection from two processes interleaves into whoever is
// under the cursor at that instant. This file makes "one pointer" a lock instead
// of a convention: an advisory flock(2) on a per-display file.
//
// HOW LONG THE LOCK IS HELD is the whole design, and it is deliberately short:
//
//   - the RESOLVE phase (openRunTarget: pick the window, bind the target) runs
//     under one coarse acquisition, released as soon as the target exists;
//   - every LEAF action (ExecuteStep dispatching click/key/type/find_*/…) takes
//     the lock again for the duration of that one action — that is what keeps a
//     `forever: true` step from owning the display for the life of the process,
//     which is what a per-round or per-run acquisition does (the round of a
//     forever step never returns, so "release at the end of the round" is
//     "never", and every other injector on that display answers pointer_busy
//     forever);
//   - control flow (`loop`, `call`, `if_*`) and `wait` hold NOTHING: their body
//     re-enters the leaf path, so each iteration yields the pointer.
//
// flock(2) semantics matter here and are the reason for the HeldDisplayLock
// plumbing: the lock is owned by the *open file description*, not the process or
// the thread. Two separate open()s of the same file conflict even inside ONE
// process, so a caller that already holds the lock must hand it down (perform →
// RunSteps, RunRepeated round → runOnce → RunSteps) rather than re-acquire — a
// naive re-acquire would self-deadlock until its own timeout fired. The same rule
// is why ExecContext remembers the *DisplayLock it was handed: "already held" has
// to mean that exact object, never "some lock on the same display".
// The kernel drops the lock if the holder dies, which is what makes it safe to
// hold across an X connection that can be killed.
//
// Ordering against the in-process gate: no path waits for the gate WHILE OWNING
// the flock (perform releases the resolve lock before it queues, RunRepeated takes
// the round lock after the gate), and a leaf acquisition while the gate is held
// can therefore only ever be blocked by another process, which never queues on
// this daemon's gate. That is what keeps the two waits from forming a cycle.

const (
	// DefaultPointerLockWait is how long a caller waits for the pointer before
	// it reports busy. It mirrors config.DefaultPointerLockWaitSeconds (pinned by
	// TestDefaultPointerLockWaitMatchesConfig) and is the fallback for a nil or
	// unset (0) config value.
	DefaultPointerLockWait = 30 * time.Second

	// pointerLockPollInterval bounds how long we sleep between flock attempts.
	// Polling (not a blocking LOCK_EX) is deliberate: a blocking flock cannot be
	// cancelled by ctx/token/Stop, and this wait must honour cancellation — a
	// queued bot has to die on Ctrl+C. 25 ms keeps a handover latency small
	// without burning CPU.
	pointerLockPollInterval = 25 * time.Millisecond

	// maxPointerLockKeyLen bounds the sanitised display in the file name, so a
	// hostile or absurd display string cannot produce an unparsable path.
	maxPointerLockKeyLen = 64
)

// pointerLockDirForTest redirects the lock directory (see
// SetPointerLockDirForTest). Empty in production.
var pointerLockDirForTest string

// pointerLockWaitForTest caps every pointer-lock wait in this process (see
// SetPointerLockWaitForTest). 0 means "no cap", which is the production state.
var pointerLockWaitForTest time.Duration

// SetPointerLockDirForTest points the pointer-lock directory at dir for the
// duration of the test and returns the restore function (defer it). It exists so
// the headless suite never creates files in the real $XDG_RUNTIME_DIR — the same
// seam pattern as SetWindowListingForTest. Production code must never call it.
func SetPointerLockDirForTest(dir string) (restore func()) {
	prev := pointerLockDirForTest
	pointerLockDirForTest = dir
	return func() { pointerLockDirForTest = prev }
}

// SetPointerLockWaitForTest caps how long ANY acquisition in this process will
// wait for the pointer, for the duration of the test (defer the restore). It
// exists because a test that reaches the lock path must never be able to sit in
// the production 30 s queue: a suite that can block for 30 s behind whatever the
// developer's shell is running is not a suite, it is a hazard (AGENTS.md). It
// caps, it does not raise: a config that already asks for a shorter (or a "do not
// queue") wait keeps its own answer. Production code must never call it.
func SetPointerLockWaitForTest(max time.Duration) (restore func()) {
	prev := pointerLockWaitForTest
	pointerLockWaitForTest = max
	return func() { pointerLockWaitForTest = prev }
}

// pointerLockDir resolves the directory for lock files: the test override, else
// $XDG_RUNTIME_DIR when set and non-empty (per the FHS: tmpfs, per-user, gone at
// logout — the right place for a lock), else os.TempDir(). No hardcoded path: the
// daemon and the CLI may disagree about HOME, they must agree about this rule.
func pointerLockDir() string {
	if pointerLockDirForTest != "" {
		return pointerLockDirForTest
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	return os.TempDir()
}

// sanitizeDisplayKey makes a display string safe for a file name: ':' and '/'
// (and anything else path-like) become '_', and the result is bounded. ":99" and
// ":99.0" both map to a stable name; a display cannot escape the lock directory.
func sanitizeDisplayKey(display string) string {
	r := strings.NewReplacer(":", "_", "/", "_", "\\", "_", " ", "_")
	k := r.Replace(display)
	if len(k) > maxPointerLockKeyLen {
		k = k[:maxPointerLockKeyLen]
	}
	return k
}

// PointerLockPath is the lock file a display serialises on. Exported because the
// busy message must name it (a human goes there to find the holder's pid) and a
// test may need to look at it.
func PointerLockPath(display string) string {
	return filepath.Join(pointerLockDir(), "zen-cap-pointer-"+sanitizeDisplayKey(display)+".lock")
}

// PointerLockHeldError reports that the wait for the pointer expired while another
// holder had it. Its text names the display, the wait and the lock file — the
// three things the operator needs to find who owns the pointer.
type PointerLockHeldError struct {
	Display string
	Path    string
	Wait    time.Duration
}

func (e *PointerLockHeldError) Error() string {
	return fmt.Sprintf("another automation holds the pointer on %s; waited %s (lock file %s)",
		e.Display, e.Wait, e.Path)
}

// errPointerLockAborted marks a wait cut short by cancellation (ctx, token or
// Stop), which is not a busy answer and must not be reported as one.
var errPointerLockAborted = errors.New("pointer lock wait aborted")

// DisplayLock is a held per-display pointer lock. The zero value is not usable;
// obtain one from acquireDisplayLock. Releasing twice is harmless.
type DisplayLock struct {
	Display string
	Path    string

	f    *os.File
	once sync.Once
}

// Release unlocks and closes. Exported for callers outside this package that
// hold a *DisplayLock (HTTP perform passes one into RunSteps as
// RunOptions.HeldDisplayLock and must be able to let go). Releasing a nil lock
// or releasing twice is harmless.
func (l *DisplayLock) Release() { l.release() }

// release is the internal form; see Release.
func (l *DisplayLock) release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
		_ = l.f.Close()
	})
}

// writeDiagnostics records pid + display for post-mortems. It runs only while
// THIS lock is held, and it is the only writer after acquisition: a waiter never
// truncates, so "do not truncate while another holder has it" holds. The content
// is diagnostic and racy by design — the next holder overwrites it the moment it
// acquires, and a reader between holders sees the previous (harmlessly stale)
// pid. That is still exactly what an operator wants: who held it last.
func (l *DisplayLock) writeDiagnostics() {
	if _, err := l.f.Seek(0, 0); err != nil {
		return
	}
	_ = l.f.Truncate(0)
	_, _ = fmt.Fprintf(l.f, "pid=%d display=%s\n", os.Getpid(), l.Display)
}

// AcquireDisplayLock takes the cross-process pointer lock for display, waiting up
// to wait for the current holder (wait 0: try once, do not queue). It polls
// LOCK_NB every pointerLockPollInterval and honours ctx: cancellation returns
// promptly with errPointerLockAborted wrapped. On timeout it returns a
// *PointerLockHeldError. The returned release function is idempotent; callers
// must defer it.
//
// An empty display is refused as an error, not silently skipped: "no display" is
// a POLICY decision the callers make (see pointerLockKey), not an accident this
// function should paper over.
func AcquireDisplayLock(ctx context.Context, display string, wait time.Duration) (func(), error) {
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	l, err := acquireDisplayLock(done, display, wait)
	if err != nil {
		return nil, err
	}
	return l.release, nil
}

// acquireDisplayLock is the engine-internal form: a done channel instead of a
// context (the callers hold RunTokens and Stop channels, not contexts), and the
// *DisplayLock so a holder can hand it down to RunSteps (HeldDisplayLock)
// instead of re-acquiring and deadlocking against its own open file description.
func acquireDisplayLock(done <-chan struct{}, display string, wait time.Duration) (*DisplayLock, error) {
	if display == "" {
		return nil, errors.New("pointer lock: empty display (callers must skip the lock via pointerLockKey, not call with \"\")")
	}
	path := PointerLockPath(display)
	// O_RDWR (not O_WRONLY): flock does not care, but a 0600 file we also read
	// the holder diagnostics out of wants read permission for the same user.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("pointer lock %s: %w", path, err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			l := &DisplayLock{Display: display, Path: path, f: f}
			l.writeDiagnostics()
			return l, nil
		}
		if err != syscall.EWOULDBLOCK {
			_ = f.Close()
			return nil, fmt.Errorf("pointer lock %s: flock: %w", path, err)
		}
		// Busy. A wait of 0 means "try once": the next poll would be past the
		// deadline already, so we report without sleeping.
		if !time.Now().Add(pointerLockPollInterval).Before(deadline) {
			_ = f.Close()
			return nil, &PointerLockHeldError{Display: display, Path: path, Wait: wait}
		}
		timer := time.NewTimer(pointerLockPollInterval)
		select {
		case <-timer.C:
		case <-done:
			timer.Stop()
			_ = f.Close()
			return nil, fmt.Errorf("%w while waiting for the pointer on %s (%s)", errPointerLockAborted, display, path)
		}
	}
}

// pointerLockKey returns the display a run must serialise on, or "" for "no lock
// is needed". The policy, and why each case is exempt:
//
//   - "" | "x11": the XTEST backend moves the real pointer of the display, so it
//     locks on the effective display (the run's own display, else $DISPLAY).
//   - "": there is no display to serialise. This is also what keeps the headless
//     suite honest — a run with no target display and no $DISPLAY never touches
//     the lock machinery (TestRunStepsLogsWhyItNeverStarted depends on this).
//   - "vfb": input goes through XTEST too, so an EXPLICIT display locks (two
//     runs naming the same scratch server share one pointer). With no explicit
//     display, NewVFBTarget auto-picks a free one at open time — a private
//     server nothing else can even address — so there is nothing to lock yet.
//   - "adb": NO lock. Input does not travel over the host X pointer: ADBTarget.
//     Click runs `adb shell input tap` on the DEVICE (pkg/target/adb.go, Click →
//     adbShell → adbExec over the adb wire socket). The scrcpy window on the
//     host only mirrors the device screen; injecting never moves the host
//     cursor, so an adb run cannot corrupt an x11 run's clicks (and vice versa).
//   - "wda" / "vnc": same reasoning — WDA posts to the device's HTTP endpoint
//     (pkg/target/wda.go Click), VNC sends RFB PointerEvent messages over its own
//     TCP connection (pkg/target/vnc.go sendPointer). Neither touches an X
//     pointer on this host.
func pointerLockKey(backend, display string) string {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "", "x11":
		if display == "" {
			display = os.Getenv("DISPLAY")
		}
		return display
	case "vfb":
		return display
	default:
		return ""
	}
}

// scriptLockDisplay reads the display a script addresses. For vfb the display the
// script names is VFBDisplay (the target creates the server under that name).
func scriptLockDisplay(script Script) string {
	if script.Target == nil {
		return ""
	}
	if script.Target.Display != "" {
		return script.Target.Display
	}
	return script.Target.VFBDisplay
}

// AcquireDisplayLockFor is the entry point for callers outside this package
// (the HTTP layer) that must take the lock BEFORE RunSteps runs — perform
// resolves (and may raise/focus) a window, and that must not happen while
// another process owns the pointer. It applies the same policy as RunSteps
// (pointerLockKey: no display, or a backend whose input never crosses the X
// pointer, means no lock) and returns (nil, nil) for "no lock required".
//
// The returned *DisplayLock is a RESOLVE-PHASE lock: it is handed to RunSteps via
// RunOptions.HeldDisplayLock so the run does not open the file a second time
// (flock conflicts across fds within one process), and RunSteps releases it as
// soon as the target is resolved — the leaf actions then take and drop the lock
// one action at a time. The caller's own deferred Release is idempotent, so it
// becomes a no-op when RunSteps already let go.
func AcquireDisplayLockFor(ctx context.Context, cfg *config.Config, backend, display string) (*DisplayLock, error) {
	key := pointerLockKey(backend, display)
	if key == "" {
		return nil, nil
	}
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	return acquireDisplayLock(done, key, pointerLockWait(cfg))
}

// pointerLockWait maps the config knob to a duration. The semantics of
// api_pointer_lock_wait_seconds, stated once here because the two zeros differ
// and only one of them is reachable: a plain int cannot tell "absent" from
// "zero", so 0 means UNSET (→ the default, DefaultPointerLockWait) and a
// negative value (-1) means "do not queue": the lock is tried exactly once and
// a held pointer is an immediate busy answer. There is NO "lock disabled"
// value — the knob sizes the QUEUE, it cannot switch the lock off; the lock is
// skipped only by the policy in pointerLockKey (no display, or a backend whose
// input never crosses the X pointer). A nil Config is the default.
func pointerLockWait(cfg *config.Config) time.Duration {
	wait := DefaultPointerLockWait
	switch {
	case cfg == nil || cfg.APIPointerLockWaitSeconds == 0:
		// unset (a plain int cannot tell "absent" from "zero")
	case cfg.APIPointerLockWaitSeconds < 0:
		wait = 0 // "do not queue": try once, answer busy
	default:
		wait = time.Duration(cfg.APIPointerLockWaitSeconds) * time.Second
	}
	if pointerLockWaitForTest > 0 && wait > pointerLockWaitForTest {
		wait = pointerLockWaitForTest
	}
	return wait
}

// runLockKey is the display the LEAF actions of one run serialise on, "" for "no
// lock". It is the same policy as acquireRunLock (pointerLockKey) so the two
// phases can never lock different displays, plus two callers' facts:
//
//   - a caller-passed HeldDisplayLock names the display itself (the HTTP layer
//     resolved it from the request, which may carry a display the script does
//     not); the leaves reuse that exact key rather than re-deriving it;
//   - TargetOverride means "" — a fake target injects nothing real, and the x11
//     key would fall back to the TEST RUNNER's $DISPLAY. The unexported
//     pointerLockKeyForTest is the one seam that overrides this, so the per-leaf
//     lock (and the forever-loop yield) stays testable without a screen;
//   - everything else is the policy in pointerLockKey.
func runLockKey(opts RunOptions) string {
	if opts.pointerLockKeyForTest != "" {
		return opts.pointerLockKeyForTest
	}
	if opts.HeldDisplayLock != nil {
		return opts.HeldDisplayLock.Display
	}
	if opts.TargetOverride != nil {
		return ""
	}
	return pointerLockKey(backendOf(opts.Script), scriptLockDisplay(opts.Script))
}

// withPointerLock takes the cross-process pointer lock for ONE LEAF action and
// returns the release that belongs to it. It is the whole per-action half of the
// design: the coarse lock is gone by the time the first step runs (run.go hands it
// back after openRunTarget), so without this the engine would inject with no lock
// at all; with it, a `forever: true` loop holds the display for the microseconds
// one click takes and yields it on every iteration.
//
// It is a NO-OP (never a second open()) when:
//
//   - the run already holds the pointer — ctx.pointerHeld is non-nil, meaning
//     this exact *DisplayLock object was taken for the resolve phase or handed
//     down by the caller. flock conflicts across file descriptors even inside
//     one process, so "held" must be checked on the object, never on the display
//     name; the resolve-phase lock is dropped before the first step precisely so
//     that this branch stops firing during execution;
//   - the run has no display to serialise on (headless, adb/wda/vnc, or a fake
//     target): runLockKey says "".
//
// A wait that expires is NOT a hang and NOT a script bug: it returns a
// *RunError{Code: CodePointerBusy} so the step — and with it the round — fails
// with the busy code, and the looping caller retries later. A cancelled run
// returns ErrAborted, which every abort path already understands.
func (ctx *ExecContext) withPointerLock() (func(), error) {
	if ctx.pointerHeld != nil || ctx.pointerKey == "" {
		return func() {}, nil
	}
	l, err := acquireDisplayLock(ctx.pointerDone, ctx.pointerKey, ctx.pointerWait)
	if err == nil {
		return l.release, nil
	}
	if errors.Is(err, errPointerLockAborted) {
		return func() {}, fmt.Errorf("%w (the wait for the pointer on %s was cut short: %v)", ErrAborted, ctx.pointerKey, err)
	}
	return func() {}, lockBusyRunError(err, nil, ctx.pointerWait)
}

// pointerBusyErr reports whether an error is "another automation owns the
// pointer", which is the one step failure that says something about the DISPLAY
// rather than about the script (the runaway guard's exemption, repeat.go).
func pointerBusyErr(err error) bool {
	re, ok := asRunError(err)
	return ok && re != nil && re.Code == CodePointerBusy
}

// acquireRunLock takes the pointer lock for the RESOLVE PHASE of one RunSteps
// call unless the policy says the run needs none. It returns (nil, nil) for "no
// lock required", which is a decision, not a failure:
//
//   - opts.HeldDisplayLock != nil: the caller (HTTP perform, a RunRepeated round)
//     already holds one and passed it down. Re-acquiring would collide with the
//     caller's own open file description — flock conflicts across fds within one
//     process — so this is the mandatory re-entrancy guard.
//   - runLockKey == "": no display to serialise. That covers a headless run, a
//     backend whose input never crosses the X pointer (pointerLockKey), and the
//     TargetOverride test seam — nothing is resolved there, and the x11 key would
//     fall back to the TEST RUNNER's $DISPLAY, which is exactly the hermeticity
//     hazard AGENTS.md describes. RunOptions.pointerLockKeyForTest is the one
//     seam that re-enables the key over a fake target, so a test can watch BOTH
//     phases (this acquisition and the per-leaf one) without a screen.
//
// The lock this returns is NOT held across the run: RunSteps releases it the
// moment the target is resolved and the leaf actions take (and drop) it one by
// one. See the header of this file for why per-round/per-run ownership is the
// forever-loop bug. The leaf half uses runLockKey, the same policy plus the
// test seam, so the two phases can never lock different displays.
func acquireRunLock(opts RunOptions, done <-chan struct{}) (*DisplayLock, error) {
	if opts.HeldDisplayLock != nil {
		return nil, nil
	}
	key := runLockKey(opts)
	if key == "" {
		return nil, nil
	}
	return acquireDisplayLock(done, key, pointerLockWait(opts.Config))
}

// acquireRoundLock is the same policy for one RunRepeated round: the loop takes
// the lock for its round's RESOLVE phase (it is handed down through
// RepeatOptions.heldLock, and RunSteps drops it once the target exists, after
// which the leaf actions re-take it per action). Taken AFTER the in-process gate,
// never before it — see the ordering note at the top of this file.
func acquireRoundLock(opts RepeatOptions, done <-chan struct{}) (*DisplayLock, error) {
	if opts.heldLock != nil || opts.TargetOverride != nil {
		return nil, nil
	}
	key := pointerLockKey(backendOf(opts.Script), scriptLockDisplay(opts.Script))
	if key == "" {
		return nil, nil
	}
	return acquireDisplayLock(done, key, pointerLockWait(opts.Config))
}

// lockBusyRunError turns an acquisition failure into the run error the callers
// report: busy → CodePointerBusy (HTTP 429 busy_timeout, the same code the
// in-process gate answers), cancellation → the token's abort code, anything else
// (the lock file could not be opened) fails CLOSED: no lock, no injection.
func lockBusyRunError(err error, token *RunToken, timeout time.Duration) *RunError {
	var held *PointerLockHeldError
	switch {
	case errors.As(err, &held):
		return newRunError(CodePointerBusy, "%v", held)
	case errors.Is(err, errPointerLockAborted):
		if token != nil {
			return &RunError{Code: abortCode(token), StepIndex: -1, Cause: abortCause(token, timeout)}
		}
		return newRunError(CodeAborted, "%v", err)
	default:
		return newRunError(CodeXError, "cannot take the pointer lock (failing closed, nothing was injected): %v", err)
	}
}
