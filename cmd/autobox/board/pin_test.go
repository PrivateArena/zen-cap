package board

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

func rgba(r, g, b, a uint8) color.RGBA { return color.RGBA{R: r, G: g, B: b, A: a} }

// srcN makes a PinImage of the given size with an opaque RGBA of matching
// bounds (contents irrelevant to these tests except in HasAlpha).
func srcN(w, h int) *PinImage {
	return &PinImage{RGBA: image.NewRGBA(image.Rect(0, 0, w, h)), W: w, H: h, Origin: "test"}
}

func boolPtr(v bool) *bool { return &v }

// The row-4 acceptance case, verbatim: the 112-px crop at capture_w 372 with
// scale_ref 682 must render 61 px wide (round(112*372/682) = 61, §4.1).
func TestNewPinEngineScale112CropAt372Is61(t *testing.T) {
	p, err := NewPin("december_crop", srcN(112, 20), PinOpts{ScaleRefW: 682, At: image.Pt(0, 40)})
	if err != nil {
		t.Fatalf("NewPin: %v", err)
	}
	if p.Fit != FitEngineScale {
		t.Errorf("default fit = %q, want engine_scale", p.Fit)
	}
	if p.ScaleRefW != 682 {
		t.Errorf("ScaleRefW = %d, want 682", p.ScaleRefW)
	}
	if err := p.ResolveRender(372); err != nil {
		t.Fatalf("ResolveRender(372): %v", err)
	}
	if p.RenderW != 61 {
		t.Errorf("RenderW = %d, want 61 (112*372/682 = 61.09)", p.RenderW)
	}
	// RenderH from the SAME scale: round(20*372/682) = round(10.909) = 11.
	if p.RenderH != 11 {
		t.Errorf("RenderH = %d, want 11 (20*372/682 = 10.9)", p.RenderH)
	}
	if got := p.RenderScale(); got < 0.54 || got > 0.55 {
		t.Errorf("RenderScale = %v, want ~0.545", got)
	}
	if got := p.EngineScale(372); got < 0.54 || got > 0.55 {
		t.Errorf("EngineScale(372) = %v, want ~0.545", got)
	}
	if cr := p.ClientRect(); cr != (Rect{X: 0, Y: 40, W: 61, H: 11}) {
		t.Errorf("ClientRect = %+v, want {0,40,61,11}", cr)
	}
}

// The whole-frame case: natural 372, scale_ref defaults to natural, capture
// 372 -> 1:1 (§4.1 first bullet).
func TestResolveRenderWholeFrame1to1(t *testing.T) {
	p, err := NewPin("plate_frame", srcN(372, 767), PinOpts{At: image.Pt(0, 40)})
	if err != nil {
		t.Fatalf("NewPin: %v", err)
	}
	if p.ScaleRefW != 372 { // defaulted to natural (§4.2)
		t.Fatalf("ScaleRefW default = %d, want 372", p.ScaleRefW)
	}
	if err := p.ResolveRender(372); err != nil {
		t.Fatalf("ResolveRender: %v", err)
	}
	if p.RenderW != 372 || p.RenderH != 767 {
		t.Errorf("render = %dx%d, want 372x767", p.RenderW, p.RenderH)
	}
}

// Row-4 gate, third clause: a scale outside 0.25..4.0 (the engine's own
// refusal band, pkg/autodsl/consts.go MaxScaleFactor, enforced by checkScale)
// must be an error NAMING
// maxScaleFactor.
func TestResolveRenderOutOfBandNamesMaxScaleFactor(t *testing.T) {
	cases := []struct {
		name               string
		nat, ref, captureW int
	}{
		{"too small", 112, 682, 100},       // f = 100/682 = 0.147 < 0.25
		{"too large", 112, 682, 3000},      // f = 3000/682 = 4.40 > 4.0
		{"exactly under", 1000, 1000, 249}, // 0.249 < 0.25
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewPin("p", srcN(tc.nat, tc.nat), PinOpts{ScaleRefW: tc.ref})
			if err != nil {
				t.Fatalf("NewPin: %v", err)
			}
			err = p.ResolveRender(tc.captureW)
			if err == nil {
				t.Fatalf("ResolveRender(%d) = nil, want out-of-band error", tc.captureW)
			}
			if !strings.Contains(err.Error(), "maxScaleFactor") {
				t.Errorf("error %q must name maxScaleFactor (autodsl/consts.go band)", err)
			}
		})
	}
	// The band edges themselves are ACCEPTED (inclusive, like checkScale):
	// capture_w/scale_ref == 0.25 and 4.0 exactly.
	p, _ := NewPin("edge", srcN(100, 100), PinOpts{ScaleRefW: 100})
	if err := p.ResolveRender(25); err != nil { // f = 0.25, on the band
		t.Errorf("f=0.25 rejected: %v", err)
	}
	if err := p.ResolveRender(400); err != nil { // f = 4.0, on the band
		t.Errorf("f=4.0 rejected: %v", err)
	}
}

func TestResolveRenderNeedsCaptureWidth(t *testing.T) {
	p, _ := NewPin("p", srcN(112, 20), PinOpts{ScaleRefW: 682})
	if err := p.ResolveRender(0); err == nil {
		t.Error("ResolveRender(0) for engine_scale must error, not silently no-op")
	}
	if err := p.ResolveRender(-1); err == nil {
		t.Error("ResolveRender(-1) must error")
	}
}

func TestFits(t *testing.T) {
	t.Run("capture_width", func(t *testing.T) {
		p, err := NewPin("c", srcN(100, 50), PinOpts{Fit: FitCaptureWidth})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.ResolveRender(200); err != nil {
			t.Fatal(err)
		}
		if p.RenderW != 200 || p.RenderH != 100 { // 2x both axes
			t.Errorf("render = %dx%d, want 200x100", p.RenderW, p.RenderH)
		}
	})
	t.Run("exact needs width", func(t *testing.T) {
		if _, err := NewPin("e", srcN(100, 50), PinOpts{Fit: FitExact}); err == nil {
			t.Error("fit:exact with Width 0 must error")
		}
		p, err := NewPin("e", srcN(100, 50), PinOpts{Fit: FitExact, Width: 50})
		if err != nil {
			t.Fatal(err)
		}
		if p.RenderW != 50 || p.RenderH != 25 {
			t.Errorf("render = %dx%d, want 50x25", p.RenderW, p.RenderH)
		}
		// exact is capture-independent: re-resolving must not change it.
		if err := p.ResolveRender(372); err != nil {
			t.Fatal(err)
		}
		if p.RenderW != 50 {
			t.Errorf("exact render changed to %d", p.RenderW)
		}
	})
	t.Run("none", func(t *testing.T) {
		p, err := NewPin("n", srcN(100, 50), PinOpts{Fit: FitNone})
		if err != nil {
			t.Fatal(err)
		}
		if p.RenderW != 100 || p.RenderH != 50 || p.Scale != 1.0 {
			t.Errorf("fit none = %dx%d scale %v, want 100x50 scale 1", p.RenderW, p.RenderH, p.Scale)
		}
		p2, err := NewPin("n2", srcN(100, 50), PinOpts{Fit: FitNone, Scale: 2.0})
		if err != nil {
			t.Fatal(err)
		}
		if p2.RenderW != 200 || p2.RenderH != 100 {
			t.Errorf("fit none scale 2 = %dx%d, want 200x100", p2.RenderW, p2.RenderH)
		}
		if _, err := NewPin("n3", srcN(100, 50), PinOpts{Fit: FitNone, Scale: 5}); err == nil {
			t.Error("fit none scale 5 must hit the maxScaleFactor band error")
		}
	})
	t.Run("unknown fit rejected", func(t *testing.T) {
		if _, err := NewPin("u", srcN(10, 10), PinOpts{Fit: "stretchy"}); err == nil {
			t.Error("unknown fit must error")
		}
	})
}

func TestNewPinValidation(t *testing.T) {
	if _, err := NewPin("", srcN(10, 10), PinOpts{}); err == nil {
		t.Error("empty id must error")
	}
	if _, err := NewPin("p", nil, PinOpts{}); err == nil {
		t.Error("nil src must error")
	}
	if _, err := NewPin("p", &PinImage{W: 0, H: 5}, PinOpts{}); err == nil {
		t.Error("zero-size src must error")
	}
}

func TestVisibleDefaultsTrue(t *testing.T) {
	p, _ := NewPin("p", srcN(10, 10), PinOpts{})
	if !p.Visible {
		t.Error("Visible must default to true")
	}
	p2, _ := NewPin("p", srcN(10, 10), PinOpts{Visible: boolPtr(false)})
	if p2.Visible {
		t.Error("Visible:false must be honoured")
	}
}

// §4.6 rounding rule, asserted through the pin: MapRect truncates, the origin
// is pinned to at, and ExpectedCenter is the centre of the mapped rect.
// Design zone [250,410,120,46] at scale 372/682 (the plan's row-3 example
// numbers) maps to X=trunc(250*0.54545)=136, Y=trunc(410*0.54545)=223,
// W=trunc(120*0.54545)=65, H=trunc(46*0.54545)=25.
func TestPinMapRectAndExpectedCenter(t *testing.T) {
	p, _ := NewPin("z", srcN(500, 500), PinOpts{ScaleRefW: 682, At: image.Pt(10, 40)})
	if err := p.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	z := Zone{ID: "design", Rect: Rect{X: 250, Y: 410, W: 120, H: 46}}
	got := p.ZoneClient(z)
	want := Rect{X: 10 + 136, Y: 40 + 223, W: 65, H: 25}
	if got != want {
		t.Errorf("ZoneClient = %+v, want %+v (truncation, origin pinned to at)", got, want)
	}
	c := p.ExpectedCenter(z)
	// center of {146,263,65,25} = {146+65/2, 263+25/2} = {178, 275}
	if c != (image.Pt(178, 275)) {
		t.Errorf("ExpectedCenter = %v, want (178,275)", c)
	}
}

func TestHasAlpha(t *testing.T) {
	opaque := srcN(4, 4) // image.NewRGBA is zero-filled => alpha 0 everywhere!
	// Fill with opaque pixels so the fixture is honest:
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			opaque.RGBA.SetRGBA(x, y, rgba(1, 2, 3, 255))
		}
	}
	if opaque.HasAlpha() {
		t.Error("fully opaque image reported alpha")
	}
	opaque.RGBA.SetRGBA(2, 1, rgba(9, 9, 9, 254))
	if !opaque.HasAlpha() {
		t.Error("one 254-alpha pixel must report HasAlpha")
	}
	// Non-zero-based bounds must be scanned too.
	shifted := &PinImage{RGBA: image.NewRGBA(image.Rect(3, 3, 5, 5)), W: 2, H: 2}
	shifted.RGBA.SetRGBA(4, 4, rgba(0, 0, 0, 0))
	if !shifted.HasAlpha() {
		t.Error("transparent pixel in shifted bounds missed")
	}
}
