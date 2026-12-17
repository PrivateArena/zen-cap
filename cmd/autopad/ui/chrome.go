// chrome.go is the redesign's widget kit: the primitives every pane draws
// with, so no pane paints a rectangle, a border, or a hover wash by hand
// again. The package rule still holds: no colour literal here — every paint
// takes a Palette token (theme.go is the only file that knows what a colour
// IS).
//
// The pieces:
//
//   - paintRR / strokeRR / paintRect: the paint primitives.
//   - paintBehind: the record-then-paint pattern. layout.Stack's Expanded
//     children are laid out against Constraints.Min, which is ZERO inside a
//     list row — that is why the old selection wash and the old chip wash
//     painted nothing the eye could see. Lay the content into a macro first,
//     paint against the REAL size, replay the macro.
//   - sectionTitle / sectionHeader: the ALL-CAPS header with its rule.
//   - paneCard: the three-surface card every pane sits on.
//   - fieldBox: the Field treatment every editable thing wears — inset box,
//     border, accent focus ring, label above, one-line help below.
//   - chip: the real pill (tinted bg + coloured ink).
//   - ghostButton / primaryButton: flat toolbar buttons; the accent-filled
//     one is Save, and only while the document is dirty.
//   - tip: hover tooltips (v0.10.1 ships no tooltip widget, so this is the
//     house one: pointer Enter/Leave on a registered tag, a delay, and an
//     op.Defer so the box paints above everything the frame drew later).
//   - truncate: a REAL ellipsis, measured, breaking at a word boundary.

package ui

import (
	"image"
	"image/color"
	"strings"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"
	"gioui.org/widget/material"
)

// tipDelay is how long the pointer must rest on a site before its tooltip
// appears — long enough that sweeping the mouse never lights the window up.
const tipDelay = 500 * time.Millisecond

// ---------------------------------------------------------------------------
// paint primitives
// ---------------------------------------------------------------------------

// paintRR fills a rounded rectangle at the origin.
func paintRR(gtx layout.Context, size image.Point, radius int, col color.NRGBA) {
	if size.X <= 0 || size.Y <= 0 || col.A == 0 {
		return
	}
	paint.FillShape(gtx.Ops, col, clip.UniformRRect(image.Rectangle{Max: size}, radius).Op(gtx.Ops))
}

// strokeRR draws a rounded-rectangle border of width w around rect.
func strokeRR(gtx layout.Context, rect image.Rectangle, radius, width int, col color.NRGBA) {
	if rect.Dx() <= 0 || rect.Dy() <= 0 || col.A == 0 {
		return
	}
	st := clip.Stroke{Path: clip.UniformRRect(rect, radius).Path(gtx.Ops), Width: float32(width)}.Op().Push(gtx.Ops)
	paint.Fill(gtx.Ops, col)
	st.Pop()
}

// paintRect fills a plain rectangle (hairlines, bars, gutters).
func paintRect(gtx layout.Context, rect image.Rectangle, col color.NRGBA) {
	if rect.Dx() <= 0 || rect.Dy() <= 0 || col.A == 0 {
		return
	}
	paint.FillShape(gtx.Ops, col, clip.Rect(rect).Op())
}

// paintBehind lays content out into a macro, paints col behind its REAL
// bounds, then replays the drawing. See the file header for why Stack and
// Expanded are the wrong tool inside a list row.
func paintBehind(gtx layout.Context, radius int, col color.NRGBA, w layout.Widget) layout.Dimensions {
	m := op.Record(gtx.Ops)
	dims := w(gtx)
	call := m.Stop()
	if radius > 0 {
		paintRR(gtx, dims.Size, radius, col)
	} else {
		paintRect(gtx, image.Rectangle{Max: dims.Size}, col)
	}
	call.Add(gtx.Ops)
	return dims
}

// ---------------------------------------------------------------------------
// labels: the type scale, one call per style
// ---------------------------------------------------------------------------

// label builds a label in the house type scale.
func (u *UI) label(s string, size unit.Sp, weight font.Weight, ink color.NRGBA) material.LabelStyle {
	l := material.Label(u.th, size, s)
	l.Color = ink
	l.Font.Weight = weight
	return l
}

// lblH1 is a step's name / a document title: 15sp semibold.
func (u *UI) lblH1(s string, ink color.NRGBA) material.LabelStyle {
	return u.label(s, SizeH1, font.Weight(600), ink)
}

// lblBody is a value: 13sp regular.
func (u *UI) lblBody(s string, ink color.NRGBA) material.LabelStyle {
	return u.label(s, SizeBody, font.Weight(0), ink)
}

// lblMeta is help text / a description / a path: 11sp regular.
func (u *UI) lblMeta(s string, ink color.NRGBA) material.LabelStyle {
	return u.label(s, SizeMeta, font.Weight(0), ink)
}

// lblKey is the wire-name label ABOVE a field box: Mono at Body size, weight
// 400. It used to be Mono/MetaUI like the section title next to it, which is
// why "STEP" and "duration" read as one line; Body size makes the hierarchy
// unmistakable while the Mono face keeps it a key, not prose.
func (u *UI) lblKey(s string, ink color.NRGBA) material.LabelStyle {
	l := u.label(s, SizeBody, font.Weight(400), ink)
	l.Font.Typeface = MonoFace
	return l
}

// lblMono is a key, a wire name, a number: Go Mono at size.
func (u *UI) lblMono(s string, size unit.Sp, ink color.NRGBA) material.LabelStyle {
	l := u.label(s, size, font.Weight(0), ink)
	l.Font.Typeface = MonoFace
	return l
}

// trunc clips a label to maxLines with a REAL ellipsis: v0.10.1's
// LabelStyle.Truncator is the shaper's own, so "…" replaces the tail of the
// text instead of a hard rune cut mid-word.
func trunc(l material.LabelStyle, maxLines int) material.LabelStyle {
	l.MaxLines = maxLines
	l.Truncator = "…"
	return l
}

// sectionTitle is the pane/section header: 10sp semibold Muted caps. Gio has
// no tracking knob, so the letterspacing is faked by joining the string's
// runes with thin spaces — the WORDS stay greppable, the eye reads a header.
func (u *UI) sectionTitle(s string) material.LabelStyle {
	return u.label(spacedCaps(s), SizeSection, font.Weight(600), u.pal.Muted)
}

var thinSpace = []rune{'\u2009'}[0]

// spacedCaps letterspaces a short caps label (the SectionTitle look).
func spacedCaps(s string) string {
	out := make([]rune, 0, 2*len(s))
	for i, r := range s {
		if i > 0 && r != ' ' {
			out = append(out, thinSpace)
		}
		out = append(out, r)
	}
	return string(out)
}

// sectionHeader lays the title, an optional right-aligned trailing widget,
// the hairline rule under it, and the 8px of air before content.
func (u *UI) sectionHeader(title string, trailing layout.Widget) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		cells := []layout.FlexChild{layout.Rigid(u.sectionTitle(title).Layout)}
		if trailing != nil {
			cells = append(cells,
				layout.Flexed(1, flexedSpace),
				layout.Rigid(trailing))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
			}),
			layout.Rigid(layout.Spacer{Height: Space.XXS}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				w := gtx.Constraints.Max.X
				if w <= 0 {
					w = gtx.Constraints.Min.X
				}
				h := gtx.Dp(1)
				paintRect(gtx, image.Rect(0, 0, w, h), pal.PaneLine)
				return layout.Dimensions{Size: image.Point{X: w, Y: h}}
			}),
			layout.Rigid(layout.Spacer{Height: Space.SM}.Layout),
		)
	}
}

// ---------------------------------------------------------------------------
// the pane card
// ---------------------------------------------------------------------------

// paneCard wraps a pane in the card: the page (Bg) shows through a 4px gap,
// the card face (Pane) is rounded with a 1px border, the content sits inside
// 12px of padding. Every pane in the row goes through this.
func (u *UI) paneCard(content layout.Widget) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		return layout.UniformInset(Space.XS).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return paintBehind(gtx, gtx.Dp(CardRadius), pal.Pane, func(gtx layout.Context) layout.Dimensions {
				dims := layout.UniformInset(Space.SM).Layout(gtx, content)
				// the border rides on top of everything the card drew
				strokeRR(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(CardRadius), gtx.Dp(1), pal.PaneLine)
				return dims
			})
		})
	}
}

// ---------------------------------------------------------------------------
// the field box: every editable thing wears this
// ---------------------------------------------------------------------------

// fieldBox draws the inset Field around an editor/select: the label ABOVE,
// the 28dp box (Field bg, 1px border, 2px accent ring when focused), and the
// help line BELOW — one MetaUI line, truncated, the full text in a tooltip.
//
// The label is SizeBody/400 (lblKey's slot in the hierarchy): the ALL-CAPS
// section title above a form is SizeSection, and at the old shared MetaUI
// size the two read as one line (the redesign's complaint, measured).
func (u *UI) fieldBox(labelName string, w layout.Widget, help, tipText string, focused bool) layout.Widget {
	return u.fieldBoxW(false, labelName, w, help, tipText, focused)
}

// fieldBoxW is fieldBox with the label's own width optional (microSelect has
// already printed the title above the box) and the box's width decided by
// `fill`: a combo box reports its natural (text) width, and a Field that
// hugs a 60px select in a 360px column looks like a different widget family
// — the form's boxes all speak full width, so fill stretches the box to the
// width the row handed the fieldBox (the select stays left-aligned in it,
// where the text fields' text starts).
func (u *UI) fieldBoxW(fill bool, labelName string, w layout.Widget, help, tipText string, focused bool) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		cells := []layout.FlexChild{}
		if labelName != "" {
			// The field label sits BELOW the ALL-CAPS section title, so it must
			// not compete with it: SizeBody at weight 400 (the redesign's fix
			// for "the caps title and the label read as one line").
			lbl := u.label(labelName, SizeBody, font.Weight(400), pal.Muted)
			cells = append(cells,
				layout.Rigid(lbl.Layout),
				layout.Rigid(layout.Spacer{Height: Space.XXS}.Layout))
		}
		box := func(gtx layout.Context) layout.Dimensions {
			gtx.Constraints.Min.Y = maxInt(gtx.Constraints.Min.Y, gtx.Dp(FieldHeight))
			if fill {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
			}
			return paintBehind(gtx, gtx.Dp(FieldRadius), pal.Field, func(gtx layout.Context) layout.Dimensions {
				dims := layout.Inset{Top: Space.XXS, Bottom: Space.XXS, Left: Space.XS + 2, Right: Space.XS + 2}.Layout(gtx, w)
				if fill && dims.Size.X < gtx.Constraints.Max.X {
					dims.Size.X = gtx.Constraints.Max.X
				}
				r := image.Rectangle{Max: dims.Size}
				if focused {
					strokeRR(gtx, r.Inset(-gtx.Dp(1)), gtx.Dp(FieldRadius), gtx.Dp(2), pal.Accent)
				} else {
					strokeRR(gtx, r, gtx.Dp(FieldRadius), gtx.Dp(1), pal.FieldLine)
				}
				return dims
			})
		}
		cells = append(cells, layout.Rigid(box))
		if help != "" {
			full := tipText
			if full == "" {
				full = help
			}
			cells = append(cells,
				layout.Rigid(layout.Spacer{Height: Space.XXS}.Layout),
				layout.Rigid(u.tip("help:"+labelName, full, func(gtx layout.Context) layout.Dimensions {
					return trunc(u.lblMeta(help, pal.Muted), 1).Layout(gtx)
				})))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, cells...)
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// chips and pills
// ---------------------------------------------------------------------------

// chip is the house pill: a tinted background, coloured ink, fully rounded.
// The signature is the old one so every call site kept working; the wash is
// painted between the measure and the replay (paintBehind's trick), which is
// what makes it visible inside a zero-min-constraint list row.
func (u *UI) chip(gtx layout.Context, text string, ink, wash color.NRGBA) layout.Dimensions {
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Top: 2, Bottom: 2, Left: Space.XS + 2, Right: Space.XS + 2}.Layout(gtx,
		trunc(u.lblMeta(text, ink), 1).Layout)
	call := m.Stop()
	paintRR(gtx, dims.Size, dims.Size.Y/2, wash)
	call.Add(gtx.Ops)
	return dims
}

// ---------------------------------------------------------------------------
// buttons
// ---------------------------------------------------------------------------

// ghostButton is the house toolbar button: transparent, Body ink, a Hover
// wash, icon + label, and a tooltip carrying the accelerator. A disabled
// ghost looks disabled (38% ink) and answers nothing.
func (u *UI) ghostButton(b *widget.Clickable, labelName, icon, tip string, enabled bool, act func()) layout.Widget {
	return u.ghostIconButton(b, labelName, func(gtx layout.Context) layout.Dimensions {
		if icon == "" {
			return layout.Dimensions{}
		}
		return u.lblMeta(icon, inkOf(u, enabled)).Layout(gtx)
	}, tip, enabled, act)
}

// inkOf is the ghostButton icon-label colour split: the wrapper above only
// needs the icon widget, whose ink follows the enabled state like the label
// ink of the button itself.
func inkOf(u *UI, enabled bool) color.NRGBA {
	if !enabled {
		return u.pal.Dim(u.pal.Fg, 0.62)
	}
	return u.pal.Fg
}

// ghostIconButton is ghostButton with a DRAWN icon (any widget): the text
// icons stay text, and the marks the font cannot render (dupIcon) arrive as
// primitives through here.
func (u *UI) ghostIconButton(b *widget.Clickable, labelName string, icon layout.Widget, tip string, enabled bool, act func()) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		ink := pal.Fg
		if !enabled {
			ink = pal.Dim(pal.Fg, 0.62) // 38% of the ink left
		}
		washA := Transparent
		if enabled && b.Hovered() {
			washA = pal.Hover()
		}
		body := func(gtx layout.Context) layout.Dimensions {
			cells := []layout.FlexChild{}
			if icon != nil {
				cells = append(cells,
					layout.Rigid(icon),
					layout.Rigid(layout.Spacer{Width: Space.XS}.Layout))
			}
			if labelName != "" {
				// ONE line: a squeezed button truncates, it never grows the
				// row (measured: an unwrapped label at ~0 width stacked the
				// glyphs 13 lines tall and stretched the sequence row to 124px).
				cells = append(cells, layout.Rigid(trunc(u.lblBody(labelName, ink), 1).Layout))
			}
			return layout.Inset{Top: Space.XS + 2, Bottom: Space.XS + 2, Left: Space.SM, Right: Space.SM}.Layout(gtx,
				func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, cells...)
				})
		}
		clicked := pendingClick(b, gtx) // BEFORE the Layout: see pendingClick
		content := func(gtx layout.Context) layout.Dimensions {
			if enabled {
				return b.Layout(gtx, body)
			}
			return body(gtx)
		}
		// the accelerator lives in the tooltip, not on the button face. The
		// TIP TEXT is part of the id: every icon-only row button shares the
		// label/icon pair ("+"), and a shared site means every + in the
		// window lights its tooltip when the pointer rests on one (measured
		// on a screenshot).
		content = u.tip("btn:"+labelName+"|"+tip, tip, content)
		dims := paintBehind(gtx, gtx.Dp(CardRadius), washA, content)
		if clicked && act != nil {
			act()
		}
		return dims
	}
}

// primaryButton is Save: accent-filled white text while the document is
// dirty, an accent OUTLINE while clean — the only button allowed colour.
func (u *UI) primaryButton(b *widget.Clickable, labelName, tip string, dirty bool, act func()) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		txtInk := pal.Accent
		if dirty {
			txtInk = pal.ContrastFg
		}
		body := func(gtx layout.Context) layout.Dimensions {
			l := trunc(u.lblBody(labelName, txtInk), 1)
			l.Font.Weight = font.Weight(600)
			return layout.Inset{Top: Space.XS + 2, Bottom: Space.XS + 2, Left: Space.SM, Right: Space.SM}.Layout(gtx, l.Layout)
		}
		clicked := pendingClick(b, gtx)
		bg := Transparent
		if dirty {
			bg = pal.Accent
			if b.Hovered() {
				bg = pal.Dim(pal.Accent, 0.12)
			}
		}
		dims := paintBehind(gtx, gtx.Dp(CardRadius), bg, func(gtx layout.Context) layout.Dimensions {
			return b.Layout(gtx, body)
		})
		if !dirty {
			strokeRR(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(CardRadius), gtx.Dp(1), pal.Accent)
		}
		if clicked {
			act()
		}
		return dims
	}
}

// hairlineSep is the vertical rule between toolbar groups.
func (u *UI) hairlineSep(gtx layout.Context) layout.Dimensions {
	w, h := gtx.Dp(1), gtx.Dp(22)
	paintRect(gtx, image.Rect(0, 0, w, h), u.pal.PaneLine)
	return layout.Dimensions{Size: image.Point{X: w, Y: h}}
}

// dangerButton is primaryButton's sibling for the irreversible answers of a
// card (Delete / Discard / Overwrite / Save-anyway): filled in the error
// colour, white ink. One per card, never the safe answer.
func (u *UI) dangerButton(b *widget.Clickable, labelName string, act func()) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		body := func(gtx layout.Context) layout.Dimensions {
			l := trunc(u.lblBody(labelName, pal.ContrastFg), 1)
			l.Font.Weight = font.Weight(600)
			return layout.Inset{Top: Space.XS + 2, Bottom: Space.XS + 2, Left: Space.SM, Right: Space.SM}.Layout(gtx, l.Layout)
		}
		clicked := pendingClick(b, gtx)
		bg := pal.Error
		if b.Hovered() {
			bg = pal.Dim(pal.Error, 0.12)
		}
		dims := paintBehind(gtx, gtx.Dp(CardRadius), bg, func(gtx layout.Context) layout.Dimensions {
			return b.Layout(gtx, body)
		})
		if clicked {
			act()
		}
		return dims
	}
}

// ---------------------------------------------------------------------------
// truncation: a real, measured ellipsis
// ---------------------------------------------------------------------------

// measureText lays s out in a throwaway op recording and reports its width
// in px. The paint is discarded with the recording; nothing can see it.
func (u *UI) measureText(gtx layout.Context, face font.Font, size unit.Sp, s string) int {
	m := op.Record(gtx.Ops)
	g2 := gtx
	g2.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Point{X: 1 << 20, Y: gtx.Constraints.Max.Y},
	}
	l := u.label(s, size, font.Weight(0), u.pal.Fg)
	l.Font = face
	l.MaxLines = 1
	dims := l.Layout(g2)
	m.Stop()
	return dims.Size.X
}

// truncateWidth is the pure core of truncate: cut text to the longest prefix
// (plus the ellipsis) that widthOf measures at or below maxW, preferring a
// break at a word boundary; when even the first word cannot fit, cut runes
// (so a long path still says something). A maxW of zero or less returns the
// empty string — never a stray "…".
func truncateWidth(text string, maxW int, widthOf func(string) int) string {
	const ell = "…"
	if maxW <= 0 || text == "" {
		return ""
	}
	if widthOf(text) <= maxW {
		return text
	}
	if widthOf(ell) > maxW {
		return ""
	}
	// widths grow with the prefix, so scan word boundaries front-to-back and
	// keep the last one that fits.
	best := ""
	for i := 1; i < len(text); i++ {
		if text[i] != ' ' {
			continue
		}
		cand := text[:i] + ell
		if widthOf(cand) <= maxW {
			best = cand
		} else {
			break
		}
	}
	if best != "" {
		return best
	}
	// no word boundary fits: cut by runes.
	runes := []rune(text)
	for n := len(runes) - 1; n >= 1; n-- {
		cand := string(runes[:n]) + ell
		if widthOf(cand) <= maxW {
			return cand
		}
	}
	return ell
}

// truncate cuts text to fit maxW px in the body face.
func (u *UI) truncate(gtx layout.Context, text string, maxW int) string {
	return truncateWidth(text, maxW, func(s string) int { return u.measureText(gtx, font.Font{}, SizeBody, s) })
}

// ---------------------------------------------------------------------------
// tooltips
// ---------------------------------------------------------------------------

// tipSite is one tooltip's hover state. It doubles as the event tag: the
// pointer Enter/Leave events of the area registered under it are exactly the
// signal "the pointer is resting on this truncated line".
type tipSite struct {
	entered bool
	pos     image.Point
	hoverAt time.Time
}

// tip wraps w in a hover area: after tipDelay of stillness, text appears in
// a tooltip painted at the end of the frame (op.Defer), so it never hides
// behind panes laid out later. Empty text is the honest "no tooltip".
func (u *UI) tip(id, text string, w layout.Widget) layout.Widget {
	if text == "" {
		return w
	}
	return u.hoverSite(id, w, func(gtx layout.Context, pos image.Point) {
		u.drawTip(gtx, pos, text)
	})
}

// mdTip is tip for a step's `comment:`: the hover card renders the markdown
// subset of markdown.go (hard line breaks, headings, lists, bold, code) in
// stead of the plain wrapped label. Blank markdown is "no tooltip".
func (u *UI) mdTip(id, markdown string, w layout.Widget) layout.Widget {
	if strings.TrimSpace(markdown) == "" {
		return w
	}
	return u.hoverSite(id, w, func(gtx layout.Context, pos image.Point) {
		u.drawMdTip(gtx, pos, parseMarkdown(markdown))
	})
}

// hoverSite is the shared bookkeeping under tip and mdTip: it registers the
// area under its own event tag, watches Enter/Move/Leave, and once the
// pointer has rested for tipDelay it calls show at the resting position.
func (u *UI) hoverSite(id string, w layout.Widget, show func(gtx layout.Context, pos image.Point)) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		dims := w(gtx)
		if u.tipSites == nil {
			u.tipSites = map[string]*tipSite{}
		}
		site := u.tipSites[id]
		if site == nil {
			site = new(tipSite)
			u.tipSites[id] = site
		}
		for {
			e, ok := gtx.Event(pointer.Filter{
				Target: site, Kinds: pointer.Enter | pointer.Move | pointer.Leave | pointer.Cancel,
			})
			if !ok {
				break
			}
			pe, ok := e.(pointer.Event)
			if !ok {
				continue
			}
			switch pe.Kind {
			case pointer.Enter:
				if !site.entered {
					site.entered = true
					site.hoverAt = gtx.Now
				}
				site.pos = pe.Position.Round()
			case pointer.Move:
				site.pos = pe.Position.Round()
			case pointer.Leave, pointer.Cancel:
				site.entered = false
			}
		}
		if site.entered {
			switch {
			case gtx.Now.IsZero():
				// the synthetic test gtx has no clock: a tooltip can never
				// light up there, which keeps test frames deterministic.
			case gtx.Now.Sub(site.hoverAt) >= tipDelay:
				show(gtx, site.pos)
			default:
				gtx.Execute(op.InvalidateCmd{At: site.hoverAt.Add(tipDelay)})
			}
		}
		// Register the area for the NEXT frame (drain first, register
		// after — the pattern gesture.Click uses). The registration is
		// PASS-THROUGH: a tooltip is a hover observer, and without PassOp
		// its area steals the events from the widget underneath — measured:
		// every button wrapped in a tip lost its click (the + of a not-set
		// row answered nothing on the desktop, and no headless test that
		// polls the model could see it).
		defer pointer.PassOp{}.Push(gtx.Ops).Pop()
		defer clip.Rect{Max: dims.Size}.Push(gtx.Ops).Pop()
		event.Op(gtx.Ops, site)
		return dims
	}
}

// drawTip paints the tooltip box near pos (pos is relative to the calling
// area's origin — the same coordinate space the deferred paint replays in).
func (u *UI) drawTip(gtx layout.Context, pos image.Point, s string) {
	pal := u.pal
	maxW := gtx.Dp(280)
	l := u.lblBody(s, pal.Fg)
	l.MaxLines = 4
	l.WrapPolicy = text.WrapWords
	padPx := gtx.Dp(Space.XS)
	m := op.Record(gtx.Ops)
	g2 := gtx
	g2.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Point{X: maxW - 2*padPx, Y: gtx.Constraints.Max.Y},
	}
	dims := l.Layout(g2)
	m.Stop() // the measure pass paints nothing; l is laid out again below
	box := image.Point{X: dims.Size.X + 2*padPx, Y: dims.Size.Y + 2*padPx}
	if box.X > maxW {
		box.X = maxW
	}
	m2 := op.Record(gtx.Ops)
	tr := op.Affine(f32.Affine2D{}.Offset(f32.Point{
		X: float32(pos.X + gtx.Dp(10)), Y: float32(pos.Y + gtx.Dp(16)),
	})).Push(gtx.Ops)
	paintRR(gtx, box, gtx.Dp(CardRadius), pal.Surface)
	strokeRR(gtx, image.Rectangle{Max: box}, gtx.Dp(CardRadius), gtx.Dp(1), pal.PaneLine)
	inner := op.Affine(f32.Affine2D{}.Offset(f32.Point{X: float32(padPx), Y: float32(padPx)})).Push(gtx.Ops)
	l.Layout(gtx)
	inner.Pop()
	tr.Pop()
	op.Defer(gtx.Ops, m2.Stop())
}

// pxDp converts a pixel count back to Dp under the current metric, so a
// computed px offset can drive a layout.Inset.
func pxDp(gtx layout.Context, px int) unit.Dp {
	if gtx.Metric.PxPerDp == 0 {
		return unit.Dp(px)
	}
	return unit.Dp(float32(px) / gtx.Metric.PxPerDp)
}

// magnifier draws the search glyph with primitives — Go's font collection
// has no ⌕ codepoint, and a ring with no handle reads as an empty bullet
// (the exact defect this replaces). The lens is a stroked circle (a
// rounded rect at radius=half IS a circle); the handle is ONE stroked line
// segment from the lens's lower-right edge to the box's lower-right corner,
// drawn with clip.Stroke so its geometry is a path, not a rotated fill that
// lands outside the widget.
func (u *UI) magnifier(ink color.NRGBA) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		d := gtx.Dp(12)
		w := f32.Point{X: float32(d), Y: float32(d)}
		// the lens: a circle centred at 40% of the box, radius 30% of it
		c := f32.Pt(w.X*0.40, w.Y*0.40)
		r := w.X * 0.30
		ring := image.Rect(int(c.X-r+0.5), int(c.Y-r+0.5), int(c.X+r+0.5), int(c.Y+r+0.5))
		strokeRR(gtx, ring, ring.Dx()/2, gtx.Dp(1), ink)
		// the handle: from the lens edge at 45° to just inside the corner
		var p clip.Path
		p.Begin(gtx.Ops)
		p.MoveTo(f32.Pt(c.X+r*0.72, c.Y+r*0.72))
		p.LineTo(f32.Pt(w.X-1, w.Y-1))
		st := clip.Stroke{Path: p.End(), Width: float32(gtx.Dp(1) + gtx.Dp(1))}.Op().Push(gtx.Ops)
		paint.Fill(gtx.Ops, ink)
		st.Pop()
		return layout.Dimensions{Size: image.Point{X: d, Y: d}}
	}
}

// dupIcon draws the "duplicate" mark as two overlapping square outlines.
// The Go font collection has no ⎘ (U+23BE) codepoint — the glyph rendered
// as an empty box, the tofu the row-actions comment promised not to ship
// (measured on the dark screenshot: the selected row's third button was a
// literal □). A drawn shape cannot go missing.
func (u *UI) dupIcon(ink color.NRGBA) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		d := gtx.Dp(11)
		w := gtx.Dp(1)
		half := d / 2
		// the back sheet (upper right), then the front sheet (lower left)
		strokeRR(gtx, image.Rect(half, 0, d, d-half), gtx.Dp(1), w, ink)
		strokeRR(gtx, image.Rect(0, half, d-half, d), gtx.Dp(1), w, ink)
		return layout.Dimensions{Size: image.Point{X: d, Y: d}}
	}
}

// centeredV lays w out at its natural size, vertically centred inside the
// space handed to it (horizontal Start, so a select keeps the left edge its
// text-field siblings keep). The combo box is shorter than FieldHeight;
// without this it rides the top of the field box and the row looks tilted.
func centeredV(w layout.Widget) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		return layout.Stack{Alignment: layout.W}.Layout(gtx, layout.Stacked(w))
	}
}
