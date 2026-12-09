package project

// The portable settings location: config.json BESIDE THE EXECUTABLE first, then
// the working directory, then $XDG_CONFIG_HOME/autopad/config.json — the same
// three-layer rule zen-def and zen-ufw follow, so one folder holds the binary
// and its settings and the pair can be copied to another machine. Whatever file
// was read is the file a change is written back to.
//
// The guard this file exists for: zen-cap has its OWN config.json at the
// repository root (hotkeys, recorder, transform_rules …) and that root is a
// plausible working directory for this editor — `DetectAutomationDir` above
// depends on it. So a candidate is used, read OR written, only when it names at
// least one key autopad writes; a file that names none of them is skipped by
// name and is never overwritten. Saving a Config marshals the whole struct, so
// one careless write would erase the service's settings.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// ConfigFileName is the file looked for in each candidate directory.
const ConfigFileName = "config.json"

// PortableLock, when present beside the executable, keeps the settings inside
// that folder: the user's config directory is then neither read nor written.
// The same marker zen-def and zen-ufw honour, so one habit moves all three apps.
const PortableLock = "portable.dat"

// autopadKeys are the top-level JSON keys Config writes, i.e. the fingerprints
// that mark a config.json as THIS program's. The list is derived from Config's
// own json tags so a new field cannot be forgotten by the ownership test, and
// automation_dir is dropped on purpose: zen-cap's service config has that key
// too, and a file whose only shared key is the one used to find the scripts is
// not evidence of ownership. TestAutopadKeysAreConfigsOwnKeys pins both halves.
var autopadKeys = configKeyFingerprint()

func configKeyFingerprint() []string {
	var out []string
	t := reflect.TypeOf(Config{})
	for i := 0; i < t.NumField(); i++ {
		tag := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if tag == "" || tag == "-" || tag == "automation_dir" {
			continue
		}
		out = append(out, tag)
	}
	sort.Strings(out)
	return out
}

// configOwner is the verdict on one candidate path: what may be done with it.
type configOwner int

const (
	ownerAbsent configOwner = iota // nothing there: autopad may create it
	ownerBlank                     // empty, or {}: autopad's file, nothing typed in yet
	ownerOurs                      // a JSON object naming at least one autopad key
	ownerTheirs                    // a JSON object whose keys are none of autopad's
	ownerBroken                    // not a JSON object: read it as an error, never overwrite it
)

// inspectConfigFile answers what may be done with the file at path. The error
// is non-nil only when the file exists and could not be read at all (the
// bounded-read refusal, a directory, a permission problem) — which counts as
// "do not touch", never as "absent".
func inspectConfigFile(path string) (configOwner, error) {
	data, err := readBounded(path, maxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ownerAbsent, nil
		}
		return ownerBroken, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return ownerBlank, nil
	}
	keys, err := jsonKeySet(data)
	if err != nil {
		return ownerBroken, nil // LoadConfig reports the parse failure itself
	}
	switch {
	case len(keys) == 0:
		return ownerBlank, nil
	case keys.namesAutopad():
		return ownerOurs, nil
	default:
		return ownerTheirs, nil
	}
}

// jsonKeySet is the top-level key set of a config file's JSON object, or an
// error when the bytes are not one. map[string]json.RawMessage is deliberate:
// the values are not decoded here, because a candidate whose "splits" is a
// string is still recognisably not autopad's file (or is, and LoadConfig will
// say which value is wrong).
func jsonKeySet(data []byte) (keySet, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return keySet(m), nil
}

type keySet map[string]json.RawMessage

func (k keySet) namesAutopad() bool {
	for _, want := range autopadKeys {
		if _, ok := k[want]; ok {
			return true
		}
	}
	return false
}

// BinaryDir is the folder the running executable lives in, which is the
// portable config's home. Symlinks are resolved, so a launcher link does not
// send the search to the directory of the link's target; and a binary INSIDE the
// system temp folder — `go run`, or a test binary — falls back to the working
// directory, which is where the source being run lives.
//
// The test is containment in filepath.Clean(os.TempDir()), not "the path contains
// go-build" (which would also fire for an install under /opt/go-build/) and not
// a bare string prefix (which would move the settings of an install at /tmp2/app
// to the cwd — the opposite of the promise). The decision is split into
// tempBinary so all three rules are testable without installing a binary.
func BinaryDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	if !tempBinary(dir, os.TempDir()) {
		return dir, nil
	}
	if wd, err := os.Getwd(); err == nil {
		return wd, nil
	}
	return dir, nil
}

// tempBinary reports whether an executable directory is the system temp folder
// or one of its children. tmp == dir is the temp folder itself; a sibling whose
// name merely starts with it (/tmp2, /temporary) is not.
func tempBinary(dir, tmp string) bool {
	if dir == "" || tmp == "" {
		return false
	}
	if dir == tmp {
		return true
	}
	return strings.HasPrefix(dir, filepath.Clean(tmp)+string(os.PathSeparator))
}

// ConfigCandidate is one place config.json may live, and the phrase that
// describes it to the operator.
type ConfigCandidate struct {
	Path  string
	Where string
}

// ConfigCandidates lists the places to try, in priority order: beside the
// binary, then the working directory, then the user's config directory — which
// portable.dat beside the binary removes. Duplicates collapse to the first, most
// specific spelling: the `go run` case, where the fallback makes the binary
// directory the working directory.
func ConfigCandidates(binDir, cwd string) []ConfigCandidate {
	var out []ConfigCandidate
	add := func(dir, where string) {
		if dir == "" {
			return
		}
		p := filepath.Join(dir, ConfigFileName)
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		for _, have := range out {
			if have.Path == p {
				return
			}
		}
		out = append(out, ConfigCandidate{Path: p, Where: where})
	}
	add(binDir, "beside the binary")
	add(cwd, "in the working directory")
	if !portable(binDir) {
		// Without portable.dat beside the binary, the user's config directory is
		// the third place a setting may live; with it, it is not consulted at all.
		if dir := userConfigDir(); dir != "" {
			add(dir, "in the user config directory")
		}
	}
	return out
}

// ResolveConfig picks the config.json to read and write, and says where it came
// from. cliFlag, binDir and cwd are inputs rather than globals so a test can
// stand in for "the folder the binary lives in".
//
// A file that EXISTS wins, in priority order: beside the binary, then the
// working directory, then the user's folder. A file that is not autopad's is
// skipped with a note and the search continues; a file that cannot be parsed
// STOPS it (defaults, loudly, and no overwrite) rather than letting the operator's
// settings be quietly replaced by the next location's. With no file anywhere, the
// answer is the first location that can be WRITTEN — the portable one when the
// binary's folder is writable — so a zoom keypress lands beside the binary.
func ResolveConfig(cliFlag, binDir, cwd string) (path, where string, notes []string) {
	if cliFlag != "" {
		p := cliFlag
		if abs, err := filepath.Abs(p); err == nil {
			p = filepath.Clean(abs)
		}
		return p, "named by --config", notes
	}
	cands := ConfigCandidates(binDir, cwd)
	if portable(binDir) {
		// Said out loud only when it actually costs something: a settings file in
		// the user's directory that this run will neither read nor write.
		if own, _ := inspectConfigFile(DefaultConfigPath()); own == ownerOurs || own == ownerBlank {
			notes = append(notes, fmt.Sprintf(
				"%s beside the binary: settings stay in %s; %s is neither read nor written", PortableLock, binDir, DefaultConfigPath()))
		}
	}
	create := -1 // the first writable location with no file in it yet
	for i, c := range cands {
		own, err := inspectConfigFile(c.Path)
		switch {
		case err != nil:
			return c.Path, c.Where, append(notes, fmt.Sprintf(
				"%s (%s) could not be read (%v): starting on defaults, and it will NOT be overwritten", c.Path, c.Where, err))
		case own == ownerTheirs:
			notes = append(notes, fmt.Sprintf(
				"%s (%s) names no autopad setting: skipped, and never written", c.Path, c.Where))
			continue
		case own == ownerBroken:
			return c.Path, c.Where, append(notes, fmt.Sprintf(
				"%s (%s) is not valid JSON: starting on defaults, and it will NOT be overwritten (fix or delete the file)", c.Path, c.Where))
		case own == ownerAbsent:
			if !writableDir(filepath.Dir(c.Path)) {
				notes = append(notes, fmt.Sprintf(
					"%s (%s) cannot be created there: settings go to the next location", c.Path, c.Where))
				continue
			}
			if create < 0 {
				create = i
			}
			continue
		}
		return c.Path, c.Where, notes // ownerOurs / ownerBlank: the file is the answer
	}
	if create >= 0 {
		return cands[create].Path, cands[create].Where, notes
	}
	if portable(binDir) && len(cands) > 0 {
		// Locked to the binary's folder: name it even when it could not be
		// written, so the save error that follows says which path failed instead
		// of quietly writing the file portable.dat exists to keep untouched.
		return cands[0].Path, cands[0].Where, notes
	}
	// Nothing usable anywhere: name the user location so a failure to save says
	// which path it tried, instead of dropping the file in the cwd.
	return DefaultConfigPath(), "in the user config directory", notes
}

// ResolveConfigPath is ResolveConfig with the real binary directory and the real
// working directory filled in.
func ResolveConfigPath(cliFlag string) (path, where string, notes []string) {
	bin, err := BinaryDir()
	if err != nil {
		bin = ""
	}
	cwd, _ := os.Getwd()
	return ResolveConfig(cliFlag, bin, cwd)
}

// portable reports whether binDir holds the lock that pins the settings to it.
func portable(binDir string) bool {
	if binDir == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(binDir, PortableLock))
	return err == nil && !fi.IsDir()
}

// userConfigDir is the directory DefaultConfigPath lives in, or "" when the
// session has neither XDG_CONFIG_HOME nor HOME to build one from.
func userConfigDir() string {
	if os.Getenv("XDG_CONFIG_HOME") == "" && os.Getenv("HOME") == "" {
		return ""
	}
	return filepath.Dir(DefaultConfigPath())
}

// writableDir reports whether a settings file could be created in dir. The
// owner's write bit is the test — a real probe would mean writing a file in the
// operator's folders on every start, and a read-only mount or an ACL can lie.
// An absent directory counts as writable when its parent is, because Save
// creates it with MkdirAll.
func writableDir(dir string) bool {
	if dir == "" {
		return false
	}
	fi, err := os.Stat(dir)
	if err != nil {
		if p := filepath.Dir(dir); p != dir {
			return writableDir(p)
		}
		return false
	}
	if !fi.IsDir() {
		return false
	}
	return fi.Mode().Perm()&0o200 != 0
}
