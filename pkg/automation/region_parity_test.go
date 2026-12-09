package automation

import (
	"testing"

	"autodsl"
)

// TestRegionShorthandsMatchEngine is the plan-step-6 parity gate for the region
// split, hardened per review finding R8: pkg/autodsl.ParseRegionSyntax owns the
// grammar, autodsl.Region.ToPixels owns the uneven-halves arithmetic (the ONE
// copy — finder.ParseRegion and this test both go through it), and the
// composition must answer EXACTLY what the single pre-move function answered —
// for every shorthand, on odd and even haystacks (the odd ones are where the
// unequal-halves rule bites). The expected rectangles here restate the PRE-MOVE
// formulas (lw=hW/2, rw=hW-lw, th=hH/2, bh=hH-th) independently of ToPixels's
// code, so this test fails if the arithmetic drifts in either direction.
func TestRegionShorthandsMatchEngine(t *testing.T) {
	sizes := []struct{ w, h int }{
		{1280, 800}, // even/even
		{101, 51},   // odd/odd
		{100, 51},   // even/odd
		{101, 50},   // odd/even
		{1, 1},      // the degenerate screen: halves are 0 and 1
	}
	shorthands := []string{"FULL", "SCREEN", "TL", "TR", "BL", "BR", "HL", "HR", "HT", "HB"}
	for _, sz := range sizes {
		lw, th := sz.w/2, sz.h/2
		rw, bh := sz.w-lw, sz.h-th
		// expected per the pre-move switch in finder.go
		want := map[string][4]int{
			"FULL":   {0, 0, sz.w, sz.h},
			"SCREEN": {0, 0, sz.w, sz.h},
			"TL":     {0, 0, lw, th},
			"TR":     {lw, 0, rw, th},
			"BL":     {0, th, lw, bh},
			"BR":     {lw, th, rw, bh},
			"HL":     {0, 0, lw, sz.h},
			"HR":     {lw, 0, rw, sz.h},
			"HT":     {0, 0, sz.w, th},
			"HB":     {0, th, sz.w, bh},
		}
		for _, name := range shorthands {
			x, y, w, h, err := ParseRegion(name, sz.w, sz.h)
			gotd := [4]int{x, y, w, h}
			if err != nil {
				t.Errorf("ParseRegion(%q, %d, %d): %v", name, sz.w, sz.h, err)
				continue
			}
			if gotd != want[name] {
				t.Errorf("engine ParseRegion(%q, %dx%d) = %v, want %v", name, sz.w, sz.h, gotd, want[name])
			}
			// The other half of the parity: the DSL's own resolver, production
			// code — ParseRegionSyntax's Region resolved by Region.ToPixels.
			r, err := autodsl.ParseRegionSyntax(name)
			if err != nil {
				t.Errorf("autodsl.ParseRegionSyntax(%q): %v", name, err)
				continue
			}
			if !r.Shorthand {
				t.Errorf("ParseRegionSyntax(%q) did not mark it a shorthand", name)
				continue
			}
			xx, yy, ww, hh := r.ToPixels(sz.w, sz.h)
			if got := [4]int{xx, yy, ww, hh}; got != want[name] {
				t.Errorf("autodsl ParseRegionSyntax+ToPixels for %q on %dx%d = %v, want %v", name, sz.w, sz.h, got, want[name])
			}
		}
	}
}

// TestParseRegionSyntaxRejectsWhatTheEngineRejects pins the error half: the
// messages an author sees for a bad region must be the ones the engine has
// always printed (the numeric refusals quote the capture, so they are checked
// against ParseRegion; the grammar refusal is pure syntax).
func TestParseRegionSyntaxRejectsWhatTheEngineRejects(t *testing.T) {
	if _, err := autodsl.ParseRegionSyntax("middle"); err == nil || err.Error() != `invalid region format: "MIDDLE"` {
		t.Errorf("shorthand-less input: got %v", err)
	}
	if _, err := autodsl.ParseRegionSyntax("  full "); err != nil {
		t.Errorf("surrounding space is trimmed, like the engine: %v", err)
	}
	if _, err := autodsl.ParseRegionSyntax("1,2,3"); err == nil || err.Error() != `invalid region format: "1,2,3"` {
		t.Errorf("three numbers: got %v", err)
	}
	if _, err := autodsl.ParseRegionSyntax("a,2,3,4"); err == nil || err.Error() != `strconv.Atoi: parsing "A": invalid syntax` {
		t.Errorf("Atoi errors stay unwrapped on the UPPERCASED text (the engine uppercased before Atoi, and its error quoted \"A\"): got %v", err)
	}
	if _, _, _, _, err := ParseRegion("0,0,0,10", 100, 100); err == nil || err.Error() !=
		`invalid region "0,0,0,10": extent 0x10, want positive width and height (capture is 100x100)` {
		t.Errorf("extent refusal changed: %v", err)
	}
	if _, _, _, _, err := ParseRegion("200,0,10,10", 100, 100); err == nil || err.Error() !=
		`invalid region "200,0,10,10": does not intersect the 100x100 capture` {
		t.Errorf("intersection refusal changed: %v", err)
	}
}
