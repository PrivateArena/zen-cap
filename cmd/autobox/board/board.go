package board

import (
	"errors"
	"fmt"
	"image"
	"image/color"
)

// Background is the declared backdrop of the board. It is carried here as
// data only — painting lives in composite (row 10), which owns the Mode
// semantics (flat|checker|noise|image) and extends this shape with its own
// Amount field. It lives in board (not composite) so the owner goroutine can
// hand a *Board* to Render without composite importing spec and without the
// background being a second source of truth (§2.3: Board is the live state).
type Background struct {
	Mode  string
	Color color.RGBA
	Seed  int64
	Image *image.RGBA
}

// Board is the live scene: pins, background, the event ring and the dirty
// rect. OWNER-ONLY (blueprint row 5, §2.3): every method mutates or reads
// unsynchronised state and must run on the sandbox owner goroutine; only
// EventRing (events.go) carries a mutex, because a parked /events/wait
// reader is by design outside the owner. There is deliberately no mutex
// here — adding one would invite off-owner calls (D3).
type Board struct {
	W, H     int
	CaptureW int // the width the engine divides by scale_ref (§4.1); 0 in New() defaults to W
	BG       Background
	Pins     []*Pin // definition order; index is stable across Upsert-replace so z-order ties resolve to "later-defined"
	Seq      uint64
	Ring     *EventRing
	dirty    image.Rectangle
	hasDirty bool
}

// DefaultRingCap is the ring capacity New() installs: it matches the plan's
// --max-events default of 4096 so a long `type` step cannot evict the click
// the agent came to read (FM19). Owners that want a different cap assign
// b.Ring = NewEventRing(n) after New() (owner-only field, same goroutine).
const DefaultRingCap = 4096

// New builds an empty board. captureW <= 0 means "unset" and defaults to the
// client width (the window-scope case of §4.2's capture.width). A default
// ring is created so the board is never born unable to record events.
func New(w, h, captureW int, bg Background) *Board {
	if captureW <= 0 {
		captureW = w
	}
	return &Board{
		W: w, H: h, CaptureW: captureW,
		BG:   bg,
		Ring: NewEventRing(DefaultRingCap),
	}
}

// Upsert adds a pin, replacing any existing pin with the same ID *in place*
// (definition order is what breaks ZOrder ties per §4.6, so a replaced pin
// keeps the original slot, not the newest one). Validation is structural
// only; resolving the render rect against CaptureW is the caller's job
// (pin.ResolveRender), so an unresolvable pin is rejected here, not fixed.
func (b *Board) Upsert(p *Pin) error {
	if p == nil {
		return errors.New("board: Upsert(nil)")
	}
	if p.ID == "" {
		return errors.New("board: Upsert: pin has an empty id")
	}
	if p.Src == nil || p.NaturalW <= 0 || p.NaturalH <= 0 {
		return fmt.Errorf("board: Upsert(%q): pin has no source image", p.ID)
	}
	for i, ex := range b.Pins {
		if ex.ID == p.ID {
			b.Pins[i] = p
			return nil
		}
	}
	b.Pins = append(b.Pins, p)
	return nil
}

// Remove deletes the pin with this id; the bool reports whether it existed.
func (b *Board) Remove(id string) bool {
	for i, p := range b.Pins {
		if p.ID == id {
			b.Pins = append(b.Pins[:i], b.Pins[i+1:]...)
			return true
		}
	}
	return false
}

// SetVisible hides/shows a pin without losing its zones (PATCH /pins/{id},
// §4.3). An invisible pin stays in the list (and in definition order) but is
// excluded from painting and from every hit-test (§4.6).
func (b *Board) SetVisible(id string, v bool) error {
	for _, p := range b.Pins {
		if p.ID == id {
			p.Visible = v
			return nil
		}
	}
	return fmt.Errorf("board: SetVisible(%q): no such pin (known: %s)", id, b.pinIDList())
}

// pinIDList names every known id in an error message, per the plan's rule
// that a 404 must name the id AND every known id.
func (b *Board) pinIDList() string {
	if len(b.Pins) == 0 {
		return "none"
	}
	s := ""
	for i, p := range b.Pins {
		if i > 0 {
			s += ","
		}
		s += p.ID
	}
	return s
}

// PinAt returns the topmost *visible* pin whose client rect contains p, or
// nil. Ordering rule shared with HitTest: descending ZOrder, tie -> later
// definition index (see hittest.go).
func (b *Board) PinAt(p image.Point) *Pin {
	pin, _ := b.topPinAt(p)
	return pin
}

// Mark records that r (board pixel coords, half-open like image.Rectangle)
// needs repainting. Successive Marks UNION to the bounding box —
// image.Rectangle.Union is exactly that, so overlapping marks coalesce and a
// repaint covers one contiguous rect instead of N. Empty rects are ignored
// (an empty dirty rect must never force a full repaint).
func (b *Board) Mark(r image.Rectangle) {
	if r.Empty() {
		return
	}
	if !b.hasDirty {
		b.dirty = r
		b.hasDirty = true
		return
	}
	b.dirty = b.dirty.Union(r)
}

// TakeDirty returns the accumulated dirty rect and CLEARS it (the owner
// paints it; §2.3's freshness rule — only a successful Present clears, so
// the owner calls TakeDirty *after* a paint succeeded... it instead peeks via
// the returned value and re-Marks on failure). (zero, false) when clean.
func (b *Board) TakeDirty() (image.Rectangle, bool) {
	if !b.hasDirty {
		return image.Rectangle{}, false
	}
	d := b.dirty
	b.hasDirty = false
	b.dirty = image.Rectangle{}
	return d, true
}

// MarkAll dirties the whole client area (expose of the full window, resize,
// first paint).
func (b *Board) MarkAll() { b.Mark(image.Rect(0, 0, b.W, b.H)) }

// NextSeq hands out the next event sequence number. The choice, stated per
// the task: it POST-INCREMENTs — it returns the value of Seq BEFORE
// incrementing it, so with Seq starting at 0 the first call returns 0 and
// Board.Seq always equals "the next seq that will be issued". Consequences,
// asserted by TestBoardNextSeq:
//
//   - event stamps are e.Seq = b.NextSeq() (0-based, process-monotonic,
//     never reset — not even by POST /reset, §2.1);
//   - /health reports seq = b.Seq, i.e. the seq the NEXT event will get;
//   - EventRing.Since(since) is INCLUSIVE (Seq >= since), so the cursor
//     pattern "since = last health.seq" picks up exactly the events issued
//     after the cursor was read, with no off-by-one.
func (b *Board) NextSeq() uint64 {
	n := b.Seq
	b.Seq = n + 1
	return n
}
