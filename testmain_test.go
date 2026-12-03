package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"zen-cap/pkg/automation"
)

// TestMain is the same hermeticity guard as pkg/automation's (see its
// main_test.go): the HTTP tests here drive `perform`, whose pointer-lock key
// falls back to $DISPLAY for an x11 run that names no display. A shell started
// from the IDE carries DISPLAY=:0, so without this the API tests would create
// lock files in the real $XDG_RUNTIME_DIR and could queue behind the live bot
// for the default 30 s before answering a code that has nothing to do with what
// the test asserts (AGENTS.md: a test must be unable to hurt the machine).
//
// It redirects the LOCK DIRECTORY and CAPS THE WAIT; it does not touch DISPLAY,
// so a test that genuinely needs a screen still finds one. A `-run Live`
// selection is the exception on both counts: that pass is the operator driving
// real input, and the lock is what keeps it off the same mouse a running bot is
// using, so it runs with the production lock path and the production wait.
func TestMain(m *testing.M) {
	if liveRunRequested() {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "zen-cap-pointer-lock-main-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "pointer-lock test dir:", err)
		os.Exit(1)
	}
	restoreDir := automation.SetPointerLockDirForTest(dir)
	restoreWait := automation.SetPointerLockWaitForTest(5 * time.Second)
	code := m.Run()
	restoreWait()
	restoreDir()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// liveRunRequested reports a `-run Live` / `-test.run=Live` selection (go test
// passes the flag to the binary as -test.run=…).
func liveRunRequested() bool {
	for _, a := range os.Args {
		if !strings.HasPrefix(a, "-test.run") && !strings.HasPrefix(a, "-run") {
			continue
		}
		if strings.Contains(a, "Live") {
			return true
		}
	}
	return false
}
