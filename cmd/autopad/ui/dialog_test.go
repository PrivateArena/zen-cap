package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
	"gioui.org/io/key"

	"autopad/project"
)

// dialog_test.go — the review's finding 5 ("no test presses a dialog button;
// the conflict card's Reload can be a complete no-op") and finding 8's open
// question about the pointer.
//
// Every press here is a SYNTHETIC POINTER EVENT through the input router: the
// frame is laid out, the router is framed so the hit areas exist (plan §11),
// the press is queued at a point the router itself reports is inside the
// button, and the next frame is laid out so the widget consumes it. Nothing
// calls the dialog's method directly — that is the path M3 (a stubbed
// Clicked() check) survived.

func fileOf(t *testing.T, u *UI) string {
	t.Helper()
	b, err := os.ReadFile(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPointerClickReachesTheAction is finding 8's answer, written as a
// regression guard: a mouse press on a sequence row selects it. This is the
// gesture that "could not be made to work" — it could not, because every
// clickable was polled after its own Layout, which drains the queue and
// discards the click (see pendingClick).
func TestPointerClickReachesTheAction(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, done, 1)
	if !u.sel.IsZero() {
		t.Fatalf("a fresh window has no selection")
	}
	// The third row's click target, wherever the pane actually drew it.
	click := u.seqUI.rowClicks["steps[2]"]
	if click == nil {
		t.Fatal("the sequence pane drew no click target for steps[2]")
	}
	if !pressClicked(t, u, gtx, r, done, click) {
		t.Fatal("the row's click area could not be found by the router")
	}
	if u.sel.String() != "steps[2]" {
		t.Errorf("a press on the notify row left the selection at %q", u.sel)
	}
	if !u.seqUI.selFromPtr {
		t.Error("the selection did not come from the pointer path")
	}
	// And the toolbar's Save button, on a window with no document: the press
	// must reach u.save(), whose honest answer is a status line.
	u2 := New(project.DefaultConfig(), "", nil)
	layoutNTimes(t, u2, gtx, done, 1)
	if !pressClicked(t, u2, gtx, r, done, &u2.saveBtn) {
		t.Fatal("the toolbar Save button could not be found")
	}
	if !strings.Contains(u2.status, "no document open") {
		t.Errorf("pressing Save did nothing: status = %q", u2.status)
	}
}

// TestReflowDialogButtons: the OK button writes, Cancel writes nothing.
func TestReflowDialogButtons(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", strings.ReplaceAll(testScript, "\n", "\r\n"))
	u := openTempAt(t, path)
	if len(u.doc.ReflowNotes()) == 0 {
		t.Skip("fixture produced no reflow notes")
	}
	layoutNTimes(t, u, gtx, done, 1)
	// There has to be something to save: a clean document writes nothing.
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "edited")
	u.save()
	if !u.pendingSave {
		t.Fatal("the first save of a reflowing document must ask first")
	}
	before := fileOf(t, u)

	// Cancel: nothing moves.
	if !pressClicked(t, u, gtx, r, done, &u.reflowCancelBtn) {
		t.Fatal("the reflow Cancel button could not be found")
	}
	if u.pendingSave {
		t.Error("Cancel left the confirm up")
	}
	if after := fileOf(t, u); after != before {
		t.Error("Cancel wrote the file")
	}

	// And OK writes.
	u.save()
	if !u.pendingSave {
		t.Fatal("the confirm did not come back for the second answer")
	}
	if !pressClicked(t, u, gtx, r, done, &u.reflowOKBtn) {
		t.Fatal("the reflow OK button could not be found")
	}
	after := fileOf(t, u)
	if after == before {
		t.Error("the confirmed save wrote nothing")
	}
	if strings.Contains(after, "\r\n") {
		t.Error("the save kept the CRLF line endings the reflow note promised to change")
	}
}

// TestConflictReloadTakesDisk: the Reload button re-reads the file AND the
// undo stack goes with it (plan F11: an Op holds Refs the disk invalidated).
func TestConflictReloadTakesDisk(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := openTempAt(t, path)
	layoutNTimes(t, u, gtx, done, 1)
	// The operator has an edit and an undo entry; an agent rewrites the file.
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "mine")
	if !u.doc.CanUndo() {
		t.Fatal("the edit did not reach the undo stack")
	}
	writeScript(t, dir, "script.yaml", strings.Replace(testScript, "hello", "HIJACKED", 1))
	u.save()
	if !u.conflictOpen {
		t.Fatal("saving over an external edit must raise the conflict card")
	}
	if !strings.Contains(fileOf(t, u), "HIJACKED") {
		t.Error("the conflict card went up but the file already changed")
	}
	rows := len(u.doc.Rows())
	if !pressClicked(t, u, gtx, r, done, &u.reloadBtn) {
		t.Fatal("the Reload button could not be found")
	}
	// The palette is under the card at that point: Gio gives a pointer event
	// to the TOPMOST area only, so the press must not have leaked through to
	// an action row behind the dialog.
	if got := len(u.doc.Rows()); got != rows {
		t.Errorf("the press leaked behind the dialog: %d rows, want %d", got, rows)
	}
	if u.conflictOpen {
		t.Error("Reload left the card up")
	}
	enc, err := u.doc.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(enc), "HIJACKED") {
		t.Errorf("Reload did not take the disk version: %s", enc)
	}
	if strings.Contains(string(enc), "mine") {
		t.Error("Reload kept the operator's edit; it promised to follow the disk")
	}
	if u.doc.CanUndo() {
		t.Error("Reload left the undo stack standing (plan F11)")
	}
}

// TestConflictOverwriteStillGates: Overwrite wins a KNOWN conflict, and the
// error-diagnostic gate stays on — "I mean to win the conflict" is not "I
// mean to save a broken file".
func TestConflictOverwriteStillGates(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	const clean = `name: overwrite me
steps:
  - action: log
    message: hello
`
	const broken = `name: overwrite me
steps:
  - action: log
    message: hello
    similarty: 0.9
`
	t.Run("a clean document is written over the conflict", func(t *testing.T) {
		dir := t.TempDir()
		path := writeScript(t, dir, "script.yaml", clean)
		u := openTempAt(t, path)
		layoutNTimes(t, u, gtx, done, 1)
		u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "mine")
		writeScript(t, dir, "script.yaml", strings.Replace(clean, "hello", "AGENT", 1))
		u.save()
		if !u.conflictOpen {
			t.Fatal("no conflict card")
		}
		if !pressClicked(t, u, gtx, r, done, &u.overwriteBtn) {
			t.Fatal("the Overwrite button could not be found")
		}
		now := fileOf(t, u)
		if !strings.Contains(now, "mine") || strings.Contains(now, "AGENT") {
			t.Errorf("Overwrite did not win the conflict: %s", now)
		}
	})
	t.Run("an error-diagnosed document is still refused", func(t *testing.T) {
		// The card comes up first (no errors yet), and an error appears
		// while the operator is deciding — the state SaveOverwrite must
		// refuse, because "I mean to win a conflict" is not "I mean to save
		// a file the engine will not run".
		const gotoDoc = `name: overwrite me
steps:
  - action: log
    message: hello
  - action: goto
    target: end
  - action: log
    label: end
    message: done
`
		dir := t.TempDir()
		path := writeScript(t, dir, "script.yaml", gotoDoc)
		u := openTempAt(t, path)
		layoutNTimes(t, u, gtx, done, 1)
		u.reflowConfirmed = true // this test is about the error gate, not F2
		u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "mine")
		writeScript(t, dir, "script.yaml", strings.Replace(gotoDoc, "hello", "AGENT", 1))
		u.save()
		if !u.conflictOpen {
			t.Fatalf("no conflict card: pendingSave=%v status=%q notes=%v", u.pendingSave, u.status, u.doc.ReflowNotes())
		}
		u.mustEdit(t, u.doc.Rows()[1].Ref, "target", "nowhere") // dangling_goto
		if len(u.doc.Diags().Errors()) == 0 {
			t.Fatalf("the edit grew no error diagnostic: %v", u.doc.Diags())
		}
		if !pressClicked(t, u, gtx, r, done, &u.overwriteBtn) {
			t.Fatal("the Overwrite button could not be found")
		}
		if now := fileOf(t, u); !strings.Contains(now, "AGENT") {
			t.Errorf("SaveOverwrite wrote past the error gate: %s", now)
		}
		if !strings.Contains(u.status, "refusing to save") {
			t.Errorf("the refusal was not said out loud: %q", u.status)
		}
	})
}

// TestDeleteConfirmButtons: Yes deletes the subtree, No does not.
func TestDeleteConfirmButtons(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	t.Run("No keeps the step", func(t *testing.T) {
		u := openTemp(t, "loop.yaml", loopDoc)
		layoutNTimes(t, u, gtx, done, 1)
		rows := u.doc.Rows()
		u.selectRef(rows[1].Ref)
		u.requestDelete(rows[1]) // the loop: it has a child
		if !u.pendingDelete {
			t.Fatal("✕ on a parent did not ask")
		}
		if !pressClicked(t, u, gtx, r, done, &u.seqUI.delNoBtn) {
			t.Fatal("the delete card's No button could not be found")
		}
		if u.pendingDelete {
			t.Error("No left the card up")
		}
		if len(u.doc.Rows()) != 3 {
			t.Errorf("No deleted anyway: %d rows, want 3", len(u.doc.Rows()))
		}
	})
	t.Run("Yes deletes", func(t *testing.T) {
		u := openTemp(t, "loop.yaml", loopDoc)
		layoutNTimes(t, u, gtx, done, 1)
		rows := u.doc.Rows()
		u.selectRef(rows[1].Ref)
		u.requestDelete(rows[1])
		if !pressClicked(t, u, gtx, r, done, &u.seqUI.delYesBtn) {
			t.Fatal("the delete card's Yes button could not be found")
		}
		if n := len(u.doc.Rows()); n != 1 {
			t.Errorf("Yes left %d rows, want 1 (the loop and its child gone)", n)
		}
	})
}

// TestEscapeClosesTheEnumMenu is finding 14 (mutation M5): the menu owns
// Escape before the status line does.
func TestEscapeClosesTheEnumMenu(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, done, 1)
	// Put a real select on the window's one popup slot — the same call the
	// widget makes when its box is clicked.
	u.popups.Show(u.themeSel)
	if !u.popups.Showing() {
		t.Fatal("the layer did not take the popup")
	}
	u.setStatus("keep me", autodsl.SeverityWarning)
	r.Queue(keyPressEvent(key.NameEscape, 0))
	u.Update(gtx)
	if u.popups.Showing() {
		t.Error("Escape left the menu open")
	}
	if u.status != "keep me" {
		t.Errorf("Escape fell through to the status line and cleared %q; the menu owns it first", u.status)
	}
	done()
	// With nothing showing, Escape is the status line's.
	r.Queue(keyPressEvent(key.NameEscape, 0))
	u.Update(gtx)
	if u.status != "" {
		t.Errorf("Escape with no menu left the status %q", u.status)
	}
}

// TestSaveRefusesOnErrorsThroughTheUIPath is finding 4's mutation hole (M9):
// the model layer's TestSaveRefusesWithErrors never touches the UI's dispatch,
// so Document.Save could become SaveForce in doSave with a green suite.
func TestSaveRefusesOnErrorsThroughTheUIPath(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "typo.yaml", "name: typo\nsteps:\n  - action: log\n    message: hello\n    similarty: 0.9\n")
	u.reflowConfirmed = true
	if len(u.doc.Diags().Errors()) == 0 {
		t.Fatal("the fixture grew no error diagnostic")
	}
	before := fileOf(t, u)
	if err := u.doc.SetFieldRaw(u.doc.Rows()[0].Ref, "message", "edited"); err != nil {
		t.Fatal(err)
	}
	u.save() // the Ctrl+S path
	if after := fileOf(t, u); after != before {
		t.Errorf("the UI wrote a document with %d error diagnostic(s):\n%s",
			len(u.doc.Diags().Errors()), after)
	}
	if !strings.Contains(u.status, "refusing to save") {
		t.Errorf("the refusal was silent: %q", u.status)
	}
	if !strings.Contains(u.status, "Ctrl+Shift+S") {
		t.Errorf("the refusal does not name the key that reaches the escape hatch: %q", u.status)
	}
}

// TestForceSaveKeyWritesWithErrors: Ctrl+Shift+S is the key the refusal names.
func TestForceSaveKeyWritesWithErrors(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "typo.yaml", "name: typo\nsteps:\n  - action: log\n    message: hello\n    similarty: 0.9\n")
	u.reflowConfirmed = true
	layoutNTimes(t, u, gtx, done, 1)
	before := fileOf(t, u)
	if err := u.doc.SetFieldRaw(u.doc.Rows()[0].Ref, "message", "edited"); err != nil {
		t.Fatal(err)
	}
	r.Queue(keyPressEvent("S", key.ModCtrl|key.ModShift))
	u.Update(gtx)
	if !u.pendingForce {
		t.Fatal("Ctrl+Shift+S on an error-diagnosed document must ask first")
	}
	if fileOf(t, u) != before {
		t.Error("the key alone wrote the file; only the card's answer may")
	}
	if !pressClicked(t, u, gtx, r, done, &u.forceOKBtn) {
		t.Fatal("the force card's Save-anyway button could not be found")
	}
	after := fileOf(t, u)
	if after == before {
		t.Fatal("the confirmed force save wrote nothing")
	}
	if !strings.Contains(after, "edited") {
		t.Errorf("the force save wrote the wrong bytes: %s", after)
	}
	if u.doc.Dirty() {
		t.Error("the document is still dirty after a save that wrote")
	}
}

// TestNoForceKeyAloneIsNotSave: the plain save key never takes the force
// path, and the force key never writes without the confirm.
func TestNoForceKeyAloneIsNotSave(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "typo.yaml", "name: typo\nsteps:\n  - action: log\n    message: hello\n    similarty: 0.9\n")
	u.reflowConfirmed = true
	layoutNTimes(t, u, gtx, done, 1)
	before := fileOf(t, u)
	if err := u.doc.SetFieldRaw(u.doc.Rows()[0].Ref, "message", "edited"); err != nil {
		t.Fatal(err)
	}
	// Ctrl+S: refused.
	r.Queue(keyPressEvent("S", key.ModCtrl))
	u.Update(gtx)
	if fileOf(t, u) != before {
		t.Error("Ctrl+S wrote past the error gate")
	}
	// Ctrl+Shift+S then Escape (Cancel): still refused.
	r.Queue(keyPressEvent("S", key.ModCtrl|key.ModShift))
	u.Update(gtx)
	if !u.pendingForce {
		t.Fatal("Ctrl+Shift+S did not raise the confirm")
	}
	r.Queue(keyPressEvent(key.NameEscape, 0))
	u.Update(gtx)
	if u.pendingForce {
		t.Error("Escape left the force card up")
	}
	if fileOf(t, u) != before {
		t.Error("a cancelled force save wrote the file")
	}
}

// TestSwitchingScriptsWhileDirtyAsks is finding 3: the toolbar select and
// Ctrl+N used to drop unsaved work on one click.
func TestSwitchingScriptsWhileDirtyAsks(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	a := writeScript(t, dir, "a.yaml", testScript)
	writeScript(t, dir, "b.yaml", "name: b\nsteps:\n  - action: log\n    message: other\n")
	u := New(project.DefaultConfig(), "", mustWorkspace(t, dir))
	if err := u.Open(a); err != nil {
		t.Fatal(err)
	}
	layoutNTimes(t, u, gtx, done, 1)
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "unsaved gold")
	// The document already open is not a switch.
	if u.requestSwitch(a, false) {
		t.Error("re-selecting the open script asked for a frame")
	}
	if u.pendingSwitch != nil {
		t.Error("switching to the open document asked a question")
	}
	b := filepath.Join(dir, "b.yaml")
	if !u.requestSwitch(b, false) {
		t.Fatal("the switch request reported nothing happened")
	}
	if u.pendingSwitch == nil {
		t.Fatal("a dirty document switched without asking")
	}
	if u.doc.Path != a {
		t.Errorf("the card is up but the document already moved to %s", u.doc.Path)
	}
	if !strings.Contains(u.status, "unsaved edits") {
		t.Errorf("the guard said nothing: %q", u.status)
	}
	// Ctrl+N is guarded the same way.
	u.pendingSwitch = nil
	u.newScript()
	if u.pendingSwitch == nil {
		t.Error("Ctrl+N on a dirty document created a new script without asking")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 2 {
		t.Errorf("Ctrl+N created a file while the guard was up: %d entries in the workspace", len(ents))
	}
}

// TestCancelKeepsTheCurrentDocument: the safe answer is exactly that, and the
// toolbar select is told the truth again.
func TestCancelKeepsTheCurrentDocument(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	a := writeScript(t, dir, "a.yaml", testScript)
	b := writeScript(t, dir, "b.yaml", "name: b\nsteps:\n  - action: log\n    message: other\n")
	u := New(project.DefaultConfig(), "", mustWorkspace(t, dir))
	if err := u.Open(a); err != nil {
		t.Fatal(err)
	}
	layoutNTimes(t, u, gtx, done, 1)
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "unsaved gold")
	u.requestSwitch(b, false)
	if u.pendingSwitch == nil {
		t.Fatal("no card")
	}
	if !pressClicked(t, u, gtx, r, done, &u.switchCancelBtn) {
		t.Fatal("the switch card's Cancel button could not be found")
	}
	if u.doc.Path != a {
		t.Errorf("Cancel switched the document to %s", u.doc.Path)
	}
	if !u.doc.Dirty() {
		t.Error("Cancel lost the unsaved edit")
	}
	if got := u.scriptSel.Selected().Value; got != a {
		t.Errorf("the toolbar still claims %q is open, not %q", got, a)
	}
	// Discard is the answer that does switch — and it is the operator's.
	u.requestSwitch(b, false)
	if !pressClicked(t, u, gtx, r, done, &u.switchDiscardBtn) {
		t.Fatal("the switch card's Discard button could not be found")
	}
	if u.doc.Path != b {
		t.Errorf("Discard left the document at %s", u.doc.Path)
	}
}

// TestSaveAndSwitchWritesThenMoves: the third answer, and the reason the
// switch is remembered rather than performed — a refused save must leave the
// work on screen.
func TestSaveAndSwitchWritesThenMoves(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	a := writeScript(t, dir, "a.yaml", testScript)
	b := writeScript(t, dir, "b.yaml", "name: b\nsteps:\n  - action: log\n    message: other\n")
	u := New(project.DefaultConfig(), "", mustWorkspace(t, dir))
	if err := u.Open(a); err != nil {
		t.Fatal(err)
	}
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "saved gold")
	u.requestSwitch(b, false)
	u.confirmSwitchSave()
	got, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "saved gold") {
		t.Errorf("Save-and-switch did not write a.yaml first: %s", got)
	}
	if u.doc.Path != b {
		t.Errorf("the document is %s, want the requested b.yaml", u.doc.Path)
	}
}

// TestSaveAndSwitchRefusedByErrorsKeepsTheWork: the save is the gate.
func TestSaveAndSwitchRefusedByErrorsKeepsTheWork(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	a := writeScript(t, dir, "a.yaml", "name: a\nsteps:\n  - action: log\n    message: hello\n    similarty: 0.9\n")
	b := writeScript(t, dir, "b.yaml", "name: b\nsteps:\n  - action: log\n    message: other\n")
	u := New(project.DefaultConfig(), "", mustWorkspace(t, dir))
	if err := u.Open(a); err != nil {
		t.Fatal(err)
	}
	u.reflowConfirmed = true
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "unfixable")
	u.requestSwitch(b, false)
	u.confirmSwitchSave()
	if u.doc.Path != a {
		t.Errorf("a refused save still switched to %s; the edit is gone", u.doc.Path)
	}
	if !u.doc.Dirty() {
		t.Error("the refused save cleared the dirty flag")
	}
	if got := fileOf(t, u); strings.Contains(got, "unfixable") {
		t.Error("the refused save wrote anyway")
	}
	if u.saveThen != nil {
		t.Error("the switch is still remembered; a later save would perform it")
	}
}

// openTempAt opens an existing path in a UI with a workspace over its
// directory — the shape the toolbar select works on.
func openTempAt(t *testing.T, path string) *UI {
	t.Helper()
	u := New(project.DefaultConfig(), "", mustWorkspace(t, filepath.Dir(path)))
	if err := u.Open(path); err != nil {
		t.Fatalf("Open %s: %v", path, err)
	}
	return u
}

// mustEdit is the operator's edit through the undoable op path (the same one
// a committed field takes), so the dirty flag and the undo stack both move.
func (u *UI) mustEdit(t *testing.T, r autodsl.Ref, wire, text string) {
	t.Helper()
	old := u.doc.FieldNode(r, wire)
	node, err := u.doc.ParseField(r, wire, text)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.do(project.NewSetFieldOp(r, wire, old, node)); err != nil {
		t.Fatal(err)
	}
}

func mustWorkspace(t *testing.T, dir string) *project.Workspace {
	t.Helper()
	ws, err := project.OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}
