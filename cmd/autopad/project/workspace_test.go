package project

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWorkspaceScriptsUsesTheSharedLister(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "ok.yaml"), `name: ok
steps:
  - action: log
    message: hi
`)
	write(t, filepath.Join(dir, "broken.yaml"), "name: broken\nsteps: [\n")
	w, err := OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	sums, err := w.Scripts()
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 2 {
		t.Fatalf("want 2 summaries, got %d", len(sums))
	}
	// The broken file is LISTED (with its error), exactly as automation-list
	// reports it — that shared behaviour is why Scripts() delegates to
	// autodsl.ListStoredScripts instead of re-implementing a scan.
	var broken, ok bool
	for _, s := range sums {
		if s.Name == "broken" {
			broken = true
			if s.Valid || s.Error == "" {
				t.Fatalf("broken script reported valid: %+v", s)
			}
		}
		if s.Name == "ok" {
			ok = true
			if !s.Valid {
				t.Fatalf("ok script reported invalid: %+v", s)
			}
		}
	}
	if !broken || !ok {
		t.Fatalf("listing missed a file: %+v", sums)
	}
}

func TestWorkspaceRefusesMissingDir(t *testing.T) {
	if _, err := OpenWorkspace(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("OpenWorkspace adopted a missing directory")
	}
}

func TestWorkspaceImagesBoundedAndRelative(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "templates"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".hidden"), 0755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "root.PNG"), "x") // extension is case-insensitive
	write(t, filepath.Join(dir, "templates", "save.png"), "x")
	write(t, filepath.Join(dir, "templates", "notes.txt"), "x")
	write(t, filepath.Join(dir, ".hidden", "secret.png"), "x")
	w, err := OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	imgs, err := w.Images()
	if err != nil {
		t.Fatal(err)
	}
	wantBoth := map[string]bool{"root.PNG": false, "templates/save.png": false}
	for _, p := range imgs {
		if strings.HasPrefix(p, "..") {
			t.Fatalf("image path escapes the workspace: %q", p)
		}
		if _, ok := wantBoth[p]; ok {
			wantBoth[p] = true
		}
		if strings.Contains(p, ".hidden") {
			t.Fatalf("dot-directory listed: %q", p)
		}
		if strings.HasSuffix(p, ".txt") {
			t.Fatalf("non-png listed: %q", p)
		}
	}
	for p, seen := range wantBoth {
		if !seen {
			t.Fatalf("%s missing from %v", p, imgs)
		}
	}
	if !sorted(imgs) {
		t.Fatalf("not sorted: %v", imgs)
	}

	// The bound: maxImageListing+50 PNGs on disk ⇒ exactly maxImageListing listed.
	for i := 0; i < maxImageListing+50; i++ {
		write(t, filepath.Join(dir, "templates", "p"+itoa(i)+".png"), "x")
	}
	imgs, err = w.Images()
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != maxImageListing {
		t.Fatalf("listing length = %d, want the bound %d", len(imgs), maxImageListing)
	}
}

func TestWorkspaceNewPathSanitizesAndAvoidsCollisions(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := w.NewPath("Example Reward Clicker")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "Example_Reward_Clicker.yaml" {
		t.Fatalf("sanitized name = %q", filepath.Base(p))
	}
	// The shared rule: the SAME name Manager.Save would write.
	if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	p2, err := w.NewPath("Example Reward Clicker")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p2) != "Example_Reward_Clicker_2.yaml" {
		t.Fatalf("collision suffix = %q, want Example_Reward_Clicker_2.yaml", filepath.Base(p2))
	}
	if _, err := w.NewPath("   "); err == nil {
		t.Fatal("blank name accepted")
	}
}

// --- small helpers shared by this package's tests -------------------------

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func sorted(xs []string) bool {
	for i := 1; i < len(xs); i++ {
		if xs[i-1] > xs[i] {
			return false
		}
	}
	return true
}

func itoa(i int) string { return strconv.Itoa(i) }

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}
