package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jezek/xgbutil"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/capture"
)

// Everything a request needs that is specific to "start this program, then look
// at it": the child process and its exit, the names its window can be found
// under, the wait for it to map, and the wait for it to actually paint.
//
// These live apart from the HTTP handler because they are the part an agent
// loop touches on every iteration, and every failure here used to arrive as one
// shared sentence — "window not found" — that named none of the real causes:
// the app crashed on startup, the toolkit sets no _NET_WM_PID, the window was
// mapped but still blank, the display had no screen. Each now has its own.

const (
	// defaultLaunchTimeout bounds the wait for a launched program's window to
	// appear. Five seconds was the old ceiling and it was tuned for a shell
	// script; a JVM, an Electron app or a Gio binary on a software-rendered
	// Xvfb routinely needs longer, and a miss costs the caller a retry anyway.
	defaultLaunchTimeout = 10 * time.Second

	// runWindowWait is the wait an automation run gets for its window, which is
	// what it always was. A capture loop wants a generous ceiling because it asked
	// for a program by name; a run that mistargets a selector should answer 404
	// soon rather than late, and its steps carry their own waits.
	runWindowWait = 5 * time.Second

	launchPoll = 100 * time.Millisecond

	// defaultPaintWait bounds the auto-settle: how long a freshly launched app
	// may keep handing back a blank frame. Long enough for a slow first paint,
	// short enough that an app which draws nothing forever is a fast answer.
	defaultPaintWait = 4 * time.Second
	paintPoll        = 200 * time.Millisecond

	// launchStderrKeep is how much of the child's stderr travels back in an
	// error. A startup failure is usually one line; a crash loop is many.
	launchStderrKeep = 4096

	// stopGrace is how long a launched app gets to exit on SIGTERM before it is
	// killed outright. An app that wants to save state gets the grace; one that
	// ignores the signal does not get to hold the loop.
	stopGrace = 3 * time.Second

	// forkGrace is how much longer the window search continues after the started
	// process is already gone. A launcher that exec'd its program means there is
	// no window coming; a launcher that forked one (an updater, `nohup x &`) means
	// the window belongs to a child and may still be a moment away.
	forkGrace = 1500 * time.Millisecond
)

// lockedBuffer keeps the tail of a child's stderr. The child writes from the
// runtime's copy goroutine while the request reads it to build an error, so it
// needs a lock, and a request must never print a buffer that grew without bound.
type lockedBuffer struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	keep int
}

func newLockedBuffer(keep int) *lockedBuffer {
	return &lockedBuffer{keep: keep}
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	if b.keep > 0 && b.buf.Len() > b.keep {
		trimmed := b.buf.Bytes()[b.buf.Len()-b.keep:]
		rest := append([]byte(nil), trimmed...)
		b.buf.Reset()
		b.buf.Write(rest)
	}
	return n, err
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}

// launchedApp is a program this request started.
type launchedApp struct {
	pid    int
	pgid   int
	stderr *lockedBuffer
	// exited is closed when the program is gone. It carries no value on purpose:
	// a "did it exit yet?" check must not consume the answer, or the second
	// caller would be told the process is still running.
	exited  chan struct{}
	name    string // what its window probably answers to (basename of the program)
	cmdline string

	exitMu  sync.Mutex
	exitErr error // written before exited is closed
}

// launchApp starts a program for a capture.
//
// It runs through a shell so a quoted argument survives: "scrcpy --window-title
// 'Pixel 3a'" used to be split on every space, which reached the program as four
// arguments and a truncated title. The command is then exec'd, so the process
// started here becomes the program itself and _NET_WM_PID still identifies it (a
// plain shell wrapper would leave the window owned by a child of the pid being
// waited on).
//
// The child gets its own process group, for two reasons: killing it takes its
// helpers with it, and a Ctrl+C aimed at the terminal running this program no
// longer silently stops an app some agent is halfway through looking at.
func launchApp(display, launchCmd string) (*launchedApp, error) {
	shell := "bash"
	if _, err := exec.LookPath(shell); err != nil {
		shell = "sh"
		if _, err2 := exec.LookPath(shell); err2 != nil {
			return nil, fmt.Errorf("no shell available to launch %q", launchCmd)
		}
	}
	line := strings.TrimSpace(launchCmd)
	if line == "" {
		return nil, fmt.Errorf("launch command is empty")
	}
	if !strings.ContainsAny(line, ";|&") && !strings.HasPrefix(line, "exec ") {
		line = "exec " + line
	}
	cmd := exec.Command(shell, "-c", line)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if display != "" {
		// The child inherits this daemon's environment, so without this an app
		// asked for on ":55" appears on the daemon's display instead — and the
		// window search then runs on ":55", so it can never be found.
		cmd.Env = append(os.Environ(), "DISPLAY="+display)
	}
	app := &launchedApp{
		stderr:  newLockedBuffer(launchStderrKeep),
		exited:  make(chan struct{}),
		name:    SelectorName(launchCmd),
		cmdline: launchCmd,
	}
	// stderr goes to the buffer as well as the daemon log: an app that dies on
	// a virtual display is usually missing a driver or a library, and the one
	// line saying so was only ever visible in a terminal nobody was watching.
	cmd.Stderr = io.MultiWriter(os.Stderr, app.stderr)
	// Wait returns once the program is gone, but it also waits for the stderr
	// copier, and a grandchild that outlives the program keeps that pipe open —
	// which would leave "did it exit?" unanswered forever.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to launch application: %w", err)
	}
	app.pid = cmd.Process.Pid
	app.pgid = cmd.Process.Pid // Setpgid: the child leads its own group
	go func() {
		err := cmd.Wait()
		app.exitMu.Lock()
		app.exitErr = err
		app.exitMu.Unlock()
		close(app.exited)
	}()
	return app, nil
}

// hasExited reports whether the launched program is gone. A program that exits
// before mapping any window must be reported as itself, not as a missing window.
func (a *launchedApp) hasExited() bool {
	if a == nil {
		return false
	}
	select {
	case <-a.exited:
		return true
	default:
		return false
	}
}

// note is what the caller gets to know about the process: its pid, and, if it
// already died, how.
func (a *launchedApp) note() string {
	if a == nil {
		return ""
	}
	if !a.hasExited() {
		return fmt.Sprintf("pid %d is still running", a.pid)
	}
	a.exitMu.Lock()
	exitErr := a.exitErr
	a.exitMu.Unlock()
	msg := fmt.Sprintf("pid %d exited (%v)", a.pid, exitErr)
	if tail := a.stderr.String(); tail != "" {
		// The last lines are the interesting ones when a program floods output.
		lines := strings.Split(tail, "\n")
		if len(lines) > 6 {
			lines = lines[len(lines)-6:]
		}
		msg += "; last stderr: " + strings.TrimSpace(strings.Join(lines, " | "))
	}
	return msg
}

// stop terminates the launched program and everything in its process group.
func (a *launchedApp) stop(grace time.Duration) error {
	if a == nil {
		return nil
	}
	if a.hasExited() {
		return nil
	}
	if grace <= 0 {
		grace = stopGrace
	}
	if err := signalGroup(a.pgid, syscall.SIGTERM); err != nil {
		return err
	}
	if exitedWithin(a.exited, grace) {
		return nil
	}
	// The group ignored a polite request; the reaper's own deadline (WaitDelay)
	// still bounds this, so the answer is reported rather than waited on forever.
	if err := signalGroup(a.pgid, syscall.SIGKILL); err != nil {
		return err
	}
	if exitedWithin(a.exited, grace) {
		return nil
	}
	return fmt.Errorf("pid %d is still running after SIGTERM and SIGKILL to its process group", a.pid)
}

// exitedWithin waits for an exit signal, and says so when it is still waiting.
func exitedWithin(exited <-chan struct{}, d time.Duration) bool {
	select {
	case <-exited:
		return true
	case <-time.After(d):
		return false
	}
}

// signalGroup signals every process in a group. A group whose leader is gone may
// already be empty (ESRCH), which is the outcome wanted; EPERM is not - that group
// is somebody else's to stop, and reporting it as a success would let a caller
// believe an app it did not kill had gone away.
func signalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 0 {
		return nil
	}
	err := syscall.Kill(-pgid, sig) // negative pid: the process group
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal %d to process group %d: %w", int(sig), pgid, err)
	}
	return nil
}

// SelectorName guesses what a launched program's window answers to.
//
// _NET_WM_PID is optional, and toolkits that do not set it are not rare: any raw
// X client and several Go and Java UIs leave it at 0, which makes a launched app
// unfindable by pid. WM_CLASS and the title, on the other hand, almost always
// carry the program name — so the basename of the thing that was started is the
// selector that makes "launch this binary and show it to me" work without the
// caller first having to discover the class by hand.
func SelectorName(launchCmd string) string {
	fields := strings.Fields(strings.TrimSpace(launchCmd))
	var program string
	for _, f := range fields {
		// Skip "exec" and any environment assignments a caller put in front of the
		// program (DISPLAY=:0 ./app, LIBGL_ALWAYS_SOFTWARE=1 java ...).
		if f == "exec" || strings.Contains(f, "=") {
			continue
		}
		program = f
		break
	}
	if program == "" {
		return ""
	}
	name := filepath.Base(strings.Trim(program, "\"'"))
	if name == "." || name == "/" || name == ".." {
		return ""
	}
	// .exe and .AppImage are part of a file name; no window class repeats them.
	for _, ext := range []string{".exe", ".AppImage", ".bin"} {
		if len(name) > len(ext) && strings.EqualFold(name[len(name)-len(ext):], ext) {
			name = name[:len(name)-len(ext)]
			break
		}
	}
	// A version suffix is in the file name, not in the class: "foo-1.2.3".
	if i := strings.IndexByte(name, '-'); i > 0 {
		rest := name[i+1:]
		if len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
			name = name[:i]
		}
	}
	return name
}

// windowCandidate is one way to look for the window a request means. They are
// tried in order, most specific first, and the label is what comes back in the
// error when all of them miss.
type windowCandidate struct {
	label string
	pid   int
	class string
	title string
	// except holds windows that were already on the screen when the program was
	// started, so they cannot be the program's own window. Only the program-name
	// lookup uses it, and only it may: a selector the caller named is allowed to
	// find a window that was already open, which is the documented way to reuse a
	// running app.
	except map[uint32]bool
}

// windowCandidates is the lookup order for a request.
//
// A selector the caller named always wins, because it is the only thing that
// distinguishes two windows of the same program. Then the pid, when there is one.
// Then the program name, which is what saves the caller from having to know the
// pid is not published — restricted to the windows that appeared after the launch
// (before), because the name of a program is also a substring of a great many
// window titles that were there first.
func windowCandidates(reqPID int, reqClass, reqTitle string, app *launchedApp, existing map[uint32]bool) []windowCandidate {
	var out []windowCandidate
	add := func(c windowCandidate) {
		for _, existing := range out {
			if existing.label == c.label && existing.pid == c.pid && existing.class == c.class && existing.title == c.title {
				return
			}
		}
		out = append(out, c)
	}
	switch {
	case reqClass != "" || reqTitle != "":
		c := windowCandidate{label: "class/title", pid: reqPID, class: reqClass, title: reqTitle}
		if reqPID > 0 {
			c.label = fmt.Sprintf("pid=%d class=%q title=%q", reqPID, reqClass, reqTitle)
		}
		add(c)
	case reqPID > 0:
		add(windowCandidate{label: fmt.Sprintf("pid=%d", reqPID), pid: reqPID})
	}
	if app != nil {
		if app.pid > 0 && reqPID == 0 {
			add(windowCandidate{label: fmt.Sprintf("launched pid=%d", app.pid), pid: app.pid})
		}
		if app.name != "" {
			// One candidate covers WM_CLASS (class and instance) and the title:
			// MatchWindowTitleClass treats them as alternatives.
			add(windowCandidate{
				label:  fmt.Sprintf("program name %q", app.name),
				class:  app.name,
				title:  app.name,
				except: existing,
			})
		}
	}
	if len(out) == 0 {
		// Nothing to go on. FindWindow with no selector and no pid returns the
		// largest window on the display, which is a better answer than "no
		// selector" for a caller that asked for a screenshot of a launched app.
		add(windowCandidate{label: "largest window"})
	}
	return out
}

// waitForWindow polls the display until one of the candidates names a mapped
// window, then raises it (unless the caller will not act on the screen) and
// reports which candidate won.
func waitForWindow(xu *xgbutil.XUtil, cands []windowCandidate, timeout time.Duration, app *launchedApp, activate bool) (automation.WindowInfo, string, error) {
	deadline := time.Now().Add(timeout)
	var exitedAt time.Time
	for {
		for _, c := range cands {
			info, err := automation.FindWindowExcept(xu, c.class, c.title, c.pid, c.except)
			if err == nil {
				if activate {
					if rerr := activateAndRaiseWindow(xu, info.ID); rerr != nil {
						// A window that was found but cannot be raised is still the
						// window: report the trouble, keep the screenshot.
						fmt.Printf("[API] %v\n", rerr)
					}
				}
				return info, c.label, nil
			}
			// A failed ENUMERATION (dead connection, X I/O error) is not a miss:
			// polling a broken connection for the whole timeout answered "window
			// not found" while the truth was "the X server is gone". Surface it now;
			// the caller's retry (and the HTTP 404) must not pretend otherwise.
			if errors.Is(err, automation.ErrWindowEnumeration) {
				return automation.WindowInfo{}, "", err
			}
		}
		if app.hasExited() {
			if exitedAt.IsZero() {
				exitedAt = time.Now()
			}
			if time.Since(exitedAt) > forkGrace {
				break
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(launchPoll)
	}
	return automation.WindowInfo{}, "", windowMissError(xu, cands, time.Since(deadline.Add(-timeout)), app)
}

// windowMissError says which of the real reasons this was: no selector matched,
// and here is what is on the screen instead, plus what became of the program
// that was started for the request.
func windowMissError(xu *xgbutil.XUtil, cands []windowCandidate, elapsed time.Duration, app *launchedApp) error {
	tried := make([]string, 0, len(cands))
	for _, c := range cands {
		tried = append(tried, c.label)
	}
	msg := fmt.Sprintf("no window matched %s after %s", strings.Join(tried, ", "), elapsed.Truncate(100*time.Millisecond))
	if app != nil {
		msg += fmt.Sprintf(" (launched %q: %s)", app.cmdline, app.note())
	} else {
		msg += " (no program was launched for this request)"
	}
	switch {
	case app != nil && app.hasExited():
		// The program is gone, so the search is not the problem. Say what to fix.
		msg += "; the program this request launched exited, so no window can appear: " +
			"fix the command or the startup error above, then ask again"
	default:
		if listing := describeWindows(xu); listing != "" {
			msg += "; windows on this display: " + listing
		}
		msg += "; pass class or title to pick one (a single-instance app that raised a window it " +
			"already owned shows up there, not as a new one), or a longer launch_timeout if the app is simply slow to map"
	}
	return fmt.Errorf("%s", msg)
}

// windowSnapshot lists what is on a display right now, so a search started after
// a program was launched can be told to look only at what appeared afterwards.
// A failing listing is not an error worth failing a capture over: no snapshot
// means the program-name lookup is as permissive as it was before.
func windowSnapshot(xu *xgbutil.XUtil) map[uint32]bool {
	wins, err := automation.ListWindows(xu)
	if err != nil {
		return nil
	}
	out := make(map[uint32]bool, len(wins))
	for _, w := range wins {
		out[w.ID] = true
	}
	return out
}

// describeWindows renders what a display offers, which is the difference between
// an agent guessing a class and reading it.
func describeWindows(xu *xgbutil.XUtil) string {
	wins, err := automation.ListWindows(xu)
	if err != nil || len(wins) == 0 {
		return ""
	}
	const max = 6
	parts := make([]string, 0, max)
	for i, w := range wins {
		if i >= max {
			parts = append(parts, fmt.Sprintf("… (%d more)", len(wins)-max))
			break
		}
		name := w.Class
		if name == "" {
			name = w.Instance
		}
		parts = append(parts, fmt.Sprintf("%s pid=%d class=%q title=%q", w.IDHex, w.PID, name, truncate(w.Title, 40)))
	}
	return strings.Join(parts, ", ")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// captureSettled grabs the frame the caller asked for, after giving a freshly
// launched app a chance to paint.
//
// A window is mapped before it has drawn anything, so the first frame of a
// launch is the Xvfb black or the toolkit's background colour. Capturing it is
// not a fast screenshot, it is a wrong one: a vision loop reads the image, decides
// the UI is broken, and the next iteration blames the change it just made. When a
// program was launched, keep grabbing until the frame says something or the
// ceiling passes.
//
// settle == nil   -> auto: grab, and retry while the frame is one flat colour.
// settle == 0     -> grab once, now.
// settle  > 0     -> wait that long, then grab once (the caller knows best).
func captureSettled(cfg capture.CaptureConfig, settle *float64, autoCeiling time.Duration) (image.Image, error) {
	if settle != nil {
		if *settle > 0 {
			time.Sleep(time.Duration(*settle * float64(time.Second)))
		}
		return capture.CaptureScreen(cfg)
	}
	if autoCeiling <= 0 {
		return capture.CaptureScreen(cfg)
	}
	deadline := time.Now().Add(autoCeiling)
	// A countdown belongs to the first grab only. Re-arming it per retry would
	// charge the caller for the same wait once per frame — and redraw the countdown
	// box in the picture being checked.
	grab := cfg
	for {
		img, err := capture.CaptureScreen(grab)
		if err != nil {
			return nil, err
		}
		grab.Delay = 0 // the countdown was for the first frame, not for every one
		if !frameIsFlat(img) || time.Now().After(deadline) {
			return img, nil
		}
		time.Sleep(paintPoll)
	}
}

// frameIsFlat reports whether the whole frame is one colour, sampled on a grid.
// Sampling rather than scanning: this runs on every retry, and a frame with two
// colours split down the middle is already an app that painted.
func frameIsFlat(img image.Image) bool {
	if img == nil {
		return true
	}
	b := img.Bounds()
	if b.Dx() < 2 || b.Dy() < 2 {
		return true
	}
	const probes = 8
	first := img.At(b.Min.X+1, b.Min.Y+1)
	for iy := 0; iy < probes; iy++ {
		y := b.Min.Y + (b.Dy()-1)*(2*iy+1)/(2*probes)
		for ix := 0; ix < probes; ix++ {
			x := b.Min.X + (b.Dx()-1)*(2*ix+1)/(2*probes)
			if !sameColor(first, img.At(x, y)) {
				return false
			}
		}
	}
	return true
}

func sameColor(a, b color.Color) bool {
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()
	return ar == br && ag == bg && ab == bb && aa == ba
}

// requestSeconds validates a duration sent in seconds against the same ceiling
// as "delay", so no request can hold the API open past what the operator allowed.
func requestSeconds(seconds float64, limit int, name string) (time.Duration, error) {
	if seconds < 0 {
		return 0, fmt.Errorf("%s must not be negative, got %g seconds", name, seconds)
	}
	if seconds == 0 {
		return 0, nil
	}
	if limit > 0 && seconds > float64(limit) {
		return 0, fmt.Errorf("%s of %g seconds exceeds api_max_run_duration_seconds (%ds)", name, seconds, limit)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}
