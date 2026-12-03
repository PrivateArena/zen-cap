package composite

import (
	"image"
	"image/color"

	"autobox/board"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// raster.go (blueprint row 11) holds the primitives the OVERLAY layer is
// drawn from — event crosses, crosshair, grid, labels — plus the same
// primitives for any future content need. Every writer clips to
// dst.Bounds(): nothing here may ever write outside the buffer (a stray
// slice write would corrupt neighbouring rows, which is exactly the class of
// bug FM7's "composite must not corrupt the buffer" rule guards against).
// None of these functions draws anything on its own initiative: the content
// pass (render.go Render) never calls them, so telemetry can never leak into
// the content layer (§2.2, FM4).

// set puts one pixel with bounds checking (coordinates are in the image's
// own space, i.e. already offset from dst.Rect.Min by the caller's helpers).
func set(dst *image.RGBA, x, y int, c color.RGBA) {
	b := dst.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
		return
	}
	i := dst.PixOffset(x, y)
	dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = c.R, c.G, c.B, c.A
}

// Line draws a line from a to b with pen width w (w < 1 draws nothing:
// a zero-width pen is an empty stroke, not a hidden 1-px default). The
// rasterisation is integer Bresenham; the pen is a w x w square stamp
// centred on each stepped point (symmetric, deterministic, and for the
// w=1 grid/rect case it degenerates to the bare Bresenham line).
func Line(dst *image.RGBA, a, b image.Point, c color.RGBA, w int) {
	if dst == nil || w < 1 {
		return
	}
	h := (w - 1) / 2
	// Bresenham, general octant.
	dx, dy := abs(b.X-a.X), -abs(b.Y-a.Y)
	sx, sy := sign(b.X-a.X), sign(b.Y-a.Y)
	err := dx + dy
	x, y := a.X, a.Y
	for {
		stamp(dst, x, y, h, c)
		if x == b.X && y == b.Y {
			return
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x += sx
		}
		if e2 <= dx {
			err += dx
			y += sy
		}
	}
}

// stamp draws the (2h+1)x(2h+1) square pen centred on (x,y).
func stamp(dst *image.RGBA, x, y, h int, c color.RGBA) {
	for dy := -h; dy <= h; dy++ {
		for dx := -h; dx <= h; dx++ {
			set(dst, x+dx, y+dy, c)
		}
	}
}

// Circle draws the midpoint-circle outline of radius r (r < 1 draws nothing).
// The classic integer midpoint algorithm starting at (r, 0) with 8-way
// symmetry, so the FOUR AXIS PIXELS (ctr±r on each axis) are always covered
// — the acceptance case for row 11: an r=5 circle must contain (ctr.X±5,
// ctr.Y) and (ctr.X, ctr.Y±5).
func Circle(dst *image.RGBA, ctr image.Point, r int, c color.RGBA) {
	if dst == nil || r < 1 {
		return
	}
	x, y := r, 0
	err := 1 - r // decision parameter for the midpoint method
	for x >= y {
		plot8(dst, ctr, x, y, c)
		y++
		if err < 0 {
			err += 2*y + 1
		} else {
			x--
			err += 2*(y-x) + 1
		}
	}
}

func plot8(dst *image.RGBA, ctr image.Point, x, y int, c color.RGBA) {
	set(dst, ctr.X+x, ctr.Y+y, c)
	set(dst, ctr.X-x, ctr.Y+y, c)
	set(dst, ctr.X+x, ctr.Y-y, c)
	set(dst, ctr.X-x, ctr.Y-y, c)
	set(dst, ctr.X+y, ctr.Y+x, c)
	set(dst, ctr.X-y, ctr.Y+x, c)
	set(dst, ctr.X+y, ctr.Y-x, c)
	set(dst, ctr.X-y, ctr.Y-x, c)
}

// Cross draws a plus centred on p with arms `size` px in every direction
// (a horizontal and a vertical Line of pen width 1; size < 1 draws the
// single centre pixel).
func Cross(dst *image.RGBA, p image.Point, size int, c color.RGBA) {
	if dst == nil {
		return
	}
	if size < 1 {
		set(dst, p.X, p.Y, c)
		return
	}
	Line(dst, image.Point{p.X - size, p.Y}, image.Point{p.X + size, p.Y}, c, 1)
	Line(dst, image.Point{p.X, p.Y - size}, image.Point{p.X, p.Y + size}, c, 1)
}

// Rect strokes the border of r (board.Rect, the tool's one rect shape) with
// pen width w: the stroke is the set of pixels within w of the outline,
// clipped inward into r (a stroke may not grow the rect). w < 1 draws
// nothing. Coordinates convert from board.Rect's {X,Y,W,H} to an
// image.Rectangle and every plotted pixel goes through set(), so a rect
// hanging off the board is simply clipped, never corrupting.
func Rect(dst *image.RGBA, r board.Rect, c color.RGBA, w int) {
	if dst == nil || w < 1 || r.W <= 0 || r.H <= 0 {
		return
	}
	rc := image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H)
	for i := 0; i < w; i++ {
		// Top and bottom edges, then left and right edges, inset by i.
		Line(dst, image.Point{rc.Min.X + i, rc.Min.Y + i}, image.Point{rc.Max.X - 1 - i, rc.Min.Y + i}, c, 1)
		Line(dst, image.Point{rc.Min.X + i, rc.Max.Y - 1 - i}, image.Point{rc.Max.X - 1 - i, rc.Max.Y - 1 - i}, c, 1)
		Line(dst, image.Point{rc.Min.X + i, rc.Min.Y + i}, image.Point{rc.Min.X + i, rc.Max.Y - 1 - i}, c, 1)
		Line(dst, image.Point{rc.Max.X - 1 - i, rc.Min.Y + i}, image.Point{rc.Max.X - 1 - i, rc.Max.Y - 1 - i}, c, 1)
	}
}

// LabelWidth is the advance font.Drawer will use for s with Face7x13 (whole
// fixed.I units; Face7x13 is an 8-bit-pixel face so advances are exact).
// Exposed for tests and for the overlay's text placement.
func LabelWidth(s string) int {
	return int(font.MeasureString(basicfont.Face7x13, s).Round())
}

// Label draws s with its top-left at p, using the plan's recipe adapted to
// the REAL font.Drawer API (the plan's literal `Text:` field does not exist:
// x/image/font.Drawer carries Dst/Src/Face/Dot and the string is passed to
// DrawString; and golang.org/x/image/font/drawtext DOES NOT EXIST — removed
// years ago, recorded in the plan's environment table. Do not reach for it.):
//
//	d := font.Drawer{Dst: dst, Src: image.NewUniform(c),
//		Face: basicfont.Face7x13, Dot: fixed.P(p.X, p.Y+13)}
//	d.DrawString(s)
//
// Face7x13 metrics: Ascent 11, Descent 2, Height 13, so a dot baseline of
// p.Y+13 puts glyph ink inside rows [p.Y+2, p.Y+15) and columns
// [p.X, p.X+LabelWidth(s)); draw.Draw clips to dst.Bounds(), so a label at
// the edge loses pixels, not memory.
func Label(dst *image.RGBA, s string, p image.Point, c color.RGBA) {
	if dst == nil || s == "" {
		return
	}
	d := font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(c),
		Face: basicfont.Face7x13,
		Dot:  fixed.P(p.X, p.Y+13),
	}
	d.DrawString(s)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func sign(v int) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}
