package project

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

// importedModules walks the Go module rooted at root and returns the set of
// every import path its own .go files name (tests included — a test that
// imports zen-cap is exactly the leak this guards). Files are read with
// go/parser in ImportsOnly mode: no type-checking and no build-constraint
// evaluation, so a gioui.org file that needs cgo still reports its imports.
func importedModules(root string) (map[string]bool, error) {
	out := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (name == "out" || strings.HasPrefix(name, ".")) {
				return fs.SkipDir // built artefacts are not module source
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			out[path] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// isStdlibPath is the cheap, toolchain-free stdlib test: every non-stdlib
// module path this repository deals with has a dot in its first element
// (gioui.org, golang.org, github.com, gopkg.in, autodsl's import is the exact
// module name and is checked by the caller BEFORE this). A first element
// without a dot ("os", "path/filepath", "crypto/sha256") is stdlib.
func isStdlibPath(importPath string) bool {
	first := importPath
	if i := strings.Index(importPath, "/"); i >= 0 {
		first = importPath[:i]
	}
	return !strings.Contains(first, ".")
}
