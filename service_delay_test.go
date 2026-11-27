package main

import (
	"context"
	"testing"
	"time"

	"zen-cap/pkg/config"
)

func newTestState() *serviceState {
	return &serviceState{armed: make(map[string]context.CancelFunc)}
}

func TestCaptureDelayDefaultsToOff(t *testing.T) {
	if got := newTestState().captureDelay(); got != 0 {
		t.Fatalf("expected no armed delay, got %v", got)
	}
}

func TestSetCaptureDelayKeepsMemoryAsAuthority(t *testing.T) {
	s := newTestState()
	src := config.DefaultConfig()

	s.setCaptureDelay(src, 3, "")

	if got := s.captureDelay(); got != 3*time.Second {
		t.Errorf("captureDelay = %v, want 3s", got)
	}
	if src.CurrentDelayedProfile != 0 {
		t.Errorf("the caller's config was mutated: current_delayed_profile = %d", src.CurrentDelayedProfile)
	}
	if got := s.getCfg().CurrentDelayedProfile; got != 3 {
		t.Errorf("stored config current_delayed_profile = %d, want 3", got)
	}
	// A loop re-reading config.json from disk must not drop the armed countdown.
	s.setCfg(src)
	if got := s.captureDelay(); got != 3*time.Second {
		t.Errorf("reload wiped the armed delay: %v", got)
	}
}

func TestArmCaptureSecondPressCancelsPending(t *testing.T) {
	s := newTestState()

	ctx, done, ok := s.armCapture("region", true)
	if !ok {
		t.Fatal("first keypress must arm the capture")
	}

	_, _, again := s.armCapture("region", true)
	if again {
		t.Error("a second keypress while one is pending must not start a capture")
	}
	select {
	case <-ctx.Done():
	default:
		t.Error("the pending capture was not cancelled by the second keypress")
	}

	done()
	if _, _, ok := s.armCapture("region", true); !ok {
		t.Error("slot must be free again after the capture finished")
	}
}

func TestArmCaptureKindsAreIndependent(t *testing.T) {
	s := newTestState()

	region, doneRegion, ok := s.armCapture("region", true)
	if !ok {
		t.Fatal("region must arm")
	}
	defer doneRegion()

	if _, doneWindow, ok := s.armCapture("window", true); !ok {
		t.Fatal("a region countdown must not block a window pick")
	} else {
		doneWindow()
	}

	select {
	case <-region.Done():
		t.Error("arming another kind cancelled the region capture")
	default:
	}
}

func TestCaptureCancelled(t *testing.T) {
	if !captureCancelled(context.Canceled) {
		t.Error("context.Canceled must be reported as a cancellation")
	}
	if !captureCancelled(errWrap(context.Canceled)) {
		t.Error("a wrapped cancellation must still be recognised")
	}
	if captureCancelled(nil) {
		t.Error("no error is not a cancellation")
	}
	if captureCancelled(errTimeout{}) {
		t.Error("a real failure is not a cancellation")
	}
}

type errTimeout struct{}

func (errTimeout) Error() string { return "capture device failed" }

func errWrap(err error) error { return &wrapped{err} }

type wrapped struct{ err error }

func (w *wrapped) Error() string { return "failed to re-capture selection: " + w.err.Error() }
func (w *wrapped) Unwrap() error { return w.err }

func TestDelayLabel(t *testing.T) {
	if got := delayLabel(0); got != "Delayed screenshot: off" {
		t.Errorf("off label = %q", got)
	}
	if got := delayLabel(2); got != "Delayed screenshot: 2s" {
		t.Errorf("label = %q", got)
	}
}
