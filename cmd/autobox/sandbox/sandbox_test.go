package sandbox

// Headless S9 gate (plan §8): -race tests over a fakePresenter. No X, no
// DISPLAY. These prove FM1 (Do returns only after Present+Sync), FM2 (a Peek
// can never interleave a Present), the op-timeout contract with no goroutine
// leak, FM20 fairness caps, FM24/FM31 exit paths, FM4's overlay-off content
// promise, and row 20's repaint policy (expose rect, resize realloc, dirty
// survives a failing Present).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"autobox/board"
)

// ---------------------------------------------------------------- fakePresenter

type fakeCall struct {
	what string
	arg  string
}

// fakePresenter records EVERY call in order (the ordering assertions below
// read this log) and can be told to block inside Present, to fail Present,
// or to fail Sync. It mirrors xwindow's clamp discipline: Present of a rect
// outside its current size returns an error naming "clamped" and paints
// nothing beyond the intersection.
type fakePresenter struct {
	mu    sync.Mutex
	calls []fakeCall

	w, h int // presenter size (Present clamps to it like xwindow does)

	failPresent error
	failSync    error
	geoErr      error
	geo         board.Geometry

	// presentGate, when non-nil, blocks Present until it is closed;
	// presentEntered is signalled (non-blocking) when Present starts.
	presentEntered chan struct{}
	presentGate    chan struct{}
	gateOnce       sync.Once
	gateArmed      bool // one-shot: block only the FIRST Present
	blocked        bool
}

func newFake(w, h int) *fakePresenter {
	return &fakePresenter{w: w, h: h, geo: board.Geometry{
		WinID:    "0xfake0001",
		Client:   board.Rect{X: 0, Y: 0, W: w, H: h},
		RootSize: board.Rect{W: 1280, H: 1024},
	}}
}

func (f *fakePresenter) record(what string, arg ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeCall{what: what, arg: strings.Join(arg, " ")})
}

func (f *fakePresenter) log(what string, arg ...string) { f.record(what, arg...) }

func (f *fakePresenter) callsOf(what string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.what == what {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakePresenter) snapshotCalls() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func (f *fakePresenter) Present(src *image.RGBA, r image.Rectangle) error {
	f.mu.Lock()
	gate := f.presentGate
	entered := f.presentEntered
	once := f.gateArmed
	if once {
		f.gateArmed = false
	}
	perr := f.failPresent
	w, h := f.w, f.h
	f.calls = append(f.calls, fakeCall{what: "present", arg: r.String()})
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
	if gate != nil && once {
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		<-gate
	}
	return perr
}

func (f *fakePresenter) Sync() error {
	f.record("sync")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failSync
}

func (f *fakePresenter) Readback(r image.Rectangle) (*image.RGBA, error) {
	f.record("readback", r.String())
	return image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy())), nil
}

func (f *fakePresenter) LiveGeometry() (board.Geometry, error) {
	f.record("geometry")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.geoErr != nil {
		return board.Geometry{}, f.geoErr
	}
	return f.geo, nil
}

func (f *fakePresenter) Pointer() (board.PointerState, error) {
	f.record("pointer")
	return board.PointerState{}, nil
}

func (f *fakePresenter) Focus() (uint32, byte, error) {
	f.record("focus")
	return 0, 0, nil
}

// setSize moves the fake's accepted window size (used before injecting a
// RawConfigure so a resize paints instead of clamping).
func (f *fakePresenter) setSize(w, h int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.w, f.h = w, h
	f.geo.Client.W, f.geo.Client.H = w, h
}

// ---------------------------------------------------------------- helpers

// sandboxFor builds a Board+Sandbox with sane test defaults and a capture
// buffer sink for stdout.
func sandboxFor(t *testing.T, f *fakePresenter, cfg Config) (*Sandbox, *bytes.Buffer) {
	t.Helper()
	if cfg.RingCap == 0 {
		cfg.RingCap = 64
	}
	if cfg.OpTimeout == 0 {
		cfg.OpTimeout = 200 * time.Millisecond
	}
	var out bytes.Buffer
	cfg.Out = outPtr{&out}
	b := board.New(f.w, f.h, f.w, board.Background{})
	sb, err := New(cfg, b, f)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return sb, &out
}

// outPtr adapts a bytes.Buffer to io.Writer with a mutex (the sandbox writes
// from the owner goroutine while the test reads).
type outPtr struct{ b *bytes.Buffer }

var muOut sync.Mutex

func (o outPtr) Write(p []byte) (int, error) {
	muOut.Lock()
	defer muOut.Unlock()
	return o.b.Write(p)
}

func outText(b *bytes.Buffer) string {
	muOut.Lock()
	defer muOut.Unlock()
	return b.String()
}

func markRect(_ *Ctx) error {
	// no-op op (paint of the already-dirty union still happens)
	return nil
}

func waitForOp(t *testing.T, errCh chan error, d time.Duration) error {
	t.Helper()
	select {
	case err := <-errCh:
		return err
	case <-time.After(d):
		t.Fatal("op did not return in time")
		return nil
	}
}

// ---------------------------------------------------------------- FM1

func TestDoReturnsOnlyAfterSync(t *testing.T) {
	f := newFake(200, 100)
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()
	go func() {
		err := sb.Do(ctx, "op1", func(c *Ctx) error {
			c.B.MarkAll()
			f.log("fn")
			return nil
		})
		f.log("do-returned")
		doneCh <- err
	}()
	if err := waitForOp(t, doneCh, 3*time.Second); err != nil {
		t.Fatalf("Do returned %v, want nil", err)
	}
	// Order must be ... present < sync < do-returned: FM1's write barrier.
	calls := f.snapshotCalls()
	pos := map[string]int{}
	for i, c := range calls {
		if c.what == "present" || c.what == "sync" || c.what == "do-returned" || c.what == "fn" {
			if _, dup := pos[c.what]; !dup {
				pos[c.what] = i
			}
			if c.what == "present" {
				pos["present"] = i // keep the LAST present before do-returned; first is fine too
			}
		}
	}
	for _, want := range []string{"fn", "present", "sync", "do-returned"} {
		if _, ok := pos[want]; !ok {
			t.Fatalf("call %q never recorded; calls=%v", want, calls)
		}
	}
	if !(pos["fn"] < pos["present"] && pos["present"] < pos["sync"] && pos["sync"] < pos["do-returned"]) {
		t.Fatalf("FM1 order broken: fn=%d present=%d sync=%d do-returned=%d (calls=%v)",
			pos["fn"], pos["present"], pos["sync"], pos["do-returned"], calls)
	}
	cancel()
	if err := <-runDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run after cancel = %v, want context.Canceled", err)
	}
}

// ---------------------------------------------------------------- FM2

func TestPeekNeverInterleavesPresent(t *testing.T) {
	f := newFake(200, 100)
	f.presentEntered = make(chan struct{}, 1)
	f.presentGate = make(chan struct{})
	f.gateArmed = true // block the FIRST present only
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()

	doErr := make(chan error, 1)
	go func() {
		doErr <- sb.Do(ctx, "painting-op", func(c *Ctx) error { c.B.Mark(image.Rect(0, 0, 10, 10)); return nil })
	}()
	<-f.presentEntered // the owner is INSIDE Present now
	peekDone := make(chan struct{})
	go func() {
		defer close(peekDone)
		err := sb.Peek(ctx, "readback-op", func(c *Ctx) error {
			_, err := c.P.Readback(image.Rect(0, 0, 5, 5))
			return err
		})
		if err != nil {
			t.Errorf("Peek: %v", err)
		}
	}()
	time.Sleep(80 * time.Millisecond) // give a broken implementation the chance to interleave
	for _, c := range f.snapshotCalls() {
		if c.what == "readback" {
			t.Fatal("FM2 violated: Readback ran while Present was in progress")
		}
	}
	close(f.presentGate)
	if err := waitForOp(t, doErr, 3*time.Second); err != nil {
		t.Fatalf("Do: %v", err)
	}
	<-peekDone
	// The readback must be ordered AFTER the sync that ended the present:
	// one requester, strict order (this is the -race + call-log proof).
	calls := f.snapshotCalls()
	lastSync, rb := -1, -1
	for i, c := range calls {
		if c.what == "sync" {
			lastSync = i
		}
		if c.what == "readback" && rb < 0 {
			rb = i
		}
	}
	if rb < 0 || lastSync < 0 || rb < lastSync {
		t.Fatalf("readback (idx %d) not strictly after the present's sync (idx %d): %v", rb, lastSync, calls)
	}
	cancel()
	<-runDone
}

// ---------------------------------------------------------------- timeout

func TestOpTimeoutNoGoroutineLeak(t *testing.T) {
	f := newFake(200, 100)
	f.presentEntered = make(chan struct{}, 1)
	f.presentGate = make(chan struct{})
	f.gateArmed = true
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true, OpTimeout: 60 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	before := runtime.NumGoroutine()
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()
	time.Sleep(30 * time.Millisecond) // let Run settle (no prime)

	doErr := make(chan error, 1)
	go func() {
		doErr <- sb.Do(ctx, "stuck-op", func(c *Ctx) error { c.B.MarkAll(); return nil })
	}()
	<-f.presentEntered
	err := waitForOp(t, doErr, 2*time.Second)
	var toe *ErrOpTimeout
	if !errors.As(err, &toe) {
		t.Fatalf("Do err = %v, want *ErrOpTimeout", err)
	}
	if toe.Op != "stuck-op" || toe.Queued < 0 || toe.LastOp == "" {
		t.Fatalf("ErrOpTimeout missing its queued_ops/last_op payload: %+v", toe)
	}
	close(f.presentGate) // owner finishes the abandoned op and loops back
	cancel()
	if rerr := <-runDone; !errors.Is(rerr, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", rerr)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if runtime.NumGoroutine() <= before {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak: before=%d now=%d", before, runtime.NumGoroutine())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- FM20

func TestFairnessUnderMotionFlood(t *testing.T) {
	f := newFake(200, 100)
	f.presentEntered = make(chan struct{}, 1)
	f.presentGate = make(chan struct{})
	f.gateArmed = true // the expose repaint (first present) blocks once
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true, OpTimeout: 3 * time.Second})

	const flood = 70
	// Inject BEFORE Run starts: one expose FIRST, then 69 motions, so the
	// first event batch (cap 64) still contains the expose and the queued
	// Do's cannot be served before the event phase yields.
	sb.Raw() <- board.Raw{Kind: board.RawExpose, Region: image.Rect(0, 0, 20, 20), T: time.Now()}
	for i := 0; i < flood-1; i++ {
		sb.Raw() <- board.Raw{Kind: board.RawMotion, Scope: "client",
			Client: image.Point{X: i % 100, Y: i % 50}, Root: image.Point{X: i % 100, Y: i % 50},
			T: time.Now()}
	}
	const nOps = 40
	opRan := make([]atomic.Int32, nOps)
	var wg sync.WaitGroup
	errs := make([]error, nOps)
	for i := 0; i < nOps; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = sb.Do(context.Background(), fmt.Sprintf("op%d", i), func(c *Ctx) error {
				opRan[i].Store(1)
				c.B.Mark(image.Rect(0, 0, 1, 1))
				return nil
			})
		}(i)
	}
	// Give the enqueues a moment to land in the buffer before the owner
	// unblocks (they are buffered 64, all 40 fit without their senders
	// blocking).
	time.Sleep(50 * time.Millisecond)

	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(context.Background()) }()

	<-f.presentEntered // the owner is inside the EXPOSE repaint...
	// ...while 40 Do's are queued. If any op fn had run already, requests
	// beat events: that is exactly FM20's violation.
	for i := range opRan {
		if opRan[i].Load() != 0 {
			t.Fatalf("FM20: op %d ran before the event batch finished (events must go first)", i)
		}
	}
	close(f.presentGate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("op %d under motion flood: %v (starved or failed)", i, err)
		}
	}
	for i := range opRan {
		if opRan[i].Load() == 0 {
			t.Fatalf("op %d never ran", i)
		}
	}
	// 1 expose paint + 40 op paints.
	if got := len(f.callsOf("present")); got != 1+nOps {
		t.Fatalf("presents = %d, want %d", got, 1+nOps)
	}
	sb.PresenterStopped() <- nil // stop: Run returns ErrRunStopped
	if err := <-runDone; !errors.Is(err, ErrRunStopped) {
		t.Fatalf("Run after presenter stop = %v, want ErrRunStopped", err)
	}
}

func TestWakeupCapsAreEnforced(t *testing.T) {
	// Direct unit test of the batch bounds (the constants from §3): more
	// queued than the cap => exactly the cap is served per wakeup.
	f := newFake(200, 100)
	cfg := Config{SkipPrime: true, MaxEventsPerWakeup: 8, MaxRequestsPerWakeup: 4}
	sb, _ := sandboxFor(t, f, cfg)
	for i := 0; i < 30; i++ {
		sb.raw <- board.Raw{Kind: board.RawMotion, Scope: "client", T: time.Now()}
	}
	if n := sb.drainRaw((<-chan board.Raw)(sb.raw), sb.cfg.MaxEventsPerWakeup); n != 8 {
		t.Fatalf("drainRaw served %d, want the cap 8", n)
	}
	if left := len(sb.raw); left != 30-8 {
		t.Fatalf("raw left = %d, want %d", left, 22)
	}
	for i := 0; i < 10; i++ {
		sb.reqs <- &request{name: "x", done: make(chan error, 2)}
	}
	if n := sb.drainReqs(sb.cfg.MaxRequestsPerWakeup); n != 4 {
		t.Fatalf("drainReqs served %d, want the cap 4", n)
	}
	if left := len(sb.reqs); left != 6 {
		t.Fatalf("reqs left = %d, want 6", left)
	}
}

// ---------------------------------------------------------------- exits

func TestRunExitsOnCtxCancel(t *testing.T) {
	f := newFake(200, 100)
	sb, _ := sandboxFor(t, f, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()
	// Run primes (Present+Sync) before looping; wait for readiness so the
	// READY-after-first-paint contract is exercised on this path too.
	deadline := time.Now().Add(2 * time.Second)
	for !sb.Ready() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !sb.Ready() {
		t.Fatal("Run never became ready (Prime did not run)")
	}
	cancel()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit on cancel")
	}
	// A post-exit op must be refused immediately (nobody will run it).
	if err := sb.Peek(context.Background(), "late", markRect); !errors.Is(err, ErrRunStopped) {
		t.Fatalf("Peek after Run = %v, want ErrRunStopped", err)
	}
}

func TestRunReturnsPresenterDeath(t *testing.T) {
	sentinel := errors.New("fake: server gone")
	f := newFake(200, 100)
	f.failPresent = sentinel
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(context.Background()) }()
	// Trigger a paint through the raw path: the Present fails, Run must
	// return the error (FM24's row-28 non-zero exit).
	sb.Raw() <- board.Raw{Kind: board.RawExpose, Region: image.Rect(0, 0, 5, 5), T: time.Now()}
	select {
	case err := <-runDone:
		// Present failure alone is NOT a round-trip failure; Run keeps
		// going (retry semantics). So the FIRST return must not have
		// happened yet — if it did, it must be the sentinel via another
		// path. Check below instead: inject the real death signal.
		if !errors.Is(err, sentinel) {
			t.Fatalf("Run returned early with %v", err)
		}
	case <-time.After(150 * time.Millisecond):
		// still running, as designed; now deliver the terminal error.
		f.mu.Lock()
		f.failPresent = nil
		f.mu.Unlock()
		sb.PresenterStopped() <- sentinel
		select {
		case err := <-runDone:
			if !errors.Is(err, sentinel) {
				t.Fatalf("Run = %v, want the presenter sentinel", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not exit after PresenterStopped")
		}
	}
}

func TestRunExitsOnDeadSync(t *testing.T) {
	sentinel := errors.New("fake: sync round-trip dead")
	f := newFake(200, 100)
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
	f.mu.Lock()
	f.failSync = sentinel
	f.mu.Unlock()
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(context.Background()) }()
	sb.Raw() <- board.Raw{Kind: board.RawExpose, Region: image.Rect(0, 0, 5, 5), T: time.Now()}
	select {
	case err := <-runDone:
		if !errors.Is(err, sentinel) {
			t.Fatalf("Run = %v, want wrapped sentinel from the dead Sync (FM24)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run survived a dead Sync round-trip (FM24 spin class)")
	}
}

func TestParkedWaiterReleasedOnExit(t *testing.T) {
	f := newFake(200, 100)
	sb, _ := sandboxFor(t, f, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()
	waitErr := make(chan error, 1)
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	go func() {
		_, err := sb.board.Ring.Wait(wctx, 0, nil, 1) // nothing will ever arrive
		waitErr <- err
	}()
	time.Sleep(50 * time.Millisecond) // park
	cancel()
	<-runDone
	select {
	case err := <-waitErr:
		if !errors.Is(err, board.ErrRingClosed) {
			t.Fatalf("parked Wait = %v, want errRingClosed (FM31)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run's exit path never Broadcast the ring (FM31)")
	}
}

// ---------------------------------------------------------------- FM4 / row 20

func TestOverlayOffContentUntouched(t *testing.T) {
	f := newFake(200, 100)
	sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
	// Prime once so the baseline present happens and Content is rendered.
	if err := sb.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	baseline := append([]byte(nil), sb.content.Pix...)
	presentsBefore := len(f.callsOf("present"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()
	// Event burst: press/motions/release inside the board.
	sb.Raw() <- board.Raw{Kind: board.RawPress, Scope: "client", Detail: 1,
		Client: image.Point{X: 40, Y: 40}, Root: image.Point{X: 140, Y: 240}, T: time.Now()}
	for i := 0; i < 10; i++ {
		sb.Raw() <- board.Raw{Kind: board.RawMotion, Scope: "client",
			Client: image.Point{X: 40 + i%2, Y: 40}, Root: image.Point{X: 140 + i%2, Y: 240},
			T: time.Now().Add(time.Millisecond * time.Duration(i))}
	}
	sb.Raw() <- board.Raw{Kind: board.RawRelease, Scope: "client", Detail: 1,
		Client: image.Point{X: 40, Y: 40}, Root: image.Point{X: 140, Y: 240}, T: time.Now()}
	// Wait until the click landed in the ring, then check pixels.
	if _, err := sb.board.Ring.Wait(ctx, 0, board.KindSet{"click": {}}, 1); err != nil {
		t.Fatalf("ring never got the click: %v", err)
	}
	time.Sleep(50 * time.Millisecond) // any (wrongly) triggered paint would land
	if got := len(f.callsOf("present")); got != presentsBefore {
		t.Fatalf("overlay off: %d new presents for an event burst, want 0", got-presentsBefore)
	}
	if !bytes.Equal(baseline, sb.content.Pix) {
		t.Fatal("overlay off: event burst changed Content bytes (FM4)")
	}
	cancel()
	<-runDone
}

func TestRepaintPolicy(t *testing.T) {
	t.Run("expose_presents_only_that_region", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		if err := sb.Prime(); err != nil { // clear New()'s initial MarkAll baseline
			t.Fatalf("Prime: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runDone := make(chan error, 1)
		go func() { runDone <- sb.Run(ctx) }()
		r := image.Rect(20, 30, 40, 50)
		before := len(f.callsOf("present")) // the Prime baseline present
		sb.Raw() <- board.Raw{Kind: board.RawExpose, Region: r, T: time.Now()}
		deadline := time.Now().Add(2 * time.Second)
		var p []fakeCall
		for time.Now().Before(deadline) {
			p = f.callsOf("present")
			if len(p) > before {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if len(p) != before+1 {
			t.Fatalf("presents after expose = %d, want exactly %d", len(p), before+1)
		}
		if p[before].arg != r.String() {
			t.Fatalf("presented %s, want exactly the exposed region %s", p[before].arg, r)
		}
		cancel()
		<-runDone
	})

	t.Run("configure_resizes_and_full_repaints", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runDone := make(chan error, 1)
		go func() { runDone <- sb.Run(ctx) }()
		f.setSize(300, 150) // the X window "resized" first
		sb.Raw() <- board.Raw{Kind: board.RawConfigure, Region: image.Rect(0, 0, 300, 150), T: time.Now()}
		deadline := time.Now().Add(2 * time.Second)
		var p []fakeCall
		for time.Now().Before(deadline) {
			p = f.callsOf("present")
			if len(p) >= 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if len(p) == 0 {
			t.Fatal("no present after configure")
		}
		want := image.Rect(0, 0, 300, 150).String()
		if p[len(p)-1].arg != want {
			t.Fatalf("final present = %s, want full %s", p[len(p)-1].arg, want)
		}
		if sb.content.Bounds() != image.Rect(0, 0, 300, 150) {
			t.Fatalf("Content not reallocated: %v", sb.content.Bounds())
		}
		cancel()
		<-runDone
	})

	t.Run("dirty_survives_failing_present", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true, OpTimeout: 2 * time.Second})
		if err := sb.Prime(); err != nil { // clear New()'s initial MarkAll baseline
			t.Fatalf("Prime: %v", err)
		}
		f.mu.Lock()
		f.failPresent = errors.New("fake: present refused")
		f.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runDone := make(chan error, 1)
		go func() { runDone <- sb.Run(ctx) }()
		r := image.Rect(10, 10, 30, 30)
		sb.Raw() <- board.Raw{Kind: board.RawExpose, Region: r, T: time.Now()}
		time.Sleep(100 * time.Millisecond) // the failing attempt (no Sync follows)
		// The failing Present must NOT have produced a Sync (nothing was
		// promised) and the Do below must retry the SAME rect.
		f.mu.Lock()
		f.failPresent = nil
		f.mu.Unlock()
		if err := sb.Do(ctx, "retry-op", func(c *Ctx) error { return nil }); err != nil {
			t.Fatalf("retry Do: %v", err)
		}
		p := f.callsOf("present")
		if len(p) < 2 {
			t.Fatalf("presents = %d, want the failed attempt plus the retry", len(p))
		}
		last := p[len(p)-1].arg
		got := image.Rect(0, 0, 0, 0)
		if _, err := fmt.Sscanf(last, "(%d,%d)-(%d,%d)", &got.Min.X, &got.Min.Y, &got.Max.X, &got.Max.Y); err != nil {
			t.Fatalf("unparsable present rect %q: %v", last, err)
		}
		if !got.Eq(r) {
			t.Fatalf("retry presented %v, want the surviving dirty %v", got, r)
		}
		cancel()
		<-runDone
	})
}

// ---------------------------------------------------------------- row 21

func TestEmitEventsSameSeqEverywhere(t *testing.T) {
	f := newFake(200, 100)
	var out bytes.Buffer
	log := t.TempDir() + "/events.ndjson"
	report := t.TempDir() + "/click.txt"
	cfg := Config{SkipPrime: true, ReportFile: report, EventsLog: log, RingCap: 64}
	cfg.Out = outPtr{&out}
	b := board.New(200, 100, 200, board.Background{})
	sb, err := New(cfg, b, f)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Synthetic burst through the private owner entry point (the test is in
	// package sandbox; the shipped API reaches this via the raw channel).
	sb.emitEvents([]board.Event{
		{Kind: "press", Scope: "client", Client: []int{10, 20}, Root: []int{110, 220}, Button: "1"},
		{Kind: "release", Scope: "client", Client: []int{10, 20}, Root: []int{110, 220}, Button: "1"},
		{Kind: "click", Scope: "client", InTarget: true, Client: []int{10, 20}, Root: []int{110, 220}, Button: "1",
			PressHit: &board.Hit{Found: true, Pin: "plate", Zone: "btn", Offset: []int{2, -1}, Center: []int{8, 21}},
			DistPx:   0, DurationMS: 18},
	})
	events, _ := b.Ring.Since(0, nil, 0)
	if len(events) != 3 {
		t.Fatalf("ring has %d events, want 3", len(events))
	}
	text := outText(&out)
	for i, e := range events {
		if e.Seq != uint64(i) {
			t.Fatalf("event %d seq = %d, want %d (NextSeq is the only mint)", i, e.Seq, i)
		}
		want := fmt.Sprintf("EVENT seq=%d kind=%s", e.Seq, e.Kind)
		if !strings.Contains(text, want) {
			t.Fatalf("stdout missing %q:\n%s", want, text)
		}
		nd := fmt.Sprintf(`"seq":%d`, e.Seq)
		raw, err := readFile(log)
		if err == nil {
			if !strings.Contains(string(raw), nd) {
				t.Fatalf("NDJSON missing %s:\n%s", nd, raw)
			}
		} else if i == 2 {
			t.Fatalf("events-log not written: %v", err)
		}
	}
	// -report holds the click, byte-compatible with dummytarget.
	rep, err := readFile(report)
	if err != nil {
		t.Fatalf("report file: %v", err)
	}
	wantRep := "click 1 at root (110,220) window (10,20) button 1\n"
	if string(rep) != wantRep {
		t.Fatalf("report = %q, want exactly %q", rep, wantRep)
	}
	// stdout button is the pretty name; the ring/JSON keep the decimal.
	if !strings.Contains(text, "button=left") {
		t.Fatalf("stdout should pretty-print the button:\n%s", text)
	}
	if events[2].Button != "1" {
		t.Fatalf("ring button = %q, want decimal \"1\"", events[2].Button)
	}
	if !strings.Contains(text, `EVENT seq=2 kind=click win=10,20 root=110,220 button=left in_target=1 hit=plate/btn offset=2,-1 dist=0 dur=18ms`) {
		t.Fatalf("EVENT line does not follow §4.4's sample shape:\n%s", text)
	}
}

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

func TestNoteRateLimiter(t *testing.T) {
	f := newFake(200, 100)
	sb, out := sandboxFor(t, f, Config{SkipPrime: true})
	for i := 0; i < 20; i++ {
		sb.Note("boom %d", 1)
	}
	sb.flushOut()
	text := outText(out)
	n := strings.Count(text, "NOTE boom 1")
	if n != maxSameNote+1 { // 8 + the suppression line
		t.Fatalf("printed NOTE %d times, want %d (+1 suppression line):\n%s", n, maxSameNote, text)
	}
	if !strings.Contains(text, "suppressed") {
		t.Fatalf("missing suppression line:\n%s", text)
	}
}

func TestCheckerSeamStampsEvents(t *testing.T) {
	f := newFake(200, 100)
	var out bytes.Buffer
	cfg := Config{SkipPrime: true, RingCap: 64}
	cfg.Out = outPtr{&out}
	cfg.Checker = func(in CheckInput) ([]CheckView, error) {
		return []CheckView{
			{ID: "boardOffscreen", Level: "warn", Msg: "x<0", Active: true},
			{ID: "notReady", Active: false},
		}, nil
	}
	b := board.New(200, 100, 200, board.Background{})
	sb, err := New(cfg, b, f)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sb.stampChecks()
	if got := sb.LastChecks(); len(got) != 1 || got[0] != "boardOffscreen" {
		t.Fatalf("LastChecks = %v", got)
	}
	sb.emitEvents([]board.Event{{Kind: "press", Scope: "client", Client: []int{1, 2}, Root: []int{3, 4}}})
	evs, _ := b.Ring.Since(0, nil, 0)
	if len(evs) != 1 || len(evs[0].Checks) != 1 || evs[0].Checks[0] != "boardOffscreen" {
		t.Fatalf("event not stamped with the cached ledger: %+v", evs[0].Checks)
	}
	if !strings.Contains(outText(&out), "CHECK warn boardOffscreen x<0") {
		t.Fatalf("stdout missing the CHECK line:\n%s", outText(&out))
	}
}

// ---------------------------------------------------------------- Prime/READY

func TestPrimeReadiesAndWritesFiles(t *testing.T) {
	f := newFake(200, 100)
	var out bytes.Buffer
	ready := t.TempDir() + "/ready.json"
	cfg := Config{SkipPrime: true, ReadyFile: ready}
	cfg.Out = outPtr{&out}
	b := board.New(200, 100, 200, board.Background{})
	sb, err := New(cfg, b, f)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := sb.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	if !sb.Ready() {
		t.Fatal("Ready false after Prime")
	}
	calls := f.snapshotCalls()
	// order: present before sync before the READY line is meaningful; the
	// file exists only after both.
	var pIdx, sIdx = -1, -1
	for i, c := range calls {
		if c.what == "present" && pIdx < 0 {
			pIdx = i
		}
		if c.what == "sync" {
			sIdx = i
		}
	}
	if pIdx < 0 || sIdx < 0 || pIdx > sIdx {
		t.Fatalf("Prime did not Present then Sync: %v", calls)
	}
	if _, err := readFile(ready); err != nil {
		t.Fatalf("ready-file: %v", err)
	}
	if !strings.Contains(outText(&out), "READY win=0xfake0001") {
		t.Fatalf("READY line missing:\n%s", outText(&out))
	}
	if err := sb.Prime(); !errors.Is(err, ErrNotPrimed) {
		t.Fatalf("second Prime = %v, want ErrNotPrimed", err)
	}
}

// ---------------------------------------------------------------- FM22 / §4.5 wake-up timer

func ringCount(t *testing.T, sb *Sandbox) int {
	t.Helper()
	all, _ := sb.board.Ring.Since(0, nil, 0)
	return len(all)
}

// TestScrollSurfacesWithoutTrailingRaw is the §4.5 promise the old nextWake
// broke: 3x(press4,release4) and NOTHING ELSE — no trailing raw event, no op
// through the queue, and no Tick call by this test — must produce exactly one
// scroll{ticks:3}. A wheel release leaves NOTHING held (press4 holds it, the
// release unholds it), so the previous "arm a timer only while a button is
// held" answer armed nothing and the group surfaced only when the NEXT input
// arrived (box.sh leg (e) used to
// inject a flush click to hide that). The arrival is additionally timed: a
// regression to "never emitted" or "emitted only on the next event" fails.
func TestScrollSurfacesWithoutTrailingRaw(t *testing.T) {
	f := newFake(200, 100)
	sb, out := sandboxFor(t, f, Config{SkipPrime: true})
	coalesce := sb.machine.Cfg.ScrollCoalesce // the plan's --scroll-coalesce 50ms
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()

	p := image.Pt(60, 70)
	for i := 0; i < 3; i++ {
		sb.Raw() <- board.Raw{Kind: board.RawPress, Scope: "client", Detail: 4, Client: p, Root: p, T: time.Now()}
		sb.Raw() <- board.Raw{Kind: board.RawRelease, Scope: "client", Detail: 4, Client: p, Root: p, T: time.Now()}
	}
	// The last line that touches sb.Raw(). Everything below is observation.
	lastRelease := time.Now()

	wctx, wcancel := context.WithTimeout(ctx, 1*time.Second)
	defer wcancel()
	// Wait returns the INSTANT the event lands, so `delay` is the flush latency.
	evs, err := sb.board.Ring.Wait(wctx, 0, board.KindSet{"scroll": {}}, 1)
	if err != nil {
		t.Fatalf("no scroll event with no further input sent: %v\nstdout:\n%s", err, outText(out))
	}
	delay := time.Since(lastRelease)
	if len(evs) != 1 {
		t.Fatalf("scroll events = %d, want 1", len(evs))
	}
	s := evs[0]
	if s.ScrollTicks != 3 {
		t.Errorf("scroll_ticks = %d, want 3", s.ScrollTicks)
	}
	if s.ScrollDir != "up" {
		t.Errorf("scroll_dir = %q, want up (button 4)", s.ScrollDir)
	}
	t.Logf("scroll{ticks:%d dir:%s} arrived %v after the last wheel release (coalesce %v)",
		s.ScrollTicks, s.ScrollDir, delay, coalesce)
	if limit := coalesce + 50*time.Millisecond; delay > limit {
		t.Fatalf("scroll arrived %v after the last release, want <= %v — the owner did not arm its select timer on Machine.PendingDeadline", delay, limit)
	}

	// No trailing raw, no second flush: the scroll stays the LAST event and
	// the ring holds exactly its six raw siblings plus itself.
	time.Sleep(coalesce + 100*time.Millisecond)
	all, _ := sb.board.Ring.Since(0, nil, 0)
	if len(all) != 7 {
		t.Fatalf("ring holds %d events after a 6-raw wheel burst, want 7 (6 raw siblings + 1 scroll): %+v",
			len(all), kindsOf(all))
	}
	if all[len(all)-1].Kind != "scroll" {
		t.Errorf("last event is %q, want scroll (something arrived after the burst)", all[len(all)-1].Kind)
	}
	for _, e := range all {
		if e.Kind == "unmatched_press" || (e.Kind == "release" && e.Note == "unmatched") {
			t.Errorf("FM22: wheel burst produced %s %+v", e.Kind, e.Note)
		}
	}
	cancel()
	<-runDone
}

func kindsOf(evs []board.Event) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

// TestNextWakeArmsFromTheMachine is the boundary half of the same fix, run
// with NO Run goroutine (the test is the owner, so touching the machine is
// race-free): the deadline comes from the machine, an expired deadline re-arms
// at 1 ms (Machine.Tick's test is strict >), and ONE Tick consumes it — after
// which nextWake returns 0 and Run blocks with no timer at all. That is the
// bounded-spin proof: the 1 ms path can never re-arm itself.
func TestNextWakeArmsFromTheMachine(t *testing.T) {
	wheel := func(at time.Time) board.Raw {
		return board.Raw{Kind: board.RawPress, Scope: "client", Detail: 4,
			Client: image.Pt(10, 10), Root: image.Pt(10, 10), T: at}
	}
	t.Run("idle arms nothing", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		if d := sb.nextWake(); d != 0 {
			t.Fatalf("idle nextWake = %v, want 0 (Run must block with no timer)", d)
		}
	})
	t.Run("a wheel burst arms it although nothing is held at the select", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		now := time.Now()
		sb.handleInput(wheel(now))
		sb.handleInput(board.Raw{Kind: board.RawRelease, Scope: "client", Detail: 4,
			Client: image.Pt(10, 10), Root: image.Pt(10, 10), T: now.Add(time.Millisecond)})
		// The state Run's select actually sees: press4 held the wheel, the
		// release unheld it, and the accumulator is the only thing left — the
		// exact case where the old HeldButtons()-based nextWake answered 0.
		if held := sb.machine.HeldButtons(); len(held) != 0 {
			t.Fatalf("test premise changed: wheel still held after its release: %v", held)
		}
		// tLast is the RELEASE stamp (now+1ms), so the deadline sits at most
		// ScrollCoalesce+1ms ahead of this instant.
		d := sb.nextWake()
		if d <= 0 || d > 51*time.Millisecond {
			t.Fatalf("nextWake after a wheel burst = %v, want (0, 51ms]", d)
		}
		// One ms short of the deadline Tick still has nothing to say, so the
		// re-arm is a real wait and not a spin.
		sb.tickEmit(time.Now())
		if d := sb.nextWake(); d <= 0 {
			t.Fatalf("a live accumulator must keep arming a timer, got %v", d)
		}
	})
	t.Run("an expired deadline wakes once then stops", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		old := time.Now().Add(-2 * time.Second)
		sb.handleInput(wheel(old))
		sb.handleInput(board.Raw{Kind: board.RawRelease, Scope: "client", Detail: 4,
			Client: image.Pt(10, 10), Root: image.Pt(10, 10), T: old.Add(time.Millisecond)})
		if d := sb.nextWake(); d != time.Millisecond {
			t.Fatalf("nextWake past the deadline = %v, want the 1ms re-arm", d)
		}
		sb.tickEmit(time.Now()) // the wake that 1 ms bought
		if d := sb.nextWake(); d != 0 {
			t.Fatalf("nextWake after the flush = %v, want 0 — anything else re-arms every ms", d)
		}
	})
	t.Run("an expired held press wakes once then stops", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		sb.handleInput(board.Raw{Kind: board.RawPress, Scope: "client", Detail: 1,
			Client: image.Pt(10, 10), Root: image.Pt(10, 10), T: time.Now().Add(-time.Second)})
		if d := sb.nextWake(); d != time.Millisecond {
			t.Fatalf("nextWake past UnmatchedAfter = %v, want the 1ms re-arm", d)
		}
		before := ringCount(t, sb)
		sb.tickEmit(time.Now())
		if got := ringCount(t, sb); got != before+1 {
			t.Fatalf("the expiry emitted %d events, want exactly the unmatched_press", got-before)
		}
		if d := sb.nextWake(); d != 0 {
			t.Fatalf("nextWake after the unmatched_press = %v, want 0 (FM21's held button is not a timer)", d)
		}
		sb.tickEmit(time.Now()) // and a second wake stays silent
		if got := ringCount(t, sb); got != before+1 {
			t.Fatalf("second Tick emitted again: %d events", got-before)
		}
	})
	t.Run("an unanswered key press arms it", func(t *testing.T) {
		f := newFake(200, 100)
		sb, _ := sandboxFor(t, f, Config{SkipPrime: true})
		sb.handleInput(board.Raw{Kind: board.RawKeyPress, Scope: "client", Detail: 38,
			Key: "a", T: time.Now()})
		if d := sb.nextWake(); d <= 0 || d > 750*time.Millisecond {
			t.Fatalf("nextWake after a key press = %v, want (0, 750ms]", d)
		}
		sb.handleInput(board.Raw{Kind: board.RawKeyRelease, Scope: "client", Detail: 38,
			Key: "a", T: time.Now()})
		if d := sb.nextWake(); d != 0 {
			t.Fatalf("nextWake after the release = %v, want 0", d)
		}
	})
}
