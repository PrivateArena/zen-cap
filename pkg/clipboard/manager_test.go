package clipboard

import (
	"os"
	"path/filepath"
	"testing"

	"zen-cap/pkg/config"
)

// TestMain keeps the suite off the user's desktop. PasteFromSlot notifies on an empty
// slot, and a notification is a notify-send on the session bus — which `env -u DISPLAY`
// does not remove, so a headless run still reaches the real daemon (AGENTS.md:
// "Headless is not inert"; a loop of it exhausted the bus on 2026-12-02).
func TestMain(m *testing.M) {
	config.NotificationsDisabled = true
	os.Exit(m.Run())
}

func TestClipboardManagerMode(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "zencap-clip-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := &config.Config{
		ClipboardSessionFile: filepath.Join(tmpDir, "session.json"),
		SnippetMode:          "type",
	}

	mgr, err := NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	if mgr.cfg.SnippetMode != "type" {
		t.Errorf("expected SnippetMode 'type', got %s", mgr.cfg.SnippetMode)
	}

	// Test paste from empty slot should not crash or fail unexpectedly
	mgr.PasteFromSlot(0)
}
