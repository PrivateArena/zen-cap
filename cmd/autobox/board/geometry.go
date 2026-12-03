// Package board holds the pure geometry, pin, hit-test and event model of the
// autobox test board. It imports neither X11 nor net/http (ARCHITECTURE_PLAN
// §1), so every test in this package runs headless under `env -u DISPLAY`.
package board

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
)

// Rect is THE rectangle shape for the whole tool: every rect in the HTTP API
// and in the board spec marshals to the JSON array form [x, y, w, h]
// (blueprint row 3), so a spec author and an agent never face two shapes.
type Rect struct {
	X, Y, W, H int
}

// MarshalJSON emits the array form [x,y,w,h].
func (r Rect) MarshalJSON() ([]byte, error) {
	return json.Marshal([4]int{r.X, r.Y, r.W, r.H})
}

// UnmarshalJSON accepts the array form [x,y,w,h] and nothing else: an object
// form or a wrong-length array would be a second shape (or a silent typo),
// which is exactly what row 3 forbids. json would zero-fill a short array
// into [4]int, so the length is checked explicitly.
func (r *Rect) UnmarshalJSON(b []byte) error {
	var a []int
	if err := json.Unmarshal(b, &a); err != nil {
		return fmt.Errorf("rect must be the array [x,y,w,h]: %w", err)
	}
	if len(a) != 4 {
		return fmt.Errorf("rect must be the array [x,y,w,h] with exactly 4 numbers, got %d", len(a))
	}
	*r = Rect{X: a[0], Y: a[1], W: a[2], H: a[3]}
	return nil
}

// Contains reports whether p is inside r, using the half-open convention
// (right and bottom edges exclusive): a 1-px rect at (x,y) contains exactly
// (x,y), which matches X11 event coordinates and image.Bounds() semantics.
func (r Rect) Contains(p image.Point) bool {
	return p.X >= r.X && p.X < r.X+r.W && p.Y >= r.Y && p.Y < r.Y+r.H
}

// Center returns the centre pixel of r. Integer division truncates toward
// negative infinity is NOT what int division does — for positive W/H the
// centre is X+W/2 (e.g. a 61-wide rect at x=0 centres at 30), which is the
// pixel a click on an odd-sized rendered zone should land on.
func (r Rect) Center() image.Point {
	return image.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
}

// Intersect returns the overlap of r and o. Non-overlapping inputs yield the
// zero Rect, which Empty() reports as true — callers must not read meaning
// into a zero-but-valid overlap at the origin; check Empty() on the result.
func (r Rect) Intersect(o Rect) Rect {
	x0 := max(r.X, o.X)
	y0 := max(r.Y, o.Y)
	x1 := min(r.X+r.W, o.X+o.W)
	y1 := min(r.Y+r.H, o.Y+o.H)
	if x1 <= x0 || y1 <= y0 {
		return Rect{}
	}
	return Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// Empty reports whether r covers no pixel (W <= 0 or H <= 0).
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Clamp intersects r with inside (FM7: a pin hanging off the client area).
// The bool reports whether r fit ENTIRELY inside `inside` — false means
// pixels were clipped and checks.pinClipped / ViewPin.clipped must say so.
// If the two do not overlap at all, the result is the zero Rect with false.
func (r Rect) Clamp(inside Rect) (Rect, bool) {
	out := r.Intersect(inside)
	return out, out == r && !r.Empty()
}

// Geometry is the one and only definition of Geometry in the whole tool
// (blueprint row 3; §4.3 aliases it as `type Geometry = board.Geometry` in
// api/schema.go so xwindow, checks and api can never each own a drifting
// copy). Field names and JSON tags are quoted verbatim from §4.3; the plan's
// combined line `Depth, BPP byte `json:"depth","bpp"“ is shorthand for two
// fields, which must be declared separately (one tag per field) or BPP would
// also marshal as "depth".
type Geometry struct {
	WinID         string   `json:"win_id"`
	Client        Rect     `json:"client"`    // root-relative x,y + client w,h (TranslateCoordinates)
	Frame         Rect     `json:"frame"`     // decorated/frame rect (DecorGeometry equivalent)
	RootSize      Rect     `json:"root_size"` // LIVE xproto.GetGeometry(root), not cached Setup()
	CaptureW      int      `json:"capture_w"` // the width the engine divides by scale_ref
	MapState      string   `json:"map_state"` // "viewable"|"unviewable"|"none"
	Depth         byte     `json:"depth"`
	BPP           byte     `json:"bpp"`
	FocusWin      uint32   `json:"focus_win"`
	FocusOurs     bool     `json:"focus_is_ours"`
	ObscuredAbove []uint32 `json:"obscured_above"` // stacking-order windows drawn over us
}

// PointerState is the pointer position in BOTH coordinate spaces plus the
// membership answer — the payload of GET /pointer (§4.3) and the return of
// the Presenter's Pointer method (plan §5 row 16 declared it as
// `(root image.Point, inWindow bool)`; the client point is the third fact the
// endpoint documents, so it travels explicitly instead of being re-derived by
// subtraction in the handler). No JSON tags: the wire shape is api.PointerReply.
type PointerState struct {
	Root   image.Point // root px — XQueryPointer's pos_x/pos_y
	Client image.Point // client px — TranslateCoordinates(root→our window) of Root
	// InWindow is "the pointer is over our client area", decided by containing
	// the ROOT point in the client rect — NOT by QueryPointer's child field,
	// which names the inferior under the pointer *relative to* the queried
	// window and is 0 for a childless board even when the pointer is on it
	// (measured on :99; see xwindow.Pointer).
	InWindow bool
}

// MapRect maps a rect given in an image's SOURCE px into client px: the
// origin and size are scaled by `scale` (= render_w/natural_w, §4.1) and the
// result is anchored at `at`. Rounding is integer truncation of the mapped
// values with the origin pinned to `at` — the rule stated in §4.6 and
// asserted by a test, because "which pixel does a ×0.545 sprite occupy" is
// the exact question the matcher answers. Truncation (not round-half) is
// deliberate: it is what a top-left-anchored scale of every pixel coordinate
// degenerates to, so a zone's mapped rect always covers the pixels its source
// rect actually paints after the same truncation.
func MapRect(src Rect, scale float64, at image.Point) Rect {
	return Rect{
		X: at.X + int(math.Trunc(float64(src.X)*scale)),
		Y: at.Y + int(math.Trunc(float64(src.Y)*scale)),
		W: int(math.Trunc(float64(src.W) * scale)),
		H: int(math.Trunc(float64(src.H) * scale)),
	}
}

// RecommendedRenderW implements the §4.1 scale rule
//
//	render_w = round( natural_w * capture_w / scale_ref_w )
//
// in exact integer arithmetic (no float64 in the decision path). The round
// is half-away-from-zero: a .5 remainder rounds up for positive operands,
// e.g. (1*1)/2 = 0.5 -> 1. Guards:
//
//   - scaleRefW <= 0 means "unset" and defaults to naturalW, per §4.2
//     ("Pin.ScaleRefW defaults to natural_w"), which makes the rule a no-op
//     (render_w == captureW) for a whole-frame source;
//   - any non-positive width after defaulting returns 0 (degenerate pin);
//   - overflow of naturalW*captureW in int64 is impossible for real inputs
//     (dimensions are capped at MaxImageDim = 8192 by spec.Limits) but is
//     checked anyway and saturates to math.MaxInt rather than wrapping —
//     a wrapped negative here would silently mis-scale a pin.
func RecommendedRenderW(naturalW, captureW, scaleRefW int) int {
	if scaleRefW <= 0 {
		scaleRefW = naturalW
	}
	if naturalW <= 0 || captureW <= 0 || scaleRefW <= 0 {
		return 0
	}
	n, c, s := int64(naturalW), int64(captureW), int64(scaleRefW)
	if n > math.MaxInt64/c { // product would overflow; saturate, never wrap
		return math.MaxInt
	}
	p := n * c
	q, r := p/s, p%s
	// r < s always, so "r >= s-r" is the overflow-free form of 2r >= s
	// (half away from zero for the non-negative product p).
	if r >= s-r {
		q++
	}
	if q > math.MaxInt {
		return math.MaxInt
	}
	return int(q)
}
