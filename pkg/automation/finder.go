package automation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	_ "image/png" // Support PNG loading
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	xdraw "golang.org/x/image/draw"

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
	// `confidence` nor `similarity`.
	defaultImageConfidence = 0.90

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
// million), so the cost is negligible and the reported coordinates are already in capture
// space. scaleRefWidth <= 0 keeps the historical 1:1 behaviour exactly.
func FindImageScaled(haystack, needle image.Image, threshold float64, scale float64) (MatchDetail, error) {
	if scale <= 0 {
		scale = 1
	}
	// Refuse before allocating: a factor that came from a mistake must not resize a
	// template into a 79 GB image and take the machine down.
	if err := checkScale(haystack, needle, scale); err != nil {
		return MatchDetail{Scale: 1}, err
	}
	d, err := FindImageDetail(haystack, needle, threshold)
	d.Scale = 1
	if scale != 1 {
		if nd, nerr := FindImageDetail(haystack, scaleImage(needle, scale), threshold); nerr == nil || nd.Score >= d.Score {
			d, err = nd, nerr
		}
		d.Scale = scale
	}
	return d, err
}

// maxScaleFactor is the widest resample a template may ask for, in either direction. A
// capture more than 4x off is not a resized mirror, it is a wrong number in the script.
const maxScaleFactor = 4.0

// checkScale reports whether a resample is plausible: within maxScaleFactor of 1:1, at
// least a pixel on each axis, and small enough to fit the frame it will be searched in.
// It is checked *before* the resample exists, so an impossible request costs nothing.
func checkScale(haystack, needle image.Image, f float64) error {
	if f < 1/maxScaleFactor || f > maxScaleFactor {
		return fmt.Errorf("template scale %.3f is outside %.2f..%.2f: check scale_ref", f, 1/maxScaleFactor, maxScaleFactor)
	}
	nb := needle.Bounds()
	w, h := float64(nb.Dx())*f, float64(nb.Dy())*f
	if w < 1 || h < 1 {
		return fmt.Errorf("template scaled by %.3f would be %gx%g px", f, w, h)
	}
	hb := haystack.Bounds()
	// Fit is per axis: a template wider than the frame can never be found, and accepting it
	// wastes a resample plus a full scan. Comparing areas instead let a 351x94 template
	// "fit" a 300x200 frame.
	if w > float64(hb.Dx()) || h > float64(hb.Dy()) {
		return fmt.Errorf("template scaled by %.3f (%.0fx%.0f) does not fit the %dx%d frame", f, w, h, hb.Dx(), hb.Dy())
	}
	return nil
}

// scaleImage resamples an image by f, preserving the alpha channel so a masked template
// stays masked. Callers screen f with checkScale first.
func scaleImage(src image.Image, f float64) image.Image {
	b := src.Bounds()
	if !(1/maxScaleFactor <= f && f <= maxScaleFactor) {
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
		// shrinking, and at template sizes that is not subtle — the plate was found at the
		// right pixel but scored 0.67 where an area average scores 0.94.
		return areaScale(src, b, dst)
	}
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Src, nil)
	return dst
}

// areaScale box-averages src's rectangle into dst: every destination pixel takes the mean
// of the whole-pixel source block it lands in. That keeps thin strokes readable when a
// template is shrunk, which an interpolation without a pre-filter does not.
func areaScale(src image.Image, b image.Rectangle, dst *image.RGBA) *image.RGBA {
	sa := toRGBA(src, b)
	sb, db := sa.Bounds(), dst.Bounds()
	for y := db.Min.Y; y < db.Max.Y; y++ {
		// Source rows covered by this destination row.
		y0 := b.Min.Y + (y-db.Min.Y)*sb.Dy()/db.Dy()
		y1 := b.Min.Y + (y-db.Min.Y+1)*sb.Dy()/db.Dy()
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for x := db.Min.X; x < db.Max.X; x++ {
			x0 := b.Min.X + (x-db.Min.X)*sb.Dx()/db.Dx()
			x1 := b.Min.X + (x-db.Min.X+1)*sb.Dx()/db.Dx()
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, bl, al, n uint32
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					c := sa.PixOffset(sx, sy)
					r += uint32(sa.Pix[c])
					g += uint32(sa.Pix[c+1])
					bl += uint32(sa.Pix[c+2])
					al += uint32(sa.Pix[c+3])
					n++
				}
			}
			o := dst.PixOffset(x, y)
			dst.Pix[o] = uint8(r / n)
			dst.Pix[o+1] = uint8(g / n)
			dst.Pix[o+2] = uint8(bl / n)
			dst.Pix[o+3] = uint8(al / n)
		}
	}
	return dst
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

	// Performance optimization: downsample/skip steps for larger haystacks to find coarse match
	step := 1
	if hW > 500 || hH > 500 {
		step = 3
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
func ParseRegion(regionStr string, hW, hH int) (int, int, int, int, error) {
	regionStr = strings.TrimSpace(strings.ToUpper(regionStr))
	switch regionStr {
	case "FULL", "SCREEN":
		// Documented since the start as "full"; it used to fall through to the
		// x,y,w,h parser and fail with a strconv error.
		return 0, 0, hW, hH, nil
	case "TL":
		return 0, 0, hW / 2, hH / 2, nil
	case "TR":
		return hW / 2, 0, hW / 2, hH / 2, nil
	case "BL":
		return 0, hH / 2, hW / 2, hH / 2, nil
	case "BR":
		return hW / 2, hH / 2, hW / 2, hH / 2, nil
	case "HL":
		return 0, 0, hW / 2, hH, nil
	case "HR":
		return hW / 2, 0, hW / 2, hH, nil
	case "HT":
		return 0, 0, hW, hH / 2, nil
	case "HB":
		return 0, hH / 2, hW, hH / 2, nil
	}

	// Try parsing "x,y,w,h" format
	parts := strings.Split(regionStr, ",")
	if len(parts) == 4 {
		var x, y, w, h int
		var err error
		if x, err = strconv.Atoi(strings.TrimSpace(parts[0])); err != nil {
			return 0, 0, 0, 0, err
		}
		if y, err = strconv.Atoi(strings.TrimSpace(parts[1])); err != nil {
			return 0, 0, 0, 0, err
		}
		if w, err = strconv.Atoi(strings.TrimSpace(parts[2])); err != nil {
			return 0, 0, 0, 0, err
		}
		if h, err = strconv.Atoi(strings.TrimSpace(parts[3])); err != nil {
			return 0, 0, 0, 0, err
		}
		return x, y, w, h, nil
	}

	return 0, 0, 0, 0, fmt.Errorf("invalid region format: %q", regionStr)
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
