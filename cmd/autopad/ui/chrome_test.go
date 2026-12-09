package ui

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
	"gioui.org/layout"
	"gioui.org/widget"

	"autopad/project"
)

// truncate_test + chrome contract. All headless (plan F34).

// widthRunes is the test's width model: 8 px per rune. Deterministic, and
// wide enough that word boundaries are the only interesting decision.
func widthRunes(s string) int { return 8 * len([]rune(s)) }

func TestTruncateRealEllipsisNoMidWordClip(t *testing.T) {
	text := "Poll for a match and run steps on a hit"
	// fits "Poll for a match" + ellipsis (16 runes + 1) but not "and":
	got := truncateWidth(text, 8*(16+1), widthRunes)
	if got != "Poll for a match…" {
		t.Errorf("word-boundary cut: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("no real ellipsis: %q", got)
	}
	if strings.Contains(got, "and") {
		t.Errorf("cut past the fitted word: %q", got)
	}
	// a mid-word cut is the exact bug: "matche…" must never come out.
	if strings.Contains(got, "matche") {
		t.Errorf("mid-word clip: %q", got)
	}
}

func TestTruncateZeroWidthSafe(t *testing.T) {
	if got := truncateWidth("anything at all", 0, widthRunes); got != "" {
		t.Errorf("zero width must answer the empty string, got %q", got)
	}
	if got := truncateWidth("anything at all", -50, widthRunes); got != "" {
		t.Errorf("negative width must answer the empty string, got %q", got)
	}
	// too narrow even for the ellipsis: still the empty string, never "…".
	if got := truncateWidth("anything", 1, widthRunes); got != "" {
		t.Errorf("sub-ellipsis width: %q", got)
	}
}

func TestTruncateKeepsWholeTextAndCutsLongWords(t *testing.T) {
	if got := truncateWidth("short", 8*5, widthRunes); got != "short" {
		t.Errorf("text that fits must come back untouched: %q", got)
	}
	// a single word longer than the width falls back to a rune cut — the
	// alternative (the empty string) would hide the path entirely.
	got := truncateWidth("supercalifragilistic", 8*10, widthRunes)
	if !strings.HasSuffix(got, "…") || len([]rune(got)) != 10 {
		t.Errorf("long-word fallback: %q", got)
	}
}

// TestTruncateUsesTheRealShaper drives u.truncate through the layout metrics
// so the shaper measurement (not the test's fake) is exercised too.
func TestTruncateUsesTheRealShaper(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := New(project.DefaultConfig(), "", nil)
	full := "Block until a condition holds, instead of the agent polling over HTTP."
	cut := u.truncate(gtx, full, 40)
	if cut == full {
		t.Errorf("40px cannot hold the whole sentence: %q", cut)
	}
	if !strings.HasSuffix(cut, "…") && cut != "" {
		t.Errorf("expected a measured ellipsis cut, got %q", cut)
	}
	if got := u.truncate(gtx, full, 100000); got != full {
		t.Errorf("an unlimited width must return the text: %q", got)
	}
}

// TestGhostButtonNeverGrowsTheRow is the regression the narrow-window
// screenshot caught: a button squeezed to near-zero width wrapped its label
// glyph-on-glyph and stretched a 30px sequence row to 124px. One line,
// always.
func TestGhostButtonNeverGrowsTheRow(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := New(project.DefaultConfig(), "", nil)
	for _, w := range []int{0, 4, 12, 40} {
		g := gtx
		g.Constraints = layout.Constraints{Max: gtx.Constraints.Max}
		g.Constraints.Min = image.Point{}
		g.Constraints.Max.X = w
		var b widget.Clickable
		d := u.ghostButton(&b, "duplicate step", "⎘", "some tip", true, nil)(g)
		if d.Size.Y > gtx.Dp(40) {
			t.Errorf("width %d: button is %d px tall (row-breaking)", w, d.Size.Y)
		}
	}
}

// TestTargetKeyAddRemoveRoundTrip walks the redesigned TARGET block's door:
// a key the script does not set is not present; revealing it and committing
// writes it through the same gate the editor uses; emptying it removes it
// again (the add/remove round trip the wall-of-absents replaced).
func TestTargetKeyAddRemoveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rt.yaml")
	if err := os.WriteFile(path, []byte("name: round trip\nsteps:\n  - action: wait\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	u.syncMeta()
	if u.doc.ScriptFieldPresent("target.port") {
		t.Fatal("the fixture must start without target.port")
	}
	// reveal (the + button's model path) and commit through the field.
	u.metaUI.reveal("target.port")
	mf := u.metaUI.by["target.port"]
	if mf == nil {
		t.Fatal("no meta field for target.port")
	}
	mf.ed.SetText("5900")
	mf.live = true
	u.commitMetaField(mf)
	if got := u.doc.ScriptField("target.port"); got != "5900" {
		t.Fatalf("commit wrote %q", got)
	}
	if !u.doc.Dirty() {
		t.Error("a real write must dirty the document")
	}
	// an out-of-range port must refuse (the same gate as typing):
	mf.ed.SetText("70000")
	mf.live = true
	u.commitMetaField(mf)
	if got := u.doc.ScriptField("target.port"); got != "5900" {
		t.Errorf("the bounds gate let 70000 through: %q", got)
	}
	// empty text clears the key again — the remove half of the round trip.
	mf.ed.SetText("")
	mf.live = true
	u.commitMetaField(mf)
	if u.doc.ScriptFieldPresent("target.port") {
		t.Error("clearing did not remove the key")
	}
	// add again after the remove (the round trip twice): the script-meta
	// commit path is Document.SetScriptField, not an undoable step op — the
	// contract is present → absent → present, asserted directly.
	mf.ed.SetText("5901")
	mf.live = true
	u.commitMetaField(mf)
	if got := u.doc.ScriptField("target.port"); got != "5901" {
		t.Errorf("re-add wrote %q", got)
	}
}

// TestInspectorSectionsAreGrouped pins the fixed section order and the
// required-first rule inside Step.
func TestInspectorSectionsAreGrouped(t *testing.T) {
	spec, ok := autodsl.ActionSpecFor("find_image")
	if !ok {
		t.Fatal("no find_image spec")
	}
	rows := fieldRows(spec, []autodsl.Key{{Name: "action", Known: true}, {Name: "scale_ref", Known: true}, {Name: "similarity", Known: true}})
	if got := sectionOf("label", false); got != secIdentity {
		t.Errorf("label section %q", got)
	}
	if got := sectionOf("scale_ref", false); got != secAdvanced {
		t.Errorf("scale_ref section %q", got)
	}
	if got := sectionOf("similarty", true); got != secKeys {
		t.Errorf("an unknown key section %q", got)
	}
	lines := sectionLines(rows)
	if len(lines) == 0 || lines[0].row == nil || lines[0].row.Wire != "action" {
		t.Fatal("the action header must lead the form, before any section title")
	}
	if len(lines) < 2 || lines[1].header != secIdentity {
		t.Fatalf("the Identity title must follow the action header, got %+v", lines[1])
	}
	// every header appears at most once, and sections follow sectionOrder.
	seen := map[string]bool{}
	last := -1
	for _, ln := range lines {
		if ln.header == "" {
			continue
		}
		if seen[ln.header] {
			t.Errorf("section %q opened twice", ln.header)
		}
		seen[ln.header] = true
		idx := -1
		for i, sec := range sectionOrder {
			if sec == ln.header {
				idx = i
			}
		}
		if idx < last {
			t.Errorf("section %q out of order", ln.header)
		}
		last = idx
	}
	// find_image's required image field leads the Step section.
	var firstStep string
	for _, ln := range lines {
		if ln.row != nil && ln.row.Section == secStep && firstStep == "" {
			firstStep = ln.row.Wire
		}
	}
	if firstStep != "image" {
		t.Errorf("the required image field must lead Step, got %q", firstStep)
	}
}

// TestNotSetFieldRevealsWithoutWriting: the + on a `key — not set` line must
// show the editor and write nothing.
func TestNotSetFieldRevealsWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rev.yaml")
	if err := os.WriteFile(path, []byte("name: reveal\nsteps:\n  - action: wait\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	rows := u.doc.Rows()
	u.sel = rows[0].Ref
	u.syncInspectors()
	if u.inspUI.revealed["duration"] {
		t.Fatal("a fresh selection reveals nothing")
	}
	u.revealField("duration")
	if !u.inspUI.revealed["duration"] {
		t.Error("reveal did not take")
	}
	if u.doc.Dirty() {
		t.Error("the + wrote bytes: reveal must not dirty the document")
	}
	if u.doc.FieldNode(u.sel, "duration") != nil {
		t.Error("reveal must not create the key")
	}
	// the reveal is per-selection: moving clears it.
	u.inspUI.clear()
	if u.inspUI.revealed["duration"] {
		t.Error("clear() must drop the reveal set")
	}
}

// TestLayoutNarrowWithSelection lays the whole frame out at a small width
// with a selected row: the chrome must survive a squeezed window (the tall
// selection block was drawn by a row that grew; this pins "it cannot").
func TestLayoutNarrowWithSelection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "narrow.yaml")
	body := "name: narrow\nsteps:\n  - action: wait\n    duration: 1s\n  - action: if_found\n    scale_ref: 682\n    region: TR\n    steps:\n      - action: wait\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatal(err)
	}
	u.sel = u.doc.Rows()[1].Ref
	// 900×600 is the brief's narrow case; 420×300 is the squeeze floor the
	// chrome still holds at. Below that the toolbar's selects (a third-party
	// widget with no MaxLines knob) wrap their text and eat the pane row —
	// documented in the README, not papered over.
	for _, size := range [][2]int{{900, 600}, {420, 300}} {
		gtx, _, done := testGtx(t)
		gtx.Constraints = layout.Exact(image.Point{X: size[0], Y: size[1]})
		u.Update(gtx)
		d := u.Layout(gtx)
		if d.Size.X == 0 || d.Size.Y == 0 {
			t.Fatalf("%v: frame laid out %v", size, d.Size)
		}
		if u.lastPaneSize.Y <= 0 {
			t.Fatalf("%v: pane row collapsed to %v (frame %v)", size, u.lastPaneSize, d.Size)
		}
		done()
	}
}

// TestPlusButtonIsReachableByThePointer drives the real input path: the + of
// a not-set script key must answer a synthetic press through the router
// (same helper the dialog contract uses), and the reveal must show the
// editor without writing.
func TestPlusButtonIsReachableByThePointer(t *testing.T) {
	gtx, r, done := testGtx(t)
	defer done()
	u := openTemp(t, "plus.yaml", "name: plus\nsteps:\n  - action: wait\n")
	layoutNTimes(t, u, gtx, done, 2)
	btn := u.metaUI.revealBtns["target.port"]
	if btn == nil {
		t.Fatal("the + widget was never built (row not drawn?)")
	}
	if !pressClicked(t, u, gtx, r, done, btn) {
		t.Fatal("the router found no press area for the + button")
	}
	if !u.metaUI.revealed["target.port"] {
		t.Error("the press did not reveal the field")
	}
	if u.doc.Dirty() {
		t.Error("the + wrote bytes")
	}
}
