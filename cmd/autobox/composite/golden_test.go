package composite

import (
	"bytes"
	"flag"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"autobox/board"
)

// updateGoldens regenerates composite/testdata/*.golden.png (and alpha50.png)
// from the EMBEDDED assets: `go test ./composite -update`, then commit.
// Nothing in this file reads a path outside cmd/autobox: the inputs are
// assets/imgs/* (compiled into the binary by //go:embed, row 40) and the
// outputs land in composite/testdata (row 31). The S5 acceptance gate —
// "the golden test passes with the repo's automations/ and pkg/ directories
// deleted" — holds because the composite package and this test import only
// autobox/board and autobox/assets (see go list -deps in the task report).
var updateGoldens = flag.Bool("update", false, "regenerate testdata golden PNGs from the embedded assets")

// scenePlate: the 372-wide whole-frame plate on a 372x800 board, flat
// 202020, at (0,0) — scale_ref defaults to natural, so render is 372x767
// IDENTITY (no resampler touches it; TestIdentityPinIsTemplateBytes).
func scenePlate(t *testing.T) (*board.Board, Options) {
	plate := mustAsset(t, "imgs/shopee_plate_372.png")
	b := newBoard(t, 372, 800, 372, mustPin(t, "plate", plate, image.Point{0, 0}, 372, 0))
	return b, Options{}
}

// sceneCropScale0545: THE headline §4.1/D6 case — save_december_crop.png
// (112x20, cut from a 682-wide frame) pinned at (61,220) into a 372-wide
// board with scale_ref_w 682 ⇒ render 61x11 (×0.545 = 372/682), default
// catmullrom. This golden is the regression lock: any change of the
// resampler set, the scale rule, or x/image/draw's arithmetic shows up
// here. at=(61,220) mirrors the spec example's claim_btn zone origin.
func sceneCropScale0545(t *testing.T) (*board.Board, Options) {
	crop := mustAsset(t, "imgs/save_december_crop.png")
	p, err := board.NewPin("december_crop", crop, board.PinOpts{At: image.Point{61, 220}, ScaleRefW: 682})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	if p.RenderW != 61 || p.RenderH != 11 {
		t.Fatalf("headline scale case broken: %dx%d, want 61x11", p.RenderW, p.RenderH)
	}
	b := newBoard(t, 372, 800, 372, p)
	return b, Options{}
}

// sceneFlat: the flat panel that fooled the matcher (README finding 1) —
// 372x800 of exactly 0x20,0x20,0x20,255.
func sceneFlat(t *testing.T) (*board.Board, Options) {
	b := board.New(372, 800, 372, flatBG())
	return b, Options{}
}

var goldenScenes = []struct {
	file  string
	build func(t *testing.T) (*board.Board, Options)
}{
	{"plate_372.golden.png", scenePlate},
	{"crop_scale_0545.golden.png", sceneCropScale0545},
	{"flat202020_372x800.golden.png", sceneFlat},
}

func TestGoldenScenes(t *testing.T) {
	for _, g := range goldenScenes {
		t.Run(g.file, func(t *testing.T) {
			b, o := g.build(t)
			// Render TWICE and require the PNG bytes to match: the golden
			// therefore locks a deterministic scene, not one lucky frame.
			a := image.NewRGBA(image.Rect(0, 0, b.W, b.H))
			if err := Render(a, b, o); err != nil {
				t.Fatal(err)
			}
			a2 := image.NewRGBA(image.Rect(0, 0, b.W, b.H))
			if err := Render(a2, b, o); err != nil {
				t.Fatal(err)
			}
			if got, want := encode(a), encode(a2); !bytes.Equal(got, want) {
				t.Fatal("two renders of the same scene produced different PNG bytes")
			}
			checkGolden(t, g.file, a)
		})
	}
}

// TestAlpha50Fixture locks the synthetic 50 %-alpha fixture (white a=128,
// 32x32) and the EXACT composited number it predicts (see
// TestAlphaOverPredictedValue for the arithmetic): the golden PNG is the
// fixture rendered over flat 202020 by an "over" render, so a blend change
// is a golden diff, not an argument.
func TestAlpha50Fixture(t *testing.T) {
	fix := alpha50Fixture(32, 32)
	// The fixture itself: pure white at a=128.
	if c := fix.RGBAAt(0, 0); c != (color.RGBA{255, 255, 255, 128}) {
		t.Fatalf("fixture pixel %+v", c)
	}
	pi := &board.PinImage{RGBA: fix, W: 32, H: 32, Origin: "synthetic"}
	p, err := board.NewPin("a50", pi, board.PinOpts{At: image.Point{16, 16}, Fit: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ResolveRender(0); err != nil {
		t.Fatal(err)
	}
	b := newBoard(t, 64, 64, 64, p)
	dst := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if err := Render(dst, b, Options{Alpha: AlphaOver}); err != nil {
		t.Fatal(err)
	}
	// The predicted value, asserted on the RENDER, not eyeballed:
	//   outA = 128 + 255*127/255 = 255
	//   outC = (255*128 + 32*127) / 255 = 36704/255 = 143 (truncated)
	if got := dst.RGBAAt(32, 32); got != (color.RGBA{143, 143, 143, 255}) {
		t.Fatalf("composited pixel = %+v, want {143 143 143 255}", got)
	}
	checkGolden(t, "alpha50.png", dst)
}

// checkGolden compares the rendered image against testdata/<name> (or
// writes it with -update). The comparison is on the DECODED pixels, so a
// PNG-encoder change cannot false-fail the gate; encode-determinism is
// asserted separately in TestGoldenScenes.
func checkGolden(t *testing.T, name string, got *image.RGBA) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateGoldens {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, encode(got), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("regenerated %s", path)
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("golden %s missing (generate with: go test ./composite -update): %v", path, err)
	}
	want, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode golden %s: %v", path, err)
	}
	comparePixels(t, path, got, want)
}

func comparePixels(t *testing.T, path string, got *image.RGBA, want image.Image) {
	t.Helper()
	wb := want.Bounds()
	if wb != got.Bounds() {
		t.Fatalf("%s: bounds %v != rendered %v", path, wb, got.Bounds())
	}
	for y := wb.Min.Y; y < wb.Max.Y; y++ {
		for x := wb.Min.X; x < wb.Max.X; x++ {
			r, g, bb, a := want.At(x, y).RGBA()
			c := color.RGBA{byte(r >> 8), byte(g >> 8), byte(bb >> 8), byte(a >> 8)}
			// want.At().RGBA() returns 16-bit; >>8 truncates, matching an
			// exact 8-bit copy for a PNG-sourced *image.RGBA (round trip
			// 8->16->8 is lossless: 16-bit value = v*257, >>8 = v).
			if gc := got.RGBAAt(x, y); gc != c {
				t.Fatalf("%s: pixel (%d,%d) golden %+v != rendered %+v", path, x, y, c, gc)
			}
		}
	}
}

func encode(im *image.RGBA) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, im); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
