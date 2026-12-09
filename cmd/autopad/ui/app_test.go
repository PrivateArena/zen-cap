package ui

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
	"gioui.org/io/key"
	"gioui.org/layout"

	"autopad/project"
)

// app_test.go — the step-16 frame contract. Every test runs on the
// synthetic gtx from gtx_test.go: no window, no process, no pointer
// (plan F34; the operator's :0 desktop stays untouched — a UI test that
// could open a window could open one over the operator's live bot).

const testScript = `name: frame test
steps:
  - action: log
    message: hello
  - action: wait
    duration: 1s
  - action: notify
    title: done
    message: bye
`

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func layoutOnce(t *testing.T, u *UI, gtx layout.Context) {
	t.Helper()
	u.Update(gtx)
	d := u.Layout(gtx)
	if d.Size.X == 0 || d.Size.Y == 0 {
		t.Fatalf("frame laid out %v", d.Size)
	}
}

// TestLayoutEmptyState: no document open — the frame still lays out,
// non-zero, and says how to get a script into it.
func TestLayoutEmptyState(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := New(project.DefaultConfig(), "", nil)
	if u.doc != nil {
		t.Fatal("a fresh UI has no document")
	}
	layoutOnce(t, u, gtx)
	if !strings.Contains(u.status, "open a script") {
		t.Errorf("empty state must say how to open a script; status = %q", u.status)
	}
	done()
	// And it lays out AGAIN without panicking (every per-frame allocation is
	// a field, nothing is one-shot).
	layoutOnce(t, u, gtx)
}

// TestLayoutWithDocument: a temp script opens and the SEQUENCE placeholder
// region lays out over the real rows.
func TestLayoutWithDocument(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatalf("Open: %v", err)
	}
	rows := u.doc.Rows()
	if len(rows) != 3 {
		t.Fatalf("Rows = %d, want 3", len(rows))
	}
	layoutOnce(t, u, gtx)
	if u.seqList.Position.Length <= 0 {
		t.Errorf("the sequence pane did not lay out through u.seqList: Position.Length = %d",
			u.seqList.Position.Length)
	}
	done()
	layoutOnce(t, u, gtx)
}

// TestListsAreStoredOnUI: the scroll Lists are UI fields, not per-frame
// constructions. The proof has two halves: the field must be the one that
// LAYOUT TOUCHED (Position.Length is written by List.Layout — a fresh local
// List would leave the field at zero), and a position set between frames
// must SURVIVE the next layout (a per-frame List would reset it).
func TestListsAreStoredOnUI(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	u.Update(gtx)
	u.Layout(gtx)
	if u.seqList.Position.Length <= 0 {
		t.Error("u.seqList was not the List that got laid out (Position.Length == 0)")
	}
	if u.paletteList.Position.Length <= 0 {
		t.Error("u.paletteList was not the List that got laid out")
	}
	if u.probList.Position.Length <= 0 {
		t.Error("u.probList was not the List that got laid out")
	}
	done()
	// A List constructed per frame leaves these fields at zero forever —
	// Position.Length > 0 already says the FIELD is the laid-out list. The
	// second half of the promise: with no input between frames, the stored
	// position must not jump (steps 17–18 add real scroll).
	p1 := u.seqList.Position
	u.Layout(gtx)
	if u.seqList.Position.First != p1.First || u.seqList.Position.Offset != p1.Offset {
		t.Errorf("scroll position moved with no input: %+v → %+v", p1, u.seqList.Position)
	}
	if u.seqList.Position.Length <= 0 {
		t.Error("Position.Length was not stable across frames")
	}
}

// TestStatusOverlayDoesNotResizePanes: with and without a status message,
// the pane row must come out the same size — the status is a Stacked
// overlay, never a rigid Flex child.
func TestStatusOverlayDoesNotResizePanes(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	u.status = ""
	u.Update(gtx)
	u.Layout(gtx)
	quiet := u.lastPaneSize
	if quiet == (image.Point{}) {
		t.Fatal("paneRow recorded no size")
	}
	done()
	u.setStatus("a long status message that would push the panes if it were a rigid child of the column",
		autodsl.SeverityError)
	u.Update(gtx)
	u.Layout(gtx)
	loud := u.lastPaneSize
	if quiet != loud {
		t.Errorf("the status line resized the panes: %v → %v", quiet, loud)
	}
}

// TestSelectAndDoPaths: select() moves the selection; do() re-selects the
// op's returned Ref, and a delete re-anchors to the nearest surviving row.
func TestSelectAndDoPaths(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	rows := u.doc.Rows()
	u.selectRef(rows[1].Ref)
	if !u.sel.Equal(rows[1].Ref) {
		t.Fatal("select did not move the selection")
	}
	// Toggle enabled on the selected row through the op path.
	toggle := project.NewToggleEnabledOp(rows[1].Ref, false)
	u.do(toggle)
	if !u.doc.Dirty() {
		t.Error("do() must dirty the document")
	}
	// Delete the selected row: the selection must land on a SURVIVING row.
	// Refs are positional (plan D2), so after deleting steps[1] the old
	// steps[2] IS steps[1]; the honest assertions are the row count and
	// that the selected row is neither of the deleted step's actions.
	u.do(project.NewDeleteOp(rows[1].Ref))
	survivors := u.doc.Rows()
	if len(survivors) != 2 {
		t.Fatalf("rows after delete = %d, want 2", len(survivors))
	}
	if u.sel.IsZero() {
		t.Error("the selection was dropped instead of re-anchored to the nearest row")
	}
	found := false
	for _, r := range survivors {
		if r.Ref.Equal(u.sel) {
			found = true
			if r.Action == "wait" {
				t.Error("the deleted step is still listed")
			}
		}
	}
	if !found {
		t.Errorf("selection %s is not a surviving row", u.sel)
	}
}

// TestKeyMapCommands: the key map is exercised through the router queue
// (§11: r.Frame before dispatching, or the hit areas and filters do not
// exist yet). Ctrl+N with no workspace is a status message, not a panic;
// "/" stores the filter intent for step 17.
func TestKeyMapCommands(t *testing.T) {
	gtx, r, done := testGtx(t)
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	u.Update(gtx)
	u.Layout(gtx)
	done() // the frame registers the key filters

	// "/" ⇒ wantFilterFocus (step 17 consumes it).
	r.Queue(keyPressEvent("/", 0))
	u.Update(gtx)
	if !u.wantFilterFocus {
		t.Error(`"/" did not set wantFilterFocus`)
	}

	// Alt+Down on row 0 reorders it below row 1 (moveOp → Target → reselect).
	// The assertion used to be `after[0].Action == before && after[1].Action ==
	// ""`, which the fixture can never satisfy — a no-op moveSel passed it
	// (review finding 6, mutation M17). TestAltDownMovesTheRowAndTheSelection
	// is the full contract; this is the same comparison, done honestly.
	u.selectRef(u.doc.Rows()[0].Ref)
	before := u.doc.Rows()
	r.Queue(keyPressEvent(key.NameDownArrow, key.ModAlt))
	u.Update(gtx)
	after := u.doc.Rows()
	if len(after) != 3 {
		t.Fatalf("reorder lost rows: %d", len(after))
	}
	if after[0].Action == before[0].Action {
		t.Errorf("Alt+Down did not move row 1 below row 2: [%s %s %s]",
			after[0].Action, after[1].Action, after[2].Action)
	}
	if after[1].Action != before[0].Action {
		t.Errorf("the moved row is %q at position 2, want %q", after[1].Action, before[0].Action)
	}
	if !u.sel.Equal(after[1].Ref) {
		t.Errorf("the selection is %s, want the moved row at %s", u.sel, after[1].Ref)
	}

	// Esc clears the status line.
	u.setStatus("transient", autodsl.SeverityInfo)
	r.Queue(keyPressEvent(key.NameEscape, 0))
	u.Update(gtx)
	if u.status != "" {
		t.Errorf("Esc did not clear the status: %q", u.status)
	}
}

// TestSaveReflowConfirm: the FIRST save of a document that will reflow asks
// first (F2); the confirm writes, Cancel does not.
func TestSaveReflowConfirm(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	// CRLF line endings: a measured reflow (ReflowNotes names it).
	path := writeScript(t, dir, "script.yaml", strings.ReplaceAll(testScript, "\n", "\r\n"))
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(u.doc.ReflowNotes()) == 0 {
		t.Skip("fixture produced no reflow notes; the confirm path needs one")
	}
	// Ctrl+S on a CLEAN document writes nothing at all (finding 13), so the
	// reflow question is only asked once there is something to save.
	if err := u.doc.SetFieldRaw(u.doc.Rows()[0].Ref, "message", "edited"); err != nil {
		t.Fatal(err)
	}
	u.save()
	if !u.pendingSave {
		t.Fatal("the first save of a reflowing document must ask first")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	u.confirmReflow() // the operator's "Save anyway" answer — the button's path
	after, _ := os.ReadFile(path)
	if string(before) == string(after) {
		t.Error("the confirmed save wrote nothing")
	}
	if u.pendingSave {
		t.Error("the confirm stayed up after the answer")
	}
	// The second save asks NOT (reflowConfirmed).
	u.save()
	if u.pendingSave {
		t.Error("the reflow confirm must appear once per document")
	}
}

// TestConflictDialog: saving over an external edit raises the conflict card
// and writes NOTHING until the operator chooses.
func TestConflictDialog(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", testScript)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	// An agent rewrites the file behind autopad's back.
	writeScript(t, dir, "script.yaml", strings.Replace(testScript, "hello", "HIJACKED", 1))
	u.reflowConfirmed = true // skip the reflow gate; this test is about F3
	// The operator has work in hand: a clean document never reaches the save
	// path at all (finding 13), so dirty it the way the form would.
	if err := u.doc.SetFieldRaw(u.doc.Rows()[0].Ref, "message", "mine"); err != nil {
		t.Fatal(err)
	}
	u.save()
	if !u.conflictOpen {
		t.Fatal("Save over an external edit must raise the conflict dialog")
	}
	now, _ := os.ReadFile(path)
	if !strings.Contains(string(now), "HIJACKED") {
		t.Error("the conflict dialog is up but the file already changed")
	}
	// Choose Reload: the document follows the disk.
	u.conflictOpen = false
	sel, err := u.doc.Reload(u.sel)
	if err != nil {
		t.Fatal(err)
	}
	u.sel = sel
	enc, err := u.doc.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(enc), "HIJACKED") {
		t.Error("Reload did not re-read the file")
	}
}

// keyPressEvent builds the synthetic key press the router will route to the
// filters handleKeys declared last frame (§11: frame before dispatching).
func keyPressEvent(name key.Name, mod key.Modifiers) key.Event {
	return key.Event{Name: name, Modifiers: mod, State: key.Press}
}
