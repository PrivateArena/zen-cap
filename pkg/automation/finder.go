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
	X, Y            int
	Score           float64
	ColourScore     float64
	Correlation     float64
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
