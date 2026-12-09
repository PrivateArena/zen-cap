package project

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
)

// document_test.go — plan steps 13's contract. All fixtures live in
// t.TempDir(); testdata/commented_script.yaml is a COPY of the kernel
// fixture (see its header) and is only ever read.

const cleanScript = `name: clean
steps:
  - action: log
    message: hello
  - action: wait
    duration: 1s
  - action: notify
    title: done
    message: bye
`

// typoScript carries the F1 shape: `similarty` is an unknown key — an ERROR
// diagnostic — so the save gate (plan F9) must refuse.
const typoScript = `name: typo
steps:
  - action: find_image
    image: nowhere.png
    similarty: 0.9
`

// dupKeyScript carries the K2 shape: the duplicate `message` key makes the
// TYPED decoder refuse the whole step while the node tree keeps it, so Rows
// and Flatten(script) disagree about both the count and the indices.
const dupKeyScript = `name: dup
steps:
  - action: log
    message: a
    message: b
  - action: wait
    duration: 1s
`

func openTempDoc(t *testing.T, content string) *Document {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "script.yaml")
	write(t, path, content)
	d, err := OpenDocument(path, "")
	if err != nil {
		t.Fatalf("OpenDocument: %v", err)
	}
	return d
}

func mustRefS(t *testing.T, s string) autodsl.Ref {
	t.Helper()
	r, err := autodsl.ParseRef(s)
	if err != nil {
		t.Fatalf("ParseRef(%q): %v", s, err)
	}
	return r
}

func TestOpenDocumentRecordsBaseHash(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	if d.Dirty() {
		t.Fatal("a freshly opened document is dirty")
	}
	// The base hash is the hash of the bytes on disk.
	onDisk, err := os.ReadFile(d.Path)
	if err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256(onDisk); d.base != want {
		t.Fatal("base hash does not match the file")
	}
	if ch, err := d.ExternalChange(); err != nil || ch {
		t.Fatalf("ExternalChange on a fresh doc = %v %v", ch, err)
	}

	// mtime is a HINT only: rewriting the SAME bytes (touch-equivalent) must
	// not report a change — the hash is the truth.
	if err := os.WriteFile(d.Path, onDisk, 0644); err != nil {
		t.Fatal(err)
	}
	if ch, err := d.ExternalChange(); err != nil || ch {
		t.Fatalf("same bytes, new mtime: ExternalChange = %v %v, want false", ch, err)
	}
	// Different bytes: true.
	write(t, d.Path, cleanScript+"  # agent was here\n")
	if ch, err := d.ExternalChange(); err != nil || !ch {
		t.Fatalf("after an external write: ExternalChange = %v %v, want true", ch, err)
	}
	// Deleted out from under us: true, no error.
	if err := os.Remove(d.Path); err != nil {
		t.Fatal(err)
	}
	if ch, err := d.ExternalChange(); err != nil || !ch {
		t.Fatalf("after delete: ExternalChange = %v %v, want true", ch, err)
	}
}

func TestSaveRefusesWithErrors(t *testing.T) {
	d := openTempDoc(t, typoScript)
	errs := d.Diags().Errors()
	if len(errs) == 0 {
		t.Fatal("fixture produced no error diagnostics; the gate has nothing to refuse")
	}
	err := d.Save()
	if err == nil {
		t.Fatal("Save succeeded despite error diagnostics (plan F9)")
	}
	if !strings.Contains(err.Error(), "unknown_key") || !strings.Contains(err.Error(), "error diagnostic") {
		t.Fatalf("error must name the count and the first code, got: %v", err)
	}
	// Nothing was written: the file still holds the original bytes.
	onDisk, _ := os.ReadFile(d.Path)
	if string(onDisk) != typoScript {
		t.Fatalf("the refused save touched the file:\n%s", onDisk)
	}
	// SaveForce is the operator's escape hatch: it writes, and the result is
	// still a file the engine can load.
	if err := d.SaveForce(); err != nil {
		t.Fatalf("SaveForce: %v", err)
	}
	if d.Dirty() {
		t.Fatal("still dirty after SaveForce")
	}
	if _, _, err := autodsl.LoadScript(d.Path, d.Dir); err != nil {
		t.Fatalf("SaveForce wrote an unloadable file: %v", err)
	}
}

func TestSaveIsAtomicAndRefusesOnExternalEdit(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	sel := mustRefS(t, "steps[0]")
	if err := d.SetFieldRaw(sel, "message", "edited"); err != nil {
		t.Fatal(err)
	}
	if !d.Dirty() {
		t.Fatal("an edit did not set dirty")
	}
	if err := d.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if d.Dirty() {
		t.Fatal("Save did not clear dirty")
	}
	// The file now holds exactly what Encoded() promised.
	out, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := os.ReadFile(d.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != string(out) {
		t.Fatalf("saved bytes differ from Encoded():\n%s\nvs\n%s", onDisk, out)
	}
	// No tmp survived the rename (F32 on the happy path).
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(d.Path), "*.autopad-tmp"))
	if len(leftovers) != 0 {
		t.Fatalf("tmp leftovers: %v", leftovers)
	}
	if ch, _ := d.ExternalChange(); ch {
		t.Fatal("ExternalChange true right after our own save")
	}

	// The F3 leg: an agent rewrites the file; the next Save must ErrConflict
	// and must NOT touch the agent's bytes.
	write(t, d.Path, cleanScript+"# agent inserted this line\n")
	if ch, err := d.ExternalChange(); err != nil || !ch {
		t.Fatalf("ExternalChange missed the agent write: %v %v", ch, err)
	}
	err = d.Save()
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Save over an external edit = %v, want ErrConflict", err)
	}
	again, _ := os.ReadFile(d.Path)
	if string(again) != cleanScript+"# agent inserted this line\n" {
		t.Fatalf("the refused save overwrote the agent's bytes:\n%s", again)
	}
	// SaveForce is refused by the SAME hash check — force never means "stomp".
	if err := d.SaveForce(); !errors.Is(err, ErrConflict) {
		t.Fatalf("SaveForce bypassed the conflict gate: %v", err)
	}
}

func TestSaveOverwriteWinsAKnownConflict(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	if err := d.SetFieldRaw(mustRefS(t, "steps[0]"), "message", "mine"); err != nil {
		t.Fatal(err)
	}
	write(t, d.Path, cleanScript+"# agent rewrote the file\n")
	if err := d.Save(); !errors.Is(err, ErrConflict) {
		t.Fatalf("Save = %v, want ErrConflict", err)
	}
	// The confirmed Overwrite edge (plan §6 Conflict → "Overwrite") writes.
	if err := d.SaveOverwrite(); err != nil {
		t.Fatalf("SaveOverwrite: %v", err)
	}
	onDisk, _ := os.ReadFile(d.Path)
	out, _ := d.Encoded()
	if string(onDisk) != string(out) || d.Dirty() {
		t.Fatalf("Overwrite did not land: dirty=%v bytes differ=%v", d.Dirty(), string(onDisk) != string(out))
	}
	// The agent's line is gone BY DESIGN (the operator confirmed it) — but
	// only through SaveOverwrite, never through Save/SaveForce (covered in
	// TestSaveIsAtomicAndRefusesOnExternalEdit).
}

// TestSaveRemovesTmpOnFailure forces the failure AFTER the tmp path is in
// play: a stale, read-only `.<stem>.yaml.autopad-tmp` makes the open fail
// with EACCES (deterministic, cannot hang), and the failure path must remove
// that stale tmp (plan F32) and leave the script untouched.
func TestSaveRemovesTmpOnFailure(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	if err := d.SetFieldRaw(mustRefS(t, "steps[0]"), "message", "dirty edit"); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(filepath.Dir(d.Path), "."+filepath.Base(d.Path)+tmpSuffix)
	write(t, tmp, "stale bytes from a crashed session")
	if err := os.Chmod(tmp, 0444); err != nil {
		t.Fatal(err)
	}
	err := d.Save()
	if err == nil {
		t.Fatal("Save succeeded over a stale read-only tmp")
	}
	if _, statErr := os.Stat(tmp); !os.IsNotExist(statErr) {
		t.Fatalf("the failure path left the tmp behind (plan F32): %v", statErr)
	}
	if !d.Dirty() {
		t.Fatal("a failed save cleared dirty")
	}
}

func TestSavedFileIsLoadableByTheEngine(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	// A real edit through the undoable path plus a nested insert.
	if err := d.Apply(NewInsertOp(mustRefS(t, "steps[1]"), 0, "click")); err != nil {
		t.Fatal(err)
	}
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]/steps[0]"), "x", "10"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]/steps[0]"), "y", "20"); err != nil {
		t.Fatal(err)
	}
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	script, scriptDir, err := autodsl.LoadScript(d.Path, filepath.Dir(d.Path))
	if err != nil {
		t.Fatalf("the engine cannot load what the GUI saved: %v", err)
	}
	if len(script.Steps) != 3 {
		t.Fatalf("top-level steps = %d, want 3", len(script.Steps))
	}
	kid := script.Steps[1].Steps
	if len(kid) != 1 || kid[0].Action != "click" {
		t.Fatalf("nested insert lost: %+v", kid)
	}
	if scriptDir != filepath.Dir(d.Path) {
		t.Fatalf("scriptDir = %q", scriptDir)
	}
}

func TestReloadClearsUndoAndReanchors(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	sel := mustRefS(t, "steps[1]") // the wait step
	old := d.FieldNode(sel, "duration")
	v, err := d.ParseField(sel, "duration", "3s")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Apply(NewSetFieldOp(sel, "duration", old, v)); err != nil {
		t.Fatal(err)
	}
	if !d.CanUndo() {
		t.Fatal("Apply did not populate the undo stack")
	}

	// An agent rewrites the file: it prepends a step, so the old selection
	// (steps[1]) is now at steps[2].
	agent := `name: clean
steps:
  - action: log
    message: agent prepended
  - action: log
    message: hello
  - action: wait
    duration: 1s
  - action: notify
    title: done
    message: bye
`
	write(t, d.Path, agent)

	newSel, err := d.Reload(sel)
	if err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if d.CanUndo() || d.Ops().Len() != 0 {
		t.Fatal("Reload kept the undo stack — plan §6: an external rewrite invalidates every Ref an Op holds")
	}
	if d.Dirty() {
		t.Fatal("Reload left the document dirty")
	}
	if newSel.String() != "steps[2]" {
		t.Fatalf("re-anchored selection = %s, want steps[2] (the wait step moved)", newSel)
	}
	if st, ok := autodsl.Resolve(d.Script(), newSel); !ok || st.Action != "wait" {
		t.Fatalf("the re-anchored selection names %+v", st)
	}
}

// TestRowsMatchSourceRowsNotFlatten is the K2 guard: with a duplicate key the
// decoder DROPS the step, so Flatten(script) lists the surviving wait step as
// steps[0] while the NODE tree (what Rows uses, what every write accepts)
// knows it as steps[1]. Rows() must be the second list — and the dropped row
// must surface as an undecodable_step error that blocks the save.
func TestRowsMatchSourceRowsNotFlatten(t *testing.T) {
	d := openTempDoc(t, dupKeyScript)

	flat := autodsl.Flatten(d.Script())
	if len(flat) == 0 || flat[0].String() != "steps[0]" {
		t.Fatalf("Flatten(script) = %v — the fixture must show the shifted list", flat)
	}
	rows := d.Rows()
	if len(rows) != 1 {
		t.Fatalf("Rows() = %d rows, want 1 (the dropped row is refused, not silently shifted)", len(rows))
	}
	if rows[0].Ref.String() != "steps[1]" {
		t.Fatalf("Rows()[0].Ref = %s; Rows is being built from Flatten, not the source (K2)", rows[0].Ref)
	}
	if rows[0].Action != "wait" {
		t.Fatalf("row action = %q, want wait", rows[0].Action)
	}
	if !d.Diags().Has("undecodable_step") {
		t.Fatalf("no undecodable_step diagnostic: %v", d.Diags())
	}
	if err := d.Save(); err == nil {
		t.Fatal("Save succeeded while the kernel says a row is not editable")
	}
	// And writing through the FLATTEN ref (the wrong one) must be refused,
	// while the Rows ref works — proof that Rows is the addressable list.
	if err := d.SetFieldRaw(mustRefS(t, "steps[0]"), "duration", "9s"); err == nil {
		t.Fatal("SetField on the shifted Flatten ref was accepted")
	}
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]"), "duration", "9s"); err != nil {
		t.Fatalf("SetField on the Rows ref: %v", err)
	}
}

func TestRowFieldsComeFromTheKernel(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	rows := d.Rows()
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	if rows[0].Depth != 1 {
		t.Fatalf("top-level depth = %d, want 1 (Ref.Depth counts hops)", rows[0].Depth)
	}
	if rows[0].Summary == "" {
		t.Fatalf("Summary not taken from ActionSpecFor: %+v", rows[0])
	}
	if !rows[0].Enabled {
		t.Fatal("a step without `enabled:` must report Enabled (D4: nil means enabled)")
	}
	// SetEnabled false → the row says so, through the ParseFieldValue gate.
	if err := d.SetEnabled(rows[1].Ref, false); err != nil {
		t.Fatal(err)
	}
	rows = d.Rows()
	if rows[1].Enabled {
		t.Fatal("SetEnabled(false) did not reach the row")
	}
	st, _ := autodsl.Resolve(d.Script(), rows[1].Ref)
	if st.Enabled == nil || *st.Enabled {
		t.Fatal("SetEnabled did not write the node")
	}
	if err := d.SetEnabled(rows[1].Ref, true); err != nil {
		t.Fatal(err)
	}
	if !d.Rows()[1].Enabled {
		t.Fatal("SetEnabled(true) did not reach the row")
	}
}

func TestHasChildrenTellsTheTruthThroughAliases(t *testing.T) {
	src := `name: branch
steps:
  - action: loop
    count: 2
    steps:
      - action: log
        message: kid
  - action: loop
    count: 1
`
	d := openTempDoc(t, src)
	rows := d.Rows()
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 (loop, its child, the childless loop — Walk order)", len(rows))
	}
	if !rows[0].HasChildren || rows[0].Depth != 1 {
		t.Fatalf("parent loop row wrong: %+v", rows[0])
	}
	if rows[1].Ref.String() != "steps[0]/steps[0]" || rows[1].Depth != 2 {
		t.Fatalf("child row wrong: %+v", rows[1])
	}
	if rows[2].HasChildren {
		t.Fatalf("the childless loop reports children: %+v", rows[2])
	}
}

func TestInsertAfterAndChild(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	// No selection ⇒ append to the root list.
	r, err := d.InsertAfter(autodsl.Ref{}, "stop")
	if err != nil {
		t.Fatal(err)
	}
	if r.String() != "steps[3]" {
		t.Fatalf("append with no selection = %s, want steps[3]", r)
	}
	// After steps[0] ⇒ index 1 of the same list.
	r2, err := d.InsertAfter(mustRefS(t, "steps[0]"), "log")
	if err != nil {
		t.Fatal(err)
	}
	if r2.String() != "steps[1]" {
		t.Fatalf("InsertAfter(steps[0]) = %s", r2)
	}
	// Child of the wait step (steps[2] after the insert? the wait moved) —
	// insert as FIRST child of a fresh loop row instead.
	loop, err := d.InsertAfter(autodsl.Ref{}, "loop")
	if err != nil {
		t.Fatal(err)
	}
	kid, err := d.InsertChild(loop, autodsl.BranchSteps, "click")
	if err != nil {
		t.Fatal(err)
	}
	if kid.String() != loop.String()+"/steps[0]" {
		t.Fatalf("InsertChild = %s", kid)
	}
}

func TestSetFieldRawIsTheGate(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	// A duration the engine cannot parse must never reach the node.
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]"), "duration", "banana"); err == nil {
		t.Fatal("bad duration accepted")
	}
	// Empty text is ClearField's job (plan F22: a half-typed field must not
	// silently delete).
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]"), "duration", ""); err == nil {
		t.Fatal("empty text silently cleared the key")
	}
	// Unknown wire.
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]"), "similarty", "0.5"); err == nil {
		t.Fatal("unknown wire accepted (F1 must be visible, not writable-through)")
	}
	// A good value lands.
	if err := d.SetFieldRaw(mustRefS(t, "steps[1]"), "duration", "2500ms"); err != nil {
		t.Fatal(err)
	}
	if n := d.FieldNode(mustRefS(t, "steps[1]"), "duration"); n == nil || n.Value != "2500ms" {
		t.Fatalf("value not written: %v", n)
	}
	// A dotted wire (the step-13 kernel addition) reaches the inspector.
	d2 := openTempDoc(t, cleanScript)
	if err := d2.SetFieldRaw(mustRefS(t, "steps[0]"), "window.title", "term"); err != nil {
		t.Fatalf("dotted SetFieldRaw: %v", err)
	}
	if n := d2.FieldNode(mustRefS(t, "steps[0]"), "window.title"); n == nil || n.Value != "term" {
		t.Fatalf("dotted FieldNode = %v", n)
	}
	var found bool
	for _, k := range d2.KeysNested(mustRefS(t, "steps[0]"), "window") {
		if k.Name == "window.title" && k.Known {
			found = true
		}
	}
	if !found {
		t.Fatal("KeysNested did not list window.title")
	}
}

func TestTemplateOfFindsTheCrop(t *testing.T) {
	root := repoRootFromTest(t)
	dir := t.TempDir()
	// Copy the shipped crop INTO the temp workspace (automations/ is read-only
	// input; the copy is what the test reads).
	data, err := os.ReadFile(filepath.Join(root, "automations", "templates", "save_december_crop.png"))
	if err != nil {
		t.Skipf("shipped crop not readable: %v", err)
	}
	write(t, filepath.Join(dir, "templates", "save_december_crop.png"), string(data))
	write(t, filepath.Join(dir, "script.yaml"), `name: t
steps:
  - action: find_image
    image: templates/save_december_crop.png
    scale_ref: 682
`)
	d, err := OpenDocument(filepath.Join(dir, "script.yaml"), dir)
	if err != nil {
		t.Fatal(err)
	}
	info, ok := d.TemplateOf(mustRefS(t, "steps[0]"))
	if !ok || info.Err != nil || info.W != 112 || info.H != 20 {
		t.Fatalf("TemplateOf = %+v ok=%v", info, ok)
	}
	v := ScaleCard(info, 682, 372)
	if v.RenderedW != 61 || v.Band != "ok" {
		t.Fatalf("scale card from TemplateOf = %+v, want 61 px ok", v)
	}
}
