package project

import (
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
)

// ops_test.go — plan step 14's contract: the undo stack is bounded, every op
// is a true inverse, and a stale Ref is refused instead of writing the wrong
// row.

func TestUndoRedoIsInverse(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	start, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}

	log := mustRefS(t, "steps[0]")
	wait := mustRefS(t, "steps[1]")
	_ = wait
	notify := mustRefS(t, "steps[2]")

	// 1. insert a step at the end of the root list
	if err := d.Apply(NewInsertOp(autodsl.Ref{}, 1<<30, "stop")); err != nil {
		t.Fatal(err)
	}
	// 2. set a field on an existing row
	old := d.FieldNode(log, "message")
	v, err := d.ParseField(log, "message", "HIJACKED")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Apply(NewSetFieldOp(log, "message", old, v)); err != nil {
		t.Fatal(err)
	}
	// 3. reorder (the ▲▼ path): notify to the position of log
	if err := d.Apply(NewMoveOp(notify, log)); err != nil {
		t.Fatal(err)
	}
	// After the move the wait step shifted; re-read the row list rather
	// than trusting the pre-move Ref (the UI does this every frame).
	var waitNow autodsl.Ref
	for _, r := range d.Rows() {
		if r.Action == "wait" {
			waitNow = r.Ref
		}
	}
	// 4. delete the wait step (captured as text)
	if err := d.Apply(NewDeleteOp(waitNow)); err != nil {
		t.Fatal(err)
	}
	mid, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if string(mid) == string(start) {
		t.Fatal("the four edits changed nothing; the test proves nothing")
	}

	// Undo ×4 ⇒ exactly the starting bytes.
	for i := 0; i < 4; i++ {
		if err := d.Undo(); err != nil {
			t.Fatalf("undo %d: %v", i+1, err)
		}
	}
	back, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if string(back) != string(start) {
		t.Fatalf("after 4 undos the bytes differ from the start:\n%s\n--- want ---\n%s", back, start)
	}

	// Redo ×4 ⇒ exactly the edited bytes.
	for i := 0; i < 4; i++ {
		if err := d.Redo(); err != nil {
			t.Fatalf("redo %d: %v", i+1, err)
		}
	}
	redone, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if string(redone) != string(mid) {
		t.Fatalf("after 4 redos:\n%s\n--- want ---\n%s", redone, mid)
	}
	if d.CanRedo() {
		t.Fatal("redo branch not drained")
	}
}

func TestStackIsBounded(t *testing.T) {
	d := openTempDoc(t, "name: bound\nsteps:\n  - action: log\n    message: seed\n")
	const pushes = StackLimit + 50
	for i := 0; i < pushes; i++ {
		if err := d.Apply(NewInsertOp(autodsl.Ref{}, 1<<30, "log")); err != nil {
			t.Fatal(err)
		}
	}
	if got := d.Ops().Len(); got != StackLimit {
		t.Fatalf("stack depth = %d, want the bound %d (plan F11/F23)", got, StackLimit)
	}
	// The oldest 50 were DROPPED: undoing the whole stack must leave exactly
	// 1 seed + 50 unreachable inserts.
	for d.CanUndo() {
		if err := d.Undo(); err != nil {
			t.Fatal(err)
		}
	}
	steps := len(d.Script().Steps)
	if steps != 1+pushes-StackLimit {
		t.Fatalf("steps after draining a bounded stack = %d, want %d", steps, 1+pushes-StackLimit)
	}
	// A fresh Push clears the redo branch (the undos just populated it).
	if !d.CanRedo() {
		t.Fatal("after the undos the redo branch should be full")
	}
	if err := d.Apply(NewInsertOp(autodsl.Ref{}, 0, "stop")); err != nil {
		t.Fatal(err)
	}
	if d.CanRedo() {
		t.Fatal("Push did not clear the redo branch")
	}
}

// TestStaleRefIsRefused: an op captured `steps[1]` while it was the wait
// step; an insert at index 0 (through the document, not through the op)
// shifts the rows; applying the op now must REFUSE — the kernel cannot tell
// the op which row it meant (review K12), so the op holds node identity and
// says no.
func TestStaleRefIsRefused(t *testing.T) {
	d := openTempDoc(t, cleanScript)
	wait := mustRefS(t, "steps[1]")
	old := d.FieldNode(wait, "duration")
	if old == nil || old.Value != "1s" {
		t.Fatalf("fixture lost: %v", old)
	}
	v, err := d.ParseField(wait, "duration", "9s")
	if err != nil {
		t.Fatal(err)
	}
	op := NewSetFieldOp(wait, "duration", old, v)

	// The shift: a new step BEFORE the captured row.
	if _, err := d.InsertAfter(autodsl.Ref{}, "log"); err != nil {
		t.Fatal(err)
	}
	// InsertAfter appends (index 3) — that does NOT shift steps[1]. Insert a
	// second one at the FRONT through the kernel path the UI uses: parent
	// root, index 0.
	front := NewInsertOp(autodsl.Ref{}, 0, "log")
	if err := d.Apply(front); err != nil {
		t.Fatal(err)
	}
	err = d.Apply(op)
	if err == nil {
		// And the wrong row really would have been written — say so loudly.
		t.Fatal("stale Ref accepted; the op wrote whichever row steps[1] now names")
	}
	if !strings.Contains(err.Error(), "stale") {
		t.Fatalf("error should name the staleness, got: %v", err)
	}
	// The refused op left the document untouched and unpushed (the one real
	// op is on the stack; InsertAfter and the front Apply together did that).
	if d.Ops().Len() != 1 {
		t.Fatalf("refused op was pushed anyway: depth %d", d.Ops().Len())
	}
	if n := d.FieldNode(mustRefS(t, "steps[2]"), "duration"); n == nil || n.Value != "1s" {
		t.Fatalf("the real wait step (now steps[2]) was touched: %v", n)
	}
}

func TestDeleteThenUndoRestoresEnabledFlagAndComments(t *testing.T) {
	// The copied kernel fixture (see testdata header): comments, nesting and
	// an else-branch — the shapes a re-synthesised step would lose.
	dir := t.TempDir()
	data, err := readFile("testdata/commented_script.yaml")
	if err != nil {
		t.Fatalf("read fixture copy: %v", err)
	}
	path := filepath.Join(dir, "script.yaml")
	if err := writeFile(path, data); err != nil {
		t.Fatal(err)
	}
	d, err := OpenDocument(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Make the row carry `enabled: false` BEFORE deleting, so the restore has
	// a two-state field to prove verbatim-ness with.
	loop := mustRefS(t, "steps[1]")
	if err := d.SetEnabled(loop, false); err != nil {
		t.Fatal(err)
	}
	withFlag, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}

	op := NewDeleteOp(loop)
	if err := d.Apply(op); err != nil {
		t.Fatalf("delete: %v", err)
	}
	gone, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gone), "enabled: false") {
		// the flag lived only on the deleted row, so it must be gone now
		t.Fatalf("delete left the enabled flag behind:\n%s", gone)
	}
	if err := d.Undo(); err != nil {
		t.Fatalf("undo delete: %v", err)
	}
	back, err := d.Encoded()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(back), "enabled: false") {
		t.Fatalf("the restore lost `enabled: false` (a re-synthesised step, not the captured text):\n%s", back)
	}
	for _, want := range []string{
		"# The next step is commented out, whole:",
		"action: if_found",
		"else:",
		"duration: 2s",
	} {
		if !strings.Contains(string(back), want) {
			t.Fatalf("the restore lost %q:\n%s", want, back)
		}
	}
	// Every comment line the document had before the delete is still there:
	// the restore is the CAPTURED TEXT, not a re-synthesis.
	if lost := missingCommentLines(string(withFlag), string(back)); len(lost) > 0 {
		t.Fatalf("the restore lost comment lines: %q", lost)
	}
	// The row list is back to the same shape, in the same order.
	var actions []string
	for _, r := range d.Rows() {
		actions = append(actions, r.Ref.String()+" "+r.Action)
	}
	if strings.Join(actions, ",") != "steps[0] log,steps[1] loop,steps[1]/steps[0] if_found,steps[1]/steps[0]/steps[0] click,steps[1]/steps[0]/else[0] wait,steps[2] wait" {
		t.Fatalf("rows after restore: %v", actions)
	}
}

// missingCommentLines returns the comment-only lines of before that do not
// appear anywhere in after (trimmed comparison; indentation moves, text must
// not).
func missingCommentLines(before, after string) []string {
	have := map[string]bool{}
	norm := func(l string) string {
		l = strings.TrimSpace(l)
		return strings.TrimSpace(strings.TrimPrefix(l, "- "))
	}
	for _, l := range strings.Split(after, "\n") {
		have[norm(l)] = true
	}
	var lost []string
	for _, l := range strings.Split(before, "\n") {
		t := norm(l)
		if !strings.HasPrefix(t, "#") || t == "" {
			continue
		}
		if !have[t] {
			lost = append(lost, t)
		}
	}
	return lost
}
