package ui

import (
	"reflect"
	"strings"
	"testing"

	"autodsl"
	"gioui.org/io/key"
	selects "github.com/gunir/gio-select"
)

// problems_source_test.go — plan step 20's dock and mirror, plus the two
// cross-pane jumps (§7's click contracts), headless.

const typoDoc = `name: diags
steps:
  - action: click
    x: 1
    y: 2
    similarty: 0.9
  - action: goto
    target: no_such_label
`

// firstDiag returns the first diagnostic matching code with a non-zero Ref.
func firstDiag(t *testing.T, u *UI, code string) autodsl.Diagnostic {
	t.Helper()
	for _, d := range u.doc.Diags() {
		if d.Code == code && !d.Ref.IsZero() {
			return d
		}
	}
	t.Fatalf("no %s diagnostic with a Ref in %v", code, u.doc.Diags())
	return autodsl.Diagnostic{}
}

func TestSortDiagnosticsPutsErrorsFirst(t *testing.T) {
	d := func(sev autodsl.Severity, line int, ref, code, msg string) autodsl.Diagnostic {
		return autodsl.Diagnostic{Severity: sev, Line: line, Message: msg, Code: code,
			Ref: parseRefT(t, ref), ListIndex: -1}
	}
	in := autodsl.Diagnostics{
		d(autodsl.SeverityInfo, 3, "steps[0]", "x", "info line 3"),
		d(autodsl.SeverityWarning, 9, "steps[1]", "x", "warn line 9"),
		d(autodsl.SeverityError, 0, "steps[2]", "x", "error, no line (script-level)"),
		d(autodsl.SeverityError, 5, "steps[1]", "x", "error line 5"),
		d(autodsl.SeverityError, 2, "steps[0]", "x", "error line 2"),
	}
	got := sortDiagnostics(in)
	wantOrder := []string{
		"error line 2",
		"error line 5",
		"error, no line (script-level)", // Line 0 sorts LAST within its severity
		"warn line 9",
		"info line 3",
	}
	for i, w := range wantOrder {
		if got[i].Message != w {
			t.Errorf("position %d = %q, want %q (full: %v)", i, got[i].Message, w, msgs(got))
		}
	}
	// The input is untouched: Document.Diags hands out the document's own
	// list, and a sort that re-ordered it in place would silently change what
	// the save gate and the sequence chips walk.
	if in[0].Message != "info line 3" {
		t.Errorf("sortDiagnostics reordered the caller's slice: %v", msgs(in))
	}
}

func msgs(ds autodsl.Diagnostics) []string {
	out := make([]string, len(ds))
	for i, x := range ds {
		out[i] = x.Message
	}
	return out
}

// TestDiagnosticClickSelectsRow (§7): clicking a dock row moves the
// selection to the diagnostic's Ref, and that Ref is one the sequence pane
// actually lists (the round-trip the plan names as the done-when).
func TestDiagnosticClickSelectsRow(t *testing.T) {
	u := openTemp(t, "diags.yaml", typoDoc)
	d := firstDiag(t, u, autodsl.CodeUnknownKey)
	var listed bool
	for _, r := range u.doc.Positions() {
		if r.Equal(d.Ref) {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("the diagnostic's Ref %s is not in Positions() — the dock would select a phantom row", d.Ref)
	}
	u.clickDiagnostic(d)
	if !u.sel.Equal(d.Ref) {
		t.Errorf("click selected %s, want %s", u.sel, d.Ref)
	}
	// The source pane got the line too (the dock's other half).
	if d.Line > 0 && u.srcUI.focusLine != d.Line {
		t.Errorf("focusLine = %d, want %d", u.srcUI.focusLine, d.Line)
	}
}

// TestJumpToProblemsSelectsDiagnostic: the sequence chip's jump focuses the
// FIRST finding of the row in the dock (highlight + scroll request) and
// leaves the selection on that row.
func TestJumpToProblemsSelectsDiagnostic(t *testing.T) {
	u := openTemp(t, "diags.yaml", typoDoc)
	d := firstDiag(t, u, autodsl.CodeUnknownKey)
	u.selectRef(autodsl.Ref{})
	if !u.jumpToProblems(d.Ref) {
		t.Fatal("jumpToProblems found nothing for a row that has the diagnostic")
	}
	if !u.sel.Equal(d.Ref) {
		t.Errorf("the jump left the selection on %s", u.sel)
	}
	f := u.probUI.focused
	if f < 0 {
		t.Fatal("the dock did not focus a row")
	}
	got := u.problemsVisible()[f]
	if !got.Ref.Equal(d.Ref) {
		t.Errorf("focused row is %s, want the jumped Ref %s", got.Ref, d.Ref)
	}
	if u.probUI.pendingScroll != f {
		t.Errorf("pendingScroll = %d, want %d (the dock must bring it into view)", u.probUI.pendingScroll, f)
	}
	// updateProblemSelection keeps the highlight on the selection's findings.
	u.updateProblemSelection()
	if u.probUI.focused < 0 || !u.problemsVisible()[u.probUI.focused].Ref.Equal(u.sel) {
		t.Error("updateProblemSelection lost the selected row's finding")
	}
	if !u.jumpToProblems(parseRefT(t, "steps[1]")) {
		t.Error("the goto row's dangling_goto did not answer the jump either")
	}
}

// TestSourcePaneDoesNotRebuildOnKeystroke (F22): the mirror is gated by the
// Encode() hash, so a keystroke in the inspector — which writes nothing —
// cannot rewrite the pane (no SetText, no rebuilt lines, no stolen caret);
// a real commit, which changes the bytes, must.
func TestSourcePaneDoesNotRebuildOnKeystroke(t *testing.T) {
	u := openTemp(t, "three.yaml", threeSteps)
	u.cfg.SourcePaneOpen = true
	u.refreshSource()
	shown := u.srcUI.shown
	linesPtr := slicePtr(u.srcUI.lines)
	if shown == [32]byte{} {
		t.Fatal("the pane never hashed anything")
	}
	// A keystroke: text changes, validation runs, NOTHING is written.
	selectRow(t, u, 0)
	fe := mustEditor(t, u, "message")
	fe.ed.SetText("hell")
	u.validateField(fe)
	u.refreshSource()
	if u.srcUI.shown != shown {
		t.Error("a keystroke re-hashed the document — the pane would re-SetText and steal the caret")
	}
	if slicePtr(u.srcUI.lines) != linesPtr {
		t.Error("the line list was rebuilt on a keystroke")
	}
	// A commit: the bytes change, the pane follows.
	u.commitField(fe)
	u.refreshSource()
	if u.srcUI.shown == shown {
		t.Fatal("a committed edit did NOT refresh the mirror")
	}
	if !strings.Contains(strings.Join(u.srcUI.lines, "\n"), "hell") {
		t.Errorf("the mirror still shows the old bytes:\n%s", strings.Join(u.srcUI.lines, "\n"))
	}
}

func slicePtr(s []string) uintptr {
	if len(s) == 0 {
		return 0
	}
	return reflect.ValueOf(s).Pointer()
}

// TestCtrlAltSTogglesSourcePane: the key needs its own filter (Required:
// ModCtrl, Optional: ModAlt — matching rejects extra modifiers), flips
// cfg.SourcePaneOpen, and persists nothing else.
func TestCtrlAltSTogglesSourcePane(t *testing.T) {
	gtx, r, done := testGtx(t)
	u := openTemp(t, "three.yaml", threeSteps)
	u.Update(gtx)
	u.Layout(gtx)
	done() // the frame registers the key filters
	if u.cfg.SourcePaneOpen {
		t.Fatal("the dock starts closed by default")
	}
	r.Queue(keyPressEvent("S", key.ModCtrl|key.ModAlt))
	u.Update(gtx)
	if !u.cfg.SourcePaneOpen {
		t.Fatal("Ctrl+Alt+S did not open the source dock")
	}
	done()
	r.Queue(keyPressEvent("S", key.ModCtrl|key.ModAlt))
	u.Update(gtx)
	if u.cfg.SourcePaneOpen {
		t.Error("Ctrl+Alt+S did not close it again")
	}
	// Plain Ctrl+S is still SAVE, not the toggle: with the reflow gate off
	// and a clean doc it saves (dirty was false, so no write happened but
	// no toggle either — the observable is that the dock did NOT open).
	u.reflowConfirmed = true
	done()
	r.Queue(keyPressEvent("S", key.ModCtrl))
	u.Update(gtx)
	if u.cfg.SourcePaneOpen {
		t.Error("Ctrl+S opened the dock — the two bindings collided")
	}
}

// TestTargetFieldEditorsRejectOutOfRange (plan F20): typing 99999 into
// target.vfb_width shows the target_bounds refusal on EVERY keystroke and
// commits NOTHING; a value inside the range commits through the kernel and
// the source pane follows.
func TestTargetFieldEditorsRejectOutOfRange(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "three.yaml", threeSteps)
	u.Update(gtx) // builds the meta pane (syncMeta runs in the update pass)
	mf := u.metaUI.by["target.vfb_width"]
	if mf == nil {
		t.Fatalf("the meta pane has no target.vfb_width row: %v", u.metaUI.order)
	}
	mf.ed.SetText("99999")
	u.updateMeta(gtx) // the keystroke: validation, no write
	if !strings.Contains(mf.err, "target_bounds") {
		t.Errorf("keystroke verdict = %q, want it to name target_bounds", mf.err)
	}
	u.commitMetaField(mf) // Enter anyway: the gate must hold
	if u.doc.ScriptField("target.vfb_width") != "" {
		t.Error("an out-of-range value was written")
	}
	if u.doc.Dirty() {
		t.Error("the refused commit dirtied the document")
	}
	// In range: writes, and the block decodes with the value.
	mf.ed.SetText("1280")
	u.updateMeta(gtx)
	if mf.err != "" {
		t.Fatalf("1280 refused: %q", mf.err)
	}
	u.commitMetaField(mf)
	if got := u.doc.ScriptField("target.vfb_width"); got != "1280" {
		t.Fatalf("target.vfb_width = %q, want 1280", got)
	}
	if !u.doc.Dirty() {
		t.Error("a valid script-level edit did not dirty the document")
	}
	enc, err := u.doc.Encoded()
	if err != nil || !strings.Contains(string(enc), "vfb_width: 1280") {
		t.Errorf("the encode does not carry the edit:\n%s (%v)", enc, err)
	}
	// And the whole frame lays out with the meta pane above the form.
	u.Layout(gtx)
}

// TestMetaPaneNameAndWindowKeys: name and window.{title,class} commit through
// the dotted/flat script wires, empty text clears (removing an emptied window:
// with it), and the pane re-seeds from the document — but never while a field
// is live (the caret rule at script level).
func TestMetaPaneNameAndWindowKeys(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	const doc = `name: meta
window:
  title: keep
steps:
  - action: log
    message: hi
`
	u := openTemp(t, "meta.yaml", doc)
	u.Update(gtx)
	s := &u.metaUI
	if !s.built {
		t.Fatal("the meta pane did not build")
	}
	name := s.by["name"]
	name.ed.SetText("renamed")
	u.updateMeta(gtx)
	u.commitMetaField(name)
	if u.doc.ScriptField("name") != "renamed" {
		t.Fatalf("name = %q", u.doc.ScriptField("name"))
	}
	title := s.by["window.title"]
	if title.ed.Text() != "keep" {
		t.Fatalf("window.title seeded %q", title.ed.Text())
	}
	title.ed.SetText("")
	u.updateMeta(gtx) // keystroke: empty is not an error, it is a clear-pending
	u.commitMetaField(title)
	if u.doc.ScriptFieldPresent("window.title") {
		t.Error("empty text did not clear window.title")
	}
	if u.doc.ScriptFieldPresent("window") {
		t.Error("the emptied window: block survived the last sub-key clear")
	}
	// The caret rule: a LIVE field is never re-seeded from behind.
	nm := s.by["name"]
	nm.ed.SetText("hal") // typed, uncommitted (live)
	nm.live = true
	if err := u.doc.SetScriptField("name", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	u.syncMeta()
	if nm.ed.Text() != "hal" {
		t.Errorf("the live buffer was overwritten by the reseed: %q", nm.ed.Text())
	}
	// Once left alone, the next sync follows the document again.
	nm.live = false
	u.syncMeta()
	if nm.ed.Text() != "elsewhere" {
		t.Errorf("the reseed never caught up: %q", nm.ed.Text())
	}
}

// TestTargetTypeSelectWritesCanonical: the box offers names AND aliases; an
// alias in the file stays selectable (SetIndexQuiet — no phantom user
// change), and choosing an alias writes the canonical backend name.
func TestTargetTypeSelectWritesCanonical(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	const doc = `name: tsel
target:
  type: android
steps:
  - action: log
    message: hi
`
	u := openTemp(t, "tsel.yaml", doc)
	u.Update(gtx)
	mf := u.metaUI.by["target.type"]
	if mf == nil || mf.sel == nil {
		t.Fatal("target.type has no select")
	}
	// The seed found the alias entry (the file's spelling is offered).
	if got := mf.sel.Selected().Value; got != "android" {
		t.Errorf("the box seeded %q, want the file's alias", got)
	}
	items := mf.sel.Items()
	var idxAdb, idxXvfb = -1, -1
	for i, it := range items {
		switch it.Value {
		case "adb":
			idxAdb = i
		case "xvfb":
			idxXvfb = i
		}
	}
	if idxAdb < 0 || idxXvfb < 0 {
		t.Fatalf("the box must offer both canonical names and aliases: %v", items)
	}
	// A programmatic write must NOT mark a user change (gio-select quiet set).
	mf.sel.SetIndexQuiet(idxAdb)
	if mf.sel.Update(gtx) {
		t.Error("SetIndexQuiet reported a user change — the pane would write behind the operator")
	}
	// A real choice: an ALIAS entry; the wire gets the canonical name.
	mf.sel.SetIndex(idxFind(t, items, "xvfb"))
	if !mf.sel.Update(gtx) {
		t.Fatal("SetIndex did not report a user change")
	}
	u.commitMetaSelect(mf)
	if got := u.doc.ScriptField("target.type"); got != "vfb" {
		t.Errorf("chose the alias xvfb, stored %q — want the canonical vfb", got)
	}
}

func idxFind(t *testing.T, items []selects.Item, value string) int {
	t.Helper()
	for i, it := range items {
		if it.Value == value {
			return i
		}
	}
	t.Fatalf("no item %q", value)
	return 0
}

// TestSourceDockScrollsLongFile: the mirror lays out ONE row per logical line
// through the stored List, so a long file scrolls (Position survives) and the
// row count is the line count, not a wrap count (decision 3).
func TestSourceDockScrollsLongFile(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	var b strings.Builder
	b.WriteString("name: long\nsteps:\n")
	for i := 0; i < 60; i++ {
		b.WriteString("  - action: log\n    message: line-carrying step text that is itself quite long so a wrapping renderer would drift\n")
	}
	u := openTemp(t, "long.yaml", b.String())
	u.cfg.SourcePaneOpen = true
	u.Update(gtx)
	u.sourceDock(gtx)
	done()
	if u.sourceList.Position.Length <= 0 {
		t.Fatal("the source pane did not lay out through u.sourceList")
	}
	// 60 steps × 2 lines + 2 header lines.
	if len(u.srcUI.lines) != 122 {
		t.Errorf("lines = %d, want one row per logical line (122)", len(u.srcUI.lines))
	}
	// A jump to line 100 moves the stored List's position (the wantLine
	// mechanism the diagnostic click uses).
	u.focusSourceLine(100)
	u.sourceDock(gtx)
	if u.sourceList.Position.First < 50 {
		t.Errorf("Position.First = %d after a jump to line 100 — the scroll request did not apply",
			u.sourceList.Position.First)
	}
}

// TestProblemsDockLaysOutThroughList keeps TestListsAreStoredOnUI honest from
// the step-20 side: the dock's rows go through u.probList (a Flex would not
// scroll a long error list).
func TestProblemsDockLaysOutThroughList(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "diags.yaml", typoDoc)
	u.Update(gtx)
	u.Layout(gtx)
	if u.probList.Position.Length <= 0 {
		t.Error("the problems dock did not lay out through u.probList")
	}
}
