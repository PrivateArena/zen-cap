package project

import (
	"math"
	"testing"
)

func TestFontZoomSizeGuards(t *testing.T) {
	cases := []struct {
		in, want float64
		why      string
	}{
		{0, FontZoomNormal, "0 means ABSENT in the config"},
		{-3, FontZoomNormal, "negative is not a size"},
		{math.NaN(), FontZoomNormal, "NaN must not reach the metric"},
		{0.05, FontZoomMin, "below the band"},
		{9, FontZoomMax, "above the band"},
		{1.35, 1.35, "in the band, untouched"},
		{FontZoomMin, FontZoomMin, "the floor itself"},
		{FontZoomMax, FontZoomMax, "the ceiling itself"},
	}
	for _, c := range cases {
		if got := FontZoomSize(c.in); got != c.want {
			t.Errorf("FontZoomSize(%v) = %v, want %v (%s)", c.in, got, c.want, c.why)
		}
	}
}

// TestFontZoomStepsLandOnRoundNumbers is the reason StepFontZoom rounds: ten
// presses of Ctrl+= from 1.0 must reach exactly the ceiling, and the value the
// config file then shows must be 1.1, not 1.1000000000000001.
func TestFontZoomStepsLandOnRoundNumbers(t *testing.T) {
	want := []float64{1.1, 1.2, 1.3, 1.4, 1.5, 1.6, 1.7, 1.8, 1.9, FontZoomMax}
	c := DefaultConfig()
	for i, w := range want {
		if !c.StepFontZoom(1) {
			t.Fatalf("press %d said nothing moved (zoom %v)", i+1, c.FontZoom)
		}
		if c.FontZoom != w {
			t.Fatalf("after %d presses FontZoom = %v, want %v", i+1, c.FontZoom, w)
		}
	}
	if c.FontZoom != FontZoomMax {
		t.Fatalf("ten presses reached %v, want the ceiling %v", c.FontZoom, FontZoomMax)
	}
	if c.StepFontZoom(1) {
		t.Errorf("a press at the ceiling moved: %v", c.FontZoom)
	}
	if !c.AtFontZoomEdge(1) {
		t.Error("AtFontZoomEdge(+1) is false at the ceiling")
	}
	// And the same run downwards, to the floor.
	for i := 0; i < 14; i++ {
		c.StepFontZoom(-1)
	}
	if c.FontZoom != FontZoomMin {
		t.Fatalf("fourteen presses down reached %v, want the floor %v", c.FontZoom, FontZoomMin)
	}
	if c.StepFontZoom(-1) {
		t.Errorf("a press at the floor moved: %v", c.FontZoom)
	}
	if !c.AtFontZoomEdge(-1) || c.AtFontZoomEdge(1) {
		t.Error("AtFontZoomEdge disagrees with the floor")
	}
	if c.StepFontZoom(0) {
		t.Error("dir 0 is not a direction and must move nothing")
	}
}

func TestFontZoomPercentAndReset(t *testing.T) {
	c := DefaultConfig()
	if c.FontZoomPercent() != 100 {
		t.Fatalf("default = %d%%", c.FontZoomPercent())
	}
	c.FontZoom = 1.3
	if c.FontZoomPercent() != 130 {
		t.Errorf("1.3 printed as %d%%", c.FontZoomPercent())
	}
	c.FontZoom = 0.7
	if c.FontZoomPercent() != 70 {
		t.Errorf("0.7 printed as %d%%", c.FontZoomPercent())
	}
	if !c.ResetFontZoom() {
		t.Error("ResetFontZoom from 70% said nothing moved")
	}
	if c.FontZoom != FontZoomNormal || c.FontZoomPercent() != 100 {
		t.Errorf("after reset: %v (%d%%)", c.FontZoom, c.FontZoomPercent())
	}
	if c.ResetFontZoom() {
		t.Error("a second Ctrl+0 must report no move")
	}
	// The bound prints as its own percent, which is what the edge message quotes.
	if got := FontZoomPercentOf(FontZoomMax); got != 200 {
		t.Errorf("FontZoomPercentOf(max) = %d", got)
	}
	if got := FontZoomPercentOf(9); got != int(FontZoomMax*100) {
		t.Errorf("FontZoomPercentOf(9) = %d, want the clamped %d", got, int(FontZoomMax*100))
	}
}

// TestZoomBandIsTheConfigBand: a hand-written "font_zoom" outside the band is
// clamped to the same two numbers the hotkeys stop on. One source of truth.
func TestZoomBandIsTheConfigBand(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.json"
	if err := writeFile(path, []byte(`{"theme":"light","font_zoom":9}`)); err != nil {
		t.Fatal(err)
	}
	c, _, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.FontZoom != FontZoomMax {
		t.Fatalf("LoadConfig clamped to %v, the hotkeys stop at %v", c.FontZoom, FontZoomMax)
	}
	if !c.AtFontZoomEdge(1) {
		t.Error("a file at the ceiling and Ctrl+= must agree that it is the end")
	}
}
