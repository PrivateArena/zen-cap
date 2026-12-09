package autodsl

import (
	"fmt"
	"strconv"
	"strings"
)

// Region is a parsed `region:` value: either one of the fixed shorthand names
// or an explicit x,y,w,h box. It is the SYNTAX half of the engine's region
// handling (pkg/automation/finder.go's ParseRegion keeps the geometry half:
// the haystack-relative halves, the positive-extent refusal and the
// no-intersection refusal, whose messages quote the capture size). This module
// has no haystack to resolve against, and must not grow one — the plan's
// split is "a name the parser accepts is a name the engine resolves".
//
// For a numeric region (Shorthand == false) X/Y/W/H are the literal numbers,
// verbatim from the text: they may be negative or zero, because whether such a
// box is legal depends on the capture, which is the caller's business.
//
// For a shorthand (Shorthand == true) the four ints are NOT pixels: they are
// coordinates on the capture's HALF-GRID — the 2x2 grid whose column boundary
// 1 is the left half's width and whose row boundary 1 is the top half's height
// (the halves of an odd-sized capture are unequal; that arithmetic lives once,
// in [Region.ToPixels]). X,Y name the starting boundary (0 or 1) and
// W,H the number of columns/rows spanned (1 or 2):
//
//	FULL/SCREEN → {0,0,2,2}   TL → {0,0,1,1}   TR → {1,0,1,1}
//	BL → {0,1,1,1}   BR → {1,1,1,1}   HL → {0,0,1,2}   HR → {1,0,1,2}
//	HT → {0,0,2,1}   HB → {0,1,2,1}
//
// So x = (X==0 ? 0 : leftHalf), w = W==2 ? fullWidth : (X==0 ? leftHalf :
// rightHalf), and likewise on the vertical axis.
type Region struct {
	X, Y, W, H int
	// Shorthand is true when the value named one of the fixed regions; the
	// ints then carry half-grid coordinates, not pixels.
	Shorthand bool
}

// ToPixels resolves a Region against a haystack of hW×hH pixels and returns
// the rectangle (x, y, w, h) in haystack coordinates. It is the ONE home of
// the uneven-halves rule (plan §8 region.go row): the left/top halves are
// hW/2 (hH/2) wide, the right/bottom ones take the remainder, so an odd-sized
// capture has no unreachable edge pixel — with hW/2 for both halves,
// x = hW-1 (and the last row) was only searchable through FULL.
//
// For a shorthand the four ints are half-grid coordinates mapped through these
// halves; for a numeric region the rectangle is returned verbatim (whether a
// zero/negative extent or an off-capture box is *legal* depends on the
// haystack and is refused by the caller — pkg/automation/finder.go's
// ParseRegion keeps those refusals and their messages).
func (r Region) ToPixels(hW, hH int) (x, y, w, h int) {
	if !r.Shorthand {
		return r.X, r.Y, r.W, r.H
	}
	lw, th := hW/2, hH/2
	rw, bh := hW-lw, hH-th
	if r.X == 1 {
		x = lw
	}
	if r.Y == 1 {
		y = th
	}
	switch r.W {
	case 1:
		if r.X == 0 {
			w = lw
		} else {
			w = rw
		}
	default: // 2: the full width
		w = hW
	}
	switch r.H {
	case 1:
		if r.Y == 0 {
			h = th
		} else {
			h = bh
		}
	default: // 2: the full height
		h = hH
	}
	return x, y, w, h
}

// ParseRegionSyntax recognises the region grammar — the shorthand names
// (case-insensitively, surrounding space trimmed, exactly like the engine) or
// four comma-separated integers — and refuses everything else with the
// engine's message. It resolves nothing against a capture: see Region.
func ParseRegionSyntax(s string) (Region, error) {
	switch up := strings.TrimSpace(strings.ToUpper(s)); up {
	case "FULL", "SCREEN":
		return Region{X: 0, Y: 0, W: 2, H: 2, Shorthand: true}, nil
	case "TL":
		return Region{X: 0, Y: 0, W: 1, H: 1, Shorthand: true}, nil
	case "TR":
		return Region{X: 1, Y: 0, W: 1, H: 1, Shorthand: true}, nil
	case "BL":
		return Region{X: 0, Y: 1, W: 1, H: 1, Shorthand: true}, nil
	case "BR":
		return Region{X: 1, Y: 1, W: 1, H: 1, Shorthand: true}, nil
	case "HL":
		return Region{X: 0, Y: 0, W: 1, H: 2, Shorthand: true}, nil
	case "HR":
		return Region{X: 1, Y: 0, W: 1, H: 2, Shorthand: true}, nil
	case "HT":
		return Region{X: 0, Y: 0, W: 2, H: 1, Shorthand: true}, nil
	case "HB":
		return Region{X: 0, Y: 1, W: 2, H: 1, Shorthand: true}, nil
	}

	// Try parsing "x,y,w,h" format. The Atoi errors are returned unwrapped —
	// the engine's ParseRegion did, and its callers show them verbatim.
	if parts := strings.Split(strings.TrimSpace(strings.ToUpper(s)), ","); len(parts) == 4 {
		var v [4]int
		for i, p := range parts {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				return Region{}, err
			}
			v[i] = n
		}
		return Region{X: v[0], Y: v[1], W: v[2], H: v[3]}, nil
	}

	return Region{}, fmt.Errorf("invalid region format: %q", strings.TrimSpace(strings.ToUpper(s)))
}
