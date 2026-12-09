package automation

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// catalogGoldenPath is the byte-for-byte contract for the body of
// GET /automation/actions across the catalog move into pkg/autodsl (plan step
// 4). It lives in the DSL module's testdata because pkg/autodsl/catalog_golden_test.go
// (TestCatalogGoldenJSON) re-derives it from the moved code and compares.
//
// TestCatalogGoldenMatchesHTTPBody below repeats the comparison IN THE ROOT
// MODULE, because the nested module is not part of `go test ./...` — without
// that copy no command the repo runs ever executed the golden (review R1).
const catalogGoldenPath = "../autodsl/testdata/catalog.golden.json"

// catalogRawGoldenPath holds the RAW CatalogJSON() bytes — the exact response
// body, key order included. The normalized golden decodes through
// map[string]interface{}, which sorts every object key, so an ActionSpec
// STRUCT-FIELD REORDER (e.g. inserting `Category` at plan step 10) changes
// the HTTP bytes invisibly to it; this golden is what catches that (review R2).
const catalogRawGoldenPath = "../autodsl/testdata/catalog.raw.golden.json"

// normalizeCatalogJSON renders a CatalogJSON() body deterministically: decode
// to a generic value and re-encode with a two-space indent, so future golden
// diffs are readable line-by-line. pkg/autodsl repeats this exact function
// (different module, so it cannot import a test helper); if one changes, the
// other must change with it — TestCatalogGoldenJSON is what catches a skew.
func normalizeCatalogJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("the catalog body is not valid JSON: %v", err)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("re-encoding the catalog: %v", err)
	}
	return append(out, '\n')
}

// TestWriteCatalogGoldenFile rewrites the golden file. It runs only when
// UPDATE_CATALOG_GOLDEN=1 is set: a test must be unable to hurt the machine,
// and silently rewriting the contract on every run would defeat the comparison
// in pkg/autodsl. Re-baseline deliberately (plan steps 9/10 add `category` and
// `enabled` and re-baseline with a reviewed diff):
//
//	UPDATE_CATALOG_GOLDEN=1 go test -run TestWriteCatalogGoldenFile ./pkg/automation/
func TestWriteCatalogGoldenFile(t *testing.T) {
	if os.Getenv("UPDATE_CATALOG_GOLDEN") != "1" {
		t.Skip("set UPDATE_CATALOG_GOLDEN=1 to rewrite the catalog golden file")
	}
	raw, err := CatalogJSON()
	if err != nil {
		t.Fatalf("CatalogJSON: %v", err)
	}
	out := normalizeCatalogJSON(t, raw)
	path := filepath.Clean(catalogGoldenPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Logf("wrote %s (%d bytes)", path, len(out))

	rawPath := filepath.Clean(catalogRawGoldenPath)
	if err := os.WriteFile(rawPath, append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", rawPath, err)
	}
	t.Logf("wrote %s (%d bytes)", rawPath, len(raw)+1)
}

// goldenMismatchDiff reports the first differing line, so a failure says where
// the body moved without pasting 40 KiB into the log.
func goldenMismatchDiff(t *testing.T, got, want []byte, path string) {
	t.Helper()
	gl := bytes.Split(got, []byte("\n"))
	wl := bytes.Split(want, []byte("\n"))
	n := len(gl)
	if len(wl) < n {
		n = len(wl)
	}
	for i := 0; i < n; i++ {
		if !bytes.Equal(gl[i], wl[i]) {
			t.Errorf("first difference at line %d:\n got: %s\nwant: %s", i+1, gl[i], wl[i])
			return
		}
	}
	if len(gl) != len(wl) {
		t.Errorf("got %d lines, want %d lines (common prefix identical)", len(gl), len(wl))
	} else {
		t.Errorf("%s: %d bytes vs %d bytes, no line difference found", path, len(got), len(want))
	}
}

// TestCatalogGoldenMatchesHTTPBody is the root-module half of review finding
// R1: the golden lives in pkg/autodsl/testdata and its TestCatalogGoldenJSON
// is never executed by `go test ./...` (nested module), so WITHOUT this test
// deleting a documented non-read field left the entire root suite green. This
// builds the exact body GET /automation/actions answers with, applies the SAME
// normalization the writer uses, and compares byte-for-byte.
func TestCatalogGoldenMatchesHTTPBody(t *testing.T) {
	raw, err := CatalogJSON()
	if err != nil {
		t.Fatalf("CatalogJSON: %v", err)
	}
	got := normalizeCatalogJSON(t, raw)
	want, err := os.ReadFile(filepath.Clean(catalogGoldenPath))
	if err != nil {
		t.Fatalf("read %s: %v", catalogGoldenPath, err)
	}
	if !bytes.Equal(got, want) {
		goldenMismatchDiff(t, got, want, catalogGoldenPath)
		t.Errorf("%s no longer matches the body of GET /automation/actions. If the change is INTENDED (a reviewed catalog edit — R3, step 10, step 11…), re-baseline with:\n\tUPDATE_CATALOG_GOLDEN=1 go test -run TestWriteCatalogGoldenFile ./pkg/automation/\nOtherwise fix the catalog, not the golden.", catalogGoldenPath)
	}
}

// TestCatalogRawGoldenMatchesHTTPBody is review finding R2: the normalized
// golden cannot see OBJECT KEY ORDER (json.Unmarshal into map[string]interface{}
// then MarshalIndent sorts every key), so an ActionSpec/FieldSpec struct-field
// reorder — plan step 10 inserting `Category`, for instance — changes the HTTP
// bytes invisibly to it. This compares the RAW CatalogJSON() output against
// catalog.raw.golden.json, key order and all.
func TestCatalogRawGoldenMatchesHTTPBody(t *testing.T) {
	raw, err := CatalogJSON()
	if err != nil {
		t.Fatalf("CatalogJSON: %v", err)
	}
	got := append(append([]byte{}, raw...), '\n') // the file keeps a trailing newline
	want, err := os.ReadFile(filepath.Clean(catalogRawGoldenPath))
	if err != nil {
		t.Fatalf("read %s: %v", catalogRawGoldenPath, err)
	}
	if !bytes.Equal(got, want) {
		goldenMismatchDiff(t, got, want, catalogRawGoldenPath)
		t.Errorf("%s no longer matches the RAW bytes of GET /automation/actions (key order, not just content — the normalized test passing while this fails means a STRUCT FIELD was reordered). If intended, re-baseline with:\n\tUPDATE_CATALOG_GOLDEN=1 go test -run TestWriteCatalogGoldenFile ./pkg/automation/", catalogRawGoldenPath)
	}
}
