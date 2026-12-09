package autodsl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestDiagnosticCodesAreUsed is the plan's anti-drift gate for the code list: a
// constant nothing emits is a lie about what the tool can report, and an emitted
// string with no constant is a code a consumer can never name. Both directions
// fail, and the corpus below is the evidence — every declared code must come out
// of a real rule, not out of the test.
//
// K10(b): "declared" is derived from diag.go's allCodes — the single source
// next to the constants. The old test kept its own literal list behind a
// `len(...) != 8` guard, so the four kernel codes (multi_document,
// alias_step_readonly, duplicate_key, type_error) and the later
// undecodable_step could never be covered without editing two places that
// actively resisted it.
func TestDiagnosticCodesAreUsed(t *testing.T) {
	declared := map[string]bool{}
	for _, code := range allCodes {
		if code == "" {
			t.Fatal("allCodes holds an empty code (a constant lost its value?)")
		}
		if declared[code] {
			t.Errorf("allCodes lists %q twice", code)
		}
		declared[code] = true
		// snake_case, with ONE documented exception: `uninterpolable` is a
		// single word, named that way in plan section 8's diag.go row and in
		// F16, and the GUI matches on the string. Everything else is two words.
		if !strings.Contains(code, "_") && code != CodeUninterpolable {
			t.Errorf("code %q is not snake_case", code)
		}
	}

	emitted := map[string]bool{}
	for _, d := range diagnosticCorpus(t) {
		if !declared[d.Code] && pendingCodes[d.Code] == "" {
			t.Errorf("rule emitted code %q (%s), which diag.go does not declare", d.Code, d.Message)
		}
		emitted[d.Code] = true
	}
	for code := range declared {
		if !emitted[code] {
			t.Errorf("code %q is declared but no rule emitted it", code)
		}
	}
	// pendingCodes is the honest version of "declared but unreachable": the
	// rule is written, the field it reads is not. A pending code that FIREs is a
	// rule that became live, so the entry must be moved into allCodes — the
	// failure message says exactly that (plan step 11 owns the day this trips).
	for code, why := range pendingCodes {
		if declared[code] {
			t.Errorf("code %q is in pendingCodes (%s) AND in allCodes; it can no longer be both", code, why)
		}
		if emitted[code] {
			t.Errorf("code %q is pending (%s) but a rule emitted it: the field landed — move the constant into allCodes and delete it from pendingCodes", code, why)
		}
	}
}

// diagnosticCorpus runs one real rule per declared code and returns everything
// they produced. The validate/keys codes come out of ValidateSteps/
// ValidateScript/StrictKeys; the KERNEL codes (K10b) come out of Parse, Decode,
// Rows and the write-path error values — never out of a literal here.
func diagnosticCorpus(t *testing.T) Diagnostics {
	t.Helper()
	var all Diagnostics

	all = append(all, ValidateSteps([]Step{{Action: "definitely_not_an_action"}})...)
	all = append(all, ValidateSteps([]Step{{Action: "type"}})...)
	all = append(all, ValidateSteps([]Step{{Action: "ocr"}})...)
	all = append(all, ValidateSteps([]Step{{Action: "scroll", Direction: "sideways"}})...)
	all = append(all, ValidateScript(Script{
		Target: &TargetConfig{VFBWidth: 99999},
		Steps:  []Step{{Action: "log", Message: "x"}},
	})...)

	for _, body := range []string{
		"action: find_image\nimage: x.png\nsimilarty: 0.8\n",                   // unknown_key
		"action: type\ntext: hi\nclicks: 2\n",                                  // ignored_field
		"action: find_image\nimage: x.png\nconfidence: 0.9\nsimilarity: 0.8\n", // alias_conflict
	} {
		all = append(all, mustStepKeys(t, body)...)
	}

	// --- the kernel codes (source.go), driven through the real entry points ---

	// multi_document: Parse refuses a two-document stream and returns the
	// finding in its Diagnostics even though it returns an error.
	two := append(append([]byte{}, fixture(t, "commented_script.yaml")...),
		[]byte("---\nname: Second\nsteps:\n  - action: log\n")...)
	_, diags, err := Parse(two)
	if err == nil {
		t.Error("corpus: a two-document stream parsed; multi_document would go unreported")
	}
	all = append(all, diags...)

	// duplicate_key (Decode's node walk) and undecodable_step (Rows: the step
	// the decoder dropped): one script, two kernel findings. `count:
	// notanumber` adds type_error — the PARTIAL decode the editor must show.
	bad, _, err := Parse([]byte("name: x\nsteps:\n  - action: loop\n    count: notanumber\n    message: a\n    message: b\n"))
	if err != nil {
		t.Fatalf("corpus: kernel fixture does not parse: %v", err)
	}
	script, dd := bad.Decode()
	all = append(all, dd...)
	_, rd := bad.Rows(script)
	all = append(all, rd...)

	// --- the lint codes (lint.go, plan step 9): one script that trips them all ---
	all = append(all, lintCorpus(t)...)

	// alias_step_readonly: the kernel reports the F7 refusal through the
	// WRITE PATH's error value, whose prefix is the code. Take it from the
	// real message, not from a literal — rename the emitter's code and the
	// test goes red on both directions (undeclared emission + never emitted).
	aliasSrc, err := os.ReadFile(filepath.Join("testdata", "alias_script.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	as := mustParseSrc(t, aliasSrc)
	if _, err := as.StepNode(mustRef(t, "steps[1]")); err != nil {
		if code, _, cut := strings.Cut(err.Error(), ":"); cut && knownCode(code) {
			all = append(all, Diagnostic{Code: code, Message: err.Error()})
		} else {
			t.Errorf("the alias refusal %q does not name a declared code", err)
		}
	} else {
		t.Error("corpus: StepNode on an alias step passed; alias_step_readonly would go unreported")
	}
	return all
}

// knownCode reports whether s is one of diag.go's declared codes.
func knownCode(s string) bool {
	for _, c := range allCodes {
		if c == s {
			return true
		}
	}
	return false
}

func mustStepKeys(t *testing.T, body string) Diagnostics {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("fixture %q does not parse: %v", body, err)
	}
	if len(doc.Content) == 0 {
		t.Fatalf("fixture %q produced no node", body)
	}
	return StrictKeys(doc.Content[0], actionNameOf(t, doc.Content[0]))
}

// actionNameOf reads the `action:` scalar out of a step mapping — the same thing
// Source.Decode will do in step 8b.
func actionNameOf(t *testing.T, node *yaml.Node) string {
	t.Helper()
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == "action" {
			return strings.ToLower(node.Content[i+1].Value)
		}
	}
	return ""
}

// lintCorpus drives every declared lint code through Lint once, so
// TestDiagnosticCodesAreUsed covers the step-9 rules the same way it covers the
// validation and kernel ones: from a real rule, never from a literal. A code
// whose rule stops firing fails here, and a code added without a rule fails
// too. (The two step-11 codes are in pendingCodes, not here: their field does
// not exist yet, so no rule can fire — see diag.go.)
func lintCorpus(t *testing.T) Diagnostics {
	t.Helper()
	base := imageDir(t, 20, 8) // a real crop, small enough for scale_too_small
	s := Script{
		Name:   "corpus",
		Target: &TargetConfig{Type: "banana"},
		Steps: []Step{
			// missing_image, scale_no_ref, scale_out_of_band, scale_too_small,
			// bad_region, uninterpolable (via `button`), unresolved_template.
			{Action: "find_image", Image: "templates/gone.png", Region: "nonsense", Button: "${b}"},
			{Action: "find_image", Image: "templates/${m}.png", Region: "${r}"},
			// bad_duration, bad_coord, x11_only (the target is banana → unknown,
			// so a second script below carries the real x11_only case).
			{Action: "wait", Duration: "100"},
			{Action: "click", X: "left", Y: 2},
			{Action: "find_image", Image: "templates/crop.png", ScaleRef: 68},
			{Action: "find_image", Image: "templates/crop.png", ScaleRef: 682},
			// empty_branch, no_terminator, duplicate_label, dangling_goto.
			{Action: "loop", Forever: true, Steps: []Step{
				{Action: "log", Label: "twice", Message: "a"},
				{Action: "log", Label: "twice", Message: "b"},
				{Action: "if_found", Find: "image", Image: "templates/gone.png"},
				{Action: "goto", Target: "never_written"},
			}},
			// disabled_step, goto_into_disabled (plan step 11, §5-D4): a step
			// that says `enabled: false`, and a goto whose label resolves to it.
			{Action: "log", Label: "off_ramp", Message: "m", Enabled: boolPtr(false)},
			{Action: "goto", Target: "off_ramp"},
		},
	}
	diags := Lint(s, base, LintOptions{ResolveImages: true, CaptureWidth: 372})
	// x11_only needs a backend that is known and has no X windows.
	x := Script{Name: "x", Target: &TargetConfig{Type: "adb"}, Steps: []Step{
		{Action: "window", Mode: "activate", Window: &WindowTarget{Class: "c"}},
	}}
	return append(diags, Lint(x, base, LintOptions{})...)
}
