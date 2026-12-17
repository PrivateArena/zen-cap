package ui

import (
	"os"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/font"
	"gioui.org/io/pointer"

	"autopad/project"
)

// comment_display_test.go — the row and the form: a step's `comment:` shows
// in the description area (flattened to one line), its hover site is
// registered under "seqc:<ref>", and the inspector's comment box is a
// MULTI-LINE editor (Enter is a newline, not a commit).

const oneCommentedStep = `name: shown
steps:
  - action: wait
    duration: 5s
    comment: |
      Why we wait:
      - scrcpy needs to settle
`

const onePlainStep = `name: plain
steps:
  - action: wait
    duration: 5s
`

func openTestDocUI(t *testing.T, body string) *UI {
	t.Helper()
	dir := t.TempDir()
	path := writeScript(t, dir, "script.yaml", body)
	u := New(project.DefaultConfig(), "", nil)
	if err := u.Open(path); err != nil {
		t.Fatalf("Open: %v", err)
	}
	return u
}

// TestCommentShowsInTheDescriptionArea: the flattened first line lands where
// the catalog sentence used to sit, measured to the same shaper.
func TestCommentShowsInTheDescriptionArea(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTestDocUI(t, oneCommentedStep)
	rows := u.doc.Rows()
	if len(rows) != 1 || !strings.HasPrefix(rows[0].Comment, "Why we wait:") {
		t.Fatalf("rows = %+v", rows)
	}
	want := u.measureText(gtx, font.Font{}, SizeMeta, mdPlainLine(rows[0].Comment))
	layoutOnce(t, u, gtx)
	if u.seqUI.descW == 0 {
		t.Fatal("the description area painted nothing")
	}
	if u.seqUI.descW != want {
		t.Errorf("descW = %d, want the plain-comment width %d", u.seqUI.descW, want)
	}
	// The hover site for the markdown card exists. (The plain "seq:" site may
	// or may not appear: that id belongs to the right-hand digest's tip, and a
	// commented step may have a digest — the comment card is the "seqc:" one.)
	if u.tipSites["seqc:"+rows[0].Ref.String()] == nil {
		t.Error("no markdown hover site registered for the commented row")
	}
}

// TestCommentDisplacesNothingWhenAbsent: the second half of the contract —
// rows without a comment keep the summary sentence and no "seqc:" site.
func TestCommentDisplacesNothingWhenAbsent(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTestDocUI(t, onePlainStep)
	rows := u.doc.Rows()
	layoutOnce(t, u, gtx)
	if rows[0].Comment != "" {
		t.Fatalf("unexpected comment %q", rows[0].Comment)
	}
	want := u.measureText(gtx, font.Font{}, SizeMeta, rows[0].Summary)
	if u.seqUI.descW != want {
		t.Errorf("descW = %d, want the summary width %d", u.seqUI.descW, want)
	}
	if u.tipSites["seqc:"+rows[0].Ref.String()] != nil {
		t.Error("a comment hover site appeared on a row without a comment")
	}
}

// TestCommentEditorIsMultiLine: the inspector renders `comment:` as a
// wrapping box (SingleLine off, Enter inserts), while every other text row
// stays the one-line submit-on-Enter field.
func TestCommentEditorIsMultiLine(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTestDocUI(t, oneCommentedStep)
	layoutOnce(t, u, gtx)
	selectRow(t, u, 0)
	fe := mustEditor(t, u, "comment")
	if fe.ed.SingleLine {
		t.Error("the comment editor is single-line: newlines cannot be typed")
	}
	if !strings.Contains(fe.ed.Text(), "scrcpy") {
		t.Errorf("the comment buffer was not seeded from the node: %q", fe.ed.Text())
	}
	if dur := mustEditor(t, u, "duration"); !dur.ed.SingleLine || !dur.ed.Submit {
		t.Error("duration lost its one-line submit-on-Enter behaviour")
	}
}

// TestMdTipLightsOnHover is the hover path no screenshot can prove headlessly:
// queued pointer events wake the "seqc:" site (Enter), and the frame past
// tipDelay runs the markdown card paint — measuring it, wrapping it, painting
// it — without panicking. The scan finds the label where the shaper actually
// put it; no pixel numbers are guessed.
func TestMdTipLightsOnHover(t *testing.T) {
	gtx, r, frame := testGtx(t)
	defer frame()
	u := openTestDocUI(t, oneCommentedStep)
	rows := u.doc.Rows()
	id := "seqc:" + rows[0].Ref.String()
	layoutOnce(t, u, gtx)
	frame()
	var pt f32.Point
	var entered bool
	var hoverStart time.Time
	for y := 100; y <= 320 && !entered; y += 4 {
		for x := 380; x <= 900; x += 8 {
			p := f32.Point{X: float32(x), Y: float32(y)}
			r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: p})
			gtx.Now = time.Now()
			u.Update(gtx)
			u.Layout(gtx)
			frame()
			if s := u.tipSites[id]; s != nil && s.entered {
				pt, entered, hoverStart = p, true, s.hoverAt
				break
			}
		}
	}
	if !entered {
		t.Fatal("no hovered point woke the comment hover site")
	}
	// Stillness: the same point, a frame after tipDelay — drawMdTip runs there.
	r.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
	gtx.Now = hoverStart.Add(tipDelay + time.Millisecond)
	u.Update(gtx)
	u.Layout(gtx)
	frame()
	// And one frame of stillness longer: the card must PAINT every frame
	// (leave would unset entered; nothing else does).
	gtx.Now = hoverStart.Add(2 * tipDelay)
	u.Update(gtx)
	u.Layout(gtx)
}

// TestCommitMultilineCommentWritesALiteralBlock is the full GUI write path:
// the buffer holds a two-line note, commitField parses it exactly as Enter/
// focus-out would, and the bytes on disk use the literal block.
func TestCommitMultilineCommentWritesALiteralBlock(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := openTestDocUI(t, onePlainStep)
	layoutOnce(t, u, gtx)
	selectRow(t, u, 0)
	fe := mustEditor(t, u, "comment")
	fe.ed.SetText("why:\n- measured settle time")
	u.commitField(fe)
	if err := u.doc.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	body, err := os.ReadFile(u.doc.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "comment: |-") || !strings.Contains(string(body), "- measured settle time") {
		t.Errorf("saved bytes lack the literal block:\n%s", body)
	}
	if fe.err != "" {
		t.Errorf("commitField left an error under the field: %s", fe.err)
	}
}
