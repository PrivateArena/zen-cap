package ui

import (
	"image"
	"image/color"
	"sort"
	"strconv"

	"autodsl"
	"gioui.org/layout"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// problems.go is plan step 20's dock: every diagnostic the kernel produced, in
// the order the operator has to fix them, and the cross-pane jump that turns
// "there is a problem" into "look at this line".
//
// The sort is the whole product here. The kernel returns findings in the order
// its rules fired; an author scanning a 40-step script needs errors first, then
// top-to-bottom. That ordering is also what the SOURCE pane's jump relies on, so
// it lives in one pure function with a test (TestSortDiagnosticsPutsErrorsFirst)
// rather than being re-derived at each call site.

// problemsState is the dock's pane state: one Clickable per visible row, keyed
// by the diagnostic's position in the sorted list (pruned every frame, like the
// sequence pane's maps), plus the scroll request the frame applies before
// Layout.
type problemsState struct {
	clicks map[string]*widget.Clickable
	// focused is the row the last click or jumpToProblems selected; it is drawn
	// with the selection band so the operator can see which line the SOURCE
	// pane is highlighting.
	focused int
	// pendingScroll is the row index to bring into view, or -1 for none. v0.10.1
	// layout.List has no ScrollTo: Position is read BEFORE Layout, so setting
	// {First: i, Offset: 0} here is the "show me this child" call (the same
	// mechanism sequence.go uses).
	pendingScroll int
	// lastCount keeps the click map from being rebuilt when nothing changed.
	lastCount int
}

func (p *problemsState) init() {
	if p.clicks == nil {
		p.clicks = map[string]*widget.Clickable{}
	}
	p.focused = -1
	p.pendingScroll = -1
}

func (p *problemsState) click(key string) *widget.Clickable {
	b := p.clicks[key]
	if b == nil {
		b = new(widget.Clickable)
		p.clicks[key] = b
	}
	return b
}

func (p *problemsState) prune(keep map[string]bool) {
	for k := range p.clicks {
		if !keep[k] {
			delete(p.clicks, k)
		}
	}
}

// sortDiagnostics returns a sorted COPY: Error → Warning → Info, then Line, then
// the Ref's string, then the code so two findings on one line keep a stable
// order. It never reorders the caller's slice (Document.Diags hands out the
// document's own list, and sorting it in place would silently change what the
// save gate and the sequence chips walk).
func sortDiagnostics(ds autodsl.Diagnostics) autodsl.Diagnostics {
	out := make(autodsl.Diagnostics, len(ds))
	copy(out, ds)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Severity != b.Severity {
			return a.Severity < b.Severity // SeverityError is the zero value: errors first
		}
		if a.Line != b.Line {
			// Line 0 means "the kernel had no line for this one" (a script-level
			// finding); it sorts LAST within its severity, not above the file.
			if a.Line == 0 {
				return false
			}
			if b.Line == 0 {
				return true
			}
			return a.Line < b.Line
		}
		if ra, rb := a.Ref.String(), b.Ref.String(); ra != rb {
			return ra < rb
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Message < b.Message
	})
	return out
}

// problemCounts is the counter header: "clean" must be as visible as a red
// count, so the header always prints, zero included.
type problemCounts struct {
	Errors, Warnings, Infos int
}

func countProblems(ds autodsl.Diagnostics) problemCounts {
	c := problemCounts{Errors: len(ds.Errors()), Warnings: len(ds.Warnings())}
	c.Infos = len(ds) - c.Errors - c.Warnings
	return c
}

func (c problemCounts) String() string {
	return strconv.Itoa(c.Errors) + " errors · " +
		strconv.Itoa(c.Warnings) + " warnings · " +
		strconv.Itoa(c.Infos) + " info"
}

// problemsDock sizes the dock (the frame calls it; the content is problemsPane).
func (u *UI) problemsDock(gtx layout.Context) layout.Dimensions {
	height := gtx.Dp(96)
	gtx.Constraints.Min.Y = height
	gtx.Constraints.Max.Y = height
	return u.problemsPane(gtx)
}

// problemsVisible is the dock's render list: the document's diagnostics sorted,
// or — with no document — the startup notes as Info findings, so the operator
// who opened autopad on a broken config still reads the reason.
func (u *UI) problemsVisible() autodsl.Diagnostics {
	var out autodsl.Diagnostics
	if u.doc != nil {
		out = sortDiagnostics(u.doc.Diags())
	}
	if u.doc == nil && len(u.notes) > 0 {
		for _, n := range u.notes {
			out = append(out, autodsl.Diagnostic{
				Severity:  autodsl.SeverityInfo,
				ListIndex: -1,
				Message:   n,
			})
		}
	}
	return out
}

// problemsPane draws the dock. Row click ⇒ u.selectRef(d.Ref) (a script-level
// diagnostic selects nothing but still moves the source pane) plus the source
// highlight of d.Line (plan §7).
func (u *UI) problemsPane(gtx layout.Context) layout.Dimensions {
	p := &u.probUI
	if p.clicks == nil {
		p.init()
		p.lastCount = -1
	}
	pal := u.pal
	diags := u.problemsVisible()

	// The scroll request is applied BEFORE Layout: layout.List reads Position
	// when it iterates, so a request set after the call is one frame late.
	if p.pendingScroll >= 0 && p.pendingScroll < len(diags) {
		if p.pendingScroll < u.probList.Position.First ||
			p.pendingScroll >= u.probList.Position.First+u.probList.Position.Count {
			u.probList.Position = layout.Position{First: p.pendingScroll, Offset: 0}
		}
	}
	p.pendingScroll = -1

	counts := countProblems(diags)
	head := func(gtx layout.Context) layout.Dimensions {
		title := material.Body2(u.th, "PROBLEMS")
		title.Color = pal.Fg
		n := material.Body2(u.th, counts.String())
		n.Color = pal.Faded(0.35)
		if counts.Errors > 0 {
			n.Color = pal.Error
		} else if counts.Warnings > 0 {
			n.Color = pal.Warn
		} else {
			n.Color = pal.OK
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(title.Layout),
			layout.Rigid(layout.Spacer{Width: Space.MD}.Layout),
			layout.Rigid(n.Layout))
	}

	keep := map[string]bool{}
	for i, d := range diags {
		keep[problemKey(i, d)] = true
	}
	p.prune(keep)
	p.lastCount = len(diags)

	body := func(gtx layout.Context, i int) layout.Dimensions {
		if len(diags) == 0 {
			return u.probLine(gtx, pal.OK, "clean — nothing the engine would refuse")
		}
		d := diags[i]
		return u.problemRow(gtx, problemKey(i, d), i, d)
	}

	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			size := gtx.Constraints.Min
			paint.FillShape(gtx.Ops, pal.Recessed, clip.Rect{Max: size}.Op())
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.UniformInset(Space.XS).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(head),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						gtx.Constraints.Min.Y = 0
						n := len(diags)
						if n == 0 {
							n = 1
						}
						return u.probList.Layout(gtx, n, body)
					}),
				)
			})
		}),
	)
}

func problemKey(i int, d autodsl.Diagnostic) string {
	return strconv.Itoa(i) + "|" + d.Ref.String() + "|" + d.Code + "|" + strconv.Itoa(d.Line)
}

// probLine is the dock's plain coloured line — the same shape as inspLine/
// seqLine, and the colour always arrives from the Palette (the caller picks
// the theme's severity role; no literal, plan F25).
func (u *UI) probLine(gtx layout.Context, ink color.NRGBA, text string) layout.Dimensions {
	l := material.Body2(u.th, text)
	l.Color = ink
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS}.Layout(gtx, l.Layout)
}

// problemRow is one dock line: the severity chip, the path, the message and the
// hint. The chip is the house chip — Tint(col,40) behind the colour, label in
// the state colour (theme.go's rule, measured by TestEveryPaletteReads).
func (u *UI) problemRow(gtx layout.Context, key string, i int, d autodsl.Diagnostic) layout.Dimensions {
	pal := u.pal
	btn := u.probUI.click(key)
	ink := u.severityColor(d.Severity)
	if d.Severity == autodsl.SeverityInfo {
		ink = pal.OK
	}
	loc := d.Path
	if loc == "" {
		loc = d.Ref.String()
	}
	if loc == "" {
		loc = "script"
	}
	if d.Line > 0 {
		loc += ":" + strconv.Itoa(d.Line)
	}

	content := func(gtx layout.Context) layout.Dimensions {
		msg := material.Body2(u.th, loc+"  "+d.Message)
		msg.Color = pal.Fg
		cells := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.chip(gtx, d.Severity.String()[:1], ink, Tint(ink, 40))
			}),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				return msg.Layout(gtx)
			}),
		}
		if d.Hint != "" {
			hint := material.Body2(u.th, "↳ "+d.Hint)
			hint.Color = pal.Faded(0.45)
			cells = append(cells, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				return hint.Layout(gtx)
			}))
		}
		if d.Code != "" {
			code := material.Body2(u.th, d.Code)
			code.Color = pal.Faded(0.45)
			cells = append(cells, layout.Rigid(code.Layout))
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
	}

	clicked := pendingClick(btn, gtx) // before the Layout: see pendingClick
	dims := layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			if u.probUI.focused != i {
				return layout.Dimensions{}
			}
			size := image.Point{X: gtx.Constraints.Max.X, Y: gtx.Constraints.Min.Y}
			paint.FillShape(gtx.Ops, pal.Selected(), clip.Rect{Max: size}.Op())
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return btn.Layout(gtx, content)
		}),
	)
	if clicked {
		u.clickDiagnostic(d)
	}
	return dims
}

// clickDiagnostic is the row's click handler, split out so a test can press the
// same path the pointer does.
func (u *UI) clickDiagnostic(d autodsl.Diagnostic) {
	if !d.Ref.IsZero() {
		u.selectRef(d.Ref)
	}
	// A script-level diagnostic (Ref zero) still moves the source pane: the
	// plan's §7 contract says the LINE is the useful half for those.
	if d.Line > 0 {
		u.focusSourceLine(d.Line)
	} else if l := u.docFieldLine(d); l > 0 {
		u.focusSourceLine(l)
	}
}

// docFieldLine is the fallback position for a diagnostic that carries no line:
// the key's own line when the finding names a field of a step.
func (u *UI) docFieldLine(d autodsl.Diagnostic) int {
	if u.doc == nil || d.Ref.IsZero() || d.Field == "" {
		return 0
	}
	return u.doc.FieldLine(d.Ref, d.Field)
}

// jumpToProblems is the sequence chip's cross-pane jump (the hook step 18 left
// a note about): focus the FIRST diagnostic of this Ref, select its row, and
// scroll the dock so the operator sees the finding that goes with the chip.
func (u *UI) jumpToProblems(r autodsl.Ref) bool {
	if u.doc == nil {
		return false
	}
	for i, d := range u.problemsVisible() {
		if !d.Ref.Equal(r) {
			continue
		}
		u.probUI.focused = i
		u.probUI.pendingScroll = i
		if !d.Ref.IsZero() {
			u.selectRef(d.Ref)
		}
		if l := d.Line; l > 0 {
			u.focusSourceLine(l)
		} else if l := u.docFieldLine(d); l > 0 {
			u.focusSourceLine(l)
		}
		return true
	}
	return false
}

// updateProblemSelection keeps the dock's highlight honest across frames:
// the focused row is the FIRST diagnostic of the current selection (a row
// click, an ops-driven re-select and jumpToProblems all end in u.sel), and a
// focus index that no longer exists (the list shrank after a fix) is dropped.
// It runs in UI.Update, where the diagnostic list is already re-derived.
func (u *UI) updateProblemSelection() {
	p := &u.probUI
	diags := u.problemsVisible()
	if p.focused >= len(diags) {
		p.focused = -1
		p.pendingScroll = -1
	}
	if u.sel.IsZero() {
		return
	}
	for i, d := range diags {
		if d.Ref.Equal(u.sel) {
			p.focused = i
			return
		}
	}
	// The selection has no findings of its own: nothing stays highlighted.
	p.focused = -1
}

// selectProblem focuses row i of the dock without moving the selection (used by
// tests and by any future "next problem" key).
func (u *UI) selectProblem(i int) {
	u.probUI.focused = i
	u.probUI.pendingScroll = i
}
