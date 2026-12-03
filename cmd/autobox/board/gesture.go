package board

import (
	"fmt"
	"image"
	"sort"
	"strconv"
	"time"
)

// RawKind enumerates the X events the Pump forwards (blueprint row 7).
type RawKind uint8

const (
	RawPress RawKind = iota + 1
	RawRelease
	RawMotion
	RawKeyPress
	RawKeyRelease
	RawExpose
	RawMap
	RawConfigure
)

func (k RawKind) String() string {
	switch k {
	case RawPress:
		return "press"
	case RawRelease:
		return "release"
	case RawMotion:
		return "motion"
	case RawKeyPress:
		return "keypress"
	case RawKeyRelease:
		return "keyrelease"
	case RawExpose:
		return "expose"
	case RawMap:
		return "map"
	case RawConfigure:
		return "configure"
	}
	return fmt.Sprintf("RawKind(%d)", uint8(k))
}

// Raw is one event exactly as delivered. Root coordinates come FROM THE
// EVENT (ButtonPressEvent.RootX/Y, row 17) — never derived from a cached
// origin (FM10). Expose/Map/Configure carry their payload in Region; the
// gesture machine ignores them (they belong to the repaint policy, row 20).
type Raw struct {
	Kind   RawKind
	Scope  string // "client" (our window) | "root" (the press MISSED the board)
	Detail uint8  // button number for press/release, keycode for key events
	// Key is the decoded keysym NAME for RawKeyPress/RawKeyRelease. The plan's
	// Raw field list has no string slot, but §4.5 requires keysym names and
	// modifier filtering in the machine while keymap decoding lives in
	// xwindow (row: keymap.go, which must not import nothing back from here
	// by name) — so the Pump fills Key from KeyMap.Name before calling Feed.
	// (Deviation, reported.)
	Key    string
	Client image.Point // window-client px (root events: meaningless, left zero)
	Root   image.Point // root px, from the event
	State  uint16      // the event's state mask
	T      time.Time   // arrival timestamp (owner clock)
	Region image.Rectangle
}

// GestureCfg parameterises the machine; zero fields get the plan's defaults
// (--drag-threshold 3, --unmatched-after 750ms, --scroll-coalesce 50ms,
// --double-click-gap 300ms, --max-trail 256).
type GestureCfg struct {
	DragThreshold                                  int
	UnmatchedAfter, ScrollCoalesce, DoubleClickGap time.Duration
	MaxTrail                                       int
}

// DefaultGestureCfg returns the plan's flag defaults verbatim.
func DefaultGestureCfg() GestureCfg {
	return GestureCfg{
		DragThreshold:  3,
		UnmatchedAfter: 750 * time.Millisecond,
		ScrollCoalesce: 50 * time.Millisecond,
		DoubleClickGap: 300 * time.Millisecond,
		MaxTrail:       256,
	}
}

// maxPendingKeys bounds the deferred key-press queue: a pathological stream
// of presses without releases must not grow unbounded; the oldest is then
// emitted (without release_ms) instead of dropped — dropping would lose
// evidence (same principle as the raw channel's back-pressure, §3).
const maxPendingKeys = 256

type pendingPress struct {
	scope  string
	button uint8
	t0     time.Time
	p0, r0 image.Point
	cur    image.Point
	state  uint16
	trail  []TrailPoint
	moved  bool
	hit    Hit // HitTest(p0), computed at press time and reused by the paired/unmatched event
}

type scrollAcc struct {
	button      uint8
	t0, tLast   time.Time
	start, last image.Point
	root        image.Point
	state       uint16
	ticks       int
	hit         Hit
}

type clickRec struct {
	t time.Time
	p image.Point
}

// pendingKey holds a key-press Event until its release folds release_ms into
// it (§4.5: "releases are folded into ReleaseMS") — emitting at press time
// would make that impossible, because events handed to the ring are values.
type pendingKey struct {
	keycode uint8
	name    string
	t0      time.Time
	ev      Event
}

// Machine implements §4.5's classification pseudo-code line by line. Owner
// goroutine only (no locks); it does NOT append to the ring — it maintains
// the ring's held-button state and returns events for the sandbox, which
// stamps Seq (Board.NextSeq), checks and appends (rows 19/21).
type Machine struct {
	Cfg  GestureCfg
	ring *EventRing

	// ModifierOf decides which keysym names are modifiers: they are COUNTED
	// (ModifierCount -> Health.modifier_key_events), never ringed (§4.5).
	// xwindow's KeyMap.IsModifier can be wired here later; the default is
	// the standard X modifier name set (defaultModifierOf).
	ModifierOf func(name string) bool

	pending     *pendingPress
	scroll      *scrollAcc
	lastClick   *clickRec
	pendingKeys []pendingKey
	held        map[byte]bool
	modCount    uint64
}

// NewMachine builds a machine with defaults substituted for zero Cfg fields.
// ring may be nil (pure classification tests); when present the machine
// mirrors physical button state into it via MarkButton.
func NewMachine(c GestureCfg, ring *EventRing) *Machine {
	d := DefaultGestureCfg()
	if c.DragThreshold <= 0 {
		c.DragThreshold = d.DragThreshold
	}
	if c.UnmatchedAfter <= 0 {
		c.UnmatchedAfter = d.UnmatchedAfter
	}
	if c.ScrollCoalesce <= 0 {
		c.ScrollCoalesce = d.ScrollCoalesce
	}
	if c.DoubleClickGap <= 0 {
		c.DoubleClickGap = d.DoubleClickGap
	}
	if c.MaxTrail <= 0 {
		c.MaxTrail = d.MaxTrail
	}
	return &Machine{
		Cfg:        c,
		ring:       ring,
		ModifierOf: defaultModifierOf,
		held:       make(map[byte]bool),
	}
}

// ModifierCount is the number of modifier key presses seen (Health's
// modifier_key_events, §4.3).
func (m *Machine) ModifierCount() uint64 { return m.modCount }

// HeldButtons mirrors the machine's own held-button view (same spelling as
// Event.held and EventRing.HeldButtons).
func (m *Machine) HeldButtons() []string {
	bs := make([]byte, 0, len(m.held))
	for b, down := range m.held {
		if down {
			bs = append(bs, b)
		}
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i] < bs[j] })
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, strconv.FormatUint(uint64(b), 10))
	}
	return out
}

func (m *Machine) setHeld(b uint8, down bool) {
	if down {
		m.held[b] = true
	} else {
		delete(m.held, b)
	}
	if m.ring != nil {
		m.ring.MarkButton(b, down)
	}
}

// Feed processes one Raw event and returns every Event the classification
// produced for it (raw press/release siblings first, then derived events).
// hit is the board's HitTest closure (owner supplies b.HitTest); nil hit
// means "nothing is ever under the pointer".
func (m *Machine) Feed(r Raw, hit func(image.Point) Hit) []Event {
	if hit == nil {
		hit = func(image.Point) Hit { return Hit{} }
	}
	var out []Event
	// A scroll accumulator whose coalesce gap has passed is flushed BEFORE
	// this event, so event order in the ring equals causal order.
	if r.Kind == RawPress || r.Kind == RawRelease || r.Kind == RawMotion {
		if m.scroll != nil && r.T.Sub(m.scroll.tLast) > m.Cfg.ScrollCoalesce {
			out = append(out, m.emitScroll())
		}
	}
	switch r.Kind {
	case RawPress:
		out = append(out, m.onPress(r, hit)...)
	case RawRelease:
		out = append(out, m.onRelease(r, hit)...)
	case RawMotion:
		m.onMotion(r)
	case RawKeyPress:
		out = append(out, m.onKeyPress(r)...)
	case RawKeyRelease:
		out = append(out, m.onKeyRelease(r)...)
	default:
		// RawExpose/RawMap/RawConfigure: repaint policy input for the
		// sandbox (row 20), never gesture state.
	}
	return out
}

// Tick expires time-based state: the unmatched press (§4.5's last block,
// FM21) and a scroll accumulator whose release stream went quiet. The owner
// calls it from its select deadline; tests drive it directly.
func (m *Machine) Tick(now time.Time) []Event {
	var out []Event
	if m.pending != nil && now.Sub(m.pending.t0) > m.Cfg.UnmatchedAfter {
		p := m.pending
		m.pending = nil
		dist := distPx(p.cur, p.p0)
		out = append(out, Event{
			Kind:            "unmatched_press",
			Scope:           p.scope,
			InWindow:        true,
			InTarget:        p.hit.Found,
			Moved:           p.moved,
			DistPx:          dist,
			DragThresholdPx: m.Cfg.DragThreshold,
			MonoMS:          p.t0.UnixMilli(),
			Client:          xy(p.p0),
			Root:            xy(p.r0),
			RootFromEvent:   true,
			Button:          btnName(p.button),
			DurationMS:      msBetween(p.t0, now),
			PressHit:        &p.hit,
			Trail:           p.trail,
			State:           p.state,
			Held:            m.HeldButtons(), // FM21: held:["1"] — stuck-button evidence
		})
	}
	if m.scroll != nil && now.Sub(m.scroll.tLast) > m.Cfg.ScrollCoalesce {
		out = append(out, m.emitScroll())
	}
	// Key presses whose release never came: after the same patience the plan
	// grants an unmatched press, emit them WITHOUT release_ms rather than
	// hold the evidence forever.
	keep := m.pendingKeys[:0]
	for _, pk := range m.pendingKeys {
		if now.Sub(pk.t0) > m.Cfg.UnmatchedAfter {
			out = append(out, pk.ev)
			continue
		}
		keep = append(keep, pk)
	}
	m.pendingKeys = keep
	return out
}

// PendingDeadline returns the earliest absolute instant at which Tick(now)
// would change its answer — i.e. the moment the OLDEST pending item expires:
//
//   - a held press whose release has not come:      pending.t0 + UnmatchedAfter
//   - a non-empty scroll accumulator:               scroll.tLast + ScrollCoalesce
//   - a key press whose release has not come:       pendingKeys[0].t0 + UnmatchedAfter
//
// ok false (nothing pending) echoes `now` back: the instant carries no
// meaning in that case, so a caller that forgets the flag gets "wake now",
// which is never a lost event. The deadline itself is returned EXACTLY as
// computed, even when it already lies in the past: the caller (the sandbox
// owner, which arms its select timer on this) decides how soon to wake.
//
// WHY this exists: Tick is the ONLY place derived events expire, and the
// derived event is the fixture's answer. If the owner does not arm a timer on
// this deadline, nothing wakes it — and the event stays invisible until some
// UNRELATED raw event arrives to trip Feed's pre-flush. That is §4.5's
// promise broken (a `scroll{ticks:3}` that only appears when the next step
// runs) and FM22's spirit (a wheel burst must report itself, not borrow
// another input). The scroll accumulator is the sharp case: a wheel press
// holds its button only until its own release, so by the time the burst is
// quiet and Run reaches the select, NOTHING is held — any deadline derived
// from "is a button held?" misses the group entirely.
//
// now is the caller's clock (the owner passes time.Now()); the machine's own
// deadlines are stamped from Raw.T, which the owner fills from that same
// clock, so the returned deadline is on now's clock and directly comparable
// with it. pendingKeys is kept in arrival order, so index 0 is the oldest.
func (m *Machine) PendingDeadline(now time.Time) (time.Time, bool) {
	var dl time.Time
	consider := func(t time.Time) {
		if dl.IsZero() || t.Before(dl) {
			dl = t
		}
	}
	if m.pending != nil {
		consider(m.pending.t0.Add(m.Cfg.UnmatchedAfter))
	}
	if m.scroll != nil {
		consider(m.scroll.tLast.Add(m.Cfg.ScrollCoalesce))
	}
	if len(m.pendingKeys) > 0 {
		consider(m.pendingKeys[0].t0.Add(m.Cfg.UnmatchedAfter))
	}
	if dl.IsZero() {
		return now, false
	}
	return dl, true
}

// --- §4.5 handlers -------------------------------------------------------

func (m *Machine) onPress(r Raw, hit func(image.Point) Hit) []Event {
	scope := scopeOf(r)
	m.setHeld(r.Detail, true)
	ev := Event{
		Kind:          "press",
		Scope:         scope,
		InWindow:      scope == "client",
		MonoMS:        r.T.UnixMilli(),
		Client:        xy(r.Client),
		Root:          xy(r.Root),
		RootFromEvent: scope == "client", // root coords came straight from the event
		Button:        btnName(r.Detail),
		State:         r.State,
	}
	// "if scope == root: continue" — a missed click is RECORDED (with the
	// §4.4 note) and never paired; its client coords are not meaningful.
	if scope == "root" {
		ev.Note = "MISSED the board"
		return []Event{ev}
	}
	h := hit(r.Client)
	ev.InTarget = h.Found
	hh := h
	ev.PressHit = &hh

	// "if detail in {4,5,6,7}: accumulate into pending scroll"
	if isScrollButton(r.Detail) {
		out := []Event{ev}
		if m.scroll != nil && m.scroll.button == r.Detail &&
			r.T.Sub(m.scroll.tLast) <= m.Cfg.ScrollCoalesce {
			m.scroll.ticks++
			m.scroll.tLast = r.T
			m.scroll.last = r.Client
			m.scroll.state = r.State
			return out
		}
		// Different button (or the Feed pre-flush found the gap unexpired
		// only for THIS button): emit the old group first — one Event per
		// coalesced group, never a silently dropped accumulator.
		if m.scroll != nil {
			out = append(out, m.emitScroll())
		}
		m.scroll = &scrollAcc{
			button: r.Detail, t0: r.T, tLast: r.T,
			start: r.Client, last: r.Client, root: r.Root,
			state: r.State, ticks: 1, hit: h,
		}
		return out
	}
	// "else: pending = {button, t0, p0, trail:[p0], moved:false}".
	// A press while another button is still pending REPLACES it, exactly as
	// the pseudo-code writes it; the orphan will not be paired (its release
	// will report note:"unmatched").
	m.pending = &pendingPress{
		scope:  scope,
		button: r.Detail,
		t0:     r.T,
		p0:     r.Client,
		r0:     r.Root,
		cur:    r.Client,
		state:  r.State,
		hit:    h,
		trail:  []TrailPoint{{MonoMS: ev.MonoMS, Client: xy(r.Client)}},
	}
	return []Event{ev}
}

func (m *Machine) onRelease(r Raw, hit func(image.Point) Hit) []Event {
	scope := scopeOf(r)
	ev := Event{
		Kind:          "release",
		Scope:         scope,
		InWindow:      scope == "client",
		MonoMS:        r.T.UnixMilli(),
		Client:        xy(r.Client),
		Root:          xy(r.Root),
		RootFromEvent: scope == "client",
		Button:        btnName(r.Detail),
		State:         r.State,
	}
	m.setHeld(r.Detail, false)

	// "if detail in {4,5,6,7}: finalise pending scroll; return" — the
	// RELEASE routes to the accumulator and the emission itself waits for
	// the coalesce gap (that is what folds press4,release4 x3 into ONE
	// scroll{ticks:3}). A wheel release is NEVER note:"unmatched" (FM22).
	if isScrollButton(r.Detail) {
		if m.scroll != nil && m.scroll.button == r.Detail {
			m.scroll.tLast = r.T
			m.scroll.last = r.Client
		}
		return []Event{ev}
	}

	p := m.pending
	if p != nil && p.button == r.Detail {
		m.pending = nil
		dist := distPx(r.Client, p.p0)
		kind := "click"
		// "kind = drag if pending.moved or dist(client,p0) > threshold"
		if p.moved || dist > m.Cfg.DragThreshold {
			kind = "drag"
		}
		d := Event{
			Kind:            kind,
			Scope:           "client",
			InWindow:        true,
			InTarget:        p.hit.Found,
			Moved:           p.moved || dist > m.Cfg.DragThreshold,
			DistPx:          dist,
			DragThresholdPx: m.Cfg.DragThreshold,
			MonoMS:          p.t0.UnixMilli(),
			Client:          xy(p.p0), // the click's point is the PRESS point (§4.4)
			Root:            xy(p.r0),
			RootFromEvent:   true,
			Button:          btnName(r.Detail),
			DurationMS:      msBetween(p.t0, r.T),
			PressHit:        &p.hit,
			ReleaseHit:      ptrTo(hit(r.Client)),
			State:           r.State,
		}
		if kind == "drag" {
			d.Trail = p.trail
			d.To = xy(r.Client)
		}
		// click_gap evidence: the gap is REPORTED on every second click
		// whether or not it upgrades, so the caller can re-derive the
		// decision; the upgrade additionally needs dist <= threshold
		// (the plan's "dist <= 3", with 3 the default drag threshold).
		if kind == "click" && m.lastClick != nil {
			gap := r.T.Sub(m.lastClick.t)
			gms := int64(gap.Round(time.Millisecond) / time.Millisecond)
			d.GapFromPrevClickMS = &gms
			if gap < m.Cfg.DoubleClickGap && dist <= m.Cfg.DragThreshold {
				kind = "double_click"
				d.Kind = kind
			}
		}
		if kind == "click" || kind == "double_click" {
			m.lastClick = &clickRec{t: r.T, p: r.Client}
		}
		return []Event{ev, d}
	}

	// "else: append Event{kind:release, note:unmatched}" — e.g. the
	// engine's ReleaseAllButtons (pkg/target/x11.go:612) or a root press
	// that was never paired.
	ev.Note = "unmatched"
	return []Event{ev}
}

func (m *Machine) onMotion(r Raw) {
	// "if pending == nil: drop" — motion without a held button is not
	// evidence (and the mask guarantees we still SEE it, §4.5).
	if m.pending == nil {
		return
	}
	p := m.pending
	p.cur = r.Client
	p.trail = append(p.trail, TrailPoint{MonoMS: r.T.UnixMilli(), Client: xy(r.Client)})
	// "append trail (decimate to --max-trail)"
	if len(p.trail) > m.Cfg.MaxTrail {
		p.trail = decimateTrail(p.trail, m.Cfg.MaxTrail)
	}
	// "moved ||= dist(client,p0) > threshold"
	if distPx(r.Client, p.p0) > m.Cfg.DragThreshold {
		p.moved = true
	}
}

func (m *Machine) onKeyPress(r Raw) []Event {
	name := keyName(r)
	// "if name is a modifier: modifierCount++; return" — not ring noise.
	if m.ModifierOf != nil && m.ModifierOf(name) {
		m.modCount++
		return nil
	}
	scope := scopeOf(r)
	ev := Event{
		Kind:          "key",
		Scope:         scope,
		InWindow:      scope == "client",
		MonoMS:        r.T.UnixMilli(),
		Client:        xy(r.Client),
		Root:          xy(r.Root),
		RootFromEvent: scope == "client",
		Key:           name,
		State:         r.State,
	}
	// The press event is HELD until its release folds release_ms in (see
	// pendingKey). Feed never returns a half-informed key event.
	m.pendingKeys = append(m.pendingKeys, pendingKey{keycode: r.Detail, name: name, t0: r.T, ev: ev})
	if len(m.pendingKeys) > maxPendingKeys {
		// Bound the queue: emit the oldest (without release_ms), never drop.
		oldest := m.pendingKeys[0]
		m.pendingKeys = append(m.pendingKeys[:0:0], m.pendingKeys[1:]...)
		return []Event{oldest.ev}
	}
	return nil
}

func (m *Machine) onKeyRelease(r Raw) []Event {
	name := keyName(r)
	if m.ModifierOf != nil && m.ModifierOf(name) {
		return nil // modifier releases are not events either
	}
	// Fold the release into the matching press (FIFO per keycode; keycode 0
	// falls back to name matching for synthetic tests).
	for i, pk := range m.pendingKeys {
		matched := (r.Detail != 0 && pk.keycode == r.Detail) ||
			(r.Detail == 0 && pk.name == name)
		if !matched {
			continue
		}
		m.pendingKeys = append(m.pendingKeys[:i], m.pendingKeys[i+1:]...)
		ev := pk.ev
		rms := msBetween(pk.t0, r.T)
		ev.ReleaseMS = &rms
		ev.DurationMS = rms
		return []Event{ev}
	}
	// A key release with no pending press is folded away silently: §4.5's
	// unmatched note is defined only for pointer releases.
	return nil
}

// emitScroll finalises the accumulator into exactly one scroll Event per
// coalesced group (§4.5): ticks counted, direction from the sign table
// (4=up 5=down 6=left 7=right, matching pkg/target/x11.go:482 and
// runScroll, actions.go:1173-1197).
func (m *Machine) emitScroll() Event {
	s := m.scroll
	m.scroll = nil
	dist := distPx(s.last, s.start)
	ev := Event{
		Kind:            "scroll",
		Scope:           "client",
		InWindow:        true,
		InTarget:        s.hit.Found,
		Moved:           dist > m.Cfg.DragThreshold,
		DistPx:          dist,
		DragThresholdPx: m.Cfg.DragThreshold,
		MonoMS:          s.t0.UnixMilli(),
		Client:          xy(s.start),
		Root:            xy(s.root),
		RootFromEvent:   true,
		Button:          btnName(s.button),
		DurationMS:      msBetween(s.t0, s.tLast),
		ScrollTicks:     s.ticks,
		ScrollDir:       scrollDir(s.button),
		State:           s.state,
		PressHit:        &s.hit,
	}
	if dist > 0 {
		ev.To = xy(s.last)
	}
	return ev
}

// --- helpers --------------------------------------------------------------

func scopeOf(r Raw) string {
	if r.Scope == "" {
		return "client"
	}
	return r.Scope
}

func keyName(r Raw) string {
	if r.Key != "" {
		return r.Key
	}
	return fmt.Sprintf("keycode=%d", r.Detail)
}

func isScrollButton(b uint8) bool { return b >= 4 && b <= 7 }

// scrollDir: the plan's sign table — dy<0=up=button 4, dy>0=down=5,
// dx<0=left=6, dx>0=right=7 (§4.5).
func scrollDir(b uint8) string {
	switch b {
	case 4:
		return "up"
	case 5:
		return "down"
	case 6:
		return "left"
	case 7:
		return "right"
	}
	return ""
}

// btnName is the DECIMAL X button number ("1","4"). The stdout protocol may
// pretty-print "left" (row 21), but Event.button/held stay numeric so one
// spelling crosses JSON, ring and tests.
func btnName(b uint8) string { return strconv.FormatUint(uint64(b), 10) }

func xy(p image.Point) []int { return []int{p.X, p.Y} }

func ptrTo[T any](v T) *T { return &v }

func msBetween(a, b time.Time) int64 {
	return int64(b.Sub(a) / time.Millisecond)
}

// decimateTrail halves the trail by keeping every other point (first kept,
// last always kept), so a 12-motion drag under MaxTrail 4 still shows the
// SHAPE of the path instead of its last 4 samples — the trail is evidence of
// motion, not a tail. Repeated until under max (one call per append keeps it
// incremental).
func decimateTrail(tp []TrailPoint, max int) []TrailPoint {
	for len(tp) > max {
		out := make([]TrailPoint, 0, (len(tp)+1)/2)
		for i := 0; i < len(tp); i += 2 {
			out = append(out, tp[i])
		}
		if (len(tp)-1)%2 != 0 {
			out = append(out, tp[len(tp)-1])
		}
		tp = out
	}
	return tp
}

// defaultModifierOf recognises the standard X keysym modifier names (§4.5:
// Shift_L/Shift_R/Control_L/...). A function with a switch: no package-level
// mutable map (§1). xwindow.KeyMap.IsModifier (row: keymap.go) can override
// it per-machine via Machine.ModifierOf.
func defaultModifierOf(name string) bool {
	switch name {
	case "Shift_L", "Shift_R", "Control_L", "Control_R", "Meta_L", "Meta_R",
		"Alt_L", "Alt_R", "Alt_GR", "Super_L", "Super_R", "Hyper_L", "Hyper_R",
		"Caps_Lock", "Shift_Lock", "Control_Lock", "Mod1", "Mod2", "Mod3",
		"Mod4", "Mod5", "Mode_switch", "Num_Lock", "Scroll_Lock":
		return true
	}
	return false
}
