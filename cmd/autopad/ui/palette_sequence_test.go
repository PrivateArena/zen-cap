package ui

import (
	"fmt"
	"strings"
	"testing"

	"autodsl"

	"autopad/project"
)

// palette_sequence_test.go — the step 17/18 contract (plan §11): every test
// is headless on the synthetic gtx (or pure, with no gtx at all), opens only
// temp-dir documents, and never touches a window, the pointer or :0.

// openTemp writes body to a temp-dir script and returns a UI holding it.
func openTemp(t *testing.T, name, body string) *UI {
	t.Helper()
	dir := t.TempDir()
	path := writeScript(t, dir, name, body)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatalf("Open %s: %v", name, err)
	}
	return u
}

func parseRefT(t *testing.T, s string) autodsl.Ref {
	t.Helper()
	r, err := autodsl.ParseRef(s)
	if err != nil {
		t.Fatalf("ParseRef(%q): %v", s, err)
	}
	return r
}

const threeSteps = `name: frame test
steps:
  - action: log
    message: hello
  - action: wait
    duration: 1s
  - action: notify
    title: done
    message: bye
`

const loopDoc = `name: containers
steps:
  - action: log
    message: a
  - action: loop
    count: 2
    steps:
      - action: wait
        duration: 1s
`

// ---------------------------------------------------------------------------
// step 17 — paletteGroups (pure)
// ---------------------------------------------------------------------------

// TestPaletteGroupsCoverCatalog is F29's UI half: every catalog action is
// reachable through exactly one rendered group, the group set IS
// autodsl.Categories(), and with no filter/collapse no group is empty.
func TestPaletteGroupsCoverCatalog(t *testing.T) {
	all := autodsl.Catalog()
	groups := paletteGroups(all, "", nil)

	wantNames := strings.Join(autodsl.Categories(), ",")
	gotNames := make([]string, 0, len(groups))
	for _, g := range groups {
		gotNames = append(gotNames, g.Name)
	}
	if strings.Join(gotNames, ",") != wantNames {
		t.Errorf("group names = %v, want Categories() = %v", gotNames, autodsl.Categories())
	}

	seen := map[string]int{}
	for _, g := range groups {
		if len(g.Actions) == 0 {
			t.Errorf("group %q rendered empty with no filter and no collapse", g.Name)
		}
		for _, a := range g.Actions {
			seen[a.Action]++
		}
	}
	for _, name := range autodsl.Actions() {
		if seen[name] != 1 {
			t.Errorf("action %q appears in %d rendered groups, want exactly 1", name, seen[name])
		}
	}
	if len(seen) != len(autodsl.Actions()) {
		t.Errorf("rendered %d distinct actions, catalog has %d", len(seen), len(autodsl.Actions()))
	}
}

// TestPaletteFilterMatchesSummary pins the filter's search text:
//   - "double" ⇒ click in, key out. The word exists in the catalog exactly
//     once — in click's `clicks` FIELD DESCRIPTION ("2 is a real
//     double-click") — which is why paletteMatch reads the field text too
//     (see its comment; the plan's example cannot be satisfied over
//     name+Summary alone).
//   - "cancellable" ⇒ type in, click out. That word exists ONLY in type's
//     Summary, so this is the assertion that goes red when Summary matching
//     is dropped (red-proof d).
func TestPaletteFilterMatchesSummary(t *testing.T) {
	all := autodsl.Catalog()

	inGroup := func(groups []paletteGroup, action string) bool {
		for _, g := range groups {
			for _, a := range g.Actions {
				if a.Action == action {
					return true
				}
			}
		}
		return false
	}

	for _, c := range []struct {
		filter string
		in     string
		out    string
	}{
		{"double", "click", "key"},
		{"DOUBLE", "click", "key"}, // case-insensitive
		{"cancellable", "type", "click"},
		{"no-such-action-xyz", "", ""},
	} {
		groups := paletteGroups(all, c.filter, nil)
		if c.in == "" {
			if len(groups) != 0 {
				t.Errorf("filter %q matched %d groups, want the nothing-matches verdict (no groups)",
					c.filter, len(groups))
			}
			continue
		}
		if !inGroup(groups, c.in) {
			t.Errorf("filter %q must keep %q", c.filter, c.in)
		}
		if inGroup(groups, c.out) {
			t.Errorf("filter %q must drop %q", c.filter, c.out)
		}
	}
}

// TestPaletteCollapsedHidesButCounts: a collapsed group renders no rows but
// reports its matches in Hidden, so the header can say "(N hidden)" and the
// pane never looks empty while it hides matches.
func TestPaletteCollapsedHidesButCounts(t *testing.T) {
	all := autodsl.Catalog()
	pointerN := len(autodsl.ActionsInCategory("pointer"))
	if pointerN == 0 {
		t.Fatal("the pointer category is empty — the fixture's premise")
	}
	groups := paletteGroups(all, "", map[string]bool{"pointer": true})
	var pointer *paletteGroup
	for i := range groups {
		if groups[i].Name == "pointer" {
			pointer = &groups[i]
		}
	}
	if pointer == nil {
		t.Fatal("collapsed pointer group vanished from the result entirely")
	}
	if len(pointer.Actions) != 0 {
		t.Errorf("collapsed group still renders %d rows", len(pointer.Actions))
	}
	if pointer.Hidden != pointerN {
		t.Errorf("Hidden = %d, want %d", pointer.Hidden, pointerN)
	}
	if line := paletteHeaderLine(*pointer, "", pointerN); !strings.Contains(line, "hidden") {
		t.Errorf("collapsed header %q does not say the rows are hidden", line)
	}
	// With a filter that hits exactly click, the collapsed pointer group
	// hides exactly one match.
	groups = paletteGroups(all, "double", map[string]bool{"pointer": true})
	for _, g := range groups {
		if g.Name != "pointer" {
			continue
		}
		if g.Hidden != 1 {
			t.Errorf("with filter double: Hidden = %d, want 1", g.Hidden)
		}
		if len(g.Actions) != 0 {
			t.Errorf("with filter double: collapsed group renders %d rows", len(g.Actions))
		}
	}
}

// ---------------------------------------------------------------------------
// step 17 — click-to-insert (pure helper + the real handler)
// ---------------------------------------------------------------------------

// TestPaletteInsertsAfterSelection: a plain selection ⇒ the insert lands in
// the selection's OWN list right after it; and u.insertFromPalette (the
// click handler, which calls this same helper) really writes that row and
// selects it.
func TestPaletteInsertsAfterSelection(t *testing.T) {
	u := openTemp(t, "three.yaml", threeSteps)
	rows := u.doc.Rows()
	sel := rows[1].Ref // steps[1] (wait)

	target := computeInsertTarget(rows, sel)
	if !target.Parent.Equal(autodsl.Ref{}) || target.Branch != autodsl.BranchSteps || target.At != 2 {
		t.Fatalf("computeInsertTarget(%s) = parent %v branch %v at %d, want root/steps/2",
			sel, target.Parent, target.Branch, target.At)
	}
	if target.AsChild {
		t.Error("wait is not a container; the insert must be a sibling")
	}

	u.selectRef(sel)
	u.insertFromPalette("click")
	after := u.doc.Rows()
	if len(after) != 4 {
		t.Fatalf("rows after insert = %d, want 4", len(after))
	}
	if after[2].Action != "click" || !after[2].Ref.Equal(parseRefT(t, "steps[2]")) {
		t.Errorf("the new step is %s/%s, want steps[2]/click", after[2].Ref, after[2].Action)
	}
	if !u.sel.Equal(after[2].Ref) {
		t.Errorf("the insert did not select the new row (sel = %s)", u.sel)
	}
	if want := `inserted "click" after steps[1]`; u.status != want {
		t.Errorf("status = %q, want %q", u.status, want)
	}

	// No selection ⇒ append to the ROOT list (not index 1, not a child).
	u2 := openTemp(t, "three.yaml", threeSteps)
	t2 := computeInsertTarget(u2.doc.Rows(), autodsl.Ref{})
	if !t2.Parent.IsZero() || t2.At != 3 {
		t.Errorf("no-selection target = parent %v at %d, want root/3 (append)", t2.Parent, t2.At)
	}
	// A child selection lands in the CHILD list, after its sibling.
	u3 := openTemp(t, "loop.yaml", loopDoc)
	childSel := parseRefT(t, "steps[1]/steps[0]")
	t3 := computeInsertTarget(u3.doc.Rows(), childSel)
	if !t3.Parent.Equal(parseRefT(t, "steps[1]")) || t3.Branch != autodsl.BranchSteps || t3.At != 1 {
		t.Errorf("child target = parent %v branch %v at %d, want steps[1]/steps/1",
			t3.Parent, t3.Branch, t3.At)
	}
}

// TestPaletteInsertsAsFirstChildOfContainer: with a loop/if_* selected the
// click inserts as the FIRST child of its `steps` list — derived from the
// catalog (ActionReadsField(action,"steps")), not a hard-coded name list.
func TestPaletteInsertsAsFirstChildOfContainer(t *testing.T) {
	u := openTemp(t, "loop.yaml", loopDoc)
	rows := u.doc.Rows()
	sel := rows[1].Ref // steps[1] is the loop

	target := computeInsertTarget(rows, sel)
	if !target.AsChild {
		t.Fatal("loop selected: the insert must be a child, not a sibling")
	}
	if !target.Parent.Equal(sel) || target.Branch != autodsl.BranchSteps || target.At != 0 {
		t.Errorf("container target = parent %v branch %v at %d, want steps[1]/steps/0",
			target.Parent, target.Branch, target.At)
	}

	u.selectRef(sel)
	u.insertFromPalette("wait")
	after := u.doc.Rows()
	if len(after) != 4 {
		t.Fatalf("rows after insert = %d, want 4 (log, loop, NEW child, old child)", len(after))
	}
	newRef := parseRefT(t, "steps[1]/steps[0]")
	if !after[2].Ref.Equal(newRef) || after[2].Action != "wait" {
		t.Errorf("the new child is %s/%s, want %s/wait", after[2].Ref, after[2].Action, newRef)
	}
	if !u.sel.Equal(newRef) {
		t.Errorf("the child insert did not select the new row (sel = %s)", u.sel)
	}
	if want := `inserted "wait" after steps[1]`; u.status != want {
		t.Errorf("status = %q, want %q", u.status, want)
	}
	// The old child shifted, it was not replaced.
	if !after[3].Ref.Equal(parseRefT(t, "steps[1]/steps[1]")) || after[3].Action != "wait" {
		t.Errorf("the previous first child is gone: %s/%s", after[3].Ref, after[3].Action)
	}
}

// TestPaletteFocusPlumbing: the pane consumes u.wantFilterFocus once (the
// "/" intent) and registers the filter editor's tag with the frame exactly
// once across two frames.
func TestPaletteFocusPlumbing(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	u.wantFilterFocus = true // what "/" does (app.go's key map)
	layoutOnce(t, u, gtx)
	done()
	if u.wantFilterFocus {
		t.Error("the pane must consume wantFilterFocus (the intent was set before the frame)")
	}
	// The frame's baseline is the step-20 meta pane's own editor tags; the
	// filter editor must be ON TOP of that, registered exactly once (step 19's
	// inspector adds tags too, but only when a row is selected — none is).
	if n := len(u.focusTags); n < 2 {
		t.Errorf("focusTags = %d, want the meta pane's rows plus the filter editor", n)
	}
	withFilter := len(u.focusTags)
	u.wantFilterFocus = true
	layoutOnce(t, u, gtx)
	if u.wantFilterFocus {
		t.Error("the second request was not consumed")
	}
	if n := len(u.focusTags); n != withFilter {
		t.Errorf("focusTags grew to %d — the editor must register once", n)
	}
}

// ---------------------------------------------------------------------------
// step 18 — labels, goto arrows, delete confirm (pure)
// ---------------------------------------------------------------------------

const nestedGotoDoc = `name: nested goto (the F13 fixture, AUTOMATION_API.md's example)
steps:
  - label: retry_start
    action: log
    message: "Attempting task..."
  - action: if_found
    find: image
    target: success.png
    steps:
      - action: goto
        target: success_done
    else:
      - action: var
        name: retries
        value: 1
      - action: goto
        target: retry_start
  - label: success_done
    action: notify
    title: "Success"
    message: "Task completed successfully"
  - action: goto
    target: no_such_label
`

func TestLabelIndexKeepsDuplicates(t *testing.T) {
	const doc = `name: dup labels
steps:
  - label: retry
    action: log
    message: a
  - label: retry
    action: log
    message: b
  - label: solo
    action: log
    message: c
`
	u := openTemp(t, "dup.yaml", doc)
	idx := labelIndex(u.doc.Script())
	if len(idx["retry"]) != 2 {
		t.Fatalf("labelIndex dropped a duplicate: %d entries, want 2", len(idx["retry"]))
	}
	if !idx["retry"][0].Equal(parseRefT(t, "steps[0]")) || !idx["retry"][1].Equal(parseRefT(t, "steps[1]")) {
		t.Errorf("retry → %v, want [steps[0] steps[1]] in Walk order", idx["retry"])
	}
	if got := idx["solo"]; len(got) != 1 || !got[0].Equal(parseRefT(t, "steps[2]")) {
		t.Errorf("solo → %v", got)
	}
	rows := u.doc.Rows()
	if n := rowIndex(rows, parseRefT(t, "steps[1]")); n != 2 {
		t.Errorf("rowIndex = %d, want 2 (1-based Rows order)", n)
	}
	// The same-list duplicate is visible through labelDuplicated, which is
	// what gotoArrow prints as "⚠ dup" (asserted in the goto tests).
	if !labelDuplicated(idx, idx["retry"][0], "retry") {
		t.Error("labelDuplicated says the same-list retry labels are unique")
	}
	if labelDuplicated(idx, idx["solo"][0], "solo") {
		t.Error("solo is not a duplicate")
	}
}

// TestGotoLinkResolvesLabel is F13's UI half, on the documented nested
// example: a goto DEEP inside if_found.steps resolves to a TOP-LEVEL label
// (own list first, then each enclosing list up to the root), the else-branch
// goto resolves to the earlier top-level label, and a missing one does not.
func TestGotoLinkResolvesLabel(t *testing.T) {
	u := openTemp(t, "nested.yaml", nestedGotoDoc)
	s := u.doc.Script()
	rows := u.doc.Rows()

	// steps[1]/steps[0]: goto success_done (declared AFTER the enclosing
	// step, at top level) → steps[2].
	inner := parseRefT(t, "steps[1]/steps[0]")
	got, ok := u.gotoTarget(s, inner)
	if !ok || !got.Equal(parseRefT(t, "steps[2]")) {
		t.Errorf("nested goto: %s ok=%v, want steps[2]", got, ok)
	}
	if arrow := u.gotoArrow(s, inner, labelIndex(s), rows); arrow != "→ #6" {
		t.Errorf("arrow = %q, want %q (success_done is Rows row #6 in pre-order)", arrow, "→ #6")
	}

	// steps[1]/else[1]: goto retry_start → steps[0] (enclosing list).
	inElse := parseRefT(t, "steps[1]/else[1]")
	got, ok = u.gotoTarget(s, inElse)
	if !ok || !got.Equal(parseRefT(t, "steps[0]")) {
		t.Errorf("else goto: %s ok=%v, want steps[0]", got, ok)
	}
	if arrow := u.gotoArrow(s, inElse, labelIndex(s), rows); arrow != "→ #1" {
		t.Errorf("arrow = %q, want %q", arrow, "→ #1")
	}

	// steps[3]: the dangling one resolves nowhere and the arrow says so.
	dangling := parseRefT(t, "steps[3]")
	if _, ok := u.gotoTarget(s, dangling); ok {
		t.Error("a missing label must NOT resolve (the lint's dangling_goto agrees)")
	}
	if arrow := u.gotoArrow(s, dangling, labelIndex(s), rows); !strings.Contains(arrow, "missing") {
		t.Errorf("arrow = %q, want the missing verdict", arrow)
	}

	// A non-goto row prints no arrow at all.
	if arrow := u.gotoArrow(s, parseRefT(t, "steps[0]"), labelIndex(s), rows); arrow != "" {
		t.Errorf("a log row printed %q", arrow)
	}
}

// TestGotoIntoDisabledWarns is F14's row: the arrow names the disabled
// target (the lint's goto_into_disabled warning says the same through the
// severity chip; both come from this one render path).
func TestGotoIntoDisabledWarns(t *testing.T) {
	const doc = `name: goto into disabled
steps:
  - label: finish
    action: notify
    title: t
    message: m
    enabled: false
  - action: goto
    target: finish
`
	u := openTemp(t, "dis.yaml", doc)
	s := u.doc.Script()
	rows := u.doc.Rows()
	arrow := u.gotoArrow(s, parseRefT(t, "steps[1]"), labelIndex(s), rows)
	if !strings.Contains(arrow, "#1") || !strings.Contains(arrow, "disabled") {
		t.Errorf("arrow = %q, want it to name row #1 and say disabled", arrow)
	}
	// The lint agrees: the goto row carries the warning severity.
	if rows[1].Worst != autodsl.SeverityWarning {
		t.Errorf("goto row Worst = %v, want the lint's warning", rows[1].Worst)
	}
}

// TestGotoArrowMarksSameListDuplicate: two labels in ONE list make the
// engine's first-match pick silent — the arrow says "⚠ dup". A same-named
// label in a DIFFERENT list is legal and must not fire it.
func TestGotoArrowMarksSameListDuplicate(t *testing.T) {
	const dupSameList = `name: dup in one list
steps:
  - label: hop
    action: log
    message: a
  - label: hop
    action: log
    message: b
  - action: goto
    target: hop
`
	const dupOtherList = `name: dup across lists
steps:
  - label: hop
    action: log
    message: a
  - action: loop
    count: 1
    steps:
      - label: hop
        action: log
        message: b
  - action: goto
    target: hop
`
	u := openTemp(t, "dup1.yaml", dupSameList)
	rows := u.doc.Rows()
	arrow := u.gotoArrow(u.doc.Script(), parseRefT(t, "steps[2]"), labelIndex(u.doc.Script()), rows)
	if !strings.Contains(arrow, "dup") {
		t.Errorf("same-list duplicate: arrow = %q, want the dup marker", arrow)
	}
	u2 := openTemp(t, "dup2.yaml", dupOtherList)
	rows2 := u2.doc.Rows()
	arrow2 := u2.gotoArrow(u2.doc.Script(), parseRefT(t, "steps[2]"), labelIndex(u2.doc.Script()), rows2)
	if strings.Contains(arrow2, "dup") {
		t.Errorf("labels in DIFFERENT lists are legal; arrow = %q", arrow2)
	}
	if arrow2 != "→ #1" {
		t.Errorf("the top-level goto must pick the top-level hop: %q", arrow2)
	}
}

func TestDeleteConfirmForParents(t *testing.T) {
	if !needsDeleteConfirm(project.Row{HasChildren: true}) {
		t.Error("a step with children must ask before ✕ deletes the subtree")
	}
	if needsDeleteConfirm(project.Row{}) {
		t.Error("a leaf step must delete in one click")
	}
	// And the real handler: ✕ on the loop ASKS (no row lost), ✕ on a leaf
	// deletes at once.
	u := openTemp(t, "loop.yaml", loopDoc)
	u.selectRef(u.doc.Rows()[1].Ref) // the loop
	u.requestDelete(u.doc.Rows()[1])
	if !u.pendingDelete {
		t.Error("✕ on a parent did not raise the confirm")
	}
	if len(u.doc.Rows()) != 3 {
		t.Errorf("the confirm raised but rows changed: %d", len(u.doc.Rows()))
	}
	u.cancelDelete()
	if u.pendingDelete {
		t.Error("cancel left the confirm up")
	}
	u.selectRef(u.doc.Rows()[0].Ref)
	u.requestDelete(u.doc.Rows()[0])
	if u.pendingDelete {
		t.Error("✕ on a leaf asked — it must delete in one click")
	}
	if len(u.doc.Rows()) != 2 {
		t.Errorf("leaf delete left %d rows, want 2 (log removed, loop + child survive)", len(u.doc.Rows()))
	}
}

// ---------------------------------------------------------------------------
// step 18 — read-only rows and duplicate (document-level)
// ---------------------------------------------------------------------------

// TestSequenceRowsRenderWithAliasReadOnly is F7's row: the alias step shows
// the kernel's reason and NO checkbox/buttons, and the pointer paths refuse
// it with the reason rather than editing the anchor through the back door.
func TestSequenceRowsRenderWithAliasReadOnly(t *testing.T) {
	const doc = `name: alias read-only
steps:
  - &base
    action: wait
    duration: 1s
  - action: log
    message: hi
  - *base
`
	u := openTemp(t, "alias.yaml", doc)
	rows := u.doc.Rows()
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	alias := rows[2]
	if alias.ReadOnly == "" {
		t.Fatal("the alias row is not marked read-only")
	}
	if !strings.Contains(alias.ReadOnly, "alias") {
		t.Errorf("ReadOnly reason = %q, want it to name the alias", alias.ReadOnly)
	}
	// The pane renders the row (through the real layout pass), and the
	// footer shows the reason instead of the buttons for a selected
	// read-only row.
	gtx, _, done := testGtx(t)
	defer done()
	u.selectRef(alias.Ref)
	layoutOnce(t, u, gtx)
	done()
	layoutOnce(t, u, gtx)
	// ⎘ refuses with the kernel's reason and writes nothing.
	n := len(u.doc.Rows())
	u.duplicateSel()
	if len(u.doc.Rows()) != n {
		t.Error("duplicate wrote a row despite the read-only refusal")
	}
	if !strings.Contains(u.status, "alias") {
		t.Errorf("status = %q, want the refusal reason", u.status)
	}
	u.requestDelete(alias)
	if len(u.doc.Rows()) != n {
		t.Errorf("deleting the alias entry changed rows to %d — the kernel must refuse it", len(u.doc.Rows()))
	}
	if !strings.Contains(u.status, "alias") {
		t.Errorf("status = %q, want the kernel's refusal naming the alias", u.status)
	}
}

// TestDuplicateDropsLabel: ⎘ copies the step (action + every other key) but
// NEVER the label — labels must stay unique — and one Undo removes the copy
// exactly (the bytes come back identical).
func TestDuplicateDropsLabel(t *testing.T) {
	const doc = `name: dup me
steps:
  - label: first
    action: wait
    duration: 2s
  - action: log
    message: hi
`
	u := openTemp(t, "dupme.yaml", doc)
	before, err := u.doc.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	u.selectRef(parseRefT(t, "steps[0]"))
	u.duplicateSel()
	rows := u.doc.Rows()
	if len(rows) != 3 {
		t.Fatalf("rows after duplicate = %d, want 3 (status was %q)", len(rows), u.status)
	}
	cp := rows[1]
	if cp.Label != "" {
		t.Errorf("the copy kept the label %q — labels must stay unique", cp.Label)
	}
	if cp.Action != "wait" || cp.Ref.String() != "steps[1]" {
		t.Errorf("copy = %s/%s, want steps[1]/wait", cp.Ref, cp.Action)
	}
	if rows[0].Label != "first" {
		t.Errorf("the original lost its label: %q", rows[0].Label)
	}
	if !strings.Contains(u.status, "label") {
		t.Errorf("the status must say WHY the copy has no label: %q", u.status)
	}
	// The duration came along (a real copy, not a bare step).
	if v := u.doc.FieldNode(cp.Ref, "duration"); v == nil || v.Value != "2s" {
		t.Errorf("the copy has no duration: %+v", v)
	}
	// The selection moved to the copy (u.do re-selects Target).
	if !u.sel.Equal(cp.Ref) {
		t.Errorf("sel = %s, want the copy", u.sel)
	}
	// ONE undo removes the WHOLE copy, byte for byte.
	if err := u.doc.Undo(); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	after, err := u.doc.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("undo did not restore the bytes:\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}
	if len(u.doc.Rows()) != 2 {
		t.Errorf("rows after undo = %d, want 2", len(u.doc.Rows()))
	}
}

// TestToggleCheckboxIsTheOpPath: the row checkbox goes through
// NewToggleEnabledOp (undoable, D4), and the row reflects it.
func TestToggleCheckboxIsTheOpPath(t *testing.T) {
	u := openTemp(t, "three.yaml", threeSteps)
	r := u.doc.Rows()[0]
	if !r.Enabled {
		t.Fatal("fixture starts enabled")
	}
	if err := u.do(project.NewToggleEnabledOp(r.Ref, false)); err != nil {
		t.Fatal(err)
	}
	if u.doc.Rows()[0].Enabled {
		t.Error("the toggle did not reach the row")
	}
	if err := u.doc.Undo(); err != nil {
		t.Fatal(err)
	}
	if !u.doc.Rows()[0].Enabled {
		t.Error("undo did not restore enabled")
	}
}

// TestScrollSelectionIntoView pins the non-pointer scroll path: a selection
// that appears far below the viewport (Alt↑/↓, palette insert) brings the
// row into view via Position{First:…} before Layout (v0.10.1's layout.List
// has no ScrollTo — layout/list.go:41-45); a selection the user CLICKED
// must not move the list under them.
func TestScrollSelectionIntoView(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	var sb strings.Builder
	sb.WriteString("name: long\nsteps:\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&sb, "  - action: log\n    message: m%d\n", i)
	}
	u := openTemp(t, "long.yaml", sb.String())
	layoutOnce(t, u, gtx)
	done()
	first0 := u.seqList.Position.First

	u.selectRef(parseRefT(t, "steps[39]")) // keyboard path (selFromPtr false)
	layoutOnce(t, u, gtx)
	done()
	if u.seqList.Position.First <= first0 {
		t.Errorf("keyboard selection did not scroll: First %d → %d", first0, u.seqList.Position.First)
	}
	scrolled := u.seqList.Position.First

	u.seqUI.selFromPtr = true // what the row click sets
	u.selectRef(parseRefT(t, "steps[0]"))
	layoutOnce(t, u, gtx)
	done()
	if u.seqList.Position.First != scrolled && u.seqList.Position.First != scrolled-1 {
		// layout.List pulls First back so the viewport stays full (a list
		// ending at row 39 cannot show First=39 alone) — a one-row settle is
		// the clamp, not a jump; anything else means the click scrolled.
		t.Errorf("a clicked row jumped the list: First %d → %d", scrolled, u.seqList.Position.First)
	}
}

// TestLayoutWithNestedDocument lays the REAL panes over a nested script with
// goto arrows, a disabled row and a read-only row — the shell's
// TestLayoutWithDocument covers the flat one; this one exercises the row
// branches through the production render path.
func TestLayoutWithNestedDocument(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	const doc = `name: render everything
steps:
  - label: a
    action: log
    message: hi
    enabled: false
  - action: loop
    count: 1
    steps:
      - action: goto
        target: b
  - label: b
    action: goto
    target: missing_one
`
	u := openTemp(t, "all.yaml", doc)
	layoutOnce(t, u, gtx)
	done()
	u.selectRef(parseRefT(t, "steps[2]"))
	layoutOnce(t, u, gtx)
	done()
	if u.seqList.Position.Length <= 0 {
		t.Error("the row pass did not use u.seqList")
	}
}
