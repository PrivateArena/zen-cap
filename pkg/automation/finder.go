package automation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	_ "image/png" // Support PNG loading
	"math"
	"net/http"
	"net/url"
	"strings"

	xdraw "golang.org/x/image/draw"

	"autodsl"
	"zen-cap/pkg/capture"
)

type needlePixel struct {
	x, y    int
	r, g, b float64
}

// Scoring constants for template matching.
//
// A raw colour distance cannot tell "the template is here" from "this flat panel
// happens to have the template's average colour": the 54x45 play_button.png
// template measured against a featureless dark panel scored 0.914, above the 0.90
// default threshold, while the real button scored 1.000. A gap of 0.086 between
// "nothing" and "the thing" leaves no usable threshold. The zero-mean correlation
// term closes it: colour answers "how close are the pixels", correlation answers
// "is this the same picture".
const (
	// defaultImageConfidence is the threshold used when a step sets neither
	// `confidence` nor `similarity`. The value is single-sourced in
	// pkg/autodsl/consts.go (DefaultImageConfidence); this is a forwarding const.
	defaultImageConfidence = autodsl.DefaultImageConfidence

	// minStructuredStd is the per-channel standard deviation a template must have
	// before correlation carries any information. A flat swatch has no structure to
	// correlate, so it keeps the legacy colour-only score.
	minStructuredStd = 4.0

	// corrZero discards a candidate, corrFull passes the colour score through
	// unchanged. A correct match under a brightness change correlates at ~1.0; a
	// flat patch correlates at ~0.0.
	corrZero = 0.20
	corrFull = 1.00

	// corrFloor is the fraction of the colour score a zero-correlation candidate
	// keeps. Multiplying by the correlation alone would punish a correct match that
	// is partially covered or re-themed (correlation 0.9 → score 0.9), which the
	// old colour-only metric accepted; keeping half the colour score preserves the
	// behaviour for near-misses while an uncorrelated patch still lands at ~0.5.
	corrFloor = 0.50

	// rescoreCandidates bounds the second pass; rescoreFactor is how far behind
	// the best colour distance a candidate may be and still be re-scored.
	rescoreCandidates = 16
	rescoreFactor     = 4
)

// MatchDetail is what the matcher saw at the winning position. Score is what the
// step threshold is compared against; the components are reported so a miss can be
// diagnosed without re-running the script with logging enabled.
type MatchDetail struct {
	X, Y        int
	Score       float64
	ColourScore float64
	Correlation float64
	// Scale is the factor the template was resampled by before matching (see
	// FindImageScaled): 1 when the capture is at the width the template was cut for.
	// Reported so a miss can be told apart from "the mirror was resized".
	Scale           float64
	TemplateStdDev  float64
	PatchStdDev     float64
	CorrelationUsed bool
}

// needleStats is the template reduced to the numbers the score needs.
type needleStats struct {
	mean       [3]float64
	dev        []float64 // per pixel, per channel: value - mean
	norm       float64   // sqrt(sum dev^2)
	stdDev     float64   // mean of the three per-channel standard deviations
	structured bool      // stdDev >= minStructuredStd
}

// FindImage searches for a needle image within a haystack image and returns the
// centre of the best match with a score in [0,1] to compare against threshold.
// See FindImageDetail for what the score is made of.
func FindImage(haystack, needle image.Image, threshold float64) (int, int, float64, error) {
	d, err := FindImageDetail(haystack, needle, threshold)
	return d.X, d.Y, d.Score, err
}

// FindImageDetail is FindImage with the score explained. The detail is returned
// even when the threshold was not met, so a caller can log how close it got and
// whether it failed on colour (wrong shade) or correlation (wrong picture).
// errPermanentMatch marks a match failure that repeats identically on every frame: an
// implausible scale factor, a template that cannot fit the frame it is searched in.
// Polling cannot fix a configuration mistake, so the poll loops check isPermanentMatch
// and fail fast with the real reason instead of burning the whole timeout and then
// reporting "not found (best score 0.0000)".
var errPermanentMatch = errors.New("permanent match error")

// permanentMatchErrf builds an errPermanentMatch-wrapped message.
func permanentMatchErrf(format string, args ...interface{}) error {
	return fmt.Errorf("%w: %s", errPermanentMatch, fmt.Sprintf(format, args...))
}

// isPermanentMatch reports whether a match error will recur unchanged on the next
// frame — i.e. whether the step should stop polling and say why.
func isPermanentMatch(err error) bool { return errors.Is(err, errPermanentMatch) }

// FindImageScaled matches a template that was cut at a known capture width against a
// capture that may have a different one, by resampling the *template* to the capture's
// scale first.
//
// This exists because a mirrored phone is drawn at whatever size --max-size / -r happen
// to ask for. A template cropped from a 640 px-wide mirror is 0.8 of the size it needs to
// be in a 510 px-wide one, and no threshold makes that match — so the step says "this
// picture comes from a 640 px frame" and the matcher does the arithmetic instead.
//
// `scale` is the factor to resample the template by, from ExecContext.templateScale
// (which compares scale_ref against the *whole* capture, not the region being searched).
//
// The template is what gets resampled (a few thousand pixels), not the screenshot (a
// million), so the cost is small and the reported coordinates are already in capture
// space. scale <= 0 keeps the historical 1:1 behaviour exactly.
//
// Both passes run when scale != 1 and the *better* one wins (see chooseMatch); the
// returned MatchDetail always carries the Scale of the pass that produced it, because
// that number is logged, returned over HTTP, and stored in the step data.
func FindImageScaled(haystack, needle image.Image, threshold float64, scale float64) (MatchDetail, error) {
	if scale <= 0 {
		scale = 1
	}
	// Refuse before allocating: a factor that came from a mistake must not resize a
	// template into a ~78 GB image and take the machine down (270000x72000x4 = 77.8 GB).
	if err := checkScale(haystack, needle, scale); err != nil {
		return MatchDetail{Scale: 1}, err
	}
	d, err := FindImageDetail(haystack, needle, threshold)
	d.Scale = 1
	if scale != 1 {
		nd, nerr := FindImageDetail(haystack, scaleImage(needle, scale), threshold)
		nd.Scale = scale
		d, err = chooseMatch(d, err, nd, nerr)
	}
	return d, err
}

// chooseMatch decides which of the two passes a step acts on: the 1:1 detail d (err
// non-nil means it missed the threshold) or the resampled detail nd (nerr likewise).
//
// A resample that merely *clears* the threshold must not replace a better 1:1 match:
// measured on a 1:1 scene with `scale_ref` slightly off, the 1:1 pass scores 1.0000 and
// the x1.02 resample 0.6342, and adopting the resample moved the click point. On an
// exact tie between two passing passes the 1:1 result wins: the evidence is equally
// good, without resampling artefacts, and its coordinates live in the space the script
// author measured the template out of.
func chooseMatch(d MatchDetail, err error, nd MatchDetail, nerr error) (MatchDetail, error) {
	switch {
	case nerr == nil && err != nil:
		// Only the resample clears the threshold: it is the sole pass allowed to act.
		return nd, nil
	case nerr == nil && err == nil:
		// Both clear: act on the better hypothesis; a tie keeps 1:1 (see comment).
		if nd.Score > d.Score {
			return nd, nil
		}
		return d, nil
	case nd.Score > d.Score:
		// Both miss: report the nearer one (detail *and* its error, so the message and
		// the score shown belong to the same pass) — that is the number a threshold is
		// set against when debugging a miss.
		return nd, nerr
	default:
		return d, err
	}
}

// scaleLadder lists the template sizes FindImageAutoScale tries: spaced geometrically
// from autodsl.AutoScaleMin to AutoScaleMax, minus the factors the caller already
// matched at. Those are dropped within 2%, because a resample that rounds to the same
// pixel size is the same pass and would only re-report a score we already have.
func scaleLadder(skip ...float64) []float64 {
	var out []float64
	for f := float64(autodsl.AutoScaleMin); f <= float64(autodsl.AutoScaleMax)*(1+1e-9); f *= autodsl.AutoScaleRatio {
		r := math.Round(f*1000) / 1000
		drop := false
		for _, s := range skip {
			if s > 0 && math.Abs(r-s) <= 0.02*s {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, r)
		}
	}
	return out
}

// FindImageAutoScale searches a ladder of template sizes and keeps the best score, for
// the case scale_ref cannot express: a crop whose *original* frame width is unknown (a
// screenshot of a scaled preview, a copy from another monitor, a phone mirrored at a
// size nobody wrote down). `skip` names the factors the caller already matched at —
// normally 1 and the declared scale — so the sweep adds work instead of repeating it.
//
// Cost is bounded, because a step that never matches runs this on every probe: the
// ladder is ~13 rungs (autodsl.AutoScaleRatio) measured on a coarse grid
// (autodsl.AutoScaleStride), then the winner, its neighbours and four golden-section
// probes inside its bracket at full resolution — about 20 passes over the frame, most of
// them cheap. Measured on the synthetic plate: a sweep costs roughly ten exact passes.
//
// A size that cannot fit the frame is skipped, not an error: the next rung may fit, and
// only "nothing in the band could even be tried" is worth failing the step for. The
// miss error is deliberately NOT an errPermanentMatch — it is a score, and the poller is
// allowed to keep asking on the next frame.
//
// The returned MatchDetail carries the winning Scale, which is the number a script
// author pins as scale_ref once the answer stops changing.
func FindImageAutoScale(haystack, needle image.Image, threshold float64, skip ...float64) (MatchDetail, error) {
	return autoScaleSearch(haystack, needle, threshold, skip, nil)
}

// ScaleProbe is one measurement of the auto-scale search: the template resampled by
// Scale, matched against the frame, and what the score was made of. Coarse says the
// number came from the ladder's coarse grid (a ranking, cheap) rather than a
// full-resolution pass (a decision), which is the difference between "a size near
// here" and "click here".
type ScaleProbe struct {
	Scale  float64 `json:"scale_f"`
	Score  float64 `json:"score"`
	Colour float64 `json:"colour_score"`
	Corr   float64 `json:"correlation_score"`
	// X, Y is the centre of the match in frame space — where a click would land.
	X      int  `json:"x_center"`
	Y      int  `json:"y_center"`
	Coarse bool `json:"coarse,omitempty"` // measured on the coarse grid
	Fits   bool `json:"fits,omitempty"`   // the size could exist in this frame at all
	// RenderedW/RenderedH: the pixel size the template actually became at that factor.
	// Two factors a few percent apart often render to the same size, which is why the
	// report lists sizes rather than factors, and why `template-check` says
	// "the size actually tried" next to the factor.
	RenderedW int `json:"rendered_w"`
	RenderedH int `json:"rendered_h"`
}

// FindImageAutoScaleTrace is FindImageAutoScale plus every size it measured, which is
// what `zen-cap template-check` prints so a script author can see the shape of the
// score-vs-size curve instead of one number.
func FindImageAutoScaleTrace(haystack, needle image.Image, threshold float64, skip []float64) (MatchDetail, []ScaleProbe, error) {
	var trace []ScaleProbe
	d, err := autoScaleSearch(haystack, needle, threshold, skip, &trace)
	return d, trace, err
}

func autoScaleSearch(haystack, needle image.Image, threshold float64, skip []float64, trace *[]ScaleProbe) (MatchDetail, error) {
	record := func(p ScaleProbe) {
		if trace != nil {
			*trace = append(*trace, p)
		}
	}

	// measure resamples the template by f and matches it. A false second value means f
	// is a size this frame cannot hold — the pre-allocation guard of checkScale still
	// runs before any resample exists (AGENTS.md), it just does not end the search here.
	measure := func(f float64, coarse bool) (MatchDetail, bool) {
		stride := 0
		if coarse {
			stride = autodsl.AutoScaleStride
		}
		if !(f > 0) {
			record(ScaleProbe{Scale: f, Fits: false})
			return MatchDetail{}, false
		}
		if err := checkScale(haystack, needle, f); err != nil {
			record(ScaleProbe{Scale: f, Fits: false, Coarse: coarse})
			return MatchDetail{}, false
		}
		scaled := scaleImage(needle, f)
		d, _ := findImage(haystack, scaled, 0, stride)
		d.Scale = f
		sb := scaled.Bounds()
		record(ScaleProbe{Scale: f, Score: d.Score, Colour: d.ColourScore, Corr: d.Correlation,
			X: d.X, Y: d.Y, Coarse: coarse, Fits: true, RenderedW: sb.Dx(), RenderedH: sb.Dy()})
		return d, true
	}

	// fits/scores are parallel slices in ladder order: the neighbour of the winning rung
	// is the bracket the true size is inside, so those indices must never be confused
	// with the extra measurements the refinement adds.
	var fits []float64
	var cands []MatchDetail
	for _, f := range scaleLadder(skip...) {
		if d, ok := measure(f, true); ok {
			fits = append(fits, f)
			cands = append(cands, d)
		}
	}
	if len(fits) == 0 {
		hb := haystack.Bounds()
		return MatchDetail{Scale: 1}, fmt.Errorf("no template size in %.2f..%.2f fits the %dx%d frame: the crop is too big for the area being searched",
			autodsl.AutoScaleMin, autodsl.AutoScaleMax, hb.Dx(), hb.Dy())
	}
	bestIdx := func() int {
		b := 0
		for i := range cands {
			if cands[i].Score > cands[b].Score {
				b = i
			}
		}
		return b
	}

	// The rung the coarse grid likes best is a starting point, not the answer: the rungs
	// are AutoScaleRatio apart and the score curve is steep (AGENTS.md: 0.05 off the
	// right factor costs more than 0.2 of score), so the peak between two rungs is
	// searched for. Two stages, both at full resolution, because they decide the click:
	// the winner's neighbours (the coarse grid can rank adjacent sizes wrongly), then a
	// golden-section search inside the bracket the winner sits in.
	w := bestIdx()
	lo, hi := fits[w]/autodsl.AutoScaleRatio, fits[w]*autodsl.AutoScaleRatio
	if w > 0 {
		lo = fits[w-1]
	}
	if w+1 < len(fits) {
		hi = fits[w+1]
	}
	consider := func(f float64) float64 {
		d, ok := measure(f, false)
		if !ok {
			return -1
		}
		cands = append(cands, d)
		return d.Score
	}
	for _, i := range []int{w - 1, w, w + 1} {
		if i >= 0 && i < len(fits) {
			consider(fits[i])
		}
	}
	const phi = 0.6180339887
	c, dd := lo+(1-phi)*(hi-lo), lo+phi*(hi-lo)
	fc, fd := consider(c), consider(dd)
	for i := 0; i < 3; i++ {
		if fc >= fd {
			hi, dd, fd = dd, c, fc
			c = lo + (1-phi)*(hi-lo)
			fc = consider(c)
		} else {
			lo, c, fc = c, dd, fd
			dd = lo + phi*(hi-lo)
			fd = consider(dd)
		}
	}

	best := cands[bestIdx()]
	if best.Score < threshold {
		return best, fmt.Errorf("best match score %.4f at template scale x%.3f is below threshold %.4f (colour %.4f, correlation %.4f)",
			best.Score, best.Scale, threshold, best.ColourScore, best.Correlation)
	}
	return best, nil
}

// The former local 4.0 resample bound is gone: the value is single-sourced in
// pkg/autodsl/consts.go as MaxScaleFactor (checkScale and scaleImage below use
// it directly — no local copy).

// checkScale reports whether a resample is plausible: within autodsl.MaxScaleFactor
// of 1:1, at least a pixel on each axis, and small enough to fit the frame it will
// be searched in. It is checked *before* the resample exists, so an impossible
// request costs nothing. Every rejection is a permanent one (see errPermanentMatch):
// the same factor fails the same way on the next frame.
func checkScale(haystack, needle image.Image, f float64) error {
	// The negated form is deliberate: every comparison against NaN is false, so the
	// usual `f < lo || f > hi` test lets NaN through, and a MatchDetail.Scale of NaN
	// makes json.Marshal of the step data fail ("could not encode step data").
	if !(f >= 1/autodsl.MaxScaleFactor && f <= autodsl.MaxScaleFactor) {
		return permanentMatchErrf("template scale %.3f is outside %.2f..%.2f: check scale_ref", f, 1/autodsl.MaxScaleFactor, autodsl.MaxScaleFactor)
	}
	nb := needle.Bounds()
	// Compare the size scaleImage will actually produce: it rounds, so a 100 px template
	// at f=1.004 becomes exactly 100 px and fits a 100 px frame; refusing it on the
	// unrounded 100.4 was a false "does not fit".
	nw := int(math.Round(float64(nb.Dx()) * f))
	nh := int(math.Round(float64(nb.Dy()) * f))
	if nw < 1 || nh < 1 {
		return permanentMatchErrf("template scaled by %.3f would be %dx%d px", f, nw, nh)
	}
	hb := haystack.Bounds()
	// Fit is per axis: a template wider than the frame can never be found, and accepting it
	// wastes a resample plus a full scan. Comparing areas instead let a 351x94 template
	// "fit" a 300x200 frame.
	if nw > hb.Dx() || nh > hb.Dy() {
		return permanentMatchErrf("template scaled by %.3f (%dx%d) does not fit the %dx%d frame", f, nw, nh, hb.Dx(), hb.Dy())
	}
	return nil
}

// scaleImage resamples an image by f, preserving the alpha channel so a masked template
// stays masked. Callers screen f with checkScale first.
func scaleImage(src image.Image, f float64) image.Image {
	b := src.Bounds()
	if !(1/autodsl.MaxScaleFactor <= f && f <= autodsl.MaxScaleFactor) {
		// Last line of defence: never allocate on a factor nobody vetted.
		f = 1
	}
	nw := int(math.Round(float64(b.Dx()) * f))
	nh := int(math.Round(float64(b.Dy()) * f))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	if f < 1 {
		// Minify: box-average. An interpolator without a pre-filter (CatmullRom) aliases when
		// shrinking, and at template sizes that is not subtle — on the pre-area-weighted
		// matcher the plate was found at the right pixel but scored 0.67 where the
		// whole-pixel average scored 0.94 (old arithmetic; not re-derivable from the files
		// in this repo). The current average is pinned by TestAreaScaleIsAreaWeighted.
		return areaScale(src, b, dst)
	}
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

// areaScale box-averages src's rectangle into dst: every destination pixel takes the
// area-weighted mean of the source pixels its rectangle covers, fractional edge rows and
// columns included. That keeps thin strokes readable when a template is shrunk, which an
// interpolation without a pre-filter does not.
//
// The whole-pixel bins this used to use were an honest attempt at the same idea, but
// integer division made every bin start at its leading edge: on a 0..60 ramp rescaled
// 7->4 they produced [0,15,35,55] where the true area averages are [4.3,21.4,38.6,55.7]
// — up to 6/255 off and biased toward the leading edge. The weights below make the name
// true, and the difference is measurable, not just nominal: on the f=0.7 scene in
// TestFindImageScaledMatchesAcrossMirrorSizes the resampled template scores 0.9920 with
// area weights where the whole-pixel bins scored 0.9862 (the biased bins are also what
// the test *scenes* are made with, so a consistent bias partly cancelled there).
func areaScale(src image.Image, b image.Rectangle, dst *image.RGBA) *image.RGBA {
	sa := toRGBA(src, b)
	sb, db := sa.Bounds(), dst.Bounds()
	// Source pixels covered per destination pixel, per axis.
	sxf := float64(sb.Dx()) / float64(db.Dx())
	syf := float64(sb.Dy()) / float64(db.Dy())
	for y := db.Min.Y; y < db.Max.Y; y++ {
		// The source rows this destination row covers, in float source coordinates.
		ry0 := float64(sb.Min.Y) + float64(y-db.Min.Y)*syf
		// The trailing edge is clamped to the source: n*(m/float64(n)) is not reliably m
		// in float64, and an overshoot of 4e-15 makes ceil() admit one row PAST the source.
		ry1 := math.Min(float64(sb.Min.Y)+float64(y-db.Min.Y+1)*syf, float64(sb.Max.Y))
		for x := db.Min.X; x < db.Max.X; x++ {
			rx0 := float64(sb.Min.X) + float64(x-db.Min.X)*sxf
			rx1 := math.Min(float64(sb.Min.X)+float64(x-db.Min.X+1)*sxf, float64(sb.Max.X))
			var r, g, bl, al, wsum float64
			// A row/column is included only where its coverage weight is positive, and
			// the loop bounds refuse the row past the source even if a float edge ever
			// escaped the clamp above.
			for sy := int(math.Floor(ry0)); sy < int(math.Ceil(ry1)) && sy < sb.Max.Y; sy++ {
				wy := math.Min(ry1, float64(sy+1)) - math.Max(ry0, float64(sy))
				if wy <= 0 {
					continue
				}
				for sx := int(math.Floor(rx0)); sx < int(math.Ceil(rx1)) && sx < sb.Max.X; sx++ {
					wx := math.Min(rx1, float64(sx+1)) - math.Max(rx0, float64(sx))
					w := wx * wy
					if w <= 0 {
						continue
					}
					c := sa.PixOffset(sx, sy)
					r += float64(sa.Pix[c]) * w
					g += float64(sa.Pix[c+1]) * w
					bl += float64(sa.Pix[c+2]) * w
					al += float64(sa.Pix[c+3]) * w
					wsum += w
				}
			}
			o := dst.PixOffset(x, y)
			if wsum <= 0 {
				// Unreachable while f <= 1 (every destination pixel then covers at least
				// one source pixel). Dividing by zero would paint NaN, which quantizes to a
				// wrong colour instead of saying anything.
				continue
			}
			dst.Pix[o] = quantizeChannel(r / wsum)
			dst.Pix[o+1] = quantizeChannel(g / wsum)
			dst.Pix[o+2] = quantizeChannel(bl / wsum)
			dst.Pix[o+3] = quantizeChannel(al / wsum)
		}
	}
	return dst
}

// quantizeChannel rounds a weighted channel mean back to 8-bit, clamped: a weighted
// mean of values in [0,255] can only leave that range by float epsilon.
func quantizeChannel(v float64) uint8 {
	if v < 0 {
		v = 0
	}
	if v > 255 {
		v = 255
	}
	return uint8(math.Round(v))
}

// toRGBA returns src as an *image.RGBA with the same bounds, copying when it has to, so the
// pixel loops above can index directly.
func toRGBA(src image.Image, b image.Rectangle) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok {
		return rgba
	}
	out := image.NewRGBA(b)
	draw.Draw(out, b, src, b.Min, draw.Src)
	return out
}

func FindImageDetail(haystack, needle image.Image, threshold float64) (MatchDetail, error) {
	return findImage(haystack, needle, threshold, 0)
}

// findImage is the matcher. stride > 0 forces the coarse pass's grid step; 0 keeps the
// historical size-based choice (1, or 3 above 500 px on either axis). The auto-scale
// sweep passes AutoScaleStride: ranking candidate template sizes does not need the
// exact pixel, and the whole ladder has to fit inside one probe's budget.
func findImage(haystack, needle image.Image, threshold float64, stride int) (MatchDetail, error) {
	hBounds := haystack.Bounds()
	nBounds := needle.Bounds()

	hW, hH := hBounds.Dx(), hBounds.Dy()
	nW, nH := nBounds.Dx(), nBounds.Dy()

	if nW > hW || nH > hH {
		return MatchDetail{}, fmt.Errorf("needle image is larger than haystack image")
	}

	var best MatchDetail

	// 1. Pre-extract non-transparent needle pixels
	pixels, st := extractNeedle(needle)
	if len(pixels) == 0 {
		return best, fmt.Errorf("needle image is fully transparent")
	}

	rgbaHaystack, isRGBA := haystack.(*image.RGBA)
	maxPotentialSAD := float64(255 * 3 * len(pixels))

	step := stride
	if step == 0 {
		step = 1
		// Performance optimization: downsample/skip steps for larger haystacks to find coarse match
		if hW > 500 || hH > 500 {
			step = 3
		}
	}

	// The coarse pass keeps its best few distinct positions, not only the single
	// winner: the winner is chosen by colour, and a flat panel can beat the real
	// button on colour alone. Correlation then decides between them.
	spacing := nW / 2
	if nH/2 > spacing {
		spacing = nH / 2
	}
	if spacing < 2 {
		spacing = 2
	}
	var cands candidateSet

	bestX, bestY := 0, 0
	bestScore := math.MaxFloat64 // lower score is better

	// Coarse pass
	for y := 0; y <= hH-nH; y += step {
		for x := 0; x <= hW-nW; x += step {
			score := computeSAD(rgbaHaystack, isRGBA, haystack, pixels, x, y, bestScore)
			if score < bestScore {
				bestScore = score
				bestX, bestY = x, y
			}
			// Bookkeeping is only worth its cost for a candidate that can still win
			// after re-scoring; most positions are refused here on the cheap.
			if score <= bestScore*rescoreFactor+1 {
				cands.add(x, y, score, rescoreCandidates, spacing)
			}
		}
	}

	// Fine pass around the best candidate
	if step > 1 {
		fx, fy, fs := refineSAD(rgbaHaystack, isRGBA, haystack, pixels, bestX, bestY, step, bestScore, hW, hH, nW, nH)
		bestX, bestY, bestScore = fx, fy, fs
	}
	cands.add(bestX, bestY, bestScore, rescoreCandidates, 0)

	// 2. Re-score the survivors: land on the exact pixel, then correlate.
	finalBest := -1.0
	for i := range cands.items {
		c := &cands.items[i]
		if c.sad > bestScore*rescoreFactor+1 {
			continue // hopeless on colour alone; correlation will not save it
		}
		cx, cy, cs := refineSAD(rgbaHaystack, isRGBA, haystack, pixels, c.x, c.y, step, c.sad, hW, hH, nW, nH)
		colour := 1.0 - cs/maxPotentialSAD

		d := MatchDetail{X: cx + nW/2, Y: cy + nH/2, ColourScore: colour, TemplateStdDev: st.stdDev}
		if st.structured {
			corr, pStd := correlation(rgbaHaystack, isRGBA, haystack, pixels, st, cx, cy)
			d.Correlation = corr
			d.PatchStdDev = pStd
			d.CorrelationUsed = true
			d.Score = d.ColourScore * (corrFloor + (1-corrFloor)*clamp01((corr-corrZero)/(corrFull-corrZero)))
		} else {
			// Nothing to correlate: keep the historical colour-only score instead of
			// refusing every position.
			d.Score = colour
		}

		if d.Score > finalBest {
			finalBest = d.Score
			best = d
		}
	}

	if finalBest < 0 {
		return best, fmt.Errorf("no candidate position found (region too small?)")
	}

	if best.Score < threshold {
		return best, fmt.Errorf("best match score %.4f is below threshold %.4f (colour %.4f, correlation %.4f)",
			best.Score, threshold, best.ColourScore, best.Correlation)
	}

	return best, nil
}

// extractNeedle flattens the template to the pixels that take part in the search
// (transparent pixels are skipped) and pre-computes the correlation statistics.
func extractNeedle(needle image.Image) ([]needlePixel, *needleStats) {
	nBounds := needle.Bounds()
	nW, nH := nBounds.Dx(), nBounds.Dy()

	pixels := make([]needlePixel, 0, nW*nH)
	for y := 0; y < nH; y++ {
		for x := 0; x < nW; x++ {
			c := needle.At(nBounds.Min.X+x, nBounds.Min.Y+y)
			r, g, b, a := c.RGBA()
			if a == 0 {
				continue
			}
			pixels = append(pixels, needlePixel{
				x: x,
				y: y,
				r: float64(r >> 8),
				g: float64(g >> 8),
				b: float64(b >> 8),
			})
		}
	}

	st := &needleStats{dev: make([]float64, 3*len(pixels))}
	var sum [3]float64
	for i := range pixels {
		sum[0] += pixels[i].r
		sum[1] += pixels[i].g
		sum[2] += pixels[i].b
	}
	n := float64(len(pixels))
	for ch := 0; ch < 3; ch++ {
		st.mean[ch] = sum[ch] / n
	}
	var sq [3]float64
	for i := range pixels {
		vals := [3]float64{pixels[i].r, pixels[i].g, pixels[i].b}
		for ch, v := range vals {
			d := v - st.mean[ch]
			st.dev[3*i+ch] = d
			sq[ch] += d * d
			st.norm += d * d
		}
	}
	for ch := 0; ch < 3; ch++ {
		st.stdDev += math.Sqrt(sq[ch] / n)
	}
	st.stdDev /= 3
	st.norm = math.Sqrt(st.norm)
	st.structured = st.stdDev >= minStructuredStd
	return pixels, st
}

// correlation returns the zero-mean normalised cross-correlation of the template
// against the haystack patch at (x0,y0) and the patch's own standard deviation.
// A flat patch has no variance, so the correlation is 0: it is no evidence of
// being the template, however close its average colour is.
func correlation(haystack *image.RGBA, isRGBA bool, fallback image.Image, pixels []needlePixel, st *needleStats, x0, y0 int) (float64, float64) {
	n := float64(len(pixels))

	read := func(i int) (float64, float64, float64) {
		if isRGBA {
			o := haystack.PixOffset(x0+pixels[i].x, y0+pixels[i].y)
			if o+2 >= len(haystack.Pix) {
				return 0, 0, 0
			}
			return float64(haystack.Pix[o]), float64(haystack.Pix[o+1]), float64(haystack.Pix[o+2])
		}
		r, g, b, _ := fallback.At(x0+pixels[i].x, y0+pixels[i].y).RGBA()
		return float64(r >> 8), float64(g >> 8), float64(b >> 8)
	}

	var sum [3]float64
	for i := range pixels {
		r, g, b := read(i)
		sum[0] += r
		sum[1] += g
		sum[2] += b
	}
	var pMean [3]float64
	for ch := 0; ch < 3; ch++ {
		pMean[ch] = sum[ch] / n
	}

	var num, pSq, tSq float64
	for i := range pixels {
		r, g, b := read(i)
		pd := [3]float64{r - pMean[0], g - pMean[1], b - pMean[2]}
		vals := [3]float64{r, g, b}
		for ch := range vals {
			pSq += pd[ch] * pd[ch]
			td := st.dev[3*i+ch]
			tSq += td * td
			num += td * pd[ch]
		}
	}
	if pSq <= 0 || tSq <= 0 {
		return 0, 0
	}
	// pSq is summed over all three channels, so this is the per-channel std.
	return num / math.Sqrt(pSq*tSq), math.Sqrt(pSq / (3 * n))
}

// refineSAD searches the (2r+1)^2 neighbourhood of (x0,y0) for the lowest colour
// distance so a candidate picked on a coarse grid lands on the exact pixel.
func refineSAD(haystack *image.RGBA, isRGBA bool, fallback image.Image, pixels []needlePixel, x0, y0, r int, bound float64, hW, hH, nW, nH int) (int, int, float64) {
	bx, by, bs := x0, y0, math.MaxFloat64
	for y := y0 - r; y <= y0+r; y++ {
		for x := x0 - r; x <= x0+r; x++ {
			if x < 0 || y < 0 || x > hW-nW || y > hH-nH {
				continue
			}
			s := computeSAD(haystack, isRGBA, fallback, pixels, x, y, bs)
			if s < bs {
				bs = s
				bx, by = x, y
			}
		}
	}
	if bs > bound {
		return x0, y0, bound
	}
	return bx, by, bs
}

type candidate struct {
	x, y int
	sad  float64
}

// candidateSet is a bounded, spacing-enforced list of the best positions so far.
type candidateSet struct {
	items []candidate
}

func (c *candidateSet) add(x, y int, sad float64, max, spacing int) {
	for i := range c.items {
		dx, dy := c.items[i].x-x, c.items[i].y-y
		if dx < 0 {
			dx = -dx
		}
		if dy < 0 {
			dy = -dy
		}
		if dx < spacing && dy < spacing {
			if sad < c.items[i].sad {
				c.items[i] = candidate{x, y, sad}
			}
			return
		}
	}
	if len(c.items) < max {
		c.items = append(c.items, candidate{x, y, sad})
		return
	}
	worst := 0
	for i := range c.items {
		if c.items[i].sad > c.items[worst].sad {
			worst = i
		}
	}
	if sad < c.items[worst].sad {
		c.items[worst] = candidate{x, y, sad}
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func computeSAD(haystack *image.RGBA, isRGBA bool, fallback image.Image, pixels []needlePixel, startX, startY int, currentBest float64) float64 {
	var totalDiff float64
	if isRGBA {
		for i := range pixels {
			p := &pixels[i]
			offset := haystack.PixOffset(startX+p.x, startY+p.y)
			if offset+2 >= len(haystack.Pix) {
				continue
			}
			hr := float64(haystack.Pix[offset])
			hg := float64(haystack.Pix[offset+1])
			hb := float64(haystack.Pix[offset+2])

			diff := math.Abs(p.r-hr) + math.Abs(p.g-hg) + math.Abs(p.b-hb)
			totalDiff += diff

			// Early exit
			if totalDiff >= currentBest {
				return totalDiff
			}
		}
	} else {
		for i := range pixels {
			p := &pixels[i]
			hc := fallback.At(startX+p.x, startY+p.y)
			hr, hg, hb, _ := hc.RGBA()

			hRed, hGreen, hBlue := float64(hr>>8), float64(hg>>8), float64(hb>>8)

			diff := math.Abs(p.r-hRed) + math.Abs(p.g-hGreen) + math.Abs(p.b-hBlue)
			totalDiff += diff

			// Early exit
			if totalDiff >= currentBest {
				return totalDiff
			}
		}
	}
	return totalDiff
}

type OCRPoint struct {
	X int `json:"X"`
	Y int `json:"Y"`
}

type OCRBounds struct {
	Min OCRPoint `json:"Min"`
	Max OCRPoint `json:"Max"`
}

type FullOCRResult struct {
	Text       string    `json:"Text"`
	Confidence float32   `json:"Confidence"`
	Bounds     OCRBounds `json:"Bounds"`
}

type fullRecognizeResponse struct {
	Results []FullOCRResult `json:"results"`
	Error   string          `json:"error,omitempty"`
}

// FindTextWithBounds queries the OCR server to locate target text and returns center coordinates, bounds, and confidence.
func FindTextWithBounds(img image.Image, ocrAddr, lang, model, targetText string) (int, int, OCRBounds, float64, error) {
	resolvedAddr, err := capture.EnsureOCRServer(ocrAddr)
	if err != nil {
		return 0, 0, OCRBounds{}, 0, fmt.Errorf("OCR server check failed: %w", err)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return 0, 0, OCRBounds{}, 0, fmt.Errorf("failed to encode PNG: %w", err)
	}

	var ocrParams []string
	var recParams []string
	if model != "" {
		ocrParams = append(ocrParams, fmt.Sprintf("model=%s", url.QueryEscape(model)))
	}
	if lang != "" {
		ocrParams = append(ocrParams, fmt.Sprintf("lang=%s", url.QueryEscape(lang)))
		recParams = append(recParams, fmt.Sprintf("lang=%s", url.QueryEscape(lang)))
	}

	ocrQuery := ""
	if len(ocrParams) > 0 {
		ocrQuery = "?" + strings.Join(ocrParams, "&")
	}
	recQuery := ""
	if len(recParams) > 0 {
		recQuery = "?" + strings.Join(recParams, "&")
	}

	endpoints := []string{
		fmt.Sprintf("%s/ocr%s", strings.TrimSuffix(resolvedAddr, "/"), ocrQuery),
		fmt.Sprintf("%s/recognize%s", strings.TrimSuffix(resolvedAddr, "/"), recQuery),
	}

	var resp *http.Response
	var lastErr error

	for _, ep := range endpoints {
		bufReader := bytes.NewReader(buf.Bytes())
		resp, err = http.Post(ep, "image/png", bufReader)
		if err == nil && resp.StatusCode == http.StatusOK {
			break
		}
		if err == nil {
			resp.Body.Close()
		}
		lastErr = err
	}

	if resp == nil || resp.StatusCode != http.StatusOK {
		return 0, 0, OCRBounds{}, 0, fmt.Errorf("OCR server request failed: %v", lastErr)
	}
	defer resp.Body.Close()

	var ocrResp fullRecognizeResponse
	if err := json.NewDecoder(resp.Body).Decode(&ocrResp); err != nil {
		return 0, 0, OCRBounds{}, 0, fmt.Errorf("failed to decode response: %w", err)
	}

	if ocrResp.Error != "" {
		return 0, 0, OCRBounds{}, 0, fmt.Errorf("OCR server error: %s", ocrResp.Error)
	}

	targetLower := strings.ToLower(targetText)
	for _, res := range ocrResp.Results {
		if strings.Contains(strings.ToLower(res.Text), targetLower) {
			minX, minY := res.Bounds.Min.X, res.Bounds.Min.Y
			maxX, maxY := res.Bounds.Max.X, res.Bounds.Max.Y

			centerX := minX + (maxX-minX)/2
			centerY := minY + (maxY-minY)/2

			return centerX, centerY, res.Bounds, float64(res.Confidence), nil
		}
	}

	return 0, 0, OCRBounds{}, 0, fmt.Errorf("text %q not found in OCR results", targetText)
}

// FindText captures a screenshot and sends it to the OCR server to locate target text.
func FindText(img image.Image, ocrAddr, lang, targetText string) (int, int, float64, error) {
	x, y, _, conf, err := FindTextWithBounds(img, ocrAddr, lang, "", targetText)
	return x, y, conf, err
}

// ParseRegion parses region definitions and returns absolute bounds (x, y, w, h) inside haystack coordinates.
//
// The GRAMMAR and the half-grid arithmetic live in pkg/autodsl
// (ParseRegionSyntax for the names, Region.ToPixels for the uneven halves,
// plan steps 6 and the hardening pass): which names are shorthands, what the
// half-grid coordinates mean, and what counts as an `x,y,w,h` box. What stays
// HERE is everything that needs the haystack: the refusals below and the exact
// error messages the tools and tests quote.
//
// A numeric region that names a box with no intersection with the capture, or a
// non-positive extent, is a script error and is refused here rather than clamped away:
// silently searching a 1 px sliver made a typo'd region cost the whole timeout and
// report "not found", and `region: "0,0,-5,-5"` produced negative crop bounds. A region
// that *partly* overlaps is still clamped to the overlap (CropImage), which is the
// documented behaviour for a box that hangs off one edge.
func ParseRegion(regionStr string, hW, hH int) (int, int, int, int, error) {
	orig := regionStr
	r, err := autodsl.ParseRegionSyntax(regionStr)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	// The uneven-halves rule (left/top half = hW/2, right/bottom = the
	// remainder, so an odd capture has no unreachable edge pixel) is
	// autodsl.Region.ToPixels — the ONE copy, shared with the parity test and
	// step 19's scale card.
	x, y, w, h := r.ToPixels(hW, hH)
	if r.Shorthand {
		return x, y, w, h, nil // the shorthands always land inside the capture
	}
	if w <= 0 || h <= 0 {
		return 0, 0, 0, 0, fmt.Errorf("invalid region %q: extent %dx%d, want positive width and height (capture is %dx%d)", orig, w, h, hW, hH)
	}
	if x >= hW || y >= hH || x+w <= 0 || y+h <= 0 {
		return 0, 0, 0, 0, fmt.Errorf("invalid region %q: does not intersect the %dx%d capture", orig, hW, hH)
	}
	return x, y, w, h, nil
}

// regionIsWhole reports whether a parsed region covers the entire image, i.e. whether
// cropping it would be the documented no-op that copies a full frame (8.3 MB at
// 1920x1080) to produce a pixel-identical image. `region: FULL` is an alias for leaving
// `region` out, and callers use this to make the alias *be* one.
func regionIsWhole(rx, ry, rw, rh int, b image.Rectangle) bool {
	return rx == 0 && ry == 0 && rw == b.Dx() && rh == b.Dy()
}

// CropImage crops the image to specified boundaries, clamping coordinates to guarantee safe execution.
// It returns a standard (0,0) based image to ensure full compatibility with matching and OCR engines.
func CropImage(img image.Image, rx, ry, rw, rh int) (image.Image, int, int) {
	bounds := img.Bounds()
	hW, hH := bounds.Dx(), bounds.Dy()
	hMinX, hMinY := bounds.Min.X, bounds.Min.Y

	// Clamp coordinates to stay within image bounds safely
	if rx < 0 {
		rx = 0
	}
	if ry < 0 {
		ry = 0
	}
	if rx >= hW {
		rx = hW - 1
	}
	if ry >= hH {
		ry = hH - 1
	}
	if rx+rw > hW {
		rw = hW - rx
	}
	if ry+rh > hH {
		rh = hH - ry
	}

	subRect := image.Rect(hMinX+rx, hMinY+ry, hMinX+rx+rw, hMinY+ry+rh)

	// Always draw into a new (0,0) based image to normalize coordinates
	cropped := image.NewRGBA(image.Rect(0, 0, rw, rh))
	draw.Draw(cropped, cropped.Bounds(), img, subRect.Min, draw.Src)
	return cropped, rx, ry
}
