package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"zen-cap/pkg/automation"
)

// Background runs: the asynchronous half of POST /automation/run.
//
// Why this exists: /automation/exec is blocking and capped (api_max_run_duration_seconds),
// which is right for "click this and tell me what happened" and wrong for the other
// half of automation work — a bot that waits for a phone window and claims a reward all
// day. Before this, the only way to start such a script was the CLI, so an agent could
// not run, watch, or stop the very thing it was debugging.
//
// The run itself is the *same* code as the other two transports: resolve() and
// perform() for a single pass (identical to exec), automation.RunRepeated for a
// restarting one (identical to `automation-run --loop`).
const (
	maxBackgroundRuns   = 8                      // concurrent bots on one display is a fight
	retainedFinishedRun = 30 * time.Minute       // how long a finished run stays readable
	defaultRunLogKeep   = 4000                   // lines kept per run
	backgroundGateWait  = 30 * time.Second       // how long a bot queues for the pointer
	runLogFlushInterval = 150 * time.Millisecond // SSE poll interval

	// maxFinishedRetained bounds the table independently of the retention window.
	// Time alone is not a bound: an agent that starts many short runs inside 30
	// minutes keeps every trace (up to 4000 log lines each) until one of them ages
	// out. 32 is four turns of the eight live slots: generous history for "what did
	// this bot just do", and a hard ceiling on what the table can hold.
	maxFinishedRetained = 32

	// statusWriteMargin is the room a waiting status response keeps after its wait
	// ends: the handler still has to render and write the answer, and a response that
	// dies in the kernel buffer is an EOF to a client that did nothing wrong. This is
	// what `wait` is capped against, together with the server's write deadline
	// (apiWriteTimeout, api.go).
	statusWriteMargin = 15 * time.Second

	// streamWriteWindow is how far ahead an SSE stream re-arms its write deadline on
	// every tick. The server-wide WriteTimeout is sized for the longest *blocking*
	// request, not for a bot that may run all day; a per-tick window keeps the stream
	// alive while the reader keeps reading, and still ends it when a client stops
	// draining the connection.
	streamWriteWindow = 60 * time.Second

	// maxStatusWaitCap is the absolute ceiling on `wait`, whatever the server's write
	// deadline allows: a blocking GET longer than this is a subscription, and
	// `stream=1` is the form built for subscriptions.
	maxStatusWaitCap = 5 * time.Minute

	// instantRound is a round that ended in under this: too fast to have looked at
	// the screen, so restarting it cannot change the answer it got.
	instantRound = time.Second

	// maxInstantRounds is how many consecutive instant-failing rounds a loop may
	// stack up before the supervisor fails the run. The failure this caps is a bot
	// restarting against a wall (a broken step, a dead display) forever, which the
	// between-floor turns into a slow permanent flood of the log. Rounds that fail
	// because the window is not there *yet* are the reason the loop exists and are
	// exempt (see runBackground).
	maxInstantRounds = 5
)

// backgroundRun is one asynchronous run: its state, its log, and its final report.
type backgroundRun struct {
	ID      string    `json:"run_id"`
	Script  string    `json:"script,omitempty"` // the stored script it is running
	Display string    `json:"display,omitempty"`
	Target  string    `json:"target,omitempty"` // what the window selector resolved to
	Loop    bool      `json:"loop,omitempty"`
	Started time.Time `json:"started"`

	// Round is 1 while a --loop run is on its first pass; RoundStarted lets an agent
	// see that a bot is wedged inside one long round rather than between rounds.
	Round        int       `json:"round,omitempty"`
	RoundStarted time.Time `json:"round_started_at,omitempty"`

	Finished bool      `json:"finished"`
	EndedAt  time.Time `json:"ended_at,omitempty"`
	// Status is running | done | failed | aborted | timeout | error. The engine's own
	// code lives in Error, because "why" is not a state (see backgroundStatus).
	Status   string `json:"status"`
	Steps    int    `json:"steps"` // steps recorded in the latest round
	Error    string `json:"error,omitempty"`
	LastLine string `json:"last_log,omitempty"`
	// Timeout is the ceiling the run actually runs under ("none" for none), decided
	// at start and never mutated: for a loop it bounds ONE round (see startRun).
	Timeout string `json:"timeout_applied,omitempty"`

	mu sync.Mutex
	// giveUp is the supervisor's own stop reason (the runaway guard). It is not an
	// abort: "the loop was restarting against a wall" and "you pressed stop" are
	// different answers on the wire. Guarded by mu.
	giveUp   string
	stopOnce sync.Once
	lines    []string
	dropped  int
	seq      int // number of lines ever produced, for `since` polling
	result   *automation.RunResult
	done     chan struct{}
	stop     chan struct{}
}

// logf is the RunOptions.OnLog sink: keeps a bounded tail and counts every line so a
// poller can ask for "everything since 18412" without resending the whole log.
func (b *backgroundRun) logf(format string, args ...interface{}) {
	line := fmt.Sprintf(format, args...)
	b.mu.Lock()
	b.seq++
	b.lines = append(b.lines, line)
	if len(b.lines) > defaultRunLogKeep {
		drop := len(b.lines) - defaultRunLogKeep
		b.lines = b.lines[drop:]
		b.dropped += drop
	}
	b.LastLine = line
	b.mu.Unlock()
}

// setTargetFrom keeps `target` useful: the selector the request asked for first, then the
// concrete window the engine actually resolved, once a round has run.
func (b *backgroundRun) setTargetFrom(res *automation.RunResult) {
	if res == nil || res.WindowID == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Target = fmt.Sprintf("0x%x %q", res.WindowID, res.WindowTitle)
}

func (b *backgroundRun) setRound(round int, at time.Time) {
	b.mu.Lock()
	b.Round, b.RoundStarted = round, at
	b.mu.Unlock()
}

// recordRound stores the latest round's trace; the caller may keep watching it while
// the next round is already running.
func (b *backgroundRun) recordRound(res *automation.RunResult, runErr *automation.RunError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if res != nil {
		b.result = res
		b.Steps = len(res.Steps)
	}
	if runErr != nil {
		b.Error = runErr.Error()
	}
}

// stopAsFailed ends the run the way an abort ends it — nothing after the current
// round runs — but records the supervisor's reason, so the status can come out
// `failed` with an explanation instead of `aborted`, which would tell an agent it
// pressed the button it did not press.
func (b *backgroundRun) stopAsFailed(reason string) {
	b.mu.Lock()
	if b.Finished {
		b.mu.Unlock()
		return
	}
	if b.giveUp == "" {
		b.giveUp = reason
	}
	b.mu.Unlock()
	b.stopOnce.Do(func() { close(b.stop) })
}

// givenUp reports the supervisor's stop reason, "" while the run is still its own.
func (b *backgroundRun) givenUp() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.giveUp
}

func (b *backgroundRun) finish(status string, runErr *automation.RunError, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Finished = true
	b.EndedAt = time.Now()
	b.Status = status
	switch {
	case runErr != nil:
		b.Error = runErr.Error()
	case err != nil:
		b.Error = err.Error()
	}
}

// snapshot renders the state an agent sees. since is a line cursor: only lines past it
// are returned, which keeps polling a chatty bot cheap.
func (b *backgroundRun) snapshot(since int, withResult bool) runView {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := runView{
		ID: b.ID, Script: b.Script, Display: b.Display, Target: b.Target, Loop: b.Loop,
		Timeout: b.Timeout,
		Started: b.Started, Round: b.Round,
		Finished: b.Finished, Status: b.Status,
		Steps: b.Steps, Error: b.Error, LastLine: b.LastLine,
		Next: b.seq, Dropped: b.dropped,
	}
	if !b.RoundStarted.IsZero() {
		t := b.RoundStarted
		v.RoundStarted = &t
	}
	if b.Finished && !b.EndedAt.IsZero() {
		t := b.EndedAt
		v.EndedAt = &t
	}
	// b.lines is the tail, so translate the absolute cursor into an offset in it.
	if start := since - b.dropped; start < len(b.lines) {
		if start < 0 {
			start = 0
		}
		v.Lines = append([]string{}, b.lines[start:]...)
	}
	if withResult && b.result != nil {
		v.Result = b.result
	}
	return v
}

// wait blocks until the run ends or the request goes away.
func (b *backgroundRun) wait(ctx context.Context) error {
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// abort stops the run and reports whether it stopped *something*: two concurrent
// aborts, or an abort racing the SSE stream's cancel-on-disconnect, must not both claim
// it (and must not close a closed channel), and aborting a finished run is a no-op even
// though its stop channel is still open.
func (b *backgroundRun) abort() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Finished {
		return false
	}
	select {
	case <-b.stop:
		return false
	default:
	}
	b.stopOnce.Do(func() { close(b.stop) })
	return true
}

func (b *backgroundRun) aborted() bool {
	select {
	case <-b.stop:
		return true
	default:
		return false
	}
}

// runView is the JSON shape of one run's status.
//
// EndedAt and RoundStarted are pointers, not time.Time: `omitempty` does nothing on
// a struct, so a plain time.Time field made an unfinished run answer
// `"ended_at":"0001-01-01T00:00:00Z"` — a timestamp a polling client can only
// treat as data (year 1 is not a plausible finish). A pointer omits the field while
// it has no value, which is what the doc examples show.
type runView struct {
	ID      string `json:"run_id"`
	Script  string `json:"script,omitempty"`
	Display string `json:"display,omitempty"`
	Target  string `json:"target,omitempty"`
	Loop    bool   `json:"loop,omitempty"`
	// Timeout is the ceiling this run actually got ("none" for none); for a loop it
	// bounds ONE round. The request's `timeout` may have been defaulted, capped, or
	// replaced by the loop rule — this field says what applied.
	Timeout  string    `json:"timeout_applied,omitempty"`
	Started  time.Time `json:"started"`
	Round    int       `json:"round,omitempty"`
	Finished bool      `json:"finished"`
	Status   string    `json:"status"`
	Steps    int       `json:"steps"`
	Error    string    `json:"error,omitempty"`
	LastLine string    `json:"last_log,omitempty"`
	Lines    []string  `json:"lines,omitempty"`
	Next     int       `json:"next"`
	Dropped  int       `json:"dropped_lines,omitempty"`

	RoundStarted *time.Time `json:"round_started_at,omitempty"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`

	Result *automation.RunResult `json:"result,omitempty"`
}

// backgroundRuns is the table of started runs, so `GET /automation/runs` can answer
// "what is clicking on my desktop right now" without the client remembering ids.
type backgroundRuns struct {
	mu     sync.Mutex
	byID   map[string]*backgroundRun
	seq    int
	prefix string // per-process nonce, so ids from two daemons cannot be confused
}

func newBackgroundRuns() *backgroundRuns {
	var b [2]byte
	prefix := "b"
	if _, err := rand.Read(b[:]); err == nil {
		prefix = fmt.Sprintf("b%02x%02x-", b[0], b[1])
	}
	return &backgroundRuns{byID: map[string]*backgroundRun{}, prefix: prefix}
}

func (b *backgroundRuns) add(r *backgroundRun) *APIError {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked()
	live := 0
	for _, old := range b.byID {
		// finishedNow, not old.Finished: that field belongs to the run's own mutex, and
		// reading it under the table's lock is a data race the race detector will find.
		if !old.finishedNow() {
			live++
		}
	}
	if live >= maxBackgroundRuns {
		return newAPIError(http.StatusTooManyRequests, codeBusy,
			"%d background runs are already going (the cap is %d); abort one first", live, maxBackgroundRuns)
	}
	b.seq++
	r.ID = b.prefix + strconv.Itoa(b.seq)
	b.byID[r.ID] = r
	// And the count cap again *after* inserting: pruneLocked above measured the table
	// without this run in it, and an agent that starts short runs without ever
	// reading them must not walk past the bound by one.
	b.pruneLocked()
	return nil
}

func (b *backgroundRuns) get(id string) *backgroundRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Reclaim on the read path too: pruning only from `add` made the lifetime of a
	// finished run depend on someone starting another one.
	b.pruneLocked()
	return b.byID[id]
}

func (b *backgroundRuns) list() []*backgroundRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	// See get: GET /automation/runs is a reclamation point, so an agent that only
	// ever watches (and an idle daemon that is later polled) frees finished runs.
	b.pruneLocked()
	out := make([]*backgroundRun, 0, len(b.byID))
	for _, r := range b.byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// abortLoops stops every *looping* background run and returns the ids it stopped.
// Only the loops: a self-restarting run is the one "stop everything" must reach,
// because nothing else ends it (see handleAbort); a single-pass run ends on its own
// and is stopped by name.
func (b *backgroundRuns) abortLoops() []string {
	var ids []string
	for _, r := range b.list() { // list() reclaims finished runs on the way
		if !r.Loop || r.finishedNow() {
			continue
		}
		if r.abort() {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

func (b *backgroundRuns) pruneLocked() {
	type finishedRun struct {
		id string
		at time.Time
	}
	var done []finishedRun
	for id, r := range b.byID {
		r.mu.Lock()
		isDone, at := r.Finished, r.EndedAt
		r.mu.Unlock()
		if !isDone {
			continue
		}
		if time.Since(at) > retainedFinishedRun {
			delete(b.byID, id)
			continue
		}
		done = append(done, finishedRun{id, at})
	}
	// The count bound. The age bound above only fires when something touches the
	// table, and a caller that starts runs faster than anyone reads them can still
	// grow it without limit; when the finished entries exceed maxFinishedRetained,
	// the one that ended longest ago is the first one forgotten.
	if over := len(done) - maxFinishedRetained; over > 0 {
		sort.Slice(done, func(i, j int) bool { return done[i].at.Before(done[j].at) })
		for _, e := range done[:over] {
			delete(b.byID, e.id)
		}
	}
}

// describeTarget renders what a run is pointed at, for listings. It has to read the
// request's selector, not just the script's: a run addressed by the `window`
// fragment (or `class`/`title`) of the request resolves through spec.sel, and
// reporting "screen (no window selector)" for such a run told a reader the exact
// opposite of what the run does.
func describeTarget(spec *runSpec) string {
	if w := spec.script.Window; w != nil {
		switch {
		case w.Class != "" && w.Title != "":
			return fmt.Sprintf("class=%q title=%q", w.Class, w.Title)
		case w.Class != "":
			return fmt.Sprintf("class=%q", w.Class)
		case w.Title != "":
			return fmt.Sprintf("title=%q", w.Title)
		}
	}
	switch {
	case spec.sel.WindowID != "":
		return fmt.Sprintf("window_id=%s", spec.sel.WindowID)
	case spec.sel.Window != "":
		return fmt.Sprintf("window=%q", spec.sel.Window)
	case spec.sel.Class != "" && spec.sel.Title != "":
		return fmt.Sprintf("class=%q title=%q", spec.sel.Class, spec.sel.Title)
	case spec.sel.Class != "":
		return fmt.Sprintf("class=%q", spec.sel.Class)
	case spec.sel.Title != "":
		return fmt.Sprintf("title=%q", spec.sel.Title)
	case spec.sel.PID != 0:
		return fmt.Sprintf("pid=%d", spec.sel.PID)
	case spec.sel.Launch != "":
		return fmt.Sprintf("launch=%q", spec.sel.Launch)
	}
	return "screen (no window selector)"
}

// prepareLoopSelector makes a looping run's target expressible as something each round
// can resolve again, and returns the reason it cannot be.
//
// `{"window":"Pixel 3a"}` names a window by a title fragment; the one-shot path resolves
// it to an id before the run starts, which a loop must not do (the window may close and
// come back with another id), so the fragment is carried into the script's own selector
// instead. Title is where it lands: the engine matches class OR title substring, and a
// fragment is usually a title.
//
// What cannot survive a round is refused rather than quietly reinterpreted. The first
// version of this guard tested ids with a digits-only helper, so `window:"0x0a3f"` — a
// perfectly good hex id everywhere else in the API — became a *title fragment*, and a
// StrictWindow bot then clicked whatever window contained that text. The same trap
// swallowed `window:"screen"`, which `TargetSelector.lookup` answers with "the whole
// screen". An id and a whole-screen alias both name something a later round cannot find
// again, so a loop says no.
func prepareLoopSelector(req *ExecRequest, spec *runSpec) string {
	if w := strings.TrimSpace(req.Window); w != "" {
		switch {
		case namesWholeScreen(w):
			return fmt.Sprintf("window:%q (a whole-screen alias: a round would mirror and click the desktop, not a window it can re-find)", w)
		case namesWindowID(w):
			return fmt.Sprintf("window:%q (a concrete window id: the same window need not exist next round)", w)
		case namesFocusedWindow(w):
			return fmt.Sprintf("window:%q (whatever is focused now is not a window the next round can find again)", w)
		}
	}
	switch {
	case req.WindowID != "":
		return "window_id (a concrete window, which may close between rounds)"
	case req.PID != 0:
		return "pid (a restarted app has a new one)"
	case req.Launch != "":
		return "launch (one program is started, not one per round)"
	}
	if req.Window != "" {
		if spec.script.Window == nil {
			spec.script.Window = &automation.WindowTarget{}
		}
		// The request's fragment overrides a `title:` the loaded script carries,
		// exactly as the request's `title` overrides it in resolve (and as `window`
		// outranks the script selector in lookup): the command line beats the file.
		// It must land in the *script* because RunRepeated re-resolves from the script
		// every round — spec.sel is not read on that path, and setting only that (the
		// first version) silently dropped the request's fragment on a titled script.
		spec.script.Window.Title = req.Window
		spec.sel.Title = req.Window
		return ""
	}
	if spec.script.Window == nil && req.Class == "" && req.Title == "" {
		// No selector anywhere: the loop would mirror and click the whole desktop
		// forever, which is exactly what StrictWindow exists to prevent.
		return "no window selector at all"
	}
	return ""
}

// namesWholeScreen recognises the words `TargetSelector.lookup` answers with "no
// window" (the whole screen). A loop must re-resolve a *real* window every round, so
// these cannot be adopted as a title fragment — the same strings, the same case rule,
// so the guard and the lookup cannot disagree about what "screen" means.
func namesWholeScreen(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "screen", "root", "none":
		return true
	}
	return false
}

// namesWindowID reports whether a `window` string names a specific window rather than
// describing one, using parseWindowID — the same parser lookup uses (hex 0x… or
// decimal), so a value the one-shot path treats as an id is never reinterpreted as a
// title here.
func namesWindowID(s string) bool {
	_, err := parseWindowID(strings.TrimSpace(s))
	return err == nil
}

// namesFocusedWindow recognises the "whatever the window manager points at now"
// selectors: like an id, they name a window the next round cannot find again.
func namesFocusedWindow(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "active", "interactive":
		return true
	}
	return false
}

// nextInstantFails is the runaway guard's counter, split out so the exemption rule is
// testable without a display. It returns the new count of consecutive instant
// failures and whether the loop must stop now.
//
// A round that failed because the window is not there *yet* (window_not_found,
// window_gone) resets the count: that is the failure the loop exists to wait out —
// the scrcpy mirror that died mid-shift — and it fails in milliseconds. Counting it
// would kill the all-day wait-for-the-phone bot after a handful of misses, which the
// documented flagship script is exactly that bot. Any *other* failure under
// instantRound counts: a broken step or a dead display will fail the same way every
// time, and the between-floor turns that into a permanent flood. A round that took
// its time tried something real; the next one may get further.
func nextInstantFails(prev int, runErr *automation.RunError, took time.Duration) (count int, stop bool) {
	switch {
	case runErr == nil:
		return 0, false
	case runErr.Code == automation.CodeWindowMissing || runErr.Code == automation.CodeWindowGone:
		return 0, false
	case took < instantRound:
		count = prev + 1
		return count, count >= maxInstantRounds
	default:
		return 0, false
	}
}

// backgroundStatus maps an engine outcome onto the small set this endpoint documents.
// The engine's own code (step_failed, window_gone…) stays in the error text: it is a
// reason, not a state, and an agent polling for "is it still going" should only ever
// have to compare against running | done | failed | aborted | timeout | error.
func backgroundStatus(runErr *automation.RunError, err error) string {
	if runErr != nil {
		switch runErr.Code {
		case automation.CodeAborted:
			return "aborted"
		case automation.CodeTimeout:
			return "timeout"
		}
		return "failed"
	}
	if err != nil {
		return "error"
	}
	return "done"
}

// backgroundGate hands a looping bot the pointer for one round at a time.
//
// Two things it must get right, both learned the hard way:
//
//   - The error it returns is *untyped*: returning `a.gate(ctx)` straight out of a
//     `func() (func(), error)` returns a non-nil `error` holding a nil `*APIError` on
//     success, which made every round look like a failure and leaked the gate token.
//   - It waits. A bot that cannot get the pointer right now is the normal case (someone
//     else is clicking), not a reason to die: it queues until `backgroundGateWait` per
//     attempt, retries, and only gives up when the bot is aborted.
func (a *automationAPI) backgroundGate(br *backgroundRun) func() (func(), error) {
	return func() (func(), error) {
		for {
			ctx, cancel := a.queueContext(br.stop)
			rel, apiErr := a.gate(ctx)
			cancel()
			if apiErr == nil {
				return rel, nil
			}
			if br.aborted() {
				return nil, fmt.Errorf("run %s was aborted while it waited for the pointer", br.ID)
			}
			// apiErr is the queue giving up (its own wait expired); try again unless we
			// are stopping. A stuck run holding the gate cannot wedge a bot forever,
			// because the queue re-checks on every attempt.
			br.logf("[Automation] waiting for the pointer: %s", apiErr.Message)
			select {
			case <-br.stop:
				return nil, fmt.Errorf("run %s was aborted while it waited for the pointer", br.ID)
			case <-time.After(runLogFlushInterval * 4):
			}
		}
	}
}

// queueContext is a wait that both a timeout and an abort can end, so a queued bot is
// interruptible by POST /automation/abort instead of only by its deadline.
func (a *automationAPI) queueContext(stop <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), backgroundGateWait)
	watch := make(chan struct{})
	go func() {
		select {
		case <-stop:
			cancel()
		case <-watch:
		}
	}()
	// Closing `watch` ends the watcher; the returned cancel does the rest. The close
	// is guarded by a sync.Once: context.CancelFunc contracts are idempotent (a
	// `defer cancel()` next to an explicit call is the normal way to end one twice),
	// and an unguarded close of the already-closed `watch` panics the handler.
	var once sync.Once
	return ctx, func() {
		once.Do(func() { close(watch) })
		cancel()
	}
}

// RunRequest is POST /automation/run: an exec body plus how it should be supervised.
type RunRequest struct {
	ExecRequest
	// Loop restarts the script when a round ends, which is the CLI's --loop and the
	// behaviour a bot needs when the reason for failure is "the phone is not mirrored yet".
	Loop bool `json:"loop,omitempty"`
	// Between is the pause between rounds (default 5s, like the CLI).
	Between string `json:"between,omitempty"`
}

// handleRun starts a background run (POST) or reports one (GET).
func (a *automationAPI) handleRun(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		a.runStatus(w, r)
		return
	case http.MethodPost:
		a.startRun(w, r)
		return
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (a *automationAPI) startRun(w http.ResponseWriter, r *http.Request) {
	var req RunRequest
	if err := a.decode(w, r, &req); err != nil {
		writeAPIError(w, err)
		return
	}
	between := 5 * time.Second // the CLI's default, on purpose
	if req.Between != "" {
		// The old form printed "invalid between \"-5s\": <nil>": it formatted the
		// parse error, which is nil for a value that parses but is refused — and a
		// negative pause is a typo for the floor, not a request to hot-spin.
		d, err := time.ParseDuration(req.Between)
		if err != nil {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "invalid between %q: %v", req.Between, err))
			return
		}
		if d < 0 {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "invalid between %q: must not be negative", req.Between))
			return
		}
		between = d
	}

	// Resolve first: an invalid script or an unusable timeout is answered here, 4xx,
	// and nothing is started.
	spec, apiErr := a.resolve(&req.ExecRequest, true)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	// A looping run re-resolves its window every round, because the reason it restarts
	// is usually "the window is not there yet". That needs a selector that survives a
	// window coming and going: a concrete id, an active-window query or a pid cannot be
	// re-resolved meaningfully once the window has changed, so refuse rather than
	// silently fall back to whole-screen coordinates.
	if req.Loop {
		if bad := prepareLoopSelector(&req.ExecRequest, spec); bad != "" {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest,
				"loop:true needs a window selector a round can re-resolve (class or title, or the script's own window); %s cannot", bad))
			return
		}
	}

	// The per-round ceiling of a loop. resolve() gave an absent timeout the blocking
	// default (30s), which is right for a one-shot pass and wrong for a bot: a round
	// that legitimately takes longer than the default would be cancelled, restarted,
	// and cancelled again — the loop never completes. `automation-run --loop` has no
	// ceiling unless --timeout names one (automation_run.go, `timeout` defaults to 0),
	// so an absent timeout here means the same: no per-round ceiling, only the abort
	// and the runaway guard end the run. An explicit timeout stays what it was — the
	// ceiling of ONE round, still capped by api_max_run_duration_seconds. The answer
	// reports which of the two applied (`timeout_applied`).
	if req.Loop && req.Timeout == "" {
		spec.timeout = 0
	}

	br := &backgroundRun{
		Script:  spec.script.Name,
		Display: spec.display,
		Loop:    req.Loop,
		Started: time.Now(),
		Status:  "running",
		Timeout: timeoutLabel(spec.timeout),
		done:    make(chan struct{}),
		stop:    make(chan struct{}),
	}
	// Target says what the run will look for, so a listing answers "which window?"
	// without re-reading the request body.
	br.Target = describeTarget(spec)

	// Abort by run id therefore works for a background run too, single round or loop.
	spec.stop = br.stop
	br.setRound(1, br.Started)
	if apiErr := a.async.add(br); apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	go a.runBackground(br, spec, req.Loop, between)
	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"status":          "started",
		"run_id":          br.ID,
		"script":          br.Script,
		"display":         br.Display,
		"loop":            br.Loop,
		"timeout_applied": br.Timeout,
		"watch":           fmt.Sprintf("/automation/run?id=%s", br.ID),
		"abort_by":        fmt.Sprintf("POST /automation/abort {\"run_id\":\"%s\"}", br.ID),
	})
}

// timeoutLabel renders the ceiling a run got, so an agent can tell "no ceiling" from
// "the 30s default" without recomputing the precedence rules of resolve() and the
// loop rule of startRun.
func timeoutLabel(d time.Duration) string {
	if d <= 0 {
		return "none"
	}
	return d.String()
}

// runBackground is the goroutine: it never writes to a ResponseWriter, because there is
// no longer a client attached — which is exactly what makes a long run possible.
func (a *automationAPI) runBackground(br *backgroundRun, spec *runSpec, loop bool, between time.Duration) {
	defer close(br.done)
	// A panic in a step must end the record, not the daemon and not the record's
	// bookkeeping: an unfinished entry is never pruned and permanently holds one of the
	// eight run slots.
	defer func() {
		if r := recover(); r != nil {
			br.logf("[Automation] panic in run %s: %v", br.ID, r)
			br.finish("error", nil, fmt.Errorf("panic: %v", r))
		}
	}()

	if !loop {
		// Identical to a synchronous exec, including the pointer gate and the
		// raise-before-click behaviour: one round, two transports. The wait for the
		// pointer is bounded and abortable — a background client cannot watch the socket.
		ctx, cancel := a.queueContext(br.stop)
		defer cancel()
		res, runErr, apiErr := a.perform(ctx, spec, br.logf)
		cancel()
		if apiErr != nil {
			// The run dies here with no engine log at all if perform failed before
			// its first step (no display, gate refused, window not found): the reason
			// has to reach `lines`/`last_log`, because that is the only thing a
			// polling client sees for exactly the failures people debug.
			br.logf("[Automation] Run %s did not start: %s", br.ID, apiErr.Message)
			br.finish("error", nil, fmt.Errorf("%s", apiErr.Message))
			return
		}
		br.recordRound(res, runErr)
		br.setTargetFrom(res)
		status := backgroundStatus(runErr, nil)
		if br.aborted() {
			status = "aborted"
		}
		br.finish(status, runErr, nil)
		return
	}

	// A restarting run shares everything with `automation-run --loop` except the three
	// knobs below: a per-round ceiling, the same raise-before-click a synchronous HTTP
	// run does, and the pointer gate taken *per round* so a bot that runs all day does
	// not starve every other caller for its whole life.
	//
	// The two round-tracking values are touched only from this goroutine —
	// RunRepeated calls the hooks synchronously inside the round — so they need no
	// lock of their own.
	var (
		roundStarted time.Time
		instantFails int
	)
	err := automation.RunRepeated(automation.RepeatOptions{
		Script:         spec.script,
		Config:         a.cfg,
		ScriptDir:      spec.scriptDir,
		Timeout:        spec.timeout,
		ActivateClicks: !spec.sel.NoActivate, // same rule as a synchronous run
		Between:        between,
		Stop:           br.stop,
		StopOnError:    spec.stopOnError,
		SeedVars:       spec.vars,
		SeedLastFound:  spec.seedFound,
		// A bot must fail a round rather than click whatever is under the pointer.
		StrictWindow: true,
		OnLog:        br.logf,
		Gate:         a.backgroundGate(br),
		OnRoundStart: func(round int) {
			roundStarted = time.Now()
			br.setRound(round, roundStarted)
		},
		OnResult: func(round int, res *automation.RunResult, runErr *automation.RunError) {
			br.recordRound(res, runErr)
			br.setTargetFrom(res)
			var stop bool
			instantFails, stop = nextInstantFails(instantFails, runErr, time.Since(roundStarted))
			if stop {
				reason := fmt.Sprintf("%d rounds in a row failed within %s of starting (last: %v): a round that fast never reached the display, so the next one would fail the same way",
					instantFails, instantRound, runErr)
				br.logf("[Automation] Stopping run %s: %s", br.ID, reason)
				br.stopAsFailed(reason)
			}
		},
	})
	// A loop that ended before (or between) rounds — a gate refusal, or the error
	// RunRepeated returns after the last OnResult — must leave its reason in the
	// log, not only in `error`: clients tail `lines` while `status` is still
	// "running" and read `last_log` after the fact.
	if err != nil {
		br.logf("[Automation] Run %s ended: %v", br.ID, err)
	}
	status := backgroundStatus(nil, err)
	if br.aborted() {
		status = "aborted"
	}
	finishErr := err
	if reason := br.givenUp(); reason != "" {
		// Checked after the abort test on purpose: the stop channel the runaway guard
		// closed looks exactly like an abort to the lines above, and it was not one.
		status, finishErr = "failed", errors.New(reason)
	}
	br.finish(status, nil, finishErr)
}

// runStatus answers GET /automation/run?id=…[&since=N][&wait=5s][&stream=1].
func (a *automationAPI) runStatus(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		// No id: that is what /automation/runs is for, and guessing would hide a
		// client bug (an agent that lost its run_id).
		writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest,
			"id is required (GET /automation/runs lists what is running)"))
		return
	}
	br := a.async.get(id)
	if br == nil {
		writeAPIError(w, newAPIError(http.StatusNotFound, codeRunNotFound,
			"no run %q (finished runs are kept for %s; GET /automation/runs lists what is known)", id, retainedFinishedRun))
		return
	}
	since := 0
	if s := r.URL.Query().Get("since"); s != "" {
		// strconv.Atoi, not fmt.Sscanf: Sscanf("%d") accepts trailing garbage, so
		// "1e5", "1.5" and "12abc" all meant 1 — a reconnecting client silently
		// replaying from the wrong cursor is worse than a 400 naming the value.
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "since must be a number, got %q", s))
			return
		}
		since = n
	}

	if r.URL.Query().Get("stream") == "1" {
		a.streamRun(w, r, br, since)
		return
	}

	// wait lets an agent block until something changes instead of busy-polling:
	// "?wait=10s" returns as soon as the run finishes, or with the current state.
	if d := r.URL.Query().Get("wait"); d != "" {
		timeout, err := time.ParseDuration(d)
		limit := a.maxStatusWait()
		if err != nil || timeout <= 0 || timeout > limit {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest,
				"wait must be a duration up to %s (this server's write budget: api_max_run_duration_seconds+%s, less the %s the answer needs to be written), got %q",
				limit, apiWriteGrace, statusWriteMargin, d))
			return
		}
		// Move this response's own write deadline past the wait as well: the cap
		// above measures the whole budget, but a response cut mid-write is an EOF for
		// a client that asked a legal question. Best effort — a wrapped writer may
		// refuse, which is why the cap is the contract and this is only the courtesy.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + statusWriteMargin))
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		// Whether the wait ended because the run finished or because the caller's
		// timeout expired, the state below is the answer either way.
		_ = br.wait(ctx)
		cancel()
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "success",
		"run":    br.snapshot(since, r.URL.Query().Get("trace") == "1"),
	})
}

// maxStatusWait is the longest `wait` this server will honour. The old bound was a
// hardcoded 5 minutes measured against a WriteTimeout that defaults to 2: every wait
// between those two numbers ended in an EOF — and, on a streaming client with
// cancel_on_disconnect=1, in an aborted bot. The bound here is the deadline the
// server actually imposes on this response (apiWriteTimeout, api.go) less the room
// the answer needs to be written; maxStatusWaitCap stays as the absolute ceiling.
func (a *automationAPI) maxStatusWait() time.Duration {
	limit := apiWriteTimeout(a.cfg) - statusWriteMargin
	if limit > maxStatusWaitCap {
		limit = maxStatusWaitCap
	}
	if limit < 0 {
		limit = 0
	}
	return limit
}

func (b *backgroundRun) finishedNow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Finished
}

// streamRun tails the log as Server-Sent Events, then sends one `done` event.
// Polling the in-memory tail is deliberate: it needs no callback plumbing inside the
// engine, and the engine already owns the log sink.
//
// `since` is the initial cursor, exactly as in the polling form: a client that
// reconnects a stream with the cursor it already reached must not be handed the
// whole retained log again (it asked for "everything since N", and paid for a
// 4000-line replay).
func (a *automationAPI) streamRun(w http.ResponseWriter, r *http.Request, br *backgroundRun, since int) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "streaming unsupported by this server"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	// The server's WriteTimeout is sized for the longest *blocking* request, not for
	// a stream that lives as long as the bot: the documented `curl -N` on an all-day
	// run used to be cut at apiWriteTimeout, and with cancel_on_disconnect=1 that cut
	// then aborted the very bot its reader was watching. Clear the deadline for this
	// response, then re-arm it on every tick (below) so a client that stops draining
	// the connection cannot pin the goroutine forever. A ResponseWriter that refuses
	// (a wrapper without Unwrap) keeps the server deadline — the stream is then cut
	// when it expires, which is said in the run's log rather than left silent.
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		br.logf("[Automation] stream of %s: this server cannot clear its write deadline (%v); the stream ends after %s", br.ID, err, apiWriteTimeout(a.cfg))
	}

	// cancel_on_disconnect=1 stops the bot when the reader goes away. Without it a
	// dropped connection leaves a bot clicking on a desktop nobody is watching.
	stopWhenGone := r.URL.Query().Get("cancel_on_disconnect") == "1"
	ctx := r.Context()
	cursor := since
	for {
		// Re-arm one window per tick: it covers the next flush plus the poll
		// interval, so a healthy stream of any length survives and a wedged reader
		// loses the *stream* — never the bot, unless it asked for cancel_on_disconnect.
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteWindow))
		view := br.snapshot(cursor, false)
		for _, line := range view.Lines {
			fmt.Fprintf(w, "data: %s\n\n", strings.ReplaceAll(line, "\n", " "))
		}
		cursor = view.Next
		flusher.Flush()

		if view.Finished {
			end, _ := json.Marshal(map[string]interface{}{"status": view.Status, "error": view.Error})
			fmt.Fprintf(w, "event: done\ndata: %s\n\n", end)
			flusher.Flush()
			return
		}
		select {
		case <-ctx.Done():
			if stopWhenGone {
				br.abort()
			}
			return
		case <-time.After(runLogFlushInterval):
		}
	}
}

// handleRuns lists every known run, running and recently finished.
func (a *automationAPI) handleRuns(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	views := []runView{}
	live := 0
	for _, br := range a.async.list() {
		// The listing carries no log body at all: per-run cursors belong to
		// GET /automation/run?id=…&since=N. (An earlier form parsed a `since_all`
		// parameter, used it as a cursor, and then discarded the lines the cursor
		// selected — a parameter that could never do anything its name said.)
		v := br.snapshot(0, false)
		v.Lines = nil
		if !v.Finished {
			live++
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"count":   len(views),
		"running": live,
		"cap":     maxBackgroundRuns,
		"runs":    views,
	})
}

// handleScripts lists the stored automations the same way the CLI's automation-list
// does, from the same function.
func (a *automationAPI) handleScripts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// The very function `zen-cap automation-list` uses.
	if a.cfg.AutomationDir == "" {
		// A missing configuration knob is not a server fault: answering 500 x_error
		// made "nobody set automation_dir" read as a crash (and retried).
		writeAPIError(w, newAPIError(http.StatusBadRequest, codeNoAutomationDir,
			"no automation_dir configured (set \"automation_dir\" in config.json)"))
		return
	}
	scripts, err := automation.ListStoredScripts(a.cfg.AutomationDir)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "%v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":  "success",
		"dir":     a.cfg.AutomationDir,
		"count":   len(scripts),
		"scripts": scripts,
	})
}

// handleFiles answers "where did that screenshot go?", which a run report states but a
// CLI log only prints. Read-only: it lists the output directory, nothing else.
func (a *automationAPI) handleFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	dir := a.cfg.OutputDir
	if dir == "" {
		writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "no output_dir configured"))
		return
	}
	limit := 50
	if s := r.URL.Query().Get("limit"); s != "" {
		// strconv.Atoi, not fmt.Sscanf("%d"): trailing garbage must be a 400, not a
		// silently different number ("1e3" meant 1).
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 500 {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "limit must be 1..500, got %q", s))
			return
		}
		limit = n
	}
	only := strings.ToLower(r.URL.Query().Get("kind")) // "image", "video", "text", or "" for all

	entries, err := os.ReadDir(dir)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusNotFound, codeNoOutputDir, "output_dir %q: %v", dir, err))
		return
	}
	type fileView struct {
		Name    string    `json:"name"`
		Path    string    `json:"path"`
		Bytes   int64     `json:"bytes"`
		ModTime time.Time `json:"mtime"`
		Kind    string    `json:"kind"`
	}
	var found []fileView
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		kind := kindOf(e.Name())
		if only != "" && kind != only {
			continue
		}
		abs, _ := filepath.Abs(filepath.Join(dir, e.Name()))
		found = append(found, fileView{Name: e.Name(), Path: abs, Bytes: info.Size(), ModTime: info.ModTime(), Kind: kind})
	}
	sort.Slice(found, func(i, j int) bool { return found[i].ModTime.After(found[j].ModTime) })
	if len(found) > limit {
		found = found[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "success",
		"dir":    dir,
		"count":  len(found),
		"files":  found,
	})
}

// kindOf classifies an output file by extension, so an agent can ask for just the
// screenshots without guessing names.
func kindOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".bmp", ".gif", ".webp":
		return "image"
	case ".mp4", ".mkv", ".webm", ".avi", ".gifv":
		return "video"
	case ".txt", ".json", ".yaml", ".yml", ".csv", ".log":
		return "text"
	default:
		return "other"
	}
}
