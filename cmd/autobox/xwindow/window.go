// Package xwindow is autobox's X11 layer: the window, the chunked PutImage
// presenter, the GetImage readback, the event Pump, the keymap decoder, the
// best-effort root watch and the InputOnly helper twin (blueprint rows
// 14-18). It is the only package in autobox that talks to X.
//
// Boundary rules this package lives under (ARCHITECTURE_PLAN §1):
//
//   - The owner goroutine (sandbox, row 19) is the ONLY caller of X requests.
//     Every exported method that issues a request (Present, Sync, Readback,
//     LiveGeometry, Pointer, Focus, WatchRoot, CreateHelper, SetAlwaysOnTop,
//     Close) is owner-only. Pump is the single exception in the other
//     direction: it runs on its own goroutine and calls ONLY
//     Conn.WaitForEvent/PollForEvent — never a request.
//   - No XTEST, no key grabs, no pointer warps in this package. The only
//     XTEST code in autobox lives in _test.go files (plan §1, AGENTS.md).
//   - board.Geometry (board/geometry.go) is the one and only Geometry
//     definition; this package returns it from LiveGeometry and never
//     redefines it (plan row 3's note).
package xwindow

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgbutil"
)

// EventMask is the EXACT selection of §4.5. Two rules are encoded here and
// must not be relaxed:
//
//   - PointerMotionHintMask is deliberately absent: with it the server may
//     collapse a motion sequence into one hint event, silently destroying the
//     drag trail (a dummytarget-era incident: its mask selected no motion at
//     all, so every drag degraded to a click).
//   - StructureNotifyMask is present so Expose/Map/Configure reach the owner
//     (step S8); Enter/Leave are selected for pointer-context, not used yet.
const EventMask = uint32(xproto.EventMaskButtonPress |
	xproto.EventMaskButtonRelease |
	xproto.EventMaskPointerMotion |
	xproto.EventMaskEnterWindow |
	xproto.EventMaskLeaveWindow |
	xproto.EventMaskKeyPress |
	xproto.EventMaskKeyRelease |
	xproto.EventMaskExposure |
	xproto.EventMaskStructureNotify)

// ErrRootNotSelectable is returned by WatchRoot when the root window refuses
// our event selection (another client selecting SubstructureRedirect, or a
// security policy, answers BadAccess). This is a NOTE-worthy condition, never
// fatal: the board still works, we just lose "the click missed" reporting
// (port of .scratch/xvfb-lab/dummytarget/main.go:228-232).
var ErrRootNotSelectable = errors.New("xwindow: root window is not selectable for button/motion events")

// ErrAlwaysOnTopUnsupported is returned by SetAlwaysOnTop when the server (or
// a WM) did not move our window to the top of the stack after
// ConfigureWindow(StackMode=Above). checks.alwaysOnTopUnsupported (row 22)
// translates it; it is a warning, not a failure.
var ErrAlwaysOnTopUnsupported = errors.New("xwindow: ConfigureWindow(StackMode=Above) was not honoured by the server")

// Config is the window-creation configuration (blueprint row 14).
type Config struct {
	Display, Name, Class string
	W, H, X, Y           int
	BGHex                string
	OverrideRedirect     bool
	Helper               bool // create the InputOnly WM_CLASS twin (row 18)
	AlwaysOnTop          bool // ConfigureWindow StackMode=Above after map
	// MotionHint MUST be false; New refuses it (plan §4.5: PointerMotionHint
	// destroys the drag trail). The field exists so the CLI can carry the
	// flag and the refusal is explicit instead of silent.
	MotionHint bool
}

// Window is one autobox client window plus everything the presenter needs:
// the connection, the xgbutil handle (for ewmh reads), the PutImage GC, the
// optional helper twin, and the keymap loaded at startup. Owner-only for all
// request-issuing methods (see package doc).
type Window struct {
	conn   *xgb.Conn
	xu     *xgbutil.XUtil
	win    xproto.Window
	gc     xproto.Gcontext
	helper xproto.Window // 0 unless Config.Helper
	root   xproto.Window
	w, h   int
	depth  byte
	bpp    int
	km     *KeyMap
	cfg    Config

	mu     sync.Mutex  // guards pre and closed
	pre    []xgb.Event // events received before Pump started (MapNotify wait)
	closed bool        // Close is idempotent
	onTop  bool        // SetAlwaysOnTop succeeded
}

// mapTimeout bounds the MapNotify wait in New. Xvfb answers in milliseconds;
// the timeout exists for a wedged server, not for slowness.
const mapTimeout = 5 * time.Second

// New connects, creates the window with the exact §4.5 event mask, sets the
// ICCCM/EWMH identity properties, optionally creates the helper twin, maps
// the window, waits for MapNotify (with timeout), optionally restacks above,
// and loads the keymap.
//
// Refusals (FM30): a server whose (depth,bpp) pair is outside {(24,32),
// (32,32)} and a MSB-byte-order server. Both would silently corrupt the
// PutImage/GetImage byte layout, which is the whole point of the fixture.
func New(cfg Config) (*Window, error) {
	if cfg.MotionHint {
		return nil, fmt.Errorf("xwindow: Config.MotionHint must be false: PointerMotionHintMask lets the server collapse a motion sequence into one hint event and silently destroys the drag trail (plan §4.5)")
	}
	if cfg.W <= 0 || cfg.H <= 0 {
		return nil, fmt.Errorf("xwindow: W and H must be > 0, got %dx%d", cfg.W, cfg.H)
	}
	if cfg.Name == "" {
		cfg.Name = "autobox"
	}
	if cfg.Class == "" {
		cfg.Class = "Autobox"
	}
	disp := cfg.Display
	if disp == "" {
		disp = os.Getenv("DISPLAY")
	}
	if disp == "" {
		return nil, errors.New("xwindow: no display (Config.Display empty and $DISPLAY unset)")
	}

	c, err := connectWithRetry(disp)
	if err != nil {
		return nil, fmt.Errorf("xwindow: connect to %q: %w", disp, err)
	}
	// Every failure after this point must hand the connection back: the
	// caller receives an error and no Window to Close().
	established := false
	defer func() {
		if !established {
			c.Close()
		}
	}()
	if err := checkConn(c, disp); err != nil {
		return nil, err
	}

	setup := xproto.Setup(c)
	screen := setup.DefaultScreen(c)
	depth := screen.RootDepth
	bpp := 0
	for _, f := range setup.PixmapFormats {
		if f.Depth == depth {
			bpp = int(f.BitsPerPixel)
		}
	}
	if !supportedDepthBPP(depth, bpp) {
		return nil, fmt.Errorf("xwindow: display %q root depth/bpp (%d,%d) unsupported; accepted pairs: (24,32), (32,32) (FM30 — any other pair breaks the BGRA PutImage/GetImage byte layout)", disp, depth, bpp)
	}

	bg, err := parseBGHex(cfg.BGHex)
	if err != nil {
		return nil, err
	}

	w := &Window{conn: c, w: cfg.W, h: cfg.H, depth: depth, bpp: bpp, cfg: cfg, root: screen.Root}
	w.xu, err = xgbutil.NewConnXgb(c)
	if err != nil {
		return nil, fmt.Errorf("xwindow: xgbutil: %w", err)
	}

	if w.win, err = xproto.NewWindowId(c); err != nil {
		return nil, fmt.Errorf("xwindow: alloc window id: %w", err)
	}

	// CreateWindow value list: the X protocol requires the values ordered by
	// INCREASING mask-bit index — CwBackPixmap(1) < CwBackPixel(2) <
	// CwBorderPixel(8) < [CwOverrideRedirect(512)] < CwEventMask(2048).
	// Wrong order silently installs the mask as another attribute
	// (.scratch/xvfb-lab/README.md finding 6).
	//
	// CwBackPixmap = XCB_BACK_PIXMAP_NONE (0): with BackPixmap ParentRelative
	// or a defined tile, X clears the exposed area with the parent's content
	// underneath us; None means "no automatic background fill", so the
	// client area between our Paints keeps EXACTLY the bytes we wrote (FM5
	// guard, plan row 14; composite, not X, owns the pixels).
	mask := uint32(xproto.CwBackPixmap | xproto.CwBackPixel | xproto.CwBorderPixel | xproto.CwEventMask)
	vals := []uint32{xproto.BackPixmapNone, bg, 0x000000}
	if cfg.OverrideRedirect {
		mask |= xproto.CwOverrideRedirect
		vals = append(vals, 1) // bit index 512: after BorderPixel(8), before EventMask(2048)
	}
	vals = append(vals, EventMask) // bit index 2048: last
	if err := xproto.CreateWindowChecked(c, depth, w.win, screen.Root,
		int16(cfg.X), int16(cfg.Y), uint16(cfg.W), uint16(cfg.H), 0,
		xproto.WindowClassInputOutput, screen.RootVisual, mask, vals).Check(); err != nil {
		return nil, fmt.Errorf("xwindow: CreateWindow: %w", err)
	}

	if w.gc, err = xproto.NewGcontextId(c); err != nil {
		return nil, fmt.Errorf("xwindow: alloc gc id: %w", err)
	}
	if err := xproto.CreateGCChecked(c, w.gc, xproto.Drawable(w.win), 0, nil).Check(); err != nil {
		return nil, fmt.Errorf("xwindow: CreateGC: %w", err)
	}

	if err := w.setIdentity(); err != nil {
		return nil, err
	}

	if cfg.Helper {
		if err := w.CreateHelper(); err != nil {
			return nil, err
		}
	}

	if err := xproto.MapWindowChecked(c, w.win).Check(); err != nil {
		return nil, fmt.Errorf("xwindow: MapWindow: %w", err)
	}
	if err := w.waitMapNotify(); err != nil {
		return nil, err
	}

	if cfg.AlwaysOnTop {
		// Best effort: a failure here is reported through AlwaysOnTopHonoured
		// / checks.alwaysOnTopUnsupported, not by refusing to start.
		_ = w.SetAlwaysOnTop()
	}

	if w.km, err = LoadKeyMap(c); err != nil {
		return nil, fmt.Errorf("xwindow: keymap: %w", err)
	}
	established = true
	return w, nil
}

// connectWithRetry dials the display. Xvfb answers a rapid close-then-reopen
// burst (a test suite of create/destroy cycles is exactly that) by resetting
// the handshake sometimes — measured: ~1 in 16 immediate reconnects gets
// "connection reset by peer" while its accept loop is mid-cleanup. A short
// bounded retry turns that fixture-level flake into a non-event; it is NOT a
// general reconnect policy (the shipped binary connects once at startup).
func connectWithRetry(disp string) (*xgb.Conn, error) {
	var last error
	for attempt := 0; attempt < 8; attempt++ {
		c, err := xgb.NewConnDisplay(disp)
		if err == nil {
			return c, nil
		}
		last = err
		time.Sleep(time.Duration(25*(1<<attempt)) * time.Millisecond)
	}
	return nil, last
}

// checkConn enforces the two server-layout preconditions (FM30): LSB byte
// order first (a MSB server would also mis-read every other field, so it is
// checked before anything is parsed), depth/bpp by the caller.
func checkConn(c *xgb.Conn, disp string) error {
	setup := xproto.Setup(c)
	if setup == nil {
		return fmt.Errorf("xwindow: display %q: no setup info", disp)
	}
	// NOTE: xgb v1.3.0 spells the constant xproto.ImageOrderLSBFirst (there
	// is no xproto.OrderLSB); the setup field is ImageByteOrder.
	if setup.ImageByteOrder != xproto.ImageOrderLSBFirst {
		return fmt.Errorf("xwindow: display %q is a MSB-byte-order server (ImageByteOrder=%d); only LSB is supported because the BGRA PutImage/GetImage layout assumes it", disp, setup.ImageByteOrder)
	}
	return nil
}

func supportedDepthBPP(depth byte, bpp int) bool {
	return (depth == 24 || depth == 32) && bpp == 32
}

// setIdentity writes WM_NAME, WM_CLASS (instance=Name, class=Class),
// _NET_WM_PID and WM_CLIENT_MACHINE — the properties the engine's window
// enumeration (pkg/display/x11.go, pkg/automation/windows.go) and our own
// DuplicateClassWins rely on.
func (w *Window) setIdentity() error {
	c := w.conn
	name := []byte(w.cfg.Name)
	if err := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w.win, xproto.AtomWmName,
		xproto.AtomString, 8, uint32(len(name)), name).Check(); err != nil {
		return fmt.Errorf("xwindow: WM_NAME: %w", err)
	}
	classData := append(append([]byte(w.cfg.Name), 0), append([]byte(w.cfg.Class), 0)...)
	if err := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w.win, xproto.AtomWmClass,
		xproto.AtomString, 8, uint32(len(classData)), classData).Check(); err != nil {
		return fmt.Errorf("xwindow: WM_CLASS: %w", err)
	}
	netPid, err := w.internAtom("_NET_WM_PID")
	if err != nil {
		return err
	}
	pid := uint32(os.Getpid())
	pidBytes := []byte{byte(pid), byte(pid >> 8), byte(pid >> 16), byte(pid >> 24)}
	if err := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w.win, netPid,
		xproto.AtomCardinal, 32, 1, pidBytes).Check(); err != nil {
		return fmt.Errorf("xwindow: _NET_WM_PID: %w", err)
	}
	host, herr := os.Hostname()
	if herr == nil && host != "" {
		hb := []byte(host)
		if err := xproto.ChangePropertyChecked(c, xproto.PropModeReplace, w.win, xproto.AtomWmClientMachine,
			xproto.AtomString, 8, uint32(len(hb)), hb).Check(); err != nil {
			return fmt.Errorf("xwindow: WM_CLIENT_MACHINE: %w", err)
		}
	}
	return nil
}

// internAtom resolves an atom name (owner goroutine only — it is a request).
func (w *Window) internAtom(name string) (xproto.Atom, error) {
	r, err := xproto.InternAtom(w.conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0, fmt.Errorf("xwindow: InternAtom %q: %w", name, err)
	}
	return r.Atom, nil
}

// waitMapNotify blocks until our MapNotify arrives (max mapTimeout). Events
// received during the wait are kept in w.pre and replayed by Pump, so nothing
// is lost between New and Pump.
//
// It polls with PollForEvent (no requests) and, when the queue reads empty,
// distinguishes "no event yet" from "server gone" with one cheap round-trip
// (GetGeometry of our own window): PollForEvent returns (nil,nil) for BOTH
// cases, so without the probe a dead server would burn the full timeout.
// The probe is rate-limited to every 50 iterations (~50 ms).
func (w *Window) waitMapNotify() error {
	deadline := time.Now().Add(mapTimeout)
	idle := 0
	for {
		ev, xerr := w.conn.PollForEvent()
		switch {
		case ev != nil:
			w.pre = append(w.pre, ev)
			if mn, ok := ev.(xproto.MapNotifyEvent); ok && xproto.Window(mn.Window) == w.win {
				return nil
			}
		case xerr != nil:
			// async X error before we mapped; surface it via the next checked
			// call or simply keep waiting — not fatal here.
		default:
			idle++
			if idle%50 == 1 {
				if _, err := xproto.GetGeometry(w.conn, xproto.Drawable(w.win)).Reply(); err != nil {
					return fmt.Errorf("xwindow: X server vanished while waiting for MapNotify: %w", err)
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("xwindow: timed out after %v waiting for MapNotify of window 0x%x", mapTimeout, uint32(w.win))
		}
		time.Sleep(time.Millisecond)
	}
}

// parseBGHex accepts "#RRGGBB" or "RRGGBB" and returns the TRUECOLOR pixel
// value (R<<16|G<<8|B) used as CwBackPixel and by the composite layer.
func parseBGHex(s string) (uint32, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if s == "" {
		s = "000000"
	}
	if len(s) != 6 {
		return 0, fmt.Errorf("xwindow: BGHex %q is not RRGGBB", s)
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("xwindow: BGHex %q: %w", s, err)
	}
	return uint32(v), nil
}

// ID returns the window id.
func (w *Window) ID() uint32 { return uint32(w.win) }

// Root returns the root window id this connection sees.
func (w *Window) Root() uint32 { return uint32(w.root) }

// Size returns the size the window was created with. LiveGeometry re-reads
// the real geometry; this is the cheap local value.
func (w *Window) Size() (int, int) { return w.w, w.h }

// ClientOrigin returns the top-left of the CLIENT area in root coordinates,
// always via TranslateCoordinates(win→root) — never from the requested X,Y
// and never from ConfigureNotify coordinates, which are parent-relative
// under a reparenting WM (FM11; precedent pkg/automation/window_ops.go:97).
//
// NOTE (deviation from the row-14 sketch `(int,int)`): it returns an error
// too, because the translation can genuinely fail (server gone, window
// destroyed) and swallowing that here would make LiveGeometry lie.
func (w *Window) ClientOrigin() (int, int, error) {
	r, err := xproto.TranslateCoordinates(w.conn, w.win, w.root, 0, 0).Reply()
	if err != nil {
		return 0, 0, fmt.Errorf("xwindow: TranslateCoordinates(0x%x→root): %w", uint32(w.win), err)
	}
	return int(r.DstX), int(r.DstY), nil
}

// SetAlwaysOnTop restacks our window Above (ConfigureWindow StackMode=Above)
// and then VERIFIES the restack took effect by reading the root stacking order
// back: without a WM it always works; with a WM that ignores it, the failure
// is reported as ErrAlwaysOnTopUnsupported so checks.alwaysOnTopUnsupported
// (row 22) can name it instead of the board silently sitting under a panel.
func (w *Window) SetAlwaysOnTop() error {
	if err := xproto.ConfigureWindowChecked(w.conn, w.win, xproto.ConfigWindowStackMode,
		[]uint32{uint32(xproto.StackModeAbove)}).Check(); err != nil {
		return fmt.Errorf("xwindow: ConfigureWindow(Above): %w", err)
	}
	top, err := w.isTopmost()
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.onTop = top
	w.mu.Unlock()
	if !top {
		return ErrAlwaysOnTopUnsupported
	}
	return nil
}

// AlwaysOnTopHonoured reports whether the last SetAlwaysOnTop (or
// Config.AlwaysOnTop) actually moved the window to the top of the stack.
func (w *Window) AlwaysOnTopHonoured() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.onTop
}

// isTopmost reports whether our top-level (frame) window is the last mapped,
// InputOutput child of the root. A transient override-redirect popup of OURS
// (none yet) would be skipped by the same test.
func (w *Window) isTopmost() (bool, error) {
	anc, err := w.topLevelAncestor()
	if err != nil {
		return false, err
	}
	tree, err := xproto.QueryTree(w.conn, w.root).Reply()
	if err != nil {
		return false, fmt.Errorf("xwindow: QueryTree(root): %w", err)
	}
	last := xproto.Window(0)
	for _, ch := range tree.Children { // Children is bottom-to-top
		a, err := xproto.GetWindowAttributes(w.conn, ch).Reply()
		if err != nil || a.MapState != xproto.MapStateViewable || a.Class != xproto.WindowClassInputOutput {
			continue
		}
		last = ch
	}
	return last == anc, nil
}

// Sync is the write barrier the whole protocol depends on (row 14 note for
// row 19): one round-trip (GetGeometry of our own window). X protocol order
// means every request this connection issued BEFORE the GetGeometry — every
// PutImage chunk — was fully processed when the reply arrives, so "Present +
// Sync returned" really means "the pixels are in".
func (w *Window) Sync() error {
	if _, err := xproto.GetGeometry(w.conn, xproto.Drawable(w.win)).Reply(); err != nil {
		return fmt.Errorf("xwindow: Sync: %w", err)
	}
	return nil
}

// Close destroys the window (and the helper twin) and gracefully closes the
// connection. Idempotent: a second call is a no-op. Closing the connection is
// what unblocks a Pump parked in WaitForEvent during orderly shutdown (see
// Pump's doc): Conn.Close makes WaitForEvent return (nil,nil) exactly once.
func (w *Window) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()

	var verr error
	if w.helper != 0 {
		if err := xproto.DestroyWindowChecked(w.conn, w.helper).Check(); err != nil {
			verr = err // window may already be gone; report, still close
		}
	}
	if err := xproto.DestroyWindowChecked(w.conn, w.win).Check(); err != nil && verr == nil {
		verr = err
	}
	// Graceful quit: flushes pending requests, then WaitForEvent returns
	// (nil,nil). (xgb v1.3.0 has no Conn.CheckAndResetOnError; the Checked
	// calls above + Conn.Close are that API's equivalent here.)
	w.conn.Close()
	return verr
}
