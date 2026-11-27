package capture

import (
	"context"
	"fmt"
	"image"
	"image/draw"
	"time"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgbutil"
)

// recaptureDelayGap is the pause between destroying the countdown overlay and
// reading the framebuffer. An override-redirect window disappears from the
// screen as soon as it is destroyed, but a compositor needs one frame to
// republish the desktop without it.
const recaptureDelayGap = 150 * time.Millisecond

// reportTo copies the interactive selection into the caller's output pointers so
// existing consumers (OCR offsets, filenames) keep working unchanged.
func (s Selection) reportTo(cfg CaptureConfig) {
	if cfg.OutX != nil {
		*cfg.OutX = s.X
	}
	if cfg.OutY != nil {
		*cfg.OutY = s.Y
	}
	if cfg.OutWidth != nil {
		*cfg.OutWidth = s.Width
	}
	if cfg.OutHeight != nil {
		*cfg.OutHeight = s.Height
	}
	if cfg.OutWindowID != nil {
		*cfg.OutWindowID = s.WindowID
	}
}

// rectCenter is where the countdown box goes for a non-interactive capture: the
// middle of the requested rect, or of the screen when the whole root is grabbed.
func (c CaptureConfig) rectCenter() (int, int) {
	if c.X >= 0 && c.Y >= 0 && c.Width > 0 && c.Height > 0 {
		return c.X + c.Width/2, c.Y + c.Height/2
	}
	return screenCenter()
}

// screenCenter returns the middle of the root window. Without a display it
// degrades to the origin, which the overlay clamps into a visible corner.
func screenCenter() (int, int) {
	xu, err := xgbutil.NewConn()
	if err != nil {
		return 0, 0
	}
	defer xu.Conn().Close()
	screen := xu.Screen()
	return int(screen.WidthInPixels) / 2, int(screen.HeightInPixels) / 2
}

// waitDelay applies the pre-grab countdown of a direct (non-interactive) capture.
func waitDelay(cfg CaptureConfig) error {
	if cfg.Delay <= 0 {
		return nil
	}
	cx, cy := cfg.rectCenter()
	return countDown(cfg.Ctx, cfg.Delay, cx, cy)
}

// countDown blocks for d while a countdown box is shown at (cx, cy), and returns
// ctx.Err() if it is cancelled first - in which case nothing was captured.
// A headless run (no X display) simply sleeps the interval without the box.
func countDown(ctx context.Context, d time.Duration, cx, cy int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	osd := newCountdownOSD(d, cx, cy)
	defer osd.close()

	deadline := time.Now().Add(d)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		osd.set(remaining)

		step := time.Second
		if remaining < step {
			step = remaining
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(step):
		}
	}

	if !osd.visible {
		return ctx.Err()
	}
	// The countdown must be off-screen before its own capture runs.
	osd.close()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(recaptureDelayGap):
	}
	return ctx.Err()
}

// recaptureSelected re-reads the live pixels of an already-chosen target once the
// delay elapsed. A window pick grabs the window itself, so a popup flying over it
// (the Alt+Tab switcher being the reason this exists) stays out of the shot; a
// region pick grabs that rect of the root, exactly what the user framed.
func recaptureSelected(cfg CaptureConfig, sel Selection) (image.Image, error) {
	cx, cy := sel.Center()
	if err := countDown(cfg.Ctx, cfg.Delay, cx, cy); err != nil {
		return nil, err
	}

	late := CaptureConfig{Display: cfg.Display}
	if sel.WindowID != 0 {
		late.WindowID = sel.WindowID
		img, err := CaptureScreen(late)
		if err == nil {
			// A window grab yields the client area, while the picker reported the decorated
			// frame rect; re-point the reported selection so the OCR overlay and any
			// offset-aware pipeline task line up with the pixels actually captured.
			if x, y, oerr := windowClientOrigin(sel.WindowID); oerr == nil {
				sel.X, sel.Y = x, y
				sel.reportTo(cfg)
			}
			return overlayAnnotations(img, sel), nil
		}
		fmt.Printf("[capture] delayed grab of window 0x%x failed (%v); falling back to its rectangle\n", sel.WindowID, err)
		late.WindowID = 0 // the rectangle of where it was, not the window itself
	}

	late.X, late.Y, late.Width, late.Height = sel.X, sel.Y, sel.Width, sel.Height
	img, err := CaptureScreen(late)
	if err != nil {
		return nil, fmt.Errorf("failed to re-capture selection after delay: %w", err)
	}
	return overlayAnnotations(img, sel), nil
}

// windowClientOrigin returns the absolute position of a window's client area, in
// root coordinates - the same client/drawable a window-scoped grab reads.
func windowClientOrigin(winID uint32) (int, int, error) {
	xu, err := xgbutil.NewConn()
	if err != nil {
		return 0, 0, err
	}
	defer xu.Conn().Close()

	reply, err := xproto.TranslateCoordinates(xu.Conn(),
		xproto.Window(winID), xproto.Window(xu.RootWin()), 0, 0).Reply()
	if err != nil {
		return 0, 0, err
	}
	return int(reply.DstX), int(reply.DstY), nil
}

// overlayAnnotations paints the doodles drawn on the frozen frame back onto the
// freshly grabbed pixels. The layer is keyed to root coordinates while img starts
// at the selection origin, so it is sampled with that offset applied.
func overlayAnnotations(img image.Image, sel Selection) image.Image {
	if sel.Annotations == nil {
		return img
	}
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)

	shift := image.Pt(sel.X+b.Min.X, sel.Y+b.Min.Y)
	src := sel.Annotations.Bounds().Min.Add(shift)
	// draw.Over leaves untouched every pixel the user did not draw on, and clips
	// to the layer bounds when the selection sits at its edge.
	draw.Draw(out, out.Bounds(), sel.Annotations, src, draw.Over)
	return out
}
