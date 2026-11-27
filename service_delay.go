package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zen-cap/pkg/config"
)

// captureDelay is the countdown armed for the next capture; 0 means capture now.
// The value lives in memory (and is written through to config.json) because every
// capture loop re-reads config.json from disk, which would otherwise wipe a cycle
// that has not been flushed yet.
func (s *serviceState) captureDelay() time.Duration {
	return time.Duration(s.delaySeconds.Load()) * time.Second
}

// setCaptureDelay arms the countdown and persists it as current_delayed_profile,
// the way the task-profile and OCR-model cycles persist their selection. cfg is
// copied rather than mutated: the capture loops read that same pointer.
func (s *serviceState) setCaptureDelay(cfg *config.Config, seconds int, cfgPath string) {
	s.delaySeconds.Store(int64(seconds))

	armed := *cfg
	armed.CurrentDelayedProfile = seconds
	s.setCfg(&armed)

	if cfgPath == "" {
		return
	}
	if err := config.SaveConfig(&armed, cfgPath); err != nil {
		fmt.Printf("[Delay Cycle] Error saving config: %v\n", err)
		return
	}
	fmt.Printf("[Delay Cycle] Updated config.json: current_delayed_profile = %d\n", seconds)
}

// runDelayedCycleLoop steps the armed capture delay through delayed_profiles
// (0 = off), so one hotkey both enables the countdown and turns it back off.
func (s *serviceState) runDelayedCycleLoop(ch <-chan struct{}) {
	for range ch {
		go func() {
			cfg, cfgPath := s.getCfg(), ""
			if freshCfg, path, err := config.LoadConfig(); err == nil {
				cfg, cfgPath = freshCfg, path
				s.setCfg(freshCfg)
			} else {
				fmt.Printf("[Delay Cycle] Error loading config: %v\n", err)
			}

			next := config.NextDelayedProfile(cfg.DelayedProfiles, int(s.delaySeconds.Load()))
			s.setCaptureDelay(cfg, next, cfgPath)
			sendNotification("Zen-Cap Delay", delayLabel(next))
		}()
	}
}

// delayLabel renders an armed delay for humans: "…: off" or "…: 2s".
func delayLabel(seconds int) string {
	if seconds <= 0 {
		return "Delayed screenshot: off"
	}
	return fmt.Sprintf("Delayed screenshot: %ds", seconds)
}

// armCapture marks a capture of the given kind as in flight and returns a context
// cancelled when the same hotkey is pressed again. A second keypress is the only
// way out of a running countdown, so pressing twice always aborts rather than
// grabbing the screen twice: the capture loops have a one-slot channel, and a
// second request while one is pending would otherwise race it.
//
// ok is false when a capture of that kind was already armed - the pending one has
// been cancelled, so the caller must return without capturing.
//
// afterPick is true for the flows that first let the user draw a region or pick a
// window, which is where their countdown starts.
func (s *serviceState) armCapture(kind string, afterPick bool) (context.Context, func(), bool) {
	s.armedMu.Lock()
	if cancel, pending := s.armed[kind]; pending {
		s.armedMu.Unlock()
		cancel()
		fmt.Printf("[Delayed capture] %s: was already armed - cancelled, press again to restart it\n", kind)
		return nil, func() {}, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.armed[kind] = cancel
	delay := s.captureDelay()
	s.armedMu.Unlock()

	if delay > 0 {
		if afterPick {
			fmt.Printf("[Delayed capture] %s: grabs %s after your selection - summon the UI while the counter runs\n", kind, delay)
		} else {
			fmt.Printf("[Delayed capture] %s: grabs in %s - summon the UI now\n", kind, delay)
		}
	}

	done := func() {
		s.armedMu.Lock()
		delete(s.armed, kind)
		s.armedMu.Unlock()
		cancel()
	}
	return ctx, done, true
}

// captureCancelled reports whether err means the user aborted a countdown with a
// second keypress rather than the capture actually failing.
func captureCancelled(err error) bool {
	if !errors.Is(err, context.Canceled) {
		return false
	}
	fmt.Println("[Delayed capture] Cancelled before the screen was grabbed")
	return true
}
