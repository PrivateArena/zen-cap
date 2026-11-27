package capture

import (
	"context"
	"errors"
	"image"
	"image/color"
	"testing"
	"time"
)

// stubGrab replaces the capture entry point for the duration of a test and
// records every request, so the delayed re-grab can be checked without a screen.
type grabLog struct {
	cfgs  []CaptureConfig
	err   error
	img   image.Image
	calls int
}

func (g *grabLog) run(cfg CaptureConfig) (image.Image, error) {
	g.calls++
	g.cfgs = append(g.cfgs, cfg)
	if g.err != nil {
		return nil, g.err
	}
	if g.img != nil {
		return g.img, nil
	}
	return image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height)), nil
}

func stubGrab(t *testing.T, g *grabLog) {
	t.Helper()
	prev := CaptureScreen
	CaptureScreen = g.run
	t.Cleanup(func() { CaptureScreen = prev })
}

func TestCountdownText(t *testing.T) {
	tests := []struct {
		name string
		in   time.Duration
		want string
	}{
		{"rounds up", 2500 * time.Millisecond, "CAPTURE IN 3s"},
		{"exact second", 2 * time.Second, "CAPTURE IN 2s"},
		{"sub second still shows 1", 400 * time.Millisecond, "CAPTURE IN 1s"},
		{"zero", 0, "CAPTURE IN 0s"},
		{"negative clamps to zero", -time.Second, "CAPTURE IN 0s"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := countdownText(tc.in); got != tc.want {
				t.Errorf("countdownText(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSelectionReportTo(t *testing.T) {
	var x, y, w, h int
	var winID uint32
	sel := Selection{X: 5, Y: 6, Width: 7, Height: 8, WindowID: 42}
	sel.reportTo(CaptureConfig{OutX: &x, OutY: &y, OutWidth: &w, OutHeight: &h, OutWindowID: &winID})
	if x != 5 || y != 6 || w != 7 || h != 8 || winID != 42 {
		t.Errorf("reportTo wrote x=%d y=%d w=%d h=%d win=%d", x, y, w, h, winID)
	}

	// Nil output pointers (the plain screenshot loops) must not panic.
	sel.reportTo(CaptureConfig{})
}

func TestCaptureConfigRectCenter(t *testing.T) {
	if cx, cy := (CaptureConfig{X: 100, Y: 200, Width: 40, Height: 60}).rectCenter(); cx != 120 || cy != 230 {
		t.Errorf("rect center = %d,%d, want 120,230", cx, cy)
	}
	// The -1 "whole screen" sentinels fall back to the screen centre, which needs
	// a display; headless it degrades to the origin without blocking.
	if cx, cy := (CaptureConfig{X: -1, Y: -1}).rectCenter(); cx < 0 || cy < 0 {
		t.Errorf("screen center is negative: %d,%d", cx, cy)
	}
}

func TestCountdownAbortedByContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	err := countDown(ctx, time.Hour, 10, 10)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("cancelled wait blocked for %v", elapsed)
	}
}

func TestRecaptureSelectedWindowPickGrabsTheWindow(t *testing.T) {
	g := &grabLog{img: image.NewRGBA(image.Rect(0, 0, 30, 20))}
	stubGrab(t, g)

	sel := Selection{X: 100, Y: 50, Width: 34, Height: 40, WindowID: 0x1234}
	if _, err := recaptureSelected(CaptureConfig{Delay: time.Millisecond}, sel); err != nil {
		t.Fatalf("recaptureSelected: %v", err)
	}
	if len(g.cfgs) != 1 {
		t.Fatalf("expected one grab, got %d", len(g.cfgs))
	}
	got := g.cfgs[0]
	// The window itself, not the rectangle it happened to occupy: a switcher
	// popup flying over it must not end up inside the shot.
	if got.WindowID != 0x1234 || got.X != 0 || got.Width != 0 {
		t.Errorf("expected a window grab, got %+v", got)
	}
}

func TestRecaptureSelectedFallsBackToRectangle(t *testing.T) {
	g := &grabLog{err: errors.New("window vanished")}
	stubGrab(t, g)

	sel := Selection{X: 100, Y: 50, Width: 34, Height: 40, WindowID: 0x1234}
	if _, err := recaptureSelected(CaptureConfig{Delay: time.Millisecond}, sel); err == nil {
		t.Fatal("expected the rectangle fallback to be reported when it fails too")
	}
	if len(g.cfgs) != 2 {
		t.Fatalf("expected a window grab then a rectangle grab, got %d calls", len(g.cfgs))
	}
	second := g.cfgs[1]
	if second.WindowID != 0 || second.X != 100 || second.Y != 50 || second.Width != 34 || second.Height != 40 {
		t.Errorf("fallback did not grab the selection rect: %+v", second)
	}
}

func TestRecaptureSelectedRegionPickGrabsTheRect(t *testing.T) {
	g := &grabLog{img: image.NewRGBA(image.Rect(0, 0, 34, 40))}
	stubGrab(t, g)

	sel := Selection{X: 100, Y: 50, Width: 34, Height: 40}
	if _, err := recaptureSelected(CaptureConfig{Delay: time.Millisecond}, sel); err != nil {
		t.Fatalf("recaptureSelected: %v", err)
	}
	if got := g.cfgs[0]; got.WindowID != 0 || got.X != 100 || got.Y != 50 {
		t.Errorf("expected a rect grab of the drawn region, got %+v", got)
	}
}

func TestRecaptureSelectedCancelledSkipsGrab(t *testing.T) {
	g := &grabLog{}
	stubGrab(t, g)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := recaptureSelected(CaptureConfig{Delay: time.Minute, Ctx: ctx}, Selection{X: 1, Y: 1, Width: 2, Height: 2})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if g.calls != 0 {
		t.Fatalf("a cancelled countdown must not grab the screen, got %d grabs", g.calls)
	}
}

// A doodle drawn on the frozen frame has to survive the wait: it is keyed to root
// coordinates, so re-grabbing the rect must put it back where the user drew it.
func TestOverlayAnnotationsAlignsWithRegrab(t *testing.T) {
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 255}
	pink := color.RGBA{R: 255, G: 0, B: 127, A: 255}

	layer := image.NewRGBA(image.Rect(0, 0, 200, 200))
	layer.Set(101, 51, pink) // one doodled pixel inside a pick at (100,50)

	fresh := image.NewRGBA(image.Rect(0, 0, 34, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 34; x++ {
			fresh.Set(x, y, blue)
		}
	}

	out := overlayAnnotations(fresh, Selection{X: 100, Y: 50, Width: 34, Height: 40, Annotations: layer})
	rgba, ok := out.(*image.RGBA)
	if !ok {
		t.Fatalf("expected *image.RGBA, got %T", out)
	}
	if got := rgba.RGBAAt(1, 1); got != pink {
		t.Errorf("doodle not composited at the pick origin: got %v", got)
	}
	if got := rgba.RGBAAt(2, 2); got != blue {
		t.Errorf("fresh pixels overwritten outside the doodle: got %v", got)
	}
	if b := rgba.Bounds(); b.Dx() != 34 || b.Dy() != 40 {
		t.Errorf("crop resized to %dx%d", b.Dx(), b.Dy())
	}
}

func TestOverlayAnnotationsWithoutDoodles(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if got := overlayAnnotations(src, Selection{X: 1, Y: 1, Width: 4, Height: 4}); got != src {
		t.Error("image without annotations must pass through unchanged")
	}
}
