package composite

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math/rand"

	"autobox/board"
)

// Background modes (plan §4.2 "background.mode").
const (
	ModeFlat    = "flat"
	ModeChecker = "checker"
	ModeNoise   = "noise"
	ModeImage   = "image"
)

// noiseTile is the side of the deterministic noise tile. newNoise produces a
// noiseTile x noiseTile image and Paint tiles it across the board, so the
// noise value under a given board pixel depends only on (seed, amount,
// x%noiseTile, y%noiseTile) — never on the board size, which is what lets a
// RenderRows repaint of some rows produce bytes identical to a full render
// (row 12's rule).
const noiseTile = 256

// DefaultNoiseAmount is used when a noise background declares Amount <= 0:
// +/-16 per channel around Color, enough to break a flat-panel match without
// swamping a template.
const DefaultNoiseAmount = 16

// checkerCell is the default checker square size in px (Amount overrides it
// for ModeChecker: Amount is reused as the cell size there, as the noise
// amplitude there — the field is mode-dependent by design, documented here).
const checkerCell = 16

// Background is the painting input for the board backdrop. It is the RICHER
// of the two background shapes: board.Background (§2.3) is the live STATE
// carried on the Board — {Mode, Color, Seed, Image} — while this type adds
// what Paint needs and nothing else. The dependency direction is
// composite -> board (never the reverse); BackgroundFrom is the one bridge.
type Background struct {
	// Mode: "flat"(default when empty)|"checker"|"noise"|"image".
	Mode string
	// Color is the flat fill, the darker checker tone, and the noise base.
	// Its A field is IGNORED (forced to 255): the board backdrop is the
	// bottom layer under an opaque X11 drawable, and a hex-parsed color like
	// "202020" arrives with A==0 — painting that literally would write
	// transparent-black pixels, the exact off-by-alpha class this prevents.
	Color color.RGBA
	// Seed is the noise generator seed (deterministic per seed).
	Seed int64
	// Amount is mode-dependent: noise amplitude +/- per channel (0 =>
	// DefaultNoiseAmount) or checker cell size in px (0 => checkerCell).
	Amount int
	// Image is the backdrop for ModeImage, tiled from (0,0) at natural size.
	Image *image.RGBA
}

// BackgroundFrom adapts the board's state shape to the painting input.
// Amount has no counterpart on board.Background and defaults to 0 (=> the
// mode's default). The mode is validated here so a bad spec value fails at
// the first repaint with composite's message, not a silent flat fill.
func BackgroundFrom(b board.Background) (Background, error) {
	out := Background{Mode: b.Mode, Color: b.Color, Seed: b.Seed, Image: b.Image}
	switch out.Mode {
	case "", ModeFlat, ModeChecker, ModeNoise, ModeImage:
	default:
		return Background{}, fmt.Errorf("composite: unknown background mode %q (accepted: flat, checker, noise, image)", out.Mode)
	}
	return out, nil
}

// Paint fills dst (clipped to clip; empty clip == the whole dst) with the
// background. Determinism: every mode is a pure function of (b, dst size,
// clip). Errors: unknown mode, ModeImage with no image, nil dst.
//
// The A channel of every painted pixel is 255 (see Background.Color's note).
func Paint(dst *image.RGBA, b Background) error {
	return paint(dst, b, image.Rectangle{})
}

func paint(dst *image.RGBA, b Background, clip image.Rectangle) error {
	if dst == nil {
		return fmt.Errorf("composite: Paint(%s): nil dst", b.Mode)
	}
	mode := b.Mode
	if mode == "" {
		mode = ModeFlat
	}
	area := dst.Bounds()
	if !clip.Empty() {
		area = area.Intersect(clip)
	}
	if area.Empty() {
		return nil
	}
	// Pix is anchored at dst.Bounds().Min — NEVER at the clip's Min, or a
	// clipped repaint would write its rows at the top of the buffer.
	ox0, oy0 := dst.Bounds().Min.X, dst.Bounds().Min.Y
	switch mode {
	case ModeFlat:
		draw.Draw(dst, area, image.NewUniform(opaque(b.Color)), image.Point{}, draw.Src)
		return nil
	case ModeChecker:
		cell := b.Amount
		if cell <= 0 {
			cell = checkerCell
		}
		c0, c1 := opaque(b.Color), brighter(b.Color)
		// Deterministic per pixel: fill cell rectangles row-band by
		// row-band so a repaint of a row range touches exactly its rows.
		for y := area.Min.Y; y < area.Max.Y; y++ {
			parity := mod(floorDiv(y, cell), 2)
			for x := area.Min.X; x < area.Max.X; x++ {
				c := c0
				if (parity+mod(floorDiv(x, cell), 2))%2 == 1 {
					c = c1
				}
				i := (y-oy0)*dst.Stride + (x-ox0)*4
				dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = c.R, c.G, c.B, 255
			}
		}
		return nil
	case ModeNoise:
		amount := b.Amount
		if amount <= 0 {
			amount = DefaultNoiseAmount
		}
		t := newNoise(b.Seed, amount)
		base := opaque(b.Color)
		for y := area.Min.Y; y < area.Max.Y; y++ {
			for x := area.Min.X; x < area.Max.X; x++ {
				d := t.Pix[(mod(y, noiseTile))*t.Stride+(mod(x, noiseTile))*4] // stored delta+128
				delta := int32(d) - 128                                        // signed noise, same value for the same (x,y)
				i := (y-oy0)*dst.Stride + (x-ox0)*4
				dst.Pix[i] = byte(addClamp(int32(base.R), delta))
				dst.Pix[i+1] = byte(addClamp(int32(base.G), delta))
				dst.Pix[i+2] = byte(addClamp(int32(base.B), delta))
				dst.Pix[i+3] = 255
			}
		}
		return nil
	case ModeImage:
		if b.Image == nil {
			return fmt.Errorf("composite: background mode %q needs an image (Background.Image is nil)", mode)
		}
		sb := b.Image.Bounds()
		if sb.Empty() {
			return fmt.Errorf("composite: background mode %q needs a non-empty image", mode)
		}
		// Tile from the board origin (0,0), not from area.Min, so a partial
		// repaint writes the same bytes a full one would.
		for ty := area.Min.Y; ty < area.Max.Y; ty++ {
			for tx := area.Min.X; tx < area.Max.X; tx++ {
				sx := sb.Min.X + mod(tx, sb.Dx())
				sy := sb.Min.Y + mod(ty, sb.Dy())
				si := b.Image.PixOffset(sx, sy)
				di := (ty-oy0)*dst.Stride + (tx-ox0)*4
				copy(dst.Pix[di:di+4], b.Image.Pix[si:si+4])
				dst.Pix[di+3] = 255
			}
		}
		return nil
	}
	return fmt.Errorf("composite: unknown background mode %q (accepted: flat, checker, noise, image)", mode)
}

// newNoise builds the deterministic noise tile: a fresh math/rand.Rand from
// rand.NewSource(seed) (stable stream, Go 1 compatibility promise — NOT the
// package-level source), filling each pixel with a single per-pixel gray
// delta in [-amount, amount] stored as 128+delta. Same (seed, amount) =>
// byte-identical tile, always. The tile is noiseTile x noiseTile.
func newNoise(seed int64, amount int) *image.RGBA {
	if amount < 0 {
		amount = 0
	}
	if amount > 255 { // amplitude beyond a full channel range is meaningless and would overflow the rand span
		amount = 255
	}
	rng := rand.New(rand.NewSource(seed))
	t := image.NewRGBA(image.Rect(0, 0, noiseTile, noiseTile))
	span := int64(2*amount + 1)
	for y := 0; y < noiseTile; y++ {
		for x := 0; x < noiseTile; x++ {
			d := int64(rng.Intn(int(span))) - int64(amount) + 128
			i := t.PixOffset(x, y)
			t.Pix[i], t.Pix[i+1], t.Pix[i+2], t.Pix[i+3] = byte(d), byte(d), byte(d), 255
		}
	}
	return t
}

// opaque forces A=255 (the backdrop rule).
func opaque(c color.RGBA) color.RGBA { c.A = 255; return c }

// brighter is the checker's second tone: each channel +0x20, saturated.
// Invention, documented: the plan fixes the mode list but not the checker's
// palette, so it is derived from Color alone (deterministic, no new fields).
func brighter(c color.RGBA) color.RGBA {
	return color.RGBA{
		R: byte(min(int(c.R)+0x20, 255)),
		G: byte(min(int(c.G)+0x20, 255)),
		B: byte(min(int(c.B)+0x20, 255)),
		A: 255,
	}
}

func addClamp(v, d int32) int32 {
	v += d
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

// mod is Euclidean modulo (Go's % follows the sign of the dividend; board
// coordinates in a repaint clip are never negative in practice, but the
// helper keeps the tile math total).
func mod(a, m int) int { return ((a % m) + m) % m }

// floorDiv is Euclidean integer division (same totality rationale as mod).
func floorDiv(a, m int) int {
	if a >= 0 {
		return a / m
	}
	return -((-a + m - 1) / m)
}
