// review_test.go — the conformance-review regressions (Fixes 1, 2, 3, 4, 5a)
// on the headless fake-presenter harness. Every test here REPRODUCED the
// finding against the pre-fix tree (see each test's comment) and pins the
// fixed behaviour.
package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"autobox/checks"
	"autobox/sandbox"
	"autobox/spec"
)

// ledgerChecker is the row-22 Checker the real binary wires (run.go): the
// ledger a review test must be able to see through /health.checks.
func ledgerChecker(in sandbox.CheckInput) ([]sandbox.CheckView, error) {
	cs := checks.RunView(checks.ViewInput{
		V:           in.View,
		Obscured:    in.Geo.ObscuredAbove,
		FocusWin:    in.Geo.FocusWin,
		OurWin:      in.OurWin,
		Overlay:     in.OverlayOn,
		RingDropped: in.Ring.Dropped,
	})
	out := make([]sandbox.CheckView, 0, len(cs))
	for _, c := range cs {
		out = append(out, sandbox.CheckView{ID: c.ID, Level: c.Level, Msg: c.Msg, Hint: c.Hint, Pin: c.Pin, Active: true})
	}
	return out, nil
}

// ---------------------------------------------------------------- Fix 1

// TestGeometryCaptureWScreenScope is the headline bug: a board whose spec
// declares capture.scope=screen,width=1280 must answer capture_w 1280 from
// GET /geometry — the number an agent divides by — even though the
// presenter's LiveGeometry fills the field with the CLIENT width (the fake
// now lies exactly like xwindow does). Pre-fix, /geometry answered the
// client width (372/64) while READY and the pins used 1280: one boot, two
// answers (FM3, produced by the fixture itself).
func TestGeometryCaptureWScreenScope(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	body := map[string]any{
		"window":     map[string]any{"width": testW, "height": testH},
		"capture":    map[string]any{"scope": "screen", "width": 1280},
		"background": map[string]any{"mode": "flat", "color": "202020"},
		"pins": []any{map[string]any{
			"id": "p", "image_b64": staticPNG8, "at": []int{0, 0}, "scale_ref_w": 640,
		}},
	}
	e.mustStatus(http.MethodPost, "/board", body, http.StatusOK)

	// Every path that can answer a capture width must agree on 1280.
	var g Geometry
	e.mustStatus2(http.MethodGet, "/geometry", nil, http.StatusOK, &g)
	if g.CaptureW != 1280 {
		t.Errorf("GET /geometry capture_w = %d, want 1280 (the SCREEN-scope width the engine divides by; client width was %d)", g.CaptureW, g.Client.W)
	}
	if g.Client.W != testW {
		t.Errorf("GET /geometry client width = %d, want the unchanged %d", g.Client.W, testW)
	}
	var scene spec.File
	e.mustStatus2(http.MethodGet, "/board", nil, http.StatusOK, &scene)
	if scene.Capture.Scope != "screen" || scene.Capture.Width != 1280 {
		t.Errorf("GET /board capture = %+v, want scope screen width 1280", scene.Capture)
	}
	var vp ViewPin
	e.mustStatus2(http.MethodGet, "/pins/p", nil, http.StatusOK, &vp)
	if want := 1280.0 / 640.0; vp.EngineScale != want {
		t.Errorf("GET /pins/p engine_scale = %v, want 1280/640 = %v", vp.EngineScale, want)
	}
	// The sandbox's own geometry copy (what READY/the shutdown report use)
	// carries the same number — one boot, ONE answer.
	if got := e.sb.Geometry().CaptureW; got != 1280 {
		t.Errorf("sandbox Geometry().CaptureW = %d, want 1280", got)
	}

	// scope=window: capture_w is the client width again.
	e.mustStatus(http.MethodPost, "/board", map[string]any{
		"capture":    map[string]any{"scope": "window"},
		"background": map[string]any{"mode": "flat", "color": "202020"},
	}, http.StatusOK)
	e.mustStatus2(http.MethodGet, "/geometry", nil, http.StatusOK, &g)
	if g.CaptureW != testW {
		t.Errorf("window-scope capture_w = %d, want the client width %d", g.CaptureW, testW)
	}
}

// ---------------------------------------------------------------- Fix 2

// countColor decodes a PNG body and counts pixels exactly equal to c.
func countColor(t *testing.T, pngBytes []byte, c color.RGBA) int {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}
	n := 0
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if r, g, bb, a := img.At(x, y).RGBA(); uint8(r>>8) == c.R && uint8(g>>8) == c.G && uint8(bb>>8) == c.B && uint8(a>>8) == c.A {
				n++
			}
		}
	}
	return n
}

// TestResetPinsAllRepaintsGhosts: pin a RED image, POST /reset?pins=all, and
// the artwork must be GONE — from Ctx.Content (GET /board.png), from the
// presenter (a Present covering the previously painted rect AFTER the pins
// were removed), and on the fake's "screen" (/compare identical). Pre-fix
// the handler dropped c.B.Pins inside a PEEK: 200, no pins in GET /board,
// /compare identical:true over 64 red px, DELETE /pins/{id} 404 — the API
// had lost every way to clear the pixels except a full POST /board.
func TestResetPinsAllRepaintsGhosts(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	red := color.RGBA{0xff, 0x00, 0x00, 0xff}
	code, raw := e.doJSON(http.MethodPost, "/pins", map[string]any{
		"id": "red", "image_b64": pngB64(t, 8, 8, red), "at": []int{0, 0}, "fit": "none",
	}, nil)
	if code != http.StatusOK {
		t.Fatalf("POST /pins red: %d %s", code, raw)
	}
	_, before := e.do(http.MethodGet, "/board.png", nil)
	redBefore := countColor(t, before, red)
	if redBefore != 64 {
		t.Fatalf("expected 64 red px before reset, got %d", redBefore)
	}
	presentsBefore := e.fake.presentCount()

	e.mustStatus(http.MethodPost, "/reset?pins=all", nil, http.StatusOK)

	// (i) the presenter received a Present AFTER the pins were removed,
	// covering the previously painted rect (0,0)-(8,8): MarkAll paints the
	// full client area, so a post-reset Present's rect is (0,0)-(testW,testH).
	calls := e.fake.snapshotCalls()
	var covered bool
	seenPresent := 0
	for _, c := range calls {
		if c.what != "present" {
			continue
		}
		seenPresent++
		if seenPresent <= presentsBefore-1 {
			continue // one of the pre-reset presents
		}
		want := image.Rect(0, 0, testW, testH).String()
		if c.arg == want { // MarkAll: the full client area
			covered = true
		}
	}
	if !covered {
		t.Errorf("after reset?pins=all no full-client-area Present followed the pin removal; calls: %+v", calls)
	}
	if e.fake.presentCount() <= presentsBefore {
		t.Errorf("present count %d did not grow past %d — the scene mutation must run through Do", e.fake.presentCount(), presentsBefore)
	}

	// (ii) Ctx.Content (GET /board.png) carries NO trace of the pin, and the
	// fake "screen" agrees: /compare identical.
	_, after := e.do(http.MethodGet, "/board.png", nil)
	if redAfter := countColor(t, after, red); redAfter != 0 {
		t.Errorf("GET /board.png still holds %d red px after reset?pins=all (ghost in Content)", redAfter)
	}
	var c Compare
	e.mustStatus2(http.MethodGet, "/compare", nil, http.StatusOK, &c)
	if !c.Identical {
		t.Errorf("after reset?pins=all /compare says different: %+v (Content and the screen must both be repainted)", c)
	}
	// The SCENE is empty too.
	var scene spec.File
	e.mustStatus2(http.MethodGet, "/board", nil, http.StatusOK, &scene)
	if len(scene.Pins) != 0 {
		t.Errorf("scene still lists pins: %+v", scene.Pins)
	}
}

// TestResetEventsOnlyStillNoRepaint keeps the plan's no-repaint rule for the
// EVENTS case: POST /reset without pins=all (and DELETE /events) must not
// present a single pixel.
func TestResetEventsOnlyStillNoRepaint(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "keep", []int{0, 0})
	e.injectClick(t, image.Point{X: 1, Y: 1})
	e.waitEvents(t, "click", 1)
	before := e.fake.presentCount()
	e.mustStatus(http.MethodPost, "/reset", nil, http.StatusOK)
	if got := e.fake.presentCount(); got != before {
		t.Errorf("events-only POST /reset repainted: present count %d -> %d", before, got)
	}
	// The pin (and its pixels) survive untouched.
	var scene spec.File
	e.mustStatus2(http.MethodGet, "/board", nil, http.StatusOK, &scene)
	if len(scene.Pins) != 1 {
		t.Errorf("events-only reset dropped pins: %+v", scene.Pins)
	}
	e.mustStatus(http.MethodDelete, "/events", nil, http.StatusOK)
	if got := e.fake.presentCount(); got != before {
		t.Errorf("DELETE /events repainted: present count %d -> %d", before, got)
	}
}

// ---------------------------------------------------------------- Fix 3

// TestPostBoardOmittedWindowSizeUsesLiveSize: routes.go documents `window`
// as omittable; pre-fix the handler ran spec.Validate FIRST, which requires
// width/height > 0, so the documented body answered 400.
func TestPostBoardOmittedWindowSizeUsesLiveSize(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	var scene spec.File
	e.mustStatus2(http.MethodPost, "/board", map[string]any{
		"background": map[string]any{"mode": "flat", "color": "303030"},
		"pins": []any{map[string]any{
			"id": "p", "image_b64": staticPNG8, "at": []int{0, 0}, "fit": "none",
		}},
	}, http.StatusOK, &scene)
	if scene.Window.Width != testW || scene.Window.Height != testH {
		t.Errorf("window-less POST /board reported %dx%d, want the LIVE client size %dx%d",
			scene.Window.Width, scene.Window.Height, testW, testH)
	}
	// A SUPPLIED mismatching size is still refused with a 400 (kept rule).
	code, raw := e.doJSON(http.MethodPost, "/board", map[string]any{
		"window":     map[string]any{"width": testW + 1, "height": testH},
		"background": map[string]any{"mode": "flat", "color": "303030"},
	}, nil)
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "does not match the live client width") {
		t.Errorf("supplied mismatching width: status %d body %s, want 400 naming the live width", code, raw)
	}
	// A height-only mismatch likewise.
	code, raw = e.doJSON(http.MethodPost, "/board", map[string]any{
		"window":     map[string]any{"width": testW, "height": testH + 1},
		"background": map[string]any{"mode": "flat", "color": "303030"},
	}, nil)
	if code != http.StatusBadRequest || !strings.Contains(string(raw), "does not match the live client height") {
		t.Errorf("supplied mismatching height: status %d body %s, want 400 naming the live height", code, raw)
	}
}

// ---------------------------------------------------------------- Fix 4

// exampleEnv372 is the board the /actions examples document: 372x800,
// window-scope capture, flat 202020.
func exampleEnv372(t *testing.T) *testEnv {
	return newEnvWith(t, envOpts{prime: true, w: exampleW, h: exampleH})
}

// routeExample returns the catalog's example_response for "METHOD /path".
func routeExample(t *testing.T, e *testEnv, methodPath string) ActionDoc {
	t.Helper()
	var ar ActionsResponse
	e.mustStatus2(http.MethodGet, "/actions", nil, http.StatusOK, &ar)
	for _, d := range ar.Actions {
		if d.Method+" "+d.Path == methodPath {
			return d
		}
	}
	t.Fatalf("catalog has no %s", methodPath)
	return ActionDoc{}
}

// TestActionsPinExampleMatchesRealCall is the drift lock for Fix 4: it
// replays the documented POST /pins request against a live 372-wide test
// board and compares the handler's answer to the catalog's example BYTE FOR
// BYTE. Pre-fix the example said render [0,0], render_scale 0.5446,
// at_engine_scale false, image sha256:1f9a10181d08 for a request that really
// returns render [1 1], render_scale 1, at_engine_scale true, image
// sha256:c414cd0e204d.
func TestActionsPinExampleMatchesRealCall(t *testing.T) {
	e := exampleEnv372(t)
	doc := routeExample(t, e, "POST /pins")
	body := map[string]any{
		"id": "december_crop", "image_b64": example1x1B64,
		"at": []int{0, 40}, "scale_ref_w": 682,
		"zones": []any{map[string]any{"id": "claim_btn", "rect": []int{0, 0, 1, 1}}},
	}
	got := e.mustStatus(http.MethodPost, "/pins", body, http.StatusOK)
	if string(got) != doc.ExampleResponse {
		t.Errorf("POST /pins real answer drifted from the catalog example:\n got %s\nwant %s", got, doc.ExampleResponse)
	}
}

// TestActionsGetPinExampleMatchesRealCall replays the GET /pins/{id} and
// PATCH examples on the same board (the embedded 112x20 crop, at [0,40],
// scale_ref_w 682, one whole-sprite zone) and compares byte for byte.
func TestActionsGetPinExampleMatchesRealCall(t *testing.T) {
	e := exampleEnv372(t)
	getDoc := routeExample(t, e, "GET /pins/{id}")
	patchDoc := routeExample(t, e, "PATCH /pins/{id}")
	e.mustStatus(http.MethodPost, "/pins", map[string]any{
		"id": "december_crop", "image": "autobox://imgs/save_december_crop.png",
		"at": []int{0, 40}, "scale_ref_w": 682,
		"zones": []any{map[string]any{"id": "claim_btn", "rect": []int{0, 0, 112, 20}}},
	}, http.StatusOK)
	if got := e.mustStatus(http.MethodGet, "/pins/december_crop", nil, http.StatusOK); string(got) != getDoc.ExampleResponse {
		t.Errorf("GET /pins/{id} answer drifted from the example:\n got %s\nwant %s", got, getDoc.ExampleResponse)
	}
	if got := e.mustStatus(http.MethodPatch, "/pins/december_crop", map[string]any{"visible": false}, http.StatusOK); string(got) != patchDoc.ExampleResponse {
		t.Errorf("PATCH answer drifted from the example:\n got %s\nwant %s", got, patchDoc.ExampleResponse)
	}
	// And the board's capture_w is the example geometry's.
	var g Geometry
	e.mustStatus2(http.MethodGet, "/geometry", nil, http.StatusOK, &g)
	geoDoc := routeExample(t, e, "GET /geometry")
	if !strings.Contains(geoDoc.ExampleResponse, `"capture_w":372`) {
		t.Errorf("GET /geometry example lost the 372 capture_w: %s", geoDoc.ExampleResponse)
	}
}

// TestActionsZonesExampleMatchesRealCall replays POST /zones byte for byte.
func TestActionsZonesExampleMatchesRealCall(t *testing.T) {
	e := exampleEnv372(t)
	doc := routeExample(t, e, "POST /zones")
	e.mustStatus(http.MethodPost, "/pins", map[string]any{
		"id": "december_crop", "image": "autobox://imgs/save_december_crop.png",
		"at": []int{0, 40}, "scale_ref_w": 682,
	}, http.StatusOK)
	got := e.mustStatus(http.MethodPost, "/zones", map[string]any{
		"pin_id": "december_crop",
		"zone":   map[string]any{"id": "claim_btn", "rect": []int{61, 4, 40, 11}, "note": "the CLAIM glyph"},
	}, http.StatusOK)
	if string(got) != doc.ExampleResponse {
		t.Errorf("POST /zones answer drifted from the example:\n got %s\nwant %s", got, doc.ExampleResponse)
	}
}

// TestActionsExamplesAreValidJSONOfTheirType is the SWEEP lock: every
// documented example_response must parse STRICTLY (DisallowUnknownFields)
// into the route's real response type. A renamed/added key in either the
// schema or the example fails here even when no byte-comparison test covers
// that route.
func TestActionsExamplesAreValidJSONOfTheirType(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	var ar ActionsResponse
	e.mustStatus2(http.MethodGet, "/actions", nil, http.StatusOK, &ar)
	if len(ar.Actions) == 0 {
		t.Fatal("empty catalog")
	}
	proto := func(v any) func(string) error {
		return func(s string) error {
			d := json.NewDecoder(strings.NewReader(s))
			d.DisallowUnknownFields()
			return d.Decode(v)
		}
	}
	byPath := map[string]func(string) error{
		"GET /actions":      proto(&ActionsResponse{}),
		"GET /health":       proto(&Health{}),
		"GET /geometry":     proto(&Geometry{}),
		"POST /board":       proto(&spec.File{}),
		"GET /board":        proto(&spec.File{}),
		"POST /pins":        proto(&ViewPin{}),
		"GET /pins/{id}":    proto(&ViewPin{}),
		"DELETE /pins/{id}": proto(&map[string]string{}),
		"POST /zones":       proto(&ViewZone{}),
		"PATCH /pins/{id}":  proto(&ViewPin{}),
		"GET /events":       proto(&EventsResponse{}),
		"GET /events/last":  proto(&Event{}),
		"GET /events/wait":  proto(&EventsResponse{}),
		"GET /pointer":      proto(&PointerReply{}),
		"GET /compare":      proto(&Compare{}),
	}
	for _, d := range ar.Actions {
		where := d.Method + " " + d.Path
		check, ok := byPath[where]
		if !ok {
			continue // PNG/binary and the fs routes (plain-text 409 etc.) have no JSON type
		}
		if err := check(d.ExampleResponse); err != nil {
			t.Errorf("%s: example_response is not strictly %T-shaped: %v", where, check, err)
		}
	}
	// The two map-shaped examples (reset/shutdown/upload) carry the keys the
	// handlers actually write.
	for _, d := range ar.Actions {
		switch d.Method + " " + d.Path {
		case "POST /reset", "DELETE /events":
			var m map[string]uint64
			if err := json.Unmarshal([]byte(d.ExampleResponse), &m); err != nil {
				t.Errorf("%s example: %v", d.Path, err)
			}
			if _, ok := m["cleared_through_seq"]; !ok {
				t.Errorf("%s example lost cleared_through_seq: %s", d.Path, d.ExampleResponse)
			}
		}
	}
	// /health must document the cleared cursor (Fix 5a) and /events too.
	hp := routeExample(t, e, "GET /health")
	if !strings.Contains(hp.ExampleResponse, `"cleared_through_seq"`) {
		t.Errorf("GET /health example lacks cleared_through_seq: %s", hp.ExampleResponse)
	}
	ep := routeExample(t, e, "GET /events")
	if !strings.Contains(ep.ExampleResponse, `"cleared_through_seq"`) {
		t.Errorf("GET /events example lacks cleared_through_seq: %s", ep.ExampleResponse)
	}
	// The POST /pins example must carry the REAL numbers (the review fix).
	pp := routeExample(t, e, "POST /pins")
	for _, want := range []string{`"render":[1,1]`, `"render_scale":1`, `"at_engine_scale":true`, `"image":"sha256:c414cd0e204d"`, `"client_rect":[0,40,1,1]`} {
		if !strings.Contains(pp.ExampleResponse, want) {
			t.Errorf("POST /pins example lacks %s: %s", want, pp.ExampleResponse)
		}
	}
}

// ---------------------------------------------------------------- Fix 5a

func getDropped(t *testing.T, e *testEnv) (dropped, clearedThrough uint64, n int) {
	t.Helper()
	var er EventsResponse
	e.mustStatus2(http.MethodGet, "/events?since=0", nil, http.StatusOK, &er)
	return er.Dropped, er.ClearedThroughSeq, len(er.Events)
}

func healthEvents(t *testing.T, e *testEnv) HealthEvents {
	t.Helper()
	var h Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
	return h.Events
}

func hasCheck(h Health, id string) bool {
	for _, c := range h.Checks {
		if c.ID == id {
			return true
		}
	}
	return false
}

// TestEventsClearedVsEvicted pins the §2.1 three-way answer (review 5a):
// `dropped` counts REAL evictions ONLY; a clear moves its OWN field,
// cleared_through_seq, and leaves both dropped and checks.eventsOverflow
// alone. Pre-fix DELETE /events on a ring holding 5 events reported
// dropped:5 while eventsOverflow (reading the ring's own dropped) stayed
// quiet — two answers, one boot.
func TestEventsClearedVsEvicted(t *testing.T) {
	// --- clear WITHOUT eviction: dropped stays 0, eventsOverflow quiet ---
	e := newEnvWith(t, envOpts{prime: true, ringCap: 16, checker: ledgerChecker})
	e.injectClick(t, image.Point{X: 1, Y: 1})
	e.waitEvents(t, "click", 1)
	d0, c0, _ := getDropped(t, e)
	if d0 != 0 || c0 != 0 {
		t.Fatalf("fresh ring: dropped=%d cleared=%v, want 0/0", d0, c0)
	}
	e.mustStatus(http.MethodDelete, "/events", nil, http.StatusOK)
	d1, c1, n := getDropped(t, e)
	if d1 != 0 {
		t.Errorf("dropped = %d after a clear with NO eviction, want 0 (dropped is evictions-only)", d1)
	}
	if c1 == 0 {
		t.Errorf("cleared_through_seq did not move on DELETE /events")
	}
	if n != 0 {
		t.Errorf("%d events still visible after the clear", n)
	}
	var h Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
	if h.Events.Dropped != 0 {
		t.Errorf("/health events.dropped = %d, want 0", h.Events.Dropped)
	}
	if h.Events.ClearedThroughSeq != c1 {
		t.Errorf("/health events.cleared_through_seq = %d, want %d (same cursor as GET /events)", h.Events.ClearedThroughSeq, c1)
	}
	if hasCheck(h, "eventsOverflow") {
		t.Errorf("eventsOverflow fired with dropped==0 (it must read the ring's own evictions only)")
	}

	// --- eviction: dropped > 0 AND eventsOverflow fires (they agree) ---
	e2 := newEnvWith(t, envOpts{prime: true, ringCap: 4, checker: ledgerChecker})
	for i := 0; i < 2; i++ {
		e2.injectClick(t, image.Point{X: 1, Y: 1})
	}
	var d2, c2 uint64
	for i := 0; i < 200; i++ { // poll: the raws are queued asynchronously
		d2, c2, _ = getDropped(t, e2)
		if d2 > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if d2 == 0 {
		t.Fatalf("ring cap 4 after two clicks: dropped = 0, want > 0 (6 events into a 4-slot ring)")
	}
	var h2 Health
	e2.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h2)
	if !hasCheck(h2, "eventsOverflow") {
		t.Errorf("eventsOverflow quiet while dropped = %d: /health checks %+v", d2, h2.Checks)
	}
	if h2.Events.Dropped != d2 {
		t.Errorf("/health dropped %d disagrees with GET /events dropped %d", h2.Events.Dropped, d2)
	}
	// --- clear AFTER eviction: dropped unchanged, cleared moves, overflow
	// still fires (it is about the eviction, not the clear) ---
	e2.mustStatus(http.MethodDelete, "/events", nil, http.StatusOK)
	d3, c3, _ := getDropped(t, e2)
	if d3 != d2 {
		t.Errorf("dropped moved %d -> %d on a clear; evictions are forever", d2, d3)
	}
	if c3 <= c2 || c3 == 0 {
		t.Errorf("cleared_through_seq did not move: was %d now %d", c2, c3)
	}
	e2.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h2)
	if !hasCheck(h2, "eventsOverflow") {
		t.Errorf("eventsOverflow went quiet after a clear although %d events were EVICTED", d3)
	}
}
