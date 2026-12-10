package autodsl

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lint_test.go is plan §9 step 9's "one table test per code, each with an
// {{}} variant". Every case names the engine fact it is checking, so a rule
// that drifts from the engine — the §5-D6 failure this whole module exists to
// avoid — fails here rather than in the GUI.
//
// The dynamic spelling used throughout is `${…}`, because that is the syntax
// pkg/automation/eval.go's varRegex substitutes; isDynamicValue also treats
// `{{…}` as dynamic (plan §8 writes it that way), which the cases marked
// "brace form" pin.

// ---------- helpers

// sevNone is the "no diagnostic expected" marker in the tables below
// (Severity is a uint8, so -1 is not a value it can hold).
const sevNone = Severity(255)

// fireOf returns the diagnostics carrying code, so a table can assert both
// "it fired" and "at this severity".
func fireOf(diags Diagnostics, code string) []Diagnostic {
	var out []Diagnostic
	for _, d := range diags {
		if d.Code == code {
			out = append(out, d)
		}
	}
	return out
}

func scriptOf(steps ...Step) Script {
	return Script{Name: "t", Steps: steps}
}

// boolPtr is the two-state helper plan step 11 introduced: Step.Enabled is a
// *bool (nil = key absent), so a test that means "disabled" must say so.
func boolPtr(v bool) *bool { return &v }

// writePNG makes a w×h PNG under dir and returns its path. The lint reads only
// the header, so the pixels are anyone's guess.
func writePNG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 9, A: 255})
		}
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	return path
}

// imageDir makes a script directory holding templates/crop.png at natural size
// w×h, and returns the directory.
func imageDir(t *testing.T, w, h int) string {
	t.Helper()
	dir := t.TempDir()
	writePNG(t, dir, filepath.Join("templates", "crop.png"), w, h)
	return dir
}

func findImage(path string, scaleRef int) Step {
	return Step{Action: "find_image", Image: path, ScaleRef: scaleRef}
}

// ---------- dangling_goto

func TestLintDanglingGoto(t *testing.T) {
	// The AUTOMATION_API.md:921-945 nested example (plan F13's fixture): the
	// `goto success_done` inside if_found.steps names a label defined LATER in
	// the TOP-LEVEL list, and the `goto retry_start` inside `else` names one
	// defined EARLIER there. Both are legal — engine.go:101-118 searches the
	// current list, then propagates outwards — so neither may fire.
	docExample := Script{
		Name: "doc example",
		Steps: []Step{
			{Action: "log", Label: "retry_start", Message: "Attempting task..."},
			{Action: "if_found", Type: "image", Target: "success.png", WaitTimeout: "2s",
				Steps: []Step{{Action: "goto", Target: "success_done"}},
				Else: []Step{
					{Action: "var", Name: "retries", Value: "${retries} + 1"},
					{Action: "goto", Target: "retry_start", When: "${retries} < 3"},
				}},
			{Action: "notify", Label: "success_done", Title: "Success", Message: "Task completed successfully"},
		},
	}
	if diags := Lint(docExample, "", LintOptions{}); len(fireOf(diags, CodeDanglingGoto)) != 0 {
		t.Errorf("the AUTOMATION_API.md nested example must not fire dangling_goto (plan F13): %v", fireOf(diags, CodeDanglingGoto))
	}

	cases := []struct {
		name  string
		s     Script
		fires bool
	}{
		{"the documented nested example", docExample, false},
		{"label later in the same list", scriptOf(
			Step{Action: "goto", Target: "here"},
			Step{Action: "log", Label: "here", Message: "x"},
		), false},
		{"label in the enclosing loop", scriptOf(
			Step{Action: "log", Label: "outer", Message: "x"},
			Step{Action: "loop", Count: 2, Steps: []Step{{Action: "goto", Target: "outer"}}},
		), false},
		{"label two levels up", scriptOf(
			Step{Action: "log", Label: "top", Message: "x"},
			Step{Action: "loop", Count: 2, Steps: []Step{
				{Action: "if_found", Find: "image", Image: "a.png", Else: []Step{{Action: "goto", Target: "top"}}}}},
		), false},
		{"no such label anywhere", scriptOf(
			Step{Action: "goto", Target: "nowhere"},
		), true},
		{"label only in a SIBLING branch", scriptOf(
			Step{Action: "loop", Count: 2, Steps: []Step{{Action: "log", Label: "inside", Message: "x"}}},
			Step{Action: "loop", Count: 2, Steps: []Step{{Action: "goto", Target: "inside"}}},
		), true},
		{"empty target is missing_required's business", scriptOf(
			Step{Action: "goto"},
		), false},
		// F17: the engine substitutes ${…} into `target` (interp.go), so the
		// label the run jumps to is unknowable here.
		{"dynamic target does not fire", scriptOf(
			Step{Action: "goto", Target: "${next_label}"},
		), false},
		{"brace form does not fire either", scriptOf(
			Step{Action: "goto", Target: "{{next_label}}"},
		), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diags := Lint(tc.s, "", LintOptions{})
			hits := fireOf(diags, CodeDanglingGoto)
			if tc.fires {
				if len(hits) == 0 {
					t.Fatalf("expected dangling_goto; got %v", diags)
				}
				if hits[0].Severity != SeverityError {
					t.Errorf("a goto no list can answer is an engine failure: severity %s, want error", hits[0].Severity)
				}
				return
			}
			if len(hits) != 0 {
				t.Fatalf("false positive: %v", hits)
			}
		})
	}
}

// A function body is its own scope, but the engine PROPAGATES a GotoError out
// of it into the caller's list, so a label the function does not define is not
// necessarily dangling: Warning, never Error.
func TestLintDanglingGotoInFunctionIsWarning(t *testing.T) {
	s := Script{
		Name:  "fn",
		Steps: []Step{{Action: "call", Target: "worker"}},
		Functions: map[string][]Step{
			"worker": {{Action: "goto", Target: "top_label"}},
		},
	}
	hits := fireOf(Lint(s, "", LintOptions{}), CodeDanglingGoto)
	if len(hits) != 1 {
		t.Fatalf("want one dangling_goto in the function body, got %v", hits)
	}
	if hits[0].Severity != SeverityWarning {
		t.Errorf("severity %s, want warning: a goto out of a function body is answered by the CALLER's list", hits[0].Severity)
	}
	if !strings.Contains(hits[0].Hint, "CALLER") {
		t.Errorf("the hint must name the runtime fact: %q", hits[0].Hint)
	}
	if hits[0].Ref.String() != "fn:worker.steps[0]" {
		t.Errorf("Ref = %q, want fn:worker.steps[0]", hits[0].Ref.String())
	}
	// The same label defined inside the function: legal, silent.
	s.Functions["worker"] = []Step{
		{Action: "log", Label: "top_label", Message: "x"},
		{Action: "goto", Target: "top_label"},
	}
	if hits := fireOf(Lint(s, "", LintOptions{}), CodeDanglingGoto); len(hits) != 0 {
		t.Errorf("a label inside the function is reachable: %v", hits)
	}
}

// ---------- duplicate_label

func TestLintDuplicateLabel(t *testing.T) {
	cases := []struct {
		name  string
		s     Script
		fires bool
	}{
		{"two labels in one list", scriptOf(
			Step{Action: "log", Label: "dup", Message: "a"},
			Step{Action: "log", Label: "dup", Message: "b"},
		), true},
		{"same label in two different lists", scriptOf(
			Step{Action: "log", Label: "dup", Message: "a"},
			Step{Action: "loop", Count: 1, Steps: []Step{{Action: "log", Label: "dup", Message: "b"}}},
		), false},
		{"unlabelled steps are not duplicates", scriptOf(
			Step{Action: "log", Message: "a"},
			Step{Action: "log", Message: "b"},
		), false},
		// The engine compares label text LITERALLY (labels are not
		// interpolated), so two identical placeholders are the same label and
		// the second really is unreachable. Two DIFFERENT ones are not.
		{"two identical placeholders are still duplicates", scriptOf(
			Step{Action: "log", Label: "${name}", Message: "a"},
			Step{Action: "log", Label: "${name}", Message: "b"},
		), true},
		{"different placeholders are not", scriptOf(
			Step{Action: "log", Label: "{{name}}", Message: "a"},
			Step{Action: "log", Label: "{{other}}", Message: "b"},
		), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(tc.s, "", LintOptions{}), CodeDuplicateLabel)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v, got %v", tc.fires, hits)
			}
			if !tc.fires {
				return
			}
			if hits[0].Severity != SeverityWarning {
				t.Errorf("severity %s, want warning (the first label still works; the second is unreachable)", hits[0].Severity)
			}
			if hits[0].ListIndex != 1 {
				t.Errorf("the warning belongs on the SECOND step: ListIndex %d", hits[0].ListIndex)
			}
			if !strings.Contains(hits[0].Hint, "FIRST") {
				t.Errorf("hint should name the engine's first-match rule: %q", hits[0].Hint)
			}
		})
	}
}

// ---------- missing_image

func TestLintMissingImage(t *testing.T) {
	base := imageDir(t, 112, 20)
	cases := []struct {
		name  string
		steps []Step
		// sev is the severity expected when ResolveImages is on; -1 = nothing.
		onOff  Severity
		offSev Severity
	}{
		{"image present", []Step{findImage("templates/crop.png", 0)}, sevNone, sevNone},
		{"image absent", []Step{findImage("templates/nope.png", 0)}, SeverityError, sevNone},
		// The precedence the handlers actually implement (see imageBearing):
		{"if_found target is the path", []Step{{Action: "if_found", Type: "image", Target: "templates/nope.png"}}, SeverityError, sevNone},
		{"if_found image wins over target", []Step{{Action: "if_found", Find: "image", Image: "templates/crop.png", Target: "not_a_path_at_all"}}, sevNone, sevNone},
		{"if_found text target is not a path", []Step{{Action: "if_found", Type: "text", Target: "Claimable"}}, sevNone, sevNone},
		{"wait_until image target is the path", []Step{{Action: "wait_until", WaitFor: "image", Target: "templates/nope.png"}}, SeverityError, sevNone},
		{"wait_until text target is not a path", []Step{{Action: "wait_until", WaitFor: "text", Target: "Claimable"}}, sevNone, sevNone},
		// ocr/find_text take an OCR NEEDLE in text/target (actions.go:995,1064),
		// never a path: a value that looks nothing like a file is correct there.
		{"ocr target is a needle", []Step{{Action: "ocr", Target: "Claimable reward"}}, sevNone, sevNone},
		{"find_image ignores target", []Step{{Action: "find_image", Image: "templates/crop.png", Target: "nonsense"}}, sevNone, sevNone},
		// F17: the path is built at run time.
		// A placeholder path is not a missing file: F17 moves it to
		// unresolved_template (asserted in TestLintDynamicImageIsNotChecked).
		{"dynamic image", []Step{findImage("templates/${month}.png", 0)}, sevNone, sevNone},
		{"brace-form image", []Step{findImage("templates/{{month}}.png", 0)}, sevNone, sevNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, resolve := range []bool{true, false} {
				diags := Lint(scriptOf(tc.steps...), base, LintOptions{ResolveImages: resolve})
				hits := fireOf(diags, CodeMissingImage)
				want := tc.offSev
				if resolve {
					want = tc.onOff
				}
				if want == sevNone {
					if len(hits) != 0 {
						t.Errorf("ResolveImages=%v: unexpected missing_image: %v", resolve, hits)
					}
					continue
				}
				if len(hits) == 0 {
					t.Fatalf("ResolveImages=%v: expected missing_image (severity %s), got %v", resolve, want, diags)
				}
				if hits[0].Severity != want {
					t.Errorf("ResolveImages=%v: severity %s, want %s", resolve, hits[0].Severity, want)
				}
			}
		})
	}
}

// A dynamic image path yields unresolved_template, never a missing-file claim,
// and never a scale verdict either (there is no file to measure).
func TestLintDynamicImageIsNotChecked(t *testing.T) {
	base := imageDir(t, 112, 20)
	s := scriptOf(findImage("templates/${month}.png", 682))
	diags := Lint(s, base, LintOptions{ResolveImages: true, CaptureWidth: 372})
	if hits := fireOf(diags, CodeMissingImage); len(hits) != 0 {
		t.Errorf("a dynamic path must not be called missing: %v", hits)
	}
	hits := fireOf(diags, CodeUnresolvedTemplate)
	if len(hits) != 1 || hits[0].Field != "image" || hits[0].Severity != SeverityInfo {
		t.Fatalf("want one unresolved_template on image, got %v", diags)
	}
	if hits[0].Ref.String() != "steps[0]" {
		t.Errorf("Ref %q", hits[0].Ref.String())
	}
}

// A path outside the script directory is never statted (plan §10 F19) and is
// legal at run time (decodeTemplate takes an absolute path as written), so the
// answer is Info "not checked" — never Error, whatever ResolveImages says.
func TestLintMissingImageNeverStatsOutsideBaseDir(t *testing.T) {
	base := imageDir(t, 112, 20)
	elsewhere := filepath.Join(t.TempDir(), "real.png")
	writePNG(t, filepath.Dir(elsewhere), filepath.Base(elsewhere), 40, 10)
	for _, ref := range []string{"../../outside/real.png", "/tmp/definitely-not-here.png"} {
		diags := Lint(scriptOf(findImage(ref, 0)), base, LintOptions{ResolveImages: true})
		hits := fireOf(diags, CodeMissingImage)
		if len(hits) != 1 {
			t.Fatalf("%q: want one note, got %v", ref, hits)
		}
		if hits[0].Severity != SeverityInfo {
			t.Errorf("%q: severity %s, want info", ref, hits[0].Severity)
		}
		if !strings.Contains(hits[0].Message, "not checked") {
			t.Errorf("%q: message should say nothing was verified: %q", ref, hits[0].Message)
		}
	}
	// The escape is not resolved even when it names a file that EXISTS above
	// baseDir: the containment test runs before any filesystem call.
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatal(err)
	}
	diags := Lint(scriptOf(findImage("../../"+filepath.Base(elsewhere), 0)), base, LintOptions{ResolveImages: true})
	if hits := fireOf(diags, CodeMissingImage); len(hits) != 1 || hits[0].Severity != SeverityInfo {
		t.Errorf("an existing file outside baseDir must still be reported as unchecked: %v", hits)
	}
}

// ---------- the three scale chips

func TestLintScaleNoRef(t *testing.T) {
	base := imageDir(t, 112, 20)
	cases := []struct {
		name  string
		steps []Step
		fires bool
	}{
		{"find_image without scale_ref", []Step{findImage("templates/crop.png", 0)}, true},
		{"find_image with scale_ref", []Step{findImage("templates/crop.png", 682)}, false},
		{"if_found image without scale_ref", []Step{{Action: "if_found", Type: "image", Image: "templates/crop.png"}}, true},
		{"wait_until image without scale_ref", []Step{{Action: "wait_until", WaitFor: "image", Image: "templates/crop.png"}}, true},
		{"if_found text is not image-bearing", []Step{{Action: "if_found", Type: "text", Text: "templates/crop.png"}}, false},
		// The path does not have to be readable for the step to be missing a
		// reference: scale_no_ref is a fact about the step alone.
		{"unresolved path still reports the missing reference", []Step{findImage("templates/${m}.png", 0)}, true},
		{"absolute path outside the script dir still reports it", []Step{findImage("/tmp/whatever.png", 0)}, true},
		// auto_scale is the other way to survive an unknown crop size, so the 1:1
		// wording must not fire on it (the frame is searched at a ladder of sizes).
		{"find_image with auto_scale", []Step{{Action: "find_image", Image: "templates/crop.png", AutoScale: true}}, false},
		{"if_found image with auto_scale", []Step{{Action: "if_found", Type: "image", Image: "templates/crop.png", AutoScale: true}}, false},
		// A ${…} in scale_ref cannot decode (the field is an int), so the
		// decoded Script says "0" and the plain Lint path has no way to know
		// why: Check reports the cause (Check reports it as uninterpolable and
		// suppresses this chip — see TestCheckScaleRefPlaceholder).
		{"brace-form scale_ref on the plain path still reads as absent", []Step{findImage("templates/crop.png", 0)}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), base, LintOptions{ResolveImages: true}), CodeScaleNoRef)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if len(hits) > 0 && hits[0].Severity != SeverityInfo {
				t.Errorf("severity %s, want info", hits[0].Severity)
			}
		})
	}
	if hits := fireOf(Lint(scriptOf(findImage("templates/crop.png", 0)), base, LintOptions{}), CodeScaleNoRef); len(hits) == 0 ||
		!strings.Contains(hits[0].Hint, "frame") {
		t.Errorf("the hint must name the AGENTS.md rule (the crop's source frame width): %+v", hits)
	}
}

func TestLintScaleOutOfBand(t *testing.T) {
	base := imageDir(t, 112, 20)
	cases := []struct {
		name        string
		scaleRef    int
		capture     int
		fires       bool
		quoteFactor bool
	}{
		{"the shipped calibration (682 against 372)", 682, 372, false, false},
		{"a typo'd scale_ref: 68 against 1080", 68, 1080, true, true},
		{"a re-cut template far too big", 4000, 372, true, true},
		{"no capture width known", 68, 0, false, false},
		{"no scale_ref", 0, 372, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diags := Lint(scriptOf(findImage("templates/crop.png", tc.scaleRef)), base, LintOptions{CaptureWidth: tc.capture, ResolveImages: true})
			hits := fireOf(diags, CodeScaleOutOfBand)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if !tc.fires {
				return
			}
			if hits[0].Severity != SeverityError {
				t.Errorf("severity %s, want error (templateScale fails the step)", hits[0].Severity)
			}
			// The message must read like the engine's, because it is answering
			// the same question the run would have answered.
			if !strings.Contains(hits[0].Message, "scale_ref 68 against a 1080 px capture means resampling x15.882") && tc.scaleRef == 68 {
				t.Errorf("message does not quote the factor the way the engine does: %q", hits[0].Message)
			}
			if !strings.Contains(hits[0].Message, "outside 0.40..2.50") {
				t.Errorf("message must name the band: %q", hits[0].Message)
			}
		})
	}
}

func TestLintScaleTooSmall(t *testing.T) {
	base := imageDir(t, 20, 8) // a crop nobody should match at 372/682
	s := scriptOf(findImage("templates/crop.png", 682))
	diags := Lint(s, base, LintOptions{CaptureWidth: 372, ResolveImages: true})
	hits := fireOf(diags, CodeScaleTooSmall)
	if len(hits) != 1 {
		t.Fatalf("want scale_too_small for a 20 px crop rendered at x0.545: %v", diags)
	}
	if hits[0].Severity != SeverityInfo {
		t.Errorf("severity %s, want info (the engine has no such floor)", hits[0].Severity)
	}
	if !strings.Contains(hits[0].Hint, "heuristic") {
		t.Errorf("the hint must say this is not an engine rule: %q", hits[0].Hint)
	}
	// The real shipped crop renders 61 px and is fine.
	base2 := imageDir(t, 112, 20)
	if hits := fireOf(Lint(scriptOf(findImage("templates/crop.png", 682)), base2, LintOptions{CaptureWidth: 372, ResolveImages: true}), CodeScaleTooSmall); len(hits) != 0 {
		t.Errorf("the 112 px crop at x0.545 is 61 px, above the %d px floor: %v", MinTemplateWidth, hits)
	}
	// No capture width, no verdict; a dynamic path has no natural size either.
	if hits := fireOf(Lint(s, base, LintOptions{ResolveImages: true}), CodeScaleTooSmall); len(hits) != 0 {
		t.Errorf("without a capture width nothing is too small: %v", hits)
	}
	if hits := fireOf(Lint(scriptOf(findImage("templates/${m}.png", 682)), base, LintOptions{CaptureWidth: 372, ResolveImages: true}), CodeScaleTooSmall); len(hits) != 0 {
		t.Errorf("an unchecked dynamic path cannot be measured: %v", hits)
	}
}

// The fit rule: a template wider than the capture is refused by the matcher
// before it searches (finder.go:217), which is a permanent error.
func TestLintScaleDoesNotFitCapture(t *testing.T) {
	base := imageDir(t, 500, 40)
	// factor 372/400 = 0.93 is INSIDE the plausible band; the resampled 465 px
	// template is what the matcher refuses.
	diags := Lint(scriptOf(findImage("templates/crop.png", 400)), base, LintOptions{CaptureWidth: 372, ResolveImages: true})
	hits := fireOf(diags, CodeScaleOutOfBand)
	if len(hits) != 1 {
		t.Fatalf("a 500 px template against a 372 px capture at 1:1 cannot fit: %v", diags)
	}
	if !strings.Contains(hits[0].Hint, "fit") {
		t.Errorf("the hint should name the FIT rule as what bites, not the band: %q", hits[0].Hint)
	}
}

// ---------- bad_region

func TestLintBadRegion(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		fires bool
		msg   string
	}{
		{"shorthand", []Step{{Action: "find_image", Image: "x.png", Region: "TR"}}, false, ""},
		{"a box", []Step{{Action: "find_image", Image: "x.png", Region: "10,20,300,400"}}, false, ""},
		{"garbage", []Step{{Action: "find_image", Image: "x.png", Region: "top-left-ish"}}, true, "not a region"},
		{"three numbers", []Step{{Action: "find_image", Image: "x.png", Region: "10,20,300"}}, true, "not a region"},
		{"zero width", []Step{{Action: "find_image", Image: "x.png", Region: "0,0,0,100"}}, true, "non-positive extent"},
		{"negative height", []Step{{Action: "find_image", Image: "x.png", Region: "0,0,-5,-5"}}, true, "non-positive extent"},
		// A box that is off the capture is NOT the lint's business: it needs
		// the frame (plan §10 F18), and a partly-overlapping box is legal.
		{"off-capture box is not lintable", []Step{{Action: "find_image", Image: "x.png", Region: "99999,99999,10,10"}}, false, ""},
		{"if_pixel never reads region", []Step{{Action: "if_pixel", X: 1, Y: 2, Color: "#fff", Region: "nonsense"}}, false, ""},
		{"wait_until window never reads region", []Step{{Action: "wait_until", WaitFor: "window", Window: &WindowTarget{Class: "c"}, Region: "nonsense"}}, false, ""},
		{"wait_until pixel does read region", []Step{{Action: "wait_until", WaitFor: "pixel", X: 1, Y: 2, Color: "#fff", Region: "nonsense"}}, true, "not a region"},
		{"screenshot does read region", []Step{{Action: "screenshot", Output: "s.png", Region: "nonsense"}}, true, "not a region"},
		{"dynamic region", []Step{{Action: "find_image", Image: "x.png", Region: "${box}"}}, false, ""},
		{"brace-form region", []Step{{Action: "find_image", Image: "x.png", Region: "{{box}}"}}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), "", LintOptions{}), CodeBadRegion)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if !tc.fires {
				return
			}
			if hits[0].Severity != SeverityError {
				t.Errorf("the engine refuses a bad region on the first poll: severity %s", hits[0].Severity)
			}
			if !strings.Contains(hits[0].Message, tc.msg) {
				t.Errorf("message %q should mention %q", hits[0].Message, tc.msg)
			}
			if !strings.Contains(hits[0].Hint, "capture") && !strings.Contains(hits[0].Hint, "frame") {
				t.Errorf("the hint must state the runtime scope (F18): %q", hits[0].Hint)
			}
		})
	}
}

// TestBadRegionHintMentionsRuntimeScope is plan §10 F18's named test: the Hint
// must say what the lint did NOT check.
func TestBadRegionHintMentionsRuntimeScope(t *testing.T) {
	diags := Lint(scriptOf(Step{Action: "find_image", Image: "x.png", Region: "bad"}), "", LintOptions{})
	hits := fireOf(diags, CodeBadRegion)
	if len(hits) != 1 {
		t.Fatalf("no bad_region: %v", diags)
	}
	// The syntax case's hint sends the reader to the engine site; the extent
	// case's names the refusal. Either way the lint must not claim more than
	// syntax+extent, so check the documented scope on the rule's own text.
	if h := strings.ToLower(hits[0].Hint); !strings.Contains(h, "syntax") || !strings.Contains(h, "capture") {
		t.Errorf("hint should scope the rule to syntax/extent: %q", hits[0].Hint)
	}
	extent := fireOf(Lint(scriptOf(Step{Action: "find_image", Image: "x.png", Region: "0,0,0,10"}), "", LintOptions{}), CodeBadRegion)
	if len(extent) != 1 || !strings.Contains(extent[0].Message, "positive") {
		t.Fatalf("the extent case should say what is wrong in the engine's words: %+v", extent)
	}
}

// ---------- bad_duration

func TestLintBadDuration(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		fires bool
	}{
		// The three sites whose parse failure the ENGINE returns (lint.go's
		// strictDurationSites).
		{"wait without a unit", []Step{{Action: "wait", Duration: "100"}}, true},
		{"wait with a bad unit", []Step{{Action: "wait", Duration: "2sec"}}, true},
		{"click_gap without a unit", []Step{{Action: "click", X: 1, Y: 2, Clicks: 2, ClickGap: "50"}}, true},
		{"wait_until timeout without a unit", []Step{{Action: "wait_until", WaitFor: "window", Window: &WindowTarget{Class: "c"}, Timeout: "30"}}, true},
		// Values the engine accepts, so a rule that fired on them would be a lie.
		{"wait 0s", []Step{{Action: "wait", Duration: "0s"}}, false},
		{"wait empty means the default", []Step{{Action: "wait"}}, false},
		{"wait compound", []Step{{Action: "wait", Duration: "1h30m"}}, false},
		{"wait negative (Go parses it; the poller clamps)", []Step{{Action: "wait", Duration: "-1s"}}, false},
		{"wait microseconds", []Step{{Action: "wait", Duration: "500us"}}, false},
		// Everywhere else a bad duration silently keeps the default, and the
		// engine TOLERATES it: never fire (see the sites listed in lint.go).
		{"drag duration is swallowed", []Step{{Action: "drag", X: 1, Y: 2, X2: 3, Y2: 4, Duration: "100"}}, false},
		{"type delay is swallowed", []Step{{Action: "type", Text: "hi", Delay: "fast"}}, false},
		{"find_image timeout is swallowed", []Step{{Action: "find_image", Image: "x.png", Timeout: "100"}}, false},
		{"if_found wait_timeout is swallowed", []Step{{Action: "if_found", Find: "image", Image: "x.png", WaitTimeout: "soon"}}, false},
		// F17.
		{"dynamic wait duration", []Step{{Action: "wait", Duration: "${pause}"}}, false},
		{"brace-form wait duration", []Step{{Action: "wait", Duration: "{{pause}}"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), "", LintOptions{}), CodeBadDuration)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if tc.fires && hits[0].Severity != SeverityError {
				t.Errorf("severity %s, want error", hits[0].Severity)
			}
		})
	}
	// The dynamic case is not silence: the suppressed rule leaves a note.
	diags := Lint(scriptOf(Step{Action: "wait", Duration: "${pause}"}), "", LintOptions{})
	if hits := fireOf(diags, CodeUnresolvedTemplate); len(hits) != 1 || hits[0].Field != "duration" {
		t.Errorf("want unresolved_template on duration: %v", diags)
	}
}

// ---------- bad_coord

func TestLintBadCoord(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		fires bool
	}{
		{"number", []Step{{Action: "click", X: 10, Y: 20}}, false},
		{"quoted number is what getIntField reads", []Step{{Action: "click", X: "10", Y: 20}}, false},
		{"float string", []Step{{Action: "click", X: "10.9", Y: 20}}, false},
		{"placeholder", []Step{{Action: "click", X: "${px}", Y: 20}}, false},
		{"brace-form placeholder", []Step{{Action: "click", X: "{{px}}", Y: 20}}, false},
		{"text", []Step{{Action: "click", X: "left-of-the-button", Y: 20}}, true},
		{"bool", []Step{{Action: "click", X: true, Y: 20}}, true},
		{"list", []Step{{Action: "click", X: []interface{}{1, 2}, Y: 20}}, true},
		{"mapping", []Step{{Action: "click", X: map[string]interface{}{"a": 1}, Y: 20}}, true},
		// An action that never reads the field cannot fail on it (keys.go's
		// ignored_field is the honest finding).
		{"type ignores x", []Step{{Action: "type", Text: "hi", X: "nonsense"}}, false},
		{"wait_until image ignores x", []Step{{Action: "wait_until", WaitFor: "image", Image: "x.png", X: "nonsense"}}, false},
		{"wait_until pixel reads x", []Step{{Action: "wait_until", WaitFor: "pixel", X: "nonsense", Y: 1, Color: "#fff"}}, true},
		{"if_pixel reads x", []Step{{Action: "if_pixel", X: "nonsense", Y: 1, Color: "#fff"}}, true},
		{"drag reads x2/y2", []Step{{Action: "drag", X: 1, Y: 2, X2: "far", Y2: 4}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), "", LintOptions{}), CodeBadCoord)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if tc.fires && hits[0].Severity != SeverityError {
				t.Errorf("severity %s, want error", hits[0].Severity)
			}
		})
	}
}

// ---------- uninterpolable / unresolved_template

func TestLintUninterpolable(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		fires bool
		field string
	}{
		{"scale_ref is the canonical case", []Step{{Action: "find_image", Image: "x.png", ScaleRef: 0}}, false, "scale_ref"},
		{"button is never substituted", []Step{{Action: "click", X: 1, Y: 2, Button: "${b}"}}, true, "button"},
		{"wait_for is read before anything runs", []Step{{Action: "wait_until", WaitFor: "${what}", Image: "x.png"}}, true, "wait_for"},
		{"action itself", []Step{{Action: "${do_it}"}}, true, "action"},
		{"label", []Step{{Action: "log", Label: "${l}", Message: "m"}}, true, "label"},
		// The two fields the engine interpolates by ANOTHER route
		// (evaluateValue → Interpolate, eval.go): not in Interpolable(), and
		// still dynamic at run time.
		{"var value is interpolated by evaluateValue", []Step{{Action: "var", Name: "n", Value: "${a} + 1"}}, false, "value"},
		{"call args likewise", []Step{{Action: "call", Target: "f", Args: map[string]interface{}{"k": "${v}"}}}, false, "args"},
		// The interpolable fields must stay quiet.
		{"message is interpolable", []Step{{Action: "log", Message: "${x}"}}, false, "message"},
		{"region is interpolable", []Step{{Action: "find_image", Image: "x.png", Region: "${r}"}}, false, "region"},
		{"window.title is interpolable", []Step{{Action: "window", Mode: "activate", Window: &WindowTarget{Title: "${t}"}}}, false, "window.title"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), "", LintOptions{}), CodeUninterpolable)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if len(hits) == 0 {
				return
			}
			if hits[0].Severity != SeverityError {
				t.Errorf("severity %s, want error", hits[0].Severity)
			}
			if hits[0].Field != tc.field {
				t.Errorf("Field %q, want %q", hits[0].Field, tc.field)
			}
		})
	}
	// The scale_ref row above cannot fire on the DECODED Script (the int field
	// drops the string), so Check's node pass owns it: see
	// TestCheckScaleRefPlaceholder.
}

func TestLintUnresolvedTemplateOnlyWhereARuleLives(t *testing.T) {
	// A field with no value rule gets NO note: `message` is interpolable and
	// nothing checks it, so an Info there would be noise.
	diags := Lint(scriptOf(Step{Action: "log", Message: "${x}"}), "", LintOptions{})
	if hits := fireOf(diags, CodeUnresolvedTemplate); len(hits) != 0 {
		t.Errorf("no lint rule reads message: %v", hits)
	}
	// A field a rule DOES read, on an action that reads it, gets exactly one.
	diags = Lint(scriptOf(
		Step{Action: "find_image", Image: "${tpl}", Region: "${r}", Timeout: "${t}"},
	), "", LintOptions{ResolveImages: true, CaptureWidth: 372})
	for _, field := range []string{"image", "region"} {
		hits := fireOf(diags, CodeUnresolvedTemplate)
		n := 0
		for _, h := range hits {
			if h.Field == field {
				n++
			}
		}
		if n != 1 {
			t.Errorf("want exactly one unresolved_template for %s, got %d (%v)", field, n, hits)
		}
	}
	// timeout on find_image is a swallowed site: no rule, so no note.
	if hits := fireOf(diags, CodeUnresolvedTemplate); len(fireOf(hits, CodeUnresolvedTemplate)) != len(hits) {
		t.Fatal("internal: fireOf misuse")
	}
	for _, h := range fireOf(diags, CodeUnresolvedTemplate) {
		if h.Field == "timeout" {
			t.Errorf("find_image.timeout is not a strict site; nothing should be reported: %v", h)
		}
	}
}

// ---------- empty_branch

func TestLintEmptyBranch(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		fires bool
	}{
		{"loop with no steps", []Step{{Action: "loop", Count: 3}}, true},
		{"loop with steps", []Step{{Action: "loop", Count: 3, Steps: []Step{{Action: "wait", Duration: "1ms"}}}}, false},
		{"if_found with neither branch", []Step{{Action: "if_found", Find: "image", Image: "x.png"}}, true},
		{"if_found with only steps", []Step{{Action: "if_found", Find: "image", Image: "x.png", Steps: []Step{{Action: "log", Message: "m"}}}}, false},
		{"if_found with only else", []Step{{Action: "if_found", Find: "image", Image: "x.png", Else: []Step{{Action: "log", Message: "m"}}}}, false},
		{"if_pixel with neither", []Step{{Action: "if_pixel", X: 1, Y: 2, Color: "#fff"}}, true},
		{"if_window with neither", []Step{{Action: "if_window", Window: &WindowTarget{Class: "c"}}}, true},
		// `call` and `goto` have no branch lists of their own.
		{"call with no steps is not an empty branch", []Step{{Action: "call", Target: "f"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), "", LintOptions{}), CodeEmptyBranch)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if tc.fires && hits[0].Severity != SeverityWarning {
				t.Errorf("severity %s, want warning: an empty branch runs nothing, which is legal", hits[0].Severity)
			}
		})
	}
	// The dynamic case has no meaning for a branch list (a `${…}` where a list
	// belongs is a decode problem, reported as type_error by Decode), so there
	// is no `{{}}` variant here — the note lives in the doc comment above.
}

// With a node tree the two states are distinguishable, so an explicitly empty
// `else:` beside a real `steps:` is named as such (plan K7's BranchState).
func TestLintEmptyBranchUsesBranchStateWhenAvailable(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: if_found\n    find: image\n    image: x.png\n    steps:\n      - action: log\n        message: hit\n    else: []\n")
	_, diags, err := Check(src, "", LintOptions{})
	if err != nil {
		t.Fatal(err)
	}
	hits := fireOf(diags, CodeEmptyBranch)
	if len(hits) != 1 || !strings.Contains(hits[0].Message, "present but empty") {
		t.Fatalf("want the explicit-empty wording from BranchState, got %v", hits)
	}
	if hits[0].Field != "else" {
		t.Errorf("Field %q, want else", hits[0].Field)
	}
	if hits[0].Line == 0 {
		t.Errorf("a node-tree finding carries a line: %+v", hits[0])
	}
	// The same script through the plain Lint path cannot tell, and stays quiet.
	s := scriptOf(Step{Action: "if_found", Find: "image", Image: "x.png", Steps: []Step{{Action: "log", Message: "hit"}}})
	if hits := fireOf(Lint(s, "", LintOptions{}), CodeEmptyBranch); len(hits) != 0 {
		t.Errorf("absent and empty are indistinguishable without a tree: %v", hits)
	}
}

// ---------- no_terminator

func TestLintNoTerminator(t *testing.T) {
	cases := []struct {
		name  string
		steps []Step
		fires bool
	}{
		{"forever with no pacing", []Step{{Action: "loop", Forever: true, Steps: []Step{
			{Action: "click", X: 1, Y: 2}}}}, true},
		{"forever with a wait", []Step{{Action: "loop", Forever: true, Steps: []Step{
			{Action: "click", X: 1, Y: 2}, {Action: "wait", Duration: "15s"}}}}, false},
		{"forever with a nested wait", []Step{{Action: "loop", Forever: true, Steps: []Step{
			{Action: "if_found", Find: "image", Image: "x.png", Else: []Step{{Action: "wait", Duration: "1s"}}}}}}, false},
		{"forever with a wait_until", []Step{{Action: "loop", Forever: true, Steps: []Step{
			{Action: "wait_until", WaitFor: "window", Window: &WindowTarget{Class: "c"}}}}}, false},
		{"counted loop without pacing is fine (it ends)", []Step{{Action: "loop", Count: 3, Steps: []Step{
			{Action: "click", X: 1, Y: 2}}}}, false},
		{"a nested forever loop is not this rule's target", []Step{{Action: "loop", Count: 2, Steps: []Step{
			{Action: "loop", Forever: true, Steps: []Step{{Action: "click", X: 1, Y: 2}}}}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits := fireOf(Lint(scriptOf(tc.steps...), "", LintOptions{}), CodeNoTerminator)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if tc.fires && hits[0].Severity != SeverityWarning {
				t.Errorf("severity %s, want warning", hits[0].Severity)
			}
		})
	}
	hits := fireOf(Lint(scriptOf(Step{Action: "loop", Forever: true, Steps: []Step{{Action: "click", X: 1, Y: 2}}}), "", LintOptions{}), CodeNoTerminator)
	if len(hits) > 0 && !strings.Contains(hits[0].Hint, "--loop") {
		t.Errorf("the hint should cite the --loop pacing fact: %q", hits[0].Hint)
	}
}

// ---------- x11_only / target_type

func TestLintX11Only(t *testing.T) {
	win := &WindowTarget{Class: "scrcpy"}
	cases := []struct {
		name   string
		target string
		steps  []Step
		fires  bool
	}{
		{"window on adb", "adb", []Step{{Action: "window", Mode: "activate", Window: win}}, true},
		{"window_state on adb", "adb", []Step{{Action: "window_state", Window: win}}, true},
		{"if_window on vnc", "vnc", []Step{{Action: "if_window", Window: win, Steps: []Step{{Action: "log", Message: "m"}}}}, true},
		{"wait_until window on adb", "adb", []Step{{Action: "wait_until", WaitFor: "window", Window: win}}, true},
		{"wait_until window_gone on wda", "wda", []Step{{Action: "wait_until", WaitFor: "window_gone", Window: win}}, true},
		{"wait_until image on adb", "adb", []Step{{Action: "wait_until", WaitFor: "image", Image: "x.png"}}, false},
		{"window on x11", "x11", []Step{{Action: "window", Mode: "activate", Window: win}}, false},
		{"window on vfb (the engine unwraps its X display)", "vfb", []Step{{Action: "window", Mode: "activate", Window: win}}, false},
		{"window with no target block (defaults to x11)", "", []Step{{Action: "window", Mode: "activate", Window: win}}, false},
		{"window on the android alias (maps to adb)", "android", []Step{{Action: "window", Mode: "activate", Window: win}}, true},
		{"window on the local alias (maps to x11)", "local", []Step{{Action: "window", Mode: "activate", Window: win}}, false},
		{"an unknown type is target_type's finding, not this one", "banana", []Step{{Action: "window", Mode: "activate", Window: win}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := scriptOf(tc.steps...)
			if tc.target != "" {
				s.Target = &TargetConfig{Type: tc.target}
			}
			hits := fireOf(Lint(s, "", LintOptions{}), CodeX11Only)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("fires=%v got %v", tc.fires, hits)
			}
			if tc.fires {
				if hits[0].Severity != SeverityError {
					t.Errorf("the engine refuses the step outright: severity %s", hits[0].Severity)
				}
				if !strings.Contains(hits[0].Hint, "x11 or vfb backend") {
					t.Errorf("hint should quote the engine's refusal: %q", hits[0].Hint)
				}
			}
		})
	}
	// The dynamic spelling: wait_for is interpolable, so a ${…} condition is
	// unknowable — the rule must not guess, and uninterpolable owns the
	// non-interpolable half (target.type is never substituted).
	s := scriptOf(Step{Action: "wait_until", WaitFor: "${cond}", Window: &WindowTarget{Class: "c"}})
	s.Target = &TargetConfig{Type: "adb"}
	if hits := fireOf(Lint(s, "", LintOptions{}), CodeX11Only); len(hits) != 0 {
		t.Errorf("an unknown wait_for cannot be called window-only: %v", hits)
	}
	s2 := scriptOf(Step{Action: "log", Message: "m"})
	s2.Target = &TargetConfig{Type: "${backend}"}
	if hits := fireOf(Lint(s2, "", LintOptions{}), CodeUninterpolable); len(hits) != 1 {
		t.Errorf("target.type is never substituted; want uninterpolable: %v", Lint(s2, "", LintOptions{}))
	}
}

func TestLintTargetType(t *testing.T) {
	for _, tc := range []struct {
		typ   string
		fires bool
	}{
		{"x11", false}, {"vnc", false}, {"adb", false}, {"wda", false}, {"vfb", false},
		{"X11", false}, {" adb ", false}, {"", false},
		{"android", false}, {"ios", false}, {"scrcpy", false}, {"virtualdisplay", false}, {"local", false}, {"xvfb", false},
		{"banana", true}, {"x12", true}, {"andorid", true},
	} {
		t.Run("type:"+tc.typ, func(t *testing.T) {
			s := scriptOf(Step{Action: "log", Message: "m"})
			if tc.typ != "" {
				s.Target = &TargetConfig{Type: tc.typ}
			}
			hits := fireOf(Lint(s, "", LintOptions{}), CodeTargetType)
			if tc.fires != (len(hits) > 0) {
				t.Fatalf("type %q: fires=%v got %v", tc.typ, tc.fires, hits)
			}
			if tc.fires {
				if hits[0].Severity != SeverityError {
					t.Errorf("target.New cannot build it, so the run never starts: severity %s", hits[0].Severity)
				}
				for _, want := range TargetTypeNames() {
					if !strings.Contains(hits[0].Hint, want) {
						t.Errorf("the hint must name the canonical names (%q lacks %q)", hits[0].Hint, want)
					}
				}
			}
		})
	}
}

// ---------- Path labelling

func TestLintFileNameLabelsPaths(t *testing.T) {
	s := scriptOf(Step{Action: "loop", Count: 1})
	withName := Lint(s, "", LintOptions{FileName: "bot.yaml"})
	hits := fireOf(withName, CodeEmptyBranch)
	if len(hits) != 1 || hits[0].Path != "bot.yaml:steps[0].steps" {
		t.Fatalf("Path = %q, want bot.yaml:steps[0].steps", hits[0].Path)
	}
	if hits[0].Ref.String() != "steps[0]" {
		t.Errorf("Ref must stay addressable: %q", hits[0].Ref.String())
	}
	plain := Lint(s, "", LintOptions{})
	if hits := fireOf(plain, CodeEmptyBranch); len(hits) != 1 || hits[0].Path != "steps[0].steps" {
		t.Errorf("no FileName, no prefix: %q", hits[0].Path)
	}
}
