package automation

import (
	"fmt"
	"strings"

	"autodsl"
	"zen-cap/pkg/target"
)

// The bounds on externally-supplied target values (a YAML `target:` block or an
// HTTP request target). AGENTS.md: any path that sizes an allocation from
// YAML/JSON input needs a refusal *before* the allocation — `checkScale` in
// pkg/automation/finder.go is the model, these are its target equivalents.
//
// The constants AND the bound check are single-sourced in pkg/autodsl
// (consts.go, bounds.go); the exported names below are forwarding consts
// (api_automation.go aliases them) and ValidateTargetBounds is a same-
// signature delegation so this package's callers keep their compile-time
// contract. It runs from BOTH transports before any allocation:
// the HTTP resolve path (api_automation.go validateTargetConfig wraps it) and
// the script-validation path (ValidateScript, which the CLI `automation-run`,
// POST /automation/validate and the stored-script listing all call). A YAML
// `vfb_width: 99999` therefore dies at validation, not at Xvfb.

// The eight target bounds are declared once in pkg/autodsl/consts.go; these are
// forwarding consts so this package (and api_automation.go's alias block) keep
// their names while the values live in the shared module.
const (
	MaxTargetStringLen = autodsl.MaxTargetStringLen
	MinVFBWidth        = autodsl.MinVFBWidth
	MaxVFBWidth        = autodsl.MaxVFBWidth
	MinVFBHeight       = autodsl.MinVFBHeight
	MaxVFBHeight       = autodsl.MaxVFBHeight
	MinTargetScale     = autodsl.MinTargetScale
	MaxTargetScale     = autodsl.MaxTargetScale
	MaxTargetPort      = autodsl.MaxTargetPort
)

// ValidateTargetBounds refuses a target the run would allocate its way into
// trouble. The implementation moved to pkg/autodsl/bounds.go (plan step 6)
// with its messages verbatim; this is the delegation that keeps this package's
// callers — and their golden error strings — untouched. See the autodsl copy
// for the full contract; the short version: it does NOT check Type.
func ValidateTargetBounds(tc TargetConfig) error {
	return autodsl.ValidateTargetBounds(tc)
}

// ValidateTargetType is the shared "is this a type New can build" check, for
// callers that want the canonical error (which itself lists the accepted
// spellings). The HTTP layer words its own 400 around NormalizeType instead,
// so the message can quote what the request carried.
func ValidateTargetType(tc TargetConfig) error {
	if _, err := target.NormalizeType(tc.Type); err != nil {
		return fmt.Errorf("target type %q is not one of %s (aliases: %s)",
			tc.Type, strings.Join(target.CanonicalTypes(), ", "), strings.Join(target.AliasedTypes(), ", "))
	}
	return nil
}
