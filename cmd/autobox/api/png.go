// png.go is blueprint row 26: the pixel endpoints. PNG encoding runs through
// image/png into an in-memory buffer and out on the wire — no temp files,
// and so a presenter error can still be answered with a proper 500 envelope
// BEFORE any header is committed.
package api

import (
	"bytes"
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
		r2 = r2.Intersect(client)
		if r2.Empty() {
			return newAPIError(http.StatusBadRequest, "bad_request",
				"rect %v shares no pixel with the client area %v (bound: inside 0,0..%dx%d)", r2, client, c.B.W, c.B.H)
		}
		truth, err := c.P.Readback(r2)
		if err != nil {
			return err
		}
		out = compare(c.Content, truth, r2)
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

// compare diffs two RGBA buffers over r (all four channels; the alpha plane
// of a presented window is constant, but comparing it keeps the function
// honest for any pair). r is intersected with both bounds.
func compare(a, b *image.RGBA, r image.Rectangle) Compare {
	r = r.Intersect(a.Bounds()).Intersect(b.Bounds())
	maxDiff, diffPx := 0, 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			pa := a.PixOffset(x, y)
			ib := b.PixOffset(x, y)
			for k := 0; k < 4; k++ {
				d := int(a.Pix[pa+k]) - int(b.Pix[ib+k])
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
		Rect:           []int{r.Min.X, r.Min.Y, r.Dx(), r.Dy()},
	}
}
