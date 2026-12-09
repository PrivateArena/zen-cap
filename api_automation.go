package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgbutil"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/config"
	"zen-cap/pkg/target"
)

// The /automation HTTP surface: one write endpoint that takes the engine's own
// Step JSON, plus read endpoints for everything an agent cannot infer from a
// screenshot.
//
// Design notes that are easy to lose later:
//
//   - Stateless on purpose. Every request names its target window; the response
//     returns the resolved id, title, class and geometry so the caller can thread
//     state through requests. Nothing survives a daemon restart.
//   - No authentication. The daemon binds localhost for a single trusted user,
//     and `{"action":"run"}` is arbitrary bash — that is the accepted threat
//     model, recorded in ZEN_CAP_SERVER_API.md. deny_api_input is the only gate.
//   - No pipeline on automation captures: the pipeline can open an overlay that
//     grabs the pointer and keyboard, which would deadlock the agent's own input.
//   - Everything below the handlers lives in pkg/automation, so it is all testable
//     without an HTTP server. This file must not call xtest/xproto directly.

// Error codes of the API. They are part of the wire format; the HTTP status is
// derived from them in one place, httpStatusFor.
const (
	codeBadRequest     = "bad_request"
	codeUnknownAction  = "unknown_action"
	codeInputDisabled  = "input_disabled"
	codeWindowNotFound = "window_not_found"
	codeWindowGone     = "window_gone"
	codeTimeout        = "timeout"
	codeAborted        = "aborted"
	codeBusy           = "busy_timeout"
	codeTooLarge       = "too_large"
	codeXError         = "x_error"
	codeNoDisplay      = "no_display"
	codeDanglingGoto   = "dangling_goto"
	codeStepFailed     = "step_failed"
	// codeRunNotFound and codeNoOutputDir belong to the background-run endpoints
	// (GET /automation/run, GET /automation/files); they join the list above because
	// these codes are part of the wire format, documented in ZEN_CAP_SERVER_API.md.
	codeRunNotFound = "run_not_found"
	codeNoOutputDir = "no_output_dir"
	// codeNoAutomationDir answers "what scripts exist" when no automation_dir is
	// configured: a missing knob is a bad request against this daemon's setup, not
	// a server fault (4xx, so a client does not retry it as a crash).
	codeNoAutomationDir = "no_automation_dir"
	// maxRequestBodyBytes bounds a request body: the run itself is bounded by the
	// watchdog, but a 20 MB steps array should be refused at the door rather than
	// decoded and validated while it holds the input gate.
	maxRequestBodyBytes = 1 << 20

	defaultExecTimeout = 30 * time.Second
)

// APIError is an HTTP-layer failure with a machine-readable code.
type APIError struct {
	Code    string
	Message string
	Status  int
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return e.Code
	}
	return e.Message
}

func newAPIError(status int, code, format string, args ...interface{}) *APIError {
	return &APIError{Code: code, Message: fmt.Sprintf(format, args...), Status: status}
}

// automationAPI owns the two pieces of process state the API needs: the registry
// of in-flight runs, and the input gate.
type automationAPI struct {
	cfg  *config.Config
	runs *automation.RunRegistry
	// async holds the background runs started through POST /automation/run.
	async *backgroundRuns

	// inputGate is a capacity-1 channel used as a mutex with a queue: exactly one
	// run may inject input at a time, and queued senders are served first-come
	// first-served (a sync.Mutex offers neither cancellation nor ordering).
	inputGate chan struct{}
}

func newAutomationAPI(cfg *config.Config) *automationAPI {
	return &automationAPI{cfg: cfg, runs: automation.NewRunRegistry(),
		async: newBackgroundRuns(), inputGate: make(chan struct{}, 1)}
}

// validateRequest is a script or a step list, offered for checking before it runs.
type validateRequest struct {
	Steps  []automation.Step `json:"steps"`
	Script string            `json:"script"` // name or file under automation_dir
	// Class/Title say which window the request would target, so a step may leave
	// its own selector out exactly as it may when run — validating a body that the
	// server would then accept is the whole point of the endpoint.
	Class string `json:"class"`
	Title string `json:"title"`
}

type validateResponse struct {
	Status string `json:"status"`
	OK     bool   `json:"ok"`
	Script string `json:"script,omitempty"` // the resolved script's name
	Dir    string `json:"dir,omitempty"`    // directory its templates resolve from
	Steps  int    `json:"steps"`
	Error  string `json:"error,omitempty"`
	Code   string `json:"code,omitempty"`
}

// handleValidate answers "would this run?" without touching the display, the input
// gate or the clock. Validation is the same code /automation/exec runs internally,
// so a typo (an unknown action, a wait_until with no selector, a template that no
// step can reach) is reported here instead of halfway through a live run.
func (a *automationAPI) handleValidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req validateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxRequestBodyBytes)).Decode(&req); err != nil {
		writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "bad request body: %v", err))
		return
	}

	resp := validateResponse{Status: "success", OK: true}
	var err error
	switch {
	case req.Script != "":
		script, dir, lerr := automation.LoadScript(req.Script, a.cfg.AutomationDir)
		if lerr != nil {
			writeJSON(w, http.StatusBadRequest, validateResponse{Status: "error", Code: codeBadRequest, Error: lerr.Error()})
			return
		}
		resp.Script, resp.Dir, resp.Steps = script.Name, dir, len(automation.FlattenSteps(script.Steps))
		err = automation.ValidateScript(script)
	case len(req.Steps) > 0:
		resp.Steps = len(automation.FlattenSteps(req.Steps))
		if req.Class != "" || req.Title != "" {
			err = automation.ValidateScript(automation.Script{
				Steps:  req.Steps,
				Window: &automation.WindowTarget{Class: req.Class, Title: req.Title},
			})
		} else {
			err = automation.ValidateSteps(req.Steps)
		}
	default:
		writeJSON(w, http.StatusBadRequest, validateResponse{Status: "error", Code: codeBadRequest,
			Error: "send either a steps array or a script name"})
		return
	}

	if err != nil {
		resp.OK, resp.Status = false, "error"
		resp.Error, resp.Code = err.Error(), codeBadRequest
		writeJSON(w, http.StatusBadRequest, resp)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// register wires the routes. Called from startAPIServer, and the only place the
// automation routes are attached (A13).
func (a *automationAPI) register(mux *http.ServeMux) {
	mux.HandleFunc("/automation/actions", a.handleActions)
	mux.HandleFunc("/automation/exec", a.handleExec)
	mux.HandleFunc("/automation/screenshot", a.handleScreenshot)
	mux.HandleFunc("/automation/windows", a.handleWindows)
	mux.HandleFunc("/automation/window", a.handleWindow)
	mux.HandleFunc("/automation/state", a.handleState)
	mux.HandleFunc("/automation/abort", a.handleAbort)
	mux.HandleFunc("/automation/validate", a.handleValidate)
	mux.HandleFunc("/automation/run", a.handleRun)
	mux.HandleFunc("/automation/runs", a.handleRuns)
	mux.HandleFunc("/automation/scripts", a.handleScripts)
	mux.HandleFunc("/automation/files", a.handleFiles)

	fmt.Printf("[API] Automation routes registered (deny_api_input=%t, max_run=%ds)\n",
		a.cfg.DenyAPIInput, a.cfg.APIMaxRunDurationSeconds)
}

// gate acquires the input lock, or reports ctx.Done() having fired. The caller
// must call the returned release function.
func (a *automationAPI) gate(ctx context.Context) (func(), *APIError) {
	release := func() { <-a.inputGate }

	// Try the fast path first so an idle daemon does not queue behind itself.
	select {
	case a.inputGate <- struct{}{}:
		return release, nil
	default:
	}

	select {
	case a.inputGate <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		// 429, not 408: the run was not too slow, the caller was one of two.
		return nil, newAPIError(http.StatusTooManyRequests, codeBusy,
			"another run holds the pointer and this request gave up waiting (%v)", ctx.Err())
	}
}

// guardInput refuses input-injecting batches while deny_api_input is set. Read-only
// steps stay allowed, so an agent can keep looking at the screen.
func (a *automationAPI) guardInput(steps []automation.Step) *APIError {
	if a.cfg.DenyAPIInput && automation.InjectsInput(steps) {
		return newAPIError(http.StatusForbidden, codeInputDisabled,
			"deny_api_input is set in the configuration; read-only actions are still allowed")
	}
	return nil
}

// TargetSelector is the shared target half of every request body. At most one of
// these should be set; precedence is documented on resolve.
type TargetSelector struct {
	Window     string `json:"window,omitempty"`      // "active", a window id (0x… or decimal), or a title/class fragment
	WindowID   string `json:"window_id,omitempty"`   // an explicit window id
	PID        int    `json:"pid,omitempty"`         // owner process
	Class      string `json:"class,omitempty"`       // WM_CLASS substring
	Title      string `json:"title,omitempty"`       // window title substring
	Launch     string `json:"launch,omitempty"`      // command to start, then wait for its window
	Display    string `json:"display,omitempty"`     // "" = the daemon's $DISPLAY
	NoActivate bool   `json:"no_activate,omitempty"` // do not raise/focus while resolving
}

// lookup turns a selector into a concrete window id, with the same leniency the
// existing /screenshot endpoint has always shown: an unparsable `window` string is
// tried as a title/class fragment before it is an error.
//
// Precedence: window_id > window > launch > pid/class/title > nothing (whole screen).
//
// It returns an id, not a target: RunSteps opens (and closes) its own connection,
// so that the run's lifetime is not entangled with the request's.
//
// Read-only only for half of its branches. The id-like paths (window_id,
// "active", a parsable id or a title/class fragment in `window`, and
// pid/class/title with NoActivate) only look — under the MappedOnly policy,
// so a minimized-only match is a 404, never a binding to stale geometry (see
// automation.WindowPolicy). The launch branch and the pid/class/title branch
// without NoActivate call resolveAndActivateWindow, which RAISES AND FOCUSES
// the window while resolving: they change what the user sees, before the
// pointer gate is taken. Raising is otherwise a separate step (raise, under
// the gate), because focus is a side effect on *someone else's* run; see the
// note in perform for why the raise below the gate is still needed.
func (t TargetSelector) lookup(xu *xgbutil.XUtil) (uint32, *APIError) {
	adopt := func(id uint32) (uint32, *APIError) {
		if id == 0 {
			return 0, newAPIError(http.StatusNotFound, codeWindowNotFound, "window id 0 is not a window")
		}
		return id, nil
	}
	// resolveErr translates a resolver failure into the right HTTP answer: a
	// FAILED enumeration (dead connection, X I/O error) is a 503 x_error — the
	// selector may be perfect, the display is not — while an enumeration that
	// completed and matched nothing stays a 404 window_not_found. Without the
	// distinction an agent was told "no such window" about a corpse.
	resolveErr := func(err error, format string, args ...interface{}) *APIError {
		if errors.Is(err, automation.ErrWindowEnumeration) {
			return newAPIError(http.StatusServiceUnavailable, codeXError, "%v", err)
		}
		return newAPIError(http.StatusNotFound, codeWindowNotFound, format, args...)
	}

	switch {
	case t.WindowID != "":
		id, err := parseWindowID(t.WindowID)
		if err != nil {
			return 0, newAPIError(http.StatusBadRequest, codeBadRequest, "window_id %q is not a hex (0x…) or decimal id", t.WindowID)
		}
		return adopt(id)

	case t.Window != "":
		switch strings.ToLower(t.Window) {
		case "active":
			id, err := automation.ActiveWindowID(xu)
			if err != nil {
				return 0, newAPIError(http.StatusNotFound, codeWindowNotFound, "no active window: %v", err)
			}
			return id, nil // "active" is an explicit choice, never re-activated
		case "screen", "root", "none":
			return 0, nil
		}
		if id, err := parseWindowID(t.Window); err == nil {
			return adopt(id)
		}
		// Not an id: a title or class fragment, matched like a YAML selector would.
		info, err := automation.FindWindow(xu, t.Window, t.Window, 0)
		if err != nil {
			return 0, resolveErr(err, "%v", err)
		}
		return adopt(info.ID)

	case t.Launch != "":
		// Pass the selector through: an app that does not set _NET_WM_PID (any raw
		// X client, anything on a display without a session manager) is otherwise
		// unfindable by pid, while the request already said which window it wants.
		id, err := resolveAndActivateWindow(xu, t.Display, t.PID, t.Class, t.Title, t.Launch)
		if err != nil {
			return 0, resolveErr(err, "launch %q: %v", t.Launch, err)
		}
		return id, nil

	case t.PID > 0 || t.Class != "" || t.Title != "":
		if t.NoActivate {
			info, err := automation.FindWindow(xu, t.Class, t.Title, t.PID)
			if err != nil {
				return 0, resolveErr(err, "%v", err)
			}
			return info.ID, nil
		}
		id, err := resolveAndActivateWindow(xu, t.Display, t.PID, t.Class, t.Title, "")
		if err != nil {
			return 0, resolveErr(err, "%v", err)
		}
		return id, nil
	}

	// No selector at all: the whole screen, which is a legitimate target.
	return 0, nil
}

// raise brings the resolved window forward and focuses it, unless the caller asked
// not to. It is deliberately separate from lookup: see the note there.
func (t TargetSelector) raise(xu *xgbutil.XUtil, id uint32) {
	if t.NoActivate || id == 0 {
		return
	}
	if err := activateAndRaiseWindow(xu, id); err != nil {
		// The window was found and the run proceeds; a window manager that
		// refuses focus is reported, not swallowed, because the click that follows
		// lands wherever the pointer and the focus actually are.
		fmt.Printf("[API] %v\n", err)
	}
}

// hasWindowSelector reports whether the request named a window at all. Every
// selector in this set is resolved through X — on a backend with no X display
// there is nothing to resolve, and silently ignoring the selector would let a
// request believe it was scoped to a window.
func (t TargetSelector) hasWindowSelector() bool {
	return t.Window != "" || t.WindowID != "" || t.PID != 0 ||
		t.Class != "" || t.Title != "" || t.Launch != ""
}

// TargetRequest is the optional inline backend selector on /automation/exec and
// /automation/run. It is the request-level mirror of a YAML `target:` block
// (automation.TargetConfig — same field names, same json tags): whatever it sets
// wins over the script, exactly as the CLI's flags win over YAML.
//
// Every field is a pointer so "absent" differs from "empty": a request that
// explicitly sends "serial": "" clears the script's serial, while omitting the
// key keeps it. The type is deliberately NOT automation.TargetConfig: that would
// let a request carry a field the API does not document or bound.
type TargetRequest struct {
	Type       *string  `json:"type,omitempty"`
	Display    *string  `json:"display,omitempty"`
	Scale      *float64 `json:"scale,omitempty"`
	Host       *string  `json:"host,omitempty"`
	Port       *int     `json:"port,omitempty"`
	Password   *string  `json:"password,omitempty"`
	Serial     *string  `json:"serial,omitempty"`
	WDAHost    *string  `json:"wda_host,omitempty"`
	VFBDisplay *string  `json:"vfb_display,omitempty"`
	VFBSerial  *string  `json:"vfb_serial,omitempty"`
	VFBWidth   *int     `json:"vfb_width,omitempty"`
	VFBHeight  *int     `json:"vfb_height,omitempty"`
}

// The bounds on externally-supplied target values. AGENTS.md: any path that
// sizes an allocation from YAML/JSON input needs a refusal *before* the
// allocation — `checkScale` in pkg/automation/finder.go is the model, these are
// its target equivalents.
//
// The numbers and the checks are single-sourced in pkg/automation
// (target_validate.go): the SAME ValidateTargetBounds runs here (via
// validateTargetConfig, which resolve() calls before any connection or click)
// and from the script-validation path (automation.ValidateScript, called by
// `automation-run`, POST /automation/validate and the stored-script listing),
// so a YAML `vfb_width: 99999` is refused before Xvfb too — the guards are not
// HTTP-only. These aliases exist so this package's tests can name the bound
// they assert against; production comparisons must not re-implement the check.
const (
	maxTargetStringLen = automation.MaxTargetStringLen
	minVFBWidth        = automation.MinVFBWidth
	maxVFBWidth        = automation.MaxVFBWidth
	minVFBHeight       = automation.MinVFBHeight
	maxVFBHeight       = automation.MaxVFBHeight
	minTargetScale     = automation.MinTargetScale
	maxTargetScale     = automation.MaxTargetScale
	maxTargetPort      = automation.MaxTargetPort
)

// validateTargetConfig refuses, before any side effect, a merged target the run
// would allocate its way into trouble: an unknown type, an implausible virtual
// display size, a non-finite or absurd scale, an un-dialable port, or a string
// long enough to matter to an exec argv. The bounds live in
// automation.ValidateTargetBounds (shared with the YAML path); the type check
// is worded here because the 400 quotes the type exactly as the request sent
// it — an alias is valid, an unknown one is listed against the accepted names.
func validateTargetConfig(tc automation.TargetConfig) *APIError {
	if _, err := target.NormalizeType(tc.Type); err != nil {
		return newAPIError(http.StatusBadRequest, codeBadRequest,
			"target type %q is not one of %s (aliases: %s)",
			tc.Type, strings.Join(target.CanonicalTypes(), ", "), strings.Join(target.AliasedTypes(), ", "))
	}
	if err := automation.ValidateTargetBounds(tc); err != nil {
		return newAPIError(http.StatusBadRequest, codeBadRequest, "%v", err)
	}
	return nil
}

// applyTargetRequest overlays the request's non-nil fields onto the merged
// target, one field at a time: the request beats the script per field, and a
// field the request omits keeps the script's value — the same precedence the
// CLI flags have over YAML (see the "Command line beats YAML" note in resolve).
func applyTargetRequest(tc *automation.TargetConfig, req *TargetRequest) {
	if req == nil {
		return
	}
	if req.Type != nil {
		tc.Type = *req.Type
	}
	if req.Display != nil {
		tc.Display = *req.Display
	}
	if req.Scale != nil {
		tc.Scale = *req.Scale
	}
	if req.Host != nil {
		tc.Host = *req.Host
	}
	if req.Port != nil {
		tc.Port = *req.Port
	}
	if req.Password != nil {
		tc.Password = *req.Password
	}
	if req.Serial != nil {
		tc.Serial = *req.Serial
	}
	if req.WDAHost != nil {
		tc.WDAHost = *req.WDAHost
	}
	if req.VFBDisplay != nil {
		tc.VFBDisplay = *req.VFBDisplay
	}
	if req.VFBSerial != nil {
		tc.VFBSerial = *req.VFBSerial
	}
	if req.VFBWidth != nil {
		tc.VFBWidth = *req.VFBWidth
	}
	if req.VFBHeight != nil {
		tc.VFBHeight = *req.VFBHeight
	}
}

// backendOf resolves the request/script target type to its canonical backend
// name ("x11", "adb", …); an omitted target is the default x11 backend.
func backendOf(tc *automation.TargetConfig) string {
	if tc == nil {
		return "x11"
	}
	if canon, err := target.NormalizeType(tc.Type); err == nil {
		return canon
	}
	return tc.Type
}

// ExecRequest is the body of POST /automation/exec.
type ExecRequest struct {
	TargetSelector
	// Target names the I/O backend (android/ios/vnc/…) instead of an X window.
	// It mirrors the YAML `target:` block one-for-one; see TargetRequest.
	Target *TargetRequest    `json:"target,omitempty"`
	Steps  []automation.Step `json:"steps"`
	// Script names a stored automation — resolved by exactly the same loader as
	// `zen-cap automation-run`, and listed by GET /automation/scripts. Either this or
	// `steps`, never both.
	Script string `json:"script,omitempty"`
	// SeedFound threads a previous match into this run: send back the `x`/`y` that an
	// earlier response reported and a bare `click: {-1,-1}` lands on it. HTTP is
	// stateless, so this is the alternative to re-running the search.
	SeedFound *automation.FoundPoint `json:"last_found,omitempty"`
	// Timeout bounds this run; it is always clamped by api_max_run_duration_seconds.
	Timeout string `json:"timeout,omitempty"`
	// StopOnError defaults to true, matching what a YAML script does.
	StopOnError *bool                  `json:"stop_on_error,omitempty"`
	Vars        map[string]interface{} `json:"vars,omitempty"`
	WithLog     bool                   `json:"with_log,omitempty"`
}

func (a *automationAPI) handleActions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	raw, err := automation.CatalogJSON()
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "catalog: %v", err))
		return
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "catalog is not JSON: %v", err))
		return
	}
	doc["status"] = json.RawMessage(`"success"`)
	writeJSON(w, http.StatusOK, doc)
}

// execResponse keeps the envelope ({"status":"success",…}) while inlining the run
// report, so a client reads ok/steps/variables at the top level.
type execResponse struct {
	Status string `json:"status"`
	*automation.RunResult
}

// execErrorResponse is the failure envelope, and still carries the partial trace:
// "which step failed and what did it match before that" is the whole point of the
// endpoint, and is worthless if a 500 hides it.
type execErrorResponse struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Code   string `json:"code"`
	StepAt int    `json:"step_index,omitempty"`
	*automation.RunResult
}

func (a *automationAPI) handleExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ExecRequest
	if err := a.decode(w, r, &req); err != nil {
		writeAPIError(w, err)
		return
	}
	spec, apiErr := a.resolve(&req, false)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}

	res, runErr, apiErr := a.perform(r.Context(), spec, nil)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	if runErr != nil {
		apiErr = runErrorToAPI(runErr)
		if res != nil && !req.WithLog {
			res.Log = nil
		}
		writeJSON(w, apiErr.Status, execErrorResponse{
			Status:    "error",
			Error:     apiErr.Message,
			Code:      apiErr.Code,
			StepAt:    runErr.StepIndex,
			RunResult: res,
		})
		return
	}
	if !req.WithLog && res != nil {
		res.Log = nil
	}
	writeJSON(w, http.StatusOK, execResponse{Status: "success", RunResult: res})
}

// decode reads a JSON request body, rejecting a truncated or malformed one the way
// the other endpoints do.
func (a *automationAPI) decode(w http.ResponseWriter, r *http.Request, into interface{}) *APIError {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		return newAPIError(http.StatusBadRequest, codeBadRequest, "bad request body: %v", err)
	}
	return nil
}

// runSpec is a request after resolution and before execution: the single shape that
// both transports run, so `POST /automation/exec` and `POST /automation/run` cannot
// drift into supporting different things.
type runSpec struct {
	script      automation.Script
	scriptDir   string
	display     string
	sel         TargetSelector
	timeout     time.Duration
	stopOnError bool
	vars        map[string]interface{}
	seedFound   *automation.FoundPoint
	// backend is the canonical target type of the merged target ("x11", "adb", …),
	// resolved in resolve(). The X plumbing, the window-selector refusal and the
	// loop guard all consult it — never the raw request string, so an alias
	// ("android") cannot take a different path from the canonical spelling.
	backend string
	// stop, when set, ends the run like Ctrl+C ends the CLI: the current step
	// finishes, buttons are released, no step is left half-injected.
	stop <-chan struct{}
}

// isX11 reports whether the run addresses the local X display — the only
// backend with an X connection to open and a window to look up before the run.
// "vfb" deliberately answers false: its display is created by the target
// itself, so connecting to spec.display up front would probe the wrong server.
func (s *runSpec) isX11() bool { return s.backend == "" || s.backend == "x11" }

// resolve turns a request into a runnable script: load it if it named a stored
// automation, check it, apply the input gate policy and the timeout ceiling.
//
// Everything here is pure — a malformed request is refused before it opens an X
// connection, moves the pointer, or reads a template.
//
// background says the run will not block a waiting client, which changes one thing:
// "timeout":"none" is accepted (the ceiling exists to stop a hung HTTP call, and a
// background bot has an id and an abort button instead).
func (a *automationAPI) resolve(req *ExecRequest, background bool) (*runSpec, *APIError) {
	spec := &runSpec{
		display:     req.Display,
		sel:         req.TargetSelector,
		stopOnError: true,
		vars:        req.Vars,
		seedFound:   req.SeedFound,
	}
	if req.StopOnError != nil {
		spec.stopOnError = *req.StopOnError
	}

	switch {
	case req.Script != "" && len(req.Steps) > 0:
		return nil, newAPIError(http.StatusBadRequest, codeBadRequest,
			"give either script or steps, not both: a script that is also overridden is not the script on disk")
	case req.Script != "":
		script, dir, err := automation.LoadScript(req.Script, a.cfg.AutomationDir)
		if err != nil {
			return nil, newAPIError(http.StatusBadRequest, codeBadRequest, "%v", err)
		}
		// Command line beats YAML, as in the CLI: the same script must be runnable
		// against another display or device without editing the file. An inline
		// target.display is part of "the command line", so the script's display is
		// only adopted when the request is silent about display in both places.
		if spec.display == "" && (req.Target == nil || req.Target.Display == nil) {
			spec.display = scriptDisplay(script)
		}
		if req.Class != "" || req.Title != "" {
			if script.Window == nil {
				script.Window = &automation.WindowTarget{}
			}
			if req.Class != "" {
				script.Window.Class = req.Class
			}
			if req.Title != "" {
				script.Window.Title = req.Title
			}
		}
		spec.script = script
		spec.scriptDir = dir
		if len(req.Steps) == 0 {
			// The script's own selector is what a step inherits.
			spec.sel.Class, spec.sel.Title = scriptClassTitle(script, req)
		}
	case len(req.Steps) > 0:
		spec.script = automation.Script{Name: "http-exec", Steps: req.Steps}
		spec.scriptDir = a.cfg.AutomationDir
	default:
		return nil, newAPIError(http.StatusBadRequest, codeBadRequest, "steps is empty; nothing to do")
	}

	// Merge the backend target: the script's `target:` block first, then the
	// request's fields over it, per field (request beats script — the same
	// precedence the CLI flags have over YAML). A request with no `target` key
	// and a script with no `target:` block land on today's default: plain x11.
	tc := automation.TargetConfig{Type: "x11"}
	if spec.script.Target != nil {
		tc = *spec.script.Target
	}
	applyTargetRequest(&tc, req.Target)
	spec.backend = backendOf(&tc)
	// The raw spelling, kept only so the user-facing refusals below can quote
	// what the caller typed ("android") rather than the protocol ("adb").
	rawType := tc.Type

	// Validate before any side effect: the type must be one target.New accepts,
	// and the geometry that sizes an allocation (a virtual display, a rescaled
	// capture) is bounded here rather than at Xvfb — AGENTS.md's checkScale rule.
	if apiErr := validateTargetConfig(tc); apiErr != nil {
		return nil, apiErr
	}

	// CANONICALISE AT THE EDGE: validation proved the type is one
	// target.NormalizeType knows, so from this line on the merged config carries
	// only the canonical name ("local"→x11, "android"/"scrcpy"→adb, "ios"→wda,
	// "xvfb"/"virtualdisplay"→vfb). Everything downstream — spec.script.Target
	// into RunSteps, the pointer-lock key, OpenTarget's x11 window gate,
	// HasXWindows — may assume canonical values and compare against them
	// literally. An unknown type never reaches here (400 above).
	tc.Type = spec.backend

	// A window selector means X: on a backend with no X display there is nothing
	// to resolve, and silently ignoring the selector would let a run believe it
	// was scoped to a window while it clicks the whole device.
	if !spec.isX11() && req.TargetSelector.hasWindowSelector() {
		return nil, newAPIError(http.StatusBadRequest, codeBadRequest,
			"target type %q has no windows: a window selector (window/window_id/class/title/pid/launch) requires the x11 backend — drop it or use type \"x11\"", rawType)
	}

	// Validation sees the window selector the run will actually have, so a step that
	// inherits it is not rejected here for missing one.
	validate := automation.ValidateSteps
	if spec.script.Window != nil || spec.sel.Class != "" || spec.sel.Title != "" {
		validate = func(steps []automation.Step) error {
			return automation.ValidateScript(automation.Script{Steps: steps, Window: spec.script.Window})
		}
	}
	// A request that names a window hands that selector to the steps, exactly as a
	// YAML `window:` block does — this is what lets a step say `wait_until: window`
	// without repeating the class.
	if spec.script.Window == nil && (spec.sel.Class != "" || spec.sel.Title != "") {
		spec.script.Window = &automation.WindowTarget{Class: spec.sel.Class, Title: spec.sel.Title}
	}

	if err := validate(spec.script.Steps); err != nil {
		return nil, badRequestToAPI(err)
	}
	if apiErr := a.guardInput(spec.script.Steps); apiErr != nil {
		return nil, apiErr
	}

	// An action that needs an X window against a backend that has none is refused
	// here, before anything runs — the request knows its steps (inline or from the
	// script), so the agent gets the named refusal instead of a mid-run step error.
	// The engine keeps its own guard for what this static scan cannot see.
	if !target.HasXWindows(spec.backend) {
		if s, ok := automation.FirstX11OnlyStep(spec.script.Steps); ok {
			return nil, x11OnlyActionError(s.Action, spec.backend)
		}
		for _, fn := range spec.script.Functions {
			if s, ok := automation.FirstX11OnlyStep(fn); ok {
				return nil, x11OnlyActionError(s.Action, spec.backend)
			}
		}
	}

	if background && isUnbounded(req.Timeout) {
		spec.timeout = 0
	} else {
		timeout, apiErr := a.runTimeout(req.Timeout)
		if apiErr != nil {
			return nil, apiErr
		}
		spec.timeout = timeout
	}
	if spec.display != "" {
		tc.Display = spec.display
	} else {
		spec.display = tc.Display
	}
	spec.script.Target = &tc
	return spec, nil
}

// x11OnlyActionError names the action and the backend, so an agent can act on
// it — drop the step or switch backend — instead of guessing why a device run
// refuses to start.
func x11OnlyActionError(action, backend string) *APIError {
	return newAPIError(http.StatusBadRequest, codeBadRequest,
		"action %q needs an x11 or vfb backend; this run targets %q — a non-x11 backend cannot use window, window_state, if_window, or wait_until with wait_for window/window_gone",
		action, backend)
}

// perform resolves the target window under a RESOLVE-PHASE pointer lock, drops
// that lock to queue for the in-process pointer gate, takes the lock again once
// the gate is its own (so the second activation is covered too), and runs:
// gate first, flock second. The lock it hands to RunSteps covers the target
// resolution only — from the first step on, every leaf action takes and releases
// the pointer for itself (pkg/automation/display_lock.go).
//
// onLog receives every line as it is produced (nil for a caller that only wants the
// final trace); ctx bounds the wait for the pointer gate, not the run itself.
func (a *automationAPI) perform(ctx context.Context, spec *runSpec, onLog func(string, ...interface{})) (*automation.RunResult, *automation.RunError, *APIError) {
	// The X plumbing runs only for the backend that has an X display. On adb/wda/
	// vnc/vfb there is no X connection to open and no window to look up, and
	// doing it anyway made every non-x11 request die as 503 no_display before its
	// backend was ever consulted. The in-process pointer gate stays for ALL
	// backends: the daemon models one display and one pointer, so a device run
	// still does not interleave with an x11 run (conservative, but the alternative
	// is two runs typing into whatever the focus stack says).
	var xu *xgbutil.XUtil
	winID := uint32(0)

	// perform resolves (and may raise/focus) a window BEFORE it queues for the
	// in-process pointer gate, so it first takes the cross-process pointer lock
	// (pkg/automation/display_lock.go): that lookup's launch/pid/class/title
	// branches raise and focus a window, and focus must not move while another
	// PROCESS (a CLI bot, a second daemon) owns the pointer — the ordering wart
	// the old comment on lookup apologised for. The two locks are different tools
	// and both stay: the in-process gate queues HTTP callers inside this daemon
	// (fair, cancellable FIFO); the flock serialises whole processes on one
	// display, which a channel in one process cannot see.
	//
	// Ordering: this resolve-phase lock is DROPPED before the gate wait below and
	// re-taken once the gate is held, so no path in the program ever waits for
	// the gate while owning the flock — the leaf actions of the run holding the
	// gate take the flock themselves, and a cycle needs both directions. See the
	// ordering note at the top of pkg/automation/display_lock.go.
	//
	// spec.display may be "" — the policy (pointerLockKey) then falls back to
	// $DISPLAY for x11 and to "no lock" for the backends whose input never
	// crosses the host X pointer (adb/wda/vnc; see display_lock.go). It also
	// means a `vfb` script whose display is auto-picked takes no lock here at all:
	// nothing else can even address that server, and RunSteps locks (per resolve
	// and per action) whatever display the script itself names.
	acquireResolveLock := func() (*automation.DisplayLock, *APIError) {
		dl, err := automation.AcquireDisplayLockFor(ctx, a.cfg, spec.backend, spec.display)
		if err != nil {
			var held *automation.PointerLockHeldError
			switch {
			case errors.As(err, &held):
				// Same wire answer as a gate timeout: one code for "someone else has
				// the pointer", whichever lock said so.
				return nil, newAPIError(http.StatusTooManyRequests, codeBusy, "%v", held)
			case ctx.Err() != nil:
				// The wait was cut short because the client hung up; the gate's own
				// queue answers the same way (429, "gave up waiting").
				return nil, newAPIError(http.StatusTooManyRequests, codeBusy,
					"the request was cancelled while waiting for the pointer on %s (%v)", spec.display, ctx.Err())
			default:
				// Fail closed: no lock, no injection.
				return nil, newAPIError(http.StatusInternalServerError, codeXError, "%v", err)
			}
		}
		return dl, nil
	}

	dlock, lockErr := acquireResolveLock()
	if lockErr != nil {
		return nil, nil, lockErr
	}
	// Idempotent (sync.Once): once RunSteps has taken the lock over for the
	// resolve phase, these become no-ops whether or not anything released it.
	defer dlock.Release()

	if spec.isX11() {
		var err error
		xu, err = automation.Connect(spec.display)
		if err != nil {
			return nil, nil, newAPIError(http.StatusServiceUnavailable, codeNoDisplay, "%v", err)
		}
		defer xu.Conn().Close()

		// Resolution happens before the in-process gate (so a request for a window
		// that does not exist fails without queueing behind an unrelated run inside
		// this daemon) but INSIDE a cross-process pointer lock — the old ordering,
		// where the activating lookup ran before any lock or queue existed, meant a
		// doomed request could steal focus while another process owned the pointer;
		// that wart is what the acquisition order now prevents. The lock is dropped
		// again before the gate wait (see below) and re-taken after it. The lookup
		// is NOT wholly read-only: only the id-based selectors and the NoActivate
		// path just look. The title/class/pid (and launch) paths call
		// resolveAndActivateWindow, which raises and focuses the window while
		// resolving. The `raise` below the gate is the SECOND activation, and it
		// exists so focus follows the run that owns the pointer, not a resolution
		// that happened before anyone queued.
		var apiErr *APIError
		winID, apiErr = spec.sel.lookup(xu)
		if apiErr != nil {
			return nil, nil, apiErr
		}
	}

	// Drop the resolve-phase lock BEFORE queueing for the in-process gate: a
	// request that owns the pointer while it waits in this daemon's queue could be
	// waiting for the run that holds the gate, which is itself waiting for the
	// pointer (its leaf actions take it one by one). The lock is re-taken right
	// after the gate is ours, so this run's activation stays covered and the two
	// waits cannot form a cycle.
	dlock.Release()

	release, apiErr := a.gate(ctx)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	defer release()

	// Inside the gate: take the pointer lock again — for the second activation
	// and as the run's RESOLVE-phase lock — and hand it to RunSteps, which
	// releases it as soon as the target is resolved. From the first step on, every
	// leaf action takes and drops the pointer for itself (withPointerLock), which
	// is what keeps a `forever: true` body from owning the display: the second
	// acquisition can only conflict with another PROCESS (the gate is held), and a
	// CLI bot never queues here, so the wait is bounded and honest.
	dlock, lockErr = acquireResolveLock()
	if lockErr != nil {
		return nil, nil, lockErr
	}
	// A NEW object, so a new deferred Release (the defer above captured the first
	// lock, which is already gone; Release is idempotent either way). RunSteps
	// releases this one after it has resolved the target, and the steps re-take
	// the pointer per action from then on.
	defer dlock.Release()

	// Only now is it safe to move the window manager's attention: this run owns the
	// pointer from here on.
	if xu != nil {
		spec.sel.raise(xu, winID)
	}

	token := automation.NewRunToken("")
	a.runs.Register(token)
	defer a.runs.Unregister(token.ID)

	if spec.stop != nil {
		// Bridge the caller's stop channel to the token, retiring the bridge when
		// the run ends so a parked goroutine cannot accumulate per run.
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			select {
			case <-spec.stop:
				token.Cancel()
			case <-token.Done():
			case <-finished:
			}
		}()
	}

	res, runErr := automation.RunSteps(automation.RunOptions{
		Script:        spec.script,
		WindowID:      winID,
		Config:        a.cfg,
		ScriptDir:     spec.scriptDir,
		SeedVars:      spec.vars,
		SeedLastFound: spec.seedFound,
		Timeout:       spec.timeout,
		StopOnError:   spec.stopOnError,
		// `no_activate` on the request means the same thing for the whole run as it
		// does on one step: this run does not touch the window manager's focus, ever.
		ActivateClicks: !spec.sel.NoActivate,
		// HTTP is MappedOnly EVERYWHERE — a script's `window:` block re-resolves
		// through OpenTarget here, and an agent's request must never end up bound
		// to a minimized window's stale geometry (that binding is the CLI's, where
		// a human watches the "(minimized)" log line). Set by the transport, not
		// derived from StrictWindow: this call site does not set StrictWindow (a
		// miss of the script's own selector warns and continues, as the YAML path
		// always did), and that must not imply the minimized fallback.
		WindowPolicy: automation.MappedOnly,
		// The pointer lock this function took INSIDE the gate (nil when the policy
		// says none): RunSteps must not open the file a second time while it is
		// held — flock conflicts across open file descriptions even within one
		// process, so a second open would make the run wait for its own holder.
		// It is a RESOLVE-phase lock: RunSteps hands it back once the target
		// exists and the steps re-take it one action at a time. The gate above
		// stays: it owns the queueing between HTTP callers inside this daemon.
		HeldDisplayLock: dlock,
		OnLog:           onLog,
		Token:           token,
	})
	return res, runErr, nil
}

// scriptDisplay and scriptClassTitle read the selectors a script carries, so a
// request that names no window still targets the one the YAML names.
func scriptDisplay(script automation.Script) string {
	if script.Target != nil {
		return script.Target.Display
	}
	return ""
}

func scriptClassTitle(script automation.Script, req *ExecRequest) (string, string) {
	class, title := req.Class, req.Title
	if script.Window != nil {
		if class == "" {
			class = script.Window.Class
		}
		if title == "" {
			title = script.Window.Title
		}
	}
	return class, title
}

func isUnbounded(spec string) bool {
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "none", "unlimited", "forever", "0", "0s":
		return true
	}
	return false
}

// runTimeout applies the documented precedence: the request asks, the
// configuration caps.
func (a *automationAPI) runTimeout(spec string) (time.Duration, *APIError) {
	if spec == "" {
		spec = defaultExecTimeout.String()
	}
	d, err := time.ParseDuration(spec)
	if err != nil {
		return 0, newAPIError(http.StatusBadRequest, codeBadRequest, "invalid timeout %q: %v", spec, err)
	}
	if d <= 0 {
		return 0, newAPIError(http.StatusBadRequest, codeBadRequest, "timeout must be positive, got %q", spec)
	}
	ceiling := time.Duration(a.cfg.APIMaxRunDurationSeconds) * time.Second
	if ceiling > 0 && d > ceiling {
		return ceiling, nil
	}
	return d, nil
}

// ScreenshotRequest is the body of POST /automation/screenshot.
type ScreenshotRequest struct {
	TargetSelector
	Output         string `json:"output,omitempty"`
	Region         string `json:"region,omitempty"`
	Inline         bool   `json:"inline,omitempty"`
	MaxInlineBytes int    `json:"max_inline_bytes,omitempty"`
}

type screenshotResponse struct {
	Status    string `json:"status"`
	Path      string `json:"path"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Bytes     int    `json:"bytes"`
	MIME      string `json:"mime,omitempty"`
	Base64    string `json:"base64,omitempty"`
	Encoding  string `json:"encoding,omitempty"`
	Truncated bool   `json:"truncated"`
	WindowID  uint32 `json:"window_id,omitempty"`
	Title     string `json:"window_title,omitempty"`
}

func (a *automationAPI) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req ScreenshotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "bad request body: %v", err))
		return
	}

	// The same rule as a `screenshot` step: a relative output path may not escape
	// output_dir, and the refusal belongs here as a 400 rather than arriving later as a
	// capture failure with an x_error status.
	if req.Output != "" {
		if _, err := automation.ResolveOutputPath(req.Output, a.cfg.OutputDir); err != nil {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "%v", err))
			return
		}
	}

	xu, err := automation.Connect(req.Display)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusServiceUnavailable, codeNoDisplay, "%v", err))
		return
	}
	defer xu.Conn().Close()

	// No input gate here, and no raise: a capture injects nothing and xcbgrab reads
	// the window's own drawable, so an occluded window captures perfectly well and
	// the request has no business changing the user's focus. An agent can watch the
	// screen while a click sequence is queued behind it.
	winID, apiErr := req.TargetSelector.lookup(xu)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	tgt, resolvedID, err := automation.OpenTarget(automation.TargetSpec{
		Display:         req.Display,
		Backend:         "x11",
		WindowID:        winID,
		AllowUnresolved: false,
		Config:          a.cfg,
	})
	if err != nil {
		writeAPIError(w, targetErrorToAPI(err))
		return
	}
	defer func() { _ = tgt.Close() }()

	shot, err := automation.CaptureTo(tgt, automation.ShotSpec{
		Output: req.Output,
		Region: req.Region,
		Config: a.cfg,
	})
	if err != nil {
		writeAPIError(w, targetErrorToAPI(err))
		return
	}

	resp := screenshotResponse{Status: "success", Path: shot.Path, Width: shot.Width, Height: shot.Height, Bytes: shot.Bytes, WindowID: resolvedID}
	if info, err := automation.DescribeWindowFromTarget(tgt, resolvedID); err == nil {
		resp.Title = info.Title
	}

	if req.Inline {
		data, err := os.ReadFile(shot.Path)
		if err != nil {
			writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "cannot read back %s: %v", shot.Path, err))
			return
		}
		// One shared rule for the cap (automation.InlineLimitBytes): the same
		// api_max_inline_bytes the step path and POST /screenshot apply, measured on
		// the base64 text, with the config default as the only default.
		limit := automation.InlineLimitBytes(a.cfg, req.MaxInlineBytes)
		explicit := req.MaxInlineBytes
		resp.MIME = "image/png"
		resp.Encoding = "base64"
		if automation.Base64OverCap(len(data), limit) {
			if explicit > 0 {
				// The caller named a budget for the bytes it asked for; saying
				// "here is a file path instead" with a 200 would bury that.
				writeAPIError(w, newAPIError(http.StatusRequestEntityTooLarge, codeTooLarge,
					"%s is %d bytes; its base64 (%d) is over max_inline_bytes=%d; the file is still written at this path",
					shot.Path, len(data), base64.StdEncoding.EncodedLen(len(data)), limit))
				return
			}
			// The configuration ceiling: keep the 200 and the path.
			resp.Truncated = true
		} else {
			resp.Base64 = base64.StdEncoding.EncodeToString(data)
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

type windowsResponse struct {
	Status       string                  `json:"status"`
	ActiveWindow uint32                  `json:"active_window_id,omitempty"`
	Windows      []automation.WindowInfo `json:"windows"`
	Count        int                     `json:"count"`
}

func (a *automationAPI) handleWindows(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	xu, apiErr := connectQuery(r, a.cfg)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	defer xu.Conn().Close()

	windows, err := automation.ListWindows(xu)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "list windows: %v", err))
		return
	}
	resp := windowsResponse{Status: "success", Windows: windows, Count: len(windows)}
	if id, err := automation.ActiveWindowID(xu); err == nil {
		resp.ActiveWindow = id
	}
	writeJSON(w, http.StatusOK, resp)
}

type windowResponse struct {
	Status string                `json:"status"`
	Window automation.WindowInfo `json:"window"`
	// Candidates lists every match when a class/title query is ambiguous, so an
	// agent can re-ask with an id instead of guessing.
	Candidates []automation.WindowInfo `json:"candidates,omitempty"`
}

func (a *automationAPI) handleWindow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	xu, apiErr := connectQuery(r, a.cfg)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	defer xu.Conn().Close()

	q := r.URL.Query()
	if raw := q.Get("id"); raw != "" {
		id, err := parseWindowID(raw)
		if err != nil {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "id %q is not a hex (0x…) or decimal window id", raw))
			return
		}
		info, err := automation.DescribeWindow(xu, id)
		if err != nil {
			writeAPIError(w, newAPIError(http.StatusNotFound, codeWindowNotFound, "%v", err))
			return
		}
		writeJSON(w, http.StatusOK, windowResponse{Status: "success", Window: info})
		return
	}

	class, title := q.Get("class"), q.Get("title")
	pid, _ := strconv.Atoi(q.Get("pid"))
	if class == "" && title == "" && pid == 0 {
		writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest, "one of id, class, title or pid is required"))
		return
	}

	// FindWindow applies the shared largest-match, MappedOnly rule (the same
	// resolver a YAML selector runs under AllowMinimized); the candidates list
	// is the disambiguation an agent needs when several windows share a title.
	info, err := automation.FindWindow(xu, class, title, pid)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusNotFound, codeWindowNotFound, "%v", err))
		return
	}
	resp := windowResponse{Status: "success", Window: info}
	if all, err := automation.ListWindows(xu); err == nil {
		sel := &automation.WindowTarget{Title: title, Class: class}
		for _, cand := range all {
			if pid > 0 && cand.PID != pid {
				continue
			}
			if (title != "" || class != "") && !automation.MatchWindowTitleClass(cand, sel) {
				continue
			}
			resp.Candidates = append(resp.Candidates, cand)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

type stateResponse struct {
	Status        string                  `json:"status"`
	Display       string                  `json:"display"`
	Screens       []automation.ScreenInfo `json:"screens"`
	ActiveWindow  *automation.WindowInfo  `json:"active_window,omitempty"`
	Pointer       automation.Point        `json:"pointer"`
	HeldButtons   []string                `json:"held_buttons"`
	DenyAPIInput  bool                    `json:"deny_api_input"`
	ActiveRuns    []string                `json:"active_runs"`
	MaxRunSeconds int                     `json:"max_run_seconds"`
}

// handleState never takes the gate: it is how an agent checks whether the desktop
// is sane while a run holds the pointer, so it must always be answerable.
func (a *automationAPI) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	xu, apiErr := connectQuery(r, a.cfg)
	if apiErr != nil {
		writeAPIError(w, apiErr)
		return
	}
	defer xu.Conn().Close()

	displayName := r.URL.Query().Get("display")
	if displayName == "" {
		displayName = os.Getenv("DISPLAY")
	}
	state, err := automation.DescribeDisplayOn(xu, displayName)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusInternalServerError, codeXError, "display state: %v", err))
		return
	}
	resp := stateResponse{
		Status:        "success",
		Display:       state.Display,
		Screens:       state.Screens,
		ActiveWindow:  state.Active,
		Pointer:       state.Pointer,
		HeldButtons:   []string{},
		DenyAPIInput:  a.cfg.DenyAPIInput,
		ActiveRuns:    a.runs.Active(),
		MaxRunSeconds: a.cfg.APIMaxRunDurationSeconds,
	}
	if _, held, err := automation.PointerState(xu); err == nil {
		resp.HeldButtons = held
	}
	writeJSON(w, http.StatusOK, resp)
}

type abortResponse struct {
	Status          string   `json:"status"`
	Aborted         int      `json:"aborted"`
	RunIDs          []string `json:"run_ids,omitempty"`
	ReleasedButtons bool     `json:"released_buttons"`
}

// handleAbort is deliberately not queued behind the gate it escapes: a hung run is
// exactly the situation in which the gate is held.
func (a *automationAPI) handleAbort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Optional body: {"run_id":"r7"} cancels that run only. Without it, or with an
	// empty body, this means "stop everything that is going, and everything that
	// would otherwise restart forever": in-flight runs plus looping background runs
	// (see the else-branch below). A single-pass background run is the one thing a
	// body-less abort leaves alone — it ends on its own — so name those by id.
	var body struct {
		RunID string `json:"run_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil && body.RunID == "" {
		// A body that is absent or not JSON is the documented "abort everything"
		// request, so a parse failure must not reject it.
		body.RunID = ""
	}

	var ids []string
	if body.RunID != "" {
		// A background run (POST /automation/run) is not in the token registry under
		// its own id, so try that table first: "abort the bot I started" must work by
		// the id the start response gave back.
		if br := a.async.get(body.RunID); br != nil {
			if br.abort() {
				ids = []string{body.RunID}
			}
			// Already finished: report success with nothing aborted rather than an
			// error that looks like a typo.
		} else if !a.runs.Abort(body.RunID) {
			writeAPIError(w, newAPIError(http.StatusBadRequest, codeBadRequest,
				"no run with id %q (in flight: %v)", body.RunID, a.runs.Active()))
			return
		} else {
			ids = []string{body.RunID}
		}
	} else {
		ids = a.runs.AbortAll()
		// "Stop everything" now reaches *looping* background runs too. It used to
		// exempt every background run — "must not silently kill the automation
		// someone left running on purpose" — but a loop restarts itself forever, so
		// an abort that skipped it left the one kind of job no ordinary command could
		// end outside the reach of the ordinary abort (a `loop:true` body can re-write
		// a file or re-run a program indefinitely). A single-pass background run still
		// ends on its own and is still stopped by name: see ZEN_CAP_SERVER_API.md.
		ids = append(ids, a.async.abortLoops()...)
	}

	// Cancelling the token stops the run at its next check; the buttons come free
	// in case it was interrupted between a press and its release.
	display := r.URL.Query().Get("display")
	if display == "" {
		display = os.Getenv("DISPLAY")
	}
	released, err := automation.ReleasePointerButtons(display)
	if err != nil {
		writeAPIError(w, newAPIError(http.StatusServiceUnavailable, codeNoDisplay, "aborted %d run(s) but could not release buttons: %v", len(ids), err))
		return
	}
	writeJSON(w, http.StatusOK, abortResponse{Status: "success", Aborted: len(ids), RunIDs: ids, ReleasedButtons: released})
}

// connectQuery opens the display named in ?display= (or the daemon's own).
func connectQuery(r *http.Request, cfg *config.Config) (*xgbutil.XUtil, *APIError) {
	display := r.URL.Query().Get("display")
	xu, err := automation.Connect(display)
	if err != nil {
		return nil, newAPIError(http.StatusServiceUnavailable, codeNoDisplay, "%v", err)
	}
	return xu, nil
}

// badRequestToAPI keeps the specific code an agent can act on: "fix this action
// name" is not the same advice as "your JSON is malformed".
func badRequestToAPI(err error) *APIError {
	msg := err.Error()
	code := codeBadRequest
	if strings.Contains(msg, "unknown action") {
		code = codeUnknownAction
	}
	return newAPIError(http.StatusBadRequest, code, "%v", err)
}

// runErrorToAPI is the one place engine codes become HTTP statuses.
func runErrorToAPI(e *automation.RunError) *APIError {
	switch e.Code {
	case automation.CodeWindowGone:
		return newAPIError(http.StatusConflict, codeWindowGone, "%v", e)
	case automation.CodeTimeout:
		return newAPIError(http.StatusGatewayTimeout, codeTimeout, "%v", e)
	case automation.CodeAborted:
		// The caller asked for this; it is not a server error.
		return newAPIError(http.StatusOK, codeAborted, "%v", e)
	case automation.CodeWindowMissing:
		return newAPIError(http.StatusNotFound, codeWindowNotFound, "%v", e)
	case automation.CodeBadRequest:
		return badRequestToAPI(e)
	case automation.CodePointerBusy:
		// The cross-process pointer lock timed out inside the engine (a CLI bot or
		// another daemon holds the display). The SAME wire code the in-process gate
		// uses: an agent gets one answer for "someone else has the pointer".
		return newAPIError(http.StatusTooManyRequests, codeBusy, "%v", e)
	case automation.CodeDanglingGoto:
		return newAPIError(http.StatusBadRequest, codeDanglingGoto, "%v", e)
	case automation.CodeXError:
		return newAPIError(http.StatusInternalServerError, codeXError, "%v", e)
	default:
		return newAPIError(http.StatusInternalServerError, codeStepFailed, "%v", e)
	}
}

// targetErrorToAPI maps an OpenTarget/CaptureTo failure, which is a plain error
// unless the engine already typed it.
func targetErrorToAPI(err error) *APIError {
	if re, ok := err.(*automation.RunError); ok {
		return runErrorToAPI(re)
	}
	if strings.Contains(err.Error(), "no display") || strings.Contains(err.Error(), "cannot open display") {
		return newAPIError(http.StatusServiceUnavailable, codeNoDisplay, "%v", err)
	}
	return newAPIError(http.StatusInternalServerError, codeXError, "%v", err)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encoding failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeAPIError(w http.ResponseWriter, e *APIError) {
	if e == nil {
		return
	}
	status := e.Status
	if status == 0 {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, map[string]string{"status": "error", "error": e.Error(), "code": e.Code})
}
