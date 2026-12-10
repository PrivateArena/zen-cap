package autodsl

import (
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	// The only image format a template is expected in (pkg/automation's
	// decodeTemplate accepts whatever is registered, but every template in
	// this tree — and every file `screenshot`/`save_december_crop.png`-style
	// tooling writes — is a PNG). Registering the decoder is what lets
	// TemplateNaturalSize read a header; a JPEG template is reported as
	// "cannot tell", which is the honest answer, not a wrong one.
	_ "image/png"
)

// scalecheck.go answers the one question the scale card and the lint ask about
// a template: "the number in `scale_ref` against the frame I expect to run at
// — what does the engine make of it?". It is a RESTATEMENT-FREE mirror of
// (*ExecContext).templateScale (pkg/automation/actions.go:1294) for the
// step-level band, plus finder.checkScale's outer resample band and its
// "template must fit the frame" rule for the Reason. The parity is not
// editorial: TestCheckScaleAgreesWithEngine in pkg/automation drives the REAL
// templateScale over a table of inputs and fails when Band disagrees.
//
// There are two bands on purpose (see consts.go): PlausibleScaleMin/Max is what
// a script may ask for, MaxScaleFactor is what the matcher will resample at.
// Anything inside the plausible band is automatically inside the outer one
// (0.4..2.5 ⊂ 0.25..4.0), so the outer band only ever shows up as an ADDITIONAL
// fact on an already-out verdict — which is what Reason is for.

// ScaleVerdict is the answer about one (scale_ref, template, capture) triple.
type ScaleVerdict struct {
	ScaleRef  int
	NaturalW  int // the template's own pixel width; 0 = unknown
	CaptureW  int // the capture width the run is expected to see; 0 = unknown
	RenderedW int // what the matcher will actually search with, in px
	Factor    float64
	// Band is "ok", "out" or "unknown":
	//   unknown — the engine's "match at 1:1" branch (no scale_ref, or no
	//             capture yet), so there is nothing to judge;
	//   ok      — templateScale would return a usable factor and (when the
	//             natural width is known) the result fits the capture;
	//   out     — the step fails at run time with a permanent error.
	Band string
	// Reason names the rule that decided Band, and — when the OUTER
	// (finder.checkScale) band or the fit rule is what would bite — says so.
	Reason string
}

// CheckScale computes what the engine would do with this scale_ref against a
// capture of captureW pixels, for a template that is naturalW pixels wide
// (naturalW may be 0 — the width is only needed for RenderedW and the fit
// rule, never for the band).
//
// scaleRef <= 0 or captureW <= 0 is the engine's own "match at 1:1" branch
// (actions.go: `if scaleRef <= 0 || ctx == nil || ctx.captureW <= 0 { return 1, nil }`),
// which is why it is Band "unknown" and not "ok": there is no factor to check,
// and pretending the factor were 1.0 would hide a missing scale_ref behind a
// green light.
func CheckScale(scaleRef, naturalW, captureW int) ScaleVerdict {
	v := ScaleVerdict{
		ScaleRef:  scaleRef,
		NaturalW:  naturalW,
		CaptureW:  captureW,
		Factor:    1,
		RenderedW: naturalW, // the 1:1 branch resamples nothing
		Band:      "unknown",
	}
	if scaleRef <= 0 || captureW <= 0 {
		switch {
		case scaleRef <= 0 && captureW <= 0:
			v.Reason = fmt.Sprintf("no scale_ref and no capture width: %s matches the template at 1:1", engineTemplateScale)
		case scaleRef <= 0:
			v.Reason = fmt.Sprintf("scale_ref is %d (absent): %s matches at 1:1 whatever the capture width is", scaleRef, engineTemplateScale)
		default:
			v.Reason = fmt.Sprintf("the capture width is unknown: %s matches at 1:1 until the first frame is grabbed", engineTemplateScale)
		}
		return v
	}

	f := float64(captureW) / float64(scaleRef)
	v.Factor = f
	v.RenderedW = int(math.Round(float64(naturalW) * f))

	// The step-level band, in the engine's own words: outside it templateScale
	// returns errPermanentMatch and every poll loop fails fast.
	if f < PlausibleScaleMin || f > PlausibleScaleMax {
		v.Band = "out"
		v.Reason = fmt.Sprintf("factor %.3f is outside the step band %.2f..%.2f: %s fails the step with a permanent error", f, PlausibleScaleMin, PlausibleScaleMax, engineTemplateScale)
		// The negated form is checkScale's (NaN-safe), and the case is real:
		// a factor this far out is outside the matcher's band too, which is a
		// second fact the operator deserves (it says "even if you widen the
		// step band, the resample itself is refused").
		if !(f >= 1/MaxScaleFactor && f <= MaxScaleFactor) {
			v.Reason += fmt.Sprintf("; the outer resample band %.2f..%.2f is violated as well, so finder.checkScale would refuse the resample too", 1/MaxScaleFactor, MaxScaleFactor)
		}
		return v
	}

	v.Band = "ok"
	v.Reason = fmt.Sprintf("factor %.3f is inside %.2f..%.2f", f, PlausibleScaleMin, PlausibleScaleMax)
	// The fit rule (finder.checkScale:217): a template wider than the frame can
	// never be found and is refused permanently, before the scan. Only decidable
	// when the natural width is known. Note the direction of the approximation:
	// a `region:` makes the searched frame SMALLER than captureW, so passing here
	// is not a promise — it is the fit rule's floor, not its ceiling.
	if naturalW > 0 && v.RenderedW > captureW {
		v.Band = "out"
		v.Reason = fmt.Sprintf("the resampled template is %d px wide against a %d px capture: finder.checkScale refuses a template that cannot fit the frame it searches (the outer band %.2f..%.2f is satisfied; the FIT rule is what bites)",
			v.RenderedW, captureW, 1/MaxScaleFactor, MaxScaleFactor)
	}
	return v
}

// engineTemplateScale is how the engine's own step-level helper is named in a
// message, so a lint hint points at a symbol rather than a line number that
// moves.
const engineTemplateScale = "(*ExecContext).templateScale"

// maxTemplateHeaderBytes bounds what TemplateNaturalSize reads: a PNG header is
// a few hundred bytes, and AGENTS.md's OOM precedent means a bounded read is
// the only kind of read. 2 MiB is the plan's InspectTemplate bound (§10 F8);
// the file is not slurped, the reader is a LimitReader over the open file.
const maxTemplateHeaderBytes = 2 << 20

// TemplateNaturalSize reports the pixel size a template file declares, from its
// header only (image.DecodeConfig never allocates the pixels — the same
// discipline as pkg/automation's decodeTemplate). It reads at most
// maxTemplateHeaderBytes, never panics on a hostile file, and returns an error
// NAMING THE PATH whenever it cannot tell, so the caller reports "not checked"
// instead of guessing 0.
//
// Only PNG headers are recognised (that is the one decoder this file imports);
// any other format, a truncated header, a directory or a missing file all come
// back as errors, and it is up to the caller to say "unknown" rather than
// "wrong".
func TemplateNaturalSize(path string) (w, h int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, fmt.Errorf("template %s: %w", path, err)
	}
	defer f.Close()
	cfg, format, err := image.DecodeConfig(io.LimitReader(f, maxTemplateHeaderBytes))
	if err != nil {
		return 0, 0, fmt.Errorf("template %s: cannot read an image header (%v); only PNG headers are recognised here", path, err)
	}
	if format != "png" {
		return 0, 0, fmt.Errorf("template %s: format %q is not png; this reader only knows png headers", path, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, fmt.Errorf("template %s: header declares %dx%d", path, cfg.Width, cfg.Height)
	}
	return cfg.Width, cfg.Height, nil
}

// templateInDir resolves a step's template path the way the engine does
// (pkg/automation's decodeTemplate: an absolute path is used as written, a
// relative one is joined onto the script's directory) and says whether the
// result stays INSIDE baseDir. Nothing outside baseDir is ever opened: F19.
//
// abs is the resolved path when inside reports true; when it is false the
// caller must not touch the filesystem with it.
func templateInDir(baseDir, ref string) (abs string, inside bool) {
	if ref == "" {
		return "", false
	}
	p := ref
	if !filepath.IsAbs(p) {
		if baseDir == "" {
			return "", false
		}
		p = filepath.Join(baseDir, p)
	}
	if baseDir == "" {
		return "", false
	}
	return within(baseDir, p)
}

// within reports whether p is baseDir itself or below it, after cleaning both.
// Comparison is on the cleaned absolute forms, so `a/../b` and `./b` cannot
// fool it, and a sibling named `automationsx` is not "inside automations".
func within(baseDir, p string) (string, bool) {
	base := filepath.Clean(baseDir)
	p = filepath.Clean(p)
	if !filepath.IsAbs(base) {
		// The caller handed a relative directory; make the containment test
		// about the same pair the process would resolve.
		if wd, err := os.Getwd(); err == nil {
			base = filepath.Join(wd, base)
			if !filepath.IsAbs(p) {
				p = filepath.Join(wd, p)
			}
		}
	}
	rel, err := filepath.Rel(base, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return p, true
}
