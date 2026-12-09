package autodsl

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// source.go is plan §8 Phase C / §5-D3: the comment-preserving YAML editing
// kernel. It is the thing that writes the operator's scripts, so its contract
// is narrower than "edit YAML":
//
//   - The document node tree is the source of truth. Decode() is always a
//     re-projection of that tree (never an assembly from the index), and
//     Encode() is the only writer. Nothing here round-trips through the typed
//     Script, because yaml.Marshal(Script) deletes comments, reorders keys to
//     struct order, and drops keys the struct lacks (D3).
//   - A Ref addresses a step through the index (Ref.String() → node), which is
//     rebuilt by every structural mutation and is the ONLY Ref→node map. The
//     ONLY Ref list a caller may show or act on is Rows(script): the Refs the
//     index can name AND the typed decoder produced (review K2 — the decoded
//     list shifts by one whenever the decoder drops a step, and a Ref from
//     Flatten(script) then names a node the editor is not showing).
//   - SetField replaces a value node in place (same key node, same line, same
//     comment attachment) or appends a NEW key at the END of the mapping. It
//     never reorders existing keys (plan §10 F2: that is what keeps the diff to
//     the lines actually touched).
//   - An alias step (`- *pause`) is indexed but read-only (F7): writing through
//     an alias would mutate every user of the anchor. So is a merged child — a
//     step below a `steps:`/`else:` list the parent only holds through a `<<`
//     key (K3): addressable, read-only; ReadOnlyReason names which case it is.
//   - No write path may orphan an anchor or reorder an alias above its
//     definition (K1): removals ask orphanRisk, moves are applied, checked with
//     Source.dangling, and rolled back; SetField refuses an alias value whose
//     anchor does not exist. Encode() re-parses its own output as the total
//     backstop — bytes that would not parse come back as an error, never as a
//     saved file.
//   - A stream with more than one document is refused, not truncated (F6):
//     measured, yaml.Unmarshal into a Node returns nil error and keeps only
//     document one, so a naive Parse silently deletes the rest on save.
//
// What Encode() may still reflow (measured, yaml.v3 limits, documented in
// D3's "honest limit"): inline-comment padding collapses to one space; comment
// blocks re-indent to the node they are attached to; blank lines are dropped;
// a sequence written at the same indent as its key is re-indented under it.
// Comments, key order and semantics survive all of those.

// Source owns one parsed script document and the node-level edits applied to
// it. It is NOT safe for concurrent use.
type Source struct {
	doc *yaml.Node // DocumentNode; Content[0] is the script mapping

	// index maps Ref.String() to the step's node (MappingNode, or AliasNode
	// for an aliased step). Rebuilt by Parse, Decode and every structural
	// mutation; it is the only Ref→node resolution in the kernel.
	index   map[string]*yaml.Node
	aliasOf map[string]bool // subset of index keys whose node is an AliasNode
	// mergedOf is the subset of index keys whose step arrives through a `<<`
	// merge of its parent (review K3): the nodes are shared with the anchored
	// step's own list, so the rows are addressable but read-only. ReadOnlyReason
	// is the general predicate; IsAliasStep keeps naming the alias case only.
	mergedOf map[string]string
	// dropped is the subset of index keys the TYPED decoder refuses to produce
	// (review K2): a duplicate key in the step's own mapping, a non-mapping
	// entry, an alias of either, or a descendant of any of those. Rows turns
	// these into undecodable_step diagnostics; the mutating write paths refuse
	// them (DeleteStep/ClearField stay open as the repair path).
	dropped map[string]string
	order   []Ref // indexed refs in Walk order (deterministic diagnostics)

	indent int      // sniffed from the source; used by Encode's SetIndent
	reflow []string // F2 pre-flight notes computed at Parse (ReflowNotes)
}

// Parse decodes src into the node tree. It returns an error — and no Source —
// for anything the kernel could not write back faithfully: a yaml syntax
// error, an empty (or comment-only) document, a non-mapping root, or a stream
// with more than one real document (a fatal CodeMultiDocument diagnostic plus
// the error, so the caller cannot save what Parse would truncate).
//
// The returned Diagnostics carry the multi_document finding; syntax errors
// come back as the error only (yaml's message already names the line).
func Parse(src []byte) (*Source, Diagnostics, error) {
	if len(bytes.TrimSpace(src)) == 0 {
		return nil, nil, fmt.Errorf("Parse: the document is empty (a script needs a mapping with at least a name and a steps list)")
	}
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var docs []*yaml.Node
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("Parse: %w", err)
		}
		docs = append(docs, &n)
		if len(docs) > 1 && !blankDocument(docs[len(docs)-1]) {
			break // already fatal; stop counting documents in a hostile stream
		}
	}
	if len(docs) == 0 {
		// Measured: a comment-only file yields ZERO decoder documents, so the
		// comments are unrecoverable from the node tree — refuse rather than
		// promise a write-back that would drop them.
		return nil, nil, fmt.Errorf("Parse: the document is empty (only comments; there is no script to edit)")
	}
	for _, d := range docs[1:] {
		if blankDocument(d) {
			continue // a bare trailing `---` carries no content and nothing is lost
		}
		line := 0
		if len(d.Content) > 0 {
			line = d.Content[0].Line
		}
		diags := Diagnostics{{
			Severity:  SeverityError,
			Code:      CodeMultiDocument,
			ListIndex: -1,
			Line:      line,
			Message:   "the file holds more than one YAML document; editing it would drop every document after the first",
			Hint:      "split the scripts into separate files",
		}}
		return nil, diags, fmt.Errorf("Parse: %s at line %d", CodeMultiDocument, line)
	}
	root := docs[0]
	if len(root.Content) == 0 ||
		(root.Content[0].Kind == yaml.ScalarNode && root.Content[0].Tag == "!!null") {
		return nil, nil, fmt.Errorf("Parse: the document is empty (no script mapping to edit)")
	}
	if r := root.Content[0]; r.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("Parse: the script must be a YAML mapping, found %s", kindName(r.Kind))
	}
	s := &Source{doc: docs[0], indent: sniffIndent(src)}
	s.reflow = reflowNotes(src)
	s.rebuild()
	return s, nil, nil
}

// blankDocument reports whether a decoded document carries nothing a save
// would lose: no content, or a plain null scalar with no comment attached
// (that is what a trailing `---` decodes to).
func blankDocument(d *yaml.Node) bool {
	if len(d.Content) == 0 {
		return d.HeadComment == "" && d.LineComment == "" && d.FootComment == ""
	}
	c := d.Content[0]
	return c.Kind == yaml.ScalarNode && c.Tag == "!!null" && c.Value == "" &&
		c.Anchor == "" && c.HeadComment == "" && c.LineComment == "" && c.FootComment == ""
}

func kindName(k yaml.Kind) string {
	switch k {
	case yaml.DocumentNode:
		return "a document"
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a sequence"
	case yaml.AliasNode:
		return "an alias"
	default:
		return "a scalar"
	}
}

// sniffIndent finds the file's indentation width: the smallest leading-space
// run of any content line (comment and blank lines excluded — operator header
// prose is heavily indented and says nothing about the YAML's indent).
// Defaults to 2, the yaml.v3 encoder's own default; clamped to [2,9], the
// range a YAML emitter can express.
func sniffIndent(src []byte) int {
	best := 0
	for _, line := range strings.Split(string(src), "\n") {
		t := strings.TrimLeft(line, " ")
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		n := len(line) - len(t)
		if n == 0 {
			continue
		}
		if strings.HasPrefix(t, "\t") {
			continue // tabs are not our sniffing target (YAML forbids them as indentation anyway)
		}
		if best == 0 || n < best {
			best = n
		}
	}
	switch {
	case best < 2:
		return 2
	case best > 9:
		return 9
	}
	return best
}

// ---------------------------------------------------------------------------
// the index
// ---------------------------------------------------------------------------

// rebuild recomputes the Ref→node index, the alias marks and the deterministic
// ref order by walking the tree the way Walk walks the Script: the root list
// first (deepest-first per entry, `steps` before `else`), then the functions in
// sorted name order. It is called by Parse, Decode and every structural
// mutation, so the index is never a step behind the tree.
func (s *Source) rebuild() {
	s.index = map[string]*yaml.Node{}
	s.aliasOf = map[string]bool{}
	s.mergedOf = map[string]string{}
	s.dropped = map[string]string{}
	s.order = nil
	root := s.root()
	if seq := mapValue(root, "steps"); seq != nil && seq.Kind == yaml.SequenceNode {
		s.indexList(Ref{}, BranchSteps, seq, "", "")
	}
	if fns := mapValue(root, "functions"); fns != nil && fns.Kind == yaml.MappingNode {
		names := make([]string, 0, len(fns.Content)/2)
		byName := map[string]*yaml.Node{}
		for i := 0; i+1 < len(fns.Content); i += 2 {
			k := fns.Content[i]
			if k.Kind != yaml.ScalarNode {
				continue
			}
			if _, dup := byName[k.Value]; dup {
				continue // first definition wins, matching the typed decoder and mapValue
			}
			names = append(names, k.Value)
			byName[k.Value] = fns.Content[i+1]
		}
		sort.Strings(names)
		for _, name := range names {
			if seq := byName[name]; seq != nil && seq.Kind == yaml.SequenceNode {
				s.indexList(Ref{Fn: name}, BranchSteps, seq, "", "")
			}
		}
	}
}

// indexList indexes one sequence in document order.
//
// viaMerge names how this list arrived when it is NOT the owner's own key: the
// parent step pulls it through a `<<` merge, so every entry — and everything
// below it — is shared with the anchored step's list and gets that reason in
// mergedOf (addressable, read-only; review K3). droppedIn is the same idea for
// K2: once the decoder refuses an ancestor step, nothing below it exists in
// the decoded Script either, so descendants inherit "inside <ancestor> was not
// decoded" instead of getting a fresh verdict.
func (s *Source) indexList(owner Ref, b Branch, seq *yaml.Node, viaMerge, droppedIn string) {
	for i, entry := range seq.Content {
		r := owner.Child(i, b)
		key := r.String()
		s.index[key] = entry
		s.order = append(s.order, r)
		if viaMerge != "" {
			s.mergedOf[key] = viaMerge
		}
		dropReason := droppedIn
		if reason, bad := stepUndecodable(entry); bad && dropReason == "" {
			dropReason = reason
		}
		if dropReason != "" {
			s.dropped[key] = dropReason
		}
		if entry.Kind == yaml.AliasNode {
			s.aliasOf[key] = true
			continue // an alias's children are the anchor's; they are not addressable from here
		}
		if entry.Kind != yaml.MappingNode {
			continue // a malformed step (scalar/sequence entry); Decode/Rows report the shape
		}
		for _, br := range []Branch{BranchSteps, BranchElse} {
			sub, merged := branchListNode(entry, br)
			if sub == nil || sub.Kind != yaml.SequenceNode {
				continue
			}
			childMerge := ""
			if merged {
				childMerge = fmt.Sprintf("its %q list arrives through the `<<` merge of %s, so the steps are shared with the anchored step", branchName(br), key)
			}
			s.indexList(r, br, sub, childMerge, dropReason)
		}
	}
}

func (s *Source) root() *yaml.Node { return s.doc.Content[0] }

// mapValue returns the value node of the FIRST pair whose key is the scalar
// name (case-sensitive, the decoder's rule too), or nil. A duplicate key is
// reported by Decode as CodeDuplicateKey; "first wins" here is the same rule
// the yaml.v3 decoder applies, so the index and the typed Script agree.
func mapValue(m *yaml.Node, name string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == name {
			return m.Content[i+1]
		}
	}
	return nil
}

func findKey(m *yaml.Node, name string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Kind == yaml.ScalarNode && m.Content[i].Value == name {
			return i
		}
	}
	return -1
}

// appendPair adds a key/value pair to the END of a mapping — the one place
// new keys are created (SetField's append, a first child list, a first
// function). Existing pairs are never moved.
func appendPair(m *yaml.Node, key string, val *yaml.Node) {
	k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	m.Content = append(m.Content, k, val)
}

// ---------------------------------------------------------------------------
// merge keys (`<<`), null lists, and "will the decoder produce this step?"
// ---------------------------------------------------------------------------

// mapValueMerge is mapValue with YAML merge keys resolved (review K3): the
// mapping's OWN key wins; among `<<` sources the earliest one holding the name
// wins — the precedence yaml.v3's decoder applies when it merges the anchored
// mapping in. Returns nil when neither the mapping nor its merges hold it.
func mapValueMerge(m *yaml.Node, name string) *yaml.Node {
	v, _ := mapValueMergeSource(m, name)
	return v
}

// mapValueMergeSource also reports whether the value arrived through a merge
// rather than the mapping's own key.
func mapValueMergeSource(m *yaml.Node, name string) (*yaml.Node, bool) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, false
	}
	if v := mapValue(m, name); v != nil {
		return v, false
	}
	return mergeLookup(m, name, map[*yaml.Node]bool{m: true})
}

// mergeLookup walks m's `<<` pairs in document order. A merge value is one
// alias or a sequence of aliases; a source's OWN merges are consulted after
// the direct keys (yaml's breadth-wise order), and `seen` stops a cycle.
func mergeLookup(m *yaml.Node, name string, seen map[*yaml.Node]bool) (*yaml.Node, bool) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, false
	}
	seen[m] = true
	srcs := mergeSourceMappings(m)
	for _, src := range srcs {
		if v := mapValue(src, name); v != nil {
			return v, true
		}
	}
	for _, src := range srcs {
		if seen[src] {
			continue // a cycle (a merges b, b merges a) is visited once
		}
		if v, ok := mergeLookup(src, name, seen); ok {
			return v, true
		}
	}
	return nil, false
}

// mergeSourceMappings lists the mappings `<<` pulls into m, in merge precedence
// order (document order of the `<<` keys, then the order inside a sequence
// value). Non-mapping and repeated sources are skipped; `<<: *x` where *x names
// an alias node follows the alias to its anchored mapping (measured: the parser
// resolves AliasNode.Alias for us).
func mergeSourceMappings(m *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	if m == nil || m.Kind != yaml.MappingNode {
		return out
	}
	seen := map[*yaml.Node]bool{m: true}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if !isMergeKey(m.Content[i]) {
			continue
		}
		for _, src := range mergeSources(m.Content[i+1]) {
			if src == nil || src.Kind != yaml.MappingNode || seen[src] {
				continue
			}
			seen[src] = true
			out = append(out, src)
		}
	}
	return out
}

func mergeSources(v *yaml.Node) []*yaml.Node {
	if v == nil {
		return nil
	}
	switch v.Kind {
	case yaml.AliasNode:
		return []*yaml.Node{v.Alias}
	case yaml.SequenceNode:
		out := make([]*yaml.Node, 0, len(v.Content))
		for _, a := range v.Content {
			if a.Kind == yaml.AliasNode {
				out = append(out, a.Alias)
			} else {
				out = append(out, a) // an inline mapping source
			}
		}
		return out
	}
	return nil
}

// branchListNode returns the step's `steps`/`else` list node, following a `<<`
// merge when the mapping does not hold the key itself (K3: "children arriving
// only via a merge are in the Script" — the index must agree, or Resolve
// succeeds on a Ref StepNode refuses). The bool says the list came from a
// merge, which makes its entries read-only.
func branchListNode(m *yaml.Node, b Branch) (*yaml.Node, bool) {
	return mapValueMergeSource(m, branchName(b))
}

// isNull reports a bare `key:` — the !!null scalar a sequence slot decodes to
// when the author wrote the key and nothing under it (review K4).
func isNull(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// replaceNullList swaps the !!null value at m.Content[i+1] for an empty node
// of kind (a sequence, or a mapping for `functions:`) IN PLACE, keeping the
// null node's comments and anchor so nothing attached to the line is lost, and
// returns the replacement plus an undo that puts the null back — the movers
// need the undo: a refused edit must leave the tree byte-for-byte as it was.
// This is the K4 in-place fix for `steps:` / `else:` / a function list written
// bare.
func replaceNullList(m *yaml.Node, i int, kind yaml.Kind) (*yaml.Node, func()) {
	old := m.Content[i+1]
	var rep *yaml.Node
	switch kind {
	case yaml.MappingNode:
		rep = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	default:
		rep = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	}
	rep.HeadComment, rep.LineComment, rep.FootComment = old.HeadComment, old.LineComment, old.FootComment
	rep.Anchor = old.Anchor
	m.Content[i+1] = rep
	return rep, func() { m.Content[i+1] = old }
}

// dupKeyOf mirrors yaml.v3's uniqueness check (decode.go compares keys by Kind
// AND Value) and returns the first key the mapping defines twice.
func dupKeyOf(m *yaml.Node) (string, bool) {
	if m == nil || m.Kind != yaml.MappingNode {
		return "", false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		for j := i + 2; j+1 < len(m.Content); j += 2 {
			a, b := m.Content[i], m.Content[j]
			if a.Kind == b.Kind && a.Value == b.Value {
				if a.Kind != yaml.ScalarNode {
					return "<non-scalar key>", true
				}
				return a.Value, true
			}
		}
	}
	return "", false
}

// stepUndecodable is the K2 predicate: would the TYPED decoder refuse to
// produce a Step for this sequence entry? Measured against yaml.v3's decoder:
//
//   - a mapping whose OWN keys repeat is refused whole ("mapping key ... already
//     defined"); a repeat inside a nested value (window:, args:) only zeroes
//     that field, so only the step's own mapping is checked here;
//   - a scalar or sequence entry is refused ("cannot unmarshal ... into Step");
//   - an alias is refused when it names something that is not a step mapping
//     (a null or scalar anchor decodes to nothing) or whose anchored mapping
//     repeats a key;
//
// everything else decodes — a bad field VALUE is a type_error and the step
// comes back partial (F31), so the step stays addressable.
func stepUndecodable(entry *yaml.Node) (string, bool) {
	if entry == nil {
		return "the entry is missing", true
	}
	n := entry
	if entry.Kind == yaml.AliasNode {
		if entry.Alias == nil {
			return fmt.Sprintf("the alias *%s names no anchor the parser resolved", entry.Value), true
		}
		n = entry.Alias
		if n.Kind != yaml.MappingNode {
			return fmt.Sprintf("the alias *%s names %s, not a step mapping", entry.Value, kindName(n.Kind)), true
		}
	}
	switch n.Kind {
	case yaml.MappingNode:
		if k, dup := dupKeyOf(n); dup {
			return fmt.Sprintf("key %q appears twice; the decoder refuses the whole step", k), true
		}
		return "", false
	default:
		return fmt.Sprintf("the step is %s, not a mapping", kindName(n.Kind)), true
	}
}

// ---------------------------------------------------------------------------
// anchors (review K1)
// ---------------------------------------------------------------------------

// walkTree visits every node of the subtree rooted at n in document order
// (Content order IS text order for a parsed tree). fn returns false to stop
// the walk. Alias nodes carry no Content (measured), so an anchored subtree is
// visited once, at its definition.
func walkTree(n *yaml.Node, fn func(*yaml.Node) bool) bool {
	if n == nil {
		return true
	}
	if !fn(n) {
		return false
	}
	for _, c := range n.Content {
		if !walkTree(c, fn) {
			return false
		}
	}
	return true
}

// walkExcept is walkTree over `n` with the subtree rooted at `except` cut out
// (pointer identity) — the walk that answers "what would the document still
// reference if `except` were gone".
func walkExcept(n, except *yaml.Node, fn func(*yaml.Node) bool) bool {
	if n == nil || n == except {
		return true
	}
	if !fn(n) {
		return false
	}
	for _, c := range n.Content {
		if !walkExcept(c, except, fn) {
			return false
		}
	}
	return true
}

// orphanDetail is orphanRisk with the evidence: the alias NODE in the kept tree
// that would dangle, so the refusal can name its line. The test is the
// pointer the parser resolved the alias to: an alias whose anchored node sits
// inside `removed` loses its definition. (For an alias node with no resolved
// pointer — one built by hand, never one Parse produced — the name is the
// fallback: defined in removed, not defined elsewhere, still used elsewhere.)
func orphanDetail(removed, kept *yaml.Node) (name string, alias *yaml.Node, bad bool) {
	if removed == nil || kept == nil {
		return "", nil, false
	}
	inRemoved := map[*yaml.Node]bool{}
	defRemoved := map[string]bool{}
	usedRemoved := map[string]bool{}
	walkTree(removed, func(n *yaml.Node) bool {
		inRemoved[n] = true
		if n.Anchor != "" {
			defRemoved[n.Anchor] = true
		}
		if n.Kind == yaml.AliasNode {
			usedRemoved[n.Value] = true
		}
		return true
	})
	if len(defRemoved) == 0 {
		return "", nil, false
	}
	defOutside := map[string]bool{}
	walkExcept(kept, removed, func(n *yaml.Node) bool {
		if n.Anchor != "" {
			defOutside[n.Anchor] = true
		}
		return true
	})
	walkExcept(kept, removed, func(n *yaml.Node) bool {
		if n.Kind != yaml.AliasNode {
			return true
		}
		if n.Alias != nil {
			if inRemoved[n.Alias] {
				name, alias, bad = n.Value, n, true
				return false
			}
			return true
		}
		if defRemoved[n.Value] && !usedRemoved[n.Value] && !defOutside[n.Value] {
			name, alias, bad = n.Value, n, true
			return false
		}
		return true
	})
	return
}

// orphanRisk is the single K1 predicate every removal asks: would taking
// `removed` out of the document leave an anchor DEFINED inside its subtree
// (minus the aliases inside that same subtree, which leave with it) still
// ALIASED by `kept`? Callers pass the node about to leave and the document
// root BEFORE the mutation — the walk skips the removed subtree itself, so the
// answer is what the document looks like once it is gone. The ordering half of
// K1 (an alias that ends up BEFORE its anchor, which is what a move can do even
// when nothing is removed) is Source.dangling.
func (s *Source) orphanRisk(removed, kept *yaml.Node) (string, bool) {
	name, _, bad := orphanDetail(removed, kept)
	return name, bad
}

// dangling walks the whole document in document order and reports the first
// alias whose anchor definition does not PRECEDE it — the exact shape yaml.v3
// refuses with "unknown anchor ... referenced" (measured: a forward alias fails
// the re-parse). A move cannot orphan an anchor (nothing is removed) but it can
// reorder one past its alias; this is that check, run after the mutation with
// the move rolled back when it fires.
func (s *Source) dangling() (anchor string, aliasLine int, bad bool) {
	definedNode := map[*yaml.Node]bool{}
	definedName := map[string]bool{}
	walkTree(s.doc, func(n *yaml.Node) bool {
		if n.Anchor != "" {
			definedNode[n] = true
			definedName[n.Anchor] = true
		}
		if n.Kind == yaml.AliasNode {
			known := definedName[n.Value]
			if n.Alias != nil {
				known = definedNode[n.Alias]
			}
			if !known {
				anchor, aliasLine, bad = n.Value, n.Line, true
				return false
			}
			return true
		}
		return true
	})
	return
}

// ---------------------------------------------------------------------------
// decode
// ---------------------------------------------------------------------------

// Decode projects the node tree onto the typed Script and reports everything
// the projection could not represent:
//
//   - a *yaml.TypeError is PARTIAL, not fatal (plan §10 F31): one CodeTypeError
//     diagnostic per message, and the Script that DID decode comes back, so the
//     editor shows what parsed instead of blanking out;
//   - duplicate mapping keys, which yaml.v3 accepts silently (measured: nil
//     error, both entries present in Content) — only this node walk can see
//     them (CodeDuplicateKey, Error);
//   - per step mapping, StrictKeys' unknown_key / ignored_field /
//     alias_conflict, upgraded from bare key names to full positions: Ref,
//     ListIndex, Context and a Path prefixed with ref.String()+"." (keys.go
//     documents that the caller with a tree owns that prefixing).
//
// Decode rebuilds the index first, so callers may also use it as the
// "re-anchor after external tree surgery" point. The Script is always decoded
// from the whole document node — never assembled from the index.
func (s *Source) Decode() (Script, Diagnostics) {
	s.rebuild()
	var script Script
	var out Diagnostics
	if err := s.doc.Content[0].Decode(&script); err != nil {
		var te *yaml.TypeError
		if errors.As(err, &te) {
			for _, m := range te.Errors {
				out = append(out, Diagnostic{
					Severity:  SeverityError,
					Code:      CodeTypeError,
					ListIndex: -1,
					Line:      lineFromTypeError(m),
					Message:   m,
					Hint:      "the field keeps the value the decoder could read; fix the text to decode the rest",
				})
			}
		} else {
			out = append(out, Diagnostic{
				Severity:  SeverityError,
				Code:      CodeTypeError,
				ListIndex: -1,
				Message:   err.Error(),
			})
		}
		// K8: the whole-document decode is all-or-nothing when the ROOT mapping
		// repeats a key, so pull the surviving siblings back out by hand.
		s.repairRootDecode(&script)
	}
	out = append(out, s.rootKeyDiags()...)
	out = append(out, s.duplicateDiags()...)
	out = append(out, s.strictKeyDiags()...)
	return script, out
}

// rootKeyDiags checks the script's own mapping the way StrictKeys checks a
// step (review K5): `targt:`, `windows:`, `function:` at the document root
// decode to nothing, and before this they said nothing. Same shared core
// (keys.go checkKeys, scopeScript), same Levenshtein suggestion; the
// diagnostics carry no Ref (there is no step to blame), Path is the bare key,
// and Decode orders them BEFORE the step diagnostics.
func (s *Source) rootKeyDiags() Diagnostics {
	return checkKeys(s.root(), scopeScript, "")
}

// repairRootDecode is the K8 sibling re-decode. Measured: a duplicate key at
// the SCRIPT root makes yaml.v3 refuse the whole mapping — `name` and `steps`
// go with it, so the sequence pane would go blank while the Problems dock
// blames one key. When the whole-document decode errored and left a field
// empty, re-decode that key's value node on its own: the surviving siblings
// come back, and one duplicate costs the key it sits on, not the list. (The
// diagnostics from the failed decode were already emitted; the errors these
// part-decodes return are the same findings, so they are deliberately not
// re-reported.)
func (s *Source) repairRootDecode(script *Script) {
	root := s.root()
	if len(script.Steps) == 0 {
		if seq := mapValue(root, "steps"); seq != nil && seq.Kind == yaml.SequenceNode {
			_ = seq.Decode(&script.Steps) // partial on purpose: a bad step is the only row lost
		}
	}
	if script.Functions == nil {
		if fns := mapValue(root, "functions"); fns != nil && fns.Kind == yaml.MappingNode {
			_ = fns.Decode(&script.Functions)
		}
	}
	if script.Name == "" {
		if n := mapValue(root, "name"); n != nil && n.Kind == yaml.ScalarNode {
			_ = n.Decode(&script.Name)
		}
	}
	if script.Target == nil {
		if n := mapValue(root, "target"); n != nil && n.Kind == yaml.MappingNode {
			var t TargetConfig
			if n.Decode(&t) == nil {
				tc := t
				script.Target = &tc
			}
		}
	}
	if script.Window == nil {
		if n := mapValue(root, "window"); n != nil && n.Kind == yaml.MappingNode {
			var w WindowTarget
			if n.Decode(&w) == nil {
				wc := w
				script.Window = &wc
			}
		}
	}
}

// lineFromTypeError pulls the line number out of yaml.v3's
// "line 4: cannot unmarshal ..." message; 0 when the shape is unexpected.
func lineFromTypeError(msg string) int {
	if !strings.HasPrefix(msg, "line ") {
		return 0
	}
	rest := msg[len("line "):]
	i := strings.Index(rest, ":")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(rest[:i])
	if err != nil {
		return 0
	}
	return n
}

// duplicateDiags walks every mapping in the tree and reports keys that appear
// twice. Positions are as precise as the walker can be: inside a step the
// diagnostic carries the step's Ref/ListIndex/Context and a Path prefixed with
// the Ref; inside the script's own mapping (or target:, window:, args, …) the
// Path is the bare key.
func (s *Source) duplicateDiags() Diagnostics {
	var out Diagnostics
	dupWalk(s.root(), Ref{}, false, true, &out)
	return out
}

func dupWalk(n *yaml.Node, owner Ref, ownerIsStep, isRoot bool, out *Diagnostics) {
	switch n.Kind {
	case yaml.MappingNode:
		seen := map[string]*yaml.Node{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				continue
			}
			if _, dup := seen[k.Value]; dup {
				*out = append(*out, dupKeyDiag(k, owner, ownerIsStep, isRoot))
			}
			seen[k.Value] = k
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind != yaml.ScalarNode {
				dupWalk(v, owner, ownerIsStep, false, out)
				continue
			}
			switch {
			case ownerIsStep && (k.Value == "steps" || k.Value == "else") && v.Kind == yaml.SequenceNode:
				dupStepSeq(v, owner, branchOfName(k.Value), out)
			case isRoot && k.Value == "steps" && owner.IsZero() && owner.Fn == "" && v.Kind == yaml.SequenceNode:
				dupStepSeq(v, Ref{}, BranchSteps, out)
			case isRoot && k.Value == "functions" && owner.IsZero() && v.Kind == yaml.MappingNode:
				for j := 0; j+1 < len(v.Content); j += 2 {
					fk, fv := v.Content[j], v.Content[j+1]
					if fk.Kind == yaml.ScalarNode && fv.Kind == yaml.SequenceNode {
						dupStepSeq(fv, Ref{Fn: fk.Value}, BranchSteps, out)
					}
				}
				dupWalk(v, owner, false, false, out) // the functions mapping's own duplicate names
			default:
				dupWalk(v, owner, false, false, out)
			}
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			dupWalk(c, owner, false, false, out)
		}
	}
}

func dupStepSeq(seq *yaml.Node, owner Ref, b Branch, out *Diagnostics) {
	for i, entry := range seq.Content {
		if entry.Kind != yaml.MappingNode {
			continue // alias or malformed entry: its shape is reported elsewhere
		}
		dupWalk(entry, owner.Child(i, b), true, false, out)
	}
}

// dupKeyDiag words the finding the way the decoder actually behaves (review
// K8, measured against yaml.v3): a duplicate key in a STEP mapping refuses
// the WHOLE step (the row is lost, not one key); a duplicate at the SCRIPT
// root refuses the whole mapping — name, steps and all — until
// repairRootDecode pulls the surviving siblings back; anywhere else (a nested
// window:, an args: map) the ENCLOSING MAPPING's value is what is dropped.
func dupKeyDiag(key *yaml.Node, owner Ref, ownerIsStep, isRoot bool) Diagnostic {
	msg := fmt.Sprintf("key %q appears twice; the decoder drops the whole mapping it sits in (the field reads as absent)", key.Value)
	hint := "delete one of the two"
	switch {
	case ownerIsStep:
		msg = fmt.Sprintf("key %q appears twice in the step; the decoder refuses the ENTIRE step — the whole row is dropped, not just the second key", key.Value)
		hint = "delete one of the two keys (the row, and every field the step holds, comes back)"
	case isRoot:
		msg = fmt.Sprintf("key %q appears twice at the script root; the decoder refuses the whole document — name, steps and all — until one is removed", key.Value)
		hint = "delete one of the two; the kernel re-decodes the surviving siblings so only this key is lost"
	}
	d := Diagnostic{
		Severity:  SeverityError,
		Code:      CodeDuplicateKey,
		ListIndex: -1,
		Path:      key.Value,
		Field:     key.Value,
		Line:      key.Line,
		Column:    key.Column,
		Message:   msg,
		Hint:      hint,
	}
	if ownerIsStep && len(owner.Hops) > 0 {
		d.Ref = owner
		d.ListIndex = owner.Hops[len(owner.Hops)-1].Index
		d.Path = owner.String() + "." + key.Value
	}
	return d
}

// strictKeyDiags runs keys.go over every indexed step mapping and fills in the
// position keys.go cannot know: the Ref, the ListIndex in the step's own list,
// the Context chain, and the Ref-prefixed Path.
func (s *Source) strictKeyDiags() Diagnostics {
	var out Diagnostics
	for _, r := range s.order {
		node := s.index[r.String()]
		if node == nil || node.Kind != yaml.MappingNode {
			continue // alias steps carry no keys of their own; malformed entries are the decoder's story
		}
		action := ""
		if a := mapValueMerge(node, "action"); a != nil && a.Kind == yaml.ScalarNode {
			action = strings.ToLower(a.Value)
		}
		for _, d := range StrictKeys(node, action) {
			d.Ref = r
			if len(r.Hops) > 0 {
				d.ListIndex = r.Hops[len(r.Hops)-1].Index
			}
			d.Context = contextChain(r, s.index)
			if d.Path == "" {
				d.Path = r.String()
			} else {
				d.Path = r.String() + "." + d.Path
			}
			out = append(out, d)
		}
	}
	return out
}

// contextChain renders the enclosing branch chain of r the way diag.go's
// Context documents it: one entry per hop after the first, "<owner action>
// steps" / "<owner action> else", outermost first. index is the Ref→node map
// the owner actions are read from; a missing owner (an alias hop, a stale
// prefix) falls back to "?".
func contextChain(r Ref, index map[string]*yaml.Node) []string {
	if len(r.Hops) < 2 {
		return nil
	}
	var out []string
	for k := 1; k < len(r.Hops); k++ {
		prefix := Ref{Fn: r.Fn, Hops: r.Hops[:k]}
		action := "?"
		if node, ok := index[prefix.String()]; ok {
			if a := mapValue(node, "action"); a != nil && a.Value != "" {
				action = a.Value
			}
		}
		out = append(out, action+" "+branchName(r.Hops[k].Branch))
	}
	return out
}

// ---------------------------------------------------------------------------
// node access
// ---------------------------------------------------------------------------

// StepNode returns the node a Ref addresses — the step's MappingNode, or the
// AliasNode for an aliased step. It is the read face of the index: callers get
// Line/Column and comments from it, but every WRITE goes through SetField,
// which refuses aliases (an alias shares its anchor's node, so writing through
// it would mutate every other user of the anchor, plan §10 F7).
//
// The error is non-nil when the Ref does not resolve or when the node is an
// alias; for an alias the message names CodeAliasStepReadonly.
func (s *Source) StepNode(r Ref) (*yaml.Node, error) {
	n, err := s.lookup(r)
	if err != nil {
		return nil, err
	}
	if n.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("%s: step %s is an alias of anchor %q; edit the anchored step instead", CodeAliasStepReadonly, r.String(), n.Value)
	}
	return n, nil
}

// IsAliasStep reports whether the step at r is a YAML alias (read-only row).
// It is the alias half of ReadOnlyReason: every alias step is read-only, and
// a merged child is read-only for the other reason (K3).
func (s *Source) IsAliasStep(r Ref) bool { return s.aliasOf[r.String()] }

// ReadOnlyReason is the general K3/K7 predicate behind the F7 refusal: it
// names why a step that HAS a row may not be written — an alias step ("the
// anchor owns those keys", the CodeAliasStepReadonly case IsAliasStep also
// answers) or a merged child whose list arrives through the parent's `<<` key
// and is shared with the anchored step's own list. ok is false for a step the
// kernel writes normally.
func (s *Source) ReadOnlyReason(r Ref) (string, bool) {
	if reason := s.mergedOf[r.String()]; reason != "" {
		return reason, true
	}
	if s.aliasOf[r.String()] {
		n := s.index[r.String()]
		anchor := ""
		if n != nil {
			anchor = n.Value
		}
		return fmt.Sprintf("the step is an alias of anchor %q; the anchored step owns those keys", anchor), true
	}
	return "", false
}

func (s *Source) lookup(r Ref) (*yaml.Node, error) {
	if len(r.Hops) == 0 {
		return nil, fmt.Errorf("ref %q names no step", r.String())
	}
	n, ok := s.index[r.String()]
	if !ok {
		return nil, fmt.Errorf("ref %q does not resolve in this document", r.String())
	}
	return n, nil
}

// stepMapping is the write-side resolver: a Ref that addresses a MappingNode
// the DECODER produced. It refuses, in order: an unresolvable Ref; an alias
// (writing through it would mutate every user of the anchor, F7); a step the
// typed decoder refused to produce — a duplicate key or a malformed entry, the
// K2 guard, so a stale Ref from Flatten(script) can never write into the node
// the editor is not showing; and a merged child (K3, ReadOnlyReason). A
// dropped step is still deletable and clearable — those resolvers do NOT go
// through stepMapping, so the bad row stays repairable.
func (s *Source) stepMapping(r Ref) (*yaml.Node, error) {
	n, err := s.lookup(r)
	if err != nil {
		return nil, err
	}
	if n.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("%s: step %s is an alias of anchor %q; edit the anchored step instead", CodeAliasStepReadonly, r.String(), n.Value)
	}
	if reason, bad := s.dropped[r.String()]; bad {
		return nil, fmt.Errorf("%s: step %s is not editable: %s", CodeUndecodableStep, r.String(), reason)
	}
	if reason := s.mergedOf[r.String()]; reason != "" {
		return nil, fmt.Errorf("%s: step %s is read-only: %s", CodeAliasStepReadonly, r.String(), reason)
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("step %s is %s, not a mapping", r.String(), kindName(n.Kind))
	}
	return n, nil
}

// FieldNode returns the value node of one wire field of a step, or nil when
// the step or the key is absent (or the step is an alias — its fields are the
// anchor's, reachable through the anchor's own Ref). The result is read-only
// by contract: Line/Column/Style for the lint (step 9) and the inspector.
//
// A key the step only holds through a `<<` merge IS resolved (K3 — the
// inspector must show `target: a.png` on the merging row); Keys flags it with
// Merged, and SetField refuses to write it here.
func (s *Source) FieldNode(r Ref, wire string) *yaml.Node {
	n := s.index[r.String()]
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		return nestedValue(n, parent, child)
	}
	if v := mapValue(n, wire); v != nil {
		return v
	}
	return mapValueMerge(n, wire)
}

// cutDotted splits a dotted wire name at the FIRST dot: "window.title" →
// ("window", "title"), "args.count" → ("args", "count"). A name with no dot
// (the flat case, which keeps the pre-existing Keys/SetField behaviour
// unchanged) returns dotted=false.
func cutDotted(wire string) (parent, child string, dotted bool) {
	i := strings.Index(wire, ".")
	if i < 0 {
		return "", wire, false
	}
	return wire[:i], wire[i+1:], true
}

// nestedValue resolves parent.child through the step mapping (own key first,
// then a `<<`-merged parent, then a `<<`-merged child key). nil when either
// level is absent or the parent is not a mapping.
func nestedValue(step *yaml.Node, parent, child string) *yaml.Node {
	pv := mapValue(step, parent)
	if pv == nil {
		pv = mapValueMerge(step, parent)
	}
	if pv == nil || pv.Kind != yaml.MappingNode {
		return nil
	}
	if c := mapValue(pv, child); c != nil {
		return c
	}
	return mapValueMerge(pv, child)
}

// ---------------------------------------------------------------------------
// field edits
// ---------------------------------------------------------------------------

// SetField writes one wire field of a step.
//
// If the key already exists its VALUE node is replaced in place: the key node
// keeps its identity, the pair keeps its position in the mapping, and the
// comments attached to the old value (head/line/foot) carry over to the new
// node unless the new node brings its own. If the key does not exist the pair
// is APPENDED AT THE END of the mapping — existing keys are never reordered
// or rewritten (plan §10 F2; TestSetFieldNeverReordersKeys asserts exactly one
// changed line for a middle-key change).
//
// The caller builds the value node (step 9's ParseFieldValue is the planned
// producer); SetField takes it as given.
//
// Dotted wires address a nested scalar: "window.title", "window.class" and
// "args.<key>" create/update the child INSIDE the parent mapping (the parent
// is appended at the end when absent, a `window:` that holds a real
// non-mapping value is refused, and nothing is ever reordered). Keys stays
// flat; KeysNested is its dotted counterpart.
func (s *Source) SetField(r Ref, wire string, v *yaml.Node) error {
	node, err := s.stepMapping(r)
	if err != nil {
		return err
	}
	if v == nil {
		return fmt.Errorf("SetField: nil value node for %q", wire)
	}
	if wire == "" {
		return fmt.Errorf("SetField: empty field name")
	}
	if v.Kind == yaml.AliasNode && !s.anchorUsed(v.Value) {
		return fmt.Errorf("SetField: %q on %s would hold the alias *%s, but anchor %q is not defined in this document; the file would not parse", wire, r.String(), v.Value, v.Value)
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		return s.setDotted("step "+r.String(), node, parent, child, v)
	}
	return s.setFlat("step "+r.String(), node, wire, v)
}

// setFlat is the flat-key half of SetField on any mapping (a step's or the
// script root's): replace in place keeping position and comments, or APPEND
// the pair at the end. who names the owner for the error text
// ("step steps[3]", "script").
func (s *Source) setFlat(who string, node *yaml.Node, wire string, v *yaml.Node) error {
	if i := findKey(node, wire); i >= 0 {
		old := node.Content[i+1]
		if name, at, bad := orphanDetail(old, s.doc); bad {
			return fmt.Errorf("SetField: the current value of %q on %s defines anchor %q that the node on line %d aliases; replacing it would leave the alias dangling", wire, who, name, at.Line)
		}
		if v.HeadComment == "" {
			v.HeadComment = old.HeadComment
		}
		if v.LineComment == "" {
			v.LineComment = old.LineComment
		}
		if v.FootComment == "" {
			v.FootComment = old.FootComment
		}
		node.Content[i+1] = v
		if a, line, bad := s.dangling(); bad {
			node.Content[i+1] = old
			return forwardAliasError("SetField", a, line)
		}
	} else {
		if mapValueMerge(node, wire) != nil {
			return fmt.Errorf("%s: %q on %s is read-only: the key arrives through a `<<` merge, so it belongs to the anchored step (Keys reports it Merged)", CodeAliasStepReadonly, wire, who)
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: wire}
		node.Content = append(node.Content, key, v)
		if a, line, bad := s.dangling(); bad {
			node.Content = node.Content[:len(node.Content)-2]
			return forwardAliasError("SetField", a, line)
		}
	}
	s.refreshLines()
	return nil
}

// forwardAliasError words the K1 ordering refusal: the mutation would leave the
// alias above its anchor, which is exactly the file yaml.v3 refuses to read
// back ("unknown anchor ... referenced", measured).
func forwardAliasError(op, anchor string, aliasLine int) error {
	return fmt.Errorf("%s: the edit would put the alias on line %d before the definition of anchor %q it uses; the file would not parse", op, aliasLine, anchor)
}

// ClearField removes a key/value pair from a step's mapping.
//
// Comments that the yaml.v3 parser attached to the removed nodes but that
// actually describe what FOLLOWS (a dangling comment on the line after the
// pair becomes the key node's FootComment — measured) are not deleted with
// the pair: they move to the next key's HeadComment, or to the mapping's own
// FootComment when the pair was the last. Comments that describe the pair
// itself (the key's Head/LineComment, the value's LineComment) go away with
// it — they were about the field the user just removed.
//
// Clearing an absent key is an error, so a double-undo cannot silently pass.
// Clearing a key that only arrives through a `<<` merge is refused with that
// reason (K3): this mapping does not hold it.
//
// Like DeleteStep, ClearField is a REPAIR path: it is also open on a step the
// decoder dropped (K2) — clearing one of two duplicated keys is exactly how
// that row comes back. It still refuses a key whose value subtree defines an
// anchor the rest of the document aliases (K1 case (b)).
func (s *Source) ClearField(r Ref, wire string) error {
	node, err := s.writableMapping(r)
	if err != nil {
		return err
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		return s.clearDotted("step "+r.String(), node, wire, parent, child)
	}
	return s.clearFlat("step "+r.String(), node, wire)
}

// clearFlat is the flat-key half of ClearField on any mapping (a step's or
// the script root's), with the same comment-shuffling rules. who names the
// owner for the error text.
func (s *Source) clearFlat(who string, node *yaml.Node, wire string) error {
	i := findKey(node, wire)
	if i < 0 {
		if mapValueMerge(node, wire) != nil {
			return fmt.Errorf("ClearField: %s has no key %q of its own — it arrives through a `<<` merge and is read-only here", who, wire)
		}
		return fmt.Errorf("ClearField: %s has no key %q", who, wire)
	}
	key, val := node.Content[i], node.Content[i+1]
	if name, at, bad := orphanDetail(val, s.doc); bad {
		return fmt.Errorf("ClearField: the value of %q on %s defines anchor %q that the node on line %d aliases; clearing it would leave the alias dangling", wire, who, name, at.Line)
	}
	if name, at, bad := orphanDetail(key, s.doc); bad {
		return fmt.Errorf("ClearField: the key of %q on %s carries anchor %q that the node on line %d aliases; clearing it would leave the alias dangling", wire, who, name, at.Line)
	}
	dangling := joinComments(key.FootComment, val.FootComment)
	node.Content = append(node.Content[:i:i], node.Content[i+2:]...)
	if dangling != "" {
		if i < len(node.Content) && node.Content[i].Kind == yaml.ScalarNode {
			node.Content[i].HeadComment = joinComments(dangling, node.Content[i].HeadComment)
		} else {
			node.FootComment = joinComments(node.FootComment, dangling)
		}
	}
	s.rebuild()
	s.refreshLines()
	return nil
}

// writableMapping is the repair-path resolver used by ClearField: like
// stepMapping but WITHOUT the dropped-step refusal (K2 — the duplicated row is
// invisible to Rows, and clearing its duplicated key is the only way the GUI
// can bring it back). Aliases and merged children stay refused.
// setDotted writes parent.child INSIDE the step mapping: the nested scalar is
// created or updated in place, `parent:` is APPENDED (at the end, never
// reordered) when absent, a null parent (`window:` with only a comment, the
// K4 shape) is promoted to a mapping keeping its comments, and a parent that
// holds a real non-mapping value is REFUSED — the editor must not destroy it.
// The K1 guards match the flat path: an existing child value that anchors an
// alias elsewhere cannot be replaced, an alias value whose forward definition
// the edit would break is rolled back.
func (s *Source) setDotted(who string, step *yaml.Node, parent, child string, v *yaml.Node) error {
	if child == "" {
		return fmt.Errorf("SetField: %q has an empty key after %q", parent+"."+child, parent)
	}
	created := false
	i := findKey(step, parent)
	var pm *yaml.Node
	switch {
	case i >= 0:
		pm = step.Content[i+1]
		if isNull(pm) {
			pm.Kind = yaml.MappingNode
			pm.Tag = "!!map"
			pm.Style = 0
			pm.Value = ""
		} else if pm.Kind == yaml.AliasNode {
			return fmt.Errorf("SetField: %q on %s points at %s, which is the shared anchor %q mapping; editing it would move every user of the anchor", parent, who, parent, pm.Value)
		}
		if pm.Kind != yaml.MappingNode {
			return fmt.Errorf("SetField: %q on %s is %s, not a mapping; refusing to overwrite it", parent, who, kindName(pm.Kind))
		}
	default:
		if mapValueMerge(step, parent) != nil {
			return fmt.Errorf("%s: %q on %s is read-only: the key arrives through a `<<` merge, so it belongs to the anchored step (Keys reports it Merged)", CodeAliasStepReadonly, parent, who)
		}
		pm = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		step.Content = append(step.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: parent}, pm)
		i = len(step.Content) - 2
		created = true
	}
	rollback := func() {
		if created {
			step.Content = append(step.Content[:i:i], step.Content[i+2:]...)
		}
		s.refreshLines()
	}
	if j := findKey(pm, child); j >= 0 {
		old := pm.Content[j+1]
		if name, at, bad := orphanDetail(old, s.doc); bad {
			return fmt.Errorf("SetField: the current value of %q on %s defines anchor %q that the node on line %d aliases; replacing it would leave the alias dangling", parent+"."+child, who, name, at.Line)
		}
		if v.HeadComment == "" {
			v.HeadComment = old.HeadComment
		}
		if v.LineComment == "" {
			v.LineComment = old.LineComment
		}
		if v.FootComment == "" {
			v.FootComment = old.FootComment
		}
		pm.Content[j+1] = v
		if a, line, bad := s.dangling(); bad {
			pm.Content[j+1] = old
			rollback()
			return forwardAliasError("SetField", a, line)
		}
	} else {
		if mapValueMerge(pm, child) != nil {
			return fmt.Errorf("%s: %q on %s is read-only: the key arrives through a `<<` merge inside %q", CodeAliasStepReadonly, parent+"."+child, who, parent)
		}
		pm.Content = append(pm.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: child}, v)
		if a, line, bad := s.dangling(); bad {
			pm.Content = pm.Content[:len(pm.Content)-2]
			rollback()
			return forwardAliasError("SetField", a, line)
		}
	}
	s.rebuild()
	s.refreshLines()
	return nil
}

// clearDotted removes parent.child; when the nested mapping becomes EMPTY the
// parent key is removed too (a `window:` holding nothing would decode to an
// empty selector and clutter every diff). Comments that describe what follows
// move like they do in ClearField's flat path.
func (s *Source) clearDotted(who string, step *yaml.Node, wire, parent, child string) error {
	i := findKey(step, parent)
	if i < 0 {
		if mapValueMerge(step, parent) != nil {
			return fmt.Errorf("ClearField: %s has no key %q of its own — %q arrives through a `<<` merge and is read-only here", who, parent, parent)
		}
		return fmt.Errorf("ClearField: %s has no key %q", who, wire)
	}
	pm := step.Content[i+1]
	if pm.Kind != yaml.MappingNode {
		return fmt.Errorf("ClearField: %q on %s is %s, not a mapping", parent, who, kindName(pm.Kind))
	}
	j := findKey(pm, child)
	if j < 0 {
		return fmt.Errorf("ClearField: %s has no key %q", who, wire)
	}
	key, val := pm.Content[j], pm.Content[j+1]
	if name, at, bad := orphanDetail(val, s.doc); bad {
		return fmt.Errorf("ClearField: the value of %q on %s defines anchor %q that the node on line %d aliases; clearing it would leave the alias dangling", wire, who, name, at.Line)
	}
	if name, at, bad := orphanDetail(key, s.doc); bad {
		return fmt.Errorf("ClearField: the key of %q on %s carries anchor %q that the node on line %d aliases; clearing it would leave the alias dangling", wire, who, name, at.Line)
	}
	dangling := joinComments(key.FootComment, val.FootComment)
	pm.Content = append(pm.Content[:j:j], pm.Content[j+2:]...)
	if dangling != "" {
		if j < len(pm.Content) && pm.Content[j].Kind == yaml.ScalarNode {
			pm.Content[j].HeadComment = joinComments(dangling, pm.Content[j].HeadComment)
		} else {
			pm.FootComment = joinComments(pm.FootComment, dangling)
		}
	}
	if len(pm.Content) == 0 {
		// The parent is empty now: remove the pair (its own dangling comments
		// go to the next key's head, or to the step mapping's foot).
		parentDangling := step.Content[i].FootComment
		step.Content = append(step.Content[:i:i], step.Content[i+2:]...)
		if parentDangling != "" {
			if i < len(step.Content) && step.Content[i].Kind == yaml.ScalarNode {
				step.Content[i].HeadComment = joinComments(parentDangling, step.Content[i].HeadComment)
			} else {
				step.FootComment = joinComments(step.FootComment, parentDangling)
			}
		}
	}
	s.rebuild()
	s.refreshLines()
	return nil
}

// ---------------------------------------------------------------------------
// script-level field edits (the meta pane, plan step 20)
// ---------------------------------------------------------------------------

// scriptOwner is the "who" phrase the shared edit helpers put in their error
// text: step wires say "step steps[3]", these say "script".
const scriptOwner = "script"

// scriptMapping is the script-level counterpart of stepMapping: the document's
// ROOT mapping, the thing SetScriptField writes. It refuses a root that is not
// a mapping (a document that decodes to a bare scalar or a sequence has no
// keys, so it has no name either).
func (s *Source) scriptMapping() (*yaml.Node, error) {
	if len(s.doc.Content) == 0 {
		return nil, fmt.Errorf("this document has no root mapping")
	}
	m := s.root()
	if m.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the script root is %s, not a mapping", kindName(m.Kind))
	}
	return m, nil
}

// ScriptNode is the value node of one SCRIPT-level wire ("name",
// "window.title", "target.vfb_width"), nil when the key or its parent is
// absent. Dotted wires resolve through the same nestedValue the step wires
// use, and a root-level `<<` merge is consulted the same way FieldNode
// consults it. The result is read-only by contract.
func (s *Source) ScriptNode(wire string) *yaml.Node {
	if len(s.doc.Content) == 0 {
		return nil
	}
	m := s.root()
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		return nestedValue(m, parent, child)
	}
	if v := mapValue(m, wire); v != nil {
		return v
	}
	return mapValueMerge(m, wire)
}

// SetScriptField writes one SCRIPT-level key. It is SetField with the document
// root as the owner: lookup refuses a zero Ref (a Ref names a STEP — the
// kernel's identity contract, plan D2), so rather than loosening SetField the
// meta pane goes through this clearly-named door.
//
// The rules are the step-level ones, unchanged:
//
//   - a flat wire ("name") replaces in place (position kept, comments carried)
//     or APPENDS the pair at the end — keys are never reordered (plan F2);
//   - a dotted wire ("window.title", "target.vfb_width") creates or updates
//     the child INSIDE the parent mapping: a null parent (`target:` with only
//     a comment) is promoted to a mapping keeping its comments (K4), a parent
//     holding a real non-mapping value is REFUSED (the editor must not destroy
//     it), a `<<`-merged parent is refused (K3), and the K1 orphan /
//     forward-alias guards roll the write back exactly as setDotted does.
func (s *Source) SetScriptField(wire string, v *yaml.Node) error {
	m, err := s.scriptMapping()
	if err != nil {
		return err
	}
	if v == nil {
		return fmt.Errorf("SetScriptField: nil value node for %q", wire)
	}
	if wire == "" {
		return fmt.Errorf("SetScriptField: empty field name")
	}
	if v.Kind == yaml.AliasNode && !s.anchorUsed(v.Value) {
		return fmt.Errorf("SetScriptField: %q would hold the alias *%s, but anchor %q is not defined in this document; the file would not parse", wire, v.Value, v.Value)
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		return s.setDotted(scriptOwner, m, parent, child, v)
	}
	return s.setFlat(scriptOwner, m, wire, v)
}

// ClearScriptField removes a script-level key. Dotted wires get the same
// empty-parent cleanup as the step path: clearing the LAST target.* sub-key
// removes `target:` itself, so the file never keeps an empty mapping that
// would decode into a zero-value target. Clearing an absent key is an error.
func (s *Source) ClearScriptField(wire string) error {
	m, err := s.scriptMapping()
	if err != nil {
		return err
	}
	if wire == "" {
		return fmt.Errorf("ClearScriptField: empty field name")
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		return s.clearDotted(scriptOwner, m, wire, parent, child)
	}
	return s.clearFlat(scriptOwner, m, wire)
}

func (s *Source) writableMapping(r Ref) (*yaml.Node, error) {
	n, err := s.lookup(r)
	if err != nil {
		return nil, err
	}
	if n.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("%s: step %s is an alias of anchor %q; edit the anchored step instead", CodeAliasStepReadonly, r.String(), n.Value)
	}
	if reason := s.mergedOf[r.String()]; reason != "" {
		return nil, fmt.Errorf("%s: step %s is read-only: %s", CodeAliasStepReadonly, r.String(), reason)
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("step %s is %s, not a mapping", r.String(), kindName(n.Kind))
	}
	return n, nil
}

func joinComments(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n" + b
}

// ---------------------------------------------------------------------------
// structural edits
// ---------------------------------------------------------------------------

// InsertStep adds a new step to the `steps` list of the step parent names,
// clamping at into [0, len], and returns the new step's Ref. The parent may be
// the zero Ref (the script's own top-level list) or `fn:<name>` with no hops
// (that function's list). The new entry is a !!map whose FIRST key is action —
// every later key the GUI sets lands after it, which is what keeps the entry
// readable.
//
// The sequence's existing style is honoured: inserting into a flow sequence
// (`steps: []`, `steps: [a, b]`) keeps the brackets — the entry is emitted in
// flow context by the encoder, no `- ` involved.
//
// Use InsertStepIn to target the `else` list of an if_found/if_pixel branch.
func (s *Source) InsertStep(parent Ref, at int, action string) (Ref, error) {
	return s.InsertStepIn(parent, BranchSteps, at, action)
}

// InsertStepIn is InsertStep with the branch named: the new step goes into the
// `steps` (BranchSteps) or `else` (BranchElse) list of the step parent names.
func (s *Source) InsertStepIn(parent Ref, b Branch, at int, action string) (Ref, error) {
	seq, err := s.listFor(parent, b)
	if err != nil {
		return Ref{}, err
	}
	idx := clamp(at, 0, len(seq.Content))
	seq.Content = insertNode(seq.Content, idx, newStepNode(action))
	s.rebuild()
	s.refreshLines()
	return parent.Child(idx, b), nil
}

// InsertStepNode is InsertStepIn for a PRE-BUILT entry node: the caller hands
// the mapping it captured earlier (Source.StepNode + yaml.Marshal is the
// capture; the same bytes re-parsed are the restore) and it goes into the
// list at the clamped index unchanged — comments, key order, `enabled` and
// every other key survive because the node itself is the payload, not a
// re-synthesis from an action name. This is the verbatim-restore leg of the
// step-14 DeleteOp (the previous agent measured that re-inserting a bare step
// loses `enabled`, comments and key order).
//
// The entry must be a MappingNode (a step the decoder can read); the same K1
// forward-alias guard as every structural write applies: a restore that would
// put an alias before its anchor's definition is refused and rolled back.
func (s *Source) InsertStepNode(parent Ref, b Branch, at int, entry *yaml.Node) (Ref, error) {
	if entry == nil {
		return Ref{}, fmt.Errorf("InsertStepNode: nil entry")
	}
	if entry.Kind == yaml.DocumentNode { // the shape yaml.Unmarshal into a Node yields
		if len(entry.Content) != 1 {
			return Ref{}, fmt.Errorf("InsertStepNode: document entry has %d content nodes", len(entry.Content))
		}
		entry = entry.Content[0]
	}
	if entry.Kind != yaml.MappingNode {
		return Ref{}, fmt.Errorf("InsertStepNode: the entry must be a step mapping, found %s", kindName(entry.Kind))
	}
	seq, err := s.listFor(parent, b)
	if err != nil {
		return Ref{}, err
	}
	idx := clamp(at, 0, len(seq.Content))
	oldSeq := seq.Content
	seq.Content = insertNode(seq.Content, idx, entry)
	if a, line, bad := s.dangling(); bad {
		seq.Content = oldSeq // roll the restore back; the anchors decide
		return Ref{}, forwardAliasError("InsertStepNode", a, line)
	}
	s.rebuild()
	s.refreshLines()
	return parent.Child(idx, b), nil
}

func newStepNode(action string) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "action"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: action})
	return m
}

// listFor resolves (parent, branch) to its sequence node, CREATING the key and
// an empty block sequence when the branch does not exist yet (first child).
// A bare `steps:` / `else:` (a !!null scalar, K4) is replaced in place by a
// sequence, comments kept — that is the shape "the GUI gives the script its
// first step" needs. Only a real conflict (a mapping, an alias, a value of the
// wrong shape) is refused. The parent itself must be a step Rows would produce
// (K2) and not read-only (K3): inserting into a dropped step writes into a
// subtree the decoder cannot reach, and inserting into a merged step would
// append to — or shadow — the anchored step's list.
//
// listForUndo additionally returns a closure that removes everything it had to
// create (the branch key, the function, the functions mapping). InsertStep
// ignores it; the movers run it when they refuse a move, so a refused edit
// leaves no `steps: []` behind.
func (s *Source) listFor(parent Ref, b Branch) (*yaml.Node, error) {
	seq, _, err := s.listForUndo(parent, b)
	return seq, err
}

func (s *Source) listForUndo(parent Ref, b Branch) (*yaml.Node, func(), error) {
	noop := func() {}
	if len(parent.Hops) == 0 {
		if parent.Fn == "" {
			return s.rootListUndo(true)
		}
		return s.fnListUndo(parent.Fn, true)
	}
	if reason, bad := s.dropped[parent.String()]; bad {
		return nil, noop, fmt.Errorf("%s: %s is not editable: %s", CodeUndecodableStep, parent.String(), reason)
	}
	if reason := s.mergedOf[parent.String()]; reason != "" {
		return nil, noop, fmt.Errorf("%s: %s is read-only: %s", CodeAliasStepReadonly, parent.String(), reason)
	}
	owner, err := s.resolveHops(parent)
	if err != nil {
		return nil, noop, err
	}
	name := branchName(b)
	i := findKey(owner, name)
	if i < 0 {
		if mv := mapValueMerge(owner, name); mv != nil {
			return nil, noop, fmt.Errorf("listFor: %s has no %q list of its own — it arrives through a `<<` merge; appending here would write into the anchored step's list", parent.String(), name)
		}
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		appendPair(owner, name, seq)
		return seq, func() { owner.Content = owner.Content[:len(owner.Content)-2] }, nil
	}
	seq := owner.Content[i+1]
	if isNull(seq) {
		seq2, undo2 := replaceNullList(owner, i, yaml.SequenceNode)
		return seq2, undo2, nil
	}
	if seq.Kind != yaml.SequenceNode {
		return nil, noop, fmt.Errorf("InsertStep: %s has a %s where its %q list should be", parent.String(), kindName(seq.Kind), name)
	}
	return seq, noop, nil
}

func (s *Source) rootList(create bool) (*yaml.Node, error) {
	seq, _, err := s.rootListUndo(create)
	return seq, err
}

func (s *Source) rootListUndo(create bool) (*yaml.Node, func(), error) {
	noop := func() {}
	i := findKey(s.root(), "steps")
	if i < 0 {
		if !create {
			return nil, noop, fmt.Errorf("the script has no steps list")
		}
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		appendPair(s.root(), "steps", seq)
		return seq, func() { s.root().Content = s.root().Content[:len(s.root().Content)-2] }, nil
	}
	seq := s.root().Content[i+1]
	if isNull(seq) {
		// K4: `steps:` with nothing under it is an EMPTY list the GUI must be
		// able to fill, not a conflict — replace the null in place, keeping the
		// comments and any anchor attached to the line.
		if !create {
			return nil, noop, fmt.Errorf("the script has no steps list")
		}
		seq2, undo2 := replaceNullList(s.root(), i, yaml.SequenceNode)
		return seq2, undo2, nil
	}
	if seq.Kind != yaml.SequenceNode {
		return nil, noop, fmt.Errorf("the script's steps is %s, not a list", kindName(seq.Kind))
	}
	return seq, noop, nil
}

func (s *Source) fnList(name string, create bool) (*yaml.Node, error) {
	seq, _, err := s.fnListUndo(name, create)
	return seq, err
}

func (s *Source) fnListUndo(name string, create bool) (*yaml.Node, func(), error) {
	noop := func() {}
	fi := findKey(s.root(), "functions")
	if fi >= 0 && isNull(s.root().Content[fi+1]) && create {
		// `functions:` written bare is an empty mapping (K4).
		fns, undoFns := replaceNullList(s.root(), fi, yaml.MappingNode)
		seq, undoSeq, err := s.fnSeqFor(fns, name, create)
		if err != nil {
			undoFns()
			return nil, noop, err
		}
		return seq, func() { undoSeq(); undoFns() }, nil
	}
	fns := mapValue(s.root(), "functions")
	if fns == nil {
		if !create {
			return nil, noop, fmt.Errorf("the script has no functions")
		}
		fns = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendPair(s.root(), "functions", fns)
		seq, undoSeq, err := s.fnSeqFor(fns, name, create)
		if err != nil {
			s.root().Content = s.root().Content[:len(s.root().Content)-2]
			return nil, noop, err
		}
		return seq, func() { undoSeq(); s.root().Content = s.root().Content[:len(s.root().Content)-2] }, nil
	}
	if fns.Kind != yaml.MappingNode {
		return nil, noop, fmt.Errorf("the script's functions is %s, not a mapping", kindName(fns.Kind))
	}
	return s.fnSeqFor(fns, name, create)
}

// fnSeqFor resolves name inside the functions mapping, creating the function's
// list (or replacing its bare `f:` with one, K4) when asked.
func (s *Source) fnSeqFor(fns *yaml.Node, name string, create bool) (*yaml.Node, func(), error) {
	noop := func() {}
	i := findKey(fns, name)
	if i < 0 {
		if !create {
			return nil, noop, fmt.Errorf("no function %q", name)
		}
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		appendPair(fns, name, seq)
		return seq, func() { fns.Content = fns.Content[:len(fns.Content)-2] }, nil
	}
	seq := fns.Content[i+1]
	if isNull(seq) {
		if !create {
			return nil, noop, fmt.Errorf("no function %q", name)
		}
		seq2, undo2 := replaceNullList(fns, i, yaml.SequenceNode)
		return seq2, undo2, nil
	}
	if seq.Kind != yaml.SequenceNode {
		return nil, noop, fmt.Errorf("function %q is %s, not a list", name, kindName(seq.Kind))
	}
	return seq, noop, nil
}

// resolveHops walks the tree (not the index) to the node r addresses, so it
// also validates intermediate indices. An alias on the way is an error: its
// children belong to the anchor and are not addressable through this path.
// A branch list that arrives through a `<<` merge IS followed (K3 — the merged
// children are addressable, read-only; the refusal lives in the write paths).
func (s *Source) resolveHops(r Ref) (*yaml.Node, error) {
	if len(r.Hops) == 0 {
		return nil, fmt.Errorf("ref %q names a list, not a step", r.String())
	}
	var seq *yaml.Node
	var err error
	if r.Fn == "" {
		seq, err = s.rootList(false)
	} else {
		seq, err = s.fnList(r.Fn, false)
	}
	if err != nil {
		return nil, err
	}
	var cur *yaml.Node
	for k, h := range r.Hops {
		if k > 0 {
			if cur != nil && cur.Kind == yaml.AliasNode {
				return nil, fmt.Errorf("ref %q: %s is an alias; its children are not addressable", r.String(), Ref{Fn: r.Fn, Hops: r.Hops[:k]}.String())
			}
			if cur == nil || cur.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("ref %q: %s is not a step mapping", r.String(), Ref{Fn: r.Fn, Hops: r.Hops[:k]}.String())
			}
			seq, _ = branchListNode(cur, h.Branch)
			if seq == nil || seq.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("ref %q: step %s has no %q list", r.String(), Ref{Fn: r.Fn, Hops: r.Hops[:k]}.String(), branchName(h.Branch))
			}
		}
		if h.Index < 0 || h.Index >= len(seq.Content) {
			return nil, fmt.Errorf("ref %q does not resolve in this document", r.String())
		}
		cur = seq.Content[h.Index]
		if cur.Kind == yaml.AliasNode && k < len(r.Hops)-1 {
			return nil, fmt.Errorf("ref %q: %s is an alias; its children are not addressable", r.String(), Ref{Fn: r.Fn, Hops: r.Hops[:k+1]}.String())
		}
	}
	return cur, nil
}

// containingList returns the sequence node the step r lives in, plus its index.
func (s *Source) containingList(r Ref) (*yaml.Node, int, error) {
	if len(r.Hops) == 0 {
		return nil, 0, fmt.Errorf("ref %q names no step", r.String())
	}
	last := r.Hops[len(r.Hops)-1]
	if len(r.Hops) == 1 {
		var seq *yaml.Node
		var err error
		if r.Fn == "" {
			seq, err = s.rootList(false)
		} else {
			seq, err = s.fnList(r.Fn, false)
		}
		if err != nil {
			return nil, 0, err
		}
		return seq, last.Index, nil
	}
	owner, err := s.resolveHops(Ref{Fn: r.Fn, Hops: r.Hops[:len(r.Hops)-1]})
	if err != nil {
		return nil, 0, err
	}
	seq, _ := branchListNode(owner, last.Branch)
	if seq == nil || seq.Kind != yaml.SequenceNode || last.Index >= len(seq.Content) {
		return nil, 0, fmt.Errorf("ref %q does not resolve in this document", r.String())
	}
	return seq, last.Index, nil
}

// DeleteStep removes the step (and, with it, its whole subtree) from its list.
// Deleting the last child leaves an empty sequence, which the encoder writes
// as `steps: []` — a valid empty list, never a dangling `- ` entry and never
// a null. Deleting the last top-level step leaves `steps: []`, which still
// LOADS (autodsl.LoadScript then reports the honest "has no steps", and
// TestDeleteLastStepKeepsFileLoadable pins exactly that).
//
// K1: deleting a step is refused when ANY anchor in its subtree (not just the
// step node's own — orphanRisk walks the whole subtree) is still aliased by
// the rest of the document; the refusal names the anchor and the line of the
// alias that would dangle.
//
// K2/K3 boundary: DeleteStep is a REPAIR path — it also accepts a Ref the
// decoder dropped (a duplicated row is invisible to Rows, and deleting it is
// how the user fixes the file; ClearField is its sibling). What it refuses
// besides the anchor guard is a merged child (K3): its nodes belong to the
// anchored step's list, so deleting "this copy" would delete the real one.
// After a delete the caller re-anchors its own Refs (K12): positions after r
// shift; there is no returned Ref because the step is gone.
func (s *Source) DeleteStep(r Ref) error {
	seq, idx, err := s.containingList(r)
	if err != nil {
		return err
	}
	if reason := s.mergedOf[r.String()]; reason != "" {
		return fmt.Errorf("%s: step %s is read-only: %s", CodeAliasStepReadonly, r.String(), reason)
	}
	entry := seq.Content[idx]
	if name, at, bad := orphanDetail(entry, s.doc); bad {
		return fmt.Errorf("DeleteStep: step %s defines anchor %q that the node on line %d aliases; delete or un-anchor the aliasing step first", r.String(), name, at.Line)
	}
	// Comments that describe what FOLLOWS the step (a comment block after the
	// last pair attaches to that pair's key node as FootComment — measured)
	// must not die with the step: they move to the next entry's head, or to
	// the list's own foot when the step was the last one.
	dangling := takeTrailingComments(entry)
	seq.Content = append(seq.Content[:idx:idx], seq.Content[idx+1:]...)
	if dangling != "" {
		if idx < len(seq.Content) {
			next := seq.Content[idx]
			next.HeadComment = joinComments(dangling, next.HeadComment)
		} else {
			seq.FootComment = joinComments(seq.FootComment, dangling)
		}
	}
	s.rebuild()
	s.refreshLines()
	return nil
}

// takeTrailingComments collects (and clears) the comments attached to an
// entry's END — the mapping's own foot plus the last key/value pair's feet.
// Those are the ones a parser hands out to the node BEFORE a following
// comment, i.e. the ones that may actually describe the node AFTER.
func takeTrailingComments(entry *yaml.Node) string {
	var parts []string
	if entry.FootComment != "" {
		parts = append(parts, entry.FootComment)
		entry.FootComment = ""
	}
	if entry.Kind == yaml.MappingNode && len(entry.Content) > 0 {
		lastKey := entry.Content[len(entry.Content)-2]
		lastVal := entry.Content[len(entry.Content)-1]
		if lastKey.FootComment != "" {
			parts = append(parts, lastKey.FootComment)
			lastKey.FootComment = ""
		}
		if lastVal.FootComment != "" {
			parts = append(parts, lastVal.FootComment)
			lastVal.FootComment = ""
		}
	}
	return joinAll(parts)
}

func joinAll(parts []string) string {
	out := ""
	for _, p := range parts {
		out = joinComments(out, p)
	}
	return out
}

// MoveStep moves the step from INTO the step to: it is appended at the END of
// to's `steps` list (created when to has none). That is the semantics the plan
// names for "move step 2 into step 3's steps list" — MoveStep(steps[1],
// steps[2]) makes step 2 the last child of step 3. to may also be `fn:<name>`
// with no hops: the step is appended to that function's list. A zero to appends
// to the end of the script's own top-level list.
//
// It returns the Ref the moved step now has (K12) — the sequence pane and the
// op stack re-anchor on it instead of guessing from the old position.
//
// Use MoveStepIn to name the branch (else), and ReorderStep to move a step to
// a POSITION in its own list (the sequence pane's ▲▼).
//
// Refused: moving a step into itself or into its own subtree; a from that is
// not a Rows row (alias, dropped, merged); a destination list that is merged
// or owned by a dropped step; and any move that would leave an alias BEFORE
// the anchor it uses — the move is applied, checked with Source.dangling, and
// ROLLED BACK when the check fires (K1 cases (c)/(d)/(e)), naming the anchor
// and the alias line.
func (s *Source) MoveStep(from, to Ref) (Ref, error) {
	return s.MoveStepIn(from, to, BranchSteps)
}

// MoveStepIn is MoveStep with the destination branch named.
func (s *Source) MoveStepIn(from, to Ref, b Branch) (Ref, error) {
	if len(from.Hops) == 0 {
		return Ref{}, fmt.Errorf("MoveStep: ref %q names no step", from.String())
	}
	if inSubtree(from, to) {
		return Ref{}, fmt.Errorf("MoveStep: cannot move %s into its own subtree (%s)", from.String(), to.String())
	}
	if _, err := s.stepMapping(from); err != nil {
		return Ref{}, err
	}
	// Resolve the destination BEFORE detaching: if to names a sibling of from
	// at a higher index, detaching first would shift it to a different step.
	// (A to inside from's subtree is already refused above, so removing from
	// can never move the destination. A freshly created list survives the
	// detach because it is already attached to its owner mapping.)
	target, undoTarget, err := s.listForUndo(to, b)
	if err != nil {
		return Ref{}, err
	}
	seq, idx, err := s.containingList(from)
	if err != nil {
		undoTarget()
		return Ref{}, err
	}
	entryNode := seq.Content[idx]
	// Remember both slice headers: the detach re-allocates (the [:idx:idx] cap
	// forces it), so restoring the headers undoes the move exactly.
	oldSeq, oldTarget := seq.Content, target.Content
	seq.Content = append(seq.Content[:idx:idx], seq.Content[idx+1:]...)
	target.Content = append(target.Content, entryNode)
	if a, line, bad := s.dangling(); bad {
		seq.Content, target.Content = oldSeq, oldTarget
		undoTarget() // a list this move had to create goes away again
		return Ref{}, forwardAliasError("MoveStep", a, line)
	}
	s.rebuild()
	s.refreshLines()
	return to.Child(len(target.Content)-1, b), nil
}

// ReorderStep moves the step from to a position WITHIN the list it already
// lives in: to must address a position in the same list (same function/root
// and the same branch), and after a successful call the step sits at
// min(to-index, len-1). This is the ▲▼ operation; MoveStep is "into".
//
// It returns the Ref the step now has (K12). An ALIAS step may be reordered
// (the row is read-only, but moving the alias line itself mutates nothing it
// points at) as long as it stays after its anchor — a reorder that would put
// the alias before the definition is refused and rolled back (K1 case (c)).
// Dropped (K2) and merged (K3) steps are refused.
func (s *Source) ReorderStep(from, to Ref) (Ref, error) {
	if len(from.Hops) == 0 || len(to.Hops) == 0 {
		return Ref{}, fmt.Errorf("ReorderStep: both refs must name steps")
	}
	sameList := from.Fn == to.Fn && len(from.Hops) == len(to.Hops) &&
		Ref{Fn: from.Fn, Hops: from.Hops[:len(from.Hops)-1]}.Equal(Ref{Fn: to.Fn, Hops: to.Hops[:len(to.Hops)-1]}) &&
		from.Hops[len(from.Hops)-1].Branch == to.Hops[len(to.Hops)-1].Branch
	if !sameList {
		return Ref{}, fmt.Errorf("ReorderStep: %s and %s are not in the same list (use MoveStep to move a step INTO another step)", from.String(), to.String())
	}
	if from.Equal(to) {
		return from, nil
	}
	if reason, bad := s.dropped[from.String()]; bad {
		return Ref{}, fmt.Errorf("%s: step %s is not editable: %s", CodeUndecodableStep, from.String(), reason)
	}
	if reason := s.mergedOf[from.String()]; reason != "" {
		return Ref{}, fmt.Errorf("%s: step %s is read-only: %s", CodeAliasStepReadonly, from.String(), reason)
	}
	seq, idx, err := s.containingList(from)
	if err != nil {
		return Ref{}, err
	}
	entry := seq.Content[idx]
	oldSeq := seq.Content
	seq.Content = append(seq.Content[:idx:idx], seq.Content[idx+1:]...)
	pos := clamp(to.Hops[len(to.Hops)-1].Index, 0, len(seq.Content))
	seq.Content = insertNode(seq.Content, pos, entry)
	if a, line, bad := s.dangling(); bad {
		seq.Content = oldSeq
		return Ref{}, forwardAliasError("ReorderStep", a, line)
	}
	s.rebuild()
	s.refreshLines()
	parent, _ := from.Parent()
	return parent.Child(pos, to.Hops[len(to.Hops)-1].Branch), nil
}

// inSubtree reports whether to addresses from itself or a step below from.
func inSubtree(from, to Ref) bool {
	if to.Fn != from.Fn || len(to.Hops) < len(from.Hops) {
		return false
	}
	for i, h := range from.Hops {
		if to.Hops[i] != h {
			return false
		}
	}
	return true
}

// anchorUsed reports whether any alias node in the document references the
// named anchor.
func (s *Source) anchorUsed(name string) bool {
	var found bool
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if found || n == nil {
			return
		}
		if n.Kind == yaml.AliasNode && n.Value == name {
			found = true
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(s.doc)
	return found
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func insertNode(list []*yaml.Node, at int, n *yaml.Node) []*yaml.Node {
	list = append(list, nil)
	copy(list[at+1:], list[at:])
	list[at] = n
	return list
}

func branchOfName(name string) Branch {
	if name == "else" {
		return BranchElse
	}
	return BranchSteps
}

// ---------------------------------------------------------------------------
// lines and encoding
// ---------------------------------------------------------------------------

// LineOf is the 1-based line the step's first key sits on IN THE CURRENT TREE
// — the line the operator sees in the file. Mutation methods refresh the line
// metadata (refreshLines), so a Ref added after an insert or a delete reports
// the line its step will have in the next Encode, not the line it had in the
// text Parse read. 0 means "no such step".
func (s *Source) LineOf(r Ref) int {
	if n := s.index[r.String()]; n != nil {
		return n.Line
	}
	return 0
}

// FieldLine is LineOf for one KEY of a step (the lint's question: "where is
// this bad scale_ref?"). 0 when the step or the key is absent.
func (s *Source) FieldLine(r Ref, wire string) int {
	if n := s.FieldNode(r, wire); n != nil {
		if k := s.fieldKeyNode(r, wire); k != nil {
			return k.Line
		}
		return n.Line
	}
	return 0
}

func (s *Source) fieldKeyNode(r Ref, wire string) *yaml.Node {
	m := s.index[r.String()]
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	if parent, child, dotted := cutDotted(wire); dotted {
		pv := mapValue(m, parent)
		if pv == nil {
			pv = mapValueMerge(m, parent)
		}
		if pv == nil || pv.Kind != yaml.MappingNode {
			return nil
		}
		if j := findKey(pv, child); j >= 0 {
			return pv.Content[j]
		}
		return nil
	}
	if i := findKey(m, wire); i >= 0 {
		return m.Content[i]
	}
	for _, src := range mergeSourceMappings(m) { // a merged key's line lives in the source
		if i := findKey(src, wire); i >= 0 {
			return src.Content[i]
		}
	}
	return nil
}

// refreshLines re-derives Line/Column for every node by encoding the tree and
// parsing the result back into a THROWAWAY tree, then copying the positions
// across in a parallel walk. The live tree is never replaced (comments, node
// identity and any encoder reflow stay out of the document), so this cannot
// lose data — a failed encode/reparsing cycle simply leaves the old lines in
// place (e.g. a dangling anchor, which DeleteStep/MoveStep already refuse).
func (s *Source) refreshLines() {
	out, err := s.Encode()
	if err != nil {
		return
	}
	var fresh yaml.Node
	if yaml.Unmarshal(out, &fresh) != nil || len(fresh.Content) == 0 {
		return
	}
	copyLines(s.doc, &fresh)
}

func copyLines(dst, src *yaml.Node) {
	if dst == nil || src == nil {
		return
	}
	dst.Line, dst.Column = src.Line, src.Column
	if len(dst.Content) == len(src.Content) {
		for i := range dst.Content {
			copyLines(dst.Content[i], src.Content[i])
		}
	}
}

// Encode renders the tree with the sniffed indent (SetIndent, default 2). It
// is deterministic: the same tree always produces the same bytes. What it may
// change relative to the text Parse read (measured, see the package comment):
// inline-comment padding, the indentation of comment blocks, blank lines, and
// sequences written at their key's indent. It never drops comments, never
// reorders mapping keys, and never changes semantics.
//
// The K1 backstop: Encode RE-PARSES its own output and refuses bytes that do
// not parse again. Measured, yaml.v3's encoder emits `*tpl` for an anchor
// nothing defines — no error, corrupt file; an unknown or forward anchor fails
// here with "unknown anchor ... referenced" instead. The write paths already
// refuse those edits up front (orphanRisk / dangling with rollback); this is
// the cheap total net under any path a tree still ends up unparseable, and it
// turns "silent corrupt file" into "the save is refused". Callers must surface
// this error to the user, never swallow it.
func (s *Source) Encode() ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(s.indent)
	if err := enc.Encode(s.doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	var chk yaml.Node
	if err := yaml.Unmarshal(out, &chk); err != nil {
		return nil, fmt.Errorf("Encode: the edited document does not parse again (%v); the edit is refused", err)
	}
	return out, nil
}

// Indent is the width Encode will use (sniffed from the source by Parse).
func (s *Source) Indent() int { return s.indent }

// ---------------------------------------------------------------------------
// the GUI read surface (review K2/K7/K12)
// ---------------------------------------------------------------------------

// Rows is the ONLY row source the editor may use (review K2). It walks the
// index in Walk order and returns exactly the Refs the index can name AND the
// typed decoder produced — so its length and identity are what a subsequent
// StepNode/SetField/DeleteStep accepts, and a Ref taken from Flatten(script)
// (which indexes the DECODED list, shifted by every dropped step) never is.
//
// For every indexed step the decoder refused — a duplicate key in the step's
// own mapping, a non-mapping entry, an alias of either, or a descendant of any
// of those — Rows emits a SeverityError undecodable_step diagnostic naming the
// Ref and the reason, and the row is NOT returned. For the mirror case — the
// decoder produced a step the index cannot name (`steps: *LList` is decoded but
// not addressable) — the same code names the Ref the decoded list would show.
// A document with such an error must not be saved (F9), and DeleteStep /
// ClearField still accept the named Ref so the row stays repairable.
//
// Rows is deterministic (the same tree and the same Script give the same
// slice) and rebuilds the index first, so it is safe to call straight after a
// mutation without an intervening Decode.
func (s *Source) Rows(script Script) ([]Ref, Diagnostics) {
	s.rebuild()
	var rows []Ref
	var out Diagnostics
	inside := "" // the dropped ancestor whose subtree Rows is skipping
	for _, r := range s.order {
		key := r.String()
		if inside != "" {
			if strings.HasPrefix(key, inside+"/") {
				continue // reported once, at the ancestor that broke the list
			}
			inside = ""
		}
		if reason, bad := s.dropped[key]; bad {
			d := Diagnostic{
				Severity:  SeverityError,
				Code:      CodeUndecodableStep,
				Ref:       r,
				ListIndex: -1,
				Path:      key,
				Message:   fmt.Sprintf("the step at %s is not editable: %s", key, reason),
				Hint:      "the row comes back when the node decodes; DeleteStep and ClearField still accept this Ref",
			}
			if n := s.index[key]; n != nil {
				d.Line = n.Line
			}
			if len(r.Hops) > 0 {
				d.ListIndex = r.Hops[len(r.Hops)-1].Index
			}
			d.Context = contextChain(r, s.index)
			out = append(out, d)
			inside = key
			continue
		}
		rows = append(rows, r)
	}
	for _, r := range Flatten(script) {
		key := r.String()
		if _, ok := s.index[key]; ok {
			continue // a row above already named it (or returned it)
		}
		d := Diagnostic{
			Severity:  SeverityError,
			Code:      CodeUndecodableStep,
			Ref:       r,
			ListIndex: -1,
			Path:      key,
			Message:   fmt.Sprintf("the decoder produced a step at %s the editing index cannot name", key),
			Hint:      "its list is an alias or not a sequence (`steps: *LList`); rewrite it as a block sequence to edit it",
		}
		if len(r.Hops) > 0 {
			d.ListIndex = r.Hops[len(r.Hops)-1].Index
		}
		out = append(out, d)
	}
	return rows, out
}

// Key describes one key PRESENT on a step (plan K7, the F1 promise that an
// unknown key is "visible and editable"): step 19 renders one row per Key,
// which is impossible from the typed Step alone.
type Key struct {
	Name   string
	Line   int
	Column int
	// Known is true when the name is a Step wire field (the decoder reads it).
	Known bool
	// Ignored is true when the field is real but the step's action never reads
	// it — the ignored_field warning class.
	Ignored bool
	// Merged is true when the key arrives through a `<<` merge: its value
	// belongs to the anchored mapping and SetField refuses it here (plan K3).
	Merged bool
}

// Keys lists the keys present on a step, in document order: the mapping's own
// keys first, then the keys only its `<<` merges provide, in merge precedence
// order (own wins, earlier source wins — the same order mapValueMerge uses).
// Keys is FLAT: a step holding `window:` lists the single name "window";
// KeysNested(r, "window") returns the dotted names ("window.title").
// The Line/Column of a merged key are the key node's position in the source
// mapping, which is where the operator would edit it. For an alias step Keys
// resolves through the anchor (the alias line has no keys of its own); nil is
// returned for a Ref that does not name a step mapping.
func (s *Source) Keys(r Ref) []Key {
	node := s.index[r.String()]
	if node == nil {
		return nil
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	action := ""
	if a := mapValueMerge(node, "action"); a != nil && a.Kind == yaml.ScalarNode {
		action = strings.ToLower(a.Value)
	}
	spec, documented := ActionSpecFor(action)
	known := stepFieldNames()
	toKey := func(kn *yaml.Node, merged bool) Key {
		k := Key{Name: kn.Value, Line: kn.Line, Column: kn.Column, Known: known[kn.Value], Merged: merged}
		k.Ignored = k.Known && kn.Value != "action" && documented && !spec.hasField(kn.Value)
		return k
	}
	var out []Key
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		kn := node.Content[i]
		if kn.Kind != yaml.ScalarNode || isMergeKey(kn) {
			continue // the `<<` marker itself is not a wire key; its payload follows
		}
		seen[kn.Value] = true
		out = append(out, toKey(kn, false))
	}
	for _, src := range mergeSourceMappings(node) {
		for i := 0; i+1 < len(src.Content); i += 2 {
			kn := src.Content[i]
			if kn.Kind != yaml.ScalarNode || isMergeKey(kn) || seen[kn.Value] {
				continue
			}
			seen[kn.Value] = true
			out = append(out, toKey(kn, true))
		}
	}
	return out
}

// KeysNested lists the keys INSIDE one nested mapping of a step, named by
// their dotted wire ("window.title", "args.count") so the result feeds
// straight back into SetField/ClearField/FieldNode. This is the documented
// choice (plan step 13's kernel note): Keys stays FLAT — it lists only the
// step's own top-level keys, exactly as before — and the dotted names are
// reachable only through this function, so a caller that wants the full key
// set of a step calls Keys(r) and KeysNested(r, "window") / KeysNested(r,
// "args") itself.
//
// Known means the nested name is actually consumed: for `window` that is the
// WindowTarget fields (title, class); for `args` every key is read (the map
// is passed to the called function); for any other parent the key is Known
// when the parent itself is a Step field. Merged mirrors Keys.Merged: the
// whole parent mapping arrives through a `<<` merge. nil when the step, or
// the parent key, or a non-mapping parent value stands in the way.
func (s *Source) KeysNested(r Ref, parent string) []Key {
	node := s.index[r.String()]
	if node == nil {
		return nil
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node == nil || node.Kind != yaml.MappingNode || parent == "" || strings.Contains(parent, ".") {
		return nil
	}
	pv := mapValue(node, parent)
	merged := false
	if pv == nil {
		pv = mapValueMerge(node, parent)
		merged = pv != nil
	}
	if pv == nil || pv.Kind != yaml.MappingNode {
		return nil
	}
	parentKnown := stepFieldNames()[parent]
	var out []Key
	for i := 0; i+1 < len(pv.Content); i += 2 {
		kn := pv.Content[i]
		if kn.Kind != yaml.ScalarNode || isMergeKey(kn) {
			continue
		}
		dotted := parent + "." + kn.Value
		k := Key{Name: dotted, Line: kn.Line, Column: kn.Column, Merged: merged}
		switch parent {
		case "window":
			k.Known = windowSubFields[dotted]
		case "args":
			k.Known = true // Step.Args is map[string]interface{}: every key is read
		default:
			k.Known = parentKnown
		}
		out = append(out, k)
	}
	return out
}

// BranchState is the answer to "does this step have children in this branch,
// and could it get them" — the three-way the sequence pane needs (plan K7)
// because `steps:` (empty) and no `steps:` at all behave differently: one can
// take a first child, the other must first create the key.
type BranchState uint8

const (
	// BranchAbsent: neither the step nor its merges hold the key.
	BranchAbsent BranchState = iota
	// BranchEmpty: the key is there and holds no steps — `steps: []`, or the
	// bare `steps:` a K4 insert fills in.
	BranchEmpty
	// BranchPopulated: the key holds at least one step.
	BranchPopulated
)

// BranchState reports the state of one branch list of a step, RESOLVING
// THROUGH the anchor: an alias row reports the anchored step's children (the
// K7 fix — FieldNode returns nil for an alias, so a Row built from it would
// lie about HasChildren), and a branch that arrives through a `<<` merge
// reports the merged list. The error is non-nil when the Ref does not resolve
// or the key holds something that is not a list.
func (s *Source) BranchState(r Ref, b Branch) (BranchState, error) {
	node := s.index[r.String()]
	if node == nil {
		return BranchAbsent, fmt.Errorf("ref %q does not resolve in this document", r.String())
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node == nil || node.Kind != yaml.MappingNode {
		kind := yaml.ScalarNode
		if node != nil {
			kind = node.Kind
		}
		return BranchAbsent, fmt.Errorf("step %s is %s, not a step mapping", r.String(), kindName(kind))
	}
	v := mapValueMerge(node, branchName(b))
	switch {
	case v == nil:
		return BranchAbsent, nil
	case isNull(v):
		return BranchEmpty, nil
	case v.Kind == yaml.SequenceNode:
		if len(v.Content) == 0 {
			return BranchEmpty, nil
		}
		return BranchPopulated, nil
	default:
		return BranchEmpty, fmt.Errorf("step %s has a %s where its %q list should be", r.String(), kindName(v.Kind), branchName(b))
	}
}

// ReflowNotes returns one human sentence per way the FIRST Encode will change
// the file's TEXT without changing its meaning (plan §10 F2): CRLF input, a
// leading `---`, blank lines, inline-comment padding, a sequence written at its
// key's indent, trailing whitespace. Computed at Parse from the bytes the
// operator's file actually has; empty for a file that will re-encode untouched
// (the canonical fixture is written that way on purpose). The GUI shows these
// before the first save so a reflowed file is a known cost, not a surprise.
// Indent() is the one reflow this cannot list: Encode keeps the sniffed width.
func (s *Source) ReflowNotes() []string { return s.reflow }

// reflowNotes is the Parse-time computation behind ReflowNotes.
func reflowNotes(src []byte) []string {
	var notes []string
	text := string(src)
	if strings.Contains(text, "\r\n") {
		notes = append(notes, "the file uses CRLF line endings; the first save rewrites it with LF")
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	// A leading `---` is dropped by the encoder (measured).
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if t == "---" {
			notes = append(notes, "the leading `---` document marker will be dropped on save")
		}
		break
	}
	blanks, padding, trailing, reIndented := 0, false, false, false
	prevKeyIndent := -1
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if trimmed == "" {
			blanks++
			prevKeyIndent = -1 // a blank line ends the key/sequence pairing (heuristic)
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			continue // comment lines keep their text; only their indentation moves
		}
		if l != strings.TrimRight(l, " \t") {
			trailing = true
		}
		if !padding && hasCommentPadding(l) {
			padding = true
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			if indent == prevKeyIndent {
				reIndented = true
			}
		}
		if strings.HasSuffix(trimmed, ":") {
			prevKeyIndent = indent
		} else {
			prevKeyIndent = -1
		}
	}
	if blanks > 0 {
		notes = append(notes, fmt.Sprintf("%d blank line(s) will be dropped on save", blanks))
	}
	if padding {
		notes = append(notes, "inline-comment padding will collapse to a single space on save")
	}
	if reIndented {
		notes = append(notes, "a sequence written at its key's indent will be re-indented under the key on save")
	}
	if trailing {
		notes = append(notes, "trailing whitespace will be stripped on save")
	}
	return notes
}

// hasCommentPadding reports two or more spaces between content and the '#'
// that starts an inline comment (Image_Clicker_Example.yaml:11's shape). A
// whole-line comment has no content before the '#', so it never matches.
func hasCommentPadding(l string) bool {
	for i := strings.Index(l, "#"); i >= 0; {
		if i > 0 {
			j := i
			for j > 0 && (l[j-1] == ' ' || l[j-1] == '\t') {
				j--
			}
			if i-j >= 2 && j > 0 {
				return true
			}
		}
		rest := strings.Index(l[i+1:], "#")
		if rest < 0 {
			break
		}
		i += rest + 1
	}
	return false
}

// SameNode reports whether two Refs name the SAME step node in the current
// tree — pointer identity through the index, exactly as Rows/StepNode resolve
// them. This is the K12 stale-Ref guard: an op captured `steps[1]` before
// InsertStep(Ref{},0,…); after the insert that Ref still resolves, and asking
// SameNode(captured, rows[i]) for the row the op MEANT tells the caller
// whether the two still name one step (they will not — the captured Ref now
// names the inserted one). An unresolvable Ref names no node, so it equals
// nothing, including another unresolvable Ref and itself; the zero Ref likewise
// names no step and never matches.
func (s *Source) SameNode(a, b Ref) bool {
	na, nb := s.index[a.String()], s.index[b.String()]
	return na != nil && na == nb
}
