package autodsl

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// validate.go is pkg/automation/catalog.go's validation, moved (plan step 8) so
// the GUI and the CLI ask one validator the same questions. The RULES are
// unchanged, and so is the ORDER the rules run in — action name, then required
// fields in DECLARATION order (the ActionDoc view, not ActionSpecFor's merged
// and sorted view), then the anyOf groups in their written order, then the enum
// values, then the step's own `steps`, then its `else`. The legacy face reports
// element 0 of the returned list (Legacy(diags[0])), so a step missing two
// required fields must still name the same one it named before the move; that
// order is pinned by pkg/automation/testdata/validation.legacy.golden.json.
//
// What changed is only the shape of the answer: the old code STOPPED at the
// first problem, this one collects them all, in that same order. Element 0 is
// therefore the old error, and the rest is what the editor shows beside it.
//
// The action-name set checked here is the DSL's documented set (`actionDocs`,
// via ActionDoc). Before the move it was pkg/automation's dispatch tables
// (`leafActions` ∪ `controlFlowActions`), and the two are the same set because
// pkg/automation/catalog_drift_test.go (TestDSLActionSetMatchesDispatcher)
// fails if they ever differ in either direction. That test is what lets this
// module refuse a name the engine could otherwise run — add an action to the
// engine without documenting it and that test, not a silent validation hole,
// is what you get.
//
// K11(b), the direction that flipped: because the accepted set now comes from
// the `actionDocs` keys, a documented-but-not-dispatched action PASSES
// validation here and fails only at run time — the one failure direction the
// old dispatch-table code could not produce (it refused any name it could not
// run). TestDSLActionSetMatchesDispatcher is the guard, and its failure message
// names which direction just broke.

// ValidateScript validates a whole script: the `target:` block's bounds first
// (the same refusal the CLI, POST /automation/validate and the stored-script
// listing print today), then the top-level step list with the script's own
// window selector known, then each `functions:` body.
//
// The function bodies were added in plan step 9, and it IS an operator-visible
// change: a broken body inside a `call` target used to validate clean and fail
// at run time, and now `automation-list` / `GET /automation/scripts` say so
// while authoring. Consequences pinned by the golden (which re-baselined with
// ADDED cases only — no pre-existing case changed):
//
//   - a function diagnostic is ROOTED AT `fn:<name>` (Ref.Fn), and Legacy
//     renders that root as the wrapper "in fn:<name> steps: step 0: …", the
//     same shape the old code used for a step's own `steps` list;
//   - its legacy StepIndex is the index inside the FUNCTION's list, since a
//     function body has no ancestor in the top-level list to report;
//   - the order is the top-level list FIRST (so a script that is broken in
//     both places keeps naming the problem it named before), then the
//     functions in sorted-name order — the order Walk/Rows use, so the
//     diagnostics interleave with the editor's rows by Ref.
//
// `hasRunWindow` is inherited from the script's `window:` exactly as it is
// through a `loop`: a `wait_until: window` inside a function may omit its
// selector, because the run that calls it will have one.
func ValidateScript(s Script) Diagnostics {
	var out Diagnostics
	if s.Target != nil {
		if err := ValidateTargetBounds(*s.Target); err != nil {
			// First in the list, because the old code returned here before it
			// looked at a single step. ListIndex -1: no step is involved.
			out = append(out, Diagnostic{
				Severity:  SeverityError,
				Code:      CodeTargetBounds,
				ListIndex: -1,
				Path:      "target",
				Field:     "target",
				Message:   err.Error(),
				Hint: fmt.Sprintf("vfb %d..%d x %d..%d px, scale %g..%g, port 1..%d",
					MinVFBWidth, MaxVFBWidth, MinVFBHeight, MaxVFBHeight,
					MinTargetScale, MaxTargetScale, MaxTargetPort),
			})
		}
	}
	out = append(out, validateStepList(s.Steps, Ref{}, BranchSteps, nil, s.Window != nil)...)

	names := make([]string, 0, len(s.Functions))
	for name := range s.Functions {
		names = append(names, name)
	}
	sort.Strings(names) // Functions is a Go map: unsorted here means a different
	// first diagnostic per run, and the legacy face reports only that one.
	for _, name := range names {
		out = append(out, validateStepList(s.Functions[name], Ref{Fn: name}, BranchSteps, nil, s.Window != nil)...)
	}
	return out
}

// ValidateSteps validates a bare step list — what POST /automation/exec sends —
// with no script window to inherit and no `target:` block to bound.
func ValidateSteps(steps []Step) Diagnostics {
	return validateStepList(steps, Ref{}, BranchSteps, nil, false)
}

// validateStepList validates one list. parent is the Ref of the step whose list
// this is (the zero Ref for the list validation started in) and branch says
// WHICH of its lists — the same convention Walk uses, so the Ref a diagnostic
// carries is the Ref the editor selects. context is the branch chain down to
// this list; the index within this list is the diagnostic's ListIndex.
func validateStepList(steps []Step, parent Ref, branch Branch, context []string, hasRunWindow bool) Diagnostics {
	var out Diagnostics
	for i, step := range steps {
		ref := parent.Child(i, branch)
		out = append(out, validateStep(step, ref, context, i, hasRunWindow)...)
	}
	return out
}

// validateStep checks one step. hasRunWindow says that a step addressing "the
// window this run is aimed at" (`wait_until: window|window_gone`) has something
// to inherit, so it need not name a selector of its own; it is threaded through
// the recursion, so a wait_until nested in a loop inherits exactly like a
// top-level one.
func validateStep(step Step, ref Ref, context []string, listIndex int, hasRunWindow bool) Diagnostics {
	var out Diagnostics
	fail := func(code, field, msg, hint string) {
		out = append(out, Diagnostic{
			Severity:  SeverityError,
			Code:      code,
			Ref:       ref,
			ListIndex: listIndex,
			Path:      pathOf(ref, field),
			Field:     field,
			Message:   msg,
			Hint:      hint,
			Context:   context,
		})
	}

	name := strings.ToLower(step.Action)
	if name == "" {
		// "missing action" is the pre-move wording, kept verbatim: the CLI prints it
		// (`script %q is invalid: step 0: missing action`), the HTTP 400 body prints
		// it, and the golden pins it. No other pass can say it: the decoder does not
		// mind an absent `action` (it decodes to the zero string) and strictKeys has
		// no key to look at — pinned by TestMissingActionIsVisibleOnlyToValidation.
		fail(CodeUnknownAction, "action", "missing action", "every step needs an `action:`")
		return out // the old code returned here too: nothing else about the step is meaningful
	}
	docFields, docAnyOf, documented := ActionDoc(name)
	if !documented {
		// The message quotes step.Action as the author typed it, as it always did.
		fail(CodeUnknownAction, "action",
			fmt.Sprintf("unknown action: %s (see GET /automation/actions)", step.Action), "")
		return out
	}

	for _, f := range docFields {
		if f.Required && !stepFieldSet(step, f.Name) {
			fail(CodeMissingRequired, f.Name,
				fmt.Sprintf("action %q requires %q (%s)", name, f.Name, f.Description),
				"set "+f.Name)
		}
	}
	for _, group := range docAnyOf {
		set := false
		for _, alt := range group {
			if stepFieldSet(step, alt) {
				set = true
				break
			}
		}
		if !set && name == "wait_until" && hasRunWindow {
			switch strings.ToLower(step.WaitFor) {
			case "window", "window_gone":
				set = true // inherits the script's window selector
			}
		}
		if !set {
			fail(CodeNeedAtLeastOne, "",
				fmt.Sprintf("action %q needs at least one of %s", name, strings.Join(group, " or ")),
				"set one of "+strings.Join(group, ", "))
		}
	}
	for _, f := range docFields {
		if len(f.Enum) == 0 || !stepFieldSet(step, f.Name) {
			continue
		}
		val, ok := stepStringField(step, f.Name)
		if !ok {
			continue
		}
		matched := false
		for _, e := range f.Enum {
			if strings.EqualFold(val, e) {
				matched = true
				break
			}
		}
		if !matched {
			fail(CodeBadEnum, f.Name,
				fmt.Sprintf("action %q: %q must be one of %s, got %q", name, f.Name, strings.Join(f.Enum, ", "), val),
				"one of "+strings.Join(f.Enum, ", "))
		}
	}

	if len(step.Steps) > 0 {
		out = append(out, validateStepList(step.Steps, ref, BranchSteps, childContext(context, name+" steps"), hasRunWindow)...)
	}
	if len(step.Else) > 0 {
		out = append(out, validateStepList(step.Else, ref, BranchElse, childContext(context, name+" else"), hasRunWindow)...)
	}
	return out
}

// childContext copies the branch chain and appends this step's own branch label
// (innermost last). The copy matters: appending to a shared backing array would
// let one sibling's label overwrite another's.
func childContext(context []string, label string) []string {
	out := make([]string, 0, len(context)+1)
	out = append(out, context...)
	return append(out, label)
}

// pathOf is the human-readable field path: "steps[3].scale_ref", or the step
// alone when the finding is about the step as a whole (an anyOf group).
func pathOf(ref Ref, field string) string {
	r := ref.String()
	if field == "" {
		return r
	}
	if r == "" {
		return field
	}
	return r + "." + field
}

// stepFieldSet reports whether a wire field carries information, using the same
// JSON names the request uses (so a typo in the catalog is a validation hole the
// tests catch, not a silent pass).
func stepFieldSet(step Step, wireName string) bool {
	v := stepFieldValue(step, wireName)
	if !v.IsValid() {
		return false
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Ptr:
		return !v.IsNil()
	case reflect.String, reflect.Slice, reflect.Map:
		return v.Len() > 0
	default:
		return !v.IsZero()
	}
}

func stepStringField(step Step, wireName string) (string, bool) {
	v := stepFieldValue(step, wireName)
	if !v.IsValid() || v.Kind() != reflect.String {
		return "", false
	}
	return v.String(), true
}

func stepFieldValue(step Step, wireName string) reflect.Value {
	t := reflect.TypeOf(step)
	val := reflect.ValueOf(step)
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if name == wireName {
			return val.Field(i)
		}
	}
	return reflect.Value{}
}
