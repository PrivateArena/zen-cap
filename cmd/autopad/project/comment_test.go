package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"autodsl"
)

// comment_test.go — the editor's half of the `comment:` step field: Rows
// carries it (multi-line included, straight from the node), and the text→
// node→Save path writes a note with line breaks as a YAML literal block.

const commentScript = `name: notes
steps:
  - action: wait
    duration: 5s
    comment: |
      Why we wait:
      - scrcpy needs to settle
      - measured: 5s is enough
  - action: log
    message: hello
    comment: one line
  - action: wait
    duration: 1s
`

func openCommentDoc(t *testing.T) (*Document, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.yaml")
	if err := os.WriteFile(path, []byte(commentScript), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := OpenDocument(path, "")
	if err != nil {
		t.Fatalf("OpenDocument: %v", err)
	}
	return d, path
}

func TestRowsCarryStepComments(t *testing.T) {
	d, _ := openCommentDoc(t)
	rows := d.Rows()
	if len(rows) != 3 {
		t.Fatalf("Rows = %d, want 3", len(rows))
	}
	if !strings.HasPrefix(rows[0].Comment, "Why we wait:") || !strings.Contains(rows[0].Comment, "- scrcpy") {
		t.Errorf("rows[0].Comment lost the block scalar: %q", rows[0].Comment)
	}
	if rows[1].Comment != "one line" {
		t.Errorf("rows[1].Comment = %q, want %q", rows[1].Comment, "one line")
	}
	if rows[2].Comment != "" {
		t.Errorf("rows[2].Comment = %q, want empty for a step without one", rows[2].Comment)
	}
	// A note never disturbs the other channels.
	if rows[0].Summary == "" {
		t.Error("Summary must still carry the catalog sentence even with a comment")
	}
}

func TestMultiLineCommentWritesALiteralBlockOnSave(t *testing.T) {
	d, path := openCommentDoc(t)
	text := "new note:\n- first bullet\n- second **bold** bullet"
	ref, err := autodsl.ParseRef("steps[2]")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetFieldRaw(ref, "comment", text); err != nil {
		t.Fatalf("SetFieldRaw: %v", err)
	}
	if err := d.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(saved)
	if !strings.Contains(s, "comment: |-") {
		t.Errorf("no literal block written:\n%s", s)
	}
	if !strings.Contains(s, "- second **bold** bullet") {
		t.Errorf("the note body did not survive verbatim:\n%s", s)
	}
	// Re-open: Rows reads exactly what was typed back.
	again, err := OpenDocument(path, "")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	rows := again.Rows()
	if len(rows) != 3 || rows[2].Comment != text {
		t.Errorf("round trip lost the note: rows=%d, comment=%q", len(rows), rows[2].Comment)
	}
}
