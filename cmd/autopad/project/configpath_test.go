package project

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// zenCapLike is the shape of zen-cap's OWN service config.json, which lives at
// the repository root — a directory this editor is routinely started from. Every
// test here that refuses or skips a file uses this, because that collision is the
// failure the portable search has to survive: Save writes the whole struct, so a
// single mistaken write would replace hotkeys, recorder and transform_rules with
// four lines of autopad settings.
const zenCapLike = `{
  "output_dir": "/tmp/zen-cap",
  "automation_dir": "/media/jang/home/Deve/zen-cap/automations",
  "hotkeys": {"screenshot": "Shift-F3"},
  "transform_rules": []
}`

// theSettings is what autopad itself writes: the keys Config marshals.
const theSettings = `{"theme":"dark","font_zoom":1.3,"splits":{"palette":0.2,"inspector":0.3}}`

// TestPortableLockKeepsTheSettingsBesideTheBinary: portable.dat next to the
// executable means the user's directory is neither read nor written, which is
// how an existing ~/.config/autopad/config.json is left behind when the folder is
// copied to another machine. The same marker zen-def and zen-ufw honour.
func TestPortableLockKeepsTheSettingsBesideTheBinary(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	user := filepath.Join(xdg, "autopad")
	if err := writeFile(filepath.Join(user, ConfigFileName), []byte(`{"theme":"dark","font_zoom":1.5}`)); err != nil {
		t.Fatal(err)
	}

	// Without the lock the user file is the only one that EXISTS, so it wins.
	got, _, notes := ResolveConfig("", bin, cwd)
	if want := filepath.Join(user, ConfigFileName); got != want {
		t.Fatalf("no lock: got %q, want %q (notes %v)", got, want, notes)
	}

	// With it, the answer is the folder's own file, and it is created there.
	if err := writeFile(filepath.Join(bin, PortableLock), []byte("")); err != nil {
		t.Fatal(err)
	}
	got, where, notes := ResolveConfig("", bin, cwd)
	if want := filepath.Join(bin, ConfigFileName); got != want {
		t.Fatalf("locked: got %q, want %q (notes %v)", got, want, notes)
	}
	if where != "beside the binary" {
		t.Errorf("where = %q", where)
	}
	var ignored bool
	for _, n := range notes {
		if strings.Contains(n, "neither read nor written") {
			ignored = true
		}
	}
	if !ignored {
		t.Errorf("the user file that is being bypassed was not named: %v", notes)
	}
	if err := DefaultConfig().Save(got); err != nil {
		t.Fatal(err)
	}
	back, _, err := LoadConfig(filepath.Join(user, ConfigFileName))
	if err != nil {
		t.Fatal(err)
	}
	if back.Theme != "dark" || back.FontZoom != 1.5 {
		t.Errorf("the user file was written over: %+v", back)
	}
	if _, err := os.Stat(filepath.Join(bin, ConfigFileName)); err != nil {
		t.Errorf("the locked location did not get its own file: %v", err)
	}
}

// TestResolveConfigPrefersTheBinaryDirectory: with a file in all three places,
// the one beside the binary wins, and it is named as such.
func TestResolveConfigPrefersTheBinaryDirectory(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	for _, d := range []struct {
		dir, body string
	}{{bin, theSettings}, {cwd, theSettings}, {filepath.Join(xdg, "autopad"), theSettings}} {
		if err := os.MkdirAll(d.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := writeFile(filepath.Join(d.dir, ConfigFileName), []byte(d.body)); err != nil {
			t.Fatal(err)
		}
	}
	got, where, notes := ResolveConfig("", bin, cwd)
	if want := filepath.Join(bin, ConfigFileName); got != want {
		t.Errorf("ResolveConfig = %q, want %q (notes %v)", got, want, notes)
	}
	if where != "beside the binary" {
		t.Errorf("where = %q", where)
	}
	cfg, _, err := LoadConfig(got)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FontZoom != 1.3 || cfg.Theme != "dark" {
		t.Errorf("the binary-dir file was not the one read: %+v", cfg)
	}
}

// TestResolveConfigOrderIsFirstMatchWins walks the ladder: cwd only, user only,
// and nothing at all (where the answer is the portable path, because that is the
// first place a keypress can write).
func TestResolveConfigOrderIsFirstMatchWins(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	user := filepath.Join(xdg, "autopad")
	bin, cwd := t.TempDir(), t.TempDir()

	cases := []struct {
		name    string
		putIn   string // directory holding an autopad config.json
		wantDir string
		wantHow string
	}{
		{"binary beats all", bin, bin, "beside the binary"},
		{"cwd when the binary folder is empty", cwd, cwd, "in the working directory"},
		{"user when neither folder has one", "", user, "in the user config directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, d := range []string{bin, cwd, user} {
				if err := os.RemoveAll(d); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(d, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.putIn != "" {
				if err := writeFile(filepath.Join(tc.putIn, ConfigFileName), []byte(theSettings)); err != nil {
					t.Fatal(err)
				}
			} else if err := writeFile(filepath.Join(user, ConfigFileName), []byte(theSettings)); err != nil {
				t.Fatal(err)
			}
			got, where, notes := ResolveConfig("", bin, cwd)
			if want := filepath.Join(tc.wantDir, ConfigFileName); got != want {
				t.Fatalf("ResolveConfig = %q, want %q (notes %v)", got, want, notes)
			}
			if where != tc.wantHow {
				t.Errorf("where = %q, want %q", where, tc.wantHow)
			}
		})
	}
}

// TestResolveConfigWithNoFileTargetsTheBinaryFolder: nothing exists yet, so the
// answer is where a portable install keeps its settings — beside the binary, not
// in the cwd and not in $HOME.
func TestResolveConfigWithNoFileTargetsTheBinaryFolder(t *testing.T) {
	bin, cwd, xdg := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	got, where, notes := ResolveConfig("", bin, cwd)
	if want := filepath.Join(bin, ConfigFileName); got != want {
		t.Fatalf("got %q, want %q (notes %v)", got, want, notes)
	}
	if where != "beside the binary" {
		t.Errorf("where = %q", where)
	}
}

// TestResolveConfigSkipsAFileThatIsNotAutopads is the repository-root case: the
// binary folder holds zen-cap's service config, so autopad names it, skips it and
// uses the next location — and the file it skipped keeps its bytes.
func TestResolveConfigSkipsAFileThatIsNotAutopads(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := writeFile(filepath.Join(bin, ConfigFileName), []byte(zenCapLike)); err != nil {
		t.Fatal(err)
	}
	got, where, notes := ResolveConfig("", bin, cwd)
	if strings.HasPrefix(got, bin) {
		t.Fatalf("the service config was chosen: %q", got)
	}
	if want := filepath.Join(cwd, ConfigFileName); got != want {
		t.Errorf("ResolveConfig = %q, want the next location %q", got, want)
	}
	if where != "in the working directory" {
		t.Errorf("where = %q", where)
	}
	var skipped bool
	for _, n := range notes {
		if strings.Contains(n, "names no autopad setting") {
			skipped = true
		}
	}
	if !skipped {
		t.Fatalf("the skip was not said out loud: %v", notes)
	}
	// And Save, given that path by hand, refuses it and leaves the bytes alone.
	svc := filepath.Join(bin, ConfigFileName)
	cfg := DefaultConfig()
	if err := cfg.Save(svc); err == nil {
		t.Error("Save wrote over a file that is not autopad's")
	}
	now, err := os.ReadFile(svc)
	if err != nil {
		t.Fatal(err)
	}
	if string(now) != zenCapLike {
		t.Error("the service config changed anyway")
	}
}

// TestTheRepoRootConfigIsRecognisedAsForeign runs the same judgement against the
// REAL zen-cap config.json this checkout ships, if it is there: the key list is
// the contract, and a new zen-cap key called "theme" would silently make it ours.
func TestTheRepoRootConfigIsRecognisedAsForeign(t *testing.T) {
	// project/ is three levels under the repo root: cmd/autopad/project.
	path := filepath.Join("..", "..", "..", "config.json")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("no zen-cap config.json at the repo root (%s): %v", path, err)
	}
	own, err := inspectConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if own != ownerTheirs {
		t.Errorf("%s is owner %d, want ownerTheirs — autopad may now overwrite the service config", path, own)
	}
}

// TestResolveConfigHonoursTheFlag: an explicit --config is used as given, even
// where a portable file also exists.
func TestResolveConfigHonoursTheFlag(t *testing.T) {
	bin, cwd, dir := t.TempDir(), t.TempDir(), t.TempDir()
	if err := writeFile(filepath.Join(bin, ConfigFileName), []byte(theSettings)); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "custom.json")
	got, where, notes := ResolveConfig(want, bin, cwd)
	if got != want {
		t.Errorf("got %q, want %q (notes %v)", got, want, notes)
	}
	if where != "named by --config" {
		t.Errorf("where = %q", where)
	}
}

// TestResolveConfigKeepsACorruptFileButRunsOnDefaults: a broken file in the
// highest location is announced and NOT replaced by the next folder's settings.
func TestResolveConfigKeepsACorruptFileButRunsOnDefaults(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(bin, ConfigFileName)
	if err := writeFile(path, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	got, _, notes := ResolveConfig("", bin, cwd)
	if got != path {
		t.Fatalf("got %q, want the corrupt file itself (%q)", got, path)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "NOT be overwritten") {
		t.Fatalf("notes = %v", notes)
	}
	if _, err := os.Stat(filepath.Join(cwd, ConfigFileName)); err == nil {
		t.Error("nothing should have been written to the cwd")
	}
	if err := DefaultConfig().Save(path); err == nil {
		t.Error("Save overwrote a file it cannot parse")
	}
}

// TestSaveFillsABlankPlaceholder: a touched-but-empty config.json (or "{}") is
// autopad's own blank sheet, not somebody else's file.
func TestSaveFillsABlankPlaceholder(t *testing.T) {
	for _, body := range []string{"", "  \n\t\n", "{}"} {
		dir := t.TempDir()
		path := filepath.Join(dir, ConfigFileName)
		if err := writeFile(path, []byte(body)); err != nil {
			t.Fatal(err)
		}
		own, err := inspectConfigFile(path)
		if err != nil || own != ownerBlank {
			t.Errorf("body %q: owner %d, err %v", body, own, err)
		}
		cfg := DefaultConfig()
		cfg.FontZoom = 1.2
		if err := cfg.Save(path); err != nil {
			t.Fatalf("body %q: Save: %v", body, err)
		}
		back, _, err := LoadConfig(path)
		if err != nil || back.FontZoom != 1.2 {
			t.Fatalf("body %q: round trip: %+v %v", body, back, err)
		}
	}
}

// TestSaveKeepsAFileItWrote: after one Save the file is recognisably autopad's,
// so the second press goes back to the same path (and the round trip keeps the
// zoom the operator just chose).
func TestSaveKeepsAFileItWrote(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	cfg := DefaultConfig()
	cfg.FontZoom = 1.4
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	if own, err := inspectConfigFile(path); own != ownerOurs || err != nil {
		t.Fatalf("owner %d err %v — a file autopad wrote must be recognisable as its own", own, err)
	}
	back, notes, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Errorf("notes on a file autopad wrote: %v", notes)
	}
	if !back.StepFontZoom(1) || back.FontZoom != 1.5 {
		t.Errorf("stepping up from the loaded file: %v", back.FontZoom)
	}
	if err := back.Save(path); err != nil {
		t.Fatal(err)
	}
	again, _, err := LoadConfig(path)
	if err != nil || again.FontZoom != 1.5 {
		t.Fatalf("second save lost the zoom: %+v %v", again, err)
	}
	// No temp files left behind (the name is unique now, so a glob is the check).
	left, _ := filepath.Glob(filepath.Join(dir, ConfigFileName+".tmp*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
}

// TestConfigCandidatesCollapseDuplicates: `go run` makes the binary directory the
// working directory (BinaryDir's fallback), and the layer must be offered once —
// the first, most specific label wins.
func TestConfigCandidatesCollapseDuplicates(t *testing.T) {
	bin := t.TempDir()
	got := ConfigCandidates(bin, filepath.Join(bin, ".", "sub", ".."))
	var forBin int
	for _, c := range got {
		if c.Path == filepath.Join(bin, ConfigFileName) {
			forBin++
			if c.Where != "beside the binary" {
				t.Errorf("the duplicated layer kept the later label: %+v", c)
			}
		}
	}
	if forBin != 1 {
		t.Fatalf("the binary folder's config.json was offered %d times: %+v", forBin, got)
	}
	if len(got) < 2 {
		t.Fatalf("the user layer is missing: %+v", got)
	}
}

// TestUserLayerDisappearsWithoutAHome: with neither $HOME nor $XDG_CONFIG_HOME,
// the user layer is not offered at all — and the portable one still is, because
// an unresolvable directory must not cost the operator their settings.
func TestUserLayerDisappearsWithoutAHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	bin := t.TempDir()
	got := ConfigCandidates(bin, "")
	if len(got) != 1 || got[0].Where != "beside the binary" {
		t.Fatalf("candidates = %+v", got)
	}
	p, where, notes := ResolveConfig("", bin, "")
	if p != filepath.Join(bin, ConfigFileName) {
		t.Errorf("ResolveConfig = %q (notes %v)", p, notes)
	}
	if where != "beside the binary" {
		t.Errorf("where = %q", where)
	}
}

// TestBinaryDirEscapesTheTempFolder pins the RULE, not the machine: a binary
// inside the system temp folder (`go run`, a test binary) falls back to the
// working directory, one beside it (/tmp2, /temporary) does not, and one under an
// unrelated tree never does. Asserting "BinaryDir() == cwd" instead would fail on
// a checkout that happens to live under $TMPDIR.
func TestBinaryDirEscapesTheTempFolder(t *testing.T) {
	cases := []struct {
		dir, tmp string
		inTemp   bool
		why      string
	}{
		{"/tmp/go-build123/b001", "/tmp", true, "go run"},
		{"/tmp", "/tmp", true, "the temp folder itself"},
		{"/tmp2/app/bin", "/tmp", false, "a sibling whose name starts with the temp folder"},
		{"/temporary/app/bin", "/tmp", false, "a prefix collision"},
		{"/home/u/app/bin", "/tmp", false, "a normal install"},
		{"/home/u/app/bin", "", false, "no temp folder to compare with"},
		{"", "/tmp", false, "unknown executable"},
	}
	for _, tc := range cases {
		if got := tempBinary(tc.dir, tc.tmp); got != tc.inTemp {
			t.Errorf("tempBinary(%q, %q) = %v, want %v (%s)", tc.dir, tc.tmp, got, tc.inTemp, tc.why)
		}
	}
	got, err := BinaryDir()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) {
		t.Errorf("BinaryDir = %q, not absolute: the search would depend on where the app was started", got)
	}
	if got == "" {
		t.Fatal("BinaryDir = empty")
	}
}

// TestConfigFileNameDrivesTheLayers: the layers are built from the constant, so
// renaming it moves every path the resolver can answer with.
func TestConfigFileNameDrivesTheLayers(t *testing.T) {
	bin := t.TempDir()
	cands := ConfigCandidates(bin, "")
	if len(cands) == 0 {
		t.Fatal("no candidates")
	}
	if want := filepath.Join(bin, ConfigFileName); cands[0].Path != want {
		t.Errorf("layer 0 = %q, want %q", cands[0].Path, want)
	}
	if base := filepath.Base(DefaultConfigPath()); base != ConfigFileName {
		t.Errorf("DefaultConfigPath ends in %q, want %q", base, ConfigFileName)
	}
	p, _, _ := ResolveConfig("", bin, "")
	if filepath.Base(p) != ConfigFileName {
		t.Errorf("ResolveConfig answered %q", p)
	}
}

// TestAutopadKeysAreConfigsOwnKeys: the fingerprint list is Config's own json
// tags MINUS automation_dir, so a new field cannot be left out of the ownership
// test by forgetting to edit a second list.
func TestAutopadKeysAreConfigsOwnKeys(t *testing.T) {
	tags := map[string]bool{}
	rt := reflect.TypeOf(Config{})
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			tags[tag] = true
		}
	}
	for _, k := range autopadKeys {
		if !tags[k] {
			t.Errorf("the fingerprint names %q, which Config does not write", k)
		}
		if k == "automation_dir" {
			t.Error("automation_dir must not fingerprint a file: zen-cap's config has it too")
		}
	}
	for k := range tags {
		if k == "automation_dir" {
			continue
		}
		var found bool
		for _, g := range autopadKeys {
			if g == k {
				found = true
			}
		}
		if !found {
			t.Errorf("Config writes %q, but the fingerprint list does not know it", k)
		}
	}
	// The keys a real autopad file carries are enough to recognise it.
	if !tags["theme"] || !tags["font_zoom"] {
		t.Fatalf("Config no longer writes theme/font_zoom: %v", tags)
	}
}

// TestLoadConfigAcceptsAnEmptyFile: a touched-but-empty config.json is a blank
// sheet (ownerBlank), not a parse failure — the resolver and the loader must say
// the same thing about the same bytes.
func TestLoadConfigAcceptsAnEmptyFile(t *testing.T) {
	for _, body := range []string{"", "  \n", "\t\n\n"} {
		dir := t.TempDir()
		path := filepath.Join(dir, ConfigFileName)
		if err := writeFile(path, []byte(body)); err != nil {
			t.Fatal(err)
		}
		c, notes, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("body %q: LoadConfig: %v", body, err)
		}
		if c.FontZoom != FontZoomNormal || c.Theme != DefaultTheme {
			t.Errorf("body %q: %+v", body, c)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "is empty") {
			t.Errorf("body %q: notes = %v", body, notes)
		}
	}
}

// TestLoadConfigNamesAForeignFile: --config can still point at a file that is not
// autopad's (or a hand-written one-key file can arrive some other way). Every
// value is about to be a default, and the operator is told.
func TestLoadConfigNamesAForeignFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	if err := writeFile(path, []byte(zenCapLike)); err != nil {
		t.Fatal(err)
	}
	c, notes, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Theme != DefaultTheme || c.FontZoom != FontZoomNormal {
		t.Errorf("a foreign file's values leaked in: %+v", c)
	}
	var said bool
	for _, n := range notes {
		if strings.Contains(n, "names no autopad setting") {
			said = true
		}
	}
	if !said {
		t.Errorf("the foreign file was accepted in silence: %v", notes)
	}
}

// TestPortableLockSurvivesAnUnwritableFolder: the lock means the user's directory
// is not written even when the pinned folder cannot take the file — otherwise
// "portable" would silently mean "whichever folder is writable".
func TestPortableLockSurvivesAnUnwritableFolder(t *testing.T) {
	bin, cwd := t.TempDir(), t.TempDir()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := writeFile(filepath.Join(bin, PortableLock), []byte("")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(filepath.Join(xdg, "autopad", ConfigFileName), []byte(theSettings)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(xdg, "autopad", ConfigFileName))
	if err != nil {
		t.Fatal(err)
	}
	// Both candidate folders refuse a new file.
	for _, d := range []string{bin, cwd} {
		if err := os.Chmod(d, 0500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(d, 0700) // t.TempDir's cleanup needs the write bit back
	}
	got, where, _ := ResolveConfig("", bin, cwd)
	if want := filepath.Join(bin, ConfigFileName); got != want {
		t.Fatalf("got %q (%q), want the pinned %q", got, where, want)
	}
	if err := DefaultConfig().Save(got); err == nil {
		t.Error("Save reported success in a folder that cannot take the file")
	}
	after, err := os.ReadFile(filepath.Join(xdg, "autopad", ConfigFileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("the lock exists to keep this file alone, and it changed:\n%s", after)
	}
}
