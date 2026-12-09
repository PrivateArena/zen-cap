package autodsl

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// ref.go is plan §5-D2: the YAML carries no ids, so a step is addressed by
// POSITION — a Ref names "the i-th step of the k-th step's <branch> list",
// rooted at the script's top-level list or at one of its functions. It is the
// editor's selection, the undo stack's handle, and (as text) the key the
// config file and tests store — so String/ParseRef are a stable grammar:
//
//	""                                  the zero Ref: nothing selected
//	"steps[3]"                          the 4th top-level step
//	"steps[3]/steps[0]"                 the 1st step of that step's `steps` list
//	"steps[3]/else[0]"                  the 1st step of that step's `else` list
//	"fn:click_save"                     the function's list itself (selects no step)
//	"fn:click_save.steps[0]"            the 1st step of function click_save
//	"fn:click_save.steps[0]/else[2]/steps[1]"   nesting through both branches
//
// Rules: hops are joined by "/"; the FIRST hop always names the root list
// (`steps`, and its Hop.Branch is ignored — the root list has no else); later
// hops name the branch of the step reached so far (`steps` or `else`). A
// function root is prefixed `fn:<name>.`; a function name containing ".steps["
// or ".else[" cannot be parsed back and is refused by ParseRef (String of
// such a Ref is still written out, but the text is not round-trippable — the
// plan's scripts do not use such names, and the refusal is loud).
//
// ref.go depends only on types.go (plan §9.1: step 7 runs before diag.go).

// Branch selects which list of its own step a child lives in.
type Branch uint8

const (
	// BranchSteps is the step's `steps:` list (loop bodies, if_found success).
	BranchSteps Branch = iota
	// BranchElse is the step's `else:` list (if_found / if_pixel / if_window miss).
	BranchElse
)

// Hop is "the Index-th step of the Branch list of the step so far".
type Hop struct {
	Index  int
	Branch Branch
}

// Ref addresses a step positionally. Fn == "" means Script.Steps; otherwise
// Script.Functions[Fn]. Hops[0] indexes that root list (its Branch is unused);
// Hops[k>0] indexes the named branch list of the step reached by Hops[k-1].
// The zero Ref selects nothing; Resolve never succeeds for a Ref with no hops.
type Ref struct {
	Fn   string
	Hops []Hop
}

// Equal reports whether two Refs address the same position. A nil Hops and an
// empty Hops are the same (both mean "no hops"); the first hop's Branch is
// compared as written (use ParseRef/String round-trips, not Equal, to judge
// what an author typed).
func (r Ref) Equal(o Ref) bool {
	if r.Fn != o.Fn {
		return false
	}
	if len(r.Hops) != len(o.Hops) {
		return false
	}
	for i := range r.Hops {
		if r.Hops[i] != o.Hops[i] {
			return false
		}
	}
	return true
}

// IsZero reports the "nothing selected" Ref.
func (r Ref) IsZero() bool { return r.Fn == "" && len(r.Hops) == 0 }

// Depth is the number of hops: 0 selects no step, 1 a top-level step, 2 a
// child, and so on.
func (r Ref) Depth() int { return len(r.Hops) }

// String renders the grammar documented on Ref. It round-trips through
// ParseRef for every Ref a well-formed script can produce (pinned by
// TestRefStringRoundTrips).
func (r Ref) String() string {
	s := ""
	if r.Fn != "" {
		s = "fn:" + r.Fn
		if len(r.Hops) > 0 {
			s += "."
		}
	}
	for i, h := range r.Hops {
		sep := ""
		if i > 0 {
			sep = "/"
		}
		// The first hop always names the root list; only it has two branches.
		name := "steps"
		if i > 0 && h.Branch == BranchElse {
			name = "else"
		}
		s += sep + name + "[" + strconv.Itoa(h.Index) + "]"
	}
	return s
}

// ParseRef is the inverse of String (see the grammar on Ref). ParseRef("")
// returns the zero Ref with no error.
func ParseRef(s string) (Ref, error) {
	var r Ref
	rest := s
	if strings.HasPrefix(rest, "fn:") {
		rest = rest[len("fn:"):]
		// The function name runs to the first ".steps[" (the hop chain after a
		// function root always starts with its first hop), or ends the
		// string: "fn:x" alone names the function's list itself.
		if k := strings.Index(rest, ".steps["); k >= 0 {
			name := rest[:k]
			if name == "" {
				return Ref{}, fmt.Errorf("ParseRef %q: empty function name", s)
			}
			r.Fn = name
			rest = rest[k+1:]
		} else {
			if rest == "" {
				return Ref{}, fmt.Errorf("ParseRef %q: empty function name", s)
			}
			r.Fn = rest
			return r, nil // "fn:<name>": the function list itself, no step
		}
	}
	if rest == "" {
		if r.Fn == "" {
			return Ref{}, nil // the zero Ref
		}
		return r, nil // "fn:<name>": the function list itself
	}
	for k, part := range strings.Split(rest, "/") {
		branch := BranchSteps
		switch {
		case strings.HasPrefix(part, "steps["):
			branch = BranchSteps
		case strings.HasPrefix(part, "else["):
			branch = BranchElse
			if k == 0 {
				return Ref{}, fmt.Errorf("ParseRef %q: the first hop must name the root list (steps[i])", s)
			}
		default:
			return Ref{}, fmt.Errorf("ParseRef %q: hop %d %q does not start with steps[ or else[", s, k, part)
		}
		body := part[strings.Index(part, "[")+1:]
		if !strings.HasSuffix(body, "]") {
			return Ref{}, fmt.Errorf("ParseRef %q: hop %d %q is missing its ']'", s, k, part)
		}
		body = body[:len(body)-1]
		idx, err := strconv.Atoi(body)
		if err != nil || idx < 0 {
			return Ref{}, fmt.Errorf("ParseRef %q: hop %d index %q is not a non-negative integer", s, k, body)
		}
		r.Hops = append(r.Hops, Hop{Index: idx, Branch: branch})
	}
	return r, nil
}

// MarshalText makes Ref a JSON/YAML text value equal to its String — the
// config file and the tests store exactly that (encoding/json and
// gopkg.in/yaml.v3 both honour it on the value type).
func (r Ref) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// UnmarshalText is the inverse; a malformed text value is an error, not a
// silent zero Ref.
func (r *Ref) UnmarshalText(b []byte) error {
	p, err := ParseRef(string(b))
	if err != nil {
		return err
	}
	*r = p
	return nil
}

// Parent drops the last hop. ok is false only for the zero Ref (no parent).
// The parent of a top-level step is the zero Ref; the parent of
// "fn:x.steps[0]" is "fn:x" (the function list itself — Resolve refuses it,
// by design: it names a list, not a step).
func (r Ref) Parent() (Ref, bool) {
	if len(r.Hops) == 0 {
		return Ref{}, false
	}
	out := Ref{Fn: r.Fn}
	out.Hops = append(out.Hops, r.Hops[:len(r.Hops)-1]...)
	return out, true
}

// Child appends a hop into one of the step's own lists.
func (r Ref) Child(i int, b Branch) Ref {
	out := Ref{Fn: r.Fn}
	out.Hops = append(append([]Hop{}, r.Hops...), Hop{Index: i, Branch: b})
	return out
}

func branchName(b Branch) string {
	if b == BranchElse {
		return "else"
	}
	return "steps"
}

func childList(s Step, b Branch) []Step {
	if b == BranchElse {
		return s.Else
	}
	return s.Steps
}

// Walk visits every step of s — the top-level list first, then the functions
// in SORTED key order (Functions is a Go map; unsorted iteration would make
// Flatten, Align and the editor's row list non-deterministic between runs,
// plan §10 F12). Within a list, a step is visited before its own children,
// `steps` children before `else` children, each in index order.
func Walk(s Script, fn func(Ref, Step)) {
	walkList(Ref{Fn: ""}, BranchSteps, s.Steps, fn)
	names := make([]string, 0, len(s.Functions))
	for name := range s.Functions {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		walkList(Ref{Fn: name}, BranchSteps, s.Functions[name], fn)
	}
}

// walkList visits one step list. parent is the Ref of the step whose branch
// this list belongs to (or a bare function/script root with no hops), and b
// says WHICH of the parent's lists this is — so the hop written for step i
// records how the reader gets from parent to i (see the grammar on Ref: the
// first hop's Branch is ignored, the root list has no else).
func walkList(parent Ref, b Branch, steps []Step, fn func(Ref, Step)) {
	for i, st := range steps {
		r := Ref{Fn: parent.Fn}
		r.Hops = append(append([]Hop{}, parent.Hops...), Hop{Index: i, Branch: b})
		fn(r, st)
		walkList(r, BranchSteps, st.Steps, fn)
		walkList(r, BranchElse, st.Else, fn)
	}
}

// Flatten lists every step's Ref in Walk's order: the editor's row sequence.
func Flatten(s Script) []Ref {
	var out []Ref
	Walk(s, func(r Ref, _ Step) { out = append(out, r) })
	return out
}

// Resolve answers "which step does this name, if any". It is false for the
// zero Ref, for a missing function, and for any index the (possibly stale)
// list does not have.
func Resolve(s Script, r Ref) (Step, bool) {
	if len(r.Hops) == 0 {
		return Step{}, false
	}
	list := s.Steps
	if r.Fn != "" {
		fn, ok := s.Functions[r.Fn]
		if !ok {
			return Step{}, false
		}
		list = fn
	}
	var cur Step
	for k, h := range r.Hops {
		if k > 0 {
			list = childList(cur, h.Branch)
		}
		if h.Index < 0 || h.Index >= len(list) {
			return Step{}, false
		}
		cur = list[h.Index]
	}
	return cur, true
}

// stepSignature is Align's comparison key: the action plus a sorted
// "field=value" list over the step's NON-ZERO, NON-CONTAINER fields (json
// names, via reflection over the tags — the same view StepSchema uses). Two
// steps that would run identically get the same key; `label` and `when` are
// part of it, because renaming a label is an edit Align must be able to
// notice.
//
// K6(b): the container fields (`steps`, `else`) are EXCLUDED. They used to
// render with %v of the []Step, so any edit deep inside a body changed the
// signature of EVERY ancestor — selecting a loop and adding one child inside
// it made the loop unrecognised and Align re-anchored to an unrelated
// top-level step (reproduced by TestAlignK6DeepEditKeepsTheContainerSelected
// and pinned by the pathological table). Nesting and position are exactly
// what the LCS over Flatten() aligns; the signature only answers "is this the
// same LEAF operation?".
//
// K6(c): values render through json.Marshal, not %v. %v of a pointer prints
// its ADDRESS (measured: `x=0x1f59bcb36e58`), so the moment a field is a
// *bool (plan step 11's `enabled`) two identical steps get different
// signatures every run and twin-matching dies in silence. json.Marshal
// dereferences, is stable for equal values behind different pointers,
// nil-safe (a typed nil in an interface marshals to `null`), and sorts map
// keys. A value json.Marshal cannot encode — no Step field is one today —
// falls back to %v with pointers fully dereferenced, never an address.
func stepSignature(s Step) string {
	var parts []string
	t := reflect.TypeOf(s)
	v := reflect.ValueOf(s)
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" || name == "steps" || name == "else" {
			continue // K6b: containers belong to the LCS, not to the key
		}
		f := v.Field(i)
		if f.IsZero() {
			continue
		}
		parts = append(parts, name+"="+sigValue(f.Interface()))
	}
	sort.Strings(parts)
	return strings.ToLower(s.Action) + "|" + strings.Join(parts, ",")
}

// sigValue renders one field value deterministically (K6c): json.Marshal
// first (addresses never survive marshalling), and for the unmarshalable
// remainder a %v over the fully-dereferenced value.
func sigValue(x interface{}) string {
	if b, err := json.Marshal(x); err == nil {
		return string(b)
	}
	v := reflect.ValueOf(x)
	for v.Kind() == reflect.Ptr || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return "<nil>"
		}
		v = v.Elem()
	}
	return fmt.Sprintf("%v", v.Interface())
}

type flatStep struct {
	ref Ref
	sig string
}

func flattenSteps(s Script) []flatStep {
	var out []flatStep
	Walk(s, func(r Ref, st Step) {
		out = append(out, flatStep{ref: r, sig: stepSignature(st)})
	})
	return out
}

// Align re-anchors a selection after an EXTERNAL rewrite of the script
// (plan §5-D2's complement): r addressed a step of old; which step of new is
// "the same one"?
//
// The contract, in the order the fallbacks fire:
//
//  1. SAME ROOT FIRST (K6a). r is aligned against the steps of its own root
//     only — the script's top-level list for r.Fn == "", the same function
//     for r.Fn == "<name>" — using an LCS over the two root-filtered
//     Flatten() sequences keyed by (action, sorted non-zero, non-container
//     field signature; see stepSignature). A matched selection returns the
//     Ref of its twin in that root. An unmatched selection inside an
//     existing root falls back to the step RIGHT AFTER the nearest PRECEDING
//     matched step of the SAME root.
//  2. THE GUESS (K6a's documented fallback): when the selection's root has
//     no candidate at all — the function was renamed, merged, or the root is
//     simply gone from new — Align retries the LCS over the WHOLE document
//     and returns the best match ANYWHERE. This is a GUESS: it can land in a
//     function the operator never touched, and callers should treat the
//     re-anchored selection as "probably this one", not "this one".
//  3. The positional guess over the whole document (nearest preceding match,
//     whole-document alignment), and finally 4. the END of the SELECTION'S
//     OWN root list in new — never another root's end (that would be exactly
//     the function theft K6a refuses).
//
// Align never returns a Ref that Resolve would reject: if the new script has
// no steps at all (or the fallback chain lands outside it), it returns the
// zero Ref, meaning "nothing selected" — and a selection r that does not
// exist in old at all is reported the same way.
//
// Ties (identical sibling twins make the LCS ambiguous) are broken toward the
// DIAGONAL — the match with the smaller |index distance| — and then by input
// order, so a row that did not move keeps its own identity (plan §10 F10).
func Align(old, new Script, r Ref) Ref {
	if r.IsZero() {
		return Ref{}
	}
	olds := flattenSteps(old)
	news := flattenSteps(new)
	pos := -1
	for i, f := range olds {
		if f.ref.Equal(r) {
			pos = i
			break
		}
	}
	if pos < 0 || len(news) == 0 {
		return Ref{}
	}

	// (1) The selection's own root. K6a: matching across roots is what let a
	// step appearing under a freshly-added fn:a steal the selection from
	// fn:b.steps[0].
	oldsR, posR := inRoot(olds, r.Fn, r)
	newsR := filterRoot(news, r.Fn)
	if posR >= 0 && len(newsR) > 0 {
		matchOf := lcsAlign(oldsR, newsR)
		if j := matchOf[posR]; j >= 0 {
			return newsR[j].ref
		}
		if ref, ok := afterLastMatch(matchOf, posR, newsR); ok {
			return ref
		}
	}

	// (2) No candidate in that root: the best match ANYWHERE. A guess (see
	// the contract above) — it fires for renamed/deleted function roots and
	// for a script root that new no longer has.
	matchOf := lcsAlign(olds, news)
	if j := matchOf[pos]; j >= 0 {
		return news[j].ref
	}
	// (3) The same positional fallback over the whole-document alignment.
	if ref, ok := afterLastMatch(matchOf, pos, news); ok {
		return ref
	}
	// (4) Finally the end of the selection's OWN root list — the LAST step
	// of it (walking down its deepest last child would be guessing).
	return endOfRoot(new, r.Fn)
}

// filterRoot keeps the flat steps whose Ref is rooted at fn ("" is the script
// root). Walk order keeps the filtered sequence deterministic.
func filterRoot(fs []flatStep, fn string) []flatStep {
	out := make([]flatStep, 0, len(fs))
	for _, f := range fs {
		if f.ref.Fn == fn {
			out = append(out, f)
		}
	}
	return out
}

// inRoot filters to fn's root and reports the index of r inside the filtered
// sequence (-1 when the root holds no such step).
func inRoot(fs []flatStep, fn string, r Ref) ([]flatStep, int) {
	out := filterRoot(fs, fn)
	for i, f := range out {
		if f.ref.Equal(r) {
			return out, i
		}
	}
	return out, -1
}

// lcsAlign aligns two flat sequences with an LCS over their signatures and
// returns old-index -> new-index (-1 unmatched). The backtrack prefers the
// DIAGONAL when it is as good as skipping: that is the |index distance|
// tie-break, then input order — the same shape Align has always documented.
func lcsAlign(olds, news []flatStep) []int {
	a := make([]string, len(olds))
	b := make([]string, len(news))
	for i := range olds {
		a[i] = olds[i].sig
	}
	for j := range news {
		b[j] = news[j].sig
	}
	n, m := len(a), len(b)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	matchOf := make([]int, n)
	for i := range matchOf {
		matchOf[i] = -1
	}
	for i, j := 0, 0; i < n && j < m; {
		if a[i] == b[j] {
			matchOf[i] = j
			i++
			j++
			continue
		}
		if dp[i+1][j] >= dp[i][j+1] {
			i++
		} else {
			j++
		}
	}
	return matchOf
}

// afterLastMatch is the documented positional fallback: the step RIGHT AFTER
// the nearest PRECEDING matched step of the alignment. ok is false when no
// step before pos matched, or the match was the last row of the sequence.
func afterLastMatch(matchOf []int, pos int, news []flatStep) (Ref, bool) {
	lastMatchedNew := -1
	for i := 0; i < pos; i++ {
		if matchOf[i] >= 0 {
			lastMatchedNew = matchOf[i]
		}
	}
	if lastMatchedNew >= 0 {
		if k := lastMatchedNew + 1; k < len(news) {
			return news[k].ref, true
		}
	}
	return Ref{}, false
}

// endOfRoot is the last resort: the LAST step of the selection's own root
// list in new (the script's top-level list for fn == "", the function's list
// otherwise). The zero Ref when that list does not exist or is empty —
// falling back to ANOTHER root would be the theft K6a refuses.
func endOfRoot(s Script, fn string) Ref {
	n := len(s.Steps)
	if fn != "" {
		n = len(s.Functions[fn])
	}
	if n == 0 {
		return Ref{}
	}
	r := Ref{Fn: fn, Hops: []Hop{{Index: n - 1, Branch: BranchSteps}}}
	if _, ok := Resolve(s, r); !ok {
		return Ref{}
	}
	return r
}
