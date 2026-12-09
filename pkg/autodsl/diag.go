package autodsl

import (
	"fmt"
	"strconv"
	"strings"
)

// diag.go is plan §8 Phase B's structured answer to the question the error API
// could only answer one at a time: "what is wrong with this script, where, and
// how bad is it?".
//
// The legacy face (pkg/automation's ValidateSteps/ValidateScript, and
// `automation-list` / the HTTP 400 body behind them) prints ONE message and
// carries ONE step index. `ValidateScript` here returns every problem it found,
// in the order the legacy code would have found them — element 0 is exactly the
// error the old code returned, which is what makes the move observable-free
// (pinned by pkg/automation/testdata/validation.legacy.golden.json).
//
// Only the codes a rule in THIS module actually emits are declared here; the
// lint codes of plan step 9 (`dangling_goto`, `scale_out_of_band`, …) arrive with
// the rule that produces them, because `TestDiagnosticCodesAreUsed` fails on a
// constant nothing emits.

// Severity orders the diagnostics for the problems dock and decides whether a
// document may be saved (the plan's `Document.Save` refuses while Errors() is
// non-empty).
type Severity uint8

const (
	// SeverityError: the engine would refuse this script, or would run something
	// the author did not write (a key the decoder drops).
	SeverityError Severity = iota
	// SeverityWarning: it runs, but not the way the text suggests.
	SeverityWarning
	// SeverityInfo: worth saying out loud, harmless.
	SeverityInfo
)

func (s Severity) String() string {
	switch s {
	case SeverityError:
		return "error"
	case SeverityWarning:
		return "warning"
	case SeverityInfo:
		return "info"
	default:
		return "severity(" + strconv.Itoa(int(s)) + ")"
	}
}

// The diagnostic codes. They are stable strings (a GUI, a log evidence file and
// the tests match on them), snake_case, and each is emitted by at least one
// rule — asserted by TestDiagnosticCodesAreUsed.
const (
	// CodeUnknownAction: `action:` is absent or names nothing the language has.
	CodeUnknownAction = "unknown_action"
	// CodeMissingRequired: a field the action cannot work without is absent.
	CodeMissingRequired = "missing_required"
	// CodeNeedAtLeastOne: every member of an `anyOf` group is absent.
	CodeNeedAtLeastOne = "need_at_least_one"
	// CodeBadEnum: a documented enum field holds a value outside its enum.
	CodeBadEnum = "bad_enum"
	// CodeTargetBounds: a `target:` geometry/scale/port outside the bounds that
	// exist to stop an allocation before it happens (bounds.go).
	CodeTargetBounds = "target_bounds"
	// CodeUnknownKey: a YAML key that is not a Step field at all. The decoder
	// DROPS it silently (AGENTS.md's F1), so the author's intent is lost — an
	// error, not a warning.
	CodeUnknownKey = "unknown_key"
	// CodeIgnoredField: a real Step field that THIS action never reads. The
	// decoder keeps it and the engine ignores it.
	CodeIgnoredField = "ignored_field"
	// CodeAliasConflict: `confidence` and `similarity` are both set; one of them
	// decides the threshold and the other is dead weight (MatchThreshold).
	CodeAliasConflict = "alias_conflict"

	// The codes below are emitted by the node-tree kernel (source.go, plan step
	// 8b). They are declared here with the others so a consumer that matches on
	// code strings has one list to match against.

	// CodeMultiDocument: the stream holds more than one YAML document. Saving it
	// would silently drop every document after the first (plan §10 F6), so Parse
	// refuses the file instead.
	CodeMultiDocument = "multi_document"
	// CodeAliasStepReadonly: the step is a YAML alias (`- *pause`). Writing
	// through an alias edits every user of the anchor (plan §10 F7), so the
	// kernel refuses and the row renders read-only.
	CodeAliasStepReadonly = "alias_step_readonly"
	// CodeDuplicateKey: the same mapping key appears twice. yaml.v3 reports NO
	// error for it (measured: `action:` twice → nil error, both entries in
	// Content), so only the node walk can see it. Error severity: the decoder
	// keeps one of the two silently.
	CodeDuplicateKey = "duplicate_key"
	// CodeTypeError: a `*yaml.TypeError` from decoding the node tree into the
	// Script (e.g. `count: notanumber`). The decode is PARTIAL, not fatal — the
	// rest of the struct decoded fine, and the editor must show that (F31).
	// (Not in the plan's code list; the task for step 8b names it `type_error`.)
	CodeTypeError = "type_error"
	// CodeUndecodableStep: the node tree holds a step the TYPED decoder refused
	// to produce (a duplicate key in the step's own mapping, a non-mapping
	// entry, an alias of either, or a descendant of any of those), or the
	// decoder produced a step the index cannot name (`steps: *LList`). Emitted
	// by Source.Rows (review K2): the Ref is named so the editor can say which
	// row it lost, and every write path refuses that Ref.
	CodeUndecodableStep = "undecodable_step"

	// The codes below are emitted by the lint (lint.go, plan step 9). Each one
	// mirrors an engine site — the comment names it — and the severity follows
	// §5-D6: Error only where the engine itself refuses or ignores the value.

	// CodeDanglingGoto: a `goto` whose label exists in NO list the engine
	// would search — its own, then every enclosing one (engine.go:101-118).
	// Error at the script root (the run stops with goto_target_not_found);
	// Warning inside a `functions:` body, where the search continues at the
	// CALLER's list and the lint cannot see the call sites.
	CodeDanglingGoto = "dangling_goto"
	// CodeDuplicateLabel: two labels with the same name in the SAME list. The
	// engine takes the first (engine.go breaks on the first match), so the
	// second is unreachable by goto — it runs in sequence, never as a target.
	CodeDuplicateLabel = "duplicate_label"
	// CodeGotoIntoDisabled: the target step says `enabled: false` (§5-D4, F14).
	CodeGotoIntoDisabled = "goto_into_disabled"
	// CodeMissingImage: the template a step names does not resolve under the
	// script directory (the same resolution decodeTemplate does). Error when
	// the lint was allowed to look (LintOptions.ResolveImages), Info when it
	// could not — a path outside the script dir is legal at run time and is
	// therefore only ever reported as "not checked" (§10 F19).
	CodeMissingImage = "missing_image"
	// CodeScaleNoRef: an image-bearing step with no scale_ref, so the template
	// is matched at 1:1 against whatever frame the run captures.
	CodeScaleNoRef = "scale_no_ref"
	// CodeScaleOutOfBand: the factor `scale_ref` implies for the expected
	// capture width is one (*ExecContext).templateScale fails the step on
	// (actions.go:1302), or the resampled template cannot fit the frame
	// (finder.go's checkScale). Error because both are permanent errors at
	// run time, not a quiet miss.
	CodeScaleOutOfBand = "scale_out_of_band"
	// CodeScaleTooSmall: the template renders narrower than MinTemplateWidth.
	// Info: that number is a lint HEURISTIC, not an engine rule (consts.go).
	CodeScaleTooSmall = "scale_too_small"
	// CodeBadRegion: `region` is unparseable, or names a box with no positive
	// extent — the two things finder.go's ParseRegion refuses WITHOUT the
	// capture. Intersection and clamping need the frame and are not lintable
	// (plan §10 F18); the Hint says so.
	CodeBadRegion = "bad_region"
	// CodeBadDuration: a duration whose parse the ENGINE reports as the step's
	// error. Only the sites that return the parse failure are checked
	// (lint.go's strictDurationSites); everywhere else a bad duration falls
	// back to a default, and a value the engine tolerates never fires.
	CodeBadDuration = "bad_duration"
	// CodeBadCoord: an x/y/x2/y2 an action reads, holding something
	// getIntField (eval.go) cannot turn into a number and that is not a
	// placeholder — the step then uses the PREVIOUS match, silently.
	CodeBadCoord = "bad_coord"
	// CodeUninterpolable: a ${…} (or {{…}}) value on a field the engine never
	// substitutes (§5-D6, §10 F16): the document will not decode (`scale_ref`)
	// or the handler receives the literal placeholder.
	CodeUninterpolable = "uninterpolable"
	// CodeUnresolvedTemplate: a ${…} value on an interpolable field where a
	// lint rule would otherwise have spoken (§10 F17). Info, because the
	// honest answer is "not checked here", never a guess about the variable.
	CodeUnresolvedTemplate = "unresolved_template"
	// CodeEmptyBranch: a loop or a conditional with nothing to run — no
	// branches at all, or a branch written as an explicitly empty list.
	CodeEmptyBranch = "empty_branch"
	// CodeNoTerminator: a top-level `loop` with `forever: true` whose body
	// contains no wait/wait_until, i.e. an unbounded round with no pacing.
	CodeNoTerminator = "no_terminator"
	// CodeX11Only: a window action (`window`, `window_state`, `if_window`, or
	// `wait_until: window|window_gone`) in a script whose target has no X
	// windows. The engine refuses these at run time ("needs an x11 or vfb
	// backend"), so the lint refuses them at authoring time.
	CodeX11Only = "x11_only"
	// CodeTargetType: `target.type` is neither a canonical name
	// (TargetTypeNames) nor an alias the engine maps (lint.go's
	// targetAliases, mirrored from pkg/target's NormalizeType and pinned to it
	// by a root-module test). target.New cannot build it, so the run never
	// starts.
	CodeTargetType = "target_type"
	// CodeDisabledStep: the step says `enabled: false`. Live since step 11.
	CodeDisabledStep = "disabled_step"
)

// allCodes is the SINGLE source of the declared-code list (K10b): the test
// derives "declared" from it, so adding a constant without emitting it (or
// emitting a string with no constant) fails TestDiagnosticCodesAreUsed without
// anyone having to remember to update a literal list and a count guard in a
// second place. Order: the validate/keys codes first, then the kernel codes.
var allCodes = []string{
	CodeUnknownAction,
	CodeMissingRequired,
	CodeNeedAtLeastOne,
	CodeBadEnum,
	CodeTargetBounds,
	CodeUnknownKey,
	CodeIgnoredField,
	CodeAliasConflict,
	CodeMultiDocument,
	CodeAliasStepReadonly,
	CodeDuplicateKey,
	CodeTypeError,
	CodeUndecodableStep,
	CodeDanglingGoto,
	CodeDuplicateLabel,
	CodeMissingImage,
	CodeScaleNoRef,
	CodeScaleOutOfBand,
	CodeScaleTooSmall,
	CodeBadRegion,
	CodeBadDuration,
	CodeBadCoord,
	CodeUninterpolable,
	CodeUnresolvedTemplate,
	CodeEmptyBranch,
	CodeNoTerminator,
	CodeX11Only,
	CodeTargetType,
	CodeGotoIntoDisabled,
	CodeDisabledStep,
}

// pendingCodes are declared, have a rule written for them, and CANNOT fire
// yet: the field the rule reads does not exist on Step. Each names the plan
// step that lands it. They are kept out of allCodes so
// TestDiagnosticCodesAreUsed still demands "declared ⇒ emitted", and the same
// test demands a pending code is NOT emitted — so the day the field arrives
// and the rule starts firing, that test fails until the entry is deleted here.
// Plan step 11 deleted the last two entries (goto_into_disabled, disabled_step)
// when Step.Enabled landed; the map and its gate stay for the next inert rule.
var pendingCodes = map[string]string{}

// Diagnostic is one finding about one position in a script.
//
// The position is carried three ways, because three consumers ask three
// questions:
//
//   - Ref names the step exactly ("steps[3]/else[0]") so the editor can select
//     it, and its hop chain rebuilds the legacy message (Legacy).
//   - ListIndex is the index of the step WITHIN ITS OWN step list — the number
//     a nested `loop` body starts at 0 again. It is what a row badge shows.
//     (It is NOT what the legacy RunError.StepIndex carries: that one is the
//     top-level ancestor, because validateStepList builds the RunError on the
//     way OUT of the recursion. See LegacyStepIndex.)
//   - Path is the yaml-ish field path a human reads ("steps[3].scale_ref"), and
//     Line/Column the position in the file when the caller has a node tree
//     (Source.Decode, plan step 8b). Validation without a tree leaves them 0.
//
// Context is the branch chain from the top-level list down to this step, one
// entry per hop after the first, innermost LAST: for "steps[1]/steps[0]/else[1]"
// it is ["loop steps", "if_found else"]. That is the information the legacy
// message put in its "in %s steps:" / "in %s else:" wrappers, kept here so
// Legacy can rebuild those strings byte-for-byte without re-walking the script.
type Diagnostic struct {
	Severity Severity `json:"severity"`
	Code     string   `json:"code"`
	Ref      Ref      `json:"ref"`
	// ListIndex is the index in the step's own list; -1 when the diagnostic is
	// not attached to a step at all (a `target:` block problem).
	ListIndex int    `json:"list_index"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	Field     string `json:"field,omitempty"`
	Message   string `json:"message"`
	Hint      string `json:"hint,omitempty"`

	// Context is the enclosing branch chain, outermost first, innermost last.
	Context []string `json:"context,omitempty"`
}

// String is the one-line rendering for a log or a status bar: severity, the most
// specific position available, the message and the hint.
func (d Diagnostic) String() string {
	loc := d.Path
	if loc == "" {
		loc = d.Ref.String()
	}
	if d.Line > 0 {
		if loc != "" {
			loc += ":"
		}
		loc += strconv.Itoa(d.Line)
	}
	var b strings.Builder
	b.WriteString(d.Severity.String())
	if loc != "" {
		b.WriteString(": ")
		b.WriteString(loc)
	}
	b.WriteString(": ")
	b.WriteString(d.Message)
	if d.Hint != "" {
		b.WriteString(" (")
		b.WriteString(d.Hint)
		b.WriteString(")")
	}
	return b.String()
}

// LegacyStepIndex is the value pkg/automation's RunError.StepIndex carries for
// this diagnostic, i.e. the index of its ANCESTOR in the list the validation
// started from. The old validateStepList wrapped every level on the way out, so
// the RunError that reaches the caller — and the `step_at` of an HTTP 400 — is
// the OUTERMOST one: a bad step inside the second top-level `loop` reports 1,
// not its own 0. Pinned by pkg/automation's validation golden.
//
// It is -1 for a diagnostic that belongs to no step list (CodeTargetBounds).
func (d Diagnostic) LegacyStepIndex() int {
	if len(d.Ref.Hops) == 0 {
		return -1
	}
	return d.Ref.Hops[0].Index
}

// Diagnostics is a Diagnostic list with the queries every consumer makes. It is
// a named type only because Go forbids methods on an unnamed slice type — the
// plan writes `func (ds []Diagnostic) Errors()`, which does not compile — so
// `ValidateScript` returns `Diagnostics` and it is still usable anywhere a
// `[]Diagnostic` is (assignable in both directions, indexable, len-able).
type Diagnostics []Diagnostic

// Errors returns the diagnostics that stop a save (plan §8 E3's Document.Save).
func (ds Diagnostics) Errors() Diagnostics { return ds.ofSeverity(SeverityError) }

// Warnings returns the "it runs, but not like you meant" findings.
func (ds Diagnostics) Warnings() Diagnostics { return ds.ofSeverity(SeverityWarning) }

// Infos returns the findings that are only worth saying out loud.
func (ds Diagnostics) Infos() Diagnostics { return ds.ofSeverity(SeverityInfo) }

func (ds Diagnostics) ofSeverity(s Severity) Diagnostics {
	out := make(Diagnostics, 0, len(ds))
	for _, d := range ds {
		if d.Severity == s {
			out = append(out, d)
		}
	}
	return out
}

// Has reports whether any diagnostic carries this code — the assertion a test
// (or the GUI's "can I still offer this action?" logic) makes.
func (ds Diagnostics) Has(code string) bool {
	for _, d := range ds {
		if d.Code == code {
			return true
		}
	}
	return false
}

// ByRef is the inspector's question: "what is wrong with THIS step?".
// Comparison is Ref.Equal, so a nil Hops and an empty Hops match.
func (ds Diagnostics) ByRef(r Ref) Diagnostics {
	out := make(Diagnostics, 0, 4)
	for _, d := range ds {
		if d.Ref.Equal(r) {
			out = append(out, d)
		}
	}
	return out
}

// Legacy rebuilds the message the pre-move validation returned for this
// diagnostic, all four shapes the old code composed:
//
//	"step %d: %s"        (catalog.go's validateStepList, every level)
//	"in fn:%s steps: "   (a `functions:` body's root, plan step 9)
//	"in %s steps: %w"    (a step's own `steps` list)
//	"in %s else: %w"     (a step's own `else` list)
//	"target: %w"         (ValidateScript's bounds check)
//
// The nesting is rebuilt from Ref.Hops plus Context, which is why the deep case
// ("step 1: in loop steps: step 0: in if_found else: step 1: …") stays
// byte-identical: hop k supplies the index, Context[k-1] the branch label.
//
// It is the string the CLI, the HTTP 400 body and `automation-list` print, so
// nothing here may be "improved" — pkg/automation/testdata/validation.legacy
// .golden.json is the contract.
func Legacy(d Diagnostic) string {
	if d.Code == CodeTargetBounds {
		return "target: " + d.Message
	}
	n := len(d.Ref.Hops)
	if n == 0 {
		return d.Message
	}
	var b strings.Builder
	if d.Ref.Fn != "" {
		// A `functions:` body is a separate root list (plan step 9). The old
		// code never validated one, so there is no pre-move string to match
		// here: the wrapper words itself the way the "in %s steps:" one did,
		// with the function name where the action name would be.
		fmt.Fprintf(&b, "in fn:%s steps: ", d.Ref.Fn)
	}
	fmt.Fprintf(&b, "step %d: ", d.Ref.Hops[0].Index)
	for k := 1; k < n; k++ {
		label := ""
		if k-1 < len(d.Context) {
			label = d.Context[k-1]
		}
		fmt.Fprintf(&b, "in %s: step %d: ", label, d.Ref.Hops[k].Index)
	}
	b.WriteString(d.Message)
	return b.String()
}
