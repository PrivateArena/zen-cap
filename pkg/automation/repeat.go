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

	// TargetOverride mirrors RunOptions.TargetOverride (test hook: run real steps
	// against a fake target, with no display).
	TargetOverride target.Target

	// Between is the pause before restarting a script that finished or failed.
	// RunRepeated floors it at minBetween: a forever bot whose round fails fast
	// must not hot-spin against X and the log (see RunRepeated). Negative values
	// are refused by the callers (CLI flag, HTTP `between`), not clamped silently.
	Between time.Duration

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
// when Stop ended the loop, and is otherwise infinite.
func RunRepeated(opts RepeatOptions) error {
	if opts.OnLog == nil {
		opts.OnLog = func(string, ...interface{}) {}
	}
	// The floor lives here, in the single restart path both callers share, so the
	// CLI and the HTTP API cannot drift into one hot-spinning and one not.
	if opts.Between < minBetween {
		opts.Between = minBetween
	}
	for round := 1; ; round++ {
		// Checked *before* the round starts: a Stop that lands between two rounds must
		// not take the pointer and inject one more step.
		if stopped(opts.Stop) {
			return nil
		}
		// The pointer is owned per round: a bot that queues like everyone else between
		// rounds leaves room for a human or an agent to drive the same screen.
		var release func()
		if opts.Gate != nil {
			rel, err := opts.Gate()
			if err != nil {
				return err
			}
			release = rel
		}
		err := func() error {
			if release != nil {
				defer release()
			}
			return runOnce(opts, round)
		}()

		if stopped(opts.Stop) {
			return nil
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
		TargetOverride: opts.TargetOverride,
		OnLog:          opts.OnLog,
		Token:          token,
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
