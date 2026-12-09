package ui

import (
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
	"gioui.org/layout"

	"autopad/project"
)

// rebuild_test.go — the review's findings 1, 2 and 9: the three ways the
// inspector used to write the PREVIOUS step's values onto whatever row now
// holds the selected Ref, and the way a click-away used to swallow an
// uncommitted edit.
//
// Every test here drives the real Update pass (flush → reseed → events), not
// the commit helpers, because the bug was the ORDER of those passes.

// layoutNTimes runs the frame n times (the plan §11 contract: Update, then
// Layout, then let the router frame the ops).
func layoutNTimes(t *testing.T, u *UI, gtx layout.Context, frame func(), n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		u.Update(gtx)
		u.Layout(gtx)
		frame()
	}
}

// rowHolding returns the Ref of the first row whose action is name.
func rowHolding(t *testing.T, u *UI, action string) autodsl.Ref {
	t.Helper()
	for _, r := range u.doc.Rows() {
		if r.Action == action {
			return r.Ref
		}
	}
	t.Fatalf("no %q row left (rows: %v)", action, u.doc.Rows())
	return autodsl.Ref{}
}

func fieldText(t *testing.T, u *UI, ref autodsl.Ref, wire string) string {
	t.Helper()
	n := u.doc.FieldNode(ref, wire)
	if n == nil {
		return ""
	}
	return n.Value
}

// TestDeleteSelectsTheNeighbourNotTheLastRow is finding 9: deleting a step
// used to hand the selection the deleted step's PARENT — the zero Ref for a
// top-level step — and reselect then fell through to "the last row of the
// document". Delete step #1 of a long script and the pane jumped to the end.
func TestDeleteSelectsTheNeighbourNotTheLastRow(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	rows := u.doc.Rows() // log, wait, notify
	u.selectRef(rows[1].Ref)
	u.syncInspectors()

	// Delete the row ABOVE the selection: the wait step keeps its place in
	// the operator's view, so it becomes steps[0] and stays selected.
	if err := u.do(project.NewDeleteOp(rows[0].Ref)); err != nil {
		t.Fatal(err)
	}
	if u.sel.String() != "steps[0]" {
		t.Errorf("the selection is %s, want steps[0] (the sibling that took the hole), not the last row of the document", u.sel)
	}
	if got := rowHolding(t, u, "wait"); !got.Equal(u.sel) {
		t.Errorf("the selection names %s (%s), want the wait step at %s", u.sel, fieldText(t, u, u.sel, "duration"), got)
	}
	// Deleting the LAST top-level step walks back to the neighbour above it.
	last := u.doc.Rows()[len(u.doc.Rows())-1].Ref
	if err := u.do(project.NewDeleteOp(last)); err != nil {
		t.Fatal(err)
	}
	if u.sel.String() != "steps[0]" {
		t.Errorf("deleting the last row left the selection at %s, want steps[0]", u.sel)
	}
}

// TestDeleteOfTheLastChildSelectsTheParent: with nothing left in the list the
// honest answer is the step that owns it, not some unrelated row.
func TestDeleteOfTheLastChildSelectsTheParent(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "loop.yaml", loopDoc) // log, loop(with one wait child)
	layoutNTimes(t, u, gtx, frame, 1)
	child := parseRefT(t, "steps[1]/steps[0]")
	u.selectRef(child)
	if err := u.do(project.NewDeleteOp(child)); err != nil {
		t.Fatal(err)
	}
	if u.sel.String() != "steps[1]" {
		t.Errorf("after the last child went the selection is %s, want the owning loop at steps[1]", u.sel)
	}
}

// TestStaleBuffersCannotWriteTheWrongStep is the review's probe
// TestProbe_StaleBuffersWriteTheWrongStep, kept as a permanent test: select
// the wait step, type into its message, delete the row above. Before the fix
// the selection kept its (equal) Ref, the buffers kept "two", and one Enter
// wrote label/message: two onto the NOTIFY step.
func TestStaleBuffersCannotWriteTheWrongStep(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	rows := u.doc.Rows()
	u.selectRef(rows[1].Ref) // the wait step
	u.syncInspectors()
	fe := mustEditor(t, u, "label")
	fe.ed.SetText("two") // typed in the WAIT step, never submitted

	if err := u.do(project.NewDeleteOp(rows[0].Ref)); err != nil {
		t.Fatal(err)
	}
	layoutNTimes(t, u, gtx, frame, 1) // flush → reseed → update

	// The edit belongs to the wait step and must have landed there — the row
	// moved to steps[0] and the re-selection followed it.
	if got := fieldText(t, u, parseRefT(t, "steps[0]"), "label"); got != "two" {
		t.Errorf("the wait step's label = %q, want \"two\" (the pending edit was neither committed nor reported)", got)
	}
	// The step that now sits at the OLD Ref must not have received it.
	if u.doc.FieldNode(parseRefT(t, "steps[1]"), "label") != nil {
		t.Errorf("the notify step grew a label %q: a stale buffer wrote the previous step's value onto it",
			fieldText(t, u, parseRefT(t, "steps[1]"), "label"))
	}
	// And the buffers describe the row under the caret, not the one they were
	// seeded for: duration is the wait step's field, and the caret is on it.
	if u.inspUI.sel.String() != "steps[0]" {
		t.Errorf("the buffers were built for %s while the caret is on %s", u.inspUI.sel, u.sel)
	}
	if d := u.inspUI.by["duration"]; d == nil || d.ed.Text() != "1s" {
		t.Errorf("the rebuilt form does not show the selected step's duration (wires: %v)", u.inspUI.order)
	}
}

// TestInspectorRebuildsAfterDeleteAboveSelection: the buffers follow the row,
// so a delete that shifts the Refs under the caret re-seeds them.
func TestInspectorRebuildsAfterDeleteAboveSelection(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	selectRow(t, u, 1) // the wait step: duration 1s, no label
	if got := u.inspUI.by["label"].ed.Text(); got != "" {
		t.Fatalf("the wait step has no label; the buffer starts at %q", got)
	}
	if err := u.do(project.NewDeleteOp(u.doc.Rows()[0].Ref)); err != nil {
		t.Fatal(err)
	}
	u.Update(gtx) // flush + reseed
	if got := u.inspUI.by["duration"].ed.Text(); got != "1s" {
		t.Errorf("after the delete the duration buffer holds %q, want the selected step's \"1s\"", got)
	}
	if u.inspUI.gen != u.doc.Generation() {
		t.Errorf("the state recorded generation %d, the document is at %d", u.inspUI.gen, u.doc.Generation())
	}
}

// TestInspectorReseedsAfterUndo: Ctrl+Z (or the Undo button) moves the
// document; the field must move with it. The review's probe found the buffer
// showing "goodbye" while the document held "hello" — and one Enter putting
// the undone value back.
func TestInspectorReseedsAfterUndo(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	r := selectRow(t, u, 0) // log / message: hello
	fe := mustEditor(t, u, "message")
	fe.ed.SetText("goodbye")
	u.commitField(fe)
	if got := fieldText(t, u, r, "message"); got != "goodbye" {
		t.Fatalf("the commit wrote nothing: %q", got)
	}
	if err := u.doc.Undo(); err != nil {
		t.Fatal(err)
	}
	u.Update(gtx)
	if got := mustEditor(t, u, "message").ed.Text(); got != "hello" {
		t.Errorf("after Undo the buffer holds %q, want the document's \"hello\"", got)
	}
	// And pressing Enter on the re-seeded buffer must not resurrect "goodbye".
	u.commitField(mustEditor(t, u, "message"))
	if got := fieldText(t, u, r, "message"); got != "hello" {
		t.Errorf("Enter on the re-seeded buffer wrote %q, want the document to stay at \"hello\"", got)
	}
}

// TestInspectorReseedsAfterExternalReload is the same defect on the poll's
// Reload path: the document is replaced wholesale, so every buffer is a lie
// until it is re-seeded.
func TestInspectorReseedsAfterExternalReload(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	selectRow(t, u, 0)
	if got := u.inspUI.by["message"].ed.Text(); got != "hello" {
		t.Fatalf("the buffer starts at %q", got)
	}
	// The agent edits a DIFFERENT step, so the row under the caret survives
	// the re-anchoring and the only question left is what the buffer holds.
	writeScript(t, filepath.Dir(u.doc.Path), "three.yaml", strings.Replace(threeSteps, "bye", "AGENT-EDITED", 1))
	sel, err := u.doc.Reload(u.sel)
	if err != nil {
		t.Fatal(err)
	}
	u.sel = sel
	u.Update(gtx)
	// The invariant the whole finding is about: the buffer describes the row
	// under the caret, whatever the re-anchoring decided that is.
	want := fieldText(t, u, u.sel, "message")
	if got := u.inspUI.by["message"].ed.Text(); got != want {
		t.Errorf("after a Reload the buffer holds %q while the row under the caret (%s) holds %q", got, u.sel, want)
	}
	if !u.inspUI.sel.Equal(u.sel) || u.inspUI.gen != u.doc.Generation() {
		t.Errorf("the form was not rebuilt for the reloaded document (built for %s, gen %d, doc gen %d)",
			u.inspUI.sel, u.inspUI.gen, u.doc.Generation())
	}
	// And a Reload that DOES move the row under the caret moves the form too.
	writeScript(t, filepath.Dir(u.doc.Path), "three.yaml", strings.Replace(threeSteps, "hello", "AGENT-EDITED", 1))
	sel, err = u.doc.Reload(u.sel)
	if err != nil {
		t.Fatal(err)
	}
	u.sel = sel
	u.Update(gtx)
	if got, want := u.inspUI.by["message"].ed.Text(), fieldText(t, u, u.sel, "message"); got != want {
		t.Errorf("after a Reload that renamed the selected step the buffer holds %q, the row holds %q", got, want)
	}
	// The meta pane follows the same rule (it is seeded from the document).
	if got := u.metaUI.by["name"].ed.Text(); got != "frame test" {
		t.Errorf("the meta pane's name field holds %q after a reload", got)
	}
}

// TestClickAwayCommitsThePendingEdit is finding 2: type a value, click
// another row to compare — the plan promises the field commits when it loses
// the keyboard, and the click-away focus-out used to be preceded by the
// buffer being dropped.
func TestClickAwayCommitsThePendingEdit(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	r := selectRow(t, u, 0)
	fe := mustEditor(t, u, "message")
	fe.ed.SetText("typed but not submitted") // the operator's keystrokes
	if fieldText(t, u, r, "message") != "hello" {
		t.Fatal("typing alone must not write")
	}
	// The sequence pane's click handler: the selection moves during Layout.
	u.selectRef(u.doc.Rows()[2].Ref)
	u.Update(gtx) // flush runs BEFORE the rebuild
	if got := fieldText(t, u, r, "message"); got != "typed but not submitted" {
		t.Errorf("clicking away lost the edit: the document holds %q", got)
	}
	if !u.doc.CanUndo() {
		t.Error("the click-away commit is not on the undo stack")
	}
	if u.sel.String() != "steps[2]" {
		t.Errorf("the commit dragged the selection to %s; the operator's click stands", u.sel)
	}
}

// TestClickAwayOfAnInvalidEditWarnsAndWritesNothing: the other half of "never
// a silent drop". An invalid value is never written (the kernel's gate), so
// the operator is told it was thrown away — in pal.Warn, naming the field.
func TestClickAwayOfAnInvalidEditWarnsAndWritesNothing(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	r := selectRow(t, u, 1) // the wait step: duration 1s
	fe := mustEditor(t, u, "duration")
	fe.ed.SetText("ten seconds")
	u.selectRef(u.doc.Rows()[2].Ref)
	u.Update(gtx)
	if got := fieldText(t, u, r, "duration"); got != "1s" {
		t.Errorf("an invalid value was written: duration = %q", got)
	}
	if !strings.Contains(u.status, "discarded the edit in duration") {
		t.Errorf("the drop was silent: status = %q", u.status)
	}
	if u.statusSev != autodsl.SeverityWarning {
		t.Errorf("the discard is reported as %s, want a warning", u.statusSev)
	}
	if u.doc.Dirty() {
		t.Error("a refused edit dirtied the document")
	}
}

// TestAnEditIsNeverWrittenToARowThatChangedUnderIt: when neither the built
// Ref nor the caret can be recognised as the step the text was typed in, the
// only honest answer is a warning.
func TestAnEditIsNeverWrittenToARowThatChangedUnderIt(t *testing.T) {
	gtx, _, frame := testGtx(t)
	defer frame()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, frame, 1)
	selectRow(t, u, 1) // wait / duration 1s
	fe := mustEditor(t, u, "label")
	fe.ed.SetText("mine")
	// The selected row itself goes away: steps[1] now names the notify step.
	if err := u.do(project.NewDeleteOp(parseRefT(t, "steps[1]"))); err != nil {
		t.Fatal(err)
	}
	u.Update(gtx)
	if got := fieldText(t, u, parseRefT(t, "steps[1]"), "label"); got == "mine" {
		t.Error("the discarded edit was written onto the step that inherited the Ref")
	}
	if !strings.Contains(u.status, "discarded the edit in label") {
		t.Errorf("the drop was silent: status = %q", u.status)
	}
}
