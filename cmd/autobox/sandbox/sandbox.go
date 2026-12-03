// Package sandbox is autobox's owner goroutine (blueprint rows 19-21, plan
// §2.1/§3): the single place that mutates board.Board state, calls the
// Presenter (X requests) and publishes events. Every API handler reaches the
// board through Do/Peek, which enqueue a closure and block until the owner has
// run it — Do additionally blocks until the repaint's Present+Sync completed
// (the write barrier, FM1); Peek blocks only until the callback returned,
// painting nothing (the read barrier, FM2).
//
// Boundary rules:
//
//   - This package imports board, composite and the standard library ONLY.
//     It deliberately does NOT import xwindow: Presenter is D1's swap seam,
//     satisfied structurally by *xwindow.Window (the compile-time assertion
//     lives in cmd/autobox/live_sandbox_test.go, the one package that can
//     import both). It does NOT import net/http — the api (rows 23-26) is a
//     caller, not a friend.
//   - No package-level mutable state (§2.3): everything lives on *Sandbox.
//   - Only the owner goroutine (Run and the closures it runs) touches
//     Board/Content/Frame and the unguarded Sandbox fields. The accessors
//     that are safe from any goroutine (Queued, LastOp, Ready, Geometry,
//     Note, Raw, PresenterStopped) are mutex-guarded and say so.
package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"sync"
	"time"

	"autobox/board"
	"autobox/composite"
)

// Plan defaults (§3, §4.4). Exported because row 27's CLI help must quote the
// same numbers the loop enforces.
const (
	// DefaultMaxEventsPerWakeup is maxEventsPerWakeup from §3: drain raw
	// events first — a lost Expose is a wrong board.
	DefaultMaxEventsPerWakeup = 64
	// DefaultMaxRequestsPerWakeup is maxRequestsPerWakeup from §3: then
	// serve the queue — a drag's ~18 motions must not starve Do (FM20).
	DefaultMaxRequestsPerWakeup = 32
	// DefaultOpTimeout is --op-timeout (§3): the api turns a timeout into
	// 504 sandbox_timeout carrying queued_ops/last_op.
	DefaultOpTimeout = 5 * time.Second
	// DefaultRawBuffer is the raw-event channel capacity; the Pump blocks
	// when it fills (back-pressure, never drop, §3).
	DefaultRawBuffer = 256
	// DefaultOverlayEvents is how many recent events the overlay paints when
	// the overlay is on (Config.OverlayEvents).
	DefaultOverlayEvents = 16
)

// ErrOpTimeout is returned by Do/Peek when their wait for the owner expires
// (caller context deadline OR Config.OpTimeout, whichever comes first). The
// api (row 25) formats it as 504 {"code":"sandbox_timeout",
// "queued_ops":...,"last_op":...} — the two values are captured AT TIMEOUT
// TIME from the sandbox accessors, so a stuck owner is distinguishable from
// a merely busy one (§3).
type ErrOpTimeout struct {
	Op     string
	Queued int    // Queued() at expiry (may include this op if still queued)
	LastOp string // LastOp() at expiry
	Waited time.Duration
	// CtxExpired distinguishes "the caller's deadline died" (true) from
	// "--op-timeout elapsed" (false); the api may answer 499-vs-504 with it.
	CtxExpired bool
}

func (e *ErrOpTimeout) Error() string {
	why := "op timeout"
	if e.CtxExpired {
		why = "caller context expired"
	}
	return fmt.Sprintf("sandbox: op %q did not complete in %v (%s; queued_ops=%d last_op=%q)",
		e.Op, e.Waited.Round(time.Millisecond), why, e.Queued, e.LastOp)
}

// ErrRunStopped is delivered to requests that reach the queue after Run has
// exited (or are still queued when Run exits): the owner is gone and nobody
// will ever run the closure. The api maps it to 503 during shutdown.
var ErrRunStopped = errors.New("sandbox: owner goroutine stopped")

// ErrNotPrimed reports that Prime was called a second time (the bootstrap is
// idempotent; the ready flag is sticky, §2.3 "served ... once").
var ErrNotPrimed = errors.New("sandbox: already primed")

// Presenter is the ONLY way the sandbox (and through it, any handler closure)
// reaches the X server — D1's swap seam, blueprint row 19, exactly these six
// methods. *xwindow.Window satisfies it structurally; the compile-time
// assertion lives in cmd/autobox/live_sandbox_test.go (package main is the
// only import site for both).
//
// ALL SIX are owner-goroutine-only: they issue X requests, and the queue
// exists so that exactly one goroutine issues them — a Readback can then
// never be ordered inside a chunked Present (FM2).
type Presenter interface {
	// Present uploads the rect r of src (client coordinates) to the window.
	Present(src *image.RGBA, r image.Rectangle) error
	// Sync is the write barrier: one round-trip after which every prior
	// request of this connection is known-processed by the server.
	Sync() error
	// Readback returns the window's actual pixels for r.
	Readback(r image.Rectangle) (*image.RGBA, error)
	// LiveGeometry re-reads every geometry fact fresh (FM12).
	LiveGeometry() (board.Geometry, error)
	// Pointer returns the pointer in root AND client px and whether it is
	// over our client area (see board.PointerState for the membership rule).
	Pointer() (board.PointerState, error)
	// Focus returns the focus window id and the revert-to mode.
	Focus() (uint32, byte, error)
}

// Ctx is handed to a Do/Peek callback and executes on the owner goroutine
// (§2.1's fields verbatim, plus two documented read-only conveniences).
type Ctx struct {
	B       *board.Board // live board: mutate it; Do paints the dirty union afterwards
	P       Presenter    // the ONLY way to reach the X server from a handler
	Content *image.RGBA  // what was painted (never contains the overlay)
	Frame   *image.RGBA  // content + overlay; nil unless the overlay is on
	Now     time.Time    // the owner's clock at dispatch

	// Geo is the geometry as of THIS op. Both Do and Peek re-read
	// LiveGeometry() before invoking the callback, which is how §2.3's
	// "re-read on every Peek, never cached across a Peek" is enforced: a
	// handler can only ever see a Geo that was read for itself. Additive to
	// the plan's field list (the task's documented READ-ONLY convenience).
	Geo board.Geometry
	// GeoErr reports why Geo may be stale (LiveGeometry failed); nil when
	// Geo is fresh for this op. Peek surfaces it as the op's error.
	GeoErr error
}

// Config is row 19's listed fields (OverlayMode/Grid/Gesture/OpTimeout/
// MaxEventsPerWakeup/MaxRequestsPerWakeup/ReportFile/EventsLog) plus what
// S13/S14 realistically need; every addition carries a comment.
type Config struct {
	// OverlayMode: "" / "off" (default) | "events". While off, the on-screen
	// drawable never contains telemetry (§2.2, FM4): /board.png, /truth.png
	// and what zen-cap captures stay the same bytes.
	OverlayMode string
	// Grid N>0 draws an N-px grid into the OVERLAY layer only (row 12's
	// content/overlay split makes that structural, not a discipline).
	Grid int
	// Gesture configures the board.Machine; zero fields get board's §4.5
	// defaults.
	Gesture board.GestureCfg
	// OpTimeout bounds Do/Peek waits; 0 => DefaultOpTimeout (5 s, §3).
	OpTimeout time.Duration
	// MaxEventsPerWakeup / MaxRequestsPerWakeup: 0 => plan defaults 64/32.
	MaxEventsPerWakeup, MaxRequestsPerWakeup int
	// ReportFile: overwritten with the dummytarget-compatible last-click
	// line `click %d at root (%d,%d) window (%d,%d) button %d` (§4.4; the
	// format verify.sh:141 greps); "" disables.
	ReportFile string
	// EventsLog: NDJSON event log file, OFF by default (§4.4); "" disables.
	EventsLog string
	// Resample: composite algorithm for non-identity pins; "" => composite's
	// default (catmullrom). Additive: row 28's -resample flag must reach
	// composite.Options somewhere.
	Resample composite.Algorithm
	// Background carries the composite-side background options (Amount in
	// particular, which board.Background has no slot for). When Mode is
	// empty the board's own BG is used. Additive for the same reason.
	Background composite.Background
	// Alpha: pin-blend mode for composite ("" => over, row 12/FM16).
	Alpha composite.AlphaMode

	// --- additions (each required by a later row, documented):

	// RawBuffer: capacity of the channel Raw() hands the Pump;
	// 0 => DefaultRawBuffer (256, §3).
	RawBuffer int
	// RingCap: event-ring capacity New installs when Board.Ring is nil;
	// 0 => board.DefaultRingCap. The -max-events knob (FM19).
	RingCap int
	// OverlayEvents: how many recent events the overlay draws;
	// 0 => DefaultOverlayEvents (16).
	OverlayEvents int
	// Out: destination of EVENT/NOTE/CHECK/READY lines. nil => os.Stdout.
	// Tests capture it; row 28 may tee it into a log file.
	Out io.Writer
	// ReadyFile: after Prime the READY object is written here as JSON
	// (§4.4 "-ready-file holds the same object as JSON"); "" disables.
	ReadyFile string
	// Quiet suppresses the READY *line* Prime prints (row 28 prints its own
	// richer READY with the http=/spec=/pins= fields while keeping our
	// Ready() flag, -ready-file and the write barrier). Additive.
	Quiet bool
	// SkipPrime: Run will NOT perform the first Render+Present+Sync on
	// entry. Tests use it to control the bootstrap; S14 must leave it
	// false (that is the "READY after first Present+Sync" contract, §4.4).
	SkipPrime bool
	// Checker is the row-22 seam (see CheckInput/CheckView). nil => "no
	// checks": the cached ledger stays empty and Event.checks is [].
	Checker func(CheckInput) ([]CheckView, error)
	// EventHook runs on the owner goroutine after every emitted event has
	// been ringed, printed and reported. It exists so Live tests and row 28
	// can observe emission without polling the ring. It MUST NOT block for
	// long and MUST NOT call back into the sandbox. Additive.
	EventHook func(board.Event)
}

// CheckView is the sandbox's view of one ledger entry — the seam row 22 plugs
// into. It is deliberately NOT checks.Check (row 22 owns that type and its
// full field set); it is only what §2.3's consumers need: Event.Checks
// carries the IDs, stdout prints `CHECK <level> <id> <msg>`, /health can
// expose level+msg. Row 22 converts checks.Check → []CheckView.
type CheckView struct {
	ID     string // e.g. "pinClipped"
	Level  string // "info" | "warn" | "error" ("" => "warn")
	Msg    string // one-line description for the stdout CHECK line
	Hint   string // optional remediation text (appended to the line)
	Pin    string // pin id when the check concerns one pin (row 24 consumer)
	Active bool   // inactive entries are ignored entirely
}

// CheckInput is everything the row-22 Checker may read, assembled by the
// owner at every stamp (repaint, event append, Peek — §2.3). If row 22 needs
// more, this struct grows here; the Checker never reaches into Sandbox
// internals (there is nothing exported to reach).
//
// S12/S14 CONTRACT: the Checker returns the FULL current ledger (only active
// entries) as a pure function of CheckInput. It runs ON the owner goroutine
// and may issue X round-trips through in.P (duplicateClass, obscuredAbove,
// pointerOverPin, focusNotOurs) — keep it cheap, it runs per event batch and
// per Peek. An error is NOTE-logged, rate-limited, and the previous ledger
// stays cached. The sandbox deliberately does NOT pre-fetch Pointer/Focus:
// stamping runs on EVERY event (§2.3) and hidden QueryPointer/GetInputFocus
// round-trips per motion are the cost class this seam must not pay — a check
// that needs them calls in.P itself, so the cost is attributed.
type CheckInput struct {
	View      *board.View    // immutable board snapshot, geometry-stamped zones
	Geo       board.Geometry // the same geometry Ctx.Geo shows
	GeoErr    error          // why Geo may be stale
	Ring      board.RingStat // count/cap/first_seq/dropped (eventsOverflow)
	OurWin    uint32         // our window id (Geometry.WinID parsed when possible)
	OverlayOn bool           // overlay currently on
	Ready     bool           // first Present+Sync completed
	LastEvent *board.Event   // newest emitted event (nil when none yet)
	P         Presenter      // owner-thread X access for request-needing checks
}

// request is one queued Do/Peek — §2.1's "request{name, fn, done}".
type request struct {
	name string
	fn   func(*Ctx) error
	done chan error // buffered 2: fn error + optional geometry/present error
	peek bool

	mu        sync.Mutex
	abandoned bool // caller timed out; owner must skip fn
	counted   bool // queued-counter ownership (decrement exactly once)
}

func (r *request) abandon() {
	r.mu.Lock()
	r.abandoned = true
	r.mu.Unlock()
}

func (r *request) isAbandoned() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.abandoned
}

// Sandbox is the owner state. One instance per process. Unprotected fields
// are OWNER-ONLY; the mutex below guards the three values the api/CLI reads
// from other goroutines (the 504 fields, the ready flag, the geometry copy
// for shutdown reporting) plus the stdout writer (Note is exported).
type Sandbox struct {
	cfg     Config
	board   *board.Board
	p       Presenter
	machine *board.Machine

	raw  chan board.Raw // the Pump writes (via Raw()), Run is the only reader
	reqs chan *request  // Do/Peek enqueue; buffered 64
	dead chan struct{}  // closed when Run exits: senders must not enqueue

	presenterErr chan error // fed by PresenterStopped(); terminal for Run

	content *image.RGBA
	frame   *image.RGBA

	// Dirty bookkeeping (§2.3): the Board holds the content dirty rect; the
	// two fields below hold what a failing or clamped Present could not
	// deliver, so it is retried instead of being silently lost (the inverse
	// of FM8's "dirty cleared, pixels never arrive").
	pendingContent image.Rectangle // content rows still owed a paint
	overlayDirty   image.Rectangle // overlay-only repaint region (event marks)
	paintedOverlay image.Rectangle // client area where telemetry currently sits on screen

	geo    board.Geometry // guarded by mu; Ctx.Geo copies this AFTER a re-read
	geoErr error          // guarded by mu

	lastChecks    []string      // Event.Checks stamps (row 21); owner-only
	lastCheckView []CheckView   // full cached ledger; owner-only
	checkErr      error         // last Checker failure (NOTE-logged); owner-only
	lastEvent     *board.Event  // newest emitted event; owner-only
	overlayEvts   []board.Event // recent events the overlay draws (ring buffer, owner-only)
	clicks        uint64        // -report counter (dummytarget's 1-based `click %d`)
	fatalErr      error         // owner-only: a dead Sync round-trip (FM24) — Run returns it

	out     *bufio.Writer
	outMu   sync.Mutex      // guards out, notes, suppr, stopped-flag writes below
	notes   map[string]int  // stdout NOTE/CHECK rate limiter (§4.4): count per message
	suppr   map[string]bool // messages already suppressed after 8 prints
	logFile *os.File        // EventsLog, opened lazily on first event

	mu      sync.Mutex // guards: queued, lastOp, primed, readyAt, geo, stopped
	queued  int
	lastOp  string
	primed  bool
	readyAt time.Time
	stopped bool
}

// New builds the Sandbox. b must exist with its final W/H (Content/Frame are
// allocated from them; row 20 reallocates on size change). cfg zero fields
// get the plan defaults. New performs NO X round-trip (headless tests build
// a Sandbox around a fake presenter at leisure); the first op, Prime or Run
// reads the geometry.
func New(cfg Config, b *board.Board, p Presenter) (*Sandbox, error) {
	if b == nil {
		return nil, errors.New("sandbox: nil board")
	}
	if p == nil {
		return nil, errors.New("sandbox: nil presenter")
	}
	if b.W <= 0 || b.H <= 0 {
		return nil, fmt.Errorf("sandbox: board must have a positive size, got %dx%d", b.W, b.H)
	}
	if b.Ring == nil {
		b.Ring = board.NewEventRing(cfg.RingCap)
	}
	switch cfg.OverlayMode {
	case "", "off":
		cfg.OverlayMode = "off"
	case "events":
	default:
		return nil, fmt.Errorf("sandbox: OverlayMode %q invalid (accepted: off, events)", cfg.OverlayMode)
	}
	if cfg.MaxEventsPerWakeup <= 0 {
		cfg.MaxEventsPerWakeup = DefaultMaxEventsPerWakeup
	}
	if cfg.MaxRequestsPerWakeup <= 0 {
		cfg.MaxRequestsPerWakeup = DefaultMaxRequestsPerWakeup
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = DefaultOpTimeout
	}
	if cfg.RawBuffer <= 0 {
		cfg.RawBuffer = DefaultRawBuffer
	}
	if cfg.OverlayEvents <= 0 {
		cfg.OverlayEvents = DefaultOverlayEvents
	}
	out := cfg.Out
	if out == nil {
		out = os.Stdout
	}
	s := &Sandbox{
		cfg:          cfg,
		board:        b,
		p:            p,
		machine:      board.NewMachine(cfg.Gesture, b.Ring),
		raw:          make(chan board.Raw, cfg.RawBuffer),
		reqs:         make(chan *request, 64),
		dead:         make(chan struct{}),
		presenterErr: make(chan error, 1),
		out:          bufio.NewWriter(out),
		notes:        map[string]int{},
		suppr:        map[string]bool{},
	}
	// A fresh board gets a full-paint mark so the first repaint (Prime or a
	// Do before any Run — headless tests do exactly that) paints everything.
	b.MarkAll()
	s.reallocate()
	return s, nil
}

func (c Config) overlayOn() bool { return c.OverlayMode == "events" }

// Raw returns the raw-event ingest channel: the xwindow Pump writes it
// (`go w.Pump(ctx, sb.Raw())` — Pump takes chan<- board.Raw), Run is its only
// reader. Buffered (Config.RawBuffer, default 256); when full the Pump
// BLOCKS — back-pressure, never drop (§3: a dropped motion truncates a drag
// trail, a dropped press loses a click).
func (s *Sandbox) Raw() chan<- board.Raw { return s.raw }

// PresenterStopped returns the channel into which row 28 delivers the Pump's
// terminal error (`go func() { sb.PresenterStopped() <- err }()` after
// w.Pump returns xwindow.ErrServerGone). Run then returns that error so the
// binary exits non-zero with one NOTE (FM24). Buffered by 1; a second value
// is dropped rather than blocking the reporter.
func (s *Sandbox) PresenterStopped() chan<- error { return s.presenterErr }

// Queued reports how many Do/Peek ops are waiting for the owner. Safe from
// any goroutine. This is the 504 body's queued_ops.
func (s *Sandbox) Queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queued
}

// LastOp reports the name of the most recently RECEIVED op (set when the
// owner pops it, so during a stuck op it names the stuck one). Safe from any
// goroutine. This is the 504 body's last_op.
func (s *Sandbox) LastOp() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastOp
}

// Ready reports whether the first successful Present+Sync completed (§2.3's
// `served` flag). Safe from any goroutine.
func (s *Sandbox) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.primed
}

// Geometry returns the last geometry the owner read. Safe from any
// goroutine, but NOT guaranteed fresh — §2.3's "never cached across a Peek"
// rule is enforced for Ctx.Geo, which is what the api must answer from; this
// getter exists for shutdown reporting and the READY line.
func (s *Sandbox) Geometry() board.Geometry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.geo
}

// setGeo stores the owner's geometry copy. capture_w is stamped HERE, at
// the single choke point every refresh passes through (Prime, every Do/Peek
// via handleReq, every Map/Configure via refreshGeometry): capture_w is a
// SANDBOX/board property — the spec's capture.scope/width decides it (§4.1)
// — and the presenter's LiveGeometry can only ever offer its client width
// as a default (xwindow/readback.go says the same). Overwriting here is why
// GET /geometry, READY, /health and the checks divide by ONE number: the
// board's. (Fix for the screen-scoped capture_w lie: a 372-px board with
// capture.scope=screen,width=1280 used to answer capture_w 372 from
// /geometry while READY/pins used 1280 — the fixture reproducing its own
// FM3.)
func (s *Sandbox) setGeo(g board.Geometry, err error) {
	s.mu.Lock()
	if err == nil {
		if s.board.CaptureW > 0 {
			g.CaptureW = s.board.CaptureW
		}
		s.geo = g
		s.geoErr = nil
	} else {
		s.geoErr = err
	}
	s.mu.Unlock()
}

func (s *Sandbox) curGeo() (board.Geometry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.geo, s.geoErr
}

func (s *Sandbox) setPrimed(t time.Time) {
	s.mu.Lock()
	if !s.primed {
		s.primed = true
		s.readyAt = t
	}
	s.mu.Unlock()
}

func (s *Sandbox) isPrimed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.primed
}

func (s *Sandbox) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

func (s *Sandbox) countQueued() {
	s.mu.Lock()
	s.queued++
	s.mu.Unlock()
}

func (s *Sandbox) uncountQueued(r *request) {
	r.mu.Lock()
	need := !r.counted
	r.counted = true
	r.mu.Unlock()
	if need {
		s.mu.Lock()
		if s.queued > 0 {
			s.queued--
		}
		s.mu.Unlock()
	}
}

// SetOverlay changes the overlay mode/grid at runtime (row 28's overlay
// knob). Turning it on or off repaints and presents the WHOLE client area:
// on, because Frame must be rebuilt from the current content; off, because
// the telemetry pixels must be physically overwritten by content-only bytes
// (FM4 — "off" is a promise about the screen, not about a flag).
func (s *Sandbox) SetOverlay(mode string, grid int) error {
	switch mode {
	case "off", "events":
	default:
		return fmt.Errorf("sandbox: SetOverlay(%q): accepted: off, events", mode)
	}
	if mode == s.cfg.OverlayMode && grid == s.cfg.Grid {
		return nil
	}
	wasOn := s.cfg.overlayOn()
	s.cfg.OverlayMode = mode
	s.cfg.Grid = grid
	if mode == "events" && !wasOn {
		s.reallocate() // Frame appears
	}
	if mode == "off" {
		s.frame = nil
		s.paintedOverlay = image.Rectangle{}
		s.overlayDirty = image.Rectangle{}
	}
	s.board.MarkAll()
	s.pendingContent = image.Rect(0, 0, s.board.W, s.board.H)
	if err := s.repaintNow(); err != nil {
		return err
	}
	s.stampChecks()
	return nil
}

// SetSize resizes the board and reallocates Content/Frame to w×h client px,
// then repaints everything (row 20's reallocation rule, exposed for S14 —
// the automatic path is RawConfigure, which calls the same code). It does
// NOT resize the X window: the presenter is assumed to already be w×h (under
// a real window ConfigureNotify drives this; a presenter smaller than asked
// reports the clamp and the undelivered rows stay dirty, retried later).
func (s *Sandbox) SetSize(w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("sandbox: SetSize(%d,%d): sizes must be positive", w, h)
	}
	if w == s.board.W && h == s.board.H {
		return nil
	}
	captureFollows := s.board.CaptureW == s.board.W // window-scope capture default (row 8)
	s.board.W, s.board.H = w, h
	if captureFollows {
		s.board.CaptureW = w
	}
	s.reallocate()
	s.board.MarkAll()
	s.pendingContent = image.Rect(0, 0, w, h)
	s.overlayDirty = image.Rectangle{}
	if err := s.repaintNow(); err != nil {
		return err
	}
	s.stampChecks()
	return nil
}

// reallocate (re)allocates Content (and Frame when the overlay is on) to the
// board's client size. Owner-only.
func (s *Sandbox) reallocate() {
	r := image.Rect(0, 0, s.board.W, s.board.H)
	s.content = image.NewRGBA(r)
	if s.cfg.overlayOn() {
		s.frame = image.NewRGBA(r)
	} else {
		s.frame = nil
	}
	s.paintedOverlay = image.Rectangle{}
}

// Do runs fn on the owner, then repaints the UNION of the dirty rects
// (clamped to the buffers), Presents and Syncs, and only then replies. A nil
// return means "the screen now shows what fn asked for" (FM1): an error
// from fn itself, or a repaint the presenter flatly refused (Present or Sync
// failed), is returned. A repaint that merely could not deliver a clamped
// remainder still returns nil — the undelivered rows stay dirty and the next
// paint carries them (documented, §2.3's "cleared only by a successful
// Present that covers it").
//
// Deadline: the earlier of the caller context and Config.OpTimeout; expiry
// returns *ErrOpTimeout carrying Queued()/LastOp() at that instant.
func (s *Sandbox) Do(ctx context.Context, name string, fn func(*Ctx) error) error {
	return s.runOp(ctx, name, false, fn)
}

// Peek runs fn on the owner WITHOUT repainting: still serialised on the
// owner, so a Readback issued through Ctx.P can never land inside a chunked
// Present (FM2). Ctx.Geo is re-read live before fn runs (§2.3). A
// LiveGeometry failure is surfaced as the op's error: a handler that reads
// geometry (or pixels whose meaning depends on geometry) must not answer with
// a stale board.
func (s *Sandbox) Peek(ctx context.Context, name string, fn func(*Ctx) error) error {
	return s.runOp(ctx, name, true, fn)
}

func (s *Sandbox) runOp(ctx context.Context, name string, peek bool, fn func(*Ctx) error) error {
	if fn == nil {
		return fmt.Errorf("sandbox: op %q: nil callback", name)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.isStopped() {
		return ErrRunStopped
	}
	r := &request{name: name, fn: fn, peek: peek, done: make(chan error, 2)}
	s.countQueued()
	select {
	case s.reqs <- r:
	case <-s.dead:
		s.uncountQueued(r)
		return ErrRunStopped
	}

	// Wait until the earlier of ctx and OpTimeout (§3).
	wait := s.cfg.OpTimeout
	if dl, ok := ctx.Deadline(); ok {
		if d := time.Until(dl); d < wait {
			wait = d
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-r.done:
		return err
	case <-ctx.Done():
		r.abandon()
		return s.opTimeout(name, wait, true)
	case <-timer.C:
		r.abandon()
		return s.opTimeout(name, wait, false)
	}
}

func (s *Sandbox) opTimeout(name string, waited time.Duration, ctxExpired bool) error {
	// A request abandoned while still queued will be popped (and skipped) by
	// the owner later; until then Queued() includes it. That is the honest
	// number for "how many are waiting".
	return &ErrOpTimeout{
		Op:         name,
		Queued:     s.Queued(),
		LastOp:     s.LastOp(),
		Waited:     waited,
		CtxExpired: ctxExpired,
	}
}

// Prime is the first-Present bootstrap row 28 needs before READY: render the
// full board, Present, Sync, set the ready flag, write -ready-file and the
// READY line (unless Config.Quiet — row 28 prints its own richer line but
// keeps the flag, the file and the barrier). Run calls it on entry unless
// SkipPrime. Repeated calls are no-ops returning ErrNotPrimed.
func (s *Sandbox) Prime() error {
	if s.isPrimed() {
		return ErrNotPrimed
	}
	s.board.MarkAll()
	s.pendingContent = image.Rect(0, 0, s.board.W, s.board.H)
	g, err := s.p.LiveGeometry()
	s.setGeo(g, err) // best effort: a geometry read failure must not block the first paint
	if err := s.repaintNow(); err != nil {
		return err
	}
	s.setPrimed(time.Now())
	s.stampChecks()
	s.writeReadyFile()
	if !s.cfg.Quiet {
		s.readyLine()
	}
	return nil
}

// Run is the owner loop, one iteration exactly as §3 spells it:
//
//  1. drain up to MaxEventsPerWakeup raws (events FIRST: an unhandled
//     Expose leaves undefined pixels the next capture will blame on the
//     matcher, while a Do delayed by one batch is merely late);
//  2. then serve up to MaxRequestsPerWakeup queued ops;
//  3. else block in select on {raw, reqs, ctx.Done, the Machine.Tick
//     deadline (nextWake -> Machine.PendingDeadline: unmatched press, quiet
//     scroll accumulator, unanswered key), presenter-death}.
//
// It returns on: ctx cancellation (ctx.Err()), a closed raw channel (Pump
// finished on its own — returns nil), a presenter error delivered through
// PresenterStopped, a failed Sync round-trip (FM24: a Sync failure IS a
// dead connection — row 28 exits non-zero with one NOTE), or Prime failing
// at entry (the fixture cannot promise a single pixel). The exit path always
// Broadcasts the ring so a parked /events/wait cannot hold the process open
// (FM31) and drains queued requests with ErrRunStopped so no sender hangs.
//
// The caller must run Run as the ONLY goroutine touching the presenter, and
// must not call window Close before Run returns (row 28's order: cancel →
// wait Run → Close).
func (s *Sandbox) Run(ctx context.Context) error {
	defer s.exitCleanup()
	if !s.cfg.SkipPrime {
		if err := s.Prime(); err != nil {
			return fmt.Errorf("sandbox: prime paint: %w", err)
		}
	}
	ctxDone := ctx.Done()
	rawC := (<-chan board.Raw)(s.raw)
	for {
		if s.fatalErr != nil { // a dead Sync round-trip observed by the paint path (FM24)
			return s.fatalErr
		}
		// 1. events first, 2. then requests (per-wakeup caps: FM20).
		nEvents := s.drainRaw(rawC, s.cfg.MaxEventsPerWakeup)
		if nEvents < 0 { // raw channel CLOSED (the Pump finished on its own): orderly end
			return nil
		}
		nReqs := s.drainReqs(s.cfg.MaxRequestsPerWakeup)
		if s.fatalErr != nil {
			return s.fatalErr
		}
		if err := s.pollPresenterErr(); err != nil {
			return err
		}
		if err := s.pollCtx(ctx); err != nil {
			return err
		}
		// 3. nothing queued right now => block in select.
		if nEvents == 0 && nReqs == 0 {
			var timerC <-chan time.Time
			if d := s.nextWake(); d > 0 {
				timerC = time.After(d)
			}
			select {
			case <-ctxDone:
				return ctxErr(ctx)
			case r := <-s.reqs:
				s.handleReq(r)
			case r, ok := <-rawC:
				if !ok {
					return nil // raw channel closed: the Pump is done
				}
				s.handleRaw(r)
			case err := <-s.presenterErr:
				return presenterDied(err)
			case <-timerC:
				s.tickEmit(time.Now())
			}
		}
	}
}

// drainRaw serves up to n queued raws without blocking; returns how many it
// took (0 => empty) or -1 when the channel was closed.
func (s *Sandbox) drainRaw(c <-chan board.Raw, n int) int {
	for i := 0; i < n; i++ {
		select {
		case r, ok := <-c:
			if !ok {
				return -1
			}
			s.handleRaw(r)
			if s.fatalErr != nil {
				return i + 1
			}
		default:
			return i
		}
	}
	return n
}

// drainReqs serves up to n queued ops without blocking. It also watches the
// raw channel: a raw that arrives while we are serving gets handled by the
// NEXT iteration's event phase (the batch bound is per wakeup, not per op).
func (s *Sandbox) drainReqs(n int) int {
	for i := 0; i < n; i++ {
		select {
		case r := <-s.reqs:
			s.handleReq(r)
			if s.fatalErr != nil {
				return i + 1
			}
		default:
			return i
		}
	}
	return n
}

func (s *Sandbox) pollPresenterErr() error {
	select {
	case err := <-s.presenterErr:
		return presenterDied(err)
	default:
		return nil
	}
}

func (s *Sandbox) pollCtx(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctxErr(ctx)
	default:
		return nil
	}
}

func presenterDied(err error) error {
	if err == nil {
		return ErrRunStopped
	}
	return err
}

func ctxErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return context.Canceled
}

// handleReq runs one popped op: Do → fn → repaint union → Present → Sync →
// reply (FM1); Peek → fn, no repaint (FM2). Geometry is re-read for EVERY op
// (§2.3: "re-read on every Peek"; Do already pays for round-trips, so
// freshness is free there and the plan's table never asks Do to be stale).
func (s *Sandbox) handleReq(r *request) {
	s.uncountQueued(r)
	s.mu.Lock()
	s.lastOp = r.name
	s.mu.Unlock()

	g, err := s.p.LiveGeometry()
	s.setGeo(g, err)
	s.stampChecks()

	if r.fn == nil {
		s.reply(r, fmt.Errorf("sandbox: op %q: nil callback", r.name))
		return
	}
	if r.isAbandoned() {
		// The caller has its 504 already. Running fn would mutate the board
		// (and possibly paint) for a caller that stopped listening — skip.
		return
	}
	ctx := s.newCtx()
	if err := r.fn(ctx); err != nil {
		// fn failed: the board may be mid-mutation. The dirty marks fn (or
		// its callers before it) left are still painted so the SCREEN stays
		// consistent with the board, then the caller sees its own error.
		if perr := s.repaintNow(); perr != nil {
			s.Note("repaint after failed op %q: %v", r.name, perr)
		}
		s.reply(r, err)
		return
	}
	if r.peek {
		// No repaint, ever (FM2). A stale geometry is still the handler's
		// problem to surface: answer the op with the geometry error.
		if _, gerr := s.curGeo(); gerr != nil {
			s.reply(r, gerr)
			return
		}
		s.reply(r, nil)
		return
	}
	if perr := s.repaintNow(); perr != nil {
		// The pixels are NOT guaranteed — Do must not lie (FM1).
		s.reply(r, fmt.Errorf("sandbox: op %q did not reach the screen: %w", r.name, perr))
		return
	}
	s.reply(r, nil)
}

func (s *Sandbox) reply(r *request, err error) {
	select {
	case r.done <- err:
	default:
	}
}

func (s *Sandbox) newCtx() *Ctx {
	geo, gerr := s.curGeo()
	return &Ctx{
		B:       s.board,
		P:       s.p,
		Content: s.content,
		Frame:   s.frame,
		Now:     time.Now(),
		Geo:     geo,
		GeoErr:  gerr,
	}
}

// nextWake is the select deadline for Machine.Tick (§3 step 3: "time.After
// (unmatched_press deadline)"), and it is the MACHINE that answers: the
// expiry of a held press, of a quiet scroll accumulator and of an unanswered
// key press are three different clocks, and only the machine knows them
// (Machine.PendingDeadline). 0 means "nothing is pending, block forever".
//
// The old version asked HeldButtons() and timed off a wall-clock copy of the
// last NON-scroll press, so a wheel burst (its release has already un-held
// button 4-7 by the time Run reaches the select) and a key whose release never
// came armed no timer at all — their derived events then sat in the machine
// until the NEXT raw event arrived (the bug box.sh leg (e) used to paper over
// with a flush click).
//
// Tick's own tests use strict `>`, so a deadline that has JUST passed is not
// yet expirable: re-arm at 1 ms. That cannot spin — every wake runs Tick, and
// Tick CLEARS whatever it expires (pending=nil, scroll=nil, the key dropped),
// so at most one extra 1 ms wake per pending item, then PendingDeadline
// returns ok=false and Run blocks with no timer at all.
func (s *Sandbox) nextWake() time.Duration {
	dl, ok := s.machine.PendingDeadline(time.Now())
	if !ok {
		return 0
	}
	d := time.Until(dl)
	if d <= 0 {
		return time.Millisecond
	}
	return d
}

// tickEmit expires the machine's time-based state (unmatched_press, quiet
// scroll accumulators, key presses whose release never came).
func (s *Sandbox) tickEmit(now time.Time) {
	s.emitEvents(s.machine.Tick(now))
}

// exitCleanup is Run's single exit path: Broadcast the ring (FM31), mark
// stopped + close(dead) so concurrent senders leave, flush stdout, and drain
// any queued requests with ErrRunStopped so no sender hangs (§3's deadlock
// analysis: neither path waits on a handler — the owner ALWAYS answers).
func (s *Sandbox) exitCleanup() {
	if s.board.Ring != nil {
		s.board.Ring.Broadcast()
	}
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		close(s.dead)
	}
	s.mu.Unlock()
	// Two non-blocking passes: the first frees whoever is parked on the
	// queue, the second catches requests that were mid-send when we stopped.
	for pass := 0; pass < 2; pass++ {
		for {
			select {
			case r := <-s.reqs:
				s.uncountQueued(r)
				s.reply(r, ErrRunStopped)
			default:
				goto next
			}
		}
	next:
		if pass == 0 {
			time.Sleep(2 * time.Millisecond)
		}
	}
	s.flushOut()
	s.closeLog()
}
