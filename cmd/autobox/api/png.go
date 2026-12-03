// png.go is blueprint row 26: the pixel endpoints. PNG encoding runs through
// image/png into an in-memory buffer and out on the wire — no temp files,
// and so a presenter error can still be answered with a proper 500 envelope
// BEFORE any header is committed.
package api

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"strconv"
	"strings"

	"autobox/sandbox"
)

// encodePNG renders v (an image) to PNG bytes. Errors are returned, not
// written, so the caller chooses the envelope.
func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writePNG(w http.ResponseWriter, r *http.Request, data []byte) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// handleBoardPNG serves EXACTLY what composite produced — the content layer
// (Ctx.Content), never the overlay (§2.2: overlay-off means /board.png ==
// /truth.png == what zen-cap captures, byte for byte).
func (s *Server) handleBoardPNG(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var data []byte
	err := s.sb.Peek(r.Context(), "board.png", func(c *sandbox.Ctx) error {
		if c.Content == nil {
			return newAPIError(http.StatusServiceUnavailable, "not_ready", "content buffer not allocated yet")
		}
		b, err := encodePNG(c.Content)
		if err != nil {
			return err
		}
		data = b
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePNG(w, r, data)
}

// handleFramePNG serves content+overlay. With the overlay OFF there IS no
// frame — answering with the content bytes would let a script "verify"
// telemetry that is not on screen, so the plan answers 409 naming the flag.
func (s *Server) handleFramePNG(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var data []byte
	err := s.sb.Peek(r.Context(), "frame.png", func(c *sandbox.Ctx) error {
		if c.Frame == nil {
			return newAPIError(http.StatusConflict, "overlay_off",
				"the overlay is off (-overlay off is the default), so there are no frame bytes distinct from GET /board.png; start with -overlay events (or call SetOverlay) to get /frame.png")
		}
		b, err := encodePNG(c.Frame)
		if err != nil {
			return err
		}
		data = b
		return nil
	})
	if err != nil {
		s.failWith(w, r, err, http.StatusInternalServerError)
		return
	}
	writePNG(w, r, data)
}

// handleTruthPNG is the X side: XGetImage of our own client drawable, via
// Ctx.P INSIDE the owner (FM2: a Readback can never interleave a Present).
func (s *Server) handleTruthPNG(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	var data []byte
	err := s.sb.Peek(r.Context(), "truth.png", func(c *sandbox.Ctx) error {
		img, err := c.P.Readback(image.Rect(0, 0, c.B.W, c.B.H))
		if err != nil {
			return err
		}
		b, err := encodePNG(img)
		if err != nil {
			return err
		}
		data = b
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writePNG(w, r, data)
}

// parseRectParam parses "x,y,w,h" (the ?rect= form). Every failure is a 400
// naming the expected shape and bounds.
func parseRectParam(str string) (image.Rectangle, error) {
	parts := strings.Split(str, ",")
	if len(parts) != 4 {
		return image.Rectangle{}, newAPIError(http.StatusBadRequest, "bad_request",
			"rect must be x,y,w,h (4 comma-separated integers, client px), got %q", str)
	}
	nums := make([]int, 4)
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return image.Rectangle{}, newAPIError(http.StatusBadRequest, "bad_request",
				"rect part %d (%q) is not an integer", i+1, p)
		}
		nums[i] = n
	}
	if nums[2] < 1 || nums[3] < 1 {
		return image.Rectangle{}, newAPIError(http.StatusBadRequest, "bad_request",
			"rect w,h must be >= 1, got %dx%d", nums[2], nums[3])
	}
	return image.Rect(nums[0], nums[1], nums[0]+nums[2], nums[1]+nums[3]), nil
}

// handleCompare is /board.png vs /truth.png over ?rect= or ?zone=id, the
// whole client area by default. Both sides are read INSIDE one Peek, so the
// answer is a consistent pair (FM2's gate test relies on this).
//
// THE COMPARISON SPACE (README §8.14): ?rect= and ?zone= name CLIENT rects
// (the space GET /board.png lives in), while Presenter.Readback answers with
// a LOCALLY bounded image — bounds (0,0,dx,dy), xwindow/readback.go:30. The
// two are therefore aligned TOP-LEFT to TOP-LEFT (compare takes a rect per
// image), the rect reported back is ALWAYS the client rect that was really
// compared, and a rect with no pixel inside the client area is a 400 — never
// a vacuous `{"identical":true,"rect":[0,0,0,0]}`.
func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request) {
	if e := s.readyErr(); e != nil {
		s.fail(w, r, e)
		return
	}
	q := r.URL.Query()
	rectStr, zoneStr := q.Get("rect"), q.Get("zone")
	if rectStr != "" && zoneStr != "" {
		s.fail(w, r, newAPIError(http.StatusBadRequest, "bad_request", "give either rect= or zone=, not both"))
		return
	}
	var want image.Rectangle
	var err error
	if rectStr != "" {
		want, err = parseRectParam(rectStr)
		if err != nil {
			s.fail(w, r, err)
			return
		}
	}
	var out Compare
	opErr := s.sb.Peek(r.Context(), "compare", func(c *sandbox.Ctx) error {
		client := image.Rect(0, 0, c.B.W, c.B.H)
		r2 := want
		if zoneStr != "" {
			zr, zerr := zoneRectByName(c, zoneStr)
			if zerr != nil {
				return zerr
			}
			r2 = zr
		} else if r2.Empty() {
			r2 = client // whole client area by default
		}
		asked := r2
		r2 = r2.Intersect(client)
		if r2.Empty() {
			return newAPIError(http.StatusBadRequest, "bad_request",
				"rect %d,%d,%d,%d shares no pixel with the client area 0,0,%d,%d (bound: a rect must start inside 0,0..%dx%d)",
				asked.Min.X, asked.Min.Y, asked.Dx(), asked.Dy(), client.Dx(), client.Dy(), c.B.W, c.B.H)
		}
		truth, err := c.P.Readback(r2)
		if err != nil {
			return err
		}
		// The readback must cover EXACTLY the pixels we asked for, or the two
		// spaces cannot be aligned and the answer would be a lie (a silently
		// clipped readback is the §8.14 failure in a different costume).
		if lb := truth.Bounds(); lb.Dx() != r2.Dx() || lb.Dy() != r2.Dy() {
			return fmt.Errorf("Readback(%v) answered a %dx%d image: the two comparison spaces cannot be aligned", r2, lb.Dx(), lb.Dy())
		}
		out = compare(c.Content, r2, truth, truth.Bounds())
		if !r2.Eq(want) && !want.Empty() {
			out.Note = "rect clamped to the client area"
		}
		return nil
	})
	if opErr != nil {
		s.failWith(w, r, opErr, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// zoneRectByName finds a zone by id across all pins and returns its CLIENT
// rect (the coordinate space /compare and /board.png live in). The 404
// names the zone and every known zone.
func zoneRectByName(c *sandbox.Ctx, id string) (image.Rectangle, error) {
	v := c.B.ViewAt(c.Geo)
	var known []string
	for _, pv := range v.Pins {
		for _, z := range pv.ZonesOut {
			if z.ID == id {
				return rectToImage(z.RectClient), nil
			}
			known = append(known, pv.ID+"/"+z.ID)
		}
	}
	return image.Rectangle{}, newAPIError(http.StatusNotFound, "zone_not_found",
		"zone %q does not exist on any pin (known zones: %s)", id, strings.Join(known, ", "))
}

// compare diffs two RGBA buffers over the SAME window of pixels, expressed
// once per image: `ar` in a's coordinate space (CLIENT px for the composited
// content buffer) and `br` in b's (the LOCAL 0,0-based bounds a Readback
// returns). They are aligned top-left to top-left, so a rect that does not
// start at (0,0) compares dx*dy pixels instead of the empty intersection
// §8.14 measured. All four channels are visited (the alpha plane of a
// presented window is constant, but comparing it keeps the function honest
// for any pair); a pixel is counted ONCE however many channels differ.
//
// Signature note vs plan §5 row 26 (`compare(a, b *image.RGBA, r
// image.Rectangle)`): one rect cannot address both spaces, which IS defect
// §8.14; the second rect is the fix. `ar` is the authority for the reported
// rect and for the pixel count.
func compare(a *image.RGBA, ar image.Rectangle, b *image.RGBA, br image.Rectangle) Compare {
	ar = ar.Intersect(a.Bounds())
	br = br.Intersect(b.Bounds())
	// Never index past either image: compare the overlapping footprint, which
	// is the smaller of the two rects (they are the same window of pixels, so
	// a difference here is a caller bug, not a normal case).
	w, h := min(ar.Dx(), br.Dx()), min(ar.Dy(), br.Dy())
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	maxDiff, diffPx := 0, 0
	for dy := 0; dy < h; dy++ {
		for dx := 0; dx < w; dx++ {
			pa := a.PixOffset(ar.Min.X+dx, ar.Min.Y+dy)
			pb := b.PixOffset(br.Min.X+dx, br.Min.Y+dy)
			for k := 0; k < 4; k++ {
				d := int(a.Pix[pa+k]) - int(b.Pix[pb+k])
				if d < 0 {
					d = -d
				}
				if d > maxDiff {
					maxDiff = d
				}
				if d != 0 {
					diffPx++
					break // this pixel already counted
				}
			}
		}
	}
	status := "different"
	if maxDiff == 0 {
		status = "identical"
	}
	return Compare{
		Status:         status,
		Identical:      maxDiff == 0,
		MaxChannelDiff: maxDiff,
		DiffPixels:     diffPx,
		Rect:           []int{ar.Min.X, ar.Min.Y, w, h},
	}
}
