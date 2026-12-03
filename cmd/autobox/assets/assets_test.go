package assets

import (
	"image"
	"io"
	"strings"
	"testing"

	// headless-only: image/png for DecodeConfig; no X, no net/http (§1).
	_ "image/png"
)

// Row-40/row-30 manifest: the three re-imported PNGs, one synthetic sprite, and
// the three embedded example specs must all be present under their embedded
// names (a spec renamed or dropped fails here, not in a `-check` that cannot
// find its own scene).
func TestNamesContainsManifest(t *testing.T) {
	want := []string{
		"imgs/shopee_plate_372.png",
		"imgs/save_december_crop.png",
		"imgs/play_button.png",
		"imgs/grid_sprite.png",
		"specs/shopee_plate.yaml",
		"specs/two_buttons.yaml",
		"specs/mirror_560.yaml",
	}
	names := Names()
	got := map[string]bool{}
	for _, n := range names {
		got[n] = true
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("Names() missing %q; got %v", w, names)
		}
		if !Exists(w) {
			t.Errorf("Exists(%q) = false", w)
		}
	}
	// Directories are not names.
	if Exists("imgs") || Exists("specs") {
		t.Error("a directory must not Exists() as an asset")
	}
}

// decodeConfigSize opens an embedded asset and returns its header dimensions
// (header-only DecodeConfig — the same discipline as spec.ProbeAndDecode).
func decodeConfigSize(t *testing.T, name string) (w, h int) {
	t.Helper()
	rc, err := Open(name)
	if err != nil {
		t.Fatalf("Open(%q): %v", name, err)
	}
	defer rc.Close()
	cfg, _, err := image.DecodeConfig(rc)
	if err != nil {
		t.Fatalf("DecodeConfig(%q): %v", name, err)
	}
	return cfg.Width, cfg.Height
}

// The §4.1 "verified environment facts" dimensions, re-asserted on the
// EMBEDDED copies so a silent re-cut upstream fails here (row 41's promise).
func TestEmbeddedImageDimensions(t *testing.T) {
	if w, h := decodeConfigSize(t, "imgs/shopee_plate_372.png"); w != 372 || h != 767 {
		t.Errorf("shopee_plate_372.png = %dx%d, want 372x767", w, h)
	}
	if w, h := decodeConfigSize(t, "imgs/save_december_crop.png"); w != 112 || h != 20 {
		t.Errorf("save_december_crop.png = %dx%d, want 112x20", w, h)
	}
	if w, h := decodeConfigSize(t, "imgs/play_button.png"); w != 54 || h != 45 {
		t.Errorf("play_button.png = %dx%d, want 54x45", w, h)
	}
	if w, h := decodeConfigSize(t, "imgs/grid_sprite.png"); w != 64 || h != 64 {
		t.Errorf("grid_sprite.png = %dx%d, want 64x64 (synthetic)", w, h)
	}
}

func TestExistsNegativeAndSchemeMapping(t *testing.T) {
	if Exists("imgs/nope.png") {
		t.Error("Exists(imgs/nope.png) = true, want false")
	}
	// The autobox:// scheme maps onto the same name space (FM32: one name,
	// one truth; ResolveImage in row 8 builds on this).
	if !Exists("autobox://imgs/grid_sprite.png") {
		t.Error("autobox:// spelling must resolve like the bare name")
	}
	if _, err := Open("autobox://imgs/nope.png"); err == nil {
		t.Error("Open of a missing asset must error")
	}
}

// S1 substitute gate: the plan's "binary boots a board from /tmp with
// -spec autobox://specs/shopee_plate.yaml" needs rows 27-29 (cli/run/main),
// which are later phases. Until then this test proves the spec bytes are
// embedded and readable through the same Open() the future spec loader will
// use — no Skip, it runs in the ordinary headless test run.
func TestEmbeddedSpecIsReadableYAML(t *testing.T) {
	rc, err := Open("autobox://specs/shopee_plate.yaml")
	if err != nil {
		t.Fatalf("Open(spec): %v", err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read spec: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("embedded spec is empty")
	}
	for _, want := range []string{
		"shopee_plate_372.png",     // the autobox:// image reference
		"save_december_crop.png",   // the crop pin
		"scale_ref_w: 682",         // the ×0.545 declaration
		"class: Autobox",           // what zen-cap's window:{class:…} resolves
		"rect: [309, 175, 61, 11]", // the claim_btn zone in SOURCE px (measured)
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("embedded spec does not mention %q", want)
		}
	}
}
