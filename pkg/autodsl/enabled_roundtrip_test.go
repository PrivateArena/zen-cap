package autodsl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// enabled_roundtrip_test.go is plan step 11's omitempty invariant (§5-D4):
// `Enabled *bool` must be invisible when unset, so a script written before the
// field exists still marshals byte-identically — the claim types.go's comment
// makes and TestNewStepFieldsStayUnwritten (pkg/automation/manager_test.go)
// guards for the shipped examples. These two tests are the field's own halves:
// the marshal side and the LoadScript side.

func TestEnabledMarshalOmitsNilOnly(t *testing.T) {
	render := func(s Step) string {
		t.Helper()
		out, err := yaml.Marshal(s)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return string(out)
	}

	nilCase := render(Step{Action: "log", Message: "m"})
	if strings.Contains(nilCase, "enabled") {
		t.Errorf("an unset Enabled emitted a key, breaking the nil ⇒ omitted invariant:\n%s", nilCase)
	}
	on := true
	trueCase := render(Step{Action: "log", Message: "m", Enabled: &on})
	if !strings.Contains(trueCase, "enabled: true") {
		t.Errorf("Enabled=true did not write the key:\n%s", trueCase)
	}
	off := false
	falseCase := render(Step{Action: "log", Message: "m", Enabled: &off})
	if !strings.Contains(falseCase, "enabled: false") {
		t.Errorf("Enabled=false did not write the key:\n%s", falseCase)
	}

	// The JSON tag carries the same rule for the HTTP transport (§13 decision
	// 2): encoding a request whose steps never mention enabled must not grow
	// the key, and `false` must survive.
	if s := marshalJSONStep(t, Step{Action: "log"}); strings.Contains(s, "enabled") {
		t.Errorf("json: nil Enabled emitted a key: %s", s)
	}
	if s := marshalJSONStep(t, Step{Action: "log", Enabled: &off}); !strings.Contains(s, `"enabled":false`) {
		t.Errorf("json: false did not write the key: %s", s)
	}
}

func marshalJSONStep(t *testing.T, s Step) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	return string(b)
}

// TestEnabledFalseRoundTripsThroughLoadScript is the file side: a script that
// says `enabled: false` loads with the pointer set (NOT silently dropped the
// way an unknown key is), and one that never says it loads with nil.
func TestEnabledFalseRoundTripsThroughLoadScript(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "toggle.yaml")
	src := "name: toggle\nsteps:\n  - action: log\n    message: off\n    enabled: false\n  - action: log\n    message: on\n"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	s, scriptDir, err := LoadScript(path, dir)
	if err != nil {
		t.Fatalf("LoadScript: %v", err)
	}
	if scriptDir != dir {
		t.Errorf("scriptDir = %q, want %q", scriptDir, dir)
	}
	if len(s.Steps) != 2 {
		t.Fatalf("loaded %d steps", len(s.Steps))
	}
	if s.Steps[0].Enabled == nil || *s.Steps[0].Enabled {
		t.Errorf("steps[0].Enabled = %v, want a pointer to false", s.Steps[0].Enabled)
	}
	if s.Steps[0].IsEnabled() {
		t.Error("IsEnabled() true for enabled: false")
	}
	if s.Steps[1].Enabled != nil {
		t.Errorf("steps[1].Enabled = %v, want nil (key absent means enabled)", *s.Steps[1].Enabled)
	}
	if !s.Steps[1].IsEnabled() {
		t.Error("IsEnabled() false for an absent key")
	}

	// And validation accepts the key: it is in commonFields, so StrictKeys
	// must not call it an unknown_key (the F1 bug class this whole step rides
	// on is a silently dropped key).
	if diags := ValidateScript(s); len(diags.Errors()) > 0 {
		t.Errorf("enabled: false does not validate: %v", diags.Errors())
	}
}

// TestStrictKeysAcceptsEnabled is the node-path half of the same claim: the
// GUI's lint must not call `enabled` an unknown_key now that commonFields
// documents it (keys.go checks ActionSpecFor's merged field set).
func TestStrictKeysAcceptsEnabled(t *testing.T) {
	diags := mustStepKeys(t, "action: log\nmessage: m\nenabled: false\n")
	if len(diags) != 0 {
		t.Fatalf("StrictKeys on enabled: false produced %v", diags)
	}
}
