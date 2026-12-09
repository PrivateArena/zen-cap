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

	"gioui.org/font"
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

	// THREE SURFACE LEVELS (the redesign): Bg is the app page (a neutral
	// grey), Pane is the white card every pane sits on, Field is the inset
	// box every EDITABLE thing wears. They must all differ from each other
	// — TestEveryPaletteReads asserts the non-degeneracy, because "the
	// textbox and the label look mixed together" is the exact bug the three
	// levels exist to kill.
	Pane     color.NRGBA // a pane card's face
	PaneLine color.NRGBA // a pane card's border, a header rule

	// the surfaces material has no name for
	Surface   color.NRGBA // a raised box: a button face, a dialog card, a tooltip
	Recessed  color.NRGBA // the dock strip, the source gutter column
	Field     color.NRGBA // an input box's background (inset: darker than Pane)
	FieldLine color.NRGBA // an input box's border, a separator

	// row states (tokens now, not derived mixes: selection must be visible)
	Selection color.NRGBA // a selected row's background (accent-tinted)
	HoverWash color.NRGBA // a hovered row's background (~5% ink)

	// secondary text and state
	Muted           color.NRGBA
	OK, Warn, Error color.NRGBA
	Accent          color.NRGBA
	Scrim           color.NRGBA // the veil behind an open dialog
}

// Transparent is the ONE named no-paint colour: "wash == Transparent" means
// "draw no background at all". It lives here because the rule is that no
// file but this one writes a colour literal — an empty composite literal at
// a paint site would be exactly the colour decision the rule forbids.
var Transparent color.NRGBA // the zero value IS transparent: no literal needed

// Invisible is the NON-zero no-paint colour: gio-select's Style.resolve()
// treats a zero colour as "unset, pick a fallback" (theme.go's selectStyle
// is the only caller and always names all seven), so telling that widget
// "paint no face, draw no edge" requires a colour that is invisible but
// not zero. One alpha-0 pixel of red: no renderer on earth can see it.
var Invisible = color.NRGBA{R: 1, A: 0}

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

// ChipWash, StripWash and PillWash are the three alpha decisions the
// redesign makes once: a chip wash, a status-strip tint, a counter-pill.
// Dark themes need thinner washes (the ink is already light), so the alpha
// is a palette fact, not a call-site number — and theme_test measures THESE
// functions, so a call site can never drift from the proof.
func (p Palette) ChipWash(c color.NRGBA) color.NRGBA {
	if p.Dark {
		return Tint(c, 18)
	}
	return Tint(c, 30)
}

func (p Palette) StripWash(c color.NRGBA) color.NRGBA {
	if p.Dark {
		return Tint(c, 30)
	}
	return Tint(c, 36)
}

func (p Palette) PillWash(c color.NRGBA) color.NRGBA {
	if p.Dark {
		return Tint(c, 18)
	}
	return Tint(c, 24)
}

// Tint is the cheap chip background: a saturated colour, mostly transparent.
// A state chip is Tint(p.OK, 40) behind a label drawn in p.OK — never a
// saturated fill with white ink, which belongs to ContrastBg alone.
func Tint(c color.NRGBA, alpha byte) color.NRGBA { c.A = alpha; return c }

// Selected and Hover are the two row states every list needs. They are
// palette TOKENS now (Selection, HoverWash): the earlier mixes of Bg toward
// ContrastBg at 6–12% were the "no selection state" bug the redesign
// measured — a wash that light themes painted invisibly close to white.
func (p Palette) Selected() color.NRGBA { return p.Selection }
func (p Palette) Hover() color.NRGBA    { return p.HoverWash }

// Spacing is the one scale for insets and gaps: the Compact Layout Heuristics
// numbers live here, not in unit.Dp(8) sprinkled through the frame.
type Spacing struct{ XXS, XS, SM, MD, LG, XL unit.Dp }

var Space = Spacing{XXS: 2, XS: 4, SM: 8, MD: 12, LG: 16, XL: 24}

// The type scale, as named tokens (the redesign): every label in the
// program takes one of these sizes — an ad-hoc unit.Sp() at a call site is
// the bug. H1UI is a step's name or the document title; Body is a value or
// a button label; MetaUI is help text, descriptions, paths; Section is the
// letterspaced ALL-CAPS pane title.
const (
	SizeH1      = unit.Sp(15)
	SizeBody    = unit.Sp(13)
	SizeMeta    = unit.Sp(11)
	SizeSection = unit.Sp(10)

	// MonoFace is the family gofont registers as "Go Mono" — keys, wire
	// names, numbers, source lines.
	MonoFace = font.Typeface("Go Mono")

	// TextSize is the material theme's base: Body.
	TextSize = SizeBody
)

// Row heights and field geometry, so a field is the same box in every pane.
const (
	FieldHeight unit.Dp = 28 // an editable box's content height
	RowHeight   unit.Dp = 30 // a list row's target height
	CardRadius  unit.Dp = 4  // pane cards, buttons, tooltips
	FieldRadius unit.Dp = 3  // input boxes (slightly tighter than cards)
	BarWidth    unit.Dp = 3  // the accent bar on a selected row
)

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
	Bg:         rgb(0xe7e9ee), // the app page: neutral grey, never white
	Fg:         rgb(0x1b2126),
	ContrastBg: rgb(0x2f639a), // filled controls (the checkbox)
	ContrastFg: rgb(0xffffff),
	Pane:       rgb(0xffffff), // the card every pane sits on
	PaneLine:   rgb(0xe2e5ea), // card border, header rule
	Surface:    rgb(0xffffff),
	Recessed:   rgb(0xcdd3da), // the dock strip, the source gutter
	Field:      rgb(0xf1f3f5), // inset: darker than the card
	FieldLine:  rgb(0xd6dae1),
	Selection:  rgb(0xdeeafb), // accent-tinted: visibly NOT the card
	HoverWash:  rgb(0xedeef1),
	Muted:      rgb(0x58636d),
	OK:         rgb(0x14612f),
	Warn:       rgb(0x77540e),
	Error:      rgb(0xa52f2f),
	Accent:     rgb(0x2f639a),
	Scrim:      color.NRGBA{R: 0, G: 0, B: 0, A: 0x60},
}

// dark is NOT light inverted: the state colours are the light ones with
// their lightness raised until they read on a dark page, and ContrastFg
// (ink on a filled control) is hand-picked, never computed.
var darkPal = Palette{
	Name:       "dark",
	Dark:       true,
	Bg:         rgb(0x1e2127), // the app page
	Fg:         rgb(0xe6f1ff),
	ContrastBg: rgb(0x4a86c2),
	ContrastFg: rgb(0x071019), // hand-picked ink on the filled control
	Pane:       rgb(0x262a31), // the card
	PaneLine:   rgb(0x3a4048),
	Surface:    rgb(0x2b313a),
	Recessed:   rgb(0x2e333a),
	Field:      rgb(0x1b1e23), // inset: darker than the card still
	FieldLine:  rgb(0x454c55),
	Selection:  rgb(0x2b3b51),
	HoverWash:  rgb(0x2c313a),
	Muted:      rgb(0x9fb0bd),
	OK:         rgb(0x4fc47f),
	Warn:       rgb(0xe0b34f),
	Error:      rgb(0xef7f7f),
	Accent:     rgb(0x6cb0ef),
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
// Two of the seven are deliberately NOT the palette's own colours: Line is
// Invisible (and Field stays the real Field on purpose). Every select in
// this program wears the fieldBox chrome (chrome.go) — the same 1px
// FieldLine border, FieldRadius, Field background and FieldHeight as a text
// field — and the widget's own paintBox would then draw a SECOND border
// inside it (the "different widget family" defect). With the edge
// invisible and the face the very same Field colour, the select's own box
// is a seamless part of the fieldBox face: the border the eye sees is the
// one box fieldBox paints, and the hover/open accent wash stays.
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
			Line:    Invisible,
			Text:    p.Fg,
			Muted:   p.Faded(0.35),
			Accent:  p.Accent,
			Remove:  p.Error,
		},
		TextSize:    TextSize,
		Placeholder: "nothing selected",
	}
}
