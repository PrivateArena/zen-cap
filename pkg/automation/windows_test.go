package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"

	"github.com/jezek/xgbutil"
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

// fakeDesktop is the whole fake "session" the two exported resolvers are pinned
// against. pkg/display's enumeration (which already dropped InputOnly helpers
// and zero-size windows from BOTH passes — the filter lives in
// enumerateWindows, one code path for mapped and unmapped) produces this shape;
// the fake listers below stand in for it so the selection rule can be tested
// without an X server.
//
// The geometry is the trap: the minimized "Pixel 3a archived" (0x40) is LARGER
// than any mapped window, so an implementation that consulted the unmapped
// listing first, or merged the two listings before picking the largest match,
// would return 0x40 where the pinned rule returns the largest MAPPED match.
var fakeDesktop = struct {
	mapped   []WindowInfo
	unmapped []WindowInfo
}{
	mapped: []WindowInfo{
		{ID: 0x10, Title: "Pixel 3a", Class: "scrcpy", MapState: "viewable", Geometry: WindowGeom{W: 300, H: 600}},
		{ID: 0x20, Title: "Pixel 3a mirror", Class: "scrcpy", MapState: "viewable", Geometry: WindowGeom{W: 500, H: 1030}},
		{ID: 0x30, Title: "Firefox", Class: "firefox", MapState: "viewable", Geometry: WindowGeom{W: 1200, H: 800}, PID: 7},
	},
	unmapped: []WindowInfo{
		{ID: 0x10, Title: "Pixel 3a", Class: "scrcpy", MapState: "viewable", Geometry: WindowGeom{W: 300, H: 600}},
		{ID: 0x20, Title: "Pixel 3a mirror", Class: "scrcpy", MapState: "viewable", Geometry: WindowGeom{W: 500, H: 1030}},
		{ID: 0x30, Title: "Firefox", Class: "firefox", MapState: "viewable", Geometry: WindowGeom{W: 1200, H: 800}, PID: 7},
		{ID: 0x40, Title: "Pixel 3a zz-archived", Class: "scrcpy", MapState: "unmapped", Geometry: WindowGeom{W: 900, H: 1400}},
		{ID: 0x50, Title: "Pixel 3a zz-stale", Class: "scrcpy", MapState: "unmapped", Geometry: WindowGeom{W: 200, H: 400}},
	},
}

// TestFindWindowAndResolveWindowDifferOnlyByPolicy is the anti-drift pin of
// ITEM 5: FindWindow (HTTP) and ResolveWindow (YAML) are the SAME matcher —
// same filtered listing, same largest-match rule — and may differ ONLY in the
// WindowPolicy. A fork of the matching/filtering logic changes one wrapper's
// answer here without changing the other's, and fails this table.
func TestFindWindowAndResolveWindowDifferOnlyByPolicy(t *testing.T) {
	xu := &xgbutil.XUtil{} // non-nil: the fake listers never touch it
	cases := []struct {
		name  string
		class string
		title string
		// wantFind / wantResolve are the ids each wrapper must return;
		// 0 means "must be a miss".
		wantFind    uint32
		wantResolve uint32
	}{
		{
			// Both wrappers must agree whenever a mapped window matches —
			// including preferring the largest MAPPED match (0x20) over the
			// larger minimized one (0x40).
			name: "mapped match wins for both", class: "", title: "Pixel 3a",
			wantFind: 0x20, wantResolve: 0x20,
		},
		{
			// The ONLY permitted difference: a minimized-only match is a
			// miss for MappedOnly and a hit for AllowMinimized.
			name: "minimized-only title", class: "", title: "archived",
			wantFind: 0, wantResolve: 0x40,
		},
		{
			// The fallback pass itself applies the same largest-match rule:
			// "zz-" matches only the two minimized windows, and the pick is
			// the larger 0x40 — not first-in-listing.
			name: "largest minimized wins the fallback", class: "", title: "zz-",
			wantFind: 0, wantResolve: 0x40,
		},
		{
			name: "class matches everything scrcpy", class: "scrcpy", title: "",
			wantFind: 0x20, wantResolve: 0x20,
		},
		{
			name: "no match anywhere", class: "", title: "no-such-window",
			wantFind: 0, wantResolve: 0,
		},
		{
			name: "pid-only is FindWindow's", class: "", title: "",
			wantFind: 0x30, wantResolve: 0, // ResolveWindow refuses an empty selector
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			SetWindowListingForTest(
				func(*xgbutil.XUtil) ([]WindowInfo, error) { return fakeDesktop.mapped, nil },
				func(*xgbutil.XUtil) ([]WindowInfo, error) { return fakeDesktop.unmapped, nil },
				func() {
					sel := &WindowTarget{Title: tc.title, Class: tc.class}

					info, err := FindWindow(xu, tc.class, tc.title, pidFor(tc.name))
					checkID(t, "FindWindow", info, err, tc.wantFind)

					id, err := ResolveWindow(xu, sel)
					if tc.name == "pid-only is FindWindow's" {
						// ResolveWindow's own guard, not the matcher.
						if err == nil {
							t.Errorf("ResolveWindow accepted an empty selector: id=0x%x", id)
						}
						return
					}
					if tc.wantResolve == 0 {
						if err == nil {
							t.Errorf("ResolveWindow = 0x%x, want a miss", id)
						}
						return
					}
					if err != nil {
						t.Fatalf("ResolveWindow: %v", err)
					}
					if id != tc.wantResolve {
						t.Errorf("ResolveWindow = 0x%x, want 0x%x", id, tc.wantResolve)
					}
				},
			)
		})
	}
}

func pidFor(name string) int {
	if name == "pid-only is FindWindow's" {
		return 7
	}
	return 0
}

func checkID(t *testing.T, who string, info WindowInfo, err error, want uint32) {
	t.Helper()
	if want == 0 {
		if err == nil {
			t.Errorf("%s = 0x%x, want a miss", who, info.ID)
		}
		return
	}
	if err != nil {
		t.Fatalf("%s: %v", who, err)
	}
	if info.ID != want {
		t.Errorf("%s = 0x%x, want 0x%x", who, info.ID, want)
	}
}

// TestFindWindowNeverConsultsTheUnmappedListing pins the policy from the
// inside: MappedOnly must not even LOOK at the unmapped enumeration, so a
// flipped constant cannot quietly make the HTTP path lenient.
func TestFindWindowNeverConsultsTheUnmappedListing(t *testing.T) {
	unmappedCalls := 0
	SetWindowListingForTest(
		func(*xgbutil.XUtil) ([]WindowInfo, error) { return fakeDesktop.mapped, nil },
		func(*xgbutil.XUtil) ([]WindowInfo, error) { unmappedCalls++; return fakeDesktop.unmapped, nil },
		func() {
			if _, err := FindWindow(&xgbutil.XUtil{}, "", "archived", 0); err == nil {
				t.Errorf("FindWindow matched a minimized-only selector")
			}
		},
	)
	if unmappedCalls != 0 {
		t.Errorf("FindWindow consulted the unmapped listing %d times; MappedOnly must not read it at all", unmappedCalls)
	}
}

// TestEnumerationFailureIsNotAMiss pins defect D: a FAILING window listing
// (dead X connection, X I/O error) must not answer like a selector miss.
// Before the fix, matchListing swallowed the listing error "like the old
// lookupSelector", so a dead connection produced the not-found message
// "no window matching …" — which api.go's retry loop then polled for its
// whole 5 s timeout, and which an agent would act on by re-enumerating a
// server that is gone. The error now carries ErrWindowEnumeration, and the
// not-found text must NOT appear.
func TestEnumerationFailureIsNotAMiss(t *testing.T) {
	dead := errors.New("x: connection has gone down")
	xu := &xgbutil.XUtil{} // non-nil; the fake listers never touch it
	deadMapped := func(*xgbutil.XUtil) ([]WindowInfo, error) { return nil, dead }
	okMapped := func(*xgbutil.XUtil) ([]WindowInfo, error) { return fakeDesktop.mapped, nil }
	okUnmapped := func(*xgbutil.XUtil) ([]WindowInfo, error) { return fakeDesktop.unmapped, nil }
	sel := &WindowTarget{Title: "archived"} // matches ONLY the unmapped listing

	t.Run("mapped pass fails under both policies", func(t *testing.T) {
		SetWindowListingForTest(deadMapped, okUnmapped, func() {
			_, err := FindWindow(xu, "", "archived", 0) // MappedOnly
			if !errors.Is(err, ErrWindowEnumeration) {
				t.Errorf("FindWindow on a dead listing = %v, want an ErrWindowEnumeration", err)
			}
			if err != nil && strings.Contains(err.Error(), "no window matching") {
				t.Errorf("a dead connection answered as a selector miss: %v", err)
			}
			_, err = ResolveWindow(xu, sel) // AllowMinimized: must not fall through
			if !errors.Is(err, ErrWindowEnumeration) {
				t.Errorf("ResolveWindow on a dead mapped listing = %v, want an ErrWindowEnumeration", err)
			}
		})
	})

	t.Run("unmapped pass fails after a mapped miss", func(t *testing.T) {
		// Nothing mapped matches "archived"-gone; the fallback enumeration dies.
		SetWindowListingForTest(func(*xgbutil.XUtil) ([]WindowInfo, error) {
			return []WindowInfo{{ID: 0x30, Title: "Firefox", Class: "firefox", MapState: "viewable", Geometry: WindowGeom{W: 1200, H: 800}}}, nil
		}, deadMapped, func() {
			_, err := ResolveWindow(xu, &WindowTarget{Title: "archived"})
			if !errors.Is(err, ErrWindowEnumeration) {
				t.Errorf("ResolveWindow on a dead unmapped listing = %v, want an ErrWindowEnumeration", err)
			}
			if err != nil && strings.Contains(err.Error(), "no window matching") {
				t.Errorf("a dead fallback enumeration answered as a selector miss: %v", err)
			}
		})
	})

	t.Run("a completed enumeration still answers not-found", func(t *testing.T) {
		SetWindowListingForTest(okMapped, okUnmapped, func() {
			_, err := FindWindow(xu, "", "no-such-window", 0)
			if errors.Is(err, ErrWindowEnumeration) {
				t.Errorf("a real miss was reported as an enumeration failure: %v", err)
			}
			if err == nil || !strings.Contains(err.Error(), "no window matching") {
				t.Errorf("a completed, empty enumeration must keep the not-found message: %v", err)
			}
		})
	})
}
