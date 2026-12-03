package composite

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"sort"

	"autobox/board"
)

// AlphaMode decides how a pin's pixels meet the background (FM16):
//
//   - AlphaOver (the default, and the "" value): the pin's own alpha channel
//     composites it over the background — see overPixels for the exact
//     integer arithmetic and the worked alpha50 prediction.
//   - AlphaSrc: the pin's bytes REPLACE the background byte-for-byte, alpha
//     channel included. This is what "the frame shows the template's raw
//     RGB" means; checks.pinHasAlpha (row 22) shouts whenever an alpha
//     pin is rendered under a mode the reader might not expect.
//
// FM16 proof (asserted by TestOpaqueIdenticalUnderBothModes): an OPAQUE
// source is identical under both modes — over() with a=255 returns the
// source channels unchanged (the aS==255 branch of overPixels is literally
// a copy), so a fixture whose artwork has no alpha cannot tell the modes
// apart, and any observed difference must come from alpha, never from a bug.
type AlphaMode string

const (
	AlphaOver AlphaMode = "over"
	AlphaSrc  AlphaMode = "src"
)

// DefaultAlpha is used when Options.Alpha is empty.
const DefaultAlpha = AlphaOver

// OverlayColors are the telemetry colors; the zero color (all fields 0 ==
// fully transparent black, which would draw nothing on the opaque board) is
// replaced by the default next to each field.
type OverlayColors struct {
	Grid      color.RGBA // default 0x404040ff — visible on 202020, quiet under a pin
	Event     color.RGBA // default 0xE04040ff — event crosses / crosshair
	Text      color.RGBA // default 0xFFFFFFff — labels
	Highlight color.RGBA // default 0xFFD740ff — LastKey marker
}

func (c OverlayColors) withDefaults() OverlayColors {
	if c.Grid == (color.RGBA{}) {
		c.Grid = color.RGBA{0x40, 0x40, 0x40, 0xFF}
	}
	if c.Event == (color.RGBA{}) {
		c.Event = color.RGBA{0xE0, 0x40, 0x40, 0xFF}
	}
	if c.Text == (color.RGBA{}) {
		c.Text = color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}
	}
	if c.Highlight == (color.RGBA{}) {
		c.Highlight = color.RGBA{0xFF, 0xD7, 0x40, 0xFF}
	}
	return c
}

// OverlayOpts is the telemetry input (row 12). It is DATA: Render never
// reads it (the content layer is overlay-blind BY CONSTRUCTION, §2.2/FM4 —
// "the observer must not change the observed"), and RenderOverlay never
// reads the background or pins.
type OverlayOpts struct {
	// Events are drawn as a Cross at each event's client point.
	Events []board.Event
	// LastKey is printed top-left when non-empty ("key=<name>").
	LastKey string
	// Crosshair draws full-width/height lines at the LAST event point.
	Crosshair bool
	// Labels draws "seq:kind" text beside each event cross.
	Labels bool
	Colors OverlayColors
}

// Enabled reports whether the overlay would draw anything at all.
func (o OverlayOpts) Enabled() bool {
	return o.Crosshair || o.Labels || len(o.Events) > 0 || o.LastKey != ""
}

// Options is the render input.
type Options struct {
	// BG overrides the board's declared background when Mode != "";
	// otherwise Render takes board.Board.BG through BackgroundFrom.
	BG Background
	// Grid N>0 draws N-px grid lines INTO THE OVERLAY LAYER ONLY
	// (RenderRows/Render never see it): grid pixels are telemetry, and the
	// -overlay-off invariant demands the content be clean of them.
	Grid int
	// Overlay is the telemetry input; like Grid it is read exclusively by
	// RenderOverlay.
	Overlay OverlayOpts
	// Rows restricts a full Render to a row band when non-empty (the same
	// bytes the band of an unrestricted Render would show). RenderRows'
	// explicit rows argument overrides it.
	Rows image.Rectangle
	// Alpha: "over"(default)|"src".
	Alpha AlphaMode
	// Algorithm resamples non-identity pins; "" == catmullrom. Deviation
	// from the plan's literal Options list: the field the task's "the
	// Options-supplied algorithm" sentence requires.
	Algorithm Algorithm
}

// Render paints the CONTENT layer (background + visible pins) of b into
// dst, which must have the board's size and origin (0,0). It reads the
// Board's live pins (At/RenderW/RenderH/ZOrder/Visible), not a View — S5
// deliberately does not depend on the snapshot row.
//
// THE CONTENT/OVERLAY CONTRACT (the API shape that makes FM4 testable):
// Render writes ONLY content; the overlay lives in RenderOverlay, which the
// sandbox calls on a separate Frame buffer copy (plan §2.3's Content/Frame
// pair). Consequently "Render with overlay options on" is byte-identical to
// "Render with overlay off" because Render never reads the overlay fields
// at all — the invariant is structural, not a discipline, and
// TestOverlayOffEqualsContent asserts it on bytes.
func Render(dst *image.RGBA, b *board.Board, o Options) error {
	return renderContent(dst, b, o, contentClip(o))
}

// RenderRows repaints ONLY the rows band of the content into the same rows
// of dst (the dirty-rect repaint path, §2.3: a Present of the dirty rect
// needs the same bytes the full render would have produced there). rows is
// clipped to the board; every pixel outside it is left untouched, so the
// caller keeps whatever was there. An empty rows falls back to o.Rows, and
// an empty o.Rows means the whole board. The acceptance property, asserted
// by TestRenderRowsEqualsFullRenderOnThoseRows: for any band,
//
//	Render(dstA); RenderRows(dstB, band) => dstA[band] == dstB[band].
//
// This pins down the three per-element clip rules (background computed per
// pixel with board-anchored tiling/noise, pins scaled full then blitted
// row-clipped, z-order unchanged).
func RenderRows(dst *image.RGBA, b *board.Board, o Options, rows image.Rectangle) error {
	if rows.Empty() {
		rows = o.Rows
	}
	return renderContent(dst, b, o, rows)
}

func contentClip(o Options) image.Rectangle {
	if o.Rows.Empty() {
		return image.Rectangle{} // unrestricted
	}
	return o.Rows
}

// renderContent is the single content implementation Render and RenderRows
// share — one code path, so "identical bytes in the band" holds by
// construction, not by two implementations agreeing.
func renderContent(dst *image.RGBA, b *board.Board, o Options, clip image.Rectangle) error {
	if b == nil {
		return errors.New("composite: Render(nil board)")
	}
	if dst == nil {
		return errors.New("composite: Render(nil dst)")
	}
	if db := dst.Bounds(); db.Dx() != b.W || db.Dy() != b.H || db.Min != (image.Point{}) {
		return fmt.Errorf("composite: Render: dst is %v but the board is %dx%d at (0,0)", db, b.W, b.H)
	}
	bg := o.BG
	if bg.Mode == "" {
		var err error
		bg, err = BackgroundFrom(b.BG)
		if err != nil {
			return err
		}
	}
	if err := paint(dst, bg, clip); err != nil {
		return err
	}
	alpha := o.Alpha
	if alpha == "" {
		alpha = DefaultAlpha
	}
	if alpha != AlphaOver && alpha != AlphaSrc {
		return fmt.Errorf("composite: unknown alpha mode %q (accepted: over, src)", alpha)
	}
	algo := o.Algorithm
	if algo == "" {
		algo = DefaultAlgorithm
	}
	if _, err := algo.scaler(); err != nil {
		return err
	}
	for _, p := range paintOrder(b.Pins) {
		if !p.Visible {
			continue // §4.6: an invisible pin is neither painted nor hit
		}
		if p.RenderW <= 0 || p.RenderH <= 0 {
			return fmt.Errorf("composite: pin %q has render size %dx%d — ResolveRender(%d) must run before painting (row 4)", p.ID, p.RenderW, p.RenderH, b.CaptureW)
		}
		if err := paintPin(dst, p, alpha, algo, clip); err != nil {
			return fmt.Errorf("composite: pin %q: %w", p.ID, err)
		}
	}
	return nil
}

// paintOrder returns the pins bottom-first: ASCENDING ZOrder, ties broken by
// definition order (the exact mirror of the hit-test rule in
// board/hittest.go — descending, tie => later index on top — so "what you
// see" and "what you hit" agree, §4.6). sort.SliceStable keeps definition
// order inside a tie.
func paintOrder(pins []*board.Pin) []*board.Pin {
	out := make([]*board.Pin, len(pins))
	copy(out, pins)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ZOrder < out[j].ZOrder })
	return out
}

// paintPin scales (or identity-copies) one pin and composites it at p.At.
// Identity — RenderW==NaturalW && RenderH==NaturalH, i.e. IsIdentity against
// the source bounds — takes the byte-exact copy path: no resampler touches
// the pixels, so a 1:1 pin is provably the template's own bytes (the
// property the plate golden depends on).
//
// Clipping (FM7's composite side): the pin rect may hang off the board; the
// blit intersects dst bounds and the repaint clip, so neighbours are never
// corrupted and no panic is possible — the pin's pixels simply end where the
// board ends.
func paintPin(dst *image.RGBA, p *board.Pin, alpha AlphaMode, algo Algorithm, clip image.Rectangle) error {
	src := p.Src.RGBA
	if src == nil {
		return fmt.Errorf("nil source RGBA")
	}
	at := p.At
	if IsIdentity(src, p.RenderW, p.RenderH) {
		if alpha == AlphaSrc {
			copyInto(dst, src, at, clip)
		} else {
			blend(dst, src, at, clip, overPixels)
		}
		return nil
	}
	sc, err := Scale(src, p.RenderW, p.RenderH, algo)
	if err != nil {
		return err
	}
	if alpha == AlphaSrc {
		copyInto(dst, sc, at, clip)
	} else {
		blend(dst, sc, at, clip, overPixels)
	}
	return nil
}

// RenderOverlay paints the TELEMETRY layer into dst — the Frame buffer, a
// copy of the content the sandbox keeps beside Content (§2.3). It is the
// one extra exported entry point beyond the plan's row-12 pair (Render,
// RenderRows); the task brief authorises it: the content/overlay split is
// only testable if the overlay pass has its own name.
//
// dst must match the board size. Only o.Grid and o.Overlay are read — never
// the background, pins or alpha. With a zero overlay (no grid, no events,
// no flags) dst is left byte-identical, which is the -overlay off case: the
// sandbox presents Content directly and the on-screen bytes contain no
// telemetry (§2.2).
func RenderOverlay(dst *image.RGBA, b *board.Board, o Options) error {
	if b == nil {
		return errors.New("composite: RenderOverlay(nil board)")
	}
	if dst == nil {
		return errors.New("composite: RenderOverlay(nil dst)")
	}
	if db := dst.Bounds(); db.Dx() != b.W || db.Dy() != b.H || db.Min != (image.Point{}) {
		return fmt.Errorf("composite: RenderOverlay: dst is %v but the board is %dx%d at (0,0)", db, b.W, b.H)
	}
	colors := o.Overlay.Colors.withDefaults()
	if o.Grid > 0 {
		boardRect := board.Rect{X: 0, Y: 0, W: b.W, H: b.H}
		_ = boardRect
		for x := o.Grid; x < b.W; x += o.Grid {
			Line(dst, image.Point{X: x, Y: 0}, image.Point{X: x, Y: b.H - 1}, colors.Grid, 1)
		}
		for y := o.Grid; y < b.H; y += o.Grid {
			Line(dst, image.Point{X: 0, Y: y}, image.Point{X: b.W - 1, Y: y}, colors.Grid, 1)
		}
	}
	evs := o.Overlay.Events
	for _, e := range evs {
		pt, ok := clientPoint(e)
		if !ok {
			continue
		}
		Cross(dst, pt, 6, colors.Event)
		if o.Overlay.Labels {
			Label(dst, fmt.Sprintf("%d:%s", e.Seq, e.Kind), image.Point{pt.X + 8, pt.Y - 6}, colors.Text)
		}
	}
	if o.Overlay.Crosshair && len(evs) > 0 {
		if pt, ok := clientPoint(evs[len(evs)-1]); ok {
			Line(dst, image.Point{0, pt.Y}, image.Point{b.W - 1, pt.Y}, colors.Event, 1)
			Line(dst, image.Point{pt.X, 0}, image.Point{pt.X, b.H - 1}, colors.Event, 1)
		}
	}
	if k := o.Overlay.LastKey; k != "" {
		Label(dst, "key="+k, image.Point{2, 2}, colors.Highlight)
	}
	return nil
}

// clientPoint extracts an event's client coordinates; events without a
// usable [2]int client stamp (root-scope notes, malformed) draw nothing.
func clientPoint(e board.Event) (image.Point, bool) {
	if len(e.Client) < 2 {
		return image.Point{}, false
	}
	return image.Point{e.Client[0], e.Client[1]}, true
}
