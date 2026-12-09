package autodsl

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// lint_shipped_test.go is plan §11's fixture gate: the four committed
// automations/*.yaml are the lint's real-world corpus, so they must carry ZERO
// error diagnostics AND an exactly-asserted warning/info set. A new rule that
// fires on a working script therefore fails the build and gets argued about in
// review, instead of surprising the operator in the GUI (§9 row 9's
// TestShippedScriptsHaveNoErrors).

// shippedLintOptions is the acceptance configuration plan §9 row 9 names: the
// templates resolved, and the capture width AGENTS.md measures on the operator's
// mirror (372 px — the figure TestDocScaleMarginsAreReproducible re-measures the
// documented scale margins against).
func shippedLintOptions() LintOptions {
	return LintOptions{CaptureWidth: 372, ResolveImages: true}
}

// expectedShippedFindings is the exact WARNING/INFO set of the four committed
// automations/*.yaml (plan §11: "their warning set is asserted exactly, so a new
// rule that fires on real work is a decision made in review"). Keyed by file
// name; each entry is "code@Ref" — the message is printed by the test so a
// change is legible, but the ASSERTION is on code+row, which is what a new rule
// changes.
var expectedShippedFindings = map[string][]string{
	// The 682 px reference against the 372 px mirror is x0.545, the crop
	// renders 61 px, the template exists, `region: TR` is a shorthand, and
	// both forever loops contain a 15 s wait: nothing to say.
	"Auto_Save_Shopee.yaml":        nil,
	"Auto_Slide_Daily_Shopee.yaml": nil,
	"Example_Reward_Clicker.yaml":  nil,
	// The one honest finding: an if_found that matches at 1:1 (no scale_ref).
	"Image_Clicker_Example.yaml": {"scale_no_ref@steps[2]"},
}

func TestShippedScriptsHaveNoErrors(t *testing.T) {
	dir := filepath.Join("..", "..", "automations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("the four committed scripts are this rule's fixtures: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	// The corpus is the four NAMED files, not "whatever is in the directory":
	// autopad's Ctrl+N writes an untitled.yaml into automations/ in one keystroke,
	// and a scratch script the operator is experimenting with must not decide
	// whether the build is green. Any other file present is still linted, but its
	// findings are logged rather than asserted (same reasoning as the root
	// package's TestShippedScriptsAreStillValidAfterTheFunctionWalk).
	corpus := make(map[string]bool, len(expectedShippedFindings))
	for name := range expectedShippedFindings {
		corpus[name] = true
		found := false
		for _, f := range files {
			if f == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("corpus script %s is missing from %s (found %v)", name, dir, files)
		}
	}
	for _, f := range files {
		if !corpus[f] {
			t.Logf("%s: present but not part of the corpus — linted, not asserted", f)
		}
	}

	seenFiles := map[string][]string{}
	for _, name := range files {
		path := filepath.Join(dir, name)
		src, err := ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, diags, err := Check(src, dir, shippedLintOptions())
		if err != nil {
			t.Fatalf("%s: Check: %v", name, err)
		}
		if errs := diags.Errors(); len(errs) > 0 {
			if !corpus[name] {
				t.Logf("%s: %d error diagnostic(s) outside the corpus:\n  %s", name, len(errs), joinDiags(errs))
			} else {
				t.Errorf("%s: ZERO errors is the contract; got:\n  %s", name, joinDiags(errs))
			}
		}
		var got []string
		for _, d := range append(diags.Warnings(), diags.Infos()...) {
			if d.Severity != SeverityWarning && d.Severity != SeverityInfo {
				continue
			}
			got = append(got, d.Code+"@"+d.Ref.String())
		}
		sort.Strings(got)
		seenFiles[name] = got
		t.Logf("%s: %d warning/info findings", name, len(got))
		for _, d := range append(diags.Warnings(), diags.Infos()...) {
			t.Logf("   %-8s %-22s %s | %s", d.Severity, d.Code, d.Path, d.Message)
		}
	}

	for name, want := range expectedShippedFindings {
		got := seenFiles[name]
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: the asserted finding set changed\n want %v\n  got %v\n(a new rule firing on a real script is a review decision, not a re-baseline: plan §11)", name, want, got)
		}
	}
}

func joinDiags(diags Diagnostics) string {
	var b strings.Builder
	for i, d := range diags {
		if i > 0 {
			b.WriteString("\n  ")
		}
		b.WriteString(d.String())
	}
	return b.String()
}
