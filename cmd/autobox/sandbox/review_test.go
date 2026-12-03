// review_test.go — conformance-review regressions at the sandbox layer
// (headless, fake presenter): Fix 1's capture_w stamping and Fix 6a's FM11
// guarantee (a ConfigureNotify NEVER moves the client origin).
package sandbox

import (
	"bytes"
	"context"
	"image"
	"testing"
	"time"

	"autobox/board"
)

func reviewBoard372ScreenScope(t *testing.T) (*Sandbox, *fakePresenter, *bytes.Buffer) {
	t.Helper()
	f := newFake(372, 800)
	// The fake lies EXACTLY like the real presenter: LiveGeometry fills
	// CaptureW with the client width (xwindow/readback.go). The bug was that
	// nothing downstream corrected it for a screen-scope board.
	f.mu.Lock()
	f.geo.CaptureW = 372
	f.mu.Unlock()
	b := board.New(372, 800, 1280, board.Background{Mode: "flat"}) // capture.scope screen, width 1280
	cfg := Config{SkipPrime: true, Quiet: true, RingCap: 64, OpTimeout: 2 * time.Second}
	var out bytes.Buffer
	cfg.Out = outPtr{&out}
	sb, err := New(cfg, b, f)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return sb, f, &out
}

// TestCaptureWStampedFromBoardEveryRefresh: sandbox.setGeo must overwrite the
// presenter's CaptureW with the BOARD's (the spec's capture.scope/width) on
// every refresh path — Prime, Do, Peek, Map/Configure — so /geometry, READY
// and the checks answer ONE number (review Fix 1; the screen-scope case that
// made GET /geometry.capture_w say 372 while READY said 1280).
func TestCaptureWStampedFromBoardEveryRefresh(t *testing.T) {
	sb, f, _ := reviewBoard372ScreenScope(t)

	if err := sb.Prime(); err != nil {
		t.Fatalf("Prime: %v", err)
	}
	if got := sb.Geometry().CaptureW; got != 1280 {
		t.Errorf("after Prime Geometry().CaptureW = %d, want the board's 1280 (fake reported %d)", got, 372)
	}

	rctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sb.Run(rctx) }()

	ctx := context.Background()
	var peekW, doW int
	if err := sb.Peek(ctx, "peek", func(c *Ctx) error {
		peekW = c.Geo.CaptureW
		return nil
	}); err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if peekW != 1280 {
		t.Errorf("Ctx.Geo.CaptureW in a Peek = %d, want 1280", peekW)
	}
	if err := sb.Do(ctx, "do", func(c *Ctx) error {
		doW = c.Geo.CaptureW
		return nil
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if doW != 1280 {
		t.Errorf("Ctx.Geo.CaptureW in a Do = %d, want 1280", doW)
	}

	// The Map/Configure refresh path too: the presenter keeps reporting its
	// client width; after a RawMap the owner's copy must show the BOARD's.
	f.mu.Lock()
	f.geo.CaptureW = 372 // the presenter keeps lying; the owner must correct
	f.mu.Unlock()
	before := len(f.callsOf("geometry"))
	sb.Raw() <- board.Raw{Kind: board.RawMap, Scope: "client", T: time.Now()}
	deadline := time.Now().Add(3 * time.Second)
	var got int
	for time.Now().Before(deadline) {
		got = sb.Geometry().CaptureW
		if len(f.callsOf("geometry")) > before && got == 1280 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(f.callsOf("geometry")) <= before {
		t.Fatal("RawMap never re-read LiveGeometry")
	}
	if got != 1280 {
		t.Errorf("after RawMap refresh CaptureW = %d, want 1280", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	_ = f
}

// TestConfigureNeverMovesClientOrigin (review Fix 6a, plan FM11):
// ConfigureNotify's x/y are PARENT-relative under a reparenting WM — the Pump
// therefore delivers SIZE ONLY, and even a Raw whose Region carries the
// hostile origin (-30,-50) must not move the client origin: the origin lives
// in LiveGeometry/TranslateCoordinates (the fake's stand-in: it reports
// 100,200 and nothing may overwrite that from event fields).
func TestConfigureNeverMovesClientOrigin(t *testing.T) {
	f := newFake(64, 48)
	f.mu.Lock()
	f.geo.Client = board.Rect{X: 100, Y: 200, W: 64, H: 48}
	f.geo.Frame = f.geo.Client
	f.geo.CaptureW = 64
	f.mu.Unlock()
	cfg := Config{SkipPrime: true, Quiet: true, RingCap: 64, OpTimeout: 2 * time.Second}
	var out bytes.Buffer
	cfg.Out = outPtr{&out}
	b := board.New(64, 48, 64, board.Background{Mode: "flat"})
	sb, err := New(cfg, b, f)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sb.Run(ctx) }()

	// A Configure whose Region origin is the parent-relative lie (-30,-50)
	// and whose size is UNCHANGED: the owner must keep the Translate-
	// Coordinates origin and only repaint.
	sb.Raw() <- board.Raw{Kind: board.RawConfigure, Scope: "client",
		Region: image.Rect(-30, -50, 34, -2), T: time.Now()} // Dx 64, Dy 48

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.callsOf("geometry")) >= 1 { // the Configure re-read LiveGeometry
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	g := sb.Geometry()
	if g.Client.X != 100 || g.Client.Y != 200 {
		t.Fatalf("Configure MOVED the client origin to %d,%d — FM11: event x/y are parent-relative and must never reach Geometry.Client", g.Client.X, g.Client.Y)
	}
	if g.Client.W != 64 || g.Client.H != 48 {
		t.Errorf("client size changed: %+v", g.Client)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
