package xwindow

import (
	"fmt"

	"github.com/jezek/xgb/xproto"
)

// WatchRoot selects button-press/release and pointer-motion events on the
// root window, so a click that MISSED the board is reported with
// Scope="root" instead of vanishing (§2.2, FM8). Port of
// .scratch/xvfb-lab/dummytarget/main.go:228-232: this is BEST EFFORT. A
// second client selecting these on the root (or a WM with
// SubstructureRedirect) can make the selection answer BadAccess; that is a
// NOTE-worthy condition, not a failure — the board works, we only lose the
// "miss" half of the evidence.
//
// Owner goroutine only (it is a request).
//
// X protocol note: each client's event selection on a window is tracked
// separately, so setting this mask affects ONLY our own selection on the
// root; it never disturbs other clients' root selections. The mask is also a
// bare CwEventMask ChangeWindowAttributes — single value, no ordering trap
// (the ordering rule from §4.5 applies to multi-value lists like CreateWindow's).
func (w *Window) WatchRoot() error {
	err := xproto.ChangeWindowAttributesChecked(w.conn, w.root, xproto.CwEventMask,
		[]uint32{xproto.EventMaskButtonPress |
			xproto.EventMaskButtonRelease |
			xproto.EventMaskPointerMotion}).Check()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRootNotSelectable, err)
	}
	return nil
}
