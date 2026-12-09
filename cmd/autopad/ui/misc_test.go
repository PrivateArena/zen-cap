package ui

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"autodsl"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"

	"autopad/project"
)

// misc_test.go — the smaller review findings, each pinned by the behaviour it
// complains about: 6 (Alt+↑/↓ could not fail), 7 (nothing ever asked for a
// repaint), 10 (the scale card's capture-width link), 11 (the dirty+external
// warning could be deleted green), 12 (a read-only row still looked editable),
// 13 (Ctrl+N piled up templates, Ctrl+S rewrote a clean file).

// TestAltDownMovesTheRowAndTheSelection is finding 6: the old assertion
// (`after[0].Action == before && after[1].Action == ""`) could not be
// satisfied, so a no-op moveSel and a move to the wrong index both passed.
func TestAltDownMovesTheRowAndTheSelection(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, done, 1)
	before := u.doc.Rows()
	u.selectRef(before[0].Ref)
	r.Queue(keyPressEvent(key.NameDownArrow, key.ModAlt))
	u.Update(gtx)
	after := u.doc.Rows()
	if len(after) != 3 {
		t.Fatalf("reorder lost rows: %d", len(after))
	}
	if after[0].Action == before[1].Action && after[1].Action == before[0].Action {
		// the swap the key promises
	} else {
		t.Errorf("Alt+Down did not swap rows 1 and 2: before [%s %s %s], after [%s %s %s]",
			before[0].Action, before[1].Action, before[2].Action,
			after[0].Action, after[1].Action, after[2].Action)
	}
	// The selection follows the MOVED row (moveOp.Target()), not the row that
	// slid into the hole.
	if !u.sel.Equal(after[1].Ref) {
		t.Errorf("the selection is %s, want %s (the moved row's new position)", u.sel, after[1].Ref)
	}
	if got, want := after[1].Action, before[0].Action; got != want {
		t.Errorf("the selection names %q, want the moved %q", got, want)
	}
	// Alt+Up puts it back.
	r.Queue(keyPressEvent(key.NameUpArrow, key.ModAlt))
	u.Update(gtx)
	again := u.doc.Rows()
	if again[0].Action != before[0].Action || again[1].Action != before[1].Action {
		t.Errorf("Alt+Up did not undo Alt+Down: [%s %s]", again[0].Action, again[1].Action)
	}
	if !u.sel.Equal(again[0].Ref) {
		t.Errorf("after Alt+Up the selection is %s, want %s", u.sel, again[0].Ref)
	}
}

// TestPollIsScheduledNotEventDriven is finding 7: the frame used to wait for
// the operator's mouse for every state change, including the two-second
// external-change poll. Gio's mechanism is a COMMAND — op.InvalidateCmd{At:}
// (op/op.go:98) executed through gtx.Execute — and the router reports the
// deadline it was given (input.Router.WakeupTime).
func TestPollIsScheduledNotEventDriven(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	gtx.Now = now

	// Pass 1: the poll is overdue (no poll has ever run), so the frame both
	// polls and asks for an immediate redraw.
	if !u.Update(gtx) {
		t.Fatal("the first pass did not run the poll")
	}
	at, want := r.WakeupTime()
	if !want {
		t.Fatal("Update asked the window for no frame at all")
	}
	if !at.IsZero() {
		t.Errorf("a pass that changed state asked to wake at %v, want the zero time (now)", at)
	}
	if !u.lastPoll.Equal(now) {
		t.Errorf("lastPoll = %v, want %v", u.lastPoll, now)
	}
	// Pass 2, same instant: nothing happened, so the ONLY request is the
	// timer for the next poll. This is the line the mutation test is about —
	// delete the At: scheduling and an idle window never polls again.
	if u.Update(gtx) {
		t.Error("a second pass at the same instant changed nothing and said it did")
	}
	at, want = r.WakeupTime()
	if !want {
		t.Fatal("an idle window asked for no frame: the external-change poll can never fire")
	}
	if !at.Equal(now.Add(pollEvery)) {
		t.Errorf("the next poll is scheduled for %v, want %v", at, now.Add(pollEvery))
	}
	// And the scheduled frame really does poll: the agent rewrites the file,
	// the clock reaches the deadline, and NO input arrives.
	writeScript(t, filepath.Dir(u.doc.Path), "three.yaml", strings.Replace(threeSteps, "bye", "AGENT-EDITED", 1))
	gtx.Now = now.Add(pollEvery)
	if !u.Update(gtx) {
		t.Fatal("the scheduled frame did not poll")
	}
	enc, err := u.doc.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(enc), "AGENT-EDITED") {
		t.Errorf("the scheduled poll did not follow the disk: %s", enc)
	}
}

// TestDirtyExternalChangeWarnsAndKeepsTheFile is finding 11 (mutation M8):
// the "keep mine" half of the external-change contract had no test at all.
func TestDirtyExternalChangeWarnsAndKeepsTheFile(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	gtx.Now = now
	layoutNTimes(t, u, gtx, done, 1) // the first poll runs here, on a clean file
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "mine")
	// The agent rewrites the file behind the operator's back.
	writeScript(t, filepath.Dir(u.doc.Path), "three.yaml", strings.Replace(threeSteps, "bye", "AGENT-EDITED", 1))
	onDisk, err := os.ReadFile(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	gtx.Now = now.Add(pollEvery) // the scheduled frame arrives; nobody touched the mouse
	u.Update(gtx)
	if !strings.Contains(u.status, "changed on disk while you have unsaved edits") {
		t.Errorf("the dirty+external case was silent: status = %q", u.status)
	}
	if u.statusSev != autodsl.SeverityWarning {
		t.Errorf("the warning is reported as %s", u.statusSev)
	}
	still, err := os.ReadFile(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(still) != string(onDisk) {
		t.Error("the poll touched the file: the operator's edits and the agent's are both on disk")
	}
	if !u.doc.Dirty() {
		t.Error("the poll cleared the dirty flag; the edit is still unsaved")
	}
	// Ctrl+S reports the conflict instead of choosing a winner.
	u.reflowConfirmed = true
	u.save()
	if !u.conflictOpen {
		t.Errorf("saving a dirty document over an external change did not ask: %q", u.status)
	}
	after, err := os.ReadFile(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(onDisk) {
		t.Error("the conflict card is up but the file already changed")
	}
}

// TestSaveDoesNotRewriteACleanDocument is finding 13: Ctrl+S used to rename
// the file over itself, moving the mtime and telling every watcher that
// something happened.
func TestSaveDoesNotRewriteACleanDocument(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	before, err := os.Stat(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond) // so a same-millisecond rewrite is visible
	u.save()
	after, err := os.Stat(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Errorf("Ctrl+S on a clean document rewrote the file: mtime %v → %v", before.ModTime(), after.ModTime())
	}
	if !strings.Contains(u.status, "nothing to save") {
		t.Errorf("the clean save said nothing useful: %q", u.status)
	}
	// A dirty document still writes.
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "now saved")
	u.save()
	if !strings.Contains(u.status, "saved") {
		t.Errorf("the dirty save reported %q", u.status)
	}
}

// TestCtrlNReusesTheUntouchedTemplate is finding 13's other half: each press
// used to leave another `name: untitled` file behind.
func TestCtrlNReusesTheUntouchedTemplate(t *testing.T) {
	_, _, done := testGtx(t)
	defer done()
	dir := t.TempDir()
	u := New(project.DefaultConfig(), "", mustWorkspace(t, dir))
	u.newScript()
	first := u.DocPath()
	if _, err := os.Stat(first); err != nil {
		t.Fatal(err)
	}
	u.newScript() // the same untouched template: no second file, no second open
	if got := u.DocPath(); got != first {
		t.Errorf("the second Ctrl+N opened %s instead of keeping %s", got, first)
	}
	if n := countYamls(t, dir); n != 1 {
		t.Errorf("%d scripts in the workspace after two presses on an untouched template", n)
	}
	// Once the template has been edited (or saved under a real name) the
	// next press is a genuine new script — and on unsaved work it asks first.
	u.mustEdit(t, u.doc.Rows()[0].Ref, "message", "work in progress")
	u.newScript()
	if u.pendingSwitch == nil {
		t.Error("Ctrl+N over unsaved work did not ask")
	}
	u.discardSwitch()
	if n := countYamls(t, dir); n != 2 {
		t.Errorf("%d scripts after a discarded switch and a real new script", n)
	}
	if u.doc.Dirty() {
		t.Error("the new document is dirty before the operator touched it")
	}
}

func countYamls(t *testing.T, dir string) int {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			n++
		}
	}
	return n
}

// TestScaleCardFollowsCaptureWidth is finding 10: the card used to be able to
// freeze on a hard-coded 372 and the "documented numbers" test could not see
// it, because it set that same figure on the frame. Every row here types the
// width into the field the operator types into, and the expected line is the
// one the plan §14 item 4 and AGENTS.md quote (×0.545 → 61 px · ok for a
// 682-px reference at 372, ×0.310 → 35 px · out for a 1200-px reference,
// ×0.186 → 21 px · out at 2000).
func TestScaleCardFollowsCaptureWidth(t *testing.T) {
	dir, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	const doc = `name: scale
steps:
  - action: find_image
    image: save_december_crop.png
    scale_ref: %s
`
	cases := []struct {
		scaleRef, typed, want string
		band                  string
	}{
		{"682", "372", "\u00d70.545 \u2192 61 px \u00b7 ok", "ok"},
		{"1200", "372", "\u00d70.310 \u2192 35 px \u00b7 out", "out"},
		{"2000", "372", "\u00d70.186 \u2192 21 px \u00b7 out", "out"},
		{"682", "1200", "\u00d71.760 \u2192 197 px \u00b7 ok", "ok"},
	}
	for _, tc := range cases {
		name := "scale_ref " + tc.scaleRef + " at " + tc.typed + " px"
		t.Run(name, func(t *testing.T) {
			path := writeScript(t, t.TempDir(), "scale.yaml", fmt.Sprintf(doc, tc.scaleRef))
			d, err := project.OpenDocument(path, dir)
			if err != nil {
				t.Fatalf("OpenDocument: %v", err)
			}
			u := New(project.DefaultConfig(), "", nil)
			u.SetDocument(d)
			r := selectRow(t, u, 0)
			u.inspUI.captureEd.SetText(tc.typed)
			u.commitCaptureWidth()
			f := u.scaleCardFacts(r)
			if f.CaptureW != atoi(tc.typed) {
				t.Errorf("the card shows capture width %d, want the %s that was just committed", f.CaptureW, tc.typed)
			}
			if got := scaleVerdictLine(f.Verdict); got != tc.want {
				t.Errorf("the verdict line = %q, want %q", got, tc.want)
			}
			if f.Verdict.Band != tc.band {
				t.Errorf("band = %s, want %s", f.Verdict.Band, tc.band)
			}
			// The width is an authoring assumption, not a byte of the file.
			if d.Dirty() {
				t.Error("committing a capture width dirtied the document")
			}
		})
	}
	// SetCaptureWidth itself never dirties either (mutation M20), and an
	// unparsable field changes nothing at all — including the card.
	path := writeScript(t, t.TempDir(), "scale.yaml", fmt.Sprintf(doc, "682"))
	d, err := project.OpenDocument(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	u := New(project.DefaultConfig(), "", nil)
	u.SetDocument(d)
	r := selectRow(t, u, 0)
	if err := d.SetCaptureWidth(2000); err != nil {
		t.Fatal(err)
	}
	if d.Dirty() {
		t.Error("SetCaptureWidth dirtied the document")
	}
	u.captureW = 372
	u.inspUI.captureEd.SetText("wide")
	u.commitCaptureWidth()
	if u.captureW != 372 {
		t.Errorf("an unparsable width moved the card to %d", u.captureW)
	}
	if got := scaleVerdictLine(u.scaleCardFacts(r).Verdict); !strings.Contains(got, "0.545") {
		t.Errorf("the card did not keep the last width it applied: %s", got)
	}
	if !strings.Contains(u.status, "whole number") {
		t.Errorf("the unparsable width was silent: %q", u.status)
	}
	if d.Dirty() {
		t.Error("a refused capture width dirtied the document")
	}
}

// TestInspectorIsReadOnlyForAnAliasRow is finding 12's UX half: the kernel
// refuses every write to an alias (or merged) step, so the form must not
// render widgets that promise otherwise.
func TestInspectorIsReadOnlyForAnAliasRow(t *testing.T) {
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
	alias := parseRefT(t, "steps[2]")
	if u.doc.ReadOnlyReason(alias) == "" {
		t.Fatal("the kernel does not call this row read-only; the fixture is wrong")
	}
	selectRow(t, u, 2)
	if len(u.inspUI.by) != 0 {
		t.Errorf("the form offered %d editable field(s) (%v) for a step the kernel refuses to write",
			len(u.inspUI.by), u.inspUI.order)
	}
	why := ""
	for _, row := range u.inspUI.rows {
		if row.Note != "" {
			why = row.Note
			break
		}
	}
	if !strings.Contains(why, "alias") {
		t.Errorf("no row says why the form is read-only (first note: %q)", why)
	}
	// And the pane still says which step it is.
	if len(u.inspUI.rows) == 0 {
		t.Fatal("the form is empty; the operator cannot tell what they are looking at")
	}
	if u.inspUI.rows[0].Label == "" {
		t.Error("the action header row is missing")
	}
}

func atoi(s string) int {
	v, _ := strconv.Atoi(s)
	return v
}

// TestEveryListIsVertical is the bug a screenshot found and no headless test
// could: layout.List's zero Axis is layout.Horizontal (gioui
// layout/layout.go:69), so a List declared as a struct field and never
// configured lays its children out SIDE BY SIDE. Every pane in this window is
// such a field, so the real window drew step #1, #2 and #3 on one line and
// left the rest of the pane empty — which is also why a pointer sweep down the
// "sequence pane" hit nothing: there was nothing there below the first line.
func TestEveryListIsVertical(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	layoutNTimes(t, u, gtx, done, 1)
	for name, axis := range map[string]layout.Axis{
		"paletteList":   u.paletteList.Axis,
		"seqList":       u.seqList.Axis,
		"probList":      u.probList.Axis,
		"inspectorList": u.inspectorList.Axis,
		"sourceList":    u.sourceList.Axis,
	} {
		if axis != layout.Vertical {
			t.Errorf("u.%s is laid out on the %s axis; every scroll region in this window is a column", name, axis)
		}
	}
	// The behaviour the axis buys: three rows in an 800 px-tall pane are all
	// on screen (a horizontal list fits one of them, they are ~400 px wide).
	if u.seqList.Position.Count != 3 {
		t.Errorf("the sequence pane shows %d of 3 rows at once", u.seqList.Position.Count)
	}
}

// TestFlexedSpaceReportsItsBox pins the spacer the status overlay and the
// toolbar hang their alignment on (see flexedSpace: a zero-size answer leaves
// the following children at the axis start, which is where the status line was
// being painted — over the toolbar, not at the bottom of the window).
func TestFlexedSpaceReportsItsBox(t *testing.T) {
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Constraints: layout.Exact(image.Pt(640, 200)),
	}
	if got := flexedSpace(gtx); got.Size != image.Pt(640, 200) {
		t.Errorf("the spacer reported %v for a 640×200 box; Flex would then advance by that, not by the space", got.Size)
	}
	// And the frame still lays out with it: the status strip is drawn, the
	// panes are not resized (TestStatusOverlayDoesNotResizePanes owns the
	// second half of that promise).
	_, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	u.setStatus("a status line", autodsl.SeverityInfo)
	layoutOnce(t, u, gtx)
}
