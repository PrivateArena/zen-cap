// live_review_test.go — Live regressions from the conformance review:
//
//   - TestLiveResetPinsAllNoGhosts (Fix 2): after POST /reset?pins=all the
//     REAL screen must hold no trace of the removed pin, and GET /compare
//     `identical:true` must MEAN it — the honest ghost check is the PAIR
//     (/compare identical AND GET /truth.png == GET /board.png), because
//     pre-fix both sides agreed ON THE GHOST.
//   - TestLiveRootResizeFollowsLiveConnection (Fix 6b, plan FM11/FM12): the
//     FM12 claim is that RootSize is read LIVE, not cached from Setup(). On
//     a PRIVATE Xvfb we start and kill ourselves we (a) prove two windows
//     in the SAME process each report THEIR OWN server's root size (no
//     process-global cache), and (b) ATTEMPT a real RandR root resize; if
//     the server honours it the test proves the full live-follow claim, and
//     if it refuses (measured: Xvfb RandR 1.2 offers one mode and resets
//     the connection on SetScreenSize) the test says so in its log and the
//     remaining gap is recorded here and in README §8.18.
package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/xproto"

	"autobox/xwindow"
)

// ---------------------------------------------------------------- helpers

// startPrivateXvfb starts a PRIVATE Xvfb on display (recorded pid, killed in
// Cleanup) and waits for it to answer. It refuses display 0 and any display
// whose socket already exists (never adopt someone else's server).
func startPrivateXvfb(t *testing.T, display, res string) {
	t.Helper()
	n, ok := displayNum(display)
	if !ok || n == 0 {
		t.Fatalf("startPrivateXvfb: refusing display %q", display)
	}
	sock := filepath.Join("/tmp/.X11-unix", fmt.Sprintf("X%d", n))
	if _, err := os.Stat(sock); err == nil {
		if displayReachable(display) {
			t.Skipf("private display %s is LIVE (socket %s belongs to someone else; refusing to share or kill it)", display, sock)
		}
		// Stale socket from a killed server (Xvfb killed with SIGKILL does
		// not remove it): nothing can connect, so removing it is safe and
		// idempotent.
		t.Logf("removing stale socket %s (display %s answers nothing)", sock, display)
		_ = os.Remove(sock)
	}
	cmd := exec.Command("Xvfb", display, "-screen", "0", res, "-nolisten", "tcp")
	if err := cmd.Start(); err != nil {
		t.Skipf("start Xvfb %s: %v", display, err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		// SIGKILL leaves the socket behind; remove OURS so the next run (or
		// the operator) does not have to guess.
		_ = os.Remove(sock)
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := xgb.NewConnDisplay(display); err == nil {
			c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("private Xvfb %s (%s) never answered", display, res)
}

func solidPNGB64(t *testing.T, w, h int, c color.RGBA) string {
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

func countRedPNG(t *testing.T, data []byte) int {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode truth/board png: %v", err)
	}
	n := 0
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bb, a := img.At(x, y).RGBA()
			if r > 0xf000 && g < 0x1000 && bb < 0x1000 && a > 0xf000 {
				n++
			}
		}
	}
	return n
}

// ---------------------------------------------------------------- Fix 2 (Live)

// TestLiveResetPinsAllNoGhosts: the honest ghost check on a real server.
func TestLiveResetPinsAllNoGhosts(t *testing.T) {
	display := ensureScratchDisplay(t)
	bp := startBox(t, display, t.TempDir(), "", "-spec", "autobox://specs/shopee_plate.yaml")

	red := color.RGBA{0xff, 0x00, 0x00, 0xff}
	body := fmt.Sprintf(`{"id":"red","image_b64":%q,"at":[10,10],"fit":"none"}`, solidPNGB64(t, 20, 20, red))
	if b, code := bp.post("/pins", body); code != http.StatusOK {
		t.Fatalf("POST /pins red: %d %s", code, b)
	}
	truth, _ := bp.get("/truth.png")
	redBefore := countRedPNG(t, truth)
	if redBefore != 400 {
		t.Fatalf("GET /truth.png holds %d red px after pinning a 20x20 fit:none, want 400", redBefore)
	}

	if b, code := bp.post("/reset?pins=all", ""); code != http.StatusOK {
		t.Fatalf("POST /reset?pins=all: %d %s", code, b)
	}

	// The pair that is the honest check: identical:true AND truth == board.
	var cmp struct {
		Status    string `json:"status"`
		Identical bool   `json:"identical"`
	}
	if code := bp.getJSON("/compare", &cmp); code != http.StatusOK {
		t.Fatalf("GET /compare after reset: status %d", code)
	}
	if !cmp.Identical {
		t.Errorf("after reset?pins=all /compare says %s (a ghost remains that reset must have painted away)", cmp.Status)
	}
	truthAfter, _ := bp.get("/truth.png")
	boardAfter, _ := bp.get("/board.png")
	if !bytes.Equal(truthAfter, boardAfter) {
		t.Errorf("after reset?pins=all GET /truth.png != GET /board.png (%d vs %d bytes): the screen still holds the ghost the API forgot", len(truthAfter), len(boardAfter))
	}
	if n := countRedPNG(t, truthAfter); n != 0 {
		t.Errorf("GET /truth.png still holds %d red px after reset?pins=all (ghost pixels; pre-fix this test's whole point)", n)
	}
}

// ---------------------------------------------------------------- Fix 6b (Live)

// tryRandRResize attempts a real RandR root resize on display via conn.
// It reports whether the root ACTUALLY changed size (polling GetGeometry),
// never assuming: Xvfb's RandR 1.2 exposes ONE mode and (measured on this
// box) resets the connection when SetScreenSize is refused, so the caller
// must treat false as "this server cannot prove the transition".
func tryRandRResize(t *testing.T, conn *xgb.Conn, width, height uint16) bool {
	t.Helper()
	if err := randr.Init(conn); err != nil {
		t.Logf("RandR unavailable: %v", err)
		return false
	}
	if _, err := randr.QueryVersion(conn, 1, 2).Reply(); err != nil {
		t.Logf("RandR QueryVersion failed: %v", err)
		return false
	}
	setup := xproto.Setup(conn)
	root := setup.Roots[0].Root
	sc, err := randr.GetScreenInfo(conn, root).Reply()
	if err != nil {
		t.Logf("RandR GetScreenInfo failed: %v", err)
		return false
	}
	t.Logf("RandR screen offers %d size(s)", len(sc.Sizes))
	// Prefer a declared mode that differs; otherwise attempt the in-place
	// SetScreenSize to (width,height) (Xvfb: this is where it refuses).
	sizeID := sc.SizeID
	for i, s := range sc.Sizes {
		if s.Width == width && s.Height == height {
			sizeID = uint16(i)
			break
		}
	}
	mmW := uint32(setup.Roots[0].WidthInMillimeters) * uint32(width) / uint32(setup.Roots[0].WidthInPixels)
	mmH := uint32(setup.Roots[0].HeightInMillimeters) * uint32(height) / uint32(setup.Roots[0].HeightInPixels)
	randr.SetScreenSize(conn, root, width, height, mmW, mmH) // unchecked: errors surface async or as a dead conn
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		g, err := xproto.GetGeometry(conn, xproto.Drawable(root)).Reply()
		if err != nil {
			t.Logf("RandR resize killed the connection (refused): %v", err)
			return false
		}
		if g.Width == width && g.Height == height {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("RandR SetScreenSize did not change the root within 2s (sizeID=%d, %d sizes offered)", sizeID, len(sc.Sizes))
	return false
}

func TestLiveRootResizeFollowsLiveConnection(t *testing.T) {
	ensureScratchDisplay(t) // the row-34 guard: skips on :0/empty, serialises on liveMu

	// (a) two PRIVATE servers, SAME process: each connection's RootSize is
	// its own server's — the process-global-cache / cached-Setup() reading
	// cannot survive this (the old NOTE(root-resize untested) half-claim).
	startPrivateXvfb(t, ":97", "1024x768x24")
	w1 := newTestWindow(t, ":97", xwindow.Config{Name: "fm12-a", X: 10, Y: 10, W: 200, H: 150, BGHex: "202020"})
	g1, err := w1.LiveGeometry()
	if err != nil {
		t.Fatalf("LiveGeometry on :97: %v", err)
	}
	if g1.RootSize.W != 1024 || g1.RootSize.H != 768 {
		t.Fatalf("RootSize on :97 (1024x768 server) = %dx%d", g1.RootSize.W, g1.RootSize.H)
	}
	startPrivateXvfb(t, ":98", "800x600x24")
	w2 := newTestWindow(t, ":98", xwindow.Config{Name: "fm12-b", X: 10, Y: 10, W: 200, H: 150, BGHex: "202020"})
	g2, err := w2.LiveGeometry()
	if err != nil {
		t.Fatalf("LiveGeometry on :98: %v", err)
	}
	if g2.RootSize.W != 800 || g2.RootSize.H != 600 {
		t.Fatalf("RootSize on :98 (800x600 server) = %dx%d — LiveGeometry answered ANOTHER server's size", g2.RootSize.W, g2.RootSize.H)
	}
	g1again, err := w1.LiveGeometry()
	if err != nil {
		t.Fatalf("LiveGeometry re-read on :97: %v", err)
	}
	if g1again.RootSize.W != 1024 || g1again.RootSize.H != 768 {
		t.Fatalf("after opening :98, :97 reports %dx%d — a cross-connection cache leak", g1again.RootSize.W, g1again.RootSize.H)
	}

	// (b) the REAL transition, attempted: RandR-resize :97's root and watch
	// w1's LiveGeometry follow on the SAME connection (w1 never sees a
	// ConfigureNotify for its own geometry — the resize is the root's).
	// Measured on this box (2 Dec): Xvfb's RandR 1.2 offers ONE mode and
	// RESETS the connection when SetScreenSize asks for another, so on
	// Xvfb this branch cannot pass and the gap stays recorded (README §8.18)
	// — the test does not claim more than it proves. If it EVER passes
	// (a RandR-capable scratch server), it does so unmodified.
	c := testConn(t, ":97")
	if tryRandRResize(t, c, 800, 600) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			g, err := w1.LiveGeometry()
			if err != nil {
				t.Fatalf("LiveGeometry after resize: %v", err)
			}
			if g.RootSize.W == 800 && g.RootSize.H == 600 {
				t.Logf("FM12 fully proven: RootSize followed the live root resize (%dx%d) on the SAME connection", g.RootSize.W, g.RootSize.H)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Errorf("the root resized but LiveGeometry().RootSize never followed — FM12 cache bug")
		return
	}
	t.Log("RandR root resize refused by this Xvfb (see logs above): the FULL live-follow transition remains untested on this box; what THIS test proves is (a) per-connection live reads (two servers, one process, no cross-leak) and (b) the mechanism attempt is in place and will pass on a server that honours SetScreenSize")
}
