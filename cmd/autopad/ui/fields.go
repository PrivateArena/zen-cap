package ui

import (
	"fmt"
	"strings"

	"autodsl"
)

// fields.go is plan step 19's render model: the ordered list of rows the
// inspector paints for one step, derived from the catalog table the engine
// already owns (plan §5-D6). Nothing here reads the document; fieldRows takes
// the action spec and the step's PRESENT keys and answers "what rows, in what
// order, writing which wire". That split is what makes the F1 promise
// testable: a key the operator can only see in the YAML must be a row here.

// formRow is one inspector row.
//
// Wire is the key a commit WRITES (dotted for the kernel's nested wires:
// "window.title", "args.count"). ParseWire is the key the text is VALIDATED
// against, which differs in exactly one case — an `args.<key>` value is not a
// Step field name, so the kernel's own gate would answer `unknown_key`; the
// wire whose decode constraint an argument value shares is `value`
// (Step.Value is interface{}, Step.Args is map[string]interface{}, and both
// reach the engine through evaluateValue). Everything else parses as itself.
type formRow struct {
	Wire      string
	ParseWire string
	Label     string
	Spec      autodsl.FieldSpec
	Kind      autodsl.Kind
	// Note is a renderer-side sentence appended under the field's own
	// Description ("edited as the two lines below"); the catalog stays untouched.
	Note    string
	Present bool   // the step sets this key (so empty text means "clear it")
	Merged  bool   // the value arrives through a `<<` merge: read-only here
	Ignored bool   // a real Step field this action never reads (ignored_field)
	Unknown bool   // no action documents this key at all (unknown_key, plan F1)
	Parent  string // set on the sub-rows of "window" / "args"
	NoEdit  bool   // header, step-list and structural-parent rows: no widget
	Section string // the inspector group this row renders under (sectionOf)
}

// The inspector's fixed section order (the redesign): a step's fields are
// read top-to-bottom as identity → what it does → where it points → how it
// fails → the dials. A wire lands in exactly one section; everything the
// action documents that is not claimed by a named section is Step.
const (
	secIdentity = "Identity"
	secStep     = "Step"
	secTarget   = "Target"
	secControl  = "Control"
	secAdvanced = "Advanced"
	secKeys     = "Keys"
)

// sectionOrder is the render order; sectionOf never returns anything else.
var sectionOrder = []string{secIdentity, secStep, secTarget, secControl, secAdvanced, secKeys}

// sectionOf is the one mapping from a wire name to its section. The lists
// are explicit (not prefix magic) so a new catalog field is a decision, not
// an accident of alphabetical neighbourhood.
func sectionOf(wire string, unknown bool) string {
	switch wire {
	case "action", "label", "when", "enabled":
		return secIdentity
	case "on_error", "on_error_fn", "retry_count", "retry_delay", "retry_delay_ms", "retries":
		return secControl
	case "timeout_ms", "timeout", "match_threshold", "scale_ref", "auto_scale", "region", "target", "host", "port", "display":
		return secAdvanced
	}
	if unknown {
		return secKeys
	}
	if strings.HasPrefix(wire, "where.") {
		return secAdvanced
	}
	if strings.HasPrefix(wire, "target.") || strings.HasPrefix(wire, "window.") {
		return secTarget
	}
	return secStep
}

// paintedKinds names, for every Kind this renderer can actually paint, the
// widget it paints. TestKindForEveryField walks the WHOLE catalog and fails if
// a documented field maps to a Kind missing from this table — the day
// autodsl grows a Kind the form cannot show, the operator would silently lose
// a field, which is the F1 bug class wearing a new hat.
var paintedKinds = map[autodsl.Kind]string{
	autodsl.KindText:           "editor",
	autodsl.KindBool:           "checkbox",
	autodsl.KindEnum:           "select",
	autodsl.KindDuration:       "editor + verdict",
	autodsl.KindRegion:         "editor + verdict",
	autodsl.KindImageRef:       "editor + template chip",
	autodsl.KindPath:           "editor",
	autodsl.KindKeyValue:       "one editor per key + add row",
	autodsl.KindStepList:       "sentence (edited in the sequence pane)",
	autodsl.KindWindowSelector: "two sub-editors",
}

// kindFor is the inspector's one Kind question. It is a thin wrapper over
// autodsl.FieldKindForAction on purpose (plan §5-D6: the form comes from the
// engine's tables, not from a UI-side guess): a zero-value spec is filled with
// the wire name so a key the catalog does not document still classifies
// through the Step field's Go type.
func kindFor(action, wire string, spec autodsl.FieldSpec) autodsl.Kind {
	if spec.Name == "" {
		spec.Name = wire
	}
	return autodsl.FieldKindForAction(action, wire, spec)
}

// fieldRows is the ordered render list:
//
//  1. the action header (name + category + summary) — read-only, it is not a
//     field the operator types;
//  2. every field the catalog documents for the action, IN CATALOG ORDER,
//     whether or not the step sets it: a documented-but-absent field is how
//     the operator discovers `scale_ref` exists without reading the .md, and
//     its Default is the placeholder and its Description the subtitle;
//  3. the step's present-but-undocumented keys, flagged so they are VISIBLE
//     and EDITABLE and never silently dropped (plan F1, F30).
//
// `keys` is the step's whole present key set in document order, flat keys and
// dotted ones together (the caller concatenates Document.Keys with
// Document.KeysNested for "window" and "args"). Structural fields expand into
// their own sub-rows: `window` into the two dotted wires the kernel writes,
// `args` into one row per present argument.
func fieldRows(spec autodsl.ActionSpec, keys []autodsl.Key) []formRow {
	byName := make(map[string]autodsl.Key, len(keys))
	for _, k := range keys {
		byName[k.Name] = k
	}

	rows := []formRow{{
		Wire:    "action",
		Label:   actionLabel(spec),
		Kind:    autodsl.KindText,
		Present: true,
		NoEdit:  true,
	}}

	documented := map[string]bool{"action": true}
	for _, f := range spec.Fields {
		documented[f.Name] = true
	}

	for _, f := range spec.Fields {
		kind := kindFor(spec.Action, f.Name, f)
		row := formRow{
			Wire:      f.Name,
			ParseWire: f.Name,
			Label:     f.Name,
			Spec:      f,
			Kind:      kind,
			Present:   byName[f.Name].Name != "",
			Merged:    byName[f.Name].Merged,
		}
		if k, ok := byName[f.Name]; ok {
			row.Ignored = k.Ignored
		}
		switch kind {
		case autodsl.KindStepList:
			// Not an editor: the body is structural and the sequence pane owns
			// it (Source.InsertStep/DeleteStep). The row says so and how many
			// steps are there; the count is read at draw time from FieldNode.
			row.NoEdit = true
			rows = append(rows, row)
		case autodsl.KindWindowSelector:
			// The parent is a heading; the two dotted wires are what the
			// kernel's SetField accepts. Both always render: an absent
			// selector is a state the operator must be able to leave.
			row.NoEdit = true
			row.Note = "edited as the two lines below"
			rows = append(rows, row)
			for _, sub := range windowSubRows {
				sub.Present = byName[sub.Wire].Name != ""
				sub.Merged = byName[sub.Wire].Merged
				rows = append(rows, sub)
				documented[sub.Wire] = true
			}
		case autodsl.KindKeyValue:
			row.NoEdit = true
			row.Note = "one line per argument; empty text deletes the key"
			rows = append(rows, row)
			for _, k := range keys {
				if !strings.HasPrefix(k.Name, f.Name+".") {
					continue
				}
				rows = append(rows, argRow(f.Name, k))
				documented[k.Name] = true
			}
		default:
			rows = append(rows, row)
		}
	}

	// Present but undocumented for this action: visible, editable, flagged.
	// Document order is kept, because the operator reads the file top to
	// bottom and a re-ordered ghost is a second bug to explain.
	for _, k := range keys {
		if documented[k.Name] {
			continue
		}
		r := unknownRow(spec.Action, k)
		if r.Kind == autodsl.KindWindowSelector && !r.Unknown {
			// A real step-level window selector on an action whose catalog
			// entry does not list it (click obeys it, the entry does not
			// document it): it still expands into the two dotted wires the
			// kernel writes — the same shape as the documented case.
			r.NoEdit = true
			r.Note = "edited as the two lines below"
			rows = append(rows, r)
			for _, sub := range windowSubRows {
				sub.Present = byName[sub.Wire].Name != ""
				sub.Merged = byName[sub.Wire].Merged
				rows = append(rows, sub)
				documented[sub.Wire] = true
			}
			documented[k.Name] = true
			continue
		}
		rows = append(rows, r)
		documented[k.Name] = true
	}
	// One pass at the end: the section is a property of the WIRE (sectionOf
	// is the only mapping), so catalog-order building above never had to
	// know about it and the render side can regroup without moving rows.
	for i := range rows {
		rows[i].Section = sectionOf(rows[i].Wire, rows[i].Unknown)
	}
	return rows
}

// actionLabel is the header line's text. An action the catalog does not know
// (a typo the lint already calls unknown_action) still gets a row: the form
// must describe the step it is showing, not disappear.
func actionLabel(spec autodsl.ActionSpec) string {
	name := spec.Action
	if name == "" {
		name = "(no action)"
	}
	if spec.Summary == "" {
		return name
	}
	return name + " · " + spec.Summary
}

// windowSubRows are the two members of the {title,class} selector. Their
// Descriptions are the catalog's own words for the parent field plus the
// interpolation fact the operator needs (Interpolable() names these two
// wires, so `${title}` is legal here — interp.go).
var windowSubRows = []formRow{
	{
		Wire:      "window.title",
		ParseWire: "window.title",
		Label:     "title",
		Parent:    "window",
		Kind:      autodsl.KindText,
		Spec: autodsl.FieldSpec{
			Name:        "window.title",
			Type:        "string",
			Description: "Window title substring to match. A ${…} placeholder is substituted here.",
		},
	},
	{
		Wire:      "window.class",
		ParseWire: "window.class",
		Label:     "class",
		Parent:    "window",
		Kind:      autodsl.KindText,
		Spec: autodsl.FieldSpec{
			Name:        "window.class",
			Type:        "string",
			Description: "WM_CLASS to match. A ${…} placeholder is substituted here.",
		},
	},
}

// argRow is one present key of a `args` mapping. The commit writes the dotted
// wire (the kernel creates/removes the child inside `args`); the validation
// runs the `value` gate, the kernel's rule for a free-form interface{} value.
func argRow(parent string, k autodsl.Key) formRow {
	return formRow{
		Wire:      k.Name,
		ParseWire: "value",
		Label:     strings.TrimPrefix(k.Name, parent+"."),
		Kind:      autodsl.KindText,
		Present:   true,
		Merged:    k.Merged,
		Parent:    parent,
		Spec: autodsl.FieldSpec{
			Name:        k.Name,
			Type:        "any",
			Description: "Argument passed to the called function; the run reads it like a `var` value.",
		},
	}
}

// unknownRow is the F1 row: a key the step carries that no documentation
// entry for this action mentions. Known-but-ignored (a real Step wire the
// action never reads) and wholly-unknown (the decoder drops it) get different
// words because the fix differs: one is a wasted line, the other is a typo.
func unknownRow(action string, k autodsl.Key) formRow {
	r := formRow{
		Wire:      k.Name,
		ParseWire: k.Name,
		Label:     k.Name,
		Present:   true,
		Merged:    k.Merged,
		Ignored:   k.Ignored,
		Unknown:   !k.Known,
		Kind:      kindFor(action, k.Name, autodsl.FieldSpec{Name: k.Name}),
	}
	if !k.Known {
		// The name is not a Step wire, so the kernel's gate would refuse the
		// NAME before saying anything about the value. `value` is the wire
		// whose decode constraint a dropped key shares: interface{}, i.e. the
		// operator's bytes kept as typed. Fixing the key means renaming it in
		// the file; editing its value must still be possible from here.
		r.ParseWire = "value"
		r.Kind = autodsl.KindText
	}
	switch {
	case !k.Known:
		r.Spec = autodsl.FieldSpec{
			Name: k.Name, Type: "unknown",
			Description: fmt.Sprintf("no action documents %q and the decoder drops it — fix the NAME (the Problems dock names the spelling the language has)", k.Name),
		}
	case k.Ignored:
		r.Spec = autodsl.FieldSpec{
			Name: k.Name, Type: "ignored",
			Description: fmt.Sprintf("%s never reads this field: the engine runs without it", action),
		}
	}
	return r
}
