package board

import (
	"image"
	"strings"
)

// snapshot.go is blueprint row 13: the immutable scene snapshot the api (row
// 24/25) serialises instead of handing out *Pin pointers. It replaces the
// old `view` package and the import cycle it created (plan §5 row 13).
//
// THE CONTRACT: a *View returned by View/ViewAt/ViewPin is a deep copy of
// everything it shows — PinView holds values and freshly-allocated slices,
// never *Pin, []Zone or any other alias into the Board. Later Upsert,
// Remove, SetVisible, ResolveRender, zone edits or event appends cannot
// mutate it, and mutating a View cannot reach the Board. This is what lets
// a Peek handler build a response and then let go of the owner goroutine.
//
// Naming note vs §4.3: board.PinView/board.ZoneView ARE the internal
// snapshot of the api's ViewPin/ViewZone (row 24 aliases or wraps them and
// adds the JSON tags). Field names mirror ViewPin so the mapping is
// mechanical; the two board-only additions are Visible (GET /board must echo
// it) and ZonesOut (row 13's name for §4.3's Zones).

// View is one immutable snapshot of the whole scene.
type View struct {
	W, H     int // client size in px
	CaptureW int // the width the engine divides by scale_ref (§4.1)
	// BG is copied by value; its optional Image *image.RGBA pointer is SHARED
	// with the Board. That is safe under the contract because Board mutation
	// (Upsert/Remove/SetVisible/Mark/ResolveRender) never writes into that
	// buffer — background images are decoded once at startup and composite
	// paints into dst, never into BG.Image.
	BG          Background
	Pins        []PinView
	Seq         uint64 // Board.Seq: the seq the NEXT event will get (§2.1)
	EventsSince uint64 // the oldest seq still retrievable from the ring (ring first_seq; 0 = nothing evicted)
	Geo         Geometry
}

// PinView is one pin as the outside world sees it (§4.3 ViewPin, Go names).
// All px arrays are [x,y]/[w,h] slices; ClientRect keeps the board Rect
// (which already marshals to [x,y,w,h]) because row 24 maps it 1:1.
type PinView struct {
	ID string
	// Image is the source name ("imgs/x.png") — or "sha256:<12>" for
	// upload/body sources whose bytes have no stable path (§4.3).
	Image string
	// ImageOrigin is the byte-source scheme: "embed"|"file"|"upload"|"body".
	// (§4.3's "spec"|"http"|"flag" taxonomy says how the PIN arrived, which
	// only the api knows; it maps scheme->origin there.)
	ImageOrigin string
	Natural     []int // decoded file size [w,h]
	ScaleRefW   int   // PASS THIS AS THE STEP's scale_ref (§4.1)
	At          []int // client px top-left
	Render      []int // px actually painted [w,h]; [0,0] until ResolveRender ran
	Fit         string
	RenderScale float64 // Render[0]/Natural[0] (§4.1 middle term)
	EngineScale float64 // capture_w/scale_ref_w (§4.1)
	// AtEngineScale: Render[0] equals RecommendedRenderW(natural, capture_w,
	// scale_ref_w) — false means checks.pinNotAtEngineScale (error) fires.
	AtEngineScale bool
	// EngineScaleInBand: the engine's f is inside the plausibleScale band
	// 0.4..2.5 (pkg/automation/actions.go:1291-1292, applied by templateScale
	// at actions.go:1301) — false means the engine WILL refuse this template,
	// permanently, on every frame (FM17). NOT the matcher's wider
	// 1/maxScaleFactor..maxScaleFactor band: the fixture already refuses that
	// one at pin time (board/pin.go checkBand), so against it this field could
	// never say anything the caller had not already been told with a 400.
	EngineScaleInBand bool
	Visible           bool
	ClientRect        Rect
	// Clipped: the pin's ClientRect is not fully inside the client area
	// Rect{0,0,W,H} (FM7). An unresolved (zero-size) pin reports false:
	// nothing is painted, so nothing is cut.
	Clipped bool
	// ZonesOut is §4.3's Zones: freshly built ZoneViews, never aliased.
	ZonesOut []ZoneView
}

// ZoneView is one zone mapped source->client (§4.3 ViewZone).
type ZoneView struct {
	ID           string
	RectSource   Rect        // what was asked (source px)
	RectClient   Rect        // what it became (client px, via render_w/natural_w)
	CenterClient image.Point // a window-scoped script clicks THIS
	// CenterRoot: CenterClient + Geo.Client.X/Y — where XTEST lands. With a
	// zero Geo (View() without geometry) it equals CenterClient.
	CenterRoot   image.Point
	AreaSourcePx int // 0 (or below, for a malformed rect) => checks emits zoneZeroArea
}

// View snapshots the board with no geometry information (CenterRoot ==
// CenterClient). The owner/api, which holds the live Geometry (§2.3 keeps
// geometry outside the Board), calls ViewAt with it.
func (b *Board) View() *View { return b.ViewAt(Geometry{}) }

// ViewAt snapshots the board together with the given geometry: Geo is
// stored verbatim and every zone's CenterRoot is computed from its client
// origin. Deep-copy contract as on View.
func (b *Board) ViewAt(geo Geometry) *View {
	v := &View{
		W:        b.W,
		H:        b.H,
		CaptureW: b.CaptureW,
		BG:       b.BG, // value copy; see the BG note on View (composite owns the pixels)
		Seq:      b.Seq,
		Geo:      geo,
	}
	if b.Ring != nil {
		v.EventsSince = b.Ring.Stat().FirstSeq
	}
	v.Pins = make([]PinView, 0, len(b.Pins))
	client := Rect{X: 0, Y: 0, W: b.W, H: b.H}
	for _, p := range b.Pins {
		v.Pins = append(v.Pins, b.viewPin(p, geo, client))
	}
	return v
}

// ViewPin snapshots ONE pin (GET /board/{id} style answers). Like View it is
// unaffected by later Board mutation; the bool reports existence. Without
// geometry, CenterRoot falls back to CenterClient — use
// (View-at-geo).Pins or ViewAt when the root point matters.
func (b *Board) ViewPin(id string) (PinView, bool) {
	client := Rect{X: 0, Y: 0, W: b.W, H: b.H}
	for _, p := range b.Pins {
		if p.ID == id {
			return b.viewPin(p, Geometry{}, client), true
		}
	}
	return PinView{}, false
}

// viewPin is the single place a Pin becomes a PinView. It READS the pin and
// allocates everything new: slices for Natural/At/Render, a fresh
// ZonesOut. Nothing in the result aliases p, p.Src or p.Zones.
func (b *Board) viewPin(p *Pin, geo Geometry, client Rect) PinView {
	pv := PinView{
		ID:          p.ID,
		ScaleRefW:   p.ScaleRefW,
		At:          []int{p.At.X, p.At.Y},
		Render:      []int{p.RenderW, p.RenderH},
		Fit:         p.Fit,
		RenderScale: p.RenderScale(),
		EngineScale: p.EngineScale(b.CaptureW),
		Visible:     p.Visible,
		ClientRect:  p.ClientRect(),
	}
	if p.Src != nil {
		pv.Natural = []int{p.Src.W, p.Src.H}
		scheme, name := splitOrigin(p.Src.Origin)
		pv.ImageOrigin = scheme
		switch {
		case (scheme == schemeUpload || scheme == schemeBody) && p.Src.SHA256 != "":
			// Uploaded/body bytes have no stable path the client can re-read;
			// the digest IS its name (§4.3).
			d := p.Src.SHA256
			if len(d) > 12 {
				d = d[:12]
			}
			pv.Image = "sha256:" + d
		default:
			pv.Image = name
		}
	} else {
		pv.Natural = []int{p.NaturalW, p.NaturalH}
	}
	// §4.1: the painted width must equal the integer rule, or the engine's
	// template and the screen disagree (FM3). Unresolved pins are NOT at
	// engine scale (they are not painted at all).
	pv.AtEngineScale = p.RenderW > 0 &&
		p.RenderW == RecommendedRenderW(p.NaturalW, b.CaptureW, p.ScaleRefW)
	// The ENGINE's refusal band (actions.go:1291-1292 plausibleScaleMin/Max),
	// which is what this field promises (§4.3). The positive form is the
	// NaN-safe one: every comparison against NaN is false, so `f >= lo &&
	// f <= hi` reports "out of band" for a NaN or a zero scale instead of
	// waving it through. The matcher's outer band (0.25..4.0) is a DIFFERENT
	// fact and is reported where it belongs: checks.scaleRefUnmatchable (warn)
	// and the pin-time 400 from board/pin.go checkBand.
	f := pv.EngineScale
	pv.EngineScaleInBand = f >= plausibleScaleMin && f <= plausibleScaleMax
	// FM7: clipped only means something once the pin has an area.
	if !pv.ClientRect.Empty() {
		_, fits := pv.ClientRect.Clamp(client)
		pv.Clipped = !fits
	}
	if len(p.Zones) > 0 {
		pv.ZonesOut = make([]ZoneView, 0, len(p.Zones))
		for _, z := range p.Zones {
			rc := p.MapRect(z.Rect)
			cc := rc.Center()
			pv.ZonesOut = append(pv.ZonesOut, ZoneView{
				ID:           z.ID,
				RectSource:   z.Rect,
				RectClient:   rc,
				CenterClient: cc,
				CenterRoot: image.Point{
					X: cc.X + geo.Client.X,
					Y: cc.Y + geo.Client.Y,
				},
				// Area in SOURCE px (the unit the zone was declared in).
				// Non-positive side => 0, so "area 0 => zoneZeroArea" holds
				// for negative rects too instead of a negative*positive
				// number accidentally looking positive.
				AreaSourcePx: zoneArea(z.Rect),
			})
		}
	}
	return pv
}

func zoneArea(r Rect) int {
	if r.W <= 0 || r.H <= 0 {
		return 0
	}
	return r.W * r.H
}

// Origin scheme spellings used by spec.Source.String() ("embed:imgs/x.png").
// Kept as constants here (board cannot import spec — spec imports board) and
// kept in sync by the snapshot tests.
const (
	schemeUpload = "upload"
	schemeBody   = "body"
)

// splitOrigin splits "scheme:name" (spec.Source.String form). An origin with
// no separator is reported as scheme "", name=origin (a hand-built PinImage
// predating provenance still shows its name).
func splitOrigin(origin string) (scheme, name string) {
	if i := strings.Index(origin, ":"); i >= 0 {
		return origin[:i], origin[i+1:]
	}
	return "", origin
}
