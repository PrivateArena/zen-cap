package board

import (
	"image"
	"math"
)

// Hit is the answer to "what did this point land on" (§4.3 field set,
// verbatim — the JSON is the contract; api aliases this type). Defined in
// board because HitTest produces it and Event embeds it.
type Hit struct {
	Found bool   `json:"found"`
	Pin   string `json:"pin,omitempty"`
	// Zone is the SMALLEST enclosing zone (a fine zone inside a coarse one
	// reports the fine one, §4.6).
	Zone     string `json:"zone,omitempty"`
	Center   []int  `json:"center,omitempty"` // zone centre, client px
	Offset   []int  `json:"offset,omitempty"` // hit point - zone centre, client px
	Distance int    `json:"distance_px,omitempty"`
}

// distPx is the press->release / point->centre distance in px, rounded from
// the Euclidean length. Rounding (not truncation) is chosen so a 2-px
// straight nudge reports dist_px 2, matching what a human measuring the
// EVENT line would write down; every threshold comparison in the gesture
// machine uses this same function, so the reported number and the
// classification can never disagree about the boundary case.
func distPx(a, b image.Point) int {
	dx, dy := a.X-b.X, a.Y-b.Y
	return int(math.Round(math.Hypot(float64(dx), float64(dy))))
}

// topPinAt picks the topmost visible pin containing p. Ordering (§4.6):
// descending ZOrder; a tie is broken by LATER definition (higher index in
// Board.Pins, whose order Upsert keeps stable across replacement). Visible
// pins only — an invisible pin is excluded from hit-testing entirely.
func (b *Board) topPinAt(p image.Point) (*Pin, int) {
	var best *Pin
	bestIdx := -1
	for i, pin := range b.Pins {
		if pin == nil || !pin.Visible {
			continue
		}
		if !pin.ClientRect().Contains(p) {
			continue
		}
		if best == nil || pin.ZOrder > best.ZOrder || (pin.ZOrder == best.ZOrder && i > bestIdx) {
			best, bestIdx = pin, i
		}
	}
	return best, bestIdx
}

// HitTest resolves a client-px point to the pin and zone under it (§4.6):
// topmost pin first, then the SMALLEST enclosing zone of that pin. A point on
// a pin but inside no zone still reports Found with the pin id and the
// distance from the pin's client-rect centre. Zone rects are mapped through
// MapRect (integer truncation, origin pinned to at) — the same mapping the
// painter uses, so "what I clicked" and "what you see" share one rule.
//
// A zone whose mapped rect truncates to zero area cannot be hit (it paints
// no pixel); it is skipped.
func (b *Board) HitTest(p image.Point) Hit {
	pin, _ := b.topPinAt(p)
	if pin == nil {
		return Hit{Found: false}
	}
	h := Hit{Found: true, Pin: pin.ID}
	bestArea := -1
	for _, z := range pin.Zones {
		zr := pin.ZoneClient(z)
		if zr.Empty() || !zr.Contains(p) {
			continue
		}
		area := zr.W * zr.H
		if bestArea == -1 || area < bestArea { // ties keep the earlier zone
			bestArea = area
			c := zr.Center()
			h.Zone = z.ID
			h.Center = []int{c.X, c.Y}
			h.Offset = []int{p.X - c.X, p.Y - c.Y}
			h.Distance = distPx(p, c)
		}
	}
	if h.Zone == "" {
		c := pin.ClientRect().Center()
		h.Center = []int{c.X, c.Y}
		h.Offset = []int{p.X - c.X, p.Y - c.Y}
		h.Distance = distPx(p, c)
	}
	return h
}
