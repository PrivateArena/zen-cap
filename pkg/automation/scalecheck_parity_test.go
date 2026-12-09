package automation

import (
	"strings"
	"testing"

	"autodsl"
)

// scalecheck_parity_test.go is plan §9's TestCheckScaleAgreesWithEngine: the
// lint's `scale_out_of_band` Error is only honest if "out" means exactly
// "(*ExecContext).templateScale returns a permanent error". The comparison is
// therefore made against the ENGINE'S FUNCTION, called with the engine's own
// ExecContext — not against a restatement of its arithmetic in this module
// (which is the failure mode §5-D6 exists to prevent, and which a test in
// pkg/autodsl could not even write: autodsl must not import this package, and
// a module cannot test-import the module that depends on it).
//
// The table covers both directions of the implication for every branch of
// templateScale: the "match at 1:1" refusal to judge (scaleRef <= 0, no
// capture), the plausible band's edges, and both sides of it.

func TestCheckScaleAgreesWithEngine(t *testing.T) {
	type pair struct {
		scaleRef int
		captureW int
		note     string
	}
	cases := []pair{
		{0, 372, "no scale_ref: the engine's 1:1 branch"},
		{-1, 372, "a negative scale_ref is the same branch"},
		{682, 0, "no capture yet: the engine's other 1:1 branch"},
		{682, -5, "a negative capture width cannot be judged either"},
		{682, 372, "the documented calibration (x0.545)"},
		{372, 372, "1:1"},
		{1000, 400, "exactly the floor (0.40)"},
		{1000, 399, "just under the floor"},
		{100, 250, "exactly the ceiling (2.50)"},
		{100, 251, "just over the ceiling"},
		{68, 1080, "AGENTS.md's typo: x15.9"},
		{1000, 100, "x0.10: out of both bands"},
		{1000, 300, "x0.30: out of the step band, inside the matcher's"},
		{400, 1600, "x4.00: out of the step band, at the matcher's ceiling"},
		{4000, 372, "a template cut from a 4000 px frame"},
	}
	for _, tc := range cases {
		name := tc.note
		t.Run(name, func(t *testing.T) {
			ctx := &ExecContext{captureW: tc.captureW}
			factor, err := ctx.templateScale(tc.scaleRef)
			permanent := err != nil && isPermanentMatch(err)
			if err != nil && !permanent {
				t.Fatalf("templateScale returned a non-permanent error %v; this test's ⇔ is about the permanent ones", err)
			}
			v := autodsl.CheckScale(tc.scaleRef, 0, tc.captureW)
			switch {
			case permanent && v.Band != "out":
				t.Errorf("the engine FAILS the step (factor %v: %v) but CheckScale says Band=%q", factor, err, v.Band)
			case !permanent && v.Band == "out":
				t.Errorf("the engine ACCEPTS scale_ref=%d against a %d px capture (factor %v) but CheckScale says it is out: %s",
					tc.scaleRef, tc.captureW, factor, v.Reason)
			case err == nil && v.Band == "unknown" && factor != 1:
				t.Errorf("the 1:1 branch returned %v", factor)
			}
			// The factor the lint prints is the factor the engine computed, to
			// the digit the engine prints (x%.3f).
			if err == nil && v.Band != "unknown" {
				if diff := factor - v.Factor; diff > 1e-12 || diff < -1e-12 {
					t.Errorf("engine factor %v, CheckScale %v", factor, v.Factor)
				}
			}
			// And the engine still words the refusal the way the lint copies
			// it; TestTemplateScaleMessageIsWhatTheLintQuotes is the pair.
			if permanent && !strings.Contains(err.Error(), "outside 0.40..2.50") {
				t.Fatalf("the engine's message no longer words the band as the lint copies it: %q", err)
			}
		})
	}
}

// TestTemplateScaleMessageIsWhatTheLintQuotes pins the half of the parity the
// test above depends on: the lint's scale_out_of_band message quotes the
// engine's own numbers, so if the engine's wording ever carries information
// the lint drops, the reviewer sees it here.
func TestTemplateScaleMessageIsWhatTheLintQuotes(t *testing.T) {
	ctx := &ExecContext{captureW: 1080}
	_, err := ctx.templateScale(68)
	if err == nil {
		t.Fatal("68 against 1080 must fail")
	}
	// The lint's message for the same inputs:
	s := Script{Name: "x", Steps: []Step{{Action: "find_image", Image: "t.png", ScaleRef: 68}}}
	diags := autodsl.Lint(s, "", autodsl.LintOptions{CaptureWidth: 1080})
	var msg string
	for _, d := range diags {
		if d.Code == "scale_out_of_band" {
			msg = d.Message
		}
	}
	if msg == "" {
		t.Fatalf("the lint said nothing about the case the engine refuses: %v", diags)
	}
	for _, frag := range []string{"scale_ref 68", "1080 px capture", "x15.882", "outside 0.40..2.50"} {
		if !strings.Contains(msg, frag) {
			t.Errorf("the lint's message %q drops %q, which the engine's %q states", msg, frag, err.Error())
		}
	}
}
