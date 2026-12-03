// handlers_test.go — the S13 httptest gate: 405/400/404/413/415/503/504/408,
// the write-barrier proof through HTTP, the events contract, reset
// semantics, and the /actions completeness walk. All headless (`env -u
// DISPLAY`); no X connection is opened.
package api

import (
	"encoding/json"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"autobox/spec"
)

// ---- 405 ----

func TestWrongMethod405(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/health"},
		{http.MethodGet, "/shutdown"},
		{http.MethodPut, "/pins"},
		{http.MethodPost, "/board.png"},
		{http.MethodDelete, "/actions"},
	} {
		resp, raw := e.do(c.method, c.path, nil)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status %d want 405 (%s)", c.method, c.path, resp.StatusCode, raw)
		}
		var errBody struct {
			Status string `json:"status"`
			Error  string `json:"error"`
			Code   string `json:"code"`
		}
		if err := json.Unmarshal(raw, &errBody); err != nil || errBody.Status != "error" || errBody.Code != "method_not_allowed" {
			t.Errorf("%s %s: body %s is not the method_not_allowed envelope", c.method, c.path, raw)
		}
		if !strings.Contains(resp.Header.Get("Allow"), "GET") && !strings.Contains(resp.Header.Get("Allow"), "POST") {
			t.Errorf("%s %s: Allow header %q names no method", c.method, c.path, resp.Header.Get("Allow"))
		}
	}
	// Unknown path -> enveloped 404.
	resp, raw := e.do(http.MethodGet, "/nope", nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(raw), `"code":"not_found"`) {
		t.Errorf("GET /nope: %d %s", resp.StatusCode, raw)
	}
}

// ---- 400 (bad param NAMING THE BOUND) ----

func TestBadParams400(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "p1", []int{0, 0})
	cases := []struct {
		method, path   string
		body           any
		wantInResponse string // must name the bound
	}{
		{http.MethodGet, "/events?limit=0", nil, "1..500"},
		{http.MethodGet, "/events?limit=501", nil, "1..500"},
		{http.MethodGet, "/events?limit=1e3", nil, "integer"},
		{http.MethodGet, "/events?since=-1", nil, ">= 0"},
		{http.MethodGet, "/events?kind=bogus", nil, "double_click"}, // lists the accepted set
		{http.MethodGet, "/events/wait?min=0", nil, "1..500"},
		{http.MethodGet, "/events/wait?min=501", nil, "1..500"},
		{http.MethodGet, "/events/wait?timeout=7m", nil, "1ms..5m0s"},
		{http.MethodGet, "/events/wait?timeout=soon", nil, "duration"},
		{http.MethodGet, "/compare?rect=0,0,0,5", nil, "w,h must be >= 1"},
		{http.MethodGet, "/compare?rect=1,2,3", nil, "x,y,w,h"},
		{http.MethodGet, "/compare?rect=0,0,1,1&zone=z", nil, "not both"},
		{http.MethodPost, "/reset?pins=most", nil, `empty (events only) or "all"`},
		{http.MethodPost, "/pins", map[string]any{"id": "bad id!", "image_b64": staticPNG8, "at": []int{0, 0}}, "^[A-Za-z0-9_.:/-]+$"},
		{http.MethodPost, "/pins", map[string]any{"id": "ok", "at": []int{0, 0}}, "image"},
		{http.MethodPost, "/pins", map[string]any{"id": "ok", "image": "x.png", "image_b64": staticPNG8, "at": []int{0, 0}}, "exactly one"},
		{http.MethodPost, "/zones", map[string]any{"pin_id": "p1", "zone": map[string]any{"id": "z", "rect": []int{0, 1, 2}}}, "exactly 4"},
		{http.MethodPatch, "/pins/p1", map[string]any{}, "visible"},
		{http.MethodGet, "/pins/bad!id", nil, "^[A-Za-z0-9_.:/-]+$"},
		{http.MethodGet, "/pins/" + strings.Repeat("l", 65), nil, "over Limits.MaxIDLen"},
	}
	for _, c := range cases {
		var rd io.Reader
		if c.body != nil {
			rd = jsonBody(t, c.body)
		}
		resp, raw := e.do(c.method, c.path, rd)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s %s: status %d want 400, body %s", c.method, c.path, resp.StatusCode, raw)
			continue
		}
		var eb struct {
			Status string `json:"status"`
			Code   string `json:"code"`
			Error  string `json:"error"`
		}
		if err := json.Unmarshal(raw, &eb); err != nil || eb.Status != "error" || eb.Code != "bad_request" {
			t.Errorf("%s %s: not the bad_request envelope: %s", c.method, c.path, raw)
			continue
		}
		// the 400 must NAME the bound (decoded, not raw JSON: > < and " are escaped there)
		if !strings.Contains(strings.ToLower(eb.Error), strings.ToLower(c.wantInResponse)) {
			t.Errorf("%s %s: 400 error %q does not name %q", c.method, c.path, eb.Error, c.wantInResponse)
		}
	}
}

// ---- 404 ----

func TestUnknownPin404(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "alpha", []int{0, 0})
	e.postPin(t, "beta", []int{10, 10})
	for _, c := range []struct{ method, path string }{
		{http.MethodDelete, "/pins/ghost"},
		{http.MethodPatch, "/pins/ghost"},
		{http.MethodGet, "/pins/ghost"},
	} {
		resp, raw := e.do(c.method, c.path, nil)
		if c.method == http.MethodPatch {
			resp, raw = e.do(c.method, c.path, jsonBody(t, map[string]any{"visible": false}))
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s: status %d want 404 (%s)", c.method, c.path, resp.StatusCode, raw)
			continue
		}
		body := string(raw)
		for _, want := range []string{"ghost", "alpha", "beta"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s %s: 404 %s does not name %q", c.method, c.path, body, want)
			}
		}
	}
	// POST /zones unknown pin.
	code, raw := e.doJSON(http.MethodPost, "/zones", map[string]any{"pin_id": "ghost", "zone": map[string]any{"id": "z", "rect": []int{0, 0, 1, 1}}}, nil)
	if code != http.StatusNotFound || !strings.Contains(string(raw), "alpha") {
		t.Errorf("POST /zones ghost: %d %s", code, raw)
	}
	// GET /compare?zone=ghost names the known zones.
	if _, raw := e.doJSON(http.MethodPost, "/zones", map[string]any{"pin_id": "alpha", "zone": map[string]any{"id": "z1", "rect": []int{0, 0, 4, 4}}}, nil); true {
		_ = raw
	}
	code, raw = e.doJSON(http.MethodGet, "/compare?zone=ghost", nil, nil)
	if code != http.StatusNotFound || !strings.Contains(string(raw), "alpha/z1") {
		t.Errorf("GET /compare?zone=ghost: %d %s", code, raw)
	}
}

func TestNoEvents404(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	code, raw := e.doJSON(http.MethodGet, "/events/last", nil, nil)
	if code != http.StatusNotFound {
		t.Fatalf("GET /events/last on an empty ring: %d %s", code, raw)
	}
	var eb struct {
		Status string `json:"status"`
		Code   string `json:"code"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &eb); err != nil || eb.Status != "error" || eb.Code != "no_events" {
		t.Fatalf("body %s: want {status: error, code: no_events}", raw)
	}
	// A real event answers; after DELETE /events the 404 returns (distinct
	// from 408 no_event_yet, §2.1).
	e.injectClick(t, image.Point{X: 5, Y: 5})
	e.waitEvents(t, "click", 1)
	e.mustStatus(http.MethodGet, "/events/last", nil, http.StatusOK)
	e.mustStatus(http.MethodDelete, "/events", nil, http.StatusOK)
	e.mustStatus(http.MethodGet, "/events/last", nil, http.StatusNotFound)
}

// ---- 413 ----

func TestLimitMaxPins413(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0) // MaxPins 64 (default)
	for i := 0; i < 64; i++ {
		id := fmt.Sprintf("p%02d", i)
		at := []int{(i % 8) * 8, (i / 8) * 8}
		if code, raw := e.doJSON(http.MethodPost, "/pins", pinBody(id, at), nil); code != http.StatusOK {
			t.Fatalf("pin %d: %d %s", i, code, raw)
		}
	}
	code, raw := e.doJSON(http.MethodPost, "/pins", pinBody("p64", []int{0, 40}), nil)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("65th pin: status %d want 413 (%s)", code, raw)
	}
	body := string(raw)
	for _, want := range []string{`"code":"limit_max_pins"`, "MaxPins", "-max-pins", "64"} {
		if !strings.Contains(body, want) {
			t.Errorf("413 body %s does not name %q", body, want)
		}
	}
	// Replacing an EXISTING pin stays allowed at the cap.
	e.mustStatus(http.MethodPost, "/pins", pinBody("p00", []int{8, 0}), http.StatusOK)
}

func TestLimitImageBytes413(t *testing.T) {
	lim := spec.Limits{MaxImageBytes: 512} // rest default
	e := newEnv(t, true, lim, 0)
	big := pngB64Random(t, 40, 40) // a PNG whose decoded bytes exceed 512
	body := map[string]any{"id": "big", "image_b64": big, "at": []int{0, 0}, "fit": "none"}
	code, raw := e.doJSON(http.MethodPost, "/pins", body, nil)
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(string(raw), `"code":"limit_image_bytes"`) {
		t.Fatalf("oversize image: %d %s", code, raw)
	}
}

func TestLimitBodyBytes413(t *testing.T) {
	lim := spec.Limits{MaxRequestBodyBytes: 512}
	e := newEnv(t, true, lim, 0)
	// A body of ~4 KiB: over MaxRequestBodyBytes, and the refusal must come
	// BEFORE anything is decoded (FM18).
	huge := map[string]any{"id": "huge", "image_b64": strings.Repeat("A", 4096), "at": []int{0, 0}}
	code, raw := e.doJSON(http.MethodPost, "/pins", huge, nil)
	if code != http.StatusRequestEntityTooLarge || !strings.Contains(string(raw), `"code":"limit_body_bytes"`) {
		t.Fatalf("oversize body: %d %s", code, raw)
	}
	if !strings.Contains(string(raw), "512") {
		t.Errorf("413 body %s must name the bound", raw)
	}
}

// ---- 415 ----

func TestUndecodableImage415(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	body := map[string]any{"id": "junk", "image_b64": "bm90IGFuIGltYWdlIGF0IGFsbCAtIGp1c3QgdGV4dA==", "at": []int{0, 0}, "fit": "none"}
	code, raw := e.doJSON(http.MethodPost, "/pins", body, nil)
	if code != http.StatusUnsupportedMediaType || !strings.Contains(string(raw), `"code":"undecodable_image_source"`) {
		t.Fatalf("undecodable: %d %s", code, raw)
	}
	// POST /images refuses junk with the same code.
	code, raw = e.doJSON(http.MethodPost, "/images", map[string]any{"name": "junk.png", "image_b64": "bm90IGFuIGltYWdlIGF0IGFsbCAtIGp1c3QgdGV4dA=="}, nil)
	if code != http.StatusUnsupportedMediaType || !strings.Contains(string(raw), `"code":"undecodable_image_source"`) {
		t.Fatalf("POST /images junk: %d %s", code, raw)
	}
}

// ---- 504 ----

func TestSandboxTimeout504(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 80*time.Millisecond)
	// Block every Present: the first POST /pins parks the OWNER inside
	// Present; the second queues and must get the 504.
	entered, _ := e.fake.armGate()
	defer e.fake.disarmGate()
	firstDone := make(chan int, 1)
	go func() {
		code, _ := e.doJSON(http.MethodPost, "/pins", pinBody("blocker", []int{0, 0}), nil)
		firstDone <- code
	}()
	select {
	case <-entered: // the owner is inside Present
	case <-time.After(2 * time.Second):
		t.Fatal("the first POST never reached Present")
	}
	code, raw := e.doJSON(http.MethodPost, "/pins", pinBody("queuer", []int{4, 0}), nil)
	if code != http.StatusGatewayTimeout {
		t.Fatalf("second pin while owner stuck: %d %s", code, raw)
	}
	var eb struct {
		Status    string `json:"status"`
		Code      string `json:"code"`
		Error     string `json:"error"`
		QueuedOps int    `json:"queued_ops"`
		LastOp    string `json:"last_op"`
	}
	if err := json.Unmarshal(raw, &eb); err != nil {
		t.Fatalf("504 body: %v (%s)", err, raw)
	}
	if eb.Status != "error" || eb.Code != "sandbox_timeout" {
		t.Errorf("504 envelope %s", raw)
	}
	if eb.QueuedOps < 1 {
		t.Errorf("queued_ops = %d, want >= 1 (the queuer itself is queued)", eb.QueuedOps)
	}
	if !strings.Contains(eb.LastOp, "pin:") {
		t.Errorf("last_op = %q, want the blocking pin op", eb.LastOp)
	}
	t.Logf("504 body: queued_ops=%d last_op=%q", eb.QueuedOps, eb.LastOp)
	e.fake.disarmGate()
	select {
	case <-firstDone: // the blocked POST finally got its reply (200 or 504)
	case <-time.After(3 * time.Second):
		t.Error("the blocked POST did not finish after the gate opened")
	}
}

// ---- 503 ----

func TestNotReady503(t *testing.T) {
	e := newEnv(t, false, spec.Limits{}, 0) // Run started, never primed
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/board.png"},
		{http.MethodGet, "/board"},
		{http.MethodGet, "/geometry"},
		{http.MethodPost, "/pins"},
	} {
		resp, raw := e.do(c.method, c.path, nil)
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), `"code":"not_ready"`) {
			t.Errorf("%s %s before Prime: %d %s", c.method, c.path, resp.StatusCode, raw)
		}
	}
	// /health and /actions answer anyway (they are the "why not ready" pair).
	var h Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
	if h.Ready {
		t.Error("/health says ready before Prime")
	}
	e.mustStatus(http.MethodGet, "/actions", nil, http.StatusOK)
}

// ---- write barrier (FM1 through HTTP) ----

func TestWriteBarrier200MeansPixelsInServer(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	base := e.fake.presentCount()
	e.mustStatus(http.MethodPost, "/pins", pinBody("barrier", []int{0, 0}), http.StatusOK)
	// The response has RETURNED; the fake's log must already hold this op's
	// Present AND Sync — nothing after sync but the reply itself.
	if got := e.fake.presentCount(); got != base+1 {
		t.Fatalf("present count %d, want %d (the 200 returned before/without the paint)", got, base+1)
	}
	last := e.fake.lastCalls(2)
	if len(last) != 2 || last[0] != "present" || last[1] != "sync" {
		t.Fatalf("call order after 200 = %v, want [present sync]", last)
	}
	// And the pixels really are in the fake server: /compare says identical.
	var c Compare
	e.mustStatus2(http.MethodGet, "/compare", nil, http.StatusOK, &c)
	if !c.Identical {
		t.Fatalf("right after 200 the board says different: %+v", c)
	}
}

// ---- events ----

func TestEventsClickRoundTrip(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "plate", []int{4, 4})
	// Add a zone over the pin's top-left 4×4 SOURCE px; POST /zones answers
	// with the ViewZone, whose center_client is exactly what a window-scoped
	// script would click (§4.3).
	var vz ViewZone
	e.mustStatus2(http.MethodPost, "/zones", map[string]any{
		"pin_id": "plate",
		"zone":   map[string]any{"id": "btn", "rect": []int{0, 0, 4, 4}, "note": "n"},
	}, http.StatusOK, &vz)
	if !intSliceEq(vz.CenterClient, []int{6, 6}) {
		t.Fatalf("zone center_client = %v, want [6 6]", vz.CenterClient)
	}
	e.injectClick(t, image.Point{X: vz.CenterClient[0], Y: vz.CenterClient[1]})
	evs := e.waitEvents(t, "click", 1)
	ev := evs[0]
	if got, want := ev.Client, []int{6, 6}; !intSliceEq(got, want) {
		t.Errorf("client = %v want %v", got, want)
	}
	if got, want := ev.Root, []int{6, 6}; !intSliceEq(got, want) {
		t.Errorf("root = %v want %v (fake client origin is 0,0)", got, want)
	}
	if !ev.InTarget {
		t.Error("in_target false although the press landed in zone btn")
	}
	if ev.PressHit == nil || !ev.PressHit.Found || ev.PressHit.Pin != "plate" || ev.PressHit.Zone != "btn" {
		t.Errorf("press_hit = %+v, want found plate/btn", ev.PressHit)
	}
	if ev.Kind != "click" || ev.Scope != "client" {
		t.Errorf("kind/scope = %s/%s", ev.Kind, ev.Scope)
	}
	// since-cursor protocol (§2.1): since == ev.Seq replays (inclusive),
	// since == ev.Seq+1 has "nothing yet" → 408 with last_seq+waited_ms.
	var er EventsResponse
	e.mustStatus2(http.MethodGet, fmt.Sprintf("/events?since=%d&kind=click", ev.Seq), nil, http.StatusOK, &er)
	if len(er.Events) != 1 || er.NextSeq != ev.Seq+1 {
		t.Fatalf("since=%d inclusive replay broken: %+v", ev.Seq, er)
	}
	// first_seq is the OLDEST SEQ STILL STORED (session-wide, not per
	// filter): the press that preceded this click got seq 0.
	if er.FirstSeq != 0 {
		t.Errorf("first_seq = %d, want 0", er.FirstSeq)
	}
	if er.NextSeq != ev.Seq+1 {
		t.Errorf("next_seq = %d, want %d", er.NextSeq, ev.Seq+1)
	}
	code, raw := e.doJSON(http.MethodGet, fmt.Sprintf("/events/wait?since=%d&kind=click&timeout=100ms", ev.Seq+1), nil, nil)
	if code != http.StatusRequestTimeout {
		t.Fatalf("wait past the cursor: %d %s", code, raw)
	}
	var ne NoEventYet
	if err := json.Unmarshal(raw, &ne); err != nil || ne.Status != "no_event_yet" {
		t.Fatalf("408 body %s", raw)
	}
	if ne.LastSeq != ev.Seq {
		t.Errorf("408 last_seq = %d want %d", ne.LastSeq, ev.Seq)
	}
	if ne.WaitedMS < 50 {
		t.Errorf("408 waited_ms = %d, want >= 50 (the timeout was 100ms)", ne.WaitedMS)
	}
	t.Logf("408 body: %s", raw)
	// A NEW event releases the same cursor: 408 now becomes 200.
	second := image.Point{X: 1, Y: 1} // off the pin: still a click, in_target false
	e.injectClick(t, second)
	code, raw = e.doJSON(http.MethodGet, fmt.Sprintf("/events/wait?since=%d&timeout=2s", ev.Seq+1), nil, nil)
	if code != http.StatusOK {
		t.Fatalf("wait after a new event: %d %s", code, raw)
	}
	var got EventsResponse
	if err := json.Unmarshal(raw, &got); err != nil || len(got.Events) != 1 || got.Events[0].Seq != ev.Seq+1 {
		t.Fatalf("waited-for event wrong: %s", raw)
	}
}

type sceneFor struct {
	Pins []struct {
		ID    string `json:"id"`
		Zones []struct {
			ID   string `json:"id"`
			Rect []int  `json:"rect"`
		} `json:"zones"`
	} `json:"pins"`
}

func intSliceEq(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- reset ----

// TestResetEventsOnlyCursorSemantics: the plan's no-repaint rule for the
// EVENTS case (the pins=all repaint case is TestResetPinsAllRepaintsGhosts
// in review_test.go — the old single test asserted the GHOST behaviour this
// review fixed: reset?pins=all used to un-paint nothing).
func TestResetEventsOnlyCursorSemantics(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "keep", []int{0, 0})
	e.injectClick(t, image.Point{X: 1, Y: 1})
	e.waitEvents(t, "click", 1)
	before := e.fake.presentCount()
	var rr struct {
		ClearedThroughSeq uint64 `json:"cleared_through_seq"`
	}
	e.mustStatus2(http.MethodPost, "/reset", nil, http.StatusOK, &rr)
	if rr.ClearedThroughSeq < 1 {
		t.Errorf("cleared_through_seq = %d, want >= 1 (one click was emitted)", rr.ClearedThroughSeq)
	}
	if got := e.fake.presentCount(); got != before {
		t.Errorf("events-only POST /reset repainted: present count %d -> %d (the events case stays a Peek)", before, got)
	}
	// Events are gone for every reader...
	var er EventsResponse
	e.mustStatus2(http.MethodGet, "/events?since=0", nil, http.StatusOK, &er)
	if len(er.Events) != 0 {
		t.Errorf("events after reset: %+v", er.Events)
	}
	// ...and the CLEAR is reported by its OWN field, not folded into
	// dropped (review 5a): no eviction happened, so dropped stays 0.
	if er.Dropped != 0 {
		t.Errorf("dropped = %d after a clear with no eviction, want 0", er.Dropped)
	}
	if er.ClearedThroughSeq != rr.ClearedThroughSeq {
		t.Errorf("GET /events cleared_through_seq = %d, want %d", er.ClearedThroughSeq, rr.ClearedThroughSeq)
	}
	e.mustStatus(http.MethodGet, "/events/last", nil, http.StatusNotFound)
	// ...the pin survives an events-only reset and its pixels are untouched.
	var scene spec.File
	e.mustStatus2(http.MethodGet, "/board", nil, http.StatusOK, &scene)
	if len(scene.Pins) != 1 {
		t.Errorf("events-only reset must not touch the scene: %+v", scene.Pins)
	}
	var c Compare
	e.mustStatus2(http.MethodGet, "/compare", nil, http.StatusOK, &c)
	if !c.Identical {
		t.Errorf("after events-only reset the board says different: %+v", c)
	}
}

// ---- pointer / images / health ----

func TestPointer(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.fake.setPointer(image.Point{X: 9, Y: 8}, true)
	var pr PointerReply
	e.mustStatus2(http.MethodGet, "/pointer", nil, http.StatusOK, &pr)
	if !intSliceEq(pr.Root, []int{9, 8}) || !intSliceEq(pr.Client, []int{9, 8}) || !pr.InWindow {
		t.Errorf("pointer = %+v", pr)
	}
}

func TestImagesUploadAndPinByName(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	var up map[string]any
	e.mustStatus2(http.MethodPost, "/images", map[string]any{"name": "frames/f001.png", "image_b64": staticPNG8}, http.StatusOK, &up)
	if up["origin"] != "upload:frames/f001.png" {
		t.Fatalf("upload origin = %v", up["origin"])
	}
	var list struct {
		Images []imageEntry `json:"images"`
	}
	e.mustStatus2(http.MethodGet, "/images", nil, http.StatusOK, &list)
	if len(list.Images) != 1 || list.Images[0].Name != "frames/f001.png" || list.Images[0].Origin != "upload" {
		t.Fatalf("GET /images = %+v", list.Images)
	}
	// Pin it BY NAME (the frame-sequence use case) — and GET /board must
	// show the sha256: digest, never image_b64.
	e.mustStatus(http.MethodPost, "/pins", map[string]any{"id": "f1", "image": "frames/f001.png", "at": []int{0, 0}, "fit": "none"}, http.StatusOK)
	code, raw := e.doJSON(http.MethodGet, "/board", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /board: %d %s", code, raw)
	}
	if !strings.Contains(string(raw), `"image":"sha256:`) {
		t.Errorf("uploaded pin not digested in GET /board: %s", raw)
	}
	if strings.Contains(string(raw), "image_b64") {
		t.Errorf("GET /board echoes image_b64: %s", raw)
	}
}

func TestHealthCounters(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "h", []int{0, 0})
	e.injectClick(t, image.Point{X: 1, Y: 1})
	e.waitEvents(t, "click", 1)
	var h Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &h)
	if !h.Ready || h.PID <= 0 || h.Version != "test" || h.HTTP != "127.0.0.1:4446" {
		t.Errorf("health basics: %+v", h)
	}
	if h.Pins.Count != 1 {
		t.Errorf("pins.count = %d", h.Pins.Count)
	}
	if h.Seq < 1 || h.Events.Count < 1 || h.Events.Cap != 64 {
		t.Errorf("counters: seq=%d events=%+v", h.Seq, h.Events)
	}
	if h.Events.RingUsagePct <= 0 || h.Events.RingUsagePct > 100 {
		t.Errorf("ring_usage_pct = %v", h.Events.RingUsagePct)
	}
	if h.HeldButtons == nil || h.Checks == nil {
		t.Errorf("held_buttons/checks must marshal as [] not null: %+v", h)
	}
}

// TestHealthModifierKeyEvents — §4.5 counts a modifier press instead of
// ringing it, and Health.modifier_key_events (§4.3) is the ONLY place that
// count is observable. Before P10 the handler answered a hard 0; this test
// pushes real RawKeyPress raws through sb.Raw() (the same ingest path
// xwindow's Pump uses) and reads the number back from /health, which is what
// proves the accessor is called INSIDE the owner (Peek) and not from a
// handler goroutine racing the machine.
func TestHealthModifierKeyEvents(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)

	var before Health
	e.mustStatus2(http.MethodGet, "/health", nil, http.StatusOK, &before)
	if before.ModifierKeys != 0 {
		t.Fatalf("fresh board: modifier_key_events = %d, want 0", before.ModifierKeys)
	}

	// 3 modifier PRESSES (keycode 50 == X's Shift_L, 37 == Control_L) plus
	// their releases: only the presses count (§4.5).
	e.injectKey(t, "Shift_L", 50, true)
	e.injectKey(t, "Control_L", 37, true)
	e.injectKey(t, "Shift_L", 50, true)
	// A NON-modifier key: it becomes a `key` event in the ring and must NOT
	// move the counter — otherwise the number is just "key presses".
	e.injectKey(t, "a", 38, true)

	after := e.waitModifiers(t, 3)
	t.Logf("/health.modifier_key_events before=%d after=%d (3 modifier presses + 3 modifier releases + 1 plain 'a' press+release)",
		before.ModifierKeys, after.ModifierKeys)
	if after.ModifierKeys != 3 {
		t.Errorf("modifier_key_events = %d, want 3 (Shift_L, Control_L, Shift_L; releases and the plain key must not count)", after.ModifierKeys)
	}

	// The other half of §4.5: the modifiers were COUNTED, not ringed, so the
	// only `key` event in the ring is the plain key.
	var er EventsResponse
	e.mustStatus2(http.MethodGet, "/events?since=0&kind=key", nil, http.StatusOK, &er)
	if len(er.Events) != 1 || er.Events[0].Key != "a" {
		t.Errorf("ring key events = %d %+v, want exactly one with key=a (modifiers are counted, not ringed)", len(er.Events), er.Events)
	}
}

// ---- GET /pins/{id} (P10: read a pinned pin's ViewPin without re-POSTing) ----

// TestGetPinReturnsThePostedViewPin: the answer is the EXACT ViewPin shape
// POST /pins returns — asserted as byte-equal bodies, because "same shape" is
// a claim about the JSON, not about a Go type that happens to be reused.
func TestGetPinReturnsThePostedViewPin(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	// A non-zero client origin, so *_client and *_root cannot be the same
	// number by accident (the tautology AGENTS.md's coordinate section warns
	// about: root must be client + an INDEPENDENT client origin).
	e.fake.setClientOrigin(120, 520)
	body := map[string]any{
		"id": "december_crop", "image_b64": staticPNG8, "at": []int{6, 8},
		// fit none paints the 8x8 file 1:1, and scale_ref_w == capture_w
		// (testW) makes the engine's f == 1: this pin IS at engine scale.
		"fit":         "none",
		"scale_ref_w": testW,
		"zones":       []map[string]any{{"id": "btn", "rect": []int{0, 0, 8, 8}, "note": "the whole sprite"}},
	}
	code, posted := e.doJSON(http.MethodPost, "/pins", body, nil)
	if code != http.StatusOK {
		t.Fatalf("POST /pins: %d %s", code, posted)
	}

	code, got := e.doJSON(http.MethodGet, "/pins/december_crop", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /pins/december_crop: %d %s", code, got)
	}
	if string(got) != string(posted) {
		t.Errorf("GET /pins/{id} is not the POST /pins answer:\n POST %s\n GET  %s", posted, got)
	}
	var vp ViewPin
	if err := json.Unmarshal(got, &vp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// The §4.3 field set the gap was about.
	if vp.ScaleRefW != testW || vp.Fit != "none" || vp.EngineScale != 1 || !vp.AtEngineScale || !vp.EngineScaleInBand {
		t.Errorf("scale fields = scale_ref_w %d fit %q engine_scale %v at_engine_scale %v in_band %v",
			vp.ScaleRefW, vp.Fit, vp.EngineScale, vp.AtEngineScale, vp.EngineScaleInBand)
	}
	if vp.Render[0] != 8 || vp.Render[1] != 8 || vp.Clipped || !vp.Visible {
		t.Errorf("render %v clipped %v visible %v", vp.Render, vp.Clipped, vp.Visible)
	}
	if len(vp.Zones) != 1 {
		t.Fatalf("zones = %v, want the one posted", vp.Zones)
	}
	z := vp.Zones[0]
	// at (6,8) + a zone covering the whole 8x8 sprite => client centre (10,12),
	// root centre (10+120, 12+520).
	if z.CenterClient[0] != 10 || z.CenterClient[1] != 12 {
		t.Errorf("center_client = %v, want [10 12]", z.CenterClient)
	}
	if z.CenterRoot[0] != 130 || z.CenterRoot[1] != 532 {
		t.Errorf("center_root = %v, want [130 532] (center_client + the 120,520 client origin)", z.CenterRoot)
	}
	// A GET must not touch the pixels (Peek, not Do).
	base := e.fake.presentCount()
	e.mustStatus(http.MethodGet, "/pins/december_crop", nil, http.StatusOK)
	if e.fake.presentCount() != base {
		t.Errorf("GET /pins/{id} repainted the board (%d → %d presents): it must be a Peek", base, e.fake.presentCount())
	}
	// GET /board is the SCENE shape (what POST /board accepts, §4.3), NOT the
	// ViewPin shape — that is exactly why this route exists: the scene answer
	// carries no render/engine_scale/at_engine_scale. Assert only that the
	// same pin is listed there, so the two answers cannot disagree about IDs.
	var scene struct {
		Pins []spec.Pin `json:"pins"`
	}
	e.mustStatus2(http.MethodGet, "/board", nil, http.StatusOK, &scene)
	if len(scene.Pins) != 1 || scene.Pins[0].ID != vp.ID || scene.Pins[0].ScaleRefW != vp.ScaleRefW {
		t.Errorf("GET /board pins = %+v, want the one pin %q with scale_ref_w %d", scene.Pins, vp.ID, vp.ScaleRefW)
	}
}

// TestGetPin404NamesKnownIDs is the DELETE convention on the read path: the
// message names the id AND every known id.
func TestGetPin404NamesKnownIDs(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "alpha", []int{0, 0})
	e.postPin(t, "beta", []int{10, 10})
	resp, raw := e.do(http.MethodGet, "/pins/ghost", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /pins/ghost: %d %s", resp.StatusCode, raw)
	}
	var eb struct {
		Status string `json:"status"`
		Code   string `json:"code"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &eb); err != nil || eb.Status != "error" || eb.Code != "pin_not_found" {
		t.Fatalf("GET /pins/ghost: not the pin_not_found envelope: %s", raw)
	}
	for _, want := range []string{"ghost", "alpha", "beta"} {
		if !strings.Contains(eb.Error, want) {
			t.Errorf("404 %q does not name %q", eb.Error, want)
		}
	}
}

// ---- /actions completeness (D11) ----

func TestActionsCompleteness(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	var ar ActionsResponse
	e.mustStatus2(http.MethodGet, "/actions", nil, http.StatusOK, &ar)
	routes := e.api.routes()
	if len(ar.Actions) != len(routes) || ar.Count != len(routes) {
		t.Fatalf("catalog has %d actions, routes() has %d", len(ar.Actions), len(routes))
	}
	// 1. The mux registers EXACTLY the table. Go 1.27's ServeMux has no
	// Walk/List (verified with `go doc net/http.ServeMux`: only Handle,
	// HandleFunc, Handler, ServeHTTP), so the fallback the task prescribes
	// applies: keep the ONE routes() table and prove per pattern that
	// mux.Handler(r) resolves to EXACTLY that pattern — a route the table
	// claims but the mux does not register (or resolves to a different
	// pattern, e.g. the catch-all) fails here.
	mux := e.api.newMux()
	for _, rd := range routes {
		method, path := splitPattern(rd.pattern)
		probe := strings.ReplaceAll(path, "{id}", "probe")
		r := httptest.NewRequest(method, probe, nil)
		hh, gotPattern := mux.Handler(r)
		if hh == nil {
			t.Errorf("route %s resolves to no handler", rd.pattern)
			continue
		}
		if gotPattern != rd.pattern {
			t.Errorf("route %s: mux.Handler resolves to %q — the table and the router drift", rd.pattern, gotPattern)
		}
	}
	// Unknown paths resolve to no pattern at all (no catch-all registered —
	// the router 404 is rewritten into the envelope by statusRewriter; the
	// live check lives in TestWrongMethod405).
	if _, pat := mux.Handler(httptest.NewRequest(http.MethodGet, "/definitely/not/registered", nil)); pat != "" {
		t.Errorf("unknown path resolved to pattern %q, want no match", pat)
	}
	// 2. Every route's doc: params with bounds+defaults, a CONCRETE example
	//    request, an example response, the exact error-code list.
	vocab := map[string]bool{"400": true, "404": true, "405": true, "408": true, "409": true, "413": true, "415": true, "503": true, "504": true, "500": true}
	for _, d := range ar.Actions {
		where := d.Method + " " + d.Path
		if d.Summary == "" {
			t.Errorf("%s: empty summary", where)
		}
		if d.Example == "" || !strings.Contains(d.Example, "127.0.0.1:4446") {
			t.Errorf("%s: example %q is not a concrete request", where, d.Example)
		}
		if d.ExampleResponse == "" {
			t.Errorf("%s: no example response", where)
		}
		if len(d.Errors) == 0 {
			t.Errorf("%s: no error codes", where)
		}
		for _, code := range d.Errors {
			if !vocab[code] {
				t.Errorf("%s: error code %q outside the §4.3 vocabulary", where, code)
			}
		}
		for _, p := range d.Params {
			if p.Bound == "" && p.Default == "" {
				t.Errorf("%s: param %s has neither a bound nor a default", where, p.Name)
			}
			if p.Name == "" || p.In == "" || p.Type == "" {
				t.Errorf("%s: half-documented param %+v", where, p)
			}
		}
	}
	// 3. The S13-gate routes answer with their documented error codes at
	//    least once somewhere in the suite — sanity: /actions lists them.
	want := map[string][]string{
		"POST /pins":        {"413", "415", "503", "504"},
		"GET /pins/{id}":    {"400", "404", "503"},
		"GET /events":       {"400"},
		"GET /events/wait":  {"408"},
		"GET /frame.png":    {"409"},
		"DELETE /pins/{id}": {"404"},
	}
	byPath := map[string]ActionDoc{}
	for _, d := range ar.Actions {
		byPath[d.Method+" "+d.Path] = d
	}
	for route, codes := range want {
		for _, c := range codes {
			if !containsStr(byPath[route].Errors, c) {
				t.Errorf("%s does not list error %s", route, c)
			}
		}
	}
}

func containsStr(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

// splitPattern splits a ServeMux pattern "METHOD /path" (the table always
// carries an explicit method).
func splitPattern(pattern string) (method, path string) {
	i := strings.IndexByte(pattern, ' ')
	return pattern[:i], pattern[i+1:]
}

// ---- frame.png 409 ----

func TestFramePNG409NamesOverlayFlag(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	code, raw := e.doJSON(http.MethodGet, "/frame.png", nil, nil)
	if code != http.StatusConflict {
		t.Fatalf("GET /frame.png with overlay off: %d %s", code, raw)
	}
	if !strings.Contains(string(raw), "-overlay") || !strings.Contains(string(raw), `"code":"overlay_off"`) {
		t.Errorf("409 body %s must name the -overlay flag", raw)
	}
}
