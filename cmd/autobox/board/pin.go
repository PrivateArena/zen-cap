package board

import (
	"errors"
	"fmt"
	"image"
	"math"

	"autodsl"
)

// maxScaleFactor/minScaleFactor are the engine's own refusal band, forwarded
// from pkg/autodsl/consts.go (MaxScaleFactor, plan step 6): checkScale
// (pkg/automation/finder.go) rejects any resample factor outside
// [1/maxScaleFactor, maxScaleFactor]. The fixture refuses the *same* band in
// ResolveRender so an out-of-band pin is a loud error at pin time instead of
// a permanent errPermanentMatch inside the engine later (FM3/FM17).
const (
	maxScaleFactor = autodsl.MaxScaleFactor
	minScaleFactor = 1.0 / maxScaleFactor
)

// plausibleScaleMin/plausibleScaleMax are the ENGINE's *step-level* band,
// forwarded from pkg/autodsl/consts.go (PlausibleScaleMin/Max, plan step 6):
//
//	PlausibleScaleMin = 0.4
//	PlausibleScaleMax = 2.5
//
// and ExecContext.templateScale (actions.go:1301 — the function run.go's
// scale path calls) rejects any factor outside it as a PERMANENT script error
// (errPermanentMatch: every frame computes the same wrong factor, so the poll
// loop fails fast rather than retrying). That refusal — not the wider matcher
// band above — is what ViewPin.engine_scale_in_band means (§4.3: "false => the
// engine WILL refuse (pkg/autodsl/consts.go)"), so it is the band the field is
// computed against. The two bands are NESTED (0.25..4.0 ⊃ 0.4..2.5), which is
// why the pin-time 400 (checkBand) and this flag can disagree: a factor of
// 0.372 is pinnable and engine-refusable, and the ledger says so with
// checks.scaleRefOutOfBand (warn) while scaleRefUnmatchable stays quiet.
const (
	plausibleScaleMin = autodsl.PlausibleScaleMin
	plausibleScaleMax = autodsl.PlausibleScaleMax
)

// Fit values (§4.2). The zero value / empty string means engine_scale.
const (
	FitEngineScale  = "engine_scale"
	FitCaptureWidth = "capture_width"
	FitExact        = "exact"
	FitNone         = "none"
)

// PinImage is a decoded source image plus the provenance the API must echo
// (blueprint row 4). RGBA is always a dense *image.RGBA: palette/NRGBA/Gray/
// 16-bit sources are normalised by composite.ToRGBA (row 9) *before* a
// PinImage is built, so Pin code may index Pix as RGBA (red-team #19).
type PinImage struct {
	RGBA *image.RGBA
	W, H int
	// Origin is where the bytes came from: "embed"|"file"|"upload"|"body"
	// plus name (spec.Source), recorded so GET /board never has to guess.
	Origin string
	// SHA256 is the hex digest of the source bytes; ViewPin renders uploads
	// as "sha256:<12>" from it.
	SHA256 string
}

// HasAlpha reports whether any pixel of the image has alpha < 255.
// checks.pinHasAlpha (row 22) and composite's AlphaMode decision (row 12)
// call it. It is a full O(W*H) scan with NO caching: the board has no
// package-level (or pin-level) mutable scan state, pins are decoded once and
// scanned once at startup, and even an 8192x8192 scan is microseconds
// compared to the decode that preceded it.
func (im *PinImage) HasAlpha() bool {
	if im == nil || im.RGBA == nil {
		return false
	}
	b := im.RGBA.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		row := im.RGBA.Pix[(y-b.Min.Y)*im.RGBA.Stride:]
		for x := 0; x < b.Dx(); x++ {
			if row[x*4+3] != 0xff {
				return true
			}
		}
	}
	return false
}

// Zone is a named hit-zone expressed in the SOURCE image's own pixels
// (§4.1/§4.2). Zones survive rescale because they map through
// render_w/natural_w, never through client px.
type Zone struct {
	ID   string
	Rect Rect
	Note string
}

// PinOpts is the input of NewPin. It deliberately mirrors the spec-side Pin
// shape of §4.2 (ScaleRefW 0 => natural; Fit "" => engine_scale; Visible nil
// => true; Width only consulted for fit:exact; Scale only for fit:none), so
// spec.ToBoardPin (row 8) is a field copy.
type PinOpts struct {
	ScaleRefW int
	At        image.Point
	Fit       string
	// Width is the RenderW for fit:exact (required there, ignored otherwise).
	Width int
	// Scale is the explicit scale for fit:none (0 => 1.0); ignored otherwise.
	Scale   float64
	Visible *bool
	ZOrder  int
	Zones   []Zone
}

// Pin is one pinned image on the board (blueprint row 4 field set, verbatim).
// All px numbers except At and the Zones rects are in the units their name
// states: Natural* are file px, Render* are client px, At is client px,
// Zones are source px.
type Pin struct {
	ID  string
	Src *PinImage
	// NaturalW/H come from the decoded file; ScaleRefW is the width of the
	// capture in which this image's pixels are natural size (§4.1). NewPin
	// defaults it to NaturalW, so it is never 0 on a live pin.
	NaturalW, NaturalH, ScaleRefW int
	At                            image.Point
	RenderW, RenderH              int
	Fit                           string
	// Scale is the *intended* scale the fit resolves to (engine f for
	// engine_scale); RenderScale() is the achieved ratio RenderW/NaturalW.
	// They differ by sub-px rounding of RenderW — ViewPin reports both.
	Scale   float64
	Visible bool
	ZOrder  int
	Zones   []Zone
}

// NewPin validates and constructs a Pin. Fits that do not depend on the
// capture width (exact, none) resolve their render rect here; fits that do
// (engine_scale, capture_width) leave RenderW/RenderH zero until
// ResolveRender(captureW) runs — which the owner MUST call before painting
// or hit-testing the pin.
func NewPin(id string, src *PinImage, o PinOpts) (*Pin, error) {
	if id == "" {
		return nil, errors.New("pin: empty id")
	}
	if src == nil {
		return nil, fmt.Errorf("pin %q: nil source image", id)
	}
	if src.W <= 0 || src.H <= 0 {
		return nil, fmt.Errorf("pin %q: source has non-positive size %dx%d", id, src.W, src.H)
	}
	fit := o.Fit
	if fit == "" {
		fit = FitEngineScale
	}
	switch fit {
	case FitEngineScale, FitCaptureWidth, FitExact, FitNone:
	default:
		return nil, fmt.Errorf("pin %q: unknown fit %q (accepted: engine_scale, capture_width, exact, none)", id, fit)
	}
	if fit == FitExact && o.Width <= 0 {
		return nil, fmt.Errorf("pin %q: fit %q needs a positive width, got %d", id, FitExact, o.Width)
	}
	if fit == FitNone && o.Scale < 0 {
		return nil, fmt.Errorf("pin %q: fit %q needs a non-negative scale, got %v", id, FitNone, o.Scale)
	}
	scaleRef := o.ScaleRefW
	if scaleRef <= 0 {
		// §4.2: "Pin.ScaleRefW defaults to natural_w".
		scaleRef = src.W
	}
	visible := true
	if o.Visible != nil {
		visible = *o.Visible
	}
	p := &Pin{
		ID: id, Src: src,
		NaturalW: src.W, NaturalH: src.H, ScaleRefW: scaleRef,
		At: o.At, Fit: fit, Visible: visible, ZOrder: o.ZOrder, Zones: o.Zones,
	}
	switch fit {
	case FitExact:
		p.RenderW = o.Width
		// RenderH from the same integer rule as engine_scale:
		// round(natural_h * width / natural_w).
		p.RenderH = RecommendedRenderW(src.H, o.Width, src.W)
		p.Scale = float64(o.Width) / float64(src.W)
		if err := p.checkBand(p.Scale); err != nil {
			return nil, err
		}
	case FitNone:
		s := o.Scale
		if s == 0 {
			s = 1.0 // "none" with no explicit scale == 1:1
		}
		if err := p.checkBand(s); err != nil {
			return nil, err
		}
		p.Scale = s
		p.RenderW = int(math.Round(float64(src.W) * s))
		p.RenderH = int(math.Round(float64(src.H) * s))
	}
	// engine_scale / capture_width: RenderW/RenderH deferred to ResolveRender.
	return p, nil
}

// ResolveRender computes RenderW/RenderH for the given capture width
// (client px for a window-scoped run, --capture-width for a screen-scoped
// one, §4.1). It is re-runnable: a ConfigureNotify that changes capture_w
// re-resolves every pin.
//
// The produced scale MUST equal the engine's f = capture_w / scale_ref_w
// (actions.go:1301 templateScale), because the engine resamples the template
// by exactly that f; checks.pinNotAtEngineScale guards the painted result.
// Errors:
//   - capture-dependent fits with captureW <= 0;
//   - any resulting scale outside [1/maxScaleFactor, maxScaleFactor] — the
//     engine's own refusal band (pkg/autodsl/consts.go) — the error
//     names maxScaleFactor so the reader can grep it.
func (p *Pin) ResolveRender(captureW int) error {
	switch p.Fit {
	case FitEngineScale:
		if captureW <= 0 {
			return fmt.Errorf("pin %q: fit %q needs a positive capture width, got %d", p.ID, p.Fit, captureW)
		}
		// §4.1 rule, integer-exact: round(natural_w * capture_w / scale_ref_w).
		p.RenderW = RecommendedRenderW(p.NaturalW, captureW, p.ScaleRefW)
		// RenderH by the SAME scale from NaturalH (same integer rule).
		p.RenderH = RecommendedRenderW(p.NaturalH, captureW, p.ScaleRefW)
		p.Scale = float64(captureW) / float64(p.ScaleRefW)
	case FitCaptureWidth:
		if captureW <= 0 {
			return fmt.Errorf("pin %q: fit %q needs a positive capture width, got %d", p.ID, p.Fit, captureW)
		}
		p.RenderW = captureW
		p.RenderH = RecommendedRenderW(p.NaturalH, captureW, p.NaturalW)
		p.Scale = float64(captureW) / float64(p.NaturalW)
	case FitExact, FitNone:
		// Capture-independent; resolved once at NewPin. Re-check the band in
		// case NaturalW was rebuilt from a re-decoded file.
	default:
		return fmt.Errorf("pin %q: unknown fit %q", p.ID, p.Fit)
	}
	if err := p.checkBand(p.Scale); err != nil {
		return err
	}
	if p.RenderW <= 0 {
		return fmt.Errorf("pin %q: fit %q at capture_w %d resolved to a zero-width render (%dx%d)", p.ID, p.Fit, captureW, p.RenderW, p.RenderH)
	}
	return nil
}

// checkBand rejects NaN too: the negated form makes every NaN comparison
// false, mirroring checkScale in pkg/automation/finder.go (the same trick
// the engine uses so a NaN can never sneak through a range test).
func (p *Pin) checkBand(f float64) error {
	if !(f >= minScaleFactor && f <= maxScaleFactor) {
		return fmt.Errorf("pin %q: scale %g is outside the engine's maxScaleFactor band [1/maxScaleFactor, maxScaleFactor] = [%g, %g] (pkg/autodsl/consts.go) — the engine would refuse this template, so the fixture refuses it at pin time", p.ID, f, minScaleFactor, maxScaleFactor)
	}
	return nil
}

// RenderScale is the achieved on-screen scale render_w/natural_w (§4.1's
// middle term). 0 when the pin has no render yet.
func (p *Pin) RenderScale() float64 {
	if p.NaturalW <= 0 || p.RenderW <= 0 {
		return 0
	}
	return float64(p.RenderW) / float64(p.NaturalW)
}

// EngineScale is the factor the zen-cap engine will use for this pin at the
// given capture width: f = capture_w / scale_ref_w (§4.1). A pin whose
// RenderScale() differs from EngineScale(captureW) by more than sub-px
// rounding is what checks.pinNotAtEngineScale (row 22) shouts about.
func (p *Pin) EngineScale(captureW int) float64 {
	if p.ScaleRefW <= 0 {
		return 0
	}
	return float64(captureW) / float64(p.ScaleRefW)
}

// ClientRect is the pin's footprint in client px: (at, render_w x render_h).
func (p *Pin) ClientRect() Rect {
	return Rect{X: p.At.X, Y: p.At.Y, W: p.RenderW, H: p.RenderH}
}

// MapRect maps a rect in the pin's SOURCE px into client px via
// render_w/natural_w, origin pinned to at (§4.6; integer truncation — the
// rule lives in MapRect's comment and is asserted by a test).
func (p *Pin) MapRect(src Rect) Rect {
	return MapRect(src, p.RenderScale(), p.At)
}

// ZoneClient maps a zone rect (source px) into client px.
func (p *Pin) ZoneClient(z Zone) Rect { return p.MapRect(z.Rect) }

// ExpectedCenter returns the client px point a window-scoped click on the
// zone should land on (ViewZone.center_client, §4.3): the centre of the
// zone's mapped client rect.
func (p *Pin) ExpectedCenter(z Zone) image.Point { return p.ZoneClient(z).Center() }
