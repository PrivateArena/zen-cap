package automation

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"zen-cap/pkg/config"
	"zen-cap/pkg/target"
)

// This file is the single execution path shared by every caller: YAML scripts
// (RunScript, the Alt+a picker, `zen-cap run`) and the HTTP API
// (POST /automation/exec). Both funnel through RunSteps, so per-step results,
// abort handling, the watchdog and the panic release behave identically no
// matter who started the run — and so neither caller can accidentally bypass
// interpolation or control flow, which a direct ExecuteStep call would do.

// Error codes reported by RunError.Code. They map 1:1 onto the HTTP status
// codes documented in ZEN_CAP_SERVER_API.md; keep the two in sync.
const (
	CodeWindowGone    = "window_gone"
	CodeWindowMissing = "window_not_found"
	CodeAborted       = "aborted"
	CodeTimeout       = "timeout"
	CodeXError        = "x_error"
	CodeDanglingGoto  = "dangling_goto"
	CodeStepFailed    = "step_failed"
	CodeBadRequest    = "bad_request"
	// CodePointerBusy reports that another PROCESS holds the cross-display
	// pointer lock (display_lock.go) and the wait expired. It maps to the SAME
	// wire code the in-process gate answers (429 busy_timeout), so an agent gets
	// one machine-readable answer for "someone else has the pointer".
	CodePointerBusy = "pointer_busy"
)

// RunCodes lists every RunError.Code the engine can report. The HTTP layer's test
// iterates it, so adding a code without giving it a status in `runErrorToAPI` fails a
// test instead of surfacing as a wrong HTTP code for a caller that is guessing.
func RunCodes() []string {
	return []string{
		CodeWindowGone, CodeWindowMissing, CodeAborted, CodeTimeout,
		CodeXError, CodeDanglingGoto, CodeStepFailed, CodeBadRequest,
		CodePointerBusy,
	}
}

// Bounds on the bookkeeping of a single run. A `loop count: 1000000` is legal
// YAML and, post-watchdog, also bounded in time — but it must not be able to
// grow the result document without limit.
const (
	maxTrackedResults = 4096
	maxTrackedLogs    = 2048
	// maxTrackedBytes bounds the trace by BYTES next to the entry count, because
	// the count alone is not a bound when one entry can be megabytes: `screenshot
	// inline: true` puts the whole base64 PNG into StepResult.Data (up to
	// api_max_inline_bytes, default 8 MiB of file = 11.2 MB of base64), and 4096
	// such entries counted by maxTrackedResults would retain 45.8 GB — the AGENTS.md
	// incident shape, now reachable from a `loop` in YAML. 16 MiB keeps a couple of
	// inline frames (the documented one-shot `exec` + `inline` use still returns the
	// image). Only payloads bigger than maxTraceRefBytes are subject to the budget:
	// ordinary step data (coordinates, paths) always fits the trace, and the count
	// cap already bounds how many of them a run can keep.
	maxTrackedBytes = 16 << 20
	// maxTraceRefBytes bounds what a budgeted-out payload may still keep of its
	// small fields; a "reference" bigger than this is not a reference. It is also
	// the size above which a payload counts as "big" for the byte budget.
	maxTraceRefBytes = 8 << 10
)

// RunError is the typed failure of a run. StepIndex is -1 when the failure is
// not attributable to a particular step (target resolution, bad request).
type RunError struct {
	Code      string
	Message   string
	StepIndex int
	Cause     error
}

func (e *RunError) Error() string {
	switch {
	case e.Cause != nil && e.Message == "":
		// A typed wrapper must not pad the message of the step that failed —
		// RunScript re-wraps it into the text users see.
		return e.Cause.Error()
	case e.Cause != nil:
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	default:
		return e.Message
	}
}

func (e *RunError) Unwrap() error { return e.Cause }

func newRunError(code, format string, args ...interface{}) *RunError {
	return &RunError{Code: code, Message: fmt.Sprintf(format, args...), StepIndex: -1}
}

// RunToken is the cancellation handle of one in-flight run. Abort is closed at
// most once; every polling/waiting loop in the engine selects on it.
//
// The channel is a public field because ExecContext.AbortChan is exactly that
// channel — the engine keeps its historical non-nil-channel contract.
type RunToken struct {
	ID        string
	Abort     chan struct{}
	StartedAt time.Time

	cancelOnce sync.Once
	mu         sync.Mutex
	reason     string
}

// NewRunToken builds a token with the given id ("" is legal but then the
// registry cannot address this run by id).
func NewRunToken(id string) *RunToken {
	return &RunToken{ID: id, Abort: make(chan struct{}), StartedAt: time.Now()}
}

// Cancel requests cancellation on behalf of a caller (the HTTP abort route).
func (t *RunToken) Cancel() { t.cancelWith(CodeAborted) }

// CancelWith records why the run is being cut short, so RunSteps can tell an
// agent "your watchdog fired" from "someone pressed abort".
func (t *RunToken) CancelWith(reason string) { t.cancelWith(reason) }

func (t *RunToken) cancelWith(reason string) {
	t.cancelOnce.Do(func() {
		t.mu.Lock()
		t.reason = reason
		t.mu.Unlock()
		close(t.Abort)
	})
}

// Done lets a caller wait for cancellation without touching the channel.
func (t *RunToken) Done() <-chan struct{} { return t.Abort }

// Reason returns CodeAborted / CodeTimeout / "" (not cancelled).
func (t *RunToken) Reason() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reason
}

// RunRegistry is the set of in-flight runs, so POST /automation/abort can name
// what it cancelled and GET /automation/state can report it.
type RunRegistry struct {
	mu     sync.Mutex
	runs   map[string]*RunToken
	seq    int
	prefix string
}

func NewRunRegistry() *RunRegistry {
	return &RunRegistry{runs: make(map[string]*RunToken)}
}

// Register adds a token, filling in a process-unique id when it has none.
// idPrefix keeps ids unique across *processes*: two daemons on one machine (a developer's
// own service plus a test service on another port — a normal setup) each started counting
// at r1, so a client that held on to an old id could abort an unrelated run. A per-registry
// nonce costs nothing but a few characters.
func (r *RunRegistry) idPrefix() string {
	if r.prefix == "" {
		var b [2]byte
		if _, err := rand.Read(b[:]); err == nil {
			r.prefix = fmt.Sprintf("r%02x%02x-", b[0], b[1])
		} else {
			r.prefix = "r"
		}
	}
	return r.prefix
}

func (r *RunRegistry) Register(t *RunToken) {
	if t == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runs == nil {
		r.runs = make(map[string]*RunToken)
	}
	if t.ID == "" {
		r.seq++
		t.ID = r.idPrefix() + strconv.Itoa(r.seq)
	}
	r.runs[t.ID] = t
}

func (r *RunRegistry) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runs, id)
}

// AbortAll cancels every in-flight run and returns the ids it cancelled. A run
// that finished between listing and cancelling is still reported: the caller
// asked for it to stop, and it is stopped either way.
func (r *RunRegistry) AbortAll() []string {
	r.mu.Lock()
	tokens := make([]*RunToken, 0, len(r.runs))
	for _, t := range r.runs {
		tokens = append(tokens, t)
	}
	r.mu.Unlock()

	ids := make([]string, 0, len(tokens))
	for _, t := range tokens {
		t.Cancel()
		ids = append(ids, t.ID)
	}
	return ids
}

// Abort cancels one run by id and reports whether that id was known. An agent that
// started a run and wants only *its own* run stopped — while another one keeps
// clicking — uses this instead of AbortAll.
func (r *RunRegistry) Abort(id string) bool {
	r.mu.Lock()
	t := r.runs[id]
	r.mu.Unlock()
	if t == nil {
		return false
	}
	t.Cancel()
	return true
}

// Active lists the ids of the runs currently executing.
func (r *RunRegistry) Active() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]string, 0, len(r.runs))
	for id := range r.runs {
		ids = append(ids, id)
	}
	return ids
}

// RunOptions is everything RunSteps needs. It is the union of what a Script
// carries and what an HTTP request carries; the HTTP layer builds it directly.
type RunOptions struct {
	Script    Script
	Config    *config.Config
	ScriptDir string

	// WindowID is a pre-resolved client window id, for callers that selected the
	// window themselves (the HTTP API resolves and activates before starting the
	// run, so the run and the response agree on one id). It takes precedence over
	// Script.Window, and 0 means "screen".
	WindowID uint32

	// SeedVars pre-populates the variable table. HTTP requests are stateless,
	// so an agent threads state by sending back the `variables` of the previous
	// response here.
	SeedVars map[string]interface{}

	// Timeout is the hard ceiling of the whole run, enforced by a watchdog that
	// cancels the token. 0 means no ceiling (what a YAML script gets today).
	Timeout time.Duration

	// SeedLastFound pre-loads the position of the last image/text match, which is
	// what a bare `click: {-1,-1}` uses. HTTP requests are stateless, so an agent
	// that found something in request 1 and wants to click it in request 2 sends
	// the coordinates back through this field instead of repeating the search.
	// Nil means "nothing has matched yet", which is different from (0,0).
	SeedLastFound *FoundPoint

	// StopOnError aborts the run at the first failing step. RunScript always
	// sets it (that is historical YAML behaviour); HTTP callers may ask to keep
	// going and read the per-step errors.
	StopOnError bool

	OnLog func(format string, args ...interface{})

	// ActivateClicks raises and activates the run's window before the first click
	// (see ExecContext.activateClicks). The HTTP API sets it; YAML callers do not,
	// so a focusless script written before this existed still never touches focus.
	ActivateClicks bool

	Token *RunToken

	// StrictWindow makes a window selector that matches nothing an error instead of a
	// fall back to absolute screen coordinates. The HTTP API sets it: a stale or typo'd
	// selector must fail the run rather than click whatever is under the pointer.
	// It says NOTHING about minimized windows — that is WindowPolicy below; the two
	// axes are independent (a strict run may bind a minimized window only if its
	// policy allows it, and the HTTP transports set both fields deliberately).
	StrictWindow bool

	// WindowPolicy decides whether a by-title/class selector that finds no mapped
	// match may fall back to a minimized (unmapped) window. It is set by the
	// TRANSPORT, never derived from another field: every HTTP path (exec, one-shot
	// run, a looping round) passes MappedOnly, and the CLI/YAML paths (RunScript,
	// the picker, `automation-run`) pass AllowMinimized. The zero value is
	// MappedOnly — deliberately the SAFE answer, so a future caller that forgets
	// this field gets the strict rule and a minimized binding is impossible by
	// accident, never a surprise leniency.
	WindowPolicy WindowPolicy

	// TargetOverride short-circuits OpenTarget. Tests use it to run a real
	// step sequence against a fake target; nothing else should need it.
	TargetOverride target.Target

	// HeldDisplayLock is a cross-process pointer lock the caller has ALREADY taken
	// for this run (HTTP perform takes it before the pre-gate window lookup; a
	// RunRepeated round takes it after its per-round gate). flock conflicts
	// across open file descriptions — even within one process — so RunSteps must
	// not re-open what the caller handed down; it uses it for the RESOLVE phase
	// and releases it once the target exists (Release is idempotent, so the
	// caller's own deferred Release then does nothing), after which every leaf
	// action takes the lock again for itself. Nil means "nobody holds one yet":
	// RunSteps takes (and releases) its own, subject to the policy in
	// display_lock.go.
	HeldDisplayLock *DisplayLock

	// pointerLockKeyForTest forces the display the run serialises on even though
	// TargetOverride would exempt it. Test-only (unexported, and no production
	// caller may set it): the forever-loop yield test must watch the real
	// per-leaf lock, and the alternative to the fake target is a live X display,
	// which a test must never touch (AGENTS.md).
	pointerLockKeyForTest string
}

// FoundPoint is a position in the coordinate space of the run's target, used only
// to carry a previous match into a new run (RunOptions.SeedLastFound).
type FoundPoint struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// StepResult is the outcome of one executed step, in order, including nested
// steps of loops and conditionals — an agent debugging a UI wants to see the
// whole trace, not just the top level.
type StepResult struct {
	Index     int             `json:"index"`
	Action    string          `json:"action"`
	OK        bool            `json:"ok"`
	Error     string          `json:"error,omitempty"`
	ElapsedMS int64           `json:"elapsed_ms"`
	X         int             `json:"x,omitempty"`
	Y         int             `json:"y,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// ScreenSize renders as the two-element array [width, height].
type ScreenSize struct {
	W int
	H int
}

func (s ScreenSize) MarshalJSON() ([]byte, error) {
	return []byte("[" + strconv.Itoa(s.W) + "," + strconv.Itoa(s.H) + "]"), nil
}

func (s *ScreenSize) UnmarshalJSON(b []byte) error {
	var pair []int
	if err := json.Unmarshal(b, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("screen must be [width, height], got %s", b)
	}
	s.W, s.H = pair[0], pair[1]
	return nil
}

// RunResult is the full report of one run.
type RunResult struct {
	RunID     string `json:"run_id"`
	OK        bool   `json:"ok"`
	Stopped   bool   `json:"stopped,omitempty"`
	StoppedAt int    `json:"stopped_at,omitempty"`

	WindowID    uint32     `json:"window_id"`
	WindowTitle string     `json:"window_title"`
	WindowClass string     `json:"window_class"`
	Geometry    WindowGeom `json:"geometry"`
	Screen      ScreenSize `json:"screen"`

	Steps     []StepResult           `json:"steps"`
	Variables map[string]interface{} `json:"variables,omitempty"`
	Log       []string               `json:"log,omitempty"`

	// StepsTruncated/LogTruncated say the trace hit maxTrackedResults/Logs.
	// Without them a runaway `loop` would look like a successful short script.
	StepsTruncated bool `json:"steps_truncated,omitempty"`
	LogTruncated   bool `json:"log_truncated,omitempty"`
}

// RunSteps executes opts and reports every step. It owns the target lifecycle
// (OpenTarget … Close) and never leaves a pointer button held: a run that ends
// in an error, a timeout or an abort force-releases the buttons of a backend
// that can do it (target.PanicReleaser).
//
// res is returned even when runErr is non-nil, so a caller can show the agent
// how far the run got and what it matched before it failed.
func RunSteps(opts RunOptions) (*RunResult, *RunError) {
	cfg := opts.Config
	token := opts.Token
	if token == nil {
		token = NewRunToken("")
	}

	// An aborted-before-start run must not open an X connection at all.
	res := &RunResult{RunID: token.ID, Variables: map[string]interface{}{}}
	select {
	case <-token.Done():
		return res, &RunError{Code: abortCode(token), StepIndex: -1, Cause: abortCause(token, opts.Timeout)}
	default:
	}

	// One log sink for the whole run: it feeds the caller's callback, the
	// target-resolution chatter inside OpenTarget, and the response's `log`.
	tracker := &stepTracker{}
	logf := func(format string, args ...interface{}) {
		line := fmt.Sprintf(format, args...)
		tracker.appendLog(line)
		if opts.OnLog != nil {
			opts.OnLog("%s", line)
		}
	}

	// Cross-process pointer lock, for the RESOLVE PHASE ONLY. What it has to cover
	// is the part where a race is possible against another process: the window
	// lookup/activation the HTTP caller already did, and openRunTarget binding
	// (and liveness-checking) the window this run addresses. It is released the
	// moment the target exists — see the hand-over below — NOT held across the
	// steps: a lock owned for the whole run is the bug that let a `forever: true`
	// step keep the display for the life of the process, because such a round
	// never returns and "release at the end of the round" then means "never".
	// From the first step on, ExecContext.withPointerLock takes and drops the lock
	// per LEAF action, which is what keeps an all-day bot queuing for the mouse
	// instead of owning it. A window that moves or dies in between the resolve and
	// a later action is not a lost assumption: openRunTarget re-checks the live
	// window (CheckWindowAlive, target_open.go) and every leaf re-takes the
	// pointer before it injects.
	//
	// The two locks are different tools and both stay: the in-process gate
	// (automationAPI.gate) queues HTTP callers inside ONE daemon; this flock
	// serialises whole processes — a CLI bot, a second daemon, a live test — on one
	// display. Skipped by policy when the caller already holds one, when nothing
	// real is injected, or when there is no shared X pointer (see acquireRunLock /
	// pointerLockKey).
	dlock, lockErr := acquireRunLock(opts, token.Done())
	if lockErr != nil {
		busyErr := lockBusyRunError(lockErr, token, opts.Timeout)
		logf("[Automation] Run %s failed before the first step: %v", token.ID, busyErr)
		res.OK = false
		res.Log = tracker.logs
		return res, busyErr
	}
	// What the RESOLVE phase runs under: the lock this call took, or the one the
	// caller handed down (acquireRunLock returns nil in that case — re-opening the
	// file would block on the caller's own descriptor).
	resolveLock := dlock
	if resolveLock == nil {
		resolveLock = opts.HeldDisplayLock
	}
	if resolveLock != nil {
		// Safety net for the early returns below. DisplayLock.release is a
		// sync.Once, so this and the explicit hand-over after resolution cannot
		// double-fire, and a caller who handed the lock down (and defers Release
		// on it) is likewise unaffected.
		defer resolveLock.release()
	}

	tgt, winID, runErr := openRunTarget(opts, token, logf)
	if runErr != nil {
		// A run that dies before the engine starts must still say why: this line is
		// what `lines`/`last_log` of a background run carry for exactly the failures
		// people debug (no display, no window, dead target) — without it they are
		// empty for every failure that never reached a step.
		logf("[Automation] Run %s failed before the first step: %v", token.ID, runErr)
		// Still hand back the (empty) envelope: a caller reading .ok/.steps must get
		// a well-formed answer even when the window was already gone — and the log
		// so far, which is where the reason lives.
		res.OK = false
		res.Log = tracker.logs
		return res, runErr
	}
	defer func() { _ = tgt.Close() }()

	// Watchdog: the hard ceiling. Cancelling the token is the same mechanism a
	// user abort uses, so no step has to know about timeouts specifically. Stopped
	// once, by the defer below: a second explicit Stop (the old code had both) is
	// noise — the timer is single-shot and the defer already covers the panics.
	var watchdog *time.Timer
	if opts.Timeout > 0 {
		watchdog = time.AfterFunc(opts.Timeout, func() { token.CancelWith(CodeTimeout) })
		defer watchdog.Stop()
	}

	// A seeded match belongs to the coordinate space of the run that produced it.
	// A stale point from a bigger window would click outside a smaller one (or
	// past the capture entirely, which the input layer clamps or loses), so the
	// point is clamped into the space THIS run addresses — and the clamp is
	// logged, because a click that moved is exactly what the reader must see.
	sx, sy := seedX(opts.SeedLastFound), seedY(opts.SeedLastFound)
	if opts.SeedLastFound != nil {
		if w, h := tgt.ScreenSize(); w > 0 && h > 0 {
			if cx, cy := clampPoint(sx, sy, w, h); cx != sx || cy != sy {
				logf("[Automation] Seeded last-found point (%d,%d) is outside the %dx%d target; clicking (%d,%d) instead", sx, sy, w, h, cx, cy)
				sx, sy = cx, cy
			}
		}
	}

	vars := make(map[string]interface{}, len(opts.SeedVars)+8)
	for k, v := range opts.SeedVars {
		vars[k] = v
	}

	ctx := &ExecContext{
		runTimeout:     opts.Timeout,
		Backend:        backendOf(opts.Script),
		LastFoundX:     sx,
		LastFoundY:     sy,
		hasFound:       opts.SeedLastFound != nil,
		Target:         tgt,
		AbortChan:      token.Abort,
		Logger:         logf,
		ScriptDir:      opts.ScriptDir,
		Config:         cfg,
		Variables:      vars,
		Functions:      opts.Script.Functions,
		RunWindow:      opts.Script.Window,
		tracker:        tracker,
		stopOnError:    opts.StopOnError,
		activateClicks: opts.ActivateClicks,
		// The pointer-lock state of the LEAF actions: which display they queue on
		// (runLockKey: the same policy as the resolve phase, "" for no lock), how
		// long each one may wait, and the channel that cancels the wait. While the
		// resolve lock is still held, pointerHeld IS that lock, and withPointerLock
		// refuses to open the file a second time for it — flock conflicts across
		// fds even inside one process, so a double open waits for its own holder.
		pointerKey:  runLockKey(opts),
		pointerWait: pointerLockWait(cfg),
		pointerDone: token.Done(),
		pointerHeld: resolveLock,
	}

	// HAND-OVER: the target is resolved, so the coarse lock has done its job. Drop
	// it here (idempotent: the defer above and a caller's own Release become
	// no-ops — including a caller-passed HeldDisplayLock, which is a RESOLVE-phase
	// lock by contract) and let the leaf actions take it one action at a time.
	// This is the line that keeps a `forever: true` step from owning the display
	// for the whole life of the process; see display_lock.go.
	resolveLock.release()
	ctx.pointerHeld = nil

	ctx.logf("[Automation] Starting run %s: %q (%d steps)", token.ID, opts.Script.Name, len(opts.Script.Steps))
	runErr = executeRun(ctx, opts.Script.Steps, res, token)

	// Coordinate space of the report: for a window-scoped run the geometry and
	// the screenshot both address the CLIENT area (Phase 0 F1); Screen is the
	// size of the captured image.
	res.RunID = token.ID
	res.OK = runErr == nil
	if runErr != nil && runErr.StepIndex >= 0 {
		// stopped_at is where execution halted, whether that was a `stop`, a
		// failure that stopped the run, or the watchdog.
		res.StoppedAt = runErr.StepIndex
	}
	res.Steps = tracker.results
	res.StepsTruncated = tracker.resultsTruncated
	res.Log = tracker.logs
	res.LogTruncated = tracker.logsTruncated
	res.Variables = vars
	fillWindowReport(res, tgt, winID)

	if runErr != nil && InjectsInput(opts.Script.Steps) {
		// A step that injects pointer input can have died between a press and its
		// release, leaving the desktop acting as if the mouse were held. The release
		// is scoped to runs that *could* have pressed something: doing it for a
		// read-only batch would cancel a drag the human is performing right now.
		if ReleaseButtons(tgt) {
			// Note that ReleaseButtons reports "a release ran", not "a button was
			// stuck": the releases are fired blind. Say exactly that.
			ctx.logf("[Automation] Pointer buttons force-released (safety net)")
		}
	}

	// Report the terminal reason: a watchdog cancellation is a timeout, a
	// registry/HTTP cancellation is an abort.
	if runErr != nil && runErr.Code == CodeAborted {
		if r := token.Reason(); r != "" {
			runErr.Code = r
		}
	}
	return res, runErr
}

// backendOf names the script's target type; an omitted `target:` block is the
// default x11 backend (see TargetSpecFromScript).
//
// It returns the CANONICAL name: every alias ("local", "android", "scrcpy",
// "ios", "xvfb", "virtualdisplay") is mapped through target.NormalizeType here,
// because this function feeds the pointer-lock key (pointerLockKey) and the
// run's error vocabulary — a comparison that only knew "x11"/"vfb" let an alias
// spelling escape the lock of the display its input moves. An unknown type is
// returned verbatim so the caller's message can quote what the user typed;
// target.New refuses it later either way.
func backendOf(script Script) string {
	if script.Target == nil || script.Target.Type == "" {
		return "x11"
	}
	if canon, err := target.NormalizeType(script.Target.Type); err == nil {
		return canon
	}
	return script.Target.Type
}

// openRunTarget resolves the target for a run: the test seam first, then
// OpenTarget on the script's own target/window configuration.
func openRunTarget(opts RunOptions, token *RunToken, logf func(string, ...interface{})) (target.Target, uint32, *RunError) {
	if opts.TargetOverride != nil {
		return opts.TargetOverride, 0, nil
	}
	spec := TargetSpecFromScript(opts.Script, opts.Config)
	spec.Logf = logf
	// The LAST line before an allocation: the bounds that AGENTS.md demands
	// (a 99999 px Xvfb framebuffer, a scale that resamples every capture) are
	// refused here for EVERY run path — HTTP resolve validated its request
	// already, the CLI validates via ValidateScript, but the picker (and any
	// future caller) converges right here, in front of target.New. Same shared
	// automation.ValidateTargetBounds the HTTP 400 wraps — one implementation,
	// no drift.
	if opts.Script.Target != nil {
		if err := ValidateTargetBounds(*opts.Script.Target); err != nil {
			return nil, 0, newRunError(CodeBadRequest, "target: %v", err)
		}
	}
	// The POLICY is the transport's decision, carried on RunOptions and never
	// derived from StrictWindow (deriving it was the bug that let an HTTP exec of
	// a script bind a minimized window: perform does not set StrictWindow, so the
	// script's AllowMinimized default survived into a run an agent started).
	// StrictWindow keeps its own job: a selector that resolves to NOTHING must
	// fail the run instead of falling back to absolute screen coordinates.
	spec.WindowPolicy = opts.WindowPolicy
	if opts.StrictWindow {
		spec.AllowUnresolved = false
	}
	// The HTTP layer names the window explicitly; a YAML script names it by
	// title/class and lets OpenTarget resolve it.
	if opts.WindowID != 0 {
		spec.WindowID = opts.WindowID
		spec.Window = nil
		spec.AllowUnresolved = false
	}
	tgt, winID, err := OpenTarget(spec)
	if err != nil {
		if re, ok := asRunError(err); ok {
			return nil, 0, re
		}
		return nil, 0, &RunError{Code: CodeXError, Message: "failed to create automation target", Cause: err}
	}
	return tgt, winID, nil
}

// executeRun drives the top-level list and turns the engine's control-flow
// errors into typed run outcomes.
func executeRun(ctx *ExecContext, steps []Step, res *RunResult, token *RunToken) *RunError {
	err := executeStepList(steps, ctx)
	if err == nil {
		// With stop_on_error false the walk finishes, but a step that failed is
		// still a failed run: ok=false, and the first failure is the summary.
		return summariseFailures(ctx)
	}

	switch e := err.(type) {
	case StopError:
		// `action: stop` is a normal, successful end of a script.
		ctx.logf("[Automation] Script execution stopped: %v", e)
		res.Stopped = true
		res.StoppedAt = ctx.lastIndex
		return nil
	case GotoError:
		// A jump out of the top-level list can never be satisfied; treating it
		// as success would silently truncate the script.
		return &RunError{Code: CodeDanglingGoto, Message: fmt.Sprintf("goto target %q not found in the current step list", e.Target), StepIndex: ctx.lastIndex, Cause: err}
	}

	if isAbortErr(err) {
		return &RunError{Code: abortCode(token), StepIndex: ctx.lastIndex, Cause: abortCause(token, ctx.runTimeout)}
	}
	// A leaf action that could not get the pointer keeps its OWN code. Reporting
	// it as step_failed would tell the loop's runaway guard (repeat.go) "this
	// script is broken" when the truth is "someone else is using the mouse", and
	// an all-day bot would be ended for being polite on a busy display.
	if busy, ok := asRunError(err); ok && busy.Code == CodePointerBusy {
		// The cause carries the message ("another automation holds the pointer on
		// :55; waited 30s …"), so the code is the only thing added here.
		return &RunError{Code: CodePointerBusy, StepIndex: ctx.lastIndex, Cause: err}
	}
	return &RunError{Code: CodeStepFailed, StepIndex: ctx.lastIndex, Cause: err}
}

// summariseFailures turns "the walk completed but some steps failed" into the
// same typed error shape as an early stop, so `ok` never lies to the caller.
func summariseFailures(ctx *ExecContext) *RunError {
	if ctx.tracker == nil {
		return nil
	}
	failed, first := 0, -1
	var cause *StepResult
	for i := range ctx.tracker.results {
		if ctx.tracker.results[i].OK {
			continue
		}
		failed++
		if first == -1 {
			first = i
			cause = &ctx.tracker.results[i]
		}
	}
	if failed == 0 {
		return nil
	}
	if first == -1 {
		first = ctx.lastIndex
	}
	return &RunError{
		Code:      CodeStepFailed,
		Message:   fmt.Sprintf("%d of %d step(s) failed", failed, len(ctx.tracker.results)),
		StepIndex: first,
		Cause:     stepErr{cause},
	}
}

// stepErr adapts a recorded step failure to error, so RunError.Cause carries the
// original text without pretending to be a richer error type.
type stepErr struct{ res *StepResult }

func (e stepErr) Error() string {
	if e.res == nil {
		return "step failed"
	}
	return e.res.Error
}

// abortCode reports why a cancelled run stopped: the watchdog's timeout is not a
// user abort, and reporting "aborted by user" for a ceiling the caller itself set
// sends an agent looking for a phantom.
// seedX/seedY read the optional seeded match position (RunOptions.SeedLastFound);
// a nil seed means "nothing has matched yet" and contributes (0,0) only because
// hasFound gates its use.
func seedX(p *FoundPoint) int {
	if p == nil {
		return 0
	}
	return p.X
}

func seedY(p *FoundPoint) int {
	if p == nil {
		return 0
	}
	return p.Y
}

// clampPoint pulls a point into the [0,w-1]x[0,h-1] coordinate space of a target,
// which is what RunSteps does to a seeded last-found point (a stale match from a
// bigger window must not click outside a smaller one).
func clampPoint(x, y, w, h int) (int, int) {
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if w > 0 && x >= w {
		x = w - 1
	}
	if h > 0 && y >= h {
		y = h - 1
	}
	return x, y
}

// abortCode reports why a cancelled run stopped: the watchdog's timeout is not a
// user abort, and reporting "aborted by user" for a ceiling the caller itself set
// sends an agent looking for a phantom.
func abortCode(token *RunToken) string {
	if token != nil {
		if r := token.Reason(); r != "" {
			return r
		}
	}
	return CodeAborted
}

// abortCause renders the same distinction in the message text.
func abortCause(token *RunToken, timeout time.Duration) error {
	if token != nil && token.Reason() == CodeTimeout {
		if timeout > 0 {
			return fmt.Errorf("run exceeded its %s ceiling", timeout)
		}
		return fmt.Errorf("run timed out")
	}
	return ErrAborted
}

func isAbortErr(err error) bool {
	return errors.Is(err, ErrAborted)
}

// asRunError unwraps a *RunError from an error chain.
func asRunError(err error) (*RunError, bool) {
	for err != nil {
		if re, ok := err.(*RunError); ok {
			return re, true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil, false
		}
		err = u.Unwrap()
	}
	return nil, false
}

// fillWindowReport records what the run actually addressed, so an agent can
// detect a recycled window id (the id it sent now belongs to something else).
func fillWindowReport(res *RunResult, tgt target.Target, winID uint32) {
	res.Screen.W, res.Screen.H = tgt.ScreenSize()
	res.WindowID = winID

	switch t := tgt.(type) {
	case *target.X11Target:
		if t.WinID() != 0 {
			res.WindowID = t.WinID()
		}
		info, err := DescribeWindow(t.XUtil(), res.WindowID)
		if err != nil {
			return
		}
		res.WindowTitle, res.WindowClass = info.Title, info.Class
		res.Geometry = info.Geometry
	case *target.VFBTarget:
		if x11 := t.X11(); x11 != nil {
			info, err := DescribeWindow(x11.XUtil(), res.WindowID)
			if err == nil {
				res.WindowTitle, res.WindowClass = info.Title, info.Class
				res.Geometry = info.Geometry
			}
		}
	}
}

// stepTracker accumulates the per-step trace of one run. Only the executor
// goroutine touches it, so it needs no lock.
type stepTracker struct {
	results          []StepResult
	logs             []string
	Seq              int
	dataBytes        int
	resultsTruncated bool
	logsTruncated    bool
}

func (s *stepTracker) appendResult(r StepResult) {
	if len(s.results) >= maxTrackedResults {
		s.resultsTruncated = true
		return
	}
	if len(r.Data) > maxTraceRefBytes && s.dataBytes+len(r.Data) > maxTrackedBytes {
		// A big payload no longer fits the run's byte budget. The trace keeps a
		// bounded reference; the bytes stay on the returned step data
		// (ctx.LastResult), which the next step overwrites — the file on disk is
		// the durable copy. Without this, N `screenshot inline: true` steps in a
		// `loop` accumulate unbounded memory inside one retained RunResult.
		r.Data = traceByteRef(r.Data)
	}
	s.dataBytes += len(r.Data)
	s.results = append(s.results, r)
}

// traceByteRef renders what the trace keeps of an over-budget step payload: the
// one field the engine puts megabytes into ("base64") is replaced by its size, so
// a reader still sees the step ran, where its file is, and that the image was
// dropped for budget reasons rather than never inlined. A payload that is not a
// JSON object, or that stays oversized without the image, collapses to just its
// size — a reference must itself be small (maxTraceRefBytes).
func traceByteRef(data json.RawMessage) json.RawMessage {
	sizeOnly := json.RawMessage(fmt.Sprintf(`{"data_dropped_bytes":%d}`, len(data)))
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return sizeOnly
	}
	dropped := 0
	if b, ok := fields["base64"]; ok {
		dropped = len(b)
		delete(fields, "base64")
	}
	if dropped == 0 {
		// Nothing recognisably big to strip: keep only the shape's size, since
		// whatever made this payload big is still in there.
		return sizeOnly
	}
	fields["data_dropped_bytes"] = json.RawMessage(strconv.Itoa(dropped))
	b, err := json.Marshal(fields)
	if err != nil || len(b) > maxTraceRefBytes {
		return sizeOnly
	}
	return b
}

func (s *stepTracker) appendLog(line string) {
	if len(s.logs) >= maxTrackedLogs {
		s.logsTruncated = true
		return
	}
	s.logs = append(s.logs, line)
}
