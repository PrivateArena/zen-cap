package ui

import (
	"testing"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/widget"
)

// The pointer contract for tests (plan §11, gtx_test.go): a widget's hit area
// is recorded during Layout and only becomes queryable when the router has
// framed the ops. So a press is a three-step story — frame a frame, queue the
// press and its release, then lay out again so the widget under the pointer
// consumes them.
//
// WHAT A TEST PASSES A POINT TO: the dialog cards own their geometry, and a
// test that guessed pixel numbers would pass on a card whose buttons moved
// somewhere the pointer never lands. findClicked instead ASKS the router where
// a button is, by hovering (pointer.Move + a frame, then Clickable.Hovered),
// which is the same hit test the press will use.

// hoverAt lays out one frame with the pointer over p and reports whether b
// claims the pointer.
func hoverAt(t *testing.T, u *UI, gtx layout.Context, r *input.Router, frame func(), p f32.Point, b *widget.Clickable) bool {
	t.Helper()
	r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
	u.Update(gtx)
	u.Layout(gtx)
	frame()
	return b.Hovered()
}

// findClicked locates b on the painted frame and returns a point inside it.
// It scans a column near the left edge of the dialog card first (that is
// where the card's first button starts), then a row at the height that found,
// then — only if both fail — a coarse grid. A widget that is not drawn, or
// drawn somewhere the scan cannot reach, returns ok=false: the caller says so
// out loud rather than pressing nothing and calling it a pass.
func findClicked(t *testing.T, u *UI, gtx layout.Context, r *input.Router, frame func(), b *widget.Clickable) (f32.Point, bool) {
	t.Helper()
	x0 := float32(Space.XL+Space.MD) + 2
	for y := 0; y <= 600; y += 6 {
		p := f32.Point{X: x0, Y: float32(y)}
		if hoverAt(t, u, gtx, r, frame, p, b) {
			for x := int(f32.Point{X: x0}.X); x <= 900; x += 4 {
				q := f32.Point{X: float32(x), Y: p.Y}
				if hoverAt(t, u, gtx, r, frame, q, b) {
					return f32.Point{X: q.X + 2, Y: q.Y}, true
				}
			}
			return p, true
		}
	}
	for y := 0; y <= 700; y += 8 {
		for x := 0; x <= 1200; x += 8 {
			p := f32.Point{X: float32(x), Y: float32(y)}
			if hoverAt(t, u, gtx, r, frame, p, b) {
				return p, true
			}
		}
	}
	return f32.Point{}, false
}

// pressClicked lays out a frame, presses b where the router says b is, and
// lays out again so the press is consumed. It returns false (and says so in
// the log) when the widget could not be found.
func pressClicked(t *testing.T, u *UI, gtx layout.Context, r *input.Router, frame func(), b *widget.Clickable) bool {
	t.Helper()
	p, ok := findClicked(t, u, gtx, r, frame, b)
	if !ok {
		t.Logf("pressClicked: the widget is not under any point the scan reached")
		return false
	}
	r.Queue(pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Position: p, Buttons: pointer.ButtonPrimary})
	r.Queue(pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: p, Buttons: pointer.ButtonPrimary})
	u.Update(gtx)
	u.Layout(gtx)
	frame()
	return true
}
