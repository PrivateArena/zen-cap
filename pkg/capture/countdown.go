package capture

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"time"

	"zen-cap/pkg/annotation"
)

// countdownFontScale sizes the fixed 5x7 bitmap font: a glyph cell is
// 6*scale wide and 7*scale tall, which stays readable from arm's length while
// the other hand is busy holding a modifier down.
const countdownFontScale = 4

var (
	countdownBG    = color.RGBA{R: 24, G: 24, B: 24, A: 255}
	countdownFG    = color.RGBA{R: 255, G: 255, B: 255, A: 255}
	countdownEdge  = color.RGBA{R: 255, G: 0, B: 127, A: 255}
	countdownLabel = "CAPTURE IN"
)

// countdownOSD is the click-through "CAPTURE IN 3s" box drawn while a delayed
// capture waits. It is advisory only: failing to show it (headless, no X) must
// never fail the capture, so every method is a no-op when invisible.
type countdownOSD struct {
	ov      *PersistentOverlay
	w, h    int
	scale   int
	visible bool
}

// countdownText renders the remaining time as whole seconds, always rounded up so
// the last visible digit matches the time actually still waited.
func countdownText(remaining time.Duration) string {
	secs := int64(math.Ceil(remaining.Seconds()))
	if secs < 0 {
		secs = 0
	}
	return fmt.Sprintf("%s %ds", countdownLabel, secs)
}

// newCountdownOSD maps the box centred on (cx, cy) and sized for the first
// (longest) string, so later ticks reuse the same window instead of flickering.
func newCountdownOSD(initial time.Duration, cx, cy int) *countdownOSD {
	c := &countdownOSD{scale: countdownFontScale}

	charW, charH := 6*c.scale, 7*c.scale
	pad := 2 * c.scale
	width := len(countdownText(initial))*charW + 2*pad
	height := charH + 2*pad

	ov, err := NewPersistentOverlay(c.render(countdownText(initial), width, height), cx-width/2, cy-height/2)
	if err != nil {
		return c
	}
	c.ov, c.w, c.h, c.visible = ov, width, height, true
	return c
}

// render paints text into a fixed w x h box.
func (c *countdownOSD) render(text string, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	drawRectFill(img, 0, 0, w, h, countdownBG)
	drawRectOutline(img, 0, 0, w-1, h-1, countdownEdge)
	annotation.DrawStringScaled(img, text, 2*c.scale, c.scale, countdownFG, c.scale)
	return img
}

// set updates the shown number. Safe to call with any remaining duration.
func (c *countdownOSD) set(remaining time.Duration) {
	if !c.visible {
		return
	}
	if err := c.ov.Update(c.render(countdownText(remaining), c.w, c.h)); err != nil {
		c.visible = false
	}
}

// close removes the box from the screen. Idempotent.
func (c *countdownOSD) close() {
	if !c.visible {
		return
	}
	c.visible = false
	_ = c.ov.Close()
}

// drawRectFill fills x..x+w, y..y+h with col (opaque).
func drawRectFill(img *image.RGBA, x, y, w, h int, col color.Color) {
	for py := y; py < y+h; py++ {
		for px := x; px < x+w; px++ {
			img.Set(px, py, col)
		}
	}
}
