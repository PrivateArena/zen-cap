// Package assets is the backing store of the `autobox://` scheme (blueprint
// row 40). Every sample image and sample spec ships inside the binary via
// //go:embed, so `autobox` boots a real board from an empty directory with no
// repo checkout and no --images-root (§1 boundary rule: no runtime read of
// any path outside cmd/autobox unless the operator passes it explicitly).
//
// The name space is relative to this directory, e.g. "imgs/shopee_plate_372.png";
// the `autobox://imgs/x.png` scheme maps onto it by stripping the scheme.
// The image files themselves are DATA copied in at dev time by
// ../make_assets.sh (row 41) — this package never reads the parent tree.
package assets

import (
	"embed"
	"io"
	"io/fs"
	"strings"
)

// FS holds imgs/ and specs/ as committed at build time.
//
//go:embed imgs specs
var FS embed.FS

// schemePrefix is the `autobox://` scheme of §4.2/§4.3; Open and Exists accept
// both "imgs/x.png" and "autobox://imgs/x.png" and treat them identically.
const schemePrefix = "autobox://"

// normalize strips the scheme (if present) and any leading "./" so all three
// spellings address the same embedded name.
func normalize(name string) string {
	return strings.TrimPrefix(strings.TrimPrefix(name, schemePrefix), "./")
}

// Names returns every embedded asset path relative to assets/, sorted (fs.WalkDir
// is lexical), e.g. "imgs/grid_sprite.png", "specs/shopee_plate.yaml".
// Directories themselves are not listed.
func Names() []string {
	var out []string
	_ = fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." || d.IsDir() {
			return nil // errors are impossible on a validated embed; ignore defensively
		}
		out = append(out, p)
		return nil
	})
	return out
}

// Open returns a reader for an embedded asset by name ("imgs/x.png" or
// "autobox://imgs/x.png"). Missing names yield an fs.ErrNotExist error whose
// message lists the requested name, per FM32's "name what does not exist"
// discipline (the full listing lives with the callers in later rows).
func Open(name string) (io.ReadCloser, error) {
	return FS.Open(normalize(name))
}

// Exists reports whether name is an embedded asset (and not a directory).
func Exists(name string) bool {
	fi, err := fs.Stat(FS, normalize(name))
	return err == nil && !fi.IsDir()
}
