package autodsl

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// step_fields_test.go covers the GUI's only text→node path (plan step 9b) and
// the two catalog faces the inspector builds its form from (steps 9b/10).
//
// Every expectation here is the ENGINE's behaviour, not a preference: the
// comment on each rule in step_fields.go names the site, and the decode check
// in TestParseFieldValuePerKind re-proves the claim for the node actually
// returned — a node that yaml.v3 cannot decode into the Step field is a bug in
// this file, whatever the test's own table says.

func specFor(t *testing.T, action, wire string) FieldSpec {
	t.Helper()
	for _, f := range FieldsForAction(action) {
		if f.Name == wire {
			return f
		}
	}
	t.Fatalf("action %q documents no field %q (FieldsForAction lists %v)", action, wire, fieldNamesOf(FieldsForAction(action)))
	return FieldSpec{}
}

func fieldNamesOf(fields []FieldSpec) []string {
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		out = append(out, f.Name)
	}
	return out
}

// TestEveryFieldHasADescription is plan §8's fields.go Done-when enforced where
// it can actually be tested: the inspector renders FieldSpec.Description as the
// operator's inline documentation and FieldSpec.Type as the row's type hint, so
// an empty one is a blank help line in the GUI, on every keystroke.
func TestEveryFieldHasADescription(t *testing.T) {
	for _, spec := range Catalog() {
		if len(spec.Fields) == 0 {
			t.Errorf("action %q documents no fields at all", spec.Action)
		}
		for _, f := range spec.Fields {
			if strings.TrimSpace(f.Description) == "" {
				t.Errorf("%s.%s has an empty Description: the inspector would render a blank help line", spec.Action, f.Name)
			}
			if strings.TrimSpace(f.Type) == "" {
				t.Errorf("%s.%s has an empty Type: the inspector cannot say what the field takes", spec.Action, f.Name)
			}
			if !stepFieldNames()[f.Name] {
				t.Errorf("%s.%s is not a Step wire name (the decoder would drop it): FieldNames() has %d names and none is %q", spec.Action, f.Name, len(FieldNames()), f.Name)
			}
		}
	}
	// The step schema (GET /automation/actions' `step_schema`, and the fallback
	// form for an unknown key) is documented from stepFieldDocs.
	for _, f := range StepSchema() {
		if strings.TrimSpace(f.Description) == "" {
			t.Errorf("step_schema field %q has no description (stepFieldDocs is missing an entry)", f.Name)
		}
		if strings.TrimSpace(f.Type) == "" {
			t.Errorf("step_schema field %q has no type", f.Name)
		}
	}
}

// TestFieldNamesComeFromTheSchema pins FieldNames to StepSchema, so the set the
// editor validates keys against is the set the decoder reads (F1's root cause
// is the decoder dropping a name nobody could list).
func TestFieldNamesComeFromTheSchema(t *testing.T) {
	names := FieldNames()
	schema := StepSchema()
	if len(names) != len(schema) {
		t.Errorf("FieldNames has %d names, StepSchema has %d", len(names), len(schema))
	}
	for _, f := range schema {
		if !names[f.Name] {
			t.Errorf("StepSchema lists %q but FieldNames does not", f.Name)
		}
	}
	if names["similarty"] {
		t.Error("FieldNames must not contain a typo: that is the F1 case strictKeys reports")
	}
	// The window selector's members are NOT Step keys: a step-level `title:` is
	// a notification title, and `window.title` only exists inside the mapping.
	if names["window.title"] {
		t.Error("window.title is a sub-field, not a Step wire name")
	}
	// The returned map is a copy: writing to it must not teach strictKeys that a
	// new key exists.
	names["poisoned_key"] = true
	if stepFieldNames()["poisoned_key"] {
		t.Fatal("FieldNames() returned the memoised map: a caller could rewrite what strictKeys accepts")
	}
}

// TestFieldsForActionMatchesCatalog: the list the inspector renders IS the list
// the catalog publishes — one table, two accessors, no re-sorting.
func TestFieldsForActionMatchesCatalog(t *testing.T) {
	cat := Catalog()
	for _, spec := range cat {
		got := FieldsForAction(spec.Action)
		if len(got) != len(spec.Fields) {
			t.Errorf("FieldsForAction(%q) has %d fields, Catalog has %d", spec.Action, len(got), len(spec.Fields))
			continue
		}
		for i := range got {
			if got[i].Name != spec.Fields[i].Name || got[i].Type != spec.Fields[i].Type ||
				got[i].Description != spec.Fields[i].Description || got[i].Required != spec.Fields[i].Required {
				t.Errorf("FieldsForAction(%q)[%d] = %+v, Catalog says %+v", spec.Action, i, got[i], spec.Fields[i])
			}
		}
		// ActionSpecFor is the third face of the same list.
		via, ok := ActionSpecFor(spec.Action)
		if !ok || len(via.Fields) != len(got) {
			t.Errorf("ActionSpecFor(%q) disagrees with FieldsForAction", spec.Action)
		}
		// Required-first, then by name — the order ActionSpecFor documents.
		for i := 1; i < len(got); i++ {
			if got[i-1].Required && !got[i].Required {
				continue
			}
			if !got[i-1].Required && got[i].Required {
				t.Errorf("FieldsForAction(%q): %q (optional) precedes %q (required); the list is required-first", spec.Action, got[i-1].Name, got[i].Name)
			}
		}
		// Every field the form offers, the action actually reads (F30).
		for _, f := range got {
			if !ActionReadsField(spec.Action, f.Name) {
				t.Errorf("FieldsForAction(%q) offers %q but ActionReadsField says the action does not read it", spec.Action, f.Name)
			}
		}
	}
	if got := FieldsForAction("definitely_not_an_action"); got != nil {
		t.Errorf("FieldsForAction of an unknown action = %v, want nil", got)
	}
	if got := FieldsForAction(" Click "); len(got) == 0 {
		t.Error("FieldsForAction trims and lowercases its argument")
	}
}

func TestActionReadsField(t *testing.T) {
	yes := [][2]string{
		{"if_found", "region"}, // P3's regression: documented, read, once missing
		{"click", "click_gap"}, //
		{"find_image", "scale_ref"},
		{"wait_until", "target"},
		{"click", "label"},  // commonFields are read (engine.go's goto/when path)
		{"click", "when"},   //
		{"click", "action"}, // the discriminator itself (keys.go's rule)
		{"run", "output"},   // a variable name, but read
	}
	for _, c := range yes {
		if !ActionReadsField(c[0], c[1]) {
			t.Errorf("ActionReadsField(%q,%q) = false, want true", c[0], c[1])
		}
	}
	no := [][2]string{
		{"click", "duration"},   // drag/wait read it; click does not
		{"click", "similarty"},  // not a name at all
		{"type", "clicks"},      // a real name the action ignores
		{"no_such_action", "x"}, // an unknown action reads nothing
	}
	for _, c := range no {
		if ActionReadsField(c[0], c[1]) {
			t.Errorf("ActionReadsField(%q,%q) = true, want false", c[0], c[1])
		}
	}
}

func TestFieldKindForEveryCatalogField(t *testing.T) {
	// The explicit table: one case per Kind, taken from the shipped catalog.
	type want struct {
		action, wire string
		k            Kind
	}
	for _, c := range []want{
		{"scroll", "direction", KindEnum},
		{"find_image", "then", KindEnum},
		{"wait_until", "wait_for", KindEnum},
		{"window", "mode", KindEnum},
		{"loop", "steps", KindStepList},
		{"if_found", "else", KindStepList},
		{"wait_until", "window", KindWindowSelector},
		{"call", "args", KindKeyValue},
		{"find_image", "region", KindRegion},
		{"find_image", "image", KindImageRef},
		{"if_found", "image", KindImageRef},
		{"screenshot", "output", KindPath},
		{"file", "target", KindPath},
		{"goto", "target", KindText},
		{"call", "target", KindText},
		{"ocr", "target", KindText},
		{"if_found", "target", KindImageRef},
		{"wait_until", "target", KindImageRef},
		{"wait", "duration", KindDuration},
		{"find_image", "timeout", KindDuration},
		{"if_found", "wait_timeout", KindDuration},
		{"click", "click_gap", KindDuration},
		{"type", "delay", KindDuration},
		{"click", "no_activate", KindBool},
		{"loop", "forever", KindBool},
		{"click", "x", KindText}, // a text box; the number rule is the parse's
		{"find_image", "scale_ref", KindText},
		{"find_image", "confidence", KindText},
		{"var", "value", KindText},
		{"type", "text", KindText},
	} {
		got := FieldKindForAction(c.action, c.wire, specFor(t, c.action, c.wire))
		if got != c.k {
			t.Errorf("FieldKindForAction(%q,%q) = %s, want %s", c.action, c.wire, got, c.k)
		}
		if got := FieldKind(c.wire, specFor(t, c.action, c.wire)); got == Kind(0) && c.k != KindText {
			t.Errorf("FieldKind(%q) = text for a %s field, and the base answer should never be wrong about the structural kinds", c.wire, c.k)
		}
	}

	// The base FieldKind and the action-aware one differ ONLY where the
	// refinement table says so.
	diff := 0
	for _, spec := range Catalog() {
		for _, f := range spec.Fields {
			if FieldKind(f.Name, f) != FieldKindForAction(spec.Action, f.Name, f) {
				diff++
				switch {
				case spec.Action == "run" && f.Name == "output":
				case spec.Action == "ocr" && f.Name == "output":
				case spec.Action == "if_found" && f.Name == "output":
				case spec.Action == "screenshot" && f.Name == "output":
				default:
					t.Errorf("unexpected refinement: %s.%s base %s, action-aware %s", spec.Action, f.Name, FieldKind(f.Name, f), FieldKindForAction(spec.Action, f.Name, f))
				}
			}
		}
	}
	// Three fields change: `output` is a path in the base table, a variable name
	// for `run` and a template dump for `ocr`/`if_found`. `screenshot.output` is
	// listed in the refinement table for explicitness and does not change.
	if diff != 3 {
		t.Errorf("%d fields are refined, want 3 (run/ocr/if_found output)", diff)
	}
	// An enum beats the type: `mode` is a string field with an enum, and the
	// editor must be a select.
	if k := FieldKind("mode", specFor(t, "clipboard", "mode")); k != KindEnum {
		t.Errorf("clipboard.mode = %s, want enum", k)
	}
	// A synthetic spec with no Step field falls back to the declared type.
	if k := FieldKind("whatever", FieldSpec{Type: "bool"}); k != KindBool {
		t.Errorf("FieldKind of a declared bool = %s, want bool", k)
	}
	if k := FieldKind("window.title", specFor(t, "wait_until", "window")); k != KindText {
		t.Errorf("window.title = %s, want text (it is edited as a text row)", k)
	}
}

// parseCase is one row of the ParseFieldValue table.
type parseCase struct {
	name   string
	action string // the action whose FieldSpec is used
	wire   string
	spec   FieldSpec // overrides the catalog lookup when non-empty
	raw    string

	wantNil  bool   // the caller clears the key
	wantTag  string // node Tag ("" when a node is not expected)
	wantVal  string // node Value
	wantErr  []string
	wantInfo []string
	// noCatalog: the wire is not in the action's field list (or not a catalog
	// field at all), so the case supplies its own spec.
	noCatalog bool
}

func TestParseFieldValuePerKind(t *testing.T) {
	str := func(typ string) FieldSpec { return FieldSpec{Name: "x", Type: typ} }
	cases := []parseCase{
		// ---- the empty editor: clear the key, say nothing (plan §7) ----
		{name: "empty clears", action: "wait", wire: "duration", raw: "", wantNil: true},
		{name: "whitespace clears", action: "wait", wire: "duration", raw: "   \t ", wantNil: true},
		{name: "whitespace clears a path", action: "screenshot", wire: "output", raw: "  ", wantNil: true},
		{name: "whitespace clears a bool", action: "loop", wire: "forever", raw: " ", wantNil: true},

		// ---- KindText: every byte the operator typed survives ----
		{name: "text verbatim", action: "type", wire: "text", raw: "Search: ", wantTag: "!!str", wantVal: "Search: "},
		{name: "text inner newline kept", action: "log", wire: "message", raw: "a\nb", wantTag: "!!str", wantVal: "a\nb"},
		{name: "text is not trimmed to nothing", action: "type", wire: "text", raw: "  x  ", wantTag: "!!str", wantVal: "  x  "},
		{name: "interpolated text", action: "type", wire: "text", raw: "${who} done", wantTag: "!!str", wantVal: "${who} done"},
		// {{…}} is NOT engine syntax (eval.go:8 varRegex), but isDynamicValue
		// treats it as dynamic, so it is written as text rather than judged —
		// the same reading lint.go's interpolationScan gives it.
		{name: "curly-brace text is dynamic too", action: "type", wire: "text", raw: "{{who}}", wantTag: "!!str", wantVal: "{{who}}"},
		// A string field the engine never substitutes: the lint calls this
		// uninterpolable (lint.go's interpolationScan), so the editor must not
		// offer to write it.
		{name: "placeholder on a non-interpolable string", action: "click", wire: "button", raw: "${b}", wantErr: []string{CodeUninterpolable}},
		{name: "placeholder on a label", action: "click", wire: "label", raw: "${l}", wantErr: []string{CodeUninterpolable}},

		// ---- KindBool ----
		{name: "bool true", action: "click", wire: "no_activate", raw: "true", wantTag: "!!bool", wantVal: "true"},
		{name: "bool canonical case", action: "loop", wire: "forever", raw: "FALSE", wantTag: "!!bool", wantVal: "false"},
		{name: "bool 1 refused", action: "loop", wire: "forever", raw: "1", wantErr: []string{CodeTypeError}},
		{name: "bool 0 refused", action: "loop", wire: "forever", raw: "0", wantErr: []string{CodeTypeError}},
		{name: "bool yes refused", action: "loop", wire: "forever", raw: "yes", wantErr: []string{CodeTypeError}},
		{name: "bool banana refused", action: "screenshot", wire: "inline", raw: "banana", wantErr: []string{CodeTypeError}},
		{name: "bool placeholder refused", action: "loop", wire: "forever", raw: "${go}", wantErr: []string{CodeUninterpolable}},
		// plan step 11: `enabled` is the *bool. The catalog spec now says
		// bool, the node is a canonical !!bool, and the table's own
		// assertNodeDecodes re-proves it decodes into Step.Enabled (*bool).
		{name: "bool pointer field", action: "click", wire: "enabled", raw: "false", wantTag: "!!bool", wantVal: "false"},

		// ---- KindEnum: case-insensitive in, canonical spelling out ----
		{name: "enum upper in", action: "scroll", wire: "direction", raw: "DOWN", wantTag: "!!str", wantVal: "down"},
		{name: "enum padded", action: "find_image", wire: "then", raw: " Click ", wantTag: "!!str", wantVal: "click"},
		{name: "enum exact", action: "wait_until", wire: "wait_for", raw: "window_gone", wantTag: "!!str", wantVal: "window_gone"},
		{name: "enum outside the set", action: "scroll", wire: "direction", raw: "sideways", wantErr: []string{CodeBadEnum}},
		{name: "enum placeholder", action: "scroll", wire: "direction", raw: "${d}", wantErr: []string{CodeUninterpolable}},

		// ---- KindDuration: time.ParseDuration, exactly ----
		{name: "duration seconds", action: "wait", wire: "duration", raw: "15s", wantTag: "!!str", wantVal: "15s"},
		{name: "duration compound", action: "wait", wire: "duration", raw: " 1h30m ", wantTag: "!!str", wantVal: "1h30m"},
		{name: "duration negative", action: "wait", wire: "duration", raw: "-500ms", wantTag: "!!str", wantVal: "-500ms"},
		{name: "duration zero", action: "wait", wire: "duration", raw: "0s", wantTag: "!!str", wantVal: "0s"},
		{name: "duration no unit", action: "wait", wire: "duration", raw: "100", wantErr: []string{CodeBadDuration}},
		{name: "duration word", action: "click", wire: "click_gap", raw: "soon", wantErr: []string{CodeBadDuration}},
		{name: "duration timeout site", action: "wait_until", wire: "timeout", raw: "10", wantErr: []string{CodeBadDuration}},
		{name: "duration lenient site still refused", action: "drag", wire: "duration", raw: "10", wantErr: []string{CodeBadDuration}},
		{name: "duration interpolable", action: "wait", wire: "duration", raw: "${t}", wantTag: "!!str", wantVal: "${t}", wantInfo: []string{CodeUnresolvedTemplate}},
		{name: "wait_timeout is NOT interpolable", action: "if_found", wire: "wait_timeout", raw: "${t}", wantErr: []string{CodeUninterpolable}},
		{name: "delay is NOT interpolable", action: "type", wire: "delay", raw: "${d}", wantErr: []string{CodeUninterpolable}},

		// ---- KindRegion: syntax + positive extent only (F18) ----
		{name: "region shorthand", action: "find_image", wire: "region", raw: "TR", wantTag: "!!str", wantVal: "TR"},
		{name: "region shorthand lower kept", action: "find_image", wire: "region", raw: "tl", wantTag: "!!str", wantVal: "tl"},
		{name: "region box", action: "find_image", wire: "region", raw: "10,20,30,40", wantTag: "!!str", wantVal: "10,20,30,40"},
		{name: "region box padded", action: "screenshot", wire: "region", raw: " 10 , 20 , 30 , 40 ", wantTag: "!!str", wantVal: "10 , 20 , 30 , 40"},
		{name: "region nonsense", action: "find_image", wire: "region", raw: "nonsense", wantErr: []string{CodeBadRegion}},
		{name: "region three numbers", action: "find_image", wire: "region", raw: "1,2,3", wantErr: []string{CodeBadRegion}},
		{name: "region zero extent", action: "find_image", wire: "region", raw: "0,0,0,0", wantErr: []string{CodeBadRegion}},
		{name: "region negative extent", action: "if_found", wire: "region", raw: "0,0,-10,20", wantErr: []string{CodeBadRegion}},
		{name: "region negative origin, positive extent", action: "find_image", wire: "region", raw: "-5,-5,10,10", wantTag: "!!str", wantVal: "-5,-5,10,10"},
		{name: "region interpolable", action: "find_image", wire: "region", raw: "${r}", wantTag: "!!str", wantVal: "${r}", wantInfo: []string{CodeUnresolvedTemplate}},

		// ---- KindImageRef / KindPath: shape only, no filesystem ----
		{name: "image trimmed", action: "find_image", wire: "image", raw: "  templates/x.png ", wantTag: "!!str", wantVal: "templates/x.png"},
		{name: "image absolute", action: "find_image", wire: "image", raw: "/tmp/x.png", wantTag: "!!str", wantVal: "/tmp/x.png"},
		{name: "image interpolable", action: "find_image", wire: "image", raw: "templates/${m}.png", wantTag: "!!str", wantVal: "templates/${m}.png", wantInfo: []string{CodeUnresolvedTemplate}},
		{name: "image with a newline", action: "find_image", wire: "image", raw: "a\nb", wantErr: []string{CodeTypeError}},
		{name: "output path", action: "screenshot", wire: "output", raw: "out/shot.png", wantTag: "!!str", wantVal: "out/shot.png"},
		{name: "run output is a variable name", action: "run", wire: "output", raw: "resp", wantTag: "!!str", wantVal: "resp"},
		{name: "file target", action: "file", wire: "target", raw: " state.txt ", wantTag: "!!str", wantVal: "state.txt"},
		{name: "goto target keeps its bytes", action: "goto", wire: "target", raw: "claim now", wantTag: "!!str", wantVal: "claim now"},

		// ---- coordinates: integer node, or the operator's text ----
		{name: "coord int", action: "click", wire: "x", raw: "400", wantTag: "!!int", wantVal: "400"},
		{name: "coord negative", action: "click", wire: "y", raw: "-1", wantTag: "!!int", wantVal: "-1"},
		{name: "coord padded", action: "drag", wire: "x2", raw: " 360 ", wantTag: "!!int", wantVal: "360"},
		{name: "coord leading zeros canonicalised", action: "click", wire: "x", raw: "007", wantTag: "!!int", wantVal: "7"},
		{name: "coord decimal keeps its text", action: "click", wire: "x", raw: "12.5", wantTag: "!!str", wantVal: "12.5"},
		{name: "coord placeholder accepted (F11)", action: "click", wire: "x", raw: "${cx}", wantTag: "!!str", wantVal: "${cx}", wantInfo: []string{CodeUnresolvedTemplate}},
		{name: "coord placeholder y", action: "click", wire: "y", raw: "${cy}", wantTag: "!!str", wantVal: "${cy}"},
		{name: "coord word", action: "click", wire: "x", raw: "left", wantErr: []string{CodeBadCoord}},
		{name: "coord NaN", action: "click", wire: "x", raw: "NaN", wantErr: []string{CodeBadCoord}},
		{name: "coord inf", action: "click", wire: "x", raw: "+Inf", wantErr: []string{CodeBadCoord}},
		{name: "coord is a number whatever the action", action: "if_pixel", wire: "x", raw: "12", wantTag: "!!int", wantVal: "12"},

		// ---- int / float fields: strconv, never a clamp ----
		{name: "scale_ref int", action: "find_image", wire: "scale_ref", raw: "682", wantTag: "!!int", wantVal: "682"},
		{name: "scale_ref negative", action: "find_image", wire: "scale_ref", raw: "-1", wantTag: "!!int", wantVal: "-1"},
		{name: "scale_ref word", action: "find_image", wire: "scale_ref", raw: "wide", wantErr: []string{CodeTypeError}},
		{name: "scale_ref decimal", action: "find_image", wire: "scale_ref", raw: "12.5", wantErr: []string{CodeTypeError}},
		{name: "scale_ref placeholder (F16)", action: "find_image", wire: "scale_ref", raw: "${w}", wantErr: []string{CodeUninterpolable}},
		{name: "count int", action: "loop", wire: "count", raw: "20", wantTag: "!!int", wantVal: "20"},
		{name: "count word", action: "loop", wire: "count", raw: "many", wantErr: []string{CodeTypeError}},
		{name: "tolerance int", action: "if_pixel", wire: "tolerance", raw: "-3", wantTag: "!!int", wantVal: "-3"},
		{name: "offset int", action: "find_image", wire: "offset_x", raw: "0", wantTag: "!!int", wantVal: "0"},
		{name: "confidence float", action: "find_image", wire: "confidence", raw: "0.85", wantTag: "!!float", wantVal: "0.85"},
		{name: "confidence canonical", action: "find_image", wire: "confidence", raw: "0.90", wantTag: "!!float", wantVal: "0.9"},
		{name: "confidence one", action: "find_image", wire: "confidence", raw: "1", wantTag: "!!float", wantVal: "1"},
		{name: "confidence word", action: "find_image", wire: "confidence", raw: "high", wantErr: []string{CodeTypeError}},
		{name: "confidence placeholder", action: "find_image", wire: "confidence", raw: "${c}", wantErr: []string{CodeUninterpolable}},
		{name: "similarity placeholder", action: "find_image", wire: "similarity", raw: "${s}", wantErr: []string{CodeUninterpolable}},

		// ---- var.value: interface{}, numeric when the text says so ----
		{name: "value int", action: "var", wire: "value", raw: "682", wantTag: "!!int", wantVal: "682"},
		{name: "value float", action: "var", wire: "value", raw: "0.5", wantTag: "!!float", wantVal: "0.5"},
		{name: "value bool word", action: "var", wire: "value", raw: "true", wantTag: "!!bool", wantVal: "true"},
		{name: "value leading zeros keep their text", action: "var", wire: "value", raw: "007", wantTag: "!!str", wantVal: "007"},
		{name: "value exponent keeps its text", action: "var", wire: "value", raw: "1e3", wantTag: "!!str", wantVal: "1e3"},
		{name: "value plus keeps its text", action: "var", wire: "value", raw: "+7", wantTag: "!!str", wantVal: "+7"},
		{name: "value text", action: "var", wire: "value", raw: "Pixel 3a", wantTag: "!!str", wantVal: "Pixel 3a"},
		{name: "value is dynamic by design", action: "var", wire: "value", raw: "${a} + 1", wantTag: "!!str", wantVal: "${a} + 1"},
		{name: "value interpolation info", action: "var", wire: "value", raw: "${w}", wantTag: "!!str", wantVal: "${w}"},

		// ---- the window selector's two members ----
		{name: "window.title", wire: "window.title", spec: str("string"), noCatalog: true, raw: "Firefox", wantTag: "!!str", wantVal: "Firefox"},
		{name: "window.title interpolable", wire: "window.title", spec: str("string"), noCatalog: true, raw: "${t}", wantTag: "!!str", wantVal: "${t}"},
		{name: "window.class interpolable", wire: "window.class", spec: str("string"), noCatalog: true, raw: "${c}", wantTag: "!!str", wantVal: "${c}"},

		// ---- structural fields refuse text ----
		{name: "steps refuses text", action: "loop", wire: "steps", raw: "3", wantErr: []string{CodeTypeError}},
		{name: "else refuses text", action: "if_found", wire: "else", raw: "[]", wantErr: []string{CodeTypeError}},
		{name: "window refuses text", action: "wait_until", wire: "window", raw: "Firefox", wantErr: []string{CodeTypeError}},
		{name: "args refuses text", action: "call", wire: "args", raw: "n=1", wantErr: []string{CodeTypeError}},

		// ---- a wire name that is not a Step field at all ----
		{name: "unknown wire", wire: "similarty", spec: FieldSpec{Name: "similarty", Type: "float"}, raw: "0.9", wantErr: []string{CodeUnknownKey}, noCatalog: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The table mostly uses the REAL catalog spec, so a case cannot
			// invent a FieldSpec the inspector would never be handed.
			spec := c.spec
			if !c.noCatalog {
				spec = specFor(t, c.action, c.wire)
			}
			node, diags := ParseFieldValue(c.wire, spec, c.raw)

			if c.wantNil {
				if node != nil || len(diags) != 0 {
					t.Fatalf("empty text: got node %+v and %d diagnostics, want (nil, nil)", node, len(diags))
				}
				return
			}
			for _, code := range c.wantErr {
				if !diags.Has(code) {
					t.Errorf("missing error %q; got %v", code, diags)
				}
			}
			for _, code := range c.wantInfo {
				if !diags.Has(code) {
					t.Errorf("missing info %q; got %v", code, diags)
				}
			}
			if len(c.wantErr) > 0 {
				if node != nil {
					t.Errorf("an error must come with no node (the caller writes only when Errors() is empty), got %+v", node)
				}
				if len(diags.Errors()) == 0 {
					t.Error("wantErr cases must produce Error severity, not just a message")
				}
				return
			}
			if errs := diags.Errors(); len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if node == nil {
				t.Fatalf("no node returned; diagnostics: %v", diags)
			}
			if c.wantTag != "" && node.Tag != c.wantTag {
				t.Errorf("node Tag = %q, want %q", node.Tag, c.wantTag)
			}
			if node.Value != c.wantVal {
				t.Errorf("node Value = %q, want %q", node.Value, c.wantVal)
			}
			if node.Kind != yaml.ScalarNode {
				t.Errorf("node Kind = %v, want a scalar", node.Kind)
			}
			// The claim that matters: what this node does in the real document.
			if stepFieldNames()[c.wire] {
				assertNodeDecodes(t, c.wire, node)
			}
		})
	}
}

// assertNodeDecodes writes the node into a one-key mapping under its wire name
// and decodes it into a Step, the way Source.SetField + Source.Decode will. A
// node that yaml.v3 cannot decode is the F16 class of bug, whatever the
// diagnostics said.
func assertNodeDecodes(t *testing.T, wire string, node *yaml.Node) {
	t.Helper()
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{
		{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: wire},
			node,
		}},
	}}
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("the node will not encode: %v", err)
	}
	var s Step
	if err := yaml.Unmarshal(out, &s); err != nil {
		t.Fatalf("the node decodes into Step.%s with an error (%v); the saved document would not load: %q", wire, err, out)
	}
}

// TestParseFieldValueEnabledDecodesIntoBoolPointer is plan step 11's note on
// step_fields.go: `FieldKind("enabled", …)` was already KindBool (the
// pointer-unwrap in stepFieldBaseKind) and ParseFieldValue already wrote a
// canonical !!bool — what was missing was the FIELD. Now that Step.Enabled is
// a *bool, the node the GUI hands SetField(r, "enabled", node) must decode
// into the pointer, not just into a Step.
func TestParseFieldValueEnabledDecodesIntoBoolPointer(t *testing.T) {
	spec := specFor(t, "click", "enabled")
	node, diags := ParseFieldValue("enabled", spec, "false")
	if errs := diags.Errors(); len(errs) > 0 {
		t.Fatalf("false on enabled: %v", errs)
	}
	if node == nil || node.Tag != "!!bool" || node.Value != "false" {
		t.Fatalf("got %+v, want a canonical !!bool false node", node)
	}
	out, err := yaml.Marshal(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{
		{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "enabled"},
			node,
		}},
	}})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var probe struct {
		Enabled *bool `yaml:"enabled"`
	}
	if err := yaml.Unmarshal(out, &probe); err != nil {
		t.Fatalf("the node will not decode into *bool: %v (%q)", err, out)
	}
	if probe.Enabled == nil || *probe.Enabled {
		t.Fatalf("decoded %v, want a pointer to false", probe.Enabled)
	}
	// And the same node in the real Step, so the pointer is the field's own.
	assertNodeDecodes(t, "enabled", node)
}

// TestParseFieldValueRejectsCurlyBracesOnScaleRef is plan §9 step 9's named
// acceptance case (§10 F16): `${w}` on `scale_ref` must be an Error here, not a
// value the editor commits and the decoder then refuses. The measurement is
// repeated in the test so the reason cannot be lost: the engine's field is an
// int, and InterpolateStep never touches scale_ref.
func TestParseFieldValueRejectsCurlyBracesOnScaleRef(t *testing.T) {
	spec := specFor(t, "find_image", "scale_ref")
	node, diags := ParseFieldValue("scale_ref", spec, "${w}")
	if len(diags.Errors()) == 0 {
		t.Fatalf("scale_ref: ${w} produced no error (node %+v)", node)
	}
	if !diags.Has(CodeUninterpolable) {
		t.Errorf("scale_ref: ${w} errors are %v, want the uninterpolable code", diags)
	}
	if node != nil {
		t.Errorf("an uninterpolable value must not come back as a node: %+v", node)
	}
	// The same claim, from the decoder's mouth: what yaml.v3 does with the
	// string the editor would have written.
	var s Step
	err := yaml.Unmarshal([]byte("scale_ref: \"${w}\"\n"), &s)
	if err == nil {
		t.Fatal("measurement: yaml.v3 decoded `scale_ref: \"${w}\"` into an int field; the F16 premise no longer holds and this test's reason must be rewritten")
	}
	if !strings.Contains(err.Error(), "cannot unmarshal !!str") {
		t.Errorf("measurement: unexpected decode error %v", err)
	}
	// And the acceptance side of the same rule (F11): x IS interface{} and IS
	// substituted, so the same text is legal there and must not be coerced.
	xspec := specFor(t, "click", "x")
	node, diags = ParseFieldValue("x", xspec, "${cx}")
	if len(diags.Errors()) > 0 {
		t.Fatalf("x: ${cx} must be accepted, got %v", diags)
	}
	if node == nil || node.Tag != "!!str" || node.Value != "${cx}" {
		t.Fatalf("x: ${cx} wrote %+v, want a !!str `${cx}` node", node)
	}
	var s2 Step
	if err := yaml.Unmarshal([]byte("x: ${cx}\n"), &s2); err != nil {
		t.Fatalf("the accepted node does not decode: %v", err)
	}
	if got, ok := s2.X.(string); !ok || got != "${cx}" {
		t.Fatalf("Step.X = %#v, want the string ${cx} (never 0)", s2.X)
	}
	// `{{…}}` is not engine syntax (eval.go:8), but isDynamicValue treats it as
	// dynamic, so it lands in the same branch as `${…}`.
	if _, diags := ParseFieldValue("scale_ref", spec, "{{w}}"); len(diags.Errors()) == 0 {
		t.Error("scale_ref: {{w}} must be refused like ${w} (isDynamicValue accepts both spellings)")
	}
}

// TestAcceptedNodesDecodeIntoTheStepField is the sweep behind the per-case
// check: for EVERY catalog field, feed a plausible value of the right shape and
// require that the node the editor would write decodes into the Step field.
func TestAcceptedNodesDecodeIntoTheStepField(t *testing.T) {
	// A value per Kind that must be accepted, plus one per numeric field.
	probe := map[string]string{
		"duration": "2s", "timeout": "5s", "wait_timeout": "5s", "click_gap": "40ms", "delay": "12ms",
		"region": "TR", "image": "templates/x.png", "output": "out.png", "target": "a",
		"x": "10", "y": "10", "x2": "20", "y2": "20", "scale_ref": "682", "count": "3",
		"offset_x": "1", "offset_y": "1", "tolerance": "2", "amount": "3", "clicks": "2",
		"chunk_runes": "100", "confidence": "0.9", "similarity": "0.8", "forever": "true",
		"relative": "true", "inline": "true", "no_activate": "true", "value": "1",
		"enabled":    "true", // step 11: *bool — the probe must decode into the pointer too
		"auto_scale": "true",
		"mode":       "read", "direction": "up", "then": "click", "wait_for": "image",
		"find": "image", "type": "text", "window": "", "args": "", "steps": "", "else": "",
	}
	for _, spec := range Catalog() {
		for _, f := range spec.Fields {
			raw, ok := probe[f.Name]
			if len(f.Enum) > 0 {
				raw = f.Enum[0] // each action's own enum: "read" is not a window mode
				ok = true
			}
			if !ok {
				raw = "hello"
			}
			if raw == "" {
				continue // structural: refused by design
			}
			node, diags := ParseFieldValue(f.Name, f, raw)
			errs := diags.Errors()
			if len(errs) > 0 {
				t.Errorf("%s.%s: the probe value %q was refused: %v", spec.Action, f.Name, raw, errs)
				continue
			}
			if node == nil {
				continue
			}
			assertDecodes(t, f.Name, node)
		}
	}
}

func assertDecodes(t *testing.T, wire string, node *yaml.Node) {
	t.Helper()
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{
		{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: wire},
			node,
		}},
	}}
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Errorf("%s: the node will not encode: %v", wire, err)
		return
	}
	var s Step
	if err := yaml.Unmarshal(out, &s); err != nil {
		t.Errorf("%s: the node writes %q, which does not decode into Step: %v", wire, out, err)
	}
}

// TestStringNodesAreQuotedWhenTheyLookLikeNumbers proves the comment on
// scalarNode: a !!str node whose text would resolve to another type is emitted
// QUOTED, so the encoder cannot quietly turn the text the editor wrote back
// into a number or a stripped string. Measured against yaml.v3 (encoder,
// document node, and yaml.Marshal all agree).
func TestStringNodesAreQuotedWhenTheyLookLikeNumbers(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want string
	}{
		{"100", "text: \"100\"\n"},     // a `type` step that types three digits
		{"007", "text: \"007\"\n"},     // a zip code keeps its leading zero
		{"1s", "text: 1s\n"},           // plain form is safe, so it stays plain
		{"${w}", "text: ${w}\n"},       // a placeholder stays readable
		{"hello ", "text: 'hello '\n"}, // a trailing space is payload
		{"#note", "text: '#note'\n"},   // a leading hash needs quoting
	} {
		node, diags := ParseFieldValue("text", specFor(t, "type", "text"), c.raw)
		if len(diags.Errors()) > 0 {
			t.Fatalf("%q: %v", c.raw, diags)
		}
		if node.Tag != "!!str" {
			t.Fatalf("%q: Tag = %q, want !!str", c.raw, node.Tag)
		}
		doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{
			{Kind: yaml.MappingNode, Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Tag: "!!str", Value: "text"},
				node,
			}},
		}}
		out, err := yaml.Marshal(doc)
		if err != nil {
			t.Fatalf("%q: encode: %v", c.raw, err)
		}
		if string(out) != c.want {
			t.Errorf("text %q encoded as %q, want %q", c.raw, out, c.want)
		}
		var s Step
		if err := yaml.Unmarshal(out, &s); err != nil {
			t.Fatalf("%q: %s does not decode: %v", c.raw, out, err)
		}
		if s.Text != c.raw {
			t.Errorf("text %q round-tripped as %q", c.raw, s.Text)
		}
	}
}

// TestDurationParseIsStrictNamesTheEngineSites: the GUI may soften a duration
// complaint where the engine swallows the parse error, so the table must agree
// with the sites actions.go/engine.go actually have.
func TestDurationParseIsStrictNamesTheEngineSites(t *testing.T) {
	strict := [][2]string{{"wait", "duration"}, {"click", "click_gap"}, {"wait_until", "timeout"}}
	lenient := [][2]string{{"drag", "duration"}, {"type", "delay"}, {"run", "timeout"},
		{"find_image", "timeout"}, {"if_found", "wait_timeout"}, {"if_window", "timeout"},
		{"if_found", "duration"}}
	for _, c := range strict {
		if !DurationParseIsStrict(c[0], c[1]) {
			t.Errorf("%s.%s: the engine returns the parse error, DurationParseIsStrict says otherwise", c[0], c[1])
		}
	}
	for _, c := range lenient {
		if DurationParseIsStrict(c[0], c[1]) {
			t.Errorf("%s.%s: the engine swallows the parse error, DurationParseIsStrict says it fails the step", c[0], c[1])
		}
	}
	if DurationParseIsStrict("wait", "image") {
		t.Error("a non-duration field must not be called a strict site")
	}
}

// TestStepFieldBaseKindUnwrapsPointers proves the mechanism plan step 11 needs
// on its first day: `enabled` arrives as *bool (§5-D4) and must classify as a
// checkbox, not a text box. `window` is the one *struct field that exists today,
// so it is the witness.
func TestStepFieldBaseKindUnwrapsPointers(t *testing.T) {
	if k, ok := stepFieldBaseKind("window"); !ok || k != reflect.Struct {
		t.Errorf("stepFieldBaseKind(\"window\") = %s,%v, want struct,true (WindowTarget behind a pointer)", k, ok)
	}
	if k, _ := stepFieldKind("window"); k != reflect.Ptr {
		t.Fatalf("lint.go's stepFieldKind must keep reporting the pointer (it asks a different question): got %s", k)
	}
	if k, ok := stepFieldBaseKind("forever"); !ok || k != reflect.Bool {
		t.Errorf("stepFieldBaseKind(\"forever\") = %s,%v, want bool,true", k, ok)
	}
	if k, ok := stepFieldBaseKind("x"); !ok || k != reflect.Interface {
		t.Errorf("stepFieldBaseKind(\"x\") = %s,%v, want interface,true", k, ok)
	}
	if k, ok := stepFieldBaseKind("nope"); ok || k != reflect.Invalid {
		t.Errorf("stepFieldBaseKind of an unknown name = %s,%v, want invalid,false", k, ok)
	}
	// The Kind still comes from the structural rule, not the unwrapped type.
	if got := FieldKind("window", specFor(t, "wait_until", "window")); got != KindWindowSelector {
		t.Errorf("FieldKind(window) = %s, want window-selector", got)
	}
}

// TestKindString is a trivial guard that every Kind has a name (the GUI prints
// it in a tooltip and in test failures).
func TestKindString(t *testing.T) {
	seen := map[string]bool{}
	for k := KindText; k <= KindWindowSelector; k++ {
		s := k.String()
		if s == "" || strings.HasPrefix(s, "kind(") {
			t.Errorf("Kind %d has no name", k)
		}
		if seen[s] {
			t.Errorf("two Kinds are named %q", s)
		}
		seen[s] = true
	}
	if got := Kind(99).String(); got != fmt.Sprintf("kind(%d)", 99) {
		t.Errorf("an out-of-range Kind prints %q", got)
	}
}
