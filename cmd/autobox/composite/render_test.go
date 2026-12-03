package composite

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"autobox/assets"
	"autobox/board"
)

// ---------- helpers (test-only) ----------

// mustAsset decodes an embedded asset into a dense RGBA via ToRGBA — the
// same normalisation the runtime pipeline performs (row 9 note in pin.go).
func mustAsset(t *testing.T, name string) *board.PinImage {
	t.Helper()
	f, err := assets.Open(name)
	if err != nil {
		t.Fatalf("assets.Open(%q): %v", name, err)
	}
	defer f.Close()
	im, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode %q: %v", name, err)
	}
	rgba := ToRGBA(im)
	return &board.PinImage{RGBA: rgba, W: rgba.Bounds().Dx(), H: rgba.Bounds().Dy(), Origin: "embed:" + name}
}

// mustPin resolves a pin at captureW (fit engine_scale unless set otherwise).
func mustPin(t *testing.T, id string, src *board.PinImage, at image.Point, captureW, z int) *board.Pin {
	t.Helper()
	p, err := board.NewPin(id, src, board.PinOpts{At: at, ZOrder: z})
	if err != nil {
		t.Fatalf("NewPin(%q): %v", id, err)
	}
	if err := p.ResolveRender(captureW); err != nil {
		t.Fatalf("ResolveRender(%q): %v", id, err)
	}
	return p
}

func flatBG() board.Background {
	return board.Background{Mode: "flat", Color: color.RGBA{R: 0x20, G: 0x20, B: 0x20}}
}

// solidPin makes an opaque w x h pin of one color (z-order / clipping tests
// want known flat colors, not artwork).
func solidPin(t *testing.T, id string, w, h int, c color.RGBA, at image.Point, z, captureW int) *board.Pin {
	t.Helper()
	im := solid(w, h, func(x, y int) color.RGBA { return c })
	pi := &board.PinImage{RGBA: im, W: w, H: h, Origin: "test"}
	p, err := board.NewPin(id, pi, board.PinOpts{At: at, Fit: "none", ZOrder: z})
	if err != nil {
		t.Fatalf("NewPin(%q): %v", id, err)
	}
	if err := p.ResolveRender(captureW); err != nil {
		t.Fatalf("ResolveRender(%q): %v", id, err)
	}
	return p
}

func newBoard(t *testing.T, w, h, captureW int, pins ...*board.Pin) *board.Board {
	t.Helper()
	b := board.New(w, h, captureW, flatBG())
	for _, p := range pins {
		if err := b.Upsert(p); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// ---------- overlay-off invariant (FM4, the S5 gate sentence) ----------

// TestOverlayOffEqualsContent is THE gate assertion of §2.2/FM4: the bytes
// Render produces with a fully-populated overlay in Options are byte-for-
// byte the bytes it produces with the overlay off. It holds because Render
// never reads the overlay fields; RenderOverlay is the only writer of
// telemetry, into the frame copy.
func TestOverlayOffEqualsContent(t *testing.T) {
	plate := mustAsset(t, "imgs/shopee_plate_372.png")
	crop := mustAsset(t, "imgs/save_december_crop.png")
	cropPin, err := board.NewPin("crop", crop, board.PinOpts{At: image.Point{61, 220}, ScaleRefW: 682, ZOrder: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := cropPin.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	b := newBoard(t, 372, 800, 372, mustPin(t, "plate", plate, image.Point{0, 0}, 372, 0), cropPin)

	off := image.NewRGBA(image.Rect(0, 0, 372, 800))
	if err := Render(off, b, Options{}); err != nil {
		t.Fatal(err)
	}
	on := image.NewRGBA(image.Rect(0, 0, 372, 800))
	full := Options{
		Grid: 50,
		Overlay: OverlayOpts{
			Events:    []board.Event{{Seq: 3, Kind: "click", Client: []int{70, 230}}, {Seq: 4, Kind: "drag", Client: []int{200, 400}}},
			LastKey:   "Return",
			Crosshair: true,
			Labels:    true,
		},
	}
	if err := Render(on, b, full); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(off.Pix, on.Pix) {
		t.Fatal("Render with overlay options on differs from overlay off — the -overlay off invariant is broken")
	}
	// And RenderOverlay on a COPY does change bytes (the overlay really
	// draws — the equality above is not vacuous).
	frame := image.NewRGBA(image.Rect(0, 0, 372, 800))
	copy(frame.Pix, on.Pix)
	if err := RenderOverlay(frame, b, full); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(frame.Pix, on.Pix) {
		t.Fatal("RenderOverlay with a full OverlayOpts drew nothing")
	}
	// Zero overlay leaves the frame untouched (the "-overlay off" path).
	quiet := image.NewRGBA(image.Rect(0, 0, 372, 800))
	if err := Render(quiet, b, Options{}); err != nil {
		t.Fatal(err)
	}
	before := append([]byte(nil), quiet.Pix...)
	if err := RenderOverlay(quiet, b, Options{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, quiet.Pix) {
		t.Fatal("empty overlay modified the frame")
	}
}

// ---------- alpha (FM16) ----------

// alpha50Fixture is the synthetic 50 %-alpha fixture: opaque white would be
// (255,255,255,255); this is white at a=128.
func alpha50Fixture(w, h int) *image.RGBA {
	return solid(w, h, func(x, y int) color.RGBA { return color.RGBA{0xFF, 0xFF, 0xFF, 128} })
}

// TestAlphaOverPredictedValue proves the composited number, not just "looks
// right". The arithmetic (overPixels, aD=255, TRUNCATION):
//
//	outA = 128 + 255*(255-128)/255 = 128 + 127 = 255
//	outC = (255*128*255 + 32*255*127) / (255*255)
//	     = (255*(32640 + 4064)) / 65025 = 36704/255 = 143 (truncated, 143.94)
//
// so 50 %-alpha white over flat 0x202020 is EXACTLY (143,143,143,255).
func TestAlphaOverPredictedValue(t *testing.T) {
	im := alpha50Fixture(16, 16)
	pi := &board.PinImage{RGBA: im, W: 16, H: 16, Origin: "test"}
	p, err := board.NewPin("a50", pi, board.PinOpts{At: image.Point{4, 4}, Fit: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ResolveRender(0); err != nil {
		t.Fatal(err)
	}
	b := newBoard(t, 32, 32, 32, p)
	dst := image.NewRGBA(image.Rect(0, 0, 32, 32))
	if err := Render(dst, b, Options{Alpha: AlphaOver}); err != nil {
		t.Fatal(err)
	}
	want := color.RGBA{143, 143, 143, 255}
	if got := dst.RGBAAt(8, 8); got != want {
		t.Fatalf("over: got %+v want %+v (36704/255 = 143)", got, want)
	}
	// The background next to the pin is untouched flat.
	if got := dst.RGBAAt(0, 0); got != (color.RGBA{0x20, 0x20, 0x20, 255}) {
		t.Fatalf("background: got %+v", got)
	}
	// src mode: raw source bytes replace the background, alpha included.
	dst2 := image.NewRGBA(image.Rect(0, 0, 32, 32))
	if err := Render(dst2, b, Options{Alpha: AlphaSrc}); err != nil {
		t.Fatal(err)
	}
	if got := dst2.RGBAAt(8, 8); got != (color.RGBA{255, 255, 255, 128}) {
		t.Fatalf("src: got %+v want {255 255 255 128}", got)
	}
	// And over != src on this fixture (they only agree when a==255).
	if bytes.Equal(dst.Pix, dst2.Pix) {
		t.Fatal("over and src produced identical bytes on an alpha pin")
	}
}

// TestOpaqueIdenticalUnderBothModes is the FM16 proof: an OPAQUE source is
// identical under over and src — over with aS==255 is literally a copy in
// overPixels — so any observed mode difference in the field is alpha, never
// a rendering bug. Uses the embedded plate at 1:1 AND a scaled sprite.
func TestOpaqueIdenticalUnderBothModes(t *testing.T) {
	plate := mustAsset(t, "imgs/shopee_plate_372.png")
	if plate.HasAlpha() {
		t.Skip("embedded plate unexpectedly has alpha; FM16 proof needs an opaque asset")
	}
	for _, tc := range []struct {
		id   string
		w, h int
	}{{"plate_1to1", 372, 767}, {"plate_scaled", 186, 384}} {
		t.Run(tc.id, func(t *testing.T) {
			p, err := board.NewPin(tc.id, plate, board.PinOpts{At: image.Point{0, 0}, Fit: "exact", Width: tc.w})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.ResolveRender(0); err != nil {
				t.Fatal(err)
			}
			b := newBoard(t, 372, 800, 372, p)
			a := image.NewRGBA(image.Rect(0, 0, 372, 800))
			s := image.NewRGBA(image.Rect(0, 0, 372, 800))
			if err := Render(a, b, Options{Alpha: AlphaOver}); err != nil {
				t.Fatal(err)
			}
			if err := Render(s, b, Options{Alpha: AlphaSrc}); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a.Pix, s.Pix) {
				t.Fatal("opaque pin differs between over and src — impossible unless the blend is wrong")
			}
		})
	}
}

// ---------- z-order, visibility, clipping ----------

func TestZOrderPaintsBottomFirst(t *testing.T) {
	red := solidPin(t, "red", 20, 20, color.RGBA{0xFF, 0, 0, 0xFF}, image.Point{10, 10}, 1, 0)
	blue := solidPin(t, "blue", 20, 20, color.RGBA{0, 0, 0xFF, 0xFF}, image.Point{20, 20}, 2, 0)
	// Overlap at [30,30): higher ZOrder (blue) is painted LAST => on top.
	b := newBoard(t, 64, 64, 64, red, blue)
	dst := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Render(dst, b, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := dst.RGBAAt(25, 25); got != (color.RGBA{0, 0, 0xFF, 0xFF}) {
		t.Fatalf("overlap pixel %+v: higher ZOrder must win", got)
	}
	// Reverse the ZOrder: red on top (and definition order UNCHANGED — the
	// board list order is only the tie-break).
	red2 := solidPin(t, "red", 20, 20, color.RGBA{0xFF, 0, 0, 0xFF}, image.Point{10, 10}, 3, 0)
	b2 := newBoard(t, 64, 64, 64, red2, blue)
	dst2 := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Render(dst2, b2, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := dst2.RGBAAt(25, 25); got != (color.RGBA{0xFF, 0, 0, 0xFF}) {
		t.Fatalf("overlap pixel %+v: red now has the higher ZOrder", got)
	}
	// TIE in ZOrder: later DEFINITION paints on top (mirror of hittest.go).
	tieA := solidPin(t, "a", 20, 20, color.RGBA{0xFF, 0, 0, 0xFF}, image.Point{10, 10}, 5, 0)
	tieB := solidPin(t, "b", 20, 20, color.RGBA{0, 0xFF, 0, 0xFF}, image.Point{20, 20}, 5, 0)
	bt := newBoard(t, 64, 64, 64, tieA, tieB)
	dstt := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Render(dstt, bt, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := dstt.RGBAAt(25, 25); got != (color.RGBA{0, 0xFF, 0, 0xFF}) {
		t.Fatalf("tie-break: got %+v want green (later definition)", got)
	}
}

func TestVisibleFalseSkipped(t *testing.T) {
	hidden := solidPin(t, "hidden", 20, 20, color.RGBA{0xFF, 0, 0, 0xFF}, image.Point{5, 5}, 1, 0)
	b := newBoard(t, 32, 32, 32, hidden)
	if err := b.SetVisible("hidden", false); err != nil {
		t.Fatal(err)
	}
	dst := image.NewRGBA(image.Rect(0, 0, 32, 32))
	if err := Render(dst, b, Options{}); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			if got := dst.RGBAAt(x, y); got != (color.RGBA{0x20, 0x20, 0x20, 255}) {
				t.Fatalf("(%d,%d) = %+v: an invisible pin painted", x, y, got)
			}
		}
	}
	// With Render reading Visible, re-showing paints it again.
	if err := b.SetVisible("hidden", true); err != nil {
		t.Fatal(err)
	}
	if err := Render(dst, b, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := dst.RGBAAt(10, 10); got != (color.RGBA{0xFF, 0, 0, 0xFF}) {
		t.Fatalf("after SetVisible(true): %+v", got)
	}
}

func TestClippedPinDoesNotCorruptNeighbours(t *testing.T) {
	// A pin hanging off every edge at once cannot exist; use three: left,
	// right, bottom. The reference is the SAME board with the clipped pins
	// removed — every pixel outside the (clipped) pin footprints must be
	// identical, i.e. the off-board part of the blit wrapped nowhere.
	full := solidPin(t, "full", 20, 20, color.RGBA{0, 0xFF, 0, 0xFF}, image.Point{30, 30}, 0, 0)
	left := solidPin(t, "left", 20, 20, color.RGBA{0xFF, 0, 0, 0xFF}, image.Point{-12, 30}, 1, 0)
	right := solidPin(t, "right", 20, 20, color.RGBA{0xFF, 0, 0, 0xFF}, image.Point{92, 55}, 1, 0)
	bottom := solidPin(t, "bottom", 20, 20, color.RGBA{0x00, 0x00, 0xFF, 0xFF}, image.Point{40, 92}, 1, 0)

	bRef := newBoard(t, 100, 100, 100, full)
	ref := image.NewRGBA(image.Rect(0, 0, 100, 100))
	if err := Render(ref, bRef, Options{}); err != nil {
		t.Fatal(err)
	}

	b := newBoard(t, 100, 100, 100, full, left, right, bottom)
	got := image.NewRGBA(image.Rect(0, 0, 100, 100))
	if err := Render(got, b, Options{}); err != nil {
		t.Fatal(err)
	}
	// The clipped pins DID paint their on-board parts:
	if c := got.RGBAAt(0, 35); c != (color.RGBA{0xFF, 0, 0, 0xFF}) {
		t.Errorf("left-clipped pin did not paint at the board edge: %+v", c)
	}
	if c := got.RGBAAt(99, 60); c != (color.RGBA{0xFF, 0, 0, 0xFF}) {
		t.Errorf("right-clipped pin did not paint at the board edge: %+v", c)
	}
	if c := got.RGBAAt(50, 99); c != (color.RGBA{0x00, 0x00, 0xFF, 0xFF}) {
		t.Errorf("bottom-clipped pin did not paint at the board edge: %+v", c)
	}
	// And a pixel OUTSIDE all footprints equals the reference (the row-11
	// "must not corrupt the buffer" rule: no wrapped writes).
	for _, p := range []image.Point{{5, 5}, {95, 5}, {5, 95}, {60, 60}, {25, 25}} {
		if got.RGBAAt(p.X, p.Y) != ref.RGBAAt(p.X, p.Y) {
			t.Errorf("pixel %v corrupted by a clipped pin: got %+v want %+v", p, got.RGBAAt(p.X, p.Y), ref.RGBAAt(p.X, p.Y))
		}
	}
}

// ---------- RenderRows (dirty-rect repaint identity) ----------

// TestRenderRowsEqualsFullRenderOnThoseRows is the gate-named test: for
// several bands and a scene with noise background + overlapping pins, the
// band painted by RenderRows is byte-identical to the same band of a full
// Render, and the rest of dst stays untouched.
func TestRenderRowsEqualsFullRenderOnThoseRows(t *testing.T) {
	plate := mustAsset(t, "imgs/shopee_plate_372.png")
	crop := mustAsset(t, "imgs/save_december_crop.png")
	cropPin := mustPin(t, "crop", crop, image.Point{100, 150}, 372, 2)
	// cropPin via mustPin uses default ScaleRefW=natural; redo with 682:
	cropPin2, err := board.NewPin("crop682", crop, board.PinOpts{At: image.Point{40, 300}, ScaleRefW: 682, ZOrder: 3})
	if err != nil {
		t.Fatal(err)
	}
	if err := cropPin2.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	overlay := solidPin(t, "ov", 60, 40, color.RGBA{0xE0, 0x40, 0x40, 0xFF}, image.Point{300, 120}, 1, 0)
	b := newBoard(t, 372, 800, 372, mustPin(t, "plate", plate, image.Point{0, 0}, 372, 0), cropPin, cropPin2, overlay)
	b.BG = board.Background{Mode: "noise", Color: color.RGBA{R: 0x20, G: 0x20, B: 0x20}, Seed: 5}

	full := image.NewRGBA(image.Rect(0, 0, 372, 800))
	if err := Render(full, b, Options{}); err != nil {
		t.Fatal(err)
	}
	bands := []image.Rectangle{
		{Min: image.Point{0, 0}, Max: image.Point{372, 1}},     // first row
		{Min: image.Point{0, 140}, Max: image.Point{372, 260}}, // across the plate
		{Min: image.Point{0, 295}, Max: image.Point{372, 320}}, // across the scaled crop
		{Min: image.Point{0, 700}, Max: image.Point{372, 800}}, // bottom, incl. clipped plate rows
	}
	for _, band := range bands {
		part := image.NewRGBA(image.Rect(0, 0, 372, 800))
		sentinel := color.RGBA{0xAA, 0xAA, 0xAA, 0xFF}
		for y := 0; y < 800; y++ {
			for x := 0; x < 372; x++ {
				i := part.PixOffset(x, y)
				part.Pix[i], part.Pix[i+1], part.Pix[i+2], part.Pix[i+3] = 0xAA, 0xAA, 0xAA, 0xFF
			}
		}
		if err := RenderRows(part, b, Options{}, band); err != nil {
			t.Fatalf("band %v: %v", band, err)
		}
		for y := band.Min.Y; y < band.Max.Y; y++ {
			fr := full.Pix[y*full.Stride : y*full.Stride+372*4]
			pr := part.Pix[y*part.Stride : y*part.Stride+372*4]
			if !bytes.Equal(fr, pr) {
				t.Fatalf("band %v row %d differs from full render", band, y)
			}
		}
		// untouched rows still sentinel (band-local writes only)
		if band.Min.Y > 0 {
			y := band.Min.Y - 1
			i := part.PixOffset(10, y)
			c := color.RGBA{part.Pix[i], part.Pix[i+1], part.Pix[i+2], part.Pix[i+3]}
			if c != sentinel {
				t.Fatalf("band %v wrote above its top edge (row %d = %v)", band, y, c)
			}
		}
		if band.Max.Y < 800 {
			y := band.Max.Y
			i := part.PixOffset(10, y)
			c := color.RGBA{part.Pix[i], part.Pix[i+1], part.Pix[i+2], part.Pix[i+3]}
			if c != sentinel {
				t.Fatalf("band %v wrote below its bottom edge (row %d = %v)", band, y, c)
			}
		}
	}
}

// ---------- resampler set (D6) ----------

func TestNearestDiffersFromCatmullRomOnCrop(t *testing.T) {
	crop := mustAsset(t, "imgs/save_december_crop.png")
	render := func(a Algorithm) []byte {
		p, err := board.NewPin("crop", crop, board.PinOpts{At: image.Point{100, 100}, ScaleRefW: 682})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.ResolveRender(372); err != nil {
			t.Fatal(err)
		}
		if p.RenderW != 61 || p.RenderH != 11 {
			t.Fatalf("headline §4.1 case broken: render is %dx%d, want 61x11", p.RenderW, p.RenderH)
		}
		b := newBoard(t, 372, 200, 372, p)
		dst := image.NewRGBA(image.Rect(0, 0, 372, 200))
		if err := Render(dst, b, Options{Algorithm: a}); err != nil {
			t.Fatal(err)
		}
		return dst.Pix
	}
	crm := render(AlgoCatmullRom)
	nrs := render(AlgoNearest)
	if bytes.Equal(crm, nrs) {
		t.Fatal("nearest and catmullrom produced identical bytes on the 61px crop — the algorithm field is ignored (D6 requires four DISTINCT scalers)")
	}
	// The test documents D6: the fixture's resampler is NOT zen-cap's
	// areaScale, and WHICH of the four "looks like the device" is the
	// caller's (spec `overlay.resample`) — deliberately NOT asserted here.
}

// ---------- determinism ----------

func TestRenderDeterminismWholePlate(t *testing.T) {
	plate := mustAsset(t, "imgs/shopee_plate_372.png")
	build := func() *board.Board {
		return newBoard(t, 372, 800, 372, mustPin(t, "plate", plate, image.Point{0, 0}, 372, 0))
	}
	a := image.NewRGBA(image.Rect(0, 0, 372, 800))
	bb := image.NewRGBA(image.Rect(0, 0, 372, 800))
	if err := Render(a, build(), Options{}); err != nil {
		t.Fatal(err)
	}
	if err := Render(bb, build(), Options{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Pix, bb.Pix) {
		t.Fatal("the same 372x800 plate board rendered twice produced different bytes")
	}
}

// ---------- error paths ----------

func TestRenderErrors(t *testing.T) {
	b := newBoard(t, 40, 40, 40)
	if err := Render(nil, b, Options{}); err == nil {
		t.Error("nil dst must error")
	}
	if err := Render(image.NewRGBA(image.Rect(0, 0, 41, 40)), b, Options{}); err == nil {
		t.Error("dst size mismatch must error")
	}
	if err := Render(image.NewRGBA(image.Rect(1, 0, 41, 40)), b, Options{}); err == nil {
		t.Error("dst origin != (0,0) must error")
	}
	if err := Render(nil, nil, Options{}); err == nil {
		t.Error("nil board must error")
	}
	// An unresolved pin (RenderW==0) is a loud error, not a silent no-op.
	p, err := board.NewPin("unresolved", &board.PinImage{RGBA: solid(4, 4, func(x, y int) color.RGBA { return color.RGBA{1, 2, 3, 255} }), W: 4, H: 4}, board.PinOpts{})
	if err != nil {
		t.Fatal(err)
	}
	bu := newBoard(t, 40, 40, 40, p)
	if err := Render(image.NewRGBA(image.Rect(0, 0, 40, 40)), bu, Options{}); err == nil {
		t.Error("unresolved pin must error, not vanish")
	} else if !bytes.Contains([]byte(err.Error()), []byte("ResolveRender")) {
		t.Errorf("error should name ResolveRender: %v", err)
	}
	// Bad alpha / bad algorithm names.
	ba := newBoard(t, 40, 40, 40)
	if err := Render(image.NewRGBA(image.Rect(0, 0, 40, 40)), ba, Options{Alpha: "multiply"}); err == nil {
		t.Error("unknown alpha mode must error")
	}
	if err := Render(image.NewRGBA(image.Rect(0, 0, 40, 40)), ba, Options{Algorithm: "box"}); err == nil {
		t.Error("unknown algorithm must error (D6)")
	}
	// Background mode error propagates.
	bb := board.New(10, 10, 10, board.Background{Mode: "plasma"})
	if err := Render(image.NewRGBA(image.Rect(0, 0, 10, 10)), bb, Options{}); err == nil {
		t.Error("bad board background mode must error")
	}
}

// TestIdentityPinIsTemplateBytes asserts the identity fast path end-to-end:
// a 1:1 pin's pixels in the rendered board are EXACTLY the asset's pixels
// (no resampler touched them) — the property plate_372.golden.png locks.
func TestIdentityPinIsTemplateBytes(t *testing.T) {
	plate := mustAsset(t, "imgs/shopee_plate_372.png")
	p := mustPin(t, "plate", plate, image.Point{0, 0}, 372, 0)
	if !IsIdentity(p.Src.RGBA, p.RenderW, p.RenderH) {
		t.Fatalf("plate at capture_w 372 must be identity, got %dx%d", p.RenderW, p.RenderH)
	}
	b := newBoard(t, 372, 800, 372, p)
	dst := image.NewRGBA(image.Rect(0, 0, 372, 800))
	if err := Render(dst, b, Options{}); err != nil {
		t.Fatal(err)
	}
	// Compare a scatter of pixels across the whole plate (opaque asset: over
	// == copy).
	for y := 0; y < plate.H; y += 37 {
		for x := 0; x < plate.W; x += 41 {
			if dst.RGBAAt(x, y) != plate.RGBA.RGBAAt(x, y) {
				t.Fatalf("(%d,%d): rendered %+v != template %+v", x, y, dst.RGBAAt(x, y), plate.RGBA.RGBAAt(x, y))
			}
		}
	}
}

// TestGridIsOverlayOnly: Render ignores Options.Grid; RenderOverlay draws it.
func TestGridIsOverlayOnly(t *testing.T) {
	b := newBoard(t, 64, 64, 64)
	dst := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Render(dst, b, Options{Grid: 16}); err != nil {
		t.Fatal(err)
	}
	if c := dst.RGBAAt(16, 5); c != (color.RGBA{0x20, 0x20, 0x20, 255}) {
		t.Fatalf("grid leaked into the content layer at (16,5): %+v", c)
	}
	if err := RenderOverlay(dst, b, Options{Grid: 16}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []image.Point{{16, 5}, {5, 32}, {48, 63}} {
		if c := dst.RGBAAt(p.X, p.Y); c != (color.RGBA{0x40, 0x40, 0x40, 0xFF}) {
			t.Fatalf("grid line missing at %v: %+v", p, c)
		}
	}
	// A cell INTERIOR stays background:
	if c := dst.RGBAAt(10, 10); c != (color.RGBA{0x20, 0x20, 0x20, 255}) {
		t.Fatalf("grid painted a cell interior: %+v", c)
	}
}

// TestOverlayEventsCrosshairLabels drives every overlay knob once and
// checks the specific pixels each one owns.
func TestOverlayEventsCrosshairLabels(t *testing.T) {
	b := newBoard(t, 64, 64, 64)
	dst := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Render(dst, b, Options{}); err != nil {
		t.Fatal(err)
	}
	o := Options{Overlay: OverlayOpts{
		Events:    []board.Event{{Seq: 1, Kind: "click", Client: []int{20, 20}}, {Seq: 2, Kind: "drag", Client: []int{40, 40}}},
		LastKey:   "a",
		Crosshair: true,
		Labels:    true,
	}}
	if err := RenderOverlay(dst, b, o); err != nil {
		t.Fatal(err)
	}
	red := color.RGBA{0xE0, 0x40, 0x40, 0xFF}
	// Event cross arms at the FIRST event:
	if c := dst.RGBAAt(20+6, 20); c != red {
		t.Errorf("event cross arm at (26,20): %+v", c)
	}
	// Crosshair at the LAST event spans the board:
	if c := dst.RGBAAt(0, 40); c != red {
		t.Errorf("crosshair row: %+v", c)
	}
	if c := dst.RGBAAt(40, 0); c != red {
		t.Errorf("crosshair col: %+v", c)
	}
	// Label text ("1:click" at (28,14)) is WHITE ink next to the first cross.
	if !anyPixel(dst, image.Rect(28, 14, 28+7*6, 14+13), color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}) {
		t.Error("no white label ink in the label box")
	}
	// LastKey marker top-left: gold ink of "key=a" at (2,2).
	if !anyPixel(dst, image.Rect(2, 2, 2+7*5, 2+13), color.RGBA{0xFF, 0xD7, 0x40, 0xFF}) {
		t.Error("no LastKey ink at the top-left marker box")
	}
}

// TestRenderOverlayBoundsValidation mirrors Render's.
func TestRenderOverlayBoundsValidation(t *testing.T) {
	b := newBoard(t, 10, 10, 10)
	if err := RenderOverlay(nil, b, Options{}); err == nil {
		t.Error("nil dst must error")
	}
	if err := RenderOverlay(image.NewRGBA(image.Rect(0, 0, 9, 10)), b, Options{}); err == nil {
		t.Error("size mismatch must error")
	}
	if err := RenderOverlay(image.NewRGBA(image.Rect(0, 0, 10, 10)), nil, Options{}); err == nil {
		t.Error("nil board must error")
	}
}

// quick sanity that helpers agree with the plan's headline numbers.
func TestHeadlineScaleNumbers(t *testing.T) {
	crop := mustAsset(t, "imgs/save_december_crop.png")
	if crop.W != 112 || crop.H != 20 {
		t.Fatalf("embedded crop changed: %dx%d", crop.W, crop.H)
	}
	p := mustPin2(t, crop, 682)
	if p.RenderW != 61 || p.RenderH != 11 {
		t.Fatalf("§4.1 headline: got %dx%d want 61x11", p.RenderW, p.RenderH)
	}
	if got := p.EngineScale(372); got == 0 {
		t.Fatal("zero engine scale")
	}
}

func mustPin2(t *testing.T, src *board.PinImage, scaleRef int) *board.Pin {
	t.Helper()
	p, err := board.NewPin("c", src, board.PinOpts{ScaleRefW: scaleRef})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	return p
}

// anyPixel reports whether the region contains an exact pixel of color c.
func anyPixel(im *image.RGBA, r image.Rectangle, c color.RGBA) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if im.RGBAAt(x, y) == c {
				return true
			}
		}
	}
	return false
}
