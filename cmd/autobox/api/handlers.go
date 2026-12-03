// handlers.go is blueprint row 25: every endpoint of the §4.3 table. Each
// handler is `decode → limits → sb.Do/Peek(closure captures the reply) →
// writeJSON`; no geometry logic (it lives in board), no X access except
// through Ctx.P inside an owner closure.
//
// The routes() table below is the ONE list: Handler() registers exactly it
// and GET /actions serves exactly it (the completeness test walks the mux
// and diffs the pattern sets — one table, no drift).
package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"autobox/board"
	"autobox/checks"
	"autobox/sandbox"
	"autobox/spec"
)

// defaultWaitTimeout is GET /events/wait's ?timeout= default when absent.
const defaultWaitTimeout = 10 * time.Second

// pinIDPattern is §4.2's id charset, MaxIDLen applied separately.
var pinIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:/-]+$`)

func checkPinID(id string, maxLen int) error {
	if id == "" {
		return newAPIError(http.StatusBadRequest, "bad_request", "pin id is empty (accepted shape: %s, 1..%d chars)", "^[A-Za-z0-9_.:/-]+$", maxLen)
	}
	if len(id) > maxLen {
		return newAPIError(http.StatusBadRequest, "bad_request", "pin id %q is %d chars, over Limits.MaxIDLen (%d)", id, len(id), maxLen)
	}
	if !pinIDPattern.MatchString(id) {
		return newAPIError(http.StatusBadRequest, "bad_request", "pin id %q does not match %s (letters, digits, _ . : / - only)", id, "^[A-Za-z0-9_.:/-]+$")
	}
	return nil
}

// ---------------------------------------------------------------- conversions

func rectToInts(r board.Rect) []int { return []int{r.X, r.Y, r.W, r.H} }

func rectToImage(r board.Rect) image.Rectangle {
	return image.Rect(r.X, r.Y, r.X+r.W, r.Y+r.H)
}

func pointToInts(p image.Point) []int { return []int{p.X, p.Y} }

// intsToRect turns a serialized [x,y,w,h] ViewPin.ClientRect back into a
// paintable rect (the Mark calls live next to the view that produced it).
func intsToRect(a []int) image.Rectangle {
	if len(a) != 4 {
		return image.Rectangle{}
	}
	return image.Rect(a[0], a[1], a[0]+a[2], a[1]+a[3])
}

// originLabel maps the recorded source SCHEME (board.PinView.ImageOrigin:
// "embed"|"file"|"upload"|"body") onto §4.3's "spec"|"http"|"flag"
// taxonomy: embedded = shipped with the binary (spec), --images-root = the
// operator's flag, upload/body = bytes that arrived over HTTP.
func originLabel(scheme string) string {
	switch scheme {
	case "upload", "body":
		return "http"
	case "file":
		return "flag"
	case "embed", "":
		return "spec"
	default:
		return scheme
	}
}

func viewZoneFrom(zv board.ZoneView) ViewZone {
	return ViewZone{
		ID:           zv.ID,
		RectSource:   rectToInts(zv.RectSource),
		RectClient:   rectToInts(zv.RectClient),
		CenterClient: pointToInts(zv.CenterClient),
		CenterRoot:   pointToInts(zv.CenterRoot),
		AreaSourcePx: zv.AreaSourcePx,
	}
}

func viewPinFrom(pv board.PinView) ViewPin {
	out := ViewPin{
		ID:                pv.ID,
		Image:             pv.Image,
		ImageOrigin:       originLabel(pv.ImageOrigin),
		Natural:           pv.Natural,
		ScaleRefW:         pv.ScaleRefW,
		At:                pv.At,
		Render:            pv.Render,
		Fit:               pv.Fit,
		RenderScale:       pv.RenderScale,
		EngineScale:       pv.EngineScale,
		AtEngineScale:     pv.AtEngineScale,
		EngineScaleInBand: pv.EngineScaleInBand,
		Visible:           pv.Visible,
		ClientRect:        rectToInts(pv.ClientRect),
		Clipped:           pv.Clipped,
	}
	for _, z := range pv.ZonesOut {
		out.Zones = append(out.Zones, viewZoneFrom(z))
	}
	return out
}

// pinView snapshots one pin at the op's live geometry (owner goroutine
// inside a Do/Peek closure only — it reads the live Board).
func pinView(c *sandbox.Ctx, id string) (ViewPin, bool) {
	v := c.B.ViewAt(c.Geo)
	for i := range v.Pins {
		if v.Pins[i].ID == id {
			return viewPinFrom(v.Pins[i]), true
		}
	}
	return ViewPin{}, false
}

// knownIDs lists every pin id (a 404 must name the id AND every known id).
// Owner goroutine only (reads Board.Pins).
func knownIDs(b *board.Board) string {
	if len(b.Pins) == 0 {
		return "none"
	}
	ids := make([]string, 0, len(b.Pins))
	for _, p := range b.Pins {
		ids = append(ids, p.ID)
	}
	return strings.Join(ids, ", ")
}

func pinNotFound(id string, b *board.Board) error {
	return newAPIError(http.StatusNotFound, "pin_not_found",
		"pin %q does not exist (known pins: %s)", id, knownIDs(b))
}

// sceneFromView renders the CURRENT scene in the same shape POST /board
// accepts (§4.3): paths or "sha256:<12>" for uploads come back through
// PinView.Image; image_b64 is never present (never echoed back).
// Deviation: zone notes are not in board's ZoneView, so a round-tripped
// scene loses them; fit:exact width is recovered from render[0], fit:none
// scale from render_scale.
func sceneFromView(v *board.View) spec.File {
	f := spec.File{
		Window: spec.Window{Width: v.W, Height: v.H},
		Background: spec.Background{
			Mode:  v.BG.Mode,
			Color: colorHex(v.BG.Color),
			Seed:  v.BG.Seed,
		},
	}
	if v.CaptureW == v.W || v.CaptureW == 0 {
		f.Capture = spec.Capture{Scope: "window"}
	} else {
		f.Capture = spec.Capture{Scope: "screen", Width: v.CaptureW}
	}
	for _, pv := range v.Pins {
		vis := pv.Visible
		p := spec.Pin{
			ID:        pv.ID,
			Image:     pv.Image,
			ScaleRefW: pv.ScaleRefW,
			At:        pv.At,
			Fit:       pv.Fit,
			Visible:   &vis,
		}
		switch pv.Fit {
		case board.FitExact:
			if len(pv.Render) > 0 {
				p.Width = pv.Render[0]
			}
		case board.FitNone:
			p.Scale = pv.RenderScale
		}
		for _, z := range pv.ZonesOut {
			p.Zones = append(p.Zones, spec.Zone{ID: z.ID, Rect: rectToInts(z.RectSource)})
		}
		f.Pins = append(f.Pins, p)
	}
	return f
}

func colorHex(c color.RGBA) string { return fmt.Sprintf("%02x%02x%02x", c.R, c.G, c.B) }

// ---------------------------------------------------------------- event cursor

func (s *Server) cleared() uint64 { // clearedThrough
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clearedThrough
}

func (s *Server) noteClear(seq uint64) {
	s.mu.Lock()
	s.clearedThrough = seq
	s.mu.Unlock()
}

// eventStats is the ring health view every reader shares. THE BOOKKEEPING
// RULE (§2.1's three-way answer, review 5a): `dropped` counts REAL evictions
// ONLY — events the ring itself threw away (RingStat.Dropped). Cleared
// events (DELETE /events / POST /reset) are expressed by their own field,
// `cleared_through_seq`, never folded into `dropped`: folding made a ring
// that cleared 5 events report dropped:5 while checks.eventsOverflow (which
// reads the ring's own dropped, checks/checks.go) stayed quiet — the two
// answers contradicted each other on one boot. `first_seq` IS still raised
// to the clear cursor: it is the floor below which NOTHING is retrievable,
// whichever reason (evicted or cleared) applies.
type eventStats struct {
	visible        int
	cap            int
	firstSeq       uint64
	nextSeq        uint64 // == ring seq for the cursor semantics (unused here)
	dropped        uint64 // REAL evictions only
	clearedThrough uint64 // server clear cursor (0 = never cleared)
	usagePct       float64
}

func (s *Server) eventStats(ring *board.EventRing) eventStats {
	st := ring.Stat()
	cl := s.cleared()
	vis, _ := ring.Since(cl, nil, 0)
	out := eventStats{
		visible:        len(vis),
		cap:            st.Cap,
		firstSeq:       st.FirstSeq,
		dropped:        st.Dropped,
		clearedThrough: cl,
	}
	if cl > out.firstSeq {
		out.firstSeq = cl
	}
	if st.Cap > 0 {
		out.usagePct = math.Round(100*100*float64(len(vis))/float64(st.Cap)) / 100
	}
	return out
}

// ---------------------------------------------------------------- handlers

func (s *Server) handleActions(w http.ResponseWriter, r *http.Request) {
	docs := make([]ActionDoc, 0)
	for _, rd := range s.routes() {
		docs = append(docs, rd.doc)
	}
	writeJSON(w, http.StatusOK, ActionsResponse{Status: "success", Count: len(docs), Actions: docs})
}

// handleHealth is the liveness answer (§4.3 Health). Every owner-only fact —
// the ring stats, the cached ledger, the gesture machine's modifier count —
// is read INSIDE the Peek closure, because sandbox.ModifierKeyEvents and
// CheckViews are documented owner-thread (the machine is owner-only state,
// §2.3); nothing here may be hoisted out of the closure.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	var out Health
	err := s.sb.Peek(r.Context(), "health", func(c *sandbox.Ctx) error {
		st := s.eventStats(c.B.Ring)
		views := s.sb.CheckViews()
		chk := make([]Check, 0, len(views))
		deg := false
		for _, v := range views {
			chk = append(chk, Check{ID: v.ID, Level: v.Level, Msg: v.Msg, Hint: v.Hint, Pin: v.Pin})
			if v.Level == checks.LevelError {
				deg = true
			}
		}
		stat := c.B.Ring.Stat()
		out = Health{
			Status:   "ok",
			Ready:    s.sb.Ready(),
			Version:  s.cfg.Version,
			Display:  s.cfg.Display,
			WinID:    c.Geo.WinID,
			HTTP:     s.cfg.Addr,
			PID:      os.Getpid(),
			UptimeMS: time.Since(s.started).Milliseconds(),
			Seq:      c.B.Seq,
			Events: HealthEvents{
				RingStat: stat,
				Count:    st.visible,
				// dropped stays the RING's own eviction count (st.dropped
				// above already refuses to fold clears in); "cleared" is the
				// separate field below, exactly as GET /events reports it.
				ClearedThroughSeq: st.clearedThrough,
				RingUsagePct:      st.usagePct,
			},
			Pins: CountStat{Count: len(c.B.Pins)},
			// §4.5's counted-not-ringed modifiers, from the machine via the
			// sandbox accessor (row 21's ModifierKeyEvents) — the number this
			// handler used to hard-code as 0.
			ModifierKeys: s.sb.ModifierKeyEvents(),
			HeldButtons:  c.B.Ring.HeldButtons(),
			Checks:       chk,
		}
		if st.clearedThrough > out.Events.FirstSeq {
			// first_seq is the retrieval floor: cleared below it and evicted
			// below it both read as "gone" (see eventStats' rule).
			out.Events.FirstSeq = st.clearedThrough
		}
		if deg {
			out.Status = "degraded"
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGeometry(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var out Geometry
	err := s.sb.Peek(r.Context(), "geometry", func(c *sandbox.Ctx) error {
		// capture_w is the BOARD's number, already stamped into Geo.CaptureW
		// by the sandbox on every refresh (sandbox.setGeo overwrites the
		// presenter's client-width default with Board.CaptureW — §4.1: the
		// spec's capture.scope/width decides, the presenter merely reports).
		// The old substitution here (`if out.CaptureW == 0`) was dead code for
		// any real presenter — xwindow always fills the field with the client
		// width — and it is exactly how a screen-scoped board answered
		// capture_w 372 while READY said 1280 (FM3, produced by the fixture).
		out = c.Geo
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- POST /board / GET /board ----

// preparedPin is a pin resolved + decoded OUTSIDE the owner (image decoding
// must not stall the paint loop) and handed to the Do closure.
type preparedPin struct {
	spec spec.Pin
	pin  *board.Pin
}

// preparePins resolves and decodes every spec.Pin (limits enforced BEFORE
// allocation via spec.ProbeAndDecode). Errors classify to 400/413/415.
func (s *Server) preparePins(pins []spec.Pin) ([]*board.Pin, error) {
	out := make([]*board.Pin, 0, len(pins))
	for _, sp := range pins {
		if err := checkPinID(sp.ID, s.lim.MaxIDLen); err != nil {
			return nil, err
		}
		src, err := s.pinSource(sp)
		if err != nil {
			return nil, err
		}
		pi, err := spec.ProbeAndDecode(src, s.lim)
		if err != nil {
			return nil, err
		}
		opts, err := sp.ToPinOpts()
		if err != nil {
			return nil, err
		}
		pin, err := board.NewPin(sp.ID, pi, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, pin)
	}
	return out, nil
}

func (s *Server) handlePostBoard(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var f spec.File
	if err := s.decode(w, r, &f); err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	// The catalog documents `window` as omittable ("0 = inherit"): default an
	// omitted/zero window.width/height to the LIVE client size BEFORE
	// Validate, which requires both > 0. A SUPPLIED size is not touched here
	// — the Do closure below still refuses a mismatch against the live size.
	if f.Window.Width == 0 || f.Window.Height == 0 {
		var lw, lh int
		if err := s.sb.Peek(r.Context(), "board.size", func(c *sandbox.Ctx) error {
			lw, lh = c.B.W, c.B.H
			return nil
		}); err != nil {
			s.failWith(w, r, err, http.StatusInternalServerError)
			return
		}
		if f.Window.Width == 0 {
			f.Window.Width = lw
		}
		if f.Window.Height == 0 {
			f.Window.Height = lh
		}
	}
	if err := f.Validate(s.lim); err != nil {
		// MaxPins lands here as 413 (classify); everything else is the
		// body's fault.
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	bg, err := f.Background.BackgroundToBoard()
	if err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	pins, err := s.preparePins(f.Pins)
	if err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	var out spec.File
	opErr := s.sb.Do(r.Context(), "board.replace", func(c *sandbox.Ctx) error {
		if f.Window.Width > 0 && f.Window.Width != c.B.W {
			return newAPIError(http.StatusBadRequest, "bad_request",
				"window.width %d does not match the live client width %d — POST /board replaces the SCENE, not the window (restart with a new -spec/-width to resize)", f.Window.Width, c.B.W)
		}
		if f.Window.Height > 0 && f.Window.Height != c.B.H {
			return newAPIError(http.StatusBadRequest, "bad_request",
				"window.height %d does not match the live client height %d — POST /board replaces the SCENE, not the window", f.Window.Height, c.B.H)
		}
		c.B.BG = bg
		switch f.Capture.Scope {
		case "screen":
			c.B.CaptureW = f.Capture.Width
		default: // "window" (also the Validate default): capture follows the client width
			c.B.CaptureW = c.B.W
		}
		// Replace the scene: drop every old pin (no Mark needed — MarkAll
		// below repaints the whole client area, so no stale pixel can
		// survive a full-scene swap).
		c.B.Pins = nil
		for _, p := range pins {
			if err := p.ResolveRender(c.B.CaptureW); err != nil {
				// NO `pin %q:` prefix here: every error ResolveRender can
				// return already names the pin (board/pin.go), and re-adding it
				// produced the doubled `pin "b2": pin "b2": scale 0.2 …`.
				return newAPIError(http.StatusBadRequest, "bad_request", "%v", err)
			}
			if err := c.B.Upsert(p); err != nil {
				return err
			}
		}
		c.B.MarkAll()
		out = sceneFromView(c.B.ViewAt(c.Geo))
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetBoard(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var out spec.File
	err := s.sb.Peek(r.Context(), "board.get", func(c *sandbox.Ctx) error {
		out = sceneFromView(c.B.ViewAt(c.Geo))
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- pins / zones ----

// pinSource resolves the ONE image reference of a spec.Pin: image_b64 (body
// bytes) xor image (ResolveImage over --images-root / --upload-dir /
// autobox://). image_b64 is never stored anywhere and never echoed back.
func (s *Server) pinSource(p spec.Pin) (spec.Source, error) {
	if p.Image != "" && p.ImageB64 != "" {
		return spec.Source{}, newAPIError(http.StatusBadRequest, "bad_request",
			"pin %q: give exactly one of image, image_b64 — not both", p.ID)
	}
	if p.ImageB64 != "" {
		src, err := p.ImageB64ToSource(s.lim)
		if err != nil {
			return spec.Source{}, err // base64/size errors classify to 400/413
		}
		return src, nil
	}
	if p.Image == "" {
		return spec.Source{}, newAPIError(http.StatusBadRequest, "bad_request",
			"pin %q: one of image (path or autobox:// name, see GET /images) or image_b64 is required", p.ID)
	}
	return spec.ResolveImage(s.cfg.ImagesRoot, s.cfg.UploadDir, p.Image)
}

func (s *Server) handlePostPin(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var sp spec.Pin
	if err := s.decode(w, r, &sp); err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	if err := checkPinID(sp.ID, s.lim.MaxIDLen); err != nil {
		s.fail(w, r, err)
		return
	}
	src, err := s.pinSource(sp)
	if err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	pi, err := spec.ProbeAndDecode(src, s.lim)
	if err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	opts, err := sp.ToPinOpts()
	if err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	pin, err := board.NewPin(sp.ID, pi, opts)
	if err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	if len(pin.Zones) > s.lim.MaxZonesPerPin {
		s.fail(w, r, newAPIError(http.StatusRequestEntityTooLarge, "limit_max_zones_per_pin",
			"pin %q declares %d zones, over Limits.MaxZonesPerPin (%d)", sp.ID, len(pin.Zones), s.lim.MaxZonesPerPin))
		return
	}
	var out ViewPin
	opErr := s.sb.Do(r.Context(), "pin:"+sp.ID, func(c *sandbox.Ctx) error {
		old, existed := c.B.ViewPin(sp.ID)
		if !existed && len(c.B.Pins) >= s.lim.MaxPins {
			return newAPIError(http.StatusRequestEntityTooLarge, "limit_max_pins",
				"board would hold %d pins, over Limits.MaxPins (%d, flag -max-pins)", len(c.B.Pins)+1, s.lim.MaxPins)
		}
		if err := pin.ResolveRender(c.B.CaptureW); err != nil {
			// See the POST /board note: the board error already names the pin,
			// so prefixing it again doubled the `pin "id":`.
			return newAPIError(http.StatusBadRequest, "bad_request", "%v", err)
		}
		// Mark the space the pin USED to occupy (a moved/replaced pin must
		// not leave ghosts) and the space it now occupies.
		if existed {
			c.B.Mark(rectToImage(old.ClientRect)) // old is board.PinView here
		}
		if err := c.B.Upsert(pin); err != nil {
			return err
		}
		c.B.Mark(rectToImage(pin.ClientRect()))
		v, ok := pinView(c, sp.ID)
		if !ok {
			return fmt.Errorf("pin %q upserted but not found in the fresh view", sp.ID)
		}
		out = v
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleGetPin is GET /pins/{id}: the ViewPin of ONE already-pinned pin,
// read with a Peek so nothing about the scene changes (POST /pins is an
// upsert — re-POSTing to read a pin back would move it, re-resolve its
// render and repaint). The answer is EXACTLY the shape POST /pins returns
// (§4.3 ViewPin: render, engine_scale, at_engine_scale, scale_ref_w,
// clipped and the zones with center_client/center_root), because it is the
// same pinView/board.ViewAt path — there is no second, read-only struct.
//
// Errors: 400 (the {id} is outside ^[A-Za-z0-9_.:/-]{1,MaxIDLen}$ — checked
// BEFORE the owner is touched, because a malformed id is the caller's typo,
// not a scene question), 404 pin_not_found (names the id AND every known
// id, the DELETE /pins/{id} convention), 503 not_ready, 504 sandbox_timeout.
func (s *Server) handleGetPin(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	id := r.PathValue("id")
	if err := checkPinID(id, s.lim.MaxIDLen); err != nil {
		s.fail(w, r, err)
		return
	}
	var out ViewPin
	opErr := s.sb.Peek(r.Context(), "pin.get:"+id, func(c *sandbox.Ctx) error {
		v, ok := pinView(c, id)
		if !ok {
			return pinNotFound(id, c.B)
		}
		out = v
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleUnpin(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	id := r.PathValue("id")
	var removed ViewPin
	opErr := s.sb.Do(r.Context(), "pin.rm:"+id, func(c *sandbox.Ctx) error {
		old, ok := pinView(c, id)
		if !ok {
			return pinNotFound(id, c.B)
		}
		c.B.Mark(intsToRect(old.ClientRect)) // the space it vacated must repaint to background
		if !c.B.Remove(id) {
			return pinNotFound(id, c.B)
		}
		removed = old
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "removed": removed.ID})
}

type zoneRequest struct {
	PinID string    `json:"pin_id"`
	Zone  spec.Zone `json:"zone"`
}

func (s *Server) handlePostZone(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var zr zoneRequest
	if err := s.decode(w, r, &zr); err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	if len(zr.Zone.Rect) != 4 {
		s.fail(w, r, newAPIError(http.StatusBadRequest, "bad_request",
			"zone %q: rect must be the array [x,y,w,h] with exactly 4 numbers (SOURCE px), got %d", zr.Zone.ID, len(zr.Zone.Rect)))
		return
	}
	if err := checkPinID(zr.Zone.ID, s.lim.MaxIDLen); err != nil {
		s.fail(w, r, err)
		return
	}
	z := board.Zone{
		ID:   zr.Zone.ID,
		Rect: board.Rect{X: zr.Zone.Rect[0], Y: zr.Zone.Rect[1], W: zr.Zone.Rect[2], H: zr.Zone.Rect[3]},
		Note: zr.Zone.Note,
	}
	var out ViewZone
	opErr := s.sb.Do(r.Context(), "zone:"+zr.PinID+"/"+z.ID, func(c *sandbox.Ctx) error {
		var target *board.Pin
		for _, p := range c.B.Pins {
			if p.ID == zr.PinID {
				target = p
				break
			}
		}
		if target == nil {
			return newAPIError(http.StatusNotFound, "pin_not_found",
				"pin %q does not exist (known pins: %s)", zr.PinID, knownIDs(c.B))
		}
		if len(target.Zones) >= s.lim.MaxZonesPerPin {
			return newAPIError(http.StatusRequestEntityTooLarge, "limit_max_zones_per_pin",
				"pin %q already has %d zones, over Limits.MaxZonesPerPin (%d)", zr.PinID, len(target.Zones), s.lim.MaxZonesPerPin)
		}
		target.Zones = append(target.Zones, z)
		c.B.Mark(rectToImage(target.ClientRect()))
		pv, ok := c.B.ViewPin(zr.PinID)
		if !ok {
			return fmt.Errorf("zone added but pin %q vanished", zr.PinID)
		}
		for _, zv := range pv.ZonesOut {
			if zv.ID == z.ID {
				out = viewZoneFrom(zv)
			}
		}
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type patchPinRequest struct {
	Visible *bool `json:"visible"`
}

func (s *Server) handlePatchPin(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	id := r.PathValue("id")
	var pr patchPinRequest
	if err := s.decode(w, r, &pr); err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	if pr.Visible == nil {
		s.fail(w, r, newAPIError(http.StatusBadRequest, "bad_request",
			"PATCH /pins/%s body must carry {\"visible\": true|false}", id))
		return
	}
	var out ViewPin
	opErr := s.sb.Do(r.Context(), "pin.visible:"+id, func(c *sandbox.Ctx) error {
		old, ok := pinView(c, id)
		if !ok {
			return pinNotFound(id, c.B)
		}
		if err := c.B.SetVisible(id, *pr.Visible); err != nil {
			return err // board's error already names the known ids
		}
		c.B.Mark(intsToRect(old.ClientRect)) // hide/show changes painted pixels
		v, ok := pinView(c, id)
		if !ok {
			return pinNotFound(id, c.B)
		}
		out = v
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- images (filesystem only, no barrier) ----

type uploadRequest struct {
	Name     string `json:"name"`
	ImageB64 string `json:"image_b64"`
}

func decodeB64(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		if raw, err = base64.RawStdEncoding.DecodeString(s); err != nil {
			return nil, newAPIError(http.StatusBadRequest, "bad_request", "image_b64 is not valid base64: %v", err)
		}
	}
	return raw, nil
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	var ur uploadRequest
	if err := s.decode(w, r, &ur); err != nil {
		s.failWith(w, r, err, http.StatusBadRequest)
		return
	}
	if ur.Name == "" {
		s.fail(w, r, newAPIError(http.StatusBadRequest, "bad_request", "name is required (a clean relative path stored under the upload dir)"))
		return
	}
	if ur.ImageB64 == "" {
		s.fail(w, r, newAPIError(http.StatusBadRequest, "bad_request", "image_b64 is required"))
		return
	}
	data, err := decodeB64(ur.ImageB64)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(data) > s.lim.MaxImageBytes {
		s.fail(w, r, newAPIError(http.StatusRequestEntityTooLarge, "limit_image_bytes",
			"upload %q decodes to %d bytes, over Limits.MaxImageBytes (%d)", ur.Name, len(data), s.lim.MaxImageBytes))
		return
	}
	// Header probe BEFORE storing: refuse undecodable uploads with the same
	// 415 a pin would get, and refuse oversized headers before decode.
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		s.fail(w, r, newAPIError(http.StatusUnsupportedMediaType, "undecodable_image_source",
			"upload %q: cannot read image header: %v", ur.Name, err))
		return
	}
	if cfg.Width > s.lim.MaxImageDim || cfg.Height > s.lim.MaxImageDim ||
		int64(cfg.Width)*int64(cfg.Height) > int64(s.lim.MaxImagePixels) {
		s.fail(w, r, newAPIError(http.StatusRequestEntityTooLarge, "limit_image_bytes",
			"upload %q is %dx%d px, over Limits.MaxImageDim (%d a side) / MaxImagePixels (%d)",
			ur.Name, cfg.Width, cfg.Height, s.lim.MaxImageDim, s.lim.MaxImagePixels))
		return
	}
	src, err := spec.StoreUpload(s.cfg.UploadDir, ur.Name, data, s.lim)
	if err != nil {
		s.failWith(w, r, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success", "name": ur.Name, "origin": src.String(), "bytes": len(data),
	})
}

type imageEntry struct {
	Name   string `json:"name"`
	Origin string `json:"origin"` // "file" (--images-root) | "upload" (--upload-dir)
	Bytes  int64  `json:"bytes"`
}

func (s *Server) handleListImages(w http.ResponseWriter, r *http.Request) {
	var out []imageEntry
	walkRoot := func(root, origin string) {
		if root == "" {
			return
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil // a broken tree lists what IS readable, per the row's wording
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			if info, e := d.Info(); e == nil {
				out = append(out, imageEntry{Name: filepath.ToSlash(rel), Origin: origin, Bytes: info.Size()})
			}
			return nil
		})
	}
	walkRoot(s.cfg.ImagesRoot, "file")
	upload := s.cfg.UploadDir
	if upload == "" {
		upload = spec.DefaultUploadDir() // the lazy default; may simply not exist yet
	}
	walkRoot(upload, "upload")
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "count": len(out), "images": out})
}

// ---- reset / events ----

// clearEvents is the body of POST /reset and DELETE /events.
//
// Barrier, per the plan's §4.3 table, split by what the call MUTATES:
//
//   - events-only (DELETE /events, POST /reset without pins): PEEK — a
//     cursor move must never repaint (the S13 gate asserts the fake's
//     present count does not move);
//   - pins=all: DO with Board.MarkAll — dropping pins is a SCENE mutation,
//     and a Peek left the artwork on screen while the API had already
//     forgotten the pins (ghost pixels: /compare stayed `identical:true`
//     over 400 red px, and DELETE /pins/{id} 404ed — the only way to clear
//     them was a full POST /board). MarkAll (not the pins' union of client
//     rects) is the chosen simplest-correct mark: the repaint re-renders the
//     whole client area from the pin-free board, so no ghost can hide in a
//     rect we failed to compute, and the scene swap costs one full present
//     either way (POST /board marks the same way).
//
// After pins=all, Ctx.Content equals a freshly composited empty board.
func (s *Server) clearEvents(w http.ResponseWriter, r *http.Request, dropPins bool) {
	var seq uint64
	clear := func(c *sandbox.Ctx) error {
		seq = c.B.Seq // the seq the NEXT event will get: everything below it is cleared
		if dropPins {
			c.B.Pins = nil
			c.B.MarkAll() // the vacated artwork must repaint (no ghosts)
		}
		s.noteClear(seq)
		return nil
	}
	var err error
	if dropPins {
		err = s.sb.Do(r.Context(), "reset.pins", clear)
	} else {
		err = s.sb.Peek(r.Context(), "reset", clear)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("events cleared", "through_seq", seq, "pins_dropped", dropPins)
	writeJSON(w, http.StatusOK, map[string]any{"cleared_through_seq": seq})
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	pins := r.URL.Query().Get("pins")
	if pins != "" && pins != "all" {
		s.fail(w, r, newAPIError(http.StatusBadRequest, "bad_request",
			"pins=%q is not accepted (bound: empty (events only) or \"all\")", pins))
		return
	}
	s.clearEvents(w, r, pins == "all")
}

func (s *Server) handleDeleteEvents(w http.ResponseWriter, r *http.Request) {
	s.clearEvents(w, r, false)
}

func (s *Server) parseEventQuery(r *http.Request) (uint64, board.KindSet, int, error) {
	q := r.URL.Query()
	since, err := parseSeq(q, "since")
	if err != nil {
		return 0, nil, 0, err
	}
	kinds, err := parseKind(q)
	if err != nil {
		return 0, nil, 0, err
	}
	limit, err := parseLimit(q, "limit", 100, 1, 500)
	if err != nil {
		return 0, nil, 0, err
	}
	return since, kinds, limit, nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	since, kinds, limit, err := s.parseEventQuery(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var out EventsResponse
	err = s.sb.Peek(r.Context(), "events", func(c *sandbox.Ctx) error {
		cl := s.cleared()
		if cl > since {
			since = cl // cleared events are gone for EVERY reader
		}
		evs, next := c.B.Ring.Since(since, kinds, limit)
		st := s.eventStats(c.B.Ring)
		out = EventsResponse{Events: evs, FirstSeq: st.firstSeq, NextSeq: next, Dropped: st.dropped, ClearedThroughSeq: st.clearedThrough}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleEventsLast(w http.ResponseWriter, r *http.Request) {
	var ev Event
	err := s.sb.Peek(r.Context(), "events.last", func(c *sandbox.Ctx) error {
		cl := s.cleared()
		e, ok := c.B.Ring.Last()
		if !ok || e.Seq < cl {
			return newAPIError(http.StatusNotFound, "no_events",
				"no events this session (ring count %d, cleared through seq %d) — §2.1: 404 here means NONE, a 408 from /events/wait means NOT YET",
				c.B.Ring.Stat().Count, cl)
		}
		ev = e
		return nil
	})
	if err != nil {
		s.failWith(w, r, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

// handleEventsWait is FM31's care point: it grabs the ring pointer with a
// SHORT Peek and then parks on Ring.Wait OUTSIDE the owner, so a waiting
// agent never blocks the paint loop. It wakes on: a matching event, the
// ?timeout=, the client going away (r.Context().Done()) and shutdown (the
// ring Broadcast, from POST /shutdown or Run's exit path).
func (s *Server) handleEventsWait(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	q := r.URL.Query()
	since, err := parseSeq(q, "since")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	kinds, err := parseKind(q)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	minCount, err := parseLimit(q, "min", 1, 1, 500)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	timeout, err := parseDuration(q, "timeout", defaultWaitTimeout, time.Millisecond, 5*time.Minute)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var ring *board.EventRing
	if err := s.sb.Peek(r.Context(), "events.wait.ring", func(c *sandbox.Ctx) error {
		ring = c.B.Ring
		return nil
	}); err != nil {
		s.fail(w, r, err)
		return
	}

	start := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	cursor := since
	for {
		if cl := s.cleared(); cl > cursor {
			cursor = cl
		}
		evs, werr := ring.Wait(ctx, cursor, kinds, minCount)
		if werr != nil {
			switch {
			case errors.Is(werr, board.ErrRingClosed):
				writeError(w, http.StatusServiceUnavailable, "not_ready",
					"event ring closed (shutdown in progress) — no new event can arrive")
			case r.Context().Err() != nil:
				// The client hung up: nothing to answer, just return
				// (the deferred cancel releases the owner-side nothing).
				s.log.Debug("events/wait client left", "after", time.Since(start))
			default: // our ?timeout= expired — §2.1's "NOT YET" answer
				lastSeq := uint64(0)
				if l, ok := ring.Last(); ok && l.Seq >= cursor {
					lastSeq = l.Seq
				} else if cursor > 0 {
					lastSeq = cursor - 1
				}
				writeJSON(w, http.StatusRequestTimeout, NoEventYet{
					Status:   "no_event_yet",
					LastSeq:  lastSeq,
					WaitedMS: time.Since(start).Milliseconds(),
				})
			}
			return
		}
		// Events cleared while we were parked do not count (§2.1: reset is
		// a cursor move, not a lie).
		cl := s.cleared()
		var vis []Event
		for _, e := range evs {
			if e.Seq >= cl {
				vis = append(vis, e)
			}
		}
		if len(vis) >= minCount {
			st := s.eventStats(ring)
			next := evs[len(evs)-1].Seq + 1
			writeJSON(w, http.StatusOK, EventsResponse{Events: vis, FirstSeq: st.firstSeq, NextSeq: next, Dropped: st.dropped, ClearedThroughSeq: st.clearedThrough})
			return
		}
		if len(evs) > 0 {
			cursor = evs[len(evs)-1].Seq + 1
		}
	}
}

// ---- pointer / shutdown ----

func (s *Server) handlePointer(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var out PointerReply
	err := s.sb.Peek(r.Context(), "pointer", func(c *sandbox.Ctx) error {
		st, err := c.P.Pointer()
		if err != nil {
			return err
		}
		// The client point is the PRESENTER's TranslateCoordinates answer, not
		// root minus a cached origin (§3: a client coordinate is a translated
		// root coordinate, and the two round-trips would otherwise be free to
		// disagree about where the window is).
		out = PointerReply{
			Root:     pointToInts(st.Root),
			Client:   pointToInts(st.Client),
			InWindow: st.InWindow,
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleShutdown: replies FIRST (and flushes), then — in row 28's teardown
// order — flushes the report/log hooks, Broadcasts the ring (FM31: release
// parked /events/wait immediately, do not wait for the loop to notice), and
// cancels the run context. Teardown itself belongs to row 28; no os.Exit
// from a handler.
func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "success", "action": "shutdown"})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if s.cfg.ReadyFile != "" {
		if err := os.Remove(s.cfg.ReadyFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("ready-file remove", "err", err)
		}
	}
	if s.cfg.Flush != nil {
		s.cfg.Flush()
	}
	bctx, bcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer bcancel()
	var ring *board.EventRing
	if err := s.sb.Peek(bctx, "shutdown.broadcast", func(c *sandbox.Ctx) error {
		ring = c.B.Ring
		return nil
	}); err == nil && ring != nil {
		ring.Broadcast()
	}
	if s.cfg.Cancel != nil {
		s.cfg.Cancel()
	}
}
