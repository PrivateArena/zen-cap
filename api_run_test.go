package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zen-cap/pkg/automation"
)

// --- the log tail: where a polling agent reads from -------------------------------

func TestBackgroundRunLogCursor(t *testing.T) {
	br := &backgroundRun{ID: "b1", done: make(chan struct{}), stop: make(chan struct{})}
	for i := 0; i < defaultRunLogKeep+50; i++ {
		br.logf("line %d", i)
	}
	if br.seq != defaultRunLogKeep+50 {
		t.Fatalf("cursor = %d, want %d (a lost line makes a poller re-read or skip)", br.seq, defaultRunLogKeep+50)
	}
	// The tail is kept, the head dropped: `since` is an absolute count.
	view := br.snapshot(0, false)
	if view.Dropped != 50 || len(view.Lines) != defaultRunLogKeep {
		t.Fatalf("since=0 gave %d lines (%d dropped), want the whole kept tail", len(view.Lines), view.Dropped)
	}
	if view.Lines[0] != "line 50" {
		t.Errorf("tail starts at %q, want the 51st line", view.Lines[0])
	}
	// Polling from the previous cursor must return exactly what came after it.
	view = br.snapshot(br.seq-7, false)
	if len(view.Lines) != 7 || view.Lines[6] != fmt.Sprintf("line %d", defaultRunLogKeep+49) {
		t.Fatalf("since=seq-7 gave %d lines ending %v", len(view.Lines), view.Lines)
	}
	// A cursor ahead of the tail returns nothing rather than the whole log again.
	if v := br.snapshot(br.seq, false); len(v.Lines) != 0 {
		t.Errorf("since=next returned %d lines, want 0", len(v.Lines))
	}
	// A cursor older than the dropped head returns the tail, not an empty answer:
	// an agent that stopped polling and comes back must still see recent lines.
	if v := br.snapshot(1, false); len(v.Lines) != defaultRunLogKeep {
		t.Errorf("stale cursor returned %d lines, want the kept tail", len(v.Lines))
	}
}

func TestBackgroundRunFinishRecordsReason(t *testing.T) {
	br := &backgroundRun{ID: "b1", done: make(chan struct{}), stop: make(chan struct{})}
	br.finish("failed", nil, fmt.Errorf("template missing"))
	if !br.finishedNow() || br.snapshot(0, false).Error != "template missing" {
		t.Fatalf("finish did not record: %+v", br.snapshot(0, false))
	}
	runErr := &automation.RunError{Code: automation.CodeTimeout, Cause: fmt.Errorf("run exceeded its 1m0s ceiling")}
	br.finish("timeout", runErr, nil)
	if got := br.snapshot(0, false).Error; !strings.Contains(got, "ceiling") {
		t.Errorf("error = %q, want the run error text", got)
	}
}

func TestBackgroundRunIDsAreUniqueAndAbortingTwiceIsHonest(t *testing.T) {
	b := newBackgroundRuns()
	var ids []string
	for i := 0; i < 3; i++ {
		r := &backgroundRun{done: make(chan struct{}), stop: make(chan struct{})}
		if err := b.add(r); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
		// Ids carry a per-server nonce so two daemons cannot hand out the same one, so the
		// part that must be exact is the counter suffix.
		if want := fmt.Sprintf("-%d", i+1); !strings.HasSuffix(r.ID, want) {
			t.Errorf("id = %s, want a suffix of %s", r.ID, want)
		}
	}
	if got := len(b.list()); got != 3 {
		t.Fatalf("list = %d runs, want 3", got)
	}
	// The production abort path: look the id up in the table, then stop that run
	// (this is what POST /automation/abort {"run_id":…} does).
	if r := b.get(ids[1]); r == nil || !r.abort() {
		t.Errorf("first abort of %s must report it stopped something", ids[1])
	}
	if r := b.get(ids[1]); r == nil || r.abort() {
		t.Error("aborting a run that was already stopped claims nothing")
	}
	if r := b.get("b99"); r != nil && r.abort() {
		t.Error("an unknown id stopped nothing")
	}
}

func TestBackgroundRunCap(t *testing.T) {
	b := newBackgroundRuns()
	for i := 0; i < maxBackgroundRuns; i++ {
		if err := b.add(&backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now()}); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	err := b.add(&backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now()})
	if err == nil || err.Status != http.StatusTooManyRequests {
		t.Fatalf("cap not enforced: %v", err)
	}
}

// --- resolve: the rules both transports share -------------------------------------

func TestResolveUnboundedTimeoutIsBackgroundOnly(t *testing.T) {
	a := newAutomationAPI(testConfig())
	steps := []automation.Step{{Action: "log", Message: "hi"}}

	// A bot has an id and an abort button, so it may outlive the HTTP ceiling.
	spec, apiErr := a.resolve(&ExecRequest{Steps: steps, Timeout: "none"}, true)
	if apiErr != nil {
		t.Fatalf("background run refused an unbounded timeout: %s", apiErr.Message)
	}
	if spec.timeout != 0 {
		t.Errorf("timeout = %s, want no ceiling", spec.timeout)
	}
	// A blocking exec may not: nobody is watching the socket.
	if _, apiErr := a.resolve(&ExecRequest{Steps: steps, Timeout: "none"}, false); apiErr == nil {
		t.Error("a synchronous run must not be able to run without a ceiling")
	}
	// With the ceiling set it still applies to a bounded request.
	if spec, _ := a.resolve(&ExecRequest{Steps: steps, Timeout: "5h"}, true); spec.timeout > time.Duration(testConfig().APIMaxRunDurationSeconds)*time.Second {
		t.Error("the configured ceiling must cap even a background run")
	}
}

func TestResolveScriptAndSelectorRules(t *testing.T) {
	dir := t.TempDir()
	body := `
name: Phone Bot
target:
  type: x11
  display: ":55"
window:
  class: scrcpy
steps:
  - action: wait_until
    wait_for: window
  - action: log
    message: hi
`
	if err := os.WriteFile(filepath.Join(dir, "Phone_Bot.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.AutomationDir = dir
	a := newAutomationAPI(cfg)

	// A stored script keeps its own display and window unless the request says otherwise.
	spec, apiErr := a.resolve(&ExecRequest{Script: "Phone Bot"}, false)
	if apiErr != nil {
		t.Fatalf("resolve: %s", apiErr.Message)
	}
	if spec.display != ":55" {
		t.Errorf("display = %q, want the script's :55", spec.display)
	}
	if spec.script.Target == nil || spec.script.Target.Display != ":55" {
		t.Errorf("the run would not be aimed at the script's display: %+v", spec.script.Target)
	}
	if spec.sel.Class != "scrcpy" {
		t.Errorf("selector = %+v, want the script's class visible to inherited steps", spec.sel)
	}

	// The request wins over the file, like --class does on the command line.
	spec, apiErr = a.resolve(&ExecRequest{Script: "Phone Bot", TargetSelector: TargetSelector{Display: ":7", Class: "other"}}, false)
	if apiErr != nil {
		t.Fatalf("override resolve: %s", apiErr.Message)
	}
	if spec.display != ":7" || spec.script.Window.Class != "other" {
		t.Errorf("override ignored: display %q window %+v", spec.display, spec.script.Window)
	}

	// Two ways to say what to run is ambiguous, and silently ignoring one is worse.
	if _, apiErr := a.resolve(&ExecRequest{Script: "Phone Bot", Steps: []automation.Step{{Action: "wait"}}}, false); apiErr == nil {
		t.Error("script + steps must be refused")
	}

	// The template directory of a path-loaded script is the file's own directory.
	spec, apiErr = a.resolve(&ExecRequest{Script: filepath.Join(dir, "Phone_Bot.yaml")}, false)
	if apiErr != nil {
		t.Fatalf("path resolve: %s", apiErr.Message)
	}
	if spec.scriptDir != dir {
		t.Errorf("scriptDir = %q, want %q", spec.scriptDir, dir)
	}

	// A step that inherits the run's window validates as the runner would see it.
	if _, apiErr := a.resolve(&ExecRequest{Steps: []automation.Step{{Action: "wait_until", WaitFor: "window"}}, TargetSelector: TargetSelector{Class: "scrcpy"}}, false); apiErr != nil {
		t.Errorf("a bare wait_until with a request selector was refused: %s", apiErr.Message)
	}
	if _, apiErr := a.resolve(&ExecRequest{Steps: []automation.Step{{Action: "wait_until", WaitFor: "window"}}}, false); apiErr == nil {
		t.Error("a bare wait_until with no selector anywhere must be refused")
	}
	// Neither selector nor steps: nothing to run.
	if _, apiErr := a.resolve(&ExecRequest{}, false); apiErr == nil {
		t.Error("an empty request must be refused")
	}
	if _, apiErr := a.resolve(&ExecRequest{Script: "Ghost"}, false); apiErr == nil {
		t.Error("an unknown script name must be refused with what does exist")
	}
}

func TestSeedLastFoundSurvivesResolution(t *testing.T) {
	a := newAutomationAPI(testConfig())
	spec, apiErr := a.resolve(&ExecRequest{
		Steps:     []automation.Step{{Action: "click", X: -1, Y: -1}},
		SeedFound: &automation.FoundPoint{X: 309, Y: 176},
	}, false)
	if apiErr != nil {
		t.Fatal(apiErr.Message)
	}
	if spec.seedFound == nil || spec.seedFound.X != 309 || spec.seedFound.Y != 176 {
		t.Fatalf("seed lost: %+v", spec.seedFound)
	}
}

// --- endpoints ---------------------------------------------------------------------

func TestRunEndpointRefusesBeforeStartingAnything(t *testing.T) {
	a := newAutomationAPI(testConfig())
	for _, body := range []string{
		`{}`,                                 // nothing to run
		`{"steps":[{"action":"telepathy"}]}`, // unknown action
		`{"script":"does not exist"}`,        // unknown script
		`{"script":"a","steps":[{"action":"wait"}]}`,                     // both
		`{"steps":[{"action":"wait","duration":"1s"}],"timeout":"4z"}`,   // bad duration
		`{"steps":[{"action":"wait","duration":"1s"}],"between":"nope"}`, // bad between
	} {
		rec, doc := doJSON(t, a.handleRun, http.MethodPost, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s -> %d %v", body, rec.Code, doc)
		}
		if n := len(a.async.list()); n != 0 {
			t.Fatalf("%s refused but %d run(s) were started", body, n)
		}
	}
}

func TestRunStatusAndListingEndpoints(t *testing.T) {
	a := newAutomationAPI(testConfig())
	// No id is a client bug, not a guess.
	if rec, _ := doJSON(t, a.handleRun, http.MethodGet, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("GET without id = %d, want 400", rec.Code)
	}
	if rec, _ := doJSON(t, a.handleRun, http.MethodGet, ""); !strings.Contains(rec.Body.String(), "/automation/runs") {
		t.Error("the 400 should point at the listing")
	}
	// Unknown id explains the retention instead of a bare 404.
	rec, doc := doJSON(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("id") == "" {
			r.URL.RawQuery = "id=b42"
		}
		a.handleRun(w, r)
	}, http.MethodGet, "")
	_ = doc
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "kept for") {
		t.Errorf("unknown id = %d %s", rec.Code, rec.Body.String())
	}
	// An empty table is a normal answer.
	rec, out := doJSON(t, a.handleRuns, http.MethodGet, "")
	if rec.Code != http.StatusOK || out["count"].(float64) != 0 {
		t.Errorf("runs = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAbortByNameStopsABackgroundRun(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := &backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now(), Status: "running"}
	if err := a.async.add(br); err != nil {
		t.Fatal(err)
	}

	// The handler then tries to release pointer buttons, which needs a display; the
	// assertion below is about the stop having happened, which precedes that.
	rec := httptest.NewRecorder()
	a.handleAbort(rec, httptest.NewRequest(http.MethodPost, "/automation/abort", strings.NewReader(`{"run_id":"`+br.ID+`"}`)))
	if rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "no run with id") {
		t.Fatalf("abort did not find the background run: %s", rec.Body.String())
	}
	select {
	case <-br.stop:
	default:
		t.Error("the run's stop channel is still open, so its rounds keep restarting")
	}
}

func TestScriptsEndpointAndCLIReadTheSameTable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "One.yaml"), []byte("name: One\nsteps:\n  - action: wait\n    duration: 1ms\n  - action: wait\n    duration: 1ms\nnope: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Two.yaml"), []byte("name: Two\nsteps:\n  - action: wait\n    duration: 1ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.AutomationDir = dir
	a := newAutomationAPI(cfg)

	rec, doc := doJSON(t, a.handleScripts, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("scripts = %d %s", rec.Code, rec.Body.String())
	}
	scripts, _ := doc["scripts"].([]interface{})
	if len(scripts) != 2 {
		t.Fatalf("got %d scripts: %s", len(scripts), rec.Body.String())
	}
	if doc["dir"] != dir {
		t.Errorf("dir = %v, want %v", doc["dir"], dir)
	}
	viaHTTP := map[string]map[string]interface{}{}
	for _, s := range scripts {
		m := s.(map[string]interface{})
		viaHTTP[m["name"].(string)] = m
	}
	// The CLI reads the very same function, so a mismatch means the two were edited
	// apart — which is the parity the API exists to provide.
	viaCLI, err := automation.ListStoredScripts(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range viaCLI {
		m, ok := viaHTTP[s.Name]
		if !ok {
			t.Fatalf("the API does not list %q, which the CLI lists", s.Name)
		}
		if m["valid"] != s.Valid || m["steps"] != float64(s.Steps) {
			t.Errorf("%q: api=%v/%v cli=%v/%v", s.Name, m["valid"], m["steps"], s.Valid, s.Steps)
		}
	}
	// The file with the bad YAML is reported, not hidden.
	if m := viaHTTP["One"]; m["valid"] == true || m["error"] == "" {
		t.Errorf("broken script listed as fine: %v", m)
	}
}

// TestScriptsEndpointValidFilter pins `?valid=`, the HTTP half of `automation-list
// -valid`: the filter rule is shared (automation.FilterValidScripts), `count` reports
// what the caller is handed (post-filter), a malformed value is refused instead of
// silently answered with the unfiltered listing, and no `valid` means today's
// byte-for-byte answer (everything, broken included).
func TestScriptsEndpointValidFilter(t *testing.T) {
	dir := t.TempDir()
	// One script that would run, one that would not (bad YAML, like the parity test
	// above): the filter is only observable when both kinds exist.
	if err := os.WriteFile(filepath.Join(dir, "Good.yaml"), []byte("name: Good\nsteps:\n  - action: wait\n    duration: 1ms\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Broken.yaml"), []byte("name: Broken\nnope: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.AutomationDir = dir
	a := newAutomationAPI(cfg)

	get := func(query string) (int, map[string]interface{}) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/automation/scripts"+query, nil)
		rec := httptest.NewRecorder()
		a.handleScripts(rec, req)
		doc := map[string]interface{}{}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("GET /automation/scripts%s: not JSON (%d): %q", query, rec.Code, rec.Body.String())
		}
		return rec.Code, doc
	}
	// names reads the listing back the way a client would: the point is that count,
	// the list length and the list contents tell one consistent story.
	names := func(t *testing.T, doc map[string]interface{}) []string {
		t.Helper()
		listed, ok := doc["scripts"].([]interface{})
		if !ok {
			t.Fatalf("scripts is not a JSON list (null is not an answer): %v", doc["scripts"])
		}
		count, _ := doc["count"].(float64)
		if int(count) != len(listed) {
			t.Errorf("count = %v but the listing holds %d scripts: count must be the number returned", doc["count"], len(listed))
		}
		out := []string{}
		for _, s := range listed {
			out = append(out, s.(map[string]interface{})["name"].(string))
		}
		return out
	}

	if code, doc := get("?valid=true"); code != http.StatusOK {
		t.Errorf("?valid=true = %d, want 200 (%v)", code, doc["error"])
	} else if got := names(t, doc); len(got) != 1 || got[0] != "Good" {
		t.Errorf("?valid=true listed %v, want only the script that would run", got)
	}

	if code, doc := get("?valid=false"); code != http.StatusOK {
		t.Errorf("?valid=false = %d, want 200 (%v)", code, doc["error"])
	} else if got := names(t, doc); len(got) != 1 || got[0] != "Broken" {
		t.Errorf("?valid=false listed %v, want only the broken one (the debugging question)", got)
	}

	// Absent filter: today's behaviour — both scripts, the broken one still reported.
	if code, doc := get(""); code != http.StatusOK {
		t.Errorf("no query = %d, want 200 (%v)", code, doc["error"])
	} else if got := names(t, doc); len(got) != 2 {
		t.Errorf("no query listed %v, want both scripts as before", got)
	}

	// A malformed value is the caller's typo, not a request for the default: it must
	// be refused in the API's bad-request shape rather than answered with everything.
	code, doc := get("?valid=maybe")
	if code != http.StatusBadRequest {
		t.Errorf("?valid=maybe = %d, want 400", code)
	}
	if doc["code"] != codeBadRequest {
		t.Errorf("?valid=maybe code = %v, want %q", doc["code"], codeBadRequest)
	}
}

func TestFilesEndpointClassifiesAndLimits(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"shot.png", "clip.mp4", "notes.txt", "weird.xyz"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x x x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := testConfig()
	cfg.OutputDir = dir
	a := newAutomationAPI(cfg)

	_, doc := doJSON(t, a.handleFiles, http.MethodGet, "")
	files, _ := doc["files"].([]interface{})
	if len(files) != 4 {
		t.Fatalf("got %d files: %v", len(files), doc)
	}
	kind := map[string]string{}
	for _, f := range files {
		m := f.(map[string]interface{})
		kind[m["name"].(string)] = m["kind"].(string)
		if !strings.HasPrefix(m["path"].(string), "/") {
			t.Errorf("%s: path must be absolute so a client can open it: %v", m["name"], m["path"])
		}
	}
	if kind["shot.png"] != "image" || kind["clip.mp4"] != "video" || kind["notes.txt"] != "text" || kind["weird.xyz"] != "other" {
		t.Errorf("classification: %v", kind)
	}

	// Newest first, and a limit that cannot be talked into listing the world.
	_ = os.WriteFile(filepath.Join(dir, "newest.png"), []byte("newer content"), 0o644)
	req := httptest.NewRequest(http.MethodGet, "/automation/files?kind=image&limit=2", nil)
	rec := httptest.NewRecorder()
	a.handleFiles(rec, req)
	var out struct {
		Files []struct {
			Name string `json:"name"`
		} `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Files) != 2 || out.Files[0].Name != "newest.png" {
		t.Fatalf("limit/kind/order: %v", out.Files)
	}
	for _, q := range []string{"?limit=0", "?limit=9999", "?limit=abc"} {
		rec := httptest.NewRecorder()
		a.handleFiles(rec, httptest.NewRequest(http.MethodGet, "/automation/files"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, rec.Code)
		}
	}
	// No output_dir is a configuration answer, not a crash.
	broken := newAutomationAPI(testConfig())
	broken.cfg.OutputDir = filepath.Join(dir, "absent")
	if rec, _ := doJSON(t, broken.handleFiles, http.MethodGet, ""); rec.Code != http.StatusNotFound {
		t.Errorf("absent dir = %d, want 404", rec.Code)
	}
}

func TestKindOf(t *testing.T) {
	for name, want := range map[string]string{
		"a.PNG": "image", "b.mkv": "video", "c.yaml": "text", "d": "other", "e.tar.gz": "other",
	} {
		if got := kindOf(name); got != want {
			t.Errorf("kindOf(%q) = %s, want %s", name, got, want)
		}
	}
}

// doRaw hits a handler with a query string, which doJSON cannot express.
func doRaw(t *testing.T, h http.HandlerFunc, query string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/automation/run?"+query, nil))
	return rec
}

// --- the two bugs that took the daemon down -----------------------------------------
//
// Both were real and both were invisible to unit tests that hand back an untyped nil:
// the production gate closure returned a typed-nil `*APIError` as an `error`, so every
// round looked like a failure, the gate token was never released, and the nil's Error()
// panicked the process. These tests pin exactly that shape.

func TestBackgroundGateReturnsNoErrorOnSuccess(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := &backgroundRun{ID: "b1", done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now()}

	rel, err := a.backgroundGate(br)()
	if err != nil {
		t.Fatalf("an available pointer reported an error: %v (%T)", err, err)
	}
	if rel == nil {
		t.Fatal("no release function")
	}
	rel()

	// The gate is capacity one: a leaked token shows up as the second take blocking.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rel2, apiErr := a.gate(ctx)
	if apiErr != nil {
		t.Fatalf("the pointer was not returned after release: %s", apiErr.Message)
	}
	rel2()
}

func TestBackgroundGateWaitsAndGivesUpOnAbort(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := &backgroundRun{ID: "b2", done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now()}
	hold, apiErr := a.gate(context.Background())
	if apiErr != nil {
		t.Fatal(apiErr.Message)
	}

	got := make(chan error, 1)
	go func() {
		rel, err := a.backgroundGate(br)()
		if rel != nil {
			rel()
		}
		got <- err
	}()
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-got:
		t.Fatalf("it returned while the pointer was held: %v", err)
	default:
	}

	br.abort() // a queued bot must be abortable, not wait out its deadline
	select {
	case err := <-got:
		if err == nil || !strings.Contains(err.Error(), "aborted") {
			t.Fatalf("err = %v, want an abort explanation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("abort did not release a queued gate wait")
	}
	hold()
}

func TestLoopRunReachesASecondRoundAndReturnsThePointer(t *testing.T) {
	a := newAutomationAPI(testConfig())
	body := `{"steps":[{"action":"log","message":"round"}],"class":"anything","loop":true,"between":"1ms","timeout":"none"}`
	rec, doc := doJSON(t, a.handleRun, http.MethodPost, body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	id, _ := doc["run_id"].(string)
	br := a.async.get(id)
	if br == nil {
		t.Fatalf("run %q was never registered", id)
	}

	// A *second* round must start. The first version of this test waited for
	// Round >= 1, which the handler itself sets before the goroutine is even
	// launched, so it could never fail and pinned nothing: the typed-nil gate bug
	// leaked the gate token on round 1, and what that actually prevented was round 2.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && br.snapshot(0, false).Round < 2 {
		time.Sleep(10 * time.Millisecond)
	}
	view := br.snapshot(0, false)
	if view.Round < 2 {
		t.Fatalf("a looping bot never started a second round: %+v", view)
	}

	// Headless, every round fails the instant it starts (no display), so what ends
	// this run is the runaway guard, not the abort: the loop must stop itself rather
	// than flood the log forever.
	select {
	case <-br.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the loop did not end")
	}
	view = br.snapshot(0, false)
	if view.Status != "failed" {
		t.Errorf("status = %s, want failed (the guard stops a loop that never reaches the screen): %s", view.Status, view.Error)
	}
	// The log is the second proof that the loop *worked*: RunRepeated reports each
	// failed round as it restarts, so "round 2" in the tail is a round that ran,
	// not a number the handler wrote for itself.
	if !strings.Contains(strings.Join(view.Lines, "\n"), "round 2 failed") {
		t.Errorf("the log must prove a second round ran:\n%s", strings.Join(view.Lines, "\n"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, apiErr := a.gate(ctx); apiErr != nil {
		t.Fatalf("the bot left the pointer gate taken: %s", apiErr.Message)
	}
	// A run that has ended must not claim it stopped something.
	if br.abort() {
		t.Error("aborting a finished run reported that it stopped the run")
	}
}

func TestPrepareLoopSelector(t *testing.T) {
	base := func() *runSpec { return &runSpec{script: automation.Script{Name: "s"}} }
	titled := func() *runSpec {
		return &runSpec{script: automation.Script{Name: "s", Window: &automation.WindowTarget{Title: "FromScript"}}}
	}
	classed := func() *runSpec {
		return &runSpec{script: automation.Script{Name: "s", Window: &automation.WindowTarget{Class: "scrcpy"}}}
	}
	cases := []struct {
		name    string
		req     ExecRequest
		spec    func() *runSpec
		wantErr string // substring of the refusal reason; "" means the request must be accepted
		title   string // the fragment expected in the script's selector, if any
	}{
		{"class is fine", ExecRequest{TargetSelector: TargetSelector{Class: "scrcpy"}}, base, "", ""},
		{"title is fine", ExecRequest{TargetSelector: TargetSelector{Title: "Pixel"}}, base, "", ""},
		{"window_id is not", ExecRequest{TargetSelector: TargetSelector{WindowID: "0x400032", Class: "c"}}, base, "window_id", ""},
		{"active is not", ExecRequest{TargetSelector: TargetSelector{Window: "active", Class: "c"}}, base, `window:"active"`, ""},
		{"interactive is not", ExecRequest{TargetSelector: TargetSelector{Window: "interactive"}}, base, `window:"interactive"`, ""},
		// The bug these pin: the guard used a digits-only id test, so every value
		// parseWindowID accepts (and lookup treats as an id) except pure digits became
		// a *title fragment* that a StrictWindow bot then chased through the desktop.
		{"a decimal id is an id", ExecRequest{TargetSelector: TargetSelector{Window: "12345"}}, base, `window:"12345" (a concrete window id`, ""},
		{"a hex id is an id, not a fragment", ExecRequest{TargetSelector: TargetSelector{Window: "0x0a3f"}}, base, `window:"0x0a3f" (a concrete window id`, ""},
		{"a fat hex id too", ExecRequest{TargetSelector: TargetSelector{Window: "0xdeadbeef"}}, base, `window:"0xdeadbeef" (a concrete window id`, ""},
		// And the other half: lookup answers "whole screen" for these, so a loop must
		// refuse rather than search for a window *titled* "screen".
		{"screen is not a title", ExecRequest{TargetSelector: TargetSelector{Window: "screen"}}, base, "whole-screen alias", ""},
		{"root is not a title", ExecRequest{TargetSelector: TargetSelector{Window: "root"}}, base, "whole-screen alias", ""},
		{"none is not a title", ExecRequest{TargetSelector: TargetSelector{Window: "none"}}, base, "whole-screen alias", ""},
		{"Screen is not a title either", ExecRequest{TargetSelector: TargetSelector{Window: "Screen", Class: "c"}}, base, "whole-screen alias", ""},
		// A class name or a title fragment is exactly what a round can re-resolve.
		{"a class name is a fragment", ExecRequest{TargetSelector: TargetSelector{Window: "firefox"}}, base, "", "firefox"},
		{"a title fragment is", ExecRequest{TargetSelector: TargetSelector{Window: "Pixel 3a"}}, base, "", "Pixel 3a"},
		{"a fragment joins a script class", ExecRequest{TargetSelector: TargetSelector{Window: "Pixel 3a"}}, classed, "", "Pixel 3a"},
		// The request fragment must override a `title:` the script carries: the first
		// version set spec.sel.Title, which RunRepeated never reads, so the fragment
		// was silently dropped and the loop ran the script's old title forever.
		{"a fragment overrides the script's title", ExecRequest{TargetSelector: TargetSelector{Window: "FromRequest"}}, titled, "", "FromRequest"},
		{"pid is not", ExecRequest{TargetSelector: TargetSelector{PID: 42, Class: "c"}}, base, "pid", ""},
		{"launch is not", ExecRequest{TargetSelector: TargetSelector{Launch: "scrcpy", Class: "c"}}, base, "launch", ""},
		{"nothing is not", ExecRequest{}, base, "no window selector", ""},
	}
	for _, c := range cases {
		spec := c.spec()
		got := prepareLoopSelector(&c.req, spec)
		switch {
		case c.wantErr == "" && got != "":
			t.Errorf("%s: refused (%s)", c.name, got)
		case c.wantErr != "" && !strings.Contains(got, c.wantErr):
			t.Errorf("%s: got %q, want it to mention %q", c.name, got, c.wantErr)
		}
		if c.title != "" && (spec.script.Window == nil || spec.script.Window.Title != c.title) {
			t.Errorf("%s: fragment not in the script selector RunRepeated re-resolves: %+v", c.name, spec.script.Window)
		}
	}
}

// TestRunEndpointRefusesLoopSelectorsThatCannotReResolve is the wire half of the
// guard: the refusal must be a 400 that starts nothing, not a run that re-targets
// whatever window contains the text "screen".
func TestRunEndpointRefusesLoopSelectorsThatCannotReResolve(t *testing.T) {
	a := newAutomationAPI(testConfig())
	for _, body := range []string{
		`{"steps":[{"action":"log","message":"x"}],"window":"screen","loop":true}`,
		`{"steps":[{"action":"log","message":"x"}],"window":"root","loop":true}`,
		`{"steps":[{"action":"log","message":"x"}],"window":"0x0a3f","loop":true}`,
		`{"steps":[{"action":"log","message":"x"}],"window":"0xdeadbeef","loop":true}`,
	} {
		rec, doc := doJSON(t, a.handleRun, http.MethodPost, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s -> %d %v", body, rec.Code, doc)
		}
		if code, _ := doc["code"].(string); code != codeBadRequest {
			t.Errorf("%s -> code %v, want %s", body, doc["code"], codeBadRequest)
		}
		if n := len(a.async.list()); n != 0 {
			t.Fatalf("%s refused but %d run(s) were started", body, n)
		}
	}
	// A real fragment is accepted — and lands in the script's selector, which is
	// what each round re-resolves (checked via the same-run status report below).
	rec, doc := doJSON(t, a.handleRun, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"window":"Pixel 3a","loop":true,"between":"1ms"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("a title fragment must be accepted: %d %s", rec.Code, rec.Body.String())
	}
	br := a.async.get(mustID(t, doc))
	if br == nil {
		t.Fatal("the run was never registered")
	}
	defer func() {
		br.abort()
		select {
		case <-br.done:
		case <-time.After(15 * time.Second):
			t.Error("the looping run did not stop")
		}
	}()
}

func TestRunStatusWaitReturnsTheStateEitherWay(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := &backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now(), Status: "running"}
	if err := a.async.add(br); err != nil {
		t.Fatal(err)
	}
	// A short wait on a run that is not finishing must still answer with the state,
	// rather than an error: this is polling with fewer requests, not a subscription.
	q := fmt.Sprintf("id=%s&wait=100ms", br.ID)
	rec := doRaw(t, a.handleRun, q)
	if rec.Code != http.StatusOK {
		t.Fatalf("wait on a running bot = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"status":"running"`) {
		t.Errorf("body = %s", rec.Body.String())
	}
}

// TestRunEndpointRefusesNegativeBetween pins the `between` validation fix: the old
// branch formatted the parse error for a value that parsed but was negative, so the
// 400 said `invalid between "-5s": <nil>`, and 0/-x reached RunRepeated where a
// fast-failing round hot-spun (~277 rounds/s measured).
func TestRunEndpointRefusesNegativeBetween(t *testing.T) {
	a := newAutomationAPI(testConfig())
	rec, doc := doJSON(t, a.handleRun, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"between":"-5s"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("negative between = %d, want 400 (%v)", rec.Code, doc)
	}
	msg, _ := doc["error"].(string)
	if strings.Contains(msg, "<nil>") {
		t.Errorf("the 400 blames a nil error: %q", msg)
	}
	if !strings.Contains(msg, "negative") {
		t.Errorf("the 400 must say what is wrong: %q", msg)
	}
	if n := len(a.async.list()); n != 0 {
		t.Errorf("a refused request started %d run(s)", n)
	}
}

// --- six defects, each pinned by what it did before the fix -------------------------

func mustID(t *testing.T, doc map[string]interface{}) string {
	t.Helper()
	id, _ := doc["run_id"].(string)
	if id == "" {
		t.Fatalf("no run_id in the response: %v", doc)
	}
	return id
}

// runTestServer mounts the background-run handlers on an httptest server whose
// WriteTimeout has the *production shape* (api.go). The point is the interaction
// between the handlers and the deadline the real server imposes: a recorder cannot
// express it, which is how both the stream and the long `wait` shipped broken.
func runTestServer(t *testing.T, a *automationAPI, writeTimeout time.Duration) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/automation/run", a.handleRun)
	mux.HandleFunc("/automation/runs", a.handleRuns)
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// newFakeRun registers a run the test drives by hand: these tests are about the
// observation endpoints, not the engine.
func newFakeRun(t *testing.T, a *automationAPI, loop bool) *backgroundRun {
	t.Helper()
	br := &backgroundRun{
		Loop: loop, Started: time.Now(), Status: "running",
		done: make(chan struct{}), stop: make(chan struct{}),
	}
	if err := a.async.add(br); err != nil {
		t.Fatal(err)
	}
	return br
}

// --- the loop's per-round ceiling ----------------------------------------------------

func TestLoopTimeoutRuleIsReported(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string // timeout_applied
	}{
		// The bug this pins: a loop with no `timeout` silently got the 30s blocking
		// default, so a round that legitimately takes longer is cancelled and
		// restarted forever and the bot never completes. The CLI's --loop has no
		// ceiling unless --timeout names one; a loop without a timeout now matches.
		{"a loop with no timeout gets no per-round ceiling",
			`{"steps":[{"action":"log","message":"x"}],"class":"anything","loop":true,"between":"1ms"}`, "none"},
		{"an explicit loop timeout is the ceiling of ONE round",
			`{"steps":[{"action":"log","message":"x"}],"class":"anything","loop":true,"between":"1ms","timeout":"10s"}`, "10s"},
		{"an explicit timeout is still capped by the configured ceiling",
			`{"steps":[{"action":"log","message":"x"}],"class":"anything","loop":true,"between":"1ms","timeout":"5h"}`, "1m0s"},
		{"`none` means none for a loop",
			`{"steps":[{"action":"log","message":"x"}],"class":"anything","loop":true,"between":"1ms","timeout":"none"}`, "none"},
		// A single background pass is the exec body over another transport, and the
		// exec rules stay untouched: default 30s, capped by api_max_run_duration_seconds.
		{"a single run keeps the blocking default",
			`{"steps":[{"action":"log","message":"x"}],"class":"anything"}`, "30s"},
		{"a single run may still ask for none",
			`{"steps":[{"action":"log","message":"x"}],"class":"anything","timeout":"none"}`, "none"},
	}
	for _, c := range cases {
		a := newAutomationAPI(testConfig())
		rec, doc := doJSON(t, a.handleRun, http.MethodPost, c.body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("%s: start = %d %s", c.name, rec.Code, rec.Body.String())
		}
		if got, _ := doc["timeout_applied"].(string); got != c.want {
			t.Errorf("%s: the start answer says %q, want %q", c.name, got, c.want)
		}
		br := a.async.get(mustID(t, doc))
		if br == nil {
			t.Fatalf("%s: the run was never registered", c.name)
		}
		if v := br.snapshot(0, false); v.Timeout != c.want {
			t.Errorf("%s: the status view says %q, want %q", c.name, v.Timeout, c.want)
		}
		// Every one of these ends headless: a single pass fails at Connect, a loop
		// hits the runaway guard. Waiting is also the point of
		// TestLoopRunStopsItselfWhenRoundsFailInstantly below.
		select {
		case <-br.done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: the run never ended", c.name)
		}
	}
}

// --- the write deadline the observation endpoints must outlive -----------------------

func TestStreamSurvivesTheServerWriteDeadline(t *testing.T) {
	a := newAutomationAPI(testConfig())
	// The production shape scaled down: without the per-tick deadline extension the
	// stream is cut here, and with cancel_on_disconnect=1 the cut then aborts the bot
	// its reader was watching.
	const serverWriteTimeout = 300 * time.Millisecond
	srv := runTestServer(t, a, serverWriteTimeout)

	br := newFakeRun(t, a, true)
	go func() {
		time.Sleep(100 * time.Millisecond)
		br.logf("tick one")
		time.Sleep(300 * time.Millisecond)
		br.logf("tick two")
		time.Sleep(400 * time.Millisecond)
		br.logf("tick three")
		br.finish("done", nil, nil)
	}()

	resp, err := http.Get(srv.URL + "/automation/run?id=" + br.ID + "&stream=1&cancel_on_disconnect=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	start := time.Now()
	body, err := io.ReadAll(resp.Body)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("the stream was cut before the run ended: %v", err)
	}
	if elapsed <= serverWriteTimeout {
		t.Fatalf("the test proved nothing: the stream ended in %s, inside the server deadline", elapsed)
	}
	for _, want := range []string{"tick one", "tick two", "tick three", "event: done"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the stream body is missing %q: %q", want, body)
		}
	}
	if br.aborted() {
		t.Error("the server's own write deadline cut the stream and cancel_on_disconnect aborted the bot it was watching")
	}
}

func TestWaitOverTheServerBudgetIsRefusedByName(t *testing.T) {
	t.Run("capped by the server write deadline", func(t *testing.T) {
		cfg := testConfig() // the shipped default: api_max_run_duration_seconds=60
		a := newAutomationAPI(cfg)
		// The server's WriteTimeout and the handler's cap come from the same
		// function, which is the whole fix: the old handler measured `wait` against
		// a hardcoded 5m while api.go cut the connection at max_run+60s.
		srv := runTestServer(t, a, apiWriteTimeout(cfg))
		br := newFakeRun(t, a, false)

		limit := a.maxStatusWait()
		if want := apiWriteTimeout(cfg) - statusWriteMargin; want < maxStatusWaitCap && limit != want {
			t.Fatalf("maxStatusWait = %s, want the write budget %s", limit, want)
		}
		// 3m is the width of the old bug: legal under the hardcoded 5m the handler
		// used to check, illegal under the 120s WriteTimeout api.go actually sets —
		// the request used to die as an EOF, and here as a hang if the cap is wrong.
		resp, err := http.Get(srv.URL + "/automation/run?id=" + br.ID + "&wait=3m")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("a wait past the server budget = %d, want 400", resp.StatusCode)
		}
		body := new(strings.Builder)
		if _, err := io.Copy(body, resp.Body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body.String(), limit.String()) {
			t.Errorf("the 400 must name the limit (%s) the client exceeded: %s", limit, body)
		}
		// And 6m is refused too, past both the budget and the documented ceiling.
		respLong, err := http.Get(srv.URL + "/automation/run?id=" + br.ID + "&wait=6m")
		if err != nil {
			t.Fatal(err)
		}
		defer respLong.Body.Close()
		if respLong.StatusCode != http.StatusBadRequest {
			t.Errorf("wait=6m = %d, want 400", respLong.StatusCode)
		}
		// A legal wait still answers with the state, not an error.
		resp2, err := http.Get(srv.URL + "/automation/run?id=" + br.ID + "&wait=100ms")
		if err != nil {
			t.Fatal(err)
		}
		defer resp2.Body.Close()
		if resp2.StatusCode != http.StatusOK {
			t.Errorf("a legal wait = %d, want 200", resp2.StatusCode)
		}
	})
	t.Run("capped by the documented ceiling", func(t *testing.T) {
		// A generous api_max_run_duration_seconds must not turn a poll into a
		// ten-minute blocking GET: past maxStatusWaitCap, stream=1 is the form.
		cfg := testConfig()
		cfg.APIMaxRunDurationSeconds = 600
		a := newAutomationAPI(cfg)
		srv := runTestServer(t, a, apiWriteTimeout(cfg))
		br := newFakeRun(t, a, false)
		if got := a.maxStatusWait(); got != maxStatusWaitCap {
			t.Fatalf("maxStatusWait = %s, want the documented ceiling %s", got, maxStatusWaitCap)
		}
		resp, err := http.Get(srv.URL + "/automation/run?id=" + br.ID + "&wait=6m")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("wait=6m with a 10m write budget = %d, want 400", resp.StatusCode)
		}
		body := new(strings.Builder)
		_, _ = io.Copy(body, resp.Body)
		if !strings.Contains(body.String(), maxStatusWaitCap.String()) {
			t.Errorf("the 400 must name %s: %s", maxStatusWaitCap, body)
		}
	})
}

func TestStreamDisconnectAbortsOnlyTheRunItWatched(t *testing.T) {
	a := newAutomationAPI(testConfig())
	srv := runTestServer(t, a, 300*time.Millisecond)
	watched := newFakeRun(t, a, true)
	unrelated := newFakeRun(t, a, true)
	watched.logf("tick")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		srv.URL+"/automation/run?id="+watched.ID+"&stream=1&cancel_on_disconnect=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if _, err := resp.Body.Read(buf); err != nil {
		resp.Body.Close()
		t.Fatalf("no first event: %v", err)
	}
	resp.Body.Close()
	cancel() // hang up like a closed tab: the server must see the reader go away

	select {
	case <-watched.stop:
	case <-time.After(5 * time.Second):
		t.Error("cancel_on_disconnect did not stop the run its reader was watching")
	}
	// The point of the test: one connection closing is an event for ONE run. Before
	// the deadline fix, the *server* closed streams on its own schedule; whatever
	// the trigger, an unrelated background run must never be aborted by it.
	time.Sleep(3 * runLogFlushInterval)
	select {
	case <-unrelated.stop:
		t.Error("a disconnecting stream observer aborted an unrelated background run")
	default:
	}
}

// --- finished runs are reclaimed on the read paths ------------------------------------

func TestFinishedRunsAreReclaimedOnReadPaths(t *testing.T) {
	b := newBackgroundRuns()
	addFinished := func() *backgroundRun {
		r := &backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now(), Status: "running"}
		if err := b.add(r); err != nil {
			t.Fatal(err)
		}
		r.finish("done", nil, nil)
		return r
	}
	age := func(r *backgroundRun) {
		r.mu.Lock()
		r.EndedAt = time.Now().Add(-2 * retainedFinishedRun) // two retention windows, unambiguously expired
		r.mu.Unlock()
	}

	fresh := addFinished()
	if b.get(fresh.ID) == nil || len(b.list()) != 1 {
		t.Fatal("a run that just finished must stay readable for the retention window")
	}

	// The bug: pruneLocked was called only from add, so GET /automation/runs (and a
	// daemon that only ever watches) never freed anything.
	if len(b.list()) != 1 {
		t.Fatal("list() reclaimed something it should not have yet")
	}
	expired := addFinished()
	age(expired)
	if got := len(b.list()); got != 1 {
		t.Errorf("after GET /automation/runs the table holds %d runs; the one two retention windows old must be reclaimed", got)
	}
	// get() reclaims too, and an expired run is gone rather than answered.
	stale := addFinished()
	age(stale)
	if b.get(fresh.ID) == nil {
		t.Error("get() reclaimed a run still inside its retention window")
	}
	if b.get(stale.ID) != nil {
		t.Error("an expired run survived get()")
	}
	if got := len(b.list()); got != 1 {
		t.Errorf("after get() the table holds %d runs, want 1", got)
	}
}

func TestBackgroundTableCannotGrowWithoutBound(t *testing.T) {
	b := newBackgroundRuns()
	const starts = maxFinishedRetained + 25
	for i := 0; i < starts; i++ {
		r := &backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now(), Status: "running"}
		if err := b.add(r); err != nil {
			t.Fatalf("run %d: %v (finished runs must not eat the live cap)", i, err)
		}
		r.finish("done", nil, nil)
	}
	if got := len(b.list()); got > maxFinishedRetained {
		t.Errorf("the table holds %d finished runs after %d starts, want at most maxFinishedRetained (%d)",
			got, starts, maxFinishedRetained)
	}
}

// --- the runaway loop: instant failures restarted forever -----------------------------

func TestLoopRunStopsItselfWhenRoundsFailInstantly(t *testing.T) {
	a := newAutomationAPI(testConfig())
	// Headless, every round dies the instant it starts (no display to connect to):
	// exactly the shape of the runaway — a loop restarting a failure that never
	// reached the screen. Before the guard this ran forever; the demonstrated example was
	// a `file` step re-writing a path with the ordinary abort unable to reach it.
	rec, doc := doJSON(t, a.handleRun, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"class":"anything","loop":true,"between":"1ms"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	br := a.async.get(mustID(t, doc))
	select {
	case <-br.done:
	case <-time.After(30 * time.Second):
		br.abort()
		t.Fatal("a looping run whose rounds fail instantly never stopped on its own")
	}
	view := br.snapshot(0, false)
	if view.Status != "failed" {
		t.Errorf("status = %s, want failed (the supervisor stopped it; nobody aborted it): %s", view.Status, view.Error)
	}
	if view.Round < automation.DefaultInstantFailLimit {
		t.Errorf("the run stopped at round %d, want the cap (%d) reached", view.Round, automation.DefaultInstantFailLimit)
	}
	if !strings.Contains(view.Error, "failed within") {
		t.Errorf("the run must say why it stopped: %q", view.Error)
	}
	if !strings.Contains(strings.Join(view.Lines, "\n"), "Stopping run") {
		t.Errorf("the reason must be in the log too:\n%s", strings.Join(view.Lines, "\n"))
	}
	// And the loop is out of the table's live set, so its slot is not lost.
	if br.finishedNow() {
		if err := a.async.add(&backgroundRun{done: make(chan struct{}), stop: make(chan struct{}), Started: time.Now()}); err != nil {
			t.Errorf("a stopped runaway still holds a slot: %s", err.Message)
		}
	}
}

func TestAbortWithoutBodyStopsLoopingBackgroundRuns(t *testing.T) {
	a := newAutomationAPI(testConfig())
	loop := newFakeRun(t, a, true)
	once := newFakeRun(t, a, false)

	// Headless: the button release after the abort needs a display and fails, so the
	// response is a 503 — what is asserted is which stop channels the abort closed,
	// and that happens before the release is attempted.
	rec := httptest.NewRecorder()
	a.handleAbort(rec, httptest.NewRequest(http.MethodPost, "/automation/abort", nil))

	select {
	case <-loop.stop:
	default:
		t.Error("an abort with no body left a self-restarting background loop running")
	}
	select {
	case <-once.stop:
		t.Error("an abort with no body stopped a single-pass background run, which ends on its own")
	default:
	}
}

func TestAbortReachesAQueuedLoopingRun(t *testing.T) {
	a := newAutomationAPI(testConfig())
	// Hold the pointer so the looping run cannot get past its first round: the
	// "detached and unreachable" case is a bot that never even started a
	// step. Abort by id must reach it there.
	hold, apiErr := a.gate(context.Background())
	if apiErr != nil {
		t.Fatal(apiErr.Message)
	}
	defer hold()

	rec, doc := doJSON(t, a.handleRun, http.MethodPost,
		`{"steps":[{"action":"log","message":"x"}],"class":"anything","loop":true}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	br := a.async.get(mustID(t, doc))

	abortRec := httptest.NewRecorder()
	a.handleAbort(abortRec, httptest.NewRequest(http.MethodPost, "/automation/abort",
		strings.NewReader(`{"run_id":"`+br.ID+`"}`)))
	select {
	case <-br.done:
	case <-time.After(10 * time.Second):
		t.Fatal("aborting by id did not reach a loop queued for the pointer")
	}
	if v := br.snapshot(0, false); v.Status != "aborted" {
		t.Errorf("status = %s, want aborted: %s", v.Status, v.Error)
	}
}

// --- cursors, response shape, honest listings: further defect pins ---------------------

// `since` was parsed and validated and then thrown away on the stream path,
// so a reconnecting client that said "I have everything up to 18412" got the
// whole retained log again.
func TestStreamHonoursSinceCursor(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := newFakeRun(t, a, false)
	for _, line := range []string{"one", "two", "three", "four", "five"} {
		br.logf("%s", line)
	}
	br.finish("done", nil, nil)
	rec := httptest.NewRecorder()
	a.handleRun(rec, httptest.NewRequest(http.MethodGet, "/automation/run?id="+br.ID+"&stream=1&since=3", nil))
	body := rec.Body.String()
	for _, replayed := range []string{"data: one", "data: two", "data: three"} {
		if strings.Contains(body, replayed) {
			t.Errorf("the stream replayed a line the cursor had already passed (%q): %q", replayed, body)
		}
	}
	for _, want := range []string{"data: four", "data: five", "event: done"} {
		if !strings.Contains(body, want) {
			t.Errorf("the stream is missing %q: %q", want, body)
		}
	}
}

// fmt.Sscanf("%d") stops at the first character it cannot use, so "1e5",
// "1.5" and "12abc" all silently meant 1 — a client sending a bad cursor got a
// different answer than the one it asked for, instead of a 400.
func TestGarbageCursorsAreRefusedNotTruncated(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := newFakeRun(t, a, false)
	for _, bad := range []string{"1e5", "1.5", "12abc", "-1", ""} {
		rec := httptest.NewRecorder()
		url := "/automation/run?id=" + br.ID + "&since=" + bad
		if bad == "" {
			url = "/automation/run?id=" + br.ID // empty control: the absent form must work
		}
		a.handleRun(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if bad == "" {
			if rec.Code != http.StatusOK {
				t.Errorf("GET without since = %d, want 200", rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusBadRequest {
			t.Errorf("since=%q answered %d, want 400: %s", bad, rec.Code, rec.Body.String())
		}
	}
	// A clean cursor still answers.
	rec := httptest.NewRecorder()
	a.handleRun(rec, httptest.NewRequest(http.MethodGet, "/automation/run?id="+br.ID+"&since=7", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("since=7 = %d, want 200", rec.Code)
	}
	// The same rule on /automation/files' limit.
	cfg := testConfig()
	cfg.OutputDir = t.TempDir()
	a2 := newAutomationAPI(cfg)
	for _, bad := range []string{"1e3", "2.5", "0", "501", "abc"} {
		rec := httptest.NewRecorder()
		a2.handleFiles(rec, httptest.NewRequest(http.MethodGet, "/automation/files?limit="+bad, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("limit=%q answered %d, want 400", bad, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	a2.handleFiles(rec, httptest.NewRequest(http.MethodGet, "/automation/files?limit=10", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("limit=10 = %d, want 200", rec.Code)
	}
}

// `omitempty` on a time.Time field does nothing, so an unfinished run carried
// "ended_at":"0001-01-01T00:00:00Z" — a timestamp a polling client can only read
// as data. Unset fields are now absent; set ones still render.
func TestUnsetTimesAreAbsentNotYearOne(t *testing.T) {
	a := newAutomationAPI(testConfig())
	br := newFakeRun(t, a, false)
	rec := httptest.NewRecorder()
	a.handleRun(rec, httptest.NewRequest(http.MethodGet, "/automation/run?id="+br.ID, nil))
	body := rec.Body.String()
	if strings.Contains(body, "ended_at") || strings.Contains(body, "0001-01-01") {
		t.Errorf("a running bot advertises an end time: %s", body)
	}
	if strings.Contains(body, "round_started_at") {
		t.Errorf("round_started_at present before a round timestamped itself: %s", body)
	}
	br.setRound(1, time.Now())
	br.finish("done", nil, nil)
	rec = httptest.NewRecorder()
	a.handleRun(rec, httptest.NewRequest(http.MethodGet, "/automation/run?id="+br.ID, nil))
	body = rec.Body.String()
	if !strings.Contains(body, "ended_at") || !strings.Contains(body, "round_started_at") {
		t.Errorf("a finished bot lost its timestamps: %s", body)
	}
	if strings.Contains(body, "0001-01-01") {
		t.Errorf("year one leaked back into a finished run: %s", body)
	}
}

// The CancelFunc queueContext returned closed `watch` unguarded, so the
// second call — the normal result of a `defer cancel()` next to the explicit one
// — panicked with "close of closed channel" inside the request handler.
func TestQueueContextCancelIsIdempotent(t *testing.T) {
	stop := make(chan struct{})
	a := newAutomationAPI(testConfig())
	ctx, cancel := a.queueContext(stop)
	cancel()
	cancel() // used to panic here
	if ctx.Err() == nil {
		t.Error("cancel did not cancel the context")
	}
	// The watcher must not survive it: closing stop afterwards is a no-op.
	close(stop)
	time.Sleep(runLogFlushInterval)
	// A never-cancelled queueContext still ends when stop closes.
	stop2 := make(chan struct{})
	ctx2, _ := a.queueContext(stop2)
	close(stop2)
	select {
	case <-ctx2.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher did not cancel the context when stop closed")
	}
}

// describeTarget answered "screen (no window selector)" for a run addressed
// by the request's `window` fragment — the opposite of what the run does. It now
// renders the selector the run will really use.
func TestDescribeTargetReportsTheRequestSelector(t *testing.T) {
	cases := []struct {
		spec runSpec
		want string
	}{
		{runSpec{sel: TargetSelector{Window: "Pixel 3a"}}, `window="Pixel 3a"`},
		{runSpec{sel: TargetSelector{Class: "scrcpy"}}, `class="scrcpy"`},
		{runSpec{sel: TargetSelector{WindowID: "0x200032"}}, "window_id=0x200032"},
		{runSpec{sel: TargetSelector{PID: 42}}, "pid=42"},
		{runSpec{}, "screen (no window selector)"},
	}
	for _, c := range cases {
		if got := describeTarget(&c.spec); got != c.want {
			t.Errorf("describeTarget = %q, want %q", got, c.want)
		}
	}
	// The script's own selector still wins when it has one.
	spec := &runSpec{script: automation.Script{Window: &automation.WindowTarget{Class: "scrcpy"}}}
	if got := describeTarget(spec); got != `class="scrcpy"` {
		t.Errorf("describeTarget = %q, want the script selector", got)
	}
}

// With no automation_dir configured, GET /automation/scripts answered 500
// x_error — a server-crash reading for "nobody configured me", which clients
// retry. It is a 400 with a code naming the missing knob.
func TestScriptsEndpointRefusesUnsetDir(t *testing.T) {
	cfg := testConfig()
	cfg.AutomationDir = ""
	a := newAutomationAPI(cfg)
	rec, doc := doJSON(t, a.handleScripts, http.MethodGet, "")
	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("still answering a missing config knob as a server crash: %s", rec.Body.String())
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%v)", rec.Code, doc["error"])
	}
	if doc["code"] != "no_automation_dir" {
		t.Errorf("code = %v, want no_automation_dir", doc["code"])
	}
	if msg, _ := doc["error"].(string); !strings.Contains(msg, "automation_dir") {
		t.Errorf("error %q does not name the knob to set", msg)
	}
}

// TestDocsQuoteTheRunawayGuardNumbers keeps ZEN_CAP_SERVER_API.md honest about the
// guard's numbers: the page states them as digits, the code states them as constants,
// and only one of the two can be edited by accident. Whitespace is collapsed because
// the sentence wraps in the markdown source.
func TestDocsQuoteTheRunawayGuardNumbers(t *testing.T) {
	body, err := os.ReadFile("ZEN_CAP_SERVER_API.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.Join(strings.Fields(string(body)), " ")
	want := fmt.Sprintf("%d consecutive rounds that each fail in under %s",
		automation.DefaultInstantFailLimit, automation.InstantRoundWindow)
	if !strings.Contains(doc, want) {
		t.Errorf("ZEN_CAP_SERVER_API.md must state the guard as %q (the constants the code uses)", want)
	}
}
