// specs_test.go — P10 gate 3: the arithmetic of the two row-30 example specs,
// proven against the CODE (spec.Load -> ToPinOpts -> board.NewPin ->
// ResolveRender(captureW), the same chain run.go's buildScene walks) rather
// than by hand. If RecommendedRenderW ever disagrees with the numbers written
// in the YAML comments, this test names both.
//
// Headless: no X, no net/http, `env -u DISPLAY` clean.
package assets_test

import (
	"image"
	"testing"

	"autobox/board"
	"autobox/spec"
)

// buildPins is run.go buildScene's pin path, verbatim in order: Load (root ""
// => every autobox:// reference resolves from the binary, D12), ResolveImage,
// ProbeAndDecode, ToPinOpts, NewPin, ResolveRender(captureW), Upsert. It
// returns the board, the capture width the spec implies and the scene file.
func buildPins(t *testing.T, name string) (*board.Board, int, *spec.File) {
	t.Helper()
	lim := spec.DefaultLimits()
	f, err := spec.Load("autobox://specs/"+name, "", lim)
	if err != nil {
		t.Fatalf("spec.Load(%s): %v", name, err)
	}
	captureW := f.Window.Width
	if f.Capture.Scope == "screen" {
		captureW = f.Capture.Width
	}
	b := board.New(f.Window.Width, f.Window.Height, captureW, board.Background{Mode: f.Background.Mode})
	for _, p := range f.Pins {
		src, err := spec.ResolveImage("", "", p.Image)
		if err != nil {
			t.Fatalf("%s pin %q: ResolveImage: %v", name, p.ID, err)
		}
		pi, err := spec.ProbeAndDecode(src, lim)
		if err != nil {
			t.Fatalf("%s pin %q: ProbeAndDecode: %v", name, p.ID, err)
		}
		opts, err := p.ToPinOpts()
		if err != nil {
			t.Fatalf("%s pin %q: ToPinOpts: %v", name, p.ID, err)
		}
		pin, err := board.NewPin(p.ID, pi, opts)
		if err != nil {
			t.Fatalf("%s pin %q: NewPin: %v", name, p.ID, err)
		}
		if err := pin.ResolveRender(captureW); err != nil {
			t.Fatalf("%s pin %q: ResolveRender(%d): %v", name, p.ID, captureW, err)
		}
		if err := b.Upsert(pin); err != nil {
			t.Fatalf("%s pin %q: Upsert: %v", name, p.ID, err)
		}
	}
	return b, captureW, f
}

func pinOf(t *testing.T, b *board.Board, id string) *board.Pin {
	t.Helper()
	for _, p := range b.Pins {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("board has no pin %q", id)
	return nil
}

func zoneOf(t *testing.T, p *board.Pin, id string) board.Zone {
	t.Helper()
	for _, z := range p.Zones {
		if z.ID == id {
			return z
		}
	}
	t.Fatalf("pin %q has no zone %q", p.ID, id)
	return board.Zone{}
}

// TestTwoButtonsSpecReproducesTheLabGeometry pins the numbers
// .scratch/xvfb-lab/README.md quotes: window 300x200+120+520, the sprite
// painted 1:1 at client (60,100), its centre at client (116,110) == root
// (236,630).
func TestTwoButtonsSpecReproducesTheLabGeometry(t *testing.T) {
	b, captureW, f := buildPins(t, "two_buttons.yaml")
	if captureW != 300 {
		t.Fatalf("capture_w = %d, want 300 (window scope, client width)", captureW)
	}
	if got := (image.Point{X: f.Window.Width, Y: f.Window.Height}); got.X != 300 || got.Y != 200 {
		t.Fatalf("window = %v, want 300x200", got)
	}
	if got := (image.Point{X: f.Window.X, Y: f.Window.Y}); got.X != 120 || got.Y != 520 {
		t.Fatalf("window origin = %v, want 120,520", got)
	}

	crop := pinOf(t, b, "december_button")
	if crop.At != (image.Point{X: 60, Y: 100}) {
		t.Errorf("december_button at = %v, want (60,100) — the lab's client position", crop.At)
	}
	// 1:1: the render IS the file, so the sprite is painted where the lab painted it.
	if crop.RenderW != crop.NaturalW || crop.RenderH != crop.NaturalH {
		t.Errorf("december_button render = %dx%d, want the natural %dx%d (fit none, scale 1)",
			crop.RenderW, crop.RenderH, crop.NaturalW, crop.NaturalH)
	}
	// The trap the spec's header quotes, in BOTH numbers: engine_scale with the
	// DEFAULTED scale_ref_w (112) at capture_w 300 would have painted the sprite
	// 300x54 (round(112*300/112), round(20*300/112)), putting its centre at
	// client (210,127) / root (330,647) instead of the lab's (236,630).
	if trap := board.RecommendedRenderW(crop.NaturalW, captureW, crop.NaturalW); trap != 300 {
		t.Errorf("RecommendedRenderW(112,300,112) = %d, want 300 (the §4.1 trap the spec warns about)", trap)
	}
	if trapH := board.RecommendedRenderW(crop.NaturalH, captureW, crop.NaturalW); trapH != 54 {
		t.Errorf("RecommendedRenderW(20,300,112) = %d, want 54", trapH)
	}
	if trapCentre := (board.Rect{X: 60, Y: 100, W: 300, H: 54}).Center(); trapCentre != (image.Point{X: 210, Y: 127}) {
		t.Errorf("the would-be engine_scale centre = %v, want (210,127)", trapCentre)
	}
	// And the number a script must NOT pass here: scale_ref 682 (that is
	// shopee_plate.yaml's frame) makes the engine look for a 49 px template.
	if wrong := board.RecommendedRenderW(crop.NaturalW, captureW, 682); wrong != 49 {
		t.Errorf("RecommendedRenderW(112,300,682) = %d, want 49 (the scale_ref a script must not pass here)", wrong)
	}
	// What the engine will actually do with this board: f = capture_w/scale_ref_w.
	if crop.ScaleRefW != 300 {
		t.Errorf("scale_ref_w = %d, want 300 (the width in which the sprite is natural HERE)", crop.ScaleRefW)
	}
	if got := crop.EngineScale(captureW); got != 1 {
		t.Errorf("engine scale = %v, want 1 (300/300 — a script must NOT resample on this board)", got)
	}
	if got := crop.RenderScale(); got != 1 {
		t.Errorf("render scale = %v, want 1", got)
	}

	wantClient := image.Point{X: 116, Y: 110}
	got := crop.ExpectedCenter(zoneOf(t, crop, "december_btn"))
	t.Logf("december_btn: render %dx%d, ExpectedCenter = client %v -> root %v (window at %d,%d)",
		crop.RenderW, crop.RenderH, got, image.Point{X: got.X + f.Window.X, Y: got.Y + f.Window.Y}, f.Window.X, f.Window.Y)
	if got != wantClient {
		t.Errorf("ExpectedCenter(december_btn) = %v, want client %v (the lab's (236,630) root point)", got, wantClient)
	}
	// root == client + the window origin, from INDEPENDENT sources (failure
	// mode 10: the assertion must not be a tautology).
	wantRoot := image.Point{X: 236, Y: 630}
	if root := (image.Point{X: got.X + f.Window.X, Y: got.Y + f.Window.Y}); root != wantRoot {
		t.Errorf("root centre = %v, want the lab's %v", root, wantRoot)
	}

	play := pinOf(t, b, "play_button")
	if play.RenderW != 54 || play.RenderH != 45 {
		t.Errorf("play_button render = %dx%d, want the natural 54x45", play.RenderW, play.RenderH)
	}
	gotPlay := play.ExpectedCenter(zoneOf(t, play, "play_btn"))
	t.Logf("play_btn: ExpectedCenter = client %v -> root %v", gotPlay,
		image.Point{X: gotPlay.X + f.Window.X, Y: gotPlay.Y + f.Window.Y})
	// The lab's OTHER window (300x180+800+560) held play_button.png at client
	// (100,40) and expected the click at root (927,622): same CLIENT centre
	// (127,62), a different root because this board is one window at 120,520.
	if want := (image.Point{X: 127, Y: 62}); gotPlay != want {
		t.Errorf("ExpectedCenter(play_btn) = %v, want %v (the lab's client centre for this sprite)", gotPlay, want)
	}
	// Nothing on this board may be off-scale, and nothing may be clipped:
	// -check must exit 0 AND stay warn-free on this one.
	assertAllAtEngineScale(t, b)
	assertClipped(t, b, nil)
}

// TestMirror560SpecRendersTheMirrorWidth pins the two numbers of the
// 560x1120 scrcpy shape: the 372-wide plate fills the mirror width (560) and
// the 112-px crop with scale_ref_w 682 renders 92 px wide.
func TestMirror560SpecRendersTheMirrorWidth(t *testing.T) {
	b, captureW, f := buildPins(t, "mirror_560.yaml")
	if captureW != 560 {
		t.Fatalf("capture_w = %d, want 560", captureW)
	}
	if f.Window.Width != 560 || f.Window.Height != 1120 {
		t.Fatalf("window = %dx%d, want 560x1120", f.Window.Width, f.Window.Height)
	}

	plate := pinOf(t, b, "phone_screen")
	t.Logf("phone_screen: natural %dx%d scale_ref_w %d -> render %dx%d (engine f %.4f)",
		plate.NaturalW, plate.NaturalH, plate.ScaleRefW, plate.RenderW, plate.RenderH, plate.EngineScale(captureW))
	if plate.RenderW != 560 {
		t.Errorf("phone_screen RenderW = %d, want 560 (round(372*560/372))", plate.RenderW)
	}
	if want := board.RecommendedRenderW(767, 560, 372); plate.RenderH != want {
		t.Errorf("phone_screen RenderH = %d, want %d (round(767*560/372))", plate.RenderH, want)
	}
	// The clip the spec's comment promises: the plate is taller than the
	// client, so pinClipped WARNS about exactly this many px.
	if over := plate.RenderH - f.Window.Height; over != 35 {
		t.Errorf("phone_screen hangs %d px below the 1120-px client, want 35", over)
	}

	crop := pinOf(t, b, "december_crop")
	t.Logf("december_crop: natural %dx%d scale_ref_w %d -> render %dx%d (engine f %.4f)",
		crop.NaturalW, crop.NaturalH, crop.ScaleRefW, crop.RenderW, crop.RenderH, crop.EngineScale(captureW))
	if crop.RenderW != 92 {
		t.Errorf("december_crop RenderW = %d, want 92 (round(112*560/682))", crop.RenderW)
	}
	if want := board.RecommendedRenderW(20, 560, 682); crop.RenderH != want || want != 16 {
		t.Errorf("december_crop RenderH = %d, want %d == round(20*560/682) == 16", crop.RenderH, want)
	}
	// Both pins are at engine scale (checks.pinNotAtEngineScale stays silent),
	// and the ONLY clipped pin is the plate's 35 px below the client — a
	// warn, and the spec's comment says so.
	assertAllAtEngineScale(t, b)
	assertClipped(t, b, map[string]int{"phone_screen": 35})

	// The crop sits on the plate's own copy of the same artwork: plate source
	// (279,170) — the TOP-LEFT of the 61x11 rect whose CENTRE (309,175) is where
	// zen-cap's own FindImageScaled puts the match (score 0.9060, corr 0.9281;
	// MatchDetail.X/Y = cx+nW/2, pkg/automation/finder.go:408) — mapped by
	// render_w/natural_w == 560/372.
	want := board.MapRect(board.Rect{X: 279, Y: 170}, plate.RenderScale(), image.Point{})
	t.Logf("plate source (279,170) maps to client (%d,%d); december_crop at (%d,%d)",
		want.X, want.Y, crop.At.X, crop.At.Y)
	if crop.At != (image.Point{X: want.X, Y: want.Y}) {
		t.Errorf("december_crop at = %v, want %v (the plate's own pixels for the same artwork)", crop.At, image.Point{X: want.X, Y: want.Y})
	}
	// And the two zone centres: (465,263) via the plate, (466,263) via the crop —
	// 1 px apart, i.e. sub-px rounding of two different render widths (91 vs 92),
	// not a scale gap. A `click x:-1 y:-1` after a match lands on that centre.
	pc := plate.ExpectedCenter(zoneOf(t, plate, "same_banner_372px"))
	cc := crop.ExpectedCenter(zoneOf(t, crop, "claim_btn"))
	t.Logf("zone centres: plate %v, crop %v (dx %d, dy %d)", pc, cc, cc.X-pc.X, cc.Y-pc.Y)
	if want := (image.Point{X: 465, Y: 263}); pc != want {
		t.Errorf("plate zone centre = %v, want %v", pc, want)
	}
	if want := (image.Point{X: 466, Y: 263}); cc != want {
		t.Errorf("crop zone centre = %v, want %v", cc, want)
	}
}

// assertAllAtEngineScale is the -check pre-flight the ledger will repeat with
// a live geometry: every visible pin painted at exactly the §4.1 rule, else
// checks emits error-level pinNotAtEngineScale and -check exits non-zero.
func assertAllAtEngineScale(t *testing.T, b *board.Board) {
	t.Helper()
	v := b.View()
	for _, p := range v.Pins {
		t.Logf("pin %s: natural %v scale_ref_w %d render %v fit %s render_scale %.6f engine_scale %.6f at_engine_scale %v clipped %v client_rect %v",
			p.ID, p.Natural, p.ScaleRefW, p.Render, p.Fit, p.RenderScale, p.EngineScale, p.AtEngineScale, p.Clipped, p.ClientRect)
		if !p.AtEngineScale {
			t.Errorf("pin %q is NOT at engine scale (render %v, capture_w %d, scale_ref_w %d) — checks would emit an error-level pinNotAtEngineScale",
				p.ID, p.Render, b.CaptureW, p.ScaleRefW)
		}
	}
}

// assertClipped pins the EXACT set of clipped pins and how far each hangs
// below the client's bottom edge. checks reports pinClipped at level warn
// (cmd/autobox/checks/checks.go checkPinClipped), so a warn is allowed for
// -check's exit code — but it must be the warn the spec's comment promises,
// not a surprise.
func assertClipped(t *testing.T, b *board.Board, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	for _, p := range b.View().Pins {
		if !p.Clipped {
			continue
		}
		offBottom := p.ClientRect.Y + p.ClientRect.H - b.H
		offRight := p.ClientRect.X + p.ClientRect.W - b.W
		got[p.ID] = max(offBottom, 0)
		if offRight > 0 {
			t.Errorf("pin %q hangs %d px off the RIGHT edge (client %d) — not the promised bottom clip", p.ID, offRight, b.W)
		}
	}
	if len(got) != len(want) {
		t.Errorf("clipped pins = %v, want %v", got, want)
	}
	for id, px := range want {
		if got[id] != px {
			t.Errorf("pin %q hangs %d px below the %d-px client, want %d", id, got[id], b.H, px)
		}
	}
}

// TestShopeePlateZoneIsWhereTheCropMatches locks shopee_plate.yaml's headline
// numbers to the ONE source of truth that matters for the e2e: zen-cap's own
// matcher. Measured with the engine's code path (FindImageScaled on the
// committed plate with the committed crop, scale = capture_w/scale_ref =
// 372/682 = 0.5455):
//
//	scale=0.5455 BEST pos=(309,175) score=0.9060 corr=0.9281
//	scale=1.0000 BEST pos=(315,175) score=0.3862 corr=0.1840   (the §4.1 "1:1 miss")
//
// d.X/d.Y IS the match CENTRE in capture px — pkg/automation/finder.go:408
// returns `MatchDetail{X: cx + nW/2, Y: cy + nH/2}` — so the 61x11 rect this
// match covers starts at (309-30, 175-5) = (279,170), and setFound/`click
// x:-1 y:-1` click the CENTRE. The plate is pinned at [0,40] at 1:1, so the
// declared rect becomes client (279,210,61,11) and the click lands on its
// centre, client (309,215), FOR FREE: no offset_x/offset_y is wanted (adding
// the +(render_w/2, render_h/2) = (30,5) the older notes asked for would push
// the click to (339,220), the rect's last column and row, and the board would
// report press_hit.offset (30,5)). The zone rect is therefore the measured
// match rect itself — top-left anchored, centre honoured — and the two pins
// that carry it must agree to the pixel, because hit-test resolves the click
// against BOTH of them (§4.6).
func TestShopeePlateZoneIsWhereTheCropMatches(t *testing.T) {
	b, captureW, _ := buildPins(t, "shopee_plate.yaml")
	plate := pinOf(t, b, "plate_frame")
	crop := pinOf(t, b, "december_crop")

	// The measured rect: CENTRE (309,175) reported by the matcher, rect anchored
	// at the top-left (279,170).
	const tx, ty = 279, 170
	if got := plate.Zones[0].Rect; got != (board.Rect{X: tx, Y: ty, W: 61, H: 11}) {
		t.Errorf("plate claim_btn rect = %v, want {279 170 61 11} — the 61x11 rect zen-cap's FindImageScaled centres on (309,175)", got)
	}
	if crop.RenderW != 61 || crop.RenderH != 11 {
		t.Errorf("crop render = %dx%d, want 61x11 at capture_w %d (scale_ref 682)", crop.RenderW, crop.RenderH, captureW)
	}

	// One artwork, two declarations: plate px and crop px must map to the SAME
	// client rect, or the fixture is showing two different buttons.
	fromPlate := plate.MapRect(board.Rect{X: tx, Y: ty, W: 61, H: 11})
	fromCrop := crop.MapRect(board.Rect{X: 0, Y: 0, W: 112, H: 20})
	t.Logf("one banner, two declarations: plate -> %v, crop -> %v (capture_w %d)", fromPlate, fromCrop, captureW)
	if dx, dy := abs(fromPlate.X-fromCrop.X), abs(fromPlate.Y-fromCrop.Y); dx > 1 || dy > 1 {
		t.Errorf("the two declarations of the banner are %d,%d px apart — they must be the same pixels", dx, dy)
	}
	pc := plate.ExpectedCenter(plate.Zones[0])
	cc := crop.ExpectedCenter(crop.Zones[0])
	t.Logf("zone centres: plate %v, crop %v", pc, cc)
	if want := (image.Point{X: 309, Y: 215}); pc != want {
		t.Errorf("plate zone centre = %v, want %v — the engine's found point (match centre (309,175) + the plate's at:[0,40])", pc, want)
	}
	if dx, dy := abs(pc.X-cc.X), abs(pc.Y-cc.Y); dx > 1 || dy > 1 {
		t.Errorf("zone centres differ by %d,%d px", dx, dy)
	}

	// Where a 1:1 (no scale_ref) search would land instead — the §4.1/FM3 miss,
	// recorded so the README can quote a real number rather than a claim.
	if r := board.RecommendedRenderW(crop.NaturalW, captureW, crop.NaturalW); r != captureW {
		t.Errorf("the 1:1 trap: render width at scale_ref=natural on a %d-px board = %d, want %d", captureW, r, captureW)
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
