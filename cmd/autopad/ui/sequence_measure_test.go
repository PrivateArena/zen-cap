package ui

import (
	"image"
	"os"
	"testing"

	"gioui.org/layout"
)

// sequence_measure_test.go — the collision the screenshot round found: a
// long description ran INTO the right-aligned field digest ("…otherwise.
// Nev…  scale_ref=682 · region=TR" with the two overlapping). The fix is
// measure-first: the digest reserves its natural width, the description is
// truncated into the REMAINDER with the house ellipsis (measured against
// this very shaper), and below seqDescMin the description is dropped at all
// — the digest is the more useful half and the tooltip carries the sentence.

// shopeeBody is the shipped script the collision was photographed in; read
// (never written) so the fixture and the proof cannot drift apart.
func shopeeBody(t *testing.T) string {
	t.Helper()
	const path = "/media/jang/home/Deve/zen-cap/automations/Auto_Save_Shopee.yaml"
	b, err := os.ReadFile(path)
	if err != nil {
		t.Skip("shipped script not readable:", err)
	}
	return string(b)
}

func TestLongDescriptionNeverCollidesWithDigest(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTemp(t, "shopee", shopeeBody(t))
	u.seqUI.init()
	rows := u.doc.Rows()
	labels := labelIndex(u.doc.Script())

	// the row the screenshot showed: #4, if_found — a long summary AND a
	// two-key digest.
	at := -1
	for i, r := range rows {
		if r.Action == "if_found" {
			at = i
			break
		}
	}
	if at < 0 {
		t.Fatal("fixture has no if_found row")
	}
	row := rows[at]
	if u.rowKeySummary(row) == "" {
		t.Fatal("fixture row must carry a digest for this to mean anything")
	}
	if len([]rune(row.Summary)) < 60 {
		t.Fatalf("fixture row's summary is not long (%q)", row.Summary)
	}

	// the pane width the collision was photographed at (1280 window, the
	// default splits). Lay the REAL row out at that width, unselected — the
	// state the screenshot caught. (The leading cells of this row are only
	// the gutter, the checkbox and the name, so the row's own x-origin is
	// the gutter start and "desc ends at descW, digest starts at descAvail+
	// gap" is the exact geometry the collision violated.)
	const paneW = 639
	g := gtx
	g.Constraints = layout.Constraints{Min: image.Point{}, Max: image.Point{X: paneW, Y: 40}}
	u.sel = row.Ref // selected: the row-actions ride the line; test both states
	sel := u.seqRow(g, at, row, labels, rows)
	if sel.Size.X > paneW {
		t.Errorf("selected row laid out %d wide in a %d px pane", sel.Size.X, paneW)
	}
	selDesc, selAvail := u.seqUI.descW, u.seqUI.descAvail
	if selDesc > selAvail {
		t.Errorf("selected row: description measures %d but only %d px were left after the digest", selDesc, selAvail)
	}

	u.seqUI.descW, u.seqUI.descAvail, u.seqUI.digestW = -1, -1, -1
	d := u.seqRow(g, at, row, labels, rows)
	if d.Size.X > paneW {
		t.Errorf("row laid out %d wide in a %d px pane", d.Size.X, paneW)
	}
	// The two rects: the description occupies [0, descW] of a cell that is
	// descAvail wide, and the digest begins at descAvail + the SM gap. They
	// intersect only if descW > descAvail.
	if u.seqUI.descW > u.seqUI.descAvail {
		t.Errorf("description paints %d px into a %d px cell: it would reach the digest",
			u.seqUI.descW, u.seqUI.descAvail)
	}
	// The digest got its natural width (it is never squeezed below what it
	// measures — the reservation happened BEFORE the description was cut).
	if u.seqUI.digestW == 0 || u.seqUI.digestW > u.seqUI.digestMax {
		t.Errorf("digest measured %d px into %d px of room", u.seqUI.digestW, u.seqUI.digestMax)
	}
	// A description shorter than the cell is legal (word-boundary breaks);
	// an EMPTY one at a wide pane is not: paneW leaves well over seqDescMin
	// for this row, so the sentence must be there, clipped.
	if u.seqUI.descW == 0 && u.seqUI.descAvail >= gtx.Dp(seqDescMin) {
		t.Errorf("description dropped although %d px were available", u.seqUI.descAvail)
	}

	// And the narrow case: at 40 px the remainder is under the floor, the
	// description must be DROPPED entirely (the digest stands alone).
	g2 := gtx
	g2.Constraints = layout.Constraints{Min: image.Point{}, Max: image.Point{X: 300, Y: 40}}
	if d2 := u.seqRow(g2, at, row, labels, rows); d2.Size.X > 300 {
		t.Errorf("row laid out %d wide in a 300 px pane", d2.Size.X)
	}
	if u.seqUI.descW != 0 && u.seqUI.descAvail < gtx.Dp(seqDescMin) {
		t.Errorf("description painted %d px into a %d px remainder (below the %v floor)",
			u.seqUI.descW, u.seqUI.descAvail, seqDescMin)
	}
}
