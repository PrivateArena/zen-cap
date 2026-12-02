package automation

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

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

// ListStoredScripts reads every YAML automation in dir and says whether it would run.
// A file that does not parse is still listed — an agent needs to learn about the one
// script it just broke, not have it silently disappear from the listing.
func ListStoredScripts(dir string) ([]ScriptSummary, error) {
	if dir == "" {
		return nil, fmt.Errorf("no automation directory configured")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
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
		sum := ScriptSummary{Name: strings.TrimSuffix(e.Name(), ext), File: path}
		if info, err := e.Info(); err == nil {
			sum.Bytes = info.Size()
			sum.ModTime = info.ModTime()
		}

		data, err := os.ReadFile(path)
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
		if err := ValidateScript(script); err != nil {
			sum.Error = err.Error()
		} else {
			sum.Valid = true
		}
		out = append(out, sum)
	}

	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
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
		path, err := filepath.Abs(which)
		if err != nil {
			return Script{}, "", err
		}
		data, err := os.ReadFile(path)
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

	mgr, err := NewManager(autoDir)
	if err != nil {
		return Script{}, "", fmt.Errorf("open %s: %w", autoDir, err)
	}
	var match *Script
	var names []string
	for _, s := range mgr.GetAll() {
		names = append(names, s.Name)
		if strings.EqualFold(s.Name, which) {
			m := s
			match = &m
		}
	}
	if match == nil {
		// The YAML `name:` and the file name are both fair ways to address a
		// script ("Auto Save Shopee" vs Auto_Save_Shopee.yaml), and a bot wrapper
		// should not break when someone edits the title line.
		for _, cand := range []string{which + ".yaml", which + ".yml"} {
			path := filepath.Join(autoDir, cand)
			if _, err := os.Stat(path); err == nil {
				return LoadScript(path, autoDir)
			}
		}
		return Script{}, "", fmt.Errorf("no automation named %q in %s (available: %s)",
			which, autoDir, strings.Join(names, ", "))
	}
	return *match, autoDir, nil
}
