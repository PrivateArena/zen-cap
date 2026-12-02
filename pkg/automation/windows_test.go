package automation

import (
	"bytes"
	"encoding/json"
	"image"
	"testing"
)

// Headless coverage for the fully_visible flag (windows.go): the predicate itself,
// and its agreement with pkg/target's visible-clip rule. The live half — that the
// flag is computed from the CLIENT rect of a real window — is in windows_live_test.go.

func TestClientFullyVisibleAgreesWithVisibleClip(t *testing.T) {
	// AGENTS.md: the window listing shows the decorated FRAME, but capture and input
	// use the CLIENT area, and X can only read pixels it is displaying — so the flag
	// must follow the client rectangle, and it must mean exactly what pkg/target's
	// visibleClip means: the capture reads the whole client area iff the flag is true.
	const sw, sh = 1280, 800
	screen := image.Rect(0, 0, sw, sh)
	cases := []struct {
		g    WindowGeom
		want bool
		why  string
	}{
		{WindowGeom{X: 0, Y: 0, W: 100, H: 100}, true, "origin corner"},
		{WindowGeom{X: 0, Y: 0, W: sw, H: sh}, true, "exactly the screen"},
		{WindowGeom{X: sw - 100, Y: sh - 100, W: 100, H: 100}, true, "flush with the bottom-right corner"},
		{WindowGeom{X: -30, Y: 300, W: 500, H: 100}, false, "hangs off the left edge"},
		{WindowGeom{X: 400, Y: 0, W: 500, H: 1030}, false, "taller than the screen (the 500x1030 case from AGENTS.md)"},
		{WindowGeom{X: sw - 99, Y: 0, W: 100, H: 100}, false, "one pixel over the right edge"},
		{WindowGeom{X: 0, Y: sh, W: 100, H: 100}, false, "entirely below the screen"},
	}
	for _, c := range cases {
		// pkg/target's visibleClip predicate: fully iff the client rect's
		// intersection with the screen equals the rect (x11.go: clip.Eq(r)).
		r := image.Rect(c.g.X, c.g.Y, c.g.X+c.g.W, c.g.Y+c.g.H)
		clipRule := r.Intersect(screen).Eq(r)
		if clipRule != c.want {
			t.Fatalf("fixture %s (%v): the test's own expectation disagrees with the clip rule", c.why, c.g)
		}
		if got := clientFullyVisible(c.g, sw, sh); got != c.want {
			t.Errorf("clientFullyVisible(%v, %d, %d) = %v, want %v (%s)", c.g, sw, sh, got, c.want, c.why)
		}
	}
}

func TestFullyVisibleJSONFieldName(t *testing.T) {
	// GET /windows and the window steps serve this flag to agents as fully_visible;
	// a rename would silently break the documented contract.
	b, err := json.Marshal(WindowInfo{FullyVisible: true})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"fully_visible":true`)) {
		t.Errorf("marshalled WindowInfo = %s, want it to carry \"fully_visible\":true", b)
	}
}
