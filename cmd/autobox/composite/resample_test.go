package composite

import (
	"bytes"
	"image"
	"image/color"
	"testing"
)

// solid builds a w x h opaque image where pixel (x,y) = f(x,y).
func solid(w, h int, f func(x, y int) color.RGBA) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := f(x, y)
			i := im.PixOffset(x, y)
			im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = c.R, c.G, c.B, c.A
		}
	}
	return im
}

func TestToRGBAPaletteRoundTrip(t *testing.T) {
	// A palette image whose palette entries are RGBA values: the ONLY safe
	// conversion is via draw (indexing Pix would read palette BYTES, not the
	// pixel colors — the bug ToRGBA exists to prevent).
	pal := color.Palette{
		color.RGBA{0x20, 0x20, 0x20, 0xFF},
		color.RGBA{0xE0, 0x40, 0x40, 0xFF},
		color.NRGBA{0x10, 0x80, 0x40, 0xFF},
	}
	p := image.NewPaletted(image.Rect(0, 0, 3, 2), pal)
	p.SetColorIndex(0, 0, 0)
	p.SetColorIndex(1, 0, 1)
	p.SetColorIndex(2, 0, 2)
	p.SetColorIndex(0, 1, 1) // exercise the row/stride mapping
	got := ToRGBA(p)
	if got == nil {
		t.Fatal("ToRGBA returned nil")
	}
	if b := got.Bounds(); b != (image.Rectangle{Max: image.Point{3, 2}}) {
		t.Fatalf("bounds rebasing: got %v", b)
	}
	for _, tc := range []struct {
		x, y int
		want color.RGBA
	}{
		{0, 0, color.RGBA{0x20, 0x20, 0x20, 0xFF}},
		{1, 0, color.RGBA{0xE0, 0x40, 0x40, 0xFF}},
		{2, 0, color.RGBA{0x10, 0x80, 0x40, 0xFF}}, // NRGBA at a=255 == RGBA
		{0, 1, color.RGBA{0xE0, 0x40, 0x40, 0xFF}},
	} {
		if c := got.RGBAAt(tc.x, tc.y); c != tc.want {
			t.Errorf("pixel (%d,%d): got %+v want %+v", tc.x, tc.y, c, tc.want)
		}
	}
}

func TestToRGBANRGBARoundTrip(t *testing.T) {
	n := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	n.SetNRGBA(0, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
	n.SetNRGBA(1, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
	got := ToRGBA(n)
	if c := got.RGBAAt(0, 0); c != (color.RGBA{10, 20, 30, 255}) {
		t.Errorf("opaque NRGBA (0,0): got %+v", c)
	}
	if c := got.RGBAAt(1, 0); c != (color.RGBA{200, 100, 50, 255}) {
		t.Errorf("opaque NRGBA (1,0): got %+v", c)
	}
	// A semi-transparent NRGBA keeps its alpha (RGB is allowed to be lossy
	// through the premultiply round-trip; the A channel must not move).
	s := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	s.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 128})
	gs := ToRGBA(s)
	if a := gs.RGBAAt(0, 0).A; a != 128 {
		t.Errorf("semi-transparent alpha kept: got A=%d want 128", a)
	}
}

func TestToRGBAIdempotentAndNil(t *testing.T) {
	if ToRGBA(nil) != nil {
		t.Error("ToRGBA(nil) must be nil")
	}
	src := solid(4, 3, func(x, y int) color.RGBA { return color.RGBA{byte(x * 7), byte(y * 9), 0x40, 0xFF} })
	once := ToRGBA(src)
	twice := ToRGBA(once)
	if !bytes.Equal(once.Pix, twice.Pix) {
		t.Error("ToRGBA of an RGBA image must be a byte-exact copy (idempotent)")
	}
}

func TestScaleDeterminism(t *testing.T) {
	src := solid(23, 17, func(x, y int) color.RGBA {
		return color.RGBA{byte(x*11 + y), byte(x + y*13), byte(x * y % 256), 0xFF}
	})
	for _, a := range []Algorithm{"", AlgoCatmullRom, AlgoBiLinear, AlgoApproxBiLinear, AlgoNearest} {
		g1, err := Scale(src, 61, 11, a)
		if err != nil {
			t.Fatalf("Scale(%q): %v", a, err)
		}
		g2, err := Scale(src, 61, 11, a)
		if err != nil {
			t.Fatalf("Scale(%q) second call: %v", a, err)
		}
		if !bytes.Equal(g1.Pix, g2.Pix) {
			t.Errorf("algorithm %q: two calls on the same input differ", a)
		}
		if b := g1.Bounds(); b.Dx() != 61 || b.Dy() != 11 {
			t.Errorf("algorithm %q: got bounds %v want 61x11", a, b)
		}
	}
}

func TestScaleIdentityFastPathByteExact(t *testing.T) {
	src := solid(64, 64, func(x, y int) color.RGBA {
		return color.RGBA{byte(x), byte(y), byte(x ^ y), byte(0xC0 + x%64)} // alpha varies: must survive exactly
	})
	if !IsIdentity(src, 64, 64) {
		t.Fatal("IsIdentity(64,64) false on a 64x64 image")
	}
	if IsIdentity(src, 63, 64) {
		t.Fatal("IsIdentity true on a mismatched size")
	}
	if IsIdentity(nil, 0, 0) {
		t.Fatal("IsIdentity(nil) must be false")
	}
	dst := image.NewRGBA(image.Rect(0, 0, 64, 64))
	copyInto(dst, src, image.Point{}, image.Rectangle{})
	if !bytes.Equal(dst.Pix, src.Pix) {
		t.Error("identity copy path is not byte-exact (alpha must be preserved verbatim)")
	}
}

func TestScaleGuardsRefuseBeforeAllocating(t *testing.T) {
	src := solid(8, 8, func(x, y int) color.RGBA { return color.RGBA{1, 2, 3, 255} })
	cases := []struct {
		name string
		w, h int
		a    Algorithm
	}{
		{"zero width", 0, 10, ""},
		{"negative height", 10, -1, ""},
		{"dim beyond INT16_MAX guard", maxScaleDim + 1, 10, ""},
		{"area beyond guard", 8192, 8193, ""}, // one row over the 8192^2 area cap
		{"unknown algorithm", 10, 10, "box"},  // D6: there is no box scaler
	}
	for _, c := range cases {
		_, err := Scale(src, c.w, c.h, c.a)
		if err == nil {
			t.Errorf("%s: expected refusal, got success", c.name)
		}
	}
	// exactly AT the guards must SUCCEED (the caps refuse what EXCEEDS them);
	// a 32767x1 strip hits the dimension cap without a huge allocation, and
	// nearest keeps it fast.
	if _, err := Scale(src, maxScaleDim, 1, AlgoNearest); err != nil {
		t.Errorf("at-dim-cap target refused: %v", err)
	}
	if _, err := Scale(nil, 10, 10, ""); err == nil {
		t.Error("nil src must be refused")
	}
	if _, err := Scale(src, 10, 10, "box"); err == nil {
		t.Error("algorithm \"box\" must be refused (D6: x/image/draw has no box scaler)")
	}
}
