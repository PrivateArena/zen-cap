package automation

import (
	"errors"
	"fmt"
	"time"

	"zen-cap/pkg/config"
	"zen-cap/pkg/target"
)

// errStopRequested marks a round that ended because the script itself said so (`action: stop`).
// It is a private sentinel, never returned to a caller: RunRepeated turns it into a clean nil.
// It exists because a bool cannot distinguish "this round happened to be clean" from "the script
// declared itself finished", and the first version of the loop conflated them — a bot whose last
// step says "done for today" restarted forever (measured: 50 rounds, all 50 reporting Stopped).
var errStopRequested = errors.New("the script ended itself with `action: stop`")

// RepeatOptions configures RunRepeated.
type RepeatOptions struct {
	Script    Script
	Config    *config.Config
	ScriptDir string

	// Once runs the script a single time and returns its result. This belongs to the
	// loop, not to its callers: a caller that wanted "once" and got "forever" is the
	// bug this field exists to prevent (and one caller did exactly that).
	Once bool

	// Timeout is the ceiling of ONE round (not of the whole bot). 0 means no ceiling.
	// A caller that validated and clamped a timeout must hand it here, or the clamp is
	// silently thrown away.
	Timeout time.Duration

	// StopOnError, SeedVars, SeedLastFound and StrictWindow carry the caller's intent
	// into every round instead of letting a loop quietly mean something else than the
	// same body with "loop" absent: variables dropped, a seeded match dropped, and a
	// selector that misses clicking the desktop instead of failing the round.
	// StopOnError is not defaulted: a YAML caller must pass true explicitly.
	StopOnError   bool
	SeedVars      map[string]interface{}
	SeedLastFound *FoundPoint
	StrictWindow  bool

	// WindowPolicy is the TRANSPORT's minimized-window rule, carried into every
	// round exactly like StrictWindow: the HTTP loop (api_run.go) passes
	// MappedOnly — a round that binds a minimized window clicks the root
	// coordinates where that window used to be — and the CLI (`automation-run`,
	// automation_run.go) passes AllowMinimized, where a script may name the
	// window it is about to restore and the operator sees the "(minimized)"
	// target line. The zero value is MappedOnly (the safe answer).
	WindowPolicy WindowPolicy

	// TargetOverride mirrors RunOptions.TargetOverride (test hook: run real steps
	// against a fake target, with no display).
	TargetOverride target.Target

	// Between is the pause before restarting a script that finished or failed.
	// RunRepeated floors it at minBetween: a forever bot whose round fails fast
	// must not hot-spin against X and the log (see RunRepeated). Negative values
	// are refused by the callers (CLI flag, HTTP `between`), not clamped silently.
	Between time.Duration

	// InstantFailLimit is the runaway guard's cap: how many consecutive rounds that
	// each fail within InstantRoundWindow of starting may stack up before the loop
	// ends itself with ErrRunaway instead of starting another round. 0 — the
	// default — means DefaultInstantFailLimit: the guard is ON for every restarting
	// run unless a caller says otherwise, because the failure it caps (a broken
	// step, a dead display) repeats identically forever, and the between-floor
	// turns that into a permanent slow flood of the log. A negative value disables
	// the guard: a caller that truly wants "forever, whatever happens" can ask.
	// A one-shot run (Once) is never guarded — there is no loop to end.
	InstantFailLimit int

	// Stop ends the loop: closed, the current round is cancelled and the round is
	// reported as stopped rather than failed. This is how `automation-run --loop`
	// reacts to Ctrl+C, and how POST /automation/run reacts to /automation/abort.
	Stop <-chan struct{}

	OnLog func(format string, args ...interface{})

	// OnRoundStart is called before each round, so a caller can time it and show
	// what the bot is doing right now (GET /automation/run reports the current
	// round and how long it has been running).
	OnRoundStart func(round int)

	// ActivateClicks raises and activates the run's window before the first click,
	// exactly as RunOptions.ActivateClicks does. The HTTP API sets it on both of its
	// paths, so a script does not behave differently depending on whether it was asked
	// to run once or forever.
	ActivateClicks bool

	// Gate, when set, is taken before each round and released after it. The HTTP API
	// passes its pointer gate: a background bot then queues for the mouse like any
	// other run instead of owning it for the whole shift, which would starve every
	// other caller. A gate failure ends the loop with that error.
	Gate func() (func(), error)

	// heldLock is the per-display pointer lock a round RESOLVES under. It is set
	// by RunRepeated itself (one flock per round, taken after that round's gate)
	// and carried into that round's RunSteps so RunSteps does not re-acquire — a
	// second open() of the same lock file conflicts with the round's own held
	// file description even inside one process (flock(2) is per-open-file-
	// description), so re-acquiring would be a self-deadlock until the wait
	// expired. RunSteps RELEASES it once the target exists; from the first leaf
	// action on the pointer is taken and dropped one action at a time
	// (withPointerLock, actions.go), which is what stops a `forever: true` step
	// from owning the display for the life of the process. Not a caller knob;
	// callers wanting "no lock" use TargetOverride or a display-less script.
	heldLock *DisplayLock

	// OnResult is called after every round with the full trace, so a caller that keeps
	// state (the HTTP run registry) sees each round. round is 1-based.
	OnResult func(round int, res *RunResult, runErr *RunError)
}

// minBetween is the floor RunRepeated enforces on RepeatOptions.Between. The
// failure it prevents is measured, not hypothetical: with `--between 0` and a step
// that fails instantly the CLI ran 986,117 rounds in 3 s (~277/s), hammering X and
// the log with a forever bot that ends every round in microseconds. 100 ms caps a
// fast-failing loop at 10 rounds/s — still brisk enough to catch a mirror that just
// came back, slow enough that a wrong selector cannot flood the session.
const minBetween = 100 * time.Millisecond

const (
	// DefaultInstantFailLimit is the cap used when RepeatOptions.InstantFailLimit
	// is 0. It is the single source for the number the CLI, the HTTP API and the
	// docs quote (TestDocsQuoteTheRunawayGuardNumbers pins the doc against it).
	DefaultInstantFailLimit = 5

	// InstantRoundWindow is the round length under which a failure counts toward
	// the runaway guard: too fast to have looked at the screen, so restarting it
	// cannot change the answer it got.
	InstantRoundWindow = time.Second
)

// ErrRunaway marks the error RunRepeated returns when the guard ends a loop. Every
// caller transports it its own way: the HTTP supervisor logs "Stopping run <id>: …"
// and files the run as failed, the CLI prints the sentence on the terminal.
var ErrRunaway = errors.New("runaway loop")

// nextInstantFails is the runaway guard's counter, split out so the exemption rule
// is testable without a display. It returns the new count of consecutive instant
// failures and whether the loop must stop now.
//
// A round that failed because the window is not there *yet* (window_not_found,
// window_gone) resets the count: that is the failure the loop exists to wait out —
// the scrcpy mirror that died mid-shift — and it fails in milliseconds. Counting it
// would kill the all-day wait-for-the-phone bot after a handful of misses, which the
// documented flagship script is exactly that bot. A round that could not get the
// POINTER (pointer_busy) resets it on the same argument: a busy display is a WAIT,
// not a broken script — the bot queued for the mouse like a well-behaved one, and
// the next round may find it free. Counting it would end an all-day `--loop` bot
// after DefaultInstantFailLimit rounds whenever the operator sizes
// api_pointer_lock_wait_seconds short (or sets -1 = do not queue): starvation
// mistaken for a runaway. Any *other* failure under the window counts: a broken
// step or a dead display will fail the same way every time, and the between-floor
// turns that into a permanent flood. A round that took its time tried something
// real; the next one may get further.
func nextInstantFails(prev int, runErr *RunError, took time.Duration, limit int, window time.Duration) (count int, stop bool) {
	switch {
	case runErr == nil:
		return 0, false
	case runErr.Code == CodeWindowMissing || runErr.Code == CodeWindowGone:
		return 0, false
	case runErr.Code == CodePointerBusy:
		// Waiting for the pointer IS the bot behaving correctly (see above).
		return 0, false
	case took < window:
		count = prev + 1
		return count, count >= limit
	default:
		return 0, false
	}
}

// runRound is the loop's call into runOnce, held as a variable so a test can hand
// the guard a round failure the fake target cannot produce: the exempt codes
// (window_not_found, window_gone) exist only on the OpenTarget/CheckWindowAlive
// path (target_open.go), which TargetOverride bypasses — without this seam the
// exemption could not be proven through RunRepeated headless. Production always
// runs runOnce.
var runRound func(opts RepeatOptions, round int) error = runOnce

// RunRepeated runs a script over and over until Stop is closed, which is the whole
// point: the failure it is designed for is "the window is not there yet". A scrcpy
// mirror that dies halfway through a shift must be picked up by the next round, not
// end the bot.
//
// `automation-run --loop` and `POST /automation/run {"loop":true}` both go through
// here, so the two cannot drift apart in restart timing or in what counts as "stop".
//
// Every round's outcome, including failures, is reported through OnResult: a failing
// round does not stop the loop, so there is no single error to return. It answers nil
// when Stop ended the loop, ErrRunaway-wrapped when the runaway guard ended it, and is
// otherwise infinite.
func RunRepeated(opts RepeatOptions) error {
	if opts.OnLog == nil {
		opts.OnLog = func(string, ...interface{}) {}
	}
	// The floor lives here, in the single restart path both callers share, so the
	// CLI and the HTTP API cannot drift into one hot-spinning and one not.
	if opts.Between < minBetween {
		opts.Between = minBetween
	}
	// The guard's cap is resolved once: 0 opts into the shared default, a negative
	// disables, a positive is the caller's own number.
	limit := opts.InstantFailLimit
	if limit == 0 {
		limit = DefaultInstantFailLimit
	}
	instantFails := 0
	for round := 1; ; round++ {
		// Checked *before* the round starts: a Stop that lands between two rounds must
		// not take the pointer and inject one more step.
		if stopped(opts.Stop) {
			return nil
		}
		// The order of the two waits is fixed and it is GATE FIRST, then the
		// cross-process flock — for the whole program. A leaf action takes the
		// flock while its run holds the gate (withPointerLock, actions.go), so a
		// path that owned the flock while queueing for the gate could be waiting
		// for the very run that is waiting for it: a cycle. Queueing first means
		// nobody holds the flock while waiting for the gate, so a lock waiter can
		// only ever be blocked by another PROCESS (a CLI bot, a second daemon),
		// which never queues on this gate — and that wait is bounded by
		// api_pointer_lock_wait_seconds. See the ordering note in display_lock.go.
		//
		// The lock itself is the round's RESOLVE-phase acquisition: it is handed
		// down to that round's RunSteps, which releases it as soon as the target
		// exists, after which each leaf action takes the pointer for itself. That
		// is what keeps a step that never returns (`forever: true` inside a step,
		// e.g. automations/Auto_Save_Shopee.yaml) from owning the display for the
		// life of the process — an all-day bot queues for the mouse between
		// actions instead of keeping it.
		//
		// A round that never got the pointer is a failed round, not a dead loop:
		// someone else is using the mouse. It is exempt from the runaway guard
		// outright (nextInstantFails): a starved round is the bot waiting its
		// turn, and with `api_pointer_lock_wait_seconds` short (or -1) it would
		// otherwise end a loop whose only crime is a busy display.
		roundStart := time.Now()
		roundOpts := opts
		var release func()
		if opts.Gate != nil {
			rel, err := opts.Gate()
			if err != nil {
				return err
			}
			release = rel
		}
		var dlock *DisplayLock
		var lockErr error
		if opts.heldLock == nil {
			var lerr error
			dlock, lerr = acquireRoundLock(opts, opts.Stop)
			if lerr != nil {
				// Report busy as a *RunError so the runaway guard below can read
				// its code, and cancellation as an abort like any other stop.
				lockErr = lockBusyRunError(lerr, nil, 0)
			}
			if dlock != nil {
				roundOpts.heldLock = dlock
			}
		}
		// A Stop that landed during the gate or the lock wait ends the loop like the
		// pre-round check above, before anything is injected.
		if stopped(opts.Stop) {
			if release != nil {
				release()
			}
			dlock.release()
			return nil
		}
		// Timed here, not from the OnRoundStart hook: the guard must not depend on a
		// caller hook another caller may not set, and this is the one instant where the
		// round error, the round duration and the loop's own lifetime all meet.
		// The gate and lock waits count (roundStart is before both): a round that
		// spent its time queueing behind the previous one is a round that took its
		// time, and a round that could not get the pointer is exempt anyway.
		err := func() error {
			if release != nil {
				defer release()
			}
			if dlock != nil {
				defer dlock.release()
			}
			if lockErr != nil {
				// The round could not get the pointer; it ran no steps.
				return lockErr
			}
			return runRound(roundOpts, round)
		}()

		if stopped(opts.Stop) {
			return nil
		}
		// The runaway guard lives here, inside the loop both transports share, so
		// `automation-run --loop` and an HTTP `loop:true` bot cannot drift apart and
		// neither counts the same round twice (this is the only counter).
		if limit > 0 && !opts.Once {
			var runErr *RunError
			errors.As(err, &runErr)
			var giveUp bool
			instantFails, giveUp = nextInstantFails(instantFails, runErr, time.Since(roundStart), limit, InstantRoundWindow)
			if giveUp {
				// Returned instead of starting another round, and deliberately *not*
				// logged as "restarting" below: this round is the last one. The text
				// keeps the words both transports and the tests quote ("failed within").
				return fmt.Errorf("%w: %d rounds in a row failed within %s of starting (last: %v): a round that fast never reached the display, so the next one would fail the same way",
					ErrRunaway, instantFails, InstantRoundWindow, err)
			}
		}
		// A script that stopped itself is done, in the loop sense: it asked to end, not to be
		// retried. Checked before Once so a one-shot run never sees the sentinel either.
		if errors.Is(err, errStopRequested) {
			return nil
		}
		if opts.Once {
			return err
		}
		if err != nil {
			// Worth one line in the log: without it a forever bot that fails every
			// round (typo in a template path) looks identical to one that succeeds.
			opts.OnLog("[Automation] round %d failed: %v (restarting)", round, err)
		}
		// Between is floored above, so every restart waits at least minBetween. A
		// nil Stop selects on a nil channel, which blocks forever — the semantics
		// wanted when there is nothing to wait for (the old chanOf wrapper existed
		// to say that; it was a no-op).
		timer := time.NewTimer(opts.Between)
		select {
		case <-timer.C:
		case <-opts.Stop:
			timer.Stop()
			return nil
		}
	}
}

// roundTokenName labels the run token of one round. A restarting run is
// `loop:<name>#<round>`; a ONE-SHOT run (RepeatOptions.Once, which is plain
// `automation-run` without --loop) is `run:<name>` — calling the single pass of
// a non-loop run "loop:name#1" put a token id on the abort endpoint that
// contradicted what the caller asked for.
func roundTokenName(opts RepeatOptions, round int) string {
	if opts.Once {
		return fmt.Sprintf("run:%s", opts.Script.Name)
	}
	return fmt.Sprintf("loop:%s#%d", opts.Script.Name, round)
}

// runOnce executes a single round: token, Stop bridge, the steps, the report.
func runOnce(opts RepeatOptions, round int) error {
	if opts.OnRoundStart != nil {
		opts.OnRoundStart(round)
	}
	token := NewRunToken(roundTokenName(opts, round))
	// Bridge Stop to the token, retiring the bridge when the round ends. Exactly one
	// party owns close(finished) — the caller, via the defer below — because closing
	// in both places double-closes and panics. The goroutine used to close it itself,
	// which nothing else ever did: every round that ended without an abort parked its
	// bridge goroutine (holding the whole RepeatOptions: Script, SeedVars) for the
	// life of the process — 299 leaked goroutines measured after 300 rounds. This is
	// the shape RunScript already gets right (engine.go).
	if opts.Stop != nil {
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			select {
			case <-opts.Stop:
				token.Cancel()
			case <-token.Done():
			case <-finished:
			}
		}()
	}

	res, runErr := RunSteps(RunOptions{
		Script:         opts.Script,
		Config:         opts.Config,
		ScriptDir:      opts.ScriptDir,
		Timeout:        opts.Timeout, // per round; the caller already applied its ceiling
		ActivateClicks: opts.ActivateClicks,
		StopOnError:    opts.StopOnError,
		SeedVars:       opts.SeedVars,
		SeedLastFound:  opts.SeedLastFound,
		StrictWindow:   opts.StrictWindow,
		// The transport's minimized-window rule, re-applied every round: this is
		// where an HTTP loop stays MappedOnly and the CLI loop keeps AllowMinimized
		// (see RepeatOptions.WindowPolicy).
		WindowPolicy:   opts.WindowPolicy,
		TargetOverride: opts.TargetOverride,
		// The round's RESOLVE-phase pointer lock (nil when the policy says none):
		// RunSteps must not open the file a second time while RunRepeated holds it
		// (see heldLock) — and it hands the lock back as soon as the target is
		// resolved, so a round that never returns cannot own the display.
		HeldDisplayLock: opts.heldLock,
		OnLog:           opts.OnLog,
		Token:           token,
	})
	if opts.OnResult != nil {
		opts.OnResult(round, res, runErr)
	}
	if runErr != nil {
		return runErr
	}
	// res.Stopped is set for a `stop` step (run.go); the run is clean, and the script's intent
	// is that nothing after it runs again — today or in a later round.
	if res != nil && res.Stopped {
		return errStopRequested
	}
	return nil
}

// stopped reports whether a Stop channel is closed (nil channel: never).
func stopped(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}
