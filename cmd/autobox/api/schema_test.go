// schema_test.go — row 24's "Done when": the schema-lock golden. One
// populated value of EVERY response type is marshalled and compared against
// the committed api/testdata/schema.golden.json; an API change fails loudly
// until the golden is regenerated with `go test ./api/ -run TestSchemaGolden -update`.
// The second test asserts every documented key name of §4.3 appears.
package api

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autobox/board"
	"autobox/checks"
	"autobox/spec"
)

var update = flag.Bool("update", false, "regenerate testdata/schema.golden.json")

func schemaSamples() map[string]any {
	hit := Hit{
		Found:    true,
		Pin:      "plate_frame",
		Zone:     "claim_btn",
		Center:   []int{184, 221},
		Offset:   []int{2, -1},
		Distance: 2,
	}
	gap := int64(35)
	rel := int64(18)
	ev := Event{
		Seq:                4,
		Kind:               "click",
		Scope:              "client",
		InWindow:           true,
		InTarget:           true,
		Moved:              false,
		DistPx:             0,
		DragThresholdPx:    3,
		MonoMS:             1712345678901,
		Client:             []int{186, 220},
		Root:               []int{186, 220},
		RootFromEvent:      true,
		Button:             "1",
		To:                 []int{188, 222},
		DurationMS:         18,
		PressHit:           &hit,
		ReleaseHit:         &hit,
		Trail:              []board.TrailPoint{{MonoMS: 1, Client: []int{1, 2}}},
		GapFromPrevClickMS: &gap,
		Key:                "a",
		ReleaseMS:          &rel,
		ScrollTicks:        3,
		ScrollDir:          "up",
		State:              1 << 8,
		Held:               []string{"1"},
		Checks:             []string{"pinClipped"},
		Note:               "MISSED the board",
	}
	vz := ViewZone{
		ID:           "claim_btn",
		RectSource:   []int{61, 220, 61, 11},
		RectClient:   []int{33, 261, 33, 6},
		CenterClient: []int{49, 264},
		CenterRoot:   []int{49, 264},
		AreaSourcePx: 671,
	}
	vp := ViewPin{
		ID:                "december_crop",
		Image:             "imgs/save_december_crop.png",
		ImageOrigin:       "spec",
		Natural:           []int{112, 20},
		ScaleRefW:         682,
		At:                []int{0, 40},
		Render:            []int{61, 11},
		Fit:               "engine_scale",
		RenderScale:       0.5446428571428571,
		EngineScale:       0.5454545454545454,
		AtEngineScale:     true,
		EngineScaleInBand: true,
		Visible:           true,
		ClientRect:        []int{0, 40, 61, 11},
		Clipped:           false,
		Zones:             []ViewZone{vz},
	}
	health := Health{
		Status:       "ok",
		Ready:        true,
		Version:      "0.1.0",
		Display:      ":99",
		WinID:        "0x3a00001",
		HTTP:         "127.0.0.1:4446",
		PID:          4242,
		UptimeMS:     5120,
		Seq:          5,
		Events:       HealthEvents{RingStat: board.RingStat{Count: 4, Cap: 4096, FirstSeq: 1, Dropped: 2}, Count: 4, ClearedThroughSeq: 3, RingUsagePct: 0.0977},
		Pins:         CountStat{Count: 2},
		ModifierKeys: 0,
		HeldButtons:  []string{},
		Checks:       []Check{{ID: "pinClipped", Level: checks.LevelWarn, Msg: "pin december_crop is cut by the client rect", Hint: "move it with POST /pins", Pin: "december_crop"}},
	}
	geo := Geometry{
		WinID:         "0x3a00001",
		Client:        board.Rect{X: 0, Y: 0, W: 372, H: 800},
		Frame:         board.Rect{X: 0, Y: 0, W: 372, H: 800},
		RootSize:      board.Rect{X: 0, Y: 0, W: 1280, H: 800},
		CaptureW:      372,
		MapState:      "viewable",
		Depth:         24,
		BPP:           32,
		FocusWin:      0,
		FocusOurs:     false,
		ObscuredAbove: []uint32{0x1d},
	}
	cmp := Compare{
		Status:         "different",
		Identical:      false,
		MaxChannelDiff: 7,
		DiffPixels:     13,
		Rect:           []int{0, 0, 372, 800},
		Note:           "rect clamped to the client area",
	}
	er := EventsResponse{
		Events:            []Event{ev},
		FirstSeq:          1,
		NextSeq:           5,
		Dropped:           2,
		ClearedThroughSeq: 3,
	}
	action := ActionDoc{
		Method:  "GET",
		Path:    "/events/wait",
		Summary: "block until >= min matching events with seq >= since exist",
		Params: []ParamDoc{
			{Name: "since", In: "query", Type: "uint", Default: "0", Bound: ">= 0"},
			{Name: "kind", In: "query", Type: "csv", Default: "all kinds", Bound: "press|release|click"},
		},
		Example:         `curl -s 'http://127.0.0.1:4446/events/wait?since=4&kind=click&timeout=3s'`,
		ExampleResponse: `{"events":[…],"first_seq":1,"next_seq":5,"dropped":0}`,
		Errors:          []string{"400", "405", "408", "503", "504"},
	}
	scene := spec.File{
		Window:     spec.Window{Width: 372, Height: 800},
		Capture:    spec.Capture{Scope: "window"},
		Background: spec.Background{Mode: "flat", Color: "202020"},
		Pins: []spec.Pin{{
			ID: "december_crop", Image: "imgs/save_december_crop.png", ScaleRefW: 682,
			At: []int{0, 40}, Fit: "engine_scale",
			Zones: []spec.Zone{{ID: "claim_btn", Rect: []int{61, 220, 61, 11}}},
		}},
	}
	return map[string]any{
		"view_pin":        vp,
		"view_zone":       vz,
		"event":           ev,
		"hit":             hit,
		"health":          health,
		"geometry":        geo,
		"compare":         cmp,
		"events_response": er,
		"action":          action,
		"scene":           scene, // GET /board / POST /board shape (spec.File)
		"no_event_yet":    NoEventYet{Status: "no_event_yet", LastSeq: 3, WaitedMS: 3000},
		"pointer":         PointerReply{Root: []int{186, 220}, Client: []int{186, 220}, InWindow: true},
		// The error envelope shape (writeError) and the reset reply:
		"error":       map[string]string{"status": "error", "error": "pin \"x\" does not exist (known pins: a, b)", "code": "pin_not_found"},
		"reset":       map[string]any{"cleared_through_seq": 4},
		"shutdown":    map[string]string{"status": "success", "action": "shutdown"},
		"timeout_504": map[string]any{"status": "error", "error": "sandbox: op \"pin:x\" did not complete in 5s", "code": "sandbox_timeout", "queued_ops": 1, "last_op": "pin:x"},
	}
}

func renderGolden() []byte {
	out, err := json.MarshalIndent(schemaSamples(), "", "  ")
	if err != nil {
		panic(err)
	}
	return append(out, '\n')
}

func TestSchemaGolden(t *testing.T) {
	golden := filepath.Join("testdata", "schema.golden.json")
	want := renderGolden()
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, want, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("regenerated %s", golden)
		return
	}
	have, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run: go test ./api/ -run TestSchemaGolden -update): %v", err)
	}
	if string(have) != string(want) {
		t.Errorf("SCHEMA LOCK: response shapes changed vs %s.\nIf the change is intentional, regenerate and REVIEW the diff:\n  go test ./api/ -run TestSchemaGolden -update\nfirst diff at: %s",
			golden, firstDiff(string(have), string(want)))
	}
}

func firstDiff(a, b string) string {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			lo := max(i-40, 0)
			return fmt.Sprintf("committed …%q vs now %q…", a[lo:min(i+40, len(a))], b[lo:min(i+40, len(b))])
		}
	}
	return fmt.Sprintf("length %d vs %d", len(a), len(b))
}

// TestSchemaDocumentedKeys asserts every key NAME §4.3 documents appears in
// the golden — row 24's "every response type marshals to the documented key
// names". A renamed or dropped key fails here with the exact path.
func TestSchemaDocumentedKeys(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(renderGolden(), &doc); err != nil {
		t.Fatal(err)
	}
	want := []string{
		// ViewPin (§4.3)
		"view_pin.id", "view_pin.image", "view_pin.image_origin", "view_pin.natural",
		"view_pin.scale_ref_w", "view_pin.at", "view_pin.render", "view_pin.fit",
		"view_pin.render_scale", "view_pin.engine_scale", "view_pin.at_engine_scale",
		"view_pin.engine_scale_in_band", "view_pin.client_rect", "view_pin.clipped", "view_pin.zones",
		// ViewZone
		"view_zone.id", "view_zone.rect_source", "view_zone.rect_client",
		"view_zone.center_client", "view_zone.center_root", "view_zone.area_source_px",
		// Event (the §4.3 field set; board.Event is the one definition)
		"event.seq", "event.kind", "event.scope", "event.in_window", "event.in_target",
		"event.moved", "event.dist_px", "event.drag_threshold_px", "event.mono_ms",
		"event.client", "event.root", "event.root_from_event", "event.button",
		"event.to_client", "event.duration_ms", "event.press_hit", "event.release_hit",
		"event.trail", "event.gap_from_prev_click_ms", "event.key", "event.release_ms",
		"event.scroll_ticks", "event.scroll_dir", "event.state_mask", "event.held", "event.checks",
		// Hit
		"hit.found", "hit.pin", "hit.zone", "hit.center", "hit.offset", "hit.distance_px",
		// Health
		"health.status", "health.ready", "health.version", "health.display", "health.win_id",
		"health.http", "health.pid", "health.uptime_ms", "health.seq", "health.events",
		"health.pins", "health.modifier_key_events", "health.held_buttons", "health.checks",
		"health.events.count", "health.events.cap", "health.events.first_seq",
		"health.events.dropped", "health.events.cleared_through_seq", "health.events.ring_usage_pct",
		"health.checks.0.id", "health.checks.0.level", "health.checks.0.msg",
		"health.checks.0.hint", "health.checks.0.pin",
		// Geometry (the board alias — §4.3's exact keys)
		"geometry.win_id", "geometry.client", "geometry.frame", "geometry.root_size",
		"geometry.capture_w", "geometry.map_state", "geometry.depth", "geometry.bpp",
		"geometry.focus_win", "geometry.focus_is_ours", "geometry.obscured_above",
		// Compare
		"compare.status", "compare.identical", "compare.max_channel_diff", "compare.diff_pixels",
		"compare.rect", "compare.note",
		// EventsResponse
		"events_response.events", "events_response.first_seq", "events_response.next_seq", "events_response.dropped", "events_response.cleared_through_seq",
		// ActionDoc (§4.3 + the task's example-response addition)
		"action.method", "action.path", "action.summary", "action.params", "action.example",
		"action.example_response", "action.errors", "action.params.0.name", "action.params.0.in",
		"action.params.0.type", "action.params.0.bound", "action.params.0.default",
		// 408 body (§2.1 verbatim), pointer (§4.3), error envelope (parent shape), reset (§2.1)
		"no_event_yet.status", "no_event_yet.last_seq", "no_event_yet.waited_ms",
		"pointer.root", "pointer.client", "pointer.in_window",
		"error.status", "error.error", "error.code",
		"reset.cleared_through_seq",
		"timeout_504.code", "timeout_504.queued_ops", "timeout_504.last_op",
	}
	for _, path := range want {
		if !hasPath(doc, strings.Split(path, ".")) {
			t.Errorf("documented key %q missing from the response schema", path)
		}
	}
}

func hasPath(v any, parts []string) bool {
	if len(parts) == 0 {
		return true
	}
	switch node := v.(type) {
	case map[string]any:
		child, ok := node[parts[0]]
		if !ok {
			return false
		}
		return hasPath(child, parts[1:])
	case []any:
		i := 0
		fmt.Sscanf(parts[0], "%d", &i)
		if i >= len(node) {
			return false
		}
		return hasPath(node[i], parts[1:])
	default:
		return false
	}
}
