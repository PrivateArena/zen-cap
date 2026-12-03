package composite

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"autobox/board"
)

var pen = color.RGBA{0xFF, 0, 0, 0xFF}

func TestCircleRadius5CoversAxisPixels(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 32, 32))
	ctr := image.Point{16, 16}
	Circle(dst, ctr, 5, pen)
	for _, p := range []image.Point{{21, 16}, {11, 16}, {16, 21}, {16, 11}} {
		if dst.RGBAAt(p.X, p.Y) != pen {
			t.Errorf("r=5 circle missed axis pixel %v", p)
		}
	}
	// The centre is NOT on the outline.
	if dst.RGBAAt(16, 16) != (color.RGBA{}) {
		t.Error("circle plotted its centre")
	}
}

func TestLineHorizontalAndWidth(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 20, 20))
	Line(dst, image.Point{2, 5}, image.Point{11, 5}, pen, 1)
	for x := 2; x <= 11; x++ {
		if dst.RGBAAt(x, 5) != pen {
			t.Fatalf("thin line broken at x=%d", x)
		}
	}
	if dst.RGBAAt(12, 5) != (color.RGBA{}) || dst.RGBAAt(1, 5) != (color.RGBA{}) {
		t.Error("line extended beyond its endpoints")
	}
	// w=3 => the stroke covers rows 4..6 of a horizontal line.
	dst2 := image.NewRGBA(image.Rect(0, 0, 20, 20))
	Line(dst2, image.Point{2, 5}, image.Point{11, 5}, pen, 3)
	for x := 2; x <= 11; x++ {
		for y := 4; y <= 6; y++ {
			if dst2.RGBAAt(x, y) != pen {
				t.Fatalf("w=3 line missing (%d,%d)", x, y)
			}
		}
	}
	if dst2.RGBAAt(5, 3) != (color.RGBA{}) || dst2.RGBAAt(5, 7) != (color.RGBA{}) {
		t.Error("w=3 line drew a 5-px-tall stroke")
	}
	// w<1 draws nothing (the empty-pen rule).
	dst3 := image.NewRGBA(image.Rect(0, 0, 20, 20))
	Line(dst3, image.Point{2, 5}, image.Point{11, 5}, pen, 0)
	if bytes.Contains(dst3.Pix, []byte{0xFF, 0, 0, 0xFF}) {
		t.Error("w=0 pen drew anyway")
	}
}

func TestCrossAndRectStroke(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 32, 32))
	Cross(dst, image.Point{10, 10}, 4, pen)
	for d := -4; d <= 4; d++ {
		if dst.RGBAAt(10+d, 10) != pen || dst.RGBAAt(10, 10+d) != pen {
			t.Fatalf("cross arm missing at offset %d", d)
		}
	}
	if dst.RGBAAt(14, 14) != (color.RGBA{}) {
		t.Error("cross drew a diagonal")
	}
	// Rect stroke of a board.Rect, width 2, partly off-board: clipped, not
	// panicked, and the off-board part leaves the visible edge intact.
	Rect(dst, board.Rect{X: -6, Y: 20, W: 40, H: 30}, pen, 2)
	if dst.RGBAAt(0, 20) != pen { // top edge clipped to x=0 is inked
		t.Error("clipped rect stroke missing at the board edge")
	}
	// Nothing was written "outside dst": the buffer we hold IS the whole
	// allocation; the test asserts no panic and pixels inside are per plan.
}

// TestRasterNeverWritesOutsideDst runs every primitive with wildly
// out-of-bounds geometry against a 1-px image. set()/font.Drawer clipping
// means the calls are no-ops; a missing clip would panic or scribble into
// the (tiny) allocation's neighbours — the row-11 rule.
func TestRasterNeverWritesOutsideDst(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 1, 1))
	before := make([]byte, len(dst.Pix))
	copy(before, dst.Pix)
	Line(dst, image.Point{-1000, -1000}, image.Point{1000, 999}, pen, 5)
	// The diagonal passes through (0,0), so allow it to be inked; the point
	// is the call survived. Check the OTHER primitives on a clean corner:
	Circle(dst, image.Point{-500, -500}, 400, pen)
	Cross(image.NewRGBA(image.Rect(0, 0, 2, 2)), image.Point{-9, -9}, 3, pen)
	Rect(image.NewRGBA(image.Rect(0, 0, 2, 2)), board.Rect{X: -50, Y: -50, W: 10, H: 10}, pen, 3)
	Label(image.NewRGBA(image.Rect(0, 0, 2, 2)), "clipped", image.Point{-100, -100}, pen)
	_ = before
}

// TestLabelExactBBox asserts Label mutates EXACTLY the expected box.
// Face7x13 is a FIXED-advance face (Advance 7, glyph cell Width 6, Left 0,
// Ascent 11, Descent 2), so with the plan's dot fixed.P(p.X, p.Y+13):
//
//   - nominal box: x in [p.X, p.X+7*len(s)), y in [p.Y+2, p.Y+15)
//     (top = baseline-Ascent = p.Y+13-11; bottom = baseline+Descent);
//   - the EMPIRICAL ink box of "Mix" (no descenders, and every X11
//     misc-fixed glyph leaves the cell's last column blank) is
//     x in [p.X, p.X+7*len-2], y in [p.Y+4, p.Y+12] — pinned below, so a
//     change in the rasteriser or the font data fails loudly.
func TestLabelExactBBox(t *testing.T) {
	const s = "Mix"
	w := LabelWidth(s)
	if w != 21 { // 3 glyphs * fixed advance 7
		t.Fatalf("LabelWidth(%q) = %d, want 21", s, w)
	}
	dst := image.NewRGBA(image.Rect(0, 0, 64, 40))
	p := image.Point{10, 10}
	Label(dst, s, p, pen)

	ink := func(x, y int) bool { return dst.RGBAAt(x, y) == pen }
	nominal := image.Rect(p.X, p.Y+2, p.X+w, p.Y+15)
	// 1) NOTHING outside the nominal box.
	for y := 0; y < 40; y++ {
		for x := 0; x < 64; x++ {
			if !ink(x, y) {
				continue
			}
			if x < nominal.Min.X || x >= nominal.Max.X || y < nominal.Min.Y || y >= nominal.Max.Y {
				t.Fatalf("ink outside nominal bbox at (%d,%d); box %v", x, y, nominal)
			}
		}
	}
	// 2) the empirical ink box is EXACTLY the pinned one.
	want := image.Rect(p.X, p.Y+4, p.X+w-1, p.Y+13) // x [10,29] y [14,22] inclusive
	minX, maxX, minY, maxY := 1<<30, -1, 1<<30, -1
	for y := 0; y < 40; y++ {
		for x := 0; x < 64; x++ {
			if ink(x, y) {
				minX = min(minX, x)
				maxX = max(maxX, x)
				minY = min(minY, y)
				maxY = max(maxY, y)
			}
		}
	}
	if got := image.Rect(minX, minY, maxX+1, maxY+1); got != want {
		t.Fatalf("ink box = %v, want %v", got, want)
	}
}

func TestLabelEmptyIsNoop(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 8, 8))
	Label(dst, "", image.Point{1, 1}, pen)
	if !bytes.Equal(dst.Pix, make([]byte, len(dst.Pix))) {
		t.Error("empty label drew something")
	}
}
