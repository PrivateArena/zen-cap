// cli.go is blueprint row 27 (plan §5 row 27, §4.4, D13): flag parsing into
// the run Config, with every enum refusal naming its accepted set and the
// display guard that refuses the operator's real desktop (:0 / :0.0) unless
// -allow-real-display is passed. It performs NO X connection and NO spec
// read: -print-config and -check must be answerable with `env -u DISPLAY`
// (row 27 "Done when"), and the only filesystem facts here are flag values.
//
// Boundary rules honoured here (plan §1): no notification path, no
// self-re-exec, no defaults that reach outside cmd/autobox — the spec
// default is the embedded asset `autobox://specs/shopee_plate.yaml` (D12)
// and --upload-dir stays empty so spec.DefaultUploadDir()'s per-pid temp
// directory is created lazily, never at startup.
package main

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"autobox/composite"
	"autobox/spec"
)

// Version is the -version / Health.version string (row 27; the api echoes
// whatever row 28 injects, and run.go injects this constant).
const Version = "0.1.0"

// Default spec / presenter values (§5 rows 27-28, D1, D12).
const (
	defaultSpec      = "autobox://specs/shopee_plate.yaml"
	defaultHTTPAddr  = "127.0.0.1:0" // ephemeral; the real port ships in READY
	defaultPresenter = "x11"
)

// accepted sets for the enum flags; every refusal names the set (§5 row 27).
var (
	acceptedOverlay    = []string{"off", "events"}
	acceptedCapture    = []string{"window", "screen"}
	acceptedResample   = []string{string(composite.AlgoCatmullRom), string(composite.AlgoBiLinear), string(composite.AlgoApproxBiLinear), string(composite.AlgoNearest)} // the four x/image/draw scalers (D6: there is no "box")
	acceptedPresenters = []string{"x11"}                                                                                                                                 // D1's seam: a Gio presenter becomes a new VALUE
)

// Config is the whole CLI surface (row 27's field list). Window fields are
// OVERRIDES: the zero value means "not asked", the spec supplies the value,
// an explicit flag wins (run.go applies them in that order). Limits keeps
// spec.Limits so -max-pins/-max-events land in the same struct every
// resolver reads; 0 fields mean "unset" and spec.DefaultLimits substitutes
// (§4.2 — "0 means unset, never unlimited").
type Config struct {
	Display      string // -display; "" => $DISPLAY (xwindow connects)
	Spec         string
	HTTPAddr     string
	ImagesRoot   string
	UploadDir    string // "" => spec.DefaultUploadDir(), created lazily (D12)
	EventsFile   string // resolved last-click text file (-report > spec report.events_file)
	EventsLog    string // -events-log NDJSON; OFF by default (§4.4)
	ReadyFile    string // -ready-file > spec report.ready_file
	ReportFile   string // -report flag value (before spec fallback)
	CaptureScope string // "" => spec capture.scope
	CaptureW     int    // 0 => spec capture.width
	Overlay      string
	Grid         int
	Resample     string
	Limits       spec.Limits

	// window overrides (row 27: Name/Class/X/Y/Width/Height/BG)
	Name             string
	Class            string
	X                int
	Y                int
	Width            int
	Height           int
	BG               string // background colour hex override
	Helper           bool
	OverrideRedirect bool
	AlwaysOnTop      bool
	// ManualDrag: plan 34's owner override — default off; nothing in the
	// shipped gesture path moves a pin without it, and no other landed
	// package consumes it yet (stated deviation: parsed, echoed by
	// -print-config, no runtime effect until a pin-drag op exists).
	ManualDrag bool

	MaxPins   int // >0 overrides Limits.MaxPins
	MaxEvents int // >0 overrides Limits.MaxEvents (ring cap, FM19)

	AllowRealDisplay bool
	PrintConfig      bool
	Check            bool
	Version          bool
	Presenter        string

	// explicit-flag bookkeeping (unexported: never marshalled, so
	// -print-config stays deterministic). X/Y need it because 0 is a
	// legitimate position indistinguishable from "unset".
	setX bool
	setY bool
	// explicitly-set enum/overlay flags so a spec value wins over the flag
	// DEFAULT but never over an explicit flag:
	setOverlay  bool
	setGrid     bool
	setResample bool
}

const usageLine = `usage: autobox [-display D] [-spec S] [-http ADDR] [-images-root DIR] [-upload-dir DIR]
       [-name N] [-class C] [-x X] [-y Y] [-width W] [-height H] [-bg HEX]
       [-capture-scope window|screen] [-capture-width N]
       [-overlay off|events] [-grid N] [-resample catmullrom|bilinear|approx_bilinear|nearest]
       [-report FILE] [-events-log FILE] [-ready-file FILE]
       [-helper] [-override-redirect] [-always-on-top] [-manual-drag]
       [-max-pins N] [-max-events N] [-allow-real-display]
       [-print-config] [-check] [-version] [-presenter x11]`

// Usage returns the usage line (main prints it when ParseFlags fails).
func Usage() string { return usageLine }

// ParseFlags builds a Config from args (os.Args[1:]). Unknown flags return
// the flag package's error (main turns it into a usage line + non-zero
// exit); unknown ENUM values return an error naming the accepted set
// (row 27's "Done when").
func ParseFlags(args []string) (Config, error) {
	c := Config{
		Spec:      defaultSpec,
		HTTPAddr:  defaultHTTPAddr,
		Overlay:   "off",
		Presenter: defaultPresenter,
	}
	fs := flag.NewFlagSet("autobox", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {} // main prints the usage line itself, once

	fs.StringVar(&c.Display, "display", "", "X display to open the board on (default: $DISPLAY); :0/:0.0 refused without -allow-real-display")
	fs.StringVar(&c.Spec, "spec", defaultSpec, "board spec: a file path or an autobox:// embedded asset")
	fs.StringVar(&c.HTTPAddr, "http", defaultHTTPAddr, "HTTP listen address (127.0.0.1 only; :0 => ephemeral, reported by READY)")
	fs.StringVar(&c.ImagesRoot, "images-root", "", "root for relative image references (optional; assets are embedded)")
	fs.StringVar(&c.UploadDir, "upload-dir", "", "directory POST /images stores into (default: per-pid temp dir created lazily)")
	fs.StringVar(&c.ReportFile, "report", "", "file overwritten with the last click (dummytarget text line); default: spec report.events_file")
	fs.StringVar(&c.EventsLog, "events-log", "", "NDJSON event log file (OFF by default; stdout + /events already carry the data, §4.4)")
	fs.StringVar(&c.ReadyFile, "ready-file", "", "file written with the READY object as JSON after the first Present+Sync; default: spec report.ready_file")
	fs.StringVar(&c.Name, "name", "", "override window.name / WM_CLASS instance from the spec")
	fs.StringVar(&c.Class, "class", "", "override WM_CLASS class from the spec")
	fs.IntVar(&c.X, "x", 0, "override window x (root px) from the spec")
	fs.IntVar(&c.Y, "y", 0, "override window y (root px) from the spec")
	fs.IntVar(&c.Width, "width", 0, "override window client width (px; >0)")
	fs.IntVar(&c.Height, "height", 0, "override window client height (px; >0)")
	fs.StringVar(&c.BG, "bg", "", "override background colour, 6-hex (\"202020\"); forces mode flat")
	fs.StringVar(&c.CaptureScope, "capture-scope", "", "override capture.scope: window|screen")
	fs.IntVar(&c.CaptureW, "capture-width", 0, "override capture.width (the width the engine divides by scale_ref, §4.1)")
	fs.StringVar(&c.Overlay, "overlay", "off", "overlay layer: off|events (off => on-screen bytes == GET /board.png, §2.2)")
	fs.IntVar(&c.Grid, "grid", 0, "N-px overlay grid lines (overlay layer only; 0 = none)")
	fs.StringVar(&c.Resample, "resample", "", "pin resampler: catmullrom|bilinear|approx_bilinear|nearest (default: spec, else catmullrom)")
	fs.BoolVar(&c.Helper, "helper", false, "also map a 1x1 InputOnly WM_CLASS twin (the SDL trap, FM14)")
	fs.BoolVar(&c.OverrideRedirect, "override-redirect", false, "set WM_OVERRIDE_REDIRECT (D7: a real WM will not list the window)")
	fs.BoolVar(&c.AlwaysOnTop, "always-on-top", false, "ConfigureWindow(StackMode=Above) after map (D7)")
	fs.BoolVar(&c.ManualDrag, "manual-drag", false, "allow manual pin dragging (default off: a stray injected Move must never move the artwork)")
	fs.IntVar(&c.MaxPins, "max-pins", 0, "Limits.MaxPins override (>0; default 64)")
	fs.IntVar(&c.MaxEvents, "max-events", 0, "Limits.MaxEvents override (>0; event ring cap, default 4096, FM19)")
	fs.BoolVar(&c.AllowRealDisplay, "allow-real-display", false, "permit display :0/:0.0 (the operator's desktop) — human-driven use only (D13)")
	fs.BoolVar(&c.PrintConfig, "print-config", false, "print the resolved config as JSON and exit (opens no X connection)")
	fs.BoolVar(&c.Check, "check", false, "resolve the whole scene headless, print the self-check ledger as JSON, exit 0 unless an error-level check fires")
	fs.BoolVar(&c.Version, "version", false, "print the version and exit")
	fs.StringVar(&c.Presenter, "presenter", defaultPresenter, "presenter implementation (D1 seam); accepted: x11")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "x":
			c.setX = true
		case "y":
			c.setY = true
		case "overlay":
			c.setOverlay = true
		case "grid":
			c.setGrid = true
		case "resample":
			c.setResample = true
		}
	})
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected positional argument %q", fs.Arg(0))
	}

	// enum validation — each refusal names the accepted set (row 27).
	if !contains(acceptedOverlay, c.Overlay) {
		return Config{}, fmt.Errorf("-overlay %q is not one of the accepted values: %s", c.Overlay, strings.Join(acceptedOverlay, ", "))
	}
	if c.CaptureScope != "" && !contains(acceptedCapture, c.CaptureScope) {
		return Config{}, fmt.Errorf("-capture-scope %q is not one of the accepted values: %s", c.CaptureScope, strings.Join(acceptedCapture, ", "))
	}
	if c.Resample != "" && !contains(acceptedResample, c.Resample) {
		return Config{}, fmt.Errorf("-resample %q is not one of the accepted values: %s", c.Resample, strings.Join(acceptedResample, ", "))
	}
	if !contains(acceptedPresenters, c.Presenter) {
		return Config{}, fmt.Errorf("-presenter %q does not exist; implemented presenters: %s (the Gio swap seam of plan D1 becomes a new value here, never a new CLI)", c.Presenter, strings.Join(acceptedPresenters, ", "))
	}
	// -max-pins / -max-events fold into the ONE limits struct every resolver
	// reads (0 stays "unset", §4.2).
	if c.MaxPins > 0 {
		c.Limits.MaxPins = c.MaxPins
	}
	if c.MaxEvents > 0 {
		c.Limits.MaxEvents = c.MaxEvents
	}
	return c, nil
}

func contains(set []string, v string) bool {
	for _, s := range set {
		if s == v {
			return true
		}
	}
	return false
}

// Validate checks what the flags alone can decide: the display guard (D13,
// FM26 — the refusal quotes AGENTS.md), Limits, and geometry sanity. An
// empty effective display is NOT a Validate error here (the headless
// -check/-print-config paths never need one; xwindow.New refuses it on the
// Run path).
func (c Config) Validate() error {
	if !contains(acceptedPresenters, c.Presenter) {
		return fmt.Errorf("presenter %q does not exist; implemented presenters: %s", c.Presenter, strings.Join(acceptedPresenters, ", "))
	}
	if !contains(acceptedOverlay, c.Overlay) {
		return fmt.Errorf("overlay %q is not one of the accepted values: %s", c.Overlay, strings.Join(acceptedOverlay, ", "))
	}
	if c.CaptureScope != "" && !contains(acceptedCapture, c.CaptureScope) {
		return fmt.Errorf("capture-scope %q is not one of the accepted values: %s", c.CaptureScope, strings.Join(acceptedCapture, ", "))
	}
	if c.Resample != "" && !contains(acceptedResample, c.Resample) {
		return fmt.Errorf("resample %q is not one of the accepted values: %s", c.Resample, strings.Join(acceptedResample, ", "))
	}
	if err := c.Limits.WithDefaults().Validate(); err != nil {
		return err
	}
	// geometry sanity of the window overrides (the spec validates its own
	// numbers in spec.Load; these replace them BEFORE that check can see
	// them, so the bound is enforced here too — spec.MaxWindowDim).
	for _, e := range []struct {
		name string
		v    int
	}{
		{"-width", c.Width}, {"-height", c.Height},
	} {
		if e.v < 0 || e.v > spec.MaxWindowDim {
			return fmt.Errorf("%s = %d is out of range 0..%d (0 means \"take it from the spec\")", e.name, e.v, spec.MaxWindowDim)
		}
	}
	if c.CaptureW < 0 || c.CaptureW > spec.MaxWindowDim {
		return fmt.Errorf("-capture-width = %d is out of range 0..%d (0 means \"take it from the spec\")", c.CaptureW, spec.MaxWindowDim)
	}
	if c.Grid < 0 {
		return fmt.Errorf("-grid = %d is negative (0 = no grid)", c.Grid)
	}
	if c.BG != "" {
		if _, err := parseHexColor(c.BG); err != nil {
			return fmt.Errorf("-bg %q is not a 6-digit hex colour (e.g. \"202020\")", c.BG)
		}
	}
	// X is int16 on the wire; refuse a coordinate X protocol cannot carry
	// (the spec's own x/y go through the same bound in run.go).
	if c.setX && !int16Fits(c.X) {
		return fmt.Errorf("-x = %d does not fit the int16 window coordinate the X protocol carries", c.X)
	}
	if c.setY && !int16Fits(c.Y) {
		return fmt.Errorf("-y = %d does not fit the int16 window coordinate the X protocol carries", c.Y)
	}
	// display guard (D13/FM26).
	disp := c.Display
	if disp == "" {
		disp = envDisplay()
	}
	if disp != "" && !c.AllowRealDisplay {
		if n, ok := displayScreen(disp); ok && n == 0 {
			return fmt.Errorf(`refusing display %q: that is the operator's REAL desktop. AGENTS.md: "Say which display, every time. A shell started from the IDE inherits DISPLAY=:0, the real desktop, so -run Live tests warp the user's pointer" — run headless (env -u DISPLAY) or on a scratch server (DISPLAY=:99), never on the desktop "while the Shopee bot is looping". Pass -allow-real-display only for a deliberate, human-driven run (plan D13)`, disp)
		}
	}
	return nil
}

// envDisplay is a var so tests can fake $DISPLAY without mutating it.
var envDisplay = func() string { return getenvDisplay() }

// displayScreen extracts the SCREEN number from any DISPLAY syntax:
// ":0", ":0.0", "0", "localhost:0", "unix:99", "host:1:2" -> the display
// number (the part between the last two colons, screen suffix dropped).
// ok=false when unparseable — an unparseable display is nobody's :0.
func displayScreen(disp string) (int, bool) {
	s := disp
	if i := strings.LastIndex(s, ":"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.Index(s, "."); i >= 0 { // drop the screen number
		s = s[:i]
	}
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

func int16Fits(v int) bool { return v >= -32768 && v <= 32767 }

// parseHexColor mirrors spec's colour rule (6 hex digits, optional #) so
// -bg is rejected at the CLI instead of deep inside the loader.
func parseHexColor(s string) (uint32, error) {
	h := strings.TrimPrefix(s, "#")
	if len(h) != 6 {
		return 0, fmt.Errorf("want 6 hex digits, got %d characters", len(h))
	}
	v, err := strconv.ParseUint(h, 16, 32)
	return uint32(v), err
}
