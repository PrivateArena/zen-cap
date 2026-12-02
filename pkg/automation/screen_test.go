package automation

import (
	"bytes"
	"encoding/base64"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zen-cap/pkg/config"
)

// --- ResolveOutputPath ----------------------------------------------------

func TestResolveOutputPath(t *testing.T) {
	base := t.TempDir()

	got, err := ResolveOutputPath("", base)
	if err != nil {
		t.Fatalf("empty output: %v", err)
	}
	if !strings.HasPrefix(got, filepath.Join(base, "automations", "shot_")) || !strings.HasSuffix(got, ".png") {
		t.Errorf("default name = %q, want a dated file under %s/automations", got, base)
	}
	// The default name must not collide when two captures land in the same second,
	// which is routine for an agent loop.
	if second := time.Now().Format("20060102_150405"); !strings.Contains(got, second) {
		t.Logf("note: default name %q is not obviously timestamped", got)
	}

	joined, err := ResolveOutputPath("a.png", base)
	if err != nil || joined != filepath.Join(base, "a.png") {
		t.Errorf("relative path = %q (err %v), want it under the output dir", joined, err)
	}

	abs := filepath.Join(t.TempDir(), "elsewhere.png")
	asGiven, err := ResolveOutputPath(abs, base)
	if err != nil || asGiven != abs {
		t.Errorf("absolute path = %q (err %v), want it used verbatim", asGiven, err)
	}

	for _, escape := range []string{"../../etc/passwd", "../outside.png", "a/../../b.png"} {
		if out, err := ResolveOutputPath(escape, base); err == nil {
			t.Errorf("%q was accepted as %q: a relative path must not escape the output dir", escape, out)
		}
	}

	// Nested but contained relative paths are fine — that is how sub-shots are named.
	nested, err := ResolveOutputPath("runs/1.png", base)
	if err != nil || nested != filepath.Join(base, "runs", "1.png") {
		t.Errorf("nested relative path = %q (err %v)", nested, err)
	}
}

// --- CaptureTo ------------------------------------------------------------

func TestCaptureToWritesAndCrops(t *testing.T) {
	dir := t.TempDir()
	mt := newMockTarget(gradientImage(100, 100))
	cfg := &config.Config{OutputDir: dir}

	res, err := CaptureTo(mt, ShotSpec{Output: "full.png", Config: cfg})
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if res.Width != 100 || res.Height != 100 {
		t.Errorf("full capture is %dx%d, want 100x100", res.Width, res.Height)
	}
	if !filepath.IsAbs(res.Path) {
		t.Errorf("path %q should be absolute", res.Path)
	}

	// A region addresses the captured area, which for a window target is the
	// client rectangle: 10,10,20,20 must yield a 20x20 image.
	cropped, err := CaptureTo(mt, ShotSpec{Output: "crop.png", Region: "10,10,20,20", Config: cfg})
	if err != nil {
		t.Fatalf("crop: %v", err)
	}
	if cropped.Width != 20 || cropped.Height != 20 {
		t.Fatalf("crop is %dx%d, want 20x20", cropped.Width, cropped.Height)
	}
	f, err := os.Open(cropped.Path)
	if err != nil {
		t.Fatalf("open crop: %v", err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode crop: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 20 || b.Dy() != 20 {
		t.Errorf("PNG on disk is %dx%d, want 20x20", b.Dx(), b.Dy())
	}
	// The crop must actually be the requested window of pixels, not a resized copy.
	if !sameColor(img.At(0, 0), mt.screenshotImg.At(10, 10)) {
		t.Error("the crop did not start at (10,10)")
	}

	if _, err := CaptureTo(mt, ShotSpec{Output: "x.png", Region: "nonsense", Config: cfg}); err == nil {
		t.Error("an unparsable region must fail the step, not silently capture everything")
	}

	// `region: FULL` is documented as the no-op alias for leaving region out; the
	// step must produce exactly the frame, not a resized or shifted copy of it.
	full, err := CaptureTo(mt, ShotSpec{Output: "full-alias.png", Region: "FULL", Config: cfg})
	if err != nil {
		t.Fatalf("region FULL: %v", err)
	}
	if full.Width != 100 || full.Height != 100 {
		t.Errorf("region FULL is %dx%d, want the whole 100x100", full.Width, full.Height)
	}
	pinned, err := os.ReadFile(full.Path)
	if err != nil {
		t.Fatal(err)
	}
	plainBytes, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pinned, plainBytes) {
		t.Error("region FULL wrote a different image than omitting region")
	}

	// A box with no intersection with the capture is a script error, not a sliver.
	if _, err := CaptureTo(mt, ShotSpec{Output: "far.png", Region: "5000,0,50,50", Config: cfg}); err == nil {
		t.Error("an off-capture region must fail the step")
	}

	if _, err := CaptureTo(mt, ShotSpec{Output: "../../escape.png", Config: cfg}); err == nil {
		t.Error("a path escaping the output dir must be refused")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.png")); err == nil {
		t.Error("the refused path was written anyway")
	}

	failing := newMockTarget(nil)
	failing.screenshotErr = os.ErrClosed
	if _, err := CaptureTo(failing, ShotSpec{Config: cfg}); err == nil {
		t.Error("a capture failure must surface")
	}
}

func sameColor(a, b color.Color) bool {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	return ar == br && ag == bg && ab == bb
}

func TestInlineShotHonoursTheCap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shot.png")
	// Real content, so a right-length-but-wrong-bytes payload cannot pass:
	// a pattern that bytes.Equal will catch if the encoding ever mangles it.
	content := make([]byte, 4096)
	for i := range content {
		content[i] = byte(i*7 + i/4096)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.APIMaxInlineBytes = 1 << 20

	res := &ShotResult{Path: path, Bytes: len(content)}
	inlineShot(res, cfg)
	if res.Encoding != "base64" || res.Base64 == "" || res.Truncated {
		t.Fatalf("not inlined: %+v", res)
	}
	// Round-trip against the file: DecodedLen alone validates nothing, any
	// right-length payload passed the old assertion.
	got, err := base64.StdEncoding.DecodeString(res.Base64)
	if err != nil {
		t.Fatalf("the base64 the step serves does not decode: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("round-tripped payload differs from the file (%d vs %d bytes)", len(got), len(content))
	}

	// The cap is documented as the cap of the *base64* image (ZEN_CAP_SERVER_API.md),
	// and base64 is 4/3 the file size: a 4096-byte PNG encodes to 5464 characters,
	// so a 4200-byte cap must truncate even though the file itself is smaller.
	cfg.APIMaxInlineBytes = 4200
	res = &ShotResult{Path: path, Bytes: len(content)}
	inlineShot(res, cfg)
	if !res.Truncated || res.Base64 != "" {
		t.Errorf("cap ignored: truncated=%v base64=%d bytes; the cap must be measured on the base64 text (5464 > 4200)",
			res.Truncated, len(res.Base64))
	}

	// Over the cap the file is still the answer; the step must not turn this into a
	// failure the script has to handle.
	cfg.APIMaxInlineBytes = 100
	res = &ShotResult{Path: path, Bytes: len(content)}
	inlineShot(res, cfg)
	if !res.Truncated || res.Base64 != "" {
		t.Errorf("cap ignored: truncated=%v base64=%d bytes", res.Truncated, len(res.Base64))
	}

	// A file that vanished between writing and reading is not an error either.
	res = &ShotResult{Path: filepath.Join(dir, "gone.png")}
	inlineShot(res, cfg)
	if res.Encoding != "" || res.Truncated {
		t.Errorf("missing file should leave the result alone: %+v", res)
	}

	// Nil config must not panic and must not invent a tighter cap: the fallback is
	// the api_max_inline_bytes DEFAULT (8 MiB), the same one every other caller gets.
	// A 2 MiB payload is inline-able under that default but was truncated by the
	// old hard-coded 1 MiB fallback.
	big := filepath.Join(dir, "big.png")
	if err := os.WriteFile(big, make([]byte, 2<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	bigRes := &ShotResult{Path: big, Bytes: 2 << 20}
	inlineShot(bigRes, nil)
	if bigRes.Truncated || bigRes.Encoding != "base64" {
		t.Errorf("nil config applied a different cap than the default: truncated=%v encoding=%q (a 2 MiB file must inline under the 8 MiB default)",
			bigRes.Truncated, bigRes.Encoding)
	}
	if _, derr := base64.StdEncoding.DecodeString(bigRes.Base64); derr != nil {
		t.Errorf("nil-config inline did not round-trip: %v", derr)
	}
}

// One cap rule for all three inlining paths: the config default is the only
// default (no second constant), an explicit request budget may lower it but never
// raise it, and the measurement is on the base64 text, not the PNG bytes.
func TestInlineLimitIsOneRule(t *testing.T) {
	if got, want := InlineLimitBytes(nil, 0), config.DefaultConfig().APIMaxInlineBytes; got != want {
		t.Errorf("nil-config default = %d, want the config default %d", got, want)
	}
	cfg := &config.Config{APIMaxInlineBytes: 1000}
	if got := InlineLimitBytes(cfg, 0); got != 1000 {
		t.Errorf("configured cap = %d, want 1000", got)
	}
	if got := InlineLimitBytes(cfg, 500); got != 500 {
		t.Errorf("explicit budget = %d, want it to lower the cap to 500", got)
	}
	if got := InlineLimitBytes(cfg, 2000); got != 1000 {
		t.Errorf("explicit budget = %d, want it capped at the configured 1000", got)
	}
	// 4096 PNG bytes are 5464 base64 characters: over a 4200 cap even though the
	// file is smaller than it (the old file-bytes comparison inlined it anyway).
	if !Base64OverCap(4096, 4200) {
		t.Error("5464 base64 chars must be over a 4200 cap")
	}
	if Base64OverCap(3000, 4200) {
		t.Error("4000 base64 chars are under a 4200 cap")
	}
}
