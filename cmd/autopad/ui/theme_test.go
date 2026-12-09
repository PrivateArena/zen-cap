package ui

import (
	"image/color"
	"math"
	"os"
	"sort"
	"strings"
	"testing"

	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget/material"

	"autopad/project"
)

// theme_test.go — the gio-design skill's contract tests, adapted (plan
// §5-D8, F24, F25). All headless: the palettes are data and the surfaces
// under test are arithmetic, so no window, no pointer, no process.

// The bars are the WORST SHIPPED ratio minus a hair (the skill's rule): a
// new theme may not be merely "better than nothing", it has to be better
// than what already ships.
const (
	textBar    = 4.5 // body/secondary text on its real surface (the redesign raised this to the WCAG-AA number)
	controlBar = 3.0 // a filled control against the page (WCAG non-text)
	surfaceBar = 1.2 // a raised/recessed box must READ as a box
)

// wcag helpers — relative luminance and contrast ratio, sRGB, per WCAG 2.1
// (the skill's contract test keeps these in the TEST file: the palette is
// data, the bars are policy, and policy belongs where it is argued).
func lum(c color.NRGBA) float64 {
	ch := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		y := (x + 0.055) / 1.055
		return math.Pow(y, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

func contrast(a, b color.NRGBA) float64 {
	la, lb := lum(a), lum(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// wash composites an alpha-tinted colour OVER an opaque one the way the
// painter's algorithm does — the same arithmetic Tint+FillShape perform, so
// the measured surface is the painted surface.
func wash(over, under color.NRGBA) color.NRGBA {
	a := float64(over.A) / 255
	return color.NRGBA{
		R: byte(float64(over.R)*a + float64(under.R)*(1-a)),
		G: byte(float64(over.G)*a + float64(under.G)*(1-a)),
		B: byte(float64(over.B)*a + float64(under.B)*(1-a)),
		A: 0xff,
	}
}

func TestEveryPaletteReads(t *testing.T) {
	for name, p := range palettes {
		p := p
		t.Run(name, func(t *testing.T) {
			if p.Name != name {
				t.Errorf("registry key %q but Palette.Name %q — the toolbar would lie", name, p.Name)
			}
			// The page and its text.
			if r := contrast(p.Fg, p.Bg); r < textBar {
				t.Errorf("fg on bg: %.2f", r)
			}
			if r := contrast(p.ContrastBg, p.Bg); r < controlBar {
				t.Errorf("control vs page: %.2f", r)
			}
			if r := contrast(p.ContrastFg, p.ContrastBg); r < textBar {
				t.Errorf("ink on filled control: %.2f", r)
			}
			if r := contrast(p.Faded(0.35), p.Bg); r < textBar {
				t.Errorf("secondary text: %.2f", r)
			}
			for _, ink := range []struct {
				n string
				c color.NRGBA
			}{{"muted", p.Muted}, {"ok", p.OK}, {"warn", p.Warn}, {"error", p.Error}, {"accent", p.Accent}} {
				if r := contrast(ink.c, p.Bg); r < textBar {
					t.Errorf("%s on page: %.2f", ink.n, r)
				}
			}
			if r := contrast(p.Surface, p.Bg); r < surfaceBar {
				t.Errorf("surface is a smudge, not a surface: %.2f", r)
			}
			if r := contrast(p.Recessed, p.Bg); r < surfaceBar {
				t.Errorf("recessed is a smudge: %.2f", r)
			}

			// MEASURED sites, not the page: what the frame actually paints
			// text onto (statusOverlay, the inspector/problems/source panes'
			// recessed surfaces, the selected row).
			sel := p.Selected()
			hover := p.Hover()
			if r := contrast(p.Fg, sel); r < textBar {
				t.Errorf("label on a selected row (%06x): %.2f", sel, r)
			}
			if r := contrast(p.Faded(0.35), sel); r < textBar {
				t.Errorf("secondary text on a selected row: %.2f", r)
			}
			if r := contrast(p.Faded(0.35), hover); r < textBar {
				t.Errorf("secondary text on a hovered row: %.2f", r)
			}
			// The MEASURED chip, strip and pill surfaces of the redesign:
			// ChipWash/StripWash/PillWash (theme.go) own the alpha, per
			// palette, and these are the exact composites the paint code
			// makes — a label in the state ink on its own wash.
			for _, c := range []struct {
				n string
				c color.NRGBA
			}{{"ok", p.OK}, {"warn", p.Warn}, {"error", p.Error}, {"accent", p.Accent}} {
				chip := wash(p.ChipWash(c.c), p.Pane)
				if r := contrast(c.c, chip); r < textBar {
					t.Errorf("%s label on its chip wash over the card: %.2f", c.n, r)
				}
				pill := wash(p.PillWash(c.c), p.Bg)
				if r := contrast(c.c, pill); r < textBar {
					t.Errorf("%s pill label on its wash over the page: %.2f", c.n, r)
				}
			}
			// The status strip carries the severity message (severity ink)
			// and ordinary foreground too; only warn/error/ever tint it.
			for _, c := range []struct {
				n string
				c color.NRGBA
			}{{"ok", p.OK}, {"warn", p.Warn}, {"error", p.Error}} {
				strip := wash(p.StripWash(c.c), p.Bg)
				if r := contrast(c.c, strip); r < textBar {
					t.Errorf("%s message on its status strip: %.2f", c.n, r)
				}
				if r := contrast(p.Fg, strip); r < textBar {
					t.Errorf("foreground text on a %s notice strip: %.2f", c.n, r)
				}
			}

			// The three surface levels (the user's complaint verbatim: "the
			// textbox and input looks mixed together due to background being
			// all white"): Bg, Pane and Field are three DIFFERENT values, the
			// row states differ from the card, and text reads on each.
			if p.Pane == p.Bg || p.Field == p.Pane || p.Field == p.Bg {
				t.Errorf("the three surface levels collapsed: bg=%06x pane=%06x field=%06x", p.Bg, p.Pane, p.Field)
			}
			if p.Selection == p.Pane || p.HoverWash == p.Pane || p.Selection == p.Field {
				t.Errorf("row states collapsed into the card: sel=%06x hover=%06x pane=%06x", p.Selection, p.HoverWash, p.Pane)
			}
			for _, pair := range []struct {
				n    string
				ink  color.NRGBA
				surf color.NRGBA
			}{
				{"fg on the card", p.Fg, p.Pane},
				{"muted on the card", p.Muted, p.Pane},
				{"secondary on the card", p.Faded(0.35), p.Pane},
				{"fg in a field", p.Fg, p.Field},
				{"muted in a field", p.Muted, p.Field},
				{"fg on a selected row", p.Fg, p.Selection},
				{"muted on a selected row", p.Muted, p.Selection},
				{"secondary on a selected row", p.Faded(0.35), p.Selection},
				{"secondary on a hovered row", p.Faded(0.35), p.HoverWash},
				{"accent on the page", p.Accent, p.Bg},
				{"accent on the card", p.Accent, p.Pane},
				{"accent on a selected row", p.Accent, p.Selection},
			} {
				if r := contrast(pair.ink, pair.surf); r < textBar {
					t.Errorf("%s: %.2f", pair.n, r)
				}
			}

			// The combo box's own two derived faces (gio-select skill:
			// BoxFace/MenuFace are exported so a theme switch measures them).
			st := selectStyle(p)
			if r := contrast(st.Colors.Text, st.Colors.BoxFace()); r < textBar {
				t.Errorf("label on a live select box: %.2f", r)
			}
			if r := contrast(st.Colors.Text, st.Colors.MenuFace()); r < textBar {
				t.Errorf("label on a hovered menu row: %.2f", r)
			}
		})
	}
}

// TestNoColourLiteralsOutsideTheme greps the package for colour literals
// (plan F25): `color.NRGBA{` and `rgb(0x` may appear ONLY in theme.go. The
// allow-list is EMPTY — autopad has no brand-coloured icon yet, and when
// one arrives it is named here, once.
//
// _test.go files are skipped: a test that MEASURES colours must be allowed
// to construct them (wash() below), and this test's own patterns would match
// themselves. The contract guards the PAINT path, which is production code.
func TestNoColourLiteralsOutsideTheme(t *testing.T) {
	allow := map[string]bool{"theme.go": true}
	patterns := []string{"color.NRGBA" + "{", "rgb(0x", "color.RGBA" + "{"}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || allow[name] || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			for _, pat := range patterns {
				if strings.Contains(line, pat) {
					t.Errorf("%s:%d: colour literal %q outside theme.go — %s", name, i+1, pat,
						strings.TrimSpace(line))
				}
			}
		}
	}
}

// TestRegistryMatchesProjectThemeNames pins the two sets equal: every name
// project.LoadConfig accepts has a palette, and the registry offers no name
// the config would reject. A config value that silently falls back is a bug
// the operator cannot debug — this is the direction the compiler cannot
// check for them.
func TestRegistryMatchesProjectThemeNames(t *testing.T) {
	want := map[string]bool{}
	for _, n := range project.ThemeNames() {
		want[n] = true
	}
	if len(want) == 0 {
		t.Fatal("project.ThemeNames() is empty — the config would reject every theme")
	}
	got := map[string]bool{}
	for n := range palettes {
		got[n] = true
	}
	for n := range want {
		if !got[n] {
			t.Errorf("project allows theme %q but the registry has no palette for it", n)
		}
	}
	for n := range got {
		if !want[n] {
			t.Errorf("the registry has palette %q but project.ThemeNames() would reject it in a config", n)
		}
	}
	if !want[project.DefaultTheme] {
		t.Errorf("project.DefaultTheme %q is not an accepted name", project.DefaultTheme)
	}
	// The const in ui must BE the project's name, not a lookalike.
	if DefaultTheme != project.DefaultTheme {
		t.Errorf("ui.DefaultTheme = %q, project.DefaultTheme = %q", DefaultTheme, project.DefaultTheme)
	}
	// ResolveTheme must return the palette whose Name is the key — a copied
	// literal that forgot to rename Name would make the toolbar lie.
	for n, p := range palettes {
		if got := ResolveTheme(n); got.Name != n || got != p {
			t.Errorf("ResolveTheme(%q) returned %q", n, got.Name)
		}
	}
	if r := ResolveTheme("no-such-theme"); r.Name != DefaultTheme {
		t.Errorf("unknown name must resolve to the default, got %q", r.Name)
	}
}

func TestPaletteNamesSortedAndComplete(t *testing.T) {
	names := PaletteNames()
	if !sort.StringsAreSorted(names) {
		t.Errorf("PaletteNames must be sorted: %v", names)
	}
	if len(names) != len(palettes) {
		t.Errorf("PaletteNames lists %d of %d", len(names), len(palettes))
	}
}

// TestShaperIsInstalled (plan F24): material.NewTheme's shaper measures
// nothing; ours must actually shape. A laid-out label reporting a non-zero
// width in the synthetic gtx is the observable proof.
func TestShaperIsInstalled(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	th := newMaterialTheme()
	if th.Shaper == nil {
		t.Fatal("no shaper")
	}
	var _ *text.Shaper = th.Shaper
	if th.TextSize != TextSize {
		t.Errorf("TextSize = %v, want the compact %v (gio-design rule)", th.TextSize, TextSize)
	}
	l := material.Body2(th, "hello autopad")
	d := l.Layout(gtx)
	if d.Size.X == 0 || d.Size.Y == 0 {
		t.Errorf("label laid out %v — an unconfigured shaper measures nothing", d.Size)
	}
}

// TestEverySelectIsInLayer is the honest form of plan F23's
// "TestAppWrapsPopups": selects.Layer v0.2.1 has no Layout method to wrap
// the frame with (the menu already defers to the end of the frame via
// op.Defer), so what the frame OWNS is that every select is built into the
// window's layer. Scan the sources: every selects.New site ends in
// .InLayer.
func TestEverySelectIsInLayer(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(src), "\n") {
			if !strings.Contains(line, "selects.New(") {
				continue
			}
			if !strings.Contains(line, ".InLayer(&u.popups)") {
				t.Errorf("%s:%d: selects.New without .InLayer(&u.popups): %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
	// And the frame really builds them into the layer:
	u := New(project.DefaultConfig(), "", nil)
	if u.themeSel == nil || u.scriptSel == nil {
		t.Fatal("New did not build the toolbar selects")
	}
	if u.popups.Showing() {
		t.Error("a fresh window has no popup open")
	}
	u.popups.Clear() // Escape's path must be safe with nothing showing
}

// TestZoomedScalesTextAndBoxesTogether: FontZoom moves the Metric, never a
// palette (plan D8).
func TestZoomedScalesTextAndBoxesTogether(t *testing.T) {
	m := zoomed(metricOne(), 1.25)
	if m.PxPerDp != 1.25 || m.PxPerSp != 1.25 {
		t.Errorf("zoomed = %+v", m)
	}
	if got := zoomed(metricOne(), 1); got != metricOne() {
		t.Errorf("k=1 must be the identity, got %+v", got)
	}
	if got := zoomed(metricOne(), 0); got != metricOne() {
		t.Errorf("k<=0 (a zero-value config) must be the identity, got %+v", got)
	}
}

func metricOne() unit.Metric { return unit.Metric{PxPerDp: 1, PxPerSp: 1} }

// TestSelectStyleNamesAllSeven (gio-select skill step 3): an unset colour is
// DERIVED from material's four, and the derivation is exactly what a designed
// interface must not rely on.
func TestSelectStyleNamesAllSeven(t *testing.T) {
	for name, p := range palettes {
		c := selectStyle(p).Colors
		for slot, v := range map[string]color.NRGBA{
			"Field": c.Field, "Surface": c.Surface, "Line": c.Line, "Text": c.Text,
			"Muted": c.Muted, "Accent": c.Accent, "Remove": c.Remove,
		} {
			if v == (color.NRGBA{}) {
				t.Errorf("palette %s leaves selects colour %s zero", name, slot)
			}
		}
		if selectStyle(p).Placeholder == "" {
			t.Errorf("palette %s: an empty box reads as a drawing mistake", name)
		}
	}
}
