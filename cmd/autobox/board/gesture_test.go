package board

import (
	"image"
	"testing"
	"time"
)

var gBase = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func pt(x, y int) image.Point { return image.Pt(x, y) }

// feedG feeds one raw event and fails on error returns; returns events.
func feedG(t *testing.T, m *Machine, r Raw, hit func(image.Point) Hit) []Event {
	t.Helper()
	return m.Feed(r, hit)
}

func press(btn uint8, p image.Point, at time.Time) Raw {
	return Raw{Kind: RawPress, Scope: "client", Detail: btn, Client: p, Root: p, T: at}
}
func release(btn uint8, p image.Point, at time.Time) Raw {
	return Raw{Kind: RawRelease, Scope: "client", Detail: btn, Client: p, Root: p, T: at}
}
func motion(p image.Point, at time.Time) Raw {
	return Raw{Kind: RawMotion, Scope: "client", Client: p, Root: p, T: at}
}

func keyEv(kind RawKind, keycode uint8, name string, at time.Time) Raw {
	return Raw{Kind: kind, Scope: "client", Detail: keycode, Key: name, T: at}
}

func hitAll(p image.Point) Hit {
	return Hit{Found: true, Pin: "p", Zone: "z", Center: pt2(p), Offset: []int{0, 0}}
}
func pt2(p image.Point) []int { return []int{p.X, p.Y} }
func hitNone(image.Point) Hit { return Hit{Found: false} }

func findKind(evs []Event, kind string) []Event {
	var out []Event
	for _, e := range evs {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func newTestMachine(t *testing.T, cfg GestureCfg) *Machine {
	t.Helper()
	return NewMachine(cfg, nil)
}

// Gate: 1-px press+release -> click, and EVERY classification input rides on
// the event ("why is this a click" answerable from the event alone).
func TestGestureClickMicroNudge(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	var all []Event
	all = append(all, feedG(t, m, press(1, pt(10, 10), gBase), hitAll)...)
	all = append(all, feedG(t, m, release(1, pt(11, 10), gBase.Add(ms(18))), hitAll)...)

	if k := findKind(all, "press"); len(k) != 1 || k[0].Scope != "client" || !k[0].InTarget || !k[0].InWindow {
		t.Fatalf("raw press event wrong: %+v", k)
	}
	clicks := findKind(all, "click")
	if len(clicks) != 1 {
		t.Fatalf("clicks = %d, want 1 (1-px nudge under threshold %d)", len(clicks), m.Cfg.DragThreshold)
	}
	c := clicks[0]
	if c.Moved {
		t.Error("moved = true for a 1-px nudge")
	}
	if c.DistPx != 1 {
		t.Errorf("dist_px = %d, want 1", c.DistPx)
	}
	if c.DragThresholdPx != 3 {
		t.Errorf("drag_threshold_px = %d, want 3 (default)", c.DragThresholdPx)
	}
	if !c.InTarget || c.PressHit == nil || !c.PressHit.Found {
		t.Errorf("in_target/press_hit missing: %+v", c)
	}
	if c.ReleaseHit == nil || !c.ReleaseHit.Found {
		t.Error("release_hit missing")
	}
	if c.DurationMS != 18 {
		t.Errorf("duration_ms = %d, want 18", c.DurationMS)
	}
	if c.Button != "1" {
		t.Errorf("button = %q, want \"1\"", c.Button)
	}
	if !c.RootFromEvent {
		t.Error("client button event must carry root_from_event=true")
	}
	if len(c.Client) != 2 || c.Client[0] != 10 || c.Client[1] != 10 {
		t.Errorf("click client = %v, want the PRESS point [10 10]", c.Client)
	}
}

// Gate: press + 12 motions + release 120 px away -> drag, moved:true,
// trail <= MaxTrail (MaxTrail deliberately tiny to prove decimation).
func TestGestureDragTrailCapped(t *testing.T) {
	m := newTestMachine(t, GestureCfg{MaxTrail: 4})
	var all []Event
	all = append(all, feedG(t, m, press(1, pt(10, 10), gBase), hitAll)...)
	for i := 1; i <= 12; i++ {
		all = append(all, feedG(t, m, motion(pt(10+i*10, 10), gBase.Add(ms(5*i))), hitAll)...)
	}
	all = append(all, feedG(t, m, release(1, pt(130, 10), gBase.Add(ms(120))), hitAll)...)

	drags := findKind(all, "drag")
	if len(drags) != 1 {
		t.Fatalf("drags = %d, want 1", len(drags))
	}
	d := drags[0]
	if !d.Moved {
		t.Error("moved = false after 12 motions past the threshold")
	}
	if d.DistPx != 120 {
		t.Errorf("dist_px = %d, want 120", d.DistPx)
	}
	if len(d.Trail) == 0 || len(d.Trail) > m.Cfg.MaxTrail {
		t.Errorf("trail len = %d, want 1..%d", len(d.Trail), m.Cfg.MaxTrail)
	}
	// Decimation keeps the shape: first point is the press, last is the end.
	if d.Trail[0].Client[0] != 10 {
		t.Errorf("trail head = %v, want x=10 (press point kept)", d.Trail[0].Client)
	}
	if last := d.Trail[len(d.Trail)-1]; last.Client[0] != 130 && last.Client[0] != 120 {
		t.Errorf("trail tail = %v, want the tail of the path", last.Client)
	}
	if len(findKind(all, "click")) != 0 {
		t.Error("a 120-px drag must not also produce a click")
	}
	if d.To == nil || d.To[0] != 130 {
		t.Errorf("drag to_client = %v, want [130 10]", d.To)
	}
}

// Gate (FM21): press then NO release past UnmatchedAfter (drive Tick) ->
// unmatched_press with held:["1"].
func TestGestureUnmatchedPressFM21(t *testing.T) {
	m := newTestMachine(t, GestureCfg{}) // UnmatchedAfter 750ms
	fed := feedG(t, m, press(1, pt(50, 50), gBase), hitAll)
	if len(findKind(fed, "unmatched_press")) != 0 {
		t.Fatal("Tick not run yet; Feed must not emit unmatched_press")
	}
	// Just under the deadline: nothing yet.
	if evs := m.Tick(gBase.Add(ms(749))); len(findKind(evs, "unmatched_press")) != 0 {
		t.Error("unmatched_press fired before UnmatchedAfter")
	}
	evs := m.Tick(gBase.Add(ms(751)))
	u := findKind(evs, "unmatched_press")
	if len(u) != 1 {
		t.Fatalf("unmatched_press count = %d, want 1: %+v", len(u), evs)
	}
	if len(u[0].Held) != 1 || u[0].Held[0] != "1" {
		t.Errorf("held = %v, want [1] (stuck-button evidence, FM21)", u[0].Held)
	}
	if u[0].Button != "1" || u[0].Client[0] != 50 {
		t.Errorf("unmatched_press = %+v", u[0])
	}
	// Fires ONCE: the pending press is consumed.
	if evs := m.Tick(gBase.Add(ms(900))); len(findKind(evs, "unmatched_press")) != 0 {
		t.Error("unmatched_press fired twice for one press")
	}
	// The machine mirrored the held button into the ring too.
	r := NewEventRing(4)
	m2 := NewMachine(GestureCfg{}, r)
	feedG(t, m2, press(2, pt(1, 1), gBase), hitAll)
	if h := r.HeldButtons(); len(h) != 1 || h[0] != "2" {
		t.Errorf("ring held after machine press = %v, want [2]", h)
	}
	feedG(t, m2, release(2, pt(1, 1), gBase.Add(ms(5))), hitAll)
	if h := r.HeldButtons(); len(h) != 0 {
		t.Errorf("ring held after release = %v, want empty", h)
	}
}

// Gate (FM22): 3x (press4, release4) within 50 ms -> EXACTLY ONE
// scroll{dir:"up", ticks:3} and ZERO unmatched releases.
func TestGestureScrollCoalesceFM22(t *testing.T) {
	m := newTestMachine(t, GestureCfg{}) // ScrollCoalesce 50ms
	var all []Event
	step := gBase
	for i := 0; i < 3; i++ {
		all = append(all, feedG(t, m, press(4, pt(60, 70), step), hitAll)...)
		step = step.Add(ms(2))
		all = append(all, feedG(t, m, release(4, pt(60, 70), step), hitAll)...)
		step = step.Add(ms(3)) // next press +5ms after previous release: inside the gap
	}
	// Coalescing: the SCROLL event is emitted once the gap expires, not per
	// press/release pair.
	if got := findKind(all, "scroll"); len(got) != 0 {
		t.Fatalf("scroll emitted mid-burst: %+v", got)
	}
	tick := m.Tick(step.Add(ms(51))) // 51ms after the last release: gap passed
	all = append(all, tick...)

	scrolls := findKind(all, "scroll")
	if len(scrolls) != 1 {
		t.Fatalf("scroll count = %d, want exactly 1 for 3 coalesced ticks", len(scrolls))
	}
	s := scrolls[0]
	if s.ScrollTicks != 3 {
		t.Errorf("scroll_ticks = %d, want 3", s.ScrollTicks)
	}
	if s.ScrollDir != "up" {
		t.Errorf("scroll_dir = %q, want up (button 4 == up, §4.5 sign table)", s.ScrollDir)
	}
	// ZERO unmatched releases (FM22): no release event carries the note.
	for _, e := range all {
		if e.Kind == "release" && e.Note == "unmatched" {
			t.Errorf("wheel release counted as unmatched: %+v", e)
		}
		if e.Kind == "release" && e.Note != "" {
			t.Errorf("wheel release carries note %q", e.Note)
		}
	}
	// Direction table for the other three buttons.
	for btn, want := range map[uint8]string{5: "down", 6: "left", 7: "right"} {
		if got := scrollDir(btn); got != want {
			t.Errorf("button %d dir = %q, want %q", btn, got, want)
		}
	}
}

// Gate: two clicks 35 ms apart at the same point -> second is double_click.
func TestGestureDoubleClick(t *testing.T) {
	m := newTestMachine(t, GestureCfg{}) // DoubleClickGap 300ms
	var all []Event
	all = append(all, feedG(t, m, press(1, pt(20, 20), gBase), hitAll)...)
	all = append(all, feedG(t, m, release(1, pt(20, 20), gBase.Add(ms(10))), hitAll)...)
	// Second click: release 45 ms after the first click's release.
	all = append(all, feedG(t, m, press(1, pt(20, 20), gBase.Add(ms(40))), hitAll)...)
	all = append(all, feedG(t, m, release(1, pt(20, 20), gBase.Add(ms(45))), hitAll)...)

	clicks := findKind(all, "click")
	if len(clicks) != 1 {
		t.Fatalf("clicks = %d, want 1 (the second must upgrade)", len(clicks))
	}
	dbs := findKind(all, "double_click")
	if len(dbs) != 1 {
		t.Fatalf("double_clicks = %d, want 1: %+v", len(dbs), all)
	}
	db := dbs[0]
	if db.GapFromPrevClickMS == nil || *db.GapFromPrevClickMS != 35 {
		t.Errorf("gap_from_prev_click_ms = %v, want 35", db.GapFromPrevClickMS)
	}
	if db.DistPx != 0 || db.Moved {
		t.Errorf("double_click evidence = moved %v dist %d, want false/0", db.Moved, db.DistPx)
	}
	// A slow second click (beyond 300ms) stays a plain click and REPORTS the
	// gap, so the caller can re-derive the decision.
	m2 := newTestMachine(t, GestureCfg{})
	feedG(t, m2, press(1, pt(20, 20), gBase), hitAll)
	feedG(t, m2, release(1, pt(20, 20), gBase.Add(ms(10))), hitAll)
	evs := feedG(t, m2, press(1, pt(20, 20), gBase.Add(ms(400))), hitAll)
	evs = append(evs, feedG(t, m2, release(1, pt(20, 20), gBase.Add(ms(410))), hitAll)...)
	if len(findKind(evs, "double_click")) != 0 {
		t.Error("400ms gap must stay a click (DoubleClickGap 300ms)")
	}
	c2 := findKind(evs, "click")
	if len(c2) != 1 || c2[0].GapFromPrevClickMS == nil || *c2[0].GapFromPrevClickMS != 400 {
		t.Errorf("second slow click lacks gap evidence: %+v", c2)
	}
}

// Gate: root-scope press -> recorded, NEVER paired (and never expires as
// an unmatched_press either; its client coords are meaningless).
func TestGestureRootPressNeverPaired(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	evs := feedG(t, m, Raw{
		Kind: RawPress, Scope: "root", Detail: 1,
		Root: pt(900, 120), T: gBase,
	}, hitAll)
	if len(evs) != 1 || evs[0].Kind != "press" || evs[0].Scope != "root" {
		t.Fatalf("root press events = %+v", evs)
	}
	if evs[0].InWindow {
		t.Error("root-scope press must have in_window=false")
	}
	if evs[0].RootFromEvent {
		t.Error("root-scope press must have root_from_event=false (§4.3)")
	}
	if evs[0].Note != "MISSED the board" {
		t.Errorf("note = %q, want \"MISSED the board\"", evs[0].Note)
	}
	// The later client release of the same button must NOT pair with it.
	rel := feedG(t, m, release(1, pt(900, 120), gBase.Add(ms(20))), hitAll)
	if len(findKind(rel, "click")) != 0 {
		t.Errorf("root press got paired: %+v", rel)
	}
	if len(rel) != 1 || rel[0].Note != "unmatched" {
		t.Errorf("release after root press = %+v, want note unmatched", rel)
	}
	// And no unmatched_press ever expires for it.
	if u := findKind(m.Tick(gBase.Add(ms(800))), "unmatched_press"); len(u) != 0 {
		t.Errorf("root press expired as unmatched_press: %+v", u)
	}
}

// Gate (FM19): 100 key presses (non-modifier) after a click, ring cap 4096 —
// the click is still readable via Since.
func TestTypeDoesNotEvictClick(t *testing.T) {
	b := New(372, 800, 372, Background{}) // default ring cap 4096
	m := NewMachine(GestureCfg{}, b.Ring)
	stamp := func(evs []Event) {
		for _, e := range evs {
			e.Seq = b.NextSeq()
			b.Ring.Append(e)
		}
	}
	stamp(feedG(t, m, press(1, pt(30, 30), gBase), hitAll))
	stamp(feedG(t, m, release(1, pt(30, 30), gBase.Add(ms(15))), hitAll))

	// 100 characters: press+release pairs of non-modifier keys. (Modifiers
	// for uppercase would be counted, not ringed; this is the lowercase case
	// x100 — the volume FM19 worries about.)
	now := gBase.Add(ms(100))
	for i := 0; i < 100; i++ {
		stamp(feedG(t, m, keyEv(RawKeyPress, 38, "a", now), hitAll))
		now = now.Add(ms(3))
		stamp(feedG(t, m, keyEv(RawKeyRelease, 38, "a", now), hitAll))
		now = now.Add(ms(3))
	}
	st := b.Ring.Stat()
	if st.Dropped != 0 {
		t.Errorf("dropped = %d, want 0 (cap 4096 vs %d events, FM19)", st.Dropped, st.Count)
	}
	ks, _ := ParseKinds("click")
	evs, _ := b.Ring.Since(0, ks, 0)
	if len(evs) != 1 || evs[0].Kind != "click" {
		t.Fatalf("the click was not readable after 100 key presses: %+v", evs)
	}
	keys, _ := b.Ring.Since(0, KindSet{"key": {}}, 0)
	if len(keys) != 100 {
		t.Errorf("key events = %d, want 100 (releases folded into release_ms, not extra events)", len(keys))
	}
	for _, k := range keys {
		if k.ReleaseMS == nil {
			t.Fatalf("key event lacks release_ms: %+v", k)
		}
	}
}

// Gate: a press at a point with no pin -> in_target:false, press_hit.found:false.
func TestGestureNoPinUnderPress(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	evs := feedG(t, m, press(1, pt(5, 5), gBase), hitNone)
	if len(evs) != 1 || evs[0].InTarget {
		t.Fatalf("press = %+v, want in_target=false", evs)
	}
	if evs[0].PressHit == nil || evs[0].PressHit.Found {
		t.Errorf("press_hit = %v, want {found:false}", evs[0].PressHit)
	}
	evs = feedG(t, m, release(1, pt(5, 5), gBase.Add(ms(10))), hitNone)
	c := findKind(evs, "click")
	if len(c) != 1 || c[0].InTarget {
		t.Errorf("click in_target = %v, want false", c)
	}
}

// §4.5: modifiers are COUNTED, not ringed; press-only keys fold releases
// into release_ms. "aaaa" (4x press+release) must yield exactly 4 key
// events — the plan's auto-repeat assumption pinned here.
func TestGestureModifiersCountedAndTypeAAAA(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	now := gBase
	for _, name := range []string{"Shift_L", "Control_L", "Super_L"} {
		if evs := feedG(t, m, keyEv(RawKeyPress, 50, name, now), hitAll); len(evs) != 0 {
			t.Errorf("modifier %s produced events: %+v", name, evs)
		}
		// modifier RELEASES are not counted and not events either
		if evs := feedG(t, m, keyEv(RawKeyRelease, 50, name, now), hitAll); len(evs) != 0 {
			t.Errorf("modifier release produced events: %+v", evs)
		}
		now = now.Add(ms(2))
	}
	if got := m.ModifierCount(); got != 3 {
		t.Errorf("ModifierCount = %d, want 3", got)
	}
	var keys []Event
	for i := 0; i < 4; i++ { // "aaaa"
		keys = append(keys, feedG(t, m, keyEv(RawKeyPress, 38, "a", now), hitAll)...)
		now = now.Add(ms(4))
		keys = append(keys, feedG(t, m, keyEv(RawKeyRelease, 38, "a", now), hitAll)...)
		now = now.Add(ms(4))
	}
	if len(keys) != 4 {
		t.Fatalf("key events for \"aaaa\" = %d, want exactly 4 (auto-repeat assumption pinned)", len(keys))
	}
	for _, k := range keys {
		if k.Kind != "key" || k.Key != "a" {
			t.Errorf("bad key event %+v", k)
		}
		if k.ReleaseMS == nil || *k.ReleaseMS != 4 {
			t.Errorf("release_ms = %v, want 4", k.ReleaseMS)
		}
	}
	// A key press whose release never arrives is flushed by Tick after
	// UnmatchedAfter (emitted, never dropped).
	feedG(t, m, keyEv(RawKeyPress, 39, "s", gBase), hitAll)
	flushed := m.Tick(gBase.Add(ms(760)))
	if len(flushed) != 1 || flushed[0].Key != "s" || flushed[0].ReleaseMS != nil {
		t.Errorf("stale key flush = %+v, want one 's' without release_ms", flushed)
	}
}

// Motion without a held button is dropped (§4.5): no events, no trail.
func TestGestureMotionWithoutPendingDropped(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	if evs := feedG(t, m, motion(pt(50, 50), gBase), hitAll); len(evs) != 0 {
		t.Errorf("orphan motion produced events: %+v", evs)
	}
	// and the following click is still a click (the motion did not arm a
	// pending press or set moved):
	feedG(t, m, press(1, pt(10, 10), gBase), hitAll)
	evs := feedG(t, m, release(1, pt(10, 10), gBase.Add(ms(10))), hitAll)
	if c := findKind(evs, "click"); len(c) != 1 || c[0].Moved {
		t.Errorf("after orphan motion: %+v", evs)
	}
}

// A release with no pending press (the engine's ReleaseAllButtons case,
// pkg/target/x11.go:612) is note:"unmatched", not a crash or a click.
func TestGestureUnmatchedRelease(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	evs := feedG(t, m, release(3, pt(5, 5), gBase), hitAll)
	if len(evs) != 1 || evs[0].Kind != "release" || evs[0].Note != "unmatched" {
		t.Fatalf("stray release = %+v", evs)
	}
}

// Expose/Map/Configure pass through the gesture machine with nothing emitted
// (they belong to the repaint policy, row 20).
func TestGestureStructureEventsIgnored(t *testing.T) {
	m := newTestMachine(t, GestureCfg{})
	for _, k := range []RawKind{RawExpose, RawMap, RawConfigure} {
		if evs := feedG(t, m, Raw{Kind: k, T: gBase, Region: image.Rect(0, 0, 10, 10)}, hitAll); len(evs) != 0 {
			t.Errorf("%v produced events: %+v", k, evs)
		}
	}
}

// TestPendingDeadline pins Machine.PendingDeadline — the instant the owner
// arms its select timer on (sandbox.nextWake). Each case states the rule the
// sandbox depends on: the deadline is the EARLIEST moment Tick(now) would
// change its answer, on the machine's own event clock.
func TestPendingDeadline(t *testing.T) {
	t.Run("nothing pending -> ok=false", func(t *testing.T) {
		m := newTestMachine(t, GestureCfg{})
		if _, ok := m.PendingDeadline(gBase); ok {
			t.Fatal("empty machine reported a pending deadline")
		}
		// A completed click leaves nothing behind either (both clocks cleared).
		feedG(t, m, press(1, pt(10, 10), gBase), hitAll)
		feedG(t, m, release(1, pt(10, 10), gBase.Add(ms(5))), hitAll)
		if _, ok := m.PendingDeadline(gBase); ok {
			t.Fatal("deadline still pending after the release")
		}
	})

	t.Run("held press -> t0+UnmatchedAfter", func(t *testing.T) {
		m := newTestMachine(t, GestureCfg{}) // UnmatchedAfter 750ms
		feedG(t, m, press(1, pt(10, 10), gBase), hitAll)
		dl, ok := m.PendingDeadline(gBase)
		if !ok {
			t.Fatal("a held press must arm a deadline")
		}
		if want := gBase.Add(750 * time.Millisecond); !dl.Equal(want) {
			t.Fatalf("deadline = %v, want %v (press t0 + UnmatchedAfter)", dl, want)
		}
		// A press that REPLACES a pending one moves the clock to the new t0
		// (onPress overwrites m.pending — the deadline must follow, or Run
		// wakes early forever).
		feedG(t, m, press(2, pt(10, 10), gBase.Add(ms(100))), hitAll)
		dl2, _ := m.PendingDeadline(gBase)
		if want := gBase.Add(850 * time.Millisecond); !dl2.Equal(want) {
			t.Fatalf("after the replacing press: %v, want %v", dl2, want)
		}
		// It is a DEADLINE, not a countdown: the same press still reports the
		// same (now past) instant when asked late.
		dl3, _ := m.PendingDeadline(gBase.Add(time.Second))
		if !dl3.Equal(dl2) {
			t.Fatalf("deadline moved with now: %v, want %v", dl3, dl2)
		}
	})

	t.Run("coalescing scroll -> tLast+ScrollCoalesce, moving with every tick", func(t *testing.T) {
		m := newTestMachine(t, GestureCfg{}) // ScrollCoalesce 50ms
		feedG(t, m, press(4, pt(60, 70), gBase), hitAll)
		dl, ok := m.PendingDeadline(gBase)
		if !ok {
			t.Fatal("a wheel press must arm a deadline on its own")
		}
		if want := gBase.Add(50 * time.Millisecond); !dl.Equal(want) {
			t.Fatalf("deadline = %v, want %v (tLast + ScrollCoalesce)", dl, want)
		}
		// The release re-stamps tLast, and every further tick pushes the
		// deadline out again — that is what makes the burst ONE group.
		want := gBase.Add(52 * time.Millisecond)
		feedG(t, m, release(4, pt(60, 70), gBase.Add(ms(2))), hitAll)
		if got, _ := m.PendingDeadline(gBase); !got.Equal(want) {
			t.Fatalf("after the release: %v, want %v", got, want)
		}
		feedG(t, m, press(4, pt(60, 70), gBase.Add(ms(5))), hitAll) // tLast -> +5ms
		want = gBase.Add(55 * time.Millisecond)
		if got, _ := m.PendingDeadline(gBase); !got.Equal(want) {
			t.Fatalf("after the second press: %v, want %v", got, want)
		}
		// And the deadline is exactly when Tick starts emitting: 1 ms before
		// it nothing, at/after it the scroll (Tick's test is strict >).
		if evs := m.Tick(want.Add(-1)); len(evs) != 0 {
			t.Fatalf("Tick before the deadline emitted %d events", len(evs))
		}
		evs := m.Tick(want.Add(1))
		if len(evs) != 1 || evs[0].Kind != "scroll" {
			t.Fatalf("Tick at the deadline = %+v, want the scroll", evs)
		}
		if _, ok := m.PendingDeadline(want); ok {
			t.Fatal("the flushed accumulator still reports a deadline")
		}
	})

	t.Run("unanswered key press -> t0+UnmatchedAfter", func(t *testing.T) {
		m := newTestMachine(t, GestureCfg{})
		feedG(t, m, keyEv(RawKeyPress, 38, "a", gBase), hitNone)
		dl, ok := m.PendingDeadline(gBase)
		if !ok {
			t.Fatal("a key press with no release must arm a deadline")
		}
		if want := gBase.Add(750 * time.Millisecond); !dl.Equal(want) {
			t.Fatalf("deadline = %v, want %v", dl, want)
		}
		feedG(t, m, keyEv(RawKeyRelease, 38, "a", gBase.Add(ms(9))), hitNone)
		if _, ok := m.PendingDeadline(gBase); ok {
			t.Fatal("the folded key left a deadline behind")
		}
	})

	t.Run("both pending -> the earliest", func(t *testing.T) {
		m := newTestMachine(t, GestureCfg{})
		feedG(t, m, press(1, pt(10, 10), gBase), hitAll)              // +750ms
		feedG(t, m, press(4, pt(60, 70), gBase.Add(ms(100))), hitAll) // +50ms -> 150ms
		dl, ok := m.PendingDeadline(gBase)
		if !ok {
			t.Fatal("two pending items, no deadline")
		}
		if want := gBase.Add(150 * time.Millisecond); !dl.Equal(want) {
			t.Fatalf("deadline = %v, want the earliest %v", dl, want)
		}
		// Expiring the scroll must NOT lose the press deadline: the next
		// earliest takes over (the owner re-arms through the same function).
		m.Tick(gBase.Add(151 * time.Millisecond))
		dl2, ok := m.PendingDeadline(gBase)
		if !ok || !dl2.Equal(gBase.Add(750*time.Millisecond)) {
			t.Fatalf("after the scroll flushed: %v ok=%v, want press deadline %v", dl2, ok, gBase.Add(750*time.Millisecond))
		}
	})
}
