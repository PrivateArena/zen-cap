package project

import "math"

// The text zoom as a run-time setting: one number (Config.FontZoom) that the
// config file carries and the UI's Ctrl chords move. The band is LoadConfig's,
// deliberately — one source of truth, so a Ctrl+= pressed at the top stops on
// exactly the value a hand-written "font_zoom": 9 would have been clamped to.
const (
	// FontZoomStep is one press of Ctrl+= / Ctrl+-.
	FontZoomStep = 0.1
	// FontZoomMin / FontZoomMax are the band a press, and a config file, are
	// kept inside. Below the floor the micro-labels are unreadable; above the
	// ceiling the toolbar's own row stops fitting a 1280 px window.
	FontZoomMin    = fontZoomMin
	FontZoomMax    = fontZoomMax
	FontZoomNormal = fontZoomDefault
)

// FontZoomSize is the zoom with both load-time guards applied: a value that is
// not a positive number (0 means ABSENT in the config, and NaN is not
// comparable) becomes the normal size, and anything outside the band is
// clamped. Every writer of FontZoom goes through here, so a step, a reset and
// a parsed file cannot disagree about what is legal.
func FontZoomSize(z float64) float64 {
	if !(z > 0) { // NaN-safe: NaN is the only float not greater than itself
		return FontZoomNormal
	}
	return math.Min(math.Max(z, FontZoomMin), FontZoomMax)
}

// FontZoomPercent is the number the toolbar shows and the status line quotes:
// 100 for the desktop's own size.
func (c *Config) FontZoomPercent() int { return FontZoomPercentOf(c.FontZoom) }

// FontZoomPercentOf is that number for any factor, clamped on the way in so a
// band bound prints as its own percent. It is exported because the status line
// quotes both the live zoom and the bound it just hit, and the two must be
// formatted the same way.
func FontZoomPercentOf(z float64) int { return int(FontZoomSize(z)*100 + 0.5) }

// StepFontZoom moves the zoom by one FontZoomStep towards dir (positive
// larger, negative smaller) and reports whether anything moved. Two things it
// is careful about:
//
//   - the result is rounded to whole percent, so ten presses from 1.0 land on
//     exactly FontZoomMax instead of 1.9999999999999996, which the config file
//     would then show;
//   - a press at the end of the band moves nothing and returns false, which is
//     how the caller knows NOT to rewrite the config file (a held-down key at
//     the ceiling must not write a file every repeat).
func (c *Config) StepFontZoom(dir int) bool {
	if dir == 0 {
		return false
	}
	delta := FontZoomStep
	if dir < 0 {
		delta = -delta
	}
	next := FontZoomSize(roundPercent(c.FontZoom + delta))
	if next == c.FontZoom {
		return false
	}
	c.FontZoom = next
	return true
}

// ResetFontZoom is Ctrl+0: back to the desktop's own size, and false when that
// is where it already stood.
func (c *Config) ResetFontZoom() bool {
	if c.FontZoom == FontZoomNormal {
		return false
	}
	c.FontZoom = FontZoomNormal
	return true
}

// AtFontZoomEdge reports whether a press towards dir has nothing left to give.
// stepZoom asks it before it explains the refusal: "as large as autopad goes"
// must be said only where it is true, so a press that refused for any other
// reason cannot be told as the end of the band.
func (c *Config) AtFontZoomEdge(dir int) bool {
	switch {
	case dir > 0:
		return c.FontZoom >= FontZoomMax
	case dir < 0:
		return c.FontZoom <= FontZoomMin
	}
	return true
}

// roundPercent snaps a zoom to a whole percent: the arithmetic that keeps
// 1.0+0.1+0.1 at 1.2 rather than 1.2000000000000002.
func roundPercent(z float64) float64 { return math.Round(z*100) / 100 }
