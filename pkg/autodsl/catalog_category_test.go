package autodsl

import (
	"reflect"
	"sort"
	"testing"
)

// catalog_category_test.go pins plan step 10: every action belongs to exactly
// one palette group, the groups are the seven §7 names in the order the left
// sidebar shows them, and the grouping is the APPROVED table — not whatever a
// future edit happened to type. Asserting the mapping literally is the point:
// the sidebar's grouping is user-visible, so moving one action must be a
// deliberate act that edits this file as well as catalog.go.

// approvedCategories is plan §7's palette spec, verbatim: the group, and the
// actions it contains, in the order the plan lists them.
var approvedCategories = map[string][]string{
	"pointer":  {"click", "move", "hold", "release", "drag", "scroll"},
	"keyboard": {"type", "key"},
	"waiting":  {"wait", "wait_until"},
	"vision":   {"find_image", "find_text", "ocr", "screenshot", "window_state"},
	"window":   {"window", "if_window"},
	"flow":     {"loop", "if_found", "if_pixel", "var", "goto", "stop", "call"},
	"system":   {"notify", "log", "run", "clipboard", "file"},
}

// approvedActionCategory is the same table transposed to action → category, so
// a failure names the action that moved rather than the group it moved out of.
var approvedActionCategory = func() map[string]string {
	out := map[string]string{}
	for cat, names := range approvedCategories {
		for _, a := range names {
			out[a] = cat
		}
	}
	return out
}()

// TestCategoryMatchesTheApprovedTable asserts the shipped grouping against the
// approved table, field by field, in both directions.
func TestCategoryMatchesTheApprovedTable(t *testing.T) {
	// The display order is part of the spec (plan §7's sidebar sketch).
	wantOrder := []string{"pointer", "keyboard", "waiting", "vision", "window", "flow", "system"}
	if got := Categories(); !reflect.DeepEqual(got, wantOrder) {
		t.Errorf("Categories() = %v, want the §7 display order %v", got, wantOrder)
	}

	// The table has 29 actions, and so does the DSL. If Actions() ever answers
	// with a name this table does not place, the loop below names it.
	approved := map[string]bool{}
	for _, names := range approvedCategories {
		for _, a := range names {
			approved[a] = true
		}
	}
	for _, a := range Actions() {
		if !approved[a] {
			t.Errorf("Actions() lists %q, which the approved category table does not place — STOP: step 10's mapping covers exactly 29 actions", a)
		}
	}
	if len(Actions()) != len(approvedActionCategory) {
		t.Errorf("Actions() has %d names, the approved table has %d", len(Actions()), len(approvedActionCategory))
	}

	for _, a := range Actions() {
		want, ok := approvedActionCategory[a]
		if !ok {
			continue // reported above
		}
		spec, ok := ActionSpecFor(a)
		if !ok {
			t.Fatalf("ActionSpecFor(%q) says undocumented", a)
		}
		if spec.Category != want {
			t.Errorf("action %q: Category = %q, approved table says %q (the palette's grouping is user-visible: change catalog.go AND this table together, on purpose)", a, spec.Category, want)
		}
	}
	for a, want := range approvedActionCategory {
		if _, documented := actionDocs[a]; !documented {
			t.Errorf("the approved table places %q, which the DSL does not document (category %q is then unreachable)", a, want)
		}
	}
}

// TestEveryActionIsCategorised is the plan's Done-when for step 10: no action
// without a group (it would be invisible in the palette), no group without an
// action (an empty section in the sidebar), and no group outside Categories().
func TestEveryActionIsCategorised(t *testing.T) {
	allowed := map[string]bool{}
	for _, c := range Categories() {
		allowed[c] = true
	}
	assigned := 0
	for _, a := range Actions() {
		c := categoryOf[a]
		if c == "" {
			t.Errorf("action %q has no category: the palette would never show it", a)
			continue
		}
		if !allowed[c] {
			t.Errorf("action %q has category %q, which Categories() does not list: the palette would drop the whole group (add it to categoryOrder in the same commit)", a, c)
		}
		assigned++
	}
	if assigned != len(Actions()) {
		t.Errorf("%d of %d actions have a usable category", assigned, len(Actions()))
	}

	total := 0
	for _, c := range Categories() {
		n := ActionsInCategory(c)
		if len(n) == 0 {
			t.Errorf("category %q is listed by Categories() but has no action: the sidebar renders an empty group", c)
		}
		total += len(n)
	}
	if total != len(Actions()) {
		t.Errorf("the groups hold %d actions between them, the catalog has %d", total, len(Actions()))
	}

	// ActionsInCategory is the palette's renderer: sorted, and exactly the
	// members of the group.
	for _, c := range Categories() {
		got := ActionsInCategory(c)
		var want []string
		for _, a := range Actions() {
			if categoryOf[a] == c {
				want = append(want, a)
			}
		}
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ActionsInCategory(%q) = %v, want %v", c, got, want)
		}
	}
	if got := ActionsInCategory("no-such-group"); got != nil {
		t.Errorf("ActionsInCategory of an unknown group = %v, want nil", got)
	}
	if got := ActionsInCategory("POINTER"); len(got) != 6 {
		t.Errorf("ActionsInCategory is case-insensitive: %q gave %v", "POINTER", got)
	}
}

// Catalog() carries the category too (it is the builder every consumer reads).
func TestCatalogCarriesCategories(t *testing.T) {
	for _, spec := range Catalog() {
		if spec.Category == "" {
			t.Errorf("Catalog() entry %q has no category", spec.Action)
		}
		if spec.Category != categoryOf[spec.Action] {
			t.Errorf("Catalog() entry %q has category %q, categoryOf says %q", spec.Action, spec.Category, categoryOf[spec.Action])
		}
	}
}
