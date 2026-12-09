package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"autodsl"
)

// maxImageListing bounds Workspace.Images (plan E2): the listing feeds a
// picker, and a directory with more PNGs than this is not a template folder.
const maxImageListing = 512

// Workspace is the automation directory the editor is pointed at: scripts
// live directly in it, template PNGs under it (conventionally templates/).
type Workspace struct {
	Dir string
}

// OpenWorkspace adopts an existing automation directory. It refuses a missing
// one — the GUI's contract is that the editor edits what the runner reads, so
// silently adopting a typo'd path (or creating a directory the operator never
// asked for) is the wrong convenience.
func OpenWorkspace(dir string) (*Workspace, error) {
	if dir == "" {
		return nil, errors.New("project: no automation directory")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("project: workspace %s: %w", abs, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("project: workspace %s is not a directory", abs)
	}
	return &Workspace{Dir: abs}, nil
}

// Scripts lists the stored scripts WITH their validation verdict, through
// autodsl.ListStoredScripts — the one function the CLI (automation-list)
// also calls, so the GUI and the CLI cannot disagree about what is valid.
func (w *Workspace) Scripts() ([]autodsl.ScriptSummary, error) {
	return autodsl.ListStoredScripts(w.Dir)
}

// Images lists the template PNGs under Dir, as slash-separated paths
// RELATIVE to Dir ("templates/save.png" — exactly what an image step names),
// sorted, bounded by maxImageListing. Dot-directories are skipped; a path
// that cannot be made relative (a symlink out of the tree resolving oddly) is
// skipped rather than listed with a ".." prefix.
func (w *Workspace) Images() ([]string, error) {
	var out []string
	var listErr error
	err := filepath.WalkDir(w.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			listErr = err // report the first traversal failure, keep walking what we can
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != w.Dir && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if len(out) >= maxImageListing {
			return fs.SkipAll
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".png") {
			return nil
		}
		rel, err := filepath.Rel(w.Dir, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil // never escape the workspace in a listing
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, listErr
}

// NewPath returns an UNUSED path for a new script named name: the shared
// autodsl.SanitizeFileName rule (the same one Manager.Save uses, so
// `Example Reward Clicker` is Example_Reward_Clicker.yaml on both sides),
// ".yaml" appended, and on collision "_2", "_3", … until the name is free.
// It does NOT create the file.
func (w *Workspace) NewPath(name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("project: a new script needs a name")
	}
	stem := autodsl.SanitizeFileName(name)
	for i := 1; ; i++ {
		file := stem + ".yaml"
		if i > 1 {
			file = fmt.Sprintf("%s_%d.yaml", stem, i)
		}
		path := filepath.Join(w.Dir, file)
		_, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if i > 1000 { // a collision loop must be able to end
			return "", fmt.Errorf("project: %s is taken by 1000 siblings", stem)
		}
	}
}
