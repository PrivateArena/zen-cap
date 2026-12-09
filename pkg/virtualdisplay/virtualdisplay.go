// Package virtualdisplay owns headless X servers (Xvfb) so a capture or an
// automation run can be given a screen nobody is looking at.
//
// The API already accepts an explicit display (":55"), which means somebody
// else started and reaps that X server. That is fine for a lab and wrong for an
// agent loop: an agent that wants "run this app where I cannot see it" must not
// have to open a terminal, pick a free display number by hand, remember to kill
// the server later, and hope the number it chose was still free. A Pool starts
// Xvfb as its own child, chooses a number nobody is using, and stops it again
// when the caller says the screen is finished with.
package virtualdisplay

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Default geometry: wide enough for a desktop app, short enough that a grab
// stays cheap. Xvfb's own default (640x480) clips most real UIs.
const (
	DefaultWidth  = 1280
	DefaultHeight = 800
	DefaultDepth  = 24

	// firstDisplay/lastDisplay bound the probe for a free number. :0..:96 belong
	// to real seats and to screens the user started by hand; :97 starts above the
	// number pkg/target's vfb backend uses, so the two cannot collide.
	firstDisplay = 97
	lastDisplay  = 199

	// socketWait is how long a started Xvfb gets to create its unix socket.
	socketWait = 5 * time.Second
	socketPoll = 50 * time.Millisecond

	// stopGrace is how long Xvfb gets to leave on its own before SIGKILL.
	stopGrace = 2 * time.Second

	// startTries is how many display numbers one start may walk through before
	// giving up: a number that looks free can be taken by the time Xvfb binds it.
	startTries = 3
)

// Display is one Xvfb started by this package.
type Display struct {
	Name   string // X display name, e.g. ":97"
	Width  int
	Height int
	Depth  int
	Spec   string // geometry key, e.g. "1280x800x24"

	cmd *exec.Cmd
	pid int

	// exited is closed by the reaper goroutine started in startXvfb. It carries no
	// value: a liveness check must not consume the answer, or the next check would
	// report the server dead and Stop would wait for an event that already
	// happened. cmd.Wait is called exactly once, so a status check never blocks.
	exited chan struct{}

	mu      sync.Mutex
	stopped bool
}

// PID is the Xvfb process id, so a caller can report what it is keeping alive.
func (d *Display) PID() int { return d.pid }

// Alive reports whether the X server is still running. A display that died
// (killed from a terminal, OOM) must not be handed to the next request, which
// would then report "window not found" and blame the app.
func (d *Display) Alive() bool {
	d.mu.Lock()
	stopped := d.stopped
	d.mu.Unlock()
	if stopped {
		return false
	}
	select {
	case <-d.exited:
		return false
	default:
		return true
	}
}

// Stop terminates the X server and reaps it. Safe to call twice, and safe to call
// from a request that ends and a shutdown that reaps everything.
func (d *Display) Stop(grace time.Duration) error {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return nil
	}
	d.stopped = true
	d.mu.Unlock()

	if grace <= 0 {
		grace = stopGrace
	}
	gone, err := d.signal(syscall.SIGTERM)
	if err != nil {
		return err
	}
	if gone {
		return nil
	}
	select {
	case <-d.exited:
		return nil
	case <-time.After(grace):
	}
	// Xvfb ignores nothing here, so a survivor is a stuck server: stop arguing,
	// and say so rather than waiting on a death that may never come.
	if gone, err := d.signal(syscall.SIGKILL); err != nil {
		return err
	} else if gone {
		return nil
	}
	select {
	case <-d.exited:
		return nil
	case <-time.After(stopGrace):
		return fmt.Errorf("Xvfb %d (%s) is still running after SIGTERM and SIGKILL", d.pid, d.Name)
	}
}

// signal sends a signal and reports whether the process was already gone, which is
// the outcome Stop wanted and must not be mistaken for a delivery failure.
// os.Process.Signal does not return a bare ESRCH: it reports both "the kernel says
// no such process" and "Wait has already collected it" as os.ErrProcessDone.
func (d *Display) signal(sig syscall.Signal) (bool, error) {
	if d.cmd == nil || d.cmd.Process == nil {
		return true, nil
	}
	err := d.cmd.Process.Signal(sig)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, os.ErrProcessDone), errors.Is(err, syscall.ESRCH):
		return true, nil
	default:
		return false, fmt.Errorf("signal %d to Xvfb %d: %w", int(sig), d.pid, err)
	}
}

// Pool hands out displays by geometry and keeps the ones a caller may still want.
// It is safe for concurrent requests: two captures asking for the same geometry
// share one X server, which is also what keeps a vision loop from stacking up a
// dozen screens it never closes.
type Pool struct {
	mu   sync.Mutex
	live map[string]*slot
}

// slot is one geometry's display plus the requests currently holding it. The
// count is what stops a caller that cleans up after itself from pulling the
// screen out from under a request that is still using it.
type slot struct {
	d     *Display
	holds int
}

// NewPool returns an empty pool.
func NewPool() *Pool {
	return &Pool{live: make(map[string]*slot)}
}

// Lease is one request's hold on a display.
type Lease struct {
	pool *Pool
	d    *Display
	done bool
}

// Display is the screen the request should use.
func (l *Lease) Display() *Display { return l.d }

// Done gives the hold back. stop=true asks for the screen to be terminated, which
// happens once no other request holds it; the answer says whether it actually
// stopped, so a caller does not claim a cleanup another request's hold prevented.
// Calling it twice is a no-op.
func (l *Lease) Done(stop bool) (bool, error) {
	if l == nil || l.d == nil || l.done {
		return false, nil
	}
	l.done = true
	p := l.pool
	key := l.d.Spec

	p.mu.Lock()
	s, ok := p.live[key]
	if !ok || s.d != l.d {
		// Already forgotten (StopAll, or replaced after it died). Honour the stop
		// request anyway: from this pool's point of view nobody else has it.
		p.mu.Unlock()
		if stop {
			return true, l.d.Stop(stopGrace)
		}
		return false, nil
	}
	if s.holds > 0 {
		s.holds--
	}
	held := s.holds
	if held > 0 {
		p.mu.Unlock()
		fmt.Printf("[vfb] leaving %s up: %d other request(s) still hold it\n", l.d.Name, held)
		return false, nil
	}
	if !stop {
		// Left in the pool: the next request for this geometry gets this screen,
		// and StopAll is what reaps it when the daemon leaves.
		p.mu.Unlock()
		return false, nil
	}
	delete(p.live, key)
	p.mu.Unlock()
	return true, l.d.Stop(stopGrace)
}

// Acquire returns a running display for spec and the caller's lease on it,
// starting a server when needed or when the cached one died.
//
// spec is "xvfb", "xvfb:1280x800" or "xvfb:1280x800x24"; the display number is
// chosen here, never by the caller.
func (p *Pool) Acquire(spec string) (*Lease, error) {
	w, h, depth, err := ParseSpec(spec)
	if err != nil {
		return nil, err
	}
	key := geometryKey(w, h, depth)

	p.mu.Lock()
	if s, ok := p.live[key]; ok && s.d != nil {
		if s.d.Alive() {
			s.holds++
			d := s.d
			p.mu.Unlock()
			return &Lease{pool: p, d: d}, nil
		}
		// Dead: stop counting it, and reap the corpse outside the lock.
		dead := s.d
		delete(p.live, key)
		p.mu.Unlock()
		_ = dead.Stop(time.Second)
		p.mu.Lock()
	}
	d, err := start(w, h, depth, key)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	p.live[key] = &slot{d: d, holds: 1}
	p.mu.Unlock()
	return &Lease{pool: p, d: d}, nil
}

// StopAll releases every display the pool still holds, for a clean shutdown.
func (p *Pool) StopAll() {
	p.mu.Lock()
	all := make([]*Display, 0, len(p.live))
	for k, s := range p.live {
		if s.d != nil {
			all = append(all, s.d)
		}
		delete(p.live, k)
	}
	p.mu.Unlock()
	for _, d := range all {
		_ = d.Stop(stopGrace)
	}
}

// Available reports whether Xvfb can be started at all, so a request that asked
// for a virtual display answers "install Xvfb" instead of timing out.
func Available() error {
	if _, err := exec.LookPath("Xvfb"); err != nil {
		return fmt.Errorf("Xvfb is not installed or not in PATH (on Debian/Ubuntu: apt install xvfb)")
	}
	return nil
}

// IsVirtualSpec reports whether a display string asks for a managed Xvfb
// instead of naming a screen that already exists (":0", ":55").
func IsVirtualSpec(display string) bool {
	s := strings.ToLower(strings.TrimSpace(display))
	for _, prefix := range []string{"xvfb", "virtual"} {
		if s == prefix || strings.HasPrefix(s, prefix+":") {
			return true
		}
	}
	return false
}

// ParseSpec reads "xvfb", "xvfb:WxH" or "xvfb:WxHxD" into a geometry.
func ParseSpec(spec string) (w, h, depth int, err error) {
	w, h, depth = DefaultWidth, DefaultHeight, DefaultDepth
	s := strings.TrimSpace(spec)
	if s == "" {
		return 0, 0, 0, fmt.Errorf("virtual display spec is empty")
	}
	if !IsVirtualSpec(s) {
		return 0, 0, 0, fmt.Errorf("virtual display spec %q must start with \"xvfb\" (or name an existing display like \":55\")", s)
	}
	_, rest, _ := strings.Cut(s, ":")
	if rest == "" {
		return w, h, depth, nil
	}
	parts := strings.Split(rest, "x")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, 0, 0, fmt.Errorf("virtual display spec %q is neither WxH nor WxHxD", spec)
	}
	if w, err = atoi(parts[0]); err != nil {
		return 0, 0, 0, specErr(spec, err)
	}
	if h, err = atoi(parts[1]); err != nil {
		return 0, 0, 0, specErr(spec, err)
	}
	if len(parts) == 3 {
		if depth, err = atoi(parts[2]); err != nil {
			return 0, 0, 0, specErr(spec, err)
		}
	}
	if w <= 0 || h <= 0 || depth <= 0 {
		return 0, 0, 0, fmt.Errorf("virtual display spec %q: width, height and depth must be positive", spec)
	}
	return w, h, depth, nil
}

func atoi(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	return n, nil
}

func specErr(spec string, err error) error {
	return fmt.Errorf("virtual display spec %q: %w", spec, err)
}

func geometryKey(w, h, depth int) string {
	return fmt.Sprintf("%dx%dx%d", w, h, depth)
}

// start brings Xvfb up on a free display number. A number that looked free can be
// taken by the time Xvfb binds it (a terminal, another daemon, the same pool in a
// second process), and Xvfb then exits saying so. That collision is retried on
// the next free number rather than reported, because "no free display" after one
// race would be a guess about what is free.
func start(w, h, depth int, spec string) (*Display, error) {
	var lastErr error
	for attempt := 0; attempt < startTries; attempt++ {
		d, err := startXvfb(w, h, depth, spec)
		if err == nil {
			return d, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func startXvfb(w, h, depth int, spec string) (*Display, error) {
	name, err := freeDisplay()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("Xvfb", name,
		"-screen", "0", geometryKey(w, h, depth),
		"-nolisten", "tcp",
	)
	// Own process group, so a Ctrl+C aimed at the terminal running this program
	// does not take the screen away from a request that is mid-capture. The pool is
	// then responsible for stopping it, which is what StopAll is for.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start Xvfb %s: %w", name, err)
	}
	d := &Display{
		Name:   name,
		Width:  w,
		Height: h,
		Depth:  depth,
		Spec:   spec,
		cmd:    cmd,
		pid:    cmd.Process.Pid,
		exited: make(chan struct{}),
	}
	// Exactly one Wait, always: an unreaped Xvfb is a zombie on a long-lived
	// daemon, and a second Wait is a data race.
	go func() {
		_ = cmd.Wait() // its result tells nobody anything the liveness channel does not
		close(d.exited)
	}()
	if err := waitForSocket(name, socketWait); err != nil {
		_ = d.Stop(time.Second)
		return nil, fmt.Errorf("Xvfb %s: %w", name, err)
	}
	return d, nil
}

func freeDisplay() (string, error) {
	for n := firstDisplay; n <= lastDisplay; n++ {
		if _, err := net.Dial("unix", fmt.Sprintf("/tmp/.X11-unix/X%d", n)); err != nil {
			return fmt.Sprintf(":%d", n), nil
		}
	}
	return "", fmt.Errorf("no free display in :%d..:%d; release a virtual display or pass an explicit one", firstDisplay, lastDisplay)
}

func waitForSocket(name string, timeout time.Duration) error {
	sock := socketPath(name)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("unix", sock); err == nil {
			_ = c.Close()
			return nil
		}
		time.Sleep(socketPoll)
	}
	return fmt.Errorf("socket %s not ready after %s", sock, timeout)
}

func socketPath(name string) string {
	n := strings.TrimPrefix(name, ":")
	// ":0.0" and ":0" are the same screen; the socket carries neither.
	if i := strings.IndexByte(n, '.'); i >= 0 {
		n = n[:i]
	}
	return "/tmp/.X11-unix/X" + n
}
