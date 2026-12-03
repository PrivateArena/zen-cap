package checks

import (
	"encoding/json"
	"image"
	"reflect"
	"strings"
	"testing"

	"autobox/board"
)

// TestBoardOffscreenMeasuredCase is the AGENTS.md measured case (the file's
// "Coordinates and grabbability" section): a 500x1030 window at -350,300 on
// a 1280x800 root. Visible part: root x 0..150 (client x 350..500) and root
// y 300..800 (client y 0..500) => 150x500, i.e. missing_w=350,
// missing_h=530. The "off" zone (client 0,0,100,50 => root -350,300) is
// outside; the "on" zone (client 360,60,50,20 => root 10,360) is inside.
func TestBoardOffscreenMeasuredCase(t *testing.T) {
	b := board.New(500, 1030, 500, board.Background{})
	addPin(t, b, "off", opaque(100, 50), 500, image.Pt(0, 0),
		board.Zone{ID: "z0", Rect: board.Rect{X: 0, Y: 0, W: 100, H: 50}})
	addPin(t, b, "on", opaque(100, 50), 500, image.Pt(360, 60),
		board.Zone{ID: "z1", Rect: board.Rect{X: 0, Y: 0, W: 50, H: 20}})
	in := Input{
		B: b,
		G: board.Geometry{
			WinID: "0x1", Client: board.Rect{X: -350, Y: 300, W: 500, H: 1030},
			RootSize: board.Rect{X: 0, Y: 0, W: 1280, H: 800}, CaptureW: 500,
			MapState: "viewable", Depth: 24, BPP: 32,
		},
		OurWin: 1, FocusWin: 1,
	}
	cs := Run(in)
	c := mustFire(t, cs, "boardOffscreen", "missing_w=350", "missing_h=530", "lost_zones=1", "off/z0")
	if !strings.Contains(c.Hint, "pkg/target/x11.go:168") || !strings.Contains(c.Hint, "visibleClip") {
		t.Errorf("Hint must name pkg/target/x11.go:168 visibleClip, got: %s", c.Hint)
	}
	t.Logf("msg:  %s", c.Msg)
	t.Logf("hint: %s", c.Hint)

	// Fully on screen at the same size => quiet (the 400,0 AGENTS variant
	// is not fully on screen either: 1030 > 800; use a centred spot).
	in.G.Client = board.Rect{X: 100, Y: 0, W: 500, H: 400}
	if _, fired := find(Run(in), "boardOffscreen"); fired {
		t.Error("a board fully inside the root must not fire boardOffscreen")
	}
}

// TestPinNotAtEngineScaleQuotesBothNumbers is the S12 gate clause:
// "wrong scale rule ⇒ pinNotAtEngineScale quotes BOTH numbers" — the width
// the screen shows AND the width the engine will look for.
func TestPinNotAtEngineScaleQuotesBothNumbers(t *testing.T) {
	_, in := healthy(t)
	in.B.Pins[1].RenderW, in.B.Pins[1].RenderH = 112, 20 // the FM3 example, verbatim
	cs := Run(in)
	c, ok := find(cs, "pinNotAtEngineScale")
	if !ok {
		t.Fatalf("check absent: %+v", cs)
	}
	for _, num := range []string{"112", "61", "372", "682"} {
		if !strings.Contains(c.Msg, num) {
			t.Errorf("Msg must quote %s: %s", num, c.Msg)
		}
	}
	if !strings.Contains(c.Msg, "screen shows it 112 px") || !strings.Contains(c.Msg, "look for 61 px") {
		t.Errorf("Msg must attribute 112 to the screen and 61 to the engine: %s", c.Msg)
	}
	t.Logf("msg: %s", c.Msg)
}

// TestEventsOverflowReportsCount asserts FM19's demand: dropped>0 fires at
// error level AND reports how many were lost.
func TestEventsOverflowReportsCount(t *testing.T) {
	_, in := healthy(t)
	in.RingDropped = 1234
	in.RingFirst = 99
	c := mustFire(t, Run(in), "eventsOverflow", "1234", "99")
	if c.Level != LevelError {
		t.Errorf("level = %q, want error", c.Level)
	}
}

// TestDeterminismAndOrder: same input => byte-identical ledger, sorted by
// level (error, warn, info) then id then pin then msg.
func TestDeterminismAndOrder(t *testing.T) {
	b := board.New(372, 400, 372, board.Background{})
	addPin(t, b, "crop", withAlpha(112, 20), 682, image.Pt(340, 395),
		board.Zone{ID: "dead", Rect: board.Rect{X: 1, Y: 1, W: 0, H: 5}},
		board.Zone{ID: "far", Rect: board.Rect{X: 100, Y: 0, W: 50, H: 50}})
	addPin(t, b, "tiny", opaque(64, 8), 500, image.Pt(0, 300))
	in := Input{
		B: b,
		G: board.Geometry{WinID: "0x1", Client: board.Rect{X: 0, Y: 0, W: 372, H: 400},
			RootSize: board.Rect{X: 0, Y: 0, W: 1280, H: 800}, CaptureW: 372,
			MapState: "unviewable", Depth: 16, BPP: 16},
		OurWin: 1, FocusWin: 2, // focusNotOurs
		Dups: []uint32{9}, Obscured: []uint32{10}, RingDropped: 5,
		Pointer: image.Pt(2, 302), // inside "tiny"
	}
	first := Run(in)
	if len(first) < 6 {
		t.Fatalf("expected a busy ledger, got %d entries: %+v", len(first), first)
	}
	for i := 0; i < 25; i++ {
		if got := Run(in); !reflect.DeepEqual(got, first) {
			t.Fatalf("run %d differs:\n%+v\n%+v", i, got, first)
		}
	}
	for i := 1; i < len(first); i++ {
		a, c := first[i-1], first[i]
		less := levelRank(a.Level) < levelRank(c.Level) ||
			(a.Level == c.Level && (a.ID < c.ID ||
				(a.ID == c.ID && (a.Pin < c.Pin || (a.Pin == c.Pin && a.Msg < c.Msg)))))
		if !less {
			t.Fatalf("order broken at %d: %+v then %+v", i-1, a, c)
		}
	}
	// Every emitted id is on the documented list, every level legal.
	known := map[string]bool{}
	for _, id := range IDs() {
		known[id] = true
	}
	for _, c := range first {
		if !known[c.ID] {
			t.Errorf("undocumented check id emitted: %q", c.ID)
		}
		if c.Level != LevelError && c.Level != LevelWarn && c.Level != LevelInfo {
			t.Errorf("check %q has illegal level %q", c.ID, c.Level)
		}
		if c.Msg == "" || c.Hint == "" {
			t.Errorf("check %q has empty Msg/Hint", c.ID)
		}
	}
}

// TestRunViewParity: the SAME scene described once through the live board
// (Input) and once through the immutable snapshot (ViewInput) must produce
// identical ledgers — the property S14's sandbox adapter relies on.
func TestRunViewParity(t *testing.T) {
	b, in := healthy(t)
	addPin(t, b, "ghost", withAlpha(20, 20), 372, image.Pt(250, 250))
	in.B.Pins[1].RenderW, in.B.Pins[1].RenderH = 112, 20 // crop: FM3
	in.Dups = []uint32{0x3000001}
	in.Obscured = []uint32{0x3000002}
	in.Pointer = image.Pt(100, 50) // over "plate"
	// A real overflowing ring so RingFirst/Dropped agree on both paths:
	// board.ViewAt copies EventsSince = ring FirstSeq.
	b.Ring = board.NewEventRing(2)
	for i := 0; i < 5; i++ {
		b.Ring.Append(board.Event{Seq: uint64(i), Kind: "key"})
	}
	st := b.Ring.Stat()
	in.RingFirst, in.RingDropped = st.FirstSeq, st.Dropped

	fromBoard := Run(in)
	fromView := RunView(viewOf(in))
	if len(fromBoard) == 0 {
		t.Fatal("parity scene produced an empty ledger — the test would be vacuous")
	}
	if !reflect.DeepEqual(fromBoard, fromView) {
		t.Fatalf("Run and RunView disagree:\nboard: %+v\nview:  %+v", fromBoard, fromView)
	}
	if st.Dropped == 0 {
		t.Fatal("ring did not drop; parity of eventsOverflow numbers untested")
	}
}

// TestCheckIDsAreAllReachable is the "no dead check, no undocumented id"
// gate: every id on IDs() has a trigger here that fires it at its table
// level, the healthy scene is quiet for it, and nothing outside the list is
// ever emitted.
func TestCheckIDsAreAllReachable(t *testing.T) {
	_, in := healthy(t)
	healthyLedger := Run(in)
	for _, id := range IDs() {
		trig, ok := triggers[id]
		if !ok {
			t.Errorf("id %q has no trigger case (dead or undocumented?)", id)
			continue
		}
		mustQuiet(t, healthyLedger, id) // healthy scene: absent
		cs := trig(t)
		mustFire(t, cs, id) // triggered: present with the table level
	}
	if len(triggers) != len(IDs()) {
		extra := []string{}
		listed := map[string]bool{}
		for _, id := range IDs() {
			listed[id] = true
		}
		for id := range triggers {
			if !listed[id] {
				extra = append(extra, id)
			}
		}
		t.Errorf("triggers exist for %d ids but IDs() lists %d (unlisted triggers: %v)", len(triggers), len(IDs()), extra)
	}
}

// triggers maps every check id to a function producing a ledger in which
// that check fires. They reuse the table-test mutations above (kept in one
// place so reachability and the tables cannot drift apart).
var triggers = map[string]func(*testing.T) []Check{
	"pinNotAtEngineScale": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.B.Pins[1].RenderW, in.B.Pins[1].RenderH = 112, 20
		return Run(in)
	},
	"pinClipped": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.B.Pins[1].At = image.Pt(340, 395)
		return Run(in)
	},
	"boardOffscreen": func(t *testing.T) []Check {
		b := board.New(500, 1030, 500, board.Background{})
		addPin(t, b, "off", opaque(100, 50), 500, image.Pt(0, 0))
		in := Input{B: b, OurWin: 1, FocusWin: 1,
			G: board.Geometry{Client: board.Rect{X: -350, Y: 300, W: 500, H: 1030},
				RootSize: board.Rect{X: 0, Y: 0, W: 1280, H: 800}, CaptureW: 500,
				MapState: "viewable", Depth: 24, BPP: 32}}
		return Run(in)
	},
	"unmapped": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.G.MapState = "unviewable"
		return Run(in)
	},
	"depthUnsupported": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.G.Depth, in.G.BPP = 16, 16
		return Run(in)
	},
	"scaleRefOutOfBand": func(t *testing.T) []Check {
		b := board.New(372, 400, 372, board.Background{})
		addPin(t, b, "odd", opaque(100, 100), 1240, image.Pt(0, 0)) // f = 0.3
		return Run(Input{B: b, G: viewableGeo(372, 400), OurWin: 1, FocusWin: 1})
	},
	"scaleRefUnmatchable": func(t *testing.T) []Check {
		b := board.New(372, 400, 372, board.Background{})
		addPin(t, b, "odd", opaque(100, 100), 3720, image.Pt(0, 0)) // f = 0.1
		return Run(Input{B: b, G: viewableGeo(372, 400), OurWin: 1, FocusWin: 1})
	},
	"templateTooSmallAfterScale": func(t *testing.T) []Check {
		b := board.New(372, 400, 372, board.Background{})
		addPin(t, b, "sliver", opaque(100, 10), 500, image.Pt(0, 0)) // 74x7
		return Run(Input{B: b, G: viewableGeo(372, 400), OurWin: 1, FocusWin: 1})
	},
	"zoneZeroArea": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.B.Pins[0].Zones = append(in.B.Pins[0].Zones, board.Zone{ID: "dead", Rect: board.Rect{W: 0, H: 10}})
		return Run(in)
	},
	"zoneOutsideSource": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.B.Pins[0].Zones = append(in.B.Pins[0].Zones, board.Zone{ID: "far", Rect: board.Rect{X: 150, Y: 10, W: 50, H: 20}})
		return Run(in)
	},
	"pinHasAlpha": func(t *testing.T) []Check {
		_, in := healthy(t)
		addPin(t, in.B, "ghost", withAlpha(20, 20), 372, image.Pt(250, 250))
		return Run(in)
	},
	"pointerOverPin": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.Pointer = image.Pt(100, 50)
		return Run(in)
	},
	"helperPresent": func(t *testing.T) []Check {
		_, in := healthy(t)
		vin := viewOf(in)
		vin.Helper = true
		return RunView(vin)
	},
	"duplicateClass": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.Dups = []uint32{0x3000001}
		return Run(in)
	},
	"obscuredAbove": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.Obscured = []uint32{0x3000002}
		return Run(in)
	},
	"focusNotOurs": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.FocusWin = 0x1
		return Run(in)
	},
	"eventsOverflow": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.RingDropped = 7
		return Run(in)
	},
	"alwaysOnTopUnsupported": func(t *testing.T) []Check {
		_, in := healthy(t)
		vin := viewOf(in)
		vin.Obscured = []uint32{0x3000002}
		vin.AlwaysOnTopWanted = true
		return RunView(vin)
	},
	"notReady": func(t *testing.T) []Check {
		_, in := healthy(t)
		in.G = board.Geometry{}
		return Run(in)
	},
}

// TestJSONTags locks §4.3's wire shape: Health marshals []checks.Check with
// tags id/level/msg/hint/pin and omitempty on hint/pin.
func TestJSONTags(t *testing.T) {
	_, in := healthy(t)
	in.G = board.Geometry{}
	cs := Run(in)
	b, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"id":"notReady"`, `"level":"warn"`, `"msg":"`} {
		if !strings.Contains(got, want) {
			t.Errorf("json %s must contain %s", got, want)
		}
	}
	if strings.Contains(got, `"pin":`) {
		t.Errorf("pin must be omitted when empty: %s", got)
	}
	if !strings.Contains(got, `"hint":"`) {
		t.Errorf("hint must be present when set: %s", got)
	}
}
