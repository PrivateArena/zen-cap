// Package checks is blueprint row 22 (ARCHITECTURE_PLAN_autobox-automation-sandbox.md
// §5 row 22, D9): the fixture's self-check ledger.
//
// Per plan §1.1 the fixture REPORTS and never JUDGES: every check in this
// file is about the fixture's OWN coherence (is the artwork painted at the
// scale the declared scale_ref implies, is the board on screen, did the ring
// evict events) — never about whether a run matched or scored well. That is
// why the checks live inside autobox at all (D9): the fixture is the only
// party that can see map_state, depth, stacking order, its own alpha and its
// own event ring.
//
// The ledger is a PURE function of its input (§2.3 "recomputed, cached
// between recomputes"): Run(Input) / RunView(ViewInput) take one immutable
// scene description and return only the ACTIVE entries (a healthy scene
// yields an empty ledger), sorted by level (error, warn, info) then id then
// pin so the JSON a client polls is stable byte-for-byte.
//
// This package imports the standard library and autobox/board ONLY (gate 2):
// no X11, no net/http, no sandbox, no xwindow, no zen-cap. The sandbox seam
// (sandbox.CheckInput) is adapted to these types by row 28's run.go wiring —
// see RunView, which consumes the same *board.View the Checker receives.
//
// Engine facts quoted in messages are cross-referenced; the shared numeric
// bands are now IMPORTED from pkg/autodsl (plan step 6) instead of mirrored,
// the locators were re-verified against the tree when
// this file was written:
//
//   - plausibleScaleMin/Max = 0.4/2.5 — pkg/autodsl/consts.go (PlausibleScale*)
//   - maxScaleFactor = 4.0 (band [1/4.0, 4.0]) — pkg/autodsl/consts.go (MaxScaleFactor)
//   - templateScale — pkg/automation/actions.go:1301
//   - visibleClip (black paste for the off-screen part) — pkg/target/x11.go:168
//   - largest-match window selection — pkg/automation/windows.go:319-321
package checks

import (
	"fmt"
	"image"
	"sort"
	"strings"

	"autobox/board"
	"autodsl"
)

// Level values for Check.Level. sandbox.stampChecks treats "" as "warn";
// this package always sets an explicit level.
const (
	LevelError = "error"
	LevelWarn  = "warn"
	LevelInfo  = "info"
)

// Engine band constants, forwarded from pkg/autodsl/consts.go (plan step 6):
// the same numbers the engine refuses with, one source across modules. Only
// the fixture-local heuristic below stays a literal here.
const (
	plausibleScaleMin = autodsl.PlausibleScaleMin // the engine's step-level band
	plausibleScaleMax = autodsl.PlausibleScaleMax
	maxScaleFactor    = autodsl.MaxScaleFactor // the matcher's resample band
	minScaleFactor    = 1.0 / maxScaleFactor   // checkScale's lower edge
	minTemplateDimPx  = 8                      // row 22: "<8 px min dim" after scale
	// depth/BPP allow-list: xwindow.New refuses everything outside
	// {(24,32),(32,32)} (plan row 14, FM30).
)

// Check is one active ledger entry (§5 row 22, §4.3 Health.checks). JSON
// tags match §4.3's Health struct marshalling []checks.Check.
type Check struct {
	ID    string `json:"id"`
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Hint  string `json:"hint,omitempty"`
	Pin   string `json:"pin,omitempty"`
}

// Input is §5 row 22's field set, verbatim: the live-board entry point.
// Pointer is in ROOT px (what Presenter.Pointer and GET /pointer report);
// the zero point means "never queried" and pointerOverPin stays silent.
// RingFirst is the ring's first_seq (oldest seq still retrievable).
//
// Two row-22 ids cannot be decided from this field set alone because the
// plan's Input has no slot for the owner's intent: helperPresent (needs
// "was -helper requested") and alwaysOnTopUnsupported (needs "was
// always_on_top requested"). They fire from RunView/ViewInput, which the
// sandbox adapter uses; here they are structurally absent, never wrongly
// suppressed by a guess.
type Input struct {
	B           *board.Board
	G           board.Geometry
	Dups        []uint32
	Obscured    []uint32
	FocusWin    uint32
	OurWin      uint32
	Overlay     bool
	RingFirst   uint64
	RingDropped uint64
	Pointer     image.Point
}

// ViewInput is the immutable-snapshot entry point the S14/S12 sandbox
// adapter fills from sandbox.CheckInput (CheckInput.View is exactly this
// *board.View; the extra fields carry the facts CheckInput can reach but
// row 22's Input cannot express). Geometry comes from V.Geo — the sandbox
// builds the View with ViewAt(geo) on the same geometry it passes as
// CheckInput.Geo (sandbox/feedback.go stampChecks), so there is one truth.
type ViewInput struct {
	V           *board.View // CheckInput.View (deep-copied scene, geometry-stamped)
	Dups        []uint32    // same-class InputOutput windows besides ours
	Obscured    []uint32    // windows stacked above us (QueryTree order)
	FocusWin    uint32      // XGetInputFocus focus (1 == xproto.InputFocusPointerRoot, 0 == InputFocusNone)
	OurWin      uint32      // CheckInput.OurWin
	Overlay     bool        // CheckInput.OverlayOn
	RingDropped uint64      // CheckInput.Ring.Dropped (FirstSeq is V.EventsSince)
	Pointer     image.Point // root px; zero == never queried (as in Input)
	// AlphaPins: ids whose source image contains alpha<255 pixels. The
	// owner computes this ONCE at startup (PinImage.HasAlpha is O(W*H);
	// ScanAlphaPins is the exported one-shot scanner) — the per-event stamp
	// path must not rescan pixels.
	AlphaPins []string
	// Helper: the process was started with -helper, i.e. the 1×1 InputOnly
	// WM_CLASS twin of xwindow/helper.go exists on purpose (FM14 decoy).
	Helper bool
	// AlwaysOnTopWanted: spec window.always_on_top was requested
	// (ConfigureWindow StackMode=Above, xwindow.SetAlwaysOnTop).
	AlwaysOnTopWanted bool
}

// facts is the single internal scene description every per-id check reads.
// Run(Input) and RunView(ViewInput) both flatten into it, which is what
// makes the two entry points provably agree (parity test).
type facts struct {
	pins         []board.PinView // ALL pins; visibility is per PinView.Visible
	captureW     int
	clientW      int
	clientH      int
	geo          board.Geometry
	dups         []uint32
	obscured     []uint32
	focusWin     uint32
	ourWin       uint32
	overlay      bool // reserved: no id reads it today (FM4 is guarded by composite's layer split, not by a check)
	ringFirst    uint64
	ringDropped  uint64
	pointer      image.Point
	pointerKnown bool
	alphaPins    map[string]bool
	helper       bool
	alwaysOnTop  bool
}

// IDs is the complete, closed list of check ids this package can emit
// (§5 row 22). TestCheckIDsAreAllReachable proves every one of them has a
// triggering table case, and that Run/RunView never emit an id off this list.
func IDs() []string {
	return append([]string(nil), allIDs...)
}

var allIDs = []string{
	"pinNotAtEngineScale",
	"pinClipped",
	"boardOffscreen",
	"unmapped",
	"depthUnsupported",
	"scaleRefOutOfBand",
	"scaleRefUnmatchable",
	"templateTooSmallAfterScale",
	"zoneZeroArea",
	"zoneOutsideSource",
	"pinHasAlpha",
	"pointerOverPin",
	"helperPresent",
	"duplicateClass",
	"obscuredAbove",
	"focusNotOurs",
	"eventsOverflow",
	"alwaysOnTopUnsupported",
	"notReady",
}

// Run computes the active ledger for a live board (row 22's signature).
// It only READS b (via board's deep-copy ViewAt) and returns the entries
// that are firing right now; empty/nil when the scene is healthy. Sorted by
// level (error|warn|info) then id then pin then msg.
func Run(in Input) []Check { return ledger(in.facts()) }

// RunView computes the same ledger from the immutable *board.View snapshot
// the sandbox Checker already holds — the entry point S14's adapter calls.
// Same sort and same "only active entries" contract as Run; for a scene
// describable by both inputs the two results are identical (parity test).
func RunView(in ViewInput) []Check { return ledger(in.facts()) }

// ScanAlphaPins reports the ids of the board's pins whose decoded source
// contains alpha<255 pixels (FM16). It is the one-shot startup scanner the
// owner uses to fill ViewInput.AlphaPins; Run(Input) calls it per stamp, so
// a hot board with large alpha assets should drive RunView instead.
// Pure read (board.PinImage.HasAlpha documents why per-call scanning is
// acceptable for a one-shot at startup).
func ScanAlphaPins(b *board.Board) []string {
	if b == nil {
		return nil
	}
	var out []string
	for _, p := range b.Pins {
		if p != nil && p.Src != nil && p.Src.HasAlpha() {
			out = append(out, p.ID)
		}
	}
	return out
}

// facts builders -------------------------------------------------------------

func (in Input) facts() facts {
	f := facts{
		geo:          in.G,
		dups:         in.Dups,
		obscured:     in.Obscured,
		focusWin:     in.FocusWin,
		ourWin:       in.OurWin,
		overlay:      in.Overlay,
		ringFirst:    in.RingFirst,
		ringDropped:  in.RingDropped,
		pointer:      in.Pointer,
		pointerKnown: in.Pointer != image.Point{},
		alphaPins:    map[string]bool{},
	}
	if in.B != nil {
		v := in.B.ViewAt(in.G)
		f.pins = v.Pins
		f.captureW = v.CaptureW
		f.clientW, f.clientH = v.W, v.H
		for _, id := range ScanAlphaPins(in.B) {
			f.alphaPins[id] = true
		}
	}
	return f
}

func (in ViewInput) facts() facts {
	f := facts{
		dups:         in.Dups,
		obscured:     in.Obscured,
		focusWin:     in.FocusWin,
		ourWin:       in.OurWin,
		overlay:      in.Overlay,
		ringDropped:  in.RingDropped,
		pointer:      in.Pointer,
		pointerKnown: in.Pointer != image.Point{},
		alphaPins:    map[string]bool{},
		helper:       in.Helper,
		alwaysOnTop:  in.AlwaysOnTopWanted,
	}
	if in.V != nil {
		f.pins = in.V.Pins
		f.captureW = in.V.CaptureW
		f.clientW, f.clientH = in.V.W, in.V.H
		f.geo = in.V.Geo
		f.ringFirst = in.V.EventsSince
	}
	for _, id := range in.AlphaPins {
		f.alphaPins[id] = true
	}
	return f
}

// visiblePins returns the pins that are actually painted. Screen-truth
// checks (pinClipped, pinNotAtEngineScale, pointerOverPin, pinHasAlpha,
// lost_zones) read it; spec-authoring checks (zones, bands, template size)
// read f.pins, because a hidden pin's declaration is still a trap for the
// agent who unhides it.
func (f facts) visiblePins() []board.PinView {
	out := make([]board.PinView, 0, len(f.pins))
	for _, p := range f.pins {
		if p.Visible {
			out = append(out, p)
		}
	}
	return out
}

// ledger runs every per-id pure function and sorts the union.
func ledger(f facts) []Check {
	var out []Check
	for _, fn := range checkFuncs {
		out = append(out, fn(f)...)
	}
	sortChecks(out)
	return out
}

// checkFuncs is the closed dispatch list, one pure function per id (the
// order is irrelevant — the output is sorted — but it mirrors allIDs).
var checkFuncs = []func(facts) []Check{
	checkPinNotAtEngineScale,
	checkPinClipped,
	checkBoardOffscreen,
	checkUnmapped,
	checkDepthUnsupported,
	checkScaleRefOutOfBand,
	checkScaleRefUnmatchable,
	checkTemplateTooSmallAfterScale,
	checkZoneZeroArea,
	checkZoneOutsideSource,
	checkPinHasAlpha,
	checkPointerOverPin,
	checkHelperPresent,
	checkDuplicateClass,
	checkObscuredAbove,
	checkFocusNotOurs,
	checkEventsOverflow,
	checkAlwaysOnTopUnsupported,
	checkNotReady,
}

func sortChecks(cs []Check) {
	sort.SliceStable(cs, func(i, j int) bool {
		li, lj := levelRank(cs[i].Level), levelRank(cs[j].Level)
		if li != lj {
			return li < lj
		}
		if cs[i].ID != cs[j].ID {
			return cs[i].ID < cs[j].ID
		}
		if cs[i].Pin != cs[j].Pin {
			return cs[i].Pin < cs[j].Pin
		}
		return cs[i].Msg < cs[j].Msg
	})
}

func levelRank(l string) int {
	switch l {
	case LevelError:
		return 0
	case LevelWarn:
		return 1
	default:
		return 2
	}
}

// Small formatting helpers -----------------------------------------------------

func fmtRect(r board.Rect) string {
	return fmt.Sprintf("%d,%d,%d,%d", r.X, r.Y, r.W, r.H)
}

func idx(a []int, i int) int {
	if i < len(a) {
		return a[i]
	}
	return 0
}

func hexIDs(ids []uint32) string {
	s := make([]string, 0, len(ids))
	for _, id := range ids {
		s = append(s, fmt.Sprintf("0x%x", id))
	}
	return strings.Join(s, ",")
}

// The checks ------------------------------------------------------------------

// checkPinNotAtEngineScale (error, FM3) — the scale rule of §4.1 is the one
// invariant the fixture exists to guarantee: the artwork must appear on
// screen at exactly the size the engine's f = capture_w/scale_ref_w resample
// of the template will look for (pkg/automation/actions.go:1301
// templateScale). board computes AtEngineScale (board/snapshot.go); this
// check QUOTES BOTH NUMBERS — what the screen shows and what the engine
// will look for — so a "matcher broken" report can be falsified from the
// ledger alone.
func checkPinNotAtEngineScale(f facts) []Check {
	if f.captureW <= 0 {
		return nil // no capture width yet: scaleRef/board checks stay quiet too
	}
	var out []Check
	for _, p := range f.visiblePins() {
		if p.AtEngineScale {
			continue
		}
		natW := idx(p.Natural, 0)
		want := board.RecommendedRenderW(natW, f.captureW, p.ScaleRefW)
		shows := idx(p.Render, 0)
		out = append(out, Check{
			ID:    "pinNotAtEngineScale",
			Level: LevelError,
			Pin:   p.ID,
			Msg: fmt.Sprintf("pin %q: the screen shows it %d px wide, the engine will look for %d px (natural_w %d, capture_w %d, scale_ref_w %d => round(natural_w*capture_w/scale_ref_w) = %d) — every find_image on this template misses by construction (§4.1, FM3)",
				p.ID, shows, want, natW, f.captureW, p.ScaleRefW, want),
			Hint: "owner: Pin.ResolveRender(capture_w) in cmd/autobox/board/pin.go, or fix the pin's width/scale_ref_w in the spec so the §4.1 rule holds; then re-GET /board and read at_engine_scale",
		})
	}
	return out
}

// checkPinClipped (warn, FM7) — PinView.Clipped is board's own verdict
// (Rect.Clamp against Rect{0,0,W,H}); the message names the pixel delta on
// every side so /health.checks alone proves which part of the artwork is
// never painted.
func checkPinClipped(f facts) []Check {
	client := board.Rect{X: 0, Y: 0, W: f.clientW, H: f.clientH}
	var out []Check
	for _, p := range f.visiblePins() {
		if !p.Clipped {
			continue
		}
		r := p.ClientRect
		left := max(0, client.X-r.X)
		top := max(0, client.Y-r.Y)
		right := max(0, r.X+r.W-(client.X+client.W))
		bottom := max(0, r.Y+r.H-(client.Y+client.H))
		out = append(out, Check{
			ID:    "pinClipped",
			Level: LevelWarn,
			Pin:   p.ID,
			Msg: fmt.Sprintf("pin %q at %s hangs %d px left, %d px top, %d px right, %d px bottom outside the %dx%d client area — that part is never painted and a zone centre in it addresses a non-existent pixel",
				p.ID, fmtRect(r), left, top, right, bottom, f.clientW, f.clientH),
			Hint: "move/shrink the pin (spec pin at:/width or POST /pins) so its client rect fits Rect{0,0," +
				fmt.Sprint(f.clientW) + "," + fmt.Sprint(f.clientH) + "}; the clamp rule is Rect.Clamp in cmd/autobox/board/geometry.go (FM7)",
		})
	}
	return out
}

// checkBoardOffscreen (warn, FM6) — the client rectangle vs the LIVE root
// size (Geometry.RootSize, read per call by LiveGeometry, FM12). A part of
// the board off the root is captured as BLACK by the engine's target
// (pkg/target/x11.go:168 visibleClip pastes the visible part into a
// client-sized canvas), so a template whose pixels are off-screen "cannot be
// found" although /compare says identical. The message reports
// missing_w/missing_h and the zones that fell outside the visible part.
func checkBoardOffscreen(f facts) []Check {
	if f.geo.RootSize.W <= 0 || f.geo.RootSize.H <= 0 {
		return nil // no live root size yet — notReady/unmapped own that state
	}
	c := f.geo.Client
	if c.W <= 0 || c.H <= 0 {
		return nil
	}
	vis := c.Intersect(f.geo.RootSize) // both are root coordinates
	if vis == c {
		return nil
	}
	missingW := c.W - vis.W
	missingH := c.H - vis.H
	// A zone is LOST when its client rect is not fully inside the visible
	// part (root px). Unresolved pins (empty client rect) are skipped —
	// they paint nothing, and pinNotAtEngineScale already shouts about them.
	var lost []string
	for _, p := range f.visiblePins() {
		if p.ClientRect.Empty() {
			continue
		}
		for _, z := range p.ZonesOut {
			if z.RectClient.Empty() {
				continue
			}
			rootZone := board.Rect{X: z.RectClient.X + c.X, Y: z.RectClient.Y + c.Y, W: z.RectClient.W, H: z.RectClient.H}
			if rootZone.Intersect(vis) != rootZone {
				lost = append(lost, p.ID+"/"+z.ID)
			}
		}
	}
	out := []Check{{
		ID:    "boardOffscreen",
		Level: LevelWarn,
		Msg: fmt.Sprintf("board client %dx%d at root %d,%d is not fully on the %dx%d root: missing_w=%d missing_h=%d lost_zones=%d (%s)",
			c.W, c.H, c.X, c.Y, f.geo.RootSize.W, f.geo.RootSize.H, missingW, missingH, len(lost), strings.Join(lost, ",")),
		Hint: "pkg/target/x11.go:168 visibleClip captures only the on-screen part and pastes BLACK for the rest (FM6): move the window fully on-screen (spec window.x/y sized to the live root; AGENTS.md measured case: 500x1030 at -350,300 on 1280x800 loses 350x530 px)",
	}}
	if len(lost) > 0 {
		out[0].Msg += " — zones outside the visible part: " + strings.Join(lost, ", ")
	}
	return out
}

// checkUnmapped (warn) — map_state != "viewable" means X has no pixels for
// us at all: GetImage Match-errors or reads garbage, and the black-paste
// path is irrelevant because EVERYTHING is black.
func checkUnmapped(f facts) []Check {
	if f.geo.MapState == "" || f.geo.MapState == "viewable" {
		return nil
	}
	return []Check{{
		ID:    "unmapped",
		Level: LevelWarn,
		Msg:   fmt.Sprintf("window %s map_state=%q — the server has no pixels for us; every capture of the client area is undefined", f.geo.WinID, f.geo.MapState),
		Hint:  "owner maps the window in xwindow.New (cmd/autobox/xwindow/window.go, waitMapNotify); if a WM unmapped us after `box.sh up`, re-run `box.sh down && box.sh up` and check the ready-file",
	}}
}

// checkDepthUnsupported (warn, FM30) — xwindow.New only accepts (depth,bpp)
// in {(24,32),(32,32)} and asserts LSB; if geometry reports anything else,
// the Present/Readback byte layout assumptions are already broken (an odd
// depth like 16 on the screen we landed on).
func checkDepthUnsupported(f facts) []Check {
	if f.geo.MapState == "" {
		return nil // no geometry read yet: notReady owns that state
	}
	d, b := f.geo.Depth, f.geo.BPP
	if (d == 24 && b == 32) || (d == 32 && b == 32) {
		return nil
	}
	return []Check{{
		ID:    "depthUnsupported",
		Level: LevelWarn,
		Msg:   fmt.Sprintf("window %s is depth %d / %d bpp — outside the (24,32)/(32,32) allow-list xwindow paints against, so PutImage/GetImage byte layout is not what composite assumed", f.geo.WinID, d, b),
		Hint:  "restart the display with a true-colour screen (`xvfb.sh up` pins 1280x800x24, plan row 33); the allow-list and the LSB assertion live in cmd/autobox/xwindow/window.go New (FM30)",
	}}
}

// checkScaleRefOutOfBand (warn, FM17) — the engine's templateScale refuses
// f = capture_w/scale_ref_w outside plausibleScaleMin..plausibleScaleMax =
// 0.4..2.5 PERMANENTLY (pkg/autodsl/consts.go): every frame
// computes the same wrong factor. The negated comparison form mirrors
// checkScale so a NaN can never pass a range test (finder.go:196 comment).
func checkScaleRefOutOfBand(f facts) []Check {
	var out []Check
	for _, p := range f.pins {
		sc := p.EngineScale
		if sc == 0 {
			continue // no capture width or no scale_ref: other checks own it
		}
		if !(sc < plausibleScaleMin || sc > plausibleScaleMax) {
			continue
		}
		out = append(out, Check{
			ID:    "scaleRefOutOfBand",
			Level: LevelWarn,
			Pin:   p.ID,
			Msg: fmt.Sprintf("pin %q: the engine's factor capture_w/scale_ref_w = %d/%d = %.3f is outside the plausibleScale band %.1f..%.1f — templateScale returns errPermanentMatch, the step fails on EVERY frame (pkg/automation/actions.go:1291-1292)",
				p.ID, f.captureW, p.ScaleRefW, sc, plausibleScaleMin, plausibleScaleMax),
			Hint: fmt.Sprintf("declare scale_ref_w between %d and %d for capture_w %d (or change the capture width) so the ratio lands in 0.4..2.5 — §4.1; GET /board echoes engine_scale_in_band", int(float64(f.captureW)/plausibleScaleMax+0.999), int(float64(f.captureW)/plausibleScaleMin), f.captureW),
		})
	}
	return out
}

// checkScaleRefUnmatchable (warn, FM17) — checkScale's outer band
// [1/maxScaleFactor, maxScaleFactor] = [0.25, 4.0]
// (pkg/autodsl/consts.go MaxScaleFactor, applied by checkScale in
// pkg/automation/finder.go). It is strictly
// wider than the plausibleScale band above, so this check firing means the
// resample the engine would attempt is not even a "resized mirror" — the
// scale_ref number is simply wrong. 0.3 fires ONLY scaleRefOutOfBand (it is
// inside 0.25..4.0); 0.1 fires BOTH; 0.9 fires neither.
func checkScaleRefUnmatchable(f facts) []Check {
	var out []Check
	for _, p := range f.pins {
		sc := p.EngineScale
		if sc == 0 {
			continue
		}
		if !(sc < minScaleFactor || sc > maxScaleFactor) {
			continue
		}
		out = append(out, Check{
			ID:    "scaleRefUnmatchable",
			Level: LevelWarn,
			Pin:   p.ID,
			Msg: fmt.Sprintf("pin %q: factor capture_w/scale_ref_w = %d/%d = %.3f is outside the matcher band [1/maxScaleFactor, maxScaleFactor] = [%g, %g] — checkScale rejects the resample outright, this is not a resized mirror but a wrong number (pkg/autodsl/consts.go)",
				p.ID, f.captureW, p.ScaleRefW, sc, minScaleFactor, maxScaleFactor),
			Hint: "the scale_ref_w to pass is the width of the capture this crop's pixels are natural in (§4.1); compare ViewPin.scale_ref_w with GET /geometry.capture_w and fix the spec",
		})
	}
	return out
}

// checkTemplateTooSmallAfterScale (warn, row 22) — the engine resamples the
// template by f before searching; below 8 px on either dimension the match
// is no longer falsifiable (colour noise dominates) even though actions.go
// would accept the factor. Dimensions are the engine's: round(natural × f)
// via the same integer rule the fixture paints by (§4.1).
func checkTemplateTooSmallAfterScale(f facts) []Check {
	if f.captureW <= 0 {
		return nil
	}
	var out []Check
	for _, p := range f.pins {
		nw, nh := idx(p.Natural, 0), idx(p.Natural, 1)
		tw := board.RecommendedRenderW(nw, f.captureW, p.ScaleRefW)
		th := board.RecommendedRenderW(nh, f.captureW, p.ScaleRefW)
		if tw <= 0 || th <= 0 {
			continue
		}
		if tw >= minTemplateDimPx && th >= minTemplateDimPx {
			continue
		}
		out = append(out, Check{
			ID:    "templateTooSmallAfterScale",
			Level: LevelWarn,
			Pin:   p.ID,
			Msg: fmt.Sprintf("pin %q: the template the engine searches is %dx%d px after scaling (natural %dx%d x factor %.3f = capture_w %d/scale_ref_w %d) — below the %d px minimum dimension, a match there is noise",
				p.ID, tw, th, nw, nh, p.EngineScale, f.captureW, p.ScaleRefW, minTemplateDimPx),
			Hint: "crop less tightly or raise the pin's rendered size toward capture width (smaller scale_ref_w for the same crop, §4.1); the engine's own guard is checkScale (pkg/autodsl/consts.go)",
		})
	}
	return out
}

// checkZoneZeroArea (warn, row 22) — a zone with zero source area maps to a
// zero client rect: its centre is a coin flip and a click "in" it is
// undefined. AreaSourcePx is board's own verdict (board/snapshot.go).
func checkZoneZeroArea(f facts) []Check {
	var out []Check
	for _, p := range f.pins {
		for _, z := range p.ZonesOut {
			if z.AreaSourcePx != 0 {
				continue
			}
			out = append(out, Check{
				ID:    "zoneZeroArea",
				Level: LevelWarn,
				Pin:   p.ID,
				Msg: fmt.Sprintf("pin %q zone %q: source rect [%s] has zero area (w=%d h=%d => %d px) — its centre is not a pixel of anything",
					p.ID, z.ID, fmtRect(z.RectSource), z.RectSource.W, z.RectSource.H, z.AreaSourcePx),
				Hint: "zone rects are [x,y,w,h] in the SOURCE image's px (§4.2); give the zone a positive w and h (spec.Validate rejects this at load — this pin arrived at runtime, so the ledger is the only gate)",
			})
		}
	}
	return out
}

// checkZoneOutsideSource (warn, row 22) — the zone was declared in source
// px but reaches outside the decoded image; the mapped client rect then
// points at pixels the artwork never paints.
func checkZoneOutsideSource(f facts) []Check {
	var out []Check
	for _, p := range f.pins {
		nw, nh := idx(p.Natural, 0), idx(p.Natural, 1)
		if nw <= 0 || nh <= 0 {
			continue
		}
		for _, z := range p.ZonesOut {
			r := z.RectSource
			if r.W <= 0 || r.H <= 0 {
				continue // zoneZeroArea owns malformed rects
			}
			if r.X >= 0 && r.Y >= 0 && r.X+r.W <= nw && r.Y+r.H <= nh {
				continue
			}
			out = append(out, Check{
				ID:    "zoneOutsideSource",
				Level: LevelWarn,
				Pin:   p.ID,
				Msg: fmt.Sprintf("pin %q zone %q: source rect [%s] leaves the %dx%d source image (x=%d y=%d x+w=%d y+h=%d)",
					p.ID, z.ID, fmtRect(r), nw, nh, r.X, r.Y, r.X+r.W, r.Y+r.H),
				Hint: "zones are declared in the SOURCE image's own px and map by render_w/natural_w (§4.1): re-declare the zone inside [0,0," + fmt.Sprint(nw) + "," + fmt.Sprint(nh) + "] or crop the pin image to include it",
			})
		}
	}
	return out
}

// checkPinHasAlpha (warn, FM16) — an alpha-bearing source is COMPOSITED onto
// the background (composite's AlphaMode, plan row 12), so the frame's RGB at
// the pin is not the template file's raw RGB: the colour score differs and
// the reason must be on the record. The alpha fact comes from the owner
// (ViewInput.AlphaPins, computed once from PinImage.HasAlpha) — this package
// never scans pixels on the hot path.
func checkPinHasAlpha(f facts) []Check {
	var out []Check
	for _, p := range f.visiblePins() {
		if !f.alphaPins[p.ID] {
			continue
		}
		out = append(out, Check{
			ID:    "pinHasAlpha",
			Level: LevelWarn,
			Pin:   p.ID,
			Msg:   fmt.Sprintf("pin %q: source image contains pixels with alpha<255 — what is painted is the COMPOSITED result over the background, not the template's raw RGB (FM16)", p.ID),
			Hint:  "expect the captured colour to differ from the file's RGB by the blend (cmd/autobox/composite AlphaMode decision, plan row 12); use an opaque/flattened asset if the run compares raw colours, or account for the blend in the assertion",
		})
	}
	return out
}

// checkPointerOverPin (info, FM15) — the cursor is composited INTO the
// capture (pkg/av/device.go:73, xcbgrab.c:479-480), so two identical runs
// score differently depending on where the pointer parked. Info: it is a
// state of the moment, not a defect. Pointer is root px (Presenter.Pointer);
// the zero point means "never queried" and stays silent. PinView carries no
// ZOrder, so "over" is reported for every visible pin whose rect contains
// the point (definition order).
func checkPointerOverPin(f facts) []Check {
	if !f.pointerKnown || f.geo.MapState == "" {
		return nil
	}
	c := image.Point{X: f.pointer.X - f.geo.Client.X, Y: f.pointer.Y - f.geo.Client.Y}
	var out []Check
	for _, p := range f.visiblePins() {
		if !p.ClientRect.Contains(c) {
			continue
		}
		out = append(out, Check{
			ID:    "pointerOverPin",
			Level: LevelInfo,
			Pin:   p.ID,
			Msg: fmt.Sprintf("pointer at root %d,%d (client %d,%d) sits inside pin %q (client rect [%s]) — the cursor is composited into the capture over this template (FM15)",
				f.pointer.X, f.pointer.Y, c.X, c.Y, p.ID, fmtRect(p.ClientRect)),
			Hint: "warp the pointer off the board before scoring a pair of runs (`xwarppointer`/xdotool to a corner outside every pin); GET /pointer proves where it is between runs",
		})
	}
	return out
}

// checkHelperPresent (info, FM14) — the -helper twin is INTENTIONAL: a 1×1
// InputOnly root child sharing WM_CLASS (xwindow/helper.go), the decoy that
// keeps the engine's InputOnly filter honest (pkg/display/x11.go:184;
// xwindow.DuplicateClassWins filters it too, so it never appears in Dups).
// Trigger rule: the owner declares Helper in ViewInput — checks has no X
// access and Dups deliberately excludes the twin, so config intent is the
// only truthful signal. Never fires from Run(Input) (no intent slot).
func checkHelperPresent(f facts) []Check {
	if !f.helper {
		return nil
	}
	return []Check{{
		ID:    "helperPresent",
		Level: LevelInfo,
		Msg:   "started with -helper: a 1x1 InputOnly window shares WM_CLASS Autobox on purpose (FM14 decoy); pkg/display/x11.go:184 and DuplicateClassWins filter it, so zen-cap's window list shows two but the engine resolves the real board",
		Hint:  "intentional — if the run fails to resolve the board, the failure is elsewhere (`zen-cap windows`-style enumeration by class, plan row 16); drop -helper to remove the twin",
	}}
}

// checkDuplicateClass (warn, FM13) — another InputOutput window with our
// WM_CLASS exists. The engine's selector takes the LARGEST match
// (pkg/automation/windows.go:319-321), so a stale bigger board steals the
// clicks. The -helper twin is NOT in Dups (DuplicateClassWins filters
// InputOnly, xwindow/readback.go), so every entry here is a real rival.
func checkDuplicateClass(f facts) []Check {
	if len(f.dups) == 0 {
		return nil
	}
	return []Check{{
		ID:    "duplicateClass",
		Level: LevelWarn,
		Msg: fmt.Sprintf("%d other window(s) share our WM_CLASS: %s — selectWindow picks the LARGEST match (pkg/automation/windows.go:319-321), so a stale second board can steal this run's clicks (FM13)",
			len(f.dups), hexIDs(f.dups)),
		Hint: "retire the old board (`box.sh down`; it refuses to adopt a port or a ready-file it did not create) or change window.class in the spec; `xdotool search --class Autobox` lists them",
	}}
}

// checkObscuredAbove (warn, FM9) — windows stacked above us per QueryTree.
// /board.png and /truth.png are clipped IDENTICALLY by the server, so
// /compare still says identical while zen-cap's screen capture reads black
// under the cover.
func checkObscuredAbove(f facts) []Check {
	if len(f.obscured) == 0 {
		return nil
	}
	return []Check{{
		ID:    "obscuredAbove",
		Level: LevelWarn,
		Msg: fmt.Sprintf("%d window(s) are stacked above us and cover part of the client area: %s — /compare stays `identical` while the engine's capture sees black there (FM9)",
			len(f.obscured), hexIDs(f.obscured)),
		Hint: "move/close the covering window, or start with window.always_on_top: true (ConfigureWindow StackMode=Above, xwindow.SetAlwaysOnTop) — see also alwaysOnTopUnsupported (D7)",
	}}
}

// checkFocusNotOurs (warn, FM23) — without a WM keys follow focus, and
// pkg/target/x11.go only ASKS the WM to focus us. xgb defines
// InputFocusNone = 0 and InputFocusPointerRoot = 1
// (xgb@v1.3.0/xproto/xproto.go:3227-3228 — verified), and a session with no
// WM reports focus_win = 1 (PointerRoot), NOT 0; the previous wording had the
// two constants the wrong way round. An adapter whose Focus() call failed must
// pass OurWin 0, i.e. no opinion, not a focus of 0.
func checkFocusNotOurs(f facts) []Check {
	if f.ourWin == 0 || f.focusWin == f.ourWin {
		return nil
	}
	meaning := ""
	switch f.focusWin {
	case 0:
		meaning = " = xproto.InputFocusNone, i.e. NO window has the focus at all"
	case 1:
		meaning = " = xproto.InputFocusPointerRoot: with no WM the input focus follows the POINTER, so keys go to whatever window the pointer is over right now"
	case 2:
		meaning = " = xproto.InputFocusParent"
	case 3:
		meaning = " = xproto.InputFocusFollowKeyboard"
	}
	return []Check{{
		ID:    "focusNotOurs",
		Level: LevelWarn,
		Msg: fmt.Sprintf("input focus is 0x%08x%s, not our window 0x%08x — a `type` step can report ok and deliver nothing here",
			f.focusWin, meaning, f.ourWin),
		Hint: "click inside the board (or raise it) immediately before the `type` step: under PointerRoot a key press goes to the window under the pointer, so the click that positions the pointer IS the focus request (FM23: pkg/target/x11.go:323-328 only asks the WM, and on `:99` there is none); prove the keys landed with GET /events?kind=key",
	}}
}

// checkEventsOverflow (error, FM19) — the ring evicted events: the click an
// agent came back to read may already be gone, and Event.checks stamps cannot
// resurrect a dropped seq, so this is error-level (review note 41).
func checkEventsOverflow(f facts) []Check {
	if f.ringDropped == 0 {
		return nil
	}
	return []Check{{
		ID:    "eventsOverflow",
		Level: LevelError,
		Msg: fmt.Sprintf("event ring dropped %d evicted events; oldest seq still retrievable is %d — a cursor reading seq < %d now silently reads a hole (FM19)",
			f.ringDropped, f.ringFirst, f.ringFirst),
		Hint: "raise --max-events / sandbox.Config.RingCap (board.DefaultRingCap = 4096) or drain GET /events?since= more often; /health.events reports count/cap/first_seq/dropped live — dropped is REAL evictions only (a soft clear shows as cleared_through_seq, never here)",
	}}
}

// checkAlwaysOnTopUnsupported (warn, D7) — trigger rule, stated because
// checks cannot see the server's stacking policy directly: the OWNER
// declared always_on_top (ViewInput.AlwaysOnTopWanted, from the spec flag,
// applied by xwindow.SetAlwaysOnTop) and the stacking-order evidence
// (Obscured, computed by xwindow.ObscuredAbove from QueryTree) STILL shows
// windows above us. If StackMode=Above had been honoured nothing could be
// above us, so the server ignored it (a no-compositor Xvfb may, plan
// open-questions). Never fires from Run(Input): no intent slot there.
func checkAlwaysOnTopUnsupported(f facts) []Check {
	if !f.alwaysOnTop || len(f.obscured) == 0 {
		return nil
	}
	return []Check{{
		ID:    "alwaysOnTopUnsupported",
		Level: LevelWarn,
		Msg: fmt.Sprintf("always_on_top was requested but %d window(s) remain above us (%s): this server ignored ConfigureWindow(StackMode=Above) (D7)",
			len(f.obscured), hexIDs(f.obscured)),
		Hint: "on Xvfb there is no compositor to honour Above against later maps: raise the covering window last-first, use window.override_redirect: true (D7 trade-offs: it leaves _NET_CLIENT_LIST), or accept the obscuring and re-run S10's obscure-then-unobscure /compare before trusting a score",
	}}
}

// checkNotReady (warn, §2.3/§4.4) — the ledger runs before the fixture ever
// reported being viewable: map_state was never filled, i.e. no LiveGeometry
// has succeeded since startup (before the first Prime, or the owner's geo
// cache is still empty). Every geometry-dependent check deliberately stays
// quiet while this fires, so the ledger names the root cause once.
func checkNotReady(f facts) []Check {
	if f.geo.MapState != "" {
		return nil
	}
	return []Check{{
		ID:    "notReady",
		Level: LevelWarn,
		Msg:   "geometry has never been read (map_state empty): the board is not primed — no LiveGeometry result backs this ledger yet, so READY/`-ready-file` and /health must not be treated as post-Present+Sync truth (§4.4)",
		Hint:  "owner: sandbox.Prime runs the first Render+Present+Sync and stamps ready (cmd/autobox/sandbox/sandbox.go); xwindow.LiveGeometry (cmd/autobox/xwindow/readback.go) fills map_state — check the process did not die before READY",
	}}
}
