package autodsl

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// scripts.go is the stored-script reader, moved from pkg/automation/scripts.go
// verbatim (plan step 6): the same size bound (consts.go MaxScriptFileBytes),
// the same file-name rules, the same listing order, the same error strings —
// `zen-cap automation-list`, `GET /automation/scripts` and `automation-run`
// all print exactly what this file produces through pkg/automation's
// one-line delegations.

// ScriptSummary is one stored automation as the listing tools describe it.
//
// This is the single source of "what scripts exist, and would they run": the CLI
// (`zen-cap automation-list`) and `GET /automation/scripts` both print this, so the
// two cannot disagree about whether a script is valid or how many steps it has —
// which is exactly the kind of drift a listing on one side only would create.
type ScriptSummary struct {
	Name    string        `json:"name"`  // the script's `name:`, or the file stem
	File    string        `json:"file"`  // absolute path
	Steps   int           `json:"steps"` // top-level steps, control-flow children included
	Window  *WindowTarget `json:"window,omitempty"`
	Valid   bool          `json:"valid"`
	Error   string        `json:"error,omitempty"` // why it would not run
	Bytes   int64         `json:"bytes"`
	ModTime time.Time     `json:"mtime"`
}

// ReadFile reads one script YAML with the MaxScriptFileBytes bound applied
// *before* the buffer grows (LimitReader + one byte of slack to detect it).
// It is the bounded read the plan's P2 fix runs everywhere a script file is
// slurped — including pkg/automation's manager, which used to call
// os.ReadFile with no bound at all.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxScriptFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxScriptFileBytes {
		return nil, fmt.Errorf("script file %s is over the %d-byte script limit; it is not read", filepath.Base(path), MaxScriptFileBytes)
	}
	return data, nil
}

// ListStoredScripts reads every YAML automation in dir and says whether it would run.
// A file that does not parse is still listed — an agent needs to learn about the one
// script it just broke, not have it silently disappear from the listing.
func ListStoredScripts(dir string) ([]ScriptSummary, error) {
	if dir == "" {
		return nil, fmt.Errorf("no automation directory configured")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // an absent directory holds no scripts
		}
		return nil, err
	}

	var out []ScriptSummary
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		path := filepath.Join(dir, e.Name())
		// The stem is trimmed with the *file's own* extension, not the lowercased one:
		// TrimSuffix is case-sensitive, so trimming ".yaml" off "Foo.YAML" left the name
		// as "Foo.YAML" — a name the loader could never resolve (2026-12-02 review).
		sum := ScriptSummary{Name: strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())), File: path}
		if info, err := e.Info(); err == nil {
			sum.Bytes = info.Size()
			sum.ModTime = info.ModTime()
		}

		data, err := ReadFile(path)
		if err != nil {
			sum.Error = err.Error()
			out = append(out, sum)
			continue
		}
		var script Script
		if err := yaml.Unmarshal(data, &script); err != nil {
			sum.Error = fmt.Sprintf("yaml: %v", err)
			out = append(out, sum)
			continue
		}
		if script.Name != "" {
			sum.Name = script.Name
		}
		sum.Window = script.Window
		sum.Steps = len(FlattenSteps(script.Steps))
		// Validated as the runner would: with its own window selector, so a step
		// that inherits it is not reported as missing one.
		if len(script.Steps) == 0 {
			// The one truth: a script with no steps is not runnable, because that is
			// what the loader says (`LoadScript` refuses it with "has no steps"). It
			// used to be listed `valid: true, steps: 0`, so the listing called runnable
			// a file the CLI then refused to run.
			sum.Error = "script has no steps"
		} else if diags := ValidateScript(script); len(diags) > 0 {
			// The first diagnostic is the one text the pre-move validator returned
			// (validate.go documents why element 0 IS the old error), so
			// `automation-list`'s error column and GET /automation/scripts say
			// exactly what they said before the seam was deleted.
			sum.Error = Legacy(diags[0])
		} else {
			sum.Valid = true
		}
		out = append(out, sum)
	}

	// A total order: name (case-insensitively, the way LoadScript compares), then
	// path. With duplicate `name:` values an unstable sort made the listing order
	// random *between runs*, while LoadScript resolves a name by taking the LAST
	// EqualFold match in that order — so "which file does the name run" disagreed
	// with what the listing showed. Ties now sort by path, and the file that runs
	// is deterministically the one whose path sorts last.
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].File < out[j].File
	})
	return out, nil
}

// FilterValidScripts is the one definition of "which stored scripts would run": it
// keeps the scripts whose Valid agrees with wantValid (true = only runnable,
// false = only the broken ones, which is the debugging question "which script did I
// just break"). It lives next to ListStoredScripts, not in a caller, because both
// `automation-list -valid` and `GET /automation/scripts ?valid=` answer the same
// question — a predicate typed twice is a predicate that drifts.
//
// The result is never nil, so a filtered-to-empty listing marshals as `[]`, not null.
func FilterValidScripts(scripts []ScriptSummary, wantValid bool) []ScriptSummary {
	kept := make([]ScriptSummary, 0, len(scripts))
	for _, s := range scripts {
		if s.Valid == wantValid {
			kept = append(kept, s)
		}
	}
	return kept
}

// FlattenSteps expands a step list so the children of every control-flow step are at
// the top level: used for honest step counts (a loop with three children is four
// steps of work), never for execution.
func FlattenSteps(steps []Step) []Step {
	var out []Step
	for _, s := range steps {
		out = append(out, s)
		out = append(out, FlattenSteps(s.Steps)...)
		out = append(out, FlattenSteps(s.Else)...)
	}
	return out
}

// LoadScript resolves "name" against the configured automations directory, or a path
// to a YAML file anywhere. scriptDir is what relative template paths such as
// `templates/save.png` resolve against: the file's own directory for a path argument,
// the automation dir for a name. Both the CLI (`automation-run`) and the HTTP API go
// through here, so "the script I just ran" means the same thing on either side.
func LoadScript(which, autoDir string) (Script, string, error) {
	if ext := strings.ToLower(filepath.Ext(which)); ext == ".yaml" || ext == ".yml" {
		return loadScriptPath(which)
	}

	// A name is resolved with a read-only scan. This used to go through NewManager,
	// which *seeds* an example YAML into a directory it finds empty — so resolving a
	// name for `GET /automation/exec` or `/automation/validate` wrote files into the
	// user's automations directory from an endpoint documented as pure, and a read-only
	// question changed the state it was asking about (2026-12-02 review). Seeding stays
	// where a human asks for an example: the picker.
	sums, err := ListStoredScripts(autoDir)
	if err != nil {
		return Script{}, "", fmt.Errorf("open %s: %w", autoDir, err)
	}
	var match *ScriptSummary
	var names []string
	for _, s := range sums {
		names = append(names, s.Name)
		if strings.EqualFold(s.Name, which) {
			m := s
			match = &m // the last match wins, as it did against the manager's list
		}
	}
	if match == nil {
		// The YAML `name:` and the file name are both fair ways to address a
		// script ("Auto Save Shopee" vs Auto_Save_Shopee.yaml), and a bot wrapper
		// should not break when someone edits the title line.
		for _, cand := range []string{which + ".yaml", which + ".yml"} {
			path := filepath.Join(autoDir, cand)
			if _, err := os.Stat(path); err == nil {
				return loadScriptPath(path)
			}
		}
		return Script{}, "", fmt.Errorf("no automation named %q in %s (available: %s)",
			which, autoDir, strings.Join(names, ", "))
	}
	// Loading the matched file (rather than trusting the scan) keeps one set of rules
	// for what a runnable script is: a file that stopped parsing between the scan and
	// here says so here, and a script with no steps is refused exactly as the listing
	// reports it.
	return loadScriptPath(match.File)
}

// loadScriptPath reads one script file and reports the directory its relative template
// paths resolve against — its own directory. Every name or path the CLI and the HTTP
// API accept arrives here eventually, so "what counts as a script" has one answer:
// parseable, and with at least one step.
func loadScriptPath(which string) (Script, string, error) {
	path, err := filepath.Abs(which)
	if err != nil {
		return Script{}, "", err
	}
	data, err := ReadFile(path)
	if err != nil {
		return Script{}, "", fmt.Errorf("read script: %w", err)
	}
	var s Script
	if err := yaml.Unmarshal(data, &s); err != nil {
		return Script{}, "", fmt.Errorf("parse %s: %w", path, err)
	}
	if len(s.Steps) == 0 {
		return s, "", fmt.Errorf("%s has no steps", path)
	}
	if s.Name == "" {
		s.Name = filepath.Base(path)
	}
	return s, filepath.Dir(path), nil
}

// SanitizeFileName turns a script's display name into a file name stem: ASCII
// letters, digits, `_` and `-` survive; a space becomes `_`; every other
// character is dropped. An empty (or fully stripped) name becomes "script".
//
// This is Manager.Save's rule, MOVED here verbatim so the GUI's "New script"
// (cmd/autopad project.NewPath) and the CLI's save cannot disagree about what
// `Example Reward Clicker` becomes (Example_Reward_Clicker.yaml). pkg/
// automation/manager.go now forwards here.
func SanitizeFileName(name string) string {
	var res []rune
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			res = append(res, r)
		} else if r == ' ' {
			res = append(res, '_')
		}
	}
	if len(res) == 0 {
		return "script"
	}
	return string(res)
}
