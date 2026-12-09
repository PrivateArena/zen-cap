package ui

import (
	"crypto/sha256"
	"image"
	"strconv"
	"strings"

	"autodsl"
	"gioui.org/font"
	"gioui.org/layout"
	"gioui.org/text"
	"gioui.org/widget"
)

// source.go is plan step 20's read-only mirror of the bytes Save would write
// (Document.Encoded). Its reason to exist is the F22 caret rule and the
// problems-dock jump: the operator must be able to SEE the line a finding
// points at, and the pane must never rewrite itself under a keystroke.
//
// Why the text is drawn line by line instead of inside the Editor: a
// widget.Editor wraps at its width and owns its own scroll, so a gutter of line
// numbers beside it drifts out of register the moment a line wraps or the editor
// scrolls — and "jump to line" stops being verifiable. v0.10.1 offers no
// no-wrap multi-line mode (SingleLine=true is a one-line field, and WrapPolicy
// only chooses WHERE to break). So the Editor is the pane's TEXT STORE — the
// hash-gated buffer whose SetText is the one thing F22 forbids on a keystroke —
// and the rows the dock renders come out of it one logical line at a time. The
// Editor is never laid out and never Update()d, so it has no input areas: it
// cannot take the caret, cannot be edited, and cannot eat a key the frame wants.
// (ReadOnly is true as well, because v0.10.1 has the field —
// widget/editor.go:53 — and it states the intent where a reader will look.)

// sourceState is the pane state, held on UI as srcUI.
type sourceState struct {
	ed    widget.Editor
	shown [sha256.Size]byte
	// lines is the last hash-gated split of ed.Text(): row i is line i+1 of
	// what Save would write.
	lines []string
	// selLine is Document.LineOf(u.sel); focusLine is the line a clicked
	// diagnostic pointed at. 0 = nothing to highlight.
	selLine   int
	focusLine int
	// wantLine is a pending scroll request (a diagnostic click, a selection
	// move). Applied as layout.Position BEFORE Layout — v0.10.1's layout.List
	// has no ScrollTo.
	wantLine int
	// seeded records that the Editor holds the bytes whose hash is `shown`.
	seeded bool
	err    string
}

// refreshSource re-reads the document ONLY when its bytes changed. That is the
// whole F22 promise: an inspector keystroke (which does not write) leaves the
// hash equal, so no SetText, no rebuilt lines, no scroll jump.
func (u *UI) refreshSource() {
	s := &u.srcUI
	if u.doc == nil {
		if s.seeded {
			s.seeded = false
			s.lines = nil
			s.err = ""
			s.ed.SetText("")
		}
		return
	}
	enc, err := u.doc.Encoded()
	if err != nil {
		s.err = err.Error()
		return
	}
	sum := sha256.Sum256(enc)
	if s.seeded && sum == s.shown {
		return
	}
	s.shown = sum
	s.seeded = true
	s.err = ""
	s.ed.SetText(string(enc))
	s.lines = splitLines(s.ed.Text())
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// focusSourceLine is the problems dock's hook: highlight and scroll to a line.
func (u *UI) focusSourceLine(line int) {
	if line <= 0 {
		return
	}
	u.srcUI.focusLine = line
	u.srcUI.wantLine = line
	if !u.cfg.SourcePaneOpen {
		// The jump still records the line; opening the dock shows it. Saying
		// nothing would be the silent version of a broken button.
		u.setStatus("the SOURCE pane is closed — Ctrl+Alt+S shows line "+strconv.Itoa(line), autodsl.SeverityInfo)
	}
}

// syncSourceSelection keeps the selected step's line current (plan §7: the
// source pane highlights the row the INSPECTOR is showing).
func (u *UI) syncSourceSelection() {
	if u.doc == nil {
		u.srcUI.selLine = 0
		return
	}
	if u.sel.IsZero() {
		u.srcUI.selLine = 0
		return
	}
	u.srcUI.selLine = u.doc.LineOf(u.sel)
}

// toggleSourcePane shows or hides the dock and persists the choice (the config
// owns settings; the UI only reports — plan §6's state table).
func (u *UI) toggleSourcePane() {
	u.cfg.SourcePaneOpen = !u.cfg.SourcePaneOpen
	u.saveConfig()
	if u.cfg.SourcePaneOpen {
		u.refreshSource()
		u.setStatus("source pane open (Ctrl+Alt+S closes it)", autodsl.SeverityInfo)
	} else {
		u.setStatus("source pane closed", autodsl.SeverityInfo)
	}
}

// sourceDock is the frame's bottom dock when cfg.SourcePaneOpen. It is a Rigid
// Flex child of the column by design: it is a pane, not an overlay, and the
// status line (Stacked) floats over it.
func (u *UI) sourceDock(gtx layout.Context) layout.Dimensions {
	height := gtx.Dp(140)
	gtx.Constraints.Min.Y = height
	gtx.Constraints.Max.Y = height
	return u.sourcePane(gtx)
}

func (u *UI) sourcePane(gtx layout.Context) layout.Dimensions {
	u.refreshSource()
	u.syncSourceSelection()
	s := &u.srcUI
	pal := u.pal

	// The scroll request, applied BEFORE Layout (Position is read while the
	// List iterates; setting it afterwards is one frame late).
	if s.wantLine > 0 {
		i := s.wantLine - 1
		if i < u.sourceList.Position.First || i >= u.sourceList.Position.First+u.sourceList.Position.Count {
			u.sourceList.Position = layout.Position{First: i, Offset: 0}
		}
		s.wantLine = 0
	}

	lines := s.lines
	n := len(lines)
	if n == 0 {
		n = 1
		lines = []string{""}
	}
	width := len(strconv.Itoa(len(lines)))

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
						layout.Rigid(u.sectionHeader("SOURCE \u2014 THE EXACT BYTES SAVE WRITES", nil)),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							switch {
							case s.err != "":
								return u.lblMeta("cannot read the bytes: "+s.err, pal.Error).Layout(gtx)
							case u.doc == nil:
								return u.lblMeta("no document open", pal.Muted).Layout(gtx)
							}
							return layout.Dimensions{}
						}),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							gtx.Constraints.Min.Y = 0
							return u.overlayList(gtx, &u.sourceList, &u.sourceScroll, n, func(gtx layout.Context, i int) layout.Dimensions {
								gtx.Constraints.Min.Y = 0
								return u.sourceLine(gtx, i+1, lines[i], width)
							})
						}),
					)
				})
		}),
	)
}

// sourceLine draws one line: the number in the gutter, the text beside it, and
// the band that makes a jump visible. selLine (the selected step) and focusLine
// (the clicked diagnostic) are different colours on purpose: the operator needs
// to tell "where I am" from "what is wrong".
// sourceLine draws one line: the number in a Mono/MetaUI gutter on its own
// slightly-darker column, the text in Mono beside it, and the band that makes
// a jump visible. selLine (the selected step) and focusLine (the clicked
// diagnostic) are different colours on purpose: the operator needs to tell
// "where I am" from "what is wrong".
func (u *UI) sourceLine(gtx layout.Context, no int, line string, gutterWidth int) layout.Dimensions {
	pal := u.pal
	band := Transparent
	ink := pal.Fg
	numInk := pal.Muted
	switch {
	case no == u.srcUI.focusLine:
		band = Tint(pal.Warn, 36)
		numInk = pal.Warn
	case no == u.srcUI.selLine:
		band = pal.Selected()
		numInk = pal.Accent
	}
	num := strconv.Itoa(no)
	for len(num) < gutterWidth {
		num = " " + num
	}
	gutW := u.measureText(gtx, font.Font{Typeface: MonoFace}, SizeMeta, num+"00")
	return paintBehind(gtx, 0, band, func(gtx layout.Context) layout.Dimensions {
		dims := layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				// the gutter column: its own slightly-darker band
				return layout.Stack{}.Layout(gtx,
					layout.Expanded(func(gtx layout.Context) layout.Dimensions {
						h := gtx.Constraints.Max.Y
						paintRect(gtx, image.Rect(0, 0, gutW, h), pal.Recessed)
						return layout.Dimensions{}
					}),
					layout.Stacked(func(gtx layout.Context) layout.Dimensions {
						n := u.lblMono(num, SizeMeta, numInk)
						n.Alignment = text.End
						return layout.Inset{Right: Space.XS}.Layout(gtx, n.Layout)
					}),
				)
			}),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				gtx.Constraints.Min.X = 0
				t := u.lblMono(line, SizeMeta, ink)
				t.MaxLines = 1
				t.Truncator = "\u2026"
				return layout.Inset{Left: Space.XS}.Layout(gtx, t.Layout)
			}),
		)
		return dims
	})
}
