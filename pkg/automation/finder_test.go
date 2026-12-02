package automation

import (
	"image"
	"image/color"
	"math"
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
