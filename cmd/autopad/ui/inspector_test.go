package ui

import (
	"path/filepath"
	"strings"
	"testing"

	"autodsl"

	"autopad/project"
)

// inspector_test.go — plan step 19's contract, headless (testGtx, t.TempDir,
// testdata PNG). The promises under test: the form is the catalog (order,
// kinds, descriptions), the buffers belong to the selection (F22), an unknown
// key is visible AND editable (F1), and nothing writes while the kernel's
// gate refuses.

// selectRow selects row i of the open document and rebuilds the form.
func selectRow(t *testing.T, u *UI, i int) autodsl.Ref {
	t.Helper()
	rows := u.doc.Rows()
	if i >= len(rows) {
		t.Fatalf("row %d does not exist (%d rows)", i, len(rows))
	}
	u.selectRef(rows[i].Ref)
	u.syncInspectors()
	return rows[i].Ref
}

func mustEditor(t *testing.T, u *UI, wire string) *fieldEditor {
	t.Helper()
	fe := u.inspUI.by[wire]
	if fe == nil || fe.ed == nil {
		t.Fatalf("the form has no editable row %q (wires: %v)", wire, u.inspUI.order)
	}
	return fe
}

// TestKindForEveryField walks the WHOLE catalog (plan §8 step 19's row): no
// documented field may classify into a Kind this renderer cannot paint —
// that is the F1 bug class (a field the operator cannot see) by construction.
func TestKindForEveryField(t *testing.T) {
	cat := autodsl.Catalog()
	if len(cat) == 0 {
		t.Fatal("empty catalog")
	}
	seen := map[autodsl.Kind]int{}
	for _, spec := range cat {
		for _, f := range spec.Fields {
			k := kindFor(spec.Action, f.Name, f)
			if _, ok := paintedKinds[k]; !ok {
				t.Errorf("%s.%s classifies as Kind %s, which this renderer cannot paint (paintedKinds has no entry)",
					spec.Action, f.Name, k)
			}
			seen[k]++
		}
	}
	if len(seen) < 5 {
		t.Errorf("only %d distinct kinds seen — the catalog would have to be almost text to allow that", len(seen))
	}
}

// TestEveryFormRowHasADescription: the subtitle IS the documentation the
// operator reads here instead of the .md (D6), so a row without one is a gap
// in the product, not a style miss. The action header is exempt: its LABEL
// carries the action summary.
func TestEveryFormRowHasADescription(t *testing.T) {
	for _, spec := range autodsl.Catalog() {
		for _, row := range fieldRows(spec, nil) {
			if row.Wire == "action" {
				if spec.Summary != "" && !strings.Contains(row.Label, spec.Summary) {
					t.Errorf("%s: the header label %q does not carry the summary", spec.Action, row.Label)
				}
				continue
			}
			if strings.TrimSpace(row.Spec.Description) == "" && strings.TrimSpace(row.Note) == "" {
				t.Errorf("%s: row %q has neither a catalog Description nor a renderer Note", spec.Action, row.Wire)
			}
		}
	}
}

// TestEditorModelOrderIsCatalogOrderPlusUnknowns: documented fields render in
// the CATALOG's order (the operator reads one list), present-but-undocumented
// keys come last in DOCUMENT order, flagged.
func TestEditorModelOrderIsCatalogOrderPlusUnknowns(t *testing.T) {
	spec, ok := autodsl.ActionSpecFor("click")
	if !ok {
		t.Fatal("no click spec")
	}
	keys := []autodsl.Key{
		{Name: "action", Known: true},
		{Name: "y", Known: true},
		{Name: "x", Known: true},
		{Name: "similarty"}, // a typo: not a Step wire, not documented for click
	}
	rows := fieldRows(spec, keys)
	if rows[0].Wire != "action" || !rows[0].NoEdit {
		t.Errorf("row 0 must be the read-only action header, got %+v", rows[0])
	}
	at := map[string]int{}
	for i, r := range rows {
		at[r.Wire] = i
	}
	// catalog order preserved for the documented fields
	prev := -1
	for _, f := range spec.Fields {
		i, ok := at[f.Name]
		if !ok {
			t.Errorf("catalog field %q has no row", f.Name)
			continue
		}
		if i < prev {
			t.Errorf("field %q renders before the one listed before it in the catalog", f.Name)
		}
		prev = i
	}
	if !(at["action"] < at["x"] && at["x"] < at["y"]) {
		t.Errorf("x/y out of catalog order: %v", at)
	}
	unknown := rows[len(rows)-1]
	if unknown.Wire != "similarty" || !unknown.Unknown {
		t.Errorf("the typo'd key must be the LAST row and flagged Unknown, got %+v", unknown)
	}
	if unknown.ParseWire != "value" {
		t.Errorf("an unknown key validates through %q, want the interface{} gate (value)", unknown.ParseWire)
	}
}

// TestEditorsRebuildOnlyOnSelectionChange (F22): two syncs on one selection
// hand back the SAME buffers (pointer identity — a re-SetText would move the
// caret); moving the selection replaces them.
func TestEditorsRebuildOnlyOnSelectionChange(t *testing.T) {
	u := openTemp(t, "three.yaml", threeSteps)
	r0 := selectRow(t, u, 0)
	ed1 := mustEditor(t, u, "message").ed
	rows1 := u.inspUI.rows
	u.syncInspectors()
	if u.inspUI.by["message"].ed != ed1 {
		t.Error("a second sync on the same selection rebuilt the editor (the caret rule is broken)")
	}
	if &u.inspUI.rows[0] != &rows1[0] {
		t.Error("the row list was rebuilt although the selection did not move")
	}
	if !u.inspUI.sel.Equal(r0) {
		t.Error("the state did not record the selection it built for")
	}
	r2 := selectRow(t, u, 2)
	ed2 := mustEditor(t, u, "message").ed
	if ed2 == ed1 {
		t.Error("moving the selection kept the old editor — the buffers must follow the row")
	}
	if u.inspUI.by["message"].ed.Text() != "bye" {
		t.Errorf("the new editor holds %q, want the notify step's message", u.inspUI.by["message"].ed.Text())
	}
	// The stale selection's tags are gone from the frame's key map (the old
	// editor is not a focus target any more).
	if !u.sel.Equal(r2) {
		t.Fatal("selection did not move")
	}
}

// TestEmptyTextClearsField: an emptied editor REMOVES the key (commit goes
// through the clear op), and tabbing through an already-absent field writes
// nothing and does not dirty the document.
func TestEmptyTextClearsField(t *testing.T) {
	u := openTemp(t, "three.yaml", threeSteps)
	r := selectRow(t, u, 1) // the wait step: duration: 1s
	if u.doc.FieldNode(r, "duration") == nil {
		t.Fatal("fixture has no duration")
	}
	fe := mustEditor(t, u, "duration")
	if fe.ed.Text() != "1s" {
		t.Fatalf("seeded text = %q", fe.ed.Text())
	}
	fe.ed.SetText("")
	u.commitField(fe)
	if u.doc.FieldNode(r, "duration") != nil {
		t.Error("empty text did not clear the key")
	}
	if !u.doc.Dirty() {
		t.Error("clearing a present key must dirty the document")
	}
	// An absent key, empty text: no-op.
	u2 := openTemp(t, "three.yaml", threeSteps)
	r2 := selectRow(t, u2, 1)
	fe2 := mustEditor(t, u2, "label") // the wait step has no label
	fe2.ed.SetText("")
	u2.commitField(fe2)
	if u2.doc.Dirty() {
		t.Error("empty text on an absent key dirtied the document")
	}
	if u2.doc.FieldNode(r2, "label") != nil {
		t.Error("empty text on an absent key WROTE the key")
	}
}

// TestUnknownFieldIsShownAndEditable (plan F1): the typo'd key gets a row,
// flagged, and its VALUE can be fixed from the form. (The NAME stays the
// lint's complaint — unknown_key still blocks Save; editing the value must
// still be possible, which is what the operator needs at 2 a.m.)
func TestUnknownFieldIsShownAndEditable(t *testing.T) {
	const doc = `name: typo
steps:
  - action: click
    x: 1
    y: 2
    similarty: 0.9
`
	u := openTemp(t, "typo.yaml", doc)
	r := selectRow(t, u, 0)
	fe := mustEditor(t, u, "similarty")
	if !fe.row.Unknown {
		t.Error("the row is not flagged Unknown")
	}
	// The lint says so too (F1: visible in the Problems dock AND the form).
	var found bool
	for _, d := range u.doc.Diags() {
		if d.Code == autodsl.CodeUnknownKey && d.Ref.Equal(r) {
			found = true
		}
	}
	if !found {
		t.Error("unknown_key did not reach the diagnostics")
	}
	fe.ed.SetText("0.5")
	u.commitField(fe)
	n := u.doc.FieldNode(r, "similarty")
	if n == nil || n.Value != "0.5" {
		t.Fatalf("the unknown key's value was not written: %+v", n)
	}
}

// TestDollarBraceCommitsOnXButNotOnScaleRef (F16 from the form side): the
// engine substitutes ${…} into x and NOT into scale_ref, so the form commits
// one and refuses the other — per keystroke and at commit time.
func TestDollarBraceCommitsOnXButNotOnScaleRef(t *testing.T) {
	const doc = `name: braces
steps:
  - action: click
    x: 10
    y: 20
  - action: find_image
    image: nowhere.png
    scale_ref: 682
`
	u := openTemp(t, "braces.yaml", doc)
	r := selectRow(t, u, 0)
	fe := mustEditor(t, u, "x")
	fe.ed.SetText("${cx}")
	u.validateField(fe)
	if fe.err != "" {
		t.Fatalf("x: ${cx} must validate (eval.go substitutes it), got %q", fe.err)
	}
	u.commitField(fe)
	if n := u.doc.FieldNode(r, "x"); n == nil || n.Value != "${cx}" {
		t.Fatalf("x: ${cx} not committed: %+v", n)
	}
	r = selectRow(t, u, 1)
	fe = mustEditor(t, u, "scale_ref")
	fe.ed.SetText("${w}")
	u.validateField(fe)
	if fe.err == "" {
		t.Fatal("scale_ref: ${w} must refuse (uninterpolable, plan F16)")
	}
	before, _ := u.doc.Encoded()
	u.commitField(fe)
	after, _ := u.doc.Encoded()
	if string(before) != string(after) {
		t.Error("commitField wrote the refused value")
	}
	if n := u.doc.FieldNode(r, "scale_ref"); n == nil || n.Value != "682" {
		t.Errorf("scale_ref changed under the refused commit: %+v", n)
	}
}

// TestEnumSelectWritesCanonicalSpelling: the engine lowercases every enum it
// reads, so the GUI writes the catalog's spelling whatever the operator typed
// — the file never grows "CLICK".
func TestEnumSelectWritesCanonicalSpelling(t *testing.T) {
	const doc = `name: enums
steps:
  - action: find_image
    image: nowhere.png
    then: none
`
	u := openTemp(t, "enums.yaml", doc)
	r := selectRow(t, u, 0)
	fe := mustEditor(t, u, "then")
	if fe.sel == nil {
		t.Fatal("the enum row has no select box")
	}
	fe.ed.SetText("CLICK")
	u.commitField(fe)
	n := u.doc.FieldNode(r, "then")
	if n == nil || n.Value != "click" {
		t.Fatalf("typed CLICK, stored %v — the canonical spelling is the catalog entry", n)
	}
	// The select offers the same set: canonical entries only (plus the
	// "no value" head), so the box cannot write a non-canonical value.
	vals := []string{}
	for _, it := range fe.sel.Items() {
		vals = append(vals, it.Value)
	}
	if strings.Join(vals, ",") != ",click,move,none" {
		t.Errorf("enum items = %v, want the empty default head then the catalog order", vals)
	}
}

// TestWindowSubfieldsUseDottedWires: the {title,class} selector edits write
// the DOTTED wires the kernel accepts, inside the same window: mapping, and
// the second sub-field CREATES its key without touching the first.
func TestWindowSubfieldsUseDottedWires(t *testing.T) {
	const doc = `name: win
steps:
  - action: click
    x: 1
    y: 2
    window:
      title: foo
`
	u := openTemp(t, "win.yaml", doc)
	r := selectRow(t, u, 0)
	fe := mustEditor(t, u, "window.title")
	if fe.ed.Text() != "foo" {
		t.Fatalf("window.title seeded %q", fe.ed.Text())
	}
	fe.ed.SetText("bar")
	u.commitField(fe)
	if n := u.doc.FieldNode(r, "window.title"); n == nil || n.Value != "bar" {
		t.Fatalf("window.title not written: %+v", n)
	}
	fe = mustEditor(t, u, "window.class")
	fe.ed.SetText("xterm")
	u.commitField(fe)
	if n := u.doc.FieldNode(r, "window.class"); n == nil || n.Value != "xterm" {
		t.Fatalf("window.class not written: %+v", n)
	}
	// Both live INSIDE the one window: mapping (the kernel's dotted path),
	// and the step still has exactly one `window` key.
	var n int
	for _, k := range u.doc.Keys(r) {
		if k.Name == "window" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("window present %d times, want 1", n)
	}
	nested := map[string]bool{}
	for _, k := range u.doc.KeysNested(r, "window") {
		nested[k.Name] = true
	}
	if !nested["window.title"] || !nested["window.class"] {
		t.Errorf("KeysNested = %v, want both members", nested)
	}
}

// TestArgsKeyEditor: a `call` step's args render one row per present key, the
// add row writes args.<key> through the kernel, and the per-key delete removes
// it (the last one also removes the `args:` parent — the kernel's rule).
func TestArgsKeyEditor(t *testing.T) {
	const doc = `name: args
steps:
  - action: call
    target: greet
    args:
      count: 3
`
	u := openTemp(t, "args.yaml", doc)
	r := selectRow(t, u, 0)
	if _, ok := u.inspUI.by["args.count"]; !ok {
		t.Fatalf("args.count has no row; wires: %v", u.inspUI.order)
	}
	u.inspUI.argKeyEd.SetText("greeting")
	u.inspUI.argValEd.SetText("hello")
	u.addArgKey()
	if n := u.doc.FieldNode(r, "args.greeting"); n == nil || n.Value != "hello" {
		t.Fatalf("args.greeting not written: %+v", n)
	}
	u.deleteArgKey("args.count")
	if u.doc.FieldNode(r, "args.count") != nil {
		t.Error("args.count survived the delete button path")
	}
	if u.doc.FieldNode(r, "args.greeting") == nil {
		t.Error("deleting one key removed its sibling")
	}
	u.deleteArgKey("args.greeting")
	if u.doc.FieldNode(r, "args") != nil {
		t.Error("the last key went but the empty args: mapping stayed")
	}
}

// TestDurationLenientSiteSaysSo (decision 1, plan F17): at a site where the
// ENGINE swallows a bad duration (drag.duration, actions.go:500), the lint is
// silent — so the row says the truth itself: "the engine ignores a bad value
// here", in the Warn colour, and the COMMIT IS STILL BLOCKED. Writing a value
// the run will discard is the file lying about the run; the operator gets the
// valid-duration message instead. At a STRICT site (wait.duration fails the
// step) the message carries no such reassurance and the severity is Error.
func TestDurationLenientSiteSaysSo(t *testing.T) {
	const doc = `name: durations
steps:
  - action: drag
    x: 1
    y: 1
    x2: 2
    y2: 2
    duration: 200ms
  - action: wait
    duration: 1s
`
	u := openTemp(t, "dur.yaml", doc)
	r := selectRow(t, u, 0)
	fe := mustEditor(t, u, "duration")
	fe.ed.SetText("100") // no unit: time.ParseDuration refuses
	u.validateField(fe)
	if !strings.Contains(fe.err, "the engine ignores a bad value here") {
		t.Errorf("lenient site must say so, got %q", fe.err)
	}
	if fe.errSev != autodsl.SeverityWarning {
		t.Errorf("lenient site severity = %s, want warning", fe.errSev)
	}
	u.commitField(fe)
	if n := u.doc.FieldNode(r, "duration"); n == nil || n.Value != "200ms" {
		t.Errorf("the lenient refusal still wrote: %+v", n)
	}
	// A strict site: the engine FAILS the step, so nothing may soften it.
	r = selectRow(t, u, 1)
	fe = mustEditor(t, u, "duration")
	fe.ed.SetText("100")
	u.validateField(fe)
	if fe.err == "" {
		t.Fatal("wait.duration must refuse a unit-less value outright")
	}
	if strings.Contains(fe.err, "ignores") {
		t.Errorf("strict site must not promise tolerance: %q", fe.err)
	}
	if fe.errSev != autodsl.SeverityError {
		t.Errorf("strict site severity = %s, want error", fe.errSev)
	}
	u.commitField(fe)
	if n := u.doc.FieldNode(r, "duration"); n == nil || n.Value != "1s" {
		t.Errorf("the strict refusal still wrote: %+v", n)
	}
}

// TestScaleCardDocumentedNumbers: AGENTS.md's own figures — the shipped
// 112×20 crop, scale_ref 682, a 372 px capture — must read "×0.545 → 61 px ·
// ok" off the card's own facts, no frame needed.
func TestScaleCardDocumentedNumbers(t *testing.T) {
	dir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	const doc = `name: scale
steps:
  - action: find_image
    image: save_december_crop.png
    scale_ref: 682
`
	path := writeScript(t, t.TempDir(), "scale.yaml", doc)
	d, err := project.OpenDocument(path, dir) // templates resolve against testdata
	if err != nil {
		t.Fatalf("OpenDocument: %v", err)
	}
	u := New(project.DefaultConfig(), "", nil)
	u.SetDocument(d)
	r := selectRow(t, u, 0)
	// Through the field the operator types in: assigning u.captureW directly
	// is what let a hard-coded 372 in the card pass this test (finding 10).
	u.inspUI.captureEd.SetText("372")
	u.commitCaptureWidth()
	if !u.scaleCardApplies() {
		t.Fatal("an image-bearing step must show the card")
	}
	f := u.scaleCardFacts(r)
	if !strings.Contains(f.PathNote, "112×20") {
		t.Errorf("the card reads the crop size from the PNG header, got %q", f.PathNote)
	}
	if f.ScaleRef != 682 || f.CaptureW != 372 {
		t.Errorf("facts = %+v", f)
	}
	if got, want := scaleVerdictLine(f.Verdict), "×0.545 → 61 px · ok"; got != want {
		t.Errorf("the card line = %q, want %q (AGENTS.md's numbers)", got, want)
	}
	if f.Verdict.Band != "ok" {
		t.Errorf("band = %s", f.Verdict.Band)
	}
}
