package ui

import (
	"fmt"
	"reflect"
	"strings"

	"autodsl"
	"gioui.org/io/event"
	"gioui.org/layout"
	"gioui.org/widget"
	"gioui.org/widget/material"
	selects "github.com/gunir/gio-select"

	"autopad/project"
)

// scriptmeta.go is plan step 20's meta pane: the SCRIPT-level keys — `name`,
// the `window.{title,class}` selector and the whole `target:` block — rendered
// ABOVE the inspector form in the same column (plan §7: the right column is
// the property column; a fourth pane would be a fourth concept).
//
// Three rules carry the step's whole risk:
//
//   - the target rows are enumerated from TargetConfig's OWN yaml tags
//     (reflect, in struct order): the day the struct grows a field the form
//     shows it, and the day it renames one the form follows — D6 again;
//   - every keystroke validates through Document.ParseScriptField, which runs
//     the number through autodsl.ValidateTargetBounds over THE RESULTING
//     BLOCK (bounds are a property of the block, not of one field), and an
//     invalid field COMMITS NOTHING (plan F20);
//   - the buffers are seeded from the document when the document changes or
//     when the document moved under a field the operator is NOT editing
//     (undo, reload) — never mid-word in the field itself (the F22 caret
//     rule, the same live/reseed split as the step inspector).

// metaField is one script-level row: its editor (plus the target.type
// select), the last validation verdict, and the caret-rule bookkeeping.
type metaField struct {
	wire    string
	label   string
	desc    string
	ed      *widget.Editor
	sel     *selects.Select // target.type only: pick canonical, keep typing
	tag     event.Tag       // = fe.ed, the editor is its own tag (as in the form)
	err     string
	errSev  autodsl.Severity
	live    bool // text the operator typed that has not been committed
	hadFlag bool // held the keyboard focus on the previous frame
}

// metaState is the pane state, held on UI as metaUI like paletteUI/seqUI: the
// widgets survive across frames, and a rebuild happens only when the DOCUMENT
// changes — the selection does not matter at script level.
type metaState struct {
	doc        *project.Document
	order      []string
	by         map[string]*metaField
	tags       []event.Tag
	built      bool
	revealed   map[string]bool
	revealBtns map[string]*widget.Clickable
}

// metaWire is one row of the pane: the wire the commit writes, the label, and
// the sentence the operator gets instead of reading the .md (D6).
type metaWire struct {
	wire  string
	label string
	desc  string
}

// metaWires is the render list: the flat key, the window selector's two
// members, and one row per TargetConfig yaml tag in struct order.
func metaWires() []metaWire {
	out := []metaWire{
		{wire: "name", label: "name",
			desc: "the script's own name; the runner and the picker list scripts by their FILE name, so this line is for humans"},
		{wire: "window.title", label: "title",
			desc: "run-wide window selector: title substring the engine matches. A ${…} placeholder is substituted here (interp.go)"},
		{wire: "window.class", label: "class",
			desc: "run-wide window selector: WM_CLASS to match. A ${…} placeholder is substituted here"},
	}
	t := reflect.TypeOf(autodsl.TargetConfig{})
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		out = append(out, metaWire{
			wire:  "target." + name,
			label: name,
			desc:  targetFieldDesc(name, t.Field(i).Type.Kind()),
		})
	}
	return out
}

// targetFieldDesc is the one-line truth per target member. The ranges come
// from the same consts ValidateTargetBounds reads, so the pane and the
// validator can never disagree about what they claim.
func targetFieldDesc(name string, kind reflect.Kind) string {
	switch name {
	case "type":
		return "the backend the run drives; a canonical name or an alias, written back canonical"
	case "vfb_width", "vfb_height":
		lo, hi := boundsFor(name)
		return fmt.Sprintf("virtual display %s: %d–%d px. Xvfb allocates it up front, so an out-of-range value is refused before anything runs", name, lo, hi)
	case "scale":
		return fmt.Sprintf("resizes every capture of the run: %g–%g (0 keeps 1:1)", autodsl.MinTargetScale, autodsl.MaxTargetScale)
	case "port":
		return fmt.Sprintf("TCP port the backend dials: 1–%d", autodsl.MaxTargetPort)
	}
	if kind == reflect.Int || kind == reflect.Int64 {
		return "a whole number"
	}
	return "free text; these strings reach exec argv and socket dials, so they are length-bound"
}

func boundsFor(name string) (int, int) {
	switch name {
	case "vfb_width":
		return autodsl.MinVFBWidth, autodsl.MaxVFBWidth
	case "vfb_height":
		return autodsl.MinVFBHeight, autodsl.MaxVFBHeight
	}
	return 0, 0
}

// targetSelectItems is the target.type box: every canonical name, then every
// alias — an alias already in the FILE stays selectable, and choosing one
// writes the CANONICAL spelling (CanonicalTargetType), because the engine
// normalises and the file should not carry the drift.
func targetSelectItems() []selects.Item {
	names := autodsl.TargetTypeNames()
	aliases := autodsl.TargetTypeAliases()
	items := make([]selects.Item, 0, len(names)+len(aliases)+1)
	items = append(items, selects.Item{Value: "", Label: "— no target: x11 is the default —"})
	for _, n := range names {
		items = append(items, selects.Item{Value: n, Label: n})
	}
	for _, a := range aliases {
		canon, _ := autodsl.CanonicalTargetType(a)
		items = append(items, selects.Item{Value: a, Label: a + " → " + canon})
	}
	return items
}

// syncMeta rebuilds the buffers when — and only when — the DOCUMENT changed;
// on a same-document pass it only re-seeds fields the operator is NOT editing.
func (u *UI) syncMeta() {
	s := &u.metaUI
	if u.doc == nil {
		if s.built {
			u.dropFocusTags(s.tags)
			*s = metaState{}
		}
		return
	}
	if s.built && s.doc == u.doc {
		s.reseedFrom(u.doc)
		return
	}
	u.dropFocusTags(s.tags)
	*s = metaState{doc: u.doc, by: map[string]*metaField{}}
	s.built = true
	for _, w := range metaWires() {
		mf := &metaField{wire: w.wire, label: w.label, desc: w.desc}
		mf.ed = new(widget.Editor)
		mf.ed.SingleLine = true
		mf.ed.Submit = true
		mf.tag = mf.ed
		mf.ed.SetText(u.doc.ScriptField(w.wire))
		if w.wire == "target.type" {
			items := targetSelectItems()
			mf.sel = selects.New(items, indexOfValue(items, u.doc.ScriptField("target.type"))).InLayer(&u.popups)
		}
		s.order = append(s.order, w.wire)
		s.by[w.wire] = mf
		s.tags = append(s.tags, mf.tag)
	}
	u.focusTags = append(u.focusTags, s.tags...)
}

// reseedFrom pulls a field's text back from the document when the VALUE moved
// without the operator typing it (undo, reload, a reflow). A live field — text
// typed since the last commit — is left alone: that is the caret rule; the
// operator's half-typed word wins over the background until they commit or
// leave the field.
func (s *metaState) reseedFrom(d *project.Document) {
	for _, wire := range s.order {
		mf := s.by[wire]
		if mf == nil || mf.live {
			continue
		}
		want := d.ScriptField(wire)
		if mf.ed.Text() != want {
			mf.ed.SetText(want)
		}
		if mf.sel != nil {
			mf.sel.SetIndexQuiet(indexOfValue(targetSelectItems(), want))
		}
	}
}

// updateMeta drains every meta editor: a keystroke validates through the SAME
// gate the commit uses, Enter or focus-out commits, and an invalid field
// never writes. It runs in UI.Update because Editor.Layout drains its own
// event queue (F22).
func (u *UI) updateMeta(gtx layout.Context) bool {
	s := &u.metaUI
	if u.doc == nil || !s.built {
		return false
	}
	acted := false
	for _, wire := range s.order {
		mf := s.by[wire]
		if mf == nil {
			continue
		}
		for {
			ev, ok := mf.ed.Update(gtx)
			if !ok {
				break
			}
			acted = true
			switch ev.(type) {
			case widget.ChangeEvent:
				mf.live = true
				u.validateMeta(mf)
			case widget.SubmitEvent:
				u.commitMetaField(mf)
			}
		}
		if mf.sel != nil && mf.sel.Update(gtx) {
			mf.live = false
			u.commitMetaSelect(mf)
			acted = true
		}
		focused := gtx.Focused(mf.tag)
		if mf.hadFlag && !focused && mf.live {
			u.commitMetaField(mf)
			acted = true
		}
		mf.hadFlag = focused
	}
	return acted
}

// validateMeta is the keystroke verdict, in the kernel's own words. The error
// CODE stays in the message (target_bounds, type_error, target_type): the
// operator who reads it can grep it, and F20's test reads it too.
func (u *UI) validateMeta(mf *metaField) {
	mf.err, mf.errSev = "", autodsl.SeverityError
	if u.doc == nil {
		return
	}
	text := mf.ed.Text()
	if strings.TrimSpace(text) == "" {
		return // empty is a clear, not an error
	}
	if _, err := u.doc.ParseScriptField(mf.wire, text); err != nil {
		mf.err = strings.TrimPrefix(err.Error(), "project: ")
	}
}

// commitMetaField is the text write path: empty text clears the key (only
// when it is there); anything else re-parses through the SAME gate as
// validation, so a field showing a diagnostic right now cannot be written by
// Enter, focus-out, or anything else, whichever frame set the error (F20).
func (u *UI) commitMetaField(mf *metaField) {
	if u.doc == nil || mf == nil {
		return
	}
	mf.live = false
	text := mf.ed.Text()
	if strings.TrimSpace(text) == "" {
		mf.err = ""
		if !u.doc.ScriptFieldPresent(mf.wire) {
			return // absent already: tabbing through is not an edit
		}
		if err := u.doc.ClearScriptField(mf.wire); err != nil {
			mf.err = strings.TrimPrefix(err.Error(), "project: ")
			u.setStatus(mf.err, autodsl.SeverityError)
		}
		return
	}
	node, err := u.doc.ParseScriptField(mf.wire, text)
	if err != nil {
		u.validateMeta(mf) // put the refusal under the field, in its own colour
		return
	}
	if sameScalar(u.doc.ScriptFieldNode(mf.wire), node) {
		mf.err = ""
		return // the same bytes: no dirty flag, no re-check churn
	}
	if err := u.doc.SetScriptField(mf.wire, text); err != nil {
		u.validateMeta(mf)
		u.setStatus(strings.TrimPrefix(err.Error(), "project: "), autodsl.SeverityError)
		return
	}
	mf.err = ""
}

// commitMetaSelect is the target.type box's write path: the chosen item is a
// canonical name or an alias, and the wire written is CanonicalTargetType's
// answer — the file never grows the alias drift the engine happens to forgive.
// The empty entry clears the key (an absent target is x11 by default).
func (u *UI) commitMetaSelect(mf *metaField) {
	if u.doc == nil || mf == nil || mf.sel == nil {
		return
	}
	val := mf.sel.Selected().Value
	if strings.TrimSpace(val) == "" {
		mf.ed.SetText("")
		u.commitMetaField(mf)
		return
	}
	canon, known := autodsl.CanonicalTargetType(val)
	if !known {
		mf.err = "target_type: " + val
		return
	}
	mf.ed.SetText(canon)
	if u.doc.ScriptField("target.type") == canon {
		mf.err = ""
		return
	}
	if err := u.doc.SetScriptField("target.type", canon); err != nil {
		u.validateMeta(mf)
		u.setStatus(strings.TrimPrefix(err.Error(), "project: "), autodsl.SeverityError)
		return
	}
	mf.err = ""
}

// metaState is the pane state, held on UI as metaUI like paletteUI/seqUI: the
// widgets survive across frames, and a rebuild happens only when the DOCUMENT
// changes — the selection does not matter at script level.

// revealed remembers the script-level keys the operator pressed "+" on; the
// not-set lines collapse until asked (the redesign: the wall of absents was
// ten rows of noise around the two keys the script uses).
func (s *metaState) isRevealed(wire string) bool { return s.revealed[wire] }

func (s *metaState) reveal(wire string) {
	if s.revealed == nil {
		s.revealed = map[string]bool{}
	}
	s.revealed[wire] = true
}

func (s *metaState) revealBtn(wire string) *widget.Clickable {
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

// metaSectionOf is the script block's section for a wire: SCRIPT (name),
// WINDOW (the selector), TARGET (the target block).
func metaSectionOf(wire string) string {
	switch {
	case strings.HasPrefix(wire, "window."):
		return "WINDOW"
	case strings.HasPrefix(wire, "target."):
		return "TARGET"
	default:
		return "SCRIPT"
	}
}

// metaRow renders one script-level wire inside the inspector's shared scroll
// list: a set key wears the Field treatment (label above, one help line with
// the full sentence in a tooltip); a key the document does not set collapses
// to `key — not set +`, and the + reveals the editor (it writes nothing).
func (u *UI) metaRow(gtx layout.Context, wire string) layout.Dimensions {
	s := &u.metaUI
	mf := s.by[wire]
	if mf == nil || u.doc == nil {
		return layout.Dimensions{}
	}
	pal := u.pal
	label := shortMetaLabel(wire)
	if !u.doc.ScriptFieldPresent(wire) && !s.isRevealed(wire) {
		btn := s.revealBtn(wire)
		clicked := pendingClick(btn, gtx)
		d := layout.Inset{Top: 2, Bottom: Space.XS}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(u.lblKey(label, pal.Muted).Layout),
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(u.lblMeta("— not set", pal.Muted).Layout),
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(u.ghostButton(btn, "", "+", "Add "+wire+" to the script", true, nil)),
			)
		})
		if clicked {
			s.reveal(wire)
		}
		return d
	}
	var body layout.Widget
	switch {
	case mf.sel != nil:
		// target.type: the box IS the select — canonical spellings and
		// aliases are the whole value space. The editor stays the commit
		// target (commitMetaSelect writes through it).
		body = centeredV(mf.sel.LayoutFunc(u.selStyle()))
	default:
		ed := material.Editor(u.th, mf.ed, "absent")
		ed.TextSize = SizeBody
		ed.Color = pal.Fg
		ed.HintColor = pal.Muted
		ed.SelectionColor = pal.Selected()
		body = ed.Layout
	}
	short := mf.desc
	if len(short) > 120 {
		short = short[:120]
	}
	box := u.fieldBoxW(true, label, body, short, mf.desc,
		gtx.Focused(mf.tag) || (mf.sel != nil && mf.sel.IsOpen()))
	cells := []layout.FlexChild{layout.Rigid(box)}
	if mf.err != "" {
		ink := pal.Error
		if mf.errSev == autodsl.SeverityWarning {
			ink = pal.Warn
		}
		msg := mf.err
		cells = append(cells, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.lblMeta(msg, ink).Layout(gtx)
		}))
	}
	return layout.Inset{Top: Space.XS + 2, Bottom: Space.XS}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, cells...)
		})
}

// shortMetaLabel is the wire's label inside its section: the section header
// already says TARGET, so the field is "port", not "target · port".
func shortMetaLabel(wire string) string {
	for _, p := range []string{"target.", "window."} {
		if strings.HasPrefix(wire, p) {
			return strings.TrimPrefix(wire, p)
		}
	}
	return wire
}
