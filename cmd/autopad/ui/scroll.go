package ui

import (
	"image"
	"math"
	"time"

	"gioui.org/f32"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// scroll.go is the thin overlay scrollbar every scroll region in the window
// wears. layout.List scrolls by wheel/drag but paints nothing: without a
// bar the operator cannot see where they are in a long palette or how much
// script is left below the fold. The default material.Scrollbar is a 6dp
// indicator inside a padded track that OCCUPIES space; this one is a 3dp
// pill floating over the content's right edge, painted in the palette's
// separator token (FieldLine) and darkened to Muted while hovered — the
// same hairline language the panes already speak.
//
// Auto-hide: the indicator is PAINTED only while the pointer is on it, a
// drag is in progress, or the region scrolled less than scrollIdle ago; the
// hit area is registered every frame the list is scrollable, so hovering
// the edge always wakes the pill. The hide itself is a visual change with no
// event behind it, so the frame is scheduled with InvalidateCmd{At:} — a
// deadline, never a per-frame poll.
//
// State rule: the widget.Scrollbar and the idle clock live on a scrollState
// field of the UI (one per list, like the layout.List fields themselves).
// Nothing here is constructed per frame — the same rule TestListsAreStoredOnUI
// pins for the lists, and the reason overlayList takes the state by pointer
// from the frame instead of owning one.

// scrollIdle is how long the pill stays painted after the last scroll.
const scrollIdle = 1500 * time.Millisecond

// scrollBarMinor is the indicator's width; the hit track is one dp wider on
// each side, which keeps the target ~5dp while the painted pill stays 3dp.
const (
	scrollBarMinor   unit.Dp = 3
	scrollBarPadding unit.Dp = 1
)

// scrollState is one list's overlay-bar state: the gio scrollbar widget
// (drag/hover bookkeeping), the idle clock, and the last frame's viewport
// fractions (the bar's Update must be told the viewport the drag started
// against, which is the one the list had when the bar was last laid out).
type scrollState struct {
	bar    widget.Scrollbar
	active time.Time
	start  float32
	end    float32
	scroll bool // the content overflowed last frame (the bar is worth laying out)
}

// touch stamps the idle clock and asks for the frame that will hide the bar.
func (st *scrollState) touch(gtx layout.Context) {
	if gtx.Now.IsZero() {
		return // the synthetic test gtx has no clock: stay deterministic
	}
	st.active = gtx.Now
	gtx.Execute(op.InvalidateCmd{At: gtx.Now.Add(scrollIdle)})
}

// painted reports whether the pill is visible this frame. A zero clock (the
// headless test gtx) means "always": a test must not depend on a clock.
func (st *scrollState) painted(gtx layout.Context) bool {
	if gtx.Now.IsZero() {
		return true
	}
	if st.bar.IndicatorHovered() || st.bar.Dragging() {
		return true
	}
	return gtx.Now.Before(st.active.Add(scrollIdle))
}

// barStyle is the house scrollbar: no visible track, a 3dp rounded pill in
// the separator token, Muted while hovered, and the palette's own ink.
func (u *UI) barStyle(gtx layout.Context, st *scrollState) material.ScrollbarStyle {
	pal := u.pal
	sb := material.Scrollbar(u.th, &st.bar)
	sb.Track.Color = Transparent
	sb.Track.MajorPadding = 2
	sb.Track.MinorPadding = scrollBarPadding
	sb.Indicator.MinorWidth = scrollBarMinor
	sb.Indicator.MajorMinLen = 18
	sb.Indicator.CornerRadius = scrollBarMinor / 2
	sb.Indicator.Color = pal.FieldLine
	sb.Indicator.HoverColor = pal.Muted
	if !st.painted(gtx) {
		// Register the hit area but paint nothing: the pill wakes on hover.
		sb.Indicator.Color = Transparent
	}
	return sb
}

// viewportFractions is fromListPosition's arithmetic, public gioui version:
// where the viewport sits on the content, as floats in [0,1].
func viewportFractions(pos layout.Position, count int) (float32, float32) {
	if count <= 0 || pos.Length <= 0 {
		return 0, 1
	}
	itemLen := float32(pos.Length) / float32(count)
	start := (float32(pos.First)*itemLen + float32(pos.Offset)) / float32(pos.Length)
	end := (float32(pos.First+pos.Count)*itemLen + float32(pos.OffsetLast)) / float32(pos.Length)
	clamp01 := func(v float32) float32 {
		if v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	}
	return clamp01(start), clamp01(end)
}

// overlayList lays out one of the frame's stored lists over count items and
// paints the overlay bar on its right edge. It is the ONLY place a pane's
// list may be laid out: the bar state and the list stay frame-owned, and a
// drag of the pill scrolls the list (the list's own wheel handling is
// untouched, so the caret rule and TestListsAreStoredOnUI cannot drift).
func (u *UI) overlayList(gtx layout.Context, lst *layout.List, st *scrollState, count int, el layout.ListElement) layout.Dimensions {
	// A drag of the pill from the PREVIOUS frame becomes a scroll of the
	// list in this one. Scrollbar.ScrollDistance is a fraction of the
	// scrollable range; the list's Position.Offset is the same quantity
	// the wheel handler moves, in pixels of content.
	if d := st.bar.ScrollDistance(); d != 0 && st.scroll {
		span := float32(lst.Position.Length - gtx.Constraints.Max.Y)
		if span < 0 {
			span = 0
		}
		// Position.Offset is "the distance from the leading edge to the child
		// at index First" (layout/list.go): dragging the pill DOWN scrolls the
		// content DOWN, which is Offset growing.
		lst.Position.Offset += int(math.Round(float64(d) * float64(span)))
		st.touch(gtx)
	}
	first0, off0 := lst.Position.First, lst.Position.Offset
	dims := layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y = 0
			return lst.Layout(gtx, count, el)
		}),
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			if !st.scroll {
				return layout.Dimensions{}
			}
			sb := u.barStyle(gtx, st)
			track := gtx.Dp(scrollBarMinor + 2*scrollBarPadding)
			tracker := op.Affine(f32.Affine2D{}.Offset(f32.Pt(float32(gtx.Constraints.Max.X-track), 0))).Push(gtx.Ops)
			defer tracker.Pop()
			gtx.Constraints.Min = image.Point{}
			return sb.Layout(gtx, layout.Vertical, st.start, st.end)
		}),
	)
	if first0 != lst.Position.First || off0 != lst.Position.Offset {
		st.touch(gtx)
	}
	// The viewport the bar will be told about NEXT frame (its Update runs
	// during the bar's Layout above, against the PREVIOUS frame's numbers —
	// the same one-frame lag gioui's own widget.List has).
	st.start, st.end = viewportFractions(lst.Position, count)
	st.scroll = lst.Position.First+lst.Position.Count < count || lst.Position.First > 0 ||
		lst.Position.Count < count
	return dims
}
