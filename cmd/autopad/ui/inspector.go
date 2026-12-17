package ui

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"

	"autodsl"
	"gioui.org/io/event"
	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
	selects "github.com/gunir/gio-select"
	"gopkg.in/yaml.v3"

	"autopad/project"
)

// inspector.go is plan step 19: the form generated for the selected row.
//
// Three rules shape the whole file, each with a test behind it:
//
//   - the editor buffers are rebuilt ONLY when the selection changes
//     (syncInspectors, F22): a commit re-checks the document, and re-reading
//     the buffers after it would move the caret out from under the operator;
//   - every keystroke VALIDATES and writes nothing; the write happens on Enter
//     or when the field loses the keyboard, and never while the kernel's own
//     gate (Document.ParseField) refuses the text;
//   - empty text CLEARS the key — but only when the key is there, so tabbing
//     through an untouched absent field cannot dirty the document.

// fieldEditor is one row's widget set plus the verdict of the last validation.
type fieldEditor struct {
	ed  *widget.Editor
	tag event.Tag
	sel *selects.Select
	err string
	// errSev is the colour the row paints its message in: Error blocks the
	// commit, Warn says "the engine tolerates this" (see validateField).
	errSev  autodsl.Severity
	row     formRow
	hadFlag bool // held the keyboard focus on the previous frame
	// seed is the text the buffer was last filled with FROM THE DOCUMENT.
	// Text that differs from it is the operator's own (pending): only such a
	// buffer may be flushed or thrown away, and only a buffer that matches it
	// may be re-seeded when the document moves (the caret rule, F22). A
	// keystroke is not the signal — an editor reports a ChangeEvent for
	// reasons that are not typing (the router handing it the focus), so the
	// comparison is against the bytes, not against an event flag.
	seed string
}

// pending is "the operator typed here and the document has not seen it".
func (fe *fieldEditor) pending() bool {
	return fe.ed != nil && fe.ed.Text() != fe.seed
}

// inspectorState is step 19's pane state, owned by the frame like paletteState
// and sequenceState: the buffers survive across frames and are replaced only
// when the selection moves.
type inspectorState struct {
	sel   autodsl.Ref
	built bool
	rows  []formRow
	order []string
	by    map[string]*fieldEditor
	// tags are the editors this selection registered with the frame's key
	// map; they are dropped again on the next rebuild so the list cannot grow
	// for the lifetime of the window.
	tags []event.Tag

	// scrolledFor remembers the selection the scroll position was last reset
	// for: clicking another row must show that row's Identity section, not
	// the previous row's scroll offset.
	scrolledFor autodsl.Ref

	// gen / rowSig are the two facts the rebuild test needs beside the Ref:
	// the document generation the buffers were built against, and the
	// signature of the ROW they were built for (review finding 1 — a Ref that
	// survives a delete, an Undo or a Reload can name a different step, and
	// Ref.Equal alone cannot see it).
	gen    int
	rowSig string

	// revealed remembers the absent fields the operator pressed "+" on this
	// selection: an unset documented field renders as one quiet
	// `key — not set [+]` line, and "+" reveals the real editor. Cleared
	// when the selection moves (clear), like the buffers.
	revealed map[string]bool

	// the `args` "add key" row: one widget set for the pane (there is only
	// ever one pending key) plus its button and the per-key delete buttons.
	argKeyEd   *widget.Editor
	argValEd   *widget.Editor
	argAddBtn  widget.Clickable
	argTagsOK  bool
	argDelBtns map[string]*widget.Clickable

	// the scale card's capture-width field (one per pane, not per step)
	captureEd   *widget.Editor
	captureTag  event.Tag
	captureSeed int  // the width the buffer was last seeded from
	captureSeen bool // the buffer has been laid out at least once
	captureLive bool // text the operator typed that has not been committed
	captureOK   bool // the buffer holds a committed/seeded width

	// per-wire widgets the redesigned rows need: the + of a not-set line
	// and the checkbox of a bool field (keyed like argDelBtns, owned here).
	revealBtns map[string]*widget.Clickable
	boolBoxes  map[string]*widget.Bool
}

// revealBtn is the + of one not-set line (one widget per wire, never a
// per-frame construction).
func (s *inspectorState) revealBtn(wire string) *widget.Clickable {
	if s.revealBtns == nil {
		s.revealBtns = map[string]*widget.Clickable{}
	}
	b := s.revealBtns[wire]
	if b == nil {
		b = new(widget.Clickable)
		s.revealBtns[wire] = b
	}
	return b
}

// boolBox is the checkbox of one bool field.
func (s *inspectorState) boolBox(wire string) *widget.Bool {
	if s.boolBoxes == nil {
		s.boolBoxes = map[string]*widget.Bool{}
	}
	b := s.boolBoxes[wire]
	if b == nil {
		b = new(widget.Bool)
		s.boolBoxes[wire] = b
	}
	return b
}

func (s *inspectorState) init() {
	if s.by == nil {
		s.by = map[string]*fieldEditor{}
	}
	if s.argKeyEd == nil {
		s.argKeyEd = new(widget.Editor)
		s.argValEd = new(widget.Editor)
		s.captureEd = new(widget.Editor)
		s.captureEd.SingleLine = true
		s.captureEd.Submit = true
		s.captureTag = s.captureEd // the editor IS its own event tag
	}
	if s.argDelBtns == nil {
		s.argDelBtns = map[string]*widget.Clickable{}
	}
}

func (s *inspectorState) delBtn(wire string) *widget.Clickable {
	b := s.argDelBtns[wire]
	if b == nil {
		b = new(widget.Clickable)
		s.argDelBtns[wire] = b
	}
	return b
}

// clear drops the buffers of the current selection. The shared widgets (the
// args add row, the capture-width field) belong to the pane, not the step, and
// stay.
func (s *inspectorState) clear() {
	s.built = false
	s.rows = nil
	s.order = nil
	s.revealed = map[string]bool{}
	s.by = map[string]*fieldEditor{}
	s.tags = nil
	s.rowSig = ""
}

// ---------------------------------------------------------------------------
// the model: which rows, holding which text
// ---------------------------------------------------------------------------

// stepFormKeys is the step's whole present key set in document order: the flat
// keys plus the dotted ones the form expands (window.*, args.*). fieldRows
// takes exactly this so it stays a pure function of (catalog, keys).
func (u *UI) stepFormKeys(r autodsl.Ref) []autodsl.Key {
	if u.doc == nil {
		return nil
	}
	keys := u.doc.Keys(r)
	keys = append(keys, u.doc.KeysNested(r, "window")...)
	keys = append(keys, u.doc.KeysNested(r, "args")...)
	return keys
}

// syncInspectors rebuilds the editor buffers when — and only when — the row
// under the caret stopped being the row the buffers describe (plan §7, F22).
// Three facts answer that question, and Ref.Equal is only one of them:
//
//   - the Ref moved (the operator clicked another row),
//   - the document generation moved (an edit, an Undo/Redo, a Reload — the
//     bytes the buffers were seeded from are gone),
//   - the ROW signature moved (the Ref is the same string but now addresses
//     a different step: deleting a row above the selection shifts every Ref
//     below it, which is review finding 1's corruption path).
//
// A rebuild on every frame would SetText over the operator's half-typed value
// and park the caret at 0, which is what TestEditorsRebuildOnlyOnSelectionChange
// proves cannot happen here — and a rebuild that REPLACES the widgets would
// drop the keyboard focus with them, so a same-Ref refresh reuses the widgets
// and re-seeds only the fields the operator is not typing in.
func (u *UI) syncInspectors() {
	s := &u.inspUI
	s.init()
	if u.doc == nil || u.sel.IsZero() {
		if s.built {
			u.dropFocusTags(s.tags)
			s.sel = u.sel
			s.clear()
		}
		return
	}
	sig := u.rowSignature(u.sel)
	if s.built && u.sel.Equal(s.sel) && s.gen == u.doc.Generation() && s.rowSig == sig {
		return
	}
	u.dropFocusTags(s.tags)
	reuse := s.built && u.sel.Equal(s.sel)
	old := s.by
	s.sel = u.sel
	s.clear()
	s.built = true
	s.gen = u.doc.Generation()
	s.rowSig = sig
	if !reuse {
		// the pending argument key/value belongs to the row that is gone
		s.argKeyEd.SetText("")
		s.argValEd.SetText("")
	}

	spec, _ := u.stepSpec(u.sel)
	// F7: an alias step or a `<<` merged child is read-only IN THE KERNEL, so
	// it is read-only here too — the form must not offer a widget whose write
	// the kernel will refuse (review finding 12's UX gap).
	readOnly := u.doc.ReadOnlyReason(u.sel)
	for _, row := range fieldRows(spec, u.stepFormKeys(u.sel)) {
		if readOnly != "" {
			row.NoEdit = true
			if row.Note == "" {
				row.Note = readOnly
			}
		}
		s.rows = append(s.rows, row)
		s.order = append(s.order, row.Wire)
		if row.NoEdit || row.Merged {
			continue
		}
		if fe := old[row.Wire]; reuse && fe != nil && fe.ed != nil {
			// The same widget for the same wire of the same row: the caret and
			// the keyboard focus stay where the operator left them. Re-seed it
			// when the DOCUMENT moved and the operator is not mid-word here.
			fe.row = row
			fe.err, fe.errSev = "", autodsl.SeverityError
			want := nodeText(u.doc.FieldNode(u.sel, row.Wire))
			if !fe.pending() {
				if fe.ed.Text() != want {
					fe.ed.SetText(want)
				}
				if fe.sel != nil {
					fe.sel.SetIndexQuiet(indexOfValue(enumItems(row.Spec), want))
				}
			}
			fe.seed = want
			s.by[row.Wire] = fe
			s.tags = append(s.tags, fe.tag)
			continue
		}
		fe := &fieldEditor{row: row, errSev: autodsl.SeverityError}
		fe.ed = new(widget.Editor)
		// `comment:` is a multi-line note: its box wraps, Enter inserts a newline
		// instead of committing, and a ParseFieldValue value that contains a
		// line break goes out as a YAML literal block (step_fields.go). The
		// commit is the focus-out one every other text row already has.
		fe.ed.SingleLine = row.Wire != "comment"
		fe.ed.Submit = fe.ed.SingleLine // Enter is a SubmitEvent, not a newline
		fe.tag = fe.ed
		fe.seed = nodeText(u.doc.FieldNode(u.sel, row.Wire))
		fe.ed.SetText(fe.seed)
		if row.Kind == autodsl.KindEnum {
			fe.sel = u.newEnumSelect(row)
		}
		s.by[row.Wire] = fe
		s.tags = append(s.tags, fe.tag)
	}
	u.focusTags = append(u.focusTags, s.tags...)
}

// rowSignature is the one-string answer to "which step is this row?": the
// action, the label, and every field the form shows with the text it holds.
// Two rows with different signatures are different steps; two rows with the
// same signature render the same widgets from the same text, so the buffers
// cannot be lying about the row. (Two byte-identical sibling steps DO share a
// signature, which is the honest residue of a positional model: the buffers
// would then hold exactly what the new row holds, so nothing can be written
// that the document does not already say.)
func (u *UI) rowSignature(r autodsl.Ref) string {
	if u.doc == nil {
		return ""
	}
	spec, _ := u.stepSpec(r)
	keys := u.stepFormKeys(r)
	var b strings.Builder
	for _, row := range u.doc.Rows() {
		if row.Ref.Equal(r) {
			b.WriteString("action=" + row.Action + "\x00")
			b.WriteString("label=" + row.Label + "\x00")
			break
		}
	}
	for _, row := range fieldRows(spec, keys) {
		b.WriteString("\x00" + row.Wire + "=")
		if row.NoEdit {
			b.WriteString("(struct)")
			continue
		}
		b.WriteString(nodeText(u.doc.FieldNode(r, row.Wire)))
	}
	return b.String()
}

// flushInspectors commits — or, when the kernel refuses the text, loudly
// throws away — every field the operator typed in but never submitted, before
// the buffers are dropped or re-seeded (review finding 2: Update ran
// syncInspectors BEFORE updateInspector, so the click-away focus-out commit
// could never happen and the edit vanished without a word).
//
// THE ORDER IS THE FIX, and every future edit must keep it:
//
//	flush (write the operator's text to the row it was typed in)
//	→ reseed / rebuild (syncInspectors, which follows the document)
//	→ update (drain this frame's keystrokes)
//
// Flushing later means the buffer is already gone; syncing first means the
// text is dropped before anyone looks at it.
func (u *UI) flushInspectors() {
	s := &u.inspUI
	if u.doc == nil || !s.built || s.sel.IsZero() {
		return
	}
	if u.sel.Equal(s.sel) && s.rowSig == u.rowSignature(u.sel) {
		// The buffers still describe the row under the caret and that row is
		// unchanged: the operator may be mid-word, so nothing is flushed and
		// nothing is re-seeded from here (the caret rule, F22).
		return
	}
	// Which row, if any, may the pending text still be written to? Only a
	// Ref whose ROW SIGNATURE is the one the buffers were built for: the
	// document says that is the same step, with the same keys and the same
	// values, still there. Two places can hold it —
	//
	//   - s.sel, the Ref itself: the operator simply moved to another row,
	//     and the row they typed in did not move (the click-away, finding 2);
	//   - u.sel, the caret: the row shifted index under the selection (a
	//     delete above it) and the re-selection followed it there (finding 9).
	//
	// Anything else is a discard with a warning, never a write to a row the
	// operator never edited (finding 1's corruption).
	target, found := autodsl.Ref{}, false
	if s.rowSig != "" {
		switch {
		case u.rowSignature(s.sel) == s.rowSig:
			target, found = s.sel, true
		case u.rowSignature(u.sel) == s.rowSig:
			target, found = u.sel, true
		}
	}
	for _, wire := range s.order {
		fe := s.by[wire]
		if fe == nil || !fe.pending() {
			continue // not typed in: whatever it holds came from the document
		}
		if found {
			u.flushField(target, fe)
			continue
		}
		u.discardField(fe, "the step "+s.sel.String()+" changed before the edit could be committed")
	}
}

// flushField is the disappearing buffer's commit: the same gate, the same op
// path, and a status line instead of silence when the kernel refuses.
// r is the row the buffer belongs to, which is NOT necessarily the row under
// the caret any more — that is the whole point of running this before the
// rebuild.
func (u *UI) flushField(r autodsl.Ref, fe *fieldEditor) {
	text := fe.ed.Text()
	fe.seed = text
	if reason := u.doc.ReadOnlyReason(r); reason != "" {
		u.discardField(fe, reason)
		return
	}
	old := u.doc.FieldNode(r, fe.row.Wire)
	if strings.TrimSpace(text) == "" {
		if old == nil {
			return // absent key, empty text: nothing was asked for
		}
		if err := u.doKeep(&clearFieldOp{r: r, wire: fe.row.Wire, old: old}); err != nil {
			return // u.doKeep already said the kernel's reason
		}
		fe.err = ""
		return
	}
	node, err := u.doc.ParseField(r, fe.row.ParseWire, text)
	if err != nil {
		u.discardField(fe, strings.TrimPrefix(err.Error(), "project: "))
		return
	}
	if sameScalar(old, node) {
		fe.err = ""
		return
	}
	if err := u.doKeep(project.NewSetFieldOp(r, fe.row.Wire, old, node)); err != nil {
		return
	}
	fe.err = ""
}

// discardField is the only acceptable fate of an edit that cannot be written:
// the operator is told, in pal.Warn, which field lost what and why (finding
// 2's "never a silent drop").
func (u *UI) discardField(fe *fieldEditor, why string) {
	text := fe.ed.Text()
	fe.seed = text
	fe.err = ""
	if strings.TrimSpace(text) == "" {
		return // an empty buffer over an absent key is not an edit
	}
	u.setStatus(fmt.Sprintf("discarded the edit in %s: %s", fe.row.Label, why), autodsl.SeverityWarning)
}

// stepSpec is the catalog entry of the selected step's action (the zero spec
// when the action is missing or undocumented — the form still renders keys).
func (u *UI) stepSpec(r autodsl.Ref) (autodsl.ActionSpec, bool) {
	if u.doc == nil {
		return autodsl.ActionSpec{}, false
	}
	for _, row := range u.doc.Rows() {
		if row.Ref.Equal(r) {
			return autodsl.ActionSpecFor(row.Action)
		}
	}
	if st, ok := autodsl.Resolve(u.doc.Script(), r); ok {
		return autodsl.ActionSpecFor(st.Action)
	}
	return autodsl.ActionSpec{}, false
}

// nodeText is the text an editor is seeded from: a scalar's own Value, and
// nothing for a mapping or a sequence (those have dedicated rows).
func nodeText(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// sameScalar is the "nothing changed" test that keeps a Tab through a field
// from dirtying the document. The kernel canonicalises ("007" becomes 7), so
// the comparison is tag+Value of the parsed node against the node already in
// the tree — the byte the file would carry either way.
func sameScalar(old, next *yaml.Node) bool {
	if old == nil || next == nil {
		return old == next
	}
	return old.Kind == next.Kind && old.Tag == next.Tag && old.Value == next.Value
}

// ---------------------------------------------------------------------------
// update pass
// ---------------------------------------------------------------------------

// updateInspector drains every field of the current selection: a keystroke
// validates, Enter commits, and losing the keyboard to another widget commits
// too (plan §7). It runs in UI.Update, before any Layout: widget.Editor.Layout
// drains its own event queue, so a pane that waited for the draw pass would eat
// the SubmitEvent before this code ever saw it.
func (u *UI) updateInspector(gtx layout.Context) bool {
	s := &u.inspUI
	if u.doc == nil || !s.built {
		return false
	}
	acted := false
	for _, wire := range s.order {
		fe := s.by[wire]
		if fe == nil {
			continue
		}
		for {
			ev, ok := fe.ed.Update(gtx)
			if !ok {
				break
			}
			acted = true
			switch ev.(type) {
			case widget.ChangeEvent:
				u.validateField(fe)
			case widget.SubmitEvent:
				u.commitField(fe)
			}
		}
		if fe.sel != nil && fe.sel.Update(gtx) {
			u.commitEnum(fe)
			acted = true
		}
		// Focus-out commit. The editor registers its own tag during Layout, so
		// "had the keyboard last frame, has it not this frame" is the event.
		focused := gtx.Focused(fe.tag)
		if fe.hadFlag && !focused {
			u.commitField(fe)
			acted = true
		}
		fe.hadFlag = focused
	}
	if u.updateCaptureWidth(gtx) {
		acted = true
	}
	if u.updateArgsAdd(gtx) {
		acted = true
	}
	return acted
}

// dropFocusTags removes a pane's stale tags from the frame's key-map list:
// editorFocused must not consult the buffers of a selection that is gone.
func (u *UI) dropFocusTags(tags []event.Tag) {
	if len(tags) == 0 || len(u.focusTags) == 0 {
		return
	}
	keep := make([]event.Tag, 0, len(u.focusTags))
	for _, t := range u.focusTags {
		drop := false
		for _, d := range tags {
			if t == d {
				drop = true
				break
			}
		}
		if !drop {
			keep = append(keep, t)
		}
	}
	u.focusTags = keep
}

// validateField answers "what would happen if this text were written now", in
// the kernel's own words, and writes nothing.
//
// The severity is the honest one rather than the kernel's flat Error: a duration
// the SITE swallows cannot break a run, so the row says so in pal.Warn (plan
// F17: never report a finding the engine does not produce). The commit is still
// refused — the kernel hands back no node for text it cannot parse, and the one
// rule the inspector never breaks is that it writes only what the kernel parsed.
func (u *UI) validateField(fe *fieldEditor) {
	fe.err, fe.errSev = "", autodsl.SeverityError
	if u.doc == nil {
		return
	}
	text := fe.ed.Text()
	if strings.TrimSpace(text) == "" {
		return // empty is a clear, not an error
	}
	_, err := u.doc.ParseField(u.sel, fe.row.ParseWire, text)
	if err == nil {
		return
	}
	fe.err = strings.TrimPrefix(err.Error(), "project: ")
	fe.errSev = autodsl.SeverityError
	if note := u.lenientNote(fe.row); note != "" {
		fe.err = fe.err + " — " + note
		fe.errSev = autodsl.SeverityWarning
	}
}

// lenientNote is the F17 sentence for a duration site whose parse error the
// ENGINE swallows ("the engine ignores a bad value here"), and "" everywhere
// else — including every other Kind, where an error really is an error.
func (u *UI) lenientNote(row formRow) string {
	if row.Kind != autodsl.KindDuration {
		return ""
	}
	spec, _ := u.stepSpec(u.sel)
	if autodsl.DurationParseIsStrict(spec.Action, row.ParseWire) {
		return ""
	}
	return "the engine ignores a bad value here and runs its default"
}

// ---------------------------------------------------------------------------
// commits
// ---------------------------------------------------------------------------

// commitField is the one write path for a text row: parse, refuse if the kernel
// refuses, otherwise one undoable op. It never re-reads the buffer from the
// document afterwards (the caret rule).
func (u *UI) commitField(fe *fieldEditor) {
	if u.doc == nil || fe == nil || u.sel.IsZero() {
		return
	}
	r := u.sel
	wire := fe.row.Wire
	text := fe.ed.Text()
	old := u.doc.FieldNode(r, wire)

	if strings.TrimSpace(text) == "" {
		fe.err = ""
		if old == nil {
			return // the key is absent already: empty text is not an edit
		}
		if u.do(&clearFieldOp{r: r, wire: wire, old: old}) == nil {
			fe.seed = text // submitted: the buffer and the document agree
		}
		return
	}
	node, err := u.doc.ParseField(r, fe.row.ParseWire, text)
	if err != nil {
		u.validateField(fe) // put the refusal under the field, in its own colour
		return
	}
	if sameScalar(old, node) {
		fe.err = ""
		fe.seed = text
		return
	}
	fe.err = ""
	if u.do(project.NewSetFieldOp(r, wire, old, node)) == nil {
		fe.seed = text
	}
}

// clearFieldOp is the undoable face of Document.ClearField. project's ops table
// stops at SetField, and the UI must not touch the node tree, so — exactly like
// the sequence pane's duplicateOp — it is expressed with the exported edit face:
// ClearField going, SetField back.
type clearFieldOp struct {
	r    autodsl.Ref
	wire string
	old  *yaml.Node
}

func (o *clearFieldOp) Apply(d *project.Document) error { return d.ClearField(o.r, o.wire) }

func (o *clearFieldOp) Undo(d *project.Document) error { return d.SetField(o.r, o.wire, o.old) }

func (o *clearFieldOp) Describe() string { return "clear " + o.wire + " on " + o.r.String() }

func (o *clearFieldOp) Target() autodsl.Ref { return o.r }

// ---------------------------------------------------------------------------
// enums
// ---------------------------------------------------------------------------

// newEnumSelect builds the box for one enum field: the CANONICAL (declared)
// spellings as the values, plus a leading "— default: X —" entry, because an
// absent enum field is legal (the engine's own default applies) and choosing
// that state again has to be possible from the box.
func (u *UI) newEnumSelect(row formRow) *selects.Select {
	items := enumItems(row.Spec)
	idx := indexOfValue(items, nodeText(u.doc.FieldNode(u.sel, row.Wire)))
	return selects.New(items, idx).InLayer(&u.popups)
}

func enumItems(spec autodsl.FieldSpec) []selects.Item {
	items := make([]selects.Item, 0, len(spec.Enum)+1)
	label := "— no value: the engine's default —"
	if spec.Default != "" {
		label = fmt.Sprintf("— default: %s —", spec.Default)
	}
	items = append(items, selects.Item{Value: "", Label: label})
	for _, e := range spec.Enum {
		items = append(items, selects.Item{Value: e, Label: e})
	}
	return items
}

func indexOfValue(items []selects.Item, v string) int {
	for i, it := range items {
		if it.Value == v {
			return i
		}
	}
	return 0
}

// commitEnum writes the chosen entry. The item's Value IS the declared
// spelling, so the file never grows a mixed-case enum from the GUI; the empty
// entry is a clear. The widget owns its change flag and Update consumed it
// exactly once, and the seed at build time went through New(items, idx) — which,
// like SetIndexQuiet, never marks a user choice (gio-select doc.go).
func (u *UI) commitEnum(fe *fieldEditor) {
	if u.doc == nil || fe.sel == nil || u.sel.IsZero() {
		return
	}
	val := fe.sel.Selected().Value
	old := u.doc.FieldNode(u.sel, fe.row.Wire)
	if strings.TrimSpace(val) == "" {
		if old == nil {
			return
		}
		if u.do(&clearFieldOp{r: u.sel, wire: fe.row.Wire, old: old}) == nil {
			fe.seed = val
		}
		return
	}
	node, err := u.doc.ParseField(u.sel, fe.row.ParseWire, val)
	if err != nil {
		fe.err, fe.errSev = strings.TrimPrefix(err.Error(), "project: "), autodsl.SeverityError
		return
	}
	if sameScalar(old, node) {
		return
	}
	if u.do(project.NewSetFieldOp(u.sel, fe.row.Wire, old, node)) == nil {
		fe.seed = val
	}
}

// ---------------------------------------------------------------------------
// args: the key/value editor
// ---------------------------------------------------------------------------

// updateArgsAdd drains the pending-key editors and commits when its button was
// pressed.
func (u *UI) updateArgsAdd(gtx layout.Context) bool {
	s := &u.inspUI
	for {
		if _, ok := s.argKeyEd.Update(gtx); !ok {
			break
		}
	}
	for {
		if _, ok := s.argValEd.Update(gtx); !ok {
			break
		}
	}
	if !s.argAddBtn.Clicked(gtx) {
		return false
	}
	u.addArgKey()
	return true
}

// addArgKey writes args.<key> = value. An empty key, an existing key or a text
// the kernel refuses writes nothing.
func (u *UI) addArgKey() {
	s := &u.inspUI
	key := strings.TrimSpace(s.argKeyEd.Text())
	if key == "" || u.doc == nil || s.sel.IsZero() {
		return
	}
	wire := "args." + key
	if u.doc.FieldNode(s.sel, wire) != nil {
		u.setStatus("argument "+key+" already exists — edit its value in the row above", autodsl.SeverityWarning)
		return
	}
	text := s.argValEd.Text()
	if strings.TrimSpace(text) == "" {
		u.setStatus("argument "+key+" needs a value", autodsl.SeverityWarning)
		return
	}
	node, err := u.doc.ParseField(s.sel, "value", text)
	if err != nil {
		u.setStatus(err.Error(), autodsl.SeverityError)
		return
	}
	if err := u.do(project.NewSetFieldOp(s.sel, wire, nil, node)); err != nil {
		return
	}
	s.argKeyEd.SetText("")
	s.argValEd.SetText("")
	u.rebuildInspector() // the new key is a row; show it now
}

// deleteArgKey is the per-key ✕: it removes args.<key>, and the kernel's dotted
// ClearField removes `args` itself when the last key goes.
func (u *UI) deleteArgKey(wire string) {
	if u.doc == nil || u.sel.IsZero() {
		return
	}
	old := u.doc.FieldNode(u.sel, wire)
	if old == nil {
		return
	}
	if err := u.do(&clearFieldOp{r: u.sel, wire: wire, old: old}); err != nil {
		return
	}
	u.rebuildInspector()
}

// rebuildInspector forces the next syncInspectors to rebuild. The row SET
// changed (a key was added or removed), which is a different trigger from the
// selection moving and so cannot be detected by Ref.Equal.
func (u *UI) rebuildInspector() {
	u.dropFocusTags(u.inspUI.tags)
	u.inspUI.clear()
}

// ---------------------------------------------------------------------------
// the capture-width field (the scale card's editable input)
// ---------------------------------------------------------------------------

// updateCaptureWidth commits the scale card's "capture width you expect to run
// at". The commit calls Document.SetCaptureWidth, which re-derives the
// diagnostics and does NOT dirty the document: the figure is an authoring
// assumption, not a byte of the file.
func (u *UI) updateCaptureWidth(gtx layout.Context) bool {
	s := &u.inspUI
	acted := false
	for {
		ev, ok := s.captureEd.Update(gtx)
		if !ok {
			break
		}
		acted = true
		switch ev.(type) {
		case widget.ChangeEvent:
			s.captureLive = true
		case widget.SubmitEvent:
			u.commitCaptureWidth()
			s.captureLive = false
		}
	}
	focused := gtx.Focused(s.captureTag)
	if s.captureSeen && s.captureLive && !focused {
		u.commitCaptureWidth()
		s.captureLive = false
		acted = true
	}
	s.captureSeen = true
	return acted
}

// commitCaptureWidth reads the field, stores it on the frame and re-checks. An
// unparsable figure is said out loud and changes nothing — including u.captureW,
// so the card keeps showing the last width it actually applied.
func (u *UI) commitCaptureWidth() {
	if u.doc == nil {
		return
	}
	text := strings.TrimSpace(u.inspUI.captureEd.Text())
	if text == "" {
		return
	}
	w, err := strconv.Atoi(text)
	if err != nil || w < 0 {
		u.setStatus("capture width must be a whole number of pixels", autodsl.SeverityWarning)
		return
	}
	u.captureW = w
	if err := u.doc.SetCaptureWidth(w); err != nil {
		u.setStatus("re-check with that capture width: "+err.Error(), autodsl.SeverityError)
	}
}

// ---------------------------------------------------------------------------
// the pane
// ---------------------------------------------------------------------------

// inspectorPane draws the right-hand card: the SCRIPT meta block, the
// generated form GROUPED INTO SECTIONS (Identity · Step · Target · Control ·
// Advanced · Keys — fields.go's sectionOf owns the mapping, this renders the
// fixed order), and the scale card for an image-bearing step. All of it
// scrolls through u.inspectorList — a List built per frame would reset the
// position under the operator's scroll.
func (u *UI) inspectorPane(gtx layout.Context) layout.Dimensions {
	u.syncInspectors()
	pal := u.pal
	s := &u.inspUI
	// regroup the model rows into section-ordered render lines. The MODEL
	// (s.order, s.rows) stays in catalog order — the caret rule and the
	// editor tests depend on that; only the draw order is grouped.
	lines := sectionLines(s.rows)
	n := len(lines)
	if u.scaleCardApplies() {
		n++
	}
	if n == 0 {
		n = 1 // the "nothing selected" line still goes through the List
	}
	// the script block and the step form share ONE scroll region: the meta
	// pane is tall, and a Rigid head above the list pushed the fields the
	// operator came for below the fold (measured on a screenshot).
	meta := u.metaLines()
	// the STEP form leads and the script block follows it in the list: the
	// fields the operator edits are the reason the pane is open, and the
	// script block is reference (measured: meta-first pushed the form under
	// the fold, which is exactly the "wall of text" complaint sideways).
	total := n + len(meta)
	if u.doc == nil {
		total = 1 // the "no document" line
	}
	if !u.sel.Equal(s.scrolledFor) {
		// a new selection scrolls the column back to its head
		s.scrolledFor = u.sel
		u.inspectorList.Position = layout.Position{}
	}
	return u.paneCard(func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(u.sectionHeader("INSPECTOR", nil)),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y = 0
				return u.overlayList(gtx, &u.inspectorList, &u.inspScroll, total, func(gtx layout.Context, i int) layout.Dimensions {
					gtx.Constraints.Min.Y = 0
					if u.doc != nil && i < n {
						switch {
						case len(s.rows) == 0:
							return u.inspLine(gtx, pal.Muted,
								"nothing selected \u2014 pick a row in the sequence.")
						case i < len(lines):
							ln := lines[i]
							if ln.header != "" {
								return u.sectionHeader(ln.header, nil)(gtx)
							}
							return u.fieldRow(gtx, *ln.row)
						default:
							return u.scaleCard(gtx, u.sel)
						}
					}
					if u.doc == nil {
						return u.inspLine(gtx, pal.Muted, "no document open.")
					}
					j := i - n
					if j >= 0 && j < len(meta) {
						ml := meta[j]
						if ml.header != "" {
							return u.sectionHeader(ml.header, nil)(gtx)
						}
						return u.metaRow(gtx, ml.wire)
					}
					return layout.Dimensions{}
				})
			}),
		)
	})(gtx)
}

// metaLine is one scroll-list line of the script block: a section header or
// a wire to render through metaRow.
type metaLine struct {
	header string
	wire   string
}

// metaLines is the script-level block as list lines: SCRIPT · WINDOW ·
// TARGET, section header when the section changes, one line per wire.
func (u *UI) metaLines() []metaLine {
	u.syncMeta()
	st := &u.metaUI
	if u.doc == nil || !st.built {
		return nil
	}
	var out []metaLine
	lastSec := ""
	for _, wire := range st.order {
		if st.by[wire] == nil {
			continue
		}
		sec := metaSectionOf(wire)
		if sec != lastSec {
			lastSec = sec
			out = append(out, metaLine{header: sec})
		}
		out = append(out, metaLine{wire: wire})
	}
	return out
}

// formLine is one inspector List child: a section header or a field row.
type formLine struct {
	header string
	row    *formRow
}

// sectionLines regroups the model rows (catalog order) into the fixed
// section order, required fields first inside each section. Rows keep their
// relative order within a section (stability is the promise: the operator
// learns one order and it never moves between edits).
func sectionLines(rows []formRow) []formLine {
	var out []formLine
	for _, sec := range sectionOrder {
		var inSec []*formRow
		for i := range rows {
			if rows[i].Section == sec {
				inSec = append(inSec, &rows[i])
			}
		}
		if len(inSec) == 0 {
			continue
		}
		// stable required-first within the section
		sorted := make([]*formRow, 0, len(inSec))
		for _, r := range inSec {
			if r.Spec.Required {
				sorted = append(sorted, r)
			}
		}
		for _, r := range inSec {
			if !r.Spec.Required {
				sorted = append(sorted, r)
			}
		}
		// the action header row leads Identity without its own title
		first := 0
		if sec == secIdentity && len(sorted) > 0 && sorted[0].Wire == "action" {
			out = append(out, formLine{row: sorted[0]})
			sorted = sorted[1:]
			first = 1
			_ = first
		}
		if len(sorted) > 0 || sec != secIdentity {
			out = append(out, formLine{header: sec})
		}
		for _, r := range sorted {
			out = append(out, formLine{row: r})
		}
	}
	return out
}

func (u *UI) inspLine(gtx layout.Context, ink color.NRGBA, text string) layout.Dimensions {
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS}.Layout(gtx,
		u.lblMeta(text, ink).Layout)
}

// fieldRow is the redesigned row: the KEY above its box (Mono/MetaUI, with
// the unknown/ignored chips beside it), the Field box itself, and ONE help
// line below in MetaUI, truncated with the full catalog text in a tooltip
// (the boilerplate that used to repeat ten times now costs one short line
// per field). A field the step does not set renders as `key \u2014 not set` with
// a + that reveals the editor, so the wall of absents collapses to a line.
func (u *UI) fieldRow(gtx layout.Context, row formRow) layout.Dimensions {
	pal := u.pal
	fe := u.inspUI.by[row.Wire]

	if row.NoEdit || row.Merged {
		// structural heading: the key, its note, no widget
		head := layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}
		cells := []layout.FlexChild{layout.Rigid(u.lblKey(row.Label, pal.Muted).Layout)}
		cells = append(cells, fieldChips(u, row, fe)...)
		return layout.Inset{Top: Space.XXS, Bottom: Space.XXS}.Layout(gtx,
			func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return head.Layout(gtx, cells...)
					}),
					layout.Rigid(u.lblMeta(structuralNote(u, row), pal.Muted).Layout),
				)
			})
	}
	if !row.Present && !u.inspUI.revealed[row.Wire] {
		return u.notSetRow(gtx, row)
	}

	labelRow := func(gtx layout.Context) layout.Dimensions {
		cells := []layout.FlexChild{layout.Rigid(u.lblKey(row.Label, pal.Muted).Layout)}
		cells = append(cells, fieldChips(u, row, fe)...)
		if row.Parent == "args" {
			// Empty text deletes too, but a click must be enough to drop a
			// key the operator never meant to type.
			btn := u.inspUI.delBtn(row.Wire)
			wire := row.Wire
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(u.ghostButton(btn, "", "\u2715", "Delete this argument", true, func() { u.deleteArgKey(wire) })))
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
	}

	focused := fe != nil && (gtx.Focused(fe.tag) || (fe.sel != nil && fe.sel.IsOpen()))
	var body layout.Widget
	switch {
	case fe == nil:
		body = func(gtx layout.Context) layout.Dimensions { return layout.Dimensions{} }
	case row.Kind == autodsl.KindEnum:
		// the combo box wears the fieldBox chrome like every other editor:
		// its own edge is Invisible (theme.go selectStyle) so the row shows
		// ONE border, not two, and it sits centred in the FieldHeight box.
		body = centeredV(fe.sel.LayoutFunc(u.selStyle()))
	case row.Kind == autodsl.KindBool:
		b := u.inspUI.boolBox(row.Wire)
		b.Value = fe.ed.Text() == "true" || fe.ed.Text() == "" && row.Present
		body = func(gtx layout.Context) layout.Dimensions {
			changed := b.Update(gtx)
			d := material.CheckBox(u.th, b, "").Layout(gtx)
			if changed {
				u.commitBoolField(row.Wire, b.Value)
			}
			return d
		}
	default:
		ed := material.Editor(u.th, fe.ed, fieldHint(row))
		ed.TextSize = SizeBody
		ed.Color = pal.Fg
		ed.HintColor = pal.Muted
		ed.SelectionColor = pal.Selected()
		body = ed.Layout
	}

	// the field box is a WIDGET laid out by the flex below: calling it here
	// would paint it at the row origin — behind the label — and leave the
	// flex reserving space for a drawing that already happened (this was the
	// overlapping-rows bug; the same trap applies to every paint+size pair).
	box := u.fieldBoxW(true, "", body, firstLine(row.Spec.Description, row.Note), row.Spec.Description,
		focused)
	cells := []layout.FlexChild{
		layout.Rigid(labelRow),
		layout.Rigid(box),
	}
	if fe != nil && fe.err != "" { // the verdict of the last keystroke
		ink := pal.Error
		if fe.errSev == autodsl.SeverityWarning {
			ink = pal.Warn
		}
		msg := fe.err
		cells = append(cells, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.lblMeta(msg, ink).Layout(gtx)
		}))
	}
	cells = append(cells, u.argAddRow2(row))
	return layout.Inset{Top: Space.XS + 2, Bottom: Space.XS}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, cells...)
		})
}

// fieldChips are the state badges a field row can carry: unknown key,
// ignored, merged. Severity-tinted pills, not raw coloured text.
func fieldChips(u *UI, row formRow, fe *fieldEditor) []layout.FlexChild {
	pal := u.pal
	var cells []layout.FlexChild
	add := func(text string, ink color.NRGBA) {
		cells = append(cells,
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.chip(gtx, text, ink, pal.ChipWash(ink))
			}))
	}
	switch {
	case row.Unknown:
		add("unknown key", pal.Error)
	case row.Ignored:
		add("ignored", pal.Warn)
	}
	if row.Merged {
		add("from << merge", pal.Muted)
	}
	return cells
}

// fieldHint is the placeholder: the catalog's default, or the honest hint
// for an interpolated-only field the operator cannot set from here.
func fieldHint(row formRow) string {
	if row.Spec.Default != "" {
		return "default: " + row.Spec.Default
	}
	return "absent"
}

// structuralNote is the one-line sentence under a heading row (step-list
// branch counts, the window selector's "edited as the lines below").
func structuralNote(u *UI, row formRow) string {
	if row.Kind == autodsl.KindStepList {
		return u.branchText(row.Wire)
	}
	if row.Note != "" {
		return row.Note
	}
	return row.Spec.Description
}

func firstLine(parts ...string) string {
	for _, p := range parts {
		if p != "" {
			return p
		}
	}
	return ""
}

// notSetRow is the collapsed absent field: `key — not set` in MetaUI with a
// + that reveals the editor (the value stays absent until the operator
// commits text — the + writes nothing).
func (u *UI) notSetRow(gtx layout.Context, row formRow) layout.Dimensions {
	pal := u.pal
	wire := row.Wire
	btn := u.inspUI.revealBtn(wire)
	clicked := pendingClick(btn, gtx)
	d := layout.Inset{Top: 2, Bottom: 2}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(u.lblKey(wire, pal.Muted).Layout),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.lblMeta("\u2014 not set", pal.Muted).Layout),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.ghostButton(btn, "", "+", "Add "+wire+" to this step", true, nil)),
		)
	})
	if clicked {
		u.revealField(wire)
	}
	return d
}

// revealField shows the editor of one absent field. It rebuilds the model
// rows so the field is editable, WITHOUT writing a byte (the document is
// untouched until a commit).
func (u *UI) revealField(wire string) {
	if u.inspUI.revealed == nil {
		u.inspUI.revealed = map[string]bool{}
	}
	u.inspUI.revealed[wire] = true
}

// commitBoolField is the checkbox face of commitField: the same gate (the
// kernel parses "true"/"false"), the same one undoable op.
func (u *UI) commitBoolField(wire string, on bool) {
	if u.doc == nil || u.sel.IsZero() {
		return
	}
	fe := u.inspUI.by[wire]
	old := u.doc.FieldNode(u.sel, wire)
	text := "false"
	if on {
		text = "true"
	}
	node, err := u.doc.ParseField(u.sel, fe.row.ParseWire, text)
	if err != nil {
		fe.err, fe.errSev = strings.TrimPrefix(err.Error(), "project: "), autodsl.SeverityError
		return
	}
	if sameScalar(old, node) {
		return
	}
	if u.do(project.NewSetFieldOp(u.sel, wire, old, node)) == nil {
		fe.seed = text
		fe.ed.SetText(text)
	}
}

// argAddRow2 is the trailing "add key" row of the args block: two editors
// and one button, owned by the pane state (not one set per row).
func (u *UI) argAddRow2(row formRow) layout.FlexChild {
	if row.Parent != "args" || u.doc == nil {
		return layout.Rigid(func(layout.Context) layout.Dimensions { return layout.Dimensions{} })
	}
	s := &u.inspUI
	if !s.argTagsOK {
		u.focusTags = append(u.focusTags, s.argKeyEd, s.argValEd)
		s.argTagsOK = true
	}
	return layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		k := material.Editor(u.th, s.argKeyEd, "new argument name")
		v := material.Editor(u.th, s.argValEd, "value")
		k.TextSize, v.TextSize = SizeBody, SizeBody
		k.HintColor, v.HintColor = u.pal.Muted, u.pal.Muted
		k.Color, v.Color = u.pal.Fg, u.pal.Fg
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, u.fieldBoxW(true, "", k.Layout, "", "", gtx.Focused(s.argKeyEd))),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Flexed(1, u.fieldBoxW(true, "", v.Layout, "", "", gtx.Focused(s.argValEd))),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.ghostButton(&s.argAddBtn, "add", "", "Add this argument", true, u.addArgKey2)),
		)
	})
}

// addArgKey2 is the button half of the args add row (updateArgsAdd drains the
// same path from the update pass; the button gives the pointer the same door).
func (u *UI) addArgKey2() { u.addArgKey() }

// branchText is the KindStepList sentence: "N steps", "empty" or "absent".
// BranchState is not exposed through Document, so the three states are read off
// the value node the same way the kernel reads them: no node = absent, a
// sequence with nothing in it (or a bare `steps:`) = empty.
func (u *UI) branchText(wire string) string {
	if u.doc == nil {
		return "absent"
	}
	n := u.doc.FieldNode(u.sel, wire)
	if n == nil {
		return "absent"
	}
	switch {
	case n.Kind == yaml.SequenceNode && len(n.Content) == 0:
		return "empty"
	case n.Kind == yaml.SequenceNode:
		return strconv.Itoa(len(n.Content)) + " steps"
	case n.Kind == yaml.ScalarNode && n.Tag == "!!null":
		return "empty"
	}
	return "not a list (the Problems dock says why)"
}
