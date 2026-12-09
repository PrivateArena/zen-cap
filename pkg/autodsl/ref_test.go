package autodsl

import (
	"encoding/json"
	"strings"
	"testing"
)

// ref_test.go pins plan §9 step 7 / §9.1: the String/ParseRef grammar is a
// stored format (the autopad config file and other tests keep these strings),
// Walk/Flatten must be deterministic over the Functions map, and Align must
// re-anchor a selection the way plan §5-D2 / §10 F10-F12 promise.

func step(action string, kv ...string) Step {
	s := Step{Action: action}
	for _, pair := range kv {
		k, v, _ := strings.Cut(pair, "=")
		switch k {
		case "text":
			s.Text = v
		case "image":
			s.Image = v
		case "label":
			s.Label = v
		case "duration":
			s.Duration = v
		case "target":
			s.Target = v
		}
	}
	return s
}

func TestRefStringRoundTrips(t *testing.T) {
	cases := []struct {
		ref  Ref
		text string
	}{
		{Ref{}, ""},
		{Ref{Hops: []Hop{{Index: 3, Branch: BranchSteps}}}, "steps[3]"},
		{Ref{Hops: []Hop{{0, BranchSteps}, {2, BranchElse}}}, "steps[0]/else[2]"},
		{Ref{Hops: []Hop{{3, BranchSteps}, {0, BranchSteps}}}, "steps[3]/steps[0]"},
		{Ref{Fn: "click_save"}, "fn:click_save"},
		{Ref{Fn: "click_save", Hops: []Hop{{0, BranchSteps}}}, "fn:click_save.steps[0]"},
		{Ref{Fn: "click_save", Hops: []Hop{{0, BranchSteps}, {2, BranchElse}, {1, BranchSteps}}},
			"fn:click_save.steps[0]/else[2]/steps[1]"},
		{Ref{Fn: "deep.func"}, "fn:deep.func"}, // dots are fine unless ".steps[" follows
	}
	for _, c := range cases {
		if got := c.ref.String(); got != c.text {
			t.Errorf("String() = %q, want %q", got, c.text)
		}
		back, err := ParseRef(c.text)
		if err != nil {
			t.Errorf("ParseRef(%q): %v", c.text, err)
			continue
		}
		if !back.Equal(c.ref) {
			t.Errorf("ParseRef(%q) = %#v, want %#v", c.text, back, c.ref)
		}
		// String(ParseRef(x)) == x for canonical texts (the other direction).
		if got := back.String(); got != c.text {
			t.Errorf("round-trip: String(ParseRef(%q)) = %q", c.text, got)
		}
	}

	bad := []string{
		"steps", "steps[", "steps[3]/", "steps[x]", "steps[-1]", "steps[3]/nope[0]",
		"else[0]", "else[0]/steps[1]", "fn:.steps[0]", "fn:", "steps[3]x",
	}
	for _, s := range bad {
		if got, err := ParseRef(s); err == nil {
			t.Errorf("ParseRef(%q) accepted, returned %#v", s, got)
		}
	}

	// MarshalText/UnmarshalText: json stores exactly the String.
	raw, err := json.Marshal(Ref{Fn: "f", Hops: []Hop{{1, BranchSteps}, {0, BranchElse}}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `"fn:f.steps[1]/else[0]"` {
		t.Errorf("json.Marshal(Ref) = %s", raw)
	}
	var r Ref
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	if !r.Equal(Ref{Fn: "f", Hops: []Hop{{1, BranchSteps}, {0, BranchElse}}}) {
		t.Errorf("json round-trip lost the Ref: %#v", r)
	}
	if err := (&r).UnmarshalText([]byte("garbage[")); err == nil {
		t.Error("UnmarshalText accepted garbage")
	}
}

func TestRefAccessors(t *testing.T) {
	zero := Ref{}
	if !zero.IsZero() || zero.Depth() != 0 {
		t.Error("the zero Ref must be zero-depth")
	}
	if _, ok := zero.Parent(); ok {
		t.Error("the zero Ref has no parent")
	}
	r := Ref{Fn: "f", Hops: []Hop{{2, BranchSteps}, {1, BranchElse}}}
	if r.IsZero() || r.Depth() != 2 {
		t.Errorf("Depth/IsZero wrong for %s", r)
	}
	p, ok := r.Parent()
	if !ok || p.String() != "fn:f.steps[2]" {
		t.Errorf("Parent() = %s (%v)", p, ok)
	}
	if gp, ok := p.Parent(); !ok || gp.String() != "fn:f" {
		t.Errorf("grandparent = %s (%v)", gp, ok)
	}
	c := r.Child(4, BranchSteps)
	if c.String() != "fn:f.steps[2]/else[1]/steps[4]" {
		t.Errorf("Child() = %s", c)
	}
	// The grandparent of a 2-hop Ref is its function list ("fn:f"), which
	// names a list, not a step — Resolve refuses it by design.
	if gp, ok := p.Parent(); !ok || gp.String() != "fn:f" {
		t.Errorf("grandparent = %s (%v)", gp, ok)
	}
	if !r.Equal(Ref{Fn: "f", Hops: []Hop{{2, BranchSteps}, {1, BranchElse}}}) {
		t.Error("Equal rejects an identical Ref")
	}
	if r.Equal(Ref{Fn: "f", Hops: []Hop{{2, BranchSteps}, {1, BranchSteps}}}) {
		t.Error("Equal ignores the branch")
	}
	// nil Hops == empty Hops.
	if !(Ref{}).Equal(Ref{Hops: []Hop{}}) {
		t.Error("Equal distinguishes nil from empty hops")
	}
}

func TestWalkIsDeterministicFlatten(t *testing.T) {
	s := Script{
		Steps: []Step{
			step("log", "text=one"),
			{Action: "loop", Steps: []Step{
				step("wait", "duration=1ms"),
				{Action: "if_found", Find: "image", Image: "x.png",
					Steps: []Step{step("click")},
					Else:  []Step{step("log", "text=miss")}},
			}},
		},
		Functions: map[string][]Step{
			"zeta": {step("notify")},
			"alpha": {step("move"), {Action: "loop", Steps: []Step{
				step("scroll", "text=down")}}},
			"mid": {},
		},
	}
	// The expected order: root list (pre-order, steps before else), then the
	// functions in SORTED key order (mid is empty and contributes nothing).
	wantTexts := []string{
		"steps[0]",
		"steps[1]",
		"steps[1]/steps[0]",
		"steps[1]/steps[1]",
		"steps[1]/steps[1]/steps[0]",
		"steps[1]/steps[1]/else[0]",
		"fn:alpha.steps[0]",
		"fn:alpha.steps[1]",
		"fn:alpha.steps[1]/steps[0]",
		"fn:zeta.steps[0]",
	}
	for run := 0; run < 100; run++ {
		var got []string
		Walk(s, func(r Ref, st Step) {
			if _, ok := Resolve(s, r); !ok {
				t.Fatalf("Walk produced a Ref Resolve rejects: %s", r)
			}
			got = append(got, r.String())
		})
		if strings.Join(got, ",") != strings.Join(wantTexts, ",") {
			t.Fatalf("run %d: Walk order = %v, want %v", run, got, wantTexts)
		}
		fl := Flatten(s)
		if len(fl) != len(wantTexts) {
			t.Fatalf("Flatten returned %d refs, want %d", len(fl), len(wantTexts))
		}
		for i, r := range fl {
			if r.String() != wantTexts[i] {
				t.Fatalf("Flatten[%d] = %s, want %s", i, r, wantTexts[i])
			}
		}
	}
}

func TestResolveStaleIndex(t *testing.T) {
	s := Script{Steps: []Step{step("log", "text=only")}}
	if _, ok := Resolve(s, Ref{Hops: []Hop{{5, BranchSteps}}}); ok {
		t.Error("Resolve accepted a stale top-level index")
	}
	if _, ok := Resolve(s, Ref{Hops: []Hop{{0, BranchSteps}, {0, BranchElse}}}); ok {
		t.Error("Resolve walked into a child list the step does not have")
	}
	if _, ok := Resolve(s, Ref{Fn: "ghost", Hops: []Hop{{0, BranchSteps}}}); ok {
		t.Error("Resolve accepted a missing function")
	}
	if _, ok := Resolve(s, Ref{}); ok {
		t.Error("the zero Ref resolves")
	}
	st, ok := Resolve(s, Ref{Hops: []Hop{{0, BranchSteps}}})
	if !ok || st.Text != "only" {
		t.Errorf("Resolve of a live Ref = %+v (%v)", st, ok)
	}
	// Nesting through else: the else child of a real if_found.
	s2 := Script{Steps: []Step{
		{Action: "if_found", Find: "image", Image: "x", Else: []Step{step("log", "text=miss")}},
	}}
	st2, ok := Resolve(s2, Ref{Hops: []Hop{{0, BranchSteps}, {0, BranchElse}}})
	if !ok || st2.Text != "miss" {
		t.Errorf("else-nested Resolve = %+v (%v)", st2, ok)
	}
}

func TestAlignInsertDeleteMoveNoOpAmbiguousTwins(t *testing.T) {
	wait := func(d string) Step { return step("wait", "duration="+d) }
	loopWith := func(children ...Step) Step {
		return Step{Action: "loop", Steps: children}
	}
	logA := step("log", "text=A")
	logB := step("log", "text=B")
	logC := step("log", "text=C")

	cases := []struct {
		name string
		old  Script
		sel  string // Ref.String() in old
		new  Script
		want string // expected Ref.String() in new
	}{
		{
			name: "no-op",
			old:  Script{Steps: []Step{logA, logB, logC}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{logA, logB, logC}},
			want: "steps[1]",
		},
		{
			name: "insert before the selection",
			old:  Script{Steps: []Step{logA, logB}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{logC, logA, logB}},
			want: "steps[2]",
		},
		{
			name: "insert after the selection",
			old:  Script{Steps: []Step{logA, logB}},
			sel:  "steps[0]",
			new:  Script{Steps: []Step{logA, logC, logB}},
			want: "steps[0]",
		},
		{
			name: "delete an earlier step",
			old:  Script{Steps: []Step{logA, logB, logC}},
			sel:  "steps[2]",
			new:  Script{Steps: []Step{logA, logC}},
			want: "steps[1]",
		},
		{
			name: "delete the selected step: nearest preceding match's next",
			old:  Script{Steps: []Step{logA, logB, logC}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{logA, logC}},
			want: "steps[1]", // A matched; the step after A is C
		},
		{
			name: "move the selected step to the front",
			old:  Script{Steps: []Step{logA, logB, logC}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{logB, logA, logC}},
			want: "steps[0]",
		},
		{
			name: "ambiguous twins, insertion before both: |index distance| keeps the closer one",
			old:  Script{Steps: []Step{wait("1s"), wait("1s")}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{wait("1s"), wait("1s"), wait("1s")}},
			want: "steps[1]", // not steps[2]: the diagonal match is the smaller move
		},
		{
			name: "ambiguous twins, insertion between: selection stays on its own index",
			old:  Script{Steps: []Step{logA, wait("1s"), wait("1s"), logB}},
			sel:  "steps[2]",
			new:  Script{Steps: []Step{logA, wait("1s"), logC, wait("1s"), logB}},
			want: "steps[3]", // A matched at 0, the first twin at 1 is the FIRST twin;
			// the selection (second twin) aligns to the second one at 3
		},
		{
			name: "nested selection survives an edit of the body",
			old: Script{Steps: []Step{
				loopWith(logA, logB),
				logC,
			}},
			sel:  "steps[0]/steps[1]",
			new:  Script{Steps: []Step{loopWith(logA, logC, logB), logC}},
			want: "steps[0]/steps[2]",
		},
		{
			name: "function-rooted selection",
			old: Script{
				Steps:     []Step{logA},
				Functions: map[string][]Step{"save": {logA, logB}},
			},
			sel:  "fn:save.steps[1]",
			new:  Script{Steps: []Step{logC, logA}, Functions: map[string][]Step{"save": {logC, logA, logB}}},
			want: "fn:save.steps[2]",
		},
		{
			name: "new script with no steps at all: the zero Ref",
			old:  Script{Steps: []Step{logA, logB}},
			sel:  "steps[1]",
			new:  Script{},
			want: "",
		},
		{
			name: "selection edited beyond recognition: nearest preceding match's next",
			old:  Script{Steps: []Step{logA, logB, logC}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{logA, step("log", "text=B-rewritten"), logC}},
			want: "steps[1]", // A matched at 0; the next row is the rewritten one
		},
		{
			name: "nothing matches at all: end of the root list",
			old:  Script{Steps: []Step{logA}},
			sel:  "steps[0]",
			new:  Script{Steps: []Step{logB, logC}},
			want: "steps[1]", // end of the root list
		},
		{
			name: "stale selection not in old: the zero Ref",
			old:  Script{Steps: []Step{logA}},
			sel:  "steps[9]",
			new:  Script{Steps: []Step{logA, logB}},
			want: "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sel, err := ParseRef(c.sel)
			if err != nil {
				t.Fatal(err)
			}
			got := Align(c.old, c.new, sel)
			if got.String() != c.want {
				t.Errorf("Align = %q, want %q", got, c.want)
			}
			// Never return a Ref Resolve would reject (the zero Ref excepted).
			if !got.IsZero() {
				if _, ok := Resolve(c.new, got); !ok {
					t.Errorf("Align returned %s, which Resolve rejects in the new script", got)
				}
			}
		})
	}
}

// TestAlignKeepsZeroSelectionZero guards the "nothing was selected" path —
// Align must not invent a selection.
func TestAlignKeepsZeroSelectionZero(t *testing.T) {
	s := Script{Steps: []Step{step("log", "text=A")}}
	if got := Align(s, s, Ref{}); !got.IsZero() {
		t.Errorf("Align of the zero Ref = %s, want the zero Ref", got)
	}
}

// ---------------------------------------------------------------------------
// K6 — the three wrong-answer paths the kernel review measured (plan §0.2
// K6). Each test below names the finding it reproduces; they were written
// against the broken kernel and are RED until Align/stepSignature honour the
// contract in ref.go's comment.
// ---------------------------------------------------------------------------

// TestAlignK6StaysInsideTheFunctionRoot reproduces K6(a) FUNCTION THEFT: the
// old signature keyed on action+fields only, so selecting fn:b.steps[0] and
// letting an agent add an IDENTICAL step under fn:a realigned the selection
// into a function the operator never touched. Align must match inside the
// selection's own Ref.Fn root.
func TestAlignK6StaysInsideTheFunctionRoot(t *testing.T) {
	shared := step("log", "text=shared")
	old := Script{Functions: map[string][]Step{"b": {shared}}}
	new := Script{Functions: map[string][]Step{"a": {shared}, "b": {shared}}}
	sel := mustRefIn(t, "fn:b.steps[0]")
	if got := Align(old, new, sel); got.String() != "fn:b.steps[0]" {
		t.Errorf("K6a: Align realigned across the function root: got %q, want %q", got, "fn:b.steps[0]")
	}
	// And the same shape at the script root: a step appearing inside a
	// freshly-added function must not steal a top-level selection.
	old2 := Script{Steps: []Step{shared}}
	new2 := Script{Steps: []Step{shared}, Functions: map[string][]Step{"a": {shared}}}
	if got := Align(old2, new2, mustRefIn(t, "steps[0]")); got.String() != "steps[0]" {
		t.Errorf("K6a: a new function stole the top-level selection: got %q", got)
	}
}

// TestAlignK6DeepEditKeepsTheContainerSelected reproduces K6(b) ANCESTOR
// INVALIDATION: the signature embedded %v of the Steps/Else slices, so ANY
// deep edit changed every ancestor's signature. Selecting a loop and having
// an agent add one child inside it re-anchored to an unrelated top-level step.
func TestAlignK6DeepEditKeepsTheContainerSelected(t *testing.T) {
	x := step("wait", "duration=1s")
	old := Script{Steps: []Step{
		{Action: "loop", Steps: []Step{x}},
		step("log", "text=tail"),
	}}
	new := Script{Steps: []Step{
		{Action: "loop", Steps: []Step{x, step("log", "text=added")}},
		step("log", "text=tail"),
	}}
	got := Align(old, new, mustRefIn(t, "steps[0]"))
	if got.String() != "steps[0]" {
		t.Errorf("K6b: adding a child inside the selected loop moved the selection: got %q, want %q",
			got, "steps[0]")
	}
	// The child itself still follows its parent: selecting the child and
	// appending a SIBLING keeps the child on its own index.
	got2 := Align(old, new, mustRefIn(t, "steps[0]/steps[0]"))
	if got2.String() != "steps[0]/steps[0]" {
		t.Errorf("K6b: the selected child moved: got %q, want %q", got2, "steps[0]/steps[0]")
	}
}

// TestAlignK6SignatureIsPointerStable reproduces K6(c) ADDRESS IN THE
// SIGNATURE: fmt.Sprintf("%v", *bool) prints a POINTER ADDRESS (measured), so
// the moment Step.Enabled *bool lands (plan step 11) two identical
// `enabled: false` steps get different signatures every run and twin-matching
// dies in silence. The interface{} fields (x/y/value) already show the bug
// today, so the test uses those: same value, different pointer.
func TestAlignK6SignatureIsPointerStable(t *testing.T) {
	one, two := false, false // two distinct allocations, equal values
	s1 := Step{Action: "wait", Duration: "15s", X: &one}
	s2 := Step{Action: "wait", Duration: "15s", X: &two}
	if got, want := stepSignature(s1), stepSignature(s2); got != want {
		t.Errorf("K6c: two steps differing only in pointer identity got different signatures:\n got %q\nwant %q", got, want)
	}
	// The same through Align: the twin must be found, not the fallback.
	old := Script{Steps: []Step{s1, step("log", "text=tail")}}
	new := Script{Steps: []Step{s2, step("log", "text=tail")}}
	if got := Align(old, new, mustRefIn(t, "steps[0]")); got.String() != "steps[0]" {
		t.Errorf("K6c: Align lost the pointer twin: got %q, want steps[0]", got)
	}
	// Nil-safe: a typed nil in an interface and a struct pointer both render
	// without a panic, and equal values behind distinct pointers agree.
	c1, c2 := 7, 7
	if stepSignature(Step{Action: "click", X: (*int)(nil)}) != stepSignature(Step{Action: "click", X: (*int)(nil)}) {
		t.Error("K6c: typed-nil signatures differ")
	}
	if stepSignature(Step{Action: "click", X: &c1}) != stepSignature(Step{Action: "click", X: &c2}) {
		t.Error("K6c: equal *int values behind different pointers got different signatures")
	}
	if stepSignature(Step{Action: "click", X: &c1}) == stepSignature(Step{Action: "click", X: 8}) {
		t.Error("K6c: 7 and 8 must not share a signature")
	}
	// Containers are excluded (K6b): two loops with DIFFERENT bodies share
	// the bare-loop signature — that is the point; the LCS aligns nesting.
	la := Step{Action: "loop", Steps: []Step{step("log", "text=A")}}
	lb := Step{Action: "loop", Steps: []Step{step("log", "text=B")}, Else: []Step{step("wait")}}
	if stepSignature(la) != stepSignature(lb) {
		t.Errorf("K6b: container fields still leak into the signature: %q vs %q", stepSignature(la), stepSignature(lb))
	}
	// Non-container fields must still distinguish.
	if stepSignature(step("wait", "duration=1s")) == stepSignature(step("wait", "duration=2s")) {
		t.Error("K6: different durations share a signature")
	}
	if stepSignature(step("log", "text=A")) == stepSignature(step("log", "text=A", "label=L")) {
		t.Error("K6: a label must stay in the signature (documented on stepSignature)")
	}
}

// TestAlignK6PathologicalCases is the table the review demanded. Every row
// asserts the EXACT expected Ref.String() — no "just don't crash" rows.
func TestAlignK6PathologicalCases(t *testing.T) {
	wait15 := func() Step { return step("wait", "duration=15s") }
	five := func(n int) []Step {
		out := make([]Step, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, wait15())
		}
		return out
	}
	logA, logB := step("log", "text=A"), step("log", "text=B")
	shared := step("log", "text=shared")
	loopOf := func(child Step) Step { return Step{Action: "loop", Steps: []Step{child}} }

	cases := []struct {
		name string
		old  Script
		sel  string
		new  Script
		want string
	}{
		{
			name: "five identical wait siblings, no-op edit",
			old:  Script{Steps: five(5)},
			sel:  "steps[3]",
			new:  Script{Steps: five(5)},
			want: "steps[3]", // the diagonal: a row that did not move keeps its index
		},
		{
			name: "five identical wait siblings, a sixth appears",
			old:  Script{Steps: five(5)},
			sel:  "steps[3]",
			new:  Script{Steps: five(6)},
			want: "steps[3]", // |index distance| tie-break: the diagonal beats steps[4]
		},
		{
			name: "the selected step is deleted while a neighbour is duplicated",
			old:  Script{Steps: []Step{logA, logB}},
			sel:  "steps[1]",
			new:  Script{Steps: []Step{logA, logA}},
			want: "steps[1]", // A matched at 0; the step right after it is the duplicate
		},
		{
			name: "two loops each containing the same single child, a step is inserted above",
			old:  Script{Steps: []Step{loopOf(wait15()), loopOf(wait15())}},
			sel:  "steps[1]/steps[0]",
			new:  Script{Steps: []Step{step("log", "text=head"), loopOf(wait15()), loopOf(wait15())}},
			want: "steps[2]/steps[0]", // the SECOND loop's child, not the first's
		},
		{
			name: "a function is renamed (no candidate in the selection's root: the documented guess)",
			old:  Script{Steps: []Step{step("log", "text=root")}, Functions: map[string][]Step{"old": {shared}}},
			sel:  "fn:old.steps[0]",
			new:  Script{Steps: []Step{step("log", "text=root")}, Functions: map[string][]Step{"renamed": {shared}}},
			want: "fn:renamed.steps[0]", // the anywhere-match fallback, documented as a guess
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Align(c.old, c.new, mustRefIn(t, c.sel))
			if got.String() != c.want {
				t.Errorf("Align = %q, want %q", got, c.want)
			}
			if !got.IsZero() {
				if _, ok := Resolve(c.new, got); !ok {
					t.Errorf("Align returned %s, which Resolve rejects in the new script", got)
				}
			}
		})
	}
}

func mustRefIn(t *testing.T, s string) Ref {
	t.Helper()
	r, err := ParseRef(s)
	if err != nil {
		t.Fatalf("ParseRef(%q): %v", s, err)
	}
	return r
}
