package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// template_test.go — plan step 14's template row: containment BEFORE any
// read (F19), the size bound before the allocation (F8), and the AGENTS.md
// scale numbers re-measured through the card the inspector will show.

func TestTemplateOutsideDirIsNotRead(t *testing.T) {
	base := t.TempDir()
	// A real PNG one level UP: if the containment check were done after the
	// read, W/H would come back and the escape would be invisible.
	outside := filepath.Join(base, "..")
	outsidePNG := filepath.Join(outside, "escape.png")
	data, err := os.ReadFile(filepath.Join(repoRootFromTest(t), "automations", "templates", "save_december_crop.png"))
	if err != nil {
		t.Skipf("shipped crop unreadable: %v", err)
	}
	if err := os.WriteFile(outsidePNG, data, 0644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outsidePNG)

	for _, ref := range []string{"../escape.png", "../../etc/escape.png", outsidePNG} {
		info := InspectTemplate(base, ref)
		if !info.Outside {
			t.Fatalf("InspectTemplate(%q) did not report Outside: %+v", ref, info)
		}
		if info.W != 0 || info.H != 0 {
			t.Fatalf("InspectTemplate(%q) READ the escaped file: %+v", ref, info)
		}
		if info.Err == nil || !strings.Contains(info.Err.Error(), "outside") {
			t.Fatalf("no containment error for %q: %v", ref, info.Err)
		}
	}
	// Inside, but missing: reported Missing, not Outside.
	info := InspectTemplate(base, "templates/nope.png")
	if info.Outside || !info.Missing || info.Rel != "templates/nope.png" {
		t.Fatalf("missing file: %+v", info)
	}
	// An ABSOLUTE path that lands inside the dir is fine (containment is a
	// property of where the path points, not of how it was spelled).
	write(t, filepath.Join(base, "in.png"), "not really a png")
	info = InspectTemplate(base, filepath.Join(base, "in.png"))
	if info.Outside {
		t.Fatalf("absolute in-dir path called outside: %+v", info)
	}
	if info.Err == nil || !strings.Contains(info.Err.Error(), "png") {
		t.Fatalf("a non-png must say so: %v", info.Err)
	}
}

func TestTemplateOversizedIsRefused(t *testing.T) {
	base := t.TempDir()
	p := filepath.Join(base, "huge.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	// SPARSE: the size is declared, the bytes are never written — the point
	// of the bound is that the refusal happens on Stat, before any read or
	// allocation (AGENTS.md's 45 GB lesson).
	if err := f.Truncate(int64(maxTemplateBytes) + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	info := InspectTemplate(base, "huge.png")
	if info.Err == nil || !strings.Contains(info.Err.Error(), "bound") {
		t.Fatalf("oversized template not refused by size: %+v", info)
	}
	if info.W != 0 || info.Outside || info.Missing {
		t.Fatalf("oversized reported as something else: %+v", info)
	}
}

// TestScaleCardMatchesTheDocumentedNumbers re-measures AGENTS.md's figures on
// the committed crop: save_december_crop.png is 112×20; with scale_ref 682
// against a 372-px capture the factor is 372/682 ≈ 0.545 and the matcher
// searches a 61-px resample, band ok. And the plan's F15 case: scale_ref 68
// on the same 372 capture is ×5.47 — OUT of the 0.4–2.5 step band.
func TestScaleCardMatchesTheDocumentedNumbers(t *testing.T) {
	root := repoRootFromTest(t)
	autoDir := filepath.Join(root, "automations")
	info := InspectTemplate(autoDir, "templates/save_december_crop.png")
	if info.Err != nil || info.W != 112 || info.H != 20 {
		t.Fatalf("the shipped crop reads as %+v; AGENTS.md says 112x20", info)
	}

	v := ScaleCard(info, 682, 372)
	if v.Band != "ok" {
		t.Fatalf("682/372 band = %q (%s), want ok", v.Band, v.Reason)
	}
	if got := v.Factor; got < 0.544 || got > 0.546 {
		t.Fatalf("factor = %.4f, want ≈0.545", got)
	}
	if v.RenderedW != 61 {
		t.Fatalf("rendered width = %d, want 61", v.RenderedW)
	}

	// F15: scale_ref 68 against a 372 capture — the engine's templateScale
	// would fail the step permanently.
	v = ScaleCard(info, 68, 372)
	if v.Band != "out" {
		t.Fatalf("68/372 band = %q, want out", v.Band)
	}
	// A template wider than the capture is refused by the FIT rule even
	// though the factor is in band (CheckScale's documented extra).
	big := TemplateInfo{W: 400, H: 10} // 400 px crop against a 372 capture
	if v := ScaleCard(big, 372, 372); v.Band != "out" || !strings.Contains(v.Reason, "FIT") {
		t.Fatalf("400-px template in a 372 capture: %+v", v)
	}
	// Unknown capture width is "unknown", never a green light (the engine
	// matches at 1:1 until it has a frame).
	if v := ScaleCard(info, 682, 0); v.Band != "unknown" {
		t.Fatalf("no capture width: band = %q, want unknown", v.Band)
	}
}
