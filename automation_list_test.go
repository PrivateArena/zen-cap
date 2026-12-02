package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"zen-cap/pkg/automation"
)

// storedScript writes one YAML into dir and returns the path.
func storedScript(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// withAutomationDir points the CLI at a scratch config whose automation_dir is dir.
// config.LoadConfig tries `$PWD/config.json` second (after the binary directory, which
// a test binary never has a config in), so a chdir is enough to aim the listing.
func withAutomationDir(t *testing.T, dir string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	body, err := json.Marshal(map[string]string{"automation_dir": dir, "output_dir": tmp})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })
}

// runAutomationList is `zen-cap automation-list <args>` with its output captured.
func runAutomationList(t *testing.T, args ...string) string {
	t.Helper()
	var buf bytes.Buffer
	old := listOut
	listOut = &buf
	defer func() { listOut = old }()
	if err := handleAutomationList(args); err != nil {
		t.Fatalf("automation-list %v: %v", args, err)
	}
	return buf.String()
}

// listedNames reads the SCRIPT column back out of the table, one row per line. Reading
// columns matters: grepping the whole page for a name also matches the FILE column, which
// holds the temporary directory's path (and that path carries the test's own name).
func listedNames(t *testing.T, out string) []string {
	t.Helper()
	var names []string
	for _, line := range strings.Split(out, "\n") {
		// tabwriter pads every column by at least two spaces; a script name may hold a
		// single one, so two spaces is the column separator here.
		cols := columnSep.Split(line, -1)
		if len(cols) < 5 || cols[0] == "SCRIPT" || cols[0] == "" {
			continue
		}
		names = append(names, cols[0])
	}
	return names
}

var columnSep = regexp.MustCompile(`\s{2,}`)

// TestAutomationListShowsTheBrokenOnesByDefault pins the listing's purpose. The comment
// in scripts.go says a file that does not parse must still be listed because "an agent
// needs to learn about the one script it just broke" — and automation_list.go then
// filtered exactly those out unless -all was passed, so the default answer to "what is
// broken here?" was nothing at all.
func TestAutomationListShowsTheBrokenOnesByDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "automations")
	storedScript(t, dir, "Good.yaml", `
name: Good Script
steps:
  - action: wait
    duration: 1ms
`)
	storedScript(t, dir, "Broken.yaml", "steps: [ this is not a step\n")
	storedScript(t, dir, "Empty.yaml", "name: No Steps\n")
	withAutomationDir(t, dir)

	out := runAutomationList(t)
	got := strings.Join(listedNames(t, out), ",")
	if got != "Broken,Good Script,No Steps" {
		t.Errorf("the default listing showed %q, want every script including the ones that would not run:\n%s", got, out)
	}
	// A broken row says why, in its own column: the zero-step script is refused with
	// the loader's own words.
	if !strings.Contains(out, "has no steps") {
		t.Errorf("the empty script is listed without its error:\n%s", out)
	}

	// -valid is the opt-in filter, and it filters.
	if got := strings.Join(listedNames(t, runAutomationList(t, "-valid")), ","); got != "Good Script" {
		t.Errorf("-valid showed %q, want only the script that would run", got)
	}
	// -all keeps working for the wrappers that pass it (it is the default now).
	if got := strings.Join(listedNames(t, runAutomationList(t, "-all")), ","); got != "Broken,Good Script,No Steps" {
		t.Errorf("-all showed %q, want everything", got)
	}
}

// TestAutomationListJSONMatchesTheTable pins the second half of the same defect:
// `-json` ignored the selection entirely, so the machine-readable answer could contain
// scripts the table had hidden (and the other way round once the default flipped).
func TestAutomationListJSONMatchesTheTable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "automations")
	storedScript(t, dir, "Good.yaml", `
name: Good Script
steps:
  - action: wait
    duration: 1ms
`)
	storedScript(t, dir, "Broken.yaml", "steps: [ this is not a step\n")
	withAutomationDir(t, dir)

	names := func(t *testing.T, out string) []string {
		t.Helper()
		var doc struct {
			Scripts []struct {
				Name  string `json:"name"`
				Valid bool   `json:"valid"`
			} `json:"scripts"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("the -json output is not the documented shape: %v\n%s", err, out)
		}
		var got []string
		for _, s := range doc.Scripts {
			got = append(got, s.Name)
		}
		return got
	}

	all := names(t, runAutomationList(t, "-json"))
	if strings.Join(all, ",") != "Broken,Good Script" {
		t.Errorf("-json listed %v, want every script including the broken one", all)
	}
	only := names(t, runAutomationList(t, "-json", "-valid"))
	if strings.Join(only, ",") != "Good Script" {
		t.Errorf("-json -valid listed %v, want only the runnable one (the table's selection)", only)
	}
}

// TestAutomationListSaysWhenTheFilterAteEverything pins the count check that used to
// run *before* filtering: with only invalid scripts in the directory the command
// printed a bare header and nothing else, which reads as "the listing worked".
func TestAutomationListSaysWhenTheFilterAteEverything(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "automations")
	storedScript(t, dir, "Broken.yaml", "steps: [ this is not a step\n")
	withAutomationDir(t, dir)

	out := runAutomationList(t, "-valid")
	if strings.Contains(out, "SCRIPT") {
		t.Errorf("-valid over an all-invalid directory printed a table header and no rows:\n%s", out)
	}
	if !strings.Contains(out, "invalid") || !strings.Contains(out, "-valid") {
		t.Errorf("-valid over an all-invalid directory must say the filter ate everything:\n%s", out)
	}

	// And the honest answer when there is genuinely nothing there.
	empty := filepath.Join(t.TempDir(), "none")
	withAutomationDir(t, empty)
	if out := runAutomationList(t); !strings.Contains(out, "no automation scripts in") {
		t.Errorf("an empty directory must be named as empty:\n%s", out)
	}
}

// TestSelectScriptsIsTheOnlyFilter keeps the selection rule in one place honest: the
// table and -json both hand their rows to this function, so a future flag that only
// one of them consults fails here.
func TestSelectScriptsIsTheOnlyFilter(t *testing.T) {
	scripts := []automation.ScriptSummary{
		{Name: "Good", Valid: true},
		{Name: "Broken", Valid: false, Error: "yaml: nope"},
	}
	if got := selectScripts(scripts, false); len(got) != 2 {
		t.Errorf("the default selection dropped %d scripts; broken ones are shown now", 2-len(got))
	}
	got := selectScripts(scripts, true)
	if len(got) != 1 || got[0].Name != "Good" {
		t.Errorf("validOnly gave %+v, want just Good", got)
	}
}

// TestScriptListingPrintsUnknownMtime covers the row's time column: a file whose stat
// failed has a zero ModTime, and "53 years ago" is not an answer.
func TestScriptListingPrintsUnknownMtime(t *testing.T) {
	var buf bytes.Buffer
	scripts := []automation.ScriptSummary{{Name: "NoStat", Valid: true}}
	if err := writeScriptListing(&buf, "/tmp/dir", scripts, scripts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "unknown mtime") {
		t.Errorf("a zero ModTime printed as a duration:\n%s", buf.String())
	}
}
