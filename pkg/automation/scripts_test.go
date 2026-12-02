package automation

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// storedAutomation writes a file into an automations directory for these tests.
func storedAutomation(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const oneStepScript = `
name: %s
steps:
  - action: wait
    duration: 1ms
`

// TestListedNameIsAlwaysResolvable pins the listing's one promise: the name
// `ListStoredScripts` reports is the name `LoadScript` resolves. It used to break on a
// mixed-case extension — the summary lowercased the extension before trimming it (and
// TrimSuffix is case-sensitive, so "Stem.YAML" kept its extension), while
// Manager.loadScripts skipped the same file for a case-sensitive comparison. The
// listing then reported a name that could never be run (2026-12-02 review).
func TestListedNameIsAlwaysResolvable(t *testing.T) {
	dir := t.TempDir()
	storedAutomation(t, dir, "Mixed.YAML", strings.Replace(oneStepScript, "%s", "Mixed Case", 1))
	storedAutomation(t, dir, "Stem.YAML", "steps:\n  - action: wait\n    duration: 1ms\n")
	storedAutomation(t, dir, "plain.yml", strings.Replace(oneStepScript, "%s", "Plain Script", 1))

	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 3 {
		t.Fatalf("listed %d scripts, want 3 (a mixed-case extension is still a script): %+v", len(sums), sums)
	}
	want := []string{"Mixed Case", "Plain Script", "Stem"} // sorted by name
	for i, w := range want {
		if sums[i].Name != w {
			t.Errorf("name %d = %q, want %q (the stem must be trimmed with the file's real extension)", i, sums[i].Name, w)
		}
		if !sums[i].Valid {
			t.Errorf("%q listed as not runnable: %v", sums[i].Name, sums[i].Error)
		}
	}

	// And every reported name resolves — that is the agreement the listing exists to
	// give a caller that reads one side and runs the other.
	for _, s := range sums {
		script, scriptDir, err := LoadScript(s.Name, dir)
		if err != nil {
			t.Errorf("LoadScript(%q) — the name the listing just reported — failed: %v", s.Name, err)
			continue
		}
		if scriptDir != dir {
			t.Errorf("LoadScript(%q) resolved templates against %q, want %q", s.Name, scriptDir, dir)
		}
		if len(script.Steps) != 1 {
			t.Errorf("LoadScript(%q) loaded %d steps", s.Name, len(script.Steps))
		}
	}

	// The manager (the picker's view of the same directory) sees them too, or the
	// example picker would offer a different set than the listing reports.
	mgr, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range mgr.GetAll() {
		seen[s.Name] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Errorf("the manager does not load %q, which the listing reports as runnable (names: %v)", w, seen)
		}
	}
}

// TestListStoredScriptsAndLoaderAgreeOnAnEmptyScript pins the other disagreement: a YAML
// with no steps was listed `valid: true, steps: 0` while the loader refused it with
// "has no steps". One truth, chosen here: no steps means it cannot run, because that is
// what running it does.
func TestListStoredScriptsAndLoaderAgreeOnAnEmptyScript(t *testing.T) {
	dir := t.TempDir()
	storedAutomation(t, dir, "empty.yaml", "name: No Steps\n")
	storedAutomation(t, dir, "emptylist.yaml", "name: Empty List\nsteps: []\n")

	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 2 {
		t.Fatalf("listed %d scripts, want 2", len(sums))
	}
	for _, s := range sums {
		if s.Valid {
			t.Errorf("%q is listed as runnable with %d steps; the loader refuses it", s.Name, s.Steps)
		}
		if !strings.Contains(s.Error, "no steps") {
			t.Errorf("%q has no steps and says %q instead", s.Name, s.Error)
		}
		if s.Steps != 0 {
			t.Errorf("%q counted %d steps for an empty script", s.Name, s.Steps)
		}
		// The loader says the same thing, by path and by name.
		if _, _, err := LoadScript(s.File, dir); err == nil ||
			!strings.Contains(err.Error(), "no steps") {
			t.Errorf("LoadScript(%s) agreed with the listing? err = %v", s.File, err)
		}
		if _, _, err := LoadScript(s.Name, dir); err == nil || !strings.Contains(err.Error(), "no steps") {
			t.Errorf("LoadScript(%q) accepted a script the listing calls unrunnable: err = %v", s.Name, err)
		}
	}
}

// TestLoadScriptByNameDoesNotWriteAnything pins the read-only promise of name resolution.
// Resolving a name used to go through NewManager, which seeds an example YAML into a
// directory it finds empty — so `GET /automation/exec`/`/automation/validate`, which are
// documented as pure, created files in the user's automations directory as a side effect
// of asking a question (2026-12-02 review).
func TestLoadScriptByNameDoesNotWriteAnything(t *testing.T) {
	dir := t.TempDir()

	if _, _, err := LoadScript("No Such Script", dir); err == nil {
		t.Fatal("an unknown name resolved in an empty directory")
	} else if !strings.Contains(err.Error(), "no automation named") {
		t.Errorf("unexpected error: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("resolving a name wrote into the automations directory: %v (err %v)", entries, err)
	}

	// A directory that does not exist yet is not created by a read either: the
	// seeding this replaces did exactly that.
	missing := filepath.Join(t.TempDir(), "not-yet")
	if _, _, err := LoadScript("No Such Script", missing); err == nil {
		t.Fatal("an unknown name resolved in a missing directory")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("resolving a name created %s (stat err = %v)", missing, err)
	}

	// The listing is read-only too.
	if _, err := ListStoredScripts(dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("ListStoredScripts wrote into the automations directory: %v (err %v)", entries, err)
	}
}

// TestLoadScriptByNameStillWorks keeps the behaviour the seeding was never the point of:
// a stored script is addressed by its YAML `name:` or by its file stem.
func TestLoadScriptByNameStillWorks(t *testing.T) {
	dir := t.TempDir()
	storedAutomation(t, dir, "Auto_Save_Shopee.yaml", strings.Replace(oneStepScript, "%s", "Auto Save Shopee", 1))

	script, scriptDir, err := LoadScript("Auto Save Shopee", dir)
	if err != nil {
		t.Fatalf("by YAML name: %v", err)
	}
	if script.Name != "Auto Save Shopee" || scriptDir != dir {
		t.Errorf("got %q in %q", script.Name, scriptDir)
	}
	// The file stem resolves through the same read-only path.
	if _, _, err := LoadScript("Auto_Save_Shopee", dir); err != nil {
		t.Errorf("by file stem: %v", err)
	}
	// An unknown name still says what is available.
	if _, _, err := LoadScript("nope", dir); err == nil || !strings.Contains(err.Error(), "Auto Save Shopee") {
		t.Errorf("the unknown-name error must list the alternatives: %v", err)
	}
}
func writeScript(t *testing.T, dir, file, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListStoredScriptsReportsTheBrokenOne(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "Good.yaml", `
name: Good Script
window:
  class: scrcpy
steps:
  - action: wait_until
    wait_for: window
  - action: loop
    count: 2
    steps:
      - action: wait
        duration: 1ms
`)
	writeScript(t, dir, "Inherits.yaml", `
name: Bare Wait
steps:
  - action: wait_until
    wait_for: window
`)
	writeScript(t, dir, "Broken.yaml", "steps: [ this is not a step\n")

	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 3 {
		t.Fatalf("got %d scripts, want 3: %+v", len(sums), sums)
	}
	byName := map[string]ScriptSummary{}
	for _, s := range sums {
		byName[s.Name] = s
	}

	good, ok := byName["Good Script"]
	if !ok {
		t.Fatal("the named script is missing")
	}
	// A loop with one child is two steps of work: the count is what the runner saw.
	if !good.Valid || good.Steps != 3 {
		t.Errorf("good script: valid=%v steps=%d (%v)", good.Valid, good.Steps, good.Error)
	}
	if good.Window == nil || good.Window.Class != "scrcpy" {
		t.Errorf("window selector not carried into the listing: %+v", good.Window)
	}
	// Same rule as a run: with no window block, a bare wait_until is a mistake.
	if inherits := byName["Bare Wait"]; inherits.Valid {
		t.Error("a bare wait_until with no selector should be listed as invalid")
	}
	if broken := byName["Broken"]; broken.Valid || broken.Error == "" {
		t.Error("an unparseable file must be listed with its error, not dropped")
	}

	// LoadScript (the CLI's and the API's loader) agrees with the listing.
	script, scriptDir, err := LoadScript("Good Script", dir)
	if err != nil {
		t.Fatalf("load by name: %v", err)
	}
	if scriptDir != dir || len(script.Steps) != 2 {
		t.Errorf("loaded dir %q steps %d", scriptDir, len(script.Steps))
	}
	if _, _, err := LoadScript(filepath.Join(dir, "Good.yaml"), dir); err != nil {
		t.Errorf("load by path: %v", err)
	}
	if _, _, err := LoadScript("nope", dir); err == nil {
		t.Error("an unknown name must list what does exist")
	} else if !strings.Contains(err.Error(), "Good Script") {
		t.Errorf("error should name the alternatives: %v", err)
	}
}

// Duplicate `name:` values used to sort arbitrarily (sort.Slice is not stable,
// and LoadScript resolves a name to the LAST EqualFold match in the listing
// order), so which of the duplicates ran was not pinned down. The order is
// now a total one — name, then path — and the file that runs is
// deterministically the one whose path sorts last.
func TestDuplicateNamesSortAndResolveDeterministically(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "a_first.yaml", "name: Dup\nsteps:\n  - action: wait\n    duration: 1ms\n")
	writeScript(t, dir, "b_second.yaml", "name: Dup\nsteps:\n  - action: wait\n    duration: 2ms\n")
	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 2 {
		t.Fatalf("listed %d, want 2", len(sums))
	}
	// Ties sort by path: a_first before b_second.
	if filepath.Base(sums[0].File) != "a_first.yaml" || filepath.Base(sums[1].File) != "b_second.yaml" {
		t.Errorf("listing order = %v, %v; want a_first.yaml then b_second.yaml",
			filepath.Base(sums[0].File), filepath.Base(sums[1].File))
	}
	// Resolution agrees with the listing: the last match in listing order runs.
	script, _, err := LoadScript("Dup", dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "2ms"
	if len(script.Steps) != 1 || script.Steps[0].Duration != want {
		t.Errorf("LoadScript resolved to duration %q; want %q (the last file in the listing)", script.Steps[0].Duration, want)
	}
}

// The listing reads every YAML in the directory; one oversized file must be
// refused by name, not buffered into memory (and not parseable either way).
func TestOversizedScriptIsRefusedNotRead(t *testing.T) {
	dir := t.TempDir()
	head := []byte("name: Huge\nsteps:\n  - action: wait\n    duration: 1ms\n# padding follows\n")
	body := bytes.Repeat([]byte("# pad pad pad pad pad\n"), maxScriptFileBytes/10+2)
	if err := os.WriteFile(filepath.Join(dir, "Huge.yaml"), append(append([]byte{}, head...), body...), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(head)+len(body) <= maxScriptFileBytes {
		t.Fatal("the test file is not actually over the cap")
	}
	sums, err := ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 || sums[0].Valid || !strings.Contains(sums[0].Error, "over the") {
		t.Fatalf("listing = %+v; want the oversized file refused with a named error", sums)
	}
	if _, _, err := LoadScript(filepath.Join(dir, "Huge.yaml"), dir); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Errorf("LoadScript error = %v; want the cap named", err)
	}
}
