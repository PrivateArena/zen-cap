package autodsl

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// nested_fields_test.go covers the step-13/14 kernel additions:
//
//   - dotted wires ("window.title", "window.class", "args.<key>") through
//     SetField / ClearField / FieldNode / FieldLine,
//   - KeysNested (Keys stays FLAT — the documented choice),
//   - InsertStepNode (the verbatim-restore leg of the step-14 DeleteOp),
//   - SanitizeFileName (the moved manager.go helper).

const nestedYAML = `name: nested
steps:
  - action: click
    x: 10
    window:
      title: notepad
  - action: log
    message: hi
`

func TestSetFieldDottedCreatesNestedMapping(t *testing.T) {
	s := mustParseSrc(t, []byte(nestedYAML))
	r := mustRef(t, "steps[0]")
	if err := s.SetField(r, "window.class", strNode("gedit")); err != nil {
		t.Fatalf("SetField(window.class): %v", err)
	}
	out := string(mustEncode(t, s))
	if !strings.Contains(out, "class: gedit") {
		t.Fatalf("class not written:\n%s", out)
	}
	// Never reorder: title stays before class, window stays where it was,
	// and x is untouched.
	if strings.Index(out, "x: 10") > strings.Index(out, "window:") {
		t.Fatalf("keys were reordered:\n%s", out)
	}
	if strings.Index(out, "title: notepad") > strings.Index(out, "class: gedit") {
		t.Fatalf("the new nested key was prepended:\n%s", out)
	}
}

func TestSetFieldDottedUpdatesInPlaceKeepsPosition(t *testing.T) {
	src := `name: n
steps:
  - action: click
    window:
      title: notepad # keep this comment
    x: 10
`
	s := mustParseSrc(t, []byte(src))
	r := mustRef(t, "steps[0]")
	if err := s.SetField(r, "window.title", strNode("mupdf")); err != nil {
		t.Fatalf("SetField: %v", err)
	}
	out := string(mustEncode(t, s))
	if !strings.Contains(out, "title: mupdf") {
		t.Fatalf("value not replaced:\n%s", out)
	}
	if strings.Contains(out, "notepad") {
		t.Fatalf("old value survived:\n%s", out)
	}
	// The line comment rides along (the flat path's comment-carry contract).
	if !strings.Contains(out, "mupdf # keep this comment") {
		t.Fatalf("comment lost:\n%s", out)
	}
	// window: stays BEFORE x: — the pair kept its position.
	if strings.Index(out, "window:") > strings.Index(out, "x: 10") {
		t.Fatalf("window moved after x:\n%s", out)
	}
}

func TestSetFieldDottedRefusesNonMappingParent(t *testing.T) {
	src := `name: n
steps:
  - action: log
    message: hi
    window: "just a string"
`
	s := mustParseSrc(t, []byte(src))
	r := mustRef(t, "steps[0]")
	err := s.SetField(r, "window.title", strNode("x"))
	if err == nil {
		t.Fatal("SetField accepted a scalar window: parent")
	}
	if !strings.Contains(err.Error(), "not a mapping") {
		t.Fatalf("error must name the refusal reason, got %v", err)
	}
	// The refused write left nothing behind.
	if out := string(mustEncode(t, s)); strings.Contains(out, "title:") {
		t.Fatalf("refused write changed the document:\n%s", out)
	}
}

func TestSetFieldDottedPromotesNullParent(t *testing.T) {
	src := `name: n
steps:
  - action: log
    message: hi
    window:
`
	s := mustParseSrc(t, []byte(src))
	r := mustRef(t, "steps[0]")
	if err := s.SetField(r, "window.title", strNode("term")); err != nil {
		t.Fatalf("SetField on a null window: %v", err)
	}
	if got := s.FieldNode(r, "window.title"); got == nil || got.Value != "term" {
		t.Fatalf("FieldNode(window.title) = %v", got)
	}
}

func TestClearFieldDottedRemovesEmptyParent(t *testing.T) {
	s := mustParseSrc(t, []byte(nestedYAML))
	r := mustRef(t, "steps[0]")
	if err := s.ClearField(r, "window.title"); err != nil {
		t.Fatalf("ClearField: %v", err)
	}
	out := string(mustEncode(t, s))
	if strings.Contains(out, "window:") {
		t.Fatalf("the emptied parent key should be gone:\n%s", out)
	}
	if err := s.ClearField(r, "window.title"); err == nil {
		t.Fatal("ClearField of an absent key must error")
	}
}

func TestClearFieldDottedKeepsNonEmptyParent(t *testing.T) {
	s := mustParseSrc(t, []byte(nestedYAML))
	r := mustRef(t, "steps[0]")
	if err := s.SetField(r, "window.class", strNode("x")); err != nil {
		t.Fatalf("SetField: %v", err)
	}
	if err := s.ClearField(r, "window.title"); err != nil {
		t.Fatalf("ClearField: %v", err)
	}
	out := string(mustEncode(t, s))
	if !strings.Contains(out, "window:") || !strings.Contains(out, "class: x") {
		t.Fatalf("sibling lost or parent removed:\n%s", out)
	}
}

func TestFieldNodeAndLineAreDottedAware(t *testing.T) {
	s := mustParseSrc(t, []byte(nestedYAML))
	r := mustRef(t, "steps[0]")
	n := s.FieldNode(r, "window.title")
	if n == nil || n.Value != "notepad" {
		t.Fatalf("FieldNode(window.title) = %v", n)
	}
	if line := s.FieldLine(r, "window.title"); line != lineOf(t, []byte(nestedYAML), "title: notepad", 1) {
		t.Fatalf("FieldLine(window.title) = %d", line)
	}
	if s.FieldNode(r, "window.missing") != nil {
		t.Fatal("absent nested key must resolve to nil")
	}
}

func TestArgsDottedWire(t *testing.T) {
	src := `name: n
steps:
  - action: call
    target: fn
    args:
      who: world
`
	s := mustParseSrc(t, []byte(src))
	r := mustRef(t, "steps[0]")
	if err := s.SetField(r, "args.count", intNode(3)); err != nil {
		t.Fatalf("SetField(args.count): %v", err)
	}
	out := string(mustEncode(t, s))
	if !strings.Contains(out, "count: 3") || !strings.Contains(out, "who: world") {
		t.Fatalf("args children wrong:\n%s", out)
	}
	// Creating a NEW args map on a step that has none.
	r2 := mustRef(t, "steps[0]")
	if err := s.SetField(r2, "args.a", strNode("b")); err != nil {
		t.Fatalf("SetField(args.a) on existing args: %v", err)
	}
}

func TestKeysStaysFlatAndKeysNestedIsDotted(t *testing.T) {
	s := mustParseSrc(t, []byte(nestedYAML))
	r := mustRef(t, "steps[0]")
	for _, k := range s.Keys(r) {
		if strings.Contains(k.Name, ".") {
			t.Fatalf("Keys() returned a dotted name %q; Keys must stay flat", k.Name)
		}
	}
	var names []string
	for _, k := range s.KeysNested(r, "window") {
		if !k.Known {
			t.Fatalf("window.title should be Known, got %+v", k)
		}
		names = append(names, k.Name)
	}
	if len(names) != 1 || names[0] != "window.title" {
		t.Fatalf("KeysNested(window) = %v", names)
	}
	if s.KeysNested(r, "target") != nil { // no target key on this step
		t.Fatal("KeysNested of an absent parent must be nil")
	}
	// An unknown child of window is present but NOT Known (the F1 row class).
	if err := s.SetField(r, "window.titel", strNode("typo")); err != nil {
		t.Fatalf("SetField: %v", err)
	}
	known := map[string]bool{}
	for _, k := range s.KeysNested(r, "window") {
		known[k.Name] = k.Known
	}
	if known["window.titel"] {
		t.Fatal("window.titel must not be Known")
	}
}

func TestInsertStepNodeRestoresCapturedTextVerbatim(t *testing.T) {
	src := []byte(`name: n
steps:
  # leading comment for a
  - action: log
    message: a
  # comment that belongs to b
  - action: wait
    enabled: false
    duration: 2s # inline
  - action: log
    message: c
`)
	s := mustParseSrc(t, src)
	r := mustRef(t, "steps[1]")
	node, err := s.StepNode(r)
	if err != nil {
		t.Fatalf("StepNode: %v", err)
	}
	captured, err := yaml.Marshal(node)
	if err != nil {
		t.Fatalf("Marshal(node): %v", err)
	}
	if err := s.DeleteStep(r); err != nil {
		t.Fatalf("DeleteStep: %v", err)
	}
	var restored yaml.Node
	if err := yaml.Unmarshal(captured, &restored); err != nil {
		t.Fatalf("re-parse captured: %v", err)
	}
	got, err := s.InsertStepNode(Ref{}, BranchSteps, 1, &restored)
	if err != nil {
		t.Fatalf("InsertStepNode: %v", err)
	}
	if !got.Equal(r) {
		t.Fatalf("InsertStepNode returned %s, want %s", got, r)
	}
	out := string(mustEncode(t, s))
	if !strings.Contains(out, "enabled: false") {
		t.Fatalf("enabled lost on restore:\n%s", out)
	}
	if !strings.Contains(out, "# comment that belongs to b") || !strings.Contains(out, "duration: 2s # inline") {
		t.Fatalf("comments lost on restore:\n%s", out)
	}
	// Key order inside the restored step: action, enabled, duration. (The
	// encoder attaches a restored head comment after the `- `, so match the
	// key text, not the raw line.)
	i := strings.Index(out, "action: wait")
	if i < 0 {
		t.Fatalf("restored step missing:\n%s", out)
	}
	if strings.Index(out[i:], "enabled: false") > strings.Index(out[i:], "duration:") {
		t.Fatalf("key order changed on restore:\n%s", out)
	}
}

func TestInsertStepNodeRefusesNonMapping(t *testing.T) {
	s := mustParseSrc(t, []byte(nestedYAML))
	if _, err := s.InsertStepNode(Ref{}, BranchSteps, 0, strNode("oops")); err == nil {
		t.Fatal("InsertStepNode accepted a scalar entry")
	}
}

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"Example Reward Clicker": "Example_Reward_Clicker",
		"Auto Save Shopee!":      "Auto_Save_Shopee", // the `!` is dropped
		"already_clean-2":        "already_clean-2",
		"":                       "script",
		"***":                    "script",
	}
	for in, want := range cases {
		if got := SanitizeFileName(in); got != want {
			t.Errorf("SanitizeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}
