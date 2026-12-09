package autodsl

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// script_fields_test.go covers the step-20 kernel door: SetScriptField /
// ClearScriptField / ScriptNode, the script-level twins of SetField /
// ClearField / FieldNode. The promises are the step-level ones — comments and
// key order survive (plan F2), a dotted parent is created/emptied with the
// same rules (K4 promote, empty-cleanup) — and the refusals are the safety
// the meta pane leans on (non-mapping parent, orphan guards).

const scriptLevelFixture = `# the script header comment — F2 says it must survive every edit
name: keepme # written beside the key
# the comment ABOVE window (a head comment of the key, measured)
window:
  title: one # keep me
target:
  type: x11
steps:
  - action: log
    message: hi
`

// TestSetScriptFieldKeepsCommentsAndOrder: a script-level write replaces in
// place, keeps every comment that was not about the replaced value, never
// reorders the root keys, and creates dotted children inside the right
// parent — the same contract the step path is pinned to.
func TestSetScriptFieldKeepsCommentsAndOrder(t *testing.T) {
	s, _, err := Parse([]byte(scriptLevelFixture))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	before, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if err := s.SetScriptField("name", strNode("renamed")); err != nil {
		t.Fatalf("SetScriptField(name): %v", err)
	}
	if err := s.SetScriptField("window.class", strNode("term")); err != nil {
		t.Fatalf("SetScriptField(window.class): %v", err)
	}
	if err := s.SetScriptField("target.vfb_width", intNode(1280)); err != nil {
		t.Fatalf("SetScriptField(target.vfb_width): %v", err)
	}
	after, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode after: %v", err)
	}
	out := string(after)
	for _, want := range []string{
		"# the script header comment",
		"# the comment ABOVE window",
		"# keep me",
		"name: renamed",
		"class: term",
		"vfb_width: 1280",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the encode lost %q:\n%s", want, out)
		}
	}
	// The line comment that was beside the old value CARRIES to the new node
	// (setFlat's comment hand-over, the same rule the step path follows), the
	// head comment of the root is untouched, and the key ORDER is the
	// fixture's: name < window < target < steps, exactly once each.
	lines := strings.Split(out, "\n")
	at := func(prefix string) int {
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), prefix) {
				return i
			}
		}
		t.Fatalf("no line starts with %q:\n%s", prefix, out)
		return -1
	}
	if !(at("name:") < at("window:") && at("window:") < at("target:") && at("target:") < at("steps:")) {
		t.Errorf("root keys were reordered:\n%s", out)
	}
	// Exactly one line CHANGED value plus the two appended children: the
	// diff discipline of TestSetFieldNeverReordersKeys at script level.
	if n := changedLineCount(before, after); n > 4 {
		t.Errorf("%d lines changed, want at most 4 (one replaced, one comment, two appended):\n%s", n, diffLines(before, after))
	}
	// The file still decodes, and through the typed path too.
	sc, diags, err := Check(after, "", LintOptions{})
	if err != nil {
		t.Fatalf("Check after edits: %v", err)
	}
	if len(diags.Errors()) > 0 {
		t.Fatalf("the edited document has errors: %v", diags.Errors())
	}
	if sc.Name != "renamed" || sc.Window == nil || sc.Window.Class != "term" ||
		sc.Target == nil || sc.Target.VFBWidth != 1280 {
		t.Errorf("the decode disagrees with the edits: %+v %+v %+v", sc.Name, sc.Window, sc.Target)
	}
}

// TestTargetSubfieldEmptyCleanup: clearing the LAST target.* sub-key removes
// `target:` itself — an empty mapping would decode into a zero-value target
// and clutter every diff (the same rule clearDotted enforces for window).
func TestTargetSubfieldEmptyCleanup(t *testing.T) {
	src := `name: cleanup
target:
  type: vnc
steps:
  - action: log
    message: hi
`
	s, _, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if n := s.ScriptNode("target"); n == nil || n.Kind != yaml.MappingNode {
		t.Fatalf("ScriptNode(target) = %+v, want a mapping", n)
	}
	if v := s.ScriptNode("target.type"); v == nil || v.Value != "vnc" {
		t.Fatalf("ScriptNode(target.type) = %+v, want vnc", v)
	}
	if err := s.ClearScriptField("target.type"); err != nil {
		t.Fatalf("ClearScriptField(target.type): %v", err)
	}
	out, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if strings.Contains(string(out), "target:") {
		t.Errorf("the emptied target: block was not cleaned up:\n%s", out)
	}
	if s.ScriptNode("target") != nil {
		t.Error("ScriptNode(target) still resolves after the cleanup")
	}
	// Clearing an absent key is an error (a double-undo cannot pass).
	if err := s.ClearScriptField("target.type"); err == nil {
		t.Error("ClearScriptField of an absent key returned nil")
	}
}

// TestScriptFieldRefusesNonMappingParent: `window: localwindow` (a scalar the
// author meant differently) must never be destroyed by writing window.title —
// the write is refused and the bytes stand unchanged (the K4 rule at script
// level). A NULL parent, the `target:`-with-only-a-comment shape, IS promoted.
func TestScriptFieldRefusesNonMappingParent(t *testing.T) {
	src := `name: refusal
window: notamapping
target: # null today, a block after the next write (K4)
steps:
  - action: log
    message: hi
`
	s, _, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	before, _ := s.Encode()
	if err := s.SetScriptField("window.title", strNode("x")); err == nil {
		t.Fatal("writing into a scalar parent was accepted")
	} else if !strings.Contains(err.Error(), "not a mapping") {
		t.Errorf("the refusal does not name the reason: %v", err)
	}
	after, _ := s.Encode()
	if string(before) != string(after) {
		t.Errorf("the refused write still changed the bytes:\n%s", after)
	}
	// The null parent promotes and keeps its comment (the same K4 rule the
	// step-level dotted path follows).
	if err := s.SetScriptField("target.type", strNode("vnc")); err != nil {
		t.Fatalf("SetScriptField(target.type) on a null parent: %v", err)
	}
	out, _ := s.Encode()
	if !strings.Contains(string(out), "type: vnc") {
		t.Errorf("the promoted target did not take the child:\n%s", out)
	}
	if !strings.Contains(string(out), "a block after the next write") {
		t.Errorf("the promotion lost the target key's comment:\n%s", out)
	}
	sc, _, err := Check(out, "", LintOptions{})
	if err != nil || sc.Target == nil || sc.Target.Type != "vnc" {
		t.Fatalf("the promoted block does not decode: %v %+v", err, sc.Target)
	}
}

// TestSetScriptFieldRefusesMergedKey keeps the K3 boundary at script level:
// a root that merges a base document owns its keys through the anchor, and
// the script-level write must refuse the same way SetField does.
func TestSetScriptFieldRefusesMergedKey(t *testing.T) {
	src := `base: &base
  name: from-anchor
<<: *base
steps:
  - action: log
    message: hi
`
	s, _, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := s.SetScriptField("name", strNode("mine")); err == nil {
		t.Fatal("a merged key was written at script level")
	}
}

// changedLines counts lines present in a but not in b (line-set difference,
// the coarse version the reorder tests can use without a diff library).
func changedLineCount(a, b []byte) int {
	as := strings.Split(string(a), "\n")
	bs := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		bs[l] = true
	}
	n := 0
	for _, l := range as {
		if !bs[l] {
			n++
		}
	}
	return n
}

func diffLines(a, b []byte) string {
	var sb strings.Builder
	as := strings.Split(string(a), "\n")
	bs := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		bs[l] = true
	}
	for _, l := range as {
		if !bs[l] {
			sb.WriteString("- " + l + "\n")
		}
	}
	for _, l := range strings.Split(string(b), "\n") {
		if !containsLine(as, l) {
			sb.WriteString("+ " + l + "\n")
		}
	}
	return sb.String()
}

func containsLine(ls []string, want string) bool {
	for _, l := range ls {
		if l == want {
			return true
		}
	}
	return false
}
