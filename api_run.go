package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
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

	mu       sync.Mutex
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
		Started: b.Started, Round: b.Round, RoundStarted: b.RoundStarted,
		Finished: b.Finished, EndedAt: b.EndedAt, Status: b.Status,
		Steps: b.Steps, Error: b.Error, LastLine: b.LastLine,
		Next: b.seq, Dropped: b.dropped,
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
type runView struct {
	ID           string                `json:"run_id"`
	Script       string                `json:"script,omitempty"`
	Display      string                `json:"display,omitempty"`
	Target       string                `json:"target,omitempty"`
	Loop         bool                  `json:"loop,omitempty"`
	Started      time.Time             `json:"started"`
	Round        int                   `json:"round,omitempty"`
	RoundStarted time.Time             `json:"round_started_at,omitempty"`
	Finished     bool                  `json:"finished"`
	EndedAt      time.Time             `json:"ended_at,omitempty"`
	Status       string                `json:"status"`
	Steps        int                   `json:"steps"`
	Error        string                `json:"error,omitempty"`
	LastLine     string                `json:"last_log,omitempty"`
	Lines        []string              `json:"lines,omitempty"`
	Next         int                   `json:"next"`
	Dropped      int                   `json:"dropped_lines,omitempty"`
	Result       *automation.RunResult `json:"result,omitempty"`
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
	return nil
}

func (b *backgroundRuns) get(id string) *backgroundRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.byID[id]
}

func (b *backgroundRuns) list() []*backgroundRun {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*backgroundRun, 0, len(b.byID))
	for _, r := range b.byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// abortOne stops one background run, reporting whether it was still going.
func (b *backgroundRuns) abortOne(id string) bool {
	r := b.get(id)
	if r == nil {
		return false
	}
	return r.abort()
}

func (b *backgroundRuns) pruneLocked() {
	for id, r := range b.byID {
		r.mu.Lock()
		done, ended := r.Finished, r.EndedAt
		r.mu.Unlock()
		if done && time.Since(ended) > retainedFinishedRun {
			delete(b.byID, id)
		}
	}
}

// describeTarget renders what a run is pointed at, for listings.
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
func prepareLoopSelector(req *ExecRequest, spec *runSpec) string {
	switch {
	case req.WindowID != "":
		return "window_id (a concrete window, which may close between rounds)"
	case req.Window != "" && idLike(req.Window):
		return "window: active / an id (the same window need not exist next round)"
	case req.PID != 0:
		return "pid (a restarted app has a new one)"
	case req.Launch != "":
		return "launch (one program is started, not one per round)"
	}
	if req.Window != "" {
		if spec.script.Window == nil {
			spec.script.Window = &automation.WindowTarget{}
		}
		if spec.script.Window.Title == "" {
			spec.script.Window.Title = req.Window
		}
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

// idLike reports whether a `window` string names a specific window rather than
// describing one.
func idLike(s string) bool {
	t := strings.TrimSpace(strings.ToLower(s))
	if t == "active" || t == "interactive" {
		return true
	}
	if strings.HasPrefix(t, "0x") {
		t = t[2:]
	}
	if t == "" {
		return false
	}
	for _, r := range t {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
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
	// Closing `watch` ends the watcher; the returned cancel does the rest.
	return ctx, func() { close(watch); cancel() }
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
		d, err := time.ParseDuration(req.Between)
		if err != nil || d < 0 {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "invalid between %q: %v", req.Between, err))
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

	br := &backgroundRun{
		Script:  spec.script.Name,
		Display: spec.display,
		Loop:    req.Loop,
		Started: time.Now(),
		Status:  "running",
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
		"status":   "started",
		"run_id":   br.ID,
		"script":   br.Script,
		"display":  br.Display,
		"loop":     br.Loop,
		"watch":    fmt.Sprintf("/automation/run?id=%s", br.ID),
		"abort_by": fmt.Sprintf("POST /automation/abort {\"run_id\":\"%s\"}", br.ID),
	})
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
		res, runErr, apiErr := a.perform(ctx, spec, br.logf)
		cancel()
		if apiErr != nil {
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
		OnRoundStart: func(round int) { br.setRound(round, time.Now()) },
		OnResult: func(round int, res *automation.RunResult, runErr *automation.RunError) {
			br.recordRound(res, runErr)
			br.setTargetFrom(res)
		},
	})
	status := backgroundStatus(nil, err)
	if br.aborted() {
		status = "aborted"
	}
	br.finish(status, nil, err)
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
		writeAPIError(w, newAPIError(http.StatusNotFound, "run_not_found",
			"no run %q (finished runs are kept for %s; GET /automation/runs lists what is known)", id, retainedFinishedRun))
		return
	}
	since := 0
	if s := r.URL.Query().Get("since"); s != "" {
		if _, err := fmt.Sscanf(s, "%d", &since); err != nil {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "since must be a number, got %q", s))
			return
		}
	}

	if r.URL.Query().Get("stream") == "1" {
		a.streamRun(w, r, br)
		return
	}

	// wait lets an agent block until something changes instead of busy-polling:
	// "?wait=10s" returns as soon as the run finishes, or with the current state.
	if d := r.URL.Query().Get("wait"); d != "" {
		timeout, err := time.ParseDuration(d)
		if err != nil || timeout <= 0 || timeout > 5*time.Minute {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "wait must be a duration up to 5m, got %q", d))
			return
		}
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

func (b *backgroundRun) finishedNow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Finished
}

// streamRun tails the log as Server-Sent Events, then sends one `done` event.
// Polling the in-memory tail is deliberate: it needs no callback plumbing inside the
// engine, and the engine already owns the log sink.
func (a *automationAPI) streamRun(w http.ResponseWriter, r *http.Request, br *backgroundRun) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "streaming unsupported by this server"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	// cancel_on_disconnect=1 stops the bot when the reader goes away. Without it a
	// dropped connection leaves a bot clicking on a desktop nobody is watching.
	stopWhenGone := r.URL.Query().Get("cancel_on_disconnect") == "1"
	ctx := r.Context()
	cursor := 0
	for {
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
	since := 0
	if s := r.URL.Query().Get("since_all"); s != "" {
		fmt.Sscanf(s, "%d", &since)
	}
	views := []runView{}
	live := 0
	for _, br := range a.async.list() {
		v := br.snapshot(since, false) // listing carries no log body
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
	scripts, err := listAutomationScripts(a.cfg.AutomationDir)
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
		if _, err := fmt.Sscanf(s, "%d", &limit); err != nil || limit < 1 || limit > 500 {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "limit must be 1..500, got %q", s))
			return
		}
	}
	only := strings.ToLower(r.URL.Query().Get("kind")) // "image", "video", "text", or "" for all

	entries, err := os.ReadDir(dir)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusNotFound, "no_output_dir", "output_dir %q: %v", dir, err))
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
