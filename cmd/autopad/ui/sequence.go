package ui

import (
	"fmt"
	"image"
	"image/color"
	"strings"

	"autodsl"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
	"gopkg.in/yaml.v3"

	"autopad/project"
)

// sequence.go is plan step 18: the centre pane, the Rows() list with the
// enable checkbox, the severity chip, the goto arrow, and the §7 footer
// strip [▲][▼][⎘][✕][+ after] acting on the selected row (plan D7: reorder
// is BUTTONS + Alt↑/↓, never pointer drag — the model only ever sees
// NewMoveOp, and a botched drag reorders steps, the worst failure this app
// can have).

// sequenceState is step 18's pane state. Per-row widgets are keyed by
// Ref.String() and pruned to the live rows every frame, so a positional Ref
// never shares a Clickable with the row that later inherited its index.
type sequenceState struct {
	rowClicks map[string]*widget.Clickable
	chips     map[string]*widget.Clickable
	checks    map[string]*widget.Bool

	// footer strip: one widget per button, owned by the frame (the shell's
	// rule — a shared Clickable would answer for two buttons).
	upBtn, downBtn, dupBtn, delBtn, afterBtn widget.Clickable

	// delete confirm (the dialog's own two answers):
	delYesBtn, delNoBtn widget.Clickable

	// scroll bookkeeping: bring the selection into view only when it moved
	// through a NON-pointer path (keyboard, palette insert) — scrolling a
	// row the user just clicked to the top of the viewport is a jump cut.
	lastSel    autodsl.Ref
	selFromPtr bool
}

func (s *sequenceState) init() {
	if s.rowClicks == nil {
		s.rowClicks = map[string]*widget.Clickable{}
	}
	if s.chips == nil {
		s.chips = map[string]*widget.Clickable{}
	}
	if s.checks == nil {
		s.checks = map[string]*widget.Bool{}
	}
}

func (s *sequenceState) click(key string) *widget.Clickable {
	b := s.rowClicks[key]
	if b == nil {
		b = new(widget.Clickable)
		s.rowClicks[key] = b
	}
	return b
}

func (s *sequenceState) chip(key string) *widget.Clickable {
	b := s.chips[key]
	if b == nil {
		b = new(widget.Clickable)
		s.chips[key] = b
	}
	return b
}

func (s *sequenceState) check(key string) *widget.Bool {
	b := s.checks[key]
	if b == nil {
		b = new(widget.Bool)
		s.checks[key] = b
	}
	return b
}

// prune drops per-row widgets no live row uses any more (rows are positional
// and constantly renumbered; the maps must not grow with dead indices).
func (s *sequenceState) prune(keep map[string]bool) {
	for k := range s.rowClicks {
		if !keep[k] {
			delete(s.rowClicks, k)
		}
	}
	for k := range s.chips {
		if !keep[k] {
			delete(s.chips, k)
		}
	}
	for k := range s.checks {
		if !keep[k] {
			delete(s.checks, k)
		}
	}
}

// ---------------------------------------------------------------------------
// pure helpers the tests drive (the pane calls exactly these)
// ---------------------------------------------------------------------------

// rowIndex is the row NUMBER (1-based, the "#n" the pane prints) of r in the
// Rows() order, or -1.
func rowIndex(rows []project.Row, r autodsl.Ref) int {
	for i, row := range rows {
		if row.Ref.Equal(r) {
			return i + 1
		}
	}
	return -1
}

// labelIndex maps every label of the script to EVERY Ref carrying it.
// Duplicates are kept (a duplicate label is legal YAML; F14/duplicate_label
// is the lint's job to call out — the pane only shows "⚠ dup" so the author
// sees WHICH goto is affected). Walk visits Functions in sorted order, so
// the slice order is deterministic (plan F12).
func labelIndex(s autodsl.Script) map[string][]autodsl.Ref {
	out := map[string][]autodsl.Ref{}
	autodsl.Walk(s, func(r autodsl.Ref, st autodsl.Step) {
		if st.Label == "" {
			return
		}
		out[st.Label] = append(out[st.Label], r)
	})
	return out
}

// sameList reports whether two Refs address positions in the SAME step list
// (same root, same parent chain) — the scope a duplicate label lives in.
func sameList(a, b autodsl.Ref) bool {
	if a.Fn != b.Fn || len(a.Hops) != len(b.Hops) {
		return false
	}
	pa, _ := a.Parent()
	pb, _ := b.Parent()
	return pa.Equal(pb)
}

// labelDuplicated reports whether the resolved target's own list carries the
// label more than once (the engine's `for idx := range steps { break }` then
// silently picks the first — the pane says so with "⚠ dup").
func labelDuplicated(idx map[string][]autodsl.Ref, target autodsl.Ref, label string) bool {
	n := 0
	for _, r := range idx[label] {
		if sameList(r, target) {
			n++
		}
	}
	return n > 1
}

// gotoTarget resolves a `goto` step's label the way the ENGINE does
// (pkg/automation/engine.go:101-118): search the step's OWN list first —
// first match wins, wherever it sits — then each enclosing list up to the
// root (plan F13). A function-rooted step stops at the function's root list:
// at run time a miss propagates out through `call` into the CALLER's list,
// but which caller(s) a function has is not a static fact, and the lint
// (pkg/autodsl/lint.go, lint.run) treats a function body as a separate root
// for the same reason — the arrow and the Problems dock must never disagree.
//
// ok is false when r is not a goto, names no target, or the target resolves
// nowhere (the lint's dangling_goto says it too).
func (u *UI) gotoTarget(s autodsl.Script, r autodsl.Ref) (autodsl.Ref, bool) {
	st, ok := autodsl.Resolve(s, r)
	if !ok || !strings.EqualFold(st.Action, "goto") || st.Target == "" {
		return autodsl.Ref{}, false
	}
	for depth := len(r.Hops); depth >= 1; depth-- {
		// The list at `depth` hops: parent chain Hops[:depth-1], branch of
		// Hops[depth-1] (the root list has no branch — Hop{0}.Branch is the
		// zero value by ref.go's own rule).
		parent := autodsl.Ref{Fn: r.Fn, Hops: append([]autodsl.Hop{}, r.Hops[:depth-1]...)}
		branch := r.Hops[depth-1].Branch
		for i := 0; ; i++ {
			m := parent.Child(i, branch)
			ms, ok := autodsl.Resolve(s, m)
			if !ok {
				break // end of this list
			}
			if ms.Label == st.Target {
				return m, true
			}
		}
	}
	return autodsl.Ref{}, false
}

// gotoArrow is the text the row prints after a goto's action: "" when r is
// not a resolvable goto line, otherwise "→ #k", optionally with " ⚠ dup"
// (same-list duplicate) or " (disabled)" (F14: the jump lands on a skipped
// step and resumes at the NEXT one), or "→ ✕ missing" when nothing matches.
// Exported-to-tests shape: the pane renders exactly this string, so the
// disabled/dup/missing assertions are made on the real render path.
func (u *UI) gotoArrow(s autodsl.Script, r autodsl.Ref, idx map[string][]autodsl.Ref, rows []project.Row) string {
	st, ok := autodsl.Resolve(s, r)
	if !ok || !strings.EqualFold(st.Action, "goto") {
		return ""
	}
	if st.Target == "" {
		return "" // missing_required already owns this in the Problems dock
	}
	target, ok := u.gotoTarget(s, r)
	if !ok {
		return "→ ✕ missing"
	}
	out := "→ ?"
	if n := rowIndex(rows, target); n > 0 {
		out = fmt.Sprintf("→ #%d", n)
	}
	if labelDuplicated(idx, target, st.Target) {
		out += " ⚠ dup"
	}
	if ts, ok := autodsl.Resolve(s, target); ok && !ts.IsEnabled() {
		out += " (disabled)"
	}
	return out
}

// needsDeleteConfirm is the pure ✕ predicate: deleting a step with children
// takes down a subtree, so the pointer path asks first (the keyboard Delete
// stays immediate — the shell already routes it, and one gesture's worth of
// hesitation is enough).
func needsDeleteConfirm(r project.Row) bool { return r.HasChildren }

// ---------------------------------------------------------------------------
// duplicate — a ui-side Op: Document exposes no node-level insert, and the
// project package is not this step's to extend, so the copy is expressed
// with the exported edit face: InsertAfter(action) + SetField per copied
// key. One Op on the undo stack, so one Undo removes the whole copy.
// ---------------------------------------------------------------------------

// cloneNode deep-copies a value node. The captured nodes are detached from
// the tree BEFORE the insert, so Apply/Redo can write the same copy twice
// without ever aliasing one node into two places. Alias pointers are kept
// (a copied alias still names the same anchor, which is valid YAML).
func cloneNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	if n.Content != nil {
		c.Content = make([]*yaml.Node, len(n.Content))
		for i, ch := range n.Content {
			c.Content[i] = cloneNode(ch)
		}
	}
	return &c
}

type duplicateOp struct {
	src    autodsl.Ref // the step being copied (its list position is the insert point)
	action string      // copied action (InsertAfter writes it)
	keys   []string    // wires to copy, capture order; never "action"/"label"
	nodes  map[string]*yaml.Node
	newRef autodsl.Ref
}

func (o *duplicateOp) Apply(d *project.Document) error {
	r, err := d.InsertAfter(o.src, o.action)
	if err != nil {
		return err
	}
	o.newRef = r
	for _, k := range o.keys {
		if err := d.SetField(r, k, cloneNode(o.nodes[k])); err != nil {
			return err
		}
	}
	return nil
}

func (o *duplicateOp) Undo(d *project.Document) error {
	// The exported delete op removes the copy and its own undo capture is
	// discarded with it — duplicate's inverse is "the copy never existed".
	return project.NewDeleteOp(o.newRef).Apply(d)
}

func (o *duplicateOp) Describe() string { return "duplicate " + o.src.String() }
func (o *duplicateOp) Target() autodsl.Ref {
	if !o.newRef.IsZero() {
		return o.newRef
	}
	return o.src
}

// duplicateSel is the footer ⎘. Read-only rows (alias/merged, F7) are
// refused with the kernel's reason. `label` is NEVER copied: labels must
// stay unique (duplicate_label), and the status says so.
func (u *UI) duplicateSel() {
	if u.doc == nil || u.sel.IsZero() {
		u.setStatus("duplicate: nothing selected", autodsl.SeverityWarning)
		return
	}
	rows := u.doc.Rows()
	i := rowIndex(rows, u.sel)
	if i < 0 {
		u.setStatus("duplicate: the selection is not a live row", autodsl.SeverityWarning)
		return
	}
	row := rows[i-1]
	if row.ReadOnly != "" {
		u.setStatus("duplicate "+row.Ref.String()+": "+row.ReadOnly, autodsl.SeverityError)
		return
	}
	op := &duplicateOp{src: row.Ref, action: row.Action, nodes: map[string]*yaml.Node{}}
	for _, k := range u.doc.Keys(row.Ref) {
		if k.Name == "action" || k.Name == "label" {
			continue // action is written by InsertAfter; label must not be copied
		}
		n := u.doc.FieldNode(row.Ref, k.Name)
		if n == nil {
			continue
		}
		op.keys = append(op.keys, k.Name)
		op.nodes[k.Name] = cloneNode(n)
	}
	if err := u.do(op); err != nil {
		return // u.do surfaced the kernel's reason
	}
	msg := fmt.Sprintf("duplicated %s as %s", row.Ref, op.newRef)
	if row.Label != "" {
		msg += " — the copy has no label (labels must stay unique)"
	}
	u.setStatus(msg, autodsl.SeverityInfo)
}

// requestDelete is the footer ✕: a step with children asks first (the same
// Stacked-dialog mechanism as the reflow confirm; Esc cancels).
func (u *UI) requestDelete(row project.Row) {
	if needsDeleteConfirm(row) && !u.pendingDelete {
		u.pendingDelete = true
		u.deleteTarget = row.Ref
		return
	}
	u.do(project.NewDeleteOp(row.Ref))
}

func (u *UI) confirmDelete() {
	r := u.deleteTarget
	u.pendingDelete = false
	u.deleteTarget = autodsl.Ref{}
	u.do(project.NewDeleteOp(r))
}

func (u *UI) cancelDelete() {
	u.pendingDelete = false
	u.deleteTarget = autodsl.Ref{}
}

// deleteConfirmDialog is drawn by the frame's dialogOverlay (app.go) when
// pendingDelete is set — the plan's §7 confirm for ✕ on a parent row.
func (u *UI) deleteConfirmDialog(gtx layout.Context) layout.Dimensions {
	where := "?"
	if u.doc != nil {
		where = u.deleteTarget.String()
	}
	return u.dialogCard(gtx, "delete this step and its children?",
		where+" has nested steps: deleting removes the whole subtree (undo brings it back verbatim).",
		dialogAction{&u.seqUI.delYesBtn, "Delete", u.confirmDelete},
		dialogAction{&u.seqUI.delNoBtn, "Cancel", u.cancelDelete},
	)
}

// ---------------------------------------------------------------------------
// the pane
// ---------------------------------------------------------------------------

// sequencePane draws §7's centre column: title, the Rows() list, and the
// footer strip. Scrolling: selecting through a NON-pointer path (Alt↑/↓,
// palette insert, problems click) brings the row into view.
//
// v0.10.1's layout.List has NO ScrollTo (that is widget.List, which measures
// child extents); layout/list.go:41-45 documents the honest mechanism —
// Position is read before Layout, so setting First = index, Offset = 0 is
// the "show me this child at the top" call. It is applied only when the row
// is outside the last frame's visible span, so a selection near the top
// never jumps.
func (u *UI) sequencePane(gtx layout.Context) layout.Dimensions {
	s := &u.seqUI
	s.init()

	var rows []project.Row
	var labels map[string][]autodsl.Ref
	if u.doc != nil {
		rows = u.doc.Rows()
		// computed ONCE per frame: the goto arrow needs both the label index
		// and the Rows() numbering, and Rows() re-renders every row's
		// diagnostics — per-row calls would be O(n²) on a real script.
		labels = labelIndex(u.doc.Script())
	}

	// scroll-into-view bookkeeping (before the list lays out).
	if !u.sel.Equal(s.lastSel) {
		if !s.selFromPtr {
			if i := rowIndex(rows, u.sel); i > 0 {
				pos := u.seqList.Position
				if i-1 < pos.First || i-1 >= pos.First+pos.Count {
					u.seqList.Position = layout.Position{First: i - 1, Offset: 0}
				}
			}
		}
		s.lastSel = u.sel
		s.selFromPtr = false
	}

	// list lines: the rows, or the empty affordance (laid out THROUGH the
	// list so the List's Position.Length is real from the first frame).
	type lineKind int
	const (
		lineRow lineKind = iota
		lineEmpty
		lineNoDoc
	)
	type line struct {
		kind lineKind
		row  project.Row
		idx  int
	}
	var lines []line
	for i, r := range rows {
		lines = append(lines, line{kind: lineRow, row: r, idx: i})
	}
	switch {
	case u.doc == nil:
		lines = []line{{kind: lineNoDoc}}
	case len(rows) == 0:
		lines = []line{{kind: lineEmpty}}
	}

	selIdx := map[string]bool{}
	for _, l := range lines {
		if l.kind == lineRow {
			selIdx[l.row.Ref.String()] = true
		}
	}

	pal := u.pal
	dims := layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			size := image.Point{X: gtx.Constraints.Min.X, Y: gtx.Constraints.Min.Y}
			paint.FillShape(gtx.Ops, pal.Bg, clip.Rect{Max: size}.Op())
			edge := image.Point{X: gtx.Dp(Space.XXS), Y: size.Y}
			paint.FillShape(gtx.Ops, pal.Recessed, clip.Rect{Max: edge}.Op())
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(Space.SM).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				head := material.Body2(u.th, "SEQUENCE")
				head.Color = pal.Fg
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(head.Layout),
					layout.Rigid(layout.Spacer{Height: Space.XS}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						gtx.Constraints.Min.Y = 0
						return u.seqList.Layout(gtx, len(lines), func(gtx layout.Context, i int) layout.Dimensions {
							gtx.Constraints.Min.Y = 0
							l := lines[i]
							switch l.kind {
							case lineNoDoc:
								return u.seqLine(gtx, pal.Faded(0.35),
									"no script open — open a script (--file) or press Ctrl+N.")
							case lineEmpty:
								return u.seqLine(gtx, pal.Warn,
									"no steps — pick one from the palette.")
							default:
								return u.seqRow(gtx, l.idx, l.row, labels, rows)
							}
						})
					}),
					layout.Rigid(layout.Spacer{Height: Space.XS}.Layout),
					layout.Rigid(u.seqFooter),
				)
			})
		}),
	)
	s.prune(selIdx)
	return dims
}

func (u *UI) seqLine(gtx layout.Context, ink color.NRGBA, text string) layout.Dimensions {
	l := material.Body2(u.th, text)
	l.Color = ink
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS}.Layout(gtx, l.Layout)
}

// seqRow draws one row: #n, the enabled checkbox (or the F7 read-only
// reason), action, label, one-line summary, the severity chip, the goto
// arrow. The whole row is the selection button.
func (u *UI) seqRow(gtx layout.Context, i int, row project.Row, labels map[string][]autodsl.Ref, rows []project.Row) layout.Dimensions {
	pal := u.pal
	key := row.Ref.String()
	click := u.seqUI.click(key)
	selected := u.sel.Equal(row.Ref)

	content := func(gtx layout.Context) layout.Dimensions {
		depth := row.Depth - 1
		if depth < 0 {
			depth = 0
		}
		num := material.Body2(u.th, fmt.Sprintf("#%d", i+1))
		num.Color = pal.Faded(0.5)
		pad := layout.Spacer{Width: Space.LG * unit.Dp(depth)}
		cells := []layout.FlexChild{
			layout.Rigid(pad.Layout),
			layout.Rigid(num.Layout),
			layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
		}
		if row.ReadOnly != "" {
			// F7: the reason, and NO checkbox/buttons — editing an alias
			// would edit every user of the anchor.
			why := material.Body2(u.th, row.ReadOnly)
			why.Color = pal.Error
			cells = append(cells, layout.Rigid(why.Layout))
		} else {
			b := u.seqUI.check(key)
			b.Value = row.Enabled
			changed := b.Update(gtx)
			cbx := material.CheckBox(u.th, b, "")
			cells = append(cells, layout.Rigid(cbx.Layout))
			if changed {
				u.do(project.NewToggleEnabledOp(row.Ref, b.Value))
			}
		}
		cells = append(cells, layout.Rigid(layout.Spacer{Width: Space.SM}.Layout))
		name := material.Body2(u.th, row.Action)
		name.Color = pal.Fg
		if !row.Enabled {
			name.Color = pal.Faded(0.45)
		}
		cells = append(cells, layout.Rigid(name.Layout))
		if !row.Enabled {
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return u.chip(gtx, "disabled", pal.Faded(0.35), pal.Recessed)
				}))
		}
		lbl := "—"
		lblInk := pal.Faded(0.5)
		if row.Label != "" {
			lbl = row.Label
			lblInk = pal.Fg
		}
		cells = append(cells,
			layout.Rigid(layout.Spacer{Width: Space.MD}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(u.th, lbl)
				l.Color = lblInk
				return l.Layout(gtx)
			}))
		if u.doc != nil {
			if arrow := u.gotoArrow(u.doc.Script(), row.Ref, labels, rows); arrow != "" {
				cells = append(cells,
					layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						a := material.Body2(u.th, arrow)
						if strings.Contains(arrow, "missing") {
							a.Color = pal.Error
						} else {
							a.Color = pal.Accent
						}
						return a.Layout(gtx)
					}))
			}
		}
		switch row.Worst {
		case autodsl.SeverityError:
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.severityChip(key, "✕", pal.Error, row)))
		case autodsl.SeverityWarning:
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.severityChip(key, "⚠", pal.Warn, row)))
		}
		sum := material.Body2(u.th, row.Summary)
		sum.Color = pal.Faded(0.35)
		sum.MaxLines = 1
		cells = append(cells,
			layout.Rigid(layout.Spacer{Width: Space.MD}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				return sum.Layout(gtx)
			}))
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
	}

	clicked := pendingClick(click, gtx) // before the Layout: see pendingClick
	dims := layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			if !selected {
				return layout.Dimensions{}
			}
			size := image.Point{X: gtx.Constraints.Max.X, Y: gtx.Constraints.Min.Y}
			paint.FillShape(gtx.Ops, pal.Selected(), clip.Rect{Max: size}.Op())
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return click.Layout(gtx, content)
		}),
	)
	if clicked {
		u.selectRef(row.Ref)
		u.seqUI.selFromPtr = true
	}
	return dims
}

// severityChip is the row's ✕/⚠ badge: clicking it jumps the PROBLEMS dock
// to the first finding of this row (step 20's jumpToProblems — the dock
// highlights the row, the source pane follows the line). With no finding to
// jump to (the chip can outlive the diagnostic by a frame) the honest
// fallback stands: select the row and print the kernel's first message.
func (u *UI) severityChip(key, text string, ink color.NRGBA, row project.Row) layout.Widget {
	btn := u.seqUI.chip(key)
	return func(gtx layout.Context) layout.Dimensions {
		clicked := pendingClick(btn, gtx) // before the Layout: see pendingClick
		d := btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.chip(gtx, text, ink, Tint(ink, 40))
		})
		if clicked {
			u.selectRef(row.Ref)
			u.seqUI.selFromPtr = true
			if u.jumpToProblems(row.Ref) {
				return d
			}
			for _, dg := range u.doc.Diags().ByRef(row.Ref) {
				if dg.Severity == row.Worst {
					u.setStatus(dg.String(), dg.Severity)
					break
				}
			}
		}
		return d
	}
}

// seqFooter is the §7 control strip under the list: the same commands the
// keyboard has (Alt↑/↓, Delete) as buttons, acting on the SELECTED row, so
// the buttons do not all live inside the scrolling rows (plan D7).
func (u *UI) seqFooter(gtx layout.Context) layout.Dimensions {
	none := func(gtx layout.Context) layout.Dimensions {
		l := material.Body2(u.th, "select a row to move, duplicate or delete")
		l.Color = u.pal.Faded(0.35)
		return l.Layout(gtx)
	}
	if u.doc == nil || u.sel.IsZero() || rowIndex(u.doc.Rows(), u.sel) < 0 {
		return none(gtx)
	}
	rows := u.doc.Rows()
	row := rows[rowIndex(rows, u.sel)-1]
	btns := []layout.FlexChild{
		layout.Rigid(u.button(&u.seqUI.upBtn, "▲", func() { u.moveSel(-1) })),
		layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
		layout.Rigid(u.button(&u.seqUI.downBtn, "▼", func() { u.moveSel(1) })),
		layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
		layout.Rigid(u.button(&u.seqUI.dupBtn, "⎘", u.duplicateSel)),
		layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
		layout.Rigid(u.button(&u.seqUI.delBtn, "✕", func() { u.requestDelete(row) })),
		layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
		layout.Rigid(u.button(&u.seqUI.afterBtn, "+ after", func() { u.insertFromPalette(row.Action) })),
	}
	if row.ReadOnly != "" {
		// F7: the strip explains itself instead of offering nothing.
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				l := material.Body2(u.th, row.ReadOnly)
				l.Color = u.pal.Error
				return l.Layout(gtx)
			}))
	}
	return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, btns...)
}
