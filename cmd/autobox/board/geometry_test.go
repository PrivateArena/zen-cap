package board

import (
	"encoding/json"
	"image"
	"math"
	"testing"
)

// The two numbers §4.1/§8-S1 name as the acceptance cases for the scale rule.
func TestRecommendedRenderW_PlanCases(t *testing.T) {
	if got := RecommendedRenderW(112, 372, 682); got != 61 {
		t.Errorf("RecommendedRenderW(112,372,682) = %d, want 61 (§4.1 crop case: 112*372/682 = 61.09)", got)
	}
	if got := RecommendedRenderW(372, 372, 372); got != 372 {
		t.Errorf("RecommendedRenderW(372,372,372) = %d, want 372 (§4.1 whole-frame case: 1:1)", got)
	}
}

func TestRecommendedRenderW_Edges(t *testing.T) {
	cases := []struct {
		name          string
		n, c, s, want int
	}{
		// .5 remainder rounds HALF AWAY FROM ZERO: 1*1/2 = 0.5 -> 1.
		{"half rounds up", 1, 1, 2, 1},
		{"just under half rounds down", 1, 4, 9, 0}, // 4/9 = 0.44
		{"just over half rounds up", 1, 5, 9, 1},    // 5/9 = 0.55
		// scaleRefW <= 0 means "unset" -> defaults to naturalW -> render == capture (§4.2).
		{"scaleRef unset defaults to natural", 112, 372, 0, 372},
		{"scaleRef negative defaults to natural", 112, 372, -5, 372},
		// Degenerate inputs return 0, never a negative or panicking value.
		{"natural zero", 0, 372, 682, 0},
		{"natural negative", -112, 372, 682, 0},
		{"capture zero", 112, 0, 682, 0},
		{"capture negative", 112, -1, 682, 0},
		{"all zero after defaulting", 0, 372, 0, 0},
		// Large but valid: 8192*8192/1 (Limits.MaxImageDim bounds) stays exact.
		{"max dims", 8192, 8192, 1, 8192 * 8192},
		// Overflow guard: natural*capture overflows int64 -> saturate, never wrap negative.
		{"overflow saturates", math.MaxInt, math.MaxInt, 1, math.MaxInt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RecommendedRenderW(tc.n, tc.c, tc.s); got != tc.want {
				t.Errorf("RecommendedRenderW(%d,%d,%d) = %d, want %d", tc.n, tc.c, tc.s, got, tc.want)
			}
		})
	}
}

// The §5-row-3 / §8-S1 design case: the zone [250,410,120,46] of the 112-px
// crop family mapped at the render scale 372/682 and pinned at [0,40].
//
// Hand arithmetic (scale = 372/682 = 6/11 = 0.545454…; §4.6 rule: integer
// truncation, origin anchored at `at`):
//
//	x: trunc(250 * 6/11) = trunc(1500/11) = trunc(136.36…) = 136 -> +at.X(0)  = 136
//	y: trunc(410 * 6/11) = trunc(2460/11) = trunc(223.63…) = 223 -> +at.Y(40) = 263
//	w: trunc(120 * 6/11) = trunc( 720/11) = trunc( 65.45…) =  65
//	h: trunc( 46 * 6/11) = trunc( 276/11) = trunc( 25.09…) =  25
//
// So the client-space rect is [136, 263, 65, 25].
func TestMapRect_DesignZone(t *testing.T) {
	const scale = 372.0 / 682.0 // == 6/11, the documented ×0.545 case
	src := Rect{X: 250, Y: 410, W: 120, H: 46}
	at := image.Point{X: 0, Y: 40}
	want := Rect{X: 136, Y: 263, W: 65, H: 25}
	if got := MapRect(src, scale, at); got != want {
		t.Errorf("MapRect(%v, 372/682, %v) = %v, want %v", src, at, got, want)
	}
	// Identity scale anchors unchanged.
	if got := MapRect(src, 1.0, at); got != (Rect{250, 450, 120, 46}) {
		t.Errorf("MapRect at scale 1 = %v, want {250 450 120 46}", got)
	}
}

func TestRectContains(t *testing.T) {
	r := Rect{X: 10, Y: 20, W: 30, H: 40} // covers x 10..39, y 20..59
	yes := []image.Point{{10, 20}, {39, 59}, {25, 40}}
	no := []image.Point{{9, 20}, {40, 20}, {10, 19}, {10, 60}, {0, 0}}
	for _, p := range yes {
		if !r.Contains(p) {
			t.Errorf("Contains(%v) = false, want true", p)
		}
	}
	for _, p := range no {
		if r.Contains(p) {
			t.Errorf("Contains(%v) = true, want false (edges are half-open)", p)
		}
	}
	// A zero-size rect contains nothing.
	if (Rect{X: 5, Y: 5}).Contains(image.Point{5, 5}) {
		t.Error("empty rect contains a point")
	}
}

func TestRectCenter(t *testing.T) {
	if got := (Rect{X: 0, Y: 40, W: 61, H: 11}).Center(); got != (image.Point{30, 45}) {
		t.Errorf("center of [0,40,61,11] = %v, want (30,45)", got)
	}
	if got := (Rect{X: 2, Y: 2, W: 4, H: 4}).Center(); got != (image.Point{4, 4}) {
		t.Errorf("center of [2,2,4,4] = %v, want (4,4)", got)
	}
}

func TestRectIntersect(t *testing.T) {
	a := Rect{0, 0, 10, 10}
	if got := a.Intersect(Rect{5, 5, 10, 10}); got != (Rect{5, 5, 5, 5}) {
		t.Errorf("overlap = %v, want {5 5 5 5}", got)
	}
	if got := a.Intersect(Rect{20, 20, 5, 5}); got != (Rect{}) {
		t.Errorf("disjoint = %v, want zero Rect", got)
	}
	if got := a.Intersect(Rect{-5, -5, 5, 5}); got != (Rect{}) || !got.Empty() {
		t.Errorf("touching corner must not overlap: %v", got)
	}
}

func TestRectEmpty(t *testing.T) {
	if !(Rect{0, 0, 0, 5}).Empty() || !(Rect{0, 0, 5, 0}).Empty() || !(Rect{0, 0, -1, 3}).Empty() {
		t.Error("zero/negative extents must be empty")
	}
	if (Rect{0, 0, 1, 1}).Empty() {
		t.Error("1x1 rect must not be empty")
	}
}

func TestRectClamp(t *testing.T) {
	client := Rect{0, 0, 372, 800}
	// Fully inside: unchanged, fit=true.
	pin := Rect{10, 20, 100, 50}
	if got, fit := pin.Clamp(client); got != pin || !fit {
		t.Errorf("inside pin clamped to %v fit=%v", got, fit)
	}
	// Hanging 12 px off the right edge (FM7): clipped, fit=false, delta known.
	over := Rect{300, 0, 84, 10}
	got, fit := over.Clamp(client)
	if got != (Rect{300, 0, 72, 10}) || fit {
		t.Errorf("over = %v fit=%v, want {300 0 72 10} false", got, fit)
	}
	// Fully outside: zero rect, fit=false.
	if got, fit := (Rect{500, 900, 10, 10}).Clamp(client); got != (Rect{}) || fit {
		t.Errorf("outside = %v fit=%v, want zero false", got, fit)
	}
}

func TestRectJSONArrayShape(t *testing.T) {
	// The claim_btn zone rect of §4.2 must marshal to exactly the array shape.
	b, err := json.Marshal(Rect{61, 220, 61, 11})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "[61,220,61,11]" {
		t.Errorf("marshal = %s, want [61,220,61,11]", b)
	}
	var r Rect
	if err := json.Unmarshal([]byte("[61,220,61,11]"), &r); err != nil {
		t.Fatal(err)
	}
	if r != (Rect{61, 220, 61, 11}) {
		t.Errorf("unmarshal = %v", r)
	}
	// Round-trip through a struct field keeps the array shape.
	type holder struct {
		Rect Rect `json:"rect"`
	}
	b, err = json.Marshal(holder{Rect{0, 40, 372, 767}})
	if err != nil || string(b) != `{"rect":[0,40,372,767]}` {
		t.Errorf("struct marshal = %s err=%v", b, err)
	}
	// Rejections: wrong length, object form, non-numeric.
	for _, bad := range []string{`[1,2,3]`, `{"x":0}`, `[1,2,3,4,5]`, `[]`} {
		if err := json.Unmarshal([]byte(bad), &r); err == nil {
			t.Errorf("unmarshal(%s) succeeded, want error", bad)
		}
	}
}

// Geometry is the JSON contract of GET /geometry (§4.3): every key name is
// asserted here so a rename fails loudly (this file is its only definition).
func TestGeometryJSONKeys(t *testing.T) {
	g := Geometry{
		WinID:         "0x400001",
		Client:        Rect{0, 40, 372, 800},
		Frame:         Rect{0, 0, 372, 840},
		RootSize:      Rect{0, 0, 1280, 800},
		CaptureW:      372,
		MapState:      "viewable",
		Depth:         24,
		BPP:           32,
		FocusWin:      0x400001,
		FocusOurs:     true,
		ObscuredAbove: []uint32{0x1234},
	}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"win_id", "client", "frame", "root_size", "capture_w", "map_state",
		"depth", "bpp", "focus_win", "focus_is_ours", "obscured_above",
	}
	if len(m) != len(want) {
		t.Errorf("Geometry has %d JSON keys, want %d: %s", len(m), len(want), b)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Errorf("missing JSON key %q in %s", k, b)
		}
	}
	// depth and bpp are distinct keys (the plan's combined `Depth, BPP byte`
	// line is shorthand; each field carries its own tag).
	if string(m["depth"]) != "24" || string(m["bpp"]) != "32" {
		t.Errorf("depth/bpp = %s / %s, want 24 / 32", m["depth"], m["bpp"])
	}
	// Rects inside Geometry use the array shape too.
	if string(m["client"]) != "[0,40,372,800]" {
		t.Errorf("client = %s, want array form", m["client"])
	}
}
