// fm2_test.go — the FM2 gate (row 26 "Done when"): with -race, 200
// iterations of POST /pins (rotating pins, moving positions) concurrently
// with GET /compare. The fake presenter's window buffer is written ONLY by
// Present and read ONLY by Readback, both inside the owner — so any
// interleaving of a read inside a chunked paint would produce a mismatch and
// fail this test. Every /compare response must report identical:true.
// It also asserts GET /board.png byte-equals a fresh composite.Render of the
// current board (catching a dirty-rect the handlers forgot to mark).
package api

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"sync"
	"testing"

	"autobox/composite"
	"autobox/sandbox"
	"autobox/spec"
)

const fm2Iters = 200

func TestFM2ConcurrentPinsVsCompare(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	for i := 0; i < 4; i++ {
		e.postPin(t, fmt.Sprintf("rot%d", i), []int{0, 0})
	}
	var (
		wg         sync.WaitGroup
		badMu      sync.Mutex
		bad        []string
		compares   int
		pinsOK     int
		pinsFailed string
	)
	wg.Add(2)
	go func() { // the writer: 200 POST /pins, rotating id AND position
		defer wg.Done()
		for i := 0; i < fm2Iters; i++ {
			id := fmt.Sprintf("rot%d", i%4)
			at := []int{(i * 5) % (testW - 8), (i * 3) % (testH - 8)}
			code, raw := e.doJSON(http.MethodPost, "/pins", pinBody(id, at), nil)
			if code != http.StatusOK {
				badMu.Lock()
				pinsFailed = fmt.Sprintf("iter %d: %d %s", i, code, raw)
				badMu.Unlock()
				return
			}
			badMu.Lock()
			pinsOK++
			badMu.Unlock()
		}
	}()
	go func() { // the reader: 200 GET /compare, every answer must be identical
		defer wg.Done()
		for i := 0; i < fm2Iters; i++ {
			var c Compare
			code, raw := e.doJSON(http.MethodGet, "/compare", nil, &c)
			switch {
			case code != http.StatusOK:
				badMu.Lock()
				bad = append(bad, fmt.Sprintf("iter %d: status %d %s", i, code, raw))
				badMu.Unlock()
			case !c.Identical:
				badMu.Lock()
				bad = append(bad, fmt.Sprintf("iter %d: NOT identical: %+v", i, c))
				badMu.Unlock()
			}
			badMu.Lock()
			compares++
			badMu.Unlock()
		}
	}()
	wg.Wait()
	if pinsFailed != "" {
		t.Fatalf("a concurrent POST /pins failed: %s", pinsFailed)
	}
	badMu.Lock()
	defer badMu.Unlock()
	t.Logf("FM2: %d pins, %d compares, %d violations", pinsOK, compares, len(bad))
	if compares != fm2Iters || pinsOK != fm2Iters {
		t.Fatalf("iterations short: pins=%d compares=%d", pinsOK, compares)
	}
	for _, b := range bad {
		t.Errorf("FM2 violation: %s", b)
	}
}

func TestBoardPNGEqualsComposite(t *testing.T) {
	e := newEnv(t, true, spec.Limits{}, 0)
	e.postPin(t, "a", []int{1, 2})
	e.postPin(t, "b", []int{20, 10})
	e.postPin(t, "a", []int{30, 5}) // MOVED: the vacated rect must have been marked
	got := e.boardPNG(t)
	want := e.renderOfCurrentBoard()
	if !got.Bounds().Eq(want.Bounds()) {
		t.Fatalf("board.png is %v, composite wants %v", got.Bounds(), want.Bounds())
	}
	for y := got.Bounds().Min.Y; y < got.Bounds().Max.Y; y++ {
		for x := got.Bounds().Min.X; x < got.Bounds().Max.X; x++ {
			if got.At(x, y) != want.At(x, y) {
				t.Fatalf("pixel (%d,%d): board.png %v != composite %v (a dirty rect was missed)", x, y, got.At(x, y), want.At(x, y))
			}
		}
	}
}

// boardPNG fetches GET /board.png and decodes it.
func (e *testEnv) boardPNG(t *testing.T) *image.RGBA {
	t.Helper()
	resp, raw := e.do(http.MethodGet, "/board.png", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("GET /board.png: %d %s ct=%q", resp.StatusCode, resp.Status, resp.Header.Get("Content-Type"))
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode board.png: %v", err)
	}
	rgba, ok := img.(*image.RGBA)
	if !ok {
		t.Fatalf("board.png decoded to %T", img)
	}
	return rgba
}

// renderOfCurrentBoard asks the OWNER to composite.Render the live board
// into a fresh buffer (the same call the sandbox's paint path performs,
// with the same default Options) — the reference the PNG endpoint must
// match byte for byte.
func (e *testEnv) renderOfCurrentBoard() *image.RGBA {
	e.t.Helper()
	var want *image.RGBA
	err := e.sb.Peek(context.Background(), "test.composite", func(c *sandbox.Ctx) error {
		want = image.NewRGBA(image.Rect(0, 0, c.B.W, c.B.H))
		return composite.Render(want, c.B, composite.Options{})
	})
	if err != nil {
		e.t.Fatalf("composite render: %v", err)
	}
	return want
}
