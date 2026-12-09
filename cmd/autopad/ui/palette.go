package ui

import (
	"fmt"
	"image"
	"image/color"
	"sort"
	"strings"

	"autodsl"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"

	"autopad/project"
)

// palette.go is plan step 17: the left pane. One filter editor, the 29
// actions of the catalog filed under autodsl.Categories(), and a click that
// INSERTS (never selects-only — plan §7: "Palette click = InsertOp after the
// selection"; with a container selected, as its first child).
//
// The two stateful pieces (paletteGroups, computeInsertTarget) are pure: the
// pane and the click handler call them, and the tests drive them directly,
// so the insert-position contract is tested through the same code the click
// path runs (plan §11: real, not decorative).

// paletteGroup is one category section of the palette, already filtered.
//
//   - Actions holds the rows to RENDER: empty when the group is collapsed
//     (or when the filter matched nothing in it, in which case the group is
//     not returned at all).
//   - Hidden counts the matched actions a COLLAPSED group is hiding, so the
//     header can say "flow (3 hidden)" and a collapsed group can never look
//     empty while it has matches.
type paletteGroup struct {
	Name    string
	Actions []autodsl.ActionSpec
	Hidden  int
}

// paletteMatch is the filter predicate: case-insensitive substring over the
// action NAME and its Summary (plan §8's row), extended to the field names
// and descriptions, because the plan's own acceptance example — "double" ⇒
// click — only holds there: the word "double" appears in the catalog exactly
// once, in click's `clicks` field description ("2 is a real double-click"),
// in no name and no Summary. A search that cannot find the action the plan
// told it to find is the failure mode; the extra text is documentation the
// user is reading anyway.
func paletteMatch(spec autodsl.ActionSpec, low string) bool {
	if strings.Contains(strings.ToLower(spec.Action), low) ||
		strings.Contains(strings.ToLower(spec.Summary), low) {
		return true
	}
	for _, f := range spec.Fields {
		if strings.Contains(strings.ToLower(f.Name), low) ||
			strings.Contains(strings.ToLower(f.Description), low) {
			return true
		}
	}
	return false
}

// paletteGroups filters and files the catalog. `all` is autodsl.Catalog()
// (the pane always passes that; the parameter keeps the function testable
// with a fixture). Groups come out in autodsl.Categories() order; a group
// with no match is omitted entirely, so "no match at all" is the empty
// result the pane renders as the explicit nothing-matches line (never as a
// silently empty list).
func paletteGroups(all []autodsl.ActionSpec, filter string, collapsed map[string]bool) []paletteGroup {
	low := strings.ToLower(strings.TrimSpace(filter))
	matched := map[string][]autodsl.ActionSpec{}
	for _, spec := range all {
		if low != "" && !paletteMatch(spec, low) {
			continue
		}
		matched[spec.Category] = append(matched[spec.Category], spec)
	}
	var out []paletteGroup
	for _, name := range autodsl.Categories() {
		ms := matched[name]
		if len(ms) == 0 {
			continue
		}
		g := paletteGroup{Name: name}
		if collapsed[name] {
			g.Hidden = len(ms)
		} else {
			g.Actions = ms
		}
		out = append(out, g)
	}
	return out
}

// paletteHeaderLine is the group header's text. With a filter it counts
// matches against the category's size ("flow (3 of 7)") so the user can see
// a filter is narrowing; a collapsed group says what it hides.
func paletteHeaderLine(g paletteGroup, filter string, total int) string {
	switch {
	case g.Hidden > 0:
		return fmt.Sprintf("%s (%d hidden)", g.Name, g.Hidden)
	case filter != "":
		return fmt.Sprintf("%s (%d of %d)", g.Name, len(g.Actions), total)
	default:
		return g.Name
	}
}

// insertTarget is where a palette click (or the sequence footer's "+ after")
// lands, as the op arguments it becomes: NewInsertOpIn(t.Parent, t.Branch,
// t.At, action).
type insertTarget struct {
	Parent  autodsl.Ref
	Branch  autodsl.Branch
	At      int
	AsChild bool
	// Anchor is the human phrase the status line quotes:
	// `inserted "click" after steps[3]`.
	Anchor string
}

// computeInsertTarget is the whole palette-click contract (plan §7):
//
//   - selection whose action reads `steps` (loop, if_found, if_pixel,
//     if_window — DERIVED from the catalog via ActionReadsField, never a
//     hard-coded list) ⇒ insert as the FIRST child of its `steps` list;
//   - any other selection ⇒ insert AFTER it in the selection's own list
//     (the last hop names list + index, so `at` is index+1 of the same
//     branch);
//   - no selection ⇒ append to the root list, `at` counted from Rows()
//     order (the number of depth-1 rows is the root list's length).
//
// The selected row's Action comes from `rows` (project.Row.Action), which is
// the NODE's action — for an alias/merged row that is the resolved action,
// so a read-only container still gets the child treatment and the kernel,
// not this function, refuses the write (u.do surfaces the reason).
func computeInsertTarget(rows []project.Row, sel autodsl.Ref) insertTarget {
	if sel.IsZero() {
		at := 0
		for _, r := range rows {
			if r.Depth == 1 && r.Ref.Fn == "" {
				at++
			}
		}
		return insertTarget{Parent: autodsl.Ref{}, Branch: autodsl.BranchSteps, At: at, Anchor: "the root list"}
	}
	for _, r := range rows {
		if !r.Ref.Equal(sel) {
			continue
		}
		if autodsl.ActionReadsField(r.Action, "steps") {
			return insertTarget{Parent: sel, Branch: autodsl.BranchSteps, At: 0,
				AsChild: true, Anchor: sel.String()}
		}
		break
	}
	last := sel.Hops[len(sel.Hops)-1]
	parent, _ := sel.Parent()
	return insertTarget{Parent: parent, Branch: last.Branch, At: last.Index + 1, Anchor: sel.String()}
}

// paletteState is step 17's pane state: widgets live on the frame (via the
// UI field) so a scroll or a press is not reset by a rebuild.
type paletteState struct {
	filterEd *widget.Editor
	// filterRegistered pins the once-only append of filterEd's event tag to
	// u.focusTags (the editor IS its own event tag: widget/editor.go calls
	// event.Op(gtx.Ops, e) with itself).
	filterRegistered bool
	headerBtns       map[string]*widget.Clickable
	rowBtns          map[string]*widget.Clickable
	collapsedLoaded  bool
}

func (p *paletteState) init() {
	if p.filterEd == nil {
		p.filterEd = new(widget.Editor)
	}
	if p.headerBtns == nil {
		p.headerBtns = map[string]*widget.Clickable{}
	}
	if p.rowBtns == nil {
		p.rowBtns = map[string]*widget.Clickable{}
	}
}

func (p *paletteState) header(name string) *widget.Clickable {
	b := p.headerBtns[name]
	if b == nil {
		b = new(widget.Clickable)
		p.headerBtns[name] = b
	}
	return b
}

func (p *paletteState) row(action string) *widget.Clickable {
	b := p.rowBtns[action]
	if b == nil {
		b = new(widget.Clickable)
		p.rowBtns[action] = b
	}
	return b
}

// loadCollapsed seeds u.collapsed from the config once (PaletteCollapsed is
// the persisted field; the first palette frame is the honest moment — New
// runs before the config's semantics are even relevant to the pane).
func (u *UI) loadCollapsed() {
	p := &u.paletteUI
	if p.collapsedLoaded {
		return
	}
	p.collapsedLoaded = true
	for _, name := range u.cfg.PaletteCollapsed {
		u.collapsed[name] = true
	}
}

// persistCollapsed mirrors u.collapsed into the config and saves: a
// re-opened window should find the groups the operator folded away.
func (u *UI) persistCollapsed() {
	names := make([]string, 0, len(u.collapsed))
	for k, v := range u.collapsed {
		if v {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	u.cfg.PaletteCollapsed = names
	u.saveConfig()
}

// insertFromPalette is the palette row click: compute the position, run the
// undoable insert, select the new step, say so (plan §7's status contract:
// `inserted "click" after steps[3]`). A refused insert (read-only alias,
// broken tree) leaves u.do's kernel message standing — this only overwrites
// the status AFTER success.
func (u *UI) insertFromPalette(name string) {
	if u.doc == nil {
		u.setStatus("insert "+name+": no document open", autodsl.SeverityWarning)
		return
	}
	t := computeInsertTarget(u.doc.Rows(), u.sel)
	if err := u.do(project.NewInsertOpIn(t.Parent, t.Branch, t.At, name)); err != nil {
		return // u.do already surfaced the kernel's reason verbatim
	}
	u.setStatus(fmt.Sprintf("inserted %q after %s", name, t.Anchor), autodsl.SeverityInfo)
}

// palettePane draws the pane: title, filter editor, then u.paletteList over
// the group headers and rows. No layout.List is constructed here (the field
// one, plan §7); no colour literal (theme.go owns those).
func (u *UI) palettePane(gtx layout.Context) layout.Dimensions {
	p := &u.paletteUI
	p.init()
	u.loadCollapsed()

	// --- update pass (before layout: a keystroke filters this frame) ---
	if _, ok := p.filterEd.Update(gtx); ok {
		u.filter = p.filterEd.Text()
	}
	if u.wantFilterFocus {
		// "/" landed here: take the caret once, then stand down (the intent
		// is consumed per request, never sticky).
		gtx.Execute(key.FocusCmd{Tag: p.filterEd})
		u.wantFilterFocus = false
	}
	if !p.filterRegistered {
		// The editor registers itself as its own event tag during Layout
		// (widget/editor.go:720); gtx.Focused(p.filterEd) is the same query
		// editorFocused performs, so the tag IS the editor pointer.
		u.focusTags = append(u.focusTags, p.filterEd)
		p.filterRegistered = true
	}

	all := autodsl.Catalog()
	groups := paletteGroups(all, u.filter, u.collapsed)
	total := map[string]int{}
	for _, spec := range all {
		total[spec.Category]++
	}
	// Flatten to list lines: header, rows…, plus the explicit nothing-matches
	// line when a filter matched nothing anywhere (an empty list would read
	// as a bug, not as a verdict).
	type line struct {
		group   paletteGroup
		action  *autodsl.ActionSpec
		nothing bool
	}
	var lines []line
	matched := 0
	for _, g := range groups {
		lines = append(lines, line{group: g})
		matched += len(g.Actions) + g.Hidden
		for i := range g.Actions {
			a := g.Actions[i]
			lines = append(lines, line{action: &a})
		}
	}
	nothing := u.filter != "" && matched == 0
	if nothing {
		lines = append([]line{{nothing: true}}, lines...)
	}

	pal := u.pal
	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			size := image.Point{X: gtx.Constraints.Min.X, Y: gtx.Constraints.Min.Y}
			paint.FillShape(gtx.Ops, pal.Bg, clip.Rect{Max: size}.Op())
			edge := image.Point{X: gtx.Dp(Space.XXS), Y: size.Y}
			paint.FillShape(gtx.Ops, pal.Recessed, clip.Rect{Max: edge}.Op())
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(Space.SM).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				head := material.Body2(u.th, "PALETTE")
				head.Color = pal.Fg
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(head.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: Space.XS, Bottom: Space.XS}.Layout(gtx, u.filterBox)
					}),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						gtx.Constraints.Min.Y = 0
						return u.paletteList.Layout(gtx, len(lines), func(gtx layout.Context, i int) layout.Dimensions {
							gtx.Constraints.Min.Y = 0
							ln := lines[i]
							switch {
							case ln.nothing:
								return u.paletteNoMatch(gtx)
							case ln.action != nil:
								return u.paletteRow(gtx, *ln.action)
							default:
								return u.paletteHeader(gtx, ln.group, total[ln.group.Name])
							}
						})
					}),
				)
			})
		}),
	)
}

// filterBox is the search editor: hint and colours from the Palette, the
// text is u.filter (the toolbar's read-back label reads the same field).
func (u *UI) filterBox(gtx layout.Context) layout.Dimensions {
	p := &u.paletteUI
	ed := material.Editor(u.th, p.filterEd, "search actions — / to focus")
	ed.TextSize = TextSize
	ed.Color = u.pal.Fg
	ed.HintColor = u.pal.Faded(0.35)
	ed.SelectionColor = u.pal.Selected()
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS, Left: Space.XS, Right: Space.XS}.Layout(gtx, ed.Layout)
}

func (u *UI) paletteNoMatch(gtx layout.Context) layout.Dimensions {
	l := material.Body2(u.th, fmt.Sprintf("nothing matches %q", u.filter))
	l.Color = u.pal.Warn
	return layout.Inset{Top: Space.XS, Bottom: Space.XS}.Layout(gtx, l.Layout)
}

// paletteHeader is a collapsible group line: the whole line is the toggle.
func (u *UI) paletteHeader(gtx layout.Context, g paletteGroup, total int) layout.Dimensions {
	p := &u.paletteUI
	btn := p.header(g.Name)
	clicked := pendingClick(btn, gtx) // before the Layout: see pendingClick
	dims := btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		mark := "▾"
		if u.collapsed[g.Name] {
			mark = "▸"
		}
		txt := material.Body2(u.th, mark+" "+paletteHeaderLine(g, u.filter, total))
		txt.Color = u.pal.Faded(0.35)
		return layout.Inset{Top: Space.XS, Bottom: Space.XS}.Layout(gtx, txt.Layout)
	})
	if clicked {
		u.collapsed[g.Name] = !u.collapsed[g.Name]
		u.persistCollapsed()
	}
	return dims
}

// paletteRow is one action: name + one-line Summary + the chips. The WHOLE
// row is the insert button (plan §7: palette click inserts).
func (u *UI) paletteRow(gtx layout.Context, spec autodsl.ActionSpec) layout.Dimensions {
	p := &u.paletteUI
	btn := p.row(spec.Action)
	clicked := pendingClick(btn, gtx) // before the Layout: see pendingClick
	dims := btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		name := material.Body2(u.th, spec.Action)
		name.Color = u.pal.Fg
		summary := material.Body2(u.th, spec.Summary)
		summary.Color = u.pal.Faded(0.35)
		summary.MaxLines = 1
		var chips []layout.FlexChild
		if spec.InjectsInput {
			// "moves the pointer" must be visible WHILE authoring (plan §7).
			chips = append(chips, layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return u.chip(gtx, "moves the pointer", u.pal.Warn, Tint(u.pal.Warn, 40))
				}))
		}
		if spec.X11Only {
			chips = append(chips, layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return u.chip(gtx, "x11", u.pal.Accent, Tint(u.pal.Accent, 40))
				}))
		}
		return layout.Inset{Left: Space.MD}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			text := layout.Flex{Axis: layout.Vertical}
			d := text.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						append([]layout.FlexChild{layout.Rigid(name.Layout)}, chips...)...)
				}),
				layout.Rigid(summary.Layout),
			)
			return d
		})
	})
	if clicked {
		u.insertFromPalette(spec.Action)
	}
	return dims
}

// chip is the house state chip: Tint(col, alpha) behind a label drawn in the
// state colour itself (theme.go's Tint rule — never a saturated fill with
// page ink). Shared with the sequence pane (same package, one implementation).
func (u *UI) chip(gtx layout.Context, text string, ink, wash color.NRGBA) layout.Dimensions {
	label := material.Body2(u.th, text)
	label.Color = ink
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS, Left: Space.XS, Right: Space.XS}.Layout(gtx,
		func(gtx layout.Context) layout.Dimensions {
			return layout.Stack{}.Layout(gtx,
				layout.Expanded(func(gtx layout.Context) layout.Dimensions {
					size := image.Point{X: gtx.Constraints.Min.X, Y: gtx.Constraints.Min.Y}
					rr := clip.UniformRRect(image.Rectangle{Max: size}, gtx.Dp(Space.SM))
					paint.FillShape(gtx.Ops, wash, rr.Op(gtx.Ops))
					return layout.Dimensions{Size: size}
				}),
				layout.Stacked(label.Layout),
			)
		})
}
