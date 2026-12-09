package automation

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"autodsl"
)

// catalog_reads_audit_test.go is the §5-D6 audit: the per-action field lists in
// pkg/autodsl/catalog.go are the form the GUI generates and the lint trusts, so
// a field the engine READS but the catalog does not DOCUMENT is invisible in the
// editor and falsely flagged "ignored" by the new lint (plan §2 P3: `if_found`
// read region/language/model/output/target with none of them documented).
//
// The test reads the SOURCE, not the behaviour: it parses actions.go and
// engine.go with go/ast, finds the exact function the dispatch table names
// (runClick, …) or the exact `case` block of executeStepWithControl, collects
// every selector expression on a value of type Step, maps the Go field name to
// its wire name through the json tag (the same source autodsl.StepSchema() uses),
// and asserts membership in that action's documented Fields. A field the parser
// finds but the audit deliberately does not document must be listed in
// catalog_audit_exceptions.go WITH a reason — silence is not an option.
//
// Three blind spots the FIRST version had (review R3 — they produced a FALSE
// "all clean" while `wait_until.target` was read one call deep and
// undocumented):
//
//	(a) one hop into helpers: a handler calling a same-file function that takes
//	    a Step (waitUntilScreen, windowGeometry, coordinateOrDefault, …) makes
//	    that function's reads the action's reads — but only when the CALL
//	    passes the step ident (runFindImage's runClick(Step{…}) reads a
//	    SYNTHESISED step, not the wire step, and must not accuse find_image of
//	    reading clicks/click_gap/x/y);
//	(b) a step.MatchThreshold(…) call counts as a read of BOTH confidence and
//	    similarity (it resolves that exact pair);
//	(c) every action must show at least one read, and every controlFlowActions
//	    name (minus goto/stop, guarded against ExecuteStep's switch) must
//	    appear among the parsed `case` clauses — an action can never leave the
//	    audit silently again.

// stepWireNames maps Go field name → wire (json) name for autodsl.Step, the
// same tag-derived mapping StepSchema() reflects (an untagged or `-` field is
// skipped exactly like StepSchema skips it).
func stepWireNames() map[string]string {
	out := map[string]string{}
	t := reflect.TypeOf(Step{})
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		out[t.Field(i).Name] = name
	}
	return out
}

func parseGoFile(t *testing.T, fset *token.FileSet, name string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(fset, name, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return f
}

func funcDecl(t *testing.T, file *ast.File, src, name string) *ast.FuncDecl {
	t.Helper()
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
			return fd
		}
	}
	t.Fatalf("func %s not found in %s", name, src)
	return nil
}

// isStepType reports whether an expression is the `Step` (or `autodsl.Step`)
// type as written in source.
func isStepType(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name == "Step"
	case *ast.SelectorExpr:
		return t.Sel.Name == "Step"
	}
	return false
}

// stepIdents returns the names bound to Step values in a function body:
// parameters of type Step, `range`-variables iterating a []Step, and locals
// assigned from a call that returns a Step (InterpolateStep).
func stepIdents(fn *ast.FuncDecl) map[string]bool {
	idents := map[string]bool{}
	if fn.Type.Params != nil {
		for _, p := range fn.Type.Params.List {
			if isStepType(p.Type) {
				for _, n := range p.Names {
					idents[n.Name] = true
				}
			}
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			// `interpolatedStep := InterpolateStep(step, …)` — the LHS of a call
			// that hands back a Step. The callee names are the Step-returning
			// functions of this package; anything else is not tracked.
			if len(x.Lhs) == 1 && len(x.Rhs) == 1 {
				if call, ok := x.Rhs[0].(*ast.CallExpr); ok {
					if fnName := calleeName(call.Fun); stepReturningCallees[fnName] {
						if id, ok := x.Lhs[0].(*ast.Ident); ok {
							idents[id.Name] = true
						}
					}
				}
			}
		case *ast.RangeStmt:
			// `for _, s := range steps` where steps is []Step — the loop variable
			// of the known Step-slice names.
			if isStepSliceExpr(x.X) {
				if id, ok := x.Key.(*ast.Ident); ok {
					idents[id.Name] = true
				}
				if id, ok := x.Value.(*ast.Ident); ok {
					idents[id.Name] = true
				}
			}
		}
		return true
	})
	return idents
}

// stepReturningCallees are the package functions whose result is a Step value.
var stepReturningCallees = map[string]bool{
	"InterpolateStep": true,
}

func isStepSliceExpr(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name == "steps"
	case *ast.SelectorExpr:
		return x.Sel.Name == "Steps" || x.Sel.Name == "Else"
	}
	return false
}

func calleeName(e ast.Expr) string {
	switch f := e.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// collectReads returns the wire names of Step fields read through a selector on
// any of the given identifiers within n (a function body or one case clause),
// plus the two names implied by a `step.MatchThreshold(…)` call (review R3b:
// MatchThreshold reads Confidence first, then Similarity — a call is a read of
// BOTH, and the audit used to see neither because it is a method call, not a
// selector the old walk looked at).
func collectReads(n ast.Node, idents map[string]bool, wire map[string]string) map[string]bool {
	reads := map[string]bool{}
	ast.Inspect(n, func(x ast.Node) bool {
		switch e := x.(type) {
		case *ast.CallExpr:
			// step.MatchThreshold(def) ⇒ confidence OR similarity decides.
			if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "MatchThreshold" {
				if id, ok := sel.X.(*ast.Ident); ok && idents[id.Name] {
					reads["confidence"] = true
					reads["similarity"] = true
				}
			}
			return true
		case *ast.SelectorExpr:
			if id, ok := e.X.(*ast.Ident); ok && idents[id.Name] {
				if w, ok := wire[e.Sel.Name]; ok {
					// `action` is the discriminator every dispatch reads (and every
					// catalog entry is keyed by); it is not a per-action input field.
					if w == "action" {
						return true
					}
					reads[w] = true
				}
			}
			return true
		}
		return true
	})
	return reads
}

// fileFuncs indexes the function declarations of a parsed file by name.
func fileFuncs(file *ast.File) map[string]*ast.FuncDecl {
	out := map[string]*ast.FuncDecl{}
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			out[fd.Name.Name] = fd
		}
	}
	return out
}

// takesStepParam reports whether a function receives a Step: a parameter of
// type Step/autodsl.Step, or one NAMED step (which may be a *Step).
func takesStepParam(fd *ast.FuncDecl) bool {
	if fd.Type.Params == nil {
		return false
	}
	for _, p := range fd.Type.Params.List {
		if isStepType(p.Type) {
			return true
		}
		for _, n := range p.Names {
			if n.Name == "step" {
				return true
			}
		}
	}
	return false
}

// collectReads1Hop is the one-hop fix from review R3a: the first version of
// the audit only saw selectors in the audited node's own body, which produced
// a FALSE "all clean" — `wait_until.target` is read two lines away, inside
// waitUntilScreen (actions.go:1431, :1461), and nothing flagged it. If the
// audited handler (or case clause) calls a function DECLARED IN THE SAME FILE
// that takes a Step (waitUntilWindow, waitUntilScreen, windowGeometry,
// coordinateOrDefault, …), that helper's reads are the action's reads. One
// hop: a helper calling a helper is not chased (yet) — the hop that mattered
// had depth 1, and a full call-graph walk would attribute unrelated reads.
func collectReads1Hop(decls map[string]*ast.FuncDecl, n ast.Node, idents map[string]bool, wire map[string]string) map[string]bool {
	reads := collectReads(n, idents, wire)
	callees := map[string]bool{}
	ast.Inspect(n, func(x ast.Node) bool {
		if call, ok := x.(*ast.CallExpr); ok {
			id, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			// The helper must be passed one of THIS node's step identifiers.
			// runFindImage ends with `runClick(Step{Action: "click", …}, ctx)`:
			// runClick takes a Step, but the step it reads is a SYNTHESISED
			// literal, not the find_image wire step — unioning its reads would
			// accuse find_image of reading clicks/click_gap/x/y.
			passesStep := false
			for _, arg := range call.Args {
				if a, ok := arg.(*ast.Ident); ok && idents[a.Name] {
					passesStep = true
					break
				}
			}
			if passesStep {
				callees[id.Name] = true
			}
		}
		return true
	})
	for name := range callees {
		helper, ok := decls[name]
		if !ok || !takesStepParam(helper) {
			continue
		}
		for w := range collectReads(helper.Body, stepIdents(helper), wire) {
			reads[w] = true
		}
	}
	return reads
}

// caseClauses returns the switch cases keyed by their literal case name, for the
// switch whose tag calls the given function name (e.g. strings.ToLower).
func caseClauses(t *testing.T, fn *ast.FuncDecl) map[string]*ast.CaseClause {
	t.Helper()
	out := map[string]*ast.CaseClause{}
	var sw *ast.SwitchStmt
	ast.Inspect(fn, func(n ast.Node) bool {
		if sw != nil {
			return false
		}
		if s, ok := n.(*ast.SwitchStmt); ok {
			sw = s
			return false
		}
		return true
	})
	if sw == nil {
		t.Fatalf("%s: no switch statement found", fn.Name.Name)
	}
	for _, st := range sw.Body.List {
		cc, ok := st.(*ast.CaseClause)
		if !ok || cc.List == nil { // default: the leaf dispatch, audited via leafActions
			continue
		}
		for _, e := range cc.List {
			bl, ok := e.(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				continue
			}
			name, err := strconv.Unquote(bl.Value)
			if err != nil {
				continue
			}
			out[name] = cc
		}
	}
	return out
}

// handlerName extracts runClick from the leafActions value
// (func(Step, *ExecContext) error) bound to "zen-cap/pkg/automation.runClick".
func handlerName(t *testing.T, fn func(Step, *ExecContext) error) string {
	t.Helper()
	full := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	name := full[strings.LastIndex(full, ".")+1:]
	return strings.TrimSuffix(name, "-fm")
}

func TestCatalogDocumentsEveryFieldTheActionReads(t *testing.T) {
	fset := token.NewFileSet()
	actFile := parseGoFile(t, fset, "actions.go")
	engFile := parseGoFile(t, fset, "engine.go")
	wire := stepWireNames()

	// documented[action][wire] = true, from the SAME view the GUI renders
	// (LookupAction → Catalog → ActionSpecFor: declared fields + commonFields).
	documentedOf := func(action string) map[string]bool {
		spec, ok := LookupAction(action)
		if !ok {
			t.Fatalf("action %q is not in the catalog at all", action)
		}
		set := map[string]bool{}
		for _, f := range spec.Fields {
			set[f.Name] = true
		}
		return set
	}

	type finding struct{ action, field string }
	var undocumented []finding
	checked := 0
	emptyAudit := []string{} // actions whose audit saw NO reads at all (review R3c)
	declared := map[string]map[string]*ast.FuncDecl{
		"actions.go": fileFuncs(actFile),
		"engine.go":  fileFuncs(engFile),
	}

	// auditExceptions is the {action: fields} table in
	// catalog_audit_exceptions.go; an entry that no longer corresponds to a
	// real read is reported too, so the exceptions cannot outlive the code.
	exc := map[string]map[string]bool{}
	excUsed := map[string]map[string]bool{}
	for action, fields := range auditExceptions {
		exc[action] = map[string]bool{}
		excUsed[action] = map[string]bool{}
		for _, f := range fields {
			exc[action][f] = true
		}
	}

	report := func(action, srcFile string, node ast.Node, idents map[string]bool) {
		reads := collectReads1Hop(declared[srcFile], node, idents, wire)
		if len(reads) == 0 {
			emptyAudit = append(emptyAudit, action)
		}
		doc := documentedOf(action)
		var extras []string
		for w := range reads {
			checked++
			if doc[w] {
				continue
			}
			if exc[action][w] {
				excUsed[action][w] = true
				continue
			}
			extras = append(extras, w)
		}
		sort.Strings(extras)
		for _, w := range extras {
			undocumented = append(undocumented, finding{action, w})
		}
	}

	// --- leaf actions: the handler the dispatch table NAMES is the handler parsed ---
	for name, fn := range leafActions {
		handler := funcDecl(t, actFile, "actions.go", handlerName(t, fn))
		report(name, "actions.go", handler.Body, stepIdents(handler))
	}

	// --- control flow: the case block of executeStepWithControl, and the two
	// control-flow keywords the LEAF dispatcher handles (goto/stop) ---
	ctl := funcDecl(t, engFile, "engine.go", "executeStepWithControl")
	ctlIdents := stepIdents(ctl)
	ctlCases := caseClauses(t, ctl)
	// R3c: an action must never silently leave the audit. Every
	// controlFlowActions name (minus goto/stop, handled by ExecuteStep and
	// guarded just below) must appear among the parsed case clauses: a keyword
	// moved to another switch, or dropped from the audit's view, fails here.
	for _, name := range controlFlowActions {
		if name == "goto" || name == "stop" {
			continue // audited through ExecuteStep below
		}
		if _, ok := ctlCases[name]; !ok {
			t.Errorf("control-flow action %q has no `case` clause in executeStepWithControl — the audit walked past it silently; update this test with the code", name)
		}
	}
	for action, cc := range ctlCases {
		report(action, "engine.go", cc, ctlIdents)
	}
	exec := funcDecl(t, actFile, "actions.go", "ExecuteStep")
	execIdents := stepIdents(exec)
	for _, action := range []string{"goto", "stop"} {
		cc, ok := caseClauses(t, exec)[action]
		if !ok {
			t.Fatalf("ExecuteStep has no case %q (the audit expects goto/stop to be handled there)", action)
		}
		report(action, "actions.go", cc, execIdents)
	}
	if len(emptyAudit) > 0 {
		sort.Strings(emptyAudit)
		t.Errorf("the audit saw ZERO Step-field reads for %s — either the action truly reads nothing (then the catalog documents fields it cannot justify, and this test needs a documented exemption list) or the walker is blind to where it reads (review R3c)", strings.Join(emptyAudit, ", "))
	}

	// Full delta table, so a green run still shows what was measured.
	byAction := map[string][]string{}
	for _, f := range undocumented {
		byAction[f.action] = append(byAction[f.action], f.field)
	}
	var actions []string
	for a := range byAction {
		actions = append(actions, a)
	}
	sort.Strings(actions)
	t.Logf("audited %d field reads across the dispatch tables; %d undocumented:", checked, len(undocumented))
	for _, a := range actions {
		sort.Strings(byAction[a])
		t.Logf("  %-12s reads UNDOCUMENTED %s", a, strings.Join(byAction[a], ", "))
	}
	if len(undocumented) > 0 {
		var lines []string
		for _, f := range undocumented {
			lines = append(lines, fmt.Sprintf("%s.%s", f.action, f.field))
		}
		t.Errorf("the engine reads %d field(s) the catalog does not document (add them to pkg/autodsl/catalog.go, or to catalog_audit_exceptions.go with a reason): %s",
			len(undocumented), strings.Join(lines, ", "))
	}
	for action, fields := range exc {
		for f := range fields {
			if !excUsed[action][f] {
				t.Errorf("catalog_audit_exceptions.go excuses %s.%s, but the audit found no such read — the code changed; delete the excuse", action, f)
			}
		}
	}
}

// TestInterpolableMatchesEval pins the OTHER half of §5-D6: the exact field set
// InterpolateStep substitutes. The plan's `autodsl.Interpolable()` (interp.go,
// step 9) must return exactly this set; until then this test parses eval.go and
// asserts the set is non-empty and STABLE against the list captured from the
// code today, so step 9 implements against a machine-checked table, and a later
// edit to InterpolateStep that adds or drops an interpolated field fails here
// (and in the GUI that trusts Interpolable) rather than in silence.
//
// Step 9 made this the drift gate for `autodsl.Interpolable()` (interp.go)
// rather than a self-contained list: the CONSTANT is now the symbol under
// test, so the GUI, the lint's uninterpolable rule and eval.go cannot drift
// apart without failing here. The hard-coded want list step 5 left behind is
// gone — if it stayed, a change to Interpolable() alone would still pass,
// which is the failure mode the plan calls out for every other table in this
// module.
func TestInterpolableMatchesEval(t *testing.T) {
	// The wire names InterpolateStep assigns, read out of eval.go:
	// step.<Field> = Interpolate(step.<Field>, …) plus the two Window members.
	got := interpolatedFields(t)
	if len(got) == 0 {
		t.Fatal("InterpolateStep assigns no fields — eval.go changed shape; this audit must be rewritten, not deleted")
	}
	// autodsl.Interpolable() is the mirror the lint and the GUI read.
	gotSet := map[string]bool{}
	for _, n := range got {
		gotSet[n] = true
	}
	spec := autodsl.Interpolable()
	var missing, extra []string
	for _, n := range got {
		if !spec[n] {
			missing = append(missing, n)
		}
	}
	for n := range spec {
		if !gotSet[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Errorf("autodsl.Interpolable() does not match the fields eval.go's InterpolateStep assigns:\n eval.go assigns, Interpolable() lacks: %s\n Interpolable() claims, eval.go does not assign: %s\n(interp.go is a mirror of eval.go:165-199 — fix the mirror, or fix the engine and this audit together)",
			strings.Join(missing, ", "), strings.Join(extra, ", "))
	}
	// The count is the belt on the braces: a set that matched while both sides
	// lost a name would be a shared mistake, not a match.
	if len(spec) != len(got) {
		t.Errorf("Interpolable() has %d names, eval.go assigns %d", len(spec), len(got))
	}
	t.Logf("Interpolable() pins %d wire names, all of them assigned by InterpolateStep", len(spec))
}

// interpolatedFields parses eval.go's InterpolateStep and returns the sorted
// wire names it assigns (window.title/window.class for the Window members).
func interpolatedFields(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	f := parseGoFile(t, fset, "eval.go")
	fn := funcDecl(t, f, "eval.go", "InterpolateStep")
	wire := stepWireNames()

	set := map[string]bool{}
	isInterpolate := func(e ast.Expr) bool { return calleeName(e) == "Interpolate" }
	ast.Inspect(fn, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			return true
		}
		// The substituted fields are exactly the ones whose NEW value is an
		// Interpolate(…) call: `step.Window = &winCopy` writes the struct back
		// but is not itself a substitution — window.title/window.class are.
		call, ok := as.Rhs[0].(*ast.CallExpr)
		if !ok || !isInterpolate(call.Fun) {
			return true
		}
		lhs, ok := as.Lhs[0].(*ast.SelectorExpr)
		if !ok {
			return true
		}
		// step.<Field> = Interpolate(…) (the step parameter of InterpolateStep)
		if id, ok := lhs.X.(*ast.Ident); ok && id.Name == "step" {
			if w, ok := wire[lhs.Sel.Name]; ok {
				set[w] = true
			}
			return true
		}
		// winCopy.Title / winCopy.Class — the window-selector members, which
		// InterpolateStep reaches through its copy of *step.Window.
		if id, ok := lhs.X.(*ast.Ident); ok && id.Name == "winCopy" {
			switch lhs.Sel.Name {
			case "Title":
				set["window.title"] = true
			case "Class":
				set["window.class"] = true
			}
		}
		return true
	})
	out := make([]string, 0, len(set))
	for w := range set {
		out = append(out, w)
	}
	sort.Strings(out)
	return out
}
