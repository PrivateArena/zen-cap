package autodsl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// kernel_review_test.go is the §0.2 kernel-review round's work list (K1, K2,
// K3, K4, K5, K7, K8, K12) pinned as executable evidence. Every case (a)–(g)
// of K1 and the K2 shift was measured FAILING against the pre-fix source.go
// (the ops returned nil error and Encode wrote bytes that do not parse); each
// test here asserts the fixed contract: the edit is REFUSED with a message
// naming the anchor and the dangling alias, or it survives and the file still
// parses — never a silent corrupt write.

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// encodeParses fails the test when the tree now encodes to bytes a yaml
// reader refuses. It is the "silent corrupt file" detector the K1 fixes must
// never trip.
func encodeParses(t *testing.T, s *Source) []byte {
	t.Helper()
	out, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode refused its own output: %v", err)
	}
	var n yaml.Node
	if perr := yaml.Unmarshal(out, &n); perr != nil {
		t.Fatalf("ENCODED OUTPUT DOES NOT PARSE:\n%s\n  %v", out, perr)
	}
	return out
}

// survivesOrRefused is the K1 contract for one mutation: either the op is
// refused (and the message must name wantAnchor and the tree must be byte-for
// byte what it was), or the op succeeded and Encode still writes a file that
// parses.
func survivesOrRefused(t *testing.T, s *Source, before []byte, op string, err error, wantAnchor string) {
	t.Helper()
	if err == nil {
		encodeParses(t, s)
		t.Logf("%s: accepted, and the output still parses", op)
		return
	}
	if !strings.Contains(err.Error(), wantAnchor) {
		t.Errorf("%s refused but did not name anchor %q: %v", op, wantAnchor, err)
	}
	if !strings.Contains(err.Error(), "alias") {
		t.Errorf("%s refused but did not name the alias that would dangle: %v", op, err)
	}
	out := encodeParses(t, s)
	if string(out) != string(before) {
		t.Errorf("%s was refused but still changed the document:\n--- before ---\n%s\n--- after ---\n%s", op, before, out)
	}
}

const k1abSrc = `name: k1
steps:
  - action: find_image
    image: &tpl a.png
    scale_ref: 682
  - action: log
    message: hello
  - action: find_image
    image: *tpl
`

const k1deSrc = `name: k1de
steps:
  - action: log
    message: first
  - action: find_image
    image: &tpl a.png
  - action: find_image
    image: *tpl
`

// TestAnchorInsideFieldSurvivesOrIsRefused is K1 cases (a)–(g), the review's
// exact inputs. Before the fix every one of these returned a nil error and
// wrote a dangling `*tpl` / `*num` / `*ghost` that no longer parses.
func TestAnchorInsideFieldSurvivesOrIsRefused(t *testing.T) {
	anchorOf := func(t *testing.T, s *Source, ref, wire string) string {
		t.Helper()
		n := s.FieldNode(mustRef(t, ref), wire)
		if n == nil {
			t.Fatalf("no field node for %s.%s", ref, wire)
		}
		return n.Anchor
	}

	t.Run("a_delete_step_holding_the_anchor", func(t *testing.T) {
		s := mustParseSrc(t, []byte(k1abSrc))
		if got := anchorOf(t, s, "steps[0]", "image"); got != "tpl" {
			t.Fatalf("the repro drifted: image anchor = %q", got)
		}
		// The single K1 predicate itself, on the node DeleteStep is about to
		// remove: it must name the anchor `tpl` that steps[2] still aliases.
		if name, bad := s.orphanRisk(s.index["steps[0]"], s.doc); !bad || name != "tpl" {
			t.Errorf("orphanRisk(steps[0], doc) = %q/%v, want tpl/true", name, bad)
		}
		err := s.DeleteStep(mustRef(t, "steps[0]"))
		survivesOrRefused(t, s, []byte(k1abSrc), "DeleteStep(steps[0])", err, "tpl")
		if err == nil {
			t.Error("K1(a): deleting the anchor's owner must be refused (the alias in steps[2] would dangle)")
		}
		// And the same predicate on the ALIASING step itself is clean — the
		// guard must not over-refuse deleting the user.
		if name, bad := s.orphanRisk(s.index["steps[2]"], s.doc); bad {
			t.Errorf("orphanRisk(steps[2], doc) = %q/%v, want false (deleting an alias orphans nothing)", name, bad)
		}
	})

	t.Run("b_clear_the_anchored_field", func(t *testing.T) {
		s := mustParseSrc(t, []byte(k1abSrc))
		err := s.ClearField(mustRef(t, "steps[0]"), "image")
		survivesOrRefused(t, s, []byte(k1abSrc), `ClearField(steps[0],"image")`, err, "tpl")
		if err == nil {
			t.Error("K1(b): clearing the anchored value must be refused (the alias in steps[2] would dangle)")
		}
	})

	t.Run("c_reorder_an_alias_before_its_anchor", func(t *testing.T) {
		src := []byte(`name: k1c
steps:
  - &p {action: wait, duration: 5s}
  - *p
  - action: log
    message: x
`)
		s := mustParseSrc(t, src)
		_, err := s.ReorderStep(mustRef(t, "steps[1]"), mustRef(t, "steps[0]"))
		survivesOrRefused(t, s, src, "ReorderStep(steps[1],steps[0])", err, "p")
		if err == nil {
			t.Error("K1(c): moving the alias above its anchor must be refused")
		}
	})

	t.Run("d_move_the_definition_below_its_use", func(t *testing.T) {
		s := mustParseSrc(t, []byte(k1deSrc))
		_, err := s.MoveStep(mustRef(t, "steps[1]"), mustRef(t, "steps[2]"))
		survivesOrRefused(t, s, []byte(k1deSrc), "MoveStep(steps[1],steps[2])", err, "tpl")
		if err == nil {
			t.Error("K1(d): moving the anchor's owner below the alias must be refused")
		}
	})

	t.Run("e_reorder_past_the_use_stays_valid", func(t *testing.T) {
		s := mustParseSrc(t, []byte(k1deSrc))
		_, err := s.ReorderStep(mustRef(t, "steps[0]"), mustRef(t, "steps[2]"))
		// This reorder keeps &tpl ahead of *tpl, so the honest answer is
		// "accepted, still parses" — the guard must not over-refuse it.
		survivesOrRefused(t, s, []byte(k1deSrc), "ReorderStep(steps[0],steps[2])", err, "tpl")
	})

	t.Run("f_replace_a_mapping_holding_a_deeper_anchor", func(t *testing.T) {
		src := []byte(`name: k1f
steps:
  - action: run
    args:
      n: &num 3
  - action: log
    message: *num
`)
		s := mustParseSrc(t, src)
		err := s.SetField(mustRef(t, "steps[0]"), "args", strNode("oops"))
		survivesOrRefused(t, s, src, `SetField(steps[0],"args",scalar)`, err, "num")
		if err == nil {
			t.Error("K1(f): replacing a subtree that ANCHORS DEEPER must be refused (the old check only saw the value node's own anchor)")
		}
	})

	t.Run("g_write_an_alias_to_a_ghost_anchor", func(t *testing.T) {
		src := []byte(`name: k1g
steps:
  - action: log
    message: x
`)
		s := mustParseSrc(t, src)
		err := s.SetField(mustRef(t, "steps[0]"), "text", &yaml.Node{Kind: yaml.AliasNode, Value: "ghost"})
		survivesOrRefused(t, s, src, `SetField(..., alias *ghost)`, err, "ghost")
		if err == nil {
			t.Error("K1(g): an alias value whose anchor does not exist must be refused")
		}
	})

	t.Run("g2_write_an_alias_ahead_of_its_anchor", func(t *testing.T) {
		// The anchor EXISTS but sits below the field being written — the
		// ordering half of the guard, caught after the mutation and rolled back.
		src := []byte(k1deSrc)
		s := mustParseSrc(t, src)
		err := s.SetField(mustRef(t, "steps[0]"), "image", &yaml.Node{Kind: yaml.AliasNode, Value: "tpl"})
		survivesOrRefused(t, s, src, `SetField(steps[0],"image",*tpl)`, err, "tpl")
		if err == nil {
			t.Error("an alias written before its anchor must be refused")
		}
	})
}

// TestEncodeRefusesUnparseableOutput is K1(iv): the total backstop. Tree
// surgery that BYPASSES the guards (as an external rewrite or a future bug
// would) turns Encode into a refusal instead of a corrupt write.
func TestEncodeRefusesUnparseableOutput(t *testing.T) {
	s := mustParseSrc(t, []byte(k1abSrc))
	seq, err := s.rootList(false)
	if err != nil {
		t.Fatal(err)
	}
	seq.Content = seq.Content[1:] // drop the anchored step behind DeleteStep's back
	out, err := s.Encode()
	if err == nil {
		t.Fatalf("Encode accepted a tree whose *tpl has no anchor:\n%s", out)
	}
	if !strings.Contains(err.Error(), "does not parse") {
		t.Errorf("the refusal must say the output does not parse: %v", err)
	}
}

// ---------------------------------------------------------------------------
// K2 — two Ref→step maps
// ---------------------------------------------------------------------------

const k2Src = `name: k2
steps:
  - action: log
    message: a
    message: b
  - action: log
    message: hello
`

// TestRowsRefusesShiftedRef is the measured hijack: the duplicated step is
// dropped by the decoder, Flatten(script) therefore shifts by one, and
// SetField(steps[0]) wrote into the step the editor was NOT showing. Rows is
// the only row source: it names the good step at its INDEX Ref (steps[1]),
// reports the dropped one as undecodable_step, and the write paths refuse the
// shifted Ref.
func TestRowsRefusesShiftedRef(t *testing.T) {
	s := mustParseSrc(t, []byte(k2Src))
	sc, diags := s.Decode()
	if len(sc.Steps) != 1 {
		t.Fatalf("the decoder must drop the whole duplicated step, got %d", len(sc.Steps))
	}
	if !diags.Has(CodeDuplicateKey) {
		t.Fatalf("the duplicate key went unreported: %v", diags)
	}
	rows, rdiags := s.Rows(sc)
	if len(rows) != 1 || rows[0].String() != "steps[1]" {
		t.Errorf("Rows = %v, want [steps[1]] (the good step at its INDEX ref, not the decoded position)", rows)
	}
	if !rdiags.Has(CodeUndecodableStep) {
		t.Fatalf("no undecodable_step diagnostic for the dropped row: %v", rdiags)
	}
	var dd Diagnostic
	for _, d := range rdiags {
		if d.Code == CodeUndecodableStep {
			dd = d
		}
	}
	if dd.Severity != SeverityError {
		t.Errorf("undecodable_step must be an error, got %v", dd.Severity)
	}
	if dd.Ref.String() != "steps[0]" || !strings.Contains(dd.Message, "steps[0]") {
		t.Errorf("the diagnostic must name the Ref it dropped: %+v", dd)
	}
	if !strings.Contains(dd.Message, "message") {
		t.Errorf("the diagnostic must name the reason: %q", dd.Message)
	}
	// Rows identity == what the write paths accept.
	if err := s.SetField(rows[0], "message", strNode("edited")); err != nil {
		t.Fatalf("SetField(Rows[0]) must succeed: %v", err)
	}
	// The shifted Ref (what Flatten(script) would hand out) is refused.
	if err := s.SetField(mustRef(t, "steps[0]"), "message", strNode("HIJACKED")); err == nil ||
		!strings.Contains(err.Error(), CodeUndecodableStep) {
		t.Errorf("SetField on the dropped step must be refused with %s, got %v", CodeUndecodableStep, err)
	}
	out := encodeParses(t, s)
	if strings.Contains(string(out), "HIJACKED") {
		t.Errorf("wrote into the step the editor was not showing:\n%s", out)
	}
	if !strings.Contains(string(out), "message: edited") {
		t.Errorf("the accepted edit is missing:\n%s", out)
	}
	// DeleteStep is the repair path for a dropped row (K2 boundary, documented
	// on Rows/DeleteStep): the bad row must not become permanently stuck.
	if err := s.DeleteStep(mustRef(t, "steps[0]")); err != nil {
		t.Errorf("DeleteStep on the dropped step must stay open as the repair path: %v", err)
	}
}

// TestRowsNonMappingEntry: the same shape for `- oops`.
func TestRowsNonMappingEntry(t *testing.T) {
	s := mustParseSrc(t, []byte("name: x\nsteps:\n  - oops\n  - action: log\n    message: m\n"))
	sc, _ := s.Decode()
	rows, diags := s.Rows(sc)
	if len(rows) != 1 || rows[0].String() != "steps[1]" {
		t.Errorf("Rows = %v, want [steps[1]]", rows)
	}
	if !diags.Has(CodeUndecodableStep) {
		t.Errorf("no undecodable_step for the scalar entry: %v", diags)
	}
	encodeParses(t, s)
}

// TestRowsAliasedStepsList: `steps: *LList` decodes but is not addressable —
// Rows must say so instead of silently showing a different list.
func TestRowsAliasedStepsList(t *testing.T) {
	s := mustParseSrc(t, []byte("L: &LList\n  - action: log\n    message: m\nname: x\nsteps: *LList\n"))
	sc, _ := s.Decode()
	if len(sc.Steps) != 1 {
		t.Fatalf("the decoder produced the aliased list, measure again: %+v", sc.Steps)
	}
	rows, diags := s.Rows(sc)
	if len(rows) != 0 {
		t.Errorf("Rows = %v, want none (the index cannot name them)", rows)
	}
	if !diags.Has(CodeUndecodableStep) {
		t.Errorf("no undecodable_step naming the unaddressable decoded step: %v", diags)
	}
	var dd Diagnostic
	for _, d := range diags {
		if d.Code == CodeUndecodableStep {
			dd = d
		}
	}
	if dd.Ref.String() != "steps[0]" {
		t.Errorf("the diagnostic should name the Ref the decoded list shows, got %q", dd.Ref)
	}
	// And the structural paths refuse it too (no first step into an alias).
	if _, err := s.InsertStep(Ref{}, 0, "log"); err == nil {
		t.Error("InsertStep into an aliased steps list must be refused")
	}
}

// TestDroppedStepChildrenNotRows: a child of a refused step is not a row.
func TestDroppedStepChildrenNotRows(t *testing.T) {
	s := mustParseSrc(t, []byte(`name: x
steps:
  - action: loop
    message: a
    message: b
    steps:
      - action: wait
        duration: 1s
  - action: log
    message: sibling
`))
	sc, _ := s.Decode()
	rows, diags := s.Rows(sc)
	if len(rows) != 1 || rows[0].String() != "steps[1]" {
		t.Errorf("Rows = %v, want only the sibling at its index ref (the dropped parent and its children are not rows)", rows)
	}
	n := 0
	for _, d := range diags {
		if d.Code == CodeUndecodableStep {
			n++
		}
	}
	if n == 0 {
		t.Fatalf("no undecodable_step: %v", diags)
	}
	// The child sits under the dropped ancestor: reported with it, not as its
	// own duplicate-key finding, and not writable.
	if err := s.SetField(mustRef(t, "steps[0]/steps[0]"), "duration", strNode("2s")); err == nil ||
		!strings.Contains(err.Error(), CodeUndecodableStep) {
		t.Errorf("SetField under a dropped ancestor must be refused: %v", err)
	}
	if _, err := s.InsertStep(mustRef(t, "steps[0]"), 0, "log"); err == nil ||
		!strings.Contains(err.Error(), CodeUndecodableStep) {
		t.Errorf("InsertStep into a dropped parent must be refused: %v", err)
	}
	if _, err := s.ReorderStep(mustRef(t, "steps[0]"), mustRef(t, "steps[1]")); err == nil ||
		!strings.Contains(err.Error(), CodeUndecodableStep) {
		t.Errorf("ReorderStep on a dropped step must be refused: %v", err)
	}
}

// ---------------------------------------------------------------------------
// K3 — merge keys
// ---------------------------------------------------------------------------

const k3Src = `name: k3
steps:
  - &base {action: find_image, target: a.png, scale_ref: 682}
  - {<<: *base, label: copy}
`

func TestMergedKeyIsNotUnknownKey(t *testing.T) {
	s := mustParseSrc(t, []byte(k3Src))
	_, diags := s.Decode()
	for _, d := range diags {
		if d.Code == CodeUnknownKey && d.Field == "<<" {
			t.Errorf("`<<` reported as unknown_key (the decoder merges it): %+v", d)
		}
	}
	if diags.Has(CodeUnknownKey) {
		t.Errorf("unexpected unknown_key diagnostics: %v", diags)
	}
	// The merging step decodes with the merged fields.
	sc, _ := s.Decode()
	if len(sc.Steps) != 2 || sc.Steps[1].Target != "a.png" || sc.Steps[1].ScaleRef != 682 {
		t.Fatalf("the merged step did not decode: %+v", sc.Steps)
	}
	encodeParses(t, s)
}

func TestMergedChildIsReadOnlyButAddressable(t *testing.T) {
	s := mustParseSrc(t, []byte(k3Src))
	sc, _ := s.Decode()
	rows, diags := s.Rows(sc)
	if len(diags) != 0 {
		t.Fatalf("clean merge produced diagnostics: %v", diags)
	}
	if len(rows) != 2 || rows[1].String() != "steps[1]" {
		t.Fatalf("Rows = %v, want the merging step addressable at steps[1]", rows)
	}
	// Its own key is writable...
	if err := s.SetField(rows[1], "label", strNode("renamed")); err != nil {
		t.Errorf("SetField on the merging step's OWN key must work: %v", err)
	}
	// ...a merged key is refused, with a named reason.
	err := s.SetField(rows[1], "scale_ref", intNode(700))
	if err == nil || !strings.Contains(err.Error(), CodeAliasStepReadonly) {
		t.Errorf("SetField on a merged key must be refused with %s: %v", CodeAliasStepReadonly, err)
	} else if !strings.Contains(err.Error(), "merge") {
		t.Errorf("the refusal must name the merge as the reason: %v", err)
	}
	encodeParses(t, s)

	// A merged CHILD LIST is addressable below the merging step, and every
	// child (and descendant) is read-only naming the merge.
	src := `name: k3b
steps:
  - &base
    action: loop
    steps:
      - action: wait
        duration: 5s
  - {<<: *base, label: copy}
`
	s2 := mustParseSrc(t, []byte(src))
	sc2, _ := s2.Decode()
	rows2, diags2 := s2.Rows(sc2)
	if len(diags2) != 0 {
		t.Fatalf("merged children produced diagnostics: %v", diags2)
	}
	want := mustRef(t, "steps[1]/steps[0]")
	var found bool
	for _, r := range rows2 {
		if r.Equal(want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the merged child is not a row: %v", rows2)
	}
	if reason, ok := s2.ReadOnlyReason(want); !ok || !strings.Contains(reason, "merge") {
		t.Errorf("ReadOnlyReason(merged child) = %q/%v, want a merge reason", reason, ok)
	}
	if s2.IsAliasStep(want) {
		t.Error("a merged child is not an alias step; IsAliasStep must stay alias-only")
	}
	if err := s2.SetField(want, "duration", strNode("9s")); err == nil || !strings.Contains(err.Error(), CodeAliasStepReadonly) {
		t.Errorf("SetField on a merged child must be refused: %v", err)
	}
	if err := s2.DeleteStep(want); err == nil || !strings.Contains(err.Error(), CodeAliasStepReadonly) {
		t.Errorf("DeleteStep on a merged child must be refused (it would delete the anchored child): %v", err)
	}
	// The same node under the ANCHOR's own Ref stays writable.
	own := mustRef(t, "steps[0]/steps[0]")
	if err := s2.SetField(own, "duration", strNode("9s")); err != nil {
		t.Errorf("SetField on the anchored child must work: %v", err)
	}
	if !s2.SameNode(own, want) {
		t.Error("SameNode must see the merged child and the anchored child as the same node")
	}
	encodeParses(t, s2)
}

// TestMergeOrderOwnWins pins mapValueMerge's precedence (own > earlier <<
// source > later source).
func TestMergeOrderOwnWins(t *testing.T) {
	s := mustParseSrc(t, []byte(`name: mo
steps:
  - &a {message: from-a}
  - &b {message: from-b, region: from-b}
  - {<<: [*a, *b], message: own}
`))
	r := mustRef(t, "steps[2]")
	if got := s.FieldNode(r, "message"); got == nil || got.Value != "own" {
		t.Errorf("own key must win: %+v", got)
	}
	if got := s.FieldNode(r, "region"); got == nil || got.Value != "from-b" {
		t.Errorf("merged key must resolve through the sources: %+v", got)
	}
	keys := s.Keys(r)
	var merged []string
	for _, k := range keys {
		if k.Merged {
			merged = append(merged, k.Name)
		}
	}
	if strings.Join(merged, ",") != "region" {
		t.Errorf("Keys merged set = %v, want [region] (message is own)", merged)
	}
}

// ---------------------------------------------------------------------------
// K4 — null lists
// ---------------------------------------------------------------------------

// mustRefString is mustRef for table positions (mustRef takes *testing.T per
// call site; this keeps the case tables readable).
func mustRefString(t *testing.T, s string) Ref {
	t.Helper()
	return mustRef(t, s)
}

func TestNullStepsAcceptsFirstStep(t *testing.T) {
	cases := []struct {
		name, src, wantRef string
		parent             Ref
	}{
		{"root", "name: x\nsteps:\n", "steps[0]", Ref{}},
		{"step_branch", "name: x\nsteps:\n  - action: loop\n    steps:\n", "steps[0]/steps[0]", mustRefString(t, "steps[0]")},
		{"function", "name: x\nfunctions:\n  f:\n", "fn:f.steps[0]", Ref{Fn: "f"}},
		{"functions_bare", "name: x\nfunctions:\n", "fn:g.steps[0]", Ref{Fn: "g"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := mustParseSrc(t, []byte(c.src))
			r, err := s.InsertStep(c.parent, 0, "log")
			if err != nil {
				t.Fatalf("InsertStep into a null list: %v", err)
			}
			if r.String() != c.wantRef {
				t.Errorf("new ref = %q, want %q", r, c.wantRef)
			}
			out := encodeParses(t, s)
			if !strings.Contains(string(out), "- action: log") {
				t.Errorf("the first step is missing:\n%s", out)
			}
			if _, diags := s.Decode(); diags.Has(CodeUndecodableStep) {
				t.Errorf("the filled-in script is not clean: %v", diags)
			}
			sc, _ := s.Decode()
			if c.name == "root" && (len(sc.Steps) != 1 || sc.Steps[0].Action != "log") {
				t.Errorf("the inserted step did not decode: %+v", sc.Steps)
			}
		})
	}

	// A comment between the null key and what follows is not lost.
	s := mustParseSrc(t, []byte("name: x\nsteps:\n  # first step lands here\n"))
	if _, err := s.InsertStep(Ref{}, 0, "log"); err != nil {
		t.Fatal(err)
	}
	out := encodeParses(t, s)
	if !strings.Contains(string(out), "# first step lands here") {
		t.Errorf("the comment attached to the null steps: was dropped:\n%s", out)
	}

	// Real conflicts stay refused: a mapping in place of the list.
	s2 := mustParseSrc(t, []byte("name: x\nsteps:\n  also: nope\n"))
	if _, err := s2.InsertStep(Ref{}, 0, "log"); err == nil {
		t.Error("a mapping where the steps list belongs must still be refused")
	}
}

// ---------------------------------------------------------------------------
// K5 — script-level typos
// ---------------------------------------------------------------------------

func TestScriptLevelTypoIsReported(t *testing.T) {
	s := mustParseSrc(t, []byte("name: x\ntargt:\n  type: x11\nwindows:\n  class: foo\nfunction:\n  a: []\nsteps:\n  - action: log\n    message: m\n"))
	_, diags := s.Decode()
	wantFields := map[string]string{"targt": "target", "windows": "window", "function": "functions"}
	for field, sug := range wantFields {
		var found *Diagnostic
		for i, d := range diags {
			if d.Code == CodeUnknownKey && d.Field == field {
				found = &diags[i]
			}
		}
		if found == nil {
			t.Errorf("no unknown_key for the root typo %q: %v", field, diags)
			continue
		}
		if found.Severity != SeverityError {
			t.Errorf("%q must be an error (the decoder drops it): %v", field, found.Severity)
		}
		if !strings.Contains(found.Hint, sug) {
			t.Errorf("%q hint = %q, want the suggestion %q", field, found.Hint, sug)
		}
		if found.Line == 0 {
			t.Errorf("%q carries no line", field)
		}
	}
	// Ordering: the root findings come BEFORE the step diagnostics (K5), and a
	// clean root produces none.
	s2 := mustParseSrc(t, []byte("name: x\ntarget:\n  type: x11\nsteps:\n  - action: log\n    message: m\n"))
	_, d2 := s2.Decode()
	if d2.Has(CodeUnknownKey) {
		t.Errorf("valid script root keys reported: %v", d2)
	}
	// A step-level typo is still reported after the root ones.
	s3 := mustParseSrc(t, []byte("name: x\ntargt: 1\nsteps:\n  - action: log\n    simmilarity: 0.5\n"))
	_, d3 := s3.Decode()
	first, last := -1, -1
	for i, d := range d3 {
		if d.Code != CodeUnknownKey {
			continue
		}
		if d.Field == "targt" && first < 0 {
			first = i
		}
		if d.Field == "simmilarity" {
			last = i
		}
	}
	if first < 0 || last < 0 || first > last {
		t.Errorf("the root typo (idx %d) must be reported before the step typo (idx %d): %v", first, last, d3)
	}
}

// ---------------------------------------------------------------------------
// K8 — duplicate_key wording and the sibling re-decode
// ---------------------------------------------------------------------------

func TestDuplicateKeyTextMatchesReality(t *testing.T) {
	// Step level: the WHOLE step is refused, and the message must say so.
	s := mustParseSrc(t, []byte(k2Src))
	_, diags := s.Decode()
	var stepDup, rootDup *Diagnostic
	for i, d := range diags {
		if d.Code != CodeDuplicateKey {
			continue
		}
		if d.Ref.String() == "steps[0]" {
			stepDup = &diags[i]
		}
	}
	if stepDup == nil {
		t.Fatalf("no step-level duplicate_key: %v", diags)
	}
	if strings.Contains(stepDup.Message, "keeps one") {
		t.Errorf("the message still claims the old (wrong) behaviour: %q", stepDup.Message)
	}
	if !strings.Contains(stepDup.Message, "step") || !strings.Contains(stepDup.Message, "twice") {
		t.Errorf("message must name the whole step as the cost: %q", stepDup.Message)
	}

	// Root level: name AND steps go with it — but Decode re-decodes the
	// surviving siblings so the list survives.
	s2 := mustParseSrc(t, []byte("name: a\nname: b\nsteps:\n  - action: log\n    message: m\n"))
	sc2, d2 := s2.Decode()
	for i, d := range d2 {
		if d.Code == CodeDuplicateKey && d.Ref.IsZero() {
			rootDup = &d2[i]
		}
	}
	if rootDup == nil {
		t.Fatalf("no root-level duplicate_key: %v", d2)
	}
	if !strings.Contains(rootDup.Message, "whole document") {
		t.Errorf("the root message must name the real cost: %q", rootDup.Message)
	}
	if len(sc2.Steps) != 1 || sc2.Steps[0].Message != "m" {
		t.Errorf("K8: one root duplicate must cost the key, not the list: %+v", sc2.Steps)
	}
	rows, rdiags := s2.Rows(sc2)
	if len(rows) != 1 || rdiags.Has(CodeUndecodableStep) {
		t.Errorf("the surviving step must be a clean row: %v / %v", rows, rdiags)
	}
}

// ---------------------------------------------------------------------------
// K7 — Keys / BranchState / ReflowNotes
// ---------------------------------------------------------------------------

func TestKeysOfAStep(t *testing.T) {
	s := mustParseSrc(t, []byte(k3Src))
	// steps[1] = {<<: *base, label: copy} over &base {action,target,scale_ref}.
	keys := s.Keys(mustRef(t, "steps[1]"))
	byName := map[string]Key{}
	for _, k := range keys {
		byName[k.Name] = k
	}
	if len(keys) == 0 {
		t.Fatal("no keys on the merging step")
	}
	if keys[0].Name != "label" {
		t.Errorf("own keys must come first in document order, got %q", keys[0].Name)
	}
	if !byName["label"].Known || byName["label"].Merged || byName["label"].Ignored {
		t.Errorf("label: %+v, want Known, not Merged/Ignored", byName["label"])
	}
	if byName["label"].Line == 0 {
		t.Error("label carries no line")
	}
	for _, merged := range []string{"action", "target", "scale_ref"} {
		k, ok := byName[merged]
		if !ok {
			t.Errorf("merged key %q missing from Keys", merged)
			continue
		}
		if !k.Merged {
			t.Errorf("%q must be Merged", merged)
		}
		if !k.Known {
			t.Errorf("%q is a Step field, so Known", merged)
		}
	}
	// target is not documented for find_image's merged view? it IS read by
	// find_image (target: alias) — the point is the Merged flag, not ignored.
	// Unknown keys on a plain step: visible, Known=false, editable.
	s2 := mustParseSrc(t, []byte("name: x\nsteps:\n  - action: log\n    message: m\n    bogus_key: 1\n"))
	k2 := s2.Keys(mustRef(t, "steps[0]"))
	var bogus *Key
	for i, k := range k2 {
		if k.Name == "bogus_key" {
			bogus = &k2[i]
		}
	}
	if bogus == nil || bogus.Known || bogus.Merged {
		t.Errorf("the unknown key must be listed and not Known: %+v", bogus)
	}
	// Ignored: a real Step field the action never reads.
	s3 := mustParseSrc(t, []byte("name: x\nsteps:\n  - action: type\n    text: hi\n    clicks: 2\n"))
	k3 := s3.Keys(mustRef(t, "steps[0]"))
	var clicks *Key
	for i, k := range k3 {
		if k.Name == "clicks" {
			clicks = &k3[i]
		}
	}
	if clicks == nil || !clicks.Known || !clicks.Ignored {
		t.Errorf("clicks on a type step must be Known+Ignored: %+v", clicks)
	}
	// Alias step: resolves through the anchor.
	sa := mustParseSrc(t, fixture(t, "alias_script.yaml"))
	ka := sa.Keys(mustRef(t, "steps[1]"))
	if len(ka) == 0 {
		t.Error("Keys(alias step) must resolve through the anchor")
	}
	for _, k := range ka {
		if k.Name == "duration" && k.Line == 0 {
			t.Error("merged/anchor key without a line")
		}
	}
}

func TestBranchStateThroughAlias(t *testing.T) {
	s := mustParseSrc(t, []byte(`name: bs
steps:
  - &holder
    action: if_found
    find: image
    image: x.png
    steps:
      - action: log
        message: hit
  - *holder
  - action: loop
    count: 2
    steps: []
  - action: log
    message: plain
  - action: loop
    steps:
`))
	type c struct {
		ref  string
		b    Branch
		want BranchState
	}
	for _, tc := range []c{
		{"steps[0]", BranchSteps, BranchPopulated},
		{"steps[0]", BranchElse, BranchAbsent},
		{"steps[1]", BranchSteps, BranchPopulated}, // THE FIX: through the anchor
		{"steps[2]", BranchSteps, BranchEmpty},     // steps: []
		{"steps[3]", BranchSteps, BranchAbsent},    // no steps key at all
		{"steps[4]", BranchSteps, BranchEmpty},     // bare `steps:` (K4 shape)
	} {
		got, err := s.BranchState(mustRef(t, tc.ref), tc.b)
		if err != nil {
			t.Errorf("BranchState(%s,%v): %v", tc.ref, tc.b, err)
			continue
		}
		if got != tc.want {
			t.Errorf("BranchState(%s,%v) = %v, want %v", tc.ref, tc.b, got, tc.want)
		}
	}
	// A merged branch reports the anchored children too.
	sm := mustParseSrc(t, []byte(k3Src))
	if st, err := sm.BranchState(mustRef(t, "steps[0]"), BranchSteps); err != nil || st != BranchAbsent {
		t.Errorf("base has no steps: %v %v", st, err)
	}
	// Bad Ref → error.
	if _, err := s.BranchState(mustRef(t, "steps[99]"), BranchSteps); err == nil {
		t.Error("BranchState on an unresolvable Ref must error")
	}
}

func TestReflowNotesForCRLF(t *testing.T) {
	s := mustParseSrc(t, []byte("name: x\r\nsteps:\r\n  - action: log\r\n    message: m\r\n"))
	notes := s.ReflowNotes()
	if len(notes) == 0 || !strings.Contains(notes[0], "CRLF") {
		t.Fatalf("no CRLF note: %q", notes)
	}
	// The other four measured reflows, each on its own.
	for _, tc := range []struct{ src, want string }{
		{"---\nname: x\nsteps:\n  - action: log\n", "`---`"},
		{"name: x\n\nsteps:\n\n  - action: log\n", "blank line"},
		{"name: x\nsteps:\n  - action: find_image\n    similarity: 0.9            # alias for confidence\n", "padding"},
		{"name: x\nsteps:\n- action: log\n", "re-indented"},
		{"name: x   \nsteps:\n  - action: log\n", "trailing"},
	} {
		sn := mustParseSrc(t, []byte(tc.src))
		found := false
		for _, n := range sn.ReflowNotes() {
			if strings.Contains(n, tc.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no %q note in %q for src %q", tc.want, sn.ReflowNotes(), tc.src)
		}
	}
	// The canonical fixtures are written to encode untouched → no notes.
	for _, name := range []string{"commented_script.yaml", "alias_script.yaml"} {
		sn := mustParseSrc(t, fixture(t, name))
		if n := sn.ReflowNotes(); len(n) != 0 {
			t.Errorf("%s: the byte-identical fixture must need no notes, got %q", name, n)
		}
	}
}

// ---------------------------------------------------------------------------
// K12 — stale Refs
// ---------------------------------------------------------------------------

func TestMoveReturnsNewRef(t *testing.T) {
	_, s := fixtureSource(t)
	// MoveStep returns where the step landed.
	moved, err := s.MoveStep(mustRef(t, "steps[2]"), mustRef(t, "steps[1]"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "steps[1]/steps[1]"; moved.String() != want {
		t.Errorf("MoveStep returned %q, want %q", moved, want)
	}
	if s.LineOf(moved) == 0 {
		t.Errorf("the returned Ref does not resolve: %v", s.LineOf(moved))
	}
	sc, _ := s.Decode()
	if len(sc.Steps[1].Steps) != 2 || sc.Steps[1].Steps[1].Action != "wait" {
		t.Errorf("the moved step is not where the returned Ref says: %+v", sc.Steps[1].Steps)
	}
	// MoveStepIn names the branch it landed in.
	back, err := s.MoveStepIn(moved, mustRef(t, "steps[1]"), BranchElse)
	if err != nil {
		t.Fatal(err)
	}
	if want := "steps[1]/else[0]"; back.String() != want {
		t.Errorf("MoveStepIn returned %q, want %q", back, want)
	}
	// ReorderStep returns the position it actually took.
	re, err := s.ReorderStep(mustRef(t, "steps[1]/else[0]"), mustRef(t, "steps[1]/else[0]"))
	if err != nil {
		t.Fatal(err)
	}
	if re.String() != "steps[1]/else[0]" {
		t.Errorf("a no-op reorder returned %q", re)
	}
	// A move into the root list returns a root position.
	root, err := s.MoveStep(mustRef(t, "steps[1]/else[0]"), Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if root.String() != "steps[2]" {
		t.Errorf("MoveStep into the root returned %q, want steps[2]", root)
	}
	encodeParses(t, s)
}

func TestSameNodeAfterInsert(t *testing.T) {
	_, s := fixtureSource(t)
	sel := mustRef(t, "steps[1]") // the loop step, captured before the edit
	if !s.SameNode(sel, mustRef(t, "steps[1]")) {
		t.Fatal("before the edit a Ref names its own step")
	}
	loopNode := s.index[sel.String()]
	if _, err := s.InsertStep(Ref{}, 0, "notify"); err != nil {
		t.Fatal(err)
	}
	// The captured Ref still RESOLVES — and now names the inserted step, not
	// the loop step (K12). SameNode is how the caller notices.
	if s.SameNode(sel, mustRef(t, "steps[2]")) {
		t.Error("the loop step moved to steps[2]; the stale steps[1] must not claim it")
	}
	if s.index["steps[2]"] != loopNode {
		t.Fatal("the loop step is not at steps[2] after the insert")
	}
	// The row that inherited the captured Ref's position is a DIFFERENT node
	// than the one the capture meant — Rows names it, SameNode proves it.
	if s.SameNode(mustRef(t, "steps[1]"), mustRef(t, "steps[2]")) {
		t.Error("the notify step and the loop step are not the same node")
	}
	// The zero Ref and unresolvable Refs name no node: they never match.
	if s.SameNode(Ref{}, Ref{}) {
		t.Error("the zero Ref names no step and must not match")
	}
	if s.SameNode(mustRef(t, "steps[99]"), mustRef(t, "steps[99]")) {
		t.Error("an unresolvable Ref must not match, not even itself")
	}
}

// ---------------------------------------------------------------------------
// the CLI/HTTP text stays untouched (the ordering constraint)
// ---------------------------------------------------------------------------

// TestNodeDiagnosticsNeverReachTheListingText proves that none of this work
// leaks into what automation-list / GET /automation/scripts print: a file
// loaded with the node-level findings (root AND step typos) still gets the
// exact Error text the TYPED path produced before, element 0 of ValidateScript
// unchanged (the target: diagnostic first).
func TestNodeDiagnosticsNeverReachTheListingText(t *testing.T) {
	dir := t.TempDir()
	body := "name: typo\nsimilarty: 0.8\ntargt:\n  type: vnc\ntarget:\n  type: vnc\n  vfb_width: 99999\nsteps:\n  - action: ocr\n    similarty: 0.5\n"
	if err := os.WriteFile(filepath.Join(dir, "typo.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	sums, err := ListStoredScripts(dir)
	if err != nil || len(sums) != 1 {
		t.Fatalf("ListStoredScripts: %v (%d)", err, len(sums))
	}
	// The node kernel sees three unknown_key findings on this file...
	s, _, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	_, diags := s.Decode()
	nUnknown := 0
	for _, d := range diags {
		if d.Code == CodeUnknownKey {
			nUnknown++
		}
	}
	if nUnknown < 3 {
		t.Fatalf("the kernel is not even seeing the typos: %v", diags)
	}
	// ...and the listing prints none of them: the Error column is the typed
	// target_bounds text, the same string the pre-review kernel returned.
	want := "target: vfb_width 99999 is outside 64..7680 px (the virtual display Xvfb allocates up front)"
	if sums[0].Error != want {
		t.Errorf("the Error column changed:\n got %q\nwant %q", sums[0].Error, want)
	}
	if sums[0].Valid {
		t.Error("the script must stay invalid for the TYPED reason")
	}
}
