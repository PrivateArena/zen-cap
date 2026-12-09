package project

import (
	"errors"
	"fmt"

	"autodsl"

	"gopkg.in/yaml.v3"
)

// Op is one undoable edit. Apply runs the edit (and is what Redo re-runs);
// Undo inverts it. Both verify the Refs the op captured against the CURRENT
// tree first and return a descriptive error rather than writing to a shifted
// row — the kernel cannot tell a stale Ref from a live one by name alone
// (review K12), so the op holds the node identity it captured and refuses
// when the Ref now names a different step.
type Op interface {
	Apply(*Document) error
	Undo(*Document) error
	Describe() string    // for the status bar / undo tooltip
	Target() autodsl.Ref // the row the UI should select afterwards
}

// Stack is the undo/redo pair. Push drops the OLDEST entry past limit (plan
// F11/F23: a long session must not grow unbounded, and dropping the oldest
// undo is the only end that never corrupts the newest one).
type Stack struct {
	undo, redo []Op
	limit      int
}

// StackLimit is the plan's bound (E4).
const StackLimit = 200

// NewStack builds a stack; limit <= 0 means StackLimit.
func NewStack(limit int) *Stack {
	if limit <= 0 {
		limit = StackLimit
	}
	return &Stack{limit: limit}
}

// Push records an applied op and drops the redo branch (a fresh edit
// invalidates "redo" by definition).
func (s *Stack) Push(o Op) {
	s.undo = append(s.undo, o)
	if len(s.undo) > s.limit {
		// Keep the newest `limit` entries: drop from the FRONT.
		trim := len(s.undo) - s.limit
		s.undo = append(s.undo[:0], s.undo[trim:]...)
	}
	s.redo = s.redo[:0]
}

// Len is the undo depth; RedoLen the redo depth.
func (s *Stack) Len() int     { return len(s.undo) }
func (s *Stack) RedoLen() int { return len(s.redo) }

// Undo inverts and moves the op to the redo branch. On a failed inverse the
// stack is left untouched (a half-undone stack is worse than a refused key
// press).
func (s *Stack) Undo(d *Document) error {
	if len(s.undo) == 0 {
		return errors.New("project: nothing to undo")
	}
	o := s.undo[len(s.undo)-1]
	if err := o.Undo(d); err != nil {
		return err
	}
	s.undo = s.undo[:len(s.undo)-1]
	s.redo = append(s.redo, o)
	return nil
}

// Redo re-applies and moves the op back.
func (s *Stack) Redo(d *Document) error {
	if len(s.redo) == 0 {
		return errors.New("project: nothing to redo")
	}
	o := s.redo[len(s.redo)-1]
	if err := o.Apply(d); err != nil {
		return err
	}
	s.redo = s.redo[:len(s.redo)-1]
	s.undo = append(s.undo, o)
	return nil
}

// Clear empties both branches — the Reload path (plan §6: an external
// rewrite invalidates every Ref an Op holds).
func (s *Stack) Clear() {
	s.undo, s.redo = nil, nil
}

// ---------------------------------------------------------------------------
// the stale-Ref guard
// ---------------------------------------------------------------------------

// checkLive refuses to write when r no longer names the step node the op
// captured (pointer identity through the kernel index — SameNode's rule,
// observable from outside via StepNode). want == nil only asks "does r
// still resolve at all".
func checkLive(d *Document, r autodsl.Ref, want *yaml.Node) error {
	cur, err := d.src.StepNode(r)
	if err != nil {
		return fmt.Errorf("project: stale ref %s: %w", r, err)
	}
	if want != nil && cur != want {
		return fmt.Errorf("project: stale ref %s: the step there is not the one this operation captured (the rows shifted?); refusing to write", r)
	}
	return nil
}

// ---------------------------------------------------------------------------
// insert
// ---------------------------------------------------------------------------

type insertOp struct {
	parent  autodsl.Ref
	branch  autodsl.Branch
	at      int
	action  string
	newRef  autodsl.Ref // the Ref the kernel returned (K12: store the result)
	liveRef autodsl.Ref // == newRef after Apply; what Target and Undo address
}

// NewInsertOp inserts `action` at index `at` of parent's `steps` list
// (parent zero ⇒ the script's root list; the op is applied by Document.Apply).
func NewInsertOp(parent autodsl.Ref, at int, action string) Op {
	return &insertOp{parent: parent, branch: autodsl.BranchSteps, at: at, action: action}
}

// NewInsertOpIn is NewInsertOp with the branch named (the `else` list).
func NewInsertOpIn(parent autodsl.Ref, b autodsl.Branch, at int, action string) Op {
	return &insertOp{parent: parent, branch: b, at: at, action: action}
}

func (o *insertOp) Apply(d *Document) error {
	r, err := d.src.InsertStepIn(o.parent, o.branch, o.at, o.action)
	if err != nil {
		return err
	}
	o.newRef, o.liveRef = r, r
	return d.changed()
}

func (o *insertOp) Undo(d *Document) error {
	if err := d.src.DeleteStep(o.liveRef); err != nil {
		return err
	}
	o.liveRef = autodsl.Ref{} // the step is gone; Target() reports newRef anyway
	return d.changed()
}

func (o *insertOp) Describe() string {
	return fmt.Sprintf("insert %s into %s", o.action, o.parent.String())
}

func (o *insertOp) Target() autodsl.Ref {
	if !o.liveRef.IsZero() {
		return o.liveRef
	}
	return o.newRef
}

// ---------------------------------------------------------------------------
// delete — captures the removed subtree's YAML TEXT and restores it verbatim
// ---------------------------------------------------------------------------

type deleteOp struct {
	r      autodsl.Ref
	parent autodsl.Ref
	branch autodsl.Branch
	at     int
	text   []byte     // yaml.Marshal of the captured entry node (comments, enabled, key order)
	node   *yaml.Node // identity captured at delete time, refreshed on restore
	done   bool       // text captured? (Redo must NOT re-capture a bare node)
}

// NewDeleteOp removes the step r. The removed subtree is captured as YAML
// TEXT at apply time and restored verbatim on undo — the kernel measured
// that re-inserting a bare step loses `enabled`, comments and key order, so
// the payload is the node itself (Source.InsertStepNode), not a re-synthesis.
func NewDeleteOp(r autodsl.Ref) Op {
	return &deleteOp{r: r}
}

func (o *deleteOp) Apply(d *Document) error {
	node, err := d.src.StepNode(o.r)
	if err != nil {
		return err
	}
	if !o.done {
		// First application: capture text + position for the verbatim restore.
		text, err := yaml.Marshal(node)
		if err != nil {
			return fmt.Errorf("project: delete %s: capturing the subtree: %w", o.r, err)
		}
		o.text, o.node, o.done = text, node, true
		parent, ok := o.r.Parent()
		if !ok {
			return fmt.Errorf("project: delete %s: ref names no owning list", o.r)
		}
		last := o.r.Hops[len(o.r.Hops)-1]
		o.parent, o.branch, o.at = parent, last.Branch, last.Index
	} else if node != o.node {
		return fmt.Errorf("project: stale ref %s: the step there is not the one this operation captured (the rows shifted?); refusing to delete", o.r)
	}
	if err := d.src.DeleteStep(o.r); err != nil {
		return err
	}
	return d.changed()
}

func (o *deleteOp) Undo(d *Document) error {
	var n yaml.Node
	if err := yaml.Unmarshal(o.text, &n); err != nil { // the capture came from Marshal; it parses
		return err
	}
	r, err := d.src.InsertStepNode(o.parent, o.branch, o.at, &n)
	if err != nil {
		return err
	}
	o.r = r
	if node, err := d.src.StepNode(r); err == nil {
		o.node = node // re-adopt the restored identity for the next Redo
	}
	return d.changed()
}

func (o *deleteOp) Describe() string { return "delete " + o.r.String() }

// Target is the sibling that TOOK the deleted index — the row sitting where
// the operator was just looking (review finding 9). Before it returned the
// deleted step's parent, which for a top-level Ref is the zero Ref, so the
// caller's re-anchoring fell through to "the last row of the document":
// delete step #1 of a 40-step script and the pane jumped to #40.
//
// When the list is now empty the returned Ref addresses nothing, and
// UI.reselect falls back to the neighbour above the hole, then to the parent,
// then to nothing — never to an unrelated row.
func (o *deleteOp) Target() autodsl.Ref {
	if !o.done {
		return autodsl.Ref{}
	}
	return o.parent.Child(int(o.at), o.branch)
}

// ---------------------------------------------------------------------------
// move (same-list reorder — the ▲▼ / Alt↑↓ path, plan D7)
// ---------------------------------------------------------------------------

type moveOp struct {
	from, to autodsl.Ref
	moved    autodsl.Ref // the Ref the MOVER returned (K12), not `from`
	node     *yaml.Node  // identity guard
}

// NewMoveOp repositions the step `from` to the position `to` within the SAME
// list (Source.ReorderStep). A cross-list move (into another step) is a
// different gesture and is not in the v1 UI (plan D7); the kernel error
// names MoveStep for whoever adds it.
func NewMoveOp(from, to autodsl.Ref) Op {
	return &moveOp{from: from, to: to}
}

func (o *moveOp) Apply(d *Document) error {
	base := o.from
	if !o.moved.IsZero() {
		base = o.moved // redo: the step currently sits where the last undo left it
	}
	if err := checkLive(d, base, o.node); err != nil {
		return err
	}
	r, err := d.src.ReorderStep(base, o.to)
	if err != nil {
		return err
	}
	o.moved = r
	if node, err := d.src.StepNode(r); err == nil {
		o.node = node
	}
	return d.changed()
}

func (o *moveOp) Undo(d *Document) error {
	if err := checkLive(d, o.moved, o.node); err != nil {
		return err
	}
	// Reordering the moved step back to its ORIGINAL index restores the
	// exact prior order (the kernel clamps into the same list).
	r, err := d.src.ReorderStep(o.moved, o.from)
	if err != nil {
		return err
	}
	o.moved = r
	if node, err := d.src.StepNode(r); err == nil {
		o.node = node
	}
	return d.changed()
}

func (o *moveOp) Describe() string {
	return fmt.Sprintf("move %s to %s", o.from, o.to)
}
func (o *moveOp) Target() autodsl.Ref { return o.moved }

// ---------------------------------------------------------------------------
// set field
// ---------------------------------------------------------------------------

type setFieldOp struct {
	r    autodsl.Ref
	wire string
	old  *yaml.Node // nil ⇒ the key was ABSENT, so Undo must ClearField
	new  *yaml.Node
	node *yaml.Node // step identity guard
}

// NewSetFieldOp writes wire=newVal on r. The caller captures oldVal BEFORE
// the write (Document.FieldNode is the read face); oldVal == nil means
// "key absent" and Undo removes the key again instead of writing a zero.
func NewSetFieldOp(r autodsl.Ref, wire string, oldVal, newVal *yaml.Node) Op {
	return &setFieldOp{r: r, wire: wire, old: oldVal, new: newVal}
}

func (o *setFieldOp) Apply(d *Document) error {
	if o.node == nil {
		// First application: the Ref must still resolve AND the key must
		// still hold the exact value node the caller captured — if the rows
		// shifted between capture and Apply, FieldNode now names a different
		// node (or none) and we refuse instead of writing the wrong row.
		if err := checkLive(d, o.r, nil); err != nil {
			return err
		}
		if cur := d.src.FieldNode(o.r, o.wire); cur != o.old {
			return fmt.Errorf("project: stale ref %s: %q no longer holds the value node this operation captured (the rows shifted?); refusing to write", o.r, o.wire)
		}
		n, err := d.src.StepNode(o.r)
		if err != nil {
			return err
		}
		o.node = n
	} else if err := checkLive(d, o.r, o.node); err != nil {
		return err
	}
	return d.SetField(o.r, o.wire, o.new)
}

func (o *setFieldOp) Undo(d *Document) error {
	if err := checkLive(d, o.r, o.node); err != nil {
		return err
	}
	if o.old == nil {
		return d.ClearField(o.r, o.wire) // the key was absent before: remove it
	}
	return d.SetField(o.r, o.wire, o.old)
}

func (o *setFieldOp) Describe() string    { return o.wire + " on " + o.r.String() }
func (o *setFieldOp) Target() autodsl.Ref { return o.r }

// ---------------------------------------------------------------------------
// toggle enabled (the D4 checkbox)
// ---------------------------------------------------------------------------

type toggleOp struct {
	r    autodsl.Ref
	on   bool
	old  *yaml.Node // the `enabled` node before the first apply (nil = absent)
	new  *yaml.Node // parsed "true"/"false"
	node *yaml.Node
}

// NewToggleEnabledOp is the sequence-pane checkbox: on=false writes
// `enabled: false`, on=true writes `enabled: true` (NOT a key removal — the
// two-state distinction belongs to the next toggle, and the engine treats
// both the same, §5-D4).
func NewToggleEnabledOp(r autodsl.Ref, on bool) Op {
	return &toggleOp{r: r, on: on}
}

func (o *toggleOp) Apply(d *Document) error {
	if err := checkLive(d, o.r, o.node); err != nil {
		return err
	}
	if o.new == nil {
		v, err := d.ParseField(o.r, "enabled", fmt.Sprint(o.on))
		if err != nil {
			return err
		}
		o.new = v
		if n, err := d.src.StepNode(o.r); err == nil {
			o.node = n
		}
		o.old = d.src.FieldNode(o.r, "enabled")
	}
	return d.SetField(o.r, "enabled", o.new)
}

func (o *toggleOp) Undo(d *Document) error {
	if err := checkLive(d, o.r, o.node); err != nil {
		return err
	}
	if o.old == nil {
		return d.ClearField(o.r, "enabled")
	}
	return d.SetField(o.r, "enabled", o.old)
}

func (o *toggleOp) Describe() string {
	return fmt.Sprintf("set enabled=%v on %s", o.on, o.r)
}
func (o *toggleOp) Target() autodsl.Ref { return o.r }
