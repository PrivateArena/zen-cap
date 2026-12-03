// run.go is blueprint row 28 (plan §5 row 28): the wiring and lifecycle.
// Run's ORDER is the contract (§4.4, FM1, row 28 "Done when"):
//
//  1. spec load + validate + every image resolved and decoded  — ALL of it
//     BEFORE any window exists, so a typo'd autobox:// asset fails here and
//     not as a half-painted board (FM32);
//  2. board + pins resolved against capture_w (§4.1 rule);
//  3. xwindow.New (+ optional helper twin, always-on-top) + WatchRoot;
//  4. sandbox with the row-22 Checker adapter (checks.RunView);
//  5. the FIRST Render+Present+Sync (Prime) — before READY, never after
//     (the dummytarget race this tool exists to kill, §2.1/FM1);
//  6. the HTTP listener bound (ephemeral port KNOWN) before READY, because
//     READY must carry http=;
//  7. READY line + -ready-file (the same object, §4.4);
//  8. owner loop + Pump; wait; on exit: srv.Shutdown, flush, win.Close in
//     that order (sandbox's doc: never Close under a running owner).
//
// No os.Exit from any handler; no notifications; no exec of self (plan §1).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"autobox/api"
	"autobox/assets"
	"autobox/board"
	"autobox/checks"
	"autobox/composite"
	"autobox/sandbox"
	"autobox/spec"
	"autobox/xwindow"
)

// nominalRootSize is the root size -check assumes (xvfb.sh pins
// 1280x800x24, plan row 2): the headless ledger cannot query a screen it
// never opened, and boardOffscreen against the lab's real resolution is
// the honest proxy for "does this spec fit the scratch display".
var nominalRootSize = board.Rect{W: 1280, H: 800}

func getenvDisplay() string { return os.Getenv("DISPLAY") }

// ------------------------------------------------------------------ scene

// scene is the headless half of the boot: everything rows 28 step 1-2
// resolve before an X connection exists. -check runs exactly this plus a
// render into memory; Run continues from here into xwindow.
type scene struct {
	file      *spec.File   // spec with CLI overrides applied
	limits    spec.Limits  // effective limits (WithDefaults)
	board     *board.Board // pins resolved at captureW
	captureW  int          // §4.1: the width the engine divides by
	alphaPins []string     // startup one-shot scan (checks.ViewInput)
	resample  composite.Algorithm
	overlay   string
	grid      int
}

// buildScene: spec.Load → Validate → background → ResolveImage +
// ProbeAndDecode for EVERY pin (FM32: a bad autobox:// name fails here,
// before any window is created, and the error lists the embedded names) →
// board.New → NewPin + ResolveRender(captureW).
func buildScene(cfg Config) (*scene, error) {
	lim := cfg.Limits.WithDefaults()
	f, err := spec.Load(cfg.Spec, cfg.ImagesRoot, lim)
	if err != nil {
		return nil, fmt.Errorf("autobox: %w", err)
	}

	// CLI window overrides (row 27: an explicit flag replaces the spec).
	if cfg.Name != "" {
		f.Window.Name = cfg.Name
	}
	if cfg.Class != "" {
		f.Window.Class = cfg.Class
	}
	if cfg.setX {
		f.Window.X = cfg.X
	}
	if cfg.setY {
		f.Window.Y = cfg.Y
	}
	if cfg.Width > 0 {
		f.Window.Width = cfg.Width
	}
	if cfg.Height > 0 {
		f.Window.Height = cfg.Height
	}
	if cfg.BG != "" {
		f.Background.Color = cfg.BG
		f.Background.Mode = "flat" // a colour override means a flat panel
	}
	if cfg.CaptureScope != "" {
		f.Capture.Scope = cfg.CaptureScope
	}
	if cfg.CaptureW > 0 {
		f.Capture.Width = cfg.CaptureW
	}
	if cfg.Helper {
		f.Window.Helper = true
	}
	if cfg.OverrideRedirect {
		f.Window.OverrideRedirect = true
	}
	if cfg.AlwaysOnTop {
		f.Window.AlwaysOnTop = true
	}
	// Re-validate after overrides (the override itself must not smuggle a
	// zero/negative size or an off-protocol coordinate past spec.Validate).
	if err := f.Validate(lim); err != nil {
		return nil, fmt.Errorf("autobox: after CLI overrides: %w", err)
	}
	if !int16Fits(f.Window.X) || !int16Fits(f.Window.Y) {
		return nil, fmt.Errorf("autobox: window position %d,%d does not fit the int16 coordinates the X protocol carries", f.Window.X, f.Window.Y)
	}

	// §4.1 capture_w rule: scope window => the CLIENT WIDTH (what a
	// window-scoped xcbgrab captures); scope screen => capture.width.
	captureW := f.Window.Width
	switch f.Capture.Scope {
	case "window":
	case "screen":
		if f.Capture.Width <= 0 {
			return nil, fmt.Errorf("autobox: capture.scope \"screen\" requires capture.width > 0 (set -capture-width or the spec's capture.width): a screen-scoped run captures that width, the client width is not what the engine will divide by")
		}
		captureW = f.Capture.Width
	}

	// overlay / resample: explicit flag wins, else the spec, else defaults.
	overlay, grid, resample := f.Overlay.Mode, f.Overlay.Grid, f.Overlay.Resample
	if cfg.setOverlay {
		overlay = cfg.Overlay
	}
	if cfg.setGrid {
		grid = cfg.Grid
	}
	if cfg.setResample {
		resample = cfg.Resample
	}
	if overlay == "" {
		overlay = "off"
	}
	if resample == "" {
		resample = string(composite.AlgoCatmullRom)
	}

	// background (mode semantics live in composite; spec owns the hex).
	bg, err := f.Background.BackgroundToBoard()
	if err != nil {
		return nil, fmt.Errorf("autobox: %w", err)
	}

	b := board.New(f.Window.Width, f.Window.Height, captureW, bg)
	// board.New installs the default 4096 ring; the -max-events knob (FM19)
	// replaces it before the owner exists (board.Ring's documented hook).
	if lim.MaxEvents != board.DefaultRingCap {
		b.Ring = board.NewEventRing(lim.MaxEvents)
	}

	uploadDir := cfg.UploadDir
	if uploadDir == "" {
		uploadDir = spec.DefaultUploadDir()
	}

	// background image mode: resolve + decode like a pin (row 8's note:
	// BackgroundToBoard never loads the bytes).
	if f.Background.Mode == "image" {
		src, err := resolveOrList(f.Background.Image, cfg.ImagesRoot, uploadDir)
		if err != nil {
			return nil, fmt.Errorf("autobox: background.image: %w", err)
		}
		pi, err := spec.ProbeAndDecode(src, lim)
		if err != nil {
			return nil, fmt.Errorf("autobox: background.image: %w", err)
		}
		b.BG.Image = pi.RGBA
	}

	for i := range f.Pins {
		p := f.Pins[i]
		if p.Image == "" {
			return nil, fmt.Errorf("autobox: pin %q: a spec pin requires image (image_b64 is a POST-body field, §4.2)", p.ID)
		}
		src, err := resolveOrList(p.Image, cfg.ImagesRoot, uploadDir)
		if err != nil {
			return nil, fmt.Errorf("autobox: pin %q: %w", p.ID, err)
		}
		pi, err := spec.ProbeAndDecode(src, lim)
		if err != nil {
			return nil, fmt.Errorf("autobox: pin %q: %w", p.ID, err)
		}
		opts, err := p.ToPinOpts()
		if err != nil {
			return nil, fmt.Errorf("autobox: %w", err)
		}
		pin, err := board.NewPin(p.ID, pi, opts)
		if err != nil {
			// board.NewPin's errors already carry `pin "id":` — prefixing it
			// again doubled it (defect 6).
			return nil, fmt.Errorf("autobox: %w", err)
		}
		if err := pin.ResolveRender(captureW); err != nil {
			// Same: ResolveRender names the pin.
			return nil, fmt.Errorf("autobox: %w", err)
		}
		if err := b.Upsert(pin); err != nil {
			return nil, fmt.Errorf("autobox: pin %q: %w", p.ID, err)
		}
	}

	return &scene{
		file:      f,
		limits:    lim,
		board:     b,
		captureW:  captureW,
		alphaPins: checks.ScanAlphaPins(b), // O(W*H) ONCE here; the per-event stamp never rescans
		resample:  composite.Algorithm(resample),
		overlay:   overlay,
		grid:      grid,
	}, nil
}

// resolveOrList is spec.ResolveImage plus FM32's demand: a missing
// autobox:// asset is a TYPO, so the error must list the embedded names
// (assets.Names()) instead of leaving the reader to guess which spelling
// exists.
func resolveOrList(ref, imagesRoot, uploadDir string) (spec.Source, error) {
	src, err := spec.ResolveImage(imagesRoot, uploadDir, ref)
	if err != nil {
		if strings.HasPrefix(ref, "autobox://") {
			return spec.Source{}, fmt.Errorf("%w; embedded assets: %s", err, strings.Join(assets.Names(), ", "))
		}
		return spec.Source{}, err
	}
	return src, nil
}

// ------------------------------------------------------------------ notes

// noteWriter is the stderr side of the stdout protocol: §4.4 NOTE lines are
// rate-limited per distinct text (the 1.8 GB incident); the same bound and
// the same "8 then one suppression line" rule apply here so a diagnostic
// loop can never flood, whichever stream it lands on.
type noteWriter struct {
	mu     sync.Mutex
	counts map[string]int
	suppr  map[string]bool
}

// stdoutLine prints an unlimited §4.4-style line (READY) to stdout, flushed.
func stdoutLine(format string, args ...any) {
	fmt.Fprintf(os.Stdout, format+"\n", args...)
}

func newNoteWriter() *noteWriter {
	return &noteWriter{counts: map[string]int{}, suppr: map[string]bool{}}
}

func (n *noteWriter) note(format string, args ...any) {
	line := "NOTE " + fmt.Sprintf(format, args...)
	n.mu.Lock()
	defer n.mu.Unlock()
	c := n.counts[line]
	if c >= 8 {
		if !n.suppr[line] {
			n.suppr[line] = true
			fmt.Fprintf(os.Stderr, "NOTE (repeated 8x, further identical lines suppressed): %s\n", line)
		}
		return
	}
	n.counts[line] = c + 1
	fmt.Fprintln(os.Stderr, line)
}

// ------------------------------------------------------------------ run

// Run wires the whole binary; the order is the contract stated in the file
// header. It returns nil after an orderly ctx-driven shutdown (exit 0) and
// an error when the presenter died (FM24 — main prints it and exits
// non-zero after exactly one NOTE, emitted here).
func Run(ctx context.Context, cfg Config) error {
	if cfg.Presenter != "" && cfg.Presenter != defaultPresenter {
		return fmt.Errorf("autobox: presenter %q does not exist; implemented presenters: %s", cfg.Presenter, defaultPresenter)
	}
	notes := newNoteWriter()

	// ---- 1-2. headless scene (FM32: before ANY window) ----
	sc, err := buildScene(cfg)
	if err != nil {
		return err
	}
	f := sc.file

	// artifact paths: explicit flag > spec report.* (row 28).
	reportFile := cfg.ReportFile
	if reportFile == "" {
		reportFile = f.Report.EventsFile
	}
	cfg.EventsFile = reportFile
	readyFile := cfg.ReadyFile
	if readyFile == "" {
		readyFile = f.Report.ReadyFile
	}

	disp := cfg.Display
	if disp == "" {
		disp = getenvDisplay()
	}

	// ---- 3. the window ----
	win, err := xwindow.New(xwindow.Config{
		Display:          disp,
		Name:             f.Window.Name,
		Class:            f.Window.Class,
		W:                f.Window.Width,
		H:                f.Window.Height,
		X:                f.Window.X,
		Y:                f.Window.Y,
		BGHex:            f.Background.Color,
		OverrideRedirect: f.Window.OverrideRedirect,
		Helper:           f.Window.Helper,      // -helper ⇒ the InputOnly twin (xwindow.New calls CreateHelper)
		AlwaysOnTop:      f.Window.AlwaysOnTop, // -always-on-top ⇒ SetAlwaysOnTop after map (D7)
	})
	if err != nil {
		return fmt.Errorf("autobox: open window on %q: %w", disp, err)
	}
	// Root watch: a press on the root means the click MISSED the board
	// (FM8/D8). ErrRootNotSelectable is a NOTE, never fatal (row 18).
	if err := win.WatchRoot(); err != nil {
		notes.note("root watch not installed (%v) — presses that MISS the board will not be reported (FM8)", err)
	}

	// Startup-cached check inputs: DuplicateClassWins is an enumeration, not
	// a per-event question (a rival board appears only between runs), and
	// AlphaPins is an O(W*H) pixel scan — both are computed ONCE here so the
	// per-stamp Checker costs what LiveGeometry already costs and nothing
	// more (the seam's documented budget). Pointer is deliberately the zero
	// point: querying it per event stamp would add a round-trip per motion
	// for an info-level check, so pointerOverPin answers from GET /pointer
	// instead (stated in the adapter comment).
	dups, derr := win.DuplicateClassWins()
	if derr != nil {
		notes.note("duplicate-class enumeration failed: %v (duplicateClass stays quiet)", derr)

		dups = nil
	}
	// Filtered here because the check contract is "windows BESIDES ours":
	// under no WM the DuplicateClassWins EWMH path fails and its QueryTree
	// fallback enumerates root children — which include our own window
	// (observed on :99: it returns our own id). The xwindow package is
	// landed and out of this step's edit scope, so the adapter removes our
	// id (reported as a landed-code finding, not worked around elsewhere).
	dups = removeWinID(dups, win.ID())

	// ---- 4. sandbox + Checker adapter (row 22 seam) ----
	sbcfg := sandbox.Config{
		OverlayMode: sc.overlay,
		Grid:        sc.grid,
		Gesture:     gestureCfg(sc.limits),
		ReportFile:  reportFile,
		EventsLog:   cfg.EventsLog,
		RingCap:     sc.limits.MaxEvents,
		Resample:    sc.resample,
		// The owner is NOT started yet when Prime runs below, so the first
		// paint happens exactly once, single-threaded, before READY (FM1);
		// sandbox.Run would otherwise race a concurrent Prime.
		SkipPrime: true,
		Quiet:     true, // row 28 prints the richer READY (§4.4's http=/spec=/img_* keys)
		Checker: func(in sandbox.CheckInput) ([]sandbox.CheckView, error) {
			cs := checks.RunView(checks.ViewInput{
				V:                 in.View,
				Dups:              dups,                 // cached at startup (see above)
				Obscured:          in.Geo.ObscuredAbove, // already inside the seam's LiveGeometry — no extra round-trip
				FocusWin:          in.Geo.FocusWin,
				OurWin:            in.OurWin,
				Overlay:           in.OverlayOn,
				RingDropped:       in.Ring.Dropped,
				Pointer:           image.Point{}, // zero == never queried; avoids one X round-trip per stamp (see above)
				AlphaPins:         sc.alphaPins,  // cached at startup
				Helper:            f.Window.Helper,
				AlwaysOnTopWanted: f.Window.AlwaysOnTop,
			})
			out := make([]sandbox.CheckView, 0, len(cs))
			for _, c := range cs {
				out = append(out, sandbox.CheckView{ID: c.ID, Level: c.Level, Msg: c.Msg, Hint: c.Hint, Pin: c.Pin, Active: true})
			}
			return out, nil
		},
	}
	sb, err := sandbox.New(sbcfg, sc.board, win)
	if err != nil {
		_ = win.Close()
		return fmt.Errorf("autobox: sandbox: %w", err)
	}

	// ---- 5. the FIRST Render+Present+Sync (FM1: before READY) ----
	if err := sb.Prime(); err != nil {
		_ = win.Close()
		return fmt.Errorf("autobox: first paint (READY must not be printed without it): %w", err)
	}

	// ---- 6. bind the HTTP listener BEFORE READY so http= is real ----
	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		_ = win.Close()
		return fmt.Errorf("autobox: listen %s: %w", cfg.HTTPAddr, err)
	}
	bound := ln.Addr().String()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	apiSrv := api.New(sb, api.Config{
		Addr:       bound,
		Display:    disp,
		Version:    Version,
		ImagesRoot: cfg.ImagesRoot,
		UploadDir:  cfg.UploadDir,
		ReadyFile:  readyFile, // POST /shutdown removes it (a dead fixture must not advertise)
		Cancel:     cancel,    // POST /shutdown cancels; teardown below runs in order (no os.Exit in a handler)
	}, sc.limits)
	httpSrv := &http.Server{
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second, // row 28's ReadHeaderTimeout
	}
	srvErr := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			srvErr <- err
			return
		}
		srvErr <- nil
	}()

	// ---- 7. READY + -ready-file (the same object, after Present+Sync) ----
	geo := sb.Geometry()
	line, obj := readyMessages(geo, sc, bound, cfg.Spec)
	stdoutLine("%s", line)
	if readyFile != "" {
		if err := writeJSONFile(readyFile, obj); err != nil {
			notes.note("ready-file %q: %v", readyFile, err)
		}
	}

	// Facts an agent cannot get any other way BEFORE the API answers (the
	// first Peek could not report a map_state if the server died first).
	notes.note("window mapped: map_state=%s depth=%d bpp=%d root_size=%dx%d client=%d,%d",
		geo.MapState, geo.Depth, geo.BPP, geo.RootSize.W, geo.RootSize.H, geo.Client.X, geo.Client.Y)
	if f.Window.AlwaysOnTop {
		notes.note("always-on-top requested; honoured=%v (checks.alwaysOnTopUnsupported says when the server ignores it)", win.AlwaysOnTopHonoured())
	}

	// ---- 8. owner loop + Pump ----
	runErrCh := make(chan error, 1)
	go func() { runErrCh <- sb.Run(runCtx) }()
	pumpDone := make(chan error, 1)
	go func() {
		// The Pump only WaitForEvents (row 17); its terminal error goes to
		// PresenterStopped so the owner loop returns it (FM24).
		err := win.Pump(runCtx, sb.Raw())
		pumpDone <- err
		if err != nil && !errors.Is(err, context.Canceled) && runCtx.Err() == nil {
			select {
			case sb.PresenterStopped() <- err:
			default:
			}
		}
	}()

	ownerErr := waitForOwner(runErrCh, srvErr, runCtx)

	// ---- teardown, row 28's order: Shutdown → flush → Close ----
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutCancel()
	_ = httpSrv.Shutdown(shutCtx) // closes the listener; pending handlers finish
	// Close BEFORE joining the Pump: a Pump parked in WaitForEvent on an
	// IDLE connection is only released by the connection closing (xgb has
	// no poll-with-timeout; documented in xwindow/pump.go). The owner has
	// ALREADY returned here, so closing is the ordered thing to do, not a
	// race (sandbox.Run's contract: never Close while Run may still touch
	// the presenter).
	if cerr := win.Close(); cerr != nil && ownerErr == nil {
		notes.note("window close: %v", cerr)
	}
	<-pumpDone // the Close above (or ctx death) releases the parked Pump
	if ownerErr == nil || errors.Is(ownerErr, context.Canceled) {
		// orderly: the sandbox flushed per line; a stopped fixture must not
		// keep advertising itself (row 33 refuses a stale ready-file).
		if readyFile != "" {
			_ = os.Remove(readyFile)
		}
		return nil
	}
	// FM24: exactly ONE NOTE about the dead server, then the error surfaces
	// to main (non-zero exit). No spin: Pump returned once, Run returned on
	// it, nothing retries.
	sb.Note("server gone: %v — exiting non-zero (FM24)", ownerErr)
	if readyFile != "" {
		_ = os.Remove(readyFile)
	}
	return ownerErr
}

// waitForOwner blocks until the owner loop (or the HTTP server) returns; on
// ctx cancellation it keeps waiting for the loop's orderly return (the loop
// observes ctx in its select and answers every queued op, §3's deadlock
// analysis) with a bound, after which it gives up and reports the ctx error.
func waitForOwner(runErrCh <-chan error, srvErr <-chan error, runCtx context.Context) error {
	select {
	case err := <-runErrCh:
		return err
	case err := <-srvErr:
		// The listener died (fd closed, bind lost): the api is unreachable,
		// which is as terminal for a fixture driven over HTTP as a dead Pump.
		// Cancel so the owner exits through its orderly path.
		if err == nil {
			err = errors.New("http server stopped unexpectedly")
		}
		return err
	case <-runCtx.Done():
		select {
		case err := <-runErrCh:
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		case <-time.After(3 * time.Second):
			return fmt.Errorf("sandbox owner did not return within 3s of cancellation: %w", runCtx.Err())
		}
	}
}

func gestureCfg(l spec.Limits) board.GestureCfg {
	g := board.DefaultGestureCfg()
	if l.MaxTrailPoints > 0 {
		g.MaxTrail = l.MaxTrailPoints
	}
	return g
}

func removeWinID(ids []uint32, self uint32) []uint32 {
	out := ids[:0]
	for _, id := range ids {
		if id != self {
			out = append(out, id)
		}
	}
	return out
}

// ------------------------------------------------------------------ READY

// readyMessages builds §4.4's READY line and the -ready-file object (THE
// SAME facts, one builder so the two can never disagree). img_* keys follow
// dummytarget's single-image convention and describe the FIRST pin (the
// plan's sample: plate_frame at 0,40 size 372x767).
func readyMessages(geo board.Geometry, sc *scene, httpAddr, specPath string) (string, map[string]any) {
	geom := fmt.Sprintf("%dx%d", sc.board.W, sc.board.H)
	client := fmt.Sprintf("%d,%d", geo.Client.X, geo.Client.Y)
	if geo.Client.W > 0 {
		geom = fmt.Sprintf("%dx%d+%d+%d", geo.Client.W, geo.Client.H, geo.Client.X, geo.Client.Y)
	}
	rootSize := "0x0"
	if geo.RootSize.W > 0 {
		rootSize = fmt.Sprintf("%dx%d", geo.RootSize.W, geo.RootSize.H)
	}
	winID := geo.WinID
	if winID == "" {
		winID = "?"
	}
	specName := specBaseName(specPath)
	var b strings.Builder
	fmt.Fprintf(&b, "READY win=%s http=%s geom=%s client=%s root_size=%s capture_w=%d spec=%s pins=%d",
		winID, httpAddr, geom, client, rootSize, sc.captureW, specName, len(sc.board.Pins))
	obj := map[string]any{
		"ready":     true,
		"win":       winID,
		"http":      httpAddr,
		"geom":      []int{geo.Client.X, geo.Client.Y, geo.Client.W, geo.Client.H},
		"client":    []int{geo.Client.X, geo.Client.Y},
		"root_size": []int{geo.RootSize.W, geo.RootSize.H},
		"capture_w": sc.captureW,
		"spec":      specName,
		"pins":      len(sc.board.Pins),
		"map_state": geo.MapState,
		"depth":     geo.Depth,
		"bpp":       geo.BPP,
	}
	if len(sc.board.Pins) > 0 {
		p := sc.board.Pins[0]
		at := fmt.Sprintf("%d,%d", p.At.X, p.At.Y)
		size := fmt.Sprintf("%dx%d", p.RenderW, p.RenderH)
		cr := p.ClientRect()
		center := cr.Center() // client px, board's own Centre rule
		rootCenter := fmt.Sprintf("%d,%d", center.X+geo.Client.X, center.Y+geo.Client.Y)
		fmt.Fprintf(&b, " img_at=%s img_size=%s img_center_root=%s", at, size, rootCenter)
		obj["img_at"] = []int{p.At.X, p.At.Y}
		obj["img_size"] = []int{p.RenderW, p.RenderH}
		obj["img_center_root"] = []int{center.X + geo.Client.X, center.Y + geo.Client.Y}
	}
	return b.String(), obj
}

// specBaseName is the spec NAME for READY (the plan sample prints
// "shopee_plate.yaml", not the autobox:// URL or an absolute path).
func specBaseName(p string) string { return filepath.Base(strings.TrimPrefix(p, "autobox://")) }

func writeJSONFile(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// ------------------------------------------------------------------ -check

// CheckScene resolves the whole scene headless (spec, limits, image
// resolution + ProbeAndDecode, board build, a full composite render into an
// in-memory buffer) and returns the ledger against a synthetic geometry
// from the spec. It opens NO X connection (row 27/29 gate). The returned
// error is a RESOLUTION failure (bad spec, missing asset — FM32); a
// resolved scene always returns a ledger, possibly empty.
func CheckScene(cfg Config) ([]checks.Check, error) {
	sc, err := buildScene(cfg)
	if err != nil {
		return nil, err
	}
	// Synthetic geometry: the window at its declared rect, assumed viewable
	// on the nominal root (xvfb.sh's 1280x800). map_state/depth are what a
	// healthy boot reports; anything else is the LIVE ledger's job.
	geo := board.Geometry{
		WinID:    "0x0",
		Client:   board.Rect{X: sc.file.Window.X, Y: sc.file.Window.Y, W: sc.file.Window.Width, H: sc.file.Window.Height},
		RootSize: nominalRootSize,
		CaptureW: sc.captureW,
		MapState: "viewable",
		Depth:    24,
		BPP:      32,
	}
	// Render the FULL content into memory: the same call path the owner
	// paints by, so -check proves the scene renders, not just parses.
	dst := image.NewRGBA(image.Rect(0, 0, sc.board.W, sc.board.H))
	if err := composite.Render(dst, sc.board, composite.Options{Algorithm: sc.resample}); err != nil {
		return nil, fmt.Errorf("autobox: render check: %w", err)
	}
	ledger := checks.RunView(checks.ViewInput{
		V:                 sc.board.ViewAt(geo),
		AlphaPins:         sc.alphaPins,
		Helper:            sc.file.Window.Helper,
		AlwaysOnTopWanted: sc.file.Window.AlwaysOnTop,
		// Dups/Obscured/Focus: no X here — those checks answer from the
		// live ledger; a headless scene has no rival windows to name.
	})
	return ledger, nil
}

// LedgerHasError reports whether any entry is error-level (-check's exit
// rule, row 29: exit 0 for the clean spec, non-zero when an error fires).
func LedgerHasError(cs []checks.Check) bool {
	for _, c := range cs {
		if c.Level == checks.LevelError {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------ print-config

// printConfigJSON renders the resolved Config deterministically: a map
// (encoding/json sorts map keys), no timestamps, no pid, no absolute paths
// derived from the environment — two invocations are byte-identical
// (S14 gate).
func printConfigJSON(cfg Config) ([]byte, error) {
	doc := map[string]any{
		"version":          Version,
		"display":          cfg.Display,
		"spec":             cfg.Spec,
		"http":             cfg.HTTPAddr,
		"imagesRoot":       cfg.ImagesRoot,
		"uploadDir":        cfg.UploadDir, // "" => per-pid temp dir, lazily (D12); never a pid here
		"report":           cfg.ReportFile,
		"eventsLog":        cfg.EventsLog,
		"readyFile":        cfg.ReadyFile,
		"captureScope":     cfg.CaptureScope,
		"captureWidth":     cfg.CaptureW,
		"overlay":          cfg.Overlay,
		"grid":             cfg.Grid,
		"resample":         cfg.Resample,
		"name":             cfg.Name,
		"class":            cfg.Class,
		"x":                nullableInt(cfg.X, cfg.setX),
		"y":                nullableInt(cfg.Y, cfg.setY),
		"width":            cfg.Width,
		"height":           cfg.Height,
		"bg":               cfg.BG,
		"helper":           cfg.Helper,
		"overrideRedirect": cfg.OverrideRedirect,
		"alwaysOnTop":      cfg.AlwaysOnTop,
		"manualDrag":       cfg.ManualDrag,
		"maxPins":          cfg.MaxPins,
		"maxEvents":        cfg.MaxEvents,
		"allowRealDisplay": cfg.AllowRealDisplay,
		"presenter":        cfg.Presenter,
		"limits":           limitsDoc(cfg.Limits.WithDefaults()),
		"effective": map[string]any{
			"display":        effectiveDisplay(cfg),
			"displayRefused": displayRefused(cfg),
		},
	}
	return json.MarshalIndent(doc, "", "  ")
}

func nullableInt(v int, set bool) any {
	if !set {
		return nil // "from the spec"
	}
	return v
}

// limitsDoc flattens the resolved Limits into a map so encoding/json sorts
// the keys ("keys sorted" in the S14 determinism gate, all the way down).
func limitsDoc(l spec.Limits) map[string]any {
	return map[string]any{
		"maxPins":             l.MaxPins,
		"maxZonesPerPin":      l.MaxZonesPerPin,
		"maxImages":           l.MaxImages,
		"maxImagePixels":      l.MaxImagePixels,
		"maxImageDim":         l.MaxImageDim,
		"maxImageBytes":       l.MaxImageBytes,
		"maxEvents":           l.MaxEvents,
		"maxTrailPoints":      l.MaxTrailPoints,
		"maxRequestBodyBytes": l.MaxRequestBodyBytes,
		"maxIDLen":            l.MaxIDLen,
	}
}

func effectiveDisplay(cfg Config) string {
	if cfg.Display != "" {
		return cfg.Display
	}
	return getenvDisplay()
}

// displayRefused reports whether Validate would refuse the effective
// display (so -print-config shows the guard's answer without running it).
func displayRefused(cfg Config) bool {
	d := effectiveDisplay(cfg)
	if d == "" || cfg.AllowRealDisplay {
		return false
	}
	n, ok := displayScreen(d)
	return ok && n == 0
}

// specBaseName above is READY's spec= key; the config doc agrees by showing
// the raw -spec value verbatim.
