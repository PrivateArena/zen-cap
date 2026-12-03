// apitest_test.go — the S13 harness: a REAL sandbox.Sandbox whose Presenter
// is an in-memory fake (the sandbox_test.go pattern, extended so Present
// copies pixels into a window buffer and Readback reads them back — that is
// what makes the FM2 gate honest), served by httptest.NewServer. No X
// connection is opened anywhere in this package's tests (they run under
// `env -u DISPLAY`).
package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"autobox/board"
	"autobox/sandbox"
	"autobox/spec"
)

// ---------------------------------------------------------------- fake presenter

type fakeCall struct {
	what string
	arg  string
}

// fakePresenter records EVERY call in order (write-barrier and 504 tests
// read this log), keeps a pixel-exact "window" buffer fed only by Present
// (so /truth.png and /compare see exactly what was presented), and can be
// gated inside Present to simulate a stuck X round-trip.
type fakePresenter struct {
	mu    sync.Mutex
	calls []fakeCall

	w, h int
	win  *image.RGBA // what "the X server" holds: only Present writes it

	geo board.Geometry

	// ptr is the answer GET /pointer reports; ptrClientExact distinguishes
	// "the fake derived client from the live origin" (the TranslateCoordinates
	// stand-in) from "the test installed an exact client point".
	ptr            board.PointerState
	ptrClientExact bool

	// gate, when non-nil, blocks every Present until it is closed; entered
	// is signalled (non-blocking) when a Present starts.
	gate    chan struct{}
	entered chan struct{}
}

func newFake(w, h int) *fakePresenter {
	return &fakePresenter{
		w: w, h: h,
		win: image.NewRGBA(image.Rect(0, 0, w, h)),
		geo: board.Geometry{
			WinID:    "0xfake0001",
			Client:   board.Rect{X: 0, Y: 0, W: w, H: h},
			Frame:    board.Rect{X: 0, Y: 0, W: w, H: h},
			RootSize: board.Rect{W: 1280, H: 800},
			MapState: "viewable",
			Depth:    24,
			BPP:      32,
			// CaptureW mirrors what the REAL presenter does (xwindow
			// LiveGeometry fills it with the CLIENT WIDTH — see
			// xwindow/readback.go). The fake must lie the same way, or the
			// api tests cannot reproduce the screen-scope capture_w bug
			// (review Fix 1): a zero CaptureW used to be rescued by the
			// handler's dead `if out.CaptureW == 0` substitution.
			CaptureW: w,
		},
	}
}

func (f *fakePresenter) record(what string, arg ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeCall{what: what, arg: strings.Join(arg, " ")})
}

func (f *fakePresenter) snapshotCalls() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

// countCalls counts occurrences of one verb (present/sync/geometry/...).
func (f *fakePresenter) countCalls(what string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.what == what {
			n++
		}
	}
	return n
}

func (f *fakePresenter) lastCalls(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for i := len(f.calls) - n; i < len(f.calls); i++ {
		if i < 0 {
			continue
		}
		out = append(out, f.calls[i].what)
	}
	return out
}

func (f *fakePresenter) armGate() (entered, gate chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entered = make(chan struct{}, 64)
	gate = make(chan struct{})
	f.entered, f.gate = entered, gate
	return entered, gate
}

func (f *fakePresenter) disarmGate() {
	f.mu.Lock()
	g := f.gate
	f.gate = nil
	f.mu.Unlock()
	if g != nil {
		close(g)
	}
}

func (f *fakePresenter) Present(src *image.RGBA, r image.Rectangle) error {
	f.mu.Lock()
	gate, entered := f.gate, f.entered
	f.calls = append(f.calls, fakeCall{what: "present", arg: r.String()})
	w, h := f.w, f.h
	f.mu.Unlock()
	if src == nil {
		return errors.New("fakePresenter: nil src")
	}
	if !r.Eq(r.Intersect(src.Bounds())) {
		return fmt.Errorf("fakePresenter: rect %v outside src %v (clamped)", r, src.Bounds())
	}
	if !r.Eq(r.Intersect(image.Rect(0, 0, w, h))) {
		return fmt.Errorf("fakePresenter: rect %v outside window %dx%d (clamped)", r, w, h)
	}
	if gate != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
	// Copy the rect into the fake "window", row by row from the source
	// stride — the same discipline xwindow.Present (row 15) has.
	f.mu.Lock()
	defer f.mu.Unlock()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			f.win.Set(x, y, src.At(x, y))
		}
	}
	return nil
}

func (f *fakePresenter) Sync() error {
	f.record("sync")
	return nil
}

func (f *fakePresenter) Readback(r image.Rectangle) (*image.RGBA, error) {
	f.record("readback", r.String())
	f.mu.Lock()
	defer f.mu.Unlock()
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			out.Set(x-r.Min.X, y-r.Min.Y, f.win.At(x, y))
		}
	}
	return out, nil
}

func (f *fakePresenter) LiveGeometry() (board.Geometry, error) {
	f.record("geometry")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.geo, nil
}

func (f *fakePresenter) Pointer() (board.PointerState, error) {
	f.record("pointer")
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.ptr
	if f.ptrClientExact {
		return st, nil
	}
	// The fake's stand-in for TranslateCoordinates(root→win): the client point
	// is the root point minus the LIVE client origin.
	st.Client = image.Point{X: st.Root.X - f.geo.Client.X, Y: st.Root.Y - f.geo.Client.Y}
	return st, nil
}

func (f *fakePresenter) Focus() (uint32, byte, error) {
	f.record("focus")
	return 0, 0, nil
}

// setPointer moves the fake pointer (GET /pointer test). `in` is the fake's
// answer for membership; the client point is derived from the live origin.
func (f *fakePresenter) setPointer(p image.Point, in bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ptr = board.PointerState{Root: p, InWindow: in}
}

// setPointerState installs an EXACT PointerState (client point included, so a
// test can prove the handler reports the presenter's client coordinate and
// not root-minus-a-cached-origin).
func (f *fakePresenter) setPointerState(st board.PointerState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ptrClientExact = true
	f.ptr = st
}

// setClientOrigin moves the fake window's root-relative client origin, so a
// test can tell *_client from *_root apart instead of asserting on two
// identical numbers (the owner re-reads LiveGeometry per op, §2.3).
func (f *fakePresenter) setClientOrigin(x, y int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.geo.Client.X, f.geo.Client.Y = x, y
	f.geo.Frame.X, f.geo.Frame.Y = x, y
}

// presentCount is the reset-no-repaint gate's counter.
func (f *fakePresenter) presentCount() int { return f.countCalls("present") }

// damage writes DIRECTLY into the fake "X server" buffer, bypassing Present.
// That is the only way a test can make /truth.png differ from /board.png on
// purpose — the simulated stale/corrupted frame the fidelity gate exists to
// catch — and it is what proves a /compare with a non-zero-origin rect really
// reads pixels (README §8.14: before the fix it reported `identical:true` for
// a board that differed in every pixel of the rect).
func (f *fakePresenter) damage(r image.Rectangle, c color.RGBA) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			f.win.Set(x, y, c)
		}
	}
}

// ---------------------------------------------------------------- harness

type safeBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

const (
	testW = 64
	testH = 48
)

type testEnv struct {
	t    *testing.T
	fake *fakePresenter
	sb   *sandbox.Sandbox
	api  *Server
	srv  *httptest.Server
	out  *safeBuf
	// cancel cancels the RUN context (what POST /shutdown calls).
	cancel      context.CancelFunc
	runErr      chan error
	runReturned chan struct{} // closed after Run returned (safe to wait twice)
}

// newEnv builds board+sandbox+api+httptest.Server, runs the owner loop, and
// (unless prime==false) Primes BEFORE the loop starts — row 28's order: the
// READY-after-first-Present+Sync contract, and Prime must not race Run over
// the owner-only state. lim == zero => spec.DefaultLimits.
func newEnv(t *testing.T, prime bool, lim spec.Limits, opTimeout time.Duration) *testEnv {
	return newEnvChecker(t, prime, lim, opTimeout, nil)
}

// envOpts parameterises the harness: board size (the /actions examples are
// documented against the 372x800 default board and TestActionsPinExample—
// * tests replay them on a board of exactly that size), the event-ring cap
// (small caps make eviction testable without 4096 clicks) and the row-22
// Checker.
type envOpts struct {
	prime     bool
	lim       spec.Limits
	opTimeout time.Duration
	ringCap   int // 0 => 64 (the harness default, small enough for usage pct)
	w, h      int // 0 => testW/testH
	captureW  int // 0 => the board width (window-scope default)
	checker   func(sandbox.CheckInput) ([]sandbox.CheckView, error)
}

func newEnvWith(t *testing.T, o envOpts) *testEnv {
	t.Helper()
	if o.w == 0 {
		o.w = testW
	}
	if o.h == 0 {
		o.h = testH
	}
	if o.captureW == 0 {
		o.captureW = o.w
	}
	if o.ringCap == 0 {
		o.ringCap = 64
	}
	f := newFake(o.w, o.h)
	b := board.New(o.w, o.h, o.captureW, board.Background{Mode: "flat", Color: color.RGBA{0x20, 0x20, 0x20, 0xff}, Seed: 1})
	b.Ring = board.NewEventRing(o.ringCap)
	if o.lim == (spec.Limits{}) {
		o.lim = spec.DefaultLimits()
	} else {
		o.lim = o.lim.WithDefaults()
	}
	if o.opTimeout == 0 {
		o.opTimeout = 2 * time.Second
	}
	out := &safeBuf{}
	cfg := sandbox.Config{
		SkipPrime: true,
		Quiet:     true,
		RingCap:   o.ringCap,
		OpTimeout: o.opTimeout,
		Out:       out,
		Checker:   o.checker,
	}
	sb, err := sandbox.New(cfg, b, f)
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := New(sb, Config{
		Addr:       "127.0.0.1:4446",
		Display:    ":97",
		Version:    "test",
		ImagesRoot: t.TempDir(),
		UploadDir:  t.TempDir(),
		Cancel:     cancel,
		Log:        slog.New(slog.DiscardHandler),
	}, o.lim)
	if o.prime {
		if err := sb.Prime(); err != nil {
			t.Fatalf("Prime: %v", err)
		}
	}
	runErr := make(chan error, 1)
	runReturned := make(chan struct{})
	go func() { err := sb.Run(ctx); runErr <- err; close(runReturned) }()
	srv := httptest.NewServer(s.Handler())
	env := &testEnv{t: t, fake: f, sb: sb, api: s, srv: srv, out: out, cancel: cancel, runErr: runErr, runReturned: runReturned}
	t.Cleanup(env.close)
	return env
}

// newEnvChecker is newEnv with the row-22 Checker wired, so a test can assert
// the LEDGER a real board would publish (/health.checks). `checker` == nil
// keeps the default "no checks" behaviour every other test relies on.
func newEnvChecker(t *testing.T, prime bool, lim spec.Limits, opTimeout time.Duration, checker func(sandbox.CheckInput) ([]sandbox.CheckView, error)) *testEnv {
	return newEnvWith(t, envOpts{prime: prime, lim: lim, opTimeout: opTimeout, checker: checker})
}

func (e *testEnv) close() {
	e.cancel()
	select {
	case <-e.runReturned:
	case <-time.After(3 * time.Second):
		e.t.Error("sandbox.Run did not return after cancel")
	}
	e.srv.Close() // safe to call again
}

// ---------------------------------------------------------------- requests

func (e *testEnv) do(method, path string, body io.Reader) (*http.Response, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, body)
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func jsonBody(t *testing.T, v any) io.Reader {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return bytes.NewReader(b)
}

// doJSON performs the request and unmarshals the body into into (may be nil).
func (e *testEnv) doJSON(method, path string, body any, into any) (int, []byte) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = jsonBody(e.t, body)
	}
	resp, raw := e.do(method, path, rd)
	if into != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, into); err != nil {
			e.t.Fatalf("unmarshal %s %s body %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, raw
}

// mustStatus2 is mustStatus with the body unmarshalled into into.
func (e *testEnv) mustStatus2(method, path string, body any, want int, into any) {
	e.t.Helper()
	code, raw := e.doJSON(method, path, body, into)
	if code != want {
		e.t.Fatalf("%s %s: status %d want %d, body %s", method, path, code, want, raw)
	}
}

// mustStatus fails unless the call returns the wanted status; returns the raw
// body.
func (e *testEnv) mustStatus(method, path string, body any, want int) []byte {
	e.t.Helper()
	code, raw := e.doJSON(method, path, body, nil)
	if code != want {
		e.t.Fatalf("%s %s: status %d want %d, body %s", method, path, code, want, raw)
	}
	return raw
}

// ---------------------------------------------------------------- fixtures

// staticPNG8 is the 8×8 solid PNG every cheap test pin uses (encoded once).
var staticPNG8 = func() string {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{0x80, 0x40, 0x20, 0xff})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}()

// pngB64 renders a w×h solid image to standard-base64 PNG.
func pngB64(t *testing.T, w, h int, c color.RGBA) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// pngB64Random renders a w×h noise PNG (defeats compression, for the
// limit_image_bytes gate). Deterministic seed: fixture pixels are never RNG.
func pngB64Random(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	x := uint32(0x12345678)
	for y := 0; y < h; y++ {
		for px := 0; px < w; px++ {
			x = x*1664525 + 1013904223 // LCG, fixed sequence
			img.Set(px, y, color.RGBA{uint8(x >> 16), uint8(x >> 8), uint8(x), 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// pinBody is a POST /pins body: the static 8×8 pin at `at` with fit none
// (scale 1: render == natural, engine scale 8/8 = 1.0 — inside every band).
func pinBody(id string, at []int) map[string]any {
	return map[string]any{
		"id":          id,
		"image_b64":   staticPNG8,
		"at":          at,
		"fit":         "none",
		"scale_ref_w": 8,
	}
}

// postPin pins the static image and returns the ViewPin from the 200 reply.
func (e *testEnv) postPin(t *testing.T, id string, at []int) ViewPin {
	t.Helper()
	var vp ViewPin
	code, raw := e.doJSON(http.MethodPost, "/pins", pinBody(id, at), &vp)
	if code != http.StatusOK {
		t.Fatalf("POST /pins %s: status %d body %s", id, code, raw)
	}
	return vp
}

// injectClick pushes a synthetic press+release pair through sb.Raw() so the
// gesture machine classifies a REAL click (the same path xwindow's Pump uses).
func (e *testEnv) injectClick(t *testing.T, client image.Point) {
	t.Helper()
	e.injectPress(t, client)
	time.Sleep(10 * time.Millisecond)
	e.injectRelease(t, client)
}

func (e *testEnv) injectPress(t *testing.T, client image.Point) {
	t.Helper()
	root := image.Point{X: client.X + e.fake.geo.Client.X, Y: client.Y + e.fake.geo.Client.Y}
	e.sb.Raw() <- board.Raw{Kind: board.RawPress, Scope: "client", Detail: 1, Client: client, Root: root, T: time.Now()}
}

func (e *testEnv) injectRelease(t *testing.T, client image.Point) {
	t.Helper()
	root := image.Point{X: client.X + e.fake.geo.Client.X, Y: client.Y + e.fake.geo.Client.Y}
	e.sb.Raw() <- board.Raw{Kind: board.RawRelease, Scope: "client", Detail: 1, Client: client, Root: root, T: time.Now().Add(12 * time.Millisecond)}
}

// injectKey pushes one key press (and, when releaseMS > 0, its release)
// through sb.Raw() with the keysym NAME the Pump would have decoded
// (xwindow.KeyMap.Name -> board.Raw.Key, §4.5). A modifier name is COUNTED by
// the machine and never ringed; a plain name becomes a `key` event.
func (e *testEnv) injectKey(t *testing.T, name string, keycode uint8, withRelease bool) {
	t.Helper()
	p := image.Point{X: 4, Y: 4}
	root := image.Point{X: p.X + e.fake.geo.Client.X, Y: p.Y + e.fake.geo.Client.Y}
	now := time.Now()
	e.sb.Raw() <- board.Raw{Kind: board.RawKeyPress, Scope: "client", Detail: keycode, Key: name, Client: p, Root: root, T: now}
	if !withRelease {
		return
	}
	select {
	case e.sb.Raw() <- board.Raw{Kind: board.RawKeyRelease, Scope: "client", Detail: keycode, Key: name, Client: p, Root: root, T: now.Add(9 * time.Millisecond)}:
	case <-time.After(2 * time.Second):
		t.Fatalf("key release %q: the raw channel is stuck", name)
	}
}

// waitModifiers polls GET /health until modifier_key_events reaches want (the
// agent-side cursor pattern: the raw is queued asynchronously, so the count is
// polled, not assumed).
func (e *testEnv) waitModifiers(t *testing.T, want uint64) Health {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var h Health
	for time.Now().Before(deadline) {
		e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
		if h.ModifierKeys >= want {
			return h
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("modifier_key_events never reached %d (last %d); stdout:\n%s", want, h.ModifierKeys, e.out.String())
	return h
}

// waitEvents polls the events endpoint until at least want matching events
// are visible (the agent-side pattern from §2.1, used where the test needs a
// deterministic moment rather than a parked waiter).
func (e *testEnv) waitEvents(t *testing.T, kind string, want int) []Event {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var er EventsResponse
		code, _ := e.doJSON(http.MethodGet, "/events?since=0&kind="+kind, nil, &er)
		if code == http.StatusOK && len(er.Events) >= want {
			return er.Events
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %d %s event(s) within 3s; stdout:\n%s", want, kind, e.out.String())
	return nil
}
