package autodsl

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// keys.go answers the question the DECODER cannot: "was every key in this step
// actually understood?". yaml.Unmarshal is non-strict, so `similarty: 0.8` is
// dropped on the floor and the step runs at 0.90 (AGENTS.md's F1, plan §10).
// The engine never sees the key, so nothing but this file can say so.
//
// It takes the step's mapping NODE, not a Script: the information it needs is
// precisely the information the typed decode throws away. Plan step 8b's
// Source.Decode calls it (through the exported StrictKeys) and fills in the Ref
// and the line-accurate Path afterwards; the CLI keeps using the typed path, so
// `automation-list` and the HTTP bodies are untouched.

// keyScope selects which wire-name table checkKeys validates a mapping
// against (review K5): the same unknown_key/suggestion machinery serves the
// step level and the script's own root mapping, so the two cannot drift.
type keyScope uint8

const (
	// scopeStep checks a step mapping against the Step wire names plus the
	// action's documented field list (the exported StrictKeys path).
	scopeStep keyScope = iota
	// scopeScript checks the document's root mapping against the Script wire
	// names (name, target, window, steps, functions) — review K5: `targt:` at
	// the root used to decode to nothing and say nothing.
	scopeScript
)

// isMergeKey reports the YAML merge key `<<` (measured: the parser tags it
// !!merge with value "<<"). It is not a wire field: the decoder merges the
// anchored mapping's keys into the node, so the key itself must never be
// reported as unknown_key (review K3).
func isMergeKey(k *yaml.Node) bool {
	return k != nil && k.Kind == yaml.ScalarNode && (k.Tag == "!!merge" || k.Value == "<<")
}

// StrictKeys checks one step's mapping node against the catalog entry for
// `action`.
//
// The returned diagnostics carry Severity/Code/Field/Line/Column/Path, where
// Path is the bare key name: this function does not know where the step sits in
// the script, so the caller with a node tree (Source.Decode, plan step 8b) is
// expected to rewrite Ref/ListIndex/Context and to prefix Path with the step's
// own path. `action` is the lowercased action name as decoded; an empty or
// undocumented action suppresses the ignored_field rule (there is no field list
// to compare against), but unknown_key still runs — a key that is not a Step
// field is wrong whatever the action turns out to be.
//
// A `<<` merge key is skipped (K3): the decoder honours it, so it is neither
// unknown nor ignored; the keys it brings in are reported by Source.Keys with
// their Merged flag.
//
// A node that is not a mapping (an alias, a flow scalar, a malformed step) yields
// no diagnostics: its shape is Source.Decode's / the yaml decoder's problem to
// report, and double-reporting it would put two errors on one line.
func StrictKeys(node *yaml.Node, action string) Diagnostics {
	return checkKeys(node, scopeStep, action)
}

func strictKeys(node *yaml.Node, action string) Diagnostics {
	return checkKeys(node, scopeStep, action)
}

// checkKeys is the shared core: one walk that reports keys the decoder drops,
// scoped either to the Step wire names (scopeStep, adding the per-action
// ignored_field and confidence/similarity rules) or to the Script wire names
// (scopeScript, the K5 root-typo check).
func checkKeys(node *yaml.Node, sc keyScope, action string) Diagnostics {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	step := sc == scopeStep
	known := stepFieldNames()
	suggest := suggestFieldName
	if !step {
		known = scriptFieldNames()
		suggest = suggestScriptFieldName
	}
	spec, documented := ActionSpecFor(strings.ToLower(action))
	var out Diagnostics
	var seenConfidence, seenSimilarity bool
	var confNode, simNode *yaml.Node
	keys := make(map[string]*yaml.Node, len(node.Content)/2)

	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valNode := node.Content[i], node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			continue // a complex key is not a wire field; the decoder drops it silently, and so does the engine
		}
		key := keyNode.Value
		if isMergeKey(keyNode) {
			continue // `<<` is merged by the decoder (K3), never a dropped key
		}
		keys[key] = valNode
		if !known[key] {
			d := Diagnostic{
				Severity:  SeverityError,
				Code:      CodeUnknownKey,
				ListIndex: -1, // the caller owns the position until it fills the Ref in
				Path:      key,
				Field:     key,
				Line:      keyNode.Line,
				Column:    keyNode.Column,
				Message:   fmt.Sprintf("unknown key %q is dropped by the decoder", key),
			}
			if sug, ok := suggest(key); ok {
				d.Hint = "did you mean " + strconv.Quote(sug) + "?"
			} else if step {
				d.Hint = "no Step field has this name; the step runs without it"
			} else {
				d.Hint = "no Script field has this name; the key does nothing"
			}
			out = append(out, d)
			continue
		}
		if !step {
			continue // Script-level names have no per-action field list to compare against
		}
		switch key {
		case "action":
			// The discriminator itself: every action reads it, and no field list
			// lists it (it is not a per-action choice, it IS the action).
			continue
		case "confidence":
			seenConfidence, confNode = true, keyNode
		case "similarity":
			seenSimilarity, simNode = true, keyNode
		}
		if documented && !spec.hasField(key) {
			out = append(out, Diagnostic{
				Severity:  SeverityWarning,
				Code:      CodeIgnoredField,
				ListIndex: -1,
				Path:      key,
				Field:     key,
				Line:      keyNode.Line,
				Column:    keyNode.Column,
				Message:   fmt.Sprintf("%q is a step field that %q never reads", key, strings.ToLower(action)),
				Hint:      "read by " + strings.Join(actionsReadingField(key), ", "),
			})
		}
	}

	if seenConfidence && seenSimilarity {
		out = append(out, aliasConflict(keys, confNode, simNode))
	}
	return out
}

// hasField reports whether the action documents this wire field. ActionSpecFor
// returns the declared fields plus commonFields, which is the set the engine is
// audited against (pkg/automation/catalog_reads_audit_test.go, plan F30): an
// action that reads a field MUST document it, so a miss here is a real "this key
// does nothing" rather than an under-documented catalog.
func (a ActionSpec) hasField(name string) bool {
	for _, f := range a.Fields {
		if f.Name == name {
			return true
		}
	}
	return false
}

// aliasConflict names the threshold that actually wins, using the same rule the
// engine applies (Step.MatchThreshold: a non-zero `confidence` wins, otherwise a
// non-zero `similarity`, otherwise the action's default). The position is the
// line the author should edit — the loser's key node.
func aliasConflict(keys map[string]*yaml.Node, confNode, simNode *yaml.Node) Diagnostic {
	conf, confOK := numericField(keys["confidence"])
	sim, simOK := numericField(keys["similarity"])
	d := Diagnostic{
		Severity:  SeverityWarning,
		Code:      CodeAliasConflict,
		ListIndex: -1,
	}
	loser, loserNode := "similarity", simNode
	if simOK && sim > 0 && !(confOK && conf > 0) {
		loser, loserNode = "confidence", confNode
	}
	if loserNode != nil {
		d.Line, d.Column = loserNode.Line, loserNode.Column
		d.Field, d.Path = loser, loser
	}
	switch {
	case confOK && conf > 0:
		d.Message = "`confidence` and `similarity` are both set: the engine reads `confidence` first, so `similarity` decides nothing"
		d.Hint = "delete `similarity`"
	case simOK && sim > 0:
		d.Message = "`confidence` and `similarity` are both set: `confidence` is zero, so `similarity` wins and `confidence` decides nothing"
		d.Hint = "delete `confidence`, or give it the value you meant"
	case !confOK || !simOK:
		d.Message = "`confidence` and `similarity` are both set, and one of them is not a number yet (a {{ }} value): `confidence` wins when both end up non-zero"
		d.Hint = "keep one of them"
	default:
		d.Message = "`confidence` and `similarity` are both set to zero, which means the action's default threshold applies"
		d.Hint = "keep one of them with the value you meant"
	}
	return d
}

// numericField reads a scalar as a float, tolerating the {{var}} form (which is
// not decidable at authoring time: ok=false, so the alias rule falls back to
// the documented precedence instead of guessing).
func numericField(n *yaml.Node) (float64, bool) {
	if n == nil || n.Kind != yaml.ScalarNode {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(n.Value), 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// stepFieldNames is the set of names the decoder accepts, straight from the
// Step struct tags (StepSchema) — the same list GET /automation/actions prints
// as `step_schema`, so the lint and the documented schema cannot disagree.
//
// Memoised because Source.Decode calls StrictKeys per step per re-check, and the
// answer cannot change without recompiling this module. The returned map is
// read-only by convention (callers must not write to it).
var stepFieldNames = func() func() map[string]bool {
	var once sync.Once
	var cached map[string]bool
	return func() map[string]bool {
		once.Do(func() {
			names := StepSchema()
			cached = make(map[string]bool, len(names))
			for _, f := range names {
				cached[f.Name] = true
			}
		})
		return cached
	}
}()

// suggestFieldName is the typo repair: the Step field within Levenshtein
// distance 2 of the key, closest first and, on a tie, alphabetically first
// (StepSchema is sorted by name, so the first minimum found IS that one).
func suggestFieldName(key string) (string, bool) {
	best, bestDist := "", 3
	for _, f := range StepSchema() {
		d := levenshtein(key, f.Name)
		if d < bestDist {
			best, bestDist = f.Name, d
		}
	}
	return best, best != ""
}

// scriptFieldNames are the Script struct's own wire names — the keys the
// decoder reads at the document root (K5). Reflection over the yaml tags,
// like StepSchema, so the lint cannot drift from the decoder. Read-only by
// convention (the same memoised-map rule as stepFieldNames).
var scriptFieldNames = func() func() map[string]bool {
	var once sync.Once
	var cached map[string]bool
	return func() map[string]bool {
		once.Do(func() {
			t := reflect.TypeOf(Script{})
			cached = make(map[string]bool, t.NumField())
			for i := 0; i < t.NumField(); i++ {
				name := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
				if name == "" || name == "-" {
					continue
				}
				cached[name] = true
			}
		})
		return cached
	}
}()

// suggestScriptFieldName is suggestFieldName's root-level twin: the same
// Levenshtein rule (distance < 3) over the Script wire names, sorted so the
// first minimum is deterministic.
func suggestScriptFieldName(key string) (string, bool) {
	names := make([]string, 0, len(scriptFieldNames()))
	for n := range scriptFieldNames() {
		names = append(names, n)
	}
	sort.Strings(names)
	best, bestDist := "", 3
	for _, n := range names {
		if d := levenshtein(key, n); d < bestDist {
			best, bestDist = n, d
		}
	}
	return best, best != ""
}

// actionsReadingField lists the actions whose documented fields include this
// name — the "where WOULD this key have worked" half of an ignored_field
// warning. Sorted, so the hint is stable.
func actionsReadingField(name string) []string {
	var out []string
	for _, action := range Actions() {
		spec, ok := ActionSpecFor(action)
		if ok && spec.hasField(name) {
			out = append(out, action)
		}
	}
	sort.Strings(out)
	return out
}

// levenshtein is the standard edit distance (insert/delete/substitute, unit
// cost). Small strings only, so the O(n*m) table is fine; it exists because a
// suggestion is what turns "unknown key" into a fixable message.
func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}

func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}
