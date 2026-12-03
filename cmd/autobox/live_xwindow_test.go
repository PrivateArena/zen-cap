package main

// live_xwindow_test.go — Live tests for blueprint rows 14-18 (steps S7+S8).
// Every test here is named TestLive* so `-run Live` selects them, takes the
// process-wide live lock, and runs ONLY on a scratch display
// (requireScratchDisplay skips ":0"/":0.0" and headless — FM26).
//
// XTEST note (plan §1): no shipped autobox code may call XTEST, grab, or
// warp. These tests are the ONE allowed exception: they inject button/key
// events via xtest on the scratch display only.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"autobox/board"
	"autobox/xwindow"
)

// ---------------------------------------------------------------- helpers

func testConn(t *testing.T, display string) *xgb.Conn {
	t.Helper()
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		t.Fatalf("test connect %s: %v", display, err)
	}
	// XTEST requests need the extension registered on THIS connection
	// (pkg/target/x11.go does the same before its injections).
	if err := xtest.Init(c); err != nil {
		t.Fatalf("xtest.Init: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func newTestWindow(t *testing.T, display string, cfg xwindow.Config) *xwindow.Window {
	t.Helper()
	cfg.Display = display
	if cfg.Name == "" {
		cfg.Name = "autobox"
	}
	if cfg.Class == "" {
		cfg.Class = "AutoboxLive"
	}
	if cfg.W == 0 {
		cfg.W, cfg.H = 400, 300
	}
	w, err := xwindow.New(cfg)
	if err != nil {
		t.Fatalf("xwindow.New(%+v): %v", cfg, err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Logf("note: window close reported: %v", err)
		}
	})
	return w
}

// pattern is a deterministic pseudo-random gradient plus a flat filled rect:
// two structurally different regions so a stride/skew bug or a silent clip
// cannot hide inside a uniform field.
func pattern(w, h, salt int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i+0] = byte((x*3 + y + salt) % 256)
			img.Pix[i+1] = byte((x + y*2 + salt*7) % 256)
			img.Pix[i+2] = byte((x*x + y*y + salt) % 256)
			img.Pix[i+3] = 0xff
		}
	}
	for y := 40; y < 120 && y < h; y++ {
		for x := 60; x < 200 && x < w; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 0xff, 0x00, 0x40, 0xff
		}
	}
	return img
}

// cmpRegion fails the test at the first differing pixel (coords in the
// shared image coordinate space of a and b).
func cmpRegion(t *testing.T, a, b *image.RGBA, r image.Rectangle, label string) {
	t.Helper()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ai := a.PixOffset(x, y)
			bi := b.PixOffset(x, y)
			if !bytes.Equal(a.Pix[ai:ai+4], b.Pix[bi:bi+4]) {
				t.Fatalf("%s: pixel (%d,%d): want RGBA %v, got %v", label, x, y,
					a.Pix[ai:ai+4], b.Pix[bi:bi+4])
			}
		}
	}
}

// XTEST injection helpers — test-only by plan §1 design.
func xtestMotion(t *testing.T, c *xgb.Conn, x, y int) {
	t.Helper()
	if err := xtest.FakeInputChecked(c, xproto.MotionNotify, 0, 0, 0, int16(x), int16(y), 0).Check(); err != nil {
		t.Fatalf("XTEST warp: %v", err)
	}
}

func xtestButton(t *testing.T, c *xgb.Conn, kind byte, button byte) {
	t.Helper()
	if err := xtest.FakeInputChecked(c, kind, button, 0, 0, 0, 0, 0).Check(); err != nil {
		t.Fatalf("XTEST button %d kind %d: %v", button, kind, err)
	}
}

func xtestKey(t *testing.T, c *xgb.Conn, kind byte, keycode byte) {
	t.Helper()
	if err := xtest.FakeInputChecked(c, kind, keycode, 0, 0, 0, 0, 0).Check(); err != nil {
		t.Fatalf("XTEST key %d kind %d: %v", keycode, kind, err)
	}
}

func clickAt(t *testing.T, c *xgb.Conn, x, y int, button byte) {
	t.Helper()
	xtestMotion(t, c, x, y)
	xtestButton(t, c, xproto.ButtonPress, button)
	xtestButton(t, c, xproto.ButtonRelease, button)
}

// waitFor pulls events out of raw until pred matches (or the timeout dies).
// Events that do not match are returned in `skipped` for optional asserts.
func waitFor(t *testing.T, raw <-chan board.Raw, timeout time.Duration, pred func(board.Raw) bool, label string) (board.Raw, []board.Raw) {
	t.Helper()
	deadline := time.After(timeout)
	var skipped []board.Raw
	for {
		select {
		case r := <-raw:
			if pred(r) {
				return r, skipped
			}
			skipped = append(skipped, r)
		case <-deadline:
			t.Fatalf("timeout after %v waiting for %s (skipped %d events: %+v)", timeout, label, len(skipped), skipped)
		}
	}
}

func startPump(t *testing.T, w *xwindow.Window) (<-chan board.Raw, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	raw := make(chan board.Raw, 256)
	go func() {
		// No t.Logf here: at cleanup the test may already be completed and
		// logging from a live goroutine after that panics. The pump's terminal
		// errors are asserted by the tests that care (server death);
		// everywhere else the window Close at cleanup ends the pump with
		// ErrServerGone, which is expected and not a failure.
		_ = w.Pump(ctx, raw)
	}()
	t.Cleanup(cancel)
	return raw, cancel
}

// ---------------------------------------------------------------- row 14

func TestLiveWindowMapState(t *testing.T) {
	display := ensureScratchDisplay(t)
	cfg := xwindow.Config{Name: "autobox-map", Class: "AutoboxLive", X: 150, Y: 120, W: 400, H: 300, BGHex: "202020"}
	w := newTestWindow(t, display, cfg)

	if got := w.ID(); got == 0 {
		t.Fatal("ID() == 0")
	}
	if cw, ch := w.Size(); cw != 400 || ch != 300 {
		t.Fatalf("Size() = %d,%d, want 400,300", cw, ch)
	}
	ox, oy, err := w.ClientOrigin()
	if err != nil {
		t.Fatalf("ClientOrigin: %v", err)
	}
	if ox != 150 || oy != 120 {
		t.Fatalf("ClientOrigin = %d,%d, want the requested 150,120", ox, oy)
	}

	g, err := w.LiveGeometry()
	if err != nil {
		t.Fatalf("LiveGeometry: %v", err)
	}
	if g.MapState != "viewable" {
		t.Fatalf("MapState = %q, want viewable", g.MapState)
	}
	if g.Depth != 24 || g.BPP != 32 {
		t.Fatalf("depth/bpp = %d/%d, want 24/32 (xvfb.sh pins 24; anything else means the New() guard leaked)", g.Depth, g.BPP)
	}
	if g.Client != (board.Rect{X: 150, Y: 120, W: 400, H: 300}) {
		t.Fatalf("Client rect = %+v", g.Client)
	}

	// RootSize must equal the LIVE GetGeometry(root) on an independent
	// connection — the value a cached Setup() could never contradict.
	// The RESIZE transition itself is attempted by
	// TestLiveRootResizeFollowsLiveConnection (live_review_test.go): it
	// proves per-connection live reads on two private Xvibs and only claims
	// the full follow-live-resize proof if the server honours RandR
	// SetScreenSize (measured: plain Xvfb refuses — the gap is recorded in
	// README §8.18, not papered over).
	c := testConn(t, display)
	rg, err := xproto.GetGeometry(c, xproto.Drawable(w.Root())).Reply()
	if err != nil {
		t.Fatalf("control GetGeometry(root): %v", err)
	}
	if g.RootSize.W != int(rg.Width) || g.RootSize.H != int(rg.Height) {
		t.Fatalf("RootSize %+v differs from live GetGeometry(root) %dx%d", g.RootSize, rg.Width, rg.Height)
	}
}

// ---------------------------------------------------------------- row 15 (S7 paint gate)

// TestLivePaintGate is the plan's C2 headline gate: composite a known
// pattern, Present it, Sync, Readback the SAME rect, assert BYTE-IDENTICAL.
func TestLivePaintGate(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 372, 400
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-paint", Class: "AutoboxLive", X: 20, Y: 10, W: W, H: H, BGHex: "102030"})
	src := pattern(W, H, 7)
	if err := w.Present(src, image.Rect(0, 0, W, H)); err != nil {
		t.Fatalf("Present: %v", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	back, err := w.Readback(image.Rect(0, 0, W, H))
	if err != nil {
		t.Fatalf("Readback: %v", err)
	}
	cmpRegion(t, src, back, image.Rect(0, 0, W, H), "paint gate")
	// Both are dense with identical bounds: the whole-buffer comparison is
	// the literal "byte-identical" claim (alpha normalised to 0xff by
	// Readback; src is fully opaque).
	if !bytes.Equal(src.Pix, back.Pix) {
		for i := range src.Pix {
			if src.Pix[i] != back.Pix[i] {
				t.Fatalf("byte %d (pixel %d): src 0x%02x vs readback 0x%02x", i, i/4, src.Pix[i], back.Pix[i])
			}
		}
	}
}

func TestLivePresentSubRectNeighboursUntouched(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 400, 300
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-sub", Class: "AutoboxLive", X: 30, Y: 30, W: W, H: H})
	full := image.Rect(0, 0, W, H)
	v1 := pattern(W, H, 1)
	if err := w.Present(v1, full); err != nil {
		t.Fatalf("Present full v1: %v", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	base, err := w.Readback(full)
	if err != nil {
		t.Fatalf("Readback base: %v", err)
	}
	cmpRegion(t, v1, base, full, "sub-rect: baseline")

	rows := image.Rect(0, 200, W, 260) // rows 200..260 only
	v2 := pattern(W, H, 2)
	if err := w.Present(v2, rows); err != nil {
		t.Fatalf("Present rows 200..260: %v", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	after, err := w.Readback(full)
	if err != nil {
		t.Fatalf("Readback after: %v", err)
	}
	// Neighbours still hold v1...
	cmpRegion(t, v1, after, image.Rect(0, 0, W, 200), "sub-rect: rows above 200")
	cmpRegion(t, v1, after, image.Rect(0, 260, W, H), "sub-rect: rows below 260")
	// ...and the presented band holds v2.
	cmpRegion(t, v2, after, rows, "sub-rect: band 200..260")
	// And the band alone, read back directly, equals v2 exactly. (band has
	// bounds (0,0,W,60): its (0,0) is the window's (0,200), so compare in
	// source space via the clipped helper.)
	band, err := w.Readback(rows)
	if err != nil {
		t.Fatalf("Readback band: %v", err)
	}
	cmpRegionClipped(t, v2, band, rows, "sub-rect: band direct")
}

func TestLivePresentClampedRect(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 400, 300
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-clip", Class: "AutoboxLive", X: 40, Y: 40, W: W, H: H})
	// Source WIDER than the window so the clamp below comes from the window
	// edge, not the source bounds.
	src := pattern(W+64, H, 3)
	// Rect hanging 12 px off the right edge (row 15's acceptance case).
	asked := image.Rect(W-40, 50, W+12, 90)
	err := w.Present(src, asked)
	if !errors.Is(err, xwindow.ErrRectOutsideWindow) {
		t.Fatalf("Present(off-edge) err = %v, want ErrRectOutsideWindow", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// The VISIBLE part still matches byte-for-byte (the clamp is painted,
	// not silently dropped — FM8).
	visible := image.Rect(W-40, 50, W, 90)
	back, err := w.Readback(visible)
	if err != nil {
		t.Fatalf("Readback(visible): %v", err)
	}
	cmpRegionClipped(t, src, back, visible, "clamped rect visible part")
}

// cmpRegionClipped compares a (source-space) against b (origin-space:
// b has bounds (0,0,dx,dy) covering r).
func cmpRegionClipped(t *testing.T, a *image.RGBA, b *image.RGBA, r image.Rectangle, label string) {
	t.Helper()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ai := a.PixOffset(x, y)
			bi := b.PixOffset(x-r.Min.X, y-r.Min.Y)
			if !bytes.Equal(a.Pix[ai:ai+4], b.Pix[bi:bi+4]) {
				t.Fatalf("%s: pixel (%d,%d): want %v got %v", label, x, y, a.Pix[ai:ai+4], b.Pix[bi:bi+4])
			}
		}
	}
}

func TestLivePresentNonDenseStride(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 400, 300
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-stride", Class: "AutoboxLive", X: 60, Y: 60, W: W, H: H})
	// A sub-image of a bigger buffer: bounds.Min is NOT the origin and
	// Stride is the FULL buffer row, > Dx*4 — exactly the shape that smears
	// when the upload derives the stride from the rect width.
	big := pattern(W, H, 5)
	sub := big.SubImage(image.Rect(10, 5, W-10, H-5)).(*image.RGBA)
	if sub.Stride <= sub.Rect.Dx()*4 {
		t.Fatalf("fixture broken: Stride %d not larger than Dx*4 %d", sub.Stride, sub.Rect.Dx()*4)
	}
	if sub.Rect.Min != (image.Point{X: 10, Y: 5}) {
		t.Fatalf("fixture broken: sub bounds %v", sub.Rect)
	}
	if err := w.Present(sub, sub.Bounds()); err != nil {
		t.Fatalf("Present(non-dense): %v", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	back, err := w.Readback(sub.Bounds())
	if err != nil {
		t.Fatalf("Readback: %v", err)
	}
	cmpRegionClipped(t, sub, back, sub.Bounds(), "non-dense stride")
}

// ---------------------------------------------------------------- row 16

func TestLiveReadbackRectOffset(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 320, 240
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-rb", Class: "AutoboxLive", X: 80, Y: 20, W: W, H: H})
	src := pattern(W, H, 11)
	if err := w.Present(src, image.Rect(0, 0, W, H)); err != nil {
		t.Fatalf("Present: %v", err)
	}
	if err := w.Sync(); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	r := image.Rect(37, 41, 260, 210)
	back, err := w.Readback(r)
	if err != nil {
		t.Fatalf("Readback(offset rect): %v", err)
	}
	if back.Bounds() != image.Rect(0, 0, r.Dx(), r.Dy()) {
		t.Fatalf("Readback bounds = %v, want %v", back.Bounds(), image.Rect(0, 0, r.Dx(), r.Dy()))
	}
	cmpRegionClipped(t, src, back, r, "readback offset rect")

	// Pointer/Focus surfaces answer on a WM-less Xvfb (values are not
	// asserted — other tests may have left the pointer where they left it;
	// the LIVENESS of the round-trip is the assertion here).
	if _, err := w.Pointer(); err != nil {
		t.Fatalf("Pointer: %v", err)
	}
	if _, _, err := w.Focus(); err != nil {
		t.Fatalf("Focus: %v", err)
	}
}

// ---------------------------------------------------------------- rows 17/18 (S8)

func TestLiveExposeAndConfigureReachOwner(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 300, 200
	cfgX, cfgY := 600, 400
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-expose", Class: "AutoboxLive", X: cfgX, Y: cfgY, W: W, H: H})
	raw, _ := startPump(t, w)

	c := testConn(t, display)
	win := xproto.Window(w.ID())
	// ClearArea with exposures=true forces Expose events (Xvfb has no
	// backing store: this is exactly the FM5 situation the repaint policy
	// exists for).
	if err := xproto.ClearAreaChecked(c, true, win, 0, 0, uint16(W), uint16(H)).Check(); err != nil {
		t.Fatalf("ClearArea: %v", err)
	}
	if _, err := xproto.GetGeometry(c, xproto.Drawable(win)).Reply(); err != nil {
		t.Fatalf("control round-trip: %v", err)
	}

	full := image.Rect(0, 0, W, H)
	deadline := time.Now().Add(3 * time.Second)
	sawMap := false
	exposeUnion := image.Rectangle{}
	exposeCount := 0
	for time.Now().Before(deadline) {
		var r board.Raw
		select {
		case r = <-raw:
		case <-time.After(500 * time.Millisecond):
			if exposeCount > 0 {
				goto done
			}
			t.Fatal("no events arrived at all (MapNotify replay or Expose missing)")
		}
		switch r.Kind {
		case board.RawMap:
			sawMap = true
		case board.RawExpose:
			exposeCount++
			if !full.Union(r.Region).Eq(full) {
				t.Fatalf("Expose region %v outside the window rect %v", r.Region, full)
			}
			exposeUnion = exposeUnion.Union(r.Region)
		}
		if sawMap && exposeCount > 0 && exposeUnion.Eq(full) {
			break
		}
	}
done:
	if !sawMap {
		t.Fatal("RawMap never reached the owner (MapNotify replay broken?)")
	}
	if exposeCount == 0 || exposeUnion != full {
		t.Fatalf("exposes=%d union=%v, want coverage of %v", exposeCount, exposeUnion, full)
	}

	// ConfigureNotify reaches the owner carrying SIZE ONLY (FM11): move the
	// window from the test connection; the Raw must not smuggle the new
	// parent-relative x/y through as root coordinates.
	if err := xproto.ConfigureWindowChecked(c, win, xproto.ConfigWindowX|xproto.ConfigWindowY,
		[]uint32{uint32(cfgX + 10), uint32(cfgY + 10)}).Check(); err != nil {
		t.Fatalf("ConfigureWindow: %v", err)
	}
	rc, skipped := waitFor(t, raw, 3*time.Second, func(r board.Raw) bool { return r.Kind == board.RawConfigure }, "RawConfigure")
	if rc.Region != full {
		t.Fatalf("RawConfigure region = %v, want size-only %v (x/y must never be forwarded as root coords)", rc.Region, full)
	}
	_ = skipped
}

func TestLiveClickArrival(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 300, 200
	WX, WY := 200, 150
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-click", Class: "AutoboxLive", X: WX, Y: WY, W: W, H: H})
	raw, _ := startPump(t, w)
	c := testConn(t, display)

	// Click INSIDE the window at root (250,200) → client (50,50).
	insideX, insideY := 250, 200
	clickAt(t, c, insideX, insideY, 1)
	pr, _ := waitFor(t, raw, 3*time.Second, func(r board.Raw) bool {
		return r.Kind == board.RawPress && r.Scope == "client"
	}, "client RawPress")
	if pr.Detail != 1 {
		t.Fatalf("press button = %d, want 1", pr.Detail)
	}
	if pr.Client != (image.Point{X: 50, Y: 50}) {
		t.Fatalf("press Client = %v, want (50,50) as delivered by the event", pr.Client)
	}
	// FM10, the falsifiable form: Root comes from the EVENT, so it must
	// equal the point THIS test warped to — independent of any origin the
	// pump could have cached.
	if pr.Root != (image.Point{X: insideX, Y: insideY}) {
		t.Fatalf("press Root = %v, want the injected root point (%d,%d) (root coords must be as-delivered, not derived)", pr.Root, insideX, insideY)
	}
	// Cross-check against an independently obtained client origin.
	ox, oy, err := w.ClientOrigin()
	if err != nil {
		t.Fatalf("ClientOrigin: %v", err)
	}
	if pr.Root.X != pr.Client.X+ox || pr.Root.Y != pr.Client.Y+oy {
		t.Fatalf("root != client+origin: root %v client %v origin %d,%d", pr.Root, pr.Client, ox, oy)
	}
	// The release sibling arrives too (every derived event keeps its raw
	// siblings, §4.5).
	waitFor(t, raw, 3*time.Second, func(r board.Raw) bool {
		return r.Kind == board.RawRelease && r.Scope == "client" && r.Detail == 1
	}, "client RawRelease")

	// A press OUTSIDE the window must arrive with Scope "root" — needs the
	// root watch, which is best-effort by design; on a server that refuses
	// it we SKIP this half with the reason (never fail: Xvfb answers fine).
	t.Run("rootScope", func(t *testing.T) {
		if err := w.WatchRoot(); err != nil {
			if errors.Is(err, xwindow.ErrRootNotSelectable) {
				t.Skipf("root not selectable on this server: %v", err)
			}
			t.Fatalf("WatchRoot: %v", err)
		}
		clickAt(t, c, 50, 50, 2) // button 2 at a root point, outside every autobox window
		rr, _ := waitFor(t, raw, 3*time.Second, func(r board.Raw) bool {
			return r.Kind == board.RawPress && r.Scope == "root"
		}, `root-scope RawPress`)
		if rr.Root != (image.Point{X: 50, Y: 50}) {
			t.Fatalf("root-scope press Root = %v, want (50,50)", rr.Root)
		}
		if rr.Detail != 2 {
			t.Fatalf("root-scope press button = %d, want 2", rr.Detail)
		}
	})
}

func TestLiveKeyDecode(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 300, 200
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-key", Class: "AutoboxLive", X: 300, Y: 300, W: W, H: H})
	raw, _ := startPump(t, w)
	c := testConn(t, display)

	km, err := xwindow.LoadKeyMap(c)
	if err != nil {
		t.Fatalf("LoadKeyMap: %v", err)
	}
	kc, ok := km.KeycodeForSym(0x61) // 'a'
	if !ok {
		t.Skip("no keycode maps to keysym 'a' on this server")
	}
	if km.IsModifier(kc) {
		t.Fatalf("keycode %d ('a') reported as modifier", kc)
	}
	if nm := km.Name(kc, 0); nm != "a" {
		t.Fatalf("Name('a' keycode, state 0) = %q, want \"a\"", nm)
	}

	// No WM on Xvfb ⇒ the focus is PointerRoot: keys land in the window
	// under the pointer (FM23), so park the pointer inside first.
	xtestMotion(t, c, 350, 350)
	time.Sleep(50 * time.Millisecond) // let focus follow the pointer

	// The plan's auto-repeat probe (§4.5): type "aaaa" as 4 press+release
	// pairs and expect EXACTLY 4 key events — XTEST injection is assumed
	// (and here pinned) not to trigger server auto-repeat.
	const presses = 4
	for i := 0; i < presses; i++ {
		xtestKey(t, c, xproto.KeyPress, kc)
		xtestKey(t, c, xproto.KeyRelease, kc)
		time.Sleep(10 * time.Millisecond)
	}
	deadline := time.Now().Add(1200 * time.Millisecond)
	gotPress, gotRelease := 0, 0
	for time.Now().Before(deadline) {
		select {
		case r := <-raw:
			switch r.Kind {
			case board.RawKeyPress:
				gotPress++
				if r.Key != "a" {
					t.Fatalf("RawKeyPress Key = %q, want \"a\" (keymap decode)", r.Key)
				}
				if r.Scope != "client" {
					t.Fatalf("key press scope = %q, want client (keys must land in our window)", r.Scope)
				}
				if r.Detail != kc {
					t.Fatalf("RawKeyPress Detail = %d, want keycode %d", r.Detail, kc)
				}
			case board.RawKeyRelease:
				gotRelease++
				if r.Key != "a" {
					t.Fatalf("RawKeyRelease Key = %q, want \"a\"", r.Key)
				}
			}
		case <-time.After(400 * time.Millisecond):
			goto done
		}
	}
done:
	if gotPress != presses {
		t.Fatalf("auto-repeat probe: got %d RawKeyPress events, want exactly %d (XTEST must not trigger server auto-repeat, plan §4.5)", gotPress, presses)
	}
	if gotRelease != presses {
		t.Fatalf("got %d RawKeyRelease events, want exactly %d", gotRelease, presses)
	}
}

func TestLiveScrollButton4(t *testing.T) {
	display := ensureScratchDisplay(t)
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-scroll", Class: "AutoboxLive", X: 500, Y: 300, W: 200, H: 200})
	raw, _ := startPump(t, w)
	c := testConn(t, display)

	xtestMotion(t, c, 550, 350) // pointer inside the window
	xtestButton(t, c, xproto.ButtonPress, 4)
	xtestButton(t, c, xproto.ButtonRelease, 4)

	pr, _ := waitFor(t, raw, 3*time.Second, func(r board.Raw) bool {
		return r.Kind == board.RawPress && r.Scope == "client"
	}, "scroll press")
	if pr.Detail != 4 {
		t.Fatalf("press detail = %d, want 4 (button 4 = wheel up, plan §4.5 sign table)", pr.Detail)
	}
	rel, _ := waitFor(t, raw, 3*time.Second, func(r board.Raw) bool {
		return r.Kind == board.RawRelease && r.Scope == "client"
	}, "scroll release")
	if rel.Detail != 4 {
		t.Fatalf("release detail = %d, want 4", rel.Detail)
	}
}

func TestLiveHelperAndDuplicateClass(t *testing.T) {
	display := ensureScratchDisplay(t)
	class := "AutoboxHelper"
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-help", Class: class, X: 100, Y: 450, W: 150, H: 120, Helper: true})
	c := testConn(t, display)

	// Two windows share WM_CLASS: the real one and the InputOnly twin.
	all := windowsWithClass(t, c, class)
	if len(all) != 2 {
		t.Fatalf("windows with class %q: %v, want 2 (main + helper)", class, idsHex(all))
	}
	sawHelper := false
	for _, id := range all {
		if id == w.ID() {
			continue
		}
		a, err := xproto.GetWindowAttributes(c, xproto.Window(id)).Reply()
		if err != nil {
			t.Fatalf("twin attrs: %v", err)
		}
		if a.Class == xproto.WindowClassInputOnly {
			sawHelper = true
		}
	}
	if !sawHelper {
		t.Fatal("helper twin is not InputOnly (port of dummytarget helper broken?)")
	}

	// DuplicateClassWins applies the pkg/display filter: the InputOnly twin
	// must NOT be returned (FM14 — the engine could never capture it).
	dups, err := w.DuplicateClassWins()
	if err != nil {
		t.Fatalf("DuplicateClassWins: %v", err)
	}
	if len(dups) != 1 || dups[0] != w.ID() {
		t.Fatalf("DuplicateClassWins = %v, want exactly [%#x] (helper filtered)", idsHex(dups), w.ID())
	}

	// A SECOND PLAIN window with the same class (a stale second board,
	// FM13) must be found. (No reparenting decoy: Xvfb has no WM, so the
	// two-level QueryTree fallback has no frames to walk here.)
	dec := makeDecoyWindow(t, c, xproto.Window(w.Root()), class, 700, 500, 120, 90)
	dups2, err := w.DuplicateClassWins()
	if err != nil {
		t.Fatalf("DuplicateClassWins(with decoy): %v", err)
	}
	if !containsID(dups2, w.ID()) || !containsID(dups2, uint32(dec)) || len(dups2) != 2 {
		t.Fatalf("DuplicateClassWins = %v, want both 0x%x and decoy 0x%x", idsHex(dups2), w.ID(), uint32(dec))
	}
}

func TestLiveObscuredRootPress(t *testing.T) {
	display := ensureScratchDisplay(t)
	WX, WY := 400, 300
	w := newTestWindow(t, display, xwindow.Config{Name: "autobox-obs", Class: "AutoboxLive", X: WX, Y: WY, W: 200, H: 150})
	c := testConn(t, display)
	if err := w.WatchRoot(); err != nil {
		if errors.Is(err, xwindow.ErrRootNotSelectable) {
			t.Skipf("root not selectable on this server: %v", err)
		}
		t.Fatalf("WatchRoot: %v", err)
	}
	raw, _ := startPump(t, w)

	// An obscuring window on top of ours, selecting NO events: a press on
	// the covered part must reach the owner with Scope=="root" (FM8), and
	// LiveGeometry must list it in ObscuredAbove (FM9).
	dec := makeDecoyWindow(t, c, xproto.Window(w.Root()), "AutoboxObsc", WX, WY, 200, 150)

	g, err := w.LiveGeometry()
	if err != nil {
		t.Fatalf("LiveGeometry: %v", err)
	}
	if !containsID(g.ObscuredAbove, uint32(dec)) {
		t.Fatalf("ObscuredAbove = %v, want it to include the obscuring window 0x%x", idsHex(g.ObscuredAbove), uint32(dec))
	}

	clickAt(t, c, WX+20, WY+20, 1) // over the decoy, so over the COVERED part of ours
	pr, _ := waitFor(t, raw, 3*time.Second, func(r board.Raw) bool {
		return r.Kind == board.RawPress && r.Scope == "root"
	}, `root-scope press over covered area`)
	if pr.Root != (image.Point{X: WX + 20, Y: WY + 20}) {
		t.Fatalf("root press coords = %v, want (%d,%d)", pr.Root, WX+20, WY+20)
	}
}

// ---------------------------------------------------------------- FM24 server death / FM30 depth

// startXvfbPrivate brings up a PRIVATE Xvfb on a free display among :97-:95
// (never :99 — these tests kill or reject against their servers) and returns
// the display, the process and its captured stderr. Cleanup kills and reaps
// it and removes any leftover socket/lock files.
func startXvfbPrivate(t *testing.T, res string) (string, *exec.Cmd, *bytes.Buffer) {
	t.Helper()
	n := 0
	for _, cand := range []int{97, 96, 95} {
		if _, err := os.Stat(filepath.Join("/tmp/.X11-unix", fmt.Sprintf("X%d", cand))); os.IsNotExist(err) {
			n = cand
			break
		}
	}
	if n == 0 {
		t.Skip("no free private display among :97 :96 :95")
	}
	num := fmt.Sprintf("%d", n)
	sock := filepath.Join("/tmp/.X11-unix", "X"+num)
	lock := "/tmp/.X" + num + "-lock"

	cmd := exec.Command("Xvfb", ":"+num, "-screen", "0", res, "-nolisten", "tcp")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Skipf("Xvfb not runnable: %v", err)
	}
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		_ = os.Remove(sock)
		_ = os.Remove(lock)
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Skipf("private Xvfb :%s never created its socket: %s", num, stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	return ":" + num, cmd, &stderr
}

// TestLiveDepth16Refused proves the FM30 guard against a REAL odd-depth
// server: Xvfb accepts -screen 0 ...x16 (only 32 is refused by Xvfb itself),
// and xwindow.New must refuse to run on it, naming the accepted pairs. The
// lifecycle-side guard (xvfb.sh, row 2) already pins 24; this is the
// library-side one from row 14.
func TestLiveDepth16Refused(t *testing.T) {
	liveLock(t)
	requireScratchDisplay(t) // guard/serialisation only; the server is private
	disp, _, stderr := startXvfbPrivate(t, "800x600x16")
	w, err := xwindow.New(xwindow.Config{Display: disp, Name: "autobox-d16", Class: "AutoboxD16", X: 5, Y: 5, W: 64, H: 64})
	if err == nil {
		_ = w.Close()
		t.Fatalf("New on depth-16 %s SUCCEEDED — FM30 guard leaked (server stderr: %s)", disp, stderr.String())
	}
	if !strings.Contains(err.Error(), "(24,32)") || !strings.Contains(err.Error(), "(32,32)") {
		t.Fatalf("depth-16 refusal %q does not name the accepted pairs (24,32)/(32,32)", err)
	}
	t.Logf("depth-16 refused as required: %v", err)
}

// TestLiveServerDeathPumpExitsOnce runs a PRIVATE Xvfb on a free display
// (never :99 — this test KILLS its server), starts Pump, kills the server,
// and asserts Pump returns ErrServerGone exactly once within 2 s and without
// spinning (FM24, the dummytarget 1.8 GB log incident).
func TestLiveServerDeathPumpExitsOnce(t *testing.T) {
	liveLock(t)
	requireScratchDisplay(t) // guard only: this test talks to its own private Xvfb

	disp, cmd, stderr := startXvfbPrivate(t, "800x600x24")

	w, err := xwindow.New(xwindow.Config{Display: disp, Name: "autobox-die", Class: "AutoboxDie", X: 5, Y: 5, W: 100, H: 80})
	if err != nil {
		t.Fatalf("New on private %s: %v (server stderr: %s)", disp, err, stderr.String())
	}
	// Do NOT defer w.Close(): killing the server is the test; Close after
	// death is attempted at the end and its error is expected.

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	raw := make(chan board.Raw, 64)
	pumpDone := make(chan error, 1)
	go func() { pumpDone <- w.Pump(ctx, raw) }()

	// Give the pump a moment to be parked in WaitForEvent, then kill.
	time.Sleep(100 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM Xvfb: %v", err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
	}

	select {
	case perr := <-pumpDone:
		if !errors.Is(perr, xwindow.ErrServerGone) {
			t.Fatalf("Pump returned %v, want ErrServerGone", perr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Pump did not return within 2 s of server death (FM24 spin guard)")
	}
	// Exactly once: the function returned; a second send on pumpDone is
	// structurally impossible, and no further events must have queued.
	if extra := len(pumpDone); extra != 0 {
		t.Fatalf("pump reported %d results, want exactly 1", extra+1)
	}
	if backlog := len(raw); backlog > 16 {
		t.Fatalf("%d raw events queued after death — that is the spin signature", backlog)
	}
	_ = w.Close() // post-mortem cleanup; errors expected and ignored
}

// ---------------------------------------------------------------- shared test-side X helpers

// windowsWithClass enumerates root children + grandchildren (bounded two
// levels, the row 16 fallback shape) and returns the ids whose WM_CLASS
// class or instance equals class.
func windowsWithClass(t *testing.T, c *xgb.Conn, class string) []uint32 {
	t.Helper()
	root := xproto.Setup(c).Roots[int(c.DefaultScreen)].Root
	var out []uint32
	seen := map[uint32]bool{}
	match := func(w xproto.Window) {
		if seen[uint32(w)] {
			return
		}
		p, err := xproto.GetProperty(c, false, w, xproto.AtomWmClass, xproto.AtomString, 0, 64).Reply()
		if err != nil || p.Format != 8 {
			return
		}
		var strs []string
		start := 0
		for i, ch := range p.Value {
			if ch == 0 {
				if i > start {
					strs = append(strs, string(p.Value[start:i]))
				}
				start = i + 1
			}
		}
		for _, s := range strs {
			if s == class {
				seen[uint32(w)] = true
				out = append(out, uint32(w))
				return
			}
		}
	}
	tree, err := xproto.QueryTree(c, root).Reply()
	if err != nil {
		t.Fatalf("QueryTree(root): %v", err)
	}
	for _, ch := range tree.Children {
		match(ch)
		if sub, err := xproto.QueryTree(c, ch).Reply(); err == nil {
			for _, gc := range sub.Children {
				match(gc)
			}
		}
	}
	return out
}

// makeDecoyWindow creates+maps a plain InputOutput window with the given
// class and NO event selection, destroyed on cleanup. It selects no events
// on purpose: presses on it propagate to the root (the FM8 shape).
func makeDecoyWindow(t *testing.T, c *xgb.Conn, root xproto.Window, class string, x, y, wid, hei int) xproto.Window {
	t.Helper()
	id, err := xproto.NewWindowId(c)
	if err != nil {
		t.Fatalf("decoy id: %v", err)
	}
	err = xproto.CreateWindowChecked(c, xproto.Setup(c).Roots[int(c.DefaultScreen)].RootDepth,
		id, root, int16(x), int16(y), uint16(wid), uint16(hei), 0,
		xproto.WindowClassInputOutput, xproto.Setup(c).Roots[int(c.DefaultScreen)].RootVisual,
		xproto.CwEventMask, []uint32{0}).Check()
	if err != nil {
		t.Fatalf("decoy CreateWindow: %v", err)
	}
	data := append(append([]byte(class), 0), append([]byte(class), 0)...)
	if err := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, id, xproto.AtomWmClass,
		xproto.AtomString, 8, uint32(len(data)), data).Check(); err != nil {
		t.Fatalf("decoy WM_CLASS: %v", err)
	}
	if err := xproto.MapWindowChecked(c, id).Check(); err != nil {
		t.Fatalf("decoy MapWindow: %v", err)
	}
	if _, err := xproto.GetGeometry(c, xproto.Drawable(id)).Reply(); err != nil { // round-trip: mapped before callers press
		t.Fatalf("decoy round-trip: %v", err)
	}
	t.Cleanup(func() { _ = xproto.DestroyWindowChecked(c, id).Check() })
	return id
}

func containsID(ids []uint32, want uint32) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func idsHex(ids []uint32) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = fmt.Sprintf("0x%x", id)
	}
	return out
}

// ---------------------------------------------------------------- defect 2: Pointer

// TestLivePointerInWindow measures GET /pointer's two facts against the real
// server (README §8.1): membership, and the client point.
//
// BEFORE (measured on :99 with a childless 300×200 window and the pointer
// warped to root (50,60), i.e. dead inside it):
//
//	QueryPointer → same_screen=true child=0x0 root=(50,60)
//	Pointer()    → in_window=false        // xwindow/readback.go:63's
//	                                        // `SameScreen && Child != 0`
//
// Child names the inferior under the pointer RELATIVE TO the queried window,
// so a board with no child windows can never have it set. Membership is now
// containment of the pointer's root point in the client rect, and the client
// point is a TranslateCoordinates of that root point.
func TestLivePointerInWindow(t *testing.T) {
	display := ensureScratchDisplay(t)
	const ww, wh = 300, 200
	w := newTestWindow(t, display, xwindow.Config{W: ww, H: wh, X: 120, Y: 60})
	c := testConn(t, display)

	// Where the server actually put the client area (exact under no WM, but
	// the test reads it rather than assuming it).
	geo, err := w.LiveGeometry()
	if err != nil {
		t.Fatalf("LiveGeometry: %v", err)
	}
	ox, oy := geo.Client.X, geo.Client.Y
	t.Logf("client rect is %v", geo.Client)

	cases := []struct {
		name       string
		root       image.Point // where XTEST warps the pointer (ROOT px)
		wantClient image.Point // TranslateCoordinates(root→win)
		wantInside bool
	}{
		{"1 px inside the top-left corner", image.Pt(ox, oy), image.Pt(0, 0), true},
		{"middle of the board", image.Pt(ox+ww/2, oy+wh/2), image.Pt(ww/2, wh/2), true},
		{"last inside pixel (bottom-right)", image.Pt(ox+ww-1, oy+wh-1), image.Pt(ww-1, wh-1), true},
		{"one px past the right edge", image.Pt(ox+ww, oy+wh/2), image.Pt(ww, wh/2), false},
		{"one px above the top edge", image.Pt(ox+ww/2, oy-1), image.Pt(ww/2, -1), false},
		{"far corner of the screen", image.Pt(1200, 790), image.Pt(1200-ox, 790-oy), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			xtestMotion(t, c, tc.root.X, tc.root.Y)
			// The round-trip that makes the warp visible to the next request
			// on THIS connection (XTEST events are processed in queue order).
			if _, err := xproto.QueryPointer(c, xproto.Window(w.ID())).Reply(); err != nil {
				t.Fatalf("QueryPointer: %v", err)
			}
			st, err := w.Pointer()
			if err != nil {
				t.Fatalf("Pointer: %v", err)
			}
			if st.Root != tc.root {
				t.Errorf("root = %v, want %v (the point XTEST warped to)", st.Root, tc.root)
			}
			if st.Client != tc.wantClient {
				t.Errorf("client = %v, want %v (TranslateCoordinates of the root point)", st.Client, tc.wantClient)
			}
			if st.InWindow != tc.wantInside {
				t.Errorf("in_window = %v, want %v for root %v / client %v in a %dx%d client at (%d,%d)",
					st.InWindow, tc.wantInside, st.Root, st.Client, ww, wh, ox, oy)
			}
			// The retired formula, for the record: on a childless window it
			// answers false for every INSIDE case.
			q, err := xproto.QueryPointer(c, xproto.Window(w.ID())).Reply()
			if err != nil {
				t.Fatalf("QueryPointer (old formula): %v", err)
			}
			old := q.SameScreen && q.Child != 0
			if old != tc.wantInside {
				t.Logf("old formula (SameScreen && Child != 0) = %v, new containment = %v (child=0x%x)", old, st.InWindow, uint32(q.Child))
			}
			if tc.wantInside && q.Child == 0 {
				t.Logf("measured: child=0x0 while the pointer is INSIDE at root %v — Child is not a membership flag", tc.root)
			}
		})
	}
}
