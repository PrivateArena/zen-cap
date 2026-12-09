package checks

import (
	"image"
	"strings"
	"testing"

	"autobox/board"
)

// Test scaffolding: one healthy scene, one trigger function per check id
// (also used by TestCheckIDsAreAllReachable so the reachability gate cannot
// drift from the table tests), and small assertion helpers that check
// presence/absence + Level + the falsifiable numbers.

func opaque(w, h int) *board.PinImage {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := range im.Pix {
		im.Pix[i] = 0xff // opaque red
	}
	return &board.PinImage{RGBA: im, W: w, H: h, Origin: "test:opaque"}
}

func withAlpha(w, h int) *board.PinImage {
	pi := opaque(w, h)
	pi.RGBA.Pix[3] = 0x80 // one pixel of alpha<255 is enough for HasAlpha
	return pi
}

// healthy builds the reference scene: a 372x400 client board, capture_w 372,
// a whole-frame plate (natural 186x200 at scale_ref_w 372 => 1:1) with one
// good zone, and the §4.1 worked crop (natural 112x20 at scale_ref_w 682 =>
// render 61x11, engine f 0.545). Viewable, depth 24/32, focus ours, ring
// clean, pointer parked off the board. Run over it must return NO checks.
func healthy(t *testing.T) (*board.Board, Input) {
	t.Helper()
	b := board.New(372, 400, 372, board.Background{})
	addPin(t, b, "plate", opaque(186, 200), 372, image.Pt(0, 0),
		board.Zone{ID: "btn", Rect: board.Rect{X: 10, Y: 10, W: 50, H: 20}})
	addPin(t, b, "crop", opaque(112, 20), 682, image.Pt(60, 100))
	geo := board.Geometry{
		WinID:    "0x0100000a",
		Client:   board.Rect{X: 0, Y: 0, W: 372, H: 400},
		RootSize: board.Rect{X: 0, Y: 0, W: 1280, H: 800},
		CaptureW: 372,
		MapState: "viewable",
		Depth:    24, BPP: 32,
		FocusWin:  0x0100000a,
		FocusOurs: true,
	}
	in := Input{
		B: b, G: geo,
		OurWin: 0x0100000a, FocusWin: 0x0100000a,
		Pointer: image.Pt(5, 450), // root px; client (5,450) is below the board
	}
	return b, in
}

func addPin(t *testing.T, b *board.Board, id string, im *board.PinImage, scaleRef int, at image.Point, zones ...board.Zone) *board.Pin {
	t.Helper()
	p, err := board.NewPin(id, im, board.PinOpts{ScaleRefW: scaleRef, At: at, Zones: zones})
	if err != nil {
		t.Fatalf("NewPin(%q): %v", id, err)
	}
	// The ResolveRender error is deliberately ignored: an out-of-band pin
	// stays UNRESOLVED on the board (the owner logs it), which is exactly
	// the state the scale checks must be able to describe.
	_ = p.ResolveRender(b.CaptureW)
	if err := b.Upsert(p); err != nil {
		t.Fatalf("Upsert(%q): %v", id, err)
	}
	return p
}

// wantLevel is the id → level assignment table (plan row 22: error/info
// only where it says so, warn everywhere else).
var wantLevel = map[string]string{
	"pinNotAtEngineScale":        LevelError,
	"eventsOverflow":             LevelError,
	"pointerOverPin":             LevelInfo,
	"helperPresent":              LevelInfo,
	"pinClipped":                 LevelWarn,
	"boardOffscreen":             LevelWarn,
	"unmapped":                   LevelWarn,
	"depthUnsupported":           LevelWarn,
	"scaleRefOutOfBand":          LevelWarn,
	"scaleRefUnmatchable":        LevelWarn,
	"templateTooSmallAfterScale": LevelWarn,
	"zoneZeroArea":               LevelWarn,
	"zoneOutsideSource":          LevelWarn,
	"pinHasAlpha":                LevelWarn,
	"duplicateClass":             LevelWarn,
	"obscuredAbove":              LevelWarn,
	"focusNotOurs":               LevelWarn,
	"alwaysOnTopUnsupported":     LevelWarn,
	"notReady":                   LevelWarn,
}

func find(cs []Check, id string) (Check, bool) {
	for _, c := range cs {
		if c.ID == id {
			return c, true
		}
	}
	return Check{}, false
}

func mustFire(t *testing.T, cs []Check, id string, subs ...string) Check {
	t.Helper()
	c, ok := find(cs, id)
	if !ok {
		t.Fatalf("check %q absent; ledger = %+v", id, cs)
	}
	if want := wantLevel[id]; c.Level != want {
		t.Errorf("check %q level = %q, want %q", id, c.Level, want)
	}
	if c.Msg == "" || c.Hint == "" {
		t.Errorf("check %q: Msg/Hint must both be non-empty (got msg=%q hint=%q)", id, c.Msg, c.Hint)
	}
	for _, s := range subs {
		if !contains(c.Msg, s) {
			t.Errorf("check %q Msg does not quote %q: %s", id, s, c.Msg)
		}
	}
	return c
}

func mustQuiet(t *testing.T, cs []Check, id string) {
	t.Helper()
	if c, ok := find(cs, id); ok {
		t.Fatalf("check %q fired on a healthy scene: %+v (full ledger %+v)", id, c, cs)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// --- the gate's headline case: the healthy scene yields an EMPTY ledger ---

func TestHealthySceneHasNoChecks(t *testing.T) {
	_, in := healthy(t)
	cs := Run(in)
	if len(cs) != 0 {
		t.Fatalf("healthy Run produced %d checks, want 0: %+v", len(cs), cs)
	}
	vin := ViewInput{V: in.B.ViewAt(in.G), Pointer: in.Pointer, OurWin: in.OurWin, FocusWin: in.FocusWin}
	if cs := RunView(vin); len(cs) != 0 {
		t.Fatalf("healthy RunView produced %d checks, want 0: %+v", len(cs), cs)
	}
}

// --- one table test per check id (absent when healthy, present with the
// --- right Level when triggered; S12 gate "one table case per check id") ---

func TestPinNotAtEngineScale(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "pinNotAtEngineScale")
	// FM3's worked example verbatim: the 112-px crop painted 1:1 in a
	// 372-wide window whose engine f targets 61 px.
	p := in.B.Pins[1] // "crop"
	p.RenderW, p.RenderH = 112, 20
	cs := Run(in)
	c := mustFire(t, cs, "pinNotAtEngineScale", "112", "61")
	if c.Level != LevelError || c.Pin != "crop" {
		t.Errorf("got level=%q pin=%q, want error/crop", c.Level, c.Pin)
	}
	t.Logf("msg: %s", c.Msg)
}

func TestPinClipped(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "pinClipped")
	p := in.B.Pins[1] // "crop", render 61x11
	p.At = image.Pt(340, 395)
	cs := Run(in)
	// deltas: right 340+61-372=29 px, bottom 395+11-400=6 px
	c := mustFire(t, cs, "pinClipped", "29 px right", "6 px bottom")
	t.Logf("msg: %s", c.Msg)
}

func TestUnmapped(t *testing.T) {
	for _, tc := range []struct {
		name, mapState string
		want           bool
	}{
		{"viewable is healthy", "viewable", false},
		{"empty belongs to notReady", "", false},
		{"unviewable fires", "unviewable", true},
		{"none fires", "none", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, in := healthy(t)
			in.G.MapState = tc.mapState
			cs := Run(in)
			if tc.want {
				mustFire(t, cs, "unmapped", tc.mapState)
			} else {
				mustQuiet(t, cs, "unmapped")
			}
		})
	}
}

func TestDepthUnsupported(t *testing.T) {
	for _, tc := range []struct {
		name       string
		depth, bpp byte
		want       bool
	}{
		{"24/32 healthy", 24, 32, false},
		{"32/32 healthy", 32, 32, false},
		{"16/16 fires (FM30)", 16, 16, true},
		{"24/24 fires", 24, 24, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, in := healthy(t)
			in.G.Depth, in.G.BPP = tc.depth, tc.bpp
			cs := Run(in)
			if tc.want {
				mustFire(t, cs, "depthUnsupported")
			} else {
				mustQuiet(t, cs, "depthUnsupported")
			}
		})
	}
}

func TestScaleRefBands(t *testing.T) {
	// f = capture_w/scale_ref_w against the engine bands:
	// plausibleScale 0.4..2.5 (pkg/autodsl/consts.go), matcher 0.25..4.0
	// (pkg/autodsl/consts.go). The matcher band CONTAINS the plausible band, so
	// 0.3 trips scaleRefOutOfBand ONLY and 0.1 trips BOTH.
	for _, tc := range []struct {
		name            string
		naturalW, ref   int
		wantOutOfBand   bool
		wantUnmatchable bool
	}{
		{"f=0.9 neither", 100, 414, false, false},          // 372/414 = 0.899
		{"f=0.3 out-of-band only", 100, 1240, true, false}, // 372/1240 = 0.3
		{"f=0.1 both", 100, 3720, true, true},              // 372/3720 = 0.1
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := board.New(372, 400, 372, board.Background{})
			addPin(t, b, "odd", opaque(tc.naturalW, tc.naturalW), tc.ref, image.Pt(0, 0))
			cs := Run(Input{B: b, G: viewableGeo(372, 400), OurWin: 1, FocusWin: 1})
			check2 := func(want bool, id string) {
				_, got := find(cs, id)
				if got != want {
					t.Errorf("%s fired = %v, want %v (ledger %+v)", id, got, want, cs)
				}
			}
			check2(tc.wantOutOfBand, "scaleRefOutOfBand")
			check2(tc.wantUnmatchable, "scaleRefUnmatchable")
		})
	}
}

func viewableGeo(w, h int) board.Geometry {
	return board.Geometry{
		WinID: "0x1", Client: board.Rect{X: 0, Y: 0, W: w, H: h},
		RootSize: board.Rect{X: 0, Y: 0, W: 1280, H: 800}, CaptureW: w,
		MapState: "viewable", Depth: 24, BPP: 32,
	}
}

func TestTemplateTooSmallAfterScale(t *testing.T) {
	b := board.New(372, 400, 372, board.Background{})
	// natural 100x10 at scale_ref 500 => f 0.744 (in every band), scaled
	// template 74x7 — height below the 8 px floor.
	addPin(t, b, "sliver", opaque(100, 10), 500, image.Pt(0, 0))
	cs := Run(Input{B: b, G: viewableGeo(372, 400), OurWin: 1, FocusWin: 1})
	c := mustFire(t, cs, "templateTooSmallAfterScale", "74x7", "8 px")
	t.Logf("msg: %s", c.Msg)
	// control: a normal-size pin stays quiet
	b2 := board.New(372, 400, 372, board.Background{})
	addPin(t, b2, "ok", opaque(100, 20), 500, image.Pt(0, 0)) // 74x15
	if _, got := find(Run(Input{B: b2, G: viewableGeo(372, 400), OurWin: 1, FocusWin: 1}), "templateTooSmallAfterScale"); got {
		t.Error("74x15 template must not fire the 8 px floor")
	}
}

func TestZoneZeroArea(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "zoneZeroArea")
	in.B.Pins[0].Zones = append(in.B.Pins[0].Zones, board.Zone{ID: "dead", Rect: board.Rect{X: 5, Y: 5, W: 0, H: 10}})
	c := mustFire(t, Run(in), "zoneZeroArea", "\"dead\"", "0 px")
	if c.Pin != "plate" {
		t.Errorf("Pin field = %q, want plate", c.Pin)
	}
}

func TestZoneOutsideSource(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "zoneOutsideSource")
	// plate natural is 186x200; x+w = 150+50 = 200 > 186.
	in.B.Pins[0].Zones = append(in.B.Pins[0].Zones, board.Zone{ID: "far", Rect: board.Rect{X: 150, Y: 10, W: 50, H: 20}})
	c := mustFire(t, Run(in), "zoneOutsideSource", "186x200", "x+w=200")
	if c.Pin != "plate" {
		t.Errorf("Pin field = %q, want plate", c.Pin)
	}
}

func TestPinHasAlpha(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "pinHasAlpha")
	addPin(t, in.B, "ghost", withAlpha(20, 20), 372, image.Pt(250, 250))
	c := mustFire(t, Run(in), "pinHasAlpha", "alpha<255")
	if c.Pin != "ghost" {
		t.Errorf("Pin field = %q, want ghost", c.Pin)
	}
	// The View path takes the fact from the owner instead of rescanning.
	vin := ViewInput{V: in.B.ViewAt(in.G), Pointer: in.Pointer, OurWin: in.OurWin, FocusWin: in.FocusWin,
		AlphaPins: ScanAlphaPins(in.B)}
	mustFire(t, RunView(vin), "pinHasAlpha")
	vin.AlphaPins = nil
	mustQuiet(t, RunView(vin), "pinHasAlpha") // no owner fact => no claim
}

func TestPointerOverPin(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "pointerOverPin") // (5,450) is off the board
	in.Pointer = image.Pt(100, 50)          // root==client origin; inside plate
	c := mustFire(t, Run(in), "pointerOverPin", "100,50", "\"plate\"")
	if c.Level != LevelInfo {
		t.Errorf("level = %q, want info", c.Level)
	}
	// zero pointer == "never queried": silent even over a pin.
	in2 := in
	in2.Pointer = image.Point{}
	mustQuiet(t, Run(in2), "pointerOverPin")
}

func TestDuplicateClass(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "duplicateClass")
	in.Dups = []uint32{0x3000001}
	c := mustFire(t, Run(in), "duplicateClass", "0x3000001", "windows.go:319-321")
	if c.Hint == "" {
		t.Error("hint must name the operator action")
	}
}

func TestObscuredAbove(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "obscuredAbove")
	in.Obscured = []uint32{0x3000002}
	mustFire(t, Run(in), "obscuredAbove", "0x3000002")
}

func TestFocusNotOurs(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "focusNotOurs")
	in.FocusWin = 0x1 // XPointerRoot
	c := mustFire(t, Run(in), "focusNotOurs", "0x00000001", "0x0100000a")
	t.Logf("msg: %s", c.Msg)
	// OurWin unknown (adapter never read it) => no opinion, no false alarm.
	in2 := in
	in2.OurWin = 0
	mustQuiet(t, Run(in2), "focusNotOurs")
}

// TestFocusNotOursMessageNamesTheFocusConstants (defect 4) table-tests the
// WORDING, because the old message quoted the two constants the wrong way
// round: xgb defines InputFocusNone = 0 and InputFocusPointerRoot = 1
// (xgb@v1.3.0/xproto/xproto.go:3227-3228, verified against the module cache),
// and a session with no WM reports focus_win = 1 — so "0x00000000 means
// XPointerRoot" told the reader to look for the wrong number.
func TestFocusNotOursMessageNamesTheFocusConstants(t *testing.T) {
	_, in := healthy(t)
	cases := []struct {
		name     string
		focusWin uint32
		want     []string // must appear in Msg
		deny     []string // must NOT appear in Msg
	}{
		{
			name:     "1 is PointerRoot (the no-WM case)",
			focusWin: 0x1,
			want:     []string{"0x00000001", "InputFocusPointerRoot", "pointer"},
			deny:     []string{"0x00000000 means"},
		},
		{
			name:     "0 is InputFocusNone, not PointerRoot",
			focusWin: 0x0,
			want:     []string{"0x00000000", "InputFocusNone"},
			deny:     []string{"XPointerRoot/XNone", "0x00000000 means XPointerRoot"},
		},
		{
			name:     "a real window id is quoted as a hex id",
			focusWin: 0x0200000b,
			want:     []string{"0x0200000b"},
			deny:     []string{"InputFocusNone", "InputFocusPointerRoot", "InputFocusParent", "InputFocusFollowKeyboard"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in.FocusWin = c.focusWin
			got := mustFire(t, Run(in), "focusNotOurs")
			for _, s := range c.want {
				if !contains(got.Msg, s) {
					t.Errorf("Msg must quote %q: %s", s, got.Msg)
				}
			}
			for _, s := range c.deny {
				if contains(got.Msg, s) {
					t.Errorf("Msg must not contain %q (the reversed-constants wording): %s", s, got.Msg)
				}
			}
			// The operational consequence must be in the hint, not just the msg.
			for _, s := range []string{"click", "type"} {
				if !contains(got.Hint, s) && !contains(got.Msg, s) {
					t.Errorf("the fix must say what to do about it (%q missing from both Msg and Hint): %s / %s", s, got.Msg, got.Hint)
				}
			}
			t.Logf("msg: %s\nhint: %s", got.Msg, got.Hint)
		})
	}
}

func TestEventsOverflow(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "eventsOverflow")
	in.RingDropped = 7
	in.RingFirst = 3
	c := mustFire(t, Run(in), "eventsOverflow", "7", "3")
	if c.Level != LevelError {
		t.Errorf("level = %q, want error (review note 41)", c.Level)
	}
	t.Logf("msg: %s", c.Msg)
}

func TestNotReady(t *testing.T) {
	_, in := healthy(t)
	mustQuiet(t, Run(in), "notReady")
	in.G = board.Geometry{} // geometry never read
	cs := Run(in)
	mustFire(t, cs, "notReady")
	// notReady must own the scene alone: the geometry-dependent checks stay
	// quiet rather than piling up false claims.
	for _, id := range []string{"unmapped", "depthUnsupported", "boardOffscreen", "pointerOverPin"} {
		mustQuiet(t, cs, id)
	}
}

func TestHelperPresent(t *testing.T) {
	_, in := healthy(t)
	// Healthy View path: no -helper => quiet.
	vin := viewOf(in)
	mustQuiet(t, RunView(vin), "helperPresent")
	vin.Helper = true
	mustFire(t, RunView(vin), "helperPresent", "1x1 InputOnly")
	// Run(Input) has no intent slot: it must never claim it.
	mustQuiet(t, Run(in), "helperPresent")
}

func TestAlwaysOnTopUnsupported(t *testing.T) {
	_, in := healthy(t)
	vin := viewOf(in)
	vin.Obscured = []uint32{0x3000002}
	// Covered but never asked to be on top => only obscuredAbove fires.
	cs := RunView(vin)
	mustFire(t, cs, "obscuredAbove")
	mustQuiet(t, cs, "alwaysOnTopUnsupported")
	// Asked AND still covered => the server ignored StackMode=Above.
	vin.AlwaysOnTopWanted = true
	c := mustFire(t, RunView(vin), "alwaysOnTopUnsupported", "0x3000002", "StackMode=Above")
	if c.Level != LevelWarn {
		t.Errorf("level = %q, want warn", c.Level)
	}
	// Asked and NOT covered => quiet.
	vin2 := vin
	vin2.Obscured = nil
	mustQuiet(t, RunView(vin2), "alwaysOnTopUnsupported")
}

// viewOf flattens an Input into the ViewInput carrying exactly the same
// facts (plus the owner-only ones the Input cannot express, left zero).
func viewOf(in Input) ViewInput {
	return ViewInput{
		V:    in.B.ViewAt(in.G),
		Dups: in.Dups, Obscured: in.Obscured,
		FocusWin: in.FocusWin, OurWin: in.OurWin, Overlay: in.Overlay,
		RingDropped: in.RingDropped, Pointer: in.Pointer,
		AlphaPins: ScanAlphaPins(in.B),
	}
}
