package board

import (
	"image"
	"testing"
)

// placePin builds a 1:1 (fit:none) pin at (x,y) of size w x h.
func placePin(t *testing.T, b *Board, id string, x, y, w, h, zorder int, zones ...Zone) *Pin {
	t.Helper()
	p, err := NewPin(id, srcN(w, h), PinOpts{At: image.Pt(x, y), ZOrder: zorder, Zones: zones, Fit: FitNone})
	if err != nil {
		t.Fatalf("NewPin(%s): %v", id, err)
	}
	if err := p.ResolveRender(b.CaptureW); err != nil { // fit none: render == natural
		t.Fatalf("ResolveRender(%s): %v", id, err)
	}
	if err := b.Upsert(p); err != nil {
		t.Fatalf("Upsert(%s): %v", id, err)
	}
	return p
}

// Row-5 gate, clause 1: overlapping pins resolve to the higher ZOrder —
// regardless of definition order (tested both ways).
func TestHitTestHigherZOrderWins(t *testing.T) {
	for _, order := range []struct {
		name     string
		lowFirst bool
	}{{"high defined first", false}, {"high defined last", true}} {
		t.Run(order.name, func(t *testing.T) {
			b := New(400, 400, 400, Background{})
			low := placePin(t, b, "low", 0, 0, 200, 200, 1)
			if order.lowFirst {
				b2 := New(400, 400, 400, Background{})
				placePin(t, b2, "high", 100, 100, 200, 200, 9)
				low = placePin(t, b2, "low", 0, 0, 200, 200, 1)
				b = b2
			} else {
				placePin(t, b, "high", 100, 100, 200, 200, 9)
			}
			_ = low
			// (150,150) is inside BOTH pins; z=9 must win.
			h := b.HitTest(image.Pt(150, 150))
			if !h.Found || h.Pin != "high" {
				t.Errorf("HitTest(150,150) = %+v, want pin high (higher ZOrder)", h)
			}
			// (10,10) is only inside low.
			if h := b.HitTest(image.Pt(10, 10)); h.Pin != "low" {
				t.Errorf("HitTest(10,10) = %+v, want pin low", h)
			}
		})
	}
}

// Tie on ZOrder -> LATER-defined wins (§4.6).
func TestHitTestZOrderTieLaterDefinedWins(t *testing.T) {
	b := New(400, 400, 400, Background{})
	placePin(t, b, "first", 0, 0, 200, 200, 5)
	placePin(t, b, "second", 0, 0, 200, 200, 5)
	if h := b.HitTest(image.Pt(50, 50)); h.Pin != "second" {
		t.Errorf("tie resolved to %q, want second (later definition)", h.Pin)
	}
}

// Row-5 gate, clause 2: zone-in-zone resolves to the SMALLER zone.
func TestHitTestSmallestEnclosingZoneWins(t *testing.T) {
	b := New(400, 400, 400, Background{})
	coarse := Zone{ID: "coarse", Rect: Rect{X: 0, Y: 0, W: 100, H: 100}}
	fine := Zone{ID: "fine", Rect: Rect{X: 40, Y: 40, W: 20, H: 20}}
	placePin(t, b, "p", 0, 0, 200, 200, 0, coarse, fine)
	// Inside the fine zone: fine must win although coarse was listed first.
	h := b.HitTest(image.Pt(45, 45))
	if h.Zone != "fine" {
		t.Errorf("zone = %q, want fine (smallest enclosing wins)", h.Zone)
	}
	// Coarse-only corner: coarse.
	if h := b.HitTest(image.Pt(5, 5)); h.Zone != "coarse" {
		t.Errorf("zone = %q, want coarse", h.Zone)
	}
	// On the pin but in no zone: pin hit without zone, offset from pin centre.
	h = b.HitTest(image.Pt(199, 199))
	if h.Zone != "" || h.Pin != "p" {
		t.Errorf("hit = %+v, want pin p with no zone", h)
	}
	// Offset evidence: (45,45) vs fine centre (40+10, 40+10) = (50,50).
	h = b.HitTest(image.Pt(45, 45))
	if len(h.Center) != 2 || h.Center[0] != 50 || h.Center[1] != 50 {
		t.Errorf("center = %v, want [50 50]", h.Center)
	}
	if len(h.Offset) != 2 || h.Offset[0] != -5 || h.Offset[1] != -5 {
		t.Errorf("offset = %v, want [-5 -5]", h.Offset)
	}
	if h.Distance != 7 { // hypot(5,5)=7.07 -> 7
		t.Errorf("distance = %d, want 7", h.Distance)
	}
}

// Row-4/5 gate: Visible:false pins are EXCLUDED from hit-testing (and the
// hit falls through to the pin underneath).
func TestHitTestInvisiblePinExcluded(t *testing.T) {
	b := New(400, 400, 400, Background{})
	placePin(t, b, "under", 0, 0, 200, 200, 0)
	placePin(t, b, "top", 0, 0, 200, 200, 10)
	if h := b.HitTest(image.Pt(50, 50)); h.Pin != "top" {
		t.Fatalf("before hiding: %q, want top", h.Pin)
	}
	if err := b.SetVisible("top", false); err != nil {
		t.Fatal(err)
	}
	if h := b.HitTest(image.Pt(50, 50)); h.Pin != "under" {
		t.Errorf("after hiding top: %q, want under (invisible pins skipped)", h.Pin)
	}
	if p := b.PinAt(image.Pt(50, 50)); p == nil || p.ID != "under" {
		t.Errorf("PinAt = %v, want under", p)
	}
	// Invisible at the only spot -> nothing found.
	if h := b.HitTest(image.Pt(250, 250)); h.Found {
		t.Errorf("point inside invisible-only region found: %+v", h)
	}
}

func TestHitTestNothingAndEdges(t *testing.T) {
	b := New(400, 400, 400, Background{})
	placePin(t, b, "p", 10, 10, 20, 20, 0)
	if h := b.HitTest(image.Pt(5, 5)); h.Found {
		t.Errorf("outside found: %+v", h)
	}
	if h := b.HitTest(image.Pt(10, 10)); !h.Found {
		t.Error("top-left corner (at) must be inside")
	}
	// Half-open: right/bottom edges exclusive (Rect.Contains convention).
	if h := b.HitTest(image.Pt(30, 10)); h.Found {
		t.Errorf("(30,10) is the exclusive right edge, must miss")
	}
	// An unresolved pin (RenderW 0) paints and covers nothing.
	b2 := New(400, 400, 400, Background{})
	p, _ := NewPin("unresolved", srcN(50, 50), PinOpts{})
	_ = b2.Upsert(p)
	if h := b2.HitTest(image.Pt(1, 1)); h.Found {
		t.Error("unresolved pin must not be hittable")
	}
}

func TestPinAtTopmost(t *testing.T) {
	b := New(400, 400, 400, Background{})
	placePin(t, b, "a", 0, 0, 100, 100, 0)
	placePin(t, b, "b", 50, 50, 100, 100, 3)
	if p := b.PinAt(image.Pt(60, 60)); p == nil || p.ID != "b" {
		t.Errorf("PinAt(60,60) = %v, want b", p)
	}
	if p := b.PinAt(image.Pt(200, 200)); p != nil {
		t.Errorf("PinAt(200,200) = %v, want nil", p)
	}
}
