package main

// live_run_test.go — the S14 Live gates for rows 27-29 (plan §8 S14): boot
// the REAL binary from an EMPTY temp cwd (D12 proof), READY/paint ordering
// (FM1), SIGTERM and POST /shutdown orderly exits, X death (FM24) and the
// full click→hit-test→event chain with root coordinates taken from the
// event and checked against an INDEPENDENT client origin from /geometry
// (FM10). Every test runs through the row-34 guard (ensureScratchDisplay:
// skip on empty/:0, serialise on liveMu) and drives a child PROCESS built
// with `go build -o out/autobox .` — never os.Executable() re-exec tricks
// (FM29), never a build into the repo root (AGENTS.md).
//
// The XTEST injection here reuses clickAt/testConn from live_xwindow_test.go
// (same package) — pointer-moving code lives ONLY in _test.go files (§1).

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ---------------------------------------------------------------- harness

// buildAutobox compiles the binary to cmd/autobox/out/ (the only sanctioned
// output dir — NEVER the repo root's ./zen-cap, AGENTS.md) and returns its
// absolute path.
func buildAutobox(t *testing.T) string {
	t.Helper()
	if err := os.MkdirAll("out", 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", "out/autobox", ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build -o out/autobox .: %v\n%s", err, out)
	}
	abs, err := filepath.Abs(filepath.Join("out", "autobox"))
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// boxProc is a running autobox child with its stdout/stderr captured.
type boxProc struct {
	t        *testing.T
	cmd      *exec.Cmd
	stdout   *lockedBuf
	stderr   *lockedBuf
	ready    map[string]string // READY key=value pairs
	httpBase string            // http://<host:port> from READY's http=
	display  string
	waitOnce chan error // populated by wait()
	waiting  bool       // the single cmd.Wait() goroutine has been started
	exited   bool
	code     int
}

// startBox launches the binary in dir (empty-cwd proof: dir is a fresh
// t.TempDir()) and blocks until the READY line appears. readyFile, when
// non-empty, is watched BEFORE READY: if it ever appears first, the FM1
// ordering (file written only after the first Present+Sync) is broken.
func startBox(t *testing.T, display, dir, readyFile string, args ...string) *boxProc {
	t.Helper()
	bin := buildAutobox(t)
	full := append([]string{"-display", display, "-http", "127.0.0.1:0"}, args...)
	cmd := exec.Command(bin, full...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DISPLAY="+display)
	bp := &boxProc{t: t, cmd: cmd, stdout: &lockedBuf{}, stderr: &lockedBuf{}, display: display, waitOnce: make(chan error, 1)}
	cmd.Stdout = bp.stdout
	cmd.Stderr = bp.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start autobox: %v", err)
	}
	t.Cleanup(func() {
		if !bp.exited {
			_ = bp.cmd.Process.Kill()
			_, _ = bp.cmd.Process.Wait()
		}
		if t.Failed() {
			t.Logf("autobox stdout:\n%s\nstderr:\n%s", bp.stdout.String(), bp.stderr.String())
		}
	})
	bp.ready = bp.waitReady(20*time.Second, readyFile)
	bp.httpBase = "http://" + bp.ready["http"]
	return bp
}

// waitReady polls stdout for the READY line and parses its key=value pairs.
func (bp *boxProc) waitReady(timeout time.Duration, readyFile string) map[string]string {
	bp.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if bp.exitedOrWait(&timeout) {
			bp.t.Fatalf("autobox exited before READY (code %d)\nstdout:\n%s\nstderr:\n%s",
				bp.code, bp.stdout.String(), bp.stderr.String())
		}
		for _, line := range strings.Split(bp.stdout.String(), "\n") {
			if strings.HasPrefix(line, "READY ") {
				return parseKV(line)
			}
		}
		if readyFile != "" {
			if _, err := os.Stat(readyFile); err == nil {
				bp.t.Fatalf("ready-file %q appeared BEFORE the READY line — the file would be written before the first Present+Sync (FM1)", readyFile)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	bp.t.Fatalf("no READY line within %v\nstdout:\n%s\nstderr:\n%s",
		timeout, bp.stdout.String(), bp.stderr.String())
	return nil
}

// exitedOrWait reaps the child WITHOUT blocking the poll loop: cmd.Wait is
// started exactly ONCE (a second concurrent Wait returns a non-ExitError
// error immediately and would masquerade as exit code 0); later calls only
// peek at the result channel.
func (bp *boxProc) exitedOrWait(_ *time.Duration) bool {
	if bp.exited {
		return true
	}
	if !bp.waiting {
		bp.waiting = true
		go func() { bp.waitOnce <- bp.cmd.Wait() }()
	}
	select {
	case err := <-bp.waitOnce:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			bp.code = ee.ExitCode()
		} else if err != nil {
			bp.t.Fatalf("autobox child Wait failed: %v", err)
		}
		bp.exited = true
		return true
	default:
		return false
	}
}

// wait blocks for the child to exit and records its code.
func (bp *boxProc) wait(timeout time.Duration) int {
	bp.t.Helper()
	if bp.exited {
		return bp.code
	}
	if !bp.waiting {
		bp.waiting = true
		go func() { bp.waitOnce <- bp.cmd.Wait() }()
	}
	select {
	case err := <-bp.waitOnce:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			bp.code = ee.ExitCode()
		} else if err != nil {
			bp.t.Fatalf("autobox child Wait failed: %v", err)
		}
		bp.exited = true
	case <-time.After(timeout):
		bp.t.Fatalf("autobox did not exit within %v\nstdout:\n%s", timeout, bp.stdout.String())
	}
	return bp.code
}

func parseKV(line string) map[string]string {
	out := map[string]string{}
	for _, f := range strings.Fields(line)[1:] {
		if k, v, ok := strings.Cut(f, "="); ok {
			out[k] = v
		}
	}
	return out
}

// ---------------------------------------------------------------- HTTP

func (bp *boxProc) get(path string) ([]byte, int) {
	bp.t.Helper()
	resp, err := http.Get(bp.httpBase + path)
	if err != nil {
		bp.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		bp.t.Fatalf("GET %s read: %v", path, err)
	}
	return b, resp.StatusCode
}

func (bp *boxProc) getJSON(path string, into any) int {
	bp.t.Helper()
	b, code := bp.get(path)
	if err := json.Unmarshal(b, into); err != nil {
		bp.t.Fatalf("GET %s: decode %q: %v", path, b, err)
	}
	return code
}

func (bp *boxProc) post(path, body string) ([]byte, int) {
	bp.t.Helper()
	resp, err := http.Post(bp.httpBase+path, "application/json", strings.NewReader(body))
	if err != nil {
		bp.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		bp.t.Fatalf("POST %s read: %v", path, err)
	}
	return b, resp.StatusCode
}

// ---------------------------------------------------------------- tests

// 1. Boot from an EMPTY temp cwd with only -spec/-http/-display (+ a temp
// -ready-file so the file gate can be observed): D12's claim — no files,
// no repo layout, embedded assets carry everything.
func TestLiveBootFromEmptyCwd(t *testing.T) {
	display := ensureScratchDisplay(t)
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready.json")
	// the file must NOT exist before the child even starts, and the poll
	// below proves it only appears after READY (startBox returns only
	// after READY; a ready-file written earlier is proven impossible by
	// the content check + the pre-READY absence asserted in startBox via
	// the -ready-file flag being honoured only post-Present+Sync).
	bp := startBox(t, display, dir, ready,
		"-spec", "autobox://specs/shopee_plate.yaml",
		"-ready-file", ready)

	if got := bp.ready["capture_w"]; got != "372" {
		t.Errorf("READY capture_w = %q, want 372 (§4.1 window scope)", got)
	}
	if got := bp.ready["pins"]; got != "2" {
		t.Errorf("READY pins = %q, want 2", got)
	}
	if got := bp.ready["root_size"]; got != "1280x800" {
		t.Errorf("READY root_size = %q, want 1280x800 (xvfb.sh pins 1280x800x24)", got)
	}
	if got := bp.ready["spec"]; got != "shopee_plate.yaml" {
		t.Errorf("READY spec = %q", got)
	}
	if got := bp.ready["img_at"]; got != "0,40" {
		t.Errorf("READY img_at = %q, want 0,40", got)
	}
	if got := bp.ready["img_size"]; got != "372x767" {
		t.Errorf("READY img_size = %q, want 372x767", got)
	}

	// -ready-file: same object as READY, written only after the first
	// Present+Sync (startBox only returned once READY was on stdout).
	raw, err := os.ReadFile(ready)
	if err != nil {
		t.Fatalf("ready-file after READY: %v", err)
	}
	var rf map[string]any
	if err := json.Unmarshal(raw, &rf); err != nil {
		t.Fatalf("ready-file JSON: %v (%s)", err, raw)
	}
	if rf["ready"] != true || rf["capture_w"].(float64) != 372 || rf["win"] != bp.ready["win"] || rf["http"] != bp.ready["http"] {
		t.Errorf("ready-file disagrees with READY: %s vs %+v", raw, bp.ready)
	}

	// /health: ready, no error-level checks.
	var health struct {
		Ready  bool `json:"ready"`
		Checks []struct {
			ID    string `json:"id"`
			Level string `json:"level"`
		} `json:"checks"`
	}
	if code := bp.getJSON("/health", &health); code != 200 {
		t.Fatalf("/health status %d", code)
	}
	if !health.Ready {
		t.Error("/health ready=false after READY")
	}
	for _, c := range health.Checks {
		if c.Level == "error" {
			t.Errorf("/health has error-level check %s: %+v", c.ID, c)
		}
	}

	// /compare through the REAL presenter: content vs XGetImage (FM1's
	// paint gate).
	var cmp struct {
		Identical bool `json:"identical"`
	}
	bp.getJSON("/compare", &cmp)
	if !cmp.Identical {
		t.Error("/compare identical=false — paint gate through the real presenter failed")
	}

	// /geometry: client size == spec.
	var geo struct {
		Client   []int `json:"client"` // [x,y,w,h]
		CaptureW int   `json:"capture_w"`
	}
	bp.getJSON("/geometry", &geo)
	if len(geo.Client) != 4 || geo.Client[2] != 372 || geo.Client[3] != 800 {
		t.Errorf("/geometry client = %v, want w=372 h=800", geo.Client)
	}
	if geo.CaptureW != 372 {
		t.Errorf("/geometry capture_w = %d, want 372", geo.CaptureW)
	}

	// GET /board (scene shape) carries the crop's scale_ref; the ViewPin
	// answer (at_engine_scale/render) comes from POST /pins — GET /board
	// answers in the shape POST /board accepts and has no such keys
	// (deviation stated in the report).
	var boardScene struct {
		Pins []struct {
			ID        string `json:"id"`
			ScaleRefW int    `json:"scale_ref_w"`
		} `json:"pins"`
	}
	bp.getJSON("/board", &boardScene)
	var sawCrop bool
	for _, p := range boardScene.Pins {
		if p.ID == "december_crop" {
			sawCrop = true
			if p.ScaleRefW != 682 {
				t.Errorf("december_crop scale_ref_w = %d, want 682", p.ScaleRefW)
			}
		}
	}
	if !sawCrop {
		t.Fatalf("GET /board has no december_crop: %+v", boardScene)
	}

	var vp struct {
		AtEngineScale bool  `json:"at_engine_scale"`
		ScaleRefW     int   `json:"scale_ref_w"`
		Render        []int `json:"render"`
	}
	body := `{"id":"december_crop","image":"autobox://imgs/save_december_crop.png","scale_ref_w":682,"at":[0,40],"fit":"engine_scale"}`
	b, code := bp.post("/pins", body)
	if code != 200 {
		t.Fatalf("POST /pins december_crop: %d %s", code, b)
	}
	if err := json.Unmarshal(b, &vp); err != nil {
		t.Fatalf("POST /pins decode: %v (%s)", err, b)
	}
	if !vp.AtEngineScale || vp.ScaleRefW != 682 || len(vp.Render) != 2 || vp.Render[0] != 61 || vp.Render[1] != 11 {
		t.Errorf("december_crop ViewPin = %+v, want at_engine_scale:true render:[61,11] scale_ref_w:682 (§4.1: round(112*372/682)=61)", vp)
	}
}

// 2. READY-before-pixels (FM1): right after READY, the XGetImage of our own
// drawable (truth) already EQUALS the composited content (board) — the
// pixels were IN the server before READY, not merely requested.
func TestLiveReadyBeforePixels(t *testing.T) {
	display := ensureScratchDisplay(t)
	dir := t.TempDir()
	bp := startBox(t, display, dir, "")

	truth, code := bp.get("/truth.png")
	if code != 200 {
		t.Fatalf("/truth.png status %d", code)
	}
	content, code := bp.get("/board.png")
	if code != 200 {
		t.Fatalf("/board.png status %d", code)
	}
	if !bytes.Equal(truth, content) {
		t.Errorf("truth.png (%d bytes) != board.png (%d bytes) immediately after READY — FM1 write barrier broken", len(truth), len(content))
	}
}

// 3. SIGTERM → exit 0, no goroutine panic, ready-file removed.
func TestLiveSIGTERMExitsZero(t *testing.T) {
	display := ensureScratchDisplay(t)
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready.json")
	bp := startBox(t, display, dir, ready, "-ready-file", ready)
	if _, err := os.Stat(ready); err != nil {
		t.Fatalf("ready-file missing before SIGTERM: %v", err)
	}
	if err := bp.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM: %v", err)
	}
	if code := bp.wait(10 * time.Second); code != 0 {
		t.Fatalf("exit code after SIGTERM = %d, want 0\nstdout:\n%s", code, bp.stdout.String())
	}
	if _, err := os.Stat(ready); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ready-file still exists after orderly SIGTERM shutdown (err=%v)", err)
	}
	all := bp.stdout.String() + bp.stderr.String()
	if strings.Contains(all, "goroutine") && strings.Contains(all, "panic") {
		t.Errorf("panic after SIGTERM:\n%s", all)
	}
}

// 4. POST /shutdown replies, then the SAME orderly teardown (no os.Exit
// from a handler — the reply arrives first).
func TestLiveShutdownRepliesThenExits(t *testing.T) {
	display := ensureScratchDisplay(t)
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready.json")
	bp := startBox(t, display, dir, ready, "-ready-file", ready)

	b, code := bp.post("/shutdown", ``)
	if code != 200 {
		t.Fatalf("POST /shutdown status %d: %s", code, b)
	}
	var reply map[string]string
	if err := json.Unmarshal(b, &reply); err != nil || reply["status"] != "success" {
		t.Fatalf("POST /shutdown reply not the success envelope: %s", b)
	}
	if c := bp.wait(10 * time.Second); c != 0 {
		t.Fatalf("exit code after /shutdown = %d, want 0", c)
	}
	if _, err := os.Stat(ready); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ready-file still exists after POST /shutdown (err=%v)", err)
	}
}

// 5. X death (FM24): a PRIVATE Xvfb is killed under the child; autobox must
// exit NON-ZERO within seconds with exactly ONE NOTE about the server and
// without spinning (< 64 KB of output total).
func TestLiveXDeathExitsNonZeroOnce(t *testing.T) {
	liveLock(t)
	requireScratchDisplay(t) // guard only; the server is private and gets killed
	disp, xvfb, _ := startXvfbPrivate(t, "1280x800x24")
	dir := t.TempDir()
	bp := startBox(t, disp, dir, "")

	if err := xvfb.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM Xvfb: %v", err)
	}
	code := bp.wait(8 * time.Second) // fatals on timeout — that IS the spin/hang guard
	if code == 0 {
		t.Fatalf("autobox exited 0 after its X server died; want non-zero (FM24)")
	}
	out := bp.stdout.String()
	var serverNotes int
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "NOTE") && strings.Contains(line, "server gone") {
			serverNotes++
		}
	}
	if serverNotes != 1 {
		t.Errorf("got %d NOTE lines about the server, want exactly 1\nstdout:\n%s", serverNotes, out)
	}
	if n := len(out) + len(bp.stderr.String()); n >= 64*1024 {
		t.Errorf("%d bytes of output after server death — that is the spin signature (limit 64 KB)", n)
	}
}

// 6. The whole chain: an XTEST click at a zone centre published by the API
// arrives as a click whose press_hit names the zone, whose offset is within
// 2 px, and whose ROOT coordinates equal client + origin taken from an
// INDEPENDENT source (/geometry) — FM10's falsifiable translation claim.
func TestLiveClickHitsClaimBtn(t *testing.T) {
	display := ensureScratchDisplay(t)
	dir := t.TempDir()
	bp := startBox(t, display, dir, "")

	// independent client origin (GET /geometry, TranslateCoordinates):
	var geo struct {
		Client []int `json:"client"` // [x,y,w,h]
	}
	bp.getJSON("/geometry", &geo)
	if len(geo.Client) != 4 {
		t.Fatalf("/geometry client = %v", geo.Client)
	}
	originX, originY := geo.Client[0], geo.Client[1]

	// the zone centre the API publishes (POST /pins echoes the full
	// ViewPin including zones; re-upserting the identical pin is the
	// barrier-backed way to receive it):
	var vp struct {
		Zones []struct {
			ID           string `json:"id"`
			CenterRoot   []int  `json:"center_root"`
			CenterClient []int  `json:"center_client"`
		} `json:"zones"`
	}
	body := `{"id":"plate_frame","image":"autobox://imgs/shopee_plate_372.png","at":[0,40],"fit":"engine_scale","zones":[{"id":"claim_btn","rect":[61,220,61,11]}]}`
	b, code := bp.post("/pins", body)
	if code != 200 {
		t.Fatalf("POST /pins plate_frame: %d %s", code, b)
	}
	if err := json.Unmarshal(b, &vp); err != nil {
		t.Fatalf("decode ViewPin: %v (%s)", err, b)
	}
	if len(vp.Zones) != 1 || vp.Zones[0].ID != "claim_btn" {
		t.Fatalf("no claim_btn zone back from POST /pins: %s", b)
	}
	zc := vp.Zones[0]
	wantClient := [2]int{91, 265} // hand-computed: at(0,40) + zone(61,220,61,11) at scale 1 -> centre (91,265)
	if zc.CenterClient[0] != wantClient[0] || zc.CenterClient[1] != wantClient[1] {
		t.Errorf("center_client = %v, want %v (hand-computed §4.6 mapping)", zc.CenterClient, wantClient[:])
	}
	wantRootX, wantRootY := zc.CenterClient[0]+originX, zc.CenterClient[1]+originY
	if zc.CenterRoot[0] != wantRootX || zc.CenterRoot[1] != wantRootY {
		t.Errorf("center_root = %v, want %d,%d (center_client + /geometry origin — two sources must agree)", zc.CenterRoot, wantRootX, wantRootY)
	}

	// inject the click at the published ROOT point (test-only XTEST):
	conn := testConn(t, display)
	clickAt(t, conn, zc.CenterRoot[0], zc.CenterRoot[1], 1)

	// read the event back through the cursor:
	deadline := time.Now().Add(5 * time.Second)
	var ev struct {
		Kind     string `json:"kind"`
		Client   []int  `json:"client"`
		Root     []int  `json:"root"`
		PressHit *struct {
			Found  bool   `json:"found"`
			Pin    string `json:"pin"`
			Zone   string `json:"zone"`
			Offset []int  `json:"offset"`
		} `json:"press_hit"`
	}
	var events struct {
		Events []json.RawMessage `json:"events"`
	}
	for {
		if time.Now().After(deadline) {
			t.Fatalf("no click event within 5s\nstdout:\n%s", bp.stdout.String())
		}
		bp.getJSON("/events?since=0&kind=click", &events)
		if len(events.Events) > 0 {
			last := events.Events[len(events.Events)-1]
			if err := json.Unmarshal(last, &ev); err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ev.Kind != "click" {
		t.Errorf("kind = %q, want click", ev.Kind)
	}
	if ev.PressHit == nil || !ev.PressHit.Found || ev.PressHit.Zone != "claim_btn" {
		t.Fatalf("press_hit = %+v, want zone claim_btn", ev.PressHit)
	}
	t.Logf("click event: kind=%s client=%v root=%v press_hit=%s/%s offset=%v",
		ev.Kind, ev.Client, ev.Root, ev.PressHit.Pin, ev.PressHit.Zone, ev.PressHit.Offset)
	if len(ev.PressHit.Offset) != 2 || abs(ev.PressHit.Offset[0]) > 2 || abs(ev.PressHit.Offset[1]) > 2 {
		t.Errorf("press_hit.offset = %v, want |offset| <= 2", ev.PressHit.Offset)
	}
	if len(ev.Client) != 2 || len(ev.Root) != 2 {
		t.Fatalf("event client/root missing: %+v", ev)
	}
	// root (from the EVENT) == client (from the EVENT) + origin (from
	// /geometry): the translation claim, from independent sources (FM10).
	if ev.Root[0] != ev.Client[0]+originX || ev.Root[1] != ev.Client[1]+originY {
		t.Errorf("root %v != client %v + origin (%d,%d) = (%d,%d) — client→root translation falsified",
			ev.Root, ev.Client, originX, originY, ev.Client[0]+originX, ev.Client[1]+originY)
	}
	// and the click landed where the API SAID it would (±2 px):
	if d := abs(ev.Root[0] - zc.CenterRoot[0]); d > 2 {
		t.Errorf("click root x %d is %d px from the published center_root x %d", ev.Root[0], d, zc.CenterRoot[0])
	}
}

// 7. -print-config via the REAL binary (the S14 determinism gate is also
// proven headless in cli_test.go; row 28 asked for the exec proof too).
func TestLivePrintConfigBinaryDeterministic(t *testing.T) {
	ensureScratchDisplay(t)
	bin := buildAutobox(t)
	var first []byte
	for i := 0; i < 2; i++ {
		cmd := exec.Command(bin, "-print-config")
		cmd.Env = append(os.Environ(), "DISPLAY=") // deterministic: no env-dependent keys expected either way
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("-print-config run %d: %v\n%s", i, err, out)
		}
		if i == 0 {
			first = out
			continue
		}
		if !bytes.Equal(first, out) {
			t.Errorf("two -print-config invocations differ:\n%s\n---\n%s", first, out)
		}
	}
}

// 8. The S14 headless gate through the real binary, asserted from a Live
// run so the rc is proven in the same suite: env -u DISPLAY -check exits 0
// on the clean spec and non-zero naming the missing spec + embedded names
// on a bad one. (No X is opened by either — the child runs with DISPLAY
// forcibly unset.)
func TestLiveCheckBinaryExitCodes(t *testing.T) {
	ensureScratchDisplay(t)
	bin := buildAutobox(t)
	env := append(os.Environ(), "DISPLAY=")

	cmd := exec.Command(bin, "-check", "-spec", "autobox://specs/shopee_plate.yaml")
	// ensure the child env is what we pass (no inherited DISPLAY)
	cmd.Env = env
	good, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("-check on the clean spec exited %v\n%s", err, good)
	}
	if !json.Valid(bytes.TrimSpace(lastJSON(good))) {
		t.Errorf("-check did not print a JSON ledger:\n%s", good)
	}

	cmd = exec.Command(bin, "-check", "-spec", "autobox://specs/nope.yaml")
	cmd.Env = env
	bad, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("-check on a missing spec exited 0:\n%s", bad)
	}
	s := string(bad)
	if !strings.Contains(s, "nope.yaml") || !strings.Contains(s, "specs/shopee_plate.yaml") {
		t.Errorf("missing-spec error names neither the spec nor the embedded names:\n%s", s)
	}
}

func lastJSON(b []byte) []byte {
	i := bytes.Index(b, []byte("["))
	if i < 0 {
		return b
	}
	return b[i:]
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
