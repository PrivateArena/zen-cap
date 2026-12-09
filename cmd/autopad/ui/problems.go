package ui

import (
	"image"
	"image/color"
	"sort"
	"strconv"

	"autodsl"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"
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
	// the three header pills (counters and filters) and the armed filter:
	// -1 = no filter, otherwise the autodsl.Severity shown alone.
	errPill, warnPill, infoPill widget.Clickable
	filter                      int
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
	p.filter = -1
}

// toggleFilter arms/disarms the severity filter: clicking a pill shows only
// that severity, clicking the armed pill (or another that becomes armed)
// moves the filter.
func (p *problemsState) toggleFilter(sev autodsl.Severity) {
	if p.filter == int(sev) {
		p.filter = -1
		return
	}
	p.filter = int(sev)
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

// problemsVisible is the dock's render list: the document's diagnostics
// sorted (and, when a counter pill is armed, only that severity), or — with
// no document — the startup notes as Info findings, so the operator who
// opened autopad on a broken config still reads the reason.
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
	if u.probUI.filter >= 0 {
		var filtered autodsl.Diagnostics
		for _, d := range out {
			if int(d.Severity) == u.probUI.filter {
				filtered = append(filtered, d)
			}
		}
		out = filtered
	}
	return out
}

// allProblems is problemsVisible WITHOUT the pill filter — the count source
// for the header (a filter must never hide the count it filters).
func (u *UI) allProblems() autodsl.Diagnostics {
	var out autodsl.Diagnostics
	if u.doc != nil {
		out = sortDiagnostics(u.doc.Diags())
	}
	if u.doc == nil {
		for _, n := range u.notes {
			out = append(out, autodsl.Diagnostic{Severity: autodsl.SeverityInfo, ListIndex: -1, Message: n})
		}
	}
	return out
}

// problemsPane draws the dock: a header of three pill counters (each one a
// filter), then the rows. The dock sits on the page (Bg), not in a card: it
// is a strip, and the hairline above separates it from the cards.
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

	all := u.allProblems()
	counts := countProblems(all)

	head := func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(u.sectionTitle("PROBLEMS").Layout),
			layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
			layout.Rigid(u.countPill(&p.errPill, "error", counts.Errors, pal.Error, autodsl.SeverityError)),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.countPill(&p.warnPill, "warning", counts.Warnings, pal.Warn, autodsl.SeverityWarning)),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.countPill(&p.infoPill, "info", counts.Infos, pal.OK, autodsl.SeverityInfo)),
		)
	}

	keep := map[string]bool{}
	for i, d := range diags {
		keep[problemKey(i, d)] = true
	}
	p.prune(keep)
	p.lastCount = len(diags)

	body := func(gtx layout.Context, i int) layout.Dimensions {
		if len(diags) == 0 {
			if counts.Errors+counts.Warnings+counts.Infos > 0 {
				// filtered to nothing: say so instead of pretending clean
				return u.probLine(gtx, pal.Muted, "nothing matches the filter \u2014 click the pill again")
			}
			return u.probLine(gtx, pal.OK, "\u2713 clean \u2014 nothing the engine would refuse")
		}
		d := diags[i]
		return u.problemRow(gtx, problemKey(i, d), i, d)
	}

	return layout.Stack{}.Layout(gtx,
		layout.Expanded(func(gtx layout.Context) layout.Dimensions {
			size := gtx.Constraints.Min
			paintRect(gtx, image.Rect(0, 0, size.X, gtx.Dp(1)), pal.PaneLine)
			return layout.Dimensions{Size: size}
		}),
		layout.Stacked(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: Space.XS, Bottom: Space.XXS, Left: Space.SM, Right: Space.SM}.Layout(gtx,
				func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(head),
						layout.Rigid(layout.Spacer{Height: Space.XXS}.Layout),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							gtx.Constraints.Min.Y = 0
							n := len(diags)
							if n == 0 {
								n = 1
							}
							return u.overlayList(gtx, &u.probList, &u.probScroll, n, body)
						}),
					)
				})
		}),
	)
}

// countPill is one header counter: a tinted pill in the severity colour that
// doubles as the filter toggle (armed pills get the accent ring of a selected
// control; clicking the armed pill clears the filter).
func (u *UI) countPill(btn *widget.Clickable, name string, n int, ink color.NRGBA, sev autodsl.Severity) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		clicked := pendingClick(btn, gtx)
		armed := u.probUI.filter == int(sev)
		bg := pal.PillWash(ink)
		if armed {
			bg = Tint(ink, 70)
		} else if btn.Hovered() {
			bg = Tint(ink, 48)
		}
		txt := strconv.Itoa(n) + " " + name
		if n != 1 {
			txt += "s"
		}
		// record the label, paint the pill against its REAL size, replay —
		// the same order chip() uses, so the wash never covers the text.
		m := op.Record(gtx.Ops)
		dims := btn.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			l := u.lblMeta(txt, ink)
			l.Font.Weight = font.Weight(600)
			return layout.Inset{Top: 2, Bottom: 2, Left: Space.XS + 2, Right: Space.XS + 2}.Layout(gtx, l.Layout)
		})
		call := m.Stop()
		paintRR(gtx, dims.Size, dims.Size.Y/2, bg)
		call.Add(gtx.Ops)
		if clicked {
			u.probUI.toggleFilter(sev)
		}
		return dims
	}
}

func problemKey(i int, d autodsl.Diagnostic) string {
	return strconv.Itoa(i) + "|" + d.Ref.String() + "|" + d.Code + "|" + strconv.Itoa(d.Line)
}

// probLine is the dock's plain coloured line.
func (u *UI) probLine(gtx layout.Context, ink color.NRGBA, text string) layout.Dimensions {
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS}.Layout(gtx,
		u.lblMeta(text, ink).Layout)
}

// problemRow is one dock line: a severity DOT, the path in Mono, the message
// in Body, the code right-aligned in Mono — and when the row is the focused
// one, the Selection wash plus the accent bar (the same language the
// sequence rows speak).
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
	focused := u.probUI.focused == i
	wash := Transparent
	switch {
	case focused:
		wash = pal.Selected()
	case btn.Hovered():
		wash = pal.Hover()
	}

	content := func(gtx layout.Context) layout.Dimensions {
		cells := []layout.FlexChild{
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				// the severity dot
				diam := gtx.Dp(8)
				size := image.Point{X: diam, Y: diam}
				paintRR(gtx, size, diam/2, Tint(ink, 255))
				return layout.Dimensions{Size: size}
			}),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Rigid(u.lblMono(loc, SizeMeta, pal.Muted).Layout),
			layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				return trunc(u.lblBody(d.Message, pal.Fg), 1).Layout(gtx)
			}),
		}
		if d.Code != "" {
			cells = append(cells,
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(u.lblMono(d.Code, SizeMeta, pal.Muted).Layout))
		}
		return layout.Inset{Top: 2, Bottom: 2}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
		})
	}

	clicked := pendingClick(btn, gtx) // before the Layout: see pendingClick
	dims := paintBehind(gtx, 0, wash, func(gtx layout.Context) layout.Dimensions {
		inner := btn.Layout(gtx, content)
		if focused {
			paintRect(gtx, image.Rect(0, 0, gtx.Dp(BarWidth), inner.Size.Y), pal.Accent)
		}
		return inner
	})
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
