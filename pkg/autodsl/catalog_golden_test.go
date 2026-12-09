package autodsl

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// normalizeCatalogJSON renders a catalog body deterministically: decode to a
// generic value and re-encode with a two-space indent, so golden diffs read
// line-by-line. This MUST stay byte-for-byte the same transformation as
// normalizeCatalogJSON in pkg/automation/catalog_golden_test.go — separate
// modules, so no helper can be shared; TestCatalogGoldenJSON failing with a
// whole-file diff is the symptom of the two having skewed.
func normalizeCatalogJSON(raw []byte) ([]byte, error) {
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// TestCatalogGoldenJSON is the behaviour-preservation gate for the catalog move
// (plan step 4): the JSON this module derives from the moved data must equal,
// byte-for-byte after normalization, the body pkg/automation's CatalogJSON()
// produced before the move (captured by TestWriteCatalogGoldenFile into
// testdata/catalog.golden.json). A failure here means the MOVE changed the
// endpoint body — fix the move, not the golden. Re-baselining the golden is a
// deliberate, reviewed act (plan steps 9/10 add `category` and `enabled`).
func TestCatalogGoldenJSON(t *testing.T) {
	raw, err := CatalogJSON()
	if err != nil {
		t.Fatalf("CatalogJSON: %v", err)
	}
	got, err := normalizeCatalogJSON(raw)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "catalog.golden.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if bytes.Equal(got, want) {
		return
	}
	glines := bytes.Split(got, []byte("\n"))
	wlines := bytes.Split(want, []byte("\n"))
	t.Errorf("catalog golden mismatch: got %d bytes / %d lines, want %d bytes / %d lines",
		len(got), len(glines), len(want), len(wlines))
	n := len(glines)
	if len(wlines) < n {
		n = len(wlines)
	}
	for i := 0; i < n; i++ {
		if !bytes.Equal(glines[i], wlines[i]) {
			t.Errorf("first difference at line %d:\n got: %s\nwant: %s", i+1, glines[i], wlines[i])
			break
		}
	}
}

// TestCatalogRawGoldenJSON is the raw twin of TestCatalogGoldenJSON (review
// R2): catalog.raw.golden.json holds the UNNORMALISED CatalogJSON() bytes, so
// object key order — the order ActionSpec's STRUCT FIELDS are declared in,
// which the map-based normalization sorts away — is pinned too. Plan step 10
// inserting `Category` into ActionSpec must fail HERE and say so, while the
// normalized comparison stays green. pkg/automation compares the same file
// against its own CatalogJSON (TestCatalogRawGoldenMatchesHTTPBody); the two
// modules must keep producing byte-identical bodies (the drift test pins the
// name sets).
//
// Re-baseline (from the repo root, this file's writer lives in pkg/automation):
//
//	UPDATE_CATALOG_GOLDEN=1 go test -run TestWriteCatalogGoldenFile ./pkg/automation/
func TestCatalogRawGoldenJSON(t *testing.T) {
	raw, err := CatalogJSON()
	if err != nil {
		t.Fatalf("CatalogJSON: %v", err)
	}
	got := append(append([]byte{}, raw...), '\n') // the file keeps a trailing newline
	want, err := os.ReadFile(filepath.Join("testdata", "catalog.raw.golden.json"))
	if err != nil {
		t.Fatalf("read raw golden: %v", err)
	}
	if bytes.Equal(got, want) {
		return
	}
	glines := bytes.Split(got, []byte("\n"))
	wlines := bytes.Split(want, []byte("\n"))
	n := len(glines)
	if len(wlines) < n {
		n = len(wlines)
	}
	for i := 0; i < n; i++ {
		if !bytes.Equal(glines[i], wlines[i]) {
			t.Errorf("raw catalog golden mismatch, first difference at line %d:\n got: %s\nwant: %s", i+1, glines[i], wlines[i])
			break
		}
	}
	t.Errorf("%d bytes / %d lines raw, want %d bytes / %d lines — key order (struct field order) is part of this contract; re-baseline only for an intended change with UPDATE_CATALOG_GOLDEN=1 go test -run TestWriteCatalogGoldenFile ./pkg/automation/",
		len(got), len(glines), len(want), len(wlines))
}
