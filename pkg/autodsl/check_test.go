package autodsl

import (
	"strings"
	"testing"
)

// check_test.go covers the one call the editor makes: Parse + Rows + Decode +
// ValidateScript (+ StrictKeys, which Decode emits) + Lint, merged in the
// documented order.

func TestCheckOrdersGroupsAndKeepsThePartialScript(t *testing.T) {
	dir := imageDir(t, 112, 20)
	src := []byte(`name: mixed
steps:
  - action: find_image
    image: templates/missing.png
    region: nonsense
  - action: loop
    count: notanumber
  - action: definitely_not_an_action
`)
	script, diags, err := Check(src, dir, LintOptions{ResolveImages: true, CaptureWidth: 372, FileName: "mixed.yaml"})
	if err != nil {
		t.Fatalf("Check must not treat a decode problem as fatal: %v", err)
	}
	// F31: the partial Script survives a type_error.
	if len(script.Steps) != 3 {
		t.Fatalf("the decoder kept %d steps, want the three it could read: %+v", len(script.Steps), script.Steps)
	}
	if script.Steps[1].Action != "loop" {
		t.Fatalf("the partial decode lost the wrong step: %+v", script.Steps[1])
	}
	if script.Name != "mixed" {
		t.Errorf("Name = %q", script.Name)
	}
	if !diags.Has(CodeTypeError) {
		t.Fatalf("count: notanumber must be a type_error: %v", diags)
	}
	for _, code := range []string{CodeMissingImage, CodeBadRegion, CodeScaleNoRef, CodeEmptyBranch} {
		if !diags.Has(code) {
			t.Fatalf("the lint rule %s must run over the partial script: %v", code, diags)
		}
	}

	// The documented order: decode findings (by line) before validation before
	// lint. The type_error is on line 8; the lint's region/missing-image
	// findings are on steps[0] (lines 3-5), and they come AFTER it.
	kind := func(code string) int {
		for i, d := range diags {
			if d.Code == code {
				return i
			}
		}
		t.Fatalf("no %q in %v", code, diags)
		return -1
	}
	if kind(CodeTypeError) > kind(CodeBadRegion) {
		t.Errorf("decode findings must precede the lint: %v", diags)
	}
	// steps[2] names no action: a validation finding, and validation sits
	// between the decode group and the lint.
	if !diags.Has(CodeUnknownAction) {
		t.Fatalf("validate.go must run too: %v", diags)
	}
	if kind(CodeTypeError) > kind(CodeUnknownAction) {
		t.Errorf("validation comes after the decode group: %v", diags)
	}
	if kind(CodeUnknownAction) > kind(CodeBadRegion) {
		t.Errorf("lint comes last: %v", diags)
	}
	// Every lint finding carries the file label and a line of the INPUT bytes.
	for _, d := range diags {
		if d.Severity == SeverityInfo && d.Code == CodeScaleNoRef {
			if !strings.HasPrefix(d.Path, "mixed.yaml:") {
				t.Errorf("Path %q lacks the file label", d.Path)
			}
			if d.Line == 0 {
				t.Errorf("a Check finding carries a line from the bytes given: %+v", d)
			}
		}
	}
}

// A `type_error` is PARTIAL: Check returns the half-decoded Script and the
// diagnostics, and does not report a fatal error. Only a Parse failure does.
func TestCheckTypeErrorIsNotFatal(t *testing.T) {
	_, diags, err := Check([]byte("name: x\nsteps:\n  - action: loop\n    count: many\n"), "", LintOptions{})
	if err != nil {
		t.Fatalf("err = %v, want nil (the decode is partial, not fatal)", err)
	}
	if !hasCode(diags, CodeTypeError) {
		t.Fatalf("no type_error: %v", diags)
	}
	// And a genuinely fatal document: no Script, no half-written promise.
	if s, diags2, err := Check([]byte("steps:\n  - action: log\n---\nname: second\nsteps:\n  - action: log\n"), "", LintOptions{}); err == nil {
		t.Error("a two-document stream must be fatal")
	} else if len(s.Steps) != 0 {
		t.Error("a fatal Check returns no Script")
	} else if !hasCode(diags2, CodeMultiDocument) {
		t.Errorf("the fatal case still returns its diagnostic: %v", diags2)
	}
}

func hasCode(ds Diagnostics, code string) bool {
	for _, d := range ds {
		if d.Code == code {
			return true
		}
	}
	return false
}

// A step the decoder dropped (a duplicate key) is reported once, by Rows, and
// the lint does not add findings for a Ref the editor cannot address (K2).
func TestCheckRowsIsTheRowSource(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: log\n    message: a\n    message: b\n  - action: loop\n    forever: true\n    steps: []\n")
	_, diags, err := Check(src, "", LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(diags, CodeDuplicateKey) {
		t.Fatalf("the duplicate key must be reported: %v", diags)
	}
	if !hasCode(diags, CodeUndecodableStep) {
		t.Fatalf("Rows must name the row the decoder dropped: %v", diags)
	}
	// The dropped step (steps[0]) is NOT linted; its sibling is.
	for _, d := range diags {
		if strings.HasPrefix(d.Path, "steps[0]") && d.Code != CodeUndecodableStep && d.Code != CodeDuplicateKey && d.Line != 0 {
			// A positioned duplicate_key on steps[0] is legitimate (the node
			// exists); a LINT finding on it is not.
			switch d.Code {
			case CodeEmptyBranch, CodeNoTerminator, CodeMissingImage, CodeBadRegion, CodeScaleNoRef, CodeUninterpolable:
				t.Errorf("the lint spoke about a row the editor cannot address: %+v", d)
			}
		}
	}
	if !hasCode(diags, CodeEmptyBranch) {
		t.Errorf("steps[1] (loop, steps: []) should still be linted: %v", diags)
	}
}

// `scale_ref: "${w}"` is the canonical F16 case: the int field cannot hold it,
// so the decoded Script shows ScaleRef 0 and the plain Lint path would report
// a missing reference. Check sees the node and names the real problem.
func TestCheckScaleRefPlaceholder(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: find_image\n    image: templates/crop.png\n    scale_ref: \"${w}\"\n")
	_, diags, err := Check(src, imageDir(t, 112, 20), LintOptions{ResolveImages: true})
	if err != nil {
		t.Fatal(err)
	}
	hits := fireOf(diags, CodeUninterpolable)
	if len(hits) != 1 || hits[0].Field != "scale_ref" {
		t.Fatalf("want uninterpolable on scale_ref: %v", diags)
	}
	if hits[0].Severity != SeverityError {
		t.Errorf("severity %s, want error", hits[0].Severity)
	}
	if hits[0].Line == 0 {
		t.Errorf("the node pass knows the line: %+v", hits[0])
	}
	if got := fireOf(diags, CodeScaleNoRef); len(got) != 0 {
		t.Errorf("scale_no_ref would blame the author for a placeholder: %v", got)
	}
}

// TestCheckLinesDescribeTheBytesGiven pins the documented line contract: the
// numbers Check returns are lines of the bytes it was handed, and after an
// edit the caller re-runs Check on the new bytes.
func TestCheckLinesDescribeTheBytesGiven(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: log\n    message: ok\n  - action: find_image\n    image: nope.png\n")
	_, diags, err := Check(src, "", LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hits := fireOf(diags, CodeMissingImage)
	if len(hits) != 1 || hits[0].Line != 6 {
		t.Fatalf("the image path is on line 6: %+v", hits)
	}
	// Edit it, re-check the NEW bytes: the line moves with the text.
	doc, _, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.SetField(mustRefString(t, "steps[1]"), "image", strNode("still-nope.png")); err != nil {
		t.Fatal(err)
	}
	out, err := doc.Encode()
	if err != nil {
		t.Fatal(err)
	}
	_, diags2, err := Check(out, "", LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hits2 := fireOf(diags2, CodeMissingImage)
	if len(hits2) != 1 {
		t.Fatalf("re-check found nothing: %v", diags2)
	}
	if want := lineOfText(t, string(out), "still-nope.png"); hits2[0].Line != want {
		t.Errorf("after the edit: line %d, want %d (the bytes re-checked: %q)", hits2[0].Line, want, out)
	}
}

// lineOfText is the test's own idea of "which line", so it cannot agree with a
// buggy LineOf by construction.
func lineOfText(t *testing.T, text, needle string) int {
	t.Helper()
	for i, l := range strings.Split(text, "\n") {
		if strings.Contains(l, needle) {
			return i + 1
		}
	}
	t.Fatalf("%q is not in the text", needle)
	return 0
}

func TestInterpolableIsACopyAndComplete(t *testing.T) {
	a := Interpolable()
	if !a["text"] || a["scale_ref"] {
		t.Fatalf("the set is wrong: %v", a)
	}
	a["text"] = false // a caller must not be able to edit the module's belief
	b := Interpolable()
	if !b["text"] {
		t.Error("Interpolable returned the internal map, not a copy")
	}
	// The 21 names plan §8 interp.go lists (the authoritative cross-check
	// against eval.go is TestInterpolableMatchesEval in pkg/automation).
	want := []string{
		"text", "keys", "duration", "image", "timeout", "target", "command",
		"message", "title", "output", "region", "language", "model", "when",
		"color", "window.title", "window.class", "x", "y", "x2", "y2",
	}
	if len(b) != len(want) {
		t.Errorf("Interpolable has %d names, want %d: %v", len(b), len(want), b)
	}
	for _, n := range want {
		if !b[n] {
			t.Errorf("missing %q", n)
		}
	}
}

// TestCheckRemapsValidationRefsOntoRows is review K2 seen from validation: the
// duplicate key removes steps[0] from Script.Steps, so ValidateScript names the
// bad action "steps[0]" while Rows — the rows the editor renders — numbers it
// steps[1]. Check must report the ROW, not the decoded position.
func TestCheckRemapsValidationRefsOntoRows(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: log\n    message: a\n    message: b\n  - action: definitely_not_an_action\n")
	_, diags, err := Check(src, "", LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hits := fireOf(diags, CodeUnknownAction)
	if len(hits) != 1 {
		t.Fatalf("want one unknown_action: %v", diags)
	}
	if hits[0].Ref.String() != "steps[1]" {
		t.Errorf("Ref = %q, want steps[1] (Rows' number for the row, not the decoded list's 0)", hits[0].Ref.String())
	}
	if hits[0].ListIndex != 1 {
		t.Errorf("ListIndex = %d, want 1", hits[0].ListIndex)
	}
	if hits[0].Line != 6 {
		t.Errorf("Line = %d, want 6 (the line the remapped Ref resolves to)", hits[0].Line)
	}
	if hits[0].Path != "steps[1].action" {
		t.Errorf("Path = %q", hits[0].Path)
	}
	// And the row Rows lost is still reported, once, as itself.
	if !hasCode(diags, CodeUndecodableStep) {
		t.Errorf("the dropped row must still be named: %v", diags)
	}
}
