// shutdown_test.go — the FM31 gate: POST /shutdown releases a parked
// GET /events/wait in milliseconds (not after its 60s ?timeout=), and with
// the run context cancelled and the server closed, runtime.NumGoroutine()
// returns to the baseline — no handler leaks until the timeout, no parked
// waiter holds the process open.
package api

import (
	"encoding/json"
	"net/http"
	"runtime"
	"testing"
	"time"

	"autobox/spec"
)

func waitGoroutines(t *testing.T, baseline int) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var n int
	for {
		runtime.GC()
		n = runtime.NumGoroutine()
		if n <= baseline {
			return n
		}
		if time.Now().After(deadline) {
			return n
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestShutdownReleasesParkedWaiter(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	// Let the environment's goroutines (httptest accept loop, owner loop)
	// settle, then take the baseline.
	time.Sleep(100 * time.Millisecond)
	runtime.GC()
	baseline := runtime.NumGoroutine()

	type waiterResult struct {
		status  int
		body    []byte
		arrived time.Duration // since the waiter started
		err     error
	}
	done := make(chan waiterResult, 1)
	start := make(chan struct{})
	go func() {
		<-start
		t0 := time.Now()
		req, err := http.NewRequest(http.MethodGet, e.srv.URL+"/events/wait?since=0&timeout=60s", nil)
		if err != nil {
			done <- waiterResult{err: err}
			return
		}
		resp, err := e.srv.Client().Do(req)
		if err != nil {
			done <- waiterResult{err: err}
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		done <- waiterResult{status: resp.StatusCode, body: buf[:n], arrived: time.Since(t0)}
	}()
	close(start)
	// Give the waiter time to actually park inside Ring.Wait (it cannot be
	// observed from here; 150 ms is orders of magnitude above the park cost).
	time.Sleep(150 * time.Millisecond)

	t0 := time.Now()
	code, raw := e.doJSON(http.MethodPost, "/shutdown", nil, nil)
	shutdownTook := time.Since(t0)
	if code != http.StatusOK {
		t.Fatalf("POST /shutdown: %d %s", code, raw)
	}

	var w waiterResult
	select {
	case w = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("parked /events/wait was NOT released by POST /shutdown (FM31)")
	}
	if w.err != nil {
		t.Fatalf("waiter request: %v", w.err)
	}
	release := w.arrived - 150*time.Millisecond - shutdownTook // time between shutdown and the waiter waking
	t.Logf("FM31: shutdown reply took %v; parked waiter returned %v after start (status %d, body %s) -> released in ~%v",
		shutdownTook, w.arrived, w.status, w.body, release.Milliseconds())
	if w.arrived > 5*time.Second {
		t.Errorf("waiter took %v to return — must be milliseconds after shutdown", w.arrived)
	}
	if w.status != http.StatusServiceUnavailable {
		var eb map[string]any
		_ = json.Unmarshal(w.body, &eb)
		t.Logf("waiter status %d body %s", w.status, w.body)
	}

	// The run context was cancelled by POST /shutdown: the owner loop ends.
	select {
	case err := <-e.runErr:
		if err != nil {
			t.Logf("Run returned %v (expected: context cancelled)", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("sandbox.Run did not end after POST /shutdown cancelled the context")
	}
	e.srv.Close()

	final := waitGoroutines(t, baseline)
	t.Logf("FM31 goroutines: baseline %d, final %d", baseline, final)
	if final > baseline {
		t.Errorf("goroutine leak: baseline %d, final %d", baseline, final)
	}
}
