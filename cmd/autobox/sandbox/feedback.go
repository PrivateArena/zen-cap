// feedback.go — blueprint row 21: turning classified events into the three
// published answers (ring, stdout, -report) plus the cached check ledger.
//
// The stdout protocol (§4.4) is a CONTRACT with the existing lab:
//
//   - EVENT lines are never rate-limited (one per event, flushed; the seq
//     on the line EQUALS the seq in the ring equals the seq in NDJSON —
//     one number, three readers, TestEventFeedbackSameSeqs proves it Live);
//   - NOTE/CHECK lines are capped at 8 per distinct message then one
//     suppression line (the 1.8 GB log incident, .scratch/xvfb-lab/dummytarget
//     /main.go:147-152);
//   - -report holds the last click byte-compatibly with dummytarget's
//     `click %d at root (%d,%d) window (%d,%d) button %d` — the exact line
//     .scratch/xvfb-lab/verify.sh:141 greps. Do not reflow it.
//
// Button spelling (P2 note 11): Event.Button and the NDJSON keep the decimal
// X number ("1"); ONLY the stdout EVENT line pretty-prints (left/middle/
// right/wheel-*).
package sandbox

import (
	"encoding/json"
	"fmt"
	"image"
	"os"
	"strconv"
	"strings"
	"time"

	"autobox/board"
)

// maxSameNote is §4.4's rate limit: 8 printed occurrences of one distinct
// message, then a single suppression line, then silence.
const maxSameNote = 8

// emitEvents publishes a batch of classified events (row 21). Per event:
// stamp Seq via Board.NextSeq (contract from P2: NextSeq POST-increments,
// the first event gets 0, EventRing.Since is INCLUSIVE, so "since =
// health.seq" resumes exactly — board/board.go's NextSeq doc is the
// authority and this is its only caller), stamp Checks from the cached
// ledger and Held from the ring, append to the ring, print the EVENT line,
// optionally NDJSON, update -report on clicks, and — ONLY when the overlay
// is on — mark the overlay rect (content is never marked here, FM4).
//
// Seq-vs-NextSeq: the machine never assigns seqs (board/gesture.go's doc),
// the ring only stores them; this function is the single place a seq is
// minted, so ring order == stdout order == seq order by construction.
func (s *Sandbox) emitEvents(evs []board.Event) {
	if len(evs) == 0 {
		return
	}
	for _, e := range evs {
		e.Seq = s.board.NextSeq()
		if len(s.lastChecks) > 0 {
			e.Checks = append([]string(nil), s.lastChecks...)
		} else {
			e.Checks = []string{}
		}
		if e.Held == nil && s.board.Ring != nil {
			e.Held = s.board.Ring.HeldButtons()
		}
		if e.Held == nil {
			e.Held = []string{}
		}
		s.board.Ring.Append(e)

		s.printLine(s.eventLine(e))
		if err := s.appendNDJSON(e); err != nil {
			s.Note("events-log: %v", err)
		}
		if e.Kind == "click" || e.Kind == "double_click" {
			if err := s.updateReport(e); err != nil {
				s.Note("report: %v", err)
			}
		}
		ev := e
		s.lastEvent = &ev
		if s.cfg.overlayOn() {
			s.overlayEventPush(e)
			s.markOverlayFor()
		}
		if s.cfg.EventHook != nil {
			s.cfg.EventHook(e)
		}
	}
	// Overlay telemetry lands on screen immediately (the overlay-on branch
	// is the ONLY repaint an input event can ever cause; overlay-off
	// reaches nothing — TestOverlayOffContentUntouched).
	if s.cfg.overlayOn() && !s.overlayDirty.Empty() {
		if err := s.repaintNow(); err != nil {
			s.Note("overlay repaint: %v", err)
		}
	}
	s.flushOut()
	// §2.3: the ledger is recomputed on every event append too (a click can
	// change "was the board off-screen when this landed?" inputs like the
	// pointer position; the NEXT event's stamp sees this run's result).
	s.stampChecks()
}

// eventLine formats §4.4's EVENT line. Field order follows the plan's
// samples; unknown-to-the-sample fields are appended after the known ones so
// a grep anchored on the prefix keeps working.
//
//	EVENT seq=4 kind=click win=186,220 root=186,220 button=left in_target=1 hit=plate_frame/claim_btn offset=2,-1 dist=0 dur=18ms
func (s *Sandbox) eventLine(e board.Event) string {
	var b strings.Builder
	b.WriteString("EVENT seq=")
	b.WriteString(strconv.FormatUint(e.Seq, 10))
	b.WriteString(" kind=")
	b.WriteString(e.Kind)
	if e.Scope != "" && e.Scope != "client" {
		b.WriteString(" scope=" + e.Scope)
	}
	if pt, ok := ptOf(e.Client); ok {
		b.WriteString(" win=" + coordField(pt, e.To))
	}
	if pt, ok := ptOf(e.Root); ok {
		root := pt
		var to []int
		if len(e.To) >= 2 && len(e.Client) >= 2 {
			// root "to" = press root + (release client - press client);
			// the machine does not carry a release-root, so for drags the
			// sample line's root range is shown only when the client range
			// is known. Kept identical to win's shape for grep symmetry.
			to = []int{root.X + e.To[0] - e.Client[0], root.Y + e.To[1] - e.Client[1]}
		}
		b.WriteString(" root=" + coordField(root, to))
	}
	if e.Button != "" {
		b.WriteString(" button=" + prettyButton(e.Button))
	}
	b.WriteString(" in_target=" + boolDigit(e.InTarget))
	b.WriteString(" hit=" + hitField(e.PressHit))
	if e.PressHit != nil && len(e.PressHit.Offset) >= 2 {
		b.WriteString(fmt.Sprintf(" offset=%d,%d", e.PressHit.Offset[0], e.PressHit.Offset[1]))
	}
	b.WriteString(" dist=" + strconv.Itoa(e.DistPx))
	if e.Moved {
		b.WriteString(" moved=1")
	}
	if len(e.Trail) > 0 {
		b.WriteString(" trail=" + strconv.Itoa(len(e.Trail)))
	}
	if e.DurationMS > 0 {
		b.WriteString(" dur=" + strconv.FormatInt(e.DurationMS, 10) + "ms")
	}
	if e.GapFromPrevClickMS != nil {
		b.WriteString(" gap=" + strconv.FormatInt(*e.GapFromPrevClickMS, 10) + "ms")
	}
	if e.Key != "" {
		b.WriteString(" key=" + e.Key)
	}
	if e.ScrollTicks > 0 {
		b.WriteString(" ticks=" + strconv.Itoa(e.ScrollTicks) + " dir=" + e.ScrollDir)
	}
	if len(e.Held) > 0 {
		b.WriteString(" held=" + strings.Join(e.Held, ","))
	}
	if len(e.Checks) > 0 {
		b.WriteString(" checks=" + strings.Join(e.Checks, ","))
	}
	if e.Note != "" {
		b.WriteString(" note=" + strconv.Quote(e.Note))
	}
	return b.String()
}

func ptOf(a []int) (image.Point, bool) {
	if len(a) < 2 {
		return image.Point{}, false
	}
	return image.Point{X: a[0], Y: a[1]}, true
}

// coordField renders "x,y" or the drag range "x,y->tx,ty" (§4.4 sample 5).
func coordField(p image.Point, to []int) string {
	s := fmt.Sprintf("%d,%d", p.X, p.Y)
	if len(to) >= 2 {
		s += fmt.Sprintf("->%d,%d", to[0], to[1])
	}
	return s
}

func boolDigit(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// hitField renders pin/zone ("plate_frame/claim_btn", "plate_frame/none")
// or "none" when the press found nothing (§4.4).
func hitField(h *board.Hit) string {
	if h == nil || !h.Found {
		return "none"
	}
	if h.Zone != "" {
		return h.Pin + "/" + h.Zone
	}
	return h.Pin + "/none"
}

// prettyButton maps the DECIMAL Event.button to §4.4's stdout spelling. The
// JSON/ring/NDJSON keep the decimal number (P2 note 11).
func prettyButton(b string) string {
	switch b {
	case "1":
		return "left"
	case "2":
		return "middle"
	case "3":
		return "right"
	case "4":
		return "wheel-up"
	case "5":
		return "wheel-down"
	case "6":
		return "wheel-left"
	case "7":
		return "wheel-right"
	}
	return b
}

// buttonNumber inverts Event.Button for the -report line (which prints the
// raw X number, dummytarget-compatible).
func buttonNumber(b string) int {
	n, err := strconv.Atoi(b)
	if err != nil {
		return 0
	}
	return n
}

// updateReport overwrites -report with the last click, byte-compatible with
// dummytarget (main.go:161-163): `click %d at root (%d,%d) window (%d,%d)
// button %d\n`. The counter is the sandbox's own 1-based click count, the
// same role dummytarget's `a.clicks` played; coords are the CLICK's press
// point (client from EventX, root from RootX — §4.4: a click's point is the
// press). Root-scope events (the MISSED ones) never update it: their
// "window" coords would be a lie, and dummytarget only ever wrote presses
// inside its own window.
func (s *Sandbox) updateReport(e board.Event) error {
	if s.cfg.ReportFile == "" {
		return nil
	}
	if e.Scope != "client" || len(e.Root) < 2 || len(e.Client) < 2 {
		return nil
	}
	s.clicks++
	line := fmt.Sprintf("click %d at root (%d,%d) window (%d,%d) button %d\n",
		s.clicks, e.Root[0], e.Root[1], e.Client[0], e.Client[1], buttonNumber(e.Button))
	return os.WriteFile(s.cfg.ReportFile, []byte(line), 0o644)
}

// appendNDJSON writes the event as one JSON line to -events-log (OFF by
// default, §4.4: /events plus stdout already carry the data). The file stays
// open for the Run lifetime and is flushed per line.
func (s *Sandbox) appendNDJSON(e board.Event) error {
	if s.cfg.EventsLog == "" {
		return nil
	}
	if s.logFile == nil {
		f, err := os.OpenFile(s.cfg.EventsLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		s.logFile = f
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.logFile.Write(append(b, '\n'))
	return err
}

func (s *Sandbox) closeLog() {
	if s.logFile != nil {
		_ = s.logFile.Close()
		s.logFile = nil
	}
}

// ---------------------------------------------------------------- checks seam

// stampChecks recomputes and CACHES the check ledger (§2.3: on every
// repaint, every event append, every Peek — the three call sites are
// repaintNow, emitEvents, handleReq). With no Checker wired (the state of the
// tree until row 22 lands) the ledger is empty and stays quiet: "no checks"
// is the documented default, not an error.
//
// The cached IDs are what Event.Checks stamps with ("was the board
// off-screen when this landed?"); the cached views are what CHECK stdout
// lines and (later) /health print, rate-limited like NOTE (§4.4).
func (s *Sandbox) stampChecks() {
	if s.cfg.Checker == nil {
		s.lastChecks = nil
		s.lastCheckView = nil
		return
	}
	geo, gerr := s.curGeo()
	in := CheckInput{
		Geo:       geo,
		GeoErr:    gerr,
		OverlayOn: s.cfg.overlayOn(),
		Ready:     s.isPrimed(),
		LastEvent: s.lastEvent,
		P:         s.p,
		OurWin:    parseWinID(geo.WinID),
	}
	if s.board.Ring != nil {
		in.Ring = s.board.Ring.Stat()
	}
	in.View = s.board.ViewAt(geo)
	views, err := s.cfg.Checker(in)
	if err != nil {
		s.checkErr = err
		s.Note("checks: %v", err)
		return
	}
	s.checkErr = nil
	var ids []string
	var actives []CheckView
	for _, c := range views {
		if !c.Active {
			continue
		}
		if c.Level == "" {
			c.Level = "warn"
		}
		actives = append(actives, c)
		ids = append(ids, c.ID)
	}
	s.lastCheckView = actives
	s.lastChecks = ids
	for _, c := range actives {
		msg := "CHECK " + c.Level + " " + c.ID
		if c.Msg != "" {
			msg += " " + c.Msg
		}
		if c.Hint != "" {
			msg += ` hint="` + c.Hint + `"`
		}
		s.limited(msg)
	}
}

// LastChecks exposes the cached active check ids (row 24's /health; safe to
// call inside a Do/Peek closure on the owner). Owner-only otherwise.
func (s *Sandbox) LastChecks() []string { return s.lastChecks }

// CheckViews exposes the cached full ledger (same access rules as
// LastChecks).
func (s *Sandbox) CheckViews() []CheckView { return s.lastCheckView }

// ModifierKeyEvents exposes the gesture machine's modifier-key count —
// §4.5's "if name is a modifier: modifierCount++; return" counter and
// Health.modifier_key_events (§4.3). This is the SINGLE accessor row 28
// asked for so the api can stop reporting a hard 0; board.Machine already
// counts it (board/gesture.go ModifierCount), the machine is owner-only
// state (§2.3), so this getter adds no lock and must be called on the owner
// goroutine — i.e. inside a Do/Peek closure, exactly like LastChecks and
// CheckViews (handleHealth already runs there).
func (s *Sandbox) ModifierKeyEvents() uint64 { return s.machine.ModifierCount() }

func parseWinID(s string) uint32 {
	t := strings.TrimPrefix(strings.TrimSpace(s), "0x")
	v, err := strconv.ParseUint(t, 16, 32)
	if err != nil {
		return 0
	}
	return uint32(v)
}

// ---------------------------------------------------------------- stdout

// Note prints a rate-limited `NOTE <msg>` line (§4.4). Exported so the api
// and row 28 funnel their notes through the SAME limiter — the 1.8 GB
// incident was one unbounded writer, and two bounded ones only stay bounded
// if they share the bound. Safe from any goroutine (mutex).
func (s *Sandbox) Note(format string, args ...any) {
	s.limited("NOTE " + fmt.Sprintf(format, args...))
}

// limited is the 8-per-distinct-message limiter + one suppression line
// (§4.4). The KEY is the full line: "distinct message" means distinct text,
// same as dummytarget-era greps assume.
func (s *Sandbox) limited(line string) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	n := s.notes[line]
	if n >= maxSameNote {
		if !s.suppr[line] {
			s.suppr[line] = true
			fmt.Fprintf(s.out, "NOTE (repeated %dx, further identical lines suppressed): %s\n", maxSameNote, line)
			s.out.Flush()
		}
		return
	}
	s.notes[line] = n + 1
	fmt.Fprintln(s.out, line)
	s.out.Flush()
}

// printLine prints an UNLIMITED line (EVENT and READY are per-fact, never
// rate-limited — an agent greps them and a dropped EVENT is a lost click).
func (s *Sandbox) printLine(line string) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	fmt.Fprintln(s.out, line)
	s.out.Flush()
}

func (s *Sandbox) flushOut() {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_ = s.out.Flush()
}

// readyLine prints §4.4's READY — emitted ONLY after the first
// Present+Sync (Prime), so a script grepping READY and capturing cannot race
// the paint (the dummytarget incident §2.1 names). Row 28 may print its own
// richer line (Config.Quiet); the fields here are the ones the sandbox knows
// and the ones a capture needs.
func (s *Sandbox) readyLine() {
	geo, _ := s.curGeo()
	fmtGeo := fmt.Sprintf("%dx%d", s.board.W, s.board.H)
	client := "0,0"
	rootSize := "0x0"
	if geo.Client.W > 0 {
		fmtGeo = fmt.Sprintf("%dx%d+%d+%d", geo.Client.W, geo.Client.H, geo.Client.X, geo.Client.Y)
		client = fmt.Sprintf("%d,%d", geo.Client.X, geo.Client.Y)
	}
	if geo.RootSize.W > 0 {
		rootSize = fmt.Sprintf("%dx%d", geo.RootSize.W, geo.RootSize.H)
	}
	win := geo.WinID
	if win == "" {
		win = "?"
	}
	s.printLine(fmt.Sprintf("READY win=%s geom=%s client=%s root_size=%s capture_w=%d pins=%d seq=%d",
		win, fmtGeo, client, rootSize, s.board.CaptureW, len(s.board.Pins), s.board.Seq))
}

// writeReadyFile stores the READY object as JSON (§4.4: "-ready-file holds
// the same object as JSON" — same FACTS as the line, machine-shaped).
func (s *Sandbox) writeReadyFile() {
	if s.cfg.ReadyFile == "" {
		return
	}
	geo, _ := s.curGeo()
	obj := map[string]any{
		"ready":     true,
		"win":       geo.WinID,
		"client":    []int{geo.Client.X, geo.Client.Y},
		"geom":      []int{geo.Client.W, geo.Client.H},
		"root_size": []int{geo.RootSize.W, geo.RootSize.H},
		"capture_w": s.board.CaptureW,
		"pins":      len(s.board.Pins),
		"seq":       s.board.Seq,
		"ready_at":  time.Now().UTC().Format(time.RFC3339Nano),
	}
	b, err := json.Marshal(obj)
	if err != nil {
		s.Note("ready-file: %v", err)
		return
	}
	if err := os.WriteFile(s.cfg.ReadyFile, append(b, '\n'), 0o644); err != nil {
		s.Note("ready-file: %v", err)
	}
}
