// Package target provides a universal abstraction over screen capture and input
// injection for any device or display (local X11, VNC, Android ADB, iOS WDA,
// or a managed Xvfb virtual display).
package target

import (
	"fmt"
	"image"
	"strings"
)

// Target is the single interface every backend must satisfy.
// Coordinates are always in "template space" — the same pixel space as the
// screenshots returned by Screenshot(). Each backend handles the translation to
// device-native coordinates internally (see Config.Scale).
type Target interface {
	// Screenshot captures the current screen state.
	Screenshot() (image.Image, error)
	// ScreenSize returns the pixel dimensions in template space (after scaling).
	ScreenSize() (w, h int)
	// Click injects a pointer press+release at (x, y). button: "left","right","middle".
	Click(x, y int, button string) error
	// Move moves the pointer to (x, y) without clicking.
	Move(x, y int) error
	// ButtonPress holds the pointer button down at (x, y). It must be paired
	// with ButtonRelease. Together with Move this builds drag/slide gestures.
	ButtonPress(x, y int, button string) error
	// ButtonRelease releases the pointer button at (x, y). Releasing an
	// unpressed button is tolerated (no-op) for robustness.
	ButtonRelease(x, y int, button string) error
	// Type injects text character by character. delayMs controls inter-key delay.
	Type(text string, delayMs int64) error
	// Key injects a key combo, e.g. "ctrl-c", "Return", "F5".
	Key(keys string) error
	// Scroll injects a scroll event at (x, y) with delta (dx, dy).
	Scroll(x, y, dx, dy int) error
	// Close releases all resources.
	Close() error
}

// PanicReleaser is an OPTIONAL capability interface, deliberately not part of
// Target: only backends that can synthesise a bare button release can honour it
// (ADB/WDA expose no release-only primitive).
//
// Implementations must force-release every pointer button they might be
// holding, at the pointer's current position. Call sites use it to undo a stuck
// press after an aborted or failed gesture:
//
//	if pr, ok := tgt.(target.PanicReleaser); ok {
//		_ = pr.ReleaseAllButtons()
//	}
type PanicReleaser interface {
	// ReleaseAllButtons releases buttons 1-3 (or the device equivalent),
	// returning an error only when no release could be injected at all.
	ReleaseAllButtons() error
}

// Config is the YAML-serialisable configuration for any target type.
// Only the fields relevant to the chosen Type need to be set.
type Config struct {
	// Type selects the backend. One of: "x11", "vnc", "adb", "wda", "vfb".
	// Defaults to "x11" when empty.
	Type string `yaml:"type" json:"type"`

	// --- X11 ---
	// Display is the X11 display string, e.g. ":0.0". Empty = use $DISPLAY.
	Display string `yaml:"display,omitempty" json:"display,omitempty"`

	// --- VNC ---
	Host     string `yaml:"host,omitempty" json:"host,omitempty"`
	Port     int    `yaml:"port,omitempty" json:"port,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`

	// --- ADB (Android) ---
	// Serial is the ADB device serial, e.g. "192.168.1.5:5555" or "emulator-5554".
	// Leave empty to use the single connected device.
	Serial string `yaml:"serial,omitempty" json:"serial,omitempty"`

	// --- WDA (iOS WebDriverAgent) ---
	// WDAHost is the host:port of a running WebDriverAgent server, e.g. "localhost:8100".
	WDAHost string `yaml:"wda_host,omitempty" json:"wda_host,omitempty"`

	// --- VFB (managed Xvfb + scrcpy) ---
	// VFBDisplay is the X display to create, e.g. ":99". Auto-selected if empty.
	VFBDisplay string `yaml:"vfb_display,omitempty" json:"vfb_display,omitempty"`
	// VFBSerial is the ADB serial passed to scrcpy. Required for vfb type.
	VFBSerial string `yaml:"vfb_serial,omitempty" json:"vfb_serial,omitempty"`
	// VFBWidth / VFBHeight are the Xvfb virtual screen dimensions.
	VFBWidth  int `yaml:"vfb_width,omitempty"  json:"vfb_width,omitempty"`
	VFBHeight int `yaml:"vfb_height,omitempty" json:"vfb_height,omitempty"`

	// --- Common ---
	// Scale resizes screenshots before returning them, e.g. 0.5 = half resolution.
	// Click coordinates are automatically multiplied by (1/Scale) before being
	// sent to the device, so the automation layer always works in template space.
	// 0 or 1.0 means no scaling (native resolution).
	Scale float64 `yaml:"scale,omitempty" json:"scale,omitempty"`
}

// backendTypes is the single table mapping every accepted spelling of a backend
// onto the canonical type New builds. The HTTP API validates a request's
// `target.type` against the same table (api_automation.go), so the wire format
// and the constructor cannot drift into accepting different words. The aliases
// exist because an agent types the *device* name ("android", "ios"), not the
// protocol ("adb", "wda").
var backendTypes = map[string]string{
	"":               "x11",
	"x11":            "x11",
	"local":          "x11",
	"vnc":            "vnc",
	"adb":            "adb",
	"android":        "adb",
	"scrcpy":         "adb",
	"wda":            "wda",
	"ios":            "wda",
	"vfb":            "vfb",
	"virtualdisplay": "vfb",
	"xvfb":           "vfb",
}

// canonicalTypeOrder is the display order for error messages: canonical names
// first (what to type), then the aliases (what will be understood).
var (
	canonicalTypeOrder = []string{"x11", "vnc", "adb", "wda", "vfb"}
	aliasTypeOrder     = []string{"android", "ios", "scrcpy", "virtualdisplay", "local", "xvfb"}
)

// CanonicalTypes returns the canonical backend names, in the order an error
// message should list them.
func CanonicalTypes() []string { return append([]string{}, canonicalTypeOrder...) }

// AliasedTypes returns the non-canonical spellings NormalizeType accepts.
func AliasedTypes() []string { return append([]string{}, aliasTypeOrder...) }

// NormalizeType maps any accepted spelling (case-insensitive) onto the
// canonical type name. An unknown type is an error naming the accepted list,
// so a caller can surface it verbatim as its 400 message.
func NormalizeType(s string) (string, error) {
	canon, ok := backendTypes[strings.ToLower(strings.TrimSpace(s))]
	if !ok {
		return "", fmt.Errorf("target: unknown type %q (accepted: %s; aliases: %s)",
			s, strings.Join(canonicalTypeOrder, ", "), strings.Join(aliasTypeOrder, ", "))
	}
	return canon, nil
}

// HasXWindows reports whether a canonical backend type exposes an X display whose
// windows can be enumerated and managed. "x11" obviously does; "vfb" is a private
// Xvfb screen (the engine's x11ctx() unwraps VFBTarget.X11()), so window actions
// work there too. vnc/adb/wda have no X windows at all — their screen is a
// framebuffer or a device stream, and the window actions would be no-ops or,
// worse, act on the operator's *other* display.
func HasXWindows(canonicalType string) bool {
	switch canonicalType {
	case "x11", "vfb":
		return true
	}
	return false
}

// New constructs a Target from cfg. windowID is X11-specific: it constrains
// capture and click offsets to that window. Ignored for non-x11 types.
func New(cfg Config, windowID uint32) (Target, error) {
	canon, err := NormalizeType(cfg.Type)
	if err != nil {
		return nil, err
	}
	cfg.Type = canon
	switch canon {
	case "x11":
		return NewX11Target(cfg, windowID)
	case "vnc":
		return NewVNCTarget(cfg)
	case "adb":
		return NewADBTarget(cfg)
	case "wda":
		return NewWDATarget(cfg)
	case "vfb":
		return NewVFBTarget(cfg)
	default:
		return nil, fmt.Errorf("target: unknown type %q", cfg.Type)
	}
}
