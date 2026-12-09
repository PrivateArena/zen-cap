package autodsl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scalecheck_test.go pins CheckScale's arithmetic and the bounded header read.
// The PARITY against the engine's own templateScale is TestCheckScaleAgreesWithEngine
// in pkg/automation (the root module is the only place that can call it):
// this file checks the numbers, that one checks the agreement.

func TestCheckScaleBands(t *testing.T) {
	cases := []struct {
		name       string
		scaleRef   int
		naturalW   int
		captureW   int
		band       string
		factor     float64
		renderedW  int
		reasonPart string
	}{
		// The engine's "match at 1:1" branch, both ways in.
		{"no scale_ref", 0, 112, 372, "unknown", 1, 112, "1:1"},
		{"negative scale_ref", -5, 112, 372, "unknown", 1, 112, "1:1"},
		{"no capture width", 682, 112, 0, "unknown", 1, 112, "capture width is unknown"},
		{"neither", 0, 0, 0, "unknown", 1, 0, "1:1"},
		// The measured shipped case: 372/682 = 0.545, an 112 px crop → 61.
		{"the AGENTS.md calibration", 682, 112, 372, "ok", 372.0 / 682.0, 61, "inside"},
		// Band edges are inclusive on both sides (the engine's test is `<` min
		// or `>` max), so a factor of exactly 0.4 or 2.5 is accepted.
		{"at the floor", 1000, 100, 400, "ok", 0.4, 40, "inside"},
		{"just under the floor", 1000, 100, 399, "out", 0.399, 40, "outside the step band"},
		{"at the ceiling", 100, 100, 250, "ok", 2.5, 250, "inside"},
		{"just over the ceiling", 100, 100, 251, "out", 2.51, 251, "outside the step band"},
		// AGENTS.md's example of the failure this rule exists for.
		{"a typo'd scale_ref: 68 against 1080", 68, 112, 1080, "out", 1080.0 / 68.0, 1779, "outside the step band"},
		// A factor far enough out to break the OUTER band too (0.25..4.0): the
		// Reason must name which rule is talking (plan F15).
		{"outside both bands", 1000, 112, 100, "out", 0.1, 11, "finder.checkScale"},
		// The fit rule (finder.go:217): in-band factor, template too big.
		{"in band but cannot fit", 400, 500, 372, "out", 0.93, 465, "FIT rule"},
		{"unknown width means no fit verdict", 400, 0, 372, "ok", 0.93, 0, "inside"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := CheckScale(tc.scaleRef, tc.naturalW, tc.captureW)
			if v.Band != tc.band {
				t.Errorf("Band = %q, want %q (%s)", v.Band, tc.band, v.Reason)
			}
			if v.ScaleRef != tc.scaleRef || v.NaturalW != tc.naturalW || v.CaptureW != tc.captureW {
				t.Errorf("verdict does not echo its inputs: %+v", v)
			}
			if tc.band == "unknown" {
				if v.Factor != 1 {
					t.Errorf("the 1:1 branch's factor is %v, want 1", v.Factor)
				}
			} else if diff := v.Factor - tc.factor; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("Factor = %v, want %v", v.Factor, tc.factor)
			}
			if v.RenderedW != tc.renderedW {
				t.Errorf("RenderedW = %d, want %d", v.RenderedW, tc.renderedW)
			}
			if !strings.Contains(v.Reason, tc.reasonPart) {
				t.Errorf("Reason %q does not mention %q", v.Reason, tc.reasonPart)
			}
		})
	}
}

// The outer band is a SUPERSET of the plausible one (0.4..2.5 ⊂ 0.25..4.0), so
// it can only ever be a second fact on an already-out verdict. Pinned, because
// the plan's F15 depends on there being exactly one band that can make a step
// fail, and Reason is where the wider one shows up.
func TestCheckScaleOuterBandOnlyAddsToAnOutVerdict(t *testing.T) {
	for _, f := range []struct {
		scaleRef, captureW int
	}{{682, 372}, {1000, 400}, {100, 250}, {400, 1600}} {
		v := CheckScale(f.scaleRef, 0, f.captureW)
		if v.Band == "ok" && strings.Contains(v.Reason, "outer") {
			t.Errorf("an ok verdict should not be quoting the outer band: %+v", v)
		}
	}
	v := CheckScale(1000, 0, 100) // factor 0.1: out of both
	if !strings.Contains(v.Reason, "outer resample band") {
		t.Errorf("the outer band should be named when it is violated too: %q", v.Reason)
	}
	v = CheckScale(1000, 0, 300) // factor 0.3: out of the step band, inside the matcher's
	if strings.Contains(v.Reason, "outer resample band") {
		t.Errorf("0.3 is inside 0.25..4.0; the outer band must not be mentioned: %q", v.Reason)
	}
}

func TestTemplateNaturalSize(t *testing.T) {
	dir := t.TempDir()
	p := writePNG(t, dir, "crop.png", 112, 20)
	w, h, err := TemplateNaturalSize(p)
	if err != nil {
		t.Fatal(err)
	}
	if w != 112 || h != 20 {
		t.Errorf("got %dx%d, want 112x20", w, h)
	}

	// A file that is not a png: the honest answer is "cannot tell", naming the
	// path — never a panic and never a size.
	jpeg := filepath.Join(dir, "notpng.png")
	if err := os.WriteFile(jpeg, []byte("\x89PNG\r\n\x1a\n truncated header"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := TemplateNaturalSize(jpeg); err == nil || !strings.Contains(err.Error(), jpeg) {
		t.Errorf("a truncated header must error naming the path, got %v", err)
	}
	// A directory, and a missing file.
	if _, _, err := TemplateNaturalSize(dir); err == nil {
		t.Error("a directory is not a template")
	}
	if _, _, err := TemplateNaturalSize(filepath.Join(dir, "gone.png")); err == nil {
		t.Error("a missing template must error")
	}
	// A non-png image the registry would happily read: this reader claims only
	// what it can verify.
	gif := filepath.Join(dir, "x.gif")
	// A GIF header with a 4x2 logical screen descriptor.
	if err := os.WriteFile(gif, []byte("GIF89a\x04\x00\x02\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	// With only image/png registered, any other header is "unknown format";
	// either way the answer is an error that names the path, never a size.
	if _, _, err := TemplateNaturalSize(gif); err == nil || !strings.Contains(err.Error(), gif) {
		t.Errorf("a gif must be refused as a format this reader does not know, got %v", err)
	}
}

// TestTemplateNaturalSizeIsBounded is AGENTS.md's OOM precedent applied to the
// lint's own file read: a 512 MiB sparse file must not be slurped. The read is
// bounded by maxTemplateHeaderBytes, so a header-sized PNG in front of a huge
// tail still answers.
func TestTemplateNaturalSizeIsBounded(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.png")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	// A real 2x1 PNG header, then a sparse tail: os.Truncate costs no disk.
	head, err := os.ReadFile(filepath.Join(imageDir(t, 2, 1), "templates", "crop.png"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(head); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(512 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	w, h, err := TemplateNaturalSize(p)
	if err != nil {
		t.Fatalf("a valid header followed by garbage must still be readable: %v", err)
	}
	if w != 2 || h != 1 {
		t.Errorf("got %dx%d, want 2x1", w, h)
	}
	if fi, _ := os.Stat(p); fi == nil || fi.Size() <= maxTemplateHeaderBytes {
		t.Fatalf("the fixture is not bigger than the read bound: %v", fi)
	}
}

func TestWithinContainment(t *testing.T) {
	base := filepath.Join(t.TempDir(), "automations")
	if err := os.MkdirAll(filepath.Join(base, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		ref    string
		inside bool
	}{
		{"templates/crop.png", true},
		{"./templates/crop.png", true},
		{"templates/../templates/crop.png", true},
		{"../elsewhere.png", false},
		{"templates/../../elsewhere.png", false},
		{filepath.Join(filepath.Dir(base), "automationsx", "a.png"), false}, // a SIBLING with the prefix
		{"/abs/path.png", false},
	}
	for _, tc := range cases {
		_, inside := templateInDir(base, tc.ref)
		if inside != tc.inside {
			t.Errorf("templateInDir(%q) inside = %v, want %v", tc.ref, inside, tc.inside)
		}
	}
	// An absolute path INSIDE the script dir is inside.
	abs := filepath.Join(base, "templates", "crop.png")
	if got, inside := templateInDir(base, abs); !inside || got != abs {
		t.Errorf("absolute path inside baseDir: %q %v", got, inside)
	}
	// No baseDir at all: nothing can be checked.
	if _, inside := templateInDir("", "templates/crop.png"); inside {
		t.Error("an empty baseDir resolves nothing")
	}
}
