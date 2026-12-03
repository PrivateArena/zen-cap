// Package composite turns a board.Board into *image.RGBA pixels: a content
// layer (background + pins) and, in a strictly separate pass, an overlay
// layer (telemetry). It imports neither X11 nor net/http (plan §1), so every
// test runs headless under `env -u DISPLAY`.
//
// Determinism is a hard requirement: the same inputs produce byte-identical
// output. There is no package-level mutable state anywhere in this package,
// no time.Now(), and the only randomness (noise backgrounds) is a
// math/rand.Rand seeded from Background.Seed, whose stream is stable across
// Go versions (rand.NewSource is covered by the Go 1 compatibility promise).
package composite

import (
	"errors"
	"fmt"
	"image"

	"golang.org/x/image/draw"
)

// Algorithm names the resampler used to scale a pin into its render rect.
// The four values are EXACTLY the four golang.org/x/image/draw scalers —
// CatmullRom, BiLinear, ApproxBiLinear, NearestNeighbor. There is NO "box"
// scaler to offer (decision D6: x/image/draw has no box scaler,
// draw/scale.go:177-183, and the module boundary forbids importing zen-cap's
// finder.go areaScale, so "box" would have been our average wearing zen-cap's
// name). The fixture's resampler is deliberately NOT zen-cap's areaScale:
// autobox emulates a device mirror, not the engine's resample (D6); nearest
// and approx_bilinear are the deliberate hostile cases.
type Algorithm string

const (
	AlgoCatmullRom     Algorithm = "catmullrom"
	AlgoBiLinear       Algorithm = "bilinear"
	AlgoApproxBiLinear Algorithm = "approx_bilinear"
	AlgoNearest        Algorithm = "nearest"
)

// DefaultAlgorithm is used when Options.Algorithm is empty (spec.Overlay
// "resample" defaults to catmullrom, §4.2).
const DefaultAlgorithm = AlgoCatmullRom

// Scale-dimension guards, in the spirit of board.RecommendedRenderW's
// overflow discipline and spec.MaxImageDim: a target beyond these is refused
// BEFORE anything is allocated, so a typo or a hostile POST body cannot make
// the fixture allocate gigabytes (the 45 GB class, FM18). 32767 is INT16_MAX
// (the X11 coordinate ceiling, spec/spec.go:55-62); maxScalePixels caps the
// area at 8192x8192 — the largest artwork/board the tool admits squared.
const (
	maxScaleDim    = 32767
	maxScalePixels = 8192 * 8192
)

// scaler returns the x/image/draw Interpolator behind an Algorithm. An
// unknown name is an error naming the accepted set (the CLI/spec rule).
func (a Algorithm) scaler() (draw.Interpolator, error) {
	switch a {
	case "", AlgoCatmullRom:
		return draw.CatmullRom, nil
	case AlgoBiLinear:
		return draw.BiLinear, nil
	case AlgoApproxBiLinear:
		return draw.ApproxBiLinear, nil
	case AlgoNearest:
		return draw.NearestNeighbor, nil
	}
	return nil, fmt.Errorf("composite: unknown resample algorithm %q (accepted: catmullrom, bilinear, approx_bilinear, nearest — the four x/image/draw scalers; there is no box scaler, D6)", string(a))
}

// validTarget checks a requested destination size without allocating.
func validTarget(w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("composite: invalid scale target %dx%d (both dimensions must be > 0)", w, h)
	}
	if w > maxScaleDim || h > maxScaleDim {
		return fmt.Errorf("composite: scale target %dx%d exceeds the %d px dimension guard (refused before allocation)", w, h, maxScaleDim)
	}
	if int64(w)*int64(h) > maxScalePixels {
		return fmt.Errorf("composite: scale target %dx%d exceeds the %d px area guard (refused before allocation)", w, h, maxScalePixels)
	}
	return nil
}

// Scale resamples src into a fresh w x h *image.RGBA (bounds origin (0,0))
// using algorithm a; a == "" means DefaultAlgorithm (catmullrom). It is
// pure: the same (src, w, h, a) always returns byte-identical pixels.
//
// Errors (returned BEFORE any allocation, FM18): nil src; w/h <= 0; a target
// beyond the dimension/area guards; an unknown algorithm name.
//
// op is draw.Src: a resample REPLACES the (fresh, zeroed) destination, it
// must not blend against it — a Kernel scaler with Src on a zeroed dst is a
// straight resample of the source including its alpha channel.
func Scale(src *image.RGBA, w, h int, a Algorithm) (*image.RGBA, error) {
	if src == nil {
		return nil, errors.New("composite: Scale(nil source)")
	}
	if err := validTarget(w, h); err != nil {
		return nil, err
	}
	scaler, err := a.scaler()
	if err != nil {
		return nil, err
	}
	sb := src.Bounds()
	if sb.Empty() {
		return nil, fmt.Errorf("composite: Scale: source image has empty bounds %v", sb)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	scaler.Scale(dst, dst.Bounds(), src, sb, draw.Src, nil)
	return dst, nil
}

// ToRGBA normalises ANY image.Image into a dense *image.RGBA with bounds
// origin (0,0), via draw.Draw with draw.Src — NEVER by manipulating Pix:
// palette (color.Palette indexes), NRGBA, Gray and 16-bit sources are not in
// RGBA byte order, and a Pix reinterpretation of them is the wrong-bytes bug
// this function exists to prevent (red-team #19: PinImage.RGBA is guaranteed
// dense RGBA because normalisation happens here, before NewPin).
//
// A src that already is an *image.RGBA round-trips byte-exactly (modulo the
// origin rebasing); a nil src returns nil. An empty-bounds src returns an
// empty (0x0) RGBA, not an error.
func ToRGBA(src image.Image) *image.RGBA {
	if src == nil {
		return nil
	}
	sb := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, sb.Dx(), sb.Dy()))
	if sb.Empty() {
		return dst
	}
	draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Src)
	return dst
}

// IsIdentity reports whether scaling src into w x h is a no-op size-wise, so
// the painter may take the byte-exact copy fast path instead of resampling.
// It compares the BOUNDS (not any stored field), matching what Scale and the
// copy path actually read.
func IsIdentity(src *image.RGBA, w, h int) bool {
	if src == nil {
		return false
	}
	b := src.Bounds()
	return b.Dx() == w && b.Dy() == h
}

// copyInto byte-exactly copies the overlap of (src placed with its top-left
// at dst origin + at) into dst, clipped to BOTH dst.Bounds() and clip. It is
// the identity fast path and the alpha=="src" pin path: pure row copies, so
// an opaque or a semi-transparent source both land bit-for-bit (FM16: an
// opaque pin is identical under "src" and under a correct "over", because
// over with a=255 returns the source channels unchanged).
func copyInto(dst, src *image.RGBA, at image.Point, clip image.Rectangle) {
	blend(dst, src, at, clip, copyPixels)
}

// blend walks the clipped overlap of src-at and dst and hands each aligned
// dst/src pixel slice to px. clip limits the write region (used by
// RenderRows); a zero-value (empty) clip means "no extra restriction".
// Nothing is ever written outside dst.Bounds().
func blend(dst, src *image.RGBA, at image.Point, clip image.Rectangle, px func(d, s []byte)) {
	db, sb := dst.Bounds(), src.Bounds()
	// Overlap window in dst coordinates.
	x0, y0, x1, y1 := db.Min.X, db.Min.Y, db.Max.X, db.Max.Y
	if !clip.Empty() {
		x0, y0 = max(x0, clip.Min.X), max(y0, clip.Min.Y)
		x1, y1 = min(x1, clip.Max.X), min(y1, clip.Max.Y)
	}
	// Same window in src coordinates (src origin + at).
	sx0, sy0 := x0-at.X, y0-at.Y
	w := x1 - x0
	h := y1 - y0
	if w <= 0 || h <= 0 {
		return
	}
	for y := 0; y < h; y++ {
		sy := sy0 + y
		if sy < sb.Min.Y || sy >= sb.Max.Y {
			continue
		}
		drow := dst.Pix[(y0+y-db.Min.Y)*dst.Stride:]
		srow := src.Pix[(sy-sb.Min.Y)*src.Stride:]
		// Clip the row to src's x range.
		sx := sx0
		dx := x0 - db.Min.X
		xw := w
		if sx < sb.Min.X {
			shift := sb.Min.X - sx
			sx += shift
			dx += shift
			xw -= shift
		}
		if sx+xw > sb.Max.X {
			xw = sb.Max.X - sx
		}
		if xw <= 0 {
			continue
		}
		px(drow[dx*4:(dx+xw)*4], srow[(sx-sb.Min.X)*4:(sx-sb.Min.X+xw)*4])
	}
}

func copyPixels(d, s []byte) { copy(d, s) }

// overPixels composites s OVER d in place (Porter-Duff src-over, non-
// premultiplied 8-bit channels, integer arithmetic):
//
//	outA = aS + aD*(255-aS)/255            (aD==255 => outA==255)
//	outC = (cS*aS + cD*aD*(255-aS)/255) / outA  => aD==255: (cS*aS + cD*(255-aS)) / 255
//
// With the board's opaque background (aD==255) this reduces to a weighted
// average with TRUNCATION. Worked example (the alpha50 golden, FM16):
// white a=128 over 0x20 => (255*128 + 32*127) / 255 = 36704/255 = 143
// (0x8F). Note this is x/image/draw.Over's answer +/- the library's own
// rounding of the premultiply step; composite owns its arithmetic so the
// fixture's prediction is exact and reproducible without x/image internals.
func overPixels(d, s []byte) {
	for i := 0; i+3 < len(d) && i+3 < len(s); i += 4 {
		aS := uint32(s[i+3])
		if aS == 255 {
			d[i], d[i+1], d[i+2], d[i+3] = s[i], s[i+1], s[i+2], 255
			continue
		}
		if aS == 0 {
			continue // fully transparent source changes nothing
		}
		aD := uint32(d[i+3])
		// outA in [1,255]; aD*(255-aS) is exact, /255 truncates.
		outA := aS + aD*(255-aS)/255
		for c := 0; c < 3; c++ {
			cS, cD := uint32(s[i+c]), uint32(d[i+c])
			// Premultiplied numerator over outA, integer, truncated.
			num := cS*aS*255 + cD*aD*(255-aS)
			d[i+c] = byte(num / (255 * outA))
		}
		d[i+3] = byte(outA)
	}
}
