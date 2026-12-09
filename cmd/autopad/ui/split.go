package ui

import (
	"image"
	"math"

	"gioui.org/f32"
	"gioui.org/gesture"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"

	"gioui.org/unit"
)

// SplitWidth is the hit strip of a split handle: 6 dp (plan §8 F4 row).
const SplitWidth unit.Dp = 6

// splitMin/splitMax are the plan's clamp band for a split fraction (E2: the
// same band project.LoadConfig clamps the config into — one rule, two
// places that must agree; TestClampFraction pins it).
const (
	splitMin     = 0.08
	splitMax     = 0.50
	splitDefault = 0.18
)

// clampFraction keeps a pane between readable and dominant: a pane below 8 %
// of the window is a hairline you cannot aim at, and no pane deserves half
// the window in a three-pane editor.
func clampFraction(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return splitDefault
	}
	if f < splitMin {
		return splitMin
	}
	if f > splitMax {
		return splitMax
	}
	return f
}

// Splitter is one draggable split handle between two panes.
//
// It moves ONLY the *float64 it is handed, and only while a press is in
// progress (TestSplitNeedsPress): it never reaches for the Config — the
// frame persists the fraction when JustReleased flips (paneRow in app.go).
//
// v0.10.1 note: there is no layout.Area in this Gio version; the drag
// primitive is gioui.org/gesture.Drag, whose Add registers the CURRENT clip
// area as its hit region — which is why Add runs under the strip's
// clip.Rect below.
type Splitter struct {
	pressing bool

	// Pal is set by the frame before every Layout (the skill: a drawing
	// struct stores the Palette VALUE and derives at draw time).
	Pal Palette

	// hover is the resize-cursor and wash bookkeeping: the strip is a hit
	// target before it is a painted line, so the pointer answers it with
	// ShapeWResizeE and the hairline wakes to HoverWash.
	hover    gesture.Hover
	hovering bool

	// Width is the FULL window width in px, set by the frame before each
	// Layout: the handle converts a pixel drag into a fraction of the
	// window, not of its own 6 dp.
	Width int

	drag      gesture.Drag
	start     f32.Point
	startFrac float64

	// JustReleased is true for the frame after a press ends; the frame
	// persists the config then and clears it.
	JustReleased bool
}

// Layout draws the handle and processes one drag step. frac is clamped into
// [0.08, 0.50] on every write.
func (s *Splitter) Layout(gtx layout.Context, frac *float64) layout.Dimensions {
	width := gtx.Dp(SplitWidth)
	height := gtx.Constraints.Max.Y
	if height == 0 {
		height = gtx.Constraints.Min.Y
	}
	size := image.Point{X: width, Y: height}

	// Register the drag region under the strip's own clip, then draw.
	st := clip.Rect(image.Rect(0, 0, width, height)).Push(gtx.Ops)
	s.drag.Add(gtx.Ops)
	s.hover.Add(gtx.Ops)
	if s.drag.Pressed() {
		s.pressing = true
	}

	// Hover: gesture.Hover reports whether the pointer sits on the clip area
	// Add registered just above (the whole 6 dp strip), and the cursor op
	// below is recorded under that same clip. The resize cursor v0.10.1
	// offers for a vertical divider is CursorColResize — "a vertical bar
	// with arrows pointing east and west", exactly the promise a pane split
	// makes.
	s.hovering = s.hover.Update(gtx.Source)
	if s.hovering || s.pressing {
		pointer.CursorColResize.Add(gtx.Ops)
	}

	// Paint: the 6 dp hit strip answers the pointer — HoverWash while the
	// cursor is on it, the FieldLine hairline always, Accent for the whole
	// strip while held: the handle says what it is answering.
	if s.hovering && !s.pressing {
		paintRect(gtx, image.Rect(0, 0, width, height), s.Pal.Hover())
	}
	lineCol := s.Pal.FieldLine
	if s.pressing {
		lineCol = s.Pal.Accent
	}
	stroke := gtx.Dp(Space.XXS)
	off := (width - stroke) / 2
	if s.pressing {
		stroke = gtx.Dp(1) + gtx.Dp(1)
		off = (width - stroke) / 2
	}
	line := clip.Rect(image.Rect(off, 0, off+stroke, size.Y)).Push(gtx.Ops)
	paint.Fill(gtx.Ops, lineCol)
	line.Pop()
	st.Pop()

	// Drain the gesture. Drag events report the position in this area's
	// coordinates; the fraction moves from where the PRESS started, so a
	// fast drag cannot accumulate drift or bounce at the clamp.
	for {
		ev, ok := s.drag.Update(gtx.Metric, gtx.Source, gesture.Horizontal)
		if !ok {
			break
		}
		switch ev.Kind {
		case pointer.Press:
			s.pressing = true
			s.start = ev.Position
			s.startFrac = clampFraction(*frac)
		case pointer.Drag:
			if !s.pressing || s.Width <= 0 {
				continue
			}
			dx := float64(ev.Position.X - s.start.X)
			*frac = clampFraction(s.startFrac + dx/float64(s.Width))
		case pointer.Release, pointer.Cancel:
			if s.pressing {
				s.pressing = false
				s.JustReleased = true
			}
		}
	}
	return layout.Dimensions{Size: size}
}
