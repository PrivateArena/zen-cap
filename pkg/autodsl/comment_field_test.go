package autodsl

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// comment_field_test.go pins the `comment:` step field: it is legal on every
// action (commonFields), invisible to the engine's checks, multi-line values
// travel as YAML literal blocks, and a `${placeholder}` quoted as prose in a
// note is NOT the uninterpolable error (dynamicScanExcluded, lint.go).

func TestStrictKeysAcceptsComment(t *testing.T) {
	diags := mustStepKeys(t, "action: log\nmessage: m\ncomment: why this step exists\n")
	if len(diags) != 0 {
		t.Fatalf("StrictKeys on a commented step produced %v", diags)
	}
	// And not "ignored_field": commonFields membership is what keys.go,
	// Source.Keys and ActionReadsField all share.
	if len(diags.Errors())+len(diags.Warnings()) > 0 {
		t.Fatalf("comment flagged: %v", diags)
	}
}

func TestCommentDecodesIncludingBlockScalar(t *testing.T) {
	src := []byte("name: c\nsteps:\n  - action: wait\n    duration: 5s\n    comment: |\n      First line\n      - bullet two\n  - action: wait\n    duration: 1s\n    comment: one line\n")
	s := mustParseSrc(t, src)
	sc, diags := s.Decode()
	if len(diags.Errors()) > 0 {
		t.Fatalf("decode errors: %v", diags.Errors())
	}
	if len(sc.Steps) != 2 {
		t.Fatalf("steps = %d, want 2", len(sc.Steps))
	}
	if got, want := sc.Steps[0].Comment, "First line\n- bullet two\n"; got != want {
		t.Errorf("block-scalar comment = %q, want %q", got, want)
	}
	if sc.Steps[1].Comment != "one line" {
		t.Errorf("plain comment = %q", sc.Steps[1].Comment)
	}
}

func TestParseFieldValueMultiLineCommentIsALiteralBlock(t *testing.T) {
	spec := FieldSpec{Name: "comment", Type: "string"}
	node, diags := ParseFieldValue("comment", spec, "First line\n- bullet two\n")
	if len(diags.Errors()) > 0 {
		t.Fatalf("multi-line comment refused: %v", diags.Errors())
	}
	if node == nil || node.Kind != yaml.ScalarNode {
		t.Fatalf("node = %+v, want a scalar", node)
	}
	if node.Style != yaml.LiteralStyle {
		t.Errorf("style = %v, want the literal-block style", node.Style)
	}
	if !strings.Contains(node.Value, "\n") {
		t.Errorf("newlines lost from the value: %q", node.Value)
	}
	// Single-line comments keep the automatic style — nothing about a plain
	// sentence should change.
	one, _ := ParseFieldValue("comment", spec, "why this step exists")
	if one.Style != 0 {
		t.Errorf("single-line comment style = %v, want automatic", one.Style)
	}
}

func TestCommentIsWrittenAsALiteralBlockByTheKernel(t *testing.T) {
	src := []byte("name: c\nsteps:\n  - action: wait\n    duration: 5s\n")
	s := mustParseSrc(t, src)
	node, diags := ParseFieldValue("comment", FieldSpec{Name: "comment", Type: "string"}, "why:\n- the settle time\n- measured, 5s is enough")
	if len(diags.Errors()) > 0 {
		t.Fatalf("ParseFieldValue: %v", diags.Errors())
	}
	if err := s.SetField(mustRef(t, "steps[0]"), "comment", node); err != nil {
		t.Fatal(err)
	}
	out := string(mustEncode(t, s))
	if !strings.Contains(out, "comment: |-") {
		t.Errorf("no literal block in the file:\n%s", out)
	}
	// The K1 backstop already re-parsed; decode must agree with what was typed.
	sc, d2 := s.Decode()
	if len(d2.Errors()) > 0 {
		t.Fatalf("decode after encode: %v", d2.Errors())
	}
	if got := sc.Steps[0].Comment; got != "why:\n- the settle time\n- measured, 5s is enough" {
		t.Errorf("round-tripped comment = %q", got)
	}
}

func TestCommentPlaceholderIsNotUninterpolable(t *testing.T) {
	// A note may QUOTE a placeholder (documenting which variable feeds a
	// field) without the lint calling it an error the engine would never make.
	s := scriptOf(Step{Action: "click", X: 1, Y: 2, Comment: "lands on ${target} from the var step"})
	if hits := fireOf(Lint(s, "", LintOptions{}), CodeUninterpolable); len(hits) > 0 {
		t.Errorf("comment quoted a placeholder and the lint fired: %v", hits)
	}
	// The GUI write path is equally silent about it.
	node, diags := ParseFieldValue("comment", FieldSpec{Name: "comment", Type: "string"}, "lands on ${target}")
	if len(diags.Errors()) > 0 {
		t.Errorf("ParseFieldValue refused a placeholder comment: %v", diags.Errors())
	}
	if node == nil || node.Value != "lands on ${target}" {
		t.Errorf("node = %+v", node)
	}
}

func TestCommentSurvivesReorderWhereHeadCommentDoesNot(t *testing.T) {
	// The reason `comment:` exists: a `#` head comment stays glued to the
	// POSITION when a step moves, the field moves WITH the step. This pins the
	// half the field owns — reorder keeps every comment attached to its step.
	src := []byte("name: r\nsteps:\n  - action: wait\n    duration: 1s\n    comment: first step note\n  - action: log\n    message: m\n    comment: second step note\n")
	s := mustParseSrc(t, src)
	if _, err := s.MoveStep(mustRef(t, "steps[0]"), mustRef(t, "steps[1]")); err != nil {
		t.Fatal(err)
	}
	out := string(mustEncode(t, s))
	iLog := strings.Index(out, "action: log")
	iNote := strings.Index(out, "second step note")
	iWait := strings.Index(out, "action: wait")
	if !(iLog >= 0 && iNote > iLog && iWait > iNote) {
		t.Fatalf("the moved step's comment did not travel with it:\n%s", out)
	}
}
