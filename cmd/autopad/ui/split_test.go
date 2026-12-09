package ui

import (
	"math"
	"testing"
)

// TestClampFraction: the plan's [0.08, 0.50] band — the same band
// project.LoadConfig clamps the persisted splits into, so a dragged value
// that survives a restart cannot land outside it.
func TestClampFraction(t *testing.T) {
	tests := []struct{ in, want float64 }{
		{0.18, 0.18}, // inside, untouched
		{splitMin, splitMin},
		{splitMax, splitMax},
		{0.0, splitMin},   // a zero value is not "leftmost", it is unset
		{0.079, splitMin}, // just below
		{0.501, splitMax}, // just above
		{1.0, splitMax},   // the whole window is not a pane
		{-3, splitMin},    // negative drags clamp, they do not wrap
		{math.NaN(), splitDefault},
		{math.Inf(1), splitDefault},
		{math.Inf(-1), splitDefault},
	}
	for _, tc := range tests {
		if got := clampFraction(tc.in); got != tc.want {
			t.Errorf("clampFraction(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestSplitNeedsPress: laying a handle out on a synthetic gtx with no input
// must change NOTHING — no events means no drag means no moved pane. A
// handle that drifted (or snapped on layout) would move the operator's
// window under the first stray frame.
func TestSplitNeedsPress(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	s := &Splitter{Width: gtx.Constraints.Max.X, Pal: ResolveTheme(DefaultTheme)}
	frac := 0.18
	d := s.Layout(gtx, &frac)
	if frac != 0.18 {
		t.Errorf("an unpressed handle moved the pane: 0.18 → %v", frac)
	}
	if s.pressing {
		t.Error("the handle thinks it is pressed")
	}
	if s.JustReleased {
		t.Error("JustReleased fired without a press")
	}
	if d.Size.X != gtx.Dp(SplitWidth) || d.Size.Y == 0 {
		t.Errorf("handle sized %v, want %d wide and full height", d.Size, gtx.Dp(SplitWidth))
	}
	// A second frame with no input changes nothing either.
	done()
	s.Layout(gtx, &frac)
	if frac != 0.18 || s.pressing || s.JustReleased {
		t.Errorf("second frame without input moved the handle: frac=%v pressing=%v released=%v",
			frac, s.pressing, s.JustReleased)
	}
}
