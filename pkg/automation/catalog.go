package automation

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"autodsl"
)

// The action catalog is the machine-readable contract of the /automation API.
//
// The DATA — FieldSpec/ActionSpec, the per-action documentation table, the step
// field docs, the schema reflection and the spec builder — moved to
// pkg/autodsl (module `autodsl`) so cmd/autopad generates its forms and lint
// from the very same tables. The VALIDATION rules followed in plan step 8
// (autodsl.ValidateScript / autodsl.ValidateSteps, []Diagnostic); what stays
// here is the part only this module can know — WHICH names the engine actually
// dispatches (leafActions plus controlFlowActions) — and the legacy error face
// below, whose exact strings are the HTTP 400 body, the `automation-list` error
// column and the CLI's refusal.
//
// It is still *derived*, not written prose: the action names come from the
// dispatch tables, each entry from autodsl.ActionSpecFor, and
// catalog_drift_test.go (TestDSLActionSetMatchesDispatcher) fails if the two
// name sets ever differ in either direction — the same anti-drift property as
// before the split, now across a module boundary.

// The spec types are aliases, not wrappers: api_automation_test.go,
// api_target_request_test.go and catalog_test.go name them, and the GUI must
// observe the identical type (one type identity across both transports and the
// editor — see the alias comment in types.go).
type FieldSpec = autodsl.FieldSpec

type ActionSpec = autodsl.ActionSpec

// Catalog returns every action the engine can run, sorted by name: the dispatch
// table's leaf actions plus the control-flow keywords, each entry documented
// from the DSL table.
func Catalog() []ActionSpec {
	names := make([]string, 0, len(leafActions)+len(controlFlowActions))
	for name := range leafActions {
		names = append(names, name)
	}
	names = append(names, controlFlowActions...)
	sort.Strings(names)

	out := make([]ActionSpec, 0, len(names))
	for _, name := range names {
		spec, ok := autodsl.ActionSpecFor(name)
		if !ok {
			// Should never happen: catalog_drift_test.go fails on a missing entry.
			// Emitting the action anyway keeps the endpoint honest about what the
			// engine accepts while a doc entry is being written.
			out = append(out, ActionSpec{Action: name, Summary: "undocumented"})
			continue
		}
		out = append(out, spec)
	}
	return out
}

// LookupAction finds one catalog entry by action name.
func LookupAction(name string) (ActionSpec, bool) {
	for _, spec := range Catalog() {
		if spec.Action == strings.ToLower(name) {
			return spec, true
		}
	}
	return ActionSpec{}, false
}

// CatalogJSON is the body of GET /automation/actions.
func CatalogJSON() ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"actions":     Catalog(),
		"step_schema": StepSchema(),
	})
}

// StepSchema describes the wire fields of a Step, derived from the struct tags.
// The reflection lives in the DSL; automation.Step IS autodsl.Step (type
// alias), so the output is the same list the pre-move function produced.
func StepSchema() []FieldSpec { return autodsl.StepSchema() }

func StepSchemaJSON() ([]byte, error) { return json.Marshal(StepSchema()) }

// InjectsInput reports whether any step moves the real pointer or keyboard, i.e.
// whether the request must be refused while deny_api_input is set.
//
// It is also the single place to broaden that predicate: `run`, `file` and
// `clipboard` deliberately do NOT count here, because they mutate nothing on the
// display — the trade-off documented in ZEN_CAP_SERVER_API.md.
func InjectsInput(steps []Step) bool {
	for _, s := range steps {
		if actionInjectsInput(strings.ToLower(s.Action)) {
			return true
		}
		if InjectsInput(s.Steps) || InjectsInput(s.Else) {
			return true
		}
	}
	return false
}

func actionInjectsInput(name string) bool {
	// Direct map read (like the pre-split `catalogDocs[name].injectsInput`):
	// InjectsInput asks this per step on the HTTP path, and ActionSpecFor
	// would copy+sort the whole field list for one bool.
	return autodsl.ActionInjectsInput(name)
}

// ValidateSteps checks a request against the catalog before anything touches X:
// unknown action, missing required field or a value outside an enum is a 400, not
// a half-executed run.
//
// The RULES live in pkg/autodsl/validate.go (plan step 8); what lives here is the
// legacy shape: the first diagnostic in list order, worded by autodsl.Legacy and
// wrapped in the *RunError the HTTP layer reads. That is deliberate — the
// message is the 400 body, the `automation-list` error column and the CLI's
// `script %q is invalid:` text, and pkg/automation/testdata/validation.legacy
// .golden.json (59 cases, run by TestValidationLegacyGoldenMatches under plain
// `go test ./...`) is what keeps that claim honest.
func ValidateSteps(steps []Step) error {
	return legacyValidationError(autodsl.ValidateSteps(steps))
}

// ValidateScript validates a script with the two things a bare step list cannot
// know: the script names a window, so a `wait_until: window` step may leave its
// own selector out and inherit it; and the script carries a `target:` block, so
// the bounds that must be refused BEFORE any allocation (a 99999 px Xvfb
// framebuffer, a scale that resamples every capture — AGENTS.md's checkScale
// rule) are checked here for the YAML path, from the one function both
// transports already call: `automation-run` and POST /automation/validate call
// it directly, the stored-script listing runs it per file (scripts.go), and
// HTTP resolve runs the same ValidateTargetBounds on the merged request target
// (api_automation.go validateTargetConfig). A YAML `vfb_width: 99999` is
// therefore refused before Xvfb, from either side.
func ValidateScript(s Script) error {
	return legacyValidationError(autodsl.ValidateScript(s))
}

// legacyValidationError is the one diagnostic the pre-move API returned, in the
// one type it returned it in:
//
//   - a step problem is a *RunError{CodeBadRequest}, whose Message is the
//     composed "step N: …" / "in loop steps: …" text and whose StepIndex is the
//     TOP-LEVEL ancestor's index (validateStepList built the RunError on the way
//     out of the recursion, so a bad step inside the second top-level loop
//     reported 1, not its own 0 — pinned by the validation golden);
//   - a `target:` bounds problem was NOT a *RunError (it came back as a plain
//     wrapped error before any step list was looked at), so it stays a plain
//     error here: `errors.As` keeps answering what it answered before the move.
func legacyValidationError(diags []autodsl.Diagnostic) error {
	if len(diags) == 0 {
		return nil
	}
	d := diags[0]
	if idx := d.LegacyStepIndex(); idx >= 0 {
		return &RunError{Code: CodeBadRequest, Message: autodsl.Legacy(d), StepIndex: idx}
	}
	return errors.New(autodsl.Legacy(d))
}
