package ui

import (
	"image"
	"image/color"
	"strings"
	"unicode"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

// markdown.go renders the small markdown subset a step's `comment:` may carry.
// It is a reader, not a spec-complete parser: paragraphs, `#` headings,
// `-`/`*`/`+` and `1.` lists (nesting counted in pairs of leading spaces),
// `>` quotes, `**bold**`, `code` in backticks and `[label](url)`; anything
// else is literal. A newline in the comment is a HARD break — the whole point
// of the feature — and words wrap only when a single line outgrows the card.

type mdRunKind uint8

const (
	mdText mdRunKind = iota
	mdBold
	mdCode
	mdLink // Text is the label, URL the target (shown after it, faded)
)

type mdRun struct {
	text string
	url  string // mdLink only
	kind mdRunKind
}

type mdKind uint8

const (
	mdBlank mdKind = iota
	mdPara
	mdHeading
	mdBullet
	mdNumItem
	mdQuote
)

// mdLine is one rendered line. depth is the heading level, the quote nesting,
// or the list indent in pairs of spaces; marker is "•" or the number ("1.").
type mdLine struct {
	kind   mdKind
	depth  int
	marker string
	runs   []mdRun
}

// parseMarkdown turns a step comment into styled lines.
func parseMarkdown(src string) []mdLine {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	raw := strings.Split(src, "\n")
	out := make([]mdLine, 0, len(raw))
	for _, r := range raw {
		l := parseMDLine(r)
		// Collapse consecutive blanks: two hard breaks in a row are one gap.
		if l.kind == mdBlank && len(out) > 0 && out[len(out)-1].kind == mdBlank {
			continue
		}
		out = append(out, l)
	}
	// The card's own padding already is a gap: trim leading/trailing blanks.
	for len(out) > 0 && out[0].kind == mdBlank {
		out = out[1:]
	}
	for len(out) > 0 && out[len(out)-1].kind == mdBlank {
		out = out[:len(out)-1]
	}
	return out
}

// parseMDLine classifies one source line.
func parseMDLine(s string) mdLine {
	trimmed := strings.TrimRightFunc(s, unicode.IsSpace)
	body := strings.TrimLeftFunc(trimmed, unicode.IsSpace)
	indent := (len(trimmed) - len(body)) / 2
	if indent > 3 {
		indent = 3
	}
	if body == "" {
		return mdLine{kind: mdBlank}
	}
	if isHRule(body) {
		return mdLine{kind: mdBlank}
	}
	if body[0] == '>' {
		q := 0
		for q < len(body) && body[q] == '>' {
			q++
		}
		return mdLine{kind: mdQuote, depth: q - 1, runs: mdInlineSpans(strings.TrimLeft(body[q:], " \t"))}
	}
	if body[0] == '#' {
		h := 0
		for h < len(body) && body[h] == '#' {
			h++
		}
		if h <= 6 && h < len(body) && (body[h] == ' ' || body[h] == '\t') {
			runs := mdInlineSpans(strings.TrimLeft(body[h:], " \t"))
			// A heading is bold by definition: its plain runs become bold.
			for i := range runs {
				if runs[i].kind == mdText {
					runs[i].kind = mdBold
				}
			}
			return mdLine{kind: mdHeading, depth: h, runs: runs}
		}
	}
	if len(body) >= 2 && (body[0] == '-' || body[0] == '*' || body[0] == '+') && (body[1] == ' ' || body[1] == '\t') {
		return mdLine{kind: mdBullet, depth: indent, marker: "\u2022", runs: mdInlineSpans(strings.TrimLeft(body[2:], " \t"))}
	}
	if n := numMarkerLen(body); n > 0 {
		return mdLine{kind: mdNumItem, depth: indent, marker: body[:n], runs: mdInlineSpans(strings.TrimLeft(body[n:], " \t"))}
	}
	return mdLine{kind: mdPara, depth: indent, runs: mdInlineSpans(body)}
}

// numMarkerLen returns the length of a leading "N."/"N)" list marker plus its
// space (0 when the body does not start with one).
func numMarkerLen(body string) int {
	i := 0
	for i < len(body) && body[i] >= '0' && body[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(body) || (body[i] != '.' && body[i] != ')') {
		return 0
	}
	i++
	if i < len(body) && (body[i] == ' ' || body[i] == '\t') {
		return i
	}
	return 0
}

// isHRule recognizes ---, ***, ___ (three or more, spaces allowed between).
func isHRule(s string) bool {
	var kind byte
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '-', '*', '_':
			if kind == 0 {
				kind = c
			}
			if c != kind {
				return false
			}
			n++
		case ' ', '\t':
		default:
			return false
		}
	}
	return n >= 3
}

// mdInlineSpans splits one line into styled runs: **bold**, `code`,
// [label](url). An unpaired marker stays literal text.
func mdInlineSpans(s string) []mdRun {
	var runs []mdRun
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			runs = append(runs, mdRun{text: cur.String(), kind: mdText})
			cur.Reset()
		}
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] == '`':
			if j := strings.IndexByte(s[i+1:], '`'); j > 0 {
				flush()
				runs = append(runs, mdRun{text: s[i+1 : i+1+j], kind: mdCode})
				i += j + 2
				continue
			}
		case strings.HasPrefix(s[i:], "**"):
			if j := strings.Index(s[i+2:], "**"); j > 0 {
				flush()
				runs = append(runs, mdRun{text: s[i+2 : i+2+j], kind: mdBold})
				i += j + 4
				continue
			}
		case s[i] == '[':
			// [label](url): the label wears the accent, the URL follows it in
			// faded text — a hover card cannot be clicked, so show the target.
			if close := strings.Index(s[i+1:], "]("); close > 0 {
				label := s[i+1 : i+1+close]
				rest := s[i+1+close+2:]
				if end := strings.IndexByte(rest, ')'); end >= 0 {
					flush()
					runs = append(runs,
						mdRun{text: label, url: rest[:end], kind: mdLink},
						mdRun{text: " (" + rest[:end] + ")", kind: mdCode})
					i += 1 + close + 2 + end + 1
					continue
				}
			}
		}
		cur.WriteByte(s[i])
		i++
	}
	flush()
	return runs
}

// mdPlainLine flattens a comment to the one line a sequence row shows: the
// first non-blank source line with its block markers and inline markup
// stripped (the full formatting lives in the hover card).
func mdPlainLine(src string) string {
	for _, r := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		l := parseMDLine(r)
		if l.kind == mdBlank {
			continue
		}
		var b strings.Builder
		if l.marker != "" {
			b.WriteString(l.marker + " ")
		}
		b.WriteString(mdRunsText(l.runs))
		return strings.TrimSpace(b.String())
	}
	return ""
}

// mdRunsText is the concatenation of a line's run text (markers excluded).
func mdRunsText(runs []mdRun) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(r.text)
	}
	return b.String()
}

// mdFace returns the font a run wears.
func mdFace(kind mdRunKind) font.Font {
	switch kind {
	case mdBold:
		return font.Font{Weight: font.Weight(600)}
	case mdCode:
		return font.Font{Typeface: MonoFace}
	default:
		return font.Font{}
	}
}

// mdLabel builds the label for one run.
func (u *UI) mdLabel(r mdRun, size unit.Sp, ink color.NRGBA) material.LabelStyle {
	pal := u.pal
	face := mdFace(r.kind)
	col := ink
	switch r.kind {
	case mdLink:
		col = pal.Accent
	case mdCode:
		col = pal.Muted
	}
	l := u.label(r.text, size, face.Weight, col)
	l.Font.Typeface = face.Typeface
	return l
}

// mdInline lays one line's runs into the current width. A single plain run
// word-wraps; styled runs lay out as ONE unwrapped row when they fit and fall
// back to a wrapped plain label when they do not — a card whose bold text
// grows forever is worse than one that drops its bold on a very long line.
func (u *UI) mdInline(gtx layout.Context, runs []mdRun, size unit.Sp, ink color.NRGBA) layout.Dimensions {
	if len(runs) == 0 {
		return layout.Dimensions{}
	}
	wrapPlain := func() layout.Dimensions {
		l := u.label(mdRunsText(runs), size, font.Weight(0), ink)
		l.MaxLines = 0
		l.WrapPolicy = text.WrapWords
		return l.Layout(gtx)
	}
	if len(runs) == 1 && runs[0].kind == mdText {
		return wrapPlain()
	}
	total := 0
	for _, r := range runs {
		total += u.measureText(gtx, mdFace(r.kind), size, r.text)
	}
	if total > gtx.Constraints.Max.X {
		return wrapPlain()
	}
	cells := make([]layout.FlexChild, 0, len(runs))
	for _, r := range runs {
		r := r
		cells = append(cells, layout.Rigid(u.mdLabel(r, size, ink).Layout))
	}
	return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Baseline}.Layout(gtx, cells...)
}

// mdLineW lays out one parsed line: nesting indent, a marker column for list
// items, a faded bar for quotes.
func (u *UI) mdLineW(gtx layout.Context, l mdLine, size unit.Sp) layout.Dimensions {
	pal := u.pal
	if l.kind == mdBlank {
		return layout.Spacer{Height: Space.XS}.Layout(gtx)
	}
	ink := pal.Fg
	if l.kind == mdQuote {
		ink = pal.Muted
	}
	body := func(gtx layout.Context) layout.Dimensions {
		if l.kind != mdBullet && l.kind != mdNumItem {
			return u.mdInline(gtx, l.runs, size, ink)
		}
		marker := l.marker
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Baseline}.Layout(gtx,
			layout.Rigid(u.label(marker, size, font.Weight(0), pal.Muted).Layout),
			layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				return u.mdInline(gtx, l.runs, size, ink)
			}))
	}
	if l.depth > 0 {
		b := body
		depth := unit.Dp(l.depth) * Space.SM
		body = func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Left: depth}.Layout(gtx, b)
		}
	}
	if l.kind == mdQuote {
		return layout.Inset{Left: Space.SM}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			d := body(gtx)
			paintRect(gtx, image.Rect(-gtx.Dp(Space.SM), 0, -gtx.Dp(Space.SM)+gtx.Dp(2), d.Size.Y), pal.Muted)
			return d
		})
	}
	return body(gtx)
}

// mdLinesW is the whole comment as one widget, laid out top to bottom. Every
// line paints (no virtualized list): a comment is short, and the measure pass
// of the card must see the FULL height.
func (u *UI) mdLinesW(lines []mdLine, size unit.Sp) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		cells := make([]layout.FlexChild, 0, len(lines))
		for _, l := range lines {
			l := l
			cells = append(cells, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.mdLineW(gtx, l, size)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, cells...)
	}
}

// drawMdTip paints the markdown card near pos, the hover face of a step
// comment. Same deferred-paint shape as drawTip (it must sit above every pane
// laid out later), wider and with room for headings and lists.
func (u *UI) drawMdTip(gtx layout.Context, pos image.Point, lines []mdLine) {
	pal := u.pal
	maxW := gtx.Dp(340)
	padPx := gtx.Dp(Space.SM)
	content := u.mdLinesW(lines, SizeBody)
	m := op.Record(gtx.Ops)
	g2 := gtx
	g2.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Point{X: maxW - 2*padPx, Y: gtx.Constraints.Max.Y},
	}
	dims := content(g2)
	m.Stop() // the measure pass paints nothing; content is laid out again below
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
	g3 := gtx
	// the SAME width the measure pass used, so wrapped lines land inside the
	// box the wrap decision sized
	g3.Constraints = layout.Constraints{
		Min: image.Point{},
		Max: image.Point{X: box.X - 2*padPx, Y: gtx.Constraints.Max.Y},
	}
	content(g3)
	inner.Pop()
	tr.Pop()
	op.Defer(gtx.Ops, m2.Stop())
}
