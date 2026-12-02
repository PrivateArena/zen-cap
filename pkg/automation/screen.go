package automation

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zen-cap/pkg/capture"
	"zen-cap/pkg/config"
	"zen-cap/pkg/target"
)

// One capture, written to a file, with no side effects.
//
// This is deliberately NOT capture.CaptureScreen + pipeline.Run: the pipeline can
// copy to the clipboard, upload, call an LLM, or open an overlay that grabs the
// pointer and keyboard — which would deadlock the very input an agent is waiting
// for. Automation captures are pixels and nothing else.

// ShotSpec is the input of CaptureTo. Empty fields take the defaults: output under
// cfg.OutputDir, whole captured area.
type ShotSpec struct {
	Output string
	Region string
	// Config supplies OutputDir, which is where every relative output lands; nil
	// falls back to "." rather than a panic, since a library caller may legitimately
	// have no config. (Unlike `ocr`/`if_found`, a screenshot is not resolved against
	// the script directory: it is machine output, not a script asset.)
	Config *config.Config
}

type ShotResult struct {
	Path   string `json:"path"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Bytes  int    `json:"bytes"`

	// Encoding/Base64 carry the image itself when a step asked for `inline: true`.
	// Truncated says it was too big to do so, in which case the file at Path is
	// still complete — the step did not fail, it just did not inline.
	Base64    string `json:"base64,omitempty"`
	Encoding  string `json:"encoding,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (r ShotResult) String() string {
	return fmt.Sprintf("%s (%dx%d, %d bytes)", r.Path, r.Width, r.Height, r.Bytes)
}

// CaptureTo grabs the target's current frame, optionally crops it, and writes a
// PNG. The coordinates are in the target's own space, so for a window-scoped
// target a region addresses the client area (0,0 = client top-left).
func CaptureTo(t target.Target, spec ShotSpec) (*ShotResult, error) {
	if t == nil {
		return nil, fmt.Errorf("capture: no target")
	}
	img, err := t.Screenshot()
	if err != nil {
		return nil, fmt.Errorf("capture failed: %w", err)
	}

	if spec.Region != "" {
		b := img.Bounds()
		rx, ry, rw, rh, err := ParseRegion(spec.Region, b.Dx(), b.Dy())
		if err != nil {
			return nil, fmt.Errorf("invalid region %q: %w", spec.Region, err)
		}
		// `region: FULL` is the documented no-op alias for leaving region out; cropping
		// it anyway would allocate and copy a full-frame RGBA (8.3 MB at 1920x1080) to
		// produce a pixel-identical image.
		if !regionIsWhole(rx, ry, rw, rh, b) {
			img, _, _ = CropImage(img, rx, ry, rw, rh)
		}
	}

	base := ""
	if spec.Config != nil {
		base = spec.Config.OutputDir
	}
	path, err := ResolveOutputPath(spec.Output, base)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, fmt.Errorf("cannot create output directory: %w", err)
	}
	if err := capture.SavePNG(img, path); err != nil {
		return nil, fmt.Errorf("cannot write %s: %w", path, err)
	}

	b := img.Bounds()
	res := &ShotResult{Path: path, Width: b.Dx(), Height: b.Dy()}
	if st, err := os.Stat(path); err == nil {
		res.Bytes = int(st.Size())
	}
	if abs, err := filepath.Abs(path); err == nil {
		res.Path = abs
	}
	return res, nil
}

// defaultShotPattern names an automatic screenshot; it is dated because agents
// capture repeatedly and want each frame kept.
const defaultShotPattern = "shot_20060102_150405.png"

// InlineLimitBytes is the single answer to "how big may an inlined base64 image
// be". Every path that inlines a capture asks this — the `screenshot` step with
// `inline: true` (actions.go), POST /screenshot (api.go) and
// POST /automation/screenshot (api_automation.go) — so one configuration knob
// (api_max_inline_bytes) cannot mean three sizes, and no call site carries a
// second default constant. `explicit` is a per-request budget
// (max_inline_bytes): it may lower the configured cap, never raise it; 0 means
// "not named".
func InlineLimitBytes(cfg *config.Config, explicit int) int {
	limit := config.DefaultConfig().APIMaxInlineBytes
	if cfg != nil && cfg.APIMaxInlineBytes > 0 {
		limit = cfg.APIMaxInlineBytes
	}
	if explicit > 0 && explicit < limit {
		limit = explicit
	}
	return limit
}

// Base64OverCap reports whether a PNG of n bytes would inline past limit. The cap
// is documented as "cap of a base64 image returned inline"
// (ZEN_CAP_SERVER_API.md), and base64 is 4/3 the file bytes: measuring the FILE
// let a 6.3 MB PNG ship 8.4 MB of text under an "8 MiB" cap, which is how the
// step path and the endpoints disagreed about the same capture.
func Base64OverCap(n, limit int) bool {
	return base64.StdEncoding.EncodedLen(n) > limit
}

// ResolveOutputPath turns a caller-supplied output path into one that is safe to
// write.
//
//   - ""              → <base>/automations/shot_<timestamp>.png
//   - "name.png"      → <base>/name.png
//   - "/abs/name.png" → exactly that (an agent that names /tmp gets /tmp)
//   - anything whose Clean()ed form escapes <base> (a ".." walk) → error
//
// The last rule is what makes `{"action":"screenshot","output":"../../etc/x"}` a
// refused request instead of a write outside the output directory.
func ResolveOutputPath(out, base string) (string, error) {
	if base == "" {
		base = "."
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("cannot resolve output directory: %w", err)
	}

	if out == "" {
		return filepath.Join(absBase, "automations", time.Now().Format(defaultShotPattern)), nil
	}

	if filepath.IsAbs(out) {
		return filepath.Clean(out), nil
	}

	clean := filepath.Clean(filepath.Join(absBase, out))
	rel, err := filepath.Rel(absBase, clean)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("output path %q escapes the output directory %s", out, absBase)
	}
	return clean, nil
}
