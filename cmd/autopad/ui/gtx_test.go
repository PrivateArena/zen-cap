package ui

import (
	"image"
	"testing"

	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget/material"
)

// testGtx builds the COMPLETE synthetic context (plan §11, gioui's own
// widget/button_test.go:17-38 pattern):
//
//   - Ops — the recording buffer (embedded field name of *op.Ops).
//   - Source — from a real input.Router; a nil Source panics on the first
//     pointer or key query (layout/context.go:35-37 embeds input.Source).
//   - Constraints — layout.Exact(1280×800); a ZERO Constraints means 0×0 and
//     "assert a non-zero size" becomes impossible.
//   - Metric — 1 px per dp/sp, so dp numbers in tests are pixel numbers.
//
// The returned frame func must be called AFTER each layout pass: it runs
// r.Frame(gtx.Ops) — a widget's input areas only exist once the router has
// framed the ops (§11) — and then resets the ops for the next pass. (The
// plan's snippet ordered Reset before Frame; that would frame an empty
// buffer — the areas would never be registered. Same calls, honest order.)
func testGtx(t *testing.T) (layout.Context, *input.Router, func()) {
	t.Helper()
	var r input.Router
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Source:      r.Source(),
		Constraints: layout.Exact(image.Pt(1280, 800)),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	frame := func() {
		r.Frame(gtx.Ops)
		gtx.Reset()
	}
	return gtx, &r, frame
}

// testTheme is the package's material theme for tests: the SAME builder the
// window uses, shaper and all (plan F24).
func testTheme(t *testing.T) *material.Theme {
	t.Helper()
	th := newMaterialTheme()
	th.Palette = materialPalette(ResolveTheme(DefaultTheme))
	return th
}
