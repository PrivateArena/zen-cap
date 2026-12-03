package main

// live_sandbox_test.go — Live gates for steps S10 (repaint policy) and
// S11 (event feedback), blueprint rows 19-21 over a REAL xwindow.Window
// used as the sandbox.Presenter. Every test runs through
// ensureScratchDisplay (skip on :0/:0.0, serialise on liveMu, start :99 if
// absent) and injects input via XTEST — allowed only in _test.go files
// (plan §1); the injection helpers are reused from live_xwindow_test.go,
// never duplicated.
//
// Scope note vs the plan's S10 wording: "GET /compare identical within one
// round-trip" is row 26 (the /compare endpoint does not exist yet), so the
// equivalence is asserted here on the same two byte sources /compare will
// use: the sandbox's composited Content buffer vs the Presenter Readback of
// the same rect, taken inside a serialized Peek.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"

	"autobox/board"
	"autobox/sandbox"
	"autobox/xwindow"
)

// D1's swap seam, proven where both packages are importable: the concrete
// window satisfies the interface with zero adapters, so row 28 can hand it
// to sandbox.New as-is.
var _ sandbox.Presenter = (*xwindow.Window)(nil)

// ---------------------------------------------------------------- harness

// lockedBuf is a mutex-guarded io.Writer sink: the sandbox writes stdout from
// the owner goroutine while the test reads it.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type liveSandbox struct {
	w       *xwindow.Window
	b       *board.Board
	sb      *sandbox.Sandbox
	out     *lockedBuf
	report  string
	cancel  context.CancelFunc
	runDone chan error
}

// startLiveSandbox wires board+window+pump+sandbox and waits for Ready —
// i.e. the first Render+Present+Sync completed (§4.4's READY contract).
// Cleanup order is enforced by registration order (LIFO): stop the Run loop
// FIRST, then Close the window (the owner must not have its connection cut
// under it; xwindow's package doc says the same).
func startLiveSandbox(t *testing.T, display string, x, y, width, height int, cfg sandbox.Config, pins ...*board.Pin) *liveSandbox {
	t.Helper()
	w, err := xwindow.New(xwindow.Config{
		Display: display, Name: "autobox-sb", Class: "AutoboxLive",
		X: x, Y: y, W: width, H: height, BGHex: "202020",
	})
	if err != nil {
		t.Fatalf("xwindow.New: %v", err)
	}
	t.Cleanup(func() {
		if cerr := w.Close(); cerr != nil {
			t.Logf("note: window close reported: %v", cerr)
		}
	})

	b := board.New(width, height, width, board.Background{Mode: "flat", Color: color.RGBA{0x20, 0x20, 0x20, 0xff}})
	for _, p := range pins {
		if err := b.Upsert(p); err != nil {
			t.Fatalf("Upsert(%s): %v", p.ID, err)
		}
	}
	out := &lockedBuf{}
	cfg.Out = out
	if cfg.OpTimeout == 0 {
		cfg.OpTimeout = 5 * time.Second
	}
	report := t.TempDir() + "/click.txt"
	if cfg.ReportFile == "" {
		cfg.ReportFile = report
	} else {
		report = cfg.ReportFile
	}
	sb, err := sandbox.New(cfg, b, w)
	if err != nil {
		t.Fatalf("sandbox.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	raw := sb.Raw()
	go func() { // the Pump: WaitForEvent only, back-pressured into the sandbox
		err := w.Pump(ctx, raw)
		if err != nil && !errors.Is(err, context.Canceled) {
			select {
			case sb.PresenterStopped() <- err:
			default:
			}
		}
	}()
	runDone := make(chan error, 1)
	go func() { runDone <- sb.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case rerr := <-runDone:
			if rerr != nil && !errors.Is(rerr, context.Canceled) {
				t.Errorf("sandbox.Run returned %v (want nil or context.Canceled)", rerr)
			}
		case <-time.After(5 * time.Second):
			t.Error("sandbox.Run did not exit after cancel")
		}
	})
	deadlineCh := time.After(5 * time.Second)
	for !sb.Ready() {
		select {
		case rerr := <-runDone:
			t.Fatalf("sandbox.Run exited before READY: %v\nstdout:\n%s", rerr, out.String())
		case <-deadlineCh:
			t.Fatalf("sandbox never became ready (first Present+Sync did not complete)\nstdout:\n%s", out.String())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	return &liveSandbox{w: w, b: b, sb: sb, out: out, report: report, cancel: cancel, runDone: runDone}
}

// testPin builds a 100x50 opaque pin with one full-source zone "zone1" at
// client (50,50), 1:1 scale (fit none) so the hit maths are eyeball-able.
func testPin(t *testing.T) *board.Pin {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 100, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 100; x++ {
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 0xE0, 0x30, 0x30, 0xff
		}
	}
	src := &board.PinImage{RGBA: img, W: 100, H: 50, Origin: "test"}
	p, err := board.NewPin("plate", src, board.PinOpts{
		At:    image.Point{X: 50, Y: 50},
		Fit:   "none",
		Scale: 1.0,
		Zones: []board.Zone{{ID: "zone1", Rect: board.Rect{X: 0, Y: 0, W: 100, H: 50}}},
	})
	if err != nil {
		t.Fatalf("NewPin: %v", err)
	}
	return p
}

// waitEvent polls the ring (the ONLY board state a non-owner may read) for
// the first event of kind with seq >= since.
func waitEvent(t *testing.T, b *board.Board, since uint64, kind string, d time.Duration) board.Event {
	t.Helper()
	ks := board.KindSet{kind: {}}
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		evs, _ := b.Ring.Since(since, ks, 1)
		if len(evs) > 0 {
			return evs[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	last, _ := b.Ring.Since(0, nil, 0)
	t.Fatalf("no %q event within %v; ring=%+v", kind, d, last)
	return board.Event{}
}

// readbackViaPeek performs Readback INSIDE a Peek (the read barrier: this is
// the only legal way for a non-owner to get pixels, FM2).
func readbackViaPeek(t *testing.T, ls *liveSandbox, r image.Rectangle) *image.RGBA {
	t.Helper()
	var out *image.RGBA
	err := ls.sb.Peek(context.Background(), "live-readback", func(c *sandbox.Ctx) error {
		img, err := c.P.Readback(r)
		if err == nil {
			out = img
		}
		return err
	})
	if err != nil {
		t.Fatalf("Peek(readback %v): %v", r, err)
	}
	return out
}

// contentCopyViaPeek snapshots Ctx.Content (the composited truth) inside a
// Peek so the copy cannot race a repaint.
func contentCopyViaPeek(t *testing.T, ls *liveSandbox) (*image.RGBA, []byte) {
	t.Helper()
	var px []byte
	var bounds image.Rectangle
	err := ls.sb.Peek(context.Background(), "live-content", func(c *sandbox.Ctx) error {
		px = append([]byte(nil), c.Content.Pix...)
		bounds = c.Content.Bounds()
		return nil
	})
	if err != nil {
		t.Fatalf("Peek(content): %v", err)
	}
	img := image.NewRGBA(bounds)
	copy(img.Pix, px)
	return img, px
}

// ---------------------------------------------------------------- S10 / FM5

// TestLiveSandboxObscureUnobscure is the plan's S10 gate: cover the board
// with another window, move it away, and the readback equals the composited
// Content again — the expose repaint must restore every pixel (FM5: Xvfb has
// no backing store, the exposed area is undefined until WE paint it). The
// plan phrases the gate as "/compare identical within one round-trip";
// /compare is row 26, so the same bytes /compare will diff (Content vs
// Readback of the same rect) are asserted directly here.
func TestLiveSandboxObscureUnobscure(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 320, 240
	ls := startLiveSandbox(t, display, 60, 60, W, H, sandbox.Config{}, testPin(t))
	c := testConn(t, display)
	full := image.Rect(0, 0, W, H)

	// Sanity: the freshly primed window already matches Content.
	if err := waitContentMatchesReadback(t, ls, full, 3*time.Second); err != nil {
		t.Fatalf("baseline (before any obscuring): %v", err)
	}

	// Obscure: a second window exactly over the board. It selects no events
	// (makeDecoyWindow) so it is pure occlusion.
	dec := makeDecoyWindow(t, c, xproto.Window(ls.w.Root()), "AutoboxObsb", 60, 60, W, H)
	_ = dec

	// Move it away: the server now sends Expose for the uncovered region —
	// the unobscure half of the gate.
	if err := xproto.ConfigureWindowChecked(c, xproto.Window(dec), xproto.ConfigWindowX|xproto.ConfigWindowY,
		[]uint32{900, 400}).Check(); err != nil {
		t.Fatalf("move obscuring window: %v", err)
	}
	// Let the unmap-expose from the move settle FIRST, so the forced clear
	// below races nothing but the policy it is meant to prove.
	if err := waitContentMatchesReadback(t, ls, full, 5*time.Second); err != nil {
		t.Fatalf("after move-away (unmap expose): %v", err)
	}
	// AND force genuinely undefined pixels over the whole client area
	// WITHOUT asking for Expose first (ClearArea exposures=false): the
	// readback must then DEMONSTRABLY mismatch the Content (the red pin
	// area is cleared to the window background) — proof the test can see a
	// broken screen at all. Then ClearArea again with exposures=true and
	// the row-20 policy must restore byte-equality. This is the FM5 proof
	// in its strongest form — not "server happens to still hold old bytes".
	if err := xproto.ClearAreaChecked(c, false, xproto.Window(ls.w.ID()), 0, 0, uint16(W), uint16(H)).Check(); err != nil {
		t.Fatalf("ClearArea(no-expose): %v", err)
	}
	if _, err := xproto.GetGeometry(c, xproto.Drawable(ls.w.ID())).Reply(); err != nil {
		t.Fatalf("control round-trip: %v", err)
	}
	if err := waitContentMismatch(t, ls, full, 2*time.Second); err != nil {
		t.Fatalf("cleared-but-not-exposed screen still matched Content — the test cannot see garbage: %v", err)
	}
	if err := xproto.ClearAreaChecked(c, true, xproto.Window(ls.w.ID()), 0, 0, uint16(W), uint16(H)).Check(); err != nil {
		t.Fatalf("ClearArea(expose): %v", err)
	}
	if err := waitContentMatchesReadback(t, ls, full, 5*time.Second); err != nil {
		t.Fatalf("after obscure+move-away+exposed ClearArea: %v", err)
	}
	// The recovery must be STABLE: one more round-trip later it still
	// matches (no oscillation between frames).
	if err := waitContentMatchesReadback(t, ls, full, time.Second); err != nil {
		t.Fatalf("readback diverged again: %v", err)
	}
}

// waitContentMismatch succeeds while the screen differs from Content (used
// to prove the forced-clear actually landed before asking for recovery).
func waitContentMismatch(t *testing.T, ls *liveSandbox, r image.Rectangle, d time.Duration) error {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		content, _ := contentCopyViaPeek(t, ls)
		back := readbackViaPeek(t, ls, r)
		for i := range back.Pix {
			if content.Pix[i] != back.Pix[i] {
				return nil
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("readback never differed from Content (clear invisible?)")
}

// waitContentMatchesReadback retries the Peek{Readback} comparison until it
// holds or the deadline dies (the expose repaint is asynchronous: the gate
// is "identical within one round-trip AFTER the repaint policy fired", not
// "identical the instant the coverer moved").
func waitContentMatchesReadback(t *testing.T, ls *liveSandbox, r image.Rectangle, d time.Duration) error {
	t.Helper()
	deadline := time.Now().Add(d)
	var lastErr error
	for {
		content, _ := contentCopyViaPeek(t, ls)
		back := readbackViaPeek(t, ls, r)
		mismatch := -1
		for i := range back.Pix {
			if content.Pix[i] != back.Pix[i] {
				mismatch = i
				break
			}
		}
		if mismatch < 0 {
			return nil
		}
		x, y := r.Min.X+(mismatch/4)%r.Dx(), r.Min.Y+((mismatch/4)/r.Dx())
		lastErr = fmt.Errorf("readback != Content at client px (%d,%d): content %v, screen %v",
			x, y, content.Pix[mismatch:mismatch+4], back.Pix[mismatch:mismatch+4])
		if time.Now().After(deadline) {
			return lastErr
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---------------------------------------------------------------- S11

// TestLiveSandboxEventFeedback is the plan's S11 gate: an XTEST click inside
// a pinned zone lands in the ring (with the right press_hit), on stdout and
// in -report — ALL CARRYING THE SAME SEQ/coords — and a press+motion+release
// classifies as a drag with a trail. With the overlay off (the default), the
// event burst must not change a single presented content pixel.
func TestLiveSandboxEventFeedback(t *testing.T) {
	display := ensureScratchDisplay(t)
	WX, WY, W, H := 640, 300, 300, 200
	ls := startLiveSandbox(t, display, WX, WY, W, H, sandbox.Config{}, testPin(t))
	c := testConn(t, display)

	// Bytes far from the pointer, before any event: the overlay-off promise
	// is measured against these.
	quiet := image.Rect(0, 0, 40, 40)
	before := readbackViaPeek(t, ls, quiet)

	// --- click inside the zone: client (70,60) is inside pin(50,50)+100x50
	cx, cy := 70, 60
	rx, ry := WX+cx, WY+cy
	clickAt(t, c, rx, ry, 1)
	click := waitEvent(t, ls.b, 0, "click", 5*time.Second)
	if click.PressHit == nil || !click.PressHit.Found || click.PressHit.Pin != "plate" || click.PressHit.Zone != "zone1" {
		t.Fatalf("click press_hit = %+v, want pin=plate zone=zone1", click.PressHit)
	}
	if !click.InTarget {
		t.Fatal("click in_target false inside a zone")
	}
	if got := click.Client; len(got) < 2 || got[0] != cx || got[1] != cy {
		t.Fatalf("click client = %v, want (%d,%d) as delivered", got, cx, cy)
	}
	if got := click.Root; len(got) < 2 || got[0] != rx || got[1] != ry {
		t.Fatalf("click root = %v, want the injected root point (%d,%d)", got, rx, ry)
	}

	// (b) stdout carries the SAME seq as the ring entry.
	stdout := ""
	deadline := time.Now().Add(3 * time.Second)
	wantSub := fmt.Sprintf("EVENT seq=%d kind=click", click.Seq)
	for time.Now().Before(deadline) {
		stdout = ls.out.String()
		if strings.Contains(stdout, wantSub) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(stdout, wantSub) {
		t.Fatalf("stdout missing %q:\n%s", wantSub, stdout)
	}
	line := stdoutLineWith(stdout, wantSub)
	if !strings.Contains(line, fmt.Sprintf("root=%d,%d", rx, ry)) ||
		!strings.Contains(line, fmt.Sprintf("win=%d,%d", cx, cy)) ||
		!strings.Contains(line, "button=left") ||
		!strings.Contains(line, "hit=plate/zone1") {
		t.Fatalf("EVENT line does not carry the §4.4 fields (pretty button, pin/zone hit):\n%s", line)
	}
	t.Logf("ring click seq=%d client=%v root=%v hit=%s", click.Seq, click.Client, click.Root, hitFieldForLog(click.PressHit))
	t.Logf("stdout: %s", line)

	// (c) -report holds dummytarget's EXACT format with the same coords.
	rep := waitReportLine(t, ls.report, 3*time.Second)
	wantRep := fmt.Sprintf("click 1 at root (%d,%d) window (%d,%d) button 1\n", rx, ry, cx, cy)
	t.Logf("-report: %q", rep)
	if rep != wantRep {
		t.Fatalf("-report = %q, want exactly %q (dummytarget format, verify.sh:141 matcher)", rep, wantRep)
	}

	// --- drag: press, 3 motions, release 30 px away.
	xtestMotion(t, c, rx, ry)
	xtestButton(t, c, xproto.ButtonPress, 1)
	for i := 1; i <= 3; i++ {
		xtestMotion(t, c, rx+10*i, ry)
		time.Sleep(10 * time.Millisecond)
	}
	xtestButton(t, c, xproto.ButtonRelease, 1)
	drag := waitEvent(t, ls.b, click.Seq+1, "drag", 5*time.Second)
	if len(drag.Trail) < 3 {
		t.Fatalf("drag trail = %d points, want >= 3: %+v", len(drag.Trail), drag.Trail)
	}
	if !drag.Moved || drag.DistPx < 25 {
		t.Fatalf("drag inputs wrong: moved=%v dist=%d", drag.Moved, drag.DistPx)
	}
	if strings.Contains(stdoutLineWith(ls.out.String(), fmt.Sprintf("EVENT seq=%d kind=drag", drag.Seq)), "trail=0") {
		t.Fatal("drag EVENT line reports trail=0")
	}

	// --- overlay OFF: the burst changed nothing where the pointer never was.
	after := readbackViaPeek(t, ls, quiet)
	if !bytes.Equal(before.Pix, after.Pix) {
		for i := range before.Pix {
			if before.Pix[i] != after.Pix[i] {
				t.Fatalf("overlay off but the event burst changed presented bytes at offset %d (px %d,%d): %v -> %v",
					i, i/4%quiet.Dx(), (i/4)/quiet.Dx(), before.Pix[i], after.Pix[i])
			}
		}
	}
}

func hitFieldForLog(h *board.Hit) string {
	if h == nil {
		return "none"
	}
	return fmt.Sprintf("%s/%s", h.Pin, h.Zone)
}

func stdoutLineWith(hay, needle string) string {
	for _, l := range strings.Split(hay, "\n") {
		if strings.Contains(l, needle) {
			return l
		}
	}
	return ""
}

func waitReportLine(t *testing.T, path string, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	b, err := os.ReadFile(path)
	t.Fatalf("-report never written: %v (last: %q)", err, b)
	return ""
}

// ---------------------------------------------------------------- FM6 data

// TestLiveSandboxOffscreenGeometry positions the board partly off the root
// (x=-40, the shape AGENTS.md measured): LiveGeometry must REPORT it (the
// checks.boardOffscreen translation is row 22 — no ledger assertion here)
// and the owner loop must keep working (Do + Peek complete, pixels of the
// VISIBLE part match).
func TestLiveSandboxOffscreenGeometry(t *testing.T) {
	display := ensureScratchDisplay(t)
	W, H := 200, 160
	ls := startLiveSandbox(t, display, -40, 100, W, H, sandbox.Config{}, testPin(t))

	// A no-op Do still round-trips the full write barrier.
	if err := ls.sb.Do(context.Background(), "offscreen-noop", func(c *sandbox.Ctx) error { return nil }); err != nil {
		t.Fatalf("Do on an off-screen board: %v", err)
	}
	var geo board.Geometry
	err := ls.sb.Peek(context.Background(), "offscreen-geo", func(c *sandbox.Ctx) error {
		geo = c.Geo
		return nil
	})
	if err != nil {
		t.Fatalf("Peek: %v", err)
	}
	if geo.Client.X != -40 {
		t.Fatalf("LiveGeometry client origin = %d, want the off-root -40 (the FM6 data row 22 will translate)", geo.Client.X)
	}
	if geo.Client.X < 0 || geo.Client.X+geo.Client.W > geo.RootSize.W {
		t.Logf("off-screen confirmed: client=%+v root=%dx%d", geo.Client, geo.RootSize.W, geo.RootSize.H)
	}
	// The visible part (client px 40..200) still paints correctly.
	visible := image.Rect(40, 0, W, H)
	content, _ := contentCopyViaPeek(t, ls)
	back := readbackViaPeek(t, ls, visible)
	for y := visible.Min.Y; y < visible.Max.Y; y++ {
		for x := visible.Min.X; x < visible.Max.X; x++ {
			ci := content.PixOffset(x, y)
			bi := back.PixOffset(x-visible.Min.X, y-visible.Min.Y)
			if !bytes.Equal(content.Pix[ci:ci+4], back.Pix[bi:bi+4]) {
				t.Fatalf("visible part pixel (%d,%d): content %v, screen %v", x, y,
					content.Pix[ci:ci+4], back.Pix[bi:bi+4])
			}
		}
	}
}
