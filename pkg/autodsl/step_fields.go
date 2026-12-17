package autodsl

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// step_fields.go is the GUI's ONLY text→node path (plan §8 Phase B's
// step_fields.go row, §7's "Field text validates on every keystroke"). Every
// keystroke in the inspector lands here, and what this file returns decides
// what the operator sees: a wrong answer here is a wrong byte in a script a
// live bot is about to run.
//
// Two rules govern the whole file, both measured rather than invented:
//
//  1. A value is accepted or refused by what the ENGINE does with it, not by
//     what looks tidy. Each rule below cites its engine site (an actions.go /
//     eval.go / engine.go line), because the next reader has to be able to
//     re-check the claim.
//  2. Nothing is silently rewritten. A node is written with the operator's own
//     text, or with the canonical form of a number they wrote — never with a
//     clamped, rounded or coerced value (plan §10 F11: `${cx}` must never
//     become 0, and neither must `12.5` become 12 or 13).
//
// The dynamic syntax is `${name}` — pkg/automation/eval.go:8
// `varRegex = \$\{([a-zA-Z0-9_.]+)\}`. `{{name}}` is NOT engine syntax (plan §0's
// syntax correction); it is nonetheless treated as dynamic, because
// [isDynamicValue] (lint.go:1083) accepts both spellings so a plan-era `{{…}}`
// value is never mistaken for a literal path or a number. This file always calls
// isDynamicValue and never re-derives the test.

// Kind is the editor class the inspector picks for a field: which widget the
// row renders and which parse [ParseFieldValue] applies. It is derived from the
// catalog ([FieldSpec]) plus the wire name, never stored on the FieldSpec, so
// the HTTP body of GET /automation/actions stays exactly as the agent-facing API
// documents it.
type Kind uint8

const (
	// KindText is a plain one-line text editor: a string field, and also every
	// numeric field (the editor is a text box; the NUMERIC check is
	// ParseFieldValue's job, driven by the Step field's Go type).
	KindText Kind = iota
	// KindBool is a checkbox; the node written is !!bool true/false (see
	// ParseFieldValue's bool rule for why "1"/"0" are refused).
	KindBool
	// KindEnum is a select over FieldSpec.Enum (gio-select in the GUI).
	KindEnum
	// KindDuration is a text editor with a Go-duration validator.
	KindDuration
	// KindRegion is a text editor with the region mini-language validator.
	KindRegion
	// KindImageRef is a path editor aimed at the script's templates dir.
	KindImageRef
	// KindPath is a free path editor (output file, file target).
	KindPath
	// KindKeyValue is a two-column editor (a `call` step's args).
	KindKeyValue
	// KindStepList is a nested list: structural, edited through
	// Source.InsertStep/DeleteStep, never through text.
	KindStepList
	// KindWindowSelector is the {title,class} mapping, edited as two text
	// sub-fields named "window.title" and "window.class" — the same names
	// Interpolable() uses (interp.go).
	KindWindowSelector
)

func (k Kind) String() string {
	switch k {
	case KindText:
		return "text"
	case KindBool:
		return "bool"
	case KindEnum:
		return "enum"
	case KindDuration:
		return "duration"
	case KindRegion:
		return "region"
	case KindImageRef:
		return "image-ref"
	case KindPath:
		return "path"
	case KindKeyValue:
		return "key-value"
	case KindStepList:
		return "step-list"
	case KindWindowSelector:
		return "window-selector"
	}
	return "kind(" + strconv.Itoa(int(k)) + ")"
}

// FieldNames is the set of every wire name a Step accepts, from
// [StepSchema] — which reflects the Step struct's json tags, so the set cannot
// claim a name the decoder would drop (the F1 bug class, keys.go).
//
// The returned map is a COPY: a caller that wrote into it would silently change
// what strictKeys believes is a legal key. (The window selector's two
// sub-fields are NOT in this set — `window.title` is not a Step key, and
// strictKeys must keep calling it unknown_key at the step level.)
func FieldNames() map[string]bool {
	names := stepFieldNames() // memoised, read-only (keys.go)
	out := make(map[string]bool, len(names))
	for n := range names {
		out[n] = true
	}
	return out
}

// FieldsForAction returns the merged field list [ActionSpecFor] builds for a
// documented action (declared fields + commonFields, required-first then by
// name) — the list the inspector renders a form from. It returns nil for an
// action the DSL does not document, which is the caller's signal to fall back
// to the raw step fields rather than to invent a form.
func FieldsForAction(action string) []FieldSpec {
	spec, ok := ActionSpecFor(strings.ToLower(strings.TrimSpace(action)))
	if !ok {
		return nil
	}
	return spec.Fields
}

// ActionReadsField answers the F30 question the inspector needs before it
// renders a key it found in the YAML but not in the form: does THIS action
// read this wire name? It is the same membership test strictKeys uses for
// ignored_field (keys.go:140 spec.hasField), so the GUI and the lint can never
// disagree about whether a key does something.
//
// "action" itself is answered true for a documented action: it is not in any
// field list (it IS the action), and keys.go:131-134 special-cases it the same
// way. An unknown action reads nothing.
func ActionReadsField(action, wire string) bool {
	spec, ok := ActionSpecFor(strings.ToLower(strings.TrimSpace(action)))
	if !ok {
		return false
	}
	if wire == "action" {
		return true
	}
	return spec.hasField(wire)
}

// windowSubFields are the two members of the `window` selector. They are not
// Step wire names, but the inspector edits them as rows and Interpolable()
// names them exactly this way (interp.go's "window.title"/"window.class"), so
// FieldKind/ParseFieldValue accept them and nothing else does.
var windowSubFields = map[string]bool{"window.title": true, "window.class": true}

// coordWires are the interface{} coordinates: a number OR a `${…}` string
// (types.go Step.X is interface{}, eval.go:187-198 substitutes a string, and
// eval.go:203 getIntField reads either).
var coordWires = map[string]bool{"x": true, "y": true, "x2": true, "y2": true}

// durationWires are the fields whose value time.ParseDuration reads. The
// ENGINE's tolerance differs per site (see DurationParseIsStrict), but the
// editor class is the same everywhere.
var durationWires = map[string]bool{
	"duration": true, "timeout": true, "wait_timeout": true, "click_gap": true, "delay": true,
}

// FieldKind classifies one catalog field for the inspector.
//
// The order of the rules IS the answer to "which wins when two apply": an Enum
// beats everything (an enum is a closed set whatever the type says), then the
// structural wire names, then the path-ish ones, then the Go type of the Step
// field. `target` and `output` are aliases whose meaning depends on the action
// (`file`'s target is a path, `goto`'s is a label; `run`'s output is a VARIABLE
// NAME, not a path — actions.go:689-690 writes ctx.Variables[step.Output]), so
// this function classifies them from the FieldSpec's own description and
// [FieldKindForAction] refines the answer when the action is known.
func FieldKind(wire string, spec FieldSpec) Kind {
	if len(spec.Enum) > 0 {
		return KindEnum
	}
	if windowSubFields[wire] {
		return KindText
	}
	switch wire {
	case "steps", "else":
		return KindStepList
	case "window":
		return KindWindowSelector
	case "args":
		return KindKeyValue
	case "region":
		return KindRegion
	case "image":
		return KindImageRef
	case "output":
		// Base answer: a file path (screenshot/ocr/if_found write one). `run`
		// names a variable here — FieldKindForAction says so.
		return KindPath
	case "target":
		return targetKind(spec)
	case "duration", "timeout", "wait_timeout", "click_gap", "delay":
		return KindDuration
	}
	if k, ok := stepFieldBaseKind(wire); ok {
		if k == reflect.Bool {
			return KindBool
		}
		return KindText
	}
	// Not a Step field (a synthetic spec): trust the declared type.
	switch normaliseType(spec.Type) {
	case "bool":
		return KindBool
	case "array":
		return KindStepList
	case "object":
		return KindKeyValue
	}
	return KindText
}

// stepFieldBaseKind is lint.go's stepFieldKind with pointers unwrapped, which is
// what the EDITOR wants: `enabled` arrives in plan step 11 as *bool
// (jsonTypeOf already unwraps for the schema's "bool" type, §5-D4), and a
// pointer to a bool is a checkbox, not a text box. lint.go keeps its own
// version: the lint rules ask "is this field literally a bool?" and must keep
// asking that.
func stepFieldBaseKind(wire string) (reflect.Kind, bool) {
	t := reflect.TypeOf(Step{})
	for i := 0; i < t.NumField(); i++ {
		if strings.Split(t.Field(i).Tag.Get("json"), ",")[0] != wire {
			continue
		}
		ft := t.Field(i).Type
		for ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		return ft.Kind(), true
	}
	return reflect.Invalid, false
}

// targetKind classifies the `target` alias from its own documentation, because
// the six actions that carry it mean six different things:
//
//	file        "File path."                                    → KindPath
//	if_found    "Alias of image/text: …"                        → KindImageRef
//	wait_until  "Alias for image/text, depending on wait_for."  → KindImageRef
//	ocr         "Alias for text."                               → KindText
//	call        "Function name."                                → KindText
//	goto        "Label to jump to."                             → KindText
//
// A KindImageRef editor still accepts free typing: for `if_found`/`wait_until`
// the same field names a TEXT needle when `find`/`wait_for` says text
// (engine.go:242 lowercases findType; actions.go:1431 vs :1461 read target as
// the image path or as the OCR needle). The picker is an aid, never a filter.
func targetKind(spec FieldSpec) Kind {
	d := strings.ToLower(spec.Description)
	switch {
	case strings.Contains(d, "path"):
		return KindPath
	case strings.Contains(d, "image"):
		return KindImageRef
	default:
		return KindText
	}
}

// fieldKindRefinement resolves the alias fields whose meaning is fixed by the
// ACTION rather than by the field: `run`'s output is a variable name
// (actions.go:689-690), `ocr`'s and `if_found`'s are a template path
// (actions.go:1101-1108, engine.go's runTextMatch dump).
var fieldKindRefinement = map[string]map[string]Kind{
	"run":        {"output": KindText},
	"ocr":        {"output": KindImageRef},
	"if_found":   {"output": KindImageRef},
	"screenshot": {"output": KindPath},
}

// FieldKindForAction is [FieldKind] with the action known. Step 19's inspector
// has the action on hand for every row it renders and should call this one.
func FieldKindForAction(action, wire string, spec FieldSpec) Kind {
	if m, ok := fieldKindRefinement[strings.ToLower(strings.TrimSpace(action))]; ok {
		if k, ok := m[wire]; ok {
			return k
		}
	}
	return FieldKind(wire, spec)
}

// DurationParseIsStrict reports whether the engine RETURNS the duration parse
// error for this (action, wire) pair, i.e. whether a bad value fails the step,
// versus swallowing it and keeping the default. It is the same table the lint
// uses (lint.go's strictDurationSites) and the answer is per-SITE, not
// per-field: `wait.duration` fails the step (actions.go:618-621), `drag.duration`
// is ignored (actions.go:500-503, `if d, err := …; err == nil`).
//
// ParseFieldValue cannot use it — its signature has no action — so it reports
// every unparseable duration as an error. The GUI may use this to soften the
// message to "the engine will ignore this value" where the site is lenient.
func DurationParseIsStrict(action, wire string) bool {
	_, ok := strictDurationSites[strings.ToLower(strings.TrimSpace(action))+"."+wire]
	return ok
}

// normaliseType folds the catalog's type spellings ("int"/"integer",
// "bool"/"boolean") onto one name, so a rule never depends on which of the two
// a docEntry happened to use.
func normaliseType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "int", "integer":
		return "integer"
	case "bool", "boolean":
		return "bool"
	case "float", "number", "double":
		return "float"
	case "string", "text":
		return "string"
	case "array", "list":
		return "array"
	case "object", "map", "mapping":
		return "object"
	default:
		return strings.ToLower(strings.TrimSpace(t))
	}
}

// scalarNode builds the node the caller hands to Source.SetField. Style is left
// at 0 (automatic): yaml.v3 quotes a !!str scalar when its plain form would
// resolve to another type — measured: Value "100" emits `key: "100"`, Value
// "hello " emits `key: 'hello '`, Value "${w}" emits `key: ${w}` — so the file
// stays readable and still round-trips to the value we meant.
func scalarNode(tag, value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}

// textNode is scalarNode for free text: a value carrying a newline (a `comment`
// typed into the editor's wrapping box) asks for the literal-block style so the
// file keeps the line breaks readable. yaml.v3 falls back to quoting on its own
// when the content cannot be represented as a block (a CR, a line-final space —
// measured), so this never corrupts a value; it only picks a style.
func textNode(value string) *yaml.Node {
	n := scalarNode("!!str", value)
	if strings.Contains(value, "\n") {
		n.Style = yaml.LiteralStyle
	}
	return n
}

// fieldDiag is a diagnostic about one field of a step this function has never
// seen. Ref/Line/Column stay zero and ListIndex is -1 ("attached to no step
// list", diag.go): the caller knows the Ref and fills them in before showing
// the finding in the Problems dock.
func fieldDiag(sev Severity, code, wire, msg, hint string) Diagnostic {
	return Diagnostic{
		Severity:  sev,
		Code:      code,
		ListIndex: -1,
		Path:      wire,
		Field:     wire,
		Message:   msg,
		Hint:      hint,
	}
}

// ParseFieldValue turns one editor buffer into the node to write, and says
// what is wrong with it.
//
// Contract (plan §7's commit-on-Enter rule, §8's step_fields row):
//
//   - empty or all-whitespace text ⇒ (nil, nil): the CALLER clears the key
//     (Source.ClearField). Writing `x: ""` is not what an emptied editor means.
//   - a non-empty result is refused by returning Diagnostics with at least one
//     Error and a nil node. The caller writes only when Errors() is empty, so
//     the diagnostics never "abort" — they are the whole answer.
//   - a `${…}` value is legal iff the ENGINE substitutes it: the field must be
//     in [Interpolable] (eval.go:165-199 InterpolateStep is the authority) and
//     it must be able to HOLD a string, i.e. its Step field is a string or an
//     interface{} (types.go). `scale_ref: "${w}"` fails both readings — the
//     field is an int and is not substituted — so it is `uninterpolable`
//     (Error): decoding the document yaml.Node would produce fails outright —
//     measured, yaml.v3 says `cannot unmarshal !!str into int` — which is plan
//     §10 F16's exact case. A string field the engine hands to its handler
//     verbatim (`button: "${b}"`) is refused for the same reason the lint
//     refuses it (lint.go's interpolationScan, lint.go:406-425).
//   - `value` and `args` are exempt from that test (lint.go's
//     dynamicScanExcluded, lint.go:404): a `var` step's value goes through
//     evaluateValue, which calls Interpolate itself (eval.go:45-50), so it is
//     dynamic by design.
//
// The Diagnostics carry no Ref/Line (see fieldDiag): this function has never
// seen the step.
func ParseFieldValue(wire string, spec FieldSpec, raw string) (*yaml.Node, Diagnostics) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	v := strings.TrimSpace(raw)

	// Structural fields are never text. A scalar node written into `steps` would
	// not decode (Step.Steps is []Step, types.go:50) and into `args` would not
	// either (map[string]interface{}, types.go:68), so the honest answer is a
	// refusal that names the API to use instead.
	switch wire {
	case "steps", "else":
		return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
			fmt.Sprintf("%s is a nested step list, not a value", wire),
			"edit the body with Source.InsertStep/DeleteStep/ReorderStep, not through the field editor")}
	case "window":
		return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
			"window is a {title,class} mapping, not a value",
			`edit "window.title" and "window.class" instead — both accept ${…}`)}
	case "args":
		return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
			"args is a mapping of argument names to values, not a value",
			"one argument at a time is a key/value editor, not this text path (Step.Args is map[string]interface{})")}
	}
	if !stepFieldNames()[wire] && !windowSubFields[wire] {
		return nil, Diagnostics{fieldDiag(SeverityError, CodeUnknownKey, wire,
			fmt.Sprintf("no Step field is named %q", wire),
			"a key the decoder drops; fix the NAME of the row (FieldNames lists what exists) — that is unknown_key, plan F1")}
	}

	kind := FieldKind(wire, spec)
	// The guard above admitted only a Step wire name or a window sub-field, so
	// stepFieldKind finds a Go type for everything left (both read the same json
	// tags — StepSchema and stepFieldKind cannot disagree about a name).
	goKind, ok := stepFieldBaseKind(wire)
	if !ok {
		goKind = reflect.String // window.title / window.class: WindowTarget's members
	}
	// stringLike = the Go field can HOLD the text: a string, or an interface{}
	// (the coordinates, var.value).
	stringLike := goKind == reflect.String || goKind == reflect.Interface

	if isDynamicValue(v) {
		switch {
		case !stringLike:
			return nil, Diagnostics{fieldDiag(SeverityError, CodeUninterpolable, wire,
				fmt.Sprintf("%s: %q carries a placeholder, but the field is not a string in the engine (it is %s)", wire, v, goKind),
				fmt.Sprintf("yaml cannot unmarshal a placeholder string into it, and InterpolateStep never substitutes %s (eval.go:165-199); the saved document would not even decode", wire))}
		case !interpolableWire(wire) && !dynamicScanExcluded[wire]:
			return nil, Diagnostics{fieldDiag(SeverityError, CodeUninterpolable, wire,
				fmt.Sprintf("%s: %q carries a placeholder, but the engine never substitutes %s", wire, v, wire),
				"InterpolateStep substitutes only the fields Interpolable() lists, so this reaches the handler verbatim (the same rule lint.go's interpolationScan applies)")}
		}
		// Legal, and the kind-specific check below is impossible: the value the
		// engine parses is the one after substitution, which no authoring-time
		// pass can know (eval.go:19-21 leaves an unknown name verbatim). Say so
		// the way the lint does (§10 F17) instead of pretending to check it.
		var diags Diagnostics
		if valueCheckApplies(wire, kind) {
			diags = append(diags, fieldDiag(SeverityInfo, CodeUnresolvedTemplate, wire,
				fmt.Sprintf("%s is built at run time from ${…}, so the %s check could not be made here", wire, lintRuleName(wire, kind)),
				"check the variable that supplies it — the engine substitutes the value just before the step runs"))
		}
		// A placeholder is TEXT whatever the field claims: the interpolable
		// fields are all string-typed or interface{} (interp.go), so !!str is
		// the node that keeps the bytes (an !!int node holding "${w}" is a
		// decode error, not a number).
		return textNode(v), diags
	}

	switch kind {
	case KindEnum:
		for _, e := range spec.Enum {
			if strings.EqualFold(v, e) {
				// The CANONICAL spelling is the enum entry itself, which is
				// lowercase everywhere in the catalog, because every engine
				// site lowercases before comparing: runScroll's direction
				// (actions.go:1187), runWaitUntil's wait_for (actions.go:1336),
				// the three `mode` readers (actions.go:725, :758, :817 and
				// engine.go:480), if_found's find/type (engine.go:242) and
				// `then` (actions.go:973, :1033, :1139). validateStep's enum
				// check is EqualFold too (validate.go:193). So writing "CLICK"
				// would RUN, and writing "click" is the spelling the file
				// should carry — no engine site distinguishes the two.
				return scalarNode("!!str", e), nil
			}
		}
		return nil, Diagnostics{fieldDiag(SeverityError, CodeBadEnum, wire,
			fmt.Sprintf("%s: %q is not one of %s", wire, v, strings.Join(spec.Enum, ", ")),
			"validateStep refuses the value at run-request time, so the step would never run")}

	case KindDuration:
		// The engine's own parse, with the engine's own argument: "100" is
		// refused (missing unit), "-50ms" and "1h30m" are accepted, exactly as
		// at actions.go:618. Empty text is handled above and returns (nil,nil),
		// which is how the editor reaches the engine's "empty ⇒ default"
		// behaviour (runWait substitutes "1s" at actions.go:615-617).
		if _, err := time.ParseDuration(v); err != nil {
			return nil, Diagnostics{fieldDiag(SeverityError, CodeBadDuration, wire,
				fmt.Sprintf("%s %q is not a duration: %v", wire, v, err),
				"a Go duration needs a unit (500ms, 2s, 1m30s); where the engine returns the parse error the step fails at once, where it swallows the error your value is ignored and the default runs (see DurationParseIsStrict)")}
		}
		return scalarNode("!!str", v), nil

	case KindRegion:
		// Syntax and a positive extent only — the two things the engine refuses
		// without a capture (plan §10 F18). Intersection and clamping need the
		// frame and are NOT checkable here; the lint says the same thing with
		// the same hint (lint.go's lintRegion).
		reg, err := ParseRegionSyntax(v)
		if err != nil {
			return nil, Diagnostics{fieldDiag(SeverityError, CodeBadRegion, wire,
				fmt.Sprintf("region %q is not a region: %v", v, err),
				"FULL/SCREEN/TL/TR/BL/BR/HL/HR/HT/HB or x,y,w,h; the engine refuses it on the first poll, so the step fails at once instead of costing the timeout — whether the box INTERSECTS the capture is not checkable here (plan F18)")}
		}
		if !reg.Shorthand && (reg.W <= 0 || reg.H <= 0) {
			return nil, Diagnostics{fieldDiag(SeverityError, CodeBadRegion, wire,
				fmt.Sprintf("region %q has a non-positive extent %dx%d", v, reg.W, reg.H),
				"finder.go's ParseRegion refuses a zero/negative width or height before the search starts; intersection with the capture is NOT checked here — that needs the frame (plan F18)")}
		}
		// The operator's own spelling is kept (ParseRegionSyntax uppercases for
		// its own compare, so "tl" and "TL" both run — region.go).
		return scalarNode("!!str", v), nil

	case KindImageRef, KindPath:
		// Shape only. Whether the template EXISTS is Lint's missing_image, which
		// has the script directory and the containment rule (plan F19); this
		// path has neither, and a filesystem probe per keystroke is the wrong
		// tool anyway.
		if strings.ContainsAny(v, "\n\r") {
			return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
				fmt.Sprintf("%s: a path cannot contain a line break", wire),
				"one path per field; a template lives under the script directory (templates/…)")}
		}
		return scalarNode("!!str", v), nil

	case KindBool:
		// yaml.v3 resolves more spellings than it decodes cleanly: `forever: yes`
		// IS a bool (measured: yes/no/on/off/y/True/TRUE all decode) but
		// `forever: 1` is NOT — "cannot unmarshal !!int `1` into bool". Since the
		// engine decodes these fields into a Go bool (types.go:49 Forever, and
		// Relative/Inline/NoActivate beside it), the node written is always
		// !!bool with the canonical "true"/"false", and anything that is not
		// that word is refused rather than guessed at.
		switch strings.ToLower(v) {
		case "true":
			return scalarNode("!!bool", "true"), nil
		case "false":
			return scalarNode("!!bool", "false"), nil
		}
		return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
			fmt.Sprintf("%s: %q is not a boolean", wire, v),
			`write true or false (the field decodes into a Go bool; "1" and "0" do NOT: yaml resolves them as !!int)`)}

	case KindStepList, KindWindowSelector, KindKeyValue:
		// Unreachable: the wire switch at the top already refused steps/else/
		// window/args. Refusing again keeps the switch exhaustive.
		return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
			fmt.Sprintf("%s is not a text field (kind %s)", wire, kind),
			"this field has a dedicated editor")}
	}

	// KindText: the numeric rules live here, driven by the Go type of the Step
	// field (the decoder's own constraint), not by spec.Type's spelling.
	if coordWires[wire] {
		return parseCoord(wire, v)
	}
	switch goKind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return parseInto(wire, v, kindBits(goKind), goKind.String())
	case reflect.Float32, reflect.Float64:
		return parseFloatInto(wire, v, kindBits(goKind))
	}
	if wire == "value" {
		return parseVarValue(wire, v)
	}
	// A real string field (and `name`, `label`, `when`, `color`, `command`, …):
	// keep EVERY byte the operator typed — a `type` step's trailing space is
	// payload, and trimming it here would be the silent rewrite rule 2 forbids.
	// (An all-whitespace buffer is the cleared-editor case, handled above.)
	return textNode(raw), nil
}

// valueCheckApplies reports whether a `${…}` value replaced a check this
// function would otherwise have made — the signal for the F17 Info. Coordinates
// count (the lint's lintCoords notes them too, lint.go:818); a plain text field
// does not, because there is no check to lose.
func valueCheckApplies(wire string, k Kind) bool {
	switch k {
	case KindDuration, KindRegion, KindImageRef, KindPath:
		return true
	}
	return coordWires[wire]
}

// lintRuleName names the skipped check in the Info, in the lint's own words
// (lint.go's ruleName). Kept as a local switch so the two files can be read
// side by side; if the lint renames a rule, this one follows.
func lintRuleName(wire string, k Kind) string {
	switch k {
	case KindDuration:
		return "duration"
	case KindRegion:
		return "region"
	case KindImageRef, KindPath:
		return "template-path"
	}
	if coordWires[wire] {
		return "coordinate"
	}
	return "value"
}

// kindBits is the width ParseFieldValue must parse for: the same limit the
// decoder applies (yaml.v3 reports an out-of-range literal as a type error), so
// `count: 99999999999999999999` is refused here rather than written and
// dropped at decode. `int`/`uint` take the platform width, strconv.IntSize.
func kindBits(k reflect.Kind) int {
	switch k {
	case reflect.Int8, reflect.Uint8:
		return 8
	case reflect.Int16, reflect.Uint16:
		return 16
	case reflect.Int32, reflect.Uint32, reflect.Float32:
		return 32
	case reflect.Int, reflect.Uint:
		return strconv.IntSize
	default:
		return 64
	}
}

// parseCoord writes a coordinate. An integer gets an !!int node; a fractional or
// exponential number keeps its TEXT in a !!str node, because that is the one
// form the engine reads identically without this file deciding to round:
// getIntField truncates a float64 (eval.go:210-212) and truncates the string
// form the same way after Sscan (eval.go:213-219). `${…}` never reaches here as
// 0 (plan §10 F11): the dynamic branch above wrote it as a string node.
func parseCoord(wire, v string) (*yaml.Node, Diagnostics) {
	if n, err := strconv.Atoi(v); err == nil {
		return scalarNode("!!int", strconv.Itoa(n)), nil
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
		return scalarNode("!!str", v), nil
	}
	return nil, Diagnostics{fieldDiag(SeverityError, CodeBadCoord, wire,
		fmt.Sprintf("%s: %q is neither a number nor a ${…} string", wire, v),
		"getIntField (eval.go:203) falls back to the PREVIOUS match, so the step clicks something else than it says; an integer, a decimal, or ${name} are all legal")}
}

// parseInto writes an !!int node for a field whose Go type is an integer. The
// node carries strconv's canonical text, so `007` becomes `7` — the same number
// the decoder would have produced from either spelling, and the reason the
// value is not "rounded" is that it never was a different value.
func parseInto(wire, v string, bits int, goTypeName string) (*yaml.Node, Diagnostics) {
	if bits < 8 {
		bits = 64
	}
	n, err := strconv.ParseInt(v, 10, bits)
	if err == nil {
		return scalarNode("!!int", strconv.FormatInt(n, 10)), nil
	}
	return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
		fmt.Sprintf("%s: %q is not a whole number (this field is a %s)", wire, v, goTypeName),
		"the document would not decode — yaml reports `cannot unmarshal !!str into int` — so the step would never run; a ${…} value is not accepted here either (eval.go never substitutes this field)")}
}

// parseFloatInto writes an !!float node for a float field (confidence,
// similarity). FormatFloat(-1) is the shortest round-tripping form, so the value
// is preserved exactly and only its spelling is normalised ("0.90" → "0.9").
func parseFloatInto(wire, v string, bits int) (*yaml.Node, Diagnostics) {
	f, err := strconv.ParseFloat(v, bits)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return nil, Diagnostics{fieldDiag(SeverityError, CodeTypeError, wire,
			fmt.Sprintf("%s: %q is not a number", wire, v),
			"the document would not decode — yaml reports `cannot unmarshal !!str into float64`; and ${…} is not substituted into this field (Interpolable())")}
	}
	return scalarNode("!!float", strconv.FormatFloat(f, 'g', -1, bits)), nil
}

// parseVarValue writes a `var` step's value (Step.Value is interface{},
// types.go:67). The engine coerces it at run time anyway: evaluateValue
// (eval.go:45-93) interpolates, trims, tries +,-,*,/ and finally fmt.Sscan into
// a float64 (eval.go:83-85), then maps the words true/false to bool
// (eval.go:86-91). So the node's TYPE changes nothing about what the run sees —
// which means the node's JOB here is to keep the file honest:
//
//   - "682"   → !!int   (what a hand-written script says, and the same value)
//   - "0.5"   → !!float
//   - "true"  → !!bool  (evaluateValue returns a bool for that word either way)
//   - "007", "1e3", "+7", "0755", "abc" → !!str with the operator's text
//
// The last line is the point: a numeric-looking string whose canonical YAML
// form is NOT the text typed keeps its text. `value: "007"` still runs as 7
// (evaluateValue's Sscan), but the file no longer claims the run kept the
// leading zero silently — and the editor did not rewrite what was typed.
func parseVarValue(wire, v string) (*yaml.Node, Diagnostics) {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && strconv.FormatInt(n, 10) == v {
		return scalarNode("!!int", v), nil
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) &&
		strconv.FormatFloat(f, 'g', -1, 64) == v {
		return scalarNode("!!float", v), nil
	}
	switch strings.ToLower(v) {
	case "true", "false":
		return scalarNode("!!bool", strings.ToLower(v)), nil
	}
	return scalarNode("!!str", v), nil
}
