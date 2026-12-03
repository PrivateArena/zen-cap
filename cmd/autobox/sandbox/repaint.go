// repaint.go — blueprint row 20: the raw-event intake and the EXPLICIT
// repaint policy. It lives apart from the gesture path on purpose:
// Expose/Map/Configure are pixel questions (they repaint IMMEDIATELY, per
// event — §3 step 1: "Expose / Map / ConfigureNotify -> Mark + repaint +
// Present + Sync (immediately, NOT deferred to the batch)"), while input
// events are evidence questions (they NEVER repaint the content: with the
// overlay off an event burst must not touch a single content pixel — FM4;
// TestOverlayOffContentUntouched pins it on the fake presenter's records).
package sandbox

import (
	"fmt"
	"image"
	"strconv"
	"time"

	"autobox/board"
	"autobox/composite"
)

// handleRaw processes one Raw exactly as it arrives (called from the event
// drain and from the blocking select — the SAME function either way, so
// "immediate, per event" is structural, not a promise).
func (s *Sandbox) handleRaw(r board.Raw) {
	switch r.Kind {
	case board.RawExpose:
		// Xvfb has no backing store: the exposed rect holds UNDEFINED pixels
		// until we repaint it (FM5). Mark exactly the exposed rect and
		// repaint NOW — a capture between the Expose and the repaint sees
		// garbage, so this is not deferrable to the batch.
		s.board.Mark(r.Region)
		if err := s.repaintNow(); err != nil {
			s.Note("expose repaint %v: %v", r.Region, err)
		}
	case board.RawMap:
		// Map/Unmap: assume everything the server may have thrown away is
		// dirty. Geometry gets established by a map, so re-read it, then
		// full-repaint (row 20: RawMap -> MarkAll).
		s.refreshGeometry()
		s.board.MarkAll()
		if err := s.repaintNow(); err != nil {
			s.Note("map repaint: %v", err)
		}
	case board.RawConfigure:
		// SIZE ONLY (FM11): r.Region is (0,0,w,h) — the Pump guarantees the
		// parent-relative x/y never reached here. refreshGeometry re-reads
		// the ORIGIN via TranslateCoordinates. A size change reallocates
		// Content/Frame through the same path SetSize exposes (row 20).
		s.refreshGeometry()
		if w, h := r.Region.Dx(), r.Region.Dy(); w > 0 && h > 0 && (w != s.board.W || h != s.board.H) {
			if err := s.SetSize(w, h); err != nil {
				s.Note("configure resize %dx%d: %v", w, h, err)
			}
			return // SetSize already repainted
		}
		s.board.MarkAll()
		if err := s.repaintNow(); err != nil {
			s.Note("configure repaint: %v", err)
		}
	case board.RawPress, board.RawRelease, board.RawMotion, board.RawKeyPress, board.RawKeyRelease:
		s.handleInput(r)
	default:
		s.Note("unhandled raw kind %d", uint8(r.Kind))
	}
}

// handleInput routes an input event through the gesture machine and NEVER
// repaints content. Machine.Feed returns every Event the classification
// produced (raw siblings first); emitEvents rings/stamps/prints them and —
// ONLY when the overlay is on — marks the overlay rect (row 20: "input
// events go through the gesture machine and NEVER repaint the content
// (overlay-on marks only the overlay rect)").
func (s *Sandbox) handleInput(r board.Raw) {
	if r.Kind == board.RawPress && !isScrollButton(r.Detail) {
		// FM21 timer bookkeeping: the Machine replaces its pending press on
		// every press, so the newest press time bounds the unmatched-press
		// deadline (see nextWake).
		s.lastPressWall = time.Now()
	}
	s.emitEvents(s.machine.Feed(r, s.board.HitTest))
}

func isScrollButton(b uint8) bool { return b >= 4 && b <= 7 }

// refreshGeometry re-reads LiveGeometry (FM12: never cached anything, the
// root size in particular). Called on Map/Configure, at the top of every op
// (handleReq) and by Prime — the three freshness events §2.3's table names.
func (s *Sandbox) refreshGeometry() {
	g, err := s.p.LiveGeometry()
	s.setGeo(g, err)
}

// repaintNow delivers every dirty pixel. It is called from exactly four
// places: Prime, the Do phase of an op, the immediate policy above, and
// SetOverlay/SetSize.
//
// The dirty-clear rule (§2.3 verbatim): "cleared only by a successful
// Present that covers it". Implemented literally:
//
//   - the Board's dirty union and the overlay marks are CONSUMED into a
//     plan first;
//   - a Present error or a failed Sync (dead connection — Run's caller
//     treats it as terminal, FM24) puts the whole attempted rect back into
//     the dirty state (Board.Mark + pendingContent/overlayDirty), so the
//     next repaint retries it;
//   - only after Present+Sync returned nil is the plan considered painted.
//
// stampChecks runs on success (§2.3: "after every repaint").
func (s *Sandbox) repaintNow() error {
	// 1. Consume the marks into a plan.
	contentDirty := image.Rectangle{}
	if d, ok := s.board.TakeDirty(); ok {
		contentDirty = d
	}
	if !s.pendingContent.Empty() {
		contentDirty = contentDirty.Union(s.pendingContent)
		s.pendingContent = image.Rectangle{}
	}
	overlayDirty := s.overlayDirty
	s.overlayDirty = image.Rectangle{}

	// Clamp to our buffers: presenting outside Content is a bug elsewhere,
	// and a mark completely outside the buffer can never be painted (drop
	// THAT part; a partially outside mark keeps its inside part only — the
	// presenter's own clamp report will re-mark the outside part as pending
	// if it ever disagrees, which is the honest loop).
	cb := s.content.Bounds()
	contentDirty = contentDirty.Intersect(cb)
	overlayDirty = overlayDirty.Intersect(cb)

	// When the overlay is on, Frame must be current under the overlay rect
	// too, so the content RENDER covers both regions.
	plan := contentDirty
	if s.cfg.overlayOn() {
		plan = plan.Union(overlayDirty)
	}

	if !plan.Empty() {
		if err := composite.RenderRows(s.content, s.board, s.renderOptions(), plan); err != nil {
			s.keepPending(contentDirty, overlayDirty)
			return err
		}
	}

	// 2. Present. Overlay on => the screen shows Frame (content + overlay
	// telemetry): one Present of the union, so the overlay never sits on
	// stale content rows. Overlay off => Present Content, and NOTHING from
	// the overlay machinery runs (plan §2.2's default-off invariant).
	if s.cfg.overlayOn() {
		if !plan.Empty() {
			s.rebuildFrame()
			if err := s.p.Present(s.frame, plan); err != nil {
				s.keepPending(contentDirty, overlayDirty)
				return err
			}
		}
	} else {
		if !contentDirty.Empty() {
			if err := s.p.Present(s.content, contentDirty); err != nil {
				s.keepPending(contentDirty, image.Rectangle{})
				return err
			}
		}
	}

	// 3. The write barrier: ALWAYS one round-trip, even when this sandbox
	// painted nothing — a Do callback may have issued its own requests
	// through Ctx.P, and FM1 promises "Do returned => the pixels are in".
	// A Sync failure means the connection died — put the plan back (never
	// believe pixels you cannot prove) and let Run treat it as terminal.
	if err := s.p.Sync(); err != nil {
		s.keepPending(contentDirty, overlayDirty)
		// A failed Sync is a FAILED ROUND-TRIP: on a real presenter that is
		// exactly "the connection is gone" (xwindow.Sync is a GetGeometry
		// reply). Record it as fatal so Run returns it (FM24 — row 28 exits
		// non-zero with one NOTE) instead of spinning on a dead server.
		s.fatalErr = fmt.Errorf("sandbox: sync round-trip failed (presenter presumed dead): %w", err)
		return s.fatalErr
	}
	if s.cfg.overlayOn() {
		// The screen's telemetry is now exactly the current overlay window.
		s.paintedOverlay = overlayDirty
	}
	s.stampChecks()
	return nil
}

// keepPending puts the undelivered plan back: the Board's dirty union AND
// the sandbox-side pending rects, so a later repaint retries exactly what
// this one could not deliver (§2.3).
func (s *Sandbox) keepPending(contentDirty, overlayDirty image.Rectangle) {
	if !contentDirty.Empty() {
		s.board.Mark(contentDirty)
		s.pendingContent = s.pendingContent.Union(contentDirty)
	}
	if !overlayDirty.Empty() {
		s.overlayDirty = s.overlayDirty.Union(overlayDirty)
	}
}

// rebuildFrame rebuilds Frame as an exact copy of Content plus the overlay
// layer for the current event window. Full copy is the cheap, obviously
// correct form (a region copy would need the previous telemetry erased
// first — a bug class not worth taking for a buffer repaint already bounded
// by the dirty rect).
func (s *Sandbox) rebuildFrame() {
	if !s.cfg.overlayOn() || s.frame == nil {
		return
	}
	copy(s.frame.Pix, s.content.Pix)
	if err := composite.RenderOverlay(s.frame, s.board, s.renderOptions()); err != nil {
		s.Note("overlay render: %v", err)
	}
}

// renderOptions builds the composite input from Config + Board.
func (s *Sandbox) renderOptions() composite.Options {
	o := composite.Options{
		Grid:      s.cfg.Grid,
		Alpha:     s.cfg.Alpha,
		Algorithm: s.cfg.Resample,
	}
	if s.cfg.Background.Mode != "" {
		o.BG = s.cfg.Background
	}
	if s.cfg.overlayOn() {
		o.Overlay.Events = s.overlayEvts
		if n := len(s.overlayEvts); n > 0 {
			o.Overlay.LastKey = s.overlayEvts[n-1].Key
		}
	}
	return o
}

// overlayEventPush appends an event to the overlay window (last
// Config.OverlayEvents; the overlay shows "the recent past", not the ring).
func (s *Sandbox) overlayEventPush(e board.Event) {
	s.overlayEvts = append(s.overlayEvts, e)
	if keep := s.cfg.OverlayEvents; len(s.overlayEvts) > keep {
		s.overlayEvts = append(s.overlayEvts[:0:0], s.overlayEvts[len(s.overlayEvts)-keep:]...)
	}
}

// markOverlayFor updates the overlay repaint region for the event window:
// EVERY cross currently in the window plus the previously painted telemetry
// (an evicted cross must be erased, which means repainted). Bounded by
// OverlayEvents crosses, so an event burst never degrades into a full-window
// present. Called ONLY when the overlay is on.
func (s *Sandbox) markOverlayFor() {
	bounds := image.Rect(0, 0, s.board.W, s.board.H)
	r := s.paintedOverlay
	for _, e := range s.overlayEvts {
		if cr, ok := crossRect(e); ok {
			r = r.Union(cr)
		}
	}
	s.overlayDirty = unionRect(s.overlayDirty, r.Intersect(bounds))
}

// crossRect is the client-px area the overlay touches for one event: the
// size-6 Cross composite.RenderOverlay draws plus its "seq:kind" label
// (basicfont 7x13, offset (+8,-6) per composite/render.go).
func crossRect(e board.Event) (image.Rectangle, bool) {
	if len(e.Client) < 2 {
		return image.Rectangle{}, false
	}
	pt := image.Point{X: e.Client[0], Y: e.Client[1]}
	r := image.Rect(pt.X-6, pt.Y-6, pt.X+7, pt.Y+7)
	label := e.Kind + strconv.FormatUint(e.Seq, 10)
	r = r.Union(image.Rect(pt.X+8, pt.Y-6, pt.X+8+7*len(label), pt.Y+7))
	return r, true
}

func unionRect(a, b image.Rectangle) image.Rectangle {
	if a.Empty() {
		return b
	}
	if b.Empty() {
		return a
	}
	return a.Union(b)
}
