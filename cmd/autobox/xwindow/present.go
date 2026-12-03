package xwindow

import (
	"errors"
	"fmt"
	"image"

	"github.com/jezek/xgb/xproto"
)

// ErrRectOutsideWindow is the typed error Present returns when the requested
// rect was CLAMPED (it hung off the source bounds or off the window). The
// clamp is still painted — the visible part lands — but the caller is told,
// because a silently-clipped dirty rect is FM8 ("PutImage clips silently:
// dirty rect cleared, pixels never arrive"): the sandbox must widen its dirty
// rect or fix the request instead of believing the full rect was painted.
var ErrRectOutsideWindow = errors.New("xwindow: present rect was clamped to the window/source bounds")

// Present uploads the rect r of src (client coordinates) with chunked
// xproto.PutImage. This is the fidelity-critical path (plan gate C2): the
// bytes composited must be the bytes the server stores.
//
// Three properties the copied precedent (pkg/capture/x11.go:32-74,
// uploadImageChunked) does NOT have and this version fixes:
//
//   - rowBytes is derived from the RECT width, not the window width (the
//     precedent passes `w` and would skew every row of a sub-rect);
//   - src rows are copied one at a time through src.Stride, so a non-dense
//     image.RGBA (a SubImage whose Stride > Dx*4, or whose bounds.Min is not
//     the origin) cannot smear neighbouring memory into the upload;
//   - the rect is clamped and the clamp is REPORTED via ErrRectOutsideWindow
//     instead of being silently dropped by the server.
//
// BGRA byte order: a ZPixmap PutImage on a 24-bit truecolor LSB server takes
// bytes B,G,R,<unused>, which is what the framebuffer holds.
func (w *Window) Present(src *image.RGBA, r image.Rectangle) error {
	if src == nil {
		return errors.New("xwindow: Present called with nil source")
	}
	asked := r
	window := image.Rect(0, 0, w.w, w.h)
	cl := r.Intersect(src.Bounds()).Intersect(window)
	if cl.Empty() {
		return fmt.Errorf("xwindow: Present: rect %v does not intersect the source bounds %v or the window %v: %w",
			asked, src.Bounds(), window, ErrRectOutsideWindow)
	}
	clamped := cl != asked

	rowBytes := cl.Dx() * 4

	// Chunk size from the server's MaximumRequestLength (4-byte units), with
	// 1024 bytes of headroom for the PutImage header — the port of
	// pkg/capture/x11.go:37-49, but applied per ROW of the rect.
	maxReq := 0
	if setup := xproto.Setup(w.conn); setup != nil {
		maxReq = int(setup.MaximumRequestLength) * 4
	}
	if maxReq <= 0 {
		maxReq = 65536 * 4 // Core X11 fallback (256 KB)
	}
	maxDataBytes := maxReq - 1024
	chunkRows := maxDataBytes / rowBytes
	if chunkRows < 1 {
		chunkRows = 1
	}
	buf := make([]byte, chunkRows*rowBytes)

	for y := cl.Min.Y; y < cl.Max.Y; y += chunkRows {
		rows := chunkRows
		if y+rows > cl.Max.Y {
			rows = cl.Max.Y - y
		}
		i := 0
		for yy := y; yy < y+rows; yy++ {
			// Absolute source offset: bounds.Min is not necessarily (0,0)
			// and Stride is not necessarily Dx*4.
			start := (yy-src.Rect.Min.Y)*src.Stride + (cl.Min.X-src.Rect.Min.X)*4
			row := src.Pix[start : start+cl.Dx()*4 : start+cl.Dx()*4]
			for x := 0; x < cl.Dx(); x++ {
				p := row[x*4 : x*4+4]
				buf[i] = p[2]   // B
				buf[i+1] = p[1] // G
				buf[i+2] = p[0] // R
				buf[i+3] = p[3] // A (stored, not composited: ZPixmap replaces)
				i += 4
			}
		}
		data := buf[:rows*rowBytes]
		// One PutImage per chunk: Width is the FULL sub-image width (every
		// chunk holds complete rows of it), Height is this chunk's rows,
		// dstX is the rect's left edge, dstY advances per chunk.
		if err := xproto.PutImageChecked(w.conn, xproto.ImageFormatZPixmap,
			xproto.Drawable(w.win), w.gc,
			uint16(cl.Dx()), uint16(rows),
			int16(cl.Min.X), int16(y),
			0, w.depth, data).Check(); err != nil {
			return fmt.Errorf("xwindow: PutImage at row %d (%d rows, rect %v): %w", y, rows, cl, err)
		}
	}
	if clamped {
		return fmt.Errorf("xwindow: Present: asked for %v, painted the intersection %v: %w", asked, cl, ErrRectOutsideWindow)
	}
	return nil
}
