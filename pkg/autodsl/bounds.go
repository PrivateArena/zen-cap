package autodsl

import "fmt"

// bounds.go holds ValidateTargetBounds, moved verbatim from
// pkg/automation/target_validate.go (plan step 6) so cmd/autopad validates a
// `target:` block with exactly the engine's rules — the same refusal the CLI
// and HTTP transports run BEFORE any allocation (AGENTS.md's checkScale rule;
// the bounds themselves live in consts.go). pkg/automation keeps a
// same-signature delegation because its callers (ValidateScript,
// api_automation.go) predate the module and their error strings are contracts.

// ValidateTargetBounds refuses a target the run would allocate its way into
// trouble: an implausible virtual display size, a non-finite or absurd scale,
// an un-dialable port, or a string long enough to matter to an exec argv. Each
// message names the offending FIELD and the accepted range, so the answer is
// actionable from either transport (HTTP 400 body, CLI/validate error).
//
// It does not check Type: the two callers validate that their own way (the
// HTTP path quotes the accepted list as the user typed it; target.New refuses
// an unknown type at open time), and NormalizeType is the shared authority.
func ValidateTargetBounds(tc TargetConfig) error {
	if tc.VFBWidth != 0 && (tc.VFBWidth < MinVFBWidth || tc.VFBWidth > MaxVFBWidth) {
		return fmt.Errorf("vfb_width %d is outside %d..%d px (the virtual display Xvfb allocates up front)", tc.VFBWidth, MinVFBWidth, MaxVFBWidth)
	}
	if tc.VFBHeight != 0 && (tc.VFBHeight < MinVFBHeight || tc.VFBHeight > MaxVFBHeight) {
		return fmt.Errorf("vfb_height %d is outside %d..%d px (the virtual display Xvfb allocates up front)", tc.VFBHeight, MinVFBHeight, MaxVFBHeight)
	}
	// The negated form is checkScale's: every comparison against NaN is false,
	// so `s < lo` alone would wave a NaN scale through to the capture resizer.
	if !(tc.Scale >= 0) {
		return fmt.Errorf("scale %v is not a non-negative number", tc.Scale)
	}
	if tc.Scale != 0 && (tc.Scale < MinTargetScale || tc.Scale > MaxTargetScale) {
		return fmt.Errorf("scale %v is outside %g..%g (it resizes every capture of the run)", tc.Scale, MinTargetScale, MaxTargetScale)
	}
	if tc.Port != 0 && (tc.Port < 1 || tc.Port > MaxTargetPort) {
		return fmt.Errorf("port %d is not a TCP port (1..%d)", tc.Port, MaxTargetPort)
	}
	for name, s := range map[string]string{
		"display": tc.Display, "host": tc.Host, "password": tc.Password,
		"serial": tc.Serial, "wda_host": tc.WDAHost,
		"vfb_display": tc.VFBDisplay, "vfb_serial": tc.VFBSerial,
	} {
		if len(s) > MaxTargetStringLen {
			return fmt.Errorf("target %s is %d bytes, over the %d-byte bound (these strings reach exec argv and socket dials)",
				name, len(s), MaxTargetStringLen)
		}
	}
	return nil
}
