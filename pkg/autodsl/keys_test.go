package autodsl

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// keys_test.go builds its own `yaml.Node`s with yaml.Unmarshal, exactly as plan
// §9.1 asks: strictKeys takes a NODE, not a Source, so it is testable before
// step 8b's source.go exists (and stays testable on its own afterwards).

func stepNode(t *testing.T, body string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("fixture %q does not parse: %v", body, err)
	}
	if len(doc.Content) == 0 {
		t.Fatalf("fixture %q produced no content", body)
	}
	return doc.Content[0]
}

func find(diags Diagnostics, code string) (Diagnostic, bool) {
	for _, d := range diags {
		if d.Code == code {
			return d, true
		}
	}
	return Diagnostic{}, false
}

// TestTypoIsReportedWithSuggestion is plan §10 F1: `similarty: 0.8` is dropped by
// the decoder today, so the run happens at the 0.90 default and says nothing.
// unknown_key is an ERROR (the intent is lost), and the suggestion is what makes
// it a fix rather than a puzzle.
func TestTypoIsReportedWithSuggestion(t *testing.T) {
	diags := StrictKeys(stepNode(t, "action: find_image\nimage: x.png\nsimilarty: 0.8\n"), "find_image")
	d, ok := find(diags, CodeUnknownKey)
	if !ok {
		t.Fatalf("a dropped key was not reported: %+v", diags)
	}
	if d.Severity != SeverityError {
		t.Errorf("severity = %v, want error (the key is dropped, not merely unused)", d.Severity)
	}
	if d.Field != "similarty" || d.Path != "similarty" {
		t.Errorf("Field/Path = %q/%q, want the key name", d.Field, d.Path)
	}
	if !strings.Contains(d.Hint, `"similarity"`) {
		t.Errorf("Hint = %q, want the closest Step field name", d.Hint)
	}
	if d.Line != 3 {
		t.Errorf("Line = %d, want 3 (the key node's own line)", d.Line)
	}
	if d.Column != 1 {
		t.Errorf("Column = %d, want 1", d.Column)
	}
	// One diagnostic for the typo, and no ignored_field noise beside it.
	if len(diags) != 1 {
		t.Errorf("%d diagnostics, want just the unknown key: %+v", len(diags), diags)
	}
}

// TestKeyWithNoNearMatchSaysSo: `output` on a `click` is a real Step field (so
// not unknown), and a far-away typo like `outpu` still gets the closest name —
// while a key nothing resembles gets the plain message.
func TestKeyWithNoNearMatchSaysSo(t *testing.T) {
	diags := StrictKeys(stepNode(t, "action: click\nxqwer: 3\n"), "click")
	d, ok := find(diags, CodeUnknownKey)
	if !ok {
		t.Fatalf("xqwer was not reported: %+v", diags)
	}
	if strings.Contains(d.Hint, "did you mean") {
		t.Errorf("Hint = %q, want no suggestion for a key that is 5 edits from every field", d.Hint)
	}
}

// TestKnownAliasIsNotReported is the plan's row: `confidence`/`similarity` are
// both documented, so neither is unknown_key and neither is ignored_field on an
// action that reads it — but setting BOTH is an alias_conflict that names the
// winner, per Step.MatchThreshold.
func TestKnownAliasIsNotReported(t *testing.T) {
	// One alias alone: nothing to say.
	for _, body := range []string{
		"action: find_image\nimage: x.png\nconfidence: 0.8\n",
		"action: find_image\nimage: x.png\nsimilarity: 0.8\n",
		// wait_until documents `similarity` in its own field list (the Phase A
		// audit); the keys note from the previous hand-off says it must NOT become
		// an ignored_field warning.
		"action: wait_until\nwait_for: image\ntarget: x.png\nsimilarity: 0.75\n",
	} {
		if diags := StrictKeys(stepNode(t, body), actionOf(body)); len(diags) != 0 {
			t.Errorf("a documented alias was reported: %+v (%q)", diags, body)
		}
	}

	diags := StrictKeys(stepNode(t, "action: find_image\nimage: x.png\nconfidence: 0.9\nsimilarity: 0.8\n"), "find_image")
	d, ok := find(diags, CodeAliasConflict)
	if !ok {
		t.Fatalf("both aliases set and nothing said: %+v", diags)
	}
	if d.Severity != SeverityWarning {
		t.Errorf("severity = %v, want warning (the step still runs, at one of the two thresholds)", d.Severity)
	}
	if !strings.Contains(d.Message, "`confidence`") || !strings.Contains(d.Hint, "delete `similarity`") {
		t.Errorf("Message/Hint = %q / %q, must name the winner the engine reads", d.Message, d.Hint)
	}
	// The position is the line to edit: `similarity` (line 4 here).
	if d.Field != "similarity" || d.Line != 4 {
		t.Errorf("Field/Line = %q/%d, want similarity/4", d.Field, d.Line)
	}

	// confidence: 0 does not win — MatchThreshold falls through to similarity, and
	// the diagnostic must name THAT one.
	zeroFirst := StrictKeys(stepNode(t, "action: find_image\nimage: x.png\nconfidence: 0\nsimilarity: 0.8\n"), "find_image")
	d, ok = find(zeroFirst, CodeAliasConflict)
	if !ok {
		t.Fatalf("both aliases set and nothing said: %+v", zeroFirst)
	}
	if d.Field != "confidence" || !strings.Contains(d.Message, "`similarity` wins") {
		t.Errorf("Field/Message = %q / %q, want the zero `confidence` to be the loser", d.Field, d.Message)
	}
}

// TestRegionOnIfFoundIsNotIgnored is the P3 regression (plan §2 P3, §10 F30): a
// field the engine reads but the catalog forgot would be invisible in the editor
// AND warned about as ignored. The ast audit keeps the lists truthful, so
// strictKeys may trust them — and this pins the one field that made the noise.
func TestRegionOnIfFoundIsNotIgnored(t *testing.T) {
	for _, body := range []string{
		"action: if_found\nfind: image\nimage: x.png\nregion: 0,0,100,100\n",
		"action: if_found\nfind: text\ntext: hi\nlanguage: eng\nmodel: best\noutput: /tmp/o.png\n",
		"action: if_window\nwindow:\n  class: firefox\ntimeout: 3s\n",
		"action: log\nmessage: hello\n",
		"action: find_text\ntext: hi\nbutton: left\noffset_x: 2\noffset_y: 2\n",
		"action: ocr\ntext: hi\nbutton: left\noffset_x: 2\noffset_y: 2\ntarget: x.png\n",
		"action: run\ncommand: true\noutput: out\n",
		"action: wait_until\nwait_for: image\nimage: x.png\ntarget: y.png\nsimilarity: 0.8\nregion: TL\n",
	} {
		if diags := StrictKeys(stepNode(t, body), actionOf(body)); len(diags) != 0 {
			t.Errorf("documented-but-easily-missed field reported on %q: %+v", actionOf(body), diags)
		}
	}
}

// TestIgnoredFieldNamesWhereItWouldWork: `clicks` is a real Step field that only
// `click` documents, so on a `type` step it is a warning that says where it does
// count.
func TestIgnoredFieldNamesWhereItWouldWork(t *testing.T) {
	diags := StrictKeys(stepNode(t, "action: type\ntext: hi\nclicks: 2\n"), "type")
	d, ok := find(diags, CodeIgnoredField)
	if !ok {
		t.Fatalf("a field the action never reads was not reported: %+v", diags)
	}
	if d.Severity != SeverityWarning {
		t.Errorf("severity = %v, want warning (the decoder keeps it; the engine ignores it)", d.Severity)
	}
	if d.Field != "clicks" {
		t.Errorf("Field = %q, want clicks", d.Field)
	}
	if !strings.Contains(d.Hint, "click") {
		t.Errorf("Hint = %q, want the actions that do read the field", d.Hint)
	}
	if len(diags) != 1 {
		t.Errorf("%d diagnostics, want one: %+v", len(diags), diags)
	}
}

// TestUndocumentedActionSuppressesOnlyTheFieldRule: with no catalog entry there is
// nothing to compare a field against, but a key that is not a Step field at all
// is wrong whatever the action turns out to be.
func TestUndocumentedActionSuppressesOnlyTheFieldRule(t *testing.T) {
	diags := StrictKeys(stepNode(t, "action: nope\nclicks: 2\nnot_a_field: 1\n"), "nope")
	if _, ok := find(diags, CodeIgnoredField); ok {
		t.Errorf("ignored_field was reported against an action with no field list: %+v", diags)
	}
	if _, ok := find(diags, CodeUnknownKey); !ok {
		t.Errorf("the unknown key went unreported on an unknown action: %+v", diags)
	}
}

// TestNonMappingNodeIsSilent: a step that is not a mapping (a bare scalar, an
// alias, a sequence) has no keys to check. Its shape is the decoder's problem to
// name (plan §10 F31, F7), and `strictKeys` must not pile a second finding on it.
func TestNonMappingNodeIsSilent(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("- action: click\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if diags := StrictKeys(doc.Content[0], "click"); len(diags) != 0 {
		t.Errorf("a sequence node produced %+v, want none", diags)
	}
	// The document node (the caller's mistake, not the script's) is equally silent.
	if diags := StrictKeys(&doc, "click"); len(diags) != 0 {
		t.Errorf("a document node produced %+v, want none", diags)
	}
	if diags := StrictKeys(nil, "click"); len(diags) != 0 {
		t.Errorf("a nil node produced %+v, want none", diags)
	}
}

// TestFlowStyleMappingIsChecked: `{action: click, similarty: 0.9}` is the same
// mapping to yaml.v3, so the flow style changes nothing but the line numbers it
// reports.
func TestFlowStyleMappingIsChecked(t *testing.T) {
	diags := StrictKeys(stepNode(t, "{action: click, similarty: 0.9}\n"), "click")
	d, ok := find(diags, CodeUnknownKey)
	if !ok {
		t.Fatalf("a flow-style step's typo was missed: %+v", diags)
	}
	if d.Line != 1 || d.Column <= 0 {
		t.Errorf("Line/Column = %d/%d, want the node's real position", d.Line, d.Column)
	}
}

func actionOf(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if k := strings.TrimSpace(line); strings.HasPrefix(k, "action:") {
			return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(k, "action:")))
		}
	}
	return ""
}
