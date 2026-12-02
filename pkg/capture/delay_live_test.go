package capture

import (
	"image"
	"image/color"
	"os"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgbutil"
)

// TestLiveDelayedRegionRecapture is the end-to-end proof of the reason the delay
// exists: the countdown starts *after* the region was drawn, and what gets
// captured is the screen at the end of the wait, not the frozen frame the
// selection was drawn on.
//
// A magenta square (standing in for the Alt+Tab popup that only exists while a key
// is held) is mapped inside the region while the countdown runs. It must be in the
// returned image even though the backdrop the user drew on did not contain it.
func TestLiveDelayedRegionRecapture(t *testing.T) {
	if os.Getenv("DISPLAY") == "" {
		t.Skip("Skipping test because DISPLAY environment variable is not set")
	}

	xu, err := xgbutil.NewConn()
	if err != nil {
		// A display that is configured but not running cannot host a live test;
		// that is "cannot run here", not "the code is wrong". Reporting it as a
		// failure hides real regressions behind environment noise.
		t.Skipf("cannot open X server %q: %v", os.Getenv("DISPLAY"), err)
	}
	defer xu.Conn().Close()

	const (
		startX, startY = 60, 60
		endX, endY     = 300, 240
		delay          = 2 * time.Second
	)

	type result struct {
		img image.Image
		err error
	}
	resChan := make(chan result, 1)

	var outX, outY, outW, outH int
	go func() {
		img, err := CaptureScreen(CaptureConfig{
			X:           -1,
			Y:           -1,
			Interactive: true,
			OutX:        &outX,
			OutY:        &outY,
			OutWidth:    &outW,
			OutHeight:   &outH,
			Delay:       delay,
		})
		resChan <- result{img: img, err: err}
	}()

	TestHookWindowID = 0
	winID := waitForSelectorWindow(t)

	dragRegion(t, xu, winID, startX, startY, endX, endY)
	released := time.Now()

	// The selector is gone and the countdown is running: show the transient UI.
	square := mapMagentaSquare(t, startX+6, startY+6, 40)
	defer square.destroy()

	var res result
	select {
	case res = <-resChan:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for the delayed region capture")
	}
	if res.err != nil {
		t.Fatalf("delayed region capture failed: %v", res.err)
	}

	if outX != startX || outY != startY || outW != endX-startX || outH != endY-startY {
		t.Errorf("reported selection = %d,%d %dx%d, want %d,%d %dx%d",
			outX, outY, outW, outH, startX, startY, endX-startX, endY-startY)
	}
	b := res.img.Bounds()
	if b.Dx() != endX-startX || b.Dy() != endY-startY {
		t.Fatalf("captured %dx%d, want %dx%d", b.Dx(), b.Dy(), endX-startX, endY-startY)
	}
	if took := time.Since(released); took < delay {
		t.Errorf("capture returned after %v, shorter than the %v delay", took, delay)
	}

	// The square sits at (startX+6, startY+6) in root coords, i.e. 6px into the crop.
	if solid := solidColorRatio(res.img, image.Rect(6, 6, 46, 46), magenta); solid < 0.9 {
		t.Errorf("only %.1f%% of the popup area is magenta: the capture is the frozen frame, not the screen after the delay", solid*100)
	}
}

var magenta = color.RGBA{R: 255, G: 0, B: 255, A: 255}

// solidColorRatio reports the fraction of rect that is within a tolerance of want.
func solidColorRatio(img image.Image, rect image.Rectangle, want color.RGBA) float64 {
	count, total := 0, 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			if !image.Pt(x, y).In(img.Bounds()) {
				continue
			}
			total++
			r, g, b, _ := img.At(x, y).RGBA()
			if near(uint8(r>>8), want.R) && near(uint8(g>>8), want.G) && near(uint8(b>>8), want.B) {
				count++
			}
		}
	}
	if total == 0 {
		return 0
	}
	return float64(count) / float64(total)
}

// near tolerates a couple of levels so a shifted visual still counts as a match.
func near(got, want uint8) bool {
	diff := int(got) - int(want)
	if diff < 0 {
		diff = -diff
	}
	return diff <= 24
}

// waitForSelectorWindow blocks until the interactive selector maps its window.
func waitForSelectorWindow(t *testing.T) uint32 {
	t.Helper()
	for i := 0; i < 100; i++ {
		if id := TestHookWindowID; id != 0 {
			return id
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("interactive selection window was not created in time")
	return 0
}

// dragRegion replays the left-drag that defines a region.
func dragRegion(t *testing.T, xu *xgbutil.XUtil, winID uint32, sx, sy, ex, ey int) {
	t.Helper()

	send := func(ev interface{ Bytes() []byte }, mask uint32) {
		xproto.SendEvent(xu.Conn(), false, xproto.Window(winID), mask, string(ev.Bytes()))
		xu.Conn().Sync()
	}

	root := xu.Screen().Root
	send(&xproto.ButtonPressEvent{
		Detail: 1, Time: xproto.TimeCurrentTime, Root: root, Event: xproto.Window(winID),
		RootX: int16(sx), RootY: int16(sy), EventX: int16(sx), EventY: int16(sy), SameScreen: true,
	}, xproto.EventMaskButtonPress)
	time.Sleep(50 * time.Millisecond)
	send(&xproto.MotionNotifyEvent{
		Detail: 1, Time: xproto.TimeCurrentTime, Root: root, Event: xproto.Window(winID),
		RootX: int16(ex), RootY: int16(ey), EventX: int16(ex), EventY: int16(ey),
		State: xproto.ButtonMask1, SameScreen: true,
	}, xproto.EventMaskButton1Motion)
	time.Sleep(50 * time.Millisecond)
	send(&xproto.ButtonReleaseEvent{
		Detail: 1, Time: xproto.TimeCurrentTime, Root: root, Event: xproto.Window(winID),
		RootX: int16(ex), RootY: int16(ey), EventX: int16(ex), EventY: int16(ey),
		State: xproto.ButtonMask1, SameScreen: true,
	}, xproto.EventMaskButtonRelease)
}

// popupSquare is an override-redirect window used as the transient UI a delayed
// capture is supposed to catch: unmanaged, unfocused, exactly where it is put.
type popupSquare struct {
	xu  *xgbutil.XUtil
	win xproto.Window
}

func mapMagentaSquare(t *testing.T, x, y, size int) *popupSquare {
	t.Helper()

	xu, err := xgbutil.NewConn()
	if err != nil {
		t.Fatalf("failed to connect for the popup window: %v", err)
	}
	screen := xu.Screen()

	// AllocColor hands back the pixel already positioned for the visual, so this
	// works on any TrueColor screen without hardcoding 0xff00ff.
	rep, err := xproto.AllocColor(xu.Conn(), screen.DefaultColormap, uint16(magenta.R)*257, uint16(magenta.G)*257, uint16(magenta.B)*257).Reply()
	if err != nil {
		xu.Conn().Close()
		t.Fatalf("AllocColor: %v", err)
	}
	pixel := rep.Pixel

	winID, err := xproto.NewWindowId(xu.Conn())
	if err != nil {
		xu.Conn().Close()
		t.Fatalf("NewWindowId: %v", err)
	}
	err = xproto.CreateWindowChecked(xu.Conn(), screen.RootDepth, winID, screen.Root,
		int16(x), int16(y), uint16(size), uint16(size), 0, xproto.WindowClassInputOutput, screen.RootVisual,
		// value_list follows the mask bits in ascending order: BackPixel, then
		// OverrideRedirect.
		xproto.CwBackPixel|xproto.CwOverrideRedirect,
		[]uint32{pixel, 1}).Check()
	if err != nil {
		xu.Conn().Close()
		t.Fatalf("CreateWindow: %v", err)
	}
	xproto.MapWindow(xu.Conn(), winID)
	xproto.ClearArea(xu.Conn(), false, winID, 0, 0, uint16(size), uint16(size))
	xu.Conn().Sync()

	return &popupSquare{xu: xu, win: winID}
}

func (p *popupSquare) destroy() {
	xproto.DestroyWindow(p.xu.Conn(), p.win)
	p.xu.Conn().Sync()
	p.xu.Conn().Close()
}
