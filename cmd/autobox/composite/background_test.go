package composite

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"autobox/board"
)

// flat202020 is the plan's headline background: the flat panel that once
// fooled the matcher (.scratch/xvfb-lab/README.md finding 1) — and the A=0
// spelling is deliberate: a hex-parsed "202020" arrives with alpha zero, and
// a naive paint writes transparent black instead of grey.
func flat202020() Background {
	return Background{Mode: ModeFlat, Color: color.RGBA{R: 0x20, G: 0x20, B: 0x20}}
}

func TestPaintFlatExact(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 37, 19)) // deliberately not the golden size
	if err := Paint(dst, flat202020()); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 19; y++ {
		for x := 0; x < 37; x++ {
			c := dst.RGBAAt(x, y)
			// EVERY pixel, exactly 0x20/0x20/0x20 with A=255 — no
			// off-by-one, no alpha-zero leak (the A channel is what a
			// PutImage's BGRX byte would silently drop; we assert it here).
			if c != (color.RGBA{0x20, 0x20, 0x20, 0xFF}) {
				t.Fatalf("pixel (%d,%d) = %+v, want {32 32 32 255}", x, y, c)
			}
		}
	}
}

func TestPaintEmptyModeDefaultsToFlat(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if err := Paint(dst, Background{Color: color.RGBA{0x20, 0x20, 0x20, 0x00}}); err != nil {
		t.Fatal(err)
	}
	if c := dst.RGBAAt(3, 3); c != (color.RGBA{0x20, 0x20, 0x20, 0xFF}) {
		t.Fatalf("empty mode: got %+v", c)
	}
}

func TestPaintUnknownMode(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 4, 4))
	if err := Paint(dst, Background{Mode: "plasma"}); err == nil {
		t.Fatal("unknown mode must error")
	}
	if _, err := BackgroundFrom(board.Background{Mode: "plasma"}); err == nil {
		t.Fatal("BackgroundFrom must validate the mode")
	}
	b, err := BackgroundFrom(board.Background{Mode: "noise", Color: color.RGBA{R: 0x20, G: 0x20, B: 0x20}, Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	if b.Mode != "noise" || b.Seed != 7 || b.Amount != 0 {
		t.Fatalf("adapter lost fields: %+v", b)
	}
}

func TestPaintNilDst(t *testing.T) {
	if err := Paint(nil, flat202020()); err == nil {
		t.Fatal("Paint(nil dst) must error")
	}
}

func TestNoiseDeterministicPerSeed(t *testing.T) {
	a := newNoise(42, 16)
	b := newNoise(42, 16)
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("same seed produced different bytes")
	}
	c := newNoise(43, 16)
	if bytes.Equal(a.Pix, c.Pix) {
		t.Fatal("different seeds produced identical noise (suspicious)")
	}
	// The noise VALUE is a delta around 128 within +/- amount.
	lo, hi := 128-16, 128+16
	for i := 3; i < len(a.Pix); i += 4 {
		if a.Pix[i] != 255 {
			t.Fatalf("noise tile pixel %d: A=%d want 255", i/4, a.Pix[i])
		}
	}
	for i := 0; i < len(a.Pix); i += 4 {
		v := int(a.Pix[i])
		if v < lo || v > hi {
			t.Fatalf("delta out of [-16,16] band: %d", v)
		}
		if a.Pix[i] != a.Pix[i+1] || a.Pix[i] != a.Pix[i+2] {
			t.Fatal("noise delta must be gray (single per-pixel value)")
		}
	}
}

func TestPaintNoiseSameSeedSameBytesAcrossSizesAndClips(t *testing.T) {
	bg := Background{Mode: ModeNoise, Color: color.RGBA{R: 0x20, G: 0x20, B: 0x20}, Seed: 1}
	full := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Paint(full, bg); err != nil {
		t.Fatal(err)
	}
	// A clipped paint of rows [10,20) must equal the same band of the full
	// paint — the RenderRows identity starts at the background (row math is
	// anchored at the BOARD origin, never at the clip origin).
	part := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := paint(part, bg, image.Rect(0, 10, 64, 20)); err != nil {
		t.Fatal(err)
	}
	for y := 10; y < 20; y++ {
		for x := 0; x < 64; x++ {
			if full.RGBAAt(x, y) != part.RGBAAt(x, y) {
				t.Fatalf("noise clip mismatch at (%d,%d)", x, y)
			}
		}
	}
	// Outside the band part is still zero (untouched).
	if part.RGBAAt(0, 20) != (color.RGBA{}) {
		t.Fatal("clipped paint wrote outside its band")
	}
	// A different board size shows the same bytes in the same cells (the
	// tile is anchored at (0,0)).
	other := image.NewRGBA(image.Rect(0, 0, 300, 300))
	if err := Paint(other, bg); err != nil {
		t.Fatal(err)
	}
	for _, p := range []image.Point{{0, 0}, {5, 9}, {63, 63}} {
		if full.RGBAAt(p.X, p.Y) != other.RGBAAt(p.X, p.Y) {
			t.Fatalf("noise position dependence at %v", p)
		}
	}
}

func TestPaintChecker(t *testing.T) {
	bg := Background{Mode: ModeChecker, Color: color.RGBA{R: 0x20, G: 0x20, B: 0x20}, Amount: 8}
	dst := image.NewRGBA(image.Rect(0, 0, 24, 16))
	if err := Paint(dst, bg); err != nil {
		t.Fatal(err)
	}
	dark := color.RGBA{0x20, 0x20, 0x20, 0xFF}
	light := color.RGBA{0x40, 0x40, 0x40, 0xFF} // +0x20 per channel, saturated
	if c := dst.RGBAAt(0, 0); c != dark {
		t.Errorf("(0,0) = %+v want %+v", c, dark)
	}
	if c := dst.RGBAAt(8, 0); c != light {
		t.Errorf("(8,0) = %+v want %+v", c, light)
	}
	if c := dst.RGBAAt(0, 8); c != light { // row parity flips: y/cell=1
		t.Errorf("(0,8) = %+v want %+v", c, light)
	}
	for y := 0; y < 16; y++ {
		for x := 0; x < 24; x++ {
			if a := dst.RGBAAt(x, y).A; a != 255 {
				t.Fatalf("checker alpha at (%d,%d) = %d", x, y, a)
			}
		}
	}
}

func TestPaintImageTiles(t *testing.T) {
	// A synthetic 2x2 backdrop, tiled across a 5x3 board.
	img := solid(2, 2, func(x, y int) color.RGBA {
		if x == y {
			return color.RGBA{0xFF, 0, 0, 0xFF}
		}
		return color.RGBA{0, 0, 0xFF, 0xFF}
	})
	bg := Background{Mode: ModeImage, Image: img}
	dst := image.NewRGBA(image.Rect(0, 0, 5, 3))
	if err := Paint(dst, bg); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 3; y++ {
		for x := 0; x < 5; x++ {
			want := img.RGBAAt(x%2, y%2)
			if got := dst.RGBAAt(x, y); got != want {
				t.Fatalf("(%d,%d) = %+v want %+v (tile)", x, y, got, want)
			}
		}
	}
	if err := Paint(dst, Background{Mode: ModeImage}); err == nil {
		t.Fatal("image mode without an image must error")
	}
}
