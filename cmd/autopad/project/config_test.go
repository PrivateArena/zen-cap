package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConfigZeroValueGuards: a JSON full of zero values must come back as the
// documented defaults, and out-of-band values must come back CLAMPED with a
// note naming them (the plan's "say the fallback out loud").
func TestConfigZeroValueGuards(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"theme":"","font_zoom":0,"splits":{"palette":0,"inspector":0}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, notes, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(notes) != 0 {
		t.Fatalf("zero values are the DEFAULTS, not a clamp: notes = %v", notes)
	}
	if c.Theme != DefaultTheme {
		t.Errorf("Theme = %q, want %q", c.Theme, DefaultTheme)
	}
	if c.FontZoom != 1.0 {
		t.Errorf("FontZoom = %v, want 1.0", c.FontZoom)
	}
	if c.Splits.Palette != 0.18 || c.Splits.Inspector != 0.30 {
		t.Errorf("Splits = %+v, want {0.18 0.30}", c.Splits)
	}

	// Out-of-band values: clamped into the band, each clamp reported.
	if err := os.WriteFile(path, []byte(`{"theme":"light","font_zoom":9,"splits":{"palette":0.001,"inspector":0.9}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, notes, err = LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c.FontZoom != 2.0 || c.Splits.Palette != 0.08 || c.Splits.Inspector != 0.50 {
		t.Fatalf("not clamped: %+v", c)
	}
	if len(notes) != 3 {
		t.Fatalf("want 3 clamp notes, got %v", notes)
	}
	for _, n := range notes {
		if !strings.Contains(n, "clamp") {
			t.Errorf("clamp note missing the word: %q", n)
		}
	}

	// A missing file is defaults + one honest note, not an error.
	c, notes, err = LoadConfig(filepath.Join(dir, "nope", "config.json"))
	if err != nil || c.FontZoom != 1.0 || len(notes) != 1 {
		t.Fatalf("missing file: %+v %v %v", c, notes, err)
	}

	// A file that exists but is garbage must NOT masquerade as defaults.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadConfig(bad); err == nil {
		t.Fatal("corrupt config returned no error")
	}

	// Save is atomic-in-effect (the file is complete after return) and 0600.
	savePath := filepath.Join(dir, "sub", "config.json")
	c = DefaultConfig()
	c.AutomationDir = "/nowhere"
	if err := c.Save(savePath); err != nil {
		t.Fatalf("Save: %v", err)
	}
	fi, err := os.Stat(savePath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Errorf("config mode = %v, want 0600", fi.Mode().Perm())
	}
	if _, err := os.Stat(savePath + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("Save left a .tmp behind")
	}
	c2, _, err := LoadConfig(savePath)
	if err != nil || c2.AutomationDir != "/nowhere" {
		t.Fatalf("round trip: %+v %v", c2, err)
	}
}

func TestUnknownThemeWarns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"theme":"gruvbox-hard"}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, notes, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c.Theme != DefaultTheme {
		t.Errorf("Theme = %q, want the default %q", c.Theme, DefaultTheme)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "gruvbox-hard") {
		t.Fatalf("the unknown theme was not reported out loud: %v", notes)
	}
	// A known theme is silent.
	if err := os.WriteFile(path, []byte(`{"theme":"dark"}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, notes, err = LoadConfig(path)
	if err != nil || c.Theme != "dark" || len(notes) != 0 {
		t.Fatalf("dark theme: %+v %v %v", c, notes, err)
	}
}

func TestDefaultConfigPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(string(os.PathSeparator), "xdg"))
	if got, want := DefaultConfigPath(), filepath.Join("/xdg", "autopad", "config.json"); got != want {
		t.Fatalf("XDG path = %q, want %q", got, want)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", filepath.Join(string(os.PathSeparator), "home"))
	if got, want := DefaultConfigPath(), filepath.Join("/home", ".config", "autopad", "config.json"); got != want {
		t.Fatalf("HOME fallback = %q, want %q", got, want)
	}
}

// TestDetectAutomationDirPrecedence walks the documented order: --dir beats
// everything; a config.json beside nothing but cwd; the walk-up-to-repo-root
// case; and the <cwd>/automations fallback.
func TestDetectAutomationDirPrecedence(t *testing.T) {
	// (1) --dir wins alone.
	dir := t.TempDir()
	flagTarget := filepath.Join(dir, "chosen")
	if err := os.Mkdir(flagTarget, 0755); err != nil {
		t.Fatal(err)
	}
	cwdDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwdDir, "config.json"),
		[]byte(`{"automation_dir":"/ignored","other_key":{"nested":[1,2]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := DetectAutomationDir(flagTarget, cwdDir)
	if err != nil || got != flagTarget {
		t.Fatalf("--dir: got %q err %v, want %q", got, err, flagTarget)
	}
	// --dir pointing at nothing is a refusal, not a silent fallback.
	if _, err := DetectAutomationDir(filepath.Join(dir, "nope"), cwdDir); err == nil {
		t.Fatal("--dir of a missing path must error")
	}

	// (2) automation_dir from a config.json IN cwd — and the rest of the
	// file (arrays, nested objects, the other 40 zen-cap keys) must not
	// choke the 1-key decode.
	got, err = DetectAutomationDir("", cwdDir)
	if err != nil || got != "/ignored" {
		t.Fatalf("cwd config: got %q err %v, want /ignored", got, err)
	}

	// (2b) the proof against the repo: a config.json fixture in a temp dir
	// pointing at the repo's automations dir, found from that temp cwd, and
	// the real repo root's own config.json found by the walk-up.
	fixture := t.TempDir()
	wantRepo := filepath.Join(repoRootFromTest(t), "automations")
	if err := os.WriteFile(filepath.Join(fixture, "config.json"),
		[]byte(`{"automation_dir":"`+filepath.ToSlash(wantRepo)+`","disable_notifications":false,"transform_rules":[{"name":"None"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = DetectAutomationDir("", fixture)
	if err != nil || got != wantRepo {
		t.Fatalf("fixture config: got %q err %v, want %q", got, err, wantRepo)
	}
	// relative automation_dir resolves against the config file's dir
	if err := os.WriteFile(filepath.Join(fixture, "config.json"),
		[]byte(`{"automation_dir":"my_autos"}`), 0600); err != nil {
		t.Fatal(err)
	}
	got, _ = DetectAutomationDir("", fixture)
	if got != filepath.Join(fixture, "my_autos") {
		t.Fatalf("relative automation_dir = %q", got)
	}

	repoRoot := repoRootFromTest(t)
	got, err = DetectAutomationDir("", repoRoot)
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	if want := filepath.Join(repoRoot, "automations"); got != want {
		t.Fatalf("repo root config.json: got %q, want %q (config.json:58's automation_dir)", got, want)
	}
	// from a SUBDIRECTORY of the repo the walk-up finds the same file
	got, err = DetectAutomationDir("", filepath.Join(repoRoot, "cmd", "autopad"))
	if err != nil {
		t.Fatalf("repo subdir walk-up: %v", err)
	}
	if want := filepath.Join(repoRoot, "automations"); got != want {
		t.Fatalf("walk-up: got %q, want %q", got, want)
	}

	// (3) no config anywhere above → <cwd>/automations.
	orphan := t.TempDir()
	got, err = DetectAutomationDir("", orphan)
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if want := filepath.Join(orphan, "automations"); got != want {
		t.Fatalf("fallback = %q, want %q", got, want)
	}
}

// repoRootFromTest resolves the checkout root from the test's package dir
// (cmd/autopad/project → ../../..), so the test never hard-codes /media/jang.
func repoRootFromTest(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "config.json")); err != nil {
		t.Skipf("no repo config.json above %s; not a checkout", wd)
	}
	return root
}
