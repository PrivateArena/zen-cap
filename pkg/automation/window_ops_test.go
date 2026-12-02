package automation

import "testing"

// Headless half of the RaiseAndFocus coverage: the guard clause. The X-dependent
// half (the SetInputFocus fallback that the guard protects, and which the old
// unchecked-cookie call could never report as succeeding) is in
// window_ops_live_test.go; it self-skips without a display.

func TestRaiseAndFocusRefusesMissingWindow(t *testing.T) {
	if err := RaiseAndFocus(nil, 0); err == nil {
		t.Error("RaiseAndFocus(nil, 0) reported success")
	}
	// A live ID is meaningless without a connection: both arguments missing must be
	// the "no window" error, not a nil dereference.
	if err := RaiseAndFocus(nil, 0x1000001); err == nil {
		t.Error("RaiseAndFocus(nil, id) reported success")
	}
}
