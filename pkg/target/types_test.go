package target

import (
	"strings"
	"testing"
)

// TestNormalizeTypeTable pins the one table the HTTP API and New share: an
// agent types the device name ("android"), the engine speaks the protocol
// ("adb"), and both spellings must reach the same backend. An unknown type
// must name the accepted list so the caller can fix the request from the
// error alone.
func TestNormalizeTypeTable(t *testing.T) {
	for in, want := range map[string]string{
		"":               "x11",
		"x11":            "x11",
		"X11":            "x11",
		" local ":        "x11",
		"vnc":            "vnc",
		"adb":            "adb",
		"android":        "adb",
		"scrcpy":         "adb",
		"wda":            "wda",
		"ios":            "wda",
		"vfb":            "vfb",
		"VirtualDisplay": "vfb",
		"xvfb":           "vfb",
	} {
		got, err := NormalizeType(in)
		if err != nil {
			t.Errorf("NormalizeType(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("NormalizeType(%q) = %q, want %q", in, got, want)
		}
	}

	for _, bad := range []string{"nintendo", "windows", "androd", "x"} {
		_, err := NormalizeType(bad)
		if err == nil {
			t.Errorf("NormalizeType(%q) accepted a type New cannot build", bad)
			continue
		}
		for _, want := range []string{"x11", "vnc", "adb", "wda", "vfb"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("NormalizeType(%q) error does not list %q: %v", bad, want, err)
			}
		}
	}
}

// TestHasXWindows states which backends can answer window questions: x11 and
// vfb (a private Xvfb screen — the engine unwraps VFBTarget.X11()); adb/wda/vnc
// cannot, and the API refuses window selectors and window actions there.
func TestHasXWindows(t *testing.T) {
	for typ, want := range map[string]bool{
		"x11": true, "vfb": true,
		"adb": false, "wda": false, "vnc": false, "": false,
	} {
		if got := HasXWindows(typ); got != want {
			t.Errorf("HasXWindows(%q) = %t, want %t", typ, got, want)
		}
	}
}

// TestNewUsesNormalizeType proves the constructor accepts the alias spellings
// (so YAML and HTTP agree) and still refuses a nonsense type by name.
func TestNewUsesNormalizeType(t *testing.T) {
	// "android" must reach the adb constructor: the error (no device here) is an
	// adb error, never "unknown type".
	if _, err := New(Config{Type: "android"}, 0); err != nil {
		if strings.Contains(err.Error(), "unknown type") {
			t.Errorf("alias android did not reach the adb backend: %v", err)
		}
	} else {
		t.Skip("an adb device is attached; nothing to assert")
	}
	if _, err := New(Config{Type: "nintendo"}, 0); err == nil ||
		!strings.Contains(err.Error(), "unknown type") {
		t.Errorf("New(nintendo) = %v, want an unknown-type error", err)
	}
}
