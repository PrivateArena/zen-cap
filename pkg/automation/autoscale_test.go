package automation

import (
	"image"
	"image/color"
	"math"
	"strings"
	"testing"

	"autodsl"
)

// The scale ladder, and FindImageAutoScale: the answer to "I have a crop and do not
// know what size it was cut at". The tests are all one scene drawn at one size and then
// *resampled*, because that is what a resized mirror is; a scene that only varies in
// colour would prove nothing about size.

func TestScaleLadderCoversTheBandAndSkipsTried(t *testing.T) {
	l := scaleLadder()
	if len(l) < 8 || len(l) > 16 {
		t.Errorf("ladder has %d rungs (want a bounded sweep: 8..16)", len(l))
	}
	if l[0] > autodsl.AutoScaleMin*1.02 {
		t.Errorf("ladder starts at %.3f, want the band floor %.2f", l[0], autodsl.AutoScaleMin)
	}
	if l[len(l)-1] < autodsl.AutoScaleMax/autodsl.AutoScaleRatio {
		t.Errorf("ladder ends at %.3f, want within one rung of %.2f", l[len(l)-1], autodsl.AutoScaleMax)
	}
	for i := 1; i < len(l); i++ {
		if l[i] <= l[i-1] {
			t.Fatalf("ladder is not increasing at %d: %.3f after %.3f", i, l[i], l[i-1])
		}
		if r := l[i] / l[i-1]; r < 1.05 || r > autodsl.AutoScaleRatio*1.01 {
			t.Errorf("rung %d is x%.3f above the previous, want ~x%.2f", i, r, autodsl.AutoScaleRatio)
		}
	}

	// The factors the caller already measured are not measured twice.
	withOne := scaleLadder(1)
	for _, f := range withOne {
		if f > 0.98 && f < 1.02 {
			t.Errorf("scaleLadder(1) still contains %.3f — the caller just matched at 1:1", f)
		}
	}
	if len(withOne) >= len(l) {
		t.Errorf("skipping x1.00 removed nothing: %d rungs vs %d", len(withOne), len(l))
	}
	// A declared factor 2% away from a rung is the same resample in pixels: skipped too.
	near := scaleLadder(l[3] * 1.01)
	for _, f := range near {
		if f == l[3] {
			t.Errorf("scaleLadder(%.3f) still contains %.3f", l[3]*1.01, f)
		}
	}
}

func TestAutoScaleFindsACropOfUnknownSize(t *testing.T) {
	const refW, refH = 300, 200
	ref := drawPlate(refW, refH, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)

	for _, f := range []float64{0.7, 1.4} {
		scene := scaleImage(ref, f)
		wantX, wantY := int(float64(150+90/2)*f), int(float64(40+24/2)*f)

		// The control: at 1:1 this frame has no answer, which is the whole reason the
		// sweep exists. If this passes, the scene is not scale-distinct and the
		// assertion below proves nothing.
		if d, err := FindImageDetail(scene, needle, 0.9); err == nil {
			t.Fatalf("scale %.2f: the 1:1 pass matched (%.3f) — the test scene is not scale-distinct", f, d.Score)
		}

		d, err := FindImageAutoScale(scene, needle, 0.9, 1)
		if err != nil {
			t.Fatalf("scale %.2f: sweep did not find the plate: %v", f, err)
		}
		if dx, dy := d.X-wantX, d.Y-wantY; dx > 3 || dx < -3 || dy > 3 || dy < -3 {
			t.Errorf("scale %.2f: sweep landed at (%d,%d), want the rescaled plate centre (%d,%d)", f, d.X, d.Y, wantX, wantY)
		}
		// The winning rung must be within one ladder step of the truth, or the number
		// the log reports is not the number to pin as scale_ref.
		if d.Scale < f/autodsl.AutoScaleRatio || d.Scale > f*autodsl.AutoScaleRatio {
			t.Errorf("scale %.2f: sweep reported x%.3f, want within one rung", f, d.Scale)
		}
	}
}

// TestAutoScaleWinsTheExactSizeIsNoWorseThanScaleRef pins the point of reporting the
// factor: the size the sweep picks is the size `scale_ref` would have asked for, so a
// script can stop searching once it knows.
func TestAutoScaleWinsTheSizeScaleRefWouldHaveNamed(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)
	scene := scaleImage(ref, 0.7)

	auto, err := FindImageAutoScale(scene, needle, 0.9, 1)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	declared, err := FindImageScaled(scene, needle, 0.9, 0.7)
	if err != nil {
		t.Fatalf("declared factor: %v", err)
	}
	if auto.Score < declared.Score-0.05 {
		t.Errorf("sweep scored %.4f against the known factor's %.4f — a rung too far off to click", auto.Score, declared.Score)
	}
	// And the sweep's answer names the frame width the crop was cut from, which is what
	// a script pins as scale_ref: capture width / factor.
	if got := int(float64(scene.Bounds().Dx()) / auto.Scale); got < 285 || got > 315 {
		t.Errorf("scale_ref implied by the sweep: %d, want ~300 (the width the crop was cut at)", got)
	}
}

func TestAutoScaleSkipsSizesThatCannotFit(t *testing.T) {
	// A 90x24 crop in a region narrower than the smallest rung: those rungs are not
	// errors, they are sizes that cannot exist here. The sweep must try what fits.
	scene := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(scene, 150, 40, 90, 24)
	narrow := cropForTest(scene, 0, 0, 50, 200)

	if _, err := FindImageAutoScale(narrow, needle, 0.9, 1); err == nil {
		t.Fatal("a template that cannot fit a 50 px frame at ANY rung was accepted")
	} else if isPermanentMatch(err) {
		t.Errorf("the fit failure is marked permanent (%v): a frame can grow, and a permanent error stops the poll loop", err)
	}
}

// TestMatchTemplateSweepsOnlyAfterAMiss pins the composition: `auto_scale` is a
// fallback, so a template that matches at the declared factor never pays for the ladder,
// and a wrong scale_ref stays the loud script error it has always been.
func TestMatchTemplateSweepsOnlyAfterAMiss(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)
	small := scaleImage(ref, 0.7)

	ctxFor := func(w int) *ExecContext {
		return &ExecContext{captureW: w, Logger: func(string, ...interface{}) {}}
	}

	// Miss at 1:1, hit via the ladder.
	d, err := matchTemplate(ctxFor(small.Bounds().Dx()), Step{AutoScale: true}, small, needle, 0.9)
	if err != nil {
		t.Fatalf("auto_scale did not find the plate: %v", err)
	}
	if d.Scale == 1 {
		t.Errorf("hit reported at scale 1 — the sweep result did not reach the caller")
	}
	if _, err := matchTemplate(ctxFor(small.Bounds().Dx()), Step{}, small, needle, 0.9); err == nil {
		t.Error("without auto_scale the same step matched: the test scene is not scale-distinct")
	}

	// A hit at the declared factor: the sweep must not run at all, so the reported scale
	// is the declared one and no ladder result can move the click point.
	if d, err := matchTemplate(ctxFor(300), Step{AutoScale: true}, ref, needle, 0.9); err != nil || d.Scale != 1 {
		t.Errorf("1:1 hit with auto_scale set: scale %.3f err %v, want 1 and nil", d.Scale, err)
	}

	// A permanent scale_ref error is not swept over: 68 px against a 1000 px capture is
	// x14.7, which is a typo, not a resized mirror.
	if _, err := matchTemplate(ctxFor(1000), Step{ScaleRef: 68, AutoScale: true}, small, needle, 0.9); !isPermanentMatch(err) {
		t.Errorf("scale_ref 68 on a 1000 px capture: err %v, want the permanent band error", err)
	}
}

func TestAutoScaleEngineClicksAPlateOfUnknownSize(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)
	scene := scaleImage(ref, 0.7)
	path := writeImagePNG(t, needle)

	f := 0.7
	wantX, wantY := int(float64(150+90/2)*f), int(float64(40+24/2)*f)

	click := func(auto bool) (int, int, bool) {
		mt := newMockTarget(scene)
		ctx := &ExecContext{
			Target:    mt,
			Logger:    func(string, ...interface{}) {},
			Variables: map[string]interface{}{},
			AbortChan: make(chan struct{}),
		}
		st := Step{
			Action:      "if_found",
			Type:        "image",
			Image:       path,
			Confidence:  0.9,
			AutoScale:   auto,
			WaitTimeout: "2s",
			Steps:       []Step{{Action: "click", X: -1, Y: -1}},
		}
		if err := executeStepWithControl(st, ctx); err != nil {
			t.Fatalf("if_found errored: %v", err)
		}
		if len(mt.clicks) == 0 {
			return 0, 0, false
		}
		return mt.clicks[0].x, mt.clicks[0].y, true
	}

	x, y, ok := click(true)
	if !ok {
		t.Fatal("auto_scale did not click the plate")
	}
	if dx, dy := x-wantX, y-wantY; dx > 3 || dx < -3 || dy > 3 || dy < -3 {
		t.Errorf("clicked (%d,%d), want the rescaled plate centre (%d,%d)", x, y, wantX, wantY)
	}
	// Control: the same step without the flag must miss (see the scene comment above).
	if _, _, ok := click(false); ok {
		t.Error("without auto_scale the step still clicked; the scene is not scale-distinct")
	}
}

// --- template-check: the diagnosis, not just the number ---------------------------

func TestCheckTemplateNamesTheSizeToPin(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)
	shrink := 0.7
	scene := scaleImage(ref, shrink) // a mirror smaller than the frame the crop came from

	rep, err := CheckTemplate(scene, needle, 0.9, "", 0, true)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !rep.Found {
		t.Fatalf("the sweep should have found the plate: %s", rep.String())
	}
	// The crop was cut from a 300 px frame, and the report must name that number back so
	// it can be pasted as scale_ref.
	if rep.PinScaleRef < 285 || rep.PinScaleRef > 315 {
		t.Errorf("pin scale_ref %d, want ~300 (the width the crop was cut at)", rep.PinScaleRef)
	}
	// Coordinates are frame-space even though the search ran on a smaller picture.
	wantX := int(float64(150+90/2) * shrink)
	if rep.Best.X < wantX-4 || rep.Best.X > wantX+4 {
		t.Errorf("best click x %d, want ~%d", rep.Best.X, wantX)
	}

	// The same crop with a scale_ref that names the *live* width (so the engine would
	// compute x1.0 and miss) still gets the right answer, because the sweep ran after.
	withBadRef, err := CheckTemplate(scene, needle, 0.9, "", scene.Bounds().Dx(), true)
	if err != nil {
		t.Fatalf("check with scale_ref: %v", err)
	}
	if !withBadRef.Found {
		t.Errorf("a wrong scale_ref should still be rescued by the sweep: %s", withBadRef.String())
	}
}

func TestCheckTemplateSaysWhenTheCropIsAbsent(t *testing.T) {
	scene := drawPlate(300, 200, 150, 40, 90, 24)
	// Something that is not in the frame at any size: drawPlate's every plate is drawn
	// the same way, so "a crop of another plate" would be a TRUE match. A checkerboard in
	// colours the scene never uses is the honest stand-in for "wrong content".
	needle := image.NewRGBA(image.Rect(0, 0, 60, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 60; x++ {
			v := uint8(0)
			if (x/6+y/6)%2 == 0 {
				v = 240
			}
			needle.Set(x, y, color.RGBA{v, 0, 255 - v, 255})
		}
	}

	rep, err := CheckTemplate(scene, needle, 0.9, "", 0, true)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if rep.Found {
		t.Fatalf("a crop of another widget was reported as found at x%.3f (%.4f)", rep.Best.Scale, rep.Best.Score)
	}
	// The whole point of the command: it must classify the miss, not just report it.
	if len(rep.Notes) == 0 {
		t.Fatal("no diagnosis for a miss")
	}
	joined := strings.Join(rep.Notes, "\n")
	if !strings.Contains(joined, "not present") && !strings.Contains(joined, "weak") && !strings.Contains(joined, "close") {
		t.Errorf("notes do not classify the miss: %s", joined)
	}
}

func TestCheckTemplateRegionCoordinatesAreFrameSpace(t *testing.T) {
	ref := drawPlate(300, 200, 150, 40, 90, 24)
	needle := cropForTest(ref, 150, 40, 90, 24)

	rep, err := CheckTemplate(ref, needle, 0.9, "BR", 0, false)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if rep.SearchW != 150 || rep.SearchX != 150 {
		t.Errorf("BR search area %dx%d at %d,%d, want 150x100 at 150,100", rep.SearchW, rep.SearchH, rep.SearchX, rep.SearchY)
	}
	// The plate's centre is at (195,52) in the frame, outside BR's rows: the region is
	// allowed to miss, but a hit it reports must be offset back into frame space.
	if rep.Found && rep.Best.Y > rep.SearchY+rep.SearchH {
		t.Errorf("click y %d is below the searched area", rep.Best.Y)
	}
	if !rep.Found && rep.Best.Fits && rep.Best.X < rep.SearchX {
		t.Errorf("nearest miss at x %d, left of the searched area (%d): the offset was not applied", rep.Best.X, rep.SearchX)
	}
}

// TestScaleImageShrinkStaysInsideTheSource is the panic that killed a live automation-run:
// a 94x24 crop measured at x0.9379 becomes 88x23, and the last destination row's
// trailing source edge is 23*(24/23) = 24.000000000000004 in float64. ceil() then
// admitted source row 24 and areaScale read one row past the end of the template's
// pixel buffer — index 9024 of a 9024-byte slice. Every shrink factor is walked, because
// the overshoot depends on the rounding of a specific pair of sizes.
func TestScaleImageShrinkStaysInsideTheSource(t *testing.T) {
	sizes := [][2]int{{94, 24}, {130, 34}, {112, 20}, {52, 16}, {97, 41}, {300, 200}}
	for _, sz := range sizes {
		src := drawPlate(sz[0], sz[1], 2, 2, sz[0]-4, sz[1]-4)
		for i := 250; i < 1000; i++ {
			f := float64(i) / 1000
			wantW := int(math.Round(float64(sz[0]) * f))
			wantH := int(math.Round(float64(sz[1]) * f))
			dst := scaleImage(src, f)
			if db := dst.Bounds(); db.Dx() != wantW || db.Dy() != wantH {
				t.Fatalf("%dx%d at x%.3f: %dx%d, want %dx%d",
					sz[0], sz[1], f, db.Dx(), db.Dy(), wantW, wantH)
			}
			// Every destination pixel must have been written: an unwritten hole is
			// transparent black, and the matcher would score the hole as a dark edge.
			rgba := dst.(*image.RGBA)
			for off := 3; off < len(rgba.Pix); off += 4 {
				if rgba.Pix[off] != 255 {
					t.Fatalf("%dx%d at x%.3f: pixel %d alpha %d, want 255",
						sz[0], sz[1], f, off, rgba.Pix[off])
				}
			}
		}
	}
}

// --- percentage coordinates ---------------------------------------------------------

func TestResolveCoordPixelsAndPercent(t *testing.T) {
	ctxFor := func(w, h int) *ExecContext {
		return &ExecContext{Target: newMockTarget(image.NewRGBA(image.Rect(0, 0, w, h)))}
	}
	ctx := ctxFor(400, 1000)

	cases := []struct {
		v    interface{}
		isX  bool
		def  int
		want int
		err  bool
		why  string
	}{
		{250, true, -1, 250, false, "a number is a pixel, as it always was"},
		{"250", true, -1, 250, false, "a numeric string still parses"},
		{nil, true, -1, -1, false, "absent keeps the -1 = last-match convention"},
		{"58%", true, -1, 231, false, "58% of the 400 px frame is 231 of its 399 usable columns"},
		{"80%", false, -1, 799, false, "80% of 1000 px (999 usable) = 799"},
		{"0%", false, -1, 0, false, "0% is the first pixel"},
		{"100%", true, -1, 399, false, "100% is the LAST pixel, not one past the edge"},
		{"50.5%", false, -1, 504, false, "a fractional share rounds (504.495 of 999)"},
		{"${lane}%", true, -1, 231, false, "the variable is substituted before the % is read"},
		{"120%", true, -1, 0, true, "a share past the frame is a script error"},
		{"-5%", false, -1, 0, true, "negative shares are not a place"},
		{"5o%", true, -1, 0, true, "a typo must not become coordinate -1"},
	}
	ctx.Variables = map[string]interface{}{"lane": 58}
	for _, tc := range cases {
		got, err := resolveCoord(ctx, tc.v, tc.isX, tc.def)
		if tc.err {
			if err == nil {
				t.Errorf("%s: %v accepted as %d, want an error", tc.why, tc.v, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v: %v", tc.why, tc.v, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: %v -> %d, want %d", tc.why, tc.v, got, tc.want)
		}
	}

	// A percentage with no frame to take a share of is refused rather than answered with
	// the default, which every pointer action reads as "the last match".
	if _, err := resolveCoord(&ExecContext{}, "58%", true, -1); err == nil {
		t.Error("a percent against an unknown target size was accepted")
	}
	// And the same question with no percent is answered quietly, as before.
	if got, err := resolveCoord(&ExecContext{}, 42, true, -1); err != nil || got != 42 {
		t.Errorf("pixels need no target: got %d, err %v", got, err)
	}
}

// TestDragPercentSurvivesAResizedMirror is the point of the whole feature: the same script
// line aims at the same place on the phone whatever size the mirror happens to be.
func TestDragPercentSurvivesAResizedMirror(t *testing.T) {
	for _, sz := range []struct{ w, h int }{{464, 955}, {326, 671}, {552, 1120}} {
		mt := newMockTarget(image.NewRGBA(image.Rect(0, 0, sz.w, sz.h)))
		ctx := &ExecContext{
			Target:    mt,
			Logger:    func(string, ...interface{}) {},
			Variables: map[string]interface{}{},
			AbortChan: make(chan struct{}),
		}
		step := Step{
			Action:   "drag",
			Duration: "40ms",
			X:        "58%", Y: "80%",
			X2: "58%", Y2: "25%",
		}
		if err := runDrag(step, ctx); err != nil {
			t.Fatalf("%dx%d: drag: %v", sz.w, sz.h, err)
		}
		if len(mt.presses) != 1 || len(mt.releases) != 1 {
			t.Fatalf("%dx%d: drag recorded %d presses / %d releases, want one each",
				sz.w, sz.h, len(mt.presses), len(mt.releases))
		}
		first := mt.presses[0]
		last := mt.releases[len(mt.releases)-1]
		// The lane is 58% across and the gesture starts four fifths down and ends a
		// quarter of the way up, within a pixel of rounding, at every size.
		if fx, fy := float64(first.x)/float64(sz.w), float64(first.y)/float64(sz.h); fx < 0.55 || fx > 0.61 || fy < 0.77 || fy > 0.83 {
			t.Errorf("%dx%d: start at (%d,%d) = (%.3f, %.3f) of the frame, want (~0.58, ~0.80)",
				sz.w, sz.h, first.x, first.y, fx, fy)
		}
		if lx, ly := float64(last.x)/float64(sz.w), float64(last.y)/float64(sz.h); lx < 0.55 || lx > 0.61 || ly < 0.22 || ly > 0.28 {
			t.Errorf("%dx%d: end at (%d,%d) = (%.3f, %.3f) of the frame, want (~0.58, ~0.25)",
				sz.w, sz.h, last.x, last.y, lx, ly)
		}
	}
}
