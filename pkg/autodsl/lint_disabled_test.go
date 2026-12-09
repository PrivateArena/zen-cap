package autodsl

import (
	"testing"
)

// lint_disabled_test.go holds the two rules plan step 11 made live: §5-D4
// added Step.Enabled and pkg/automation/engine.go's executeStepWithControl
// honours it, so stepDisabled (lint.go) is no longer inert and these tests
// dropped their t.Skip("step 11") with the field.

func TestGotoIntoDisabledWarns(t *testing.T) {
	// The shape the rule is written for:
	//
	//   - label: retry            # enabled: false
	//   - action: goto
	//     target: retry
	//
	// The engine jumps to the label and resumes at the NEXT step, recording the
	// visit as a success (§5-D4's accepted consequence, plan F14).
	s := scriptOf(
		Step{Action: "log", Label: "retry", Message: "a"},
		Step{Action: "goto", Target: "retry"},
	)
	disabled := false
	s.Steps[0].Enabled = &disabled
	hits := fireOf(Lint(s, "", LintOptions{}), CodeGotoIntoDisabled)
	if len(hits) != 1 || hits[0].Severity != SeverityWarning {
		t.Fatalf("want one goto_into_disabled warning: %v", hits)
	}
}

func TestDisabledStepIsInfo(t *testing.T) {
	s := scriptOf(Step{Action: "wait", Duration: "1s"})
	off := false
	s.Steps[0].Enabled = &off
	hits := fireOf(Lint(s, "", LintOptions{}), CodeDisabledStep)
	if len(hits) != 1 || hits[0].Severity != SeverityInfo {
		t.Fatalf("want one disabled_step info: %v", hits)
	}
}

// TestStep11CodesLeftPendingCodes is the one assertion step 11 owes
// TestDiagnosticCodesAreUsed: the two codes are now REAL (in allCodes, out of
// pendingCodes), which is exactly the gate that test's pending loop enforces —
// asserted here directly so the move itself, not only its consequence, bites.
// The emission half ("declared ⇒ emitted") is covered because the corpus in
// diag_test.go's lintCorpus now contains a disabled step and a goto into it.
func TestStep11CodesLeftPendingCodes(t *testing.T) {
	declared := map[string]bool{}
	for _, c := range allCodes {
		declared[c] = true
	}
	for _, code := range []string{CodeGotoIntoDisabled, CodeDisabledStep} {
		if !declared[code] {
			t.Errorf("%q is not in allCodes; it is live since step 11", code)
		}
		if why, pending := pendingCodes[code]; pending {
			t.Errorf("%q is still pending (%s); delete the entry, the field landed", code, why)
		}
	}
	if t.Failed() {
		return
	}
	// The gate itself, re-run in place: TestDiagnosticCodesAreUsed must be
	// green with the codes moved (a declared code nothing emits fails it).
	TestDiagnosticCodesAreUsed(t)
}

// ---------------------------------------------------------------- the shipped scripts
