package automation

import (
	"fmt"
	"image"
	"math"
	"sort"
	"strings"

	"autodsl"
)

// template_check.go is the "why does my template not match" measurement.
//
// A miss has four causes and the run's log shows one number, which is why the usual
// response is to lower the threshold until something clicks: wrong size, wrong content,
// covered by something else, or genuinely absent. This asks the question the other way
// round: measure the crop against one real frame at every size the matcher is willing to
// try, and say which of the four it is.
//
// It deliberately shares the engine's helpers — ParseRegion, CropImage, the scale_ref
// factor arithmetic, FindImageDetail, the auto-scale ladder — so a check cannot disagree
// with the run it is explaining.

// TemplateCheckRow is one measured size: the factor, the score, and where a click would
// have landed (in FRAME space, so the coordinates keep their meaning when a region
// narrowed the search).
type TemplateCheckRow struct {
	ScaleProbe
	Label string `json:"label"`
}

// TemplateCheckReport is the whole measurement of one template against one frame.
type TemplateCheckReport struct {
	FrameW, FrameH                     int
	SearchX, SearchY, SearchW, SearchH int
	Region                             string
	TemplateW, TemplateH               int
	StdDev                             float64
	Structured                         bool
	Threshold                          float64
	Swept                              bool
	Rows                               []TemplateCheckRow
	Best                               TemplateCheckRow
	Found                              bool
	PinScaleRef                        int
	Notes                              []string
}

// CheckTemplate measures needle against one captured frame the way the engine would:
// the region first (same grammar as a step's region:), then 1:1, then the factor
// scaleRef implies against the WHOLE frame width (the same rule templateScale applies),
// then — when sweep is set — the auto-scale ladder.
//
// It measures; it decides nothing a step decides differently. The threshold only chooses
// the wording of the verdict.
func CheckTemplate(frame, needle image.Image, threshold float64, region string, scaleRef int, sweep bool) (TemplateCheckReport, error) {
	fb := frame.Bounds()
	rep := TemplateCheckReport{
		FrameW:    fb.Dx(),
		FrameH:    fb.Dy(),
		SearchX:   fb.Min.X,
		SearchY:   fb.Min.Y,
		SearchW:   fb.Dx(),
		SearchH:   fb.Dy(),
		Region:    region,
		Threshold: threshold,
	}

	search := frame
	offX, offY := 0, 0
	if region != "" {
		rx, ry, rw, rh, err := ParseRegion(region, fb.Dx(), fb.Dy())
		if err != nil {
			return rep, fmt.Errorf("invalid region %q: %w", region, err)
		}
		if !regionIsWhole(rx, ry, rw, rh, fb) {
			search, offX, offY = CropImage(frame, rx, ry, rw, rh)
			rep.SearchX, rep.SearchY = rx+fb.Min.X, ry+fb.Min.Y
			rep.SearchW, rep.SearchH = rw, rh
		}
	}

	nb := needle.Bounds()
	rep.TemplateW, rep.TemplateH = nb.Dx(), nb.Dy()
	if _, st := extractNeedle(needle); st != nil {
		rep.StdDev, rep.Structured = st.stdDev, st.structured
	}

	// measure one factor exactly as a step would, and keep the row.
	measure := func(label string, f float64) TemplateCheckRow {
		row := TemplateCheckRow{Label: label, ScaleProbe: ScaleProbe{Scale: f}}
		if err := checkScale(search, needle, f); err != nil {
			// The size cannot exist in this frame: the honest answer is a row with no
			// score, because "it does not fit" is the reason a step never asks.
			rep.Rows = append(rep.Rows, row)
			return row
		}
		scaled := scaleImage(needle, f)
		sb := scaled.Bounds()
		d, _ := FindImageDetail(search, scaled, 0)
		row.Score, row.Colour, row.Corr = d.Score, d.ColourScore, d.Correlation
		row.X, row.Y = d.X+offX, d.Y+offY
		row.Fits = true
		row.RenderedW, row.RenderedH = sb.Dx(), sb.Dy()
		rep.Rows = append(rep.Rows, row)
		return row
	}

	factors := []float64{1}
	best := measure("1:1", 1)
	if scaleRef > 0 {
		f := float64(fb.Dx()) / float64(scaleRef)
		if f < autodsl.PlausibleScaleMin || f > autodsl.PlausibleScaleMax {
			rep.Notes = append(rep.Notes, fmt.Sprintf(
				"scale_ref %d against a %d px frame means x%.3f, outside the %.2f..%.2f band the engine refuses: such a step fails as a script error instead of searching",
				scaleRef, fb.Dx(), f, autodsl.PlausibleScaleMin, autodsl.PlausibleScaleMax))
		} else {
			row := measure(fmt.Sprintf("scale_ref %d", scaleRef), f)
			factors = append(factors, f)
			if row.Score > best.Score {
				best = row
			}
		}
	}

	if sweep {
		d, trace, err := FindImageAutoScaleTrace(search, needle, threshold, factors)
		// A miss is the measurement, not a failure, so only "nothing in the band could
		// even be tried" — the case that leaves no trace — comes back as an error.
		if err != nil && len(trace) == 0 {
			return rep, err
		}
		rep.Swept = true
		for _, p := range trace {
			p.X, p.Y = p.X+offX, p.Y+offY
			label := "ladder"
			switch {
			case !p.Fits:
				label = "too big"
			case !p.Coarse:
				label = "refined"
			}
			rep.Rows = append(rep.Rows, TemplateCheckRow{Label: label, ScaleProbe: p})
		}
		if d.Scale > 0 && d.Score > best.Score {
			sb := scaleImage(needle, d.Scale).Bounds()
			best = TemplateCheckRow{Label: "best", ScaleProbe: ScaleProbe{
				Scale: d.Scale, Score: d.Score, Colour: d.ColourScore, Corr: d.Correlation,
				X: d.X + offX, Y: d.Y + offY, Fits: true, RenderedW: sb.Dx(), RenderedH: sb.Dy(),
			}}
		}
	}

	rep.Best = best
	rep.Found = best.Fits && best.Score >= threshold
	// scale_ref is the width of the frame the crop came from, which is what "frame width
	// divided by the winning factor" names back. Worth reporting only when the answer was
	// not 1:1: a 1:1 hit means the crop is already at the live size.
	if best.Scale > 0 && best.Scale != 1 {
		rep.PinScaleRef = int(math.Round(float64(fb.Dx()) / best.Scale))
	}
	rep.Notes = append(rep.Notes, rep.diagnose()...)
	return rep, nil
}

// diagnose turns the measurement into sentences a script author can act on. The order is
// deliberate: the reasons a crop can never work come before the arithmetic.
func (r TemplateCheckReport) diagnose() []string {
	var out []string
	if !r.Structured {
		out = append(out, fmt.Sprintf(
			"the crop carries no structure (per-channel stddev %.2f, under %.1f), so matching falls back to average colour, which cannot tell a button from a panel of the same shade: cut a bigger crop that includes text or an edge",
			r.StdDev, minStructuredStd))
	}
	if r.TemplateW < autodsl.MinTemplateWidth {
		out = append(out, fmt.Sprintf(
			"the crop is %d px wide, under the %d px the lint calls readable: resampling cannot invent detail the encoder threw away, so no size in the band can rescue a crop this small",
			r.TemplateW, autodsl.MinTemplateWidth))
	}
	if r.Found {
		out = append(out, fmt.Sprintf("this step would click (%d,%d) at x%.3f: score %.4f against threshold %.2f",
			r.Best.X, r.Best.Y, r.Best.Scale, r.Best.Score, r.Threshold))
		if r.PinScaleRef > 0 {
			out = append(out, fmt.Sprintf("to stop searching for the size, pin it: scale_ref: %d (keep auto_scale: true if the size really does change between runs)", r.PinScaleRef))
		}
		return out
	}
	switch {
	case r.Best.Score < 0.55:
		out = append(out, fmt.Sprintf(
			"not present: the best score in the band was %.4f, which is the colour of an unrelated patch. This frame does not contain what was cropped: covered by a popup or dialog, scrolled away, or a crop of a different thing",
			r.Best.Score))
	case r.Best.Score < 0.75:
		out = append(out, fmt.Sprintf(
			"weak: %.4f at x%.3f — the colour is similar and the picture is not (correlation %.4f). A similar-looking widget, or the same widget in another state (claimable against already claimed)",
			r.Best.Score, r.Best.Scale, r.Best.Corr))
	default:
		out = append(out, fmt.Sprintf(
			"close: %.4f against %.2f at x%.3f. Right thing, wrong drawing: re-cut the crop from THIS frame (-cut) rather than dropping the threshold under the state that must not be clicked",
			r.Best.Score, r.Threshold, r.Best.Scale))
	}
	if !r.Best.Fits {
		out = append(out, "no size in the band fits the area being searched: a region: makes the frame SMALLER than the capture, so a crop near the region's own size is unfindable there and fine on the whole frame")
	}
	out = append(out, fmt.Sprintf("sizes tried: x%.2f to x%.2f against a %d px search area (rows above)",
		autodsl.AutoScaleMin, autodsl.AutoScaleMax, r.SearchW))
	return out
}

// String renders the report the way the CLI prints it: geometry, the table, the verdict.
func (r TemplateCheckReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "frame: %dx%d   searched: %dx%d at %d,%d", r.FrameW, r.FrameH, r.SearchW, r.SearchH, r.SearchX, r.SearchY)
	if r.Region != "" {
		fmt.Fprintf(&b, " (region %s)", r.Region)
	}
	b.WriteByte('\n')
	fmt.Fprintf(&b, "template: %dx%d   structure stddev %.2f", r.TemplateW, r.TemplateH, r.StdDev)
	if !r.Structured {
		b.WriteString(" (flat: colour-only matching)")
	}
	b.WriteByte('\n')

	// Two rows per size would be noise: factors a few percent apart resample to the same
	// pixel size, which is the whole story for a small crop. So the ladder is listed by
	// the size actually tried, best score first, and the two sizes a script can name
	// (1:1 and the declared scale_ref) always appear.
	fmt.Fprintf(&b, "\n%-14s %7s %10s %8s %8s %8s  %s\n", "size", "scale", "as", "score", "colour", "corr", "click at")
	write := func(row TemplateCheckRow) {
		shape := fmt.Sprintf("%dx%d", row.RenderedW, row.RenderedH)
		if !row.Fits {
			shape = "-"
		}
		if !row.Fits {
			fmt.Fprintf(&b, "%-14s %7.3f %10s %8s %8s %8s  %s\n", row.Label, row.Scale, shape, "-", "-", "-", "does not fit this frame")
			return
		}
		fmt.Fprintf(&b, "%-14s %7.3f %10s %8.4f %8.4f %8.4f  (%d,%d)\n",
			row.Label, row.Scale, shape, row.Score, row.Colour, row.Corr, row.X, row.Y)
	}
	var declared, swept []TemplateCheckRow
	for _, row := range r.Rows {
		switch row.Label {
		case "ladder", "refined", "too big":
			swept = append(swept, row)
		default:
			declared = append(declared, row)
		}
	}
	for _, row := range declared {
		write(row)
	}
	sort.SliceStable(swept, func(i, j int) bool { return swept[i].Score > swept[j].Score })
	seen := map[[2]int]bool{}
	shown := 0
	for _, row := range swept {
		key := [2]int{row.RenderedW, row.RenderedH}
		if !row.Fits || seen[key] {
			continue
		}
		seen[key] = true
		if shown == 6 {
			break
		}
		write(row)
		shown++
	}
	if skipped := len(swept) - shown; skipped > 0 {
		fmt.Fprintf(&b, "%-14s   (%d more sizes measured, all worse)\n", "...", skipped)
	}

	b.WriteByte('\n')
	if r.Found {
		fmt.Fprintf(&b, "verdict: FOUND at x%.3f, score %.4f (threshold %.2f)\n", r.Best.Scale, r.Best.Score, r.Threshold)
	} else {
		fmt.Fprintf(&b, "verdict: NOT FOUND (best %.4f, threshold %.2f)\n", r.Best.Score, r.Threshold)
	}
	for _, n := range r.Notes {
		fmt.Fprintf(&b, "  - %s\n", n)
	}
	return b.String()
}
