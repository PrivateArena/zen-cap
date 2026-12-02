package automation

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"strings"
	"testing"
	"time"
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
	// The pure half of the invariant: the factor is captureW / scale_ref, and an
	// implausible factor is an error, not a silent 1:1 (AUTOMATION_API.md promises
	// "refused with an error rather than searched"). The half that names the *frame*
	// (not the region crop) is poll.go's, and it is pinned by
	// TestPollerScaleUsesTheFrameNotTheCrop, which goes through the poller.
	ctx := &ExecContext{}
	if f, err := ctx.templateScale(300); err != nil || f != 1 {
		t.Errorf("no capture yet: factor %.2f err %v, want 1 and no error", f, err)
	}
	ctx.captureW = 300
	if f, err := ctx.templateScale(0); err != nil || f != 1 {
		t.Errorf("no scale_ref: factor %.2f err %v, want 1 and no error", f, err)
	}
	if f, err := ctx.templateScale(240); err != nil || f < 1.24 || f > 1.26 {
		t.Errorf("ref 240 in a 300 px frame: factor %.3f err %v, want 1.25", f, err)
	}
	// The band edges are inclusive: 300/750 = 0.4 and 300/120 = 2.5 are still a resized
	// mirror, not a typo.
	if f, err := ctx.templateScale(750); err != nil || f < 0.399 || f > 0.401 {
		t.Errorf("lower band edge: factor %.3f err %v, want 0.4 and no error", f, err)
	}
	if f, err := ctx.templateScale(120); err != nil || f < 2.49 || f > 2.51 {
		t.Errorf("upper band edge: factor %.3f err %v, want 2.5 and no error", f, err)
	}
	// Just outside each edge the answer is an error, not a quiet 1:1.
	if f, err := ctx.templateScale(751); err == nil {
		t.Errorf("0.399 accepted (factor %.3f); an out-of-band factor must be refused", f)
	}
	if f, err := ctx.templateScale(119); err == nil {
		t.Errorf("2.52 accepted (factor %.3f); an out-of-band factor must be refused", f)
	}
	// The live-bot typo: a 1080 px capture with `scale_ref: 68` means x15.9 — the old
	// code silently searched 1:1 and missed; this must fail loudly, and as a permanent
	// error so the poll loop does not burn its timeout on it.
	typo := &ExecContext{captureW: 1080}
	if _, err := typo.templateScale(68); err == nil {
		t.Error("scale_ref 68 on a 1080 px capture was accepted; it must be refused")
	} else if !isPermanentMatch(err) {
		t.Errorf("a wrong scale_ref must be classified permanent, got: %v", err)
	}
	// An absurd reference (report-era behaviour: silently 1) is refused too.
	if _, err := ctx.templateScale(3000); err == nil {
		t.Error("absurd reference 3000 accepted; want an error")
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

// --- FindImageScaled: which pass wins, and what Scale reports -----------------------

// TestFindImageScaledPrefersTheBetterPass pins the decision rule. The bug it stops:
// `nerr == nil || nd.Score >= d.Score` let a resample that merely *cleared* the
// threshold replace a better 1:1 match — measured on a 1:1 scene, the 1:1 pass scores
// 1.0000, an x1.02 resample scores 0.6342, and the resample won at threshold 0.6,
// moving the click point.
func TestFindImageScaledPrefersTheBetterPass(t *testing.T) {
	oneToOne := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(oneToOne, 150, 40, 90, 24)
	shrunk := scaleImage(oneToOne, 0.7)

	// Better 1:1: the resample clears 0.6 (0.6342) but the 1:1 pass scores 1.0000.
	// The step must act on the 1:1 pass — same point, better evidence.
	d, err := FindImageScaled(oneToOne, needle, 0.6, 1.02)
	if err != nil {
		t.Fatalf("better 1:1: %v", err)
	}
	if d.Score < 0.99 {
		t.Errorf("better 1:1: score %.4f — the 0.6342 resample replaced the 1:1 match", d.Score)
	}
	if d.X != 195 || d.Y != 52 {
		t.Errorf("better 1:1: click point (%d,%d), want the 1:1 match (195,52) — the click moved", d.X, d.Y)
	}
	// Scale must name the pass that produced this detail, not the factor that was asked
	// for: the returned Scale is logged (scaleNote), returned over HTTP in data.scale,
	// and stored in the step data.
	if d.Scale != 1 {
		t.Errorf("better 1:1: Scale %.3f, want 1 (the 1:1 pass won)", d.Scale)
	}

	// Better resample: in the 0.7x scene the 1:1 pass misses (0.39) and the resample
	// clears (0.98); the resample must win, and report its scale.
	d, err = FindImageScaled(shrunk, needle, 0.9, 0.7)
	if err != nil {
		t.Fatalf("better resample: %v", err)
	}
	if d.Scale < 0.69 || d.Scale > 0.71 {
		t.Errorf("better resample: Scale %.3f, want 0.7", d.Scale)
	}

	// 1:1 below threshold only: same scene, threshold the 1:1 pass cannot clear.
	// (Covered by `better resample` above: 1:1 missed, err==nil proves the resample's.)

	// Resample below threshold only: 1:1 clears, resample misses → keep 1:1, Scale 1.
	d, err = FindImageScaled(oneToOne, needle, 0.9, 1.02)
	if err != nil {
		t.Fatalf("resample below threshold: %v", err)
	}
	if d.Scale != 1 || d.Score < 0.99 {
		t.Errorf("resample below threshold: Scale %.3f score %.4f, want Scale 1 and the 1:1 score", d.Scale, d.Score)
	}

	// Both miss: report the nearer hypothesis (the resample at 0.98 vs 1:1 at 0.39 in
	// the shrunk scene with a threshold nothing clears).
	d, err = FindImageScaled(shrunk, needle, 0.999, 0.7)
	if err == nil {
		t.Fatal("both passes below threshold but no error returned")
	}
	if d.Score < 0.9 {
		t.Errorf("both miss: reported score %.4f, want the nearer miss (the ~0.98 resample)", d.Score)
	}
	if d.Scale < 0.69 || d.Scale > 0.71 {
		t.Errorf("both miss: reported Scale %.3f, want 0.7 — the reported score came from the resampled pass", d.Scale)
	}
}

func TestChooseMatchTieKeepsOneToOne(t *testing.T) {
	// An exact tie between two passes that both cleared: keep the 1:1 result — the
	// evidence is equally good without resampling artefacts, and its coordinates are in
	// the space the script author measured. chooseMatch is the decision; this tests it
	// directly because two real image passes scoring bit-identical *and* landing on
	// different pixels cannot be constructed without contorting the scene.
	one := MatchDetail{X: 100, Y: 100, Score: 0.95, Scale: 1}
	two := MatchDetail{X: 103, Y: 101, Score: 0.95, Scale: 0.7}
	if got, err := chooseMatch(one, nil, two, nil); err != nil || got.X != 100 || got.Scale != 1 {
		t.Errorf("tie: got (%d, scale %.2f, err %v), want the 1:1 detail", got.X, got.Scale, err)
	}
	// The mirror image of the tie: the resample is strictly better, so it wins.
	two.Score = 0.96
	if got, _ := chooseMatch(one, nil, two, nil); got.X != 103 || got.Scale != 0.7 {
		t.Errorf("better resample: got (%d, scale %.2f), want the resampled detail", got.X, got.Scale)
	}
	// 1:1 missed the threshold, resample cleared: the resample acts, error cleared too.
	if got, err := chooseMatch(one, fmt.Errorf("below threshold"), two, nil); err != nil || got.Scale != 0.7 {
		t.Errorf("only resample clears: err %v scale %.2f", err, got.Scale)
	}
}

// --- checkScale: non-finite factors and the rounding the resample actually does ------

func TestCheckScaleRejectsNonFiniteFactors(t *testing.T) {
	scene := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(scene, 150, 40, 90, 24)
	// Every comparison against NaN is false, so the old `f < lo || f > hi` test let NaN
	// through; a MatchDetail.Scale of NaN then makes json.Marshal of the step data fail
	// ("could not encode step data") and logs xNaN.
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		err := checkScale(scene, needle, f)
		if err == nil {
			t.Errorf("checkScale accepted the non-finite factor %v", f)
			continue
		}
		// It must be refused *as a band violation*: the rounded-size guards happen to
		// catch NaN too (int(math.Round(NaN)) is not ≥ 1 on gc), but that is an
		// implementation-defined accident, not the guard this names.
		if !strings.Contains(err.Error(), "outside") {
			t.Errorf("checkScale(%v): error %q should be the band refusal, not a size accident", f, err)
		}
	}
	for _, f := range []float64{math.NaN(), math.Inf(1)} {
		d, err := FindImageScaled(scene, needle, 0.9, f)
		if err == nil {
			t.Errorf("FindImageScaled accepted the non-finite factor %v", f)
		}
		if _, merr := json.Marshal(d); merr != nil {
			t.Errorf("the detail returned for factor %v is not marshalable (Scale is NaN): %v", f, merr)
		}
	}
	// -Inf is a negative scale, and FindImageScaled documents negative/zero as "no
	// resample, plain 1:1"; it must land there, not produce a NaN Scale.
	d, err := FindImageScaled(scene, needle, 0.9, math.Inf(-1))
	if err != nil || d.Scale != 1 {
		t.Errorf("-Inf: scale %.2f err %v, want the documented 1:1 fallback", d.Scale, err)
	}
}

func TestCheckScaleComparesTheRoundedSize(t *testing.T) {
	// scaleImage rounds (int(math.Round(f*w))); checkScale must fit the size scaleImage
	// will actually produce, not the unrounded float. A 100 px template at f=1.004 is
	// exactly 100 px and fits a 100 px frame; refusing 100.4 > 100 was a false
	// "does not fit" that, with the poll-loop error swallow, meant "not found" for the
	// whole timeout.
	frame := flatHaystack(100, 100)
	needle := image.NewRGBA(image.Rect(0, 0, 100, 50))
	if err := checkScale(frame, needle, 1.004); err != nil {
		t.Errorf("a 100 px template at x1.004 rounds to 100 px and fits a 100 px frame, refused: %v", err)
	}
	// A genuine non-fit is still refused: round(100*1.01) = 101 > 100.
	if err := checkScale(frame, needle, 1.01); err == nil {
		t.Error("a 100 px template resampled to 101 px was accepted in a 100 px frame")
	}
	// The under-one-pixel guard uses the same rounded size: 2 px at x0.25 → 0.5 → 0?
	// math.Round(2*0.25) = 1 (banker's rounding is not used; Round halves away from 0),
	// which still fits, so the smallest legal factor must not be refused.
	if err := checkScale(frame, image.NewRGBA(image.Rect(0, 0, 2, 2)), 0.25); err != nil {
		t.Errorf("2 px at x0.25 rounds to 1 px and is legal, refused: %v", err)
	}
}

// --- areaScale is really an area average ----------------------------------------------

func TestAreaScaleIsAreaWeighted(t *testing.T) {
	// A 0..60 ramp over 7 px, rescaled to 4. Whole-pixel bins with integer division
	// produced [0,15,35,55] — biased toward the leading edge by up to 6/255 — where the
	// true area averages are [4.29,21.43,38.57,55.71]. The name, and AGENTS.md's "box
	// average", promise the latter.
	src := image.NewRGBA(image.Rect(0, 0, 7, 1))
	for x := 0; x < 7; x++ {
		v := byte(x * 10)
		src.Set(x, 0, color.RGBA{v, v, v, 255})
	}
	dst := areaScale(src, src.Bounds(), image.NewRGBA(image.Rect(0, 0, 4, 1)))
	for i := 0; i < 4; i++ {
		lo := float64(i) * 7 / 4
		hi := float64(i+1) * 7 / 4
		var sum, wsum float64
		for x := 0; x < 7; x++ {
			w := math.Min(hi, float64(x+1)) - math.Max(lo, float64(x))
			if w <= 0 {
				continue
			}
			sum += float64(x*10) * w
			wsum += w
		}
		want := sum / wsum
		gotR, _, _, _ := dst.At(i, 0).RGBA()
		got := float64(gotR >> 8)
		if math.Abs(got-want) > 1.0 {
			t.Errorf("bin %d = %.0f, area average %.2f (whole-pixel-bin bias)", i, got, want)
		}
	}
}

// --- ParseRegion: bad boxes are refused, odd sizes have no dead edge ------------------

func TestParseRegionOddHalvesCoverTheEdgePixel(t *testing.T) {
	// On a 101x51 capture the right/bottom halves used to be hW/2 wide, so x=100 was
	// unreachable through TR/BR/HR and y=50 through BR/HB — only FULL could see them.
	for _, w := range []struct {
		name   string
		x, y   int
		right  int // x + w, must reach the edge it owns
		bottom int // y + h
	}{{"TR", 50, 0, 101, 25}, {"BR", 50, 25, 101, 51}, {"HR", 50, 0, 101, 51}, {"HB", 0, 25, 101, 51},
		{"TL", 0, 0, 50, 25}, {"BL", 0, 25, 50, 51}, {"HL", 0, 0, 50, 51}, {"HT", 0, 0, 101, 25}} {
		x, y, rw, rh, err := ParseRegion(w.name, 101, 51)
		if err != nil {
			t.Fatalf("%s: %v", w.name, err)
		}
		if x != w.x || y != w.y || x+rw != w.right || y+rh != w.bottom {
			t.Errorf("%s = (%d,%d)+(%d,%d) → (%d,%d), want origin (%d,%d) ending at (%d,%d)",
				w.name, x, y, rw, rh, x+rw, y+rh, w.x, w.y, w.right, w.bottom)
		}
	}
	// Even sizes keep the historical halves.
	if x, _, rw, _, _ := ParseRegion("TR", 100, 50); x != 50 || x+rw != 100 {
		t.Errorf("even size: TR = (%d, width to %d), want 50 and 100", x, x+rw)
	}
}

func TestParseRegionRejectsImpossibleBoxes(t *testing.T) {
	// A box with no intersection used to be clamped into a 1 px sliver at the image
	// edge: a typo'd region then cost the whole timeout and reported "not found".
	// Non-positive extents used to produce negative crop bounds with no error at all.
	for _, bad := range []struct {
		region string
		why    string
	}{
		{"5000,0,200,200", "entirely right of the capture"},
		{"0,5000,200,200", "entirely below the capture"},
		{"-300,-300,100,100", "entirely off the top-left"},
		{"0,0,-5,-5", "negative extent"},
		{"0,0,0,50", "zero width"},
		{"10,10,50,0", "zero height"},
	} {
		if _, _, _, _, err := ParseRegion(bad.region, 101, 51); err == nil {
			t.Errorf("%q (%s) was accepted; want an error naming the region and the size", bad.region, bad.why)
		} else if !strings.Contains(err.Error(), bad.region) || !strings.Contains(err.Error(), "101x51") {
			t.Errorf("%q: error %q should name the region and the 101x51 capture", bad.region, err)
		}
	}
	// A box that partly overlaps is still fine (CropImage clamps the overhang).
	if _, _, _, _, err := ParseRegion("-5,-5,20,20", 101, 51); err != nil {
		t.Errorf("a partly-overlapping box must stay legal: %v", err)
	}
	if _, _, _, _, err := ParseRegion("90,40,50,50", 101, 51); err != nil {
		t.Errorf("a box hanging off the bottom-right must stay legal: %v", err)
	}
}

// --- the poll loops fail fast on permanent configuration errors -----------------------

// TestFindImageFailsFastOnBadScaleRef drives the step: an impossible scale_ref used to
// be swallowed as a per-frame miss (actions.go `return false, nil`), so a permanent
// configuration error burned the whole timeout and then said "not found (best score
// 0.0000)". It must fail immediately with the real reason.
func TestFindImageFailsFastOnBadScaleRef(t *testing.T) {
	scene := drawPlate(300, 200, 150, 40, 90, 24)

	run := func(needle image.Image, scaleRef int) (string, error) {
		path := writeImagePNG(t, needle)
		mt := newMockTarget(scene)
		ctx := newActionCtx(t, mt, t.TempDir())
		step := Step{Action: "find_image", Image: path, ScaleRef: scaleRef,
			Confidence: 0.9, Timeout: "5s"}
		start := time.Now()
		err := executeStepWithControl(step, ctx)
		if err == nil {
			return "", fmt.Errorf("scale_ref %d: step succeeded, want an error", scaleRef)
		}
		if el := time.Since(start); el > 2*time.Second {
			return "", fmt.Errorf("scale_ref %d: step took %v against a 5s timeout; a permanent error must not poll", scaleRef, el)
		}
		return err.Error(), nil
	}

	needle := cropForTest(scene, 150, 40, 90, 24)
	// The live-bot typo: x4.4 is outside the plausible band.
	msg, err := run(needle, 68)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "scale_ref") {
		t.Errorf("out-of-band scale_ref: error %q should name scale_ref", msg)
	}
	if strings.Contains(msg, "not found") {
		t.Errorf("out-of-band scale_ref reported as a miss: %q", msg)
	}

	// In band (x2.0) but the resampled template cannot fit the frame: checkScale's
	// message must reach the operator, not "not found".
	wide := cropForTest(scene, 50, 40, 200, 24)
	msg, err = run(wide, 150)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "does not fit") {
		t.Errorf("un-fittable template: error %q should say it does not fit", msg)
	}
	if strings.Contains(msg, "not found") {
		t.Errorf("un-fittable template reported as a miss: %q", msg)
	}
}

func TestWaitUntilImageFailsFastOnBadScaleRef(t *testing.T) {
	scene := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(scene, 150, 40, 90, 24)
	path := writeImagePNG(t, needle)
	ctx := newActionCtx(t, newMockTarget(scene), t.TempDir())
	step := Step{Action: "wait_until", WaitFor: "image", Image: path,
		ScaleRef: 68, Confidence: 0.9, Timeout: "5s"}
	start := time.Now()
	err := executeStepWithControl(step, ctx)
	if err == nil {
		t.Fatal("wait_until with an impossible scale_ref succeeded, want an error")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("wait_until took %v against a 5s timeout; a permanent error must not poll", el)
	}
	if !strings.Contains(err.Error(), "scale_ref") {
		t.Errorf("error %q should name scale_ref", err)
	}
}

// TestFindImageStepReportsTheWinningScale covers the two downstream readers of the
// reported Scale — the `Match found …` log line (scaleNote) and the `scale` key in
// the step data, which is what GET /automation/run and the step result serve. The bug:
// `d.Scale = scale` was assigned outside the branch that adopts the resampled result,
// so a step that acted on the 1:1 pass still reported (and logged) the requested factor
// — measured: returns the 1:1 match at score 1.0000 while reporting Scale=0.450.
func TestFindImageStepReportsTheWinningScale(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)
	path := writeImagePNG(t, needle)

	// The 1:1 scene with a slightly-off scale_ref (300/294 ≈ x1.020): the 1:1 pass
	// wins, so neither the log nor the data may claim a resample.
	var logs []string
	ctx := newActionCtx(t, newMockTarget(ref), t.TempDir())
	ctx.Logger = func(f string, a ...interface{}) { logs = append(logs, fmt.Sprintf(f, a...)) }
	step := Step{Action: "find_image", Image: path, ScaleRef: 294, Confidence: 0.9, Timeout: "5s"}
	if err := executeStepWithControl(step, ctx); err != nil {
		t.Fatalf("find_image: %v", err)
	}
	var data struct {
		Scale float64 `json:"scale"`
	}
	if err := json.Unmarshal(ctx.LastResult, &data); err != nil {
		t.Fatalf("step data %s: %v", ctx.LastResult, err)
	}
	if data.Scale != 1 {
		t.Errorf("data.scale = %.3f, want 1: the 1:1 pass produced the returned match", data.Scale)
	}
	joined := strings.Join(logs, "\n")
	if strings.Contains(joined, "resampled") {
		t.Errorf("the log claims a resample that produced nothing:\n%s", joined)
	}
	if !strings.Contains(joined, "Match found") {
		t.Errorf("no Match found line:\n%s", joined)
	}

	// The mirror case: in a 0.7x capture the resample wins, and then the log and the
	// data must say so — this is the success path the old code lied on, inverted.
	ctx2 := newActionCtx(t, newMockTarget(scaleImage(ref, 0.7)), t.TempDir())
	var logs2 []string
	ctx2.Logger = func(f string, a ...interface{}) { logs2 = append(logs2, fmt.Sprintf(f, a...)) }
	step2 := Step{Action: "find_image", Image: path, ScaleRef: 300, Confidence: 0.9, Timeout: "5s"}
	if err := executeStepWithControl(step2, ctx2); err != nil {
		t.Fatalf("find_image at 0.7x: %v", err)
	}
	if err := json.Unmarshal(ctx2.LastResult, &data); err != nil {
		t.Fatal(err)
	}
	if data.Scale < 0.69 || data.Scale > 0.71 {
		t.Errorf("data.scale = %.3f, want 0.7 (the winning pass's factor)", data.Scale)
	}
	if !strings.Contains(strings.Join(logs2, "\n"), "resampled x0.700") {
		t.Errorf("the log does not report the winning resample:\n%s", strings.Join(logs2, "\n"))
	}
}
func TestParseRegionFullKeyword(t *testing.T) {
	// Documented as "full" for years; it used to fall through to the coordinate
	// parser and die with a strconv error.
	for _, word := range []string{"full", "FULL", " screen "} {
		x, y, w, h, err := ParseRegion(word, 800, 600)
		if err != nil {
			t.Fatalf("%q: %v", word, err)
		}
		if x != 0 || y != 0 || w != 800 || h != 600 {
			t.Errorf("%q = %d,%d,%d,%d, want the whole 800x600", word, x, y, w, h)
		}
	}
	if _, _, _, _, err := ParseRegion("nope", 800, 600); err == nil {
		t.Error("an unknown region word must still be an error, not the whole screen")
	}
}
