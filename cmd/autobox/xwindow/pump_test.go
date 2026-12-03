package xwindow

// pump_test.go — headless unit tests over the Pump's PURE event->Raw
// translation (no X connection: translate touches only the window ids).
// These are the falsifiable half of the plan's FM11 proof (review Fix 6a):
// ConfigureNotify's x/y are PARENT-relative under a reparenting WM, so the
// Pump must never let them reach the owner — the client origin is owned by
// LiveGeometry/TranslateCoordinates alone. The companion sandbox test
// (sandbox.TestConfigureNeverMovesClientOrigin) proves the owner never
// moves its origin even when a Raw carries a hostile Region origin.

import (
	"image"
	"testing"

	"github.com/jezek/xgb/xproto"

	"autobox/board"
)

func TestTranslateConfigureNotifyIgnoresParentRelativeXY(t *testing.T) {
	w := &Window{win: 0x100, root: 0x1}
	// A ConfigureNotify with the FM11 lie baked in: parent-relative x/y of
	// (-30,-50) (a 30-px left border + 50-px title bar would produce EXACTLY
	// this sign pattern). Using them as root coordinates would offset the
	// whole board by the frame (the plan's measured reparenting case).
	ev := xproto.ConfigureNotifyEvent{
		Window: 0x100,
		X:      -30, Y: -50, // parent-relative — the fields FM11 forbids using
		Width: 372, Height: 800,
	}
	r, ok := w.translate(ev)
	if !ok {
		t.Fatal("translate dropped our own ConfigureNotify")
	}
	if r.Kind != board.RawConfigure {
		t.Fatalf("Kind = %d, want RawConfigure", uint8(r.Kind))
	}
	want := image.Rect(0, 0, 372, 800) // SIZE ONLY: origin is (0,0), never e.X/e.Y
	if !r.Region.Eq(want) {
		t.Errorf("Region = %v, want %v — parent-relative x/y leaked into the Raw (FM11)", r.Region, want)
	}
	if r.Region.Min != (image.Point{}) {
		t.Errorf("Region.Min = %v, want the zero point", r.Region.Min)
	}

	// A foreign window's ConfigureNotify is not ours to report.
	if _, ok := w.translate(xproto.ConfigureNotifyEvent{
		Window: 0x999, Width: 10, Height: 10,
	}); ok {
		t.Error("foreign ConfigureNotify was forwarded")
	}
}

func TestTranslateMapNotifyCarriesNoGeometry(t *testing.T) {
	w := &Window{win: 0x100, root: 0x1}
	r, ok := w.translate(xproto.MapNotifyEvent{Window: 0x100}) // MapNotify carries NO geometry fields at all in xproto
	if !ok {
		t.Fatal("translate dropped our own MapNotify")
	}
	if r.Kind != board.RawMap {
		t.Fatalf("Kind = %d, want RawMap", uint8(r.Kind))
	}
	if !r.Region.Empty() {
		t.Errorf("MapNotify Raw carries Region %v; the owner re-reads geometry via LiveGeometry (MapNotify x/y are parent-relative too)", r.Region)
	}
}

func TestTranslateButtonPressRootComesFromEvent(t *testing.T) {
	// The counterpart rule (FM10): for BUTTON events the root point comes
	// straight from the event's RootX/RootY — but the Configure rule above
	// must not be read as "all event coordinates are trustworthy": only the
	// event-root pair is, never the structure-event x/y.
	w := &Window{win: 0x100, root: 0x1}
	r, ok := w.translate(xproto.ButtonPressEvent{
		Event:      0x100,
		Root:       0x1,
		Detail:     1,
		RootX:      186,
		RootY:      220,
		EventX:     86,
		EventY:     180,
		State:      0,
		SameScreen: true,
	})
	if !ok {
		t.Fatal("translate dropped a client ButtonPress")
	}
	if r.Root != (image.Point{X: 186, Y: 220}) || r.Client != (image.Point{X: 86, Y: 180}) {
		t.Errorf("Root/Client = %v/%v, want 186,220 / 86,180 from the event", r.Root, r.Client)
	}
	if r.Scope != "client" {
		t.Errorf("Scope = %q, want client", r.Scope)
	}
}
