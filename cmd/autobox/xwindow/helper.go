package xwindow

import (
	"fmt"

	"github.com/jezek/xgb/xproto"
)

// CreateHelper reproduces what SDL2 does for every window: a 1×1 InputOnly
// window mapped as a root child at (-10,-10), carrying the same WM_CLASS as
// the real window, stacked BELOW everything (port of
// .scratch/xvfb-lab/dummytarget/main.go:251-287).
//
// It exists so the fixture can demonstrate — and the checks ledger can prove
// it survived — the FM14 trap: with no WM, enumeration walks raw root
// children, where such a helper sorts BEFORE the visible window, and a
// selector matching by WM_CLASS lands on a window it can neither capture nor
// read (GetImage on an InputOnly window is a Match error). The engine's own
// filter (pkg/display/x11.go:184) rejects InputOnly, and so does
// DuplicateClassWins; the helper is the decoy that keeps that filter tested.
//
// Owner goroutine only (requests). Called by New when Config.Helper is set.
func (w *Window) CreateHelper() error {
	if w.helper != 0 {
		return nil // idempotent: New calls it when Config.Helper is set
	}
	id, err := xproto.NewWindowId(w.conn)
	if err != nil {
		return fmt.Errorf("xwindow: helper: alloc id: %w", err)
	}
	// depth 0 and visual 0 are what an InputOnly window requires.
	if err := xproto.CreateWindowChecked(w.conn, 0, id, w.root,
		-10, -10, 1, 1, 0, xproto.WindowClassInputOnly, 0, xproto.CwEventMask,
		[]uint32{xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease |
			xproto.EventMaskPointerMotion | xproto.EventMaskLeaveWindow |
			xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease}).Check(); err != nil {
		return fmt.Errorf("xwindow: helper CreateWindow: %w", err)
	}
	w.helper = id

	classData := append(append([]byte(w.cfg.Name), 0), append([]byte(w.cfg.Class), 0)...)
	if err := xproto.ChangePropertyChecked(w.conn, xproto.PropModeReplace, id, xproto.AtomWmClass,
		xproto.AtomString, 8, uint32(len(classData)), classData).Check(); err != nil {
		return fmt.Errorf("xwindow: helper WM_CLASS: %w", err)
	}
	name := []byte(w.cfg.Name)
	if err := xproto.ChangePropertyChecked(w.conn, xproto.PropModeReplace, id, xproto.AtomWmName,
		xproto.AtomString, 8, uint32(len(name)), name).Check(); err != nil {
		return fmt.Errorf("xwindow: helper WM_NAME: %w", err)
	}
	// Bottom of the stack, like a real toolkit event window: the WM-less
	// enumeration walks bottom-up, so this window is seen BEFORE the visible
	// one — which is exactly the trap it is here to test.
	if err := xproto.ConfigureWindowChecked(w.conn, id, xproto.ConfigWindowStackMode,
		[]uint32{uint32(xproto.StackModeBelow)}).Check(); err != nil {
		fmt.Printf("NOTE helper not restacked below: %v\n", err)
	}
	if err := xproto.MapWindowChecked(w.conn, id).Check(); err != nil {
		return fmt.Errorf("xwindow: helper MapWindow: %w", err)
	}
	return nil
}
