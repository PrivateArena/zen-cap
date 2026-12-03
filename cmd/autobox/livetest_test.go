package main

// livetest_test.go — the SINGLE home of the Live-test guard (blueprint
// row 34). Every Live test in this module lives in a package main test file
// (live_xwindow_test.go now, live_e2e_test.go in later steps) so this guard
// exists exactly once and no import cycle is possible.
//
// The rule it enforces (AGENTS.md, FM26): a Live test must NEVER touch the
// operator's desktop. $DISPLAY empty, ":0" or ":0.0" (or any display whose
// number is 0) → t.Skip before a single X call. A display whose socket is
// missing → t.Skip too, so the suite is green on a machine with no scratch
// Xvfb running.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jezek/xgb"
)

// liveMu serialises the Live tests process-wide: they share one Xvfb and the
// SAME virtual pointer/keyboard, so two concurrent Live tests would steal
// each other's focus and pointer position. (A package-level mutex in a TEST
// file is not the forbidden shipped-code global state — §2.3 targets the
// binary; row 34 explicitly asks for a process-wide mutex here.)
var liveMu sync.Mutex

// liveLock takes liveMu for the duration of the test (released in Cleanup).
func liveLock(t *testing.T) {
	t.Helper()
	liveMu.Lock()
	t.Cleanup(liveMu.Unlock)
}

// displayNum extracts the display NUMBER from any DISPLAY syntax: ":99",
// ":99.0", "host:99", "host:99.1", "unix:99". ok=false when unparseable.
func displayNum(display string) (int, bool) {
	i := strings.LastIndex(display, ":")
	if i < 0 {
		return 0, false
	}
	rest := display[i+1:]
	if j := strings.Index(rest, "."); j >= 0 {
		rest = rest[:j]
	}
	n, err := strconv.Atoi(rest)
	if err != nil {
		return 0, false
	}
	return n, true
}

// requireScratchDisplay returns the normalised display (":99") or SKIPS:
// empty $DISPLAY, display number 0 (the operator's real desktop — this trip
// happens BEFORE any X connection is opened, so a guarded run can never move
// the real pointer), or a missing /tmp/.X11-unix/X<n> socket.
func requireScratchDisplay(t *testing.T) string {
	t.Helper()
	d := os.Getenv("DISPLAY")
	if d == "" {
		t.Skip("live test skipped: $DISPLAY unset (headless run)")
	}
	n, ok := displayNum(d)
	if !ok {
		t.Skipf("live test skipped: cannot parse DISPLAY %q", d)
	}
	if n == 0 {
		t.Skipf("live test skipped: DISPLAY %q is the operator's real desktop (display 0); Live tests run only on a scratch display such as :99 (plan FM26, row 34)", d)
	}
	sock := filepath.Join("/tmp/.X11-unix", fmt.Sprintf("X%d", n))
	if _, err := os.Stat(sock); err != nil {
		t.Skipf("live test skipped: display %q has no socket %s (start it with ./xvfb.sh up)", d, sock)
	}
	return fmt.Sprintf(":%d", n)
}

// displayReachable tries a few times: Xvfb resets a connect that lands while
// it is still tearing down a previous client (measured, see connectWithRetry
// in xwindow/window.go), and a false "unreachable" here would make a test
// try to start a server that is already up.
func displayReachable(display string) bool {
	for i := 0; i < 5; i++ {
		if c, err := xgb.NewConnDisplay(display); err == nil {
			c.Close()
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// startXvfbIfAbsent brings up the scratch display via ./xvfb.sh when it is
// not reachable. Test-only exec of a SCRIPT is fine — what the plan forbids
// (FM29) is exec of os.Executable() (self-re-exec).
func startXvfbIfAbsent(t *testing.T, display string) {
	t.Helper()
	n, ok := displayNum(display)
	if !ok || n == 0 {
		t.Fatalf("startXvfbIfAbsent: refusing display %q", display)
	}
	sock := filepath.Join("/tmp/.X11-unix", fmt.Sprintf("X%d", n))
	if _, err := os.Stat(sock); err == nil && displayReachable(display) { // reachable: done
		return
	}
	cmd := exec.Command("./xvfb.sh", "up")
	cmd.Env = append(os.Environ(), "BOX_DISPLAY="+display)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("cannot start Xvfb on %s via ./xvfb.sh: %v\n%s", display, err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, cerr := xgb.NewConnDisplay(display); cerr == nil {
			c.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Skipf("Xvfb on %s started but not reachable in time", display)
}

// ensureScratchDisplay is the one-call preamble every Live test uses:
// guard, serialise, make sure :99 exists. It returns the normalised display.
func ensureScratchDisplay(t *testing.T) string {
	t.Helper()
	liveLock(t)
	display := requireScratchDisplay(t)
	startXvfbIfAbsent(t, display)
	return display
}
