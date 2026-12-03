package automation

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMain pins the pointer-lock directory for the WHOLE package. It is the
// hermeticity rule of AGENTS.md applied to the cross-process lock (ITEM 3): a
// test that reaches the lock path must not be able to create files in the real
// $XDG_RUNTIME_DIR, where the developer's live daemon and CLI bot keep their
// locks. Without this, any run whose script names no display falls back to
// pointerLockKey's $DISPLAY lookup (display_lock.go) and lands on the user's
// real session — writing there, and queueing behind whatever is clicking on it.
//
// It deliberately does NOT clear DISPLAY: the `-run Live` tests of this package
// are supposed to find the real screen when the operator runs them on purpose
// (AGENTS.md: run them headless, or on a scratch server).
//
// The one exception is the live run itself. A `-run Live` pass moves the REAL
// pointer, and the pointer lock is precisely what stops it from doing that
// while the Shopee bot is looping on the same display — so when a live pattern
// is requested the redirect is skipped and the test shares the real lock file
// with the daemon and the CLI, which is the whole point of the lock.
//
// Individual tests still call pinTestLockDir (t.TempDir + SetPointerLockDirForTest)
// when they want to look at what their own run left behind; that override nests
// over this one and restores back to it.
func TestMain(m *testing.M) {
	if liveRunRequested() {
		// A live pass keeps the real lock directory, then exits with the result.
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "zen-cap-pointer-lock-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "pointer-lock test dir:", err)
		os.Exit(1)
	}
	restore := SetPointerLockDirForTest(dir)
	code := m.Run()
	restore()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// liveRunRequested reports the `-run Live` / `-test.run=Live` selection the
// operator used (go test passes the flag to the binary as -test.run=…). If the
// pattern mentions Live, some test in this pass will touch the real screen, and
// the lock must stay where the live bot can see it.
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
