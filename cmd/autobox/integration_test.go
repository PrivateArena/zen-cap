package main

// integration_test.go — the blueprint-row-32 boundary guard (headless, S16).
//
// Two promises, both cheap and both load-bearing for D12 ("autobox is
// self-contained"):
//
//  1. the RUNTIME never reads cmd/autobox/integration/: autobox must boot and
//     -check with that directory deleted. The mechanical half of that promise
//     is "no non-test Go file in this module mentions integration/" — a
//     filepath.Walk would be the stronger test, but a grep over the compiled
//     sources is the honest one: it catches an import, a path constant, or a
//     stray os.Open in the same sweep, and it fails with the file name.
//  2. one artwork, one source of truth: the script's committed
//     templates/save_december_crop.png is BYTE-identical to the embedded asset
//     (and, via make_assets.sh verify, to the upstream automations/templates
//     file). A re-cut upstream must make noise in all three places.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRuntimeNeverReferencesIntegrationDir walks cmd/autobox for NON-TEST Go
// files and asserts none contains "integration/". The integration YAML and its
// own guard test are allowed to live there; the binary is not allowed to look.
func TestRuntimeNeverReferencesIntegrationDir(t *testing.T) {
	var hits []string
	err := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == "integration" || info.Name() == "out" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "integration/") {
			hits = append(hits, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if len(hits) > 0 {
		t.Errorf("non-test Go files reference integration/ (the runtime must not read the zen-cap script dir; D12): %s",
			strings.Join(hits, ", "))
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// TestIntegrationTemplateIsTheEmbeddedAsset pins the copy: the script dir's
// template and assets/imgs/save_december_crop.png are the same bytes.
func TestIntegrationTemplateIsTheEmbeddedAsset(t *testing.T) {
	const (
		upstream = "integration/zen-cap/templates/save_december_crop.png"
		embedded = "assets/imgs/save_december_crop.png"
	)
	a := sha256File(t, upstream)
	b := sha256File(t, embedded)
	if a != b {
		t.Errorf("template drift: %s = %s, %s = %s — one artwork, one source of truth; run ./make_assets.sh copy",
			upstream, a, embedded, b)
	}
}

// TestIntegrationScriptIsPresent guards the row-32 deliverable itself (the
// e2e depends on it; a typo'd path here would silently skip a leg later).
func TestIntegrationScriptIsPresent(t *testing.T) {
	for _, f := range []string{
		"integration/zen-cap/find_and_click.yaml",
		"integration/zen-cap/README.md",
		"integration/zen-cap/templates/save_december_crop.png",
	} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("row 32 file missing: %s (%v)", f, err)
		}
	}
}
