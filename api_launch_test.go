package main

import (
	"errors"
	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	"zen-cap/pkg/capture"
)

// stubGrab replaces the pixel source for the duration of a test. CaptureScreen is
// a package variable in pkg/capture precisely so the wait-for-paint logic can be
// exercised without an X server.
func stubGrab(t *testing.T, fn func(cfg capture.CaptureConfig, call int) (image.Image, error)) *int {
	t.Helper()
	old := capture.CaptureScreen
	calls := new(int)
	capture.CaptureScreen = func(cfg capture.CaptureConfig) (image.Image, error) {
		*calls++
		return fn(cfg, *calls)
	}
	t.Cleanup(func() { capture.CaptureScreen = old })
	return calls
}

func solid(w, h int, c color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	return img
}

// painted is a flat frame with a band down one edge: an app that drew something.
func painted(w, h int) image.Image {
	img := solid(w, h, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	for y := 0; y < h; y++ {
		for x := 0; x < 3; x++ {
			img.(*image.RGBA).Set(x, y, color.RGBA{R: 250, G: 250, B: 250, A: 255})
		}
	}
	return img
}

func TestSelectorName(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{"/media/jang/home/Deve/zen-cap/cmd/autopad/out/autopad", "autopad"},
		{"./out/autopad --config x.yaml", "autopad"},
		{"exec foo", "foo"},
		{"DISPLAY=:0 java -jar app.jar", "java"},
		{"LIBGL_ALWAYS_SOFTWARE=1 /opt/Foo_Bar/bin/Foo_Bar", "Foo_Bar"},
		{"/opt/App.AppImage --quiet", "App"},
		{"xterm -e top", "xterm"},
		{"", ""},
		{"   ", ""},
		{"./", ""},
	}
	for _, c := range cases {
		if got := SelectorName(c.cmd); got != c.want {
			t.Errorf("SelectorName(%q) = %q, want %q", c.cmd, got, c.want)
		}
	}
}

func TestVersionSuffixIsNotPartOfAClass(t *testing.T) {
	if got := SelectorName("/opt/Foo-1.2.3/bin/Foo-1.2.3"); got != "Foo" {
		t.Errorf("SelectorName with a version suffix = %q, want %q", got, "Foo")
	}
	// A hyphen that is not a version stays: autopad-ui is its own class.
	if got := SelectorName("./autopad-ui"); got != "autopad-ui" {
		t.Errorf("SelectorName(./autopad-ui) = %q", got)
	}
}

func TestWindowCandidatesOrder(t *testing.T) {
	app := &launchedApp{pid: 4242, name: "autopad"}

	// The classic agent call: only a program was named. The launched pid is tried
	// first, then the program name, because a toolkit that publishes no
	// _NET_WM_PID (a Gio app, a raw X client) is otherwise unfindable.
	cands := windowCandidates(0, "", "", app, nil)
	if len(cands) != 2 {
		t.Fatalf("launch-only candidates = %+v, want 2", cands)
	}
	if cands[0].pid != 4242 || cands[0].class != "" {
		t.Errorf("first candidate = %+v, want the launched pid", cands[0])
	}
	if cands[1].class != "autopad" || cands[1].title != "autopad" || cands[1].pid != 0 {
		t.Errorf("second candidate = %+v, want the program name in class and title", cands[1])
	}

	// A selector the caller named is never overridden: it is the only thing that
	// tells two windows of one program apart.
	cands = windowCandidates(0, "firefox", "", app, nil)
	if cands[0].class != "firefox" {
		t.Errorf("caller class was not first: %+v", cands[0])
	}

	// An explicit pid the caller already knows beats a guess.
	cands = windowCandidates(999, "", "", app, nil)
	if cands[0].pid != 999 {
		t.Errorf("explicit pid was not first: %+v", cands[0])
	}
	// ...but the launched pid is not listed twice.
	cands = windowCandidates(4242, "", "", app, nil)
	if len(cands) != 2 {
		t.Errorf("launched pid listed twice: %+v", cands)
	}

	// Nothing at all to go on still yields one candidate rather than none.
	cands = windowCandidates(0, "", "", nil, nil)
	if len(cands) != 1 {
		t.Errorf("no-selector candidates = %+v, want exactly 1", cands)
	}
}

func TestProgramNameLookupIgnoresWindowsThatWereAlreadyThere(t *testing.T) {
	// The blocker case: launch "xterm" (or any name that is also a substring of a
	// window title the user already has open) and the largest-area rule would pick
	// the stale window — a maximized terminal beats a fresh app window. A candidate
	// that means "the window that appeared" must say so.
	existing := map[uint32]bool{7: true, 9: true}
	app := &launchedApp{pid: 4242, name: "xterm"}
	cands := windowCandidates(0, "", "", app, existing)
	name := cands[len(cands)-1]
	if !name.except[7] || !name.except[9] || len(name.except) != 2 {
		t.Errorf("program-name lookup does not exclude the pre-existing windows: %+v", name)
	}
	if pid := cands[0]; len(pid.except) != 0 {
		t.Errorf("a pid cannot belong to a window that existed before the launch: %+v", pid)
	}
	// A selector the caller named is allowed to find a window that was already
	// open, which is how a running app is addressed rather than a new copy.
	cands = windowCandidates(0, "xterm", "", app, existing)
	if len(cands[0].except) != 0 {
		t.Errorf("the caller's own selector must not be restricted: %+v", cands[0])
	}
}

func TestFrameIsFlat(t *testing.T) {
	if !frameIsFlat(solid(200, 100, color.RGBA{R: 12, G: 34, B: 56, A: 255})) {
		t.Error("a single-colour frame must count as not yet painted")
	}
	if frameIsFlat(painted(200, 100)) {
		t.Error("a frame with content in it must not count as blank")
	}
	if !frameIsFlat(nil) {
		t.Error("nil is blank")
	}
	if !frameIsFlat(image.NewRGBA(image.Rect(0, 0, 1, 1))) {
		t.Error("a 1x1 frame tells nothing")
	}
}

func TestCaptureSettledWaitsForPaint(t *testing.T) {
	// A launched app that paints on its third frame: auto-settle must return that
	// frame, not the first blank one it saw.
	calls := stubGrab(t, func(_ capture.CaptureConfig, n int) (image.Image, error) {
		if n <= 2 {
			return solid(64, 64, color.Black), nil
		}
		return painted(64, 64), nil
	})

	img, err := captureSettled(capture.CaptureConfig{}, nil, 3*time.Second)
	if err != nil {
		t.Fatalf("captureSettled: %v", err)
	}
	if *calls != 3 {
		t.Errorf("grabbed %d times, want 3 (retry until painted)", *calls)
	}
	if frameIsFlat(img) {
		t.Error("returned the blank frame")
	}
}

func TestCaptureSettledZeroGrabsOnce(t *testing.T) {
	calls := stubGrab(t, func(_ capture.CaptureConfig, n int) (image.Image, error) {
		return solid(64, 64, color.Black), nil
	})
	zero := 0.0
	if _, err := captureSettled(capture.CaptureConfig{}, &zero, 3*time.Second); err != nil {
		t.Fatalf("captureSettled: %v", err)
	}
	if *calls != 1 {
		t.Errorf("grabbed %d times, want exactly 1 (settle 0 means grab now)", *calls)
	}
}

func TestCaptureSettledFixedWaitGrabsOnce(t *testing.T) {
	calls := stubGrab(t, func(_ capture.CaptureConfig, n int) (image.Image, error) {
		return painted(64, 64), nil
	})
	settle := 0.1
	if _, err := captureSettled(capture.CaptureConfig{}, &settle, 3*time.Second); err != nil {
		t.Fatalf("captureSettled: %v", err)
	}
	if *calls != 1 {
		t.Errorf("grabbed %d times, want exactly 1 after an explicit settle", *calls)
	}
}

func TestCaptureSettledNoCeilingGrabsOnce(t *testing.T) {
	// A capture that named no program is not a launch: it must stay as fast as it
	// always was.
	calls := stubGrab(t, func(_ capture.CaptureConfig, n int) (image.Image, error) {
		return solid(64, 64, color.Black), nil
	})
	if _, err := captureSettled(capture.CaptureConfig{}, nil, 0); err != nil {
		t.Fatalf("captureSettled: %v", err)
	}
	if *calls != 1 {
		t.Errorf("grabbed %d times, want 1 (no launch, no settle)", *calls)
	}
}

func TestCaptureSettledCeilingIsBounded(t *testing.T) {
	// An app that never paints must be a fast answer, not a hang.
	calls := stubGrab(t, func(_ capture.CaptureConfig, n int) (image.Image, error) {
		return solid(32, 32, color.Black), nil
	})
	start := time.Now()
	img, err := captureSettled(capture.CaptureConfig{}, nil, 400*time.Millisecond)
	if err != nil {
		t.Fatalf("captureSettled: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("took %s for a 400ms ceiling", elapsed)
	}
	if img == nil {
		t.Error("an app that never paints still gets its frame back")
	}
	if *calls < 2 {
		t.Errorf("grabbed %d times, want a retry before giving up", *calls)
	}
}

func TestCaptureSettledReportsGrabFailure(t *testing.T) {
	stubGrab(t, func(_ capture.CaptureConfig, n int) (image.Image, error) {
		return nil, errors.New("xcbgrab: Permission denied")
	})
	if _, err := captureSettled(capture.CaptureConfig{}, nil, 2*time.Second); err == nil {
		t.Error("a failing grab must not be retried into silence")
	}
}

func launchedForTest(pid int, name, cmdline, stderr string, exited bool, exitErr error) *launchedApp {
	a := &launchedApp{
		pid:     pid,
		name:    name,
		cmdline: cmdline,
		stderr:  newLockedBuffer(launchStderrKeep),
		exited:  make(chan struct{}),
	}
	a.stderr.Write([]byte(stderr))
	if exitErr != nil {
		a.exitErr = exitErr
	}
	if exited {
		close(a.exited)
	}
	return a
}

func TestWindowMissErrorNamesTheCause(t *testing.T) {
	// A program that died on a virtual display used to be reported as a missing
	// window; the answer has to carry the exit and the stderr instead.
	app := launchedForTest(777, "brokenui", "/tmp/brokenui",
		"libGL.so.1: cannot open shared object file: No such file or directory\n", true,
		errors.New("exit status 127"))

	msg := windowMissError(nil, windowCandidates(0, "", "", app, nil), 10*time.Second, app).Error()
	for _, want := range []string{"brokenui", "libGL.so.1", "exit status 127", "fix the command"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error does not mention %q:\n%s", want, msg)
		}
	}
}

func TestWindowMissErrorStillRunningReportsThePid(t *testing.T) {
	app := launchedForTest(4242, "slowui", "/tmp/slowui", "", false, nil)
	msg := windowMissError(nil, windowCandidates(0, "", "", app, nil), 10*time.Second, app).Error()
	if !strings.Contains(msg, "pid 4242 is still running") {
		t.Errorf("a running app must be reported as running:\n%s", msg)
	}
	if !strings.Contains(msg, "class") {
		t.Errorf("the answer must say how to disambiguate:\n%s", msg)
	}
}

func TestLaunchedAppNoteIsQuietWhileRunning(t *testing.T) {
	app := launchedForTest(5, "x", "x", "noise on stderr\n", false, nil)
	if got := app.note(); !strings.Contains(got, "still running") || strings.Contains(got, "noise") {
		t.Errorf("note() while running = %q, want the pid only", got)
	}
}

func TestRequestSecondsCap(t *testing.T) {
	if _, err := requestSeconds(-1, 0, "settle"); err == nil {
		t.Error("negative durations are refused")
	}
	if _, err := requestSeconds(120, 30, "launch_timeout"); err == nil {
		t.Error("the api_max_run_duration_seconds ceiling applies to launch_timeout too")
	}
	if d, err := requestSeconds(0, 30, "settle"); err != nil || d != 0 {
		t.Errorf("0 seconds: %v, %v", d, err)
	}
	if d, err := requestSeconds(2.5, 30, "settle"); err != nil || d != 2500*time.Millisecond {
		t.Errorf("2.5 seconds: %v, %v", d, err)
	}
}

func TestHasExitedIsRepeatable(t *testing.T) {
	// A liveness check that consumed its answer would tell the second asker the
	// process was still running, which is how a dead program ended up reported as
	// a window that had not appeared yet.
	app := launchedForTest(1, "x", "x", "", false, nil)
	if app.hasExited() {
		t.Fatal("a live program reports as exited")
	}
	close(app.exited)
	for i := 0; i < 3; i++ {
		if !app.hasExited() {
			t.Fatalf("call %d reports a dead program as running", i+1)
		}
	}
	if !strings.Contains(app.note(), "exited") {
		t.Errorf("note() = %q", app.note())
	}
}
