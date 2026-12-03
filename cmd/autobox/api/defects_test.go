// defects_test.go — the regression tests for the documentation-pass defects
// 2 (GET /pointer's in_window / client point), 3+also (engine_scale_in_band
// is THE ENGINE'S refusal band, and the pinnable-but-refusable pair is
// visible), 5 (example URLs point at the autobox port) and 6 (the doubled
// `pin "id":` error prefix). Defect 1 (/compare) lives in compare_test.go,
// defect 4 (the focusNotOurs wording) in checks/checks_test.go, and the LIVE
// half of defect 2 in cmd/autobox/live_xwindow_test.go.
package api

import (
	"image"
	"image/color"
	"net/http"
	"strings"
	"testing"

	"autobox/board"
	"autobox/checks"
	"autobox/sandbox"
	"autobox/spec"
)

// ---------------------------------------------------------------- defect 2

// TestPointerReportsThePresentersClientPointAndMembership: the handler must
// echo the PRESENTER's client point (a TranslateCoordinates of the root
// point) and its membership answer — not re-derive the client point by
// subtracting the cached client origin, which is the second half of defect 2.
// The fake's client point deliberately DISAGREES with root-minus-origin by a
// pixel, so a handler that re-derived it fails.
func TestPointerReportsThePresentersClientPointAndMembership(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.fake.setClientOrigin(10, 20)
	e.fake.setPointerState(board.PointerState{
		Root:     image.Point{X: 50, Y: 60},
		Client:   image.Point{X: 40, Y: 41}, // NOT (50-10, 60-20)
		InWindow: true,
	})
	var pr PointerReply
	e.mustStatus2(http.MethodGet, "/pointer", nil, http.StatusOK, &pr)
	if !intSliceEq(pr.Root, []int{50, 60}) {
		t.Errorf("root = %v, want [50 60]", pr.Root)
	}
	if !intSliceEq(pr.Client, []int{40, 41}) {
		t.Errorf("client = %v, want the presenter's [40 41] (root-minus-origin would be [40 40])", pr.Client)
	}
	if !pr.InWindow {
		t.Errorf("in_window = false, want the presenter's true: %+v", pr)
	}
	// And the same endpoint says false when the presenter says false.
	e.fake.setPointerState(board.PointerState{
		Root:   image.Point{X: 1200, Y: 790},
		Client: image.Point{X: 1190, Y: 770},
	})
	var out PointerReply
	e.mustStatus2(http.MethodGet, "/pointer", nil, http.StatusOK, &out)
	if out.InWindow {
		t.Errorf("in_window = true for a pointer far outside the board: %+v", out)
	}
}

// ---------------------------------------------------------------- defect 3 + the pair

// testChecker is run.go's row-22 adapter in miniature, so an HTTP test can
// assert the LEDGER the binary would publish in /health.checks.
func testChecker(in sandbox.CheckInput) ([]sandbox.CheckView, error) {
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

func checkIDs(cs []Check) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// TestPinnableButEngineRefusableScaleIsVisible is the pair the task asks for:
// a scale_ref_w whose engine factor lands in the MATCHER's band (0.25..4.0 —
// so POST /pins must ACCEPT it, there is no pin-time refusal possible) but
// outside the ENGINE's plausibleScale band (0.4..2.5 — so the engine will
// refuse it at run time). Both facts must be visible to the caller: the
// ViewPin's engine_scale_in_band:false AND the scaleRefOutOfBand warn in
// /health.checks.
func TestPinnableButEngineRefusableScaleIsVisible(t *testing.T) {
	e := newEnvChecker(t, true, spec.Limits{}, 0, testChecker)
	// capture_w is the 64 px client width, so scale_ref_w 200 => f = 0.32:
	// inside 0.25..4.0, outside 0.4..2.5.
	const scaleRefW = 200
	var vp ViewPin
	code, raw := e.doJSON(http.MethodPost, "/pins", map[string]any{
		"id":          "b3",
		"image_b64":   pngB64(t, 10, 10, color.RGBA{0x40, 0x80, 0x20, 0xff}),
		"at":          []int{2, 2},
		"fit":         "none",
		"scale_ref_w": scaleRefW,
	}, &vp)
	if code != http.StatusOK {
		t.Fatalf("f=0.32 is INSIDE the fixture's pin-time band (0.25..4.0), so POST /pins must accept it: %d %s", code, raw)
	}
	if vp.EngineScale != float64(testW)/float64(scaleRefW) {
		t.Errorf("engine_scale = %v, want %v", vp.EngineScale, float64(testW)/float64(scaleRefW))
	}
	if vp.EngineScaleInBand {
		t.Errorf("engine_scale_in_band = true for f=%.3f; the engine's plausibleScale band is 0.4..2.5 (actions.go:1291-1292), so this pin WILL be refused", vp.EngineScale)
	}
	var h Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
	var found *Check
	for i := range h.Checks {
		if h.Checks[i].ID == "scaleRefOutOfBand" && h.Checks[i].Pin == "b3" {
			found = &h.Checks[i]
		}
	}
	if found == nil {
		t.Fatalf("/health.checks = %v, want scaleRefOutOfBand for pin b3", checkIDs(h.Checks))
	}
	if found.Level != checks.LevelWarn {
		t.Errorf("scaleRefOutOfBand level = %q, want warn", found.Level)
	}
	// The MATCHER's band must NOT be reported for a factor inside it.
	for _, c := range h.Checks {
		if c.ID == "scaleRefUnmatchable" {
			t.Errorf("scaleRefUnmatchable fired for f=%.3f, which is inside 0.25..4.0: %s", vp.EngineScale, c.Msg)
		}
	}
}

// TestInBandScaleReportsTrue is the other side of the pair: the board's own
// pins (f == 1) stay in band.
func TestInBandScaleReportsTrue(t *testing.T) {
	e := newEnvChecker(t, true, spec.Limits{}, 0, testChecker)
	var vp ViewPin
	e.mustStatus2(http.MethodPost, "/pins", map[string]any{
		"id":          "ok",
		"image_b64":   staticPNG8,
		"at":          []int{0, 0},
		"fit":         "none",
		"scale_ref_w": testW, // == capture_w => f = 1
	}, http.StatusOK, &vp)
	if vp.EngineScale != 1 {
		t.Fatalf("engine_scale = %v, want 1", vp.EngineScale)
	}
	if !vp.EngineScaleInBand {
		t.Errorf("f=%v reported out of band", vp.EngineScale)
	}
	var h Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
	for _, c := range h.Checks {
		if c.ID == "scaleRefOutOfBand" || c.ID == "scaleRefUnmatchable" {
			t.Errorf("band check %q fired on an in-band pin: %s", c.ID, c.Msg)
		}
	}
}

// ---------------------------------------------------------------- defect 5

// TestRouteExamplesPointAtTheAutoboxPort (defect 5): every example the API
// publishes must be pasteable against the FIXTURE. 4445 is the private
// zen-cap API (box.sh's BOX_ZENCAP_API_PORT), so an example on it sends the
// reader to a different server entirely.
func TestRouteExamplesPointAtTheAutoboxPort(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	var ar ActionsResponse
	e.mustStatus2(http.MethodGet, "/actions", nil, http.StatusOK, &ar)
	if len(ar.Actions) == 0 {
		t.Fatal("GET /actions answered no routes")
	}
	for _, d := range ar.Actions {
		where := d.Method + " " + d.Path
		for name, s := range map[string]string{"example": d.Example, "example_response": d.ExampleResponse} {
			if strings.Contains(s, ":4445") {
				t.Errorf("%s %s: %s contains the PRIVATE zen-cap port 4445 (autobox binds 4446): %s", where, name, name, s)
			}
			if !strings.Contains(s, "127.0.0.1:4446") && strings.Contains(s, "127.0.0.1:") {
				t.Errorf("%s %s: %s names a 127.0.0.1 host that is not the autobox port 4446: %s", where, name, name, s)
			}
		}
	}
	// And the table itself, not only what the handler served.
	for _, rd := range e.api.routes() {
		if strings.Contains(rd.doc.Example, ":4445") || strings.Contains(rd.doc.ExampleResponse, ":4445") {
			t.Errorf("route %s: example still quotes :4445 — %s", rd.pattern, rd.doc.Example)
		}
	}
}

// ---------------------------------------------------------------- defect 6

// TestPostPinBandErrorNamesThePinOnce (defect 6): the board error already
// carries `pin "b2":` and the HTTP wrapper added it again, producing
// `pin "b2": pin "b2": scale 0.2 …`. Exact-message test.
func TestPostPinBandErrorNamesThePinOnce(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	// capture_w 64 / scale_ref_w 320 => f = 0.2: outside the pin-time band.
	var errBody struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Code   string `json:"code"`
	}
	code, raw := e.doJSON(http.MethodPost, "/pins", map[string]any{
		"id":          "b2",
		"image_b64":   pngB64(t, 10, 10, color.RGBA{0x40, 0x80, 0x20, 0xff}),
		"at":          []int{2, 2},
		"scale_ref_w": 320,
	}, &errBody)
	if code != http.StatusBadRequest {
		t.Fatalf("status %d want 400: %s", code, raw)
	}
	wantBody := `pin "b2": scale 0.2 is outside the engine's maxScaleFactor band [1/maxScaleFactor, maxScaleFactor] = [0.25, 4] (pkg/automation/finder.go:189) — the engine would refuse this template, so the fixture refuses it at pin time`
	if errBody.Error != wantBody {
		t.Errorf("error message:\n got %q\nwant %q", errBody.Error, wantBody)
	}
	if n := strings.Count(errBody.Error, `pin "b2":`); n != 1 {
		t.Errorf(`the error names pin "b2" %d times, want exactly 1: %s`, n, errBody.Error)
	}
	// POST /board took the same double wrap.
	code, raw = e.doJSON(http.MethodPost, "/board", map[string]any{
		"window":     map[string]any{"width": testW, "height": testH},
		"background": map[string]any{"mode": "flat", "color": "202020"},
		"pins": []any{map[string]any{
			"id": "b2", "image_b64": pngB64(t, 10, 10, color.RGBA{0x40, 0x80, 0x20, 0xff}),
			"at": []int{2, 2}, "scale_ref_w": 320,
		}},
	}, &errBody)
	if code != http.StatusBadRequest {
		t.Fatalf("POST /board status %d want 400: %s", code, raw)
	}
	if n := strings.Count(errBody.Error, `pin "b2":`); n != 1 {
		t.Errorf("POST /board: the error names the pin %d times, want exactly 1: %s", n, errBody.Error)
	}
}
