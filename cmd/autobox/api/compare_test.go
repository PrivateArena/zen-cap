// compare_test.go — the fidelity gate itself (plan §6 FM2/FM15, README §8.14).
//
// DEFECT 1 (measured before the fix, `./box.sh compare zone=claim_btn` on the
// live 372×800 board):
//
//	GET /compare?rect=279,210,61,11  ->  {"identical":true,"rect":[0,0,0,0],"diff_pixels":0}
//	GET /compare?zone=claim_btn       ->  the same vacuous answer
//
// because xwindow.Readback answers with a LOCALLY bounded *image.RGBA
// (bounds (0,0,dx,dy), xwindow/readback.go:30) while compare intersected and
// indexed in CLIENT space: any rect not starting at (0,0) intersected to
// nothing and reported "identical" over zero pixels. These tests pin the
// fixed contract: the rect that was compared is reported, a rect that is not
// at the origin really compares dx*dy pixels, and a rect with no pixel inside
// the client area is a 400.
package api

import (
	"image"
	"image/color"
	"net/http"
	"strings"
	"testing"

	"autobox/spec"
)

// bannerPNG is a 10×6 pin painted at a NON-zero client position, with a zone
// ("claim_btn") covering the whole pin in source px.
const (
	bannerW, bannerH = 10, 6
	bannerX, bannerY = 20, 12
)

// bannerPin lays the pin down and declares its zone, returning the client
// rect the zone maps to (which, at fit none + scale 1, is the pin's rect).
func (e *testEnv) bannerPin(t *testing.T) ViewPin {
	t.Helper()
	var vp ViewPin
	e.mustStatus2(http.MethodPost, "/pins", map[string]any{
		"id":          "banner",
		"image_b64":   pngB64(t, bannerW, bannerH, color.RGBA{0x80, 0x40, 0x20, 0xff}),
		"at":          []int{bannerX, bannerY},
		"fit":         "none",
		"scale_ref_w": bannerW,
	}, http.StatusOK, &vp)
	e.mustStatus(http.MethodPost, "/zones", map[string]any{
		"pin_id": "banner",
		"zone":   map[string]any{"id": "claim_btn", "rect": []int{0, 0, bannerW, bannerH}},
	}, http.StatusOK)
	e.mustStatus2(http.MethodGet, "/pins/banner", nil, http.StatusOK, &vp)
	return vp
}

// TestCompareZoneComparesTheZonesPixels is the plan's headline gate: one
// `?zone=claim_btn` must diff the BUTTON's pixels. The fake's readback differs
// from the composited content ONLY inside the banner rect (the damage helper),
// so an answer of identical:true can only come from comparing nothing.
func TestCompareZoneComparesTheZonesPixels(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	vp := e.bannerPin(t)
	want := image.Rect(bannerX, bannerY, bannerX+bannerW, bannerY+bannerH)
	if got := vp.Zones[0].RectClient; !intSliceEq(got, []int{bannerX, bannerY, bannerW, bannerH}) {
		t.Fatalf("zone client rect = %v, want [%d %d %d %d]", got, bannerX, bannerY, bannerW, bannerH)
	}
	// Sanity: before the damage the two sides agree, pixel for pixel.
	var before Compare
	e.mustStatus2(http.MethodGet, "/compare?zone=claim_btn", nil, http.StatusOK, &before)
	if !before.Identical || before.DiffPixels != 0 {
		t.Fatalf("undamaged board must compare identical: %+v", before)
	}
	if !intSliceEq(before.Rect, []int{bannerX, bannerY, bannerW, bannerH}) {
		t.Fatalf("the undamaged answer must still name the rect it compared: %+v", before)
	}

	e.fake.damage(want, color.RGBA{0xff, 0x00, 0x00, 0xff})

	var c Compare
	e.mustStatus2(http.MethodGet, "/compare?zone=claim_btn", nil, http.StatusOK, &c)
	if c.Identical {
		t.Errorf("GET /compare?zone=claim_btn reported identical over a banner whose every pixel was changed: %+v", c)
	}
	if c.DiffPixels != bannerW*bannerH {
		t.Errorf("diff_pixels = %d, want %d (every pixel of the zone's rect)", c.DiffPixels, bannerW*bannerH)
	}
	if want4 := []int{bannerX, bannerY, bannerW, bannerH}; !intSliceEq(c.Rect, want4) {
		t.Errorf("rect = %v, want the CLIENT rect that was compared %v", c.Rect, want4)
	}
	if c.MaxChannelDiff == 0 {
		t.Errorf("max_channel_diff = 0 on a board that differs: %+v", c)
	}
}

// TestCompareRectNotAtOrigin counts the pixels a non-origin rect compares:
// before the fix ANY such rect compared zero.
func TestCompareRectNotAtOrigin(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.bannerPin(t)
	// Damage a 4×3 block that does NOT touch the origin and is NOT the whole
	// client area: only a rect covering it can see it.
	dmg := image.Rect(8, 6, 8+4, 6+3)
	e.fake.damage(dmg, color.RGBA{0x00, 0xff, 0x00, 0xff})

	cases := []struct {
		query      string
		wantRect   []int
		wantDiff   int
		wantSame   bool
		wantStatus int
	}{
		// exactly the damaged rect: every compared pixel differs
		{"?rect=8,6,4,3", []int{8, 6, 4, 3}, 12, false, http.StatusOK},
		// a bigger rect that contains it: 12 of 200 compared pixels differ
		{"?rect=4,2,20,10", []int{4, 2, 20, 10}, 12, false, http.StatusOK},
		// same size, shifted off the damage: compares 12 px, none differ
		{"?rect=30,30,4,3", []int{30, 30, 4, 3}, 0, true, http.StatusOK},
		// the origin case that always worked, as the control
		{"?rect=0,0,64,48", []int{0, 0, 64, 48}, 12, false, http.StatusOK},
		// a rect fully outside the client area is a 400, never an empty diff
		{"?rect=200,200,4,4", nil, 0, false, http.StatusBadRequest},
		// a rect starting inside but hanging off the edge: clamped, and the
		// reply says so AND reports the clamped rect it compared
		{"?rect=60,44,10,10", []int{60, 44, 4, 4}, 0, true, http.StatusOK},
	}
	for _, c := range cases {
		t.Run(c.query, func(t *testing.T) {
			var got Compare
			code, raw := e.doJSON(http.MethodGet, "/compare"+c.query, nil, &got)
			if code != c.wantStatus {
				t.Fatalf("status %d want %d: %s", code, c.wantStatus, raw)
			}
			if c.wantStatus != http.StatusOK {
				if !strings.Contains(string(raw), "shares no pixel") {
					t.Fatalf("400 must name the client-area bound: %s", raw)
				}
				return
			}
			if !intSliceEq(got.Rect, c.wantRect) {
				t.Errorf("rect = %v, want %v", got.Rect, c.wantRect)
			}
			if got.DiffPixels != c.wantDiff {
				t.Errorf("diff_pixels = %d, want %d (a rect not at the origin must compare dx*dy pixels)", got.DiffPixels, c.wantDiff)
			}
			if got.Identical != c.wantSame {
				t.Errorf("identical = %v, want %v: %+v", got.Identical, c.wantSame, got)
			}
		})
	}
}

// TestCompareRectCountIsTheWholeRect pins "compares dx*dy pixels" as a NUMBER:
// damage every pixel of a 30×20 rect that starts at (1,2) and require
// diff_pixels == 600. Before the fix this answered 0 with identical:true.
func TestCompareRectCountIsTheWholeRect(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.bannerPin(t)
	r := image.Rect(1, 2, 1+30, 2+20)
	e.fake.damage(r, color.RGBA{0x11, 0x22, 0x33, 0xff})
	var c Compare
	e.mustStatus2(http.MethodGet, "/compare?rect=1,2,30,20", nil, http.StatusOK, &c)
	if c.DiffPixels != 30*20 {
		t.Errorf("diff_pixels = %d, want %d: the rect covers %d pixels and every one of them was changed", c.DiffPixels, 30*20, 30*20)
	}
	if c.Identical {
		t.Errorf("identical:true over a rect whose every pixel differs: %+v", c)
	}
	if !intSliceEq(c.Rect, []int{1, 2, 30, 20}) {
		t.Errorf("rect = %v, want [1 2 30 20]", c.Rect)
	}
}

// (the row-22 ledger adapter lives with the check-pair test in
// defects_test.go, where the `checks` package is imported.)
