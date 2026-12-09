package ui

import (
	"image"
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

// scaleCard draws the card for an image-bearing step: a real bordered card —
// the crop and its status, the capture width the operator says they will run
// at (editable, and the commit re-checks without dirtying the file), and the
// factor, rendered width and band the engine would use. Numbers in Mono; the
// band is a pill in the state colour, not a word.
func (u *UI) scaleCard(gtx layout.Context, r autodsl.Ref) layout.Dimensions {
	pal := u.pal
	f := u.scaleCardFacts(r)
	seedCaptureWidth(u, f.CaptureW)
	rows := []layout.FlexChild{
		layout.Rigid(u.sectionHeader("SCALE CARD", nil)),
		layout.Rigid(u.cardKV("template", f.Path+" · "+f.PathNote, false)),
		layout.Rigid(u.cardKV("scale_ref", "", true)),
	}
	refText := "absent (matches at 1:1)"
	if f.ScaleRef > 0 {
		refText = strconv.Itoa(f.ScaleRef) + " px"
	}
	rows[2] = layout.Rigid(u.cardKV("scale_ref", refText, true))
	rows = append(rows,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			ed := material.Editor(u.th, u.inspUI.captureEd, "the width you expect to run at")
			ed.TextSize = SizeBody
			ed.Color = pal.Fg
			ed.HintColor = pal.Muted
			ed.SelectionColor = pal.Selected()
			return layout.Inset{Top: Space.XXS}.Layout(gtx,
				u.fieldBoxW(true, "capture width", ed.Layout,
					"an assumption, never written to the file — the engine uses the real frame",
					"", gtx.Focused(u.inspUI.captureTag)))
		}),
	)
	if f.HasVerd {
		ink := u.scaleBandInk(f.Verdict.Band)
		rows = append(rows,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(u.lblMono(scaleVerdictLine(f.Verdict), SizeBody, pal.Fg).Layout),
					layout.Rigid(layout.Spacer{Width: Space.XS}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return u.chip(gtx, f.Verdict.Band, ink, pal.ChipWash(ink))
					}),
				)
			}),
			layout.Rigid(u.tip("scale:reason", f.Verdict.Reason, func(gtx layout.Context) layout.Dimensions {
				return trunc(u.lblMeta(f.Verdict.Reason, pal.Muted), 2).Layout(gtx)
			})),
		)
	}
	return layout.Inset{Top: Space.SM}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return paintBehind(gtx, gtx.Dp(CardRadius), pal.Field, func(gtx layout.Context) layout.Dimensions {
			dims := layout.UniformInset(Space.SM).Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
			})
			strokeRR(gtx, image.Rectangle{Max: dims.Size}, gtx.Dp(CardRadius), gtx.Dp(1), pal.FieldLine)
			return dims
		})
	})
}

// cardKV is one label/value line of the scale card: the label in MetaUI
// Muted, the value in Mono (numbers and paths are data, not prose).
func (u *UI) cardKV(label, value string, mono bool) layout.Widget {
	return func(gtx layout.Context) layout.Dimensions {
		pal := u.pal
		l := u.lblMeta(label, pal.Muted)
		var v material.LabelStyle
		if mono {
			v = u.lblMono(value, SizeBody, pal.Fg)
		} else {
			v = u.lblMeta(value, pal.Fg)
		}
		return layout.Inset{Top: 2, Bottom: 2}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(l.Layout),
				layout.Rigid(layout.Spacer{Width: Space.SM}.Layout),
				layout.Rigid(v.Layout),
			)
		})
	}
}

// seedCaptureWidth puts the frame's current figure into the (pane-owned)
// field the first time a card is drawn and whenever the width changes for a
// reason other than typing there — a new document, a committed width, a
// reload. It never runs while the operator is editing the field (the caret
// rule again).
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
