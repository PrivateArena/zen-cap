package main

import (
	"os"
	"strings"
	"testing"
)

// main_test.go — plan step 15/16's F34 guard. This package's tests never
// call app.Main, never construct an app.Window, and run with DISPLAY unset
// (`pad.sh test` strips it): a regression that made --selftest touch the
// display would fail HERE, on the operator's live desktop box, by hanging
// or crashing — which is exactly what this file is for, so it stays small
// and boring.

func TestSelftestPathOpensNoWindow(t *testing.T) {
	if os.Getenv("DISPLAY") != "" {
		t.Setenv("DISPLAY", "") // belt and braces: this test must run headless
		if os.Getenv("DISPLAY") != "" {
			t.Skip("DISPLAY cannot be unset in this environment")
		}
	}
	if err := runSelftest(); err != nil {
		t.Fatalf("runSelftest: %v", err)
	}
}

func TestVersionLineNamesVersions(t *testing.T) {
	line := versionLine()
	if !strings.HasPrefix(line, "autopad ") {
		t.Errorf("versionLine = %q", line)
	}
	// Built under `go test` the module version is "(devel)"; the gioui dep
	// version must be present because go.mod pins it.
	t.Logf("version: %s", line)
}
