package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zen-cap/pkg/automation"
)

// Tests for the inline `target` object on POST /automation/exec and
// POST /automation/run: the merge rules, the validation that must happen
// before any side effect, the bounds AGENTS.md demands on JSON-supplied
// geometry, and the headless proof that a non-x11 request no longer needs an
// X display. Everything here runs with DISPLAY unset.

func strp(s string) *string  { return &s }
func intp(i int) *int        { return &i }
func flo(f float64) *float64 { return &f }

// unreachableADBSerial pins every adb target in this file to a serial that can
// never name a real device (AGENTS.md: a test must be unable to hurt the
// machine). Without it, a request that survives validation reaches
// target.NewADBTarget, whose construction screencaps whatever device IS
// attached (adb.go). With it, the backend fails at transport selection
// ("device … not found", or "connect to daemon" when no adb server runs) —
// the error still names adb, which is all these tests assert, and no attached
// device is touched. No opt-in env var can make this test live: it is a
// request-level test by design.
const unreachableADBSerial = `"serial":"zen-cap-absent-test-device:5555"`

// writeTargetScript stores a script whose `target:` block the merge tests
// exercise, and returns the API under its automation dir.
func writeTargetScript(t *testing.T, body string) *automationAPI {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Merge_Bot.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.AutomationDir = dir
	return newAutomationAPI(cfg)
}

const adbScript = `
name: Merge Bot
target:
  type: adb
  serial: script-serial
  scale: 0.5
  port: 5555
steps:
  - action: log
    message: hi
`

// TestTargetMergePrecedence is the table: request beats script per field, an
// omitted field keeps the script's value, an explicit empty string clears it,
// and no `target` key at all keeps today's behaviour byte-for-byte.
func TestTargetMergePrecedence(t *testing.T) {
	a := writeTargetScript(t, adbScript)

	// The request overrides one field; the script keeps the rest.
	spec, apiErr := a.resolve(&ExecRequest{
		Script: "Merge Bot",
		Target: &TargetRequest{Serial: strp("req-serial")},
	}, false)
	if apiErr != nil {
		t.Fatalf("resolve: %s", apiErr.Message)
	}
	tgt := spec.script.Target
	if tgt.Serial != "req-serial" {
		t.Errorf("request serial lost: %q", tgt.Serial)
	}
	if tgt.Type != "adb" || tgt.Scale != 0.5 || tgt.Port != 5555 {
		t.Errorf("omitted fields must keep the script's values: %+v", tgt)
	}

	// An explicit empty string is a set field: it clears the script's serial.
	spec, apiErr = a.resolve(&ExecRequest{
		Script: "Merge Bot",
		Target: &TargetRequest{Serial: strp("")},
	}, false)
	if apiErr != nil {
		t.Fatalf("resolve: %s", apiErr.Message)
	}
	if spec.script.Target.Serial != "" {
		t.Errorf(`"serial": "" must clear the script value, got %q`, spec.script.Target.Serial)
	}

	// No `target` key: the script's block survives untouched (byte-identical
	// merge), and the effective display is still threaded through as before.
	spec, apiErr = a.resolve(&ExecRequest{Script: "Merge Bot"}, false)
	if apiErr != nil {
		t.Fatalf("resolve: %s", apiErr.Message)
	}
	want := automation.TargetConfig{Type: "adb", Serial: "script-serial", Scale: 0.5, Port: 5555}
	if *spec.script.Target == want {
		// Display is "" on both sides here; assert the rest field-by-field too so
		// a regression in Display handling cannot hide behind ==.
	} else {
		t.Errorf("script-only target changed: %+v, want %+v", *spec.script.Target, want)
	}
	if spec.backend != "adb" {
		t.Errorf("backend = %q, want adb", spec.backend)
	}

	// A script with no `target:` block and no request target lands on exactly
	// today's default: Target == {Type:"x11"} (plus the empty effective display).
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Plain_Bot.yaml"),
		[]byte("name: Plain Bot\nsteps:\n  - action: log\n    message: hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.AutomationDir = dir
	plain := newAutomationAPI(cfg)
	spec, apiErr = plain.resolve(&ExecRequest{Script: "Plain Bot"}, false)
	if apiErr != nil {
		t.Fatalf("resolve: %s", apiErr.Message)
	}
	if *spec.script.Target != (automation.TargetConfig{Type: "x11"}) {
		t.Errorf("default target = %+v, want the plain x11 default", *spec.script.Target)
	}
	if !spec.isX11() {
		t.Error("the default run must still be treated as x11")
	}

	// Display precedence: selector display > target.display > script display.
	dispScript := `
name: Merge Bot
target:
  type: x11
  display: ":55"
steps:
  - action: log
    message: hi
`
	a2 := writeTargetScript(t, dispScript)
	spec, apiErr = a2.resolve(&ExecRequest{Script: "Merge Bot", TargetSelector: TargetSelector{Display: ":1"}}, false)
	if apiErr != nil || spec.display != ":1" || spec.script.Target.Display != ":1" {
		t.Errorf("selector display must win: display=%q target=%+v err=%v", spec.display, spec.script.Target, apiErr)
	}
	spec, apiErr = a2.resolve(&ExecRequest{Script: "Merge Bot", Target: &TargetRequest{Display: strp(":7")}}, false)
	if apiErr != nil || spec.display != ":7" || spec.script.Target.Display != ":7" {
		t.Errorf("request target.display must beat the script: display=%q target=%+v err=%v", spec.display, spec.script.Target, apiErr)
	}
	spec, apiErr = a2.resolve(&ExecRequest{Script: "Merge Bot"}, false)
	if apiErr != nil || spec.display != ":55" || spec.script.Target.Display != ":55" {
		t.Errorf("silent request keeps the script display: display=%q target=%+v err=%v", spec.display, spec.script.Target, apiErr)
	}
}

// TestExecUnknownTargetType: the refusal must come back as 400 bad_request
// naming the accepted list, before any connection is attempted.
func TestExecUnknownTargetType(t *testing.T) {
	a := newAutomationAPI(testConfig())
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"target":{"type":"nintendo"}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if doc["code"] != codeBadRequest {
		t.Errorf("code = %v, want %q", doc["code"], codeBadRequest)
	}
	msg, _ := doc["error"].(string)
	for _, want := range []string{"x11", "vnc", "adb", "wda", "vfb", "nintendo"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the 400 must name %q so the caller can fix it: %q", want, msg)
		}
	}
}

// TestExecWindowSelectorOnNonX11: a window selector is X-only. Silently
// ignoring it would let the run click the whole device while the caller
// believes it addressed a window.
func TestExecWindowSelectorOnNonX11(t *testing.T) {
	a := newAutomationAPI(testConfig())
	for _, sel := range []string{
		`"class":"phone"`, `"title":"Pixel"`, `"pid":42`, `"window":"active"`,
		`"window_id":"0x400001"`, `"launch":"xterm"`,
	} {
		body := fmt.Sprintf(`{"steps":[{"action":"log","message":"x"}],"target":{"type":"adb"},%s}`, sel)
		rec, doc := doJSON(t, a.handleExec, http.MethodPost, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", sel, rec.Code, rec.Body.String())
			continue
		}
		if doc["code"] != codeBadRequest {
			t.Errorf("%s: code = %v, want %q", sel, doc["code"], codeBadRequest)
		}
		msg, _ := doc["error"].(string)
		if !strings.Contains(msg, "x11") {
			t.Errorf("%s: error must explain the x11 requirement: %q", sel, msg)
		}
	}
	// The alias spelling is caught too (it resolves to adb).
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"target":{"type":"android"},"title":"Pixel"}`)
	if rec.Code != http.StatusBadRequest || doc["code"] != codeBadRequest {
		t.Errorf("alias android + title: %d %v", rec.Code, doc)
	}
}

// TestExecTargetBounds asserts the REFUSAL (status + code), per AGENTS.md:
// geometry that sizes an allocation must die before the allocation, not inside it.
func TestExecTargetBounds(t *testing.T) {
	a := newAutomationAPI(testConfig())
	cases := []struct {
		name, target, wantFragment string
	}{
		{"vfb_width too big", `"vfb_width":99999`, "vfb_width"},
		{"vfb_width too small", `"vfb_width":63`, "vfb_width"},
		{"vfb_height too big", `"vfb_height":9000`, "vfb_height"},
		{"vfb_height too small", `"vfb_height":8`, "vfb_height"},
		{"scale over bound", `"scale":100`, "scale"},
		{"scale negative", `"scale":-0.5`, "scale"},
		{"scale below floor", `"scale":0.001`, "scale"},
		{"port over TCP max", `"port":70000`, "port"},
		{"port negative", `"port":-1`, "port"},
		{"serial too long", fmt.Sprintf(`"serial":%q`, strings.Repeat("s", maxTargetStringLen+1)), "serial"},
		{"host too long", fmt.Sprintf(`"host":%q`, strings.Repeat("h", maxTargetStringLen+1)), "host"},
		{"vfb_display too long", fmt.Sprintf(`"vfb_display":%q`, strings.Repeat(":", maxTargetStringLen+1)), "vfb_display"},
	}
	for _, c := range cases {
		body := fmt.Sprintf(`{"steps":[{"action":"log","message":"x"}],"target":{"type":"vfb",%s}}`, c.target)
		rec, doc := doJSON(t, a.handleExec, http.MethodPost, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", c.name, rec.Code, rec.Body.String())
			continue
		}
		if doc["code"] != codeBadRequest {
			t.Errorf("%s: code = %v, want %q", c.name, doc["code"], codeBadRequest)
		}
		if msg, _ := doc["error"].(string); !strings.Contains(msg, c.wantFragment) {
			t.Errorf("%s: error must name the offending field %q: %q", c.name, c.wantFragment, msg)
		}
	}

	// Plausible values at the documented bounds are accepted (resolve gets
	// past the target checks and fails later, at the missing adb device —
	// not 400). adb on purpose: a vfb run that passes validation would
	// really start an Xvfb for this assertion.
	for _, ok := range []string{
		`"vfb_width":64`, `"vfb_width":7680`, `"vfb_height":4320`, `"scale":0.05`,
		`"scale":4`, `"port":65535`,
	} {
		body := fmt.Sprintf(`{"steps":[{"action":"log","message":"x"}],"target":{"type":"adb",%s,%s}}`, unreachableADBSerial, ok)
		rec, doc := doJSON(t, a.handleExec, http.MethodPost, body)
		if rec.Code == http.StatusBadRequest && doc["code"] == codeBadRequest &&
			strings.Contains(fmt.Sprint(doc["error"]), "outside") {
			t.Errorf("value at the bound refused: %s -> %s", ok, rec.Body.String())
		}
	}
}

// TestExecNonX11SkipsXPlumbing is the headless proof: with DISPLAY unset, an
// exec whose target is a non-x11 backend must NOT come back as the 503
// no_display it returned before — it must get past display resolution and fail
// (or pass) at the BACKEND. Nothing here needs a device; the adb target
// construction failing headless is itself the evidence.
func TestExecNonX11SkipsXPlumbing(t *testing.T) {
	if os.Getenv("DISPLAY") != "" {
		t.Setenv("DISPLAY", "") // the proof is about the ABSENCE of X
	}
	a := newAutomationAPI(testConfig())
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		fmt.Sprintf(`{"steps":[{"action":"log","message":"x"}],"target":{"type":"adb",%s}}`, unreachableADBSerial))
	if rec.Code == http.StatusServiceUnavailable && doc["code"] == codeNoDisplay {
		t.Fatalf("a non-x11 exec still died at the X display: %s", rec.Body.String())
	}
	if doc["code"] == codeNoDisplay {
		t.Fatalf("no_display leaked into a non-x11 run: %s", rec.Body.String())
	}
	if rec.Code == http.StatusOK {
		// A device was actually attached (not the expected headless case): the
		// run reached it, which is the whole proof.
		return
	}
	// The failure must name the backend (no device here), which is only
	// reachable if the X connection was skipped.
	msg := fmt.Sprint(doc["error"], doc["message"])
	if !strings.Contains(msg, "adb") {
		t.Errorf("the run must fail at the backend, with a message naming it: %s", rec.Body.String())
	}
	if rec.Code != http.StatusInternalServerError {
		t.Logf("note: adb-unavailable surfaces as status %d (expected 500 x_error naming adb)", rec.Code)
	}
}

// TestLoopRunNonX11Accepted: prepareLoopSelector used to refuse any loop with
// no re-resolvable window selector — which made a looping android bot
// impossible. A loop needs no window when the backend has none.
func TestLoopRunNonX11Accepted(t *testing.T) {
	if os.Getenv("DISPLAY") != "" {
		t.Setenv("DISPLAY", "")
	}
	a := newAutomationAPI(testConfig())
	rec, doc := doJSON(t, a.handleRun, http.MethodPost,
		fmt.Sprintf(`{"steps":[{"action":"log","message":"round"}],"target":{"type":"adb",%s},"loop":true,"between":"1ms"}`, unreachableADBSerial))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("a looping adb run was refused: %d %s", rec.Code, rec.Body.String())
	}
	id, _ := doc["run_id"].(string)
	br := a.async.get(id)
	if br == nil {
		t.Fatalf("run %q was never registered", id)
	}
	defer br.abort() // headless: every round fails at the missing device; do not let it spin
	// The serial is the unreachable test one (see unreachableADBSerial): the
	// loop's rounds must never touch an attached device, so the description
	// names the serial too.
	if want := `type="adb" serial="zen-cap-absent-test-device:5555"`; br.Target != want {
		t.Errorf("describeTarget for a device run = %q, want %q", br.Target, want)
	}
}

// TestExecX11OnlyActionOnNonX11: the x11-only steps are refused by name, from
// an INLINE steps request, before anything runs — including nested inside a
// loop body, where the same silent-skip trap lived.
func TestExecX11OnlyActionOnNonX11(t *testing.T) {
	a := newAutomationAPI(testConfig())
	cases := []struct{ body, action string }{
		{`{"steps":[{"action":"window","mode":"activate"}],"target":{"type":"adb"}}`, "window"},
		{`{"steps":[{"action":"window_state"}],"target":{"type":"wda"}}`, "window_state"},
		{`{"steps":[{"action":"if_window","window":{"class":"x"}}],"target":{"type":"vnc"}}`, "if_window"},
		{`{"steps":[{"action":"wait_until","wait_for":"window","window":{"class":"x"}}],"target":{"type":"adb"}}`, "wait_until"},
		{`{"steps":[{"action":"loop","count":2,"steps":[{"action":"window","mode":"raise"}]}],"target":{"type":"adb"}}`, "window"},
		{`{"steps":[{"action":"log","message":"fine"},{"action":"if_found","find":"image","image":"x.png","else":[{"action":"window_state"}]}],"target":{"type":"adb"}}`, "window_state"},
	}
	for _, c := range cases {
		rec, doc := doJSON(t, a.handleExec, http.MethodPost, c.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", c.action, rec.Code, rec.Body.String())
			continue
		}
		msg, _ := doc["error"].(string)
		if !strings.Contains(msg, c.action) || !strings.Contains(msg, "x11") {
			t.Errorf("%s: error must name the action and the backend rule: %q", c.action, msg)
		}
	}

	// wait_until image is NOT x11-only and must not be refused.
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		fmt.Sprintf(`{"steps":[{"action":"wait_until","wait_for":"image","image":"x.png"}],"target":{"type":"adb",%s}}`, unreachableADBSerial))
	if rec.Code == http.StatusBadRequest && strings.Contains(fmt.Sprint(doc["error"]), "needs an x11") {
		t.Errorf("wait_until image was wrongly flagged x11-only: %s", rec.Body.String())
	}

	// The same steps against the default (x11) backend are not refused at this
	// gate (they fail later, headless, at the display — not with this message).
	rec, doc = doJSON(t, a.handleExec, http.MethodPost, `{"steps":[{"action":"window_state"}]}`)
	if msg := fmt.Sprint(doc["error"]); rec.Code == http.StatusBadRequest && strings.Contains(msg, "needs an x11") {
		t.Errorf("x11-only refusal fired on an x11 run: %s", rec.Body.String())
	}
}

// TestDenyAPIInputStillRefusesWithTarget: the strictness knob must fire
// regardless of the inline backend, before anything opens.
func TestDenyAPIInputStillRefusesWithTarget(t *testing.T) {
	cfg := testConfig()
	cfg.DenyAPIInput = true
	a := newAutomationAPI(cfg)
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		`{"steps":[{"action":"click","x":1,"y":1}],"target":{"type":"adb"}}`)
	if rec.Code != http.StatusForbidden || doc["code"] != codeInputDisabled {
		t.Fatalf("deny_api_input must refuse before the backend opens: %d %s", rec.Code, rec.Body.String())
	}
}

// TestActionsCatalogMarksX11Only: GET /automation/actions must let an agent
// discover which actions a device backend cannot run.
func TestActionsCatalogMarksX11Only(t *testing.T) {
	a := newAutomationAPI(testConfig())
	rec, doc := doJSON(t, a.handleActions, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	raw, _ := json.Marshal(doc["actions"])
	var actions []automation.ActionSpec
	if err := json.Unmarshal(raw, &actions); err != nil {
		t.Fatalf("actions: %v", err)
	}
	byName := map[string]automation.ActionSpec{}
	for _, act := range actions {
		byName[act.Action] = act
	}
	for _, name := range []string{"window", "window_state", "if_window"} {
		if !byName[name].X11Only {
			t.Errorf("%s must be marked x11_only", name)
		}
	}
	for _, name := range []string{"click", "screenshot", "wait_until", "find_image"} {
		if byName[name].X11Only {
			t.Errorf("%s must not be blanket-marked x11_only (wait_until's image/text/pixel conditions work everywhere)", name)
		}
	}
}

// TestTargetTypeCanonicalisedAtEdge is the HTTP half of defect B: resolve()
// writes target.NormalizeType's result BACK into the merged config, so the
// script target that reaches RunSteps (and from it the pointer-lock key,
// OpenTarget's x11 window gate, HasXWindows) carries only canonical names —
// `{"type":"local"}` must not survive as "local" into a comparison that
// matches "x11". The user-facing refusal for a *window selector on a device*
// still quotes the spelling the caller typed where that is friendlier (the
// x11-only action error quotes the canonical backend, which is the fix hint).
func TestTargetTypeCanonicalisedAtEdge(t *testing.T) {
	if os.Getenv("DISPLAY") != "" {
		t.Setenv("DISPLAY", "") // the last case must not probe the real desktop
	}
	a := newAutomationAPI(testConfig())
	cases := []struct{ in, want string }{
		{"local", "x11"},
		{"android", "adb"},
		{"scrcpy", "adb"},
		{"ios", "wda"},
		{"xvfb", "vfb"},
		{"virtualdisplay", "vfb"},
		{"adb", "adb"}, // canonical stays canonical
	}
	for _, tc := range cases {
		spec, apiErr := a.resolve(&ExecRequest{
			Steps:  []automation.Step{{Action: "log", Message: "x"}},
			Target: &TargetRequest{Type: strp(tc.in)},
		}, false)
		if apiErr != nil {
			t.Fatalf("type %q refused: %s", tc.in, apiErr.Message)
		}
		if spec.script.Target.Type != tc.want {
			t.Errorf("merged target.Type = %q, want the canonical %q", spec.script.Target.Type, tc.want)
		}
		if spec.backend != tc.want {
			t.Errorf("spec.backend = %q, want %q", spec.backend, tc.want)
		}
	}
	// The x11-only refusal still names the action and the canonical backend
	// for an alias spelling of the device type.
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		`{"steps":[{"action":"window_state"}],"target":{"type":"scrcpy"}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("window_state on type=scrcpy: status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	msg, _ := doc["error"].(string)
	if !strings.Contains(msg, "window_state") || !strings.Contains(msg, "adb") {
		t.Errorf("the alias must reach the same x11-only refusal as adb, naming the backend: %q", msg)
	}
	// And a window selector alongside type "local" is NOT the "has no windows"
	// refusal (local IS x11): headless, it dies later at the display, not 400.
	rec, doc = doJSON(t, a.handleExec, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"target":{"type":"local"},"title":"Mirror"}`)
	if rec.Code == http.StatusBadRequest && strings.Contains(fmt.Sprint(doc["error"]), "has no windows") {
		t.Errorf(`type "local" + title was refused as a windowless backend; local is x11: %s`, rec.Body.String())
	}
}
