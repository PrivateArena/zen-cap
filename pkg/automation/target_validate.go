package automation

import (
	"fmt"
	"strings"

	"zen-cap/pkg/target"
)

// The bounds on externally-supplied target values (a YAML `target:` block or an
// HTTP request target). AGENTS.md: any path that sizes an allocation from
// YAML/JSON input needs a refusal *before* the allocation — `checkScale` in
// pkg/automation/finder.go is the model, these are its target equivalents.
//
// All constants are single-sourced HERE, and ValidateTargetBounds is the one
// implementation. It runs from BOTH transports before any allocation:
// the HTTP resolve path (api_automation.go validateTargetConfig wraps it) and
// the script-validation path (ValidateScript, which the CLI `automation-run`,
// POST /automation/validate and the stored-script listing all call). A YAML
// `vfb_width: 99999` therefore dies at validation, not at Xvfb.

const (
	// MaxTargetStringLen bounds strings that reach exec argv or a socket dial:
	// an adb serial is a ≤ 64-char device id, a display is ":N" or "host:N".
	// A megabyte-long "serial" reaches `adb -s <serial>` argument vectors —
	// a typo at best, an argv-size DoS at worst.
	MaxTargetStringLen = 256
	// The virtual-display bounds bracket real hardware: 64 px is the smallest
	// usable screen, 7680x4320 (8K UHD) the largest real display. Xvfb
	// allocates width*height*4 bytes of framebuffer up front: at the cap ~132
	// MB, versus the 45 GB a scale typo once allocated — the point is that the
	// ceiling is a decision, not whatever the number happens to be.
	MinVFBWidth  = 64
	MaxVFBWidth  = 7680
	MinVFBHeight = 64
	MaxVFBHeight = 4320
	// Target scale resizes every capture of the run (see target.Config, and
	// adb.go's scaleImg for the per-capture allocation it drives).
	// Below 0.05 a 1080p frame is a 54 px strip no template survives; above 4.0
	// every capture costs 16x its native pixels. 0 means "unset".
	MinTargetScale = 0.05
	MaxTargetScale = 4.0
	// MaxTargetPort is the TCP ceiling; the vnc backend dials it directly.
	MaxTargetPort = 65535
)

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
