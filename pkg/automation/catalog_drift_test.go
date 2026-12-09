package automation

import (
	"sort"
	"testing"

	"autodsl"
)

// TestDSLActionSetMatchesDispatcher is the anti-drift tie between the two name
// sets the catalog is made of: what the ENGINE can run (leafActions +
// controlFlowActions) and what the DSL DOCUMENTS (autodsl.Actions()). It
// replaces the pre-split property "the catalog is derived from the dispatch
// table, so it cannot drift in silence": across a module boundary the
// derivation is now two-directional, and BOTH directions print the offending
// names AND the direction of the breakage (K11b), because the two directions
// fail differently:
//
//   - DISPATCHED BUT UNDOCUMENTED: validation (autodsl.ValidateSteps, the
//     legacy face, the GUI) refuses a name the engine could run. Loud, safe.
//   - DOCUMENTED BUT NOT DISPATCHED: validation ACCEPTS the action — the
//     accepted set is the actionDocs key set — and the script fails only at
//     run time. This is the direction the old dispatch-table code could not
//     fail in, so the message below must stay unambiguous about it.
//
// Today the sets are equal at 21 leaf + 8 control-flow = 29. If this test
// fails, it is a real finding: either a dispatch key has no doc entry, or the
// DSL documents an action the engine never reaches.
func TestDSLActionSetMatchesDispatcher(t *testing.T) {
	dsl := map[string]bool{}
	for _, name := range autodsl.Actions() {
		if dsl[name] {
			t.Errorf("autodsl.Actions() lists %q twice", name)
		}
		dsl[name] = true
	}
	dispatch := map[string]bool{}
	for name := range leafActions {
		dispatch[name] = true
	}
	for _, name := range controlFlowActions {
		if dispatch[name] {
			t.Errorf("dispatch name %q is listed twice (leaf and control-flow?)", name)
		}
		dispatch[name] = true
	}

	var undocumented, undispatched []string
	for name := range dispatch {
		if !dsl[name] {
			undocumented = append(undocumented, name)
		}
	}
	for name := range dsl {
		if !dispatch[name] {
			undispatched = append(undispatched, name)
		}
	}
	sort.Strings(undocumented)
	sort.Strings(undispatched)
	if len(undocumented) > 0 {
		t.Errorf("DRIFT DIRECTION: dispatched but undocumented — %d dispatch-table action(s) are missing from the DSL catalog (validation REFUSES them although the engine can run them; add a docEntry to pkg/autodsl/catalog.go): %v", len(undocumented), undocumented)
	}
	if len(undispatched) > 0 {
		t.Errorf("DRIFT DIRECTION: documented but not dispatched — %d DSL catalog action(s) are missing from the dispatch tables (leafActions/controlFlowActions in pkg/automation/actions.go); validation ACCEPTS them and they fail only at RUN time, so a script using one validates clean and dies mid-run: %v", len(undispatched), undispatched)
	}
}
