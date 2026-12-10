package autodsl

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// roundtrip_test.go is the plan Phase C test row (§8) plus the step-8b
// required-test list. The test names are the grep handles the next agents use.
//
// The fixture's address map (pkg/autodsl/testdata/commented_script.yaml):
//
//	steps[0]                       log   (label + inline comment + a dangling commented-out step)
//	steps[1]                       loop  (count + steps)
//	steps[1]/steps[0]              if_found (similarty typo + steps + else)
//	steps[1]/steps[0]/steps[0]     click
//	steps[1]/steps[0]/else[0]      wait
//	steps[2]                       wait  (with an empty flow list `steps: []`)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func mustParseSrc(t *testing.T, src []byte) *Source {
	t.Helper()
	s, diags, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse: %v (%v)", err, diags)
	}
	return s
}

func mustEncode(t *testing.T, s *Source) []byte {
	t.Helper()
	out, err := s.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return out
}

func mustRef(t *testing.T, s string) Ref {
	t.Helper()
	r, err := ParseRef(s)
	if err != nil {
		t.Fatalf("ParseRef(%q): %v", s, err)
	}
	return r
}

func strNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func intNode(v int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(v)}
}

// lineOf finds the 1-based line of the nth (1-based) occurrence of want,
// counting every line including comments.
func lineOf(t *testing.T, src []byte, want string, nth int) int {
	t.Helper()
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, want) {
			nth--
			if nth == 0 {
				return i + 1
			}
		}
	}
	t.Fatalf("lineOf: %q not found %d time(s) in the source", want, nth)
	return 0
}

// lineOfCode is lineOf over non-comment lines: the fixture comments a whole
// step out on purpose, and `- action: notify` in prose is not a step.
func lineOfCode(t *testing.T, src []byte, want string, nth int) int {
	t.Helper()
	for i, line := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.Contains(line, want) {
			nth--
			if nth == 0 {
				return i + 1
			}
		}
	}
	t.Fatalf("lineOfCode: %q not found %d time(s) outside comments", want, nth)
	return 0
}

// commentBag counts trimmed comment lines (the reflow moves indentation, never
// the comment text, so the comparison is on trimmed content). This is the
// WHOLE-LINE half only — see inlineCommentBag for the half K9 measured as
// unguarded.
func commentBag(src []byte) map[string]int {
	bag := map[string]int{}
	for _, line := range strings.Split(string(src), "\n") {
		if tr := strings.TrimSpace(line); strings.HasPrefix(tr, "#") {
			bag[tr]++
		}
	}
	return bag
}

// inlineCommentBag counts every node.LineComment in the document — the
// comments that SHARE a line with a key, a value or a step
// (`message: hi # note`). K9 measured that the old check could not see them:
// deleting EVERY LineComment still reported "0 lost" and passed on all six
// files. The tree is walked before and after, so the bag is per comment TEXT,
// count-aware, position-independent (the reflow moves attachment, never
// content). Aliased subtrees are visited twice (yaml.v3 shares the anchored
// node); the walk does that identically before and after, so the comparison
// holds.
func inlineCommentBag(t *testing.T, src []byte) map[string]int {
	t.Helper()
	bag := map[string]int{}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		t.Fatalf("inlineCommentBag: re-parse: %v", err)
	}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if c := strings.TrimSpace(n.LineComment); c != "" {
			bag[c]++
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	for _, c := range doc.Content {
		walk(c)
	}
	return bag
}

// allComments is the bag the strengthened guard compares: whole-line comments
// AND the inline comments of keys, values and steps (K9).
func allComments(t *testing.T, src []byte) map[string]int {
	t.Helper()
	bag := commentBag(src)
	for k, n := range inlineCommentBag(t, src) {
		bag[k] += n
	}
	return bag
}

// missingComments returns the comments of before that the after text does not
// carry (count-aware, whole-line and inline alike).
func missingComments(t *testing.T, before, after []byte) []string {
	t.Helper()
	b, a := allComments(t, before), allComments(t, after)
	var missing []string
	for k, n := range b {
		if a[k] < n {
			missing = append(missing, fmt.Sprintf("%q (wanted %d, found %d)", k, n, a[k]))
		}
	}
	return missing
}

// keyOrderProblems walks two node trees in parallel and returns the FIRST
// mapping whose key list differs (or whose shape diverges at all).
func keyOrderProblems(before, after *yaml.Node) string {
	var walk func(a, b *yaml.Node, path string) string
	walk = func(a, b *yaml.Node, path string) string {
		if a.Kind != b.Kind || len(a.Content) != len(b.Content) {
			return fmt.Sprintf("%s: tree shape changed (%s/%d entries -> %s/%d entries)", path, kindName(a.Kind), len(a.Content), kindName(b.Kind), len(b.Content))
		}
		if a.Kind == yaml.MappingNode {
			for i := 0; i < len(a.Content); i += 2 {
				ka, kb := a.Content[i].Value, b.Content[i].Value
				if ka != kb {
					return fmt.Sprintf("%s: key %d is %q before, %q after", path, i/2, ka, kb)
				}
			}
		}
		for i := range a.Content {
			sub := fmt.Sprintf("%s/%d", path, i)
			if a.Kind == yaml.MappingNode && i%2 == 0 {
				sub = fmt.Sprintf("%s.%s", path, a.Content[i].Value)
			}
			if p := walk(a.Content[i], b.Content[i], sub); p != "" {
				return p
			}
		}
		return ""
	}
	return walk(before, after, "")
}

func parseNode(t *testing.T, src []byte) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal(src, &n); err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	return n.Content[0]
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// ---------------------------------------------------------------------------
// Phase C row: byte identity and the no-op edit contract
// ---------------------------------------------------------------------------

func TestNoOpEncodeIsByteIdenticalOnCanonicalFixture(t *testing.T) {
	for _, name := range []string{"commented_script.yaml", "alias_script.yaml"} {
		src := fixture(t, name)
		s := mustParseSrc(t, src)
		out := mustEncode(t, s)
		if string(out) != string(src) {
			t.Errorf("%s: encode(Parse(x)) != x\n--- got ---\n%s\n--- want ---\n%s", name, out, src)
		}
		// Determinism: the same tree always encodes to the same bytes.
		if again := string(mustEncode(t, s)); again != string(out) {
			t.Errorf("%s: Encode is not deterministic", name)
		}
	}
}

func TestNoOpEditKeepsCommentsAndKeyOrder(t *testing.T) {
	type target struct {
		name string
		src  []byte
	}
	var targets []target
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			src, err := os.ReadFile(filepath.Join("testdata", e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			targets = append(targets, target{"testdata/" + e.Name(), src})
		}
	}
	// The operator's real scripts, when present. They are READ-ONLY input
	// (AGENTS.md): nothing here writes into automations/.
	dir := filepath.Join("..", "..", "automations")
	ents, dirErr := os.ReadDir(dir)
	if dirErr != nil {
		// K9(b): a silent t.Logf let the operator-script half pass without
		// ever running. Its absence is now a LOUD, greppable skip raised at
		// the END (the testdata subtests below run either way).
		t.Logf("AUTOMATIONS-DIR: no automations directory to check (%v)", dirErr)
	} else {
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
				continue
			}
			src, err := ReadFile(filepath.Join(dir, e.Name())) // the 4 MiB bound
			if err != nil {
				t.Errorf("%s: %v", e.Name(), err)
				continue
			}
			targets = append(targets, target{filepath.Join("automations", e.Name()), src})
		}
	}

	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			s := mustParseSrc(t, tg.src)
			// The no-op EDIT: append a key to the first step and clear it
			// again. A kernel that reorders on append cannot undo its way
			// back to the original key order, so this is what turns the
			// sort-keys mutation red; a correct kernel ends with a tree
			// identical to the one Parse built.
			//
			// K9(c): the probe key is chosen so the probe can NEVER delete
			// an operator's field. The OLD probe ("when" on Flatten[0]) was
			// safe only while no shipped script's first step had a `when` —
			// one added later would have been silently cleared. The first
			// ABSENT key of the candidate list is used, and its absence is
			// asserted right before the edit.
			script, _ := s.Decode()
			refs := Flatten(script)
			probeKey := ""
			if len(refs) > 0 {
				r := refs[0]
				for _, cand := range []string{"when", "label", "region", "scale_ref"} {
					if s.FieldNode(r, cand) == nil {
						probeKey = cand
						break
					}
				}
				if probeKey == "" {
					t.Fatalf("every probe candidate key is present on %s; refusing to run a probe that could delete an operator field", r)
				}
				if s.FieldNode(r, probeKey) != nil {
					t.Fatalf("BUG IN THE PROBE: key %q already on %s; ClearField would delete an operator field", probeKey, r)
				}
				if err := s.SetField(r, probeKey, strNode("1 == 1")); err != nil {
					t.Fatalf("probe SetField(%s, %s): %v", r, probeKey, err)
				}
				if err := s.ClearField(r, probeKey); err != nil {
					t.Fatalf("probe ClearField(%s, %s): %v", r, probeKey, err)
				}
			}
			out := mustEncode(t, s)

			before := len(allComments(t, tg.src))
			miss := missingComments(t, tg.src, out)
			orderProblem := keyOrderProblems(parseNode(t, tg.src), parseNode(t, out))
			sb, db := s.Decode()
			after := mustParseSrc(t, out)
			sa, _ := after.Decode()
			semanticsEqual := reflect.DeepEqual(sb, sa)

			// K9(b): the per-file verdict is printed even when the run
			// passes — grep it with `go test -v | grep VERDICT`.
			t.Logf("VERDICT %s: %d comment texts in, %d lost; key order held=%v; Decode equal=%v (diags: %d)",
				tg.name, before, len(miss), orderProblem == "", semanticsEqual, len(db))
			if len(miss) > 0 {
				t.Errorf("comments lost (first few): %v", miss)
			}
			if orderProblem != "" {
				t.Errorf("key order changed: %s", orderProblem)
			}
			if !semanticsEqual {
				t.Errorf("Decode(before) != Decode(after)")
			}
		})
	}

	// K9(b): the operator-script half could not run at all — say so loudly,
	// greppably, after the testdata verdicts are on the record.
	if dirErr != nil {
		t.Skipf("AUTOMATIONS-DIR-MISSING: %s is absent (%v): the operator-script half of this guard NEVER RAN — run it from a full checkout", dir, dirErr)
	}
}

// ---------------------------------------------------------------------------
// Parse refusals
// ---------------------------------------------------------------------------

func TestMultiDocumentIsRefused(t *testing.T) {
	src := fixture(t, "commented_script.yaml")
	two := append(append([]byte{}, src...), []byte("---\nname: Second\nsteps:\n  - action: log\n")...)
	s, diags, err := Parse(two)
	if err == nil {
		t.Fatal("a two-document stream must not parse into an editable Source")
	}
	if s != nil {
		t.Error("Parse returned a Source alongside the multi_document error; the caller must not be able to save it")
	}
	if !diags.Has(CodeMultiDocument) {
		t.Errorf("no multi_document diagnostic: %v", diags)
	}
	// A trailing `---` with nothing behind it carries no content: tolerated.
	if _, d, err := Parse([]byte("name: x\nsteps:\n  - action: log\n---\n")); err != nil {
		t.Errorf("a bare trailing document separator was refused: %v (%v)", err, d)
	}
	// `---` followed by only a comment: measured, the parser hands that
	// comment to the FIRST document's tree (the trailing node's foot), so
	// there is nothing to lose and the file is editable. It must therefore
	// parse AND the comment must survive the encode.
	s2, d2, err := Parse(append(append([]byte{}, src...), []byte("---\n# orphaned note\n")...))
	if err != nil {
		t.Fatalf("a trailing comment-only document was refused: %v (%v)", err, d2)
	}
	if out := mustEncode(t, s2); !strings.Contains(string(out), "# orphaned note") {
		t.Errorf("the orphaned note was not kept by the encode:\n%s", out)
	}
}

func TestEmptyFileIsRefused(t *testing.T) {
	for _, src := range []string{"", "   \n\t\n", "# only a comment\n# two lines\n", "\n\n\n"} {
		s, _, err := Parse([]byte(src))
		if err == nil || s != nil {
			t.Errorf("Parse(%q): want an error naming the empty document, got err=%v", src, err)
			continue
		}
		if !strings.Contains(err.Error(), "empty") {
			t.Errorf("Parse(%q): error %q does not name the empty document", src, err)
		}
	}
}

// ---------------------------------------------------------------------------
// aliases
// ---------------------------------------------------------------------------

func TestAliasStepIsReadOnly(t *testing.T) {
	src := fixture(t, "alias_script.yaml")
	s := mustParseSrc(t, src)
	alias := mustRef(t, "steps[1]")
	anchor := mustRef(t, "steps[0]")

	if !s.IsAliasStep(alias) {
		t.Fatal("steps[1] is `- *pause` and must be indexed as an alias")
	}
	if _, err := s.StepNode(alias); err == nil || !strings.Contains(err.Error(), CodeAliasStepReadonly) {
		t.Errorf("StepNode(alias): want %s error, got %v", CodeAliasStepReadonly, err)
	}
	if err := s.SetField(alias, "duration", strNode("99s")); err == nil || !strings.Contains(err.Error(), CodeAliasStepReadonly) {
		t.Errorf("SetField(alias): want %s error, got %v", CodeAliasStepReadonly, err)
	}
	// The anchor itself is writable, and the alias keeps round-tripping.
	if err := s.SetField(anchor, "duration", strNode("9s")); err != nil {
		t.Fatalf("SetField(anchor): %v", err)
	}
	out := mustEncode(t, s)
	if !strings.Contains(string(out), "- *pause") || !strings.Contains(string(out), "&pause") {
		t.Fatalf("the anchor/alias pair did not survive the edit:\n%s", out)
	}
	sc, _ := s.Decode()
	if len(sc.Steps) != 3 || sc.Steps[0].Duration != "9s" || sc.Steps[1].Duration != "9s" {
		t.Fatalf("both the anchor and its alias must see the anchor's edit: %+v", sc.Steps)
	}
	// And the encoded text is still a valid document with the alias intact.
	if _, _, err := Parse(out); err != nil {
		t.Fatalf("re-Parse of the edited alias fixture: %v", err)
	}
	// Deleting the anchored step would leave the alias dangling (measured:
	// the encoder emits `- *pause` with NO error and the result does not
	// parse), so it must be refused; deleting the alias is fine.
	if err := s.DeleteStep(anchor); err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Errorf("DeleteStep(anchor in use): want an anchor refusal, got %v", err)
	}
	if err := s.DeleteStep(alias); err != nil {
		t.Errorf("DeleteStep(alias): %v", err)
	}
	// The same dangling-anchor trap exists for a value node: replacing the
	// anchored VALUE of a field another step aliases must be refused too
	// (measured: the encoder emits `- *m` happily and the result does not
	// parse).
	s2 := mustParseSrc(t, []byte("steps:\n  - action: log\n    message: &m hello\n  - action: log\n    message: *m\n"))
	if err := s2.SetField(mustRef(t, "steps[0]"), "message", strNode("bye")); err == nil || !strings.Contains(err.Error(), "anchor") {
		t.Errorf("SetField over an anchored value in use: want an anchor refusal, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// SetField / ClearField
// ---------------------------------------------------------------------------

func fixtureSource(t *testing.T) ([]byte, *Source) {
	t.Helper()
	src := fixture(t, "commented_script.yaml")
	return src, mustParseSrc(t, src)
}

func TestSetFieldNeverReordersKeys(t *testing.T) {
	src, s := fixtureSource(t)
	// `count` is the MIDDLE key of the loop step (action, count, steps).
	loop := mustRef(t, "steps[1]")
	if err := s.SetField(loop, "count", intNode(5)); err != nil {
		t.Fatal(err)
	}
	out := mustEncode(t, s)
	a := strings.Split(string(src), "\n")
	b := strings.Split(string(out), "\n")
	if len(a) != len(b) {
		t.Fatalf("the edit changed the line count (%d -> %d):\n%s", len(a), len(b), out)
	}
	changed := 0
	for i := range a {
		if a[i] != b[i] {
			changed++
			t.Logf("changed line %d: %q -> %q", i+1, a[i], b[i])
		}
	}
	if changed != 1 {
		t.Errorf("a value change must touch exactly one line, touched %d:\n%s", changed, out)
	}
	if !strings.Contains(string(out), "count: 5") {
		t.Errorf("the new value is missing:\n%s", out)
	}
	// Replacing the value of a key that CARRIES an inline comment must keep
	// the comment (the parser attaches it to the value node, and SetField
	// inherits the old node's comment attachment).
	if err := s.SetField(mustRef(t, "steps[0]"), "message", strNode("edited")); err != nil {
		t.Fatal(err)
	}
	out2 := mustEncode(t, s)
	if !strings.Contains(string(out2), "# inline on the message value") {
		t.Errorf("replacing a value dropped its inline comment:\n%s", out2)
	}

	// The append half: adding a NEW key to a step whose keys are not in
	// alphabetical order (action, message, label) must add exactly one line
	// and move nothing. A kernel that sorts the mapping before appending
	// rewrites the message/label pair as well.
	s3 := mustParseSrc(t, src)
	if err := s3.SetField(mustRef(t, "steps[0]"), "region", strNode("TR")); err != nil {
		t.Fatal(err)
	}
	out3 := strings.Split(string(mustEncode(t, s3)), "\n")
	if len(out3) != len(a)+1 {
		t.Errorf("appending one key must add exactly one line (%d lines, want %d):\n%s", len(out3), len(a)+1, strings.Join(out3, "\n"))
	}
	added := -1
	for i := range out3 {
		if strings.Contains(out3[i], "region: TR") {
			added = i
			break
		}
	}
	if added < 0 {
		t.Fatalf("the appended key is missing:\n%s", strings.Join(out3, "\n"))
	}
	rest := append(append([]string{}, out3[:added]...), out3[added+1:]...)
	if !reflect.DeepEqual(rest, a) {
		t.Errorf("apart from the appended line the file changed: %v vs %v", rest, a)
	}
}

func TestAppendKeyGoesLast(t *testing.T) {
	src, s := fixtureSource(t)
	ifFound := mustRef(t, "steps[1]/steps[0]")
	if err := s.SetField(ifFound, "scale_ref", intNode(682)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetField(ifFound, "region", strNode("TR")); err != nil {
		t.Fatal(err)
	}
	out := mustEncode(t, s)
	// Exactly one added line per appended key, nothing else moved.
	if got, want := len(strings.Split(string(out), "\n")), len(strings.Split(string(src), "\n"))+2; got != want {
		t.Errorf("two appended keys must add exactly two lines (%d, want %d):\n%s", got, want, out)
	}
	regionLine := lineOf(t, out, "region: TR", 1)
	scaleLine := lineOf(t, out, "scale_ref: 682", 1)
	elseLine := lineOf(t, out, "else:", 1)
	if !(elseLine < scaleLine && scaleLine < regionLine) {
		t.Errorf("appended keys are not last (else:%d scale:%d region:%d):\n%s", elseLine, scaleLine, regionLine, out)
	}
	sc, _ := s.Decode()
	if sc.Steps[1].Steps[0].ScaleRef != 682 || sc.Steps[1].Steps[0].Region != "TR" {
		t.Errorf("appended fields did not decode: %+v", sc.Steps[1].Steps[0])
	}
}

func TestClearFieldRemovesThePair(t *testing.T) {
	_, s := fixtureSource(t)
	ifFound := mustRef(t, "steps[1]/steps[0]")
	if err := s.ClearField(ifFound, "similarty"); err != nil {
		t.Fatal(err)
	}
	out := mustEncode(t, s)
	if strings.Contains(string(out), "similarty") {
		t.Errorf("the key survived:\n%s", out)
	}
	// The commented-out step elsewhere in the file must not be touched.
	if !strings.Contains(string(out), "#- action: notify") {
		t.Errorf("an unrelated comment block was lost:\n%s", out)
	}
	if err := s.ClearField(ifFound, "similarty"); err == nil {
		t.Error("ClearField of an absent key must error, not pass silently")
	}
}

func TestClearFieldKeepsDanglingComment(t *testing.T) {
	_, s := fixtureSource(t)
	// The commented-out notify block sits between `label: start` (steps[0]'s
	// LAST key) and the next entry; the parser attaches it to the label key's
	// foot, so a naive ClearField(label) would delete it with the pair.
	if err := s.ClearField(mustRef(t, "steps[0]"), "label"); err != nil {
		t.Fatal(err)
	}
	out := mustEncode(t, s)
	for _, want := range []string{"# The next step is commented out, whole:", "#- action: notify", `#  title: "Success"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("comment %q lost when the pair it hangs off was cleared:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "label:") {
		t.Errorf("the cleared key survived:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// Decode diagnostics
// ---------------------------------------------------------------------------

func TestTypeErrorIsReportedNotSwallowed(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: loop\n    count: notanumber\n")
	s := mustParseSrc(t, src)
	sc, diags := s.Decode()
	if !diags.Has(CodeTypeError) {
		t.Fatalf("no type_error diagnostic: %v", diags)
	}
	var d *Diagnostic
	for i := range diags {
		if diags[i].Code == CodeTypeError {
			d = &diags[i]
		}
	}
	if d.Severity != SeverityError {
		t.Errorf("type_error must be an error, got %s", d.Severity)
	}
	if d.Line != 4 {
		t.Errorf("the diagnostic must name the offending line (4), got %d: %s", d.Line, d.Message)
	}
	// And the PARTIAL script comes back: the step itself decoded.
	if len(sc.Steps) != 1 || sc.Steps[0].Action != "loop" {
		t.Fatalf("Decode must return the partial script, got %+v", sc.Steps)
	}
}

func TestDuplicateKeyFoundByNodeWalk(t *testing.T) {
	// Measured: yaml.Unmarshal reports NO error for this input.
	src := []byte("name: x\nsteps:\n  - action: log\n    message: a\n    message: b\n")
	s := mustParseSrc(t, src)
	_, diags := s.Decode()
	if !diags.Has(CodeDuplicateKey) {
		t.Fatalf("the node walk missed the duplicate: %v", diags)
	}
	var d Diagnostic
	for _, x := range diags {
		if x.Code == CodeDuplicateKey {
			d = x
		}
	}
	if d.Severity != SeverityError {
		t.Errorf("duplicate_key must be an error, got %s", d.Severity)
	}
	if d.Path != "steps[0].message" {
		t.Errorf("Path = %q, want steps[0].message", d.Path)
	}
	if d.Line != 5 {
		t.Errorf("Line = %d, want 5 (the SECOND occurrence)", d.Line)
	}
	if d.ListIndex != 0 || d.Ref.String() != "steps[0]" {
		t.Errorf("position = %s/%d, want steps[0]/0", d.Ref, d.ListIndex)
	}
	// A duplicate at the script level too (no step to blame).
	src2 := []byte("name: a\nname: b\nsteps:\n  - action: log\n    message: m\n")
	s2 := mustParseSrc(t, src2)
	_, d2 := s2.Decode()
	if !d2.Has(CodeDuplicateKey) {
		t.Fatalf("script-level duplicate missed: %v", d2)
	}
}

func TestUnknownKeyGetsRefAndLine(t *testing.T) {
	src := fixture(t, "commented_script.yaml")
	s := mustParseSrc(t, src)
	_, diags := s.Decode()
	var found *Diagnostic
	for i, d := range diags {
		if d.Field == "similarty" {
			found = &diags[i]
		}
	}
	if found == nil {
		t.Fatalf("no diagnostic for the fixture's similarty typo: %v", diags)
	}
	if found.Code != CodeUnknownKey {
		t.Errorf("code = %q, want %q", found.Code, CodeUnknownKey)
	}
	if want := "steps[1]/steps[0]"; found.Ref.String() != want {
		t.Errorf("Ref = %q, want %q", found.Ref, want)
	}
	if want := "steps[1]/steps[0].similarty"; found.Path != want {
		t.Errorf("Path = %q, want %q", found.Path, want)
	}
	if want := lineOf(t, src, "similarty:", 1); found.Line != want {
		t.Errorf("Line = %d, want %d (grep -n similarty)", found.Line, want)
	}
	if found.ListIndex != 0 {
		t.Errorf("ListIndex = %d, want 0 (index in its own list)", found.ListIndex)
	}
	if want := []string{"loop steps"}; !reflect.DeepEqual(found.Context, want) {
		t.Errorf("Context = %q, want %q", found.Context, want)
	}
	if found.Hint == "" || !strings.Contains(found.Hint, "similarity") {
		t.Errorf("the Levenshtein suggestion did not reach the hint: %q", found.Hint)
	}
}

// ---------------------------------------------------------------------------
// structural edits
// ---------------------------------------------------------------------------

func TestFlowAndBlockSequencesBothAcceptAnInsert(t *testing.T) {
	t.Run("flow_empty", func(t *testing.T) {
		s := mustParseSrc(t, []byte("name: x\nsteps: []\n"))
		r, err := s.InsertStep(Ref{}, 0, "log")
		if err != nil {
			t.Fatal(err)
		}
		if r.String() != "steps[0]" {
			t.Errorf("new ref = %q", r)
		}
		out := mustEncode(t, s)
		if want := "name: x\nsteps: [{action: log}]\n"; string(out) != want {
			t.Errorf("flow sequence lost its brackets:\ngot  %q\nwant %q", out, want)
		}
		sc, _ := s.Decode()
		if len(sc.Steps) != 1 || sc.Steps[0].Action != "log" {
			t.Errorf("the inserted step did not decode: %+v", sc.Steps)
		}
	})
	t.Run("flow_two_entries_insert_middle", func(t *testing.T) {
		s := mustParseSrc(t, []byte("name: x\nsteps: [{action: log}, {action: wait}]\n"))
		if _, err := s.InsertStep(Ref{}, 1, "notify"); err != nil {
			t.Fatal(err)
		}
		out := mustEncode(t, s)
		if !strings.Contains(string(out), "{action: notify}") {
			t.Errorf("insert into a populated flow sequence:\n%s", out)
		}
		sc, _ := s.Decode()
		if len(sc.Steps) != 3 || sc.Steps[1].Action != "notify" {
			t.Errorf("order after the flow insert: %+v", sc.Steps)
		}
	})
	t.Run("block", func(t *testing.T) {
		_, s := fixtureSource(t)
		loop := mustRef(t, "steps[1]")
		r, err := s.InsertStep(loop, 1, "log")
		if err != nil {
			t.Fatal(err)
		}
		if want := "steps[1]/steps[1]"; r.String() != want {
			t.Errorf("new ref = %q, want %q", r, want)
		}
		sc, _ := s.Decode()
		if len(sc.Steps[1].Steps) != 2 || sc.Steps[1].Steps[1].Action != "log" {
			t.Errorf("block insert did not decode: %+v", sc.Steps[1].Steps)
		}
	})
	t.Run("else_branch", func(t *testing.T) {
		_, s := fixtureSource(t)
		ifFound := mustRef(t, "steps[1]/steps[0]")
		r, err := s.InsertStepIn(ifFound, BranchElse, 0, "notify")
		if err != nil {
			t.Fatal(err)
		}
		if want := "steps[1]/steps[0]/else[0]"; r.String() != want {
			t.Errorf("new ref = %q, want %q", r, want)
		}
		sc, _ := s.Decode()
		if sc.Steps[1].Steps[0].Else[0].Action != "notify" {
			t.Errorf("insert into the else branch: %+v", sc.Steps[1].Steps[0].Else)
		}
	})
	t.Run("creates_a_missing_branch", func(t *testing.T) {
		_, s := fixtureSource(t)
		logStep := mustRef(t, "steps[0]")
		r, err := s.InsertStep(logStep, 0, "wait")
		if err != nil {
			t.Fatal(err)
		}
		if want := "steps[0]/steps[0]"; r.String() != want {
			t.Errorf("new ref = %q, want %q", r, want)
		}
		sc, _ := s.Decode()
		if len(sc.Steps[0].Steps) != 1 || sc.Steps[0].Steps[0].Action != "wait" {
			t.Errorf("created branch did not decode: %+v", sc.Steps[0])
		}
	})
	t.Run("root_of_a_script_without_steps", func(t *testing.T) {
		s := mustParseSrc(t, []byte("name: bare\n"))
		r, err := s.InsertStep(Ref{}, 0, "log")
		if err != nil {
			t.Fatal(err)
		}
		if r.String() != "steps[0]" {
			t.Errorf("new ref = %q", r)
		}
		out := mustEncode(t, s)
		if !strings.Contains(string(out), "- action: log") {
			t.Errorf("created root list:\n%s", out)
		}
	})
	t.Run("clamps", func(t *testing.T) {
		_, s := fixtureSource(t)
		if r, err := s.InsertStep(Ref{}, 99, "log"); err != nil || r.String() != "steps[3]" {
			t.Errorf("at=99 must clamp to the end, got %q %v", r, err)
		}
		if r, err := s.InsertStep(Ref{}, -3, "log"); err != nil || r.String() != "steps[0]" {
			t.Errorf("at=-3 must clamp to 0, got %q %v", r, err)
		}
	})
}

func TestDeleteLastStepKeepsFileLoadable(t *testing.T) {
	_, s := fixtureSource(t)
	sc, _ := s.Decode()
	for len(sc.Steps) > 0 {
		// The first top-level step, re-resolved every round (indices shift).
		if err := s.DeleteStep(mustRef(t, "steps[0]")); err != nil {
			t.Fatal(err)
		}
		sc, _ = s.Decode()
	}
	out := mustEncode(t, s)
	if !strings.Contains(string(out), "steps: []") {
		t.Errorf("deleting every top-level step must leave a valid empty list:\n%s", out)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "emptied.yaml")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	// The engine's own loader must still PARSE the bytes: it refuses with
	// "has no steps", which is the honest answer, not a parse error.
	_, _, err := LoadScript(path, dir)
	if err == nil {
		t.Fatal("an empty script must not load as runnable")
	}
	if !strings.Contains(err.Error(), "has no steps") {
		t.Errorf("LoadScript must report the missing steps, not a parse failure: %v", err)
	}

	// Deleting a branch's last CHILD leaves steps: [] too, never a dangling
	// `- ` and never a null.
	s2 := mustParseSrc(t, fixture(t, "commented_script.yaml"))
	if err := s2.DeleteStep(mustRef(t, "steps[1]/steps[0]/steps[0]")); err != nil {
		t.Fatal(err)
	}
	out2 := mustEncode(t, s2)
	sc2, _ := s2.Decode()
	if len(sc2.Steps[1].Steps[0].Steps) != 0 {
		t.Errorf("the branch should be empty: %+v", sc2.Steps[1].Steps[0].Steps)
	}
	if !strings.Contains(string(out2), "steps: []") {
		t.Errorf("an emptied branch must render as `steps: []`:\n%s", out2)
	}
	if _, _, err := Parse(out2); err != nil {
		t.Errorf("re-Parse after emptying a branch: %v\n%s", err, out2)
	}
}

func TestDeleteStepKeepsDanglingComment(t *testing.T) {
	_, s := fixtureSource(t)
	// The commented-out block hangs off steps[0]'s last key; deleting the
	// step it hangs off must move it, not delete it.
	if err := s.DeleteStep(mustRef(t, "steps[0]")); err != nil {
		t.Fatal(err)
	}
	out := mustEncode(t, s)
	for _, want := range []string{"#- action: notify", `#  title: "Success"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("comment %q lost when the step it hangs off was deleted:\n%s", want, out)
		}
	}
}

func TestMoveIntoOwnChildRefused(t *testing.T) {
	_, s := fixtureSource(t)
	loop := mustRef(t, "steps[1]")
	child := mustRef(t, "steps[1]/steps[0]")
	if _, err := s.MoveStep(loop, child); err == nil || !strings.Contains(err.Error(), "own subtree") {
		t.Errorf("moving a step into its own child must be refused, got %v", err)
	}
	deep := mustRef(t, "steps[1]/steps[0]/else[0]")
	if _, err := s.MoveStep(loop, deep); err == nil || !strings.Contains(err.Error(), "own subtree") {
		t.Errorf("moving a step into a deeper descendant must be refused, got %v", err)
	}
	if _, err := s.MoveStep(loop, loop); err == nil || !strings.Contains(err.Error(), "own subtree") {
		t.Errorf("moving a step into itself must be refused, got %v", err)
	}
	// Nothing changed.
	out := mustEncode(t, s)
	if string(out) != string(fixture(t, "commented_script.yaml")) {
		t.Errorf("the refused moves altered the document:\n%s", out)
	}
}

func TestMoveStepIntoOtherStepAppendsLast(t *testing.T) {
	// The plan's named semantics: "move step 3 into step 2's steps list" =
	// append at the END of the target's BranchSteps.
	_, s := fixtureSource(t)
	step3 := mustRef(t, "steps[2]") // the top-level wait step
	step2 := mustRef(t, "steps[1]") // the loop step
	if _, err := s.MoveStep(step3, step2); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Decode()
	if len(sc.Steps) != 2 {
		t.Fatalf("root list: %+v", sc.Steps)
	}
	kids := sc.Steps[1].Steps // loop's children: if_found + moved wait
	if len(kids) != 2 || kids[1].Action != "wait" {
		t.Fatalf("the moved step must be the LAST child of step 2: %+v", kids)
	}
	if s.LineOf(mustRef(t, "steps[1]/steps[1]")) == 0 {
		t.Error("the moved step is not indexed at its new Ref")
	}
	if _, _, err := Parse(mustEncode(t, s)); err != nil {
		t.Fatal(err)
	}
}

func TestMoveAcrossBranches(t *testing.T) {
	_, s := fixtureSource(t)
	// The wait inside the if_found's else branch moves into the if_found's
	// own steps branch (across the two branches of one owner).
	from := mustRef(t, "steps[1]/steps[0]/else[0]")
	owner := mustRef(t, "steps[1]/steps[0]")
	if _, err := s.MoveStep(from, owner); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Decode()
	ifFound := sc.Steps[1].Steps[0]
	if len(ifFound.Else) != 0 {
		t.Errorf("the else branch should now be empty: %+v", ifFound.Else)
	}
	if len(ifFound.Steps) != 2 || ifFound.Steps[1].Action != "wait" {
		t.Errorf("the moved step is not the last of `steps`: %+v", ifFound.Steps)
	}
	// And back across, with the destination branch named explicitly.
	back := mustRef(t, "steps[1]/steps[0]/steps[1]")
	if _, err := s.MoveStepIn(back, owner, BranchElse); err != nil {
		t.Fatal(err)
	}
	sc, _ = s.Decode()
	ifFound = sc.Steps[1].Steps[0]
	if len(ifFound.Else) != 1 || ifFound.Else[0].Action != "wait" || len(ifFound.Steps) != 1 {
		t.Errorf("the move back across branches failed: %+v", ifFound)
	}
	if _, _, err := Parse(mustEncode(t, s)); err != nil {
		t.Fatal(err)
	}
}

func TestMoveIntoFunctionList(t *testing.T) {
	src := []byte("name: fns\nsteps:\n  - action: log\n    message: main\nfunctions:\n  click_save:\n    - action: click\n      x: 1\n")
	s := mustParseSrc(t, src)
	step := mustRef(t, "steps[0]")
	fnRoot := mustRef(t, "fn:click_save")
	if _, err := s.MoveStep(step, fnRoot); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Decode()
	if len(sc.Steps) != 0 {
		t.Errorf("the root list should be empty: %+v", sc.Steps)
	}
	if len(sc.Functions["click_save"]) != 2 || sc.Functions["click_save"][1].Action != "log" {
		t.Errorf("the moved step is not the last of the function: %+v", sc.Functions["click_save"])
	}
	out := mustEncode(t, s)
	if _, _, err := Parse(out); err != nil {
		t.Fatalf("re-Parse after moving into a function: %v\n%s", err, out)
	}
}

func TestReorderStepWithinItsList(t *testing.T) {
	_, s := fixtureSource(t)
	// The sequence pane's ▼: move steps[0] down one place (to names the
	// position the step lands on).
	if _, err := s.ReorderStep(mustRef(t, "steps[0]"), mustRef(t, "steps[1]")); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Decode()
	if sc.Steps[0].Action != "loop" || sc.Steps[1].Action != "log" {
		t.Errorf("reorder failed: %+v", sc.Steps)
	}
	// Across lists is refused (that is a MoveStep).
	if _, err := s.ReorderStep(mustRef(t, "steps[0]"), mustRef(t, "steps[0]/steps[0]")); err == nil {
		t.Error("ReorderStep across different lists must be refused")
	}
}

func TestIndexIsRebuiltAfterStructuralEdit(t *testing.T) {
	_, s := fixtureSource(t)
	newRef, err := s.InsertStep(Ref{}, 0, "notify")
	if err != nil {
		t.Fatal(err)
	}
	if newRef.String() != "steps[0]" {
		t.Fatalf("new ref = %q", newRef)
	}
	// The OLD first step is now steps[1]: SetField on its Ref must hit the
	// log step, not the notify entry that inherited its old index.
	if err := s.SetField(mustRef(t, "steps[1]"), "message", strNode("edited")); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Decode()
	if sc.Steps[0].Action != "notify" {
		t.Errorf("steps[0] is %q, want the inserted notify", sc.Steps[0].Action)
	}
	if sc.Steps[1].Action != "log" || sc.Steps[1].Message != "edited" {
		t.Errorf("SetField on the shifted Ref hit the wrong node: %+v", sc.Steps[1])
	}
	// LineOf follows the re-indexed tree, not the original text: the log
	// step moved down by the one-line insert.
	out := mustEncode(t, s)
	if want := lineOfCode(t, out, "- action: log", 1); s.LineOf(mustRef(t, "steps[1]")) != want {
		t.Errorf("LineOf(steps[1]) = %d, want %d in the encoded text", s.LineOf(mustRef(t, "steps[1]")), want)
	}
	// Deleting shifts too: after removing the inserted step, steps[0] is the
	// log step again.
	if err := s.DeleteStep(newRef); err != nil {
		t.Fatal(err)
	}
	if err := s.SetField(mustRef(t, "steps[0]"), "message", strNode("back again")); err != nil {
		t.Fatal(err)
	}
	sc, _ = s.Decode()
	if sc.Steps[0].Action != "log" || sc.Steps[0].Message != "back again" {
		t.Errorf("index stale after DeleteStep: %+v", sc.Steps[0])
	}
}

// ---------------------------------------------------------------------------
// lines, indent, functions
// ---------------------------------------------------------------------------

func TestLineOfMatchesTheFile(t *testing.T) {
	src := fixture(t, "commented_script.yaml")
	s := mustParseSrc(t, src)
	cases := []struct {
		ref  string
		want string // the unique text the line must contain
		nth  int    // among NON-comment lines
	}{
		{"steps[0]", "- action: log", 1},
		{"steps[1]", "- action: loop", 1},
		{"steps[1]/steps[0]", "- action: if_found", 1},
		{"steps[1]/steps[0]/steps[0]", "- action: click", 1},
		{"steps[1]/steps[0]/else[0]", "- action: wait", 1}, // the first real wait is the else one
		{"steps[2]", "- action: wait", 2},
	}
	for _, c := range cases {
		want := lineOfCode(t, src, c.want, c.nth)
		if got := s.LineOf(mustRef(t, c.ref)); got != want {
			t.Errorf("LineOf(%s) = %d, want %d", c.ref, got, want)
		}
	}

	// K10(a): the table above only proves the positions Parse derived from
	// the ORIGINAL text — it passed with the line-refresh machinery
	// (refreshLines) disabled. The structural edits are what the GUI does.
	// Apply one insert, one delete and one move, and after EACH one re-assert
	// EVERY indexed Ref against the freshly Encode()d text, checked against
	// an independent re-parse of those bytes (nodeLines) — not through
	// Source, which is the machinery under test.
	s2 := mustParseSrc(t, fixture(t, "commented_script.yaml"))
	recheckLines(t, s2) // control: the unedited tree must agree too

	// (1) insert at index 0 of the root list — every old index shifts.
	inserted, err := s2.InsertStep(Ref{}, 0, "notify")
	if err != nil {
		t.Fatalf("InsertStep: %v", err)
	}
	recheckLines(t, s2)

	// (2) delete the tail step (the `wait` with the flow `steps: []`).
	if err := s2.DeleteStep(mustRef(t, "steps[3]")); err != nil {
		t.Fatalf("DeleteStep: %v", err)
	}
	recheckLines(t, s2)

	// (3) move the inserted notify INTO the log step's `steps` list (the log
	// step is steps[1] now) — the rows (and their lines) now live at a
	// different depth.
	if _, err := s2.MoveStep(inserted, mustRef(t, "steps[1]")); err != nil {
		t.Fatalf("MoveStep: %v", err)
	}
	recheckLines(t, s2)
}

// nodeChild is the local, independent key lookup for nodeLines (deliberately
// not Source's lookup/findKey — the oracle must share nothing with the
// machinery it checks).
func nodeChild(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Kind == yaml.ScalarNode && n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// nodeLines parses the encoded text with a plain yaml.Unmarshal and walks it
// the way the Ref grammar reads it, recording the line of every step's node.
func nodeLines(t *testing.T, src []byte) map[string]int {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		t.Fatalf("nodeLines: re-parse: %v", err)
	}
	out := map[string]int{}
	var walkSeq func(parent Ref, b Branch, seq *yaml.Node)
	walkSeq = func(parent Ref, b Branch, seq *yaml.Node) {
		for i, entry := range seq.Content {
			r := parent.Child(i, b)
			out[r.String()] = entry.Line
			if entry.Kind != yaml.MappingNode {
				continue
			}
			if sub := nodeChild(entry, "steps"); sub != nil && sub.Kind == yaml.SequenceNode {
				walkSeq(r, BranchSteps, sub)
			}
			if sub := nodeChild(entry, "else"); sub != nil && sub.Kind == yaml.SequenceNode {
				walkSeq(r, BranchElse, sub)
			}
		}
	}
	root := doc.Content[0]
	if seq := nodeChild(root, "steps"); seq != nil && seq.Kind == yaml.SequenceNode {
		walkSeq(Ref{}, BranchSteps, seq)
	}
	if fns := nodeChild(root, "functions"); fns != nil && fns.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(fns.Content); i += 2 {
			name := fns.Content[i].Value
			if seq := fns.Content[i+1]; seq != nil && seq.Kind == yaml.SequenceNode {
				walkSeq(Ref{Fn: name}, BranchSteps, seq)
			}
		}
	}
	return out
}

// recheckLines asserts LineOf for EVERY row Rows names, against the freshly
// encoded, freshly re-parsed text (K10).
func recheckLines(t *testing.T, s *Source) {
	t.Helper()
	out := mustEncode(t, s)
	script, _ := s.Decode()
	rows, rdiags := s.Rows(script)
	if len(rdiags) != 0 {
		t.Fatalf("Rows refused a row of an all-editable tree: %v", rdiags)
	}
	lines := nodeLines(t, out)
	if len(rows) == 0 {
		t.Fatal("recheckLines: Rows named no rows")
	}
	for _, r := range rows {
		want, ok := lines[r.String()]
		if !ok {
			t.Errorf("row %s is missing from the freshly-parsed tree\n%s", r, out)
			continue
		}
		if got := s.LineOf(r); got != want {
			t.Errorf("LineOf(%s) = %d, want %d in the freshly-encoded text\n--- text ---\n%s", r, got, want, out)
		}
	}
}

func TestLineOfFieldMatchesTheFile(t *testing.T) {
	src := fixture(t, "commented_script.yaml")
	s := mustParseSrc(t, src)
	ifFound := mustRef(t, "steps[1]/steps[0]")
	if want := lineOf(t, src, "similarty:", 1); s.FieldLine(ifFound, "similarty") != want {
		t.Errorf("FieldLine(similarty) = %d, want %d", s.FieldLine(ifFound, "similarty"), want)
	}
	if got := s.FieldLine(ifFound, "no_such_key"); got != 0 {
		t.Errorf("FieldLine of an absent key = %d, want 0", got)
	}
}

func TestIndentWidthIsPreserved(t *testing.T) {
	// The manager-authored shape (pkg/automation/manager.go writes with
	// yaml.Marshal: 4-space indent, quoted keys where YAML needs them).
	src, err := ReadFile(filepath.Join("..", "..", "automations", "Example_Reward_Clicker.yaml"))
	if err != nil {
		t.Skipf("the manager-authored example is not present: %v", err)
	}
	s := mustParseSrc(t, src)
	if s.Indent() != 4 {
		t.Fatalf("sniffed indent = %d, want 4", s.Indent())
	}
	out := mustEncode(t, s)
	if string(out) != string(src) {
		t.Errorf("the 4-space file must re-encode at 4 spaces, byte-identical:\n--- got ---\n%s\n--- want ---\n%s", out, src)
	}
	// And the 2-space fixtures sniff as 2.
	f := mustParseSrc(t, fixture(t, "commented_script.yaml"))
	if f.Indent() != 2 {
		t.Errorf("the canonical fixture must sniff indent 2, got %d", f.Indent())
	}
}

func TestWalkCoversFunctionsIndex(t *testing.T) {
	src := []byte("name: fns\nsteps:\n  - action: log\n    message: main\nfunctions:\n  click_save:\n    - action: click\n      x: 1\n      similarty: 0.5\n    - action: wait\n      duration: 1s\n")
	s := mustParseSrc(t, src)
	fnStep := mustRef(t, "fn:click_save.steps[0]")
	if want := lineOf(t, src, "- action: click", 1); s.LineOf(fnStep) != want {
		t.Errorf("LineOf(%s) = %d, want %d", fnStep, s.LineOf(fnStep), want)
	}
	if err := s.SetField(fnStep, "y", intNode(2)); err != nil {
		t.Fatal(err)
	}
	sc, _ := s.Decode()
	if !reflect.DeepEqual(sc.Functions["click_save"][0].Y, 2) {
		t.Errorf("SetField on a function step did not decode: %+v", sc.Functions["click_save"][0])
	}
	// The unknown key inside the function body is reported with its Ref.
	_, diags := s.Decode()
	var found bool
	for _, d := range diags {
		if d.Field == "similarty" && d.Ref.String() == "fn:click_save.steps[0]" &&
			d.Path == "fn:click_save.steps[0].similarty" {
			found = true
		}
	}
	if !found {
		t.Errorf("the functions index is not covered by the diagnostic walk: %v", diags)
	}
	// InsertStep on the function root.
	r, err := s.InsertStep(Ref{Fn: "click_save"}, 1, "log")
	if err != nil {
		t.Fatal(err)
	}
	if want := "fn:click_save.steps[1]"; r.String() != want {
		t.Errorf("insert into a function returned %q, want %q", r, want)
	}
	sc, _ = s.Decode()
	if sc.Functions["click_save"][1].Action != "log" {
		t.Errorf("function insert did not decode: %+v", sc.Functions["click_save"])
	}
}

// ---------------------------------------------------------------------------
// Decode guarantees
// ---------------------------------------------------------------------------

func TestDecodeAlwaysComesFromTheTree(t *testing.T) {
	src := []byte("name: x\nsteps:\n  - action: log\n    message: m\n")
	s := mustParseSrc(t, src)
	sc, diags := s.Decode()
	if len(sc.Steps) != 1 || sc.Steps[0].Message != "m" {
		t.Fatalf("Decode lost data: %+v (%v)", sc.Steps, diags)
	}
	// An out-of-range Ref simply does not resolve.
	if _, err := s.StepNode(mustRef(t, "steps[9]")); err == nil {
		t.Error("steps[9] must not resolve")
	}
	if s.LineOf(mustRef(t, "steps[9]")) != 0 {
		t.Error("LineOf of an unresolvable Ref must be 0")
	}
}

// TestPercentCoordinateDecodesAsAString is the YAML half of resolveCoord: the script writes
// `x: 58%` without quotes, and the loader has to hand the engine a string that still
// carries the percent sign (an integer Step.X would silently drop the whole idea, and a
// float would turn "58%" into a parse error at load time instead of at the step).
func TestPercentCoordinateDecodesAsAString(t *testing.T) {
	var s Script
	err := yaml.Unmarshal([]byte(`
name: lane
steps:
  - action: drag
    x: 58%
    y: 80%
    x2: "58%"
    y2: ${lane}%
`), &s)
	if err != nil {
		t.Fatalf("a percentage coordinate must decode into Step.X/Y (interface{}): %v", err)
	}
	st := s.Steps[0]
	for _, c := range []struct {
		name string
		got  interface{}
		want string
	}{
		{"x (bare YAML scalar)", st.X, "58%"},
		{"y (bare YAML scalar)", st.Y, "80%"},
		{"x2 (quoted)", st.X2, "58%"},
		{"y2 (variable plus the sign)", st.Y2, "${lane}%"},
	} {
		if got, ok := c.got.(string); !ok || got != c.want {
			t.Errorf("%s: %#v, want the string %q", c.name, c.got, c.want)
		}
	}
	// And the script stays legal: a share of the frame is one of the two written forms of a
	// coordinate, not something the loader or the validator should complain about.
	out, err := yaml.Marshal(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_, diags, err := Check(out, "", LintOptions{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if n := len(diags.Errors()); n > 0 {
		t.Errorf("percentage coordinates reported %d errors: %v", n, diags)
	}
}
