package autodsl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestListStoredScriptsValidatesAnUnknownAction replaces
// TestListStoredScriptsWithoutValidatorIsNotValid, which existed only because the
// listing had to reach pkg/automation's ValidateScript through a seam
// (SetScriptValidator, deleted by plan step 8). There is no "unchecked" state any
// more: this module validates what it lists, so the test now asserts the real
// verdict — and the real WORDING, because `automation-list` and
// GET /automation/scripts print this string (the same text the pre-move code
// produced, pinned in pkg/automation/testdata/validation.legacy.golden.json).
func TestListStoredScriptsValidatesAnUnknownAction(t *testing.T) {
	dir := t.TempDir()
	body := "name: Unknown Action\nsteps:\n  - action: definitely_not_an_action\n"
	if err := os.WriteFile(filepath.Join(dir, "unknown.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatalf("ListStoredScripts: %v", err)
	}
	if len(sums) != 1 {
		t.Fatalf("got %d summaries, want 1", len(sums))
	}
	sum := sums[0]
	if sum.Valid {
		t.Errorf("Valid = true for a script with an unknown action: %+v", sum)
	}
	if want := `step 0: unknown action: definitely_not_an_action (see GET /automation/actions)`; sum.Error != want {
		t.Errorf("Error = %q, want the legacy wording %q", sum.Error, want)
	}
	// The steps/presence half of the answer is independent of validation.
	if sum.Steps != 1 {
		t.Errorf("Steps = %d, want 1", sum.Steps)
	}
}

// TestListStoredScriptsAcceptsAValidScript is the other side of the same promise:
// with nothing wrong, Valid is true and Error is empty — and a step that inherits
// the script's window selector is not called out for missing one.
func TestListStoredScriptsAcceptsAValidScript(t *testing.T) {
	dir := t.TempDir()
	body := "name: Fine\nwindow:\n  class: scrcpy\nsteps:\n  - action: wait_until\n    wait_for: window\n"
	if err := os.WriteFile(filepath.Join(dir, "fine.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatalf("ListStoredScripts: %v", err)
	}
	if len(sums) != 1 || !sums[0].Valid || sums[0].Error != "" {
		t.Fatalf("the inheriting script was not accepted: %+v", sums)
	}

	// A `target:` block out of bounds is refused by the listing too (it went
	// through the same seam before the move): the text is the "target: …" shape.
	bad := filepath.Join(dir, "bad_target.yaml")
	if err := os.WriteFile(bad, []byte("name: Bad Target\ntarget:\n  vfb_width: 99999\nsteps:\n  - action: log\n    message: hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sums, err = ListStoredScripts(dir)
	if err != nil {
		t.Fatalf("ListStoredScripts: %v", err)
	}
	for _, s := range sums {
		if s.Name != "Bad Target" {
			continue
		}
		if s.Valid || !strings.HasPrefix(s.Error, "target: vfb_width 99999 is outside ") {
			t.Errorf("the bounds violation is not the one the CLI printed before the move: %+v", s)
		}
	}
}
