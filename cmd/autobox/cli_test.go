package main

// cli_test.go — row 27 headless gates (run with env -u DISPLAY): every
// accepted flag parses; unknown enum values error listing the accepted set;
// Validate refuses :0 / :0.0 / localhost:0 without -allow-real-display and
// passes :99; -print-config is byte-deterministic and opens no X connection
// (nothing in this file connects — the -print-config/-check paths are the
// ONLY code exercised here, and they contain no xwindow call).

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"autobox/spec"
)

func TestParseFlagsEveryAcceptedFlag(t *testing.T) {
	args := []string{
		"-display", ":99",
		"-spec", "autobox://specs/shopee_plate.yaml",
		"-http", "127.0.0.1:4445",
		"-images-root", "/tmp/imgs",
		"-upload-dir", "/tmp/up",
		"-name", "MyBoard",
		"-class", "MyClass",
		"-x", "-12",
		"-y", "34",
		"-width", "400",
		"-height", "900",
		"-bg", "ff0000",
		"-capture-scope", "screen",
		"-capture-width", "1280",
		"-overlay", "events",
		"-grid", "50",
		"-resample", "nearest",
		"-report", "/tmp/rep.txt",
		"-events-log", "/tmp/ev.ndjson",
		"-ready-file", "/tmp/ready.json",
		"-helper",
		"-override-redirect",
		"-always-on-top",
		"-manual-drag",
		"-max-pins", "7",
		"-max-events", "128",
		"-allow-real-display",
	}
	cfg, err := ParseFlags(args)
	if err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"Display", cfg.Display, ":99"},
		{"Spec", cfg.Spec, "autobox://specs/shopee_plate.yaml"},
		{"HTTPAddr", cfg.HTTPAddr, "127.0.0.1:4445"},
		{"ImagesRoot", cfg.ImagesRoot, "/tmp/imgs"},
		{"UploadDir", cfg.UploadDir, "/tmp/up"},
		{"Name", cfg.Name, "MyBoard"},
		{"Class", cfg.Class, "MyClass"},
		{"X", cfg.X, -12},
		{"Y", cfg.Y, 34},
		{"Width", cfg.Width, 400},
		{"Height", cfg.Height, 900},
		{"BG", cfg.BG, "ff0000"},
		{"CaptureScope", cfg.CaptureScope, "screen"},
		{"CaptureW", cfg.CaptureW, 1280},
		{"Overlay", cfg.Overlay, "events"},
		{"Grid", cfg.Grid, 50},
		{"Resample", cfg.Resample, "nearest"},
		{"ReportFile", cfg.ReportFile, "/tmp/rep.txt"},
		{"EventsLog", cfg.EventsLog, "/tmp/ev.ndjson"},
		{"ReadyFile", cfg.ReadyFile, "/tmp/ready.json"},
		{"Helper", cfg.Helper, true},
		{"OverrideRedirect", cfg.OverrideRedirect, true},
		{"AlwaysOnTop", cfg.AlwaysOnTop, true},
		{"ManualDrag", cfg.ManualDrag, true},
		{"MaxPins", cfg.MaxPins, 7},
		{"MaxEvents", cfg.MaxEvents, 128},
		{"AllowRealDisplay", cfg.AllowRealDisplay, true},
		{"Limits.MaxPins folded", cfg.Limits.MaxPins, 7},
		{"Limits.MaxEvents folded", cfg.Limits.MaxEvents, 128},
	}
	for _, c := range checks {
		if got, want := c.got, c.want; !eqAny(got, want) {
			t.Errorf("%s = %v, want %v", c.name, got, want)
		}
	}
	if !cfg.setX || !cfg.setY {
		t.Errorf("explicit -x/-y tracking lost (setX=%v setY=%v)", cfg.setX, cfg.setY)
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate of the full flag set: %v", err)
	}
}

func eqAny(a, b any) bool { return toStr(a) == toStr(b) }
func toStr(v any) string  { return jsonMarshal(v) }

func jsonMarshal(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestParseFlagsDefaults(t *testing.T) {
	cfg, err := ParseFlags(nil)
	if err != nil {
		t.Fatalf("ParseFlags(nil): %v", err)
	}
	if cfg.HTTPAddr != "127.0.0.1:0" {
		t.Errorf("-http default = %q, want 127.0.0.1:0 (ephemeral, §4.3)", cfg.HTTPAddr)
	}
	if cfg.Spec != "autobox://specs/shopee_plate.yaml" {
		t.Errorf("-spec default = %q, want the embedded sample (D12)", cfg.Spec)
	}
	if cfg.Overlay != "off" {
		t.Errorf("-overlay default = %q, want off (§2.2)", cfg.Overlay)
	}
	if cfg.Presenter != "x11" {
		t.Errorf("-presenter default = %q, want x11", cfg.Presenter)
	}
	if cfg.EventsLog != "" {
		t.Errorf("-events-log default = %q, want off/empty (§4.4)", cfg.EventsLog)
	}
	if cfg.UploadDir != "" {
		t.Errorf("-upload-dir default = %q, want empty => lazy per-pid temp dir (D12)", cfg.UploadDir)
	}
	if got := cfg.Limits.WithDefaults(); got.MaxPins != 64 || got.MaxEvents != 4096 {
		t.Errorf("default limits = %+v", got)
	}
}

func TestParseFlagsUnknownEnumNamesAcceptedSet(t *testing.T) {
	cases := []struct {
		args []string
		want string // must appear in the error
	}{
		{[]string{"-overlay", "confetti"}, "off, events"},
		{[]string{"-capture-scope", "monitor"}, "window, screen"},
		{[]string{"-resample", "box"}, "catmullrom, bilinear, approx_bilinear, nearest"}, // D6: no box
		{[]string{"-presenter", "gio"}, "x11"},
	}
	for _, c := range cases {
		_, err := ParseFlags(c.args)
		if err == nil {
			t.Fatalf("ParseFlags(%v) succeeded, want refusal", c.args)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("ParseFlags(%v) error %q does not list the accepted set %q", c.args, err, c.want)
		}
	}
}

func TestParseFlagsUnknownFlagAndPositional(t *testing.T) {
	if _, err := ParseFlags([]string{"-nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
	if _, err := ParseFlags([]string{"extra-argument"}); err == nil {
		t.Fatal("positional argument accepted")
	}
	if Usage() == "" || !strings.Contains(Usage(), "-print-config") {
		t.Errorf("Usage() lacks the flag list: %q", Usage())
	}
}

func TestValidateDisplayGuard(t *testing.T) {
	t.Setenv("DISPLAY", ":99") // harmless env; the guard reads cfg.Display first
	cases := []struct {
		display string
		allow   bool
		refuse  bool
	}{
		{":0", false, true},
		{":0.0", false, true},
		{"localhost:0", false, true},
		{"localhost:0.0", false, true},
		{"unix:0", false, true},
		{":99", false, false},
		{":99.0", false, false},
		{"localhost:99", false, false},
		{":0", true, false},       // flag opts out (D13 human-driven)
		{":0.0", true, false},     //
		{"", false, false},        // no display: not Validate's problem (xwindow refuses on Run)
		{"weird::", false, false}, // unparseable is nobody's :0
	}
	for _, c := range cases {
		cfg, err := ParseFlags([]string{"-display", c.display, "-allow-real-display=false"})
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		cfg.AllowRealDisplay = c.allow
		err = cfg.Validate()
		if c.refuse {
			if err == nil {
				t.Errorf("display %q (allow=%v) accepted, must refuse", c.display, c.allow)
				continue
			}
			// the refusal must QUOTE AGENTS.md's rule (row 27 Done-when)
			msg := err.Error()
			if !strings.Contains(msg, "AGENTS.md") || !strings.Contains(msg, "Shopee bot") {
				t.Errorf("refusal of %q does not quote AGENTS.md / the Shopee bot rule: %s", c.display, msg)
			}
		} else if err != nil {
			t.Errorf("display %q (allow=%v) refused: %v", c.display, c.allow, err)
		}
	}
	// empty -display falls back to $DISPLAY
	t.Setenv("DISPLAY", ":0")
	cfg, _ := ParseFlags(nil)
	if err := cfg.Validate(); err == nil {
		t.Error("$DISPLAY=:0 accepted without -allow-real-display")
	}
}

func TestValidateGeometrySanityAndLimits(t *testing.T) {
	cfg, _ := ParseFlags([]string{"-width", "-5"})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "-width") {
		t.Errorf("negative -width accepted: %v", err)
	}
	cfg, _ = ParseFlags([]string{"-height", "9000"}) // > spec.MaxWindowDim (8192)
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "-height") {
		t.Errorf("over-bound -height accepted: %v", err)
	}
	cfg, _ = ParseFlags([]string{"-grid", "-1"})
	if err := cfg.Validate(); err == nil {
		t.Error("negative -grid accepted")
	}
	cfg, _ = ParseFlags([]string{"-bg", "zzz"})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "-bg") {
		t.Errorf("bad -bg accepted: %v", err)
	}
	cfg, _ = ParseFlags([]string{"-max-events", "-3"})
	cfg.Limits.MaxEvents = -3 // ParseFlags only folds >0; force the bad value
	if err := cfg.Validate(); err == nil {
		t.Error("negative Limits.MaxEvents accepted")
	}
	if got := spec.DefaultLimits().MaxEvents; got != 4096 {
		t.Fatalf("sanity: DefaultLimits().MaxEvents = %d", got)
	}
}

func TestPrintConfigDeterministic(t *testing.T) {
	cfg1, err := ParseFlags([]string{"-spec", "autobox://specs/shopee_plate.yaml", "-overlay", "events", "-grid", "10"})
	if err != nil {
		t.Fatal(err)
	}
	cfg2, _ := ParseFlags([]string{"-spec", "autobox://specs/shopee_plate.yaml", "-overlay", "events", "-grid", "10"})
	a, err := printConfigJSON(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := printConfigJSON(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Errorf("two identical invocations differ:\n%s\n---\n%s", a, b)
	}
	// no pid, no timestamps, no per-user temp paths leaking in
	s := string(a)
	for _, bad := range []string{"pid", "time", "ready_at", os.TempDir()} {
		if strings.Contains(strings.ToLower(s), strings.ToLower(bad)) {
			t.Errorf("-print-config output contains %q (determinism/leak): %s", bad, s)
		}
	}
	// keys sorted at top level (json.Marshal on a map sorts; assert the doc
	// really is a map-shaped object with ordered keys)
	var raw json.RawMessage = a
	var keys []struct {
		K string `json:"-"`
	}
	_ = keys
	dec := json.NewDecoder(bytes.NewReader(a))
	dec.Token() // {
	var prev string
	first := true
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		k := tok.(string)
		if !first && k < prev {
			t.Errorf("key %q out of order after %q", k, prev)
		}
		prev = k
		first = false
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw
}

func TestSpecBaseName(t *testing.T) {
	if got := specBaseName("autobox://specs/shopee_plate.yaml"); got != "shopee_plate.yaml" {
		t.Errorf("specBaseName = %q", got)
	}
	if got := specBaseName("/home/op/boards/plate.yaml"); got != "plate.yaml" {
		t.Errorf("specBaseName(path) = %q", got)
	}
}

// TestCheckHeadlessNoX runs the -check resolution with DISPLAY forced empty:
// buildScene + composite render + ledger, no X connection (row 27/29 gate).
// The process-wide guard is simply that this test binary never execs with a
// display in a headless `env -u DISPLAY go test` run; a bug that connected
// would fail here with "no display".
func TestCheckHeadlessNoX(t *testing.T) {
	t.Setenv("DISPLAY", "")
	cfg, err := ParseFlags([]string{"-check", "-spec", "autobox://specs/shopee_plate.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := CheckScene(cfg)
	if err != nil {
		t.Fatalf("CheckScene: %v", err)
	}
	if LedgerHasError(ledger) {
		t.Errorf("clean spec produced an error-level check: %+v", ledger)
	}
	// the pinClipped warn of the shipped spec (767+40 > 800) is EXPECTED —
	// it is the plan's own sample geometry, and warns never fail -check.
	var clipped bool
	for _, c := range ledger {
		if c.ID == "pinClipped" && c.Pin == "plate_frame" {
			clipped = true
		}
	}
	if !clipped {
		t.Logf("note: pinClipped warn absent (ledger=%+v)", ledger)
	}
}

func TestCheckBadEmbeddedAssetListsNames(t *testing.T) {
	// FM32: a bad autobox:// IMAGE name fails resolution, naming the
	// embedded asset list. Build a spec file in temp that references it.
	t.Setenv("DISPLAY", "")
	dir := t.TempDir()
	bad := dir + "/bad.yaml"
	body := "window:\n  width: 100\n  height: 100\nbackground:\n  mode: flat\n  color: \"202020\"\npins:\n  - id: nope\n    image: autobox://imgs/does_not_exist.png\n    at: [0, 0]\n"
	if err := os.WriteFile(bad, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseFlags([]string{"-check", "-spec", bad})
	if err != nil {
		t.Fatal(err)
	}
	_, err = CheckScene(cfg)
	if err == nil {
		t.Fatal("bad embedded image accepted")
	}
	msg := err.Error()
	if !strings.Contains(msg, "image_not_found") || !strings.Contains(msg, "does_not_exist") {
		t.Errorf("error does not name the missing asset: %s", msg)
	}
	if !strings.Contains(msg, "imgs/shopee_plate_372.png") {
		t.Errorf("error does not list the embedded names (assets.Names()): %s", msg)
	}
}

func TestCheckScreenScopeNeedsWidth(t *testing.T) {
	t.Setenv("DISPLAY", "")
	cfg, err := ParseFlags([]string{"-check", "-capture-scope", "screen"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckScene(cfg); err == nil || !strings.Contains(err.Error(), "capture.width") {
		t.Errorf("screen scope without capture.width: %v", err)
	}
	cfg, _ = ParseFlags([]string{"-check", "-capture-scope", "screen", "-capture-width", "560"})
	sc, err := buildScene(cfg)
	if err != nil {
		t.Fatalf("screen scope with width: %v", err)
	}
	if sc.captureW != 560 {
		t.Errorf("captureW = %d, want 560", sc.captureW)
	}
	// §4.1: at capture_w 560 the 112-px crop must render at round(112*560/682)=92
	for _, p := range sc.board.Pins {
		if p.ID == "december_crop" && p.RenderW != 92 {
			t.Errorf("december_crop RenderW = %d at capture_w 560, want 92 (§4.1)", p.RenderW)
		}
	}
}

func TestWindowOverridesApply(t *testing.T) {
	t.Setenv("DISPLAY", "")
	cfg, err := ParseFlags([]string{"-check", "-width", "372", "-height", "744", "-x", "5", "-y", "-7", "-name", "N", "-class", "C", "-bg", "0a0b0c"})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := buildScene(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w := sc.file.Window
	if w.Width != 372 || w.Height != 744 || w.X != 5 || w.Y != -7 || w.Name != "N" || w.Class != "C" {
		t.Errorf("overrides not applied: %+v", w)
	}
	if sc.file.Background.Color != "0a0b0c" || sc.file.Background.Mode != "flat" {
		t.Errorf("-bg not applied: %+v", sc.file.Background)
	}
	if sc.captureW != 372 {
		t.Errorf("window-scope capture_w = %d, want the client width 372 (§4.1)", sc.captureW)
	}
}
