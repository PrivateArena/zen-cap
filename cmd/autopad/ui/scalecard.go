package ui

import (
	"image/color"
	"strconv"

	"autodsl"
	"gioui.org/layout"
	"gioui.org/widget/material"
	"gopkg.in/yaml.v3"

	"autopad/project"
)

// scalecard.go is plan step 19's third file: the one place the editor says out
// loud what the matcher will actually do with this template. The numbers are
// never invented here — the crop's size comes from the PNG header
// (project.InspectTemplate, containment checked before any read), the factor
// and the band from autodsl.CheckScale, which is proven against the engine's
// own (*ExecContext).templateScale.

// scaleCardApplies is the honest gate: the card is for a step whose search
// image is a template path. A `${…}` path resolves to nothing at authoring
// time (TemplateOf reports !ok and the lint calls it unresolved_template), and
// a step with no image has no scale to check.
func (u *UI) scaleCardApplies() bool {
	if u.doc == nil || u.sel.IsZero() {
		return false
	}
	n := u.doc.FieldNode(u.sel, "image")
	return n != nil && n.Kind == yaml.ScalarNode
}

// scaleCardFacts is everything the card prints, computed by pure functions so
// the AGENTS.md numbers are asserted without laying out a frame.
type scaleCardFacts struct {
	Path     string // what the operator wrote
	PathNote string // missing / outside / unreadable, or "112×20"
	ScaleRef int
	CaptureW int
	Verdict  autodsl.ScaleVerdict
	HasVerd  bool
}

func (u *UI) scaleCardFacts(r autodsl.Ref) scaleCardFacts {
	f := scaleCardFacts{}
	if u.doc == nil || r.IsZero() {
		return f
	}
	if n := u.doc.FieldNode(r, "image"); n != nil && n.Kind == yaml.ScalarNode {
		f.Path = n.Value
	}
	if n := u.doc.FieldNode(r, "scale_ref"); n != nil {
		f.ScaleRef, _ = strconv.Atoi(n.Value)
	}
	ti, ok := u.doc.TemplateOf(r)
	if ok {
		f.PathNote = templateNote(ti)
	} else {
		f.PathNote = "not checked (a ${…} path is only known at run time)"
	}
	f.CaptureW = u.captureW
	if ok && ti.W > 0 {
		f.Verdict = project.ScaleCard(ti, f.ScaleRef, f.CaptureW)
		f.HasVerd = true
	} else {
		f.Verdict = autodsl.CheckScale(f.ScaleRef, 0, f.CaptureW)
		f.HasVerd = true
	}
	return f
}

// templateNote is the path-status chip text: the crop's own pixel size, or the
// reason the card does not know it (plan F19: an escaping path is never read).
func templateNote(ti project.TemplateInfo) string {
	switch {
	case ti.Outside:
		return "outside the automation dir — not read"
	case ti.Missing:
		return "no such file"
	case ti.Err != nil:
		return "not readable: " + ti.Err.Error()
	case ti.W == 0:
		return "size unknown"
	default:
		return strconv.Itoa(ti.W) + "×" + strconv.Itoa(ti.H) + " px"
	}
}

// scaleVerdictLine is the card's arithmetic line, in the exact form AGENTS.md
// quotes: "×0.545 → 61 px · ok". Unknown figures say so instead of guessing
// (CheckScale's Band "unknown" is the engine's 1:1 branch, not a verdict).
func scaleVerdictLine(v autodsl.ScaleVerdict) string {
	if v.Band == "unknown" {
		return v.Reason
	}
	return "×" + formatFactor(v.Factor) + " → " + strconv.Itoa(v.RenderedW) + " px · " + v.Band
}

func formatFactor(f float64) string {
	return strconv.FormatFloat(f, 'f', 3, 64)
}

// scaleBandInk is the band chip's colour: the Palette's own state roles, never
// a literal (plan F25).
func (u *UI) scaleBandInk(band string) color.NRGBA {
	switch band {
	case "ok":
		return u.pal.OK
	case "out":
		return u.pal.Error
	default:
		return u.pal.Faded(0.35)
	}
}

// scaleCard draws the card for an image-bearing step: the crop and its status,
// the capture width the operator says they will run at (editable, and the
// commit re-checks without dirtying the file), and the factor, rendered width
// and band the engine would use.
func (u *UI) scaleCard(gtx layout.Context, r autodsl.Ref) layout.Dimensions {
	pal := u.pal
	f := u.scaleCardFacts(r)
	seedCaptureWidth(u, f.CaptureW)

	rows := []layout.FlexChild{
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			head := material.Body2(u.th, "scale card")
			head.Color = pal.Faded(0.35)
			return layout.Inset{Top: Space.SM}.Layout(gtx, head.Layout)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return u.cardLine(gtx, "template "+f.Path+" · "+f.PathNote, pal.Fg)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			ref := "absent (matches at 1:1)"
			if f.ScaleRef > 0 {
				ref = strconv.Itoa(f.ScaleRef) + " px"
			}
			return u.cardLine(gtx, "scale_ref "+ref, pal.Fg)
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return u.cardLine(gtx, "capture width", pal.Fg)
				}),
				layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
				layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
					gtx.Constraints.Min.X = 0
					ed := material.Editor(u.th, u.inspUI.captureEd, "the width you expect to run at")
					ed.TextSize = TextSize
					ed.Color = pal.Fg
					ed.HintColor = pal.Faded(0.35)
					ed.SelectionColor = pal.Selected()
					return ed.Layout(gtx)
				}),
			)
		}),
	}
	if f.HasVerd {
		ink := u.scaleBandInk(f.Verdict.Band)
		rows = append(rows,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return u.cardLine(gtx, scaleVerdictLine(f.Verdict), pal.Fg)
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return u.chip(gtx, "band "+f.Verdict.Band, ink, Tint(ink, 40))
					}),
					layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						gtx.Constraints.Min.X = 0
						l := material.Body2(u.th, f.Verdict.Reason)
						l.Color = pal.Faded(0.45)
						return l.Layout(gtx)
					}),
				)
			}),
		)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

func (u *UI) cardLine(gtx layout.Context, text string, ink color.NRGBA) layout.Dimensions {
	l := material.Body2(u.th, text)
	l.Color = ink
	return layout.Inset{Top: Space.XXS, Bottom: Space.XXS, Left: Space.XS}.Layout(gtx, l.Layout)
}

// seedCaptureWidth puts the frame's current figure into the (pane-owned) field
// the first time a card is drawn and whenever the width changes for a reason
// other than typing there — a new document, a committed width, a reload. It
// never runs while the operator is editing the field (the caret rule again).
func seedCaptureWidth(u *UI, w int) {
	s := &u.inspUI
	if s.captureLive {
		return
	}
	if s.captureOK && s.captureSeed == w {
		return
	}
	s.captureSeed = w
	s.captureOK = true
	if w <= 0 {
		s.captureEd.SetText("")
		return
	}
	s.captureEd.SetText(strconv.Itoa(w))
}
