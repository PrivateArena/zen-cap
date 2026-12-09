package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
	"zen-cap/pkg/automation"

	"gopkg.in/yaml.v3"
)

// automation_list_functions_test.go is plan step 9's operator-visible proof.
//
// Step 9 extended autodsl.ValidateScript to walk Script.Functions, which is not
// a refactor of the listing: a script whose `functions:` body was broken used
// to read `valid: true` here and fail with "function not found"/"unknown
// action" only when the bot reached the `call`. Now the listing names it, from
// the same call the CLI and GET /automation/scripts share.
//
// The second half of the contract matters as much: none of the four committed
// scripts uses `functions:` at all, so the change must not move a single row of
// the real listing (measured, not assumed).

const brokenFunctionBody = `name: Broken Function
steps:
  - action: call
    target: worker
functions:
  worker:
    - action: log
      message: fine
    - action: definitely_not_an_action
`

const workingFunctionBody = `name: Working Function
steps:
  - action: call
    target: worker
functions:
  worker:
    - action: log
      message: fine
`

func TestAutomationListReportsABrokenFunctionBody(t *testing.T) {
	dir := t.TempDir()
	storedScript(t, dir, "broken_function.yaml", brokenFunctionBody)
	storedScript(t, dir, "working_function.yaml", workingFunctionBody)
	withAutomationDir(t, dir)

	out := runAutomationList(t, "-json")
	var payload struct {
		Scripts []autodsl.ScriptSummary `json:"scripts"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("automation-list -json did not print the scripts envelope: %v\n%s", err, out)
	}
	sums := payload.Scripts
	byName := map[string]autodsl.ScriptSummary{}
	for _, s := range sums {
		byName[s.Name] = s
	}
	bad, ok := byName["Broken Function"]
	if !ok {
		t.Fatalf("the broken script vanished from the listing: %s", out)
	}
	if bad.Valid {
		t.Errorf("valid must be false now that a function body is validated: %+v", bad)
	}
	want := "in fn:worker steps: step 1: unknown action: definitely_not_an_action (see GET /automation/actions)"
	if bad.Error != want {
		t.Errorf("error column =\n  %q\nwant\n  %q", bad.Error, want)
	}
	if good := byName["Working Function"]; !good.Valid {
		t.Errorf("a valid function body must not make a script invalid: %+v", good)
	}

	// The human table says the same thing (both are the same function; the
	// promise is that neither can be quieter than the other).
	table := runAutomationList(t)
	if !strings.Contains(table, "definitely_not_an_action") {
		t.Errorf("the table does not show the function problem:\n%s", table)
	}
	if !strings.Contains(table, "Broken Function") {
		t.Errorf("the row itself is missing:\n%s", table)
	}
	// -valid hides it, which is the operator's "what can I still run" question.
	if hidden := runAutomationList(t, "-valid"); strings.Contains(hidden, "Broken Function") {
		t.Errorf("-valid still lists a script the runner would refuse:\n%s", hidden)
	}
}

// TestShippedScriptsAreStillValidAfterTheFunctionWalk is the "nothing moved"
// half: the four committed automations have no `functions:` block, so extending
// the walk cannot change their verdict — and their step lists are unchanged,
// because the walk only ADDS findings rooted at a function.
func TestShippedScriptsAreStillValidAfterTheFunctionWalk(t *testing.T) {
	dir := filepath.Join(".", "automations") // the root package's own directory
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("no automations directory to check: %v", err)
	}
	sums, err := automation.ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	byFile := map[string]autodsl.ScriptSummary{}
	for _, sum := range sums {
		byFile[filepath.Base(sum.File)] = sum
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := autodsl.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var s automation.Script
		if err := yaml.Unmarshal(data, &s); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		if len(s.Functions) != 0 {
			t.Errorf("%s uses functions: (%d bodies) — the plan measured NONE, so the walk's blast radius is bigger than reported; re-check the golden's add-only claim",
				e.Name(), len(s.Functions))
		}
		if err := automation.ValidateScript(s); err != nil {
			t.Errorf("%s: the function walk broke a shipped script: %v", e.Name(), err)
		}
		if sum, ok := byFile[e.Name()]; ok && !sum.Valid {
			t.Errorf("%s: the listing calls a committed script invalid: %s", e.Name(), sum.Error)
		}
		n++
	}
	if n != 4 {
		t.Fatalf("expected the four committed scripts, checked %d", n)
	}
	t.Logf("checked %d committed scripts: no functions: block, ValidateScript nil, listing valid", n)
}
