package autodsl

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestValidationDiagnosticShape is step 8's pin for steps 8b, 9 and the GUI: what
// a diagnostic for a DEEPLY NESTED failure actually carries. The message is the
// string pkg/automation's golden captured from the pre-move code
// (pkg/automation/testdata/validation.legacy.golden.json, case "deep nesting loop
// to if_found else"); it is repeated here as a literal so the nested module stays
// self-contained, and TestValidationLegacyGoldenMatches is the copy that reads the
// file.
func TestValidationDiagnosticShape(t *testing.T) {
	const legacyMessage = `step 1: in loop steps: step 0: in if_found else: step 1: action "if_pixel" requires "x" (Pixel x.)`

	steps := []Step{
		{Action: "log", Message: "before"},
		{Action: "loop", Count: 2, Steps: []Step{
			{Action: "if_found", Find: "image", Image: "x.png", Else: []Step{
				{Action: "log", Message: "fine"},
				{Action: "if_pixel"},
			}},
		}},
	}

	diags := ValidateSteps(steps)
	if len(diags) == 0 {
		t.Fatal("no diagnostics for a step missing its required fields")
	}
	d := diags[0]

	if got, want := d.Ref.String(), "steps[1]/steps[0]/else[1]"; got != want {
		t.Errorf("Ref = %q, want %q", got, want)
	}
	if got, want := d.ListIndex, 1; got != want {
		t.Errorf("ListIndex = %d, want %d (the index within its OWN else list, where if_pixel is the second step)", got, want)
	}
	if got, want := d.LegacyStepIndex(), 1; got != want {
		t.Errorf("LegacyStepIndex = %d, want %d (the top-level ancestor: the loop is steps[1])", got, want)
	}
	if got, want := d.Path, "steps[1]/steps[0]/else[1].x"; got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
	if got, want := strings.Join(d.Context, " | "), "loop steps | if_found else"; got != want {
		t.Errorf("Context = %q, want %q (outermost first, innermost last, one entry per hop after the first)", got, want)
	}
	if len(d.Context) != len(d.Ref.Hops)-1 {
		t.Errorf("len(Context) = %d, want len(Hops)-1 = %d", len(d.Context), len(d.Ref.Hops)-1)
	}
	if d.Code != CodeMissingRequired || d.Field != "x" || d.Severity != SeverityError {
		t.Errorf("first diagnostic = %+v, want a missing_required on field x", d)
	}
	if got := Legacy(d); got != legacyMessage {
		t.Errorf("Legacy() drifted from the pre-move string:\n got %s\nwant %s", got, legacyMessage)
	}
	if got, want := d.String(), `error: steps[1]/steps[0]/else[1].x: action "if_pixel" requires "x" (Pixel x.) (set x)`; got != want {
		t.Errorf("String() =\n got %q\nwant %q", got, want)
	}
	// Line 0: validation has no node tree. Step 8b's Source.Decode fills it, and
	// the plan's Check() is the call that returns line-accurate diagnostics.
	if d.Line != 0 || d.Column != 0 {
		t.Errorf("Line/Column = %d/%d, want 0/0 from a decode without a node tree", d.Line, d.Column)
	}
	// Collect-all: the pre-move code stopped at `x`; the same step is missing y and
	// color too, and the GUI is shown all three. Element 0 is still what the old
	// code returned, which is what the parity golden pins.
	if got := len(diags); got != 3 {
		t.Errorf("%d diagnostics, want 3 (x, y and color are all required on if_pixel): %+v", got, diags)
	}
	for i, want := range []string{"x", "y", "color"} {
		if diags[i].Field != want {
			t.Errorf("diagnostic %d names %q, want %q (declaration order is the contract)", i, diags[i].Field, want)
		}
	}
	if byRef := diags.ByRef(mustParseRef(t, "steps[1]/steps[0]/else[1]")); len(byRef) != 3 {
		t.Errorf("ByRef found %d diagnostics for the failing step, want 3", len(byRef))
	}
	if byRef := diags.ByRef(mustParseRef(t, "steps[0]")); len(byRef) != 0 {
		t.Errorf("ByRef found %d diagnostics for the log step, want 0", len(byRef))
	}
}

func mustParseRef(t *testing.T, s string) Ref {
	t.Helper()
	r, err := ParseRef(s)
	if err != nil {
		t.Fatalf("ParseRef(%q): %v", s, err)
	}
	return r
}

// TestValidationOrderIsTheContract walks one step that breaks three rules at
// once and asserts the list order is the pre-move short-circuit order: action
// name, required (declaration order), anyOf (group order), enum, then the
// children (steps before else).
func TestValidationOrderIsTheContract(t *testing.T) {
	// if_found: `find` is set (group 1 passes) but no value (group 2 fails) and the
	// find enum is violated; its steps and else each hold one broken step.
	s := Script{Steps: []Step{
		{Action: "if_found", Find: "smell", Steps: []Step{{Action: "nope"}}, Else: []Step{{}}},
	}}
	diags := ValidateScript(s)
	if len(diags) < 4 {
		t.Fatalf("got %d diagnostics, want the anyOf, the enum and both children: %+v", len(diags), diags)
	}
	want := []struct {
		code   string
		wantIn string
	}{
		{CodeNeedAtLeastOne, "needs at least one of image or text or target"},
		{CodeBadEnum, `"find" must be one of`},
		{CodeUnknownAction, "unknown action: nope"},
		{CodeUnknownAction, "missing action"},
	}
	for i, w := range want {
		if diags[i].Code != w.code {
			t.Errorf("diagnostic %d: code %q, want %q (%+v)", i, diags[i].Code, w.code, diags[i])
		}
		if !strings.Contains(diags[i].Message, w.wantIn) {
			t.Errorf("diagnostic %d: message %q does not contain %q", i, diags[i].Message, w.wantIn)
		}
	}
	// The children's Refs and contexts: steps[0]/steps[0] and steps[0]/else[0].
	if got, want := diags[2].Ref.String(), "steps[0]/steps[0]"; got != want {
		t.Errorf("nested steps Ref = %q, want %q", got, want)
	}
	if got, want := diags[2].Context[0], "if_found steps"; got != want {
		t.Errorf("nested steps Context[0] = %q, want %q", got, want)
	}
	if got, want := diags[3].Ref.String(), "steps[0]/else[0]"; got != want {
		t.Errorf("nested else Ref = %q, want %q", got, want)
	}
	if got, want := diags[3].Context[0], "if_found else"; got != want {
		t.Errorf("nested else Context[0] = %q, want %q", got, want)
	}
	// The two nested messages, rebuilt: the wrappers compose exactly as the old
	// code's fmt.Errorf chain did.
	if got, want := Legacy(diags[2]), "step 0: in if_found steps: step 0: unknown action: nope (see GET /automation/actions)"; got != want {
		t.Errorf("Legacy(steps child) =\n got %s\nwant %s", got, want)
	}
	if got, want := Legacy(diags[3]), "step 0: in if_found else: step 0: missing action"; got != want {
		t.Errorf("Legacy(else child) =\n got %s\nwant %s", got, want)
	}
}

// TestMissingActionIsVisibleOnlyToValidation pins the division of labour between
// the two passes: a step with no `action:` key is a mapping whose remaining keys
// are all legal Step fields, so strictKeys has nothing to say — and the typed
// decode does not mind either. Only validation can call it out, with the pre-move
// wording.
func TestMissingActionIsVisibleOnlyToValidation(t *testing.T) {
	const body = "steps:\n  - label: nothing to do\n    when: \"true\"\n"
	var s Script
	if err := yaml.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("the fixture does not decode: %v", err)
	}
	if s.Steps[0].Action != "" {
		t.Fatalf("the fixture has an action: %q", s.Steps[0].Action)
	}
	diags := ValidateScript(s)
	if len(diags) != 1 {
		t.Fatalf("%d diagnostics, want the one the old code returned: %+v", len(diags), diags)
	}
	if got, want := Legacy(diags[0]), "step 0: missing action"; got != want {
		t.Errorf("Legacy() = %q, want %q", got, want)
	}
	if diags[0].Code != CodeUnknownAction || diags[0].Field != "action" {
		t.Errorf("diagnostic = %+v, want an unknown_action on field action", diags[0])
	}

	// The same step, by node: every key present is a real Step field, so StrictKeys
	// is silent (this is the half that makes the claim above a test, not a comment).
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("label: nothing to do\nwhen: \"true\"\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if got := StrictKeys(doc.Content[0], ""); len(got) != 0 {
		t.Errorf("StrictKeys reported %+v for a step whose keys are all legal, want none", got)
	}
}

// TestValidateScriptPutsTargetBoundsFirst pins the ordering the legacy face
// depends on: a script that is wrong in the `target:` block AND in a step reports
// the target first, because the old ValidateScript returned before it looked at a
// single step.
func TestValidateScriptPutsTargetBoundsFirst(t *testing.T) {
	diags := ValidateScript(Script{
		Name:   "both wrong",
		Target: &TargetConfig{VFBWidth: 99999},
		Steps:  []Step{{Action: "nope"}},
	})
	if len(diags) != 2 {
		t.Fatalf("got %d diagnostics, want the bounds one and the step one: %+v", len(diags), diags)
	}
	if diags[0].Code != CodeTargetBounds {
		t.Errorf("diagnostics[0] = %q, want %s first", diags[0].Code, CodeTargetBounds)
	}
	if diags[0].ListIndex != -1 || diags[0].LegacyStepIndex() != -1 {
		t.Errorf("a target problem belongs to no step: ListIndex %d, LegacyStepIndex %d", diags[0].ListIndex, diags[0].LegacyStepIndex())
	}
	if got, want := Legacy(diags[0]), "target: vfb_width 99999 is outside 64..7680 px (the virtual display Xvfb allocates up front)"; got != want {
		t.Errorf("Legacy(target) = %q, want %q", got, want)
	}
	if diags[1].LegacyStepIndex() != 0 {
		t.Errorf("the step diagnostic reports %d, want 0", diags[1].LegacyStepIndex())
	}
	// The severity helpers.
	if len(diags.Errors()) != 2 || len(diags.Warnings()) != 0 || len(diags.Infos()) != 0 {
		t.Errorf("Errors/Warnings/Infos = %d/%d/%d, want 2/0/0", len(diags.Errors()), len(diags.Warnings()), len(diags.Infos()))
	}
	if !diags.Has(CodeTargetBounds) || !diags.Has(CodeUnknownAction) || diags.Has(CodeBadEnum) {
		t.Error("Has() disagrees with the list")
	}
}

// TestValidateStepsAcceptsTheInheritedWindowShape keeps the wait_until
// inheritance behaviour, which the listing depends on: the same steps are valid
// only when the script names a window.
func TestValidateStepsAcceptsTheInheritedWindowShape(t *testing.T) {
	inheriting := Step{Action: "wait_until", WaitFor: "window"}
	if diags := ValidateSteps([]Step{inheriting}); !diags.Has(CodeNeedAtLeastOne) {
		t.Errorf("a bare wait_until with no script window must be refused: %+v", diags)
	}
	s := Script{Window: &WindowTarget{Class: "scrcpy"}, Steps: []Step{inheriting}}
	if diags := ValidateScript(s); len(diags) != 0 {
		t.Errorf("the same step inherits the script's window: %+v", diags)
	}
	// …including when it is nested, because hasRunWindow is threaded through.
	nested := Script{Window: &WindowTarget{Class: "scrcpy"}, Steps: []Step{
		{Action: "loop", Count: 2, Steps: []Step{{Action: "wait_until", WaitFor: "window_gone"}}},
	}}
	if diags := ValidateScript(nested); len(diags) != 0 {
		t.Errorf("a nested wait_until inherits too: %+v", diags)
	}
}

// TestValidScriptHasNoDiagnostics is the "nothing to report" case: a real script
// shape, walked clean.
func TestValidScriptHasNoDiagnostics(t *testing.T) {
	diags := ValidateScript(Script{
		Name:   "clean",
		Window: &WindowTarget{Class: "scrcpy"},
		Steps: []Step{
			{Action: "wait_until", WaitFor: "window"},
			{Action: "if_found", Find: "image", Image: "templates/save.png", ScaleRef: 682,
				Steps: []Step{{Action: "click", X: 1, Y: 2, Then: "none"}},
				Else:  []Step{{Action: "log", Message: "missed"}}},
			{Action: "loop", Forever: true, Steps: []Step{{Action: "wait", Duration: "1s"}}},
		},
	})
	if len(diags) != 0 {
		t.Fatalf("a valid script reported %+v", diags)
	}
}

// TestValidateScriptWalksFunctions is plan §9's named acceptance for the
// step-9 extension: a `call` target's body is validated as its own list, with
// the script's window inherited, and the diagnostics are rooted at
// `fn:<name>` so the editor can select the row. The legacy rendering of the
// same finding (and the golden cases that pin it) lives in
// pkg/automation/validation_legacy_golden_test.go.
func TestValidateScriptWalksFunctions(t *testing.T) {
	s := Script{
		Name:   "walked",
		Window: &WindowTarget{Class: "scrcpy"},
		Steps:  []Step{{Action: "call", Target: "worker", Args: map[string]interface{}{"n": 1}}},
		Functions: map[string][]Step{
			"worker": {
				{Action: "log", Message: "fine"},
				{Action: "wait_until", WaitFor: "window"}, // inherits the script's window
				{Action: "loop", Count: 2, Steps: []Step{{Action: "nope"}}},
			},
		},
	}
	diags := ValidateScript(s)
	if len(diags) != 1 {
		t.Fatalf("want exactly the one problem inside the function: %v", diags)
	}
	d := diags[0]
	if d.Code != CodeUnknownAction {
		t.Errorf("code %q", d.Code)
	}
	if d.Ref.String() != "fn:worker.steps[2]/steps[0]" {
		t.Errorf("Ref = %q, want fn:worker.steps[2]/steps[0]", d.Ref.String())
	}
	if d.ListIndex != 0 {
		t.Errorf("ListIndex = %d, want 0 (its index in the loop's own list)", d.ListIndex)
	}
	if d.LegacyStepIndex() != 2 {
		t.Errorf("LegacyStepIndex = %d, want 2 (the function list's own top-level index)", d.LegacyStepIndex())
	}
	if got := Legacy(d); got != "in fn:worker steps: step 2: in loop steps: step 0: unknown action: nope (see GET /automation/actions)" {
		t.Errorf("Legacy() = %q", got)
	}
	if !strings.Contains(d.Context[0], "loop steps") {
		t.Errorf("Context = %v", d.Context)
	}

	// A body with nothing wrong adds nothing, and an EMPTY table is not an
	// error (a script may declare functions and never call them; the engine
	// refuses a call to a missing one, not the reverse).
	s.Functions["worker"] = []Step{{Action: "log", Message: "fine"}}
	if diags := ValidateScript(s); len(diags) != 0 {
		t.Errorf("a valid body must stay valid: %v", diags)
	}
	s.Functions = map[string][]Step{"unused": {}}
	if diags := ValidateScript(s); len(diags) != 0 {
		t.Errorf("an empty function body is the call's problem, not validation's: %v", diags)
	}
}
