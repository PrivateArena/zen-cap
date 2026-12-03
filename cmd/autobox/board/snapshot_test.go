package board

import (
	"image"
	"reflect"
	"testing"
)

// ---- helpers ----

func mkPinImage(w, h int) *PinImage {
	return &PinImage{W: w, H: h, Origin: "embed:imgs/" + "x.png", SHA256: "0123456789abcdef0123456789abcdef"}
}

func mustNewPin(t *testing.T, id string, w, h int, o PinOpts) *Pin {
	t.Helper()
	p, err := NewPin(id, mkPinImage(w, h), o)
	if err != nil {
		t.Fatalf("NewPin(%s): %v", id, err)
	}
	return p
}

// deepCopyView clones a View the way the api may NOT (it is the test's
// private "before" picture): every slice is freshly allocated and filled.
func deepCopyView(v *View) *View {
	c := *v
	c.Pins = make([]PinView, len(v.Pins))
	for i, pv := range v.Pins {
		p := pv
		p.Natural = append([]int(nil), pv.Natural...)
		p.At = append([]int(nil), pv.At...)
		p.Render = append([]int(nil), pv.Render...)
		p.ZonesOut = append([]ZoneView(nil), pv.ZonesOut...)
		c.Pins[i] = p
	}
	return &c
}

// ---- S6 gate: the View is unchanged by later Board mutation ----

func TestViewUnchangedByLaterBoardMutation(t *testing.T) {
	b := New(372, 800, 372, Background{Mode: "flat"})
	za := []Zone{{ID: "z1", Rect: Rect{X: 0, Y: 0, W: 40, H: 20}}}
	pa := mustNewPin(t, "a", 100, 50, PinOpts{
		At: image.Pt(10, 20), Fit: FitNone, Scale: 1.0, Zones: za,
	})
	pb := mustNewPin(t, "b", 30, 30, PinOpts{At: image.Pt(5, 5), Fit: FitNone, Scale: 1.0})
	if err := b.Upsert(pa); err != nil {
		t.Fatal(err)
	}
	if err := b.Upsert(pb); err != nil {
		t.Fatal(err)
	}
	geo := Geometry{Client: Rect{X: 100, Y: 200, W: 372, H: 800}}
	v := b.ViewAt(geo)
	before := deepCopyView(v)

	// 1) unpin + repin with the SAME id but different at/zones/fit —
	//    exactly the "unpin+repin" the row-13 gate demands.
	b.Remove("a")
	za2 := []Zone{
		{ID: "z1", Rect: Rect{X: 9, Y: 9, W: 5, H: 5}}, // same id, moved
		{ID: "z2", Rect: Rect{X: 0, Y: 0, W: 1, H: 1}}, // new zone
	}
	na := mustNewPin(t, "a", 100, 50, PinOpts{
		At: image.Pt(999, 999), Fit: FitNone, Scale: 2.0, Zones: za2,
	})
	if err := b.Upsert(na); err != nil {
		t.Fatal(err)
	}
	// 2) hide the other pin, bump seq, append an event
	if err := b.SetVisible("b", false); err != nil {
		t.Fatal(err)
	}
	b.NextSeq()
	b.Ring.Append(Event{Seq: 0, Kind: "click"})

	// 3) mutate the OLD *Pin objects directly (the strongest aliasing test:
	//    if View had stored *Pin or z.Zones slices, this would shine
	//    straight through into the snapshot).
	pa.At = image.Pt(7, 7)
	pa.RenderW = 12345
	pa.Zones[0].Rect.X = 4242
	pb.ID = "b-renamed"

	if !reflect.DeepEqual(v, before) {
		t.Errorf("View changed after Board mutation:\n got %+v\nwant %+v", v, before)
	}
	// sanity: the Board DID change — the new snapshot must differ,
	// otherwise the test above compared two identical worlds.
	now := b.ViewAt(geo)
	if reflect.DeepEqual(now, before) {
		t.Fatal("Board mutation produced an identical View; the mutation did not happen")
	}
	// and the seq/events fields track the board at snapshot time, not before
	if v.Seq != 0 || before.Seq != 0 {
		t.Errorf("captured Seq must stay 0, got %d", v.Seq)
	}
	if now.Seq != 1 {
		t.Errorf("fresh View should see Seq 1, got %d", now.Seq)
	}
}

func TestViewPinSnapshotIndependent(t *testing.T) {
	b := New(100, 100, 100, Background{})
	p := mustNewPin(t, "a", 10, 10, PinOpts{Fit: FitNone, Scale: 1.0, Zones: []Zone{{ID: "z", Rect: Rect{W: 2, H: 2}}}})
	if err := b.Upsert(p); err != nil {
		t.Fatal(err)
	}
	pv, ok := b.ViewPin("a")
	if !ok {
		t.Fatal("ViewPin(a) not found")
	}
	before := pv
	before.ZonesOut = append([]ZoneView(nil), pv.ZonesOut...)
	before.At = append([]int(nil), pv.At...)
	before.Render = append([]int(nil), pv.Render...)
	before.Natural = append([]int(nil), pv.Natural...)
	p.At.X = 77
	p.Zones[0].Rect.W = 999
	if !reflect.DeepEqual(pv, before) {
		t.Errorf("ViewPin aliased the live pin: %+v vs %+v", pv, before)
	}
	if _, ok := b.ViewPin("zz"); ok {
		t.Error("ViewPin(zz) claimed to exist")
	}
}

// ---- Clipped / AtEngineScale / EngineScaleInBand ----

func TestViewClipped(t *testing.T) {
	b := New(372, 800, 372, Background{})
	inside := mustNewPin(t, "inside", 20, 10, PinOpts{At: image.Pt(10, 10), Fit: FitNone, Scale: 1.0})
	edge := mustNewPin(t, "edge", 20, 10, PinOpts{At: image.Pt(360, 10), Fit: FitNone, Scale: 1.0}) // 360+20 > 372
	if err := b.Upsert(inside); err != nil {
		t.Fatal(err)
	}
	if err := b.Upsert(edge); err != nil {
		t.Fatal(err)
	}
	v := b.View()
	if v.Pins[0].Clipped {
		t.Error("fully-inside pin reported Clipped")
	}
	if !v.Pins[1].Clipped {
		t.Errorf("pin at x=360 w=20 in a 372-wide client must be Clipped; ClientRect=%v", v.Pins[1].ClientRect)
	}
	// an unresolved pin (RenderW 0) is not "clipped", it is absent
	unres := mustNewPin(t, "unres", 50, 50, PinOpts{Fit: FitEngineScale})
	b2 := New(100, 100, 100, Background{})
	if err := b2.Upsert(unres); err != nil {
		t.Fatal(err)
	}
	if v2 := b2.View(); v2.Pins[0].Clipped {
		t.Error("unresolved (zero-render) pin reported Clipped")
	}
}

func TestViewAtEngineScaleAndBand(t *testing.T) {
	b := New(372, 800, 372, Background{})
	// the worked crop: 112 px from a 682-wide capture -> 61 px rendered
	crop := mustNewPin(t, "crop", 112, 20, PinOpts{ScaleRefW: 682, Fit: FitEngineScale})
	if err := crop.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	// same artwork pinned 1:1 (fit exact 112) -> NOT at engine scale
	wrong := mustNewPin(t, "wrong", 112, 20, PinOpts{ScaleRefW: 682, Fit: FitExact, Width: 112})
	// scale_ref so far out of band that the engine refuses (372/3720=0.1)
	outband := mustNewPin(t, "outband", 50, 50, PinOpts{ScaleRefW: 3720, Fit: FitNone, Scale: 1.0})
	for _, p := range []*Pin{crop, wrong, outband} {
		if err := b.Upsert(p); err != nil {
			t.Fatal(err)
		}
	}
	v := b.View()
	byID := map[string]PinView{}
	for _, pv := range v.Pins {
		byID[pv.ID] = pv
	}
	if !byID["crop"].AtEngineScale {
		t.Errorf("crop at 61 px must be at engine scale: %+v", byID["crop"])
	}
	if byID["crop"].RenderScale != 61.0/112.0 && byID["crop"].Render[0] != 61 {
		t.Errorf("crop render: %+v", byID["crop"])
	}
	if byID["wrong"].AtEngineScale {
		t.Errorf("112 px painted where the rule says 61 must NOT be at engine scale")
	}
	if !byID["crop"].EngineScaleInBand {
		t.Error("0.545 is in band; reported out of band")
	}
	if byID["outband"].EngineScaleInBand {
		t.Errorf("f=0.1 must be out of the engine's band (FM17): %+v", byID["outband"])
	}
	if got := byID["outband"].EngineScale; got != 0.1 {
		t.Errorf("engine scale %v", got)
	}
}

// ---- zones: CenterRoot, AreaSourcePx ----

func TestZoneViewCentersAndArea(t *testing.T) {
	b := New(372, 800, 372, Background{})
	p := mustNewPin(t, "p", 100, 50, PinOpts{
		At: image.Pt(10, 20), Fit: FitNone, Scale: 1.0,
		Zones: []Zone{
			{ID: "ok", Rect: Rect{X: 10, Y: 5, W: 30, H: 20}},
			{ID: "zero", Rect: Rect{X: 0, Y: 0, W: 0, H: 10}}, // only via hand-built boards; spec rejects it
		},
	})
	if err := b.Upsert(p); err != nil {
		t.Fatal(err)
	}
	geo := Geometry{Client: Rect{X: 100, Y: 200}}
	v := b.ViewAt(geo)
	zs := v.Pins[0].ZonesOut
	if len(zs) != 2 {
		t.Fatalf("zones: %d", len(zs))
	}
	ok := zs[0]
	// scale 1.0, at (10,20): source (10,5,30,20) -> client (20,25,30,20)
	if ok.RectClient != (Rect{X: 20, Y: 25, W: 30, H: 20}) {
		t.Errorf("RectClient %+v", ok.RectClient)
	}
	if want := image.Pt(35, 35); ok.CenterClient != want {
		t.Errorf("CenterClient %v want %v", ok.CenterClient, want)
	}
	// CenterRoot == client origin + CenterClient
	if want := image.Pt(35+100, 35+200); ok.CenterRoot != want {
		t.Errorf("CenterRoot %v want %v", ok.CenterRoot, want)
	}
	if ok.AreaSourcePx != 600 {
		t.Errorf("AreaSourcePx %d want 600", ok.AreaSourcePx)
	}
	if zs[1].AreaSourcePx != 0 {
		t.Errorf("zero-width zone AreaSourcePx %d want 0 (zoneZeroArea condition)", zs[1].AreaSourcePx)
	}
	// without geometry CenterRoot == CenterClient
	v0 := b.View()
	if v0.Pins[0].ZonesOut[0].CenterRoot != v0.Pins[0].ZonesOut[0].CenterClient {
		t.Error("View() without geometry must fall back CenterRoot==CenterClient")
	}
}

func TestZoneViewMapsThroughCropScale(t *testing.T) {
	// the 61-px crop: a zone covering the WHOLE source must map to the
	// whole 61 px render (truncation rule of MapRect)
	b := New(372, 800, 372, Background{})
	p := mustNewPin(t, "crop", 112, 20, PinOpts{
		ScaleRefW: 682, Fit: FitEngineScale,
		Zones: []Zone{{ID: "all", Rect: Rect{X: 0, Y: 0, W: 112, H: 20}}},
	})
	if err := p.ResolveRender(372); err != nil {
		t.Fatal(err)
	}
	if err := b.Upsert(p); err != nil {
		t.Fatal(err)
	}
	z := b.View().Pins[0].ZonesOut[0]
	// MapRect's documented rule is TRUNCATION of the scaled coordinates
	// (geometry.go): trunc(112 * 61/112) lands on 60 because the float
	// 61/112 truncates back to 60.999..., which is exactly the integer rule
	// row 3 pinned — the mapped rect never claims a pixel the scaled source
	// does not paint. The zone still covers the whole render, give or take
	// the boundary pixel that rule discards.
	if z.RectClient != (Rect{X: 0, Y: 0, W: 60, H: 10}) {
		t.Errorf("whole-source zone -> %+v, want 0,0,60,10 (MapRect truncation rule)", z.RectClient)
	}
	if z.AreaSourcePx != 112*20 {
		t.Errorf("area in SOURCE px: %d", z.AreaSourcePx)
	}
}

// ---- misc fields ----

func TestViewImageNamingAndEventsSince(t *testing.T) {
	b := New(100, 100, 100, Background{})
	up := &PinImage{W: 4, H: 4, Origin: "upload:pic.png", SHA256: "deadbeefcafebabe00000000"}
	p, err := NewPin("u", up, PinOpts{Fit: FitNone, Scale: 1.0})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Upsert(p); err != nil {
		t.Fatal(err)
	}
	pv := b.View().Pins[0]
	if pv.Image != "sha256:deadbeefcafe" {
		t.Errorf("upload pin image = %q, want sha256:<12>", pv.Image)
	}
	if pv.ImageOrigin != "upload" {
		t.Errorf("image origin %q", pv.ImageOrigin)
	}
	em := &PinImage{W: 4, H: 4, Origin: "embed:imgs/x.png"}
	p2, _ := NewPin("e", em, PinOpts{Fit: FitNone, Scale: 1.0})
	if err := b.Upsert(p2); err != nil {
		t.Fatal(err)
	}
	pv2 := b.View().Pins[1]
	if pv2.Image != "imgs/x.png" || pv2.ImageOrigin != "embed" {
		t.Errorf("embed pin: %+v", pv2)
	}

	// EventsSince follows the ring's first_seq across eviction.
	b.Ring = NewEventRing(4)
	for i := 0; i < 10; i++ {
		b.Ring.Append(Event{Seq: uint64(i)})
	}
	v := b.View()
	if v.EventsSince != 6 { // 0..5 evicted, oldest survivor is 6
		t.Errorf("EventsSince %d want 6", v.EventsSince)
	}
	if v.W != 100 || v.H != 100 || v.CaptureW != 100 {
		t.Errorf("board size fields: %+v", v)
	}
}

// ---- EngineScaleInBand = THE ENGINE'S REFUSAL BAND (defect 3) ----

// TestViewEngineScaleInBandIsTheEngineRefusalBand pins the meaning §4.3 gives
// the field: "false => the engine WILL refuse (actions.go:1291)". That is the
// STEP-LEVEL plausibleScale band 0.4..2.5 (pkg/automation/actions.go:1291-1292,
// applied by templateScale at :1301), NOT the matcher's outer
// 1/maxScaleFactor..maxScaleFactor = 0.25..4.0 (pkg/automation/finder.go:189)
// which board/pin.go's checkBand already refuses at pin time — computed
// against that band the field could never say false for a pin that exists.
func TestViewEngineScaleInBandIsTheEngineRefusalBand(t *testing.T) {
	const captureW = 372
	cases := []struct {
		name        string
		scaleRefW   int
		wantF       float64
		wantInBand  bool
		wantPinFail bool // the PIN-TIME (0.25..4.0) refusal, a different band
	}{
		// README §6's example: scale_ref_w 1000 against a 372 px capture.
		{"f=0.372 (scale_ref_w 1000): engine refuses, fixture does not", 1000, 0.372, false, false},
		{"f=0.5 (scale_ref_w 744): inside both bands", 744, 0.5, true, false},
		// 0.3 is INSIDE the matcher band, so a pin-time refusal is impossible
		// here — that is the second half of the defect's test clause.
		{"f=0.3 (scale_ref_w 1240): engine refuses, pin-time cannot", 1240, 0.3, false, false},
		{"f=3.0 (scale_ref_w 124): above plausibleScaleMax, inside maxScaleFactor", 124, 3.0, false, false},
		{"f=0.1 (scale_ref_w 3720): outside BOTH bands => the pin itself is refused", 3720, 0.1, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := mustNewPin(t, "p", 112, 20, PinOpts{ScaleRefW: c.scaleRefW, Fit: FitEngineScale})
			err := p.ResolveRender(captureW)
			if c.wantPinFail {
				if err == nil {
					t.Fatalf("f=%.3f must be refused at PIN time (outside 0.25..4.0, board/pin.go checkBand)", c.wantF)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveRender(%d): %v — f=%.3f is inside the matcher's 0.25..4.0 band, so the fixture must accept it", captureW, c.wantF, err)
			}
			b := New(captureW, 800, captureW, Background{})
			if err := b.Upsert(p); err != nil {
				t.Fatal(err)
			}
			pv := b.View().Pins[0]
			if pv.EngineScale != c.wantF {
				t.Errorf("EngineScale = %v, want %v", pv.EngineScale, c.wantF)
			}
			if pv.EngineScaleInBand != c.wantInBand {
				t.Errorf("EngineScaleInBand = %v, want %v for f=%.3f (the engine's band is 0.4..2.5)",
					pv.EngineScaleInBand, c.wantInBand, c.wantF)
			}
		})
	}
}
