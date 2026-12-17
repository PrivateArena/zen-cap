package ui

import (
	"image"
	"testing"

	"gioui.org/layout"

	"autopad/project"
)

// markdown_test.go — the comment reader's parse rules. The painting is smoke-
// tested through the sequence pane (comment_display_test.go); these tests pin
// the line/run classification everything downstream lays out from.

func TestParseMarkdownBlocks(t *testing.T) {
	src := "## Why we wait\n\nTwo bullets:\n- one\n- two\n  - nested\n1. first\n2. second\n> a quote\n---\ntail"
	lines := parseMarkdown(src)
	want := []mdKind{
		mdHeading, // ## Why we wait
		mdBlank,   // (the empty line)
		mdPara,    // Two bullets:
		mdBullet,  // - one
		mdBullet,  // - two
		mdBullet,  //   - nested (depth 1)
		mdNumItem, // 1. first
		mdNumItem, // 2. second
		mdQuote,   // > a quote
		mdBlank,   // --- (a rule reads as a gap)
		mdPara,    // tail
	}
	if len(lines) != len(want) {
		t.Fatalf("lines = %d, want %d: %+v", len(lines), len(want), lines)
	}
	for i, k := range want {
		if lines[i].kind != k {
			t.Errorf("line %d kind = %d, want %d (%+v)", i, lines[i].kind, k, lines[i])
		}
	}
	if lines[5].depth != 1 {
		t.Errorf("nested bullet depth = %d, want 1", lines[5].depth)
	}
	if lines[6].marker != "1." {
		t.Errorf("numbered marker = %q, want %q", lines[6].marker, "1.")
	}
	// Consecutive blanks collapse, and the heading's runs come out bold.
	if lines[0].runs[0].kind != mdBold {
		t.Errorf("heading run not bold: %+v", lines[0].runs)
	}
}

func TestParseMarkdownInline(t *testing.T) {
	runs := mdInlineSpans("click `save.png` when **ready**, then wait")
	kinds := ""
	for _, r := range runs {
		switch r.kind {
		case mdText:
			kinds += "t"
		case mdBold:
			kinds += "B"
		case mdCode:
			kinds += "c"
		}
	}
	if kinds != "tctBt" {
		var texts []string
		for _, r := range runs {
			texts = append(texts, r.text)
		}
		t.Errorf("kinds = %s (%q), want tctBt", kinds, texts)
	}
	// An unpaired marker is literal text, not a broken span.
	if got := mdPlainLine("**still closed"); got != "**still closed" {
		t.Errorf("unpaired ** = %q, want it verbatim", got)
	}
	// A link shows label AND target (a card cannot be clicked).
	link := mdInlineSpans("see [the plate](docs/plate.md) here")
	if len(link) != 4 || link[1].kind != mdLink || link[1].text != "the plate" || link[1].url != "docs/plate.md" {
		t.Errorf("link parse wrong: %+v", link)
	}
	if link[2].text != " (docs/plate.md)" {
		t.Errorf("url text = %q", link[2].text)
	}
}

func TestMdPlainLine(t *testing.T) {
	if got := mdPlainLine("- **first** bullet\nsecond line"); got != "\u2022 first bullet" {
		t.Errorf("mdPlainLine = %q, want %q", got, "\u2022 first bullet")
	}
	if got := mdPlainLine("\n\n# heading here"); got != "heading here" {
		t.Errorf("leading blanks should be skipped: %q", got)
	}
	if got := mdPlainLine("   \n  \n"); got != "" {
		t.Errorf("all-blank comment flattened to %q", got)
	}
}

// TestMdCardLaysOut drives the card's layout directly: the hover path itself
// cannot light in a test gtx (no clock, chrome.go), so this is the proof the
// rendered shapes — marker columns, wrapped runs, the quote bar — do not panic
// and produce a non-zero box at the card's own width.
func TestMdCardLaysOut(t *testing.T) {
	gtx, _, done := testGtx(t)
	defer done()
	u := New(project.DefaultConfig(), "", nil)
	lines := parseMarkdown("# why\na paragraph that is long enough to have to wrap somewhere near the card edge honestly\n- bullet `one`\n- two **bold**\n2. numbered\n> quoted note\n[n](http://x.y/z)\n### deep heading")
	w := u.mdLinesW(lines, SizeBody)
	g2 := gtx
	g2.Constraints = layout.Constraints{Max: image.Pt(gtx.Dp(340)-2*gtx.Dp(Space.SM), 1<<20)}
	d := w(g2)
	if d.Size.X <= 0 || d.Size.Y <= 0 {
		t.Fatalf("card laid out %v", d.Size)
	}
	// drawMdTip is the same content inside a recorded card; run it too (it
	// defers its paint, which a bare layout never exercises).
	u.drawMdTip(gtx, image.Pt(10, 10), lines)
}
