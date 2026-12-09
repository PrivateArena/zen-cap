// Package project is autopad's model layer: config, workspace, the Document
// (the editor's whole state), the undo stack and the template inspector.
//
// It is PURE Go — no gioui.org import, no cgo, no zen-cap/* import, no X11.
// That is the plan §3 isolation rule: the GUI binary this feeds can never
// link libav*, and every rule here is testable headless. The contract is
// machine-checked twice: project/isolation_test.go parses this module's own
// sources, and `go list -deps ./... | grep -c zen-cap` must print 0
// (plan F26).
package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The theme names the config file may carry. ui/theme.go (step 15) owns the
// colours; this list is the CONFIG contract — the set a stored name is checked
// against so an unknown theme can be said out loud at load time (the
// gio-design rule), before any palette exists.
const DefaultTheme = "light"

// ThemeNames lists the theme names LoadConfig accepts. ui/theme.go's palette
// registry must cover exactly this set (step 15's TestRegistryCompleteness).
func ThemeNames() []string { return []string{"dark", "light"} }

func validTheme(name string) bool {
	for _, t := range ThemeNames() {
		if t == name {
			return true
		}
	}
	return false
}

// SplitFractions are the two draggable split positions, as fractions of the
// window width.
type SplitFractions struct {
	Palette   float64 `json:"palette"`
	Inspector float64 `json:"inspector"`
}

// Config is autopad's persisted settings (plan §8 Phase E row E2).
type Config struct {
	Theme            string         `json:"theme"`
	FontZoom         float64        `json:"font_zoom"`
	Splits           SplitFractions `json:"splits"`
	AutomationDir    string         `json:"automation_dir"`
	LastScript       string         `json:"last_script"`
	PaletteCollapsed []string       `json:"palette_collapsed,omitempty"`
	SourcePaneOpen   bool           `json:"source_pane_open"`
}

// The clamp band and defaults the plan fixes (E2): font zoom [0.7,2.0]
// default 1.0; splits [0.08,0.50] defaults 0.18 (palette) / 0.30 (inspector).
const (
	fontZoomMin, fontZoomMax, fontZoomDefault  = 0.7, 2.0, 1.0
	splitMin, splitMax                         = 0.08, 0.50
	paletteSplitDefault, inspectorSplitDefault = 0.18, 0.30
)

// DefaultConfig is what a missing or empty config file yields.
func DefaultConfig() *Config {
	return &Config{
		Theme:    DefaultTheme,
		FontZoom: fontZoomDefault,
		Splits:   SplitFractions{Palette: paletteSplitDefault, Inspector: inspectorSplitDefault},
	}
}

// maxConfigBytes bounds what LoadConfig reads; a settings file bigger than
// this is a hostile or mistaken input, not config (AGENTS.md's bounded-read
// rule applies to every file, not just scripts).
const maxConfigBytes = 1 << 20

// LoadConfig reads the JSON settings at path and applies the load-time
// guards: zero values get their defaults, out-of-band values are CLAMPED with
// a note, and an unknown theme name is REPORTED in notes and replaced by the
// default — "say the fallback out loud". A missing file is not an error: the
// defaults plus one note come back.
//
// The plan's signature is (*Config, []string); the error is the third return
// this row could not express — a file that exists but is not valid JSON must
// not pretend to be defaults (the operator's settings would silently vanish).
func LoadConfig(path string) (*Config, []string, error) {
	c := DefaultConfig()
	var notes []string
	if path == "" {
		return c, append(notes, "no config path; using defaults"), nil
	}
	data, err := readBounded(path, maxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c, append(notes, fmt.Sprintf("no config file at %s; using defaults", path)), nil
		}
		return nil, nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		// A file someone TOUCHED is a blank sheet, not a parse failure — the same
		// verdict inspectConfigFile reaches (ownerBlank), so the two layers cannot
		// disagree about the same bytes. Save will fill it in.
		return c, append(notes, fmt.Sprintf("%s is empty; using defaults", path)), nil
	}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, nil, fmt.Errorf("project: config %s is not valid JSON: %w", path, err)
	}
	// A file that names not ONE autopad key is a config.json belonging to
	// something else. ResolveConfig skips those, but --config can still point
	// here — so say that every value is about to start at its default instead of
	// letting a foreign file look like it was respected.
	if keys, err := jsonKeySet(data); err == nil && len(keys) > 0 && !keys.namesAutopad() {
		notes = append(notes, fmt.Sprintf("%s names no autopad setting; every value starts at its default", path))
	}
	c.Theme = strings.TrimSpace(c.Theme)
	if c.Theme == "" {
		c.Theme = DefaultTheme
	} else if !validTheme(c.Theme) {
		notes = append(notes, fmt.Sprintf("unknown theme %q (known: %s); using %q", c.Theme, strings.Join(ThemeNames(), ", "), DefaultTheme))
		c.Theme = DefaultTheme
	}
	c.FontZoom, notes = clampFloat(c.FontZoom, fontZoomMin, fontZoomMax, fontZoomDefault, "font_zoom", notes)
	c.Splits.Palette, notes = clampFloat(c.Splits.Palette, splitMin, splitMax, paletteSplitDefault, "splits.palette", notes)
	c.Splits.Inspector, notes = clampFloat(c.Splits.Inspector, splitMin, splitMax, inspectorSplitDefault, "splits.inspector", notes)
	return c, notes, nil
}

// clampFloat applies one guard: 0 means ABSENT (JSON zero value) and gets the
// default silently; anything else outside [lo,hi] is clamped and said out
// loud, because silently moving a number the operator typed is exactly the
// failure class the theme rule above exists to avoid.
func clampFloat(v, lo, hi, def float64, what string, notes []string) (float64, []string) {
	switch {
	case v == 0:
		return def, notes
	case v < lo:
		return lo, append(notes, fmt.Sprintf("%s %.3f is below %.2f; clamped", what, v, lo))
	case v > hi:
		return hi, append(notes, fmt.Sprintf("%s %.3f is above %.2f; clamped", what, v, hi))
	}
	return v, notes
}

// Save writes the config as JSON, atomically (unique tmp + fsync + rename) with
// mode 0600. Because the whole struct is marshalled, any key this program does
// not model is erased by a write — so the target is inspected FIRST and a file
// that is not autopad's, or does not parse, is refused by name: the portable
// search can land on zen-cap's service config, and a zoom keypress must never
// turn that file into a few lines of autopad settings.
//
// Two autopad instances sharing one settings file are unsynchronised: each holds
// its own struct, so the last writer's splits, theme and last_script win whole.
// Nothing merges the two files, and the inspect-then-rename window is not closed
// against a third process creating a foreign config.json in between — the next
// press re-inspects, so the exposure is one write wide.
func (c *Config) Save(path string) error {
	if path == "" {
		return errors.New("project: Save needs a config path")
	}
	switch own, err := inspectConfigFile(path); {
	case err != nil:
		return fmt.Errorf("project: cannot check %s before writing: %w", path, err)
	case own == ownerTheirs:
		return fmt.Errorf("project: %s names no autopad setting (it belongs to another program); refusing to overwrite it", path)
	case own == ownerBroken:
		return fmt.Errorf("project: %s is not valid JSON; refusing to overwrite it (fix or delete the file)", path)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	// A UNIQUE temp name: two autopad instances sharing one folder must not have
	// one rename the other's half-written file out from under it.
	tmp, err := os.CreateTemp(dir, ConfigFileName+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op once the rename below has happened
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// CreateTemp is 0600 by construction on Unix; say it out loud for the
	// platforms where the umask decides.
	if err := os.Chmod(name, 0600); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// DefaultConfigPath is $XDG_CONFIG_HOME/autopad/config.json, falling back to
// $HOME/.config/autopad/config.json (the XDG base rule). It is the LAST
// candidate ResolveConfig tries, and the one a plain `--config`-less run lands
// on when nothing is writable beside the binary.
func DefaultConfigPath() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "autopad", ConfigFileName)
	}
	return filepath.Join(os.Getenv("HOME"), ".config", "autopad", ConfigFileName)
}

// DetectAutomationDir answers "which automations directory does this session
// edit?" without importing zen-cap/pkg/config (that module drags cgo/FFmpeg —
// forbidden for this binary, plan F26).
//
// Precedence, in the order implemented:
//
//  1. cliFlag (--dir): absolute-ised, must exist as a directory, wins alone.
//  2. the automation_dir key of a config.json, searched in this order:
//     beside the executable, then <cwd>/config.json, then every ancestor of
//     cwd up to the filesystem root (the repo-root case: the editor is
//     launched from anywhere inside the checkout and finds the repo config).
//     A relative automation_dir resolves against the config file's directory.
//     A config.json that does not parse, is over the read bound, or lacks the
//     key is SKIPPED (a malformed unrelated config.json must not brick the
//     GUI), and the search continues.
//  3. <cwd>/automations (returned even when absent; OpenWorkspace says so).
//
// An empty cwd means os.Getwd().
func DetectAutomationDir(cliFlag, cwd string) (string, error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	if cliFlag != "" {
		abs, err := filepath.Abs(cliFlag)
		if err != nil {
			return "", err
		}
		fi, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Errorf("project: --dir %s: %w", abs, err)
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("project: --dir %s is not a directory", abs)
		}
		return abs, nil
	}
	var candidates []string
	// The same folder BinaryDir names — resolved symlinks, temp-folder fallback —
	// first, so the file that supplies automation_dir is searched for by the same
	// rule as the file that supplies the theme; then the literal directory of
	// os.Executable(), which is where a launcher link's sibling lives.
	if bin, err := BinaryDir(); err == nil {
		candidates = append(candidates, filepath.Join(bin, ConfigFileName))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), ConfigFileName))
	}
	candidates = append(candidates, filepath.Join(cwd, ConfigFileName))
	for d := filepath.Dir(cwd); ; d = filepath.Dir(d) {
		candidates = append(candidates, filepath.Join(d, ConfigFileName))
		if p := filepath.Dir(d); p == d {
			break // filesystem root
		}
	}
	for _, cand := range candidates {
		if dir, ok := automationDirFromConfig(cand); ok {
			return dir, nil
		}
	}
	return filepath.Join(cwd, "automations"), nil
}

// automationDirFromConfig reads ONE key out of one candidate config file with
// a bounded read and an anonymous struct — zen-cap's config.json holds
// dozens of keys (transform_rules, snippet_file, …) and this must not choke on
// them, which is exactly why pkg/config (yaml struct, cgo-linked module) is
// NOT imported here. A missing/oversized/unparseable file, or one without the
// key, reports ok=false and is skipped.
func automationDirFromConfig(path string) (dir string, ok bool) {
	data, err := readBounded(path, maxConfigBytes)
	if err != nil {
		return "", false
	}
	var v struct {
		AutomationDir string `json:"automation_dir"`
	}
	if err := json.Unmarshal(data, &v); err != nil || v.AutomationDir == "" {
		return "", false
	}
	p := v.AutomationDir
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(path), p)
	}
	return filepath.Clean(p), true
}

// readBounded reads at most limit bytes; a bigger file is refused BEFORE the
// buffer grows (the AGENTS.md OOM precedent, the same shape as
// autodsl.ReadFile: LimitReader plus one byte of slack to detect the over).
func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is over the %d-byte bound; not read", filepath.Base(path), limit)
	}
	return data, nil
}
