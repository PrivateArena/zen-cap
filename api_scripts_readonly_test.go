package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestScriptEndpointsStayReadOnlyOnAnEmptyAutomationsDir pins the read-only promise the
// two pure endpoints make in their own comments ("a malformed request is refused before
// it opens an X connection, moves the pointer, or reads a template"). Resolving a script
// name used to go through automation.NewManager, which seeds an example YAML into a
// directory it finds empty — so asking these endpoints a question created files in the
// user's automations directory (2026-12-02 review).
//
// It also records what they answer now, because that is the visible half of the change:
// an empty directory is empty, and the example script is no longer invented on demand.
func TestScriptEndpointsStayReadOnlyOnAnEmptyAutomationsDir(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig()
	cfg.AutomationDir = dir
	a := newAutomationAPI(cfg)

	remainEmpty := func(what string) {
		t.Helper()
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if len(entries) != 0 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("%s wrote into the automations directory: %v", what, names)
		}
	}

	rec, doc := doJSON(t, a.handleValidate, http.MethodPost, `{"script":"Example Reward Clicker"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /automation/validate on an empty dir = %d, want 400 (%v)", rec.Code, doc["error"])
	}
	if msg, _ := doc["error"].(string); !strings.Contains(msg, "no automation named") {
		t.Errorf("validate said %q, want the missing script named as missing", msg)
	}
	remainEmpty("POST /automation/validate")

	rec, doc = doJSON(t, a.handleExec, http.MethodPost, `{"script":"Example Reward Clicker"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /automation/exec on an empty dir = %d, want 400 (%v)", rec.Code, doc["error"])
	}
	if msg, _ := doc["error"].(string); !strings.Contains(msg, "no automation named") {
		t.Errorf("exec said %q, want the missing script named as missing", msg)
	}
	remainEmpty("POST /automation/exec")

	// GET /automation/scripts answers the same question with an empty list, and still
	// writes nothing.
	rec, doc = doJSON(t, a.handleScripts, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /automation/scripts = %d, want 200", rec.Code)
	}
	if got, _ := doc["count"].(float64); got != 0 {
		t.Errorf("count = %v, want 0 for an empty directory", got)
	}
	if listed, _ := doc["scripts"].([]interface{}); len(listed) != 0 {
		t.Errorf("the listing invented scripts: %v", listed)
	}
	remainEmpty("GET /automation/scripts")
}
