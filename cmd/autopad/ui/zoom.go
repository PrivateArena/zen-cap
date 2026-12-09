package ui

import (
	"fmt"
	"strconv"

	"gioui.org/io/event"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"

	"autodsl"

	"autopad/project"
)

// The text-size chords: Ctrl with = + - _ 0, and the metric that turns the
// number into pixels lives in theme.go's zoomed(), applied by Layout.
//
// Both spellings of each pair are registered because a printable key arrives
// under the name of the CHARACTER IT PRODUCES (gioui.org/app/internal/xkb; the
// same finding zen-ufw records as F40): Ctrl+Shift+= arrives as "+" and the
// unshifted Ctrl+= as "=", and on many layouts only one of the two is reachable.
// The numpad sends the same names. A filter spelled with the wrong name matches
// nothing, and a dead shortcut never looks wrong, which is why the whole list is
// walked through the router, the key map and the mapping by
// TestEveryZoomChordIsRegisteredAndMapped, and refused when the modifiers are not
// exactly Ctrl (±Shift) by TestTextSizeChordsNeedCtrl.
//
// These filters carry NO Focus tag, which is what makes them work while the
// caret sits in a text field — and a polled key goes to exactly ONE handler
// (gioui.org io/input/router.go), so this is only safe with chords no text field
// wants. Ctrl+= / Ctrl+- / Ctrl+0 are not text to an editor; a field too small to
// read is precisely when the operator reaches for them, so they are polled over
// the whole window, dialogs included.
var zoomKeys = []key.Filter{
	{Name: "=", Required: key.ModCtrl, Optional: key.ModShift},
	{Name: "+", Required: key.ModCtrl, Optional: key.ModShift},
	{Name: "-", Required: key.ModCtrl, Optional: key.ModShift},
	{Name: "_", Required: key.ModCtrl, Optional: key.ModShift},
	{Name: "0", Required: key.ModCtrl, Optional: key.ModShift},
}

// zoomEventFilters is zoomKeys widened to event.Filter, built ONCE: keyFilters()
// runs on every event poll, and rebuilding the slice per call would allocate for
// nothing. Callers only read it (keyFilters appends its elements to a fresh
// literal), so sharing it is safe.
var zoomEventFilters = func() []event.Filter {
	out := make([]event.Filter, len(zoomKeys))
	for i, f := range zoomKeys {
		out[i] = f
	}
	return out
}()

// zoomFilters is zoomKeys in the shape keyFilters() appends: event.Filter is the
// interface, key.Filter the implementation. The list exists ONCE, next to the
// handler that acts on it, so the registration and the mapping cannot disagree
// about which chord is live.
func zoomFilters() []event.Filter { return zoomEventFilters }

// zoomFor maps a pressed key name to a direction: +1 larger, -1 smaller, 0 for
// the reset chord. ok is false for a name that is not a text-size chord.
func zoomFor(n key.Name) (dir int, ok bool) {
	switch string(n) {
	case "=", "+":
		return 1, true
	case "-", "_":
		return -1, true
	case "0":
		return 0, true
	}
	return 0, false
}

// handleZoomKey is the key map's branch for the text-size chords. It is reached
// only for a Ctrl chord (the caller checks the modifiers), so a bare "0" typed
// into a field can never resize the interface.
func (u *UI) handleZoomKey(n key.Name) bool {
	dir, ok := zoomFor(n)
	if !ok {
		return false
	}
	if dir == 0 {
		return u.resetZoom()
	}
	return u.stepZoom(dir)
}

// stepZoom moves the zoom one FontZoomStep towards dir, persists it, and says
// what happened. A press at the end of the band moves nothing, so it writes
// NOTHING (a held-down key at the ceiling would otherwise rewrite the config
// file every repeat) — but it is still answered, because a shortcut that stops
// in silence looks broken.
func (u *UI) stepZoom(dir int) bool {
	if u.cfg.StepFontZoom(dir) {
		u.announceZoom()
		return true
	}
	if !u.cfg.AtFontZoomEdge(dir) {
		return false // refused for a reason the band does not explain: say nothing
	}
	word, bound := "small", project.FontZoomMin
	if dir > 0 {
		word, bound = "large", project.FontZoomMax
	}
	u.setStatus(fmt.Sprintf("text size %d%% is as %s as autopad goes (the limit is %d%%) — Ctrl+0 back to the desktop size",
		u.cfg.FontZoomPercent(), word, project.FontZoomPercentOf(bound)), autodsl.SeverityInfo)
	return false
}

// resetZoom is Ctrl+0, and the toolbar readout's click.
func (u *UI) resetZoom() bool {
	if !u.cfg.ResetFontZoom() {
		u.setStatus("the text is already the size the desktop asked for (100%)", autodsl.SeverityInfo)
		return false
	}
	u.announceZoom()
	return true
}

// announceZoom states the new size and persists it — one small file per
// ACCEPTED press. A write that FAILED keeps its own message: saveConfig has put
// the reason in the status line as an Error, and overwriting it with "text size
// 110%" would report a saved setting that is not saved — the portable folder may
// be read-only, or --config may name zen-cap's service file, which Save refuses.
func (u *UI) announceZoom() {
	if err := u.saveConfig(); err != nil {
		return
	}
	u.setStatus(fmt.Sprintf("text size %d%% — Ctrl+= larger, Ctrl+- smaller, Ctrl+0 the desktop size",
		u.cfg.FontZoomPercent()), autodsl.SeverityInfo)
}

// zoomReadout is the toolbar's text-size control: the current percentage as a
// ghost button that does what Ctrl+0 does, with the three chords in its tooltip.
// It is drawn at 100% too — a control that only appears after the operator found
// the shortcut some other way teaches nothing, and this is the one place the
// live zoom is written down.
func (u *UI) zoomReadout(gtx layout.Context) layout.Dimensions {
	pct := strconv.Itoa(u.cfg.FontZoomPercent()) + "%"
	tip := "Text size — Ctrl+= larger, Ctrl+- smaller, Ctrl+0 the desktop size (click to reset)"
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(u.sectionTitle("ZOOM").Layout),
		layout.Rigid(layout.Spacer{Height: 2}.Layout),
		layout.Rigid(u.ghostButton(&u.zoomBtn, pct, "", tip, true, func() {
			u.resetZoom()
			// act() runs inside the button's own Layout (chrome.go's
			// ghostIconButton) — in the middle of this frame, after Layout took its
			// copy of the metric and before the status strip is drawn. The new
			// number and the new status line therefore need a frame of their own,
			// which a click (unlike a key press) does not schedule by itself.
			gtx.Execute(op.InvalidateCmd{})
		})),
	)
}
