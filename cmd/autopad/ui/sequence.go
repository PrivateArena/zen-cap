package ui

import (
	"fmt"
	"image"
	"image/color"
	"strings"

	"autodsl"
	"gioui.org/font"
	"gioui.org/layout"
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

	// measure-first bookkeeping of the LAST laid-out row (sequence.go's
	// seqRow): the width the description cell was given, the width the
	// truncated description actually measures, and the digest's natural
	// width and the room it was laid out into. TestLongDescriptionNeverColli‐
	// desWithDigest asserts the two rects cannot intersect from THESE — the
	// same measure-then-paint arithmetic the row performs, exposed instead of
	// re-derived in the test.
	descAvail int
	descW     int
	digestW   int
	digestMax int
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

// sequencePane draws the centre card: a SectionTitle header and the Rows()
// list. The §7 footer strip is GONE as a permanent fixture: its ▲▼⎘✕+after
// commands now ride the SELECTED row as ghost icon-buttons, so the controls
// sit on the data they act on and the footer stops reading as part of the
// list. Scrolling: selecting through a NON-pointer path (Alt↑/↓, palette
// insert, problems click) brings the row into view.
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

	dims := u.paneCard(func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(u.sectionHeader("SEQUENCE", nil)),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.Y = 0
				return u.overlayList(gtx, &u.seqList, &u.seqScroll, len(lines), func(gtx layout.Context, i int) layout.Dimensions {
					gtx.Constraints.Min.Y = 0
					l := lines[i]
					switch l.kind {
					case lineNoDoc:
						return u.seqLine(gtx, u.pal.Muted,
							"no script open — open a script (--file) or press Ctrl+N.")
					case lineEmpty:
						return u.seqLine(gtx, u.pal.Warn,
							"no steps — pick one from the palette.")
					default:
						return u.seqRow(gtx, l.idx, l.row, labels, rows)
					}
				})
			}),
		)
	})(gtx)
	s.prune(selIdx)
	return dims
}

func (u *UI) seqLine(gtx layout.Context, ink color.NRGBA, text string) layout.Dimensions {
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS}.Layout(gtx,
		u.lblMeta(text, ink).Layout)
}

// seqSummaryKeys are the fields a row's right-aligned mono summary shows, in
// priority order: the two that answer "what will this step DO" first.
var seqSummaryKeys = []string{
	"image", "text", "message", "duration", "command", "name",
	"scale_ref", "region", "window.title", "target",
}

// rowKeySummary is the row's right-hand mono digest, e.g.
// `scale_ref=682 · region=TL`. Values are shortened to 18 runes; absent keys
// are skipped. Two keys is the cap: the summary informs, it never competes
// with the name.
func (u *UI) rowKeySummary(r project.Row) string {
	if u.doc == nil {
		return ""
	}
	var parts []string
	for _, k := range seqSummaryKeys {
		n := u.doc.FieldNode(r.Ref, k)
		if n == nil || n.Kind != yaml.ScalarNode || n.Value == "" {
			continue
		}
		v := n.Value
		if len([]rune(v)) > 18 {
			v = string([]rune(v)[:17]) + "…"
		}
		parts = append(parts, k+"="+v)
		if len(parts) == 2 {
			break
		}
	}
	return strings.Join(parts, " · ")
}

// seqDescMin is the narrowest remainder that still gets a description: below
// it the digest alone stands (the digest answers "what will this step DO",
// the description is the sentence the tooltip already carries).
const seqDescMin unit.Dp = 80

// seqDesc lays the step's comment (or, when it has none, the catalog summary)
// into the width the row has left, with a REAL ellipsis measured against this
// very shaper (truncateWidth, the one chrome_test pins) — never the shaper's
// own truncator, which is what let the tail of a long description run into the
// right-aligned digest. With tip set, the full sentence hangs on this widget;
// seqRow sets it only when there is no digest to hang it on instead. A step
// that carries a `comment:` gets a markdown card on hover REGARDLESS — the
// row shows one flattened line, and the note may be many.
func (u *UI) seqDesc(gtx layout.Context, row project.Row, tip bool) layout.Dimensions {
	pal := u.pal
	avail := gtx.Constraints.Max.X
	if avail < gtx.Dp(seqDescMin) {
		return layout.Dimensions{}
	}
	// the step's own note outranks the catalog sentence: the comment says why
	// THIS step exists, and the summary it displaces stays reachable on the
	// digest's tooltip (seqRow) and in the palette.
	shown, source, isComment := row.Summary, row.Summary, false
	if row.Comment != "" {
		if p := mdPlainLine(row.Comment); p != "" {
			shown, source, isComment = p, row.Comment, true
		}
	}
	if shown == "" {
		return layout.Dimensions{}
	}
	text := truncateWidth(shown, avail, func(s string) int {
		return u.measureText(gtx, font.Font{}, SizeMeta, s)
	})
	if text == "" {
		return layout.Dimensions{}
	}
	draw := u.lblMeta(text, pal.Muted).Layout
	switch {
	case isComment:
		draw = u.mdTip("seqc:"+row.Ref.String(), source, draw)
	case tip:
		draw = u.tip("seq:"+row.Ref.String(), source, draw)
	}
	return draw(gtx)
}

// seqRow is the redesigned row: an indent guide for containers, `#N` in Mono,
// the checkbox, the action in semibold, the label as a chip, the description
// clipped with a real ellipsis (tooltip for the rest), a right-aligned mono
// summary of the step's key fields, and — on the SELECTED row only — the
// ghost row-actions. Selection is the accent-tinted background PLUS a 3px
// left bar; hover is a wash. All of it paints through paintBehind, because
// inside a list the min constraints are zero and a Stack-Expanded background
// would paint nothing (the exact bug the redesign measured).
func (u *UI) seqRow(gtx layout.Context, i int, row project.Row, labels map[string][]autodsl.Ref, rows []project.Row) layout.Dimensions {
	pal := u.pal
	key := row.Ref.String()
	click := u.seqUI.click(key)
	selected := u.sel.Equal(row.Ref)

	wash := Transparent
	switch {
	case selected:
		wash = pal.Selected()
	case click.Hovered():
		wash = pal.Hover()
	}

	content := func(gtx layout.Context) layout.Dimensions {
		depth := row.Depth - 1
		if depth < 0 {
			depth = 0
		}
		indent := gtx.Dp(Space.MD) + depth*gtx.Dp(Space.LG)
		cells := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				// the gutter: #N in Mono/MetaUI, fixed-width so rows align
				return layout.Inset{Right: Space.XS}.Layout(gtx,
					u.lblMono(fmt.Sprintf("#%d", i+1), SizeMeta, pal.Muted).Layout)
			}),
		}
		if row.ReadOnly != "" {
			// F7: the reason, and NO checkbox/buttons — editing an alias
			// would edit every user of the anchor.
			cells = append(cells, layout.Rigid(u.lblMeta(row.ReadOnly, pal.Error).Layout))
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
		nameInk := pal.Fg
		if !row.Enabled {
			nameInk = pal.Dim(pal.Fg, 0.55)
		}
		cells = append(cells,
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.lblH1(row.Action, nameInk).Layout))
		if row.Label != "" {
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return u.chip(gtx, row.Label, pal.Muted, Tint(pal.Fg, 14))
				}))
		}
		if !row.Enabled {
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return u.chip(gtx, "disabled", pal.Muted, pal.ChipWash(pal.Muted))
				}))
		}
		if u.doc != nil {
			if arrow := u.gotoArrow(u.doc.Script(), row.Ref, labels, rows); arrow != "" {
				cells = append(cells,
					layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
					layout.Rigid(u.lblMono(arrow, SizeMeta, pal.Accent).Layout))
			}
		}
		// the digest is measured FIRST (its natural width in its own font) so
		// the description below can be truncated into what is actually left;
		// Flex lays Rigid children out before Flexed ones, and the label is
		// laid out at its natural width by that pass.
		sum := u.rowKeySummary(row)
		switch row.Worst {
		case autodsl.SeverityError:
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(u.severityChip(key, "error", pal.Error, row)))
		case autodsl.SeverityWarning:
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(u.severityChip(key, "warn", pal.Warn, row)))
		}
		// the description: laid into the space that is left AFTER the digest
		// has been measured and reserved (seqDesc, measure-first). When there is
		// no digest to make room for, the description carries the tooltip itself.
		if row.Summary != "" || row.Comment != "" {
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = 0
					u.seqUI.descAvail = gtx.Constraints.Max.X
					d := u.seqDesc(gtx, row, sum == "")
					u.seqUI.descW = d.Size.X
					// the cell reports its FULL allocation even when the text is
					// shorter (word-boundary breaks): that is what pins the digest
					// to one x and makes the right column read as a column
					if d.Size.X < gtx.Constraints.Max.X {
						d.Size.X = gtx.Constraints.Max.X
					}
					return d
				}))
		} else {
			u.seqUI.descAvail, u.seqUI.descW = 0, 0
			cells = append(cells, layout.Flexed(1, flexedSpace))
		}
		// the right-hand mono digest of the step's own key fields. Its natural
		// width is measured before the row is laid out (Flex lays its Rigid
		// children first, so the description's Flexed cell never sees the space
		// the digest needs — the collision this fixes), and it carries the full
		// summary in a tooltip: when the description was dropped (or was cut
		// short), this is where the rest of the sentence lives.
		if sum != "" {
			digest := func(gtx layout.Context) layout.Dimensions {
				u.seqUI.digestMax = gtx.Constraints.Max.X
				d := u.lblMono(sum, SizeMeta, pal.Muted).Layout(gtx)
				u.seqUI.digestW = d.Size.X
				return d
			}
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.tip("seq:"+key, row.Summary, digest)))
		}
		// the row-actions: the §7 commands, ONLY on the selected row, as
		// ghost icon buttons
		if selected && row.ReadOnly == "" {
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.MD}.Layout),
				layout.Rigid(u.rowActions(row)),
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout))
		}
		return layout.Stack{}.Layout(gtx,
			// the indent guide sits in the gutter column
			layout.Expanded(func(gtx layout.Context) layout.Dimensions {
				for d := 0; d < depth; d++ {
					x := gtx.Dp(Space.MD) + d*gtx.Dp(Space.LG) + gtx.Dp(1)
					paintRect(gtx, image.Rect(x, 0, x+gtx.Dp(1), gtx.Constraints.Max.Y), pal.PaneLine)
				}
				return layout.Dimensions{}
			}),
			layout.Stacked(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Left: pxDp(gtx, indent-gtx.Dp(Space.MD))}.Layout(gtx,
					func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
					})
			}),
		)
	}

	clicked := pendingClick(click, gtx) // before the Layout: see pendingClick
	bar := gtx.Dp(BarWidth)
	dims := paintBehind(gtx, 0, wash, func(gtx layout.Context) layout.Dimensions {
		inner := click.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: Space.XS + 2, Bottom: Space.XS + 2}.Layout(gtx, content)
		})
		if selected {
			paintRect(gtx, image.Rect(0, 0, bar, inner.Size.Y), pal.Accent)
		}
		return inner
	})
	if clicked {
		u.selectRef(row.Ref)
		u.seqUI.selFromPtr = true
	}
	return dims
}

// rowActions are the selected row's ghost commands: ▲ ▼ ⎘ ✕ and "+ after",
// the same operations the keyboard has (Alt↑/↓, Delete) as icons. They are
// the frame-owned widgets (one per button), rendered only on this row.
func (u *UI) rowActions(row project.Row) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(u.ghostButton(&u.seqUI.upBtn, "", "▲", "Move up — Alt+↑", true, func() { u.moveSel(-1) })),
			layout.Rigid(u.ghostButton(&u.seqUI.downBtn, "", "▼", "Move down — Alt+↓", true, func() { u.moveSel(1) })),
			layout.Rigid(u.ghostIconButton(&u.seqUI.dupBtn, "", u.dupIcon(u.pal.Fg), "Duplicate (the copy keeps no label)", true, u.duplicateSel)),
			layout.Rigid(u.ghostButton(&u.seqUI.delBtn, "", "✕", "Delete — Delete key", true, func() { u.requestDelete(row) })),
			layout.Rigid(u.ghostButton(&u.seqUI.afterBtn, "after", "+", "Insert another step of this action after the selection", true,
				func() { u.insertFromPalette(row.Action) })),
		)
	}
}

// severityChip is the row's badge: clicking it jumps the PROBLEMS dock to
// the first finding of this row (jumpToProblems — the dock highlights the
// row, the source pane follows the line). With no finding to jump to (the
// chip can outlive the diagnostic by a frame) the honest fallback stands:
// select the row and print the kernel's first message.
func (u *UI) severityChip(key, text string, ink color.NRGBA, row project.Row) layout.Widget {
	btn := u.seqUI.chip(key)
	return func(gtx layout.Context) layout.Dimensions {
		clicked := pendingClick(btn, gtx) // before the Layout: see pendingClick
		d := btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return u.chip(gtx, text, ink, u.pal.ChipWash(ink))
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
