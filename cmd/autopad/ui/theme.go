// Package ui is autopad's Gio layer: the theme (theme.go), the application
// frame and event plumbing (app.go), the split handles (split.go), and —
// from plan steps 17–20 — the panes (palette.go, sequence.go, inspector.go,
// problems.go, source.go).
//
// The rules this package lives by (the gio-design skill, plan §5-D8):
//
//   - No colour literal outside theme.go. theme.go is the only file that
//     knows what a theme LOOKS like; every draw site takes a Palette value.
//   - The material theme is built ONCE (newMaterialTheme) and its four slots
//     are written by syncTheme alone, on a palette change. Never
//     material.NewTheme() per frame: it rebuilds the shaper.
//   - material.NewTheme() installs an UNCONFIGURED shaper (a bare
//     &text.Shaper{} that measures nothing); the gofont collection is
//     registered here and nowhere else (plan F24).
//   - Text zoom scales the unit.Metric (zoomed), not the palette: glyphs and
//     the boxes holding them then move together.
package ui

import (
	"image/color"
	"sort"

	"gioui.org/font/gofont"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget/material"
	selects "github.com/gunir/gio-select"

	"autopad/project"
)

// Palette is one theme: every colour the program paints with, as ONE
// comparable value. Comparability (no slices, no maps) is what makes
// `p == u.pal` the entire "did the theme change" test.
type Palette struct {
	Name string // what the user typed, what the toolbar list shows
	Dark bool   // the page is dark: the only structural fact layout needs

	// material's four: everything material draws (buttons, labels, caret,
	// selection) comes from these.
	Bg, Fg, ContrastBg, ContrastFg color.NRGBA

	// the surfaces material has no name for
	Surface   color.NRGBA // a raised box: a button face, a dialog card
	Recessed  color.NRGBA // the box behind an absent icon, a strip
	Field     color.NRGBA // an input box's background
	FieldLine color.NRGBA // an input box's underline, a separator

	// secondary text and state
	Muted           color.NRGBA
	OK, Warn, Error color.NRGBA
	Accent          color.NRGBA
	Scrim           color.NRGBA // the veil behind an open dialog
}

// rgb is the single colour constructor: eight-bit fields are too easy to
// mis-type; a hex literal through one helper keeps a theme block dense.
func rgb(v uint32) color.NRGBA {
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}
}

// mix blends a towards b by t (t clamped by the caller's intent; the
// arithmetic is byte-wise, matching how the compositor will later stack
// tints — the contract tests measure THIS mix, not a linear-light one).
func mix(a, b color.NRGBA, t float32) color.NRGBA {
	return color.NRGBA{
		R: byte(float32(a.R)*(1-t) + float32(b.R)*t),
		G: byte(float32(a.G)*(1-t) + float32(b.G)*t),
		B: byte(float32(a.B)*(1-t) + float32(b.B)*t),
		A: byte(float32(a.A)*(1-t) + float32(b.A)*t),
	}
}

// Faded is the house style for secondary text: the foreground part of the
// way towards Muted — a named floor, not the page (gio-design: text faded
// towards the page vanishes on a mid-tone theme).
func (p Palette) Faded(t float32) color.NRGBA { return mix(p.Fg, p.Muted, t) }

// Dim fades one of the palette's own colours towards the page: a greyed-out
// accent, a disabled fill.
func (p Palette) Dim(c color.NRGBA, t float32) color.NRGBA { return mix(c, p.Bg, t) }

// Tint is the cheap chip background: a saturated colour, mostly transparent.
// A state chip is Tint(p.OK, 40) behind a label drawn in p.OK — never a
// saturated fill with white ink, which belongs to ContrastBg alone.
func Tint(c color.NRGBA, alpha byte) color.NRGBA { c.A = alpha; return c }

// Selected and Hover are the two row states every list needs.
func (p Palette) Selected() color.NRGBA { return mix(p.Bg, p.ContrastBg, 0.12) }
func (p Palette) Hover() color.NRGBA    { return mix(p.Bg, p.ContrastBg, 0.06) }

// Spacing is the one scale for insets and gaps: the Compact Layout Heuristics
// numbers live here, not in unit.Dp(8) sprinkled through the frame.
type Spacing struct{ XXS, XS, SM, MD, LG, XL unit.Dp }

var Space = Spacing{XXS: 2, XS: 4, SM: 8, MD: 12, LG: 16, XL: 24}

// TextSize is the compact body size (the skill's `m.TextSize = unit.Sp(14)`
// rule); the material styles themselves keep their relative sizes.
const TextSize = unit.Sp(14)

// zoomed scales a Metric so a text-zoom setting moves glyphs AND the boxes
// holding them together. It is not a palette edit (plan D8).
func zoomed(m unit.Metric, k float64) unit.Metric {
	if k == 1 || k <= 0 {
		return m
	}
	f := float32(k)
	return unit.Metric{PxPerDp: m.PxPerDp * f, PxPerSp: m.PxPerSp * f}
}

// ---------------------------------------------------------------------------
// the registry
// ---------------------------------------------------------------------------

// themeDark is the one name project.ThemeNames() allows that has no exported
// constant of its own (project exports only DefaultTheme). The registry test
// (TestRegistryMatchesProjectThemeNames) is the tie-back: rename a name on
// either side and that test goes red, because a config value that silently
// falls back is a bug the operator cannot debug.
const themeDark = "dark"

var lightPal = Palette{
	Name:       "light",
	Bg:         rgb(0xffffff),
	Fg:         rgb(0x1b2126),
	ContrastBg: rgb(0x3f7fbf), // stated, not inherited: material's default
	ContrastFg: rgb(0xffffff), // palette is not part of this contract
	Surface:    rgb(0xe3e8ed),
	Recessed:   rgb(0xd7dde3),
	Field:      rgb(0xffffff),
	FieldLine:  rgb(0xb6c0c8),
	Muted:      rgb(0x5f6b73),
	OK:         rgb(0x19713c),
	Warn:       rgb(0x8a6414),
	Error:      rgb(0xb83c3c),
	Accent:     rgb(0x3f7fbf),
	Scrim:      color.NRGBA{R: 0, G: 0, B: 0, A: 0x60},
}

// dark is NOT light inverted: the state colours are the light ones with
// their lightness raised until they read on a dark page, and ContrastFg
// (ink on a filled control) is hand-picked, never computed.
var darkPal = Palette{
	Name:       "dark",
	Dark:       true,
	Bg:         rgb(0x232629),
	Fg:         rgb(0xe6f1ff),
	ContrastBg: rgb(0x4a86c2),
	ContrastFg: rgb(0x071019), // hand-picked ink on the filled control
	Surface:    rgb(0x32383d),
	Recessed:   rgb(0x121517),
	Field:      rgb(0x2a2f33),
	FieldLine:  rgb(0x4c565e),
	Muted:      rgb(0x9fb0bd),
	OK:         rgb(0x4fc47f),
	Warn:       rgb(0xe0b34f),
	Error:      rgb(0xef7f7f),
	Accent:     rgb(0x5aa2e0),
	// A black veil on a dark page moves it ~1.15:1 at any alpha — no veil at
	// all (the skill's Dark rule). The page's own text colour at low alpha
	// washes it pale, the only direction it can move.
	Scrim: color.NRGBA{R: 0xe6, G: 0xf1, B: 0xff, A: 0x1a},
}

// palettes is keyed by the project package's names wherever one exists:
// renaming project.DefaultTheme breaks the build here, and the test covers
// the other direction.
var palettes = map[string]Palette{
	project.DefaultTheme: lightPal,
	themeDark:            darkPal,
}

// DefaultTheme is the theme a window wears when nothing said otherwise
// (plan §13: light).
const DefaultTheme = project.DefaultTheme

// PaletteNames is sorted: it feeds the toolbar list and any "unknown theme"
// message.
func PaletteNames() []string {
	names := make([]string, 0, len(palettes))
	for n := range palettes {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ResolveTheme never fails: a typo in a config file must not stop the window
// from opening. The CALLER that read the file warns (project.LoadConfig puts
// the fallback in its notes); this one only paints.
func ResolveTheme(name string) Palette {
	if p, ok := palettes[name]; ok {
		return p
	}
	return palettes[DefaultTheme]
}

// newMaterialTheme builds the window's ONE material theme. material.NewTheme
// registers no fonts (its Shaper is an unconfigured &text.Shaper{} that
// measures nothing), so gofont is installed here — this is also what keeps a
// single portable binary a single portable binary (plan F24).
func newMaterialTheme() *material.Theme {
	th := material.NewTheme()
	th.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))
	th.TextSize = TextSize
	return th
}

// syncTheme is the ONLY writer of the material palette. Called once per
// frame, a no-op until the name actually changes; p == u.pal is the whole
// change test because Palette is a comparable value.
func (u *UI) syncTheme(p Palette) {
	if p == u.pal {
		return
	}
	u.pal = p
	u.th.Palette = materialPalette(p)
	u.propagateTheme(p)
}

// materialPalette names the four slots material owns. It is a function so
// syncTheme and the test builder state the SAME mapping once.
func materialPalette(p Palette) material.Palette {
	return material.Palette{
		Bg: p.Bg, Fg: p.Fg, ContrastBg: p.ContrastBg, ContrastFg: p.ContrastFg,
	}
}

// propagateTheme hands the new value to every drawing struct that caches
// one. Steps 17–20 add structs here (a sourcePane, a fieldEditors); each one
// stores the Palette VALUE and derives at draw time — this function is the
// only place a cached copy is replaced.
func (u *UI) propagateTheme(_ Palette) {
	// No drawing struct caches colours yet in step 16: the panes take
	// u.pal as a value at draw time. Steps 17–20 extend this hook.
}

// ---------------------------------------------------------------------------
// gio-select bridge
// ---------------------------------------------------------------------------

// selectStyle is the single bridge from the Palette to selects.Style: one
// function naming ALL SEVEN colours, so a live theme switch reaches the
// combo box the way it reaches everything else (gio-select skill step 3).
//
// Style.Theme cannot come from a Palette (it is a *material.Theme, a pointer,
// not a colour), so this free function fills what the Palette owns — the
// seven colours, the text size, the placeholder — and callers set Theme:
// use UI.selStyle, which does exactly that.
func selectStyle(p Palette) selects.Style {
	return selects.Style{
		Colors: selects.Colors{
			Field:   p.Field,
			Surface: p.Surface,
			Line:    p.FieldLine,
			Text:    p.Fg,
			Muted:   p.Faded(0.35),
			Accent:  p.Accent,
			Remove:  p.Error,
		},
		TextSize:    TextSize,
		Placeholder: "nothing selected",
	}
}
