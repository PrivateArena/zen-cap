package virtualdisplay

import (
	"strings"
	"testing"
)

func TestIsVirtualSpec(t *testing.T) {
	for _, s := range []string{"xvfb", "XVFB", " xvfb ", "xvfb:1280x800", "xvfb:1280x800x16", "virtual", "virtual:800x600"} {
		if !IsVirtualSpec(s) {
			t.Errorf("IsVirtualSpec(%q) = false, want true", s)
		}
	}
	// A display that already exists is not a request to start one.
	for _, s := range []string{"", ":0", ":55", ":0.0", "unix:0", "myxvfb-helper"} {
		if IsVirtualSpec(s) {
			t.Errorf("IsVirtualSpec(%q) = true, want false", s)
		}
	}
}

func TestParseSpec(t *testing.T) {
	cases := []struct {
		spec          string
		w, h, depth   int
		wantErrSubstr string
	}{
		{"xvfb", DefaultWidth, DefaultHeight, DefaultDepth, ""},
		{"xvfb:1920x1080", 1920, 1080, DefaultDepth, ""},
		{"xvfb:800x600x16", 800, 600, 16, ""},
		{"xvfb: 1024x768 ", 1024, 768, DefaultDepth, ""},
		{"", 0, 0, 0, "empty"},
		{":55", 0, 0, 0, "must start with"},
		{"xvfb:1280", 0, 0, 0, "neither WxH nor WxHxD"},
		{"xvfb:1280x", 0, 0, 0, "not a number"},
		{"xvfb:0x600", 0, 0, 0, "positive"},
		{"xvfb:1280x800x24x1", 0, 0, 0, "neither WxH nor WxHxD"},
	}
	for _, c := range cases {
		w, h, d, err := ParseSpec(c.spec)
		if c.wantErrSubstr != "" {
			if err == nil {
				t.Errorf("ParseSpec(%q) succeeded, want an error mentioning %q", c.spec, c.wantErrSubstr)
				continue
			}
			if !strings.Contains(err.Error(), c.wantErrSubstr) {
				t.Errorf("ParseSpec(%q) error = %q, want it to mention %q", c.spec, err, c.wantErrSubstr)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseSpec(%q): %v", c.spec, err)
			continue
		}
		if w != c.w || h != c.h || d != c.depth {
			t.Errorf("ParseSpec(%q) = %dx%dx%d, want %dx%dx%d", c.spec, w, h, d, c.w, c.h, c.depth)
		}
	}
}

func TestSocketPathStripsScreen(t *testing.T) {
	for name, want := range map[string]string{
		":97":    "/tmp/.X11-unix/X97",
		":0":     "/tmp/.X11-unix/X0",
		":0.0":   "/tmp/.X11-unix/X0",
		":101.1": "/tmp/.X11-unix/X101",
	} {
		if got := socketPath(name); got != want {
			t.Errorf("socketPath(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFreeDisplayIsNeverAnInUseScreen(t *testing.T) {
	// :0 is this machine's desktop; whatever number the pool picks must not be it.
	name, err := freeDisplay()
	if err != nil {
		t.Skipf("no free display to check: %v", err)
	}
	if name == ":0" || name == "" {
		t.Errorf("freeDisplay() = %q", name)
	}
}

func TestStopIsIdempotentAndReaps(t *testing.T) {
	// Xvfb may be absent on a CI box; starting it is the thing under test only when
	// the binary exists.
	if err := Available(); err != nil {
		t.Skipf("Xvfb not installed: %v", err)
	}
	d, err := start(320, 240, 24, "320x240x24")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !d.Alive() {
		t.Fatal("a freshly started display reports itself dead")
	}
	if d.PID() <= 0 {
		t.Errorf("PID() = %d", d.PID())
	}
	if err := d.Stop(0); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if d.Alive() {
		t.Error("a stopped display still reports itself alive")
	}
	if err := d.Stop(0); err != nil {
		t.Errorf("Stop twice: %v", err)
	}
}

func TestPoolReusesByGeometryAndSeparatesBySize(t *testing.T) {
	if err := Available(); err != nil {
		t.Skipf("Xvfb not installed: %v", err)
	}
	p := NewPool()
	first, err := p.Acquire("xvfb:320x240")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	again, err := p.Acquire("xvfb:320x240")
	if err != nil {
		t.Fatalf("acquire twice: %v", err)
	}
	if first.Display() != again.Display() {
		t.Error("the same geometry started two X servers; a vision loop would stack screens")
	}
	other, err := p.Acquire("xvfb:640x480")
	if err != nil {
		t.Fatalf("acquire other size: %v", err)
	}
	if other.Display().Name == first.Display().Name {
		t.Error("a different geometry reused the same display number")
	}
	p.StopAll()
	if first.Display().Alive() || other.Display().Alive() {
		t.Error("StopAll left a server running")
	}
	// After a stop the pool must hand out a live screen again, and Done must be
	// safe to call a second time on a screen that is already gone.
	next, err := p.Acquire("xvfb:320x240")
	if err != nil {
		t.Fatalf("acquire after StopAll: %v", err)
	}
	if !next.Display().Alive() {
		t.Error("the pool handed out a dead display")
	}
	if stopped, err := next.Done(true); err != nil || !stopped {
		t.Errorf("Done(true) = %v, %v", stopped, err)
	}
	if stopped, err := next.Done(true); err != nil || stopped {
		t.Errorf("Done twice = %v, %v, want a no-op", stopped, err)
	}
}

func TestScreenStopsOnlyWhenTheLastHoldGoes(t *testing.T) {
	if err := Available(); err != nil {
		t.Skipf("Xvfb not installed: %v", err)
	}
	// The loop that cleans up after itself must not tear down the screen another
	// request is still capturing on.
	p := NewPool()
	a, err := p.Acquire("xvfb:320x240")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	b, err := p.Acquire("xvfb:320x240")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if stopped, err := a.Done(true); err != nil || stopped {
		t.Fatalf("first Done = %v, %v; want it to leave the screen to the other holder", stopped, err)
	}
	if !b.Display().Alive() {
		t.Fatal("the screen was stopped while another request held it")
	}
	if stopped, err := b.Done(true); err != nil || !stopped {
		t.Fatalf("last Done = %v, %v; want the screen stopped", stopped, err)
	}
	if b.Display().Alive() {
		t.Error("the last hold left the screen running")
	}
}

func TestLeaseWithoutStopKeepsTheScreenForTheNextRequest(t *testing.T) {
	if err := Available(); err != nil {
		t.Skipf("Xvfb not installed: %v", err)
	}
	p := NewPool()
	a, err := p.Acquire("xvfb:400x300")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	name := a.Display().Name
	if stopped, err := a.Done(false); err != nil || stopped {
		t.Fatalf("Done(false) = %v, %v", stopped, err)
	}
	if !a.Display().Alive() {
		t.Fatal("a caller that did not ask for a stop lost its screen anyway")
	}
	b, err := p.Acquire("xvfb:400x300")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if b.Display().Name != name || b.Display() != a.Display() {
		t.Error("the next request did not get the screen that was left up")
	}
	p.StopAll()
}
