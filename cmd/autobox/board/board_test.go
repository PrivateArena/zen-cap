package board

import (
	"image"
	"strings"
	"testing"
)

// Row-5 gate + the NextSeq contract, stated in board.go: NextSeq returns the
// value BEFORE incrementing, Seq starts at 0, so the first issued event seq
// is 0 and Board.Seq always equals "the next seq to be issued".
func TestBoardNextSeq(t *testing.T) {
	b := New(100, 100, 0, Background{})
	if b.Seq != 0 {
		t.Fatalf("fresh Board.Seq = %d, want 0", b.Seq)
	}
	if got := b.NextSeq(); got != 0 {
		t.Errorf("first NextSeq() = %d, want 0 (returns pre-increment value)", got)
	}
	if b.Seq != 1 {
		t.Errorf("Seq after first NextSeq = %d, want 1", b.Seq)
	}
	if got := b.NextSeq(); got != 1 {
		t.Errorf("second NextSeq() = %d, want 1", got)
	}
	if got := b.NextSeq(); got != 2 {
		t.Errorf("third NextSeq() = %d, want 2", got)
	}
	if b.Seq != 3 {
		t.Errorf("Seq = %d, want 3 (always the next seq to issue)", b.Seq)
	}
}

func TestNewDefaults(t *testing.T) {
	b := New(372, 800, 0, Background{})
	if b.CaptureW != 372 {
		t.Errorf("CaptureW default = %d, want client width 372 (§4.2 capture.width 0 => window)", b.CaptureW)
	}
	if b.Ring == nil {
		t.Fatal("New must install a default ring")
	}
	if st := b.Ring.Stat(); st.Cap != DefaultRingCap {
		t.Errorf("default ring cap = %d, want %d", st.Cap, DefaultRingCap)
	}
	b2 := New(372, 800, 1280, Background{})
	if b2.CaptureW != 1280 {
		t.Errorf("explicit CaptureW = %d, want 1280", b2.CaptureW)
	}
}

func mkResolvedPin(t *testing.T, id string, w, h, captureW, zorder int) *Pin {
	t.Helper()
	p, err := NewPin(id, srcN(w, h), PinOpts{ZOrder: zorder, Fit: FitNone})
	if err != nil {
		t.Fatalf("NewPin(%s): %v", id, err)
	}
	if err := p.ResolveRender(captureW); err != nil {
		t.Fatalf("ResolveRender(%s): %v", id, err)
	}
	return p
}

func TestUpsertReplaceKeepsDefinitionSlot(t *testing.T) {
	b := New(400, 400, 400, Background{})
	a := mkResolvedPin(t, "a", 100, 100, 400, 0)
	b2 := mkResolvedPin(t, "b", 100, 100, 400, 0)
	if err := b.Upsert(a); err != nil {
		t.Fatal(err)
	}
	if err := b.Upsert(b2); err != nil {
		t.Fatal(err)
	}
	a2 := mkResolvedPin(t, "a", 50, 50, 400, 0) // replacement
	if err := b.Upsert(a2); err != nil {
		t.Fatal(err)
	}
	if len(b.Pins) != 2 {
		t.Fatalf("len(Pins) = %d, want 2 (replace, not append)", len(b.Pins))
	}
	if b.Pins[0].ID != "a" || b.Pins[1].ID != "b" {
		t.Errorf("order = %s,%s; want a,b (replacement keeps its slot so ZOrder ties stay 'later-defined')",
			b.Pins[0].ID, b.Pins[1].ID)
	}
	if b.Pins[0] != a2 {
		t.Error("slot 0 was not replaced by the new pin")
	}
}

func TestUpsertValidation(t *testing.T) {
	b := New(10, 10, 10, Background{})
	if err := b.Upsert(nil); err == nil {
		t.Error("nil pin must error")
	}
	if err := b.Upsert(&Pin{ID: "x"}); err == nil {
		t.Error("pin without source must error")
	}
	if err := b.Upsert(&Pin{ID: "", Src: srcN(4, 4)}); err == nil {
		t.Error("pin without id must error")
	}
}

func TestRemoveAndSetVisible(t *testing.T) {
	b := New(400, 400, 400, Background{})
	a := mkResolvedPin(t, "a", 100, 100, 400, 0)
	if err := b.Upsert(a); err != nil {
		t.Fatal(err)
	}
	if err := b.SetVisible("a", false); err != nil {
		t.Fatalf("SetVisible(a): %v", err)
	}
	if a.Visible {
		t.Error("SetVisible(false) did not stick")
	}
	if err := b.SetVisible("nope", true); err == nil {
		t.Error("SetVisible on unknown id must error")
	} else if !strings.Contains(err.Error(), "nope") {
		t.Errorf("error should name the unknown id: %v", err)
	}
	if !b.Remove("a") {
		t.Error("Remove(a) = false, want true")
	}
	if b.Remove("a") {
		t.Error("second Remove(a) = true, want false")
	}
}

// Row-5 gate, third clause: Mark unions dirty rects to the bounding box, and
// TakeDirty clears.
func TestMarkUnionsToBoundingBox(t *testing.T) {
	b := New(400, 400, 400, Background{})
	if _, ok := b.TakeDirty(); ok {
		t.Fatal("fresh board must not be dirty")
	}
	b.Mark(image.Rect(10, 10, 30, 30))
	b.Mark(image.Rect(100, 200, 120, 220))
	got, ok := b.TakeDirty()
	if !ok {
		t.Fatal("TakeDirty = false after two Marks")
	}
	want := image.Rect(10, 10, 120, 220) // bounding box of both
	if got != want {
		t.Errorf("dirty = %v, want %v (bounding-box union)", got, want)
	}
	if _, ok := b.TakeDirty(); ok {
		t.Error("TakeDirty must clear: second call returned dirty")
	}
	// Empty rects never dirty the board (a zero-height expose must not
	// force a repaint of nothing into a full-area dirty rect).
	b.Mark(image.Rect(5, 5, 5, 9))
	if _, ok := b.TakeDirty(); ok {
		t.Error("empty rect must not mark dirty")
	}
}

func TestMarkAll(t *testing.T) {
	b := New(372, 800, 372, Background{})
	b.MarkAll()
	got, ok := b.TakeDirty()
	if !ok {
		t.Fatal("MarkAll did not dirty")
	}
	if got != image.Rect(0, 0, 372, 800) {
		t.Errorf("MarkAll dirty = %v, want full client (0,0)-(372,800)", got)
	}
}
