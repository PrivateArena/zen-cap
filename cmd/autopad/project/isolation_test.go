package project

import (
	"strings"
	"testing"
)

// TestAutopadImportsOnlyAllowedModules is the human-readable twin of plan
// F26's `go list -deps ./... | grep -c zen-cap == 0`: it parses every .go
// file of the cmd/autopad module and refuses any import outside the allow
// list. The point is the guarantee the GUI inherits: this binary can never
// link zen-cap (and therefore never needs libav* at exec time), and the
// model layer (project/) additionally never imports gioui.org.
func TestAutopadImportsOnlyAllowedModules(t *testing.T) {
	const allowed = "autodsl gioui.org github.com/gunir/gio-select golang.org/x/image gopkg.in/yaml.v3"
	imports, err := importedModules("..")
	if err != nil {
		t.Fatalf("scanning the module: %v", err)
	}
	if len(imports) == 0 {
		t.Fatal("import scan found nothing — the walker is broken, not the imports")
	}
	for path := range imports {
		if strings.HasPrefix(path, "zen-cap/") || path == "zen-cap" {
			t.Errorf("FORBIDDEN import %q: the autopad module must not depend on zen-cap (cgo/FFmpeg leak, plan F26)", path)
			continue
		}
		if isStdlibPath(path) {
			continue
		}
		ok := false
		for _, a := range strings.Fields(allowed) {
			if path == a || strings.HasPrefix(path, a+"/") {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("import %q is outside the allow list (%s)", path, allowed)
		}
	}
}

// TestProjectDoesNotImportGio: the split this whole package exists for —
// project/ is the model, ui/ is the paint. A gioui.org import reaching
// project/ means rendering decisions leaked into the model.
func TestProjectDoesNotImportGio(t *testing.T) {
	imports, err := importedModules(".")
	if err != nil {
		t.Fatal(err)
	}
	for path := range imports {
		if path == "gioui.org" || strings.HasPrefix(path, "gioui.org/") {
			t.Errorf("project/ imports %q; the model layer must stay Gio-free", path)
		}
	}
}
