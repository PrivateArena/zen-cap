// Package spec is the YAML/JSON scene model of blueprint row 8 (plan §4.2):
// the File shape (window/capture/background/overlay/pins/report), the hard
// Limits with DefaultLimits, strict parsing (yaml.v3 KnownFields(true)),
// validation that rejects before anything is allocated or painted, and the
// image-source machinery (autobox:// embed, --images-root, --upload-dir,
// request bodies) with the header-before-allocation probe ProbeAndDecode.
//
// It imports neither X11 nor net/http (plan §1), so every test here runs
// headless under `env -u DISPLAY`.
//
// Serialization discipline: yaml.v3 is the ONLY serializer in this package.
// The json tags on every field exist so the api layer (row 24/25) can hand
// the same structs to encoding/json for POST bodies and GET /board; spec
// itself never marshals (no MarshalYAML, no json.Marshal helpers).
package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"  // registered so a GIF upload reports "decoded", not "unknown format"
	_ "image/jpeg" // ditto
	_ "image/png"  // the primary fixture format
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"autobox/assets"
	"autobox/board"
)

// assetScheme is the embedded-asset scheme of §4.2 ("autobox://imgs/x.png");
// assets.Open maps it onto the embedded namespace by stripping it.
const assetScheme = "autobox://"

// Source schemes (the four values of Source.Scheme).
const (
	SchemeEmbed  = "embed"  // autobox://<name>, inside the binary (assets row 40)
	SchemeFile   = "file"   // <relative path> under --images-root
	SchemeUpload = "upload" // <name> under --upload-dir
	SchemeBody   = "body"   // image_b64 on the request; never a filesystem lookup
)

// MaxWindowDim is the documented bound on window.width/height (client px).
// Rationale: it equals MaxImageDim (8192) — the largest artwork the tool
// will ever decode — so a client bigger than this could never be filled by
// one frame anyway; the X11 protocol's own window-coordinate limit is
// INT16_MAX (32767) and a 8192-px board is already far beyond any real
// device or mirror this fixture emulates (AGENTS.md's 560x1120 mirror is
// one-tenth of it). A client size beyond this bound is a typo, so Validate
// refuses it instead of painting one.
const MaxWindowDim = 8192

// File is the whole board scene: the YAML document AND (via its json tags)
// the POST /board body and GET /board reply shape (§4.2). Exactly one tag set
// drives all of them; there is deliberately no second "View" struct here.
type File struct {
	Window     Window     `yaml:"window" json:"window"`
	Capture    Capture    `yaml:"capture,omitempty" json:"capture,omitempty"`
	Background Background `yaml:"background" json:"background"`
	Overlay    Overlay    `yaml:"overlay,omitempty" json:"overlay,omitempty"`
	Pins       []Pin      `yaml:"pins" json:"pins"`
	Report     Report     `yaml:"report,omitempty" json:"report,omitempty"`
}

// Window is the top-level X window the fixture will create (§4.2).
type Window struct {
	Name   string `yaml:"name,omitempty" json:"name,omitempty"`     // default "Autobox"
	Class  string `yaml:"class,omitempty" json:"class,omitempty"`   // default = Name
	Width  int    `yaml:"width,omitempty" json:"width,omitempty"`   // client px, required > 0
	Height int    `yaml:"height,omitempty" json:"height,omitempty"` // client px, required > 0
	X      int    `yaml:"x,omitempty" json:"x,omitempty"`
	Y      int    `yaml:"y,omitempty" json:"y,omitempty"`
	// OverrideRedirect true => a real WM will not list the window in
	// _NET_CLIENT_LIST (§4.2 comment); passed through to xwindow (row 14).
	OverrideRedirect bool `yaml:"override_redirect,omitempty" json:"override_redirect,omitempty"`
	// Helper true => also map a 1x1 InputOnly twin with the same WM_CLASS
	// (the SDL trap, row 18).
	Helper bool `yaml:"helper,omitempty" json:"helper,omitempty"`
	// AlwaysOnTop: ConfigureWindow(StackMode=Above) after every ConfigureNotify.
	AlwaysOnTop bool `yaml:"always_on_top,omitempty" json:"always_on_top,omitempty"`
}

// Capture decides which width the engine divides by scale_ref (§4.1).
type Capture struct {
	Scope string `yaml:"scope,omitempty" json:"scope,omitempty"` // "window"(default)|"screen"
	Width int    `yaml:"width,omitempty" json:"width,omitempty"` // 0 => client width; required >=1 for "screen"
}

// Background is the declared backdrop (§4.2). It is DATA here; painting and
// the Mode semantics live in composite (row 10). Color is a 6-digit hex
// string ("202020", optional leading '#'); Seed is noise-only; Image is an
// image reference resolved like a pin's (see ResolveImage) — loading it is
// the caller's job, this package only validates and resolves the name.
type Background struct {
	Mode  string `yaml:"mode,omitempty" json:"mode,omitempty"`   // flat(default)|checker|noise|image
	Color string `yaml:"color,omitempty" json:"color,omitempty"` // RGB hex, "202020"
	Seed  int64  `yaml:"seed,omitempty" json:"seed,omitempty"`   // noise only; deterministic
	Image string `yaml:"image,omitempty" json:"image,omitempty"`
}

// Overlay is the telemetry layer (row 12). Mode "off" is the default and the
// invariant: with overlay off the on-screen bytes equal GET /board.png (§2.2).
type Overlay struct {
	Mode     string `yaml:"mode,omitempty" json:"mode,omitempty"`         // off(default)|events
	Grid     int    `yaml:"grid,omitempty" json:"grid,omitempty"`         // 0 = no grid; N = N-px grid lines
	Resample string `yaml:"resample,omitempty" json:"resample,omitempty"` // catmullrom(default)|bilinear|approx_bilinear|nearest
}

// Pin is one pinned image (§4.2). At is [x,y] client px (top-left); Zones are
// in the SOURCE image's own px. ScaleRefW 0 means "the source IS the
// capture" and is defaulted to natural_w by board.NewPin once the file has
// been decoded — Validate cannot know the natural size without decoding, so
// it deliberately leaves 0 in place (see the note in Validate).
type Pin struct {
	ID    string `yaml:"id" json:"id"` // ^[A-Za-z0-9_.:/-]{1,64}$
	Image string `yaml:"image,omitempty" json:"image,omitempty"`
	// ImageB64 is POST-only (row 25); never echoed back. It is NOT a
	// filesystem lookup: use ImageB64 to build a SchemeBody Source.
	ImageB64  string  `yaml:"image_b64,omitempty" json:"image_b64,omitempty"`
	ScaleRefW int     `yaml:"scale_ref_w,omitempty" json:"scale_ref_w,omitempty"` // 0 => natural_w
	At        []int   `yaml:"at" json:"at"`                                       // len 2
	Fit       string  `yaml:"fit,omitempty" json:"fit,omitempty"`                 // engine_scale(default)|capture_width|exact|none
	Width     int     `yaml:"width,omitempty" json:"width,omitempty"`             // required for fit:exact, ignored (rejected) otherwise
	Scale     float64 `yaml:"scale,omitempty" json:"scale,omitempty"`             // for fit:none + explicit scale
	Visible   *bool   `yaml:"visible,omitempty" json:"visible,omitempty"`
	Zones     []Zone  `yaml:"zones,omitempty" json:"zones,omitempty"`
}

// Zone is a named hit-zone in SOURCE px (§4.2): [x,y,w,h], mapped to client
// px through render_w/natural_w so a scale change never invalidates it.
type Zone struct {
	ID   string `yaml:"id" json:"id"`
	Rect []int  `yaml:"rect" json:"rect"` // [x,y,w,h] in SOURCE px
	Note string `yaml:"note,omitempty" json:"note,omitempty"`
}

// Report is the artifact-file plumbing (row 28). Paths are checked for
// sanity only (non-empty, bounded, no NUL); opening them is run.go's job.
type Report struct {
	EventsFile string `yaml:"events_file,omitempty" json:"events_file,omitempty"`
	ReadyFile  string `yaml:"ready_file,omitempty" json:"ready_file,omitempty"`
}

// Limits: every cap enforced BEFORE any allocation. 0 in a Limits field
// means "unset" and DefaultLimits substitutes; there is no "unlimited".
type Limits struct {
	MaxPins             int
	MaxZonesPerPin      int
	MaxImages           int
	MaxImagePixels      int
	MaxImageDim         int
	MaxImageBytes       int
	MaxEvents           int
	MaxTrailPoints      int
	MaxRequestBodyBytes int
	MaxIDLen            int
}

// DefaultLimits returns the plan's §4.2 defaults: {64, 256, 256, 16<<20
// /*== maxTemplatePixels, the engine's own cap*/, 8192, 32<<20, 4096, 256,
// 40<<20 /*== http.MaxBytesReader body cap pattern, api_automation.go:590*/,
// 64}. 0 in a Limits field means "unset" and DefaultLimits substitutes;
// there is no "unlimited".
func DefaultLimits() Limits {
	return Limits{
		MaxPins:             64,
		MaxZonesPerPin:      256,
		MaxImages:           256,
		MaxImagePixels:      16 << 20, // == the engine's maxTemplatePixels
		MaxImageDim:         8192,
		MaxImageBytes:       32 << 20,
		MaxEvents:           4096,
		MaxTrailPoints:      256,
		MaxRequestBodyBytes: 40 << 20,
		MaxIDLen:            64,
	}
}

// WithDefaults substitutes DefaultLimits() for every zero field; negative
// fields are returned untouched for Validate to reject by name.
func (l Limits) WithDefaults() Limits {
	d := DefaultLimits()
	if l.MaxPins == 0 {
		l.MaxPins = d.MaxPins
	}
	if l.MaxZonesPerPin == 0 {
		l.MaxZonesPerPin = d.MaxZonesPerPin
	}
	if l.MaxImages == 0 {
		l.MaxImages = d.MaxImages
	}
	if l.MaxImagePixels == 0 {
		l.MaxImagePixels = d.MaxImagePixels
	}
	if l.MaxImageDim == 0 {
		l.MaxImageDim = d.MaxImageDim
	}
	if l.MaxImageBytes == 0 {
		l.MaxImageBytes = d.MaxImageBytes
	}
	if l.MaxEvents == 0 {
		l.MaxEvents = d.MaxEvents
	}
	if l.MaxTrailPoints == 0 {
		l.MaxTrailPoints = d.MaxTrailPoints
	}
	if l.MaxRequestBodyBytes == 0 {
		l.MaxRequestBodyBytes = d.MaxRequestBodyBytes
	}
	if l.MaxIDLen == 0 {
		l.MaxIDLen = d.MaxIDLen
	}
	return l
}

// Validate rejects negative limit fields (0 is legal and means "unset").
// Every rejection names the Limits field so a flag typo is greppable.
func (l Limits) Validate() error {
	for _, f := range []struct {
		name string
		v    int
	}{
		{"MaxPins", l.MaxPins}, {"MaxZonesPerPin", l.MaxZonesPerPin},
		{"MaxImages", l.MaxImages}, {"MaxImagePixels", l.MaxImagePixels},
		{"MaxImageDim", l.MaxImageDim}, {"MaxImageBytes", l.MaxImageBytes},
		{"MaxEvents", l.MaxEvents}, {"MaxTrailPoints", l.MaxTrailPoints},
		{"MaxRequestBodyBytes", l.MaxRequestBodyBytes}, {"MaxIDLen", l.MaxIDLen},
	} {
		if f.v < 0 {
			return fmt.Errorf("spec: Limits.%s must be >= 0 (0 means unset => DefaultLimits), got %d", f.name, f.v)
		}
	}
	return nil
}

// Load reads a spec from the filesystem OR from the embedded assets
// ("autobox://specs/<name>.yaml", resolved through package assets with no
// filesystem access) and runs Parse. root is the --images-root passed to
// Parse; pass "" to skip on-disk image resolution (embed-only specs, unit
// tests, and the api's POST /board path which resolves with its own
// --upload-dir later). The file itself is capped at MaxRequestBodyBytes —
// the same byte budget a request body gets, so one limit covers both doors.
func Load(path, root string, l Limits) (*File, error) {
	l = l.WithDefaults()
	if err := l.Validate(); err != nil {
		return nil, err
	}
	var (
		data []byte
		err  error
	)
	if strings.HasPrefix(path, assetScheme) {
		if !assets.Exists(path) {
			return nil, fmt.Errorf("spec: spec file %q not found in the embedded assets (embedded specs: %s)",
				path, strings.Join(embeddedSpecNames(), ", "))
		}
		data, err = readAllCapped(func() (io.ReadCloser, error) { return assets.Open(path) },
			int64(l.MaxRequestBodyBytes)+1)
	} else {
		data, err = readFileCapped(path, int64(l.MaxRequestBodyBytes)+1)
	}
	if err != nil {
		return nil, fmt.Errorf("spec: cannot read spec %q: %w", path, err)
	}
	if len(data) > l.MaxRequestBodyBytes {
		return nil, fmt.Errorf("spec: spec file %q is %d bytes, over Limits.MaxRequestBodyBytes (%d); the same cap applies to POST bodies",
			path, len(data), l.MaxRequestBodyBytes)
	}
	return Parse(data, root, l)
}

// Parse decodes YAML with KnownFields(true) — an unknown key is an ERROR
// naming that key, because a silently-dropped `scle_ref_w` typo becomes a
// wrong-scale run the fixture would swear is correct — then runs Validate,
// then (if root != "") resolves every pin image reference against
// (embed, root, DefaultUploadDir()) so a typo fails at load, not at first
// paint (FM32). The resolved Source is NOT cached on the File (File mirrors
// §4.2 exactly); callers re-resolve with ResolveImage when they build pins,
// and the api (row 25) should pass root=="" and resolve with its own
// upload-dir instead.
func Parse(data []byte, root string, l Limits) (*File, error) {
	l = l.WithDefaults()
	if err := l.Validate(); err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	f := &File{}
	if err := dec.Decode(f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("spec: document is empty")
		}
		return nil, fmt.Errorf("spec: %w", err)
	}
	// A second YAML document would be silently dropped by Decode above; that
	// is exactly the "harness swallows my scene half-written" class, so it
	// is an error instead.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("spec: document contains more than one YAML document (\"---\"); one board scene per file")
	}
	if err := f.Validate(l); err != nil {
		return nil, err
	}
	if root != "" {
		for i := range f.Pins {
			if f.Pins[i].Image == "" {
				continue
			}
			if _, err := ResolveImage(root, DefaultUploadDir(), f.Pins[i].Image); err != nil {
				return nil, fmt.Errorf("spec: pin %d (%q): %w", i, f.Pins[i].ID, err)
			}
		}
	}
	return f, nil
}

// Validate applies the §4.2 defaults (window.name -> "Autobox", window.class
// -> name, capture.scope -> "window", background.mode -> "flat",
// overlay.mode -> "off", overlay.resample -> "catmullrom", pin.fit ->
// engine_scale) and then enforces every structural rule and cap. Errors
// always name the offending field, limit or accepted set.
//
// NOTE on scale_ref_w: it defaults to natural_w, but the natural size is
// only known after the image is decoded — which Validate deliberately does
// NOT do (no allocation, no filesystem in a pure validator). So Validate
// leaves ScaleRefW == 0 meaning "natural" and board.NewPin substitutes
// src.W (pin.go does this today); the caller that has already decoded the
// file (run.go / row 28, via ProbeAndDecode) may fill it in explicitly.
// Everything downstream (ToPinOpts, PinOpts, ResolveRender) passes 0 through
// untouched, so the 61-render rule survives the spec -> PinOpts hop:
// scale_ref_w 682 on the 112-px crop resolves to render_w 61 at capture_w
// 372 no matter which of the two defaulting points runs first.
func (f *File) Validate(l Limits) error {
	l = l.WithDefaults()

	// ---- window ----
	if f.Window.Name == "" {
		f.Window.Name = "Autobox"
	}
	if f.Window.Class == "" {
		f.Window.Class = f.Window.Name
	}
	if f.Window.Width <= 0 {
		return fmt.Errorf("spec: window.width must be > 0, got %d", f.Window.Width)
	}
	if f.Window.Height <= 0 {
		return fmt.Errorf("spec: window.height must be > 0, got %d", f.Window.Height)
	}
	if f.Window.Width > MaxWindowDim || f.Window.Height > MaxWindowDim {
		return fmt.Errorf("spec: window size %dx%d exceeds the documented bound MaxWindowDim (%d) client px; a client this large is a typo, not a test",
			f.Window.Width, f.Window.Height, MaxWindowDim)
	}

	// ---- capture ----
	switch f.Capture.Scope {
	case "":
		f.Capture.Scope = "window"
	case "window", "screen":
	default:
		return fmt.Errorf("spec: capture.scope %q is not one of the accepted values: window, screen", f.Capture.Scope)
	}
	if f.Capture.Width < 0 {
		return fmt.Errorf("spec: capture.width must be >= 0 (0 means the client width), got %d", f.Capture.Width)
	}
	if f.Capture.Scope == "screen" && f.Capture.Width < 1 {
		return fmt.Errorf("spec: capture.width must be >= 1 when capture.scope is %q (a screen-scoped run needs an explicit capture width), got %d",
			"screen", f.Capture.Width)
	}

	// ---- background ----
	switch f.Background.Mode {
	case "":
		f.Background.Mode = "flat"
	case "flat", "checker", "noise", "image":
	default:
		return fmt.Errorf("spec: background.mode %q is not one of the accepted values: flat, checker, noise, image", f.Background.Mode)
	}
	if f.Background.Color != "" {
		if err := checkHexColor(f.Background.Color); err != nil {
			return fmt.Errorf("spec: background.color %q invalid: expected 6 hex digits (\"202020\" or \"#202020\")", f.Background.Color)
		}
	}
	if f.Background.Mode == "image" && f.Background.Image == "" {
		return errors.New("spec: background.mode \"image\" requires background.image to name an image source")
	}

	// ---- overlay ----
	switch f.Overlay.Mode {
	case "":
		f.Overlay.Mode = "off"
	case "off", "events":
	default:
		return fmt.Errorf("spec: overlay.mode %q is not one of the accepted values: off, events", f.Overlay.Mode)
	}
	if f.Overlay.Grid < 0 {
		return fmt.Errorf("spec: overlay.grid must be >= 0 (0 = no grid), got %d", f.Overlay.Grid)
	}
	switch f.Overlay.Resample {
	case "":
		f.Overlay.Resample = "catmullrom"
	case "catmullrom", "bilinear", "approx_bilinear", "nearest":
	default:
		return fmt.Errorf("spec: overlay.resample %q is not one of the accepted values: catmullrom, bilinear, approx_bilinear, nearest", f.Overlay.Resample)
	}

	// ---- pins ----
	if len(f.Pins) > l.MaxPins {
		return fmt.Errorf("spec: %d pins exceeds Limits.MaxPins (%d, flag -max-pins)", len(f.Pins), l.MaxPins)
	}
	seenID := make(map[string]bool, len(f.Pins))
	imageRefs := make(map[string]bool, len(f.Pins)+1)
	for i := range f.Pins {
		p := &f.Pins[i]
		where := fmt.Sprintf("spec: pin %d", i)
		if err := checkID(p.ID, l.MaxIDLen, "pin"); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if seenID[p.ID] {
			return fmt.Errorf("%s (%q): duplicate pin id (ids must be unique)", where, p.ID)
		}
		seenID[p.ID] = true
		if len(p.At) != 2 {
			return fmt.Errorf("%s (%q): at must be the array [x,y] with exactly 2 numbers, got %d", where, p.ID, len(p.At))
		}
		switch p.Fit {
		case "":
			p.Fit = board.FitEngineScale
		case board.FitEngineScale, board.FitCaptureWidth, board.FitExact, board.FitNone:
		default:
			return fmt.Errorf("%s (%q): fit %q is not one of the accepted values: engine_scale, capture_width, exact, none", where, p.ID, p.Fit)
		}
		if p.Fit == board.FitExact && p.Width <= 0 {
			return fmt.Errorf("%s (%q): fit %q requires a positive width, got %d", where, p.ID, board.FitExact, p.Width)
		}
		if p.Fit != board.FitExact && p.Width != 0 {
			return fmt.Errorf("%s (%q): width %d is only honoured by fit %q; this pin's fit is %q, so the number would be silently ignored — remove it or change the fit",
				where, p.ID, p.Width, board.FitExact, p.Fit)
		}
		if p.Fit == board.FitNone && p.Scale < 0 {
			return fmt.Errorf("%s (%q): fit %q takes scale >= 0 (0 means 1:1), got %v", where, p.ID, board.FitNone, p.Scale)
		}
		if p.ScaleRefW < 0 {
			return fmt.Errorf("%s (%q): scale_ref_w must be >= 0 (0 defaults to the image's natural width), got %d", where, p.ID, p.ScaleRefW)
		}
		if p.Image != "" && p.ImageB64 != "" {
			return fmt.Errorf("%s (%q): image and image_b64 are mutually exclusive — pick one source", where, p.ID)
		}
		if p.Image == "" && p.ImageB64 == "" {
			return fmt.Errorf("%s (%q): no image source: set image (a path or autobox:// name) or image_b64 (POST bodies only)", where, p.ID)
		}
		if p.Image != "" {
			imageRefs["img:"+p.Image] = true
		} else {
			// every base64 body is its own image
			imageRefs[fmt.Sprintf("b64:%d", i)] = true
		}
		if len(p.Zones) > l.MaxZonesPerPin {
			return fmt.Errorf("%s (%q): %d zones exceeds Limits.MaxZonesPerPin (%d)", where, p.ID, len(p.Zones), l.MaxZonesPerPin)
		}
		seenZone := make(map[string]bool, len(p.Zones))
		for j := range p.Zones {
			z := &p.Zones[j]
			zwhere := fmt.Sprintf("spec: pin %q zone %d", p.ID, j)
			if err := checkID(z.ID, l.MaxIDLen, "zone"); err != nil {
				return fmt.Errorf("%s: %w", zwhere, err)
			}
			if seenZone[z.ID] {
				return fmt.Errorf("%s (%q): duplicate zone id within pin %q", zwhere, z.ID, p.ID)
			}
			seenZone[z.ID] = true
			if len(z.Rect) != 4 {
				return fmt.Errorf("%s (%q): rect must be the array [x,y,w,h] with exactly 4 numbers, got %d", zwhere, z.ID, len(z.Rect))
			}
			x, y, w, h := z.Rect[0], z.Rect[1], z.Rect[2], z.Rect[3]
			if x < 0 || y < 0 {
				return fmt.Errorf("%s (%q): rect origin (%d,%d) is negative; zone rects are SOURCE px and start at 0,0 of the pinned image", zwhere, z.ID, x, y)
			}
			if w <= 0 || h <= 0 {
				return fmt.Errorf("%s (%q): rect [%d,%d,%d,%d] has a zero/negative size — a zero-area zone covers no pixel and could never be hit (this is exactly the zoneZeroArea self-check condition), so it is refused at validation; w and h must be >= 1",
					zwhere, z.ID, x, y, w, h)
			}
		}
	}

	// ---- image count cap ----
	if f.Background.Mode == "image" && f.Background.Image != "" {
		imageRefs["img:"+f.Background.Image] = true
	}
	if len(imageRefs) > l.MaxImages {
		return fmt.Errorf("spec: %d distinct image sources exceeds Limits.MaxImages (%d)", len(imageRefs), l.MaxImages)
	}

	// ---- report paths: sanity only, opening is run.go's job ----
	for name, p := range map[string]string{"report.events_file": f.Report.EventsFile, "report.ready_file": f.Report.ReadyFile} {
		if p == "" {
			continue
		}
		if len(p) > 1024 {
			return fmt.Errorf("spec: %s is %d characters, over the sanity bound (1024)", name, len(p))
		}
		if strings.ContainsRune(p, 0) {
			return fmt.Errorf("spec: %s contains a NUL byte", name)
		}
	}
	return nil
}

// ToPinOpts converts a spec Pin into the board.NewPin input (row 4). It is
// the spec -> board seam the §4.1 scale rule travels through: ScaleRefW,
// Fit and Width are copied untouched, so a crop with scale_ref_w 682 stays a
// 682 until board.NewPin/ResolveRender turn it into render_w 61 at
// capture_w 372. Returns an error (naming the field) for shapes Validate
// would have rejected, so a hand-built Pin cannot smuggle a bad rect.
func (p Pin) ToPinOpts() (board.PinOpts, error) {
	if len(p.At) != 2 {
		return board.PinOpts{}, fmt.Errorf("spec: pin %q: at must be the array [x,y] with exactly 2 numbers, got %d", p.ID, len(p.At))
	}
	var zones []board.Zone
	for _, z := range p.Zones {
		if len(z.Rect) != 4 {
			return board.PinOpts{}, fmt.Errorf("spec: pin %q zone %q: rect must be the array [x,y,w,h] with exactly 4 numbers, got %d", p.ID, z.ID, len(z.Rect))
		}
		zones = append(zones, board.Zone{
			ID:   z.ID,
			Rect: board.Rect{X: z.Rect[0], Y: z.Rect[1], W: z.Rect[2], H: z.Rect[3]},
			Note: z.Note,
		})
	}
	return board.PinOpts{
		ScaleRefW: p.ScaleRefW,
		At:        image.Point{X: p.At[0], Y: p.At[1]},
		Fit:       p.Fit,
		Width:     p.Width,
		Scale:     p.Scale,
		Visible:   p.Visible,
		Zones:     zones,
	}, nil
}

// BackgroundToBoard converts the spec's declarative background into
// board.Background (which composite.Paint and the Board carry). Hex color is
// parsed here so a bad color never reaches the painter. For mode "image" the
// Image bytes are NOT loaded: that is the caller's ResolveImage +
// ProbeAndDecode round-trip (row 28), and the decoded *image.RGBA is then
// assigned onto the returned struct.
func (b Background) BackgroundToBoard() (board.Background, error) {
	mode := b.Mode
	if mode == "" {
		mode = "flat"
	}
	out := board.Background{Mode: mode, Seed: b.Seed}
	if b.Color != "" {
		if err := checkHexColor(b.Color); err != nil {
			return board.Background{}, fmt.Errorf("spec: background.color %q invalid: expected 6 hex digits (\"202020\" or \"#202020\")", b.Color)
		}
		h := strings.TrimPrefix(b.Color, "#")
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil { // checkHexColor already guaranteed the shape
			return board.Background{}, fmt.Errorf("spec: background.color %q: %w", b.Color, err)
		}
		out.Color = color.RGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff}
	}
	if mode == "image" && b.Image == "" {
		return board.Background{}, errors.New("spec: background.mode \"image\" requires background.image")
	}
	return out, nil
}

// ---- image sources ----

// Source names where an image's bytes come from, in resolution order
// (§4.2): autobox://<name> embedded (scheme "embed"); a relative path under
// --images-root (scheme "file"); a name under --upload-dir (scheme
// "upload"); image_b64 on the request (scheme "body", never a lookup).
//
// Scheme and Name are the exported identity recorded on pins (ImageOrigin)
// so GET /board never has to guess. The unexported dir/body fields are the
// bytes' address set by ResolveImage / NewBodySource / ImageB64: Scheme and
// Name alone cannot say WHICH --images-root a "file" came from, and copying
// a Source copies the (read-only) payload pointer too, which is exactly the
// point — a Source is a value that knows how to re-read itself.
type Source struct {
	Scheme string // "embed"|"file"|"upload"|"body"
	Name   string // embedded name / path relative to the root / body hint name

	dir  string // resolved root for "file"/"upload" (set by ResolveImage)
	body []byte // payload for "body" (set by NewBodySource/ImageB64; never for a lookup scheme)
}

// String renders the origin form recorded on PinImage.Origin:
// "embed:imgs/x.png".
func (s Source) String() string { return s.Scheme + ":" + s.Name }

// NewBodySource wraps bytes that arrived in a request body. Not a lookup:
// the bytes are already here, so no root is consulted and no path rule can
// apply beyond the size cap in ReadBytes.
func NewBodySource(name string, data []byte) Source {
	return Source{Scheme: SchemeBody, Name: name, body: data}
}

// ImageB64 decodes p.ImageB64 (strict or raw standard base64) and returns a
// SchemeBody Source. Size is checked against MaxImageBytes on the DECODED
// bytes — the cap that matters is the one in front of the decoder.
func (p Pin) ImageB64ToSource(l Limits) (Source, error) {
	l = l.WithDefaults()
	if p.ImageB64 == "" {
		return Source{}, fmt.Errorf("spec: pin %q: image_b64 is empty", p.ID)
	}
	raw, err := base64.StdEncoding.DecodeString(p.ImageB64)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(p.ImageB64); err != nil {
			return Source{}, fmt.Errorf("spec: pin %q: image_b64 is not valid base64: %v", p.ID, err)
		}
	}
	if len(raw) > l.MaxImageBytes {
		return Source{}, fmt.Errorf("spec: pin %q: image_b64 decodes to %d bytes, over Limits.MaxImageBytes (%d)", p.ID, len(raw), l.MaxImageBytes)
	}
	name := p.ID
	if name == "" {
		name = "image_b64"
	}
	return NewBodySource(name, raw), nil
}

// ReadBytes returns the source's bytes, capped at MaxImageBytes (the cap is
// applied DURING the read, not after, so a 2 GB upload or embedded blob can
// never be slurped by a buggy caller).
func (s Source) ReadBytes(l Limits) ([]byte, error) {
	l = l.WithDefaults()
	max := int64(l.MaxImageBytes)
	switch s.Scheme {
	case SchemeEmbed:
		data, err := readAllCapped(func() (io.ReadCloser, error) { return assets.Open(s.Name) }, max+1)
		if err != nil {
			return nil, fmt.Errorf("spec: embedded image %q: %w", s.Name, err)
		}
		if int64(len(data)) > max {
			return nil, imageBytesErr(s, len(data), l)
		}
		return data, nil
	case SchemeFile, SchemeUpload:
		if s.dir == "" {
			return nil, fmt.Errorf("spec: image source %q has scheme %q but no root (build it with ResolveImage, never by hand)", s.Name, s.Scheme)
		}
		data, err := readFileCapped(filepath.Join(s.dir, s.Name), max+1)
		if err != nil {
			return nil, fmt.Errorf("spec: %s image %q: %w", s.Scheme, s.Name, err)
		}
		if int64(len(data)) > max {
			return nil, imageBytesErr(s, len(data), l)
		}
		return data, nil
	case SchemeBody:
		if int64(len(s.body)) > max {
			return nil, imageBytesErr(s, len(s.body), l)
		}
		return s.body, nil
	default:
		return nil, fmt.Errorf("spec: image source %q has unknown scheme %q (accepted: embed, file, upload, body)", s.Name, s.Scheme)
	}
}

// Read decodes the source into an image.Image. It runs the SAME header probe
// as ProbeAndDecode (dimensions checked against MaxImageDim/MaxImagePixels
// BEFORE Decode allocates — the AGENTS.md 45 GB discipline) so even the
// casual path cannot be talked into a huge allocation.
func (s Source) Read(l Limits) (image.Image, error) {
	l = l.WithDefaults()
	data, _, err := s.probe(l)
	if err != nil {
		return nil, err
	}
	return decodeRGBA(data)
}

func imageBytesErr(s Source, got int, l Limits) error {
	return fmt.Errorf("spec: image %q (%s) is %d bytes, over Limits.MaxImageBytes (%d)", s.Name, s.Scheme, got, l.MaxImageBytes)
}

// ProbeAndDecode is the header-before-allocation gate (FM18, the 45 GB
// class): image.DecodeConfig reads ONLY the header; the dimensions are
// checked against MaxImageDim and MaxImagePixels BEFORE image.Decode is
// given the chance to allocate. The precedent is checkScale in
// pkg/automation/finder.go (READ ONLY, never imported): "it is checked
// *before* the resample exists, so an impossible request costs nothing".
//
// Returns a fully populated *board.PinImage: dense RGBA (non-RGBA sources —
// gray, palette, NRGBA, CMYK — are normalised with image/draw + draw.Src,
// never by touching Pix; see decodeRGBA's comment), W/H, Origin
// ("<scheme>:<name>") and the hex SHA256 of the source BYTES (not pixels),
// which is what ViewPin renders as "sha256:<12>" for uploads.
//
// Note for row 9: composite.ToRGBA will own the shared converter; this
// package keeps a private equivalent so spec stays independently usable
// (and so a palette PNG can never be indexed as if it were RGBA bytes —
// red-team #19).
func ProbeAndDecode(src Source, l Limits) (*board.PinImage, error) {
	l = l.WithDefaults()
	data, cfg, err := src.probe(l)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	img, err := decodeRGBA(data)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	if b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		return nil, fmt.Errorf("spec: image %q decoded to %dx%d but the header said %dx%d", src.Name, b.Dx(), b.Dy(), cfg.Width, cfg.Height)
	}
	pi := &board.PinImage{
		RGBA:   img,
		W:      cfg.Width,
		H:      cfg.Height,
		Origin: src.String(),
		SHA256: hex.EncodeToString(sum[:]),
	}
	return pi, nil
}

// probe reads the source's bytes (capped) and decodes ONLY the header,
// enforcing MaxImageDim and MaxImagePixels before anyone allocates pixels.
func (s Source) probe(l Limits) ([]byte, image.Config, error) {
	data, err := s.ReadBytes(l)
	if err != nil {
		return nil, image.Config{}, err
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, image.Config{}, fmt.Errorf("spec: cannot read image header of %q (%s): %v (undecodable_image_source)", s.Name, s.Scheme, err)
	}
	// Header-only checks. Both dims are checked BEFORE any pixel allocation —
	// 8193x8193 is refused here, not after a 250 MB RGBA is born.
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, image.Config{}, fmt.Errorf("spec: image %q (%s, %s) has a non-positive header size %dx%d", s.Name, s.Scheme, format, cfg.Width, cfg.Height)
	}
	if cfg.Width > l.MaxImageDim || cfg.Height > l.MaxImageDim {
		return nil, image.Config{}, fmt.Errorf("spec: image %q (%s) is %dx%d px, which exceeds Limits.MaxImageDim (%d) on a side — refused BEFORE decoding: a dimension this large is the 45 GB allocation class (AGENTS.md)",
			s.Name, s.Scheme, cfg.Width, cfg.Height, l.MaxImageDim)
	}
	pixels := int64(cfg.Width) * int64(cfg.Height)
	if pixels > int64(l.MaxImagePixels) {
		return nil, image.Config{}, fmt.Errorf("spec: image %q (%s) is %dx%d = %d px, which exceeds Limits.MaxImagePixels (%d, the engine's own maxTemplatePixels) — refused BEFORE decoding",
			s.Name, s.Scheme, cfg.Width, cfg.Height, pixels, l.MaxImagePixels)
	}
	return data, cfg, nil
}

// decodeRGBA decodes bytes and returns a dense *image.RGBA. Decoders hand
// back whatever the format's natural model is (*image.RGBA for truecolor
// PNG, but *image.Paletted, *image.Gray, *image.Gray16, *image.NRGBA,
// *image.CMYK, ...), and only *image.RGBA may be indexed as RGBA bytes — so
// every other model is converted with draw.Draw + draw.Src into a fresh
// RGBA (never by touching Pix). The fast path returns the decoder's own
// buffer: image.Decode makes a fresh image per call, so it is already ours.
func decodeRGBA(data []byte) (*image.RGBA, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("spec: decode failed: %v (undecodable_image_source)", err)
	}
	if rgba, ok := img.(*image.RGBA); ok {
		if rgba.Pix != nil && rgba.Stride >= rgba.Bounds().Dx()*4 {
			return rgba, nil
		}
	}
	srcBounds := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, srcBounds.Dx(), srcBounds.Dy()))
	draw.Draw(out, out.Bounds(), img, srcBounds.Min, draw.Src)
	return out, nil
}

// ResolveImage resolves an image reference to a Source, trying in the
// documented order (§4.2):
//
//	autobox://imgs/<name>   -> embedded asset, NO filesystem lookup ever
//	<relative path>         -> under root (--images-root), if it exists
//	<name>                  -> under uploadDir (--upload-dir), if it exists
//
// ("body" is not a lookup: base64 bytes arrive through NewBodySource /
// Pin.ImageB64ToSource.) The winner's scheme is recorded on the Source, so
// GET /board can say where an image came from instead of guessing.
//
// Path safety: a reference must be a clean RELATIVE path; anything escaping
// a root ("..", absolute paths, NUL bytes) is refused with the error code
// image_not_permitted naming EVERY root tried (including "<unset>" ones, so
// the operator can see which flag was missing). Roots are never created
// here: a non-existent --images-root simply does not win, and the default
// --upload-dir is created on the first StoreUpload, so the binary works
// from a read-only checkout with zero flags.
func ResolveImage(root, uploadDir, p string) (Source, error) {
	// 1. explicit embed scheme: strip the prefix, assets only, no FS.
	if strings.HasPrefix(p, assetScheme) {
		name := strings.TrimPrefix(p, assetScheme)
		if !assets.Exists(name) {
			return Source{}, imageNotFound(p, "embed", root, uploadDir)
		}
		return Source{Scheme: SchemeEmbed, Name: name}, nil
	}
	// 2. a bare reference must be a clean relative path before ANY lookup.
	if err := checkRelPath(p); err != nil {
		return Source{}, notPermitted(p, root, uploadDir)
	}
	// 3. embed namespace first (a bare "imgs/x.png" addresses it directly).
	if assets.Exists(p) {
		return Source{Scheme: SchemeEmbed, Name: p}, nil
	}
	// 4. --images-root.
	if root != "" {
		if fileExistsUnder(root, p) {
			return Source{Scheme: SchemeFile, Name: p, dir: root}, nil
		}
	}
	// 5. --upload-dir.
	if uploadDir != "" {
		if fileExistsUnder(uploadDir, p) {
			return Source{Scheme: SchemeUpload, Name: p, dir: uploadDir}, nil
		}
	}
	return Source{}, imageNotFound(p, "file/upload/embed", root, uploadDir)
}

// DefaultUploadDir is the --upload-dir default: os.TempDir()/autobox-uploads-
// <pid>. It is a FUNCTION (not a package var) so nothing is created — or
// mutated — at import time; the directory itself is created lazily by
// StoreUpload on the first uploaded file, which is what lets the binary run
// from a read-only checkout with no flags at all (§4.2).
func DefaultUploadDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("autobox-uploads-%d", os.Getpid()))
}

// StoreUpload writes one uploaded image under uploadDir (created on demand —
// the "roots created lazily" rule) and returns the SchemeUpload Source the
// api hands back to the client. name is subject to the SAME path rules as
// ResolveImage (clean relative path only), so a malicious POST cannot write
// outside the upload dir. Empty uploadDir means DefaultUploadDir().
func StoreUpload(uploadDir, name string, data []byte, l Limits) (Source, error) {
	l = l.WithDefaults()
	if len(data) > l.MaxImageBytes {
		return Source{}, fmt.Errorf("spec: upload %q is %d bytes, over Limits.MaxImageBytes (%d)", name, len(data), l.MaxImageBytes)
	}
	if err := checkRelPath(name); err != nil {
		return Source{}, notPermitted(name, "<not used for uploads>", uploadDir)
	}
	if uploadDir == "" {
		uploadDir = DefaultUploadDir()
	}
	dst := filepath.Join(uploadDir, name)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return Source{}, fmt.Errorf("spec: cannot create upload directory %q: %w", filepath.Dir(dst), err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return Source{}, fmt.Errorf("spec: cannot write upload %q: %w", dst, err)
	}
	return Source{Scheme: SchemeUpload, Name: name, dir: uploadDir}, nil
}

// checkRelPath is the single path-safety rule shared by ResolveImage and
// StoreUpload: non-empty, no NUL, not absolute, and Clean cannot move it out
// of its root (i.e. no leading ".." segment survives cleaning).
func checkRelPath(p string) error {
	if p == "" {
		return errors.New("empty path")
	}
	if strings.ContainsRune(p, 0) {
		return errors.New("path contains a NUL byte")
	}
	if filepath.IsAbs(p) {
		return errors.New("path is absolute")
	}
	if len(filepath.VolumeName(p)) > 0 {
		return errors.New("path names a volume")
	}
	clean := filepath.Clean(filepath.Join(".", p))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return errors.New("path escapes its root via \"..\"")
	}
	return nil
}

func fileExistsUnder(root, p string) bool {
	fi, err := os.Stat(filepath.Join(root, p))
	return err == nil && !fi.IsDir()
}

// rootsTried renders the full root list every path error must name,
// including the roots that were simply not set.
func rootsTried(root, uploadDir string) string {
	return fmt.Sprintf(`the roots tried: embedded namespace %q (built into the binary), --images-root %q, --upload-dir %q`,
		assetScheme, orUnset(root), orUnset(uploadDir))
}

func orUnset(s string) string {
	if s == "" {
		return "<unset>"
	}
	return s
}

func notPermitted(p, root, uploadDir string) error {
	return fmt.Errorf("spec: image_not_permitted: image reference %q is refused (%v); %s; only clean relative paths inside one root are allowed",
		p, checkRelPathErr(p), rootsTried(root, uploadDir))
}

func checkRelPathErr(p string) error {
	if err := checkRelPath(p); err != nil {
		return err
	}
	return errors.New("refused")
}

func imageNotFound(p, tried, root, uploadDir string) error {
	return fmt.Errorf("spec: image_not_found: image %q was not found (tried %s); %s — list what does exist with GET /images",
		p, tried, rootsTried(root, uploadDir))
}

// ---- small shared helpers ----

func embeddedSpecNames() []string {
	var out []string
	for _, n := range assets.Names() {
		if strings.HasPrefix(n, "specs/") {
			out = append(out, n)
		}
	}
	return out
}

func checkHexColor(s string) error {
	h := strings.TrimPrefix(s, "#")
	if len(h) != 6 {
		return errors.New("not 6 hex digits")
	}
	for _, r := range h {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return errors.New("non-hex character")
		}
	}
	return nil
}

// checkID enforces ^[A-Za-z0-9_.:/-]{1,maxLen}$ by hand rather than regexp so
// the error can name the exact offending character (and so MaxIDLen is a
// real parameter, not a baked-in regex).
func checkID(id string, maxLen int, kind string) error {
	if id == "" {
		return fmt.Errorf("%s id is empty (must match ^[A-Za-z0-9_.:/-]{1,%d}$)", kind, maxLen)
	}
	if len(id) > maxLen {
		return fmt.Errorf("%s id %q is %d characters, over Limits.MaxIDLen (%d) (pattern ^[A-Za-z0-9_.:/-]{1,%d}$)", kind, id, len(id), maxLen, maxLen)
	}
	for i, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_', r == '.', r == ':', r == '/', r == '-':
		default:
			return fmt.Errorf("%s id %q: character %q at byte %d is outside the accepted set [A-Za-z0-9_.:/-] (pattern ^[A-Za-z0-9_.:/-]{1,%d}$)", kind, id, r, i, maxLen)
		}
	}
	return nil
}

// readAllCapped reads at most `cap` bytes — the limit is applied WHILE
// reading (LimitReader), never after a full slurp.
func readAllCapped(open func() (io.ReadCloser, error), cap int64) ([]byte, error) {
	rc, err := open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, cap))
}

// readFileCapped stats the file first (an oversized file is refused on the
// stat, never a full slurp) and still caps the read itself: it reads cap+1
// bytes at most so the caller's len>cap comparison fires and can produce
// the named-limit error instead of a truncated-but-plausible buffer.
func readFileCapped(path string, cap int64) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, cap+1))
}
