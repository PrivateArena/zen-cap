package autodsl

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// lint.go is plan §8 Phase B's authoring-time pass, and its rule is §5-D6: it
// reports what the ENGINE does, never what a style guide would prefer. Every
// rule below names, in its comment and in the diagnostic itself where that
// fits, the engine site it mirrors — the run-time refusal, the parse that
// succeeds, or the field the handler never reads. Where a rule cannot be made
// exact (the runtime answer depends on a capture, a call site or a variable),
// it is a Warning or an Info and its Hint says which fact would make it
// certain.
//
// The severity discipline, stated once: lint NEVER returns SeverityError for
// something the engine tolerates. An Error means "this script fails, or does
// something other than what the text says"; the GUI's save gate (plan F9)
// trusts that, so a false Error blocks a working script.
//
// Dynamic values (§10 F17). The engine substitutes ${name} in the fields
// Interpolable() lists (interp.go); anything else reaches the handler
// verbatim. A value that still carries a placeholder at authoring time is
// therefore one of two things, and the lint tells them apart:
//
//   - the field IS interpolable → the value is unknowable here, so every
//     value-checking rule (image path, region, duration, coordinate, label)
//     is SKIPPED and one `unresolved_template` Info is emitted in its place,
//     so the operator sees "not checked" rather than silence;
//   - the field is NOT interpolable → `uninterpolable` Error: the engine will
//     either refuse the document (an int field holding a string) or hand the
//     handler the literal placeholder.
//
// The syntax is ${name} (pkg/automation/eval.go's varRegex). "{{" is treated
// the same way: it is the spelling plan §8 writes, and a value containing it
// is equally not a literal template path.
//
// Lines. The diagnostics this file produces carry a Line only when a node tree
// is available (Check, which has a Source). Lint over a decoded Script cannot
// know where a field was written — and after any edit the caller re-runs Check
// on the NEW bytes, because Source.Encode's line numbers describe the text
// that function would produce, not the bytes it was handed.

// LintOptions tunes what Lint can say.
type LintOptions struct {
	// CaptureWidth is "the width you expect to run at": the number the GUI's
	// scale card lets the operator type (plan §7), and the same figure
	// AGENTS.md quotes for the scrcpy mirror (372). 0 means "unknown", and
	// then no scale rule can be judged — the engine itself matches at 1:1
	// until it has grabbed a frame.
	CaptureWidth int
	// ResolveImages turns on the two rules that need the filesystem: the
	// template-exists check and the natural-size read the scale chips need.
	// Off, an image path is reported as unverified (Info) instead of missing.
	ResolveImages bool
	// FileName labels the diagnostics: when non-empty it prefixes every Path
	// this package's lint produces ("Auto_Save_Shopee.yaml:steps[0].region"),
	// so a Problems dock that merges several files can say which one a row
	// came from. It never affects Ref, which is what the GUI selects by.
	FileName string
}

// label is the file-name prefix described on LintOptions.
func (o LintOptions) label(p string) string {
	if o.FileName == "" || p == "" {
		return p
	}
	return o.FileName + ":" + p
}

// Lint checks a decoded script. It does not validate it: run ValidateScript
// (or Check, which runs both) for the refusals the engine would actually
// raise. baseDir is the directory relative template paths resolve against —
// the script's own directory, which is what LoadScript returns
// (pkg/autodsl/scripts.go) and what the engine stores in ExecContext.ScriptDir.
//
// The order of the returned diagnostics is the walk order: the top-level list
// in document order (a step's own findings before its children's, `steps`
// before `else`), then the function bodies in sorted name order. That is
// Walk/Rows order, so a caller that has a Source can interleave these with
// Rows' rows by Ref (Check does exactly that).
func Lint(s Script, baseDir string, opts LintOptions) Diagnostics {
	c := newLinter(s, baseDir, opts, nil)
	c.run(Flatten(s))
	return c.out
}

// linter carries one pass over one script.
type linter struct {
	s       Script
	baseDir string
	opts    LintOptions
	src     *Source // nil on the plain-Script path (Lint); set by Check

	out Diagnostics
	// scopes is the label stack: innermost list last, exactly the order the
	// engine's GotoError propagates (engine.go:101-118 searches the current
	// list, then returns the error for the enclosing list to try).
	scopes []labelScope
	// backend is the normalised target type, "" when the script did not name
	// one (which the engine reads as x11).
	backend      string
	backendKnown bool
	// sizeCache keeps one header read per resolved template path.
	sizeCache map[string]cachedSize
	// noted deduplicates unresolved_template per (Ref, field).
	noted map[string]bool
	// rowsByRef orders the output by Rows when Check supplies the row list.
	rowsByRef map[string]int
}

type cachedSize struct {
	w int // 0 = the header could not be read (the negative result is cached too)
}

// labelScope is one step list's labels: name → FIRST index carrying it,
// because that is the step a `goto` reaches (engine.go breaks on the first
// match), which is what makes a second one `duplicate_label`.
type labelScope struct {
	fn     string
	steps  []*Step // the list this scope was built from, same indices as labels
	labels map[string]int
}

func newLinter(s Script, baseDir string, opts LintOptions, src *Source) *linter {
	c := &linter{
		s:         s,
		baseDir:   baseDir,
		opts:      opts,
		src:       src,
		sizeCache: map[string]cachedSize{},
		noted:     map[string]bool{},
	}
	if s.Target != nil {
		c.backend, c.backendKnown = normaliseTargetType(s.Target.Type)
	}
	return c
}

func (c *linter) run(order []Ref) {
	c.rowsByRef = map[string]int{}
	for i, r := range order {
		c.rowsByRef[r.String()] = i
	}
	// Script-level rules first: they are the ones that decide whether the
	// step-level ones can be believed.
	c.lintTarget()

	c.lintList(c.s.Steps, Ref{}, BranchSteps, nil, "")
	names := make([]string, 0, len(c.s.Functions))
	for name := range c.s.Functions {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		// A function body is a separate root: the engine runs it through
		// runNested, so its labels are visible only to itself and to whatever
		// propagates OUT to the caller's list (see gotoLabel).
		c.lintList(c.s.Functions[name], Ref{Fn: name}, BranchSteps, nil, name)
	}
}

// lintList walks one step list, with its labels in scope for its own steps and
// every step's findings emitted before its children's (Rows order).
//
// With a node tree (Check) the list that is walked is the NODE sequence, not the
// decoded slice: a step the decoder dropped shifts every later sibling by one
// (review K2), and a lint finding on the shifted Ref would point the GUI at the
// wrong row. The node list is the same list Rows numbers, so the two agree by
// construction; an entry that will not decode is skipped (Rows already named it).
func (c *linter) lintList(decoded []Step, parent Ref, branch Branch, context []string, fn string) {
	steps := c.listSteps(decoded, parent, branch, fn)
	scope := labelScope{fn: fn, steps: steps, labels: map[string]int{}}
	dup := map[int]string{}
	for _, i := range stepIndexes(steps) {
		st := steps[i]
		if st.Label == "" {
			continue
		}
		if _, seen := scope.labels[st.Label]; seen {
			dup[i] = st.Label
			continue
		}
		scope.labels[st.Label] = i
	}
	c.scopes = append(c.scopes, scope)
	for _, i := range stepIndexes(steps) {
		st := steps[i]
		r := parent.Child(i, branch)
		if label, bad := dup[i]; bad {
			c.duplicateLabel(label, r, context, i)
		}
		c.lintStep(*st, r, context, i, fn)
		for _, b := range []Branch{BranchSteps, BranchElse} {
			sub := c.listSteps(childList(*st, b), r, b, fn)
			if len(sub) == 0 {
				continue
			}
			c.lintList(childList(*st, b), r, b, childContext(context, actionName(*st)+" "+branchName(b)), fn)
		}
	}
	c.scopes = c.scopes[:len(c.scopes)-1]
}

// listSteps is the list to walk: the decoded slice as []*Step on the plain
// path, the node sequence's entries when a Source is available.
func (c *linter) listSteps(decoded []Step, parent Ref, branch Branch, fn string) []*Step {
	var seq *yaml.Node
	if c.src != nil {
		seq = c.listNode(parent, branch, fn)
	}
	if seq == nil || seq.Kind != yaml.SequenceNode {
		out := make([]*Step, len(decoded))
		for i := range decoded {
			cp := decoded[i]
			out[i] = &cp
		}
		return out
	}
	out := make([]*Step, len(seq.Content))
	for i, entry := range seq.Content {
		var st Step
		if err := entry.Decode(&st); err != nil {
			// A *yaml.TypeError is a PARTIAL decode (F31): the row is still
			// addressable (Rows lists it), and the fields that did decode are
			// exactly what the Script shows, so the lint checks those and
			// Decode has already said the rest. Anything else — the duplicate
			// key that makes yaml refuse the whole step, a non-mapping entry —
			// is Rows' undecodable_step, and the lint stays off it.
			var te *yaml.TypeError
			if !errors.As(err, &te) {
				continue
			}
			out[i] = &st
			continue
		}
		cp := st
		out[i] = &cp
	}
	return out
}

// listNode finds the sequence node behind one list, or nil when the tree has
// nothing to walk there.
func (c *linter) listNode(parent Ref, branch Branch, fn string) *yaml.Node {
	root := c.src.root()
	if len(parent.Hops) == 0 {
		if fn != "" {
			fns := mapValue(root, "functions")
			if fns == nil || fns.Kind != yaml.MappingNode {
				return nil
			}
			return mapValue(fns, fn)
		}
		return mapValue(root, "steps")
	}
	n, err := c.src.StepNode(parent)
	if err != nil || n == nil {
		return nil
	}
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	sub, _ := branchListNode(n, branch)
	return sub
}

// stepIndexes lists the decodable positions of a possibly-gapped list, in
// order (a nil entry is a step the decoder refused).
func stepIndexes(steps []*Step) []int {
	out := make([]int, 0, len(steps))
	for i, st := range steps {
		if st == nil {
			continue
		}
		out = append(out, i)
	}
	return out
}

func actionName(st Step) string {
	a := strings.ToLower(strings.TrimSpace(st.Action))
	if a == "" {
		return "step"
	}
	return a
}

// ---------------------------------------------------------------- find a label

// gotoLabel answers "would this target resolve at run time" the way
// engine.go:101-118 does: search the current list, then each enclosing list,
// and stop at the first hit — which is also why labelOwner reads the same
// stack in the same order.
func (c *linter) gotoLabel(target string) bool {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if _, ok := c.scopes[i].labels[target]; ok {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- one step

func (c *linter) lintStep(st Step, r Ref, context []string, idx int, fn string) {
	// The interpolation scan runs first: an `uninterpolable` placeholder is the
	// reason a later "not checked" note exists.
	c.interpolationScan(st, r, context, idx)

	if strings.EqualFold(st.Action, "goto") {
		c.lintGoto(st, r, context, idx)
	}
	c.lintDisabled(st, r, context, idx)
	c.lintImage(st, r, context, idx)
	c.lintRegion(st, r, context, idx)
	c.lintDurations(st, r, context, idx)
	c.lintCoords(st, r, context, idx)
	c.lintBranches(st, r, context, idx)
	c.lintTerminator(st, r, context, idx, fn)
	c.lintX11(st, r, context, idx)
}

// ---------------------------------------------------------------- diagnostics

func (c *linter) add(sev Severity, code string, r Ref, idx int, context []string, field, msg, hint string) {
	d := Diagnostic{
		Severity:  sev,
		Code:      code,
		Ref:       r,
		ListIndex: idx,
		Path:      c.opts.label(pathOf(r, field)),
		Field:     field,
		Message:   msg,
		Hint:      hint,
		Context:   context,
	}
	if c.src != nil {
		if n := c.src.FieldNode(r, field); n != nil {
			d.Line, d.Column = n.Line, n.Column
		} else if l := c.src.LineOf(r); l > 0 {
			d.Line = l
		}
	}
	c.out = append(c.out, d)
}

// noteDynamic suppresses a value-checking rule for a field whose value still
// carries a placeholder, and says so once per (Ref, field) (§10 F17). It
// returns true when the caller must skip the rule.
func (c *linter) noteDynamic(st Step, field string, r Ref, context []string, idx int) bool {
	if !dynamicWire(st, field) {
		return false
	}
	if !interpolableWire(field) {
		return false // interpolationScan already called this uninterpolable
	}
	key := r.String() + "\x00" + field
	if c.noted[key] {
		return true
	}
	c.noted[key] = true
	c.add(SeverityInfo, CodeUnresolvedTemplate, r, idx, context, field,
		fmt.Sprintf("%s is built at run time from ${…}, so the %s check could not be made here", field, c.ruleName(field)),
		"check the variable's value (or the script that sets it) — the engine substitutes it just before the step runs")
	return true
}

func (c *linter) ruleName(field string) string {
	switch field {
	case "image", "target":
		return "template-path"
	case "region":
		return "region"
	case "duration", "timeout", "wait_timeout", "click_gap", "delay":
		return "duration"
	case "x", "y", "x2", "y2":
		return "coordinate"
	case "label":
		return "label"
	}
	return "value"
}

// interpolationScan reports every placeholder the engine will NOT substitute
// (§5-D6's other half): `scale_ref: "${w}"` cannot decode, `button: "${b}"`
// reaches runClick as five literal characters.
//
// `value` and `args` are excluded on purpose: a `var` step's value and a
// `call` step's arguments go through evaluateValue, which calls Interpolate
// itself (eval.go), so they are dynamic by design even though InterpolateStep
// never touches them.
// `comment` is excluded because the engine reads NOTHING from it: a note that
// quotes a `${placeholder}` as prose must not become an Error.
var dynamicScanExcluded = map[string]bool{"value": true, "args": true, "comment": true}

func (c *linter) interpolationScan(st Step, r Ref, context []string, idx int) {
	t := reflect.TypeOf(st)
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" || dynamicScanExcluded[name] {
			continue
		}
		s, ok := stringWire(st, name)
		if !ok || !isDynamicValue(s) {
			continue
		}
		if interpolableWire(name) {
			continue // the engine substitutes it; nothing to say
		}
		c.add(SeverityError, CodeUninterpolable, r, idx, context, name,
			fmt.Sprintf("%s: %q carries a placeholder, but the engine never substitutes %s", name, s, name),
			fmt.Sprintf("InterpolateStep substitutes only the fields Interpolable() lists; %s reaches its handler verbatim (or, for a number, does not decode at all)", name))
	}
}

// ---------------------------------------------------------------- goto / labels

func (c *linter) lintGoto(st Step, r Ref, context []string, idx int) {
	target := st.Target
	if target == "" {
		return // missing_required already says the step needs a target
	}
	if c.noteDynamic(st, "target", r, context, idx) {
		return
	}
	if c.gotoLabel(target) {
		// F14: the label exists but the step it names is disabled.
		if owner, ok := c.labelOwner(target); ok && stepDisabled(owner) {
			c.add(SeverityWarning, CodeGotoIntoDisabled, r, idx, context, "target",
				fmt.Sprintf("goto %q targets a step with `enabled: false`", target),
				"the engine jumps to it and resumes at the NEXT step, and the trace records the visit as a success (§5-D4's accepted consequence)")
		}
		return
	}
	if fn := c.currentFn(); fn == "" {
		c.add(SeverityError, CodeDanglingGoto, r, idx, context, "target",
			fmt.Sprintf("goto %q names no label in this list or any enclosing list", target),
			"the engine's search is local-first-then-outwards (engine.go), so a label in the top-level list IS reachable from inside a loop; nothing here is — the run stops with goto_target_not_found")
		return
	}
	// A function body: its labels are its own, and a miss PROPAGATES to the
	// caller's list at run time — which the lint cannot know statically,
	// because any number of call sites may name this function.
	c.add(SeverityWarning, CodeDanglingGoto, r, idx, context, "target",
		fmt.Sprintf("goto %q names no label inside function %q", target, c.currentFn()),
		"a goto the function's own list cannot answer propagates to the CALLER's list, so this is only dangling if no call site defines it — the lint sees one function at a time")
}

// labelOwner returns the step a label in the CURRENT scopes resolves to, for
// the disabled-target rule. It is only called after gotoLabel succeeded.
func (c *linter) labelOwner(target string) (Step, bool) {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		idx, ok := c.scopes[i].labels[target]
		if !ok {
			continue
		}
		steps := c.scopes[i].steps
		if idx < len(steps) && steps[idx] != nil {
			return *steps[idx], true
		}
	}
	return Step{}, false
}

func (c *linter) duplicateLabel(label string, r Ref, context []string, idx int) {
	c.add(SeverityWarning, CodeDuplicateLabel, r, idx, context, "label",
		fmt.Sprintf("label %q appears twice in the same list", label),
		"the engine takes the FIRST one (engine.go breaks on the first match), so this step is unreachable by goto")
}

// gotoIntoDisabled / disabled_step support.
//
// stepDisabled is the shared predicate of the pair. The field landed in plan
// step 11 (§5-D4); pkg/automation/engine.go's executeStepWithControl is the
// executor these messages describe.
func stepDisabled(st Step) bool {
	return st.Enabled != nil && !*st.Enabled
}

// lintDisabled is the second half of the step-11 pair: a step that says
// `enabled: false` is worth an Info in its own right (the sequence pane greys
// the row; the Problems dock should say why nothing runs).
func (c *linter) lintDisabled(st Step, r Ref, context []string, idx int) {
	if !stepDisabled(st) {
		return
	}
	c.add(SeverityInfo, CodeDisabledStep, r, idx, context, "enabled",
		fmt.Sprintf("this %s step is disabled", actionName(st)),
		"the engine skips it; a goto to its label still resolves (see goto_into_disabled)")
}

// ---------------------------------------------------------------- images / scale

// imageBearing reports the template path a step would hand the matcher, and
// whether it hands one at all. The precedence is the handlers', not a guess:
//
//   - find_image: step.Image only (actions.go:918-925 — `target` is NOT an
//     alias there, and the catalog does not document it as one);
//   - if_found: image, then target (engine.go:241-252), and only when
//     find/type is "image";
//   - wait_until: image, then target (actions.go:1426-1431), and only when
//     wait_for is "image".
//
// ocr/find_text are NOT image-bearing: their `target`/`text` are OCR needles
// (actions.go:995-997, 1064-1067), so treating them as a path would invent a
// missing file for a perfectly good search string.
func imageBearing(st Step) (path string, bearing bool) {
	switch strings.ToLower(strings.TrimSpace(st.Action)) {
	case "find_image":
		return st.Image, true
	case "if_found":
		if !strings.EqualFold(firstNonEmpty(st.Find, st.Type), "image") {
			return "", false
		}
		return firstNonEmpty(st.Image, st.Target), true
	case "wait_until":
		if !strings.EqualFold(st.WaitFor, "image") {
			return "", false
		}
		return firstNonEmpty(st.Image, st.Target), true
	}
	return "", false
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c *linter) lintImage(st Step, r Ref, context []string, idx int) {
	path, bearing := imageBearing(st)
	if !bearing {
		return
	}
	if path == "" {
		return // missing_required / need_at_least_one already name the field
	}
	which := "image"
	if st.Image == "" {
		which = "target"
	}

	// The scale chips need the step and the expected capture width only, so
	// they are judged even when the file itself cannot be (a dynamic path, a
	// path outside the script directory, ResolveImages off). naturalW stays 0
	// in those cases, which CheckScale reads as "no fit verdict available".
	if isDynamicValue(path) {
		c.noteDynamic(st, which, r, context, idx)
		c.lintScaleFields(st, r, context, idx, path, 0)
		return
	}

	abs, inside := templateInDir(c.baseDir, path)
	if !inside {
		// F19: nothing outside baseDir is touched, and an absolute path is
		// legal at run time (decodeTemplate uses it as written), so the lint
		// says "not checked", never "missing".
		c.add(SeverityInfo, CodeMissingImage, r, idx, context, which,
			fmt.Sprintf("template %q is not under the script directory, so it was not checked", path),
			"the engine resolves an absolute path (or one outside the script dir) as written; move it under "+c.dirLabel()+" to have it verified")
		c.lintScaleFields(st, r, context, idx, path, 0)
		return
	}
	if !c.opts.ResolveImages {
		// Nothing was statted, so nothing may be claimed about the file.
		c.lintScaleFields(st, r, context, idx, path, 0)
		return
	}
	if _, err := os.Stat(abs); err != nil {
		hint := "the engine fails the step with \"failed to open template image\" the first time it reaches this step"
		if c.s.Target != nil {
			hint += "; ScriptDir is the script's own directory, which is what baseDir is here"
		}
		c.add(SeverityError, CodeMissingImage, r, idx, context, which,
			fmt.Sprintf("template %q does not exist under %s", path, c.dirLabel()), hint)
		// The scale chips are facts about the STEP, not the file, so they are
		// still worth saying — without a natural width, which is the one
		// judgement that needs the file.
		c.lintScaleFields(st, r, context, idx, path, 0)
		return
	}

	c.lintScaleFields(st, r, context, idx, path, c.templateWidth(abs))
}

func (c *linter) dirLabel() string {
	if c.baseDir == "" {
		return "(no script directory)"
	}
	return c.baseDir
}

// templateWidth is the cached TemplateNaturalSize the scale rules need: the
// WIDTH, or 0 when the header could not be read (which costs the fit rule and
// the readability chip, never the band). The height is deliberately dropped:
// no rule in this file judges it, and the engine's own step-level refusal is
// width-only (its per-axis fit check happens against the region, which the
// lint cannot resolve).
func (c *linter) templateWidth(abs string) int {
	if v, ok := c.sizeCache[abs]; ok {
		return v.w
	}
	w, _, err := TemplateNaturalSize(abs)
	if err != nil {
		w = 0
	}
	c.sizeCache[abs] = cachedSize{w: w}
	return w
}

// lintScaleFields is the three-chip scale card for one image-bearing step.
// `pathIn` is the template path as written, used only to word the message;
// naturalW is the file's declared width (0 when the file could not be read,
// which costs the fit rule and the readability chip, never the band).
func (c *linter) lintScaleFields(st Step, r Ref, context []string, idx int, pathIn string, naturalW int) {
	if st.ScaleRef == 0 && !c.dynamicNode(r, "scale_ref") {
		if st.AutoScale {
			// The 1:1 wording would be a lie: with auto_scale the frame is searched at a
			// ladder of sizes, which is the other way to survive an unknown crop size.
			return
		}
		c.add(SeverityInfo, CodeScaleNoRef, r, idx, context, "scale_ref",
			"no scale_ref: this template is matched at 1:1 against the frame it sees",
			"AGENTS.md: scale_ref is the width of the frame the crop was taken from (the crop's SOURCE frame, measured against the WHOLE capture, not a region) — set it and the matcher resamples the template to the frame it searches; `auto_scale: true` is the version for a crop whose size you do not know")
	}
	if c.opts.CaptureWidth <= 0 {
		return // nothing to judge the factor against
	}
	v := CheckScale(st.ScaleRef, naturalW, c.opts.CaptureWidth)
	if v.Band == "out" {
		msg := fmt.Sprintf("scale_ref %d against a %d px capture means resampling x%.3f, outside %.2f..%.2f",
			st.ScaleRef, c.opts.CaptureWidth, v.Factor, PlausibleScaleMin, PlausibleScaleMax)
		if v.RenderedW > c.opts.CaptureWidth && v.Factor >= PlausibleScaleMin && v.Factor <= PlausibleScaleMax {
			msg = fmt.Sprintf("template %q resampled x%.3f is %d px wide, over the %d px capture",
				pathIn, v.Factor, v.RenderedW, c.opts.CaptureWidth)
		}
		hint := v.Reason
		if naturalW <= 0 {
			hint += "; the natural width is unknown, so only the factor band was judged"
		} else {
			hint += "; a region: makes the searched frame SMALLER than the capture, never larger"
		}
		c.add(SeverityError, CodeScaleOutOfBand, r, idx, context, "scale_ref", msg, hint)
		return
	}
	// The heuristic chip (see consts.go: the engine has no such floor).
	if naturalW > 0 && v.RenderedW < MinTemplateWidth {
		c.add(SeverityInfo, CodeScaleTooSmall, r, idx, context, "scale_ref",
			fmt.Sprintf("scale_ref %d renders this %d px template %d px wide, under the %d px the lint considers readable",
				st.ScaleRef, naturalW, v.RenderedW, MinTemplateWidth),
			fmt.Sprintf("heuristic, not an engine rule (%s only refuses a template that cannot fit the frame): a sub-%d px crop carries little structure, so a high threshold means little", engineTemplateScale, MinTemplateWidth))
	}
}

// dynamicNode reports whether a field's node still holds a placeholder. Only
// answerable with a node tree; the plain-Script path says "no" and lets the
// rule run (an int field cannot hold a placeholder in a decoded Script at
// all — the decode would have failed, and Check reports that as type_error).
func (c *linter) dynamicNode(r Ref, field string) bool {
	if c.src == nil {
		return false
	}
	n := c.src.FieldNode(r, field)
	if n == nil {
		return false
	}
	if n.Kind == yaml.ScalarNode {
		return isDynamicValue(n.Value)
	}
	return false
}

// ---------------------------------------------------------------- region

// regionReaders are the actions that hand step.Region to the poller (the site
// that refuses a bad region): find_image/find_text/ocr (poller.step at
// actions.go:943/1018/1094), if_found (engine.go:371), screenshot
// (actions.go:1243 → screen.go:65) and wait_until for the SCREEN conditions
// only (actions.go:1510; waitUntilWindow never looks at it). An action not in
// this set ignores `region` — keys.go calls that ignored_field, and a bad
// value there is not an engine failure.
func regionReaders(st Step) bool {
	switch strings.ToLower(strings.TrimSpace(st.Action)) {
	case "find_image", "find_text", "ocr", "if_found", "screenshot":
		return true
	case "wait_until":
		switch strings.ToLower(st.WaitFor) {
		case "image", "text", "pixel":
			return true
		}
	}
	return false
}

func (c *linter) lintRegion(st Step, r Ref, context []string, idx int) {
	if st.Region == "" || !regionReaders(st) {
		return
	}
	if isDynamicValue(st.Region) {
		c.noteDynamic(st, "region", r, context, idx)
		return
	}
	reg, err := ParseRegionSyntax(st.Region)
	if err != nil {
		c.add(SeverityError, CodeBadRegion, r, idx, context, "region",
			fmt.Sprintf("region %q is not a region: %v", st.Region, err),
			"the engine refuses it on the first poll (poll.go's \"invalid region\"), which fails the step at once instead of costing the timeout; only the SYNTAX and a non-positive extent are checkable here — whether the box intersects the frame needs the capture (plan F18)")
		return
	}
	if !reg.Shorthand && (reg.W <= 0 || reg.H <= 0) {
		c.add(SeverityError, CodeBadRegion, r, idx, context, "region",
			fmt.Sprintf("region %q has a non-positive extent %dx%d", st.Region, reg.W, reg.H),
			"finder.go's ParseRegion refuses a zero/negative width or height before the search starts; intersection with the capture is NOT checked here — that needs the frame (plan F18)")
	}
}

// ---------------------------------------------------------------- durations

// strictDurationSites are the (action, field) pairs whose parse failure the
// ENGINE returns as the step's error. Everything else that reads a duration
// swallows the parse error and keeps its default — measured at
// actions.go:501 (drag.duration), :572 (type.delay), :671 (run.timeout),
// :932/:1001/:1074 (find_image/find_text/ocr.timeout), engine.go:264/470-477
// (if_found/if_window wait_timeout, if_window timeout) — and a value the engine
// tolerates must never fire, so those sites are deliberately absent.
var strictDurationSites = map[string]string{
	"wait.duration":      "runWait returns \"invalid wait duration\"",
	"click.click_gap":    "runClick returns \"invalid click_gap\"",
	"wait_until.timeout": "runWaitUntil returns \"invalid timeout\"",
}

func (c *linter) lintDurations(st Step, r Ref, context []string, idx int) {
	a := strings.ToLower(strings.TrimSpace(st.Action))
	for _, field := range []string{"duration", "timeout", "click_gap"} {
		site, strict := strictDurationSites[a+"."+field]
		if !strict {
			continue
		}
		val, ok := stepStringField(st, field)
		if !ok || val == "" {
			continue // empty means the engine's default, which is always parseable
		}
		if isDynamicValue(val) {
			c.noteDynamic(st, field, r, context, idx)
			continue
		}
		// The engine's own parse, called with the engine's own argument: there
		// is no restatement here to drift from. time.ParseDuration accepts
		// "0s", negative values and compound units ("1h30m") exactly as it does
		// here, and refuses a bare "100" exactly as it does here.
		if _, err := time.ParseDuration(val); err != nil {
			c.add(SeverityError, CodeBadDuration, r, idx, context, field,
				fmt.Sprintf("%s %q is not a duration: %v", field, val, err),
				site+" at run time; a Go duration needs a unit (500ms, 2s, 1m30s)")
		}
	}
}

// ---------------------------------------------------------------- coordinates

// coordReaders names, per action, the coordinate fields the handler passes to
// getIntField (eval.go). An action that ignores x never fails on a bad one —
// keys.go's ignored_field is the honest finding there.
var coordReaders = map[string][]string{
	"click":    {"x", "y"},
	"move":     {"x", "y"},
	"hold":     {"x", "y"},
	"release":  {"x", "y"},
	"drag":     {"x", "y", "x2", "y2"},
	"scroll":   {"x", "y"},
	"if_pixel": {"x", "y"},
}

func coordFields(st Step) []string {
	a := strings.ToLower(strings.TrimSpace(st.Action))
	if a == "wait_until" {
		// waitUntilScreen reads x/y only for the pixel condition
		// (actions.go:1472-1474); image/text never look.
		if strings.EqualFold(st.WaitFor, "pixel") {
			return []string{"x", "y"}
		}
		return nil
	}
	return coordReaders[a]
}

func (c *linter) lintCoords(st Step, r Ref, context []string, idx int) {
	for _, field := range coordFields(st) {
		val, ok := stringOrAnyWire(st, field)
		if !ok || val == nil {
			continue
		}
		switch v := val.(type) {
		case int, float64, int64, uint64, int32, uint32:
			continue // the decoder's numeric forms are what getIntField wants
		case bool:
			c.add(SeverityError, CodeBadCoord, r, idx, context, field,
				fmt.Sprintf("%s: %v is a boolean, not a coordinate", field, v),
				"getIntField falls back to -1, which means \"the previous match\" — the step clicks something else than it says")
		case string:
			if isDynamicValue(v) {
				c.noteDynamic(st, field, r, context, idx)
				continue
			}
			// getIntField's own acceptance test: Interpolate (a no-op on a
			// literal), then fmt.Sscan into a float. A quoted "120" is fine,
			// and so is anything the interpolation could become — which is why
			// the dynamic case above is skipped rather than judged.
			var f float64
			if _, err := fmt.Sscan(strings.TrimSpace(v), &f); err == nil {
				continue
			}
			c.add(SeverityError, CodeBadCoord, r, idx, context, field,
				fmt.Sprintf("%s: %q is neither a number nor a ${…} string", field, v),
				"getIntField cannot read it, so the step falls back to the previous match (or is refused, for if_pixel/wait_until pixel, which demand both coordinates)")
		default:
			c.add(SeverityError, CodeBadCoord, r, idx, context, field,
				fmt.Sprintf("%s: %s is not a coordinate", field, describeWire(v)),
				"the field is interface{} only so a scalar coordinate can be written as a number or a ${…} string; a list or a mapping is never read")
		}
	}
}

// ---------------------------------------------------------------- branches

// branchOwners are the control-flow steps whose bodies the engine runs.
func branchOwners(a string) bool {
	switch a {
	case "loop", "if_found", "if_pixel", "if_window":
		return true
	}
	return false
}

// lintBranches reports a conditional or a loop that can run nothing: neither
// branch present, or a branch that is present but written empty.
//
// What is checked, exactly: with a node tree (Check) the two states are
// distinguished — BranchState (source.go) says whether `steps:`/`else:` is
// ABSENT or an EMPTY list, so `steps: []` next to a real `else:` is named as
// the explicit empty list it is. On the plain Script path the two are
// indistinguishable (both decode to a nil slice), so only the "neither branch
// has anything" case fires there; the Hint says which of the two the reader
// got. This asymmetry is deliberate: guessing "absent" for an empty list would
// print a wrong sentence about a right script.
func (c *linter) lintBranches(st Step, r Ref, context []string, idx int) {
	a := strings.ToLower(strings.TrimSpace(st.Action))
	if !branchOwners(a) {
		return
	}
	// step 11: a disabled step's branches are not worth reporting; the
	// disabled_step Info already names the row.
	if stepDisabled(st) {
		return
	}
	haveSteps, haveElse := len(st.Steps) > 0, len(st.Else) > 0
	if !haveSteps && !haveElse {
		c.add(SeverityWarning, CodeEmptyBranch, r, idx, context, "steps",
			fmt.Sprintf("%s has neither steps nor else: the engine runs nothing and continues", a),
			"a loop needs `steps:`; an if_* needs at least one of `steps:` (taken when the condition holds) and `else:`")
		return
	}
	for _, b := range []struct {
		branch  Branch
		name    string
		present bool
	}{{BranchSteps, "steps", haveSteps}, {BranchElse, "else", haveElse}} {
		if b.present {
			continue
		}
		if st, err := c.branchState(r, b.branch); err == nil && st == BranchEmpty {
			c.add(SeverityWarning, CodeEmptyBranch, r, idx, context, b.name,
				fmt.Sprintf("%s: is present but empty", b.name),
				"the branch is written as an empty list, so the engine runs nothing when it takes it")
		}
	}
}

// branchState asks the node tree; the plain path cannot tell absent from empty
// and reports an error so lintBranches stays quiet.
func (c *linter) branchState(r Ref, b Branch) (BranchState, error) {
	if c.src == nil {
		return BranchAbsent, fmt.Errorf("no node tree")
	}
	return c.src.BranchState(r, b)
}

// ---------------------------------------------------------------- loop pacing

// lintTerminator warns about a top-level `forever: true` loop with nothing in it
// that waits: the round never ends, so `automation-run --loop`'s between-rounds
// pause (automation_run.go's -between, default 5s) is never reached, and the
// only pacing left is the poller's own cadence — which a body without any
// capture step does not even use.
func (c *linter) lintTerminator(st Step, r Ref, context []string, idx int, fn string) {
	if fn != "" || r.Depth() != 1 {
		return // only the script's own top level (see the doc above)
	}
	if !strings.EqualFold(st.Action, "loop") || !st.Forever {
		return
	}
	if hasPacer(st.Steps) {
		return
	}
	c.add(SeverityWarning, CodeNoTerminator, r, idx, context, "forever",
		"a forever loop with no wait or wait_until inside spins without pacing",
		"automation-run --loop pauses -between ROUNDS, but a `forever: true` body never returns to end a round (AGENTS.md's dev-loop note is about the same trap); add a `wait` or a `wait_until` to the body, or a `wait_timeout` to its condition")
}

// hasPacer looks for a step that yields the CPU — anywhere in the subtree,
// because a paced step at any depth paces the round.
func hasPacer(steps []Step) bool {
	for _, st := range steps {
		switch strings.ToLower(st.Action) {
		case "wait", "wait_until":
			return true
		case "if_found", "if_pixel", "if_window":
			// Their own poll (wait_timeout) is a bounded wait when it is set, and
			// a single probe when it is not; only the latter is un-paced, and the
			// loop body is what decides, so keep looking.
		}
		if hasPacer(st.Steps) || hasPacer(st.Else) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- x11 / target

// targetAliases mirrors pkg/target's non-canonical spellings
// (target.go's aliasTypeOrder and backendTypes). autodsl cannot import
// pkg/target, so this is a hand-kept mirror like TargetTypeNames — and, like
// it, drift is caught in the ROOT module:
// TestTargetTypeAliasesMatchTargetPkg compares both lists against
// target.AliasedTypes(). Without that mirror the lint would have to call
// `type: android` — a spelling the engine accepts and maps to adb — an error.
var targetAliases = map[string]string{
	"android":        "adb",
	"ios":            "wda",
	"scrcpy":         "adb",
	"virtualdisplay": "vfb",
	"local":          "x11",
	"xvfb":           "vfb",
}

// normaliseTargetType is target.NormalizeType's table (case- and
// space-insensitive; "" is x11). known is false for anything the engine would
// refuse, which is target_type's finding, not a basis for any other rule.
func normaliseTargetType(s string) (canon string, known bool) {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return "x11", true
	}
	for _, name := range TargetTypeNames() {
		if t == name {
			return t, true
		}
	}
	if canon, ok := targetAliases[t]; ok {
		return canon, true
	}
	return "", false
}

// hasXWindows is target.HasXWindows: x11 obviously, vfb because the engine's
// x11ctx() unwraps it (so window actions work there too).
func hasXWindows(canon string) bool {
	return canon == "x11" || canon == "vfb"
}

func (c *linter) lintTarget() {
	if c.s.Target == nil {
		return
	}
	t := c.s.Target.Type
	if strings.TrimSpace(t) == "" {
		return // the engine's own default is x11 (backendTypes[""])
	}
	if isDynamicValue(t) {
		// target.type is NOT interpolable: the generic scan cannot see it
		// (it walks Step fields), so say it here.
		c.addScriptLevel(CodeUninterpolable, "target.type",
			fmt.Sprintf("target.type %q carries a placeholder, but the engine never substitutes it", t),
			"InterpolateStep walks a Step, not the script's target block; the type must be a literal name")
		return
	}
	if _, known := normaliseTargetType(t); known {
		return
	}
	c.addScriptLevel(CodeTargetType, "target.type",
		fmt.Sprintf("target.type %q is not a backend the engine can build", t),
		fmt.Sprintf("canonical names: %s; aliases the engine also accepts: %s (pkg/target's NormalizeType is the authority)",
			strings.Join(TargetTypeNames(), ", "), strings.Join(sortedAliases(), ", ")))
}

// TargetTypeAliases returns the non-canonical spellings the engine accepts, in
// sorted order: the mirror of pkg/target's aliasTypeOrder / backendTypes that
// normaliseTargetType uses. It is exported for one reason — the root module's
// TestTargetTypeAliasesMatchTargetPkg compares it against
// target.AliasedTypes(), which is the PROOF this mirror is allowed to be (a
// wrong alias here would either refuse a working script or accept a broken
// one). The order is sorted rather than pkg/target's display order because
// the lint only ever looks a name up.
func TargetTypeAliases() []string { return sortedAliases() }

// CanonicalTargetType is the exported face of normaliseTargetType: the GUI's
// target.type select offers TargetTypeNames() plus TargetTypeAliases() and
// must write back the CANONICAL spelling (the engine normalises, the file
// should not carry the drift). known is false for a name the engine refuses —
// the same answer lintTarget's target_type finding gives.
func CanonicalTargetType(s string) (canon string, known bool) {
	return normaliseTargetType(s)
}

func sortedAliases() []string {
	out := make([]string, 0, len(targetAliases))
	for a := range targetAliases {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// addScriptLevel is the Ref-less case: a finding about the document, so it
// carries no hop chain and LegacyStepIndex stays -1.
func (c *linter) addScriptLevel(code, field, msg, hint string) {
	c.out = append(c.out, Diagnostic{
		Severity:  SeverityError,
		Code:      code,
		ListIndex: -1,
		Path:      c.opts.label(field),
		Field:     field,
		Message:   msg,
		Hint:      hint,
	})
}

// lintX11 refuses the actions whose handler demands an X display on a backend
// that has none. The engine's refusals are literal:
//
//	window / window_state: "… needs an x11 or vfb backend; this run targets %q"
//	if_window:             engine.go's ctx.x11ctx() == nil branch
//	wait_until window*:    actions.go's waitUntilWindow, same branch
//
// The action set comes from the catalog's X11Only flag (§5-D6: the table the
// engine already owns), plus the two wait_for values that need a lookup.
func (c *linter) lintX11(st Step, r Ref, context []string, idx int) {
	if !c.backendKnown || hasXWindows(c.backend) {
		return
	}
	a := strings.ToLower(strings.TrimSpace(st.Action))
	x11Only := false
	if spec, ok := ActionSpecFor(a); ok && spec.X11Only {
		x11Only = true
	}
	if a == "wait_until" {
		switch strings.ToLower(st.WaitFor) {
		case "window", "window_gone":
			x11Only = true
		}
	}
	if !x11Only {
		return
	}
	c.add(SeverityError, CodeX11Only, r, idx, context, "action",
		fmt.Sprintf("%s needs an X display; this script targets %q", a, c.s.Target.Type),
		fmt.Sprintf("the engine refuses the step (\"%s needs an x11 or vfb backend; this run targets %q\"); the backends with X windows are x11 and vfb (pkg/target's HasXWindows)", a, c.backend))
}

// ---------------------------------------------------------------- helpers

// isDynamicValue reports whether a value still carries a placeholder. ${ is the
// engine's syntax (eval.go's varRegex); {{ is treated alike (plan §8's
// spelling) so a half-migrated value is never mistaken for a literal path.
func isDynamicValue(s string) bool {
	return strings.Contains(s, "${") || strings.Contains(s, "{{")
}

func dynamicWire(st Step, field string) bool {
	s, ok := stringWire(st, field)
	return ok && isDynamicValue(s)
}

// stringWire reads a string field's value by wire name.
func stringWire(st Step, field string) (string, bool) {
	v := stepFieldValue(st, field)
	if !v.IsValid() {
		return "", false
	}
	switch v.Kind() {
	case reflect.String:
		return v.String(), true
	case reflect.Interface:
		if v.IsNil() {
			return "", false
		}
		s, ok := v.Interface().(string)
		return s, ok
	}
	return "", false
}

// stringOrAnyWire reads any field's value, unwrapping the interface{}.
func stringOrAnyWire(st Step, field string) (interface{}, bool) {
	v := stepFieldValue(st, field)
	if !v.IsValid() {
		return nil, false
	}
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, true
		}
		return v.Interface(), true
	}
	return v.Interface(), true
}

func describeWire(v interface{}) string {
	switch v.(type) {
	case []interface{}:
		return "a list"
	case map[string]interface{}:
		return "a mapping"
	default:
		return fmt.Sprintf("%T value %v", v, v)
	}
}

// currentFn names the function body the walk is inside ("" for the script's own
// list). It is the innermost scope's root, which is the same thing.
func (c *linter) currentFn() string {
	if len(c.scopes) == 0 {
		return ""
	}
	return c.scopes[len(c.scopes)-1].fn
}

// ============================================================ Check

// Check is the editor's one call: bytes in, everything worth saying out.
//
// It runs, in this order and with this output order (documented because the
// Problems dock shows the list top-to-bottom and a save gate reads its first
// entry):
//
//  1. Parse and Decode findings — a yaml syntax error is returned as the
//     error (nothing else can be said), a multi_document as a fatal
//     diagnostic plus the error; everything the node tree produced
//     (type_error, duplicate_key, unknown_key/ignored_field/alias_conflict
//     from StrictKeys, the script-level key typos, undecodable_step from
//     Rows) follows, in document order (line number, then the order the
//     rules produced them);
//  2. ValidateScript — the engine's own refusals, in Rows order;
//  3. Lint — this file's rules, in Rows order.
//
// The Script is returned whenever it could be produced, INCLUDING next to a
// `type_error`: yaml.v3's partial decode keeps every field it could read
// (plan F31), so the caller shows the half-decoded document rather than a
// blank pane. Only a Parse failure — where there is no tree to show — comes
// back with an empty Script and a non-nil error.
//
// Lines: the diagnostics carry the lines of SRC AS GIVEN (Parse keeps the
// parser's line numbers, and nothing here rewrites the tree). They are valid
// for those bytes only. After an edit the caller re-runs Check on the NEW
// bytes from Source.Encode — Encode's output is what the next Check's lines
// will describe, and the two agree because both come from the same tree.
//
// baseDir and opts mean exactly what they mean for Lint.
func Check(src []byte, baseDir string, opts LintOptions) (Script, Diagnostics, error) {
	s, parseDiags, err := Parse(src)
	if err != nil {
		return Script{}, parseDiags, err
	}
	script, decodeDiags := s.Decode()
	// K2: Rows is the ONLY row source. It is what orders and filters the two
	// later groups, and the rows it refuses come back as undecodable_step
	// diagnostics instead of silently vanishing from the sequence.
	rows, rowDiags := s.Rows(script)

	validation := ValidateScript(script)
	// K2, the mirror image: ValidateScript sees only the decoded Script, whose
	// lists SHIFT when the decoder dropped a step, so its positional Refs name
	// the wrong ROW once the node list and the decoded list disagree. Rows is
	// the authority (it is what the sequence pane renders), so the findings are
	// translated onto Rows' Refs before their lines are looked up.
	validation = remapToRows(validation, rows)
	for i := range validation {
		if validation[i].Line == 0 && len(validation[i].Ref.Hops) > 0 {
			validation[i].Line = s.LineOf(validation[i].Ref)
		}
	}

	l := newLinter(script, baseDir, opts, s)
	l.run(rows)
	// The documented order, asserted rather than assumed: Rows is the row
	// source for BOTH later groups (the remap above made the Refs comparable).
	sortDiagsByRows(validation, l.rowsByRef)
	lintDiags := addressable(l.out, l.rowsByRef)
	lintDiags = append(lintDiags, nodeInterpolationDiags(s, rows, opts)...)
	sortDiagsByRows(lintDiags, l.rowsByRef)

	var out Diagnostics
	out = append(out, parseDiags...)
	out = append(out, sortByLine(decodeDiags)...)
	out = append(out, sortByLine(rowDiags)...)
	out = append(out, validation...)
	out = append(out, lintDiags...)
	return script, out, nil
}

// remapToRows translates ValidateScript's positional Refs (indices into the
// DECODED lists) onto Rows' Refs (indices into the NODE lists), which are the
// rows the editor shows. The two agree unless the decoder dropped a step
// (review K2: a duplicate key in a step's own mapping removes it from
// Script.Steps while the node tree keeps it), and then only Rows is right.
//
// The translation is per list: the k-th ADDRESSABLE entry of a node list is
// the k-th element of the decoded list, so each list contributes one ordered
// index vector. A Ref that cannot be translated (a list the decoder produced
// but the index cannot name — `steps: *LList`, which Rows reports as its own
// undecodable_step) is returned unchanged rather than guessed at.
func remapToRows(diags Diagnostics, rows []Ref) Diagnostics {
	if len(diags) == 0 {
		return diags
	}
	lists := map[string][]int{}
	for _, r := range rows {
		if len(r.Hops) == 0 {
			continue
		}
		last := r.Hops[len(r.Hops)-1]
		parent := Ref{Fn: r.Fn}
		parent.Hops = append(parent.Hops, r.Hops[:len(r.Hops)-1]...)
		key := listKey(r.Fn, parent, last.Branch)
		lists[key] = append(lists[key], last.Index)
	}
	out := append(Diagnostics(nil), diags...)
	for i := range out {
		d := &out[i]
		if len(d.Ref.Hops) == 0 {
			continue
		}
		cur := Ref{Fn: d.Ref.Fn}
		ok := true
		for _, h := range d.Ref.Hops {
			order := lists[listKey(d.Ref.Fn, cur, h.Branch)]
			if h.Index >= len(order) {
				ok = false
				break
			}
			cur = cur.Child(order[h.Index], h.Branch)
		}
		if !ok {
			continue
		}
		if cur.Equal(d.Ref) {
			continue
		}
		d.Ref = cur
		d.Path = pathOf(cur, d.Field)
		d.ListIndex = cur.Hops[len(cur.Hops)-1].Index
	}
	return out
}

func listKey(fn string, parent Ref, b Branch) string {
	return fn + "\x00" + parent.String() + "\x00" + branchName(b)
}

// addressable drops findings about a step the editor cannot address (review
// K2): Rows already reported that step as undecodable_step, and a second
// finding on a Ref whose node is not the decoded step would send the GUI
// looking at the wrong mapping. Script-level findings (no Ref) survive.
func addressable(diags Diagnostics, rows map[string]int) Diagnostics {
	out := make(Diagnostics, 0, len(diags))
	for _, d := range diags {
		if len(d.Ref.Hops) == 0 {
			out = append(out, d)
			continue
		}
		if _, ok := rows[d.Ref.String()]; ok {
			out = append(out, d)
		}
	}
	return out
}

// sortByLine is the document order, with the line-less findings (a type_error
// whose message yaml did not prefix with a line, a diagnostic about a whole
// list) kept in rule order at the end rather than pretending to be first.
func sortByLine(diags Diagnostics) Diagnostics {
	out := append(Diagnostics(nil), diags...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Line, out[j].Line
		if a <= 0 || b <= 0 {
			return false
		}
		return a < b
	})
	return out
}

// sortDiagsByRows is the documented order for the validation and lint groups:
// by row index, and the script-level findings first (they are what the rest of
// the list is about).
func sortDiagsByRows(diags Diagnostics, rows map[string]int) {
	key := func(d Diagnostic) int {
		if i, ok := rows[d.Ref.String()]; ok {
			return i
		}
		if len(d.Ref.Hops) == 0 {
			return -1 // script level: before every row
		}
		return len(rows) // should not happen (addressable ran first)
	}
	sort.SliceStable(diags, func(i, j int) bool { return key(diags[i]) < key(diags[j]) })
}

// nodeInterpolationDiags is the part of the interpolation scan a decoded
// Script cannot show: `scale_ref: "${w}"` never reaches the Step (the int
// field refuses the string, and type_error reports the symptom), so the CAUSE
// has to be read off the node. Only non-string fields are examined here;
// string fields are covered by linter.interpolationScan.
func nodeInterpolationDiags(s *Source, rows []Ref, opts LintOptions) Diagnostics {
	var out Diagnostics
	for _, r := range rows {
		node, err := s.StepNode(r)
		if err != nil || node == nil || node.Kind != yaml.MappingNode {
			continue
		}
		m := node
		if m.Kind == yaml.AliasNode {
			m = m.Alias
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			k, v := m.Content[i], m.Content[i+1]
			if k.Kind != yaml.ScalarNode || v.Kind != yaml.ScalarNode {
				continue
			}
			name := k.Value
			if !isDynamicValue(v.Value) || interpolableWire(name) {
				continue
			}
			kind, isField := stepFieldKind(name)
			if !isField || kind == reflect.String {
				continue // the Script-level scan reports it, or the key is not a field at all
			}
			if dynamicScanExcluded[name] {
				continue
			}
			out = append(out, Diagnostic{
				Severity:  SeverityError,
				Code:      CodeUninterpolable,
				Ref:       r,
				ListIndex: r.Hops[len(r.Hops)-1].Index,
				Path:      opts.label(pathOf(r, name)),
				Line:      k.Line,
				Column:    k.Column,
				Field:     name,
				Message:   fmt.Sprintf("%s: %q carries a placeholder, but the engine never substitutes %s", name, v.Value, name),
				Hint:      "the document does not decode as it reads: this field is a number, and the engine's placeholder substitution runs on the fields Interpolable() lists",
			})
		}
	}
	return out
}

// stepFieldKind is the Step struct field's reflect.Kind by wire name.
func stepFieldKind(name string) (reflect.Kind, bool) {
	t := reflect.TypeOf(Step{})
	for i := 0; i < t.NumField(); i++ {
		if strings.Split(t.Field(i).Tag.Get("json"), ",")[0] == name {
			return t.Field(i).Type.Kind(), true
		}
	}
	return reflect.Invalid, false
}
