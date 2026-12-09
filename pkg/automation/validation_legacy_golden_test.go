package automation

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// validation_legacy_golden_test.go is plan step 8's parity gate.
//
// Step 8 moves validation from this package (an error-returning API whose exact
// strings are the HTTP 400 body, the `automation-list` error column and the
// `script %q is invalid:` CLI text) into pkg/autodsl as []Diagnostic, and leaves
// ValidateSteps/ValidateScript here as a thin legacy face. "Byte-identical" is a
// claim about strings, so it is pinned with strings: this file holds ONE case
// table that covers every branch of the old code, and the golden file records
// what the old code actually answered for each case — captured from the
// pre-move implementation with
//
//	UPDATE_VALIDATION_GOLDEN=1 go test -run ValidationLegacyGolden ./pkg/automation/
//
// TestValidationLegacyGoldenMatches re-runs the SAME table through the current
// (delegating) implementation and compares the JSON bytes. It has no build tag
// and no skip, so plain `go test ./...` runs it — the lesson from the Phase A
// review, where a golden lived in the nested module and therefore guarded
// nothing.
//
// K11(a) — PROVENANCE, ONE DELIBERATE EXCEPTION. "Captured from the pre-move
// implementation" is true for every case EXCEPT the wording of the wait_until
// anyOf message. The Phase A hardening widened that anyOf to accept `target`
// (the engine had ALWAYS accepted it as the image/text alias; validation had
// not, so a runnable script failed validation), and the golden stores the
// POST-widening text — "… needs at least one of window or image or text or
// color or target" — for its three affected cases:
//
//	"wait_until without a selector"
//	"nested wait_until without a script window"
//	"wait_until image does not inherit"
//
// For those three the golden pins the NEW wording, not the pre-move string
// (which ended at "… or color"). Do not "restore" the old wording: the
// engine's accepted set is the one validation must print.
//
// PROVENANCE CHANGE 2 (plan step 9) — the function-body walk. The case named
// "functions are not validated" was REPLACED by a real expectation (and seven
// more function cases were added), because step 9 extended ValidateScript to
// walk Script.Functions: a broken `functions:` body is now an operator-visible
// refusal in `automation-list` and GET /automation/scripts instead of a run-time
// failure. That is the deliberate behaviour change the step asked for, and the
// re-baseline was proven to ADD records only — every record that existed before
// still matches on name, err and step_index (see the step-9 report). The
// "in fn:<name> steps: " wrapper is new wording for a root nothing used to
// report; no pre-existing string moved.
//
// Two deliberate provenance changes are therefore on record for this file: the
// wait_until anyOf wording (1) and the function-body walk (2). A third needs to
// be named here the same way, and argued as add-only or as a reviewed change.

const validationLegacyGoldenPath = "testdata/validation.legacy.golden.json"

// validationLegacyCase is one entry of the table. Script non-nil means the case
// goes through ValidateScript (which additionally checks the `target:` bounds
// and knows the script names a window); otherwise ValidateSteps.
type validationLegacyCase struct {
	Name   string
	Steps  []Step
	Script *Script
}

// validationLegacyRecord is what the golden stores per case: the exact error
// text, whether there was an error at all, and — when the error is the *RunError
// the HTTP layer reads — its Code and StepIndex (the `step_at` of the 400 body).
type validationLegacyRecord struct {
	Name      string `json:"name"`
	Err       string `json:"err"` // err.Error(); empty when Nil is true
	Nil       bool   `json:"nil"` // the case passed validation
	RunError  bool   `json:"run_error"`
	Code      string `json:"code,omitempty"`
	StepIndex int    `json:"step_index"`
	// HasStepIndex distinguishes "no *RunError, so no index" from "index 0".
	HasStepIndex bool `json:"has_step_index"`
}

func validationLegacyCases() []validationLegacyCase {
	log := Step{Action: "log", Message: "hello"}
	win := &WindowTarget{Class: "scrcpy"}
	return []validationLegacyCase{
		// --- the accepted shapes (no diagnostics at all) ---
		{Name: "valid step list", Steps: []Step{{Action: "click", X: 10, Y: 20}, log}},
		{Name: "valid script", Script: &Script{Name: "ok", Window: win, Steps: []Step{
			{Action: "wait_until", WaitFor: "window"},
			{Action: "loop", Count: 2, Steps: []Step{{Action: "wait", Duration: "1ms"}}},
		}}},
		// R3: the engine always accepted `target` as the alias for image/text; the
		// anyOf group used to refuse it. Accepted since the Phase A hardening.
		{Name: "wait_until image via target", Steps: []Step{{Action: "wait_until", WaitFor: "image", Target: "x.png"}}},
		{Name: "wait_until text via target", Steps: []Step{{Action: "wait_until", WaitFor: "text", Target: "hello"}}},

		// --- action name ---
		{Name: "unknown action", Steps: []Step{{Action: "nope"}}},
		// The message quotes the name as the author typed it, not the lowercased one.
		{Name: "unknown action keeps case", Steps: []Step{{Action: "NoPe"}}},
		{Name: "empty action", Steps: []Step{{}}},
		{Name: "empty action after a good step", Steps: []Step{log, {}}},

		// --- required fields, in DECLARATION order (the ActionDoc view) ---
		// A bare if_pixel is missing x, y AND color: whichever name appears in the
		// message pins the order, because the legacy face reports the FIRST
		// diagnostic only.
		{Name: "bare if_pixel names the first declared field", Steps: []Step{{Action: "if_pixel"}}},
		{Name: "if_pixel with x names y", Steps: []Step{{Action: "if_pixel", X: 1}}},
		{Name: "if_pixel with x y names color", Steps: []Step{{Action: "if_pixel", X: 1, Y: 2}}},
		{Name: "type without text", Steps: []Step{{Action: "type"}}},
		{Name: "key without keys", Steps: []Step{{Action: "key"}}},
		{Name: "scroll without direction", Steps: []Step{{Action: "scroll"}}},
		{Name: "window without mode", Steps: []Step{{Action: "window"}}},
		{Name: "file without target", Steps: []Step{{Action: "file", Mode: "read"}}},
		{Name: "find_image without image", Steps: []Step{{Action: "find_image"}}},
		{Name: "if_window without window", Steps: []Step{{Action: "if_window", Mode: "absent"}}},
		{Name: "var without name", Steps: []Step{{Action: "var", Value: 1}}},
		{Name: "goto without target", Steps: []Step{{Action: "goto"}}},
		{Name: "run without command", Steps: []Step{{Action: "run", Timeout: "1s"}}},

		// --- anyOf groups (two groups on if_found: the order of the GROUPS is part
		// of the message too) ---
		{Name: "if_found without find or type", Steps: []Step{{Action: "if_found", Image: "x.png"}}},
		{Name: "if_found find but no value", Steps: []Step{{Action: "if_found", Find: "image"}}},
		{Name: "if_found nothing at all", Steps: []Step{{Action: "if_found"}}},
		{Name: "ocr without text or target", Steps: []Step{{Action: "ocr"}}},
		{Name: "wait_until without a selector", Steps: []Step{{Action: "wait_until", WaitFor: "window"}}},

		// --- the wait_until + script-window inheritance ---
		{Name: "wait_until window inherits the script window", Script: &Script{
			Name: "inherit", Window: win, Steps: []Step{{Action: "wait_until", WaitFor: "window"}}}},
		{Name: "wait_until window_gone inherits the script window", Script: &Script{
			Name: "inherit gone", Window: win, Steps: []Step{{Action: "wait_until", WaitFor: "window_gone"}}}},
		// hasRunWindow is threaded through the recursion, so a nested step inherits
		// exactly like a top-level one.
		{Name: "nested wait_until inherits", Script: &Script{
			Name: "nested inherit", Window: win,
			Steps: []Step{{Action: "loop", Count: 2, Steps: []Step{{Action: "wait_until", WaitFor: "window"}}}}}},
		{Name: "wait_until in else inherits", Script: &Script{
			Name: "else inherit", Window: win,
			Steps: []Step{{Action: "if_found", Find: "image", Image: "x.png",
				Else: []Step{{Action: "wait_until", WaitFor: "window"}}}}}},
		// The same script WITHOUT the window block: the inheritance must not fire.
		{Name: "nested wait_until without a script window", Script: &Script{
			Name:  "no inherit",
			Steps: []Step{{Action: "loop", Count: 2, Steps: []Step{{Action: "wait_until", WaitFor: "window"}}}}}},
		// A wait_for that is not window/window_gone never inherits.
		{Name: "wait_until image does not inherit", Script: &Script{
			Name: "wrong kind", Window: win, Steps: []Step{{Action: "wait_until", WaitFor: "image"}}}},
		// The HTTP path passes the window through Script.Window; the wait_until that
		// names its OWN selector needs no inheritance at all.
		{Name: "wait_until with its own window", Steps: []Step{{Action: "wait_until", WaitFor: "window", Window: &WindowTarget{Title: "x"}}}},

		// --- enum values ---
		{Name: "wait_for banana", Steps: []Step{{Action: "wait_until", WaitFor: "banana", Window: win}}},
		{Name: "if_window bad mode", Steps: []Step{{Action: "if_window", Window: win, Mode: "vanish"}}},
		{Name: "then explode", Steps: []Step{{Action: "find_image", Image: "x.png", Then: "explode"}}},
		{Name: "scroll bad direction", Steps: []Step{{Action: "scroll", Direction: "sideways"}}},
		{Name: "window bad mode", Steps: []Step{{Action: "window", Window: win, Mode: "teleport"}}},
		{Name: "if_found bad find", Steps: []Step{{Action: "if_found", Find: "smell", Image: "x.png"}}},
		// An enum on a field that is absent is not checked (stepFieldSet guard).
		{Name: "file mode absent is allowed", Steps: []Step{{Action: "file", Target: "x.txt"}}},

		// --- ordering: required BEFORE anyOf BEFORE enum on one step ---
		// `find: smell` satisfies anyOf group 1, so group 2 (image/text/target) is
		// what the message names — the enum violation on `find` is never reached,
		// because the enum loop runs after the anyOf loop.
		{Name: "required beats anyOf beats enum", Steps: []Step{{Action: "if_found", Find: "smell"}}},
		// if_window with no window AND a bad mode: the required check wins.
		{Name: "required wins over enum", Steps: []Step{{Action: "if_window", Mode: "vanish"}}},

		// --- nesting: the "in %s steps:" / "in %s else:" wrappers, and the composed
		// deep case that pins ALL of them at once ---
		{Name: "bad step in loop steps", Steps: []Step{
			{Action: "loop", Count: 1, Steps: []Step{{Action: "nope"}}}}},
		{Name: "bad step in if_found else", Steps: []Step{
			{Action: "if_found", Find: "image", Image: "x", Else: []Step{{Action: "type"}}}}},
		{Name: "bad step in loop inside loop", Steps: []Step{
			{Action: "loop", Count: 1, Steps: []Step{
				{Action: "loop", Count: 1, Steps: []Step{{Action: "if_pixel"}}}}}}},
		{Name: "deep nesting loop to if_found else", Steps: []Step{
			{Action: "log", Message: "before"},
			{Action: "loop", Count: 2, Steps: []Step{
				{Action: "if_found", Find: "image", Image: "x.png", Else: []Step{
					{Action: "log", Message: "fine"},
					{Action: "if_pixel"}}}}}}},
		{Name: "first bad step wins across siblings", Steps: []Step{
			{Action: "loop", Count: 1, Steps: []Step{{Action: "nope"}}},
			{Action: "loop", Count: 1, Steps: []Step{{Action: "also_nope"}}}}},
		{Name: "bad step under the second top-level step", Steps: []Step{
			log,
			{Action: "loop", Count: 1, Steps: []Step{{Action: "bogus"}}}}},
		{Name: "empty action in a nested else", Steps: []Step{
			{Action: "if_found", Find: "text", Text: "x", Else: []Step{{Action: "loop", Steps: []Step{{}}}}}}},

		// --- target bounds (the "target: %w" wrapper, ValidateScript only) ---
		{Name: "target vfb_width too big", Script: &Script{Name: "b1",
			Target: &TargetConfig{Type: "vfb", VFBWidth: 99999}, Steps: []Step{log}}},
		{Name: "target vfb_height too big", Script: &Script{Name: "b2",
			Target: &TargetConfig{Type: "vfb", VFBHeight: 9000}, Steps: []Step{log}}},
		{Name: "target scale below floor", Script: &Script{Name: "b3",
			Target: &TargetConfig{Type: "adb", Scale: 0.001}, Steps: []Step{log}}},
		{Name: "target scale NaN", Script: &Script{Name: "b4",
			Target: &TargetConfig{Type: "adb", Scale: nanScale()}, Steps: []Step{log}}},
		{Name: "target serial too long", Script: &Script{Name: "b5",
			Target: &TargetConfig{Type: "adb", Serial: longTargetString()}, Steps: []Step{log}}},
		{Name: "target port out of range", Script: &Script{Name: "b6",
			Target: &TargetConfig{Type: "vnc", Port: 70000}, Steps: []Step{log}}},
		// The bounds run BEFORE the steps, so a script that is wrong in both ways
		// names the target.
		{Name: "target bounds win over a bad step", Script: &Script{Name: "b7",
			Target: &TargetConfig{Type: "vfb", VFBWidth: 99999}, Steps: []Step{{Action: "nope"}}}},
		{Name: "valid target with a bad step", Script: &Script{Name: "b8",
			Target: &TargetConfig{Type: "vfb", VFBWidth: 800, VFBHeight: 600, Scale: 1.5},
			Steps:  []Step{{Action: "nope"}}}},
		{Name: "target at the documented bounds is accepted", Script: &Script{Name: "b9",
			Target: &TargetConfig{Type: "vfb", VFBWidth: 7680, VFBHeight: 4320, Scale: 0.5},
			Steps:  []Step{log}}},

		// --- `functions:` bodies (plan step 9) ---
		// The case this table used to name "functions are not validated" (a
		// `call` target whose body held an unknown action, expected to PASS) is
		// REPLACED here by the real expectation, in place: step 9 made
		// ValidateScript walk Script.Functions, so that script is now invalid and
		// says so while authoring instead of failing at run time. The new name
		// records what happened to it, so the golden's history shows the case was
		// renamed and re-expected, not deleted.
		{Name: "function body is validated (was: functions are not validated)", Script: &Script{Name: "fn",
			Steps:     []Step{{Action: "call", Target: "worker"}},
			Functions: map[string][]Step{"worker": {{Action: "definitely_not_an_action"}}}}},
		// A body that is fine keeps the script valid: the walk adds refusals, it
		// does not add requirements.
		{Name: "valid function body", Script: &Script{Name: "fn ok",
			Steps:     []Step{{Action: "call", Target: "worker"}},
			Functions: map[string][]Step{"worker": {{Action: "log", Message: "hello"}}}}},
		// A function's own nesting reports through the same wrappers, rooted at
		// the function.
		{Name: "bad step nested in a function body", Script: &Script{Name: "fn nest",
			Steps: []Step{{Action: "call", Target: "worker"}},
			Functions: map[string][]Step{"worker": {{Action: "loop", Count: 2, Steps: []Step{
				{Action: "if_found", Find: "image", Image: "x.png", Else: []Step{{Action: "if_pixel"}}}}}}}}},
		// The top-level list is still reported FIRST, so a script broken in both
		// places names the problem it named before step 9.
		{Name: "top-level problem wins over a function body", Script: &Script{Name: "fn both",
			Steps:     []Step{{Action: "nope"}},
			Functions: map[string][]Step{"worker": {{Action: "also_nope"}}}}},
		// Functions is a Go map; the function reported is the alphabetically-first
		// one with a problem, which is why the walk sorts the names.
		{Name: "function bodies report in sorted name order", Script: &Script{Name: "fn order",
			Steps: []Step{{Action: "call", Target: "z_worker"}, {Action: "call", Target: "a_worker"}},
			Functions: map[string][]Step{
				"z_worker": {{Action: "z_bad"}},
				"a_worker": {{Action: "a_bad"}}}}},
		// hasRunWindow is inherited by a function body exactly as by a loop: the
		// run that calls it will have the script's selector.
		{Name: "wait_until in a function inherits the script window", Script: &Script{
			Name: "fn inherit", Window: win,
			Steps:     []Step{{Action: "call", Target: "worker"}},
			Functions: map[string][]Step{"worker": {{Action: "wait_until", WaitFor: "window"}}}}},
		// …and without the script's window it is the same refusal as anywhere
		// else, just rooted at the function.
		{Name: "wait_until in a function without a script window", Script: &Script{
			Name:      "fn no inherit",
			Steps:     []Step{{Action: "call", Target: "worker"}},
			Functions: map[string][]Step{"worker": {{Action: "wait_until", WaitFor: "window"}}}}},
		// A `call` naming no function is the engine's run-time failure ("function
		// not found", engine.go), not a validation one: the table is not a symbol
		// index the script has to satisfy (see §5-D2's rejection of persisted ids).
		{Name: "call to an absent function is not a validation error", Script: &Script{Name: "fn missing",
			Steps:     []Step{{Action: "call", Target: "nope"}},
			Functions: map[string][]Step{"worker": {{Action: "log", Message: "hello"}}}}},
	}
}

func longTargetString() string {
	b := make([]byte, MaxTargetStringLen+1)
	for i := range b {
		b[i] = 'x'
	}
	return string(b)
}

func runValidationLegacyCase(c validationLegacyCase) error {
	if c.Script != nil {
		return ValidateScript(*c.Script)
	}
	return ValidateSteps(c.Steps)
}

func captureValidationLegacyGolden() ([]byte, error) {
	cases := validationLegacyCases()
	records := make([]validationLegacyRecord, 0, len(cases))
	for _, c := range cases {
		rec := validationLegacyRecord{Name: c.Name}
		err := runValidationLegacyCase(c)
		if err == nil {
			rec.Nil = true
		} else {
			rec.Err = err.Error()
			var re *RunError
			if errors.As(err, &re) {
				rec.RunError = true
				rec.Code = re.Code
				rec.StepIndex = re.StepIndex
				rec.HasStepIndex = true
			}
		}
		records = append(records, rec)
	}
	out, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// TestWriteValidationLegacyGolden regenerates the golden. It only writes when
// UPDATE_VALIDATION_GOLDEN=1 is set, and it writes what the CURRENT
// implementation answers — so running it AFTER a behaviour change is how a
// regression gets laundered. Run it on purpose, never by reflex.
func TestWriteValidationLegacyGolden(t *testing.T) {
	if os.Getenv("UPDATE_VALIDATION_GOLDEN") != "1" {
		t.Skipf("set UPDATE_VALIDATION_GOLDEN=1 to rewrite %s", validationLegacyGoldenPath)
	}
	out, err := captureValidationLegacyGolden()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.FromSlash(validationLegacyGoldenPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d bytes, sha256 %x)", path, len(out), sha256.Sum256(out))
}

// TestValidationLegacyGoldenMatches is the gate: the same case table through the
// current implementation, byte-for-byte against the golden captured from the
// pre-move code.
func TestValidationLegacyGoldenMatches(t *testing.T) {
	want, err := os.ReadFile(filepath.FromSlash(validationLegacyGoldenPath))
	if err != nil {
		t.Fatalf("read the golden (%s is not optional): %v", validationLegacyGoldenPath, err)
	}
	got, err := captureValidationLegacyGolden()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		// Report the differing records, not just "bytes differ": the case name says
		// which rule moved wrong.
		var w, g []validationLegacyRecord
		if json.Unmarshal(want, &w) != nil || json.Unmarshal(got, &g) != nil {
			t.Fatalf("golden mismatch and one side does not parse:\nGOT:\n%s\nWANT:\n%s", got, want)
		}
		diffs := 0
		for i := range w {
			if i >= len(g) || w[i] != g[i] {
				t.Errorf("case %q changed:\n want %#v\n  got %#v", w[i].Name, w[i], g[i])
				diffs++
			}
		}
		if len(g) != len(w) {
			t.Errorf("the table produced %d records, the golden has %d", len(g), len(w))
		}
		if diffs == 0 {
			t.Errorf("records agree but the bytes do not (key order or spacing changed?)")
		}
	}
}
