package automation

import (
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"testing"
)

// The scenario that motivated the correlation term: play_button.png (a small,
// mostly dark UI glyph) was reported at 0.914 against a featureless dark panel
// while the real glyph scored 1.000. Colour distance alone cannot separate the
// two, so the default 0.90 threshold let a click through onto empty space.

// stripedNeedle returns a small template with real structure whose average colour
// is the flat background colour used in these tests, plus a copy of it placed in a
// haystack.
func stripedNeedle() *image.RGBA {
	n := image.NewRGBA(image.Rect(0, 0, 20, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 20; x++ {
			v := byte(12)
			if (x/2)%2 == 0 {
				v = 52
			}
			if y%3 == 0 {
				v = v ^ 0x10
			}
			n.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	return n
}

func flatHaystack(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{32, 32, 32, 255})
		}
	}
	return img
}

func paste(dst *image.RGBA, src *image.Image, x, y int, shift int) {
	b := (*src).Bounds()
	for yy := 0; yy < b.Dy(); yy++ {
		for xx := 0; xx < b.Dx(); xx++ {
			r, g, bl, _ := (*src).At(b.Min.X+xx, b.Min.Y+yy).RGBA()
			clamp := func(v uint32) uint8 {
				v = uint32(int(v>>8) + shift)
				if v > 255 {
					v = 255
				}
				return uint8(v)
			}
			dst.Set(x+xx, y+yy, color.RGBA{clamp(r), clamp(g), clamp(bl), 255})
		}
	}
}

func TestFindImageRejectsFlatBackground(t *testing.T) {
	needle := stripedNeedle()
	hay := flatHaystack(700, 500)

	d, err := FindImageDetail(hay, needle, 0.90)
	if err == nil {
		t.Fatalf("flat panel accepted as a match: score %.4f at (%d,%d) — this is the false-positive regression", d.Score, d.X, d.Y)
	}
	if d.Score >= 0.90 {
		t.Fatalf("score %.4f is at or above the default threshold on a featureless panel", d.Score)
	}
	if !d.CorrelationUsed {
		t.Fatal("structured template must be correlated, not scored on colour alone")
	}
	if d.ColourScore < 0.90 {
		t.Fatalf("expected the colour term to still look plausible (>=0.90) so the failure is attributable to correlation, got %.4f", d.ColourScore)
	}
	t.Logf("rejected as expected: score=%.4f colour=%.4f correlation=%.4f patchStd=%.2f", d.Score, d.ColourScore, d.Correlation, d.PatchStdDev)
}

func TestFindImageLocatesExactCopy(t *testing.T) {
	needle := stripedNeedle()
	hay := flatHaystack(700, 500)
	var src image.Image = needle
	paste(hay, &src, 400, 300, 0)

	d, err := FindImageDetail(hay, needle, 0.90)
	if err != nil {
		t.Fatalf("exact copy not found: %v", err)
	}
	if d.X != 410 || d.Y != 310 {
		t.Fatalf("centre = (%d,%d), want (410,310)", d.X, d.Y)
	}
	if d.Score < 0.99 {
		t.Fatalf("exact copy scored %.4f, want >= 0.99", d.Score)
	}
	if math.Abs(d.Correlation-1.0) > 0.01 {
		t.Fatalf("correlation of an exact copy = %.4f, want ~1.0", d.Correlation)
	}
}

// A template captured from a differently-tuned display, or the same widget drawn
// over a slightly different background, must still match: correlation is
// invariant to a constant offset, so the score is dominated by the colour term.
func TestFindImageToleratesBrightnessShift(t *testing.T) {
	needle := stripedNeedle()
	hay := flatHaystack(700, 500)
	var src image.Image = needle
	paste(hay, &src, 150, 120, 10)

	d, err := FindImageDetail(hay, needle, 0.90)
	if err != nil {
		t.Fatalf("+10 brightness copy not found: %v", err)
	}
	if d.X != 160 || d.Y != 130 {
		t.Fatalf("centre = (%d,%d), want (160,130)", d.X, d.Y)
	}
	if d.Correlation < 0.99 {
		t.Fatalf("correlation should be ~1 under a constant brightness shift, got %.4f", d.Correlation)
	}
}

// A template with no structure cannot be correlated; it keeps the historical
// colour-only behaviour instead of failing every position.
func TestFindImageFlatTemplateKeepsColourScore(t *testing.T) {
	needle := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			needle.Set(x, y, color.RGBA{32, 32, 32, 255})
		}
	}
	hay := flatHaystack(120, 120)

	d, err := FindImageDetail(hay, needle, 0.90)
	if err != nil {
		t.Fatalf("flat template should still score on colour: %v", err)
	}
	if d.CorrelationUsed {
		t.Fatal("a flat template must not be correlated (its deviation vector is empty)")
	}
	if d.Score < 0.99 {
		t.Fatalf("flat template on the same colour scored %.4f", d.Score)
	}
}

func TestFindImageIgnoresTransparentPixels(t *testing.T) {
	needle := image.NewRGBA(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			if x == 0 {
				needle.Set(x, y, color.RGBA{0, 0, 0, 0}) // must be skipped
				continue
			}
			v := byte(20 + x*20)
			needle.Set(x, y, color.RGBA{v, 20, 200 - v, 255})
		}
	}
	hay := flatHaystack(60, 60)
	var src image.Image = needle
	paste(hay, &src, 30, 30, 0)

	x, y, score, err := FindImage(hay, needle, 0.90)
	if err != nil {
		t.Fatalf("transparent-padded template not found: %v", err)
	}
	if x != 35 || y != 35 {
		t.Fatalf("centre = (%d,%d), want (35,35)", x, y)
	}
	if score < 0.95 {
		t.Fatalf("score %.4f too low for an exact copy", score)
	}
}

func TestFindImageNeedleLargerThanHaystack(t *testing.T) {
	_, _, _, err := FindImage(flatHaystack(10, 10), stripedNeedle(), 0.9)
	if err == nil {
		t.Fatal("expected an error when the template does not fit")
	}
}

func TestParseRegionAndCropNormalizeOrigin(t *testing.T) {
	hay := flatHaystack(1000, 800)
	var src image.Image = stripedNeedle()
	// Bottom-left quarter, at absolute (60, 500).
	paste(hay, &src, 60, 500, 0)

	rx, ry, rw, rh, err := ParseRegion("BL", 1000, 800)
	if err != nil {
		t.Fatal(err)
	}
	crop, offX, offY := CropImage(hay, rx, ry, rw, rh)

	x, y, _, err := FindImage(crop, src, 0.9)
	if err != nil {
		t.Fatalf("match inside the BL region failed: %v", err)
	}
	// The caller restores absolute coordinates by adding the crop offset.
	if x+offX != 70 || y+offY != 510 {
		t.Fatalf("absolute match = (%d,%d), want (70,510)", x+offX, y+offY)
	}
}

// --- scale_ref: the mirror size must not decide whether a template can be found ------

// drawPlate paints a small high-contrast "plate" (a rounded panel with text-like strokes,
// which is what the reward overlay looks like to the matcher) at a place and size.
func drawPlate(w, h, px, py, pw, ph int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(40 + (x*7)%90), uint8(30 + (y*5)%60), uint8(90 + (x*x+y)%50), 255})
		}
	}
	for y := py; y < py+ph && y < h; y++ {
		for x := px; x < px+pw && x < w; x++ {
			img.Set(x, y, color.RGBA{60, 110, 200, 255})
		}
	}
	for i := 0; i < pw-8; i += 3 {
		for y := py + 4; y < py+ph-4; y++ {
			img.Set(px+4+i, y, color.RGBA{255, 255, 255, 255})
		}
	}
	return img
}

// cropForTest copies a rectangle into a fresh image with origin (0,0).
func cropForTest(src *image.RGBA, x, y, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for j := 0; j < h; j++ {
		for i := 0; i < w; i++ {
			dst.Set(i, j, src.At(x+i, y+j))
		}
	}
	return dst
}

func TestFindImageScaledMatchesAcrossMirrorSizes(t *testing.T) {
	// One scene, drawn once, then *resampled*: that is what a differently sized mirror is.
	const refW, refH = 300, 200
	ref := drawPlate(refW, refH, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)

	for _, f := range []float64{0.7, 1.4} {
		scene := scaleImage(ref, f)
		wantX, wantY := int(float64(150+90/2)*f), int(float64(40+24/2)*f)

		// Without the reference width the same template is a different picture, and this
		// is exactly the failure that made the bot look broken.
		if d, err := FindImageDetail(scene, needle, 0.9); err == nil {
			t.Errorf("scale %.1f: a 1:1 match succeeded (%.3f); the test scene is not scale-distinct enough to prove anything", f, d.Score)
		}

		got, err := FindImageScaled(scene, needle, 0.9, f)
		if err != nil {
			t.Fatalf("scale %.1f: template not found at its own scale: %v", f, err)
		}
		if dx, dy := got.X-wantX, got.Y-wantY; dx > 3 || dx < -3 || dy > 3 || dy < -3 {
			t.Errorf("scale %.1f: match at (%d,%d), want the rescaled plate centre (%d,%d)", f, got.X, got.Y, wantX, wantY)
		}
		if got.Scale < f*0.98 || got.Scale > f*1.02 {
			t.Errorf("scale %.1f: reported factor %.3f", f, got.Scale)
		}
	}
}

func TestFindImageScaledRejectsImpossibleScale(t *testing.T) {
	scene := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(scene, 150, 40, 90, 24)

	// 3000 was once a *width* argument. As a factor it means "resample the template to
	// 270000 px wide", which is a 79 GB allocation — the thing that swapped this machine.
	// It must be refused before anything is allocated.
	if got, err := FindImageScaled(scene, needle, 0.9, 3000); err == nil {
		t.Errorf("factor %.2f accepted, want an error", got.Scale)
	}
	// A template that would not fit the frame after resampling is refused too.
	if _, err := FindImageScaled(scene, needle, 0.9, 3.9); err == nil {
		t.Error("a template rescaled past the frame was accepted")
	}
	// 0 means "no scale_ref" — plain 1:1 matching, no error.
	if got, err := FindImageScaled(scene, needle, 0.9, 0); err != nil || got.Scale != 1 {
		t.Fatalf("factor 0 must mean 1:1: scale %.2f err %v", got.Scale, err)
	}
	// checkScale is what guards the allocation, and it must agree with the caller.
	if err := checkScale(scene, needle, 0.5); err != nil {
		t.Errorf("a 0.5 resample of a 90x24 template in a 300x200 frame refused: %v", err)
	}
}

func TestTemplateScaleUsesTheFrameNotTheRegion(t *testing.T) {
	// The matcher is handed a *crop* when the step says `region: TR`, while scale_ref names
	// the whole frame. Comparing the reference against the crop width is the bug this pins.
	ctx := &ExecContext{}
	if f := ctx.templateScale(300); f != 1 {
		t.Errorf("no capture yet: factor %.2f, want 1", f)
	}
	ctx.captureW = 300
	if f := ctx.templateScale(0); f != 1 {
		t.Errorf("no scale_ref: factor %.2f, want 1", f)
	}
	if f := ctx.templateScale(240); f < 1.24 || f > 1.26 {
		t.Errorf("ref 240 in a 300 px frame: factor %.3f, want 1.25", f)
	}
	if f := ctx.templateScale(3000); f != 1 {
		t.Errorf("absurd reference honoured: factor %.2f, want 1 (1:1 instead)", f)
	}
}

// writeImagePNG saves an image as a template file, the way a script would reference it.
func writeImagePNG(t *testing.T, img image.Image) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "tpl-*.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	f.Close()
	return name
}

// TestIfFoundResamplesTemplateToTheCapturedFrame drives the whole path a script uses: the
// `scale_ref` field, the width the poller records, the resample, and the click at whatever
// was found. Only the matcher was covered before, which is how a correct matcher inside an
// unwired step field could still leave the bot blind.
func TestIfFoundResamplesTemplateToTheCapturedFrame(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)
	scene := scaleImage(ref, 0.7) // the same content, mirrored into a smaller window
	path := writeImagePNG(t, needle)

	clickAt := func(scaleRef int) (int, int, bool) {
		mt := newMockTarget(scene)
		ctx := &ExecContext{
			Target:    mt,
			Logger:    func(string, ...interface{}) {},
			Variables: map[string]interface{}{},
			AbortChan: make(chan struct{}),
		}
		step := Step{
			Action:      "if_found",
			Type:        "image",
			Image:       path,
			ScaleRef:    scaleRef,
			Confidence:  0.9,
			WaitTimeout: "1s",
			Steps:       []Step{{Action: "click", X: -1, Y: -1}}, // -1 = where it was found
		}
		if err := executeStepWithControl(step, ctx); err != nil {
			t.Fatalf("scale_ref %d: if_found errored: %v", scaleRef, err)
		}
		if len(mt.clicks) == 0 {
			return 0, 0, false
		}
		return mt.clicks[0].x, mt.clicks[0].y, true
	}

	x, y, ok := clickAt(300)
	if !ok {
		t.Fatal("with scale_ref: 300 the plate in the 0.7x frame was not found")
	}
	f := 0.7
	wantX, wantY := int(float64(150+90/2)*f), int(float64(40+24/2)*f)
	if dx, dy := x-wantX, y-wantY; dx > 3 || dx < -3 || dy > 3 || dy < -3 {
		t.Errorf("clicked (%d,%d), want the rescaled plate centre (%d,%d)", x, y, wantX, wantY)
	}

	// The control: without the reference the same step must miss. If this passes, the test
	// scene is not actually scale-distinct and the assertion above proves nothing.
	if x, y, ok := clickAt(0); ok {
		t.Errorf("without scale_ref the step still clicked (%d,%d); the scene is not scale-distinct", x, y)
	}
}
