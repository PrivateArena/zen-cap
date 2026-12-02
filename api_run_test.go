package main

import (
	"context"
	"encoding/json"
	"fmt"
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
	if !b.abortOne(ids[1]) {
		t.Errorf("first abort of %s must report it stopped something", ids[1])
	}
	if b.abortOne(ids[1]) {
		t.Error("aborting a run that was already stopped claims nothing")
	}
	if b.abortOne("b99") {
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
	viaCLI, err := listAutomationScripts(dir)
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

func TestLoopRunReachesARoundAndReturnsThePointer(t *testing.T) {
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

	// Rounds must actually start: that is what the typed-nil bug prevented. Headless or
	// not, OnRoundStart runs before the target is opened.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if br.snapshot(0, false).Round >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	view := br.snapshot(0, false)
	if view.Round < 1 {
		t.Fatalf("a looping bot never started a round: %+v", view)
	}

	br.abort()
	select {
	case <-br.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not stop after abort")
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
	cases := []struct {
		name    string
		req     ExecRequest
		wantErr string
		title   string // expected adopted title fragment, if any
	}{
		{"class is fine", ExecRequest{TargetSelector: TargetSelector{Class: "scrcpy"}}, "", ""},
		{"title is fine", ExecRequest{TargetSelector: TargetSelector{Title: "Pixel"}}, "", ""},
		{"window_id is not", ExecRequest{TargetSelector: TargetSelector{WindowID: "0x400032", Class: "c"}}, "window_id", ""},
		{"active is not", ExecRequest{TargetSelector: TargetSelector{Window: "active", Class: "c"}}, "window: active", ""},
		{"an id in window is not", ExecRequest{TargetSelector: TargetSelector{Window: "4194354", Class: "c"}}, "window: active", ""},
		{"pid is not", ExecRequest{TargetSelector: TargetSelector{PID: 42, Class: "c"}}, "pid", ""},
		{"launch is not", ExecRequest{TargetSelector: TargetSelector{Launch: "scrcpy", Class: "c"}}, "launch", ""},
		{"nothing is not", ExecRequest{}, "no window selector", ""},
		{"a fragment is", ExecRequest{TargetSelector: TargetSelector{Window: "Pixel 3a"}}, "", "Pixel 3a"},
	}
	for _, c := range cases {
		spec := base()
		got := prepareLoopSelector(&c.req, spec)
		switch {
		case c.wantErr == "" && got != "":
			t.Errorf("%s: refused (%s)", c.name, got)
		case c.wantErr != "" && !strings.Contains(got, c.wantErr):
			t.Errorf("%s: got %q, want it to mention %q", c.name, got, c.wantErr)
		}
		if c.title != "" && (spec.script.Window == nil || spec.script.Window.Title != c.title) {
			t.Errorf("%s: fragment not adopted: %+v", c.name, spec.script.Window)
		}
	}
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
