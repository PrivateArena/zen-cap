package xwindow

import (
	"fmt"
	"image"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgbutil/ewmh"

	"autobox/board"
)

// Readback returns the window's actual pixels for r (client coordinates) as
// a dense *image.RGBA with bounds (0,0,dx,dy) — the bytes the SERVER holds,
// which is what the paint gate compares against the composited bytes.
//
// GetImage(ZPixmap, plane mask ~0) on a 24-bit truecolor server returns
// 4 bytes per pixel in B,G,R,<unused> order on an LSB server (New refuses MSB
// servers, FM30). The 4th byte has no meaning in the framebuffer, so this
// package NORMALISES it to 0xff: "byte-identical" then means the RGB triples
// round-tripped exactly, which is the real claim (documented deviation from
// a literal whole-buffer memcmp of an alpha the server never stored).
//
// left_pad: the X protocol's GetImage reply carries a left_pad byte, but xgb
// v1.3.0's GetImageReply does not expose it (its reply struct only has Depth,
// Visual and Data — the pad/bpp/aux fields are skipped as padding). With
// 32-bit pixels left_pad is 0 by construction (padding is counted in bits
// below the pixel size); the length assertion below is the enforceable guard
// and it names the ACTUAL byte count on mismatch (FM30's silent-skew case).
func (w *Window) Readback(r image.Rectangle) (*image.RGBA, error) {
	window := image.Rect(0, 0, w.w, w.h)
	rr := r.Intersect(window)
	if rr.Empty() {
		return nil, fmt.Errorf("xwindow: Readback: rect %v does not intersect the window %v", r, window)
	}
	// We request EXACTLY the clipped rect (not the whole window), so the
	// length assertion is against 4*area of what we asked for.
	reply, err := xproto.GetImage(w.conn, xproto.ImageFormatZPixmap,
		xproto.Drawable(w.win),
		int16(rr.Min.X), int16(rr.Min.Y), uint16(rr.Dx()), uint16(rr.Dy()),
		0xffffffff).Reply()
	if err != nil {
		return nil, fmt.Errorf("xwindow: GetImage(%v): %w", rr, err)
	}
	want := 4 * rr.Dx() * rr.Dy()
	if len(reply.Data) != want {
		return nil, fmt.Errorf("xwindow: GetImage(%v): reply has %d bytes, want %d (4*%d*%d): depth/left_pad assumption broken (accepted depth,bpp pairs: (24,32),(32,32))",
			rr, len(reply.Data), want, rr.Dx(), rr.Dy())
	}
	out := image.NewRGBA(image.Rect(0, 0, rr.Dx(), rr.Dy()))
	for i := 0; i < want; i += 4 {
		out.Pix[i] = reply.Data[i+2]   // R
		out.Pix[i+1] = reply.Data[i+1] // G
		out.Pix[i+2] = reply.Data[i]   // B
		out.Pix[i+3] = 0xff            // normalised opaque (see doc)
	}
	return out, nil
}

// Pointer returns the pointer position in both coordinate spaces and whether
// it is over our client area.
//
// THE in_window BUG this replaces: the old answer was `SameScreen && Child !=
// 0`, but QueryPointer's CHILD names the inferior under the pointer *relative
// to* the queried window — measured on :99 with the pointer dead centre in a
// childless 300x200 window it answers child=0x0, so a board with no child
// windows reported in_window:false while the cursor sat on the artwork
// (README §8.1, TestLivePointerInWindow). Membership is therefore decided by
// CONTAINMENT of the pointer's root point in our client rect, computed from a
// fresh TranslateCoordinates; a non-zero Child (or Child == our own id) can
// only mean "inside", so it is kept as a cross-check, never as the authority.
func (w *Window) Pointer() (board.PointerState, error) {
	q, err := xproto.QueryPointer(w.conn, w.win).Reply()
	if err != nil {
		return board.PointerState{}, fmt.Errorf("xwindow: QueryPointer: %w", err)
	}
	st := board.PointerState{Root: image.Point{X: int(q.RootX), Y: int(q.RootY)}}
	if !q.SameScreen {
		// Pointer on another screen: neither the client point nor membership
		// mean anything, so both stay zero (0,0 would be a lie).
		return st, nil
	}
	// The CLIENT point is a TranslateCoordinates of the ROOT point (never the
	// raw event/reply coordinates, and never a cached origin: §3).
	tr, err := xproto.TranslateCoordinates(w.conn, w.root, w.win, int16(st.Root.X), int16(st.Root.Y)).Reply()
	if err != nil {
		return st, fmt.Errorf("xwindow: TranslateCoordinates(root→win) for the pointer: %w", err)
	}
	st.Client = image.Point{X: int(tr.DstX), Y: int(tr.DstY)}
	inside := st.Client.X >= 0 && st.Client.X < w.w && st.Client.Y >= 0 && st.Client.Y < w.h
	// Cross-check only: a Child naming our own window or any inferior can only
	// mean "inside". Measured, Xvfb answers 0x0 in BOTH cases, so this never
	// decides anything on this box — containment above is the authority.
	childSaysInside := q.Child != 0
	st.InWindow = inside || childSaysInside
	return st, nil
}

// Focus returns the current input-focus window id and the revert-to mode.
// Under a WM-less Xvfb the focus is PointerRoot, so the focus window is the
// window under the pointer — which is exactly why the tests warp the pointer
// before injecting keys (FM23).
func (w *Window) Focus() (uint32, byte, error) {
	f, err := xproto.GetInputFocus(w.conn).Reply()
	if err != nil {
		return 0, 0, fmt.Errorf("xwindow: GetInputFocus: %w", err)
	}
	return uint32(f.Focus), f.RevertTo, nil
}

// LiveGeometry reads every geometry fact FRESH (FM12: nothing cached from
// Setup(), the root size in particular follows a screen resize even when our
// window never gets a ConfigureNotify). Client origin is ALWAYS
// TranslateCoordinates(win→root), never ConfigureNotify x/y (FM11).
func (w *Window) LiveGeometry() (board.Geometry, error) {
	var g board.Geometry
	g.WinID = fmt.Sprintf("0x%x", uint32(w.win))

	geo, err := xproto.GetGeometry(w.conn, xproto.Drawable(w.win)).Reply()
	if err != nil {
		return g, fmt.Errorf("xwindow: LiveGeometry GetGeometry(win): %w", err)
	}
	cx, cy, err := w.ClientOrigin()
	if err != nil {
		return g, err
	}
	g.Client = board.Rect{X: cx, Y: cy, W: int(geo.Width), H: int(geo.Height)}

	attrs, err := xproto.GetWindowAttributes(w.conn, w.win).Reply()
	if err != nil {
		return g, fmt.Errorf("xwindow: LiveGeometry GetWindowAttributes: %w", err)
	}
	switch attrs.MapState {
	case xproto.MapStateViewable:
		g.MapState = "viewable"
	case xproto.MapStateUnmapped:
		g.MapState = "none" // §4.3: "viewable"|"unviewable"|"none"
	case xproto.MapStateUnviewable:
		g.MapState = "unviewable"
	default:
		g.MapState = fmt.Sprintf("unknown(%d)", attrs.MapState)
	}

	// LIVE root geometry — never Setup() (FM12; the plan's measured fact is
	// that a bare Xvfb is 1280x1024 while the lab pins 1280x800).
	rootGeo, err := xproto.GetGeometry(w.conn, xproto.Drawable(w.root)).Reply()
	if err != nil {
		return g, fmt.Errorf("xwindow: LiveGeometry GetGeometry(root): %w", err)
	}
	g.RootSize = board.Rect{W: int(rootGeo.Width), H: int(rootGeo.Height)}

	g.Depth = geo.Depth
	if bpp, ok := w.bppForDepth(geo.Depth); ok {
		g.BPP = bpp
	} else {
		// Fall back to the startup value rather than reporting 0; checks.
		// depthUnsupported reads the pair.
		g.BPP = byte(w.bpp)
	}

	g.Frame = w.frameRect(g.Client)

	fw, _, err := w.Focus()
	if err == nil {
		g.FocusWin = fw
		g.FocusOurs = fw == uint32(w.win)
	}

	// CaptureW is a decision of the sandbox/spec (the width the engine divides
	// by scale_ref, §4.1), NOT of X — this package cannot know it. The client
	// width is only the honest DEFAULT, and filling it here is correct ONLY
	// because the sandbox overwrites the field with Board.CaptureW on EVERY
	// geometry refresh (sandbox.setGeo: Prime, Do, Peek, Map/Configure).
	// Consumers must never treat this value as authoritative for a
	// screen-scoped board (capture.scope: screen declares a different width).
	g.CaptureW = g.Client.W

	// Obscured above the FULL client rect (row 22's obscuredAbove check
	// re-runs this per Peek with its own rect when needed).
	obs, err := w.ObscuredAbove(image.Rect(0, 0, g.Client.W, g.Client.H))
	if err != nil {
		return g, err
	}
	g.ObscuredAbove = obs
	return g, nil
}

// bppForDepth looks up the bits-per-pixel for a depth in the LIVE setup (only
// used to map the live depth; the accepted pairs were enforced in New).
func (w *Window) bppForDepth(depth byte) (byte, bool) {
	setup := xproto.Setup(w.conn)
	if setup == nil {
		return 0, false
	}
	for _, f := range setup.PixmapFormats {
		if f.Depth == depth {
			return f.BitsPerPixel, true
		}
	}
	return 0, false
}

// frameRect returns the decorated/frame rect (the DecorGeometry equivalent,
// row 16): _NET_FRAME_EXTENTS when a WM sets it; else, if we are reparented,
// the geometry of our direct ancestor under the root (the WM frame window);
// else the client rect itself (no WM ⇒ no decoration, degrade gracefully).
func (w *Window) frameRect(client board.Rect) board.Rect {
	if fr, ok := w.frameExtents(client); ok {
		return fr
	}
	anc, err := w.topLevelAncestor()
	if err != nil || anc == w.win {
		return client // not reparented: frame == client
	}
	orig, err := xproto.TranslateCoordinates(w.conn, anc, w.root, 0, 0).Reply()
	if err != nil {
		return client
	}
	geo, err := xproto.GetGeometry(w.conn, xproto.Drawable(anc)).Reply()
	if err != nil {
		return client
	}
	return board.Rect{X: int(orig.DstX), Y: int(orig.DstY), W: int(geo.Width), H: int(geo.Height)}
}

// frameExtents reads _NET_FRAME_EXTENTS (left,right,top,bottom CARDINALs,
// relative to the client, set by reparenting WMs) and grows the client rect.
func (w *Window) frameExtents(client board.Rect) (board.Rect, bool) {
	atom, err := w.internAtom("_NET_FRAME_EXTENTS")
	if err != nil {
		return board.Rect{}, false
	}
	p, err := xproto.GetProperty(w.conn, false, w.win, atom, xproto.GetPropertyTypeAny, 0, 4).Reply()
	if err != nil || p.Format != 32 || p.ValueLen != 4 {
		return board.Rect{}, false
	}
	v := make([]uint32, 4)
	for i := 0; i < 4; i++ {
		b := p.Value[i*4 : i*4+4]
		v[i] = uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
	}
	left, right, top, bottom := int(v[0]), int(v[1]), int(v[2]), int(v[3])
	return board.Rect{
		X: client.X - left, Y: client.Y - top,
		W: client.W + left + right, H: client.H + top + bottom,
	}, true
}

// topLevelAncestor walks up from our window to the direct child of the root
// (the WM frame for a managed window, our window itself when nothing
// reparented it). Bounded at 3 levels: a sane WM nests one (KWin sometimes
// two); a deeper chain means something pathological and we stop.
func (w *Window) topLevelAncestor() (xproto.Window, error) {
	cur := w.win
	for i := 0; i < 3; i++ {
		t, err := xproto.QueryTree(w.conn, cur).Reply()
		if err != nil {
			return 0, fmt.Errorf("xwindow: QueryTree(0x%x): %w", uint32(cur), err)
		}
		if t.Parent == w.root || t.Parent == 0 {
			return cur, nil
		}
		cur = t.Parent
	}
	return cur, nil
}

// ObscuredAbove lists the ids (as uint32) of windows stacked ABOVE ours that
// cover part of the client rect r (client coordinates) — FM9's "obscured but
// on-screen" case, from QueryTree(root).Children, which the protocol defines
// in bottom-to-top stacking order. InputOnly and non-viewable windows are
// excluded (they paint nothing). If we are reparented, the comparison is
// against our frame (the ancestor), which is what actually sits in the
// root's stacking order.
func (w *Window) ObscuredAbove(r image.Rectangle) ([]uint32, error) {
	if r.Empty() {
		return nil, nil
	}
	anc, err := w.topLevelAncestor()
	if err != nil {
		return nil, err
	}
	tree, err := xproto.QueryTree(w.conn, w.root).Reply()
	if err != nil {
		return nil, fmt.Errorf("xwindow: ObscuredAbove QueryTree(root): %w", err)
	}
	// Find our position in the bottom-to-top list; everything AFTER us can
	// paint over us. If we are not in the root's child list (unmapped,
	// reparented deeper than the walk), nothing can be asserted.
	idx := -1
	for i, ch := range tree.Children {
		if ch == anc {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, nil
	}
	cand := make([]xproto.Window, 0, len(tree.Children)-idx-1)
	for _, ch := range tree.Children[idx+1:] {
		if ch == w.win || ch == anc {
			continue // ourselves (and our own frame, if the walk overshot)
		}
		cand = append(cand, ch)
	}
	if len(cand) == 0 {
		return nil, nil
	}
	// Client rect -> root rect, translated by the ancestor's root origin (so a
	// reparented frame's offset is included — same rule as ClientOrigin).
	orig, err := xproto.TranslateCoordinates(w.conn, anc, w.root, 0, 0).Reply()
	if err != nil {
		return nil, fmt.Errorf("xwindow: ObscuredAbove TranslateCoordinates(anc): %w", err)
	}
	rootRect := r.Add(image.Point{X: int(orig.DstX), Y: int(orig.DstY)})

	var out []uint32
	for _, ch := range cand {
		a, err := xproto.GetWindowAttributes(w.conn, ch).Reply()
		if err != nil {
			continue // destroyed mid-scan: not obscuring anything now
		}
		if a.MapState != xproto.MapStateViewable || a.Class != xproto.WindowClassInputOutput {
			continue
		}
		g, err := xproto.GetGeometry(w.conn, xproto.Drawable(ch)).Reply()
		if err != nil || g.Width == 0 || g.Height == 0 {
			continue
		}
		// Geometry x,y are PARENT-relative; every candidate here is a direct
		// root child, so they are already root coordinates.
		cr := image.Rect(int(g.X), int(g.Y), int(g.X)+int(g.Width), int(g.Y)+int(g.Height))
		if !cr.Intersect(rootRect).Empty() {
			out = append(out, uint32(ch))
		}
	}
	return out, nil
}

// DuplicateClassWins returns every usable window on this screen whose WM_CLASS
// equals our class (FM13: a stale second board steals the engine's selector;
// FM14's InputOnly twin is filtered out like pkg/display/x11.go:157-196).
// EWMH first (_NET_CLIENT_LIST via ewmh.ClientListGet), with a bounded
// TWO-LEVEL QueryTree fallback (root children + their children, because a
// reparenting WM puts WM_CLASS on the wrapper — the decoy case).
func (w *Window) DuplicateClassWins() ([]uint32, error) {
	var out []uint32
	add := func(win xproto.Window) {
		u32 := uint32(win)
		for _, id := range out {
			if id == u32 {
				return
			}
		}
		if w.usableClassMatch(win) {
			out = append(out, u32)
		}
	}
	if ids, err := ewmh.ClientListGet(w.xu); err == nil {
		for _, win := range ids {
			add(win)
		}
		return out, nil
	}
	// Fallback: bounded two-level walk of the window tree.
	tree, err := xproto.QueryTree(w.conn, w.root).Reply()
	if err != nil {
		return nil, fmt.Errorf("xwindow: DuplicateClassWins QueryTree(root): %w", err)
	}
	for _, ch := range tree.Children {
		add(ch)
		sub, err := xproto.QueryTree(w.conn, ch).Reply()
		if err != nil {
			continue // unmapped/destroyed between calls: skip the level
		}
		for _, gc := range sub.Children {
			add(gc)
		}
	}
	return out, nil
}

// usableClassMatch reports whether win is a viewable, InputOutput, non-empty
// window whose WM_CLASS class (or instance — pkg/display matches either)
// equals our configured class.
func (w *Window) usableClassMatch(win xproto.Window) bool {
	a, err := xproto.GetWindowAttributes(w.conn, win).Reply()
	if err != nil {
		return false
	}
	if a.MapState != xproto.MapStateViewable || a.Class != xproto.WindowClassInputOutput {
		return false
	}
	g, err := xproto.GetGeometry(w.conn, xproto.Drawable(win)).Reply()
	if err != nil || g.Width == 0 || g.Height == 0 {
		return false
	}
	p, err := xproto.GetProperty(w.conn, false, win, xproto.AtomWmClass, xproto.AtomString, 0, 64).Reply()
	if err != nil || p.Format != 8 || len(p.Value) == 0 {
		return false
	}
	strs := splitNuls(p.Value)
	if len(strs) < 2 {
		return false
	}
	return strs[1] == w.cfg.Class || strs[0] == w.cfg.Class
}

// splitNuls splits a double-nul-terminated ICCCM string list.
func splitNuls(b []byte) []string {
	var out []string
	start := 0
	for i, c := range b {
		if c == 0 {
			if i > start {
				out = append(out, string(b[start:i]))
			}
			start = i + 1
		}
	}
	return out
}
