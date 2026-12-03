// server.go is blueprint row 23: the Server value, the route wiring, the
// parent-shaped envelopes and the parameter parsers. Handler() uses Go 1.22+
// http.ServeMux METHOD+WILDCARD patterns ("DELETE /pins/{id}"), so there is
// no router dependency.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"autobox/board"
	"autobox/sandbox"
	"autobox/spec"
)

// Config is what row 28 injects when it wires the server into the binary.
// Every field is optional except what the endpoint that uses it needs; the
// zero Config is test-usable (log discarded, no shutdown hook).
type Config struct {
	// Addr / Display / Version are echoed by GET /health (the READY facts).
	Addr    string // what /health reports as `http` (the bound address)
	Display string // $DISPLAY the window lives on
	Version string // build version for /health
	// ImagesRoot / UploadDir are the two filesystem roots POST /pins and
	// POST /board resolve an `image` reference against (spec.ResolveImage),
	// and what GET /images lists. UploadDir "" => spec.DefaultUploadDir()
	// is created lazily on the first POST /images (§4.2).
	ImagesRoot string
	UploadDir  string
	// ReadyFile is deleted by POST /shutdown (row 28 CREATES it via
	// sandbox.Prime; a stopped fixture must not keep advertising itself to
	// a script grepping the file).
	ReadyFile string
	// Cancel is the run-context CancelFunc POST /shutdown calls after the
	// reply is flushed (row 28: reply, flush, then the same orderly
	// teardown as SIGTERM — no os.Exit from a handler).
	Cancel context.CancelFunc
	// Flush is the -report/stdout flush hook POST /shutdown calls after the
	// reply is flushed and before Cancel (row 28's bufio writers).
	Flush func()
	// Log receives one structured line per request (debug) and one per
	// failed reply (warn). nil => discarded, so tests stay quiet.
	Log *slog.Logger
}

// Server owns the HTTP surface. It holds NO board state: the scene lives in
// the sandbox owner, the only mutable api state is the event-clear cursor
// (see resetEventCursor's comment in handlers.go).
type Server struct {
	sb      *sandbox.Sandbox
	cfg     Config
	lim     spec.Limits
	log     *slog.Logger
	started time.Time

	// Event-clear cursor (soft DELETE /events / POST /reset). Deviation,
	// reported: board.EventRing has no Clear and the sandbox forbids
	// swapping the owner's ring from here (a parked /events/wait holds the
	// ring pointer; the gesture machine mirrors held buttons into it). So a
	// clear hides events with seq < clearedThrough instead of destroying
	// them, and hides them from EVERY reader (GET /events, /events/last,
	// /events/wait, /health). The clear is reported by its OWN field,
	// `cleared_through_seq`; it is never folded into `dropped`, which stays
	// the ring's real eviction count (review 5a: the fold made
	// `dropped: 5` contradict a quiet eventsOverflow).
	mu             sync.Mutex
	clearedThrough uint64 // events with seq < clearedThrough are hidden
}

// New builds the Server. l is the spec.Limits every body/param/image cap is
// enforced against (zero fields get spec.DefaultLimits via WithDefaults).
func New(sb *sandbox.Sandbox, cfg Config, l spec.Limits) *Server {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Server{
		sb:      sb,
		cfg:     cfg,
		lim:     l.WithDefaults(),
		log:     cfg.Log,
		started: time.Now(),
	}
}

// ---------------------------------------------------------------- envelopes

// writeJSON mirrors the parent's helper (api_automation.go:1432): marshal,
// set Content-Type, write status, write body.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encoding failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeError mirrors the parent's writeAPIError (api_automation.go:1443):
// {"status":"error","error":...,"code":...}.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"status": "error", "error": msg, "code": code})
}

// writeErrorExtra is writeError plus the few codes §4.3 requires to carry
// data: 504 sandbox_timeout {queued_ops,last_op}; the three envelope keys
// keep their exact shape and the extras are added beside them.
func writeErrorExtra(w http.ResponseWriter, status int, code, msg string, extra map[string]any) {
	body := map[string]any{"status": "error", "error": msg, "code": code}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

// apiError is the internal error carrying the reply an handler (or an owner
// closure) wants: status + code + message, plus optional extra keys.
type apiError struct {
	status int
	code   string
	msg    string
	extra  map[string]any
}

func (e *apiError) Error() string { return e.msg }

func newAPIError(status int, code, format string, args ...any) *apiError {
	return &apiError{status: status, code: code, msg: fmt.Sprintf(format, args...)}
}

// classify maps anything an op or a resolver returned to an envelope. The
// vocabulary is §4.3's: 400/404/405/408/409/413/415/503/504.
func classify(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var to *sandbox.ErrOpTimeout
	if errors.As(err, &to) {
		// 504 carries queued_ops/last_op captured AT TIMEOUT TIME (§3).
		return &apiError{
			status: http.StatusGatewayTimeout,
			code:   "sandbox_timeout",
			msg:    to.Error(),
			extra:  map[string]any{"queued_ops": to.Queued, "last_op": to.LastOp},
		}
	}
	if errors.Is(err, sandbox.ErrRunStopped) {
		return newAPIError(http.StatusServiceUnavailable, "run_stopped", "sandbox owner goroutine has stopped: %v", err)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "MaxImageBytes"):
		return newAPIError(http.StatusRequestEntityTooLarge, "limit_image_bytes", "%v", err)
	case strings.Contains(msg, "MaxImageDim"), strings.Contains(msg, "MaxImagePixels"):
		return newAPIError(http.StatusRequestEntityTooLarge, "limit_image_bytes", "%v", err)
	case strings.Contains(msg, "MaxPins"):
		return newAPIError(http.StatusRequestEntityTooLarge, "limit_max_pins", "%v", err)
	case strings.Contains(msg, "MaxZonesPerPin"):
		return newAPIError(http.StatusRequestEntityTooLarge, "limit_max_zones_per_pin", "%v", err)
	case strings.Contains(msg, "undecodable_image_source"):
		return newAPIError(http.StatusUnsupportedMediaType, "undecodable_image_source", "%v", err)
	case strings.Contains(msg, "image_not_permitted"):
		return newAPIError(http.StatusBadRequest, "image_not_permitted", "%v", err)
	case strings.Contains(msg, "image_not_found"):
		return newAPIError(http.StatusBadRequest, "image_not_found", "%v", err)
	}
	return newAPIError(http.StatusInternalServerError, "internal_error", "%v", err)
}

// fail writes the classified error and logs it.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.failWith(w, r, err, http.StatusInternalServerError)
}

// failWith is fail with a fallback status for errors classify cannot place:
// handlers that failed on CLIENT-supplied data (a body, an image reference)
// pass 400 so a spec error we forgot to name cannot look like a server bug.
func (s *Server) failWith(w http.ResponseWriter, r *http.Request, err error, fallback int) {
	ae := classify(err)
	if ae.status == http.StatusInternalServerError && ae.code == "internal_error" {
		ae = newAPIError(fallback, "bad_request", "%v", err)
	}
	if ae.extra != nil {
		writeErrorExtra(w, ae.status, ae.code, ae.msg, ae.extra)
	} else {
		writeError(w, ae.status, ae.code, ae.msg)
	}
	s.log.Warn("api", "method", r.Method, "path", r.URL.Path, "status", ae.status, "code", ae.code, "err", ae.msg)
}

// readyErr is the 503 not_ready gate: content endpoints answer only after
// the first Present+Sync (§2.3's `served` flag). /health, /actions,
// POST /shutdown and the image store/list are exempt.
func (s *Server) readyErr() *apiError {
	if !s.sb.Ready() {
		return newAPIError(http.StatusServiceUnavailable, "not_ready",
			"the board has not completed its first Present+Sync yet (READY/ready-file not out); GET /health reports ready")
	}
	return nil
}

// ---------------------------------------------------------------- body/params

// decode reads a JSON request body the parent's way (api_automation.go:590):
// http.MaxBytesReader at Limits.MaxRequestBodyBytes BEFORE reading, strict
// unknown-field rejection (the YAML side is KnownFields(true); a POST body is
// the same shape and gets the same rule).
func (s *Server) decode(w http.ResponseWriter, r *http.Request, into any) error {
	r.Body = http.MaxBytesReader(w, r.Body, int64(s.lim.MaxRequestBodyBytes))
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || strings.Contains(err.Error(), "request body too large") {
			return newAPIError(http.StatusRequestEntityTooLarge, "limit_body_bytes",
				"request body exceeds Limits.MaxRequestBodyBytes (%d bytes); upload big artwork with POST /images image_b64 in one file per call, or raise the limit", s.lim.MaxRequestBodyBytes)
		}
		return newAPIError(http.StatusBadRequest, "bad_request", "bad request body: %v", err)
	}
	return nil
}

// parseSeq: strconv.Atoi (never fmt.Sscanf — "1e3" is a 400, not a 1),
// bounds named in the message, pattern api_run.go:1081-1090.
func parseSeq(q url.Values, name string) (uint64, error) {
	str := q.Get(name)
	if str == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(str)
	if err != nil {
		return 0, newAPIError(http.StatusBadRequest, "bad_request", "%s must be a non-negative integer, got %q", name, str)
	}
	if n < 0 {
		return 0, newAPIError(http.StatusBadRequest, "bad_request", "%s must be >= 0, got %d (bound: 0..)", name, n)
	}
	return uint64(n), nil
}

// parseLimit parses an int query param against an inclusive bound; the 400
// names the bound.
func parseLimit(q url.Values, name string, def, min, max int) (int, error) {
	str := q.Get(name)
	if str == "" {
		return def, nil
	}
	n, err := strconv.Atoi(str)
	if err != nil {
		return 0, newAPIError(http.StatusBadRequest, "bad_request", "%s must be an integer, got %q", name, str)
	}
	if n < min || n > max {
		return 0, newAPIError(http.StatusBadRequest, "bad_request", "%s must be %d..%d, got %d", name, min, max, n)
	}
	return n, nil
}

// parseKind parses ?kind= via board.ParseKinds; "" is the match-all nil set.
// The 400 lists every accepted kind (ParseKinds' message).
func parseKind(q url.Values) (board.KindSet, error) {
	ks, err := board.ParseKinds(q.Get("kind"))
	if err != nil {
		return nil, newAPIError(http.StatusBadRequest, "bad_request", "%v", err)
	}
	return ks, nil
}

// parseDuration parses a Go-duration query param within bounds.
func parseDuration(q url.Values, name string, def, min, max time.Duration) (time.Duration, error) {
	str := q.Get(name)
	if str == "" {
		return def, nil
	}
	d, err := time.ParseDuration(str)
	if err != nil {
		return 0, newAPIError(http.StatusBadRequest, "bad_request", "%s must be a Go duration (e.g. 3s, 1500ms), got %q", name, str)
	}
	if d < min || d > max {
		return 0, newAPIError(http.StatusBadRequest, "bad_request", "%s must be %s..%s, got %s", name, min, max, d)
	}
	return d, nil
}

// ---------------------------------------------------------------- handler

// Handler builds the http.ServeMux from the SAME table /actions serves (one
// table, no drift) and wraps it so the mux's own 405 answer wears the error
// envelope.
func (s *Server) Handler() http.Handler {
	return statusRewriter{next: s.newMux()}
}

// newMux is split out so the S13 completeness test can probe the SAME mux
// production uses: for every routes() pattern, mux.Handler(r) must resolve
// to exactly that pattern (Go 1.27 ServeMux has no Walk/List — verified
// with `go doc net/http.ServeMux`).
func (s *Server) newMux() *http.ServeMux {
	mux := http.NewServeMux()
	for _, rd := range s.routes() {
		mux.HandleFunc(rd.pattern, rd.h)
	}
	return mux
}

// ---------------------------------------------------------------- 404/405 envelope
//
// The mux answers an unmatched path with a plain-text 404 and a wrong method
// with a bodyless 405 + Allow header. Both are rewritten into the standard
// JSON envelope here, so the ROUTER's answers obey the same contract as the
// handlers' — and no catch-all pattern is registered that would otherwise
// swallow the mux's own 405 detection.

type statusRewriter struct{ next http.Handler }

func (sr statusRewriter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	bw := &bufferedErr{ResponseWriter: w, status: http.StatusOK}
	sr.next.ServeHTTP(bw, r)
	bw.finish(r)
}

type bufferedErr struct {
	http.ResponseWriter
	status  int
	pending bool // status is a router 404/405 awaiting its body
	body    bytes.Buffer
}

func (b *bufferedErr) WriteHeader(code int) {
	b.status = code
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		b.pending = true
		return
	}
	b.ResponseWriter.WriteHeader(code)
}

func (b *bufferedErr) Write(p []byte) (int, error) {
	if b.pending {
		return b.body.Write(p)
	}
	return b.ResponseWriter.Write(p)
}

func (b *bufferedErr) Flush() {
	if f, ok := b.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (b *bufferedErr) finish(r *http.Request) {
	if !b.pending {
		return
	}
	// A handler that wrote its OWN 404/405 envelope passes through.
	if strings.HasPrefix(b.Header().Get("Content-Type"), "application/json") {
		b.ResponseWriter.WriteHeader(b.status)
		_, _ = b.ResponseWriter.Write(b.body.Bytes())
		return
	}
	if b.status == http.StatusMethodNotAllowed {
		writeError(b.ResponseWriter, b.status, "method_not_allowed",
			fmt.Sprintf("method %s not allowed for %s (allowed: %s)", r.Method, r.URL.Path, b.Header().Get("Allow")))
		return
	}
	writeError(b.ResponseWriter, b.status, "not_found",
		fmt.Sprintf("no route %s %s (GET /actions lists every route)", r.Method, r.URL.Path))
}
