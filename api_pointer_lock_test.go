package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"zen-cap/pkg/automation"
)

// HTTP-layer proof that the cross-process pointer lock (pkg/automation/
// display_lock.go) answers through the SAME wire code as the in-process gate:
// while another holder has the display, POST /automation/exec is 429
// busy_timeout. Headless: the lock directory is redirected to a temp dir, the
// display name is synthetic, and the busy answer must arrive BEFORE the handler
// tries any X connection (it does — perform takes the lock first, and the
// connect that follows is never reached when the lock says busy).

func TestExecAnswersBusyWhileThePointerLockIsHeld(t *testing.T) {
	dir := t.TempDir()
	restore := automation.SetPointerLockDirForTest(dir)
	defer restore()
	t.Setenv("DISPLAY", "") // the request names its display; $DISPLAY stays out

	const display = ":98held"
	release, err := automation.AcquireDisplayLock(context.Background(), display, time.Second)
	if err != nil {
		t.Fatalf("taking the out-of-band lock: %v", err)
	}
	defer release()

	cfg := testConfig()
	cfg.APIPointerLockWaitSeconds = -1 // do not queue: a held pointer answers at once
	a := newAutomationAPI(cfg)
	rec, doc := doJSON(t, a.handleExec, http.MethodPost,
		`{"steps":[{"action":"wait","duration":"1ms"}],"display":":98held"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (%s)", rec.Code, rec.Body.String())
	}
	if doc["code"] != codeBusy {
		t.Errorf("code = %v, want %q — an agent must get ONE code for \"someone else has the pointer\"", doc["code"], codeBusy)
	}
	// The message names the display, the wait and the lock file (the operator
	// follows it to find the holder pid).
	msg, _ := doc["error"].(string)
	if !strings.Contains(msg, display) || !strings.Contains(msg, automation.PointerLockPath(display)) {
		t.Errorf("error %q must name the display and the lock file", msg)
	}
	// The run must not have touched the queue it is not allowed to enter: the
	// in-process gate is still free (it never got taken on this path).
	select {
	case a.inputGate <- struct{}{}:
		<-a.inputGate
	default:
		t.Error("a busy-answered request leaked the in-process gate")
	}
	// And the lock file the HTTP layer used is the redirected one, not a real
	// runtime dir.
	if _, err := os.Stat(automation.PointerLockPath(display)); err != nil {
		t.Errorf("lock file missing under the test dir: %v", err)
	}
}

// The lock must be RELEASED when the run ends: a second exec after the first
// completes must not answer busy. With DISPLAY unset the run itself fails at
// the X connect (503 no_display) — what matters here is that the failure is not
// 429 and that the lock file is free afterwards.
func TestExecReleasesThePointerLockWhenTheRunEnds(t *testing.T) {
	dir := t.TempDir()
	restore := automation.SetPointerLockDirForTest(dir)
	defer restore()
	t.Setenv("DISPLAY", "")

	cfg := testConfig()
	cfg.APIPointerLockWaitSeconds = 5
	a := newAutomationAPI(cfg)
	for i := 0; i < 2; i++ {
		rec, doc := doJSON(t, a.handleExec, http.MethodPost,
			`{"steps":[{"action":"wait","duration":"1ms"}],"display":":98free"}`)
		if rec.Code == http.StatusTooManyRequests {
			b, _ := json.Marshal(doc)
			t.Fatalf("run %d answered busy although no other holder exists: %s", i+1, b)
		}
	}
	// After both runs the display's lock must be acquirable again.
	lock, err := automation.AcquireDisplayLock(context.Background(), ":98free", time.Second)
	if err != nil {
		t.Fatalf("the lock leaked after a finished exec: %v", err)
	}
	lock()
}
