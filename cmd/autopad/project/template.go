package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"autodsl"
)

// maxTemplateBytes bounds InspectTemplate (plan §10 F8, the AGENTS.md OOM
// precedent): the size is checked against Stat BEFORE any read, and the
// header reader itself (autodsl.TemplateNaturalSize) is bounded again.
const maxTemplateBytes = 2 << 20

// TemplateInfo is the answer about one image reference, produced WITHOUT
// trusting the reference: containment is decided before the first byte is
// read (plan F19).
type TemplateInfo struct {
	Rel     string // slash path relative to baseDir, e.g. "templates/save.png"
	Abs     string // the resolved absolute path (only for display; reads used it after containment)
	W, H    int    // header-declared pixels; 0 when unknown/refused
	Outside bool   // the reference escapes baseDir — nothing was read
	Missing bool   // inside the dir, but no such file
	Err     error  // why W/H are unknown (oversized, not a png, …); nil = fine
}

// InspectTemplate resolves imageRef against baseDir the way the engine does
// (LoadScript's rule: relative to the script's own directory) and reports
// what a scale card may honestly say.
//
// Order of operations, because the ORDER is the security property: resolve →
// containment (filepath.Rel, any ".." escape refused, absolute references
// allowed only when they land INSIDE baseDir) → Stat → size bound → bounded
// header read. A path outside the directory is never opened, never statted —
// the plan's F19 promise is that a wrong `region`/path/name cannot even
// probe the filesystem above the automation dir.
func InspectTemplate(baseDir, imageRef string) TemplateInfo {
	base := filepath.Clean(baseDir)
	// Resolution follows the engine's decodeTemplate (actions.go:1594):
	// absolute references are taken verbatim, relative ones resolve against
	// the script's own directory. The containment test then decides — an
	// ABSOLUTE path outside baseDir is refused here even though the engine
	// would open it: the GUI's promise (plan F19) is that a typo'd path
	// cannot make autopad probe the filesystem above the automation dir.
	abs := imageRef
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(base, imageRef)
	}
	abs = filepath.Clean(abs)
	t := TemplateInfo{Abs: abs}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Outside = true
		t.Err = fmt.Errorf("project: template %q resolves outside %s; it is not read", imageRef, base)
		return t
	}
	t.Rel = filepath.ToSlash(rel)
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Missing = true
			t.Err = err
			return t
		}
		t.Err = err
		return t
	}
	if fi.IsDir() {
		t.Err = fmt.Errorf("project: template %s is a directory", t.Rel)
		return t
	}
	// Bound BEFORE the read (F8): a 4 GiB PNG is refused on its size, not on
	// a failed allocation.
	if fi.Size() > maxTemplateBytes {
		t.Err = fmt.Errorf("project: template %s is %d bytes, over the %d-byte template bound; it is not read",
			t.Rel, fi.Size(), int64(maxTemplateBytes))
		return t
	}
	w, h, err := autodsl.TemplateNaturalSize(abs)
	if err != nil {
		t.Err = err
		return t
	}
	t.W, t.H = w, h
	return t
}

// ScaleCard is the inspector's verdict line: the crop's natural width against
// a scale_ref and the capture width the operator expects to run at. It is
// CheckScale with the template half filled in; a template whose size could
// not be read (Outside/Missing/Err) contributes naturalW=0, which CheckScale
// reports as RenderedW-unknown rather than inventing pixels.
func ScaleCard(t TemplateInfo, scaleRef, captureW int) autodsl.ScaleVerdict {
	return autodsl.CheckScale(scaleRef, t.W, captureW)
}
