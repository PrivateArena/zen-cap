package autodsl

// consts.go is the single source for the numeric bounds the automation script
// language and its consumers share: the script-file size bound, both template
// scale bands, and the target-config bounds that must be refused BEFORE any
// allocation (AGENTS.md's checkScale rule). pkg/automation and (from plan
// step 6) cmd/autobox keep only forwarding declarations of these values; no
// numeric literal for any of them may survive elsewhere.

// MaxScriptFileBytes bounds one YAML the listing or the loader will read. Real
// scripts in this tree are single-digit KiB; the listing (`automation-list`,
// GET /automation/scripts) reads *every* YAML in the directory into memory, so
// one stray multi-gigabyte file (a capture dd'd into automations/, a misnamed
// export) would OOM the daemon on a read-only GET. Oversized files are refused
// with a named error, never parsed.
const MaxScriptFileBytes = 4 << 20

// DefaultImageConfidence is the threshold used when a step sets neither
// `confidence` nor `similarity`. (Was pkg/automation/finder.go's
// defaultImageConfidence.)
const DefaultImageConfidence = 0.90

// The plausible band for the factor captured-width / scale_ref, checked by the
// engine's templateScale before any resample. A resized mirror or a re-cut
// template stays inside it; outside it the number in the script is a typo, and
// a typo'd `scale_ref: 68` on a live bot (x15.9 on a 1080 px capture) must fail
// loudly, not degrade to a quiet 1:1 miss. MaxScaleFactor's wider
// 0.25..4.0 guard stays the matcher's last line of defence for factors handed
// to it directly. THESE ARE TWO DIFFERENT BANDS on purpose: PlausibleScale* is
// the step-level (script-author) band, MaxScaleFactor is the matcher's
// resample band; do not merge them.
const (
	PlausibleScaleMin = 0.4
	PlausibleScaleMax = 2.5
)

// MaxScaleFactor is the widest resample a template may ask for, in either
// direction ([1/MaxScaleFactor, MaxScaleFactor]). A capture more than 4x off
// is not a resized mirror, it is a wrong number in the script. (Was
// pkg/automation/finder.go's maxScaleFactor.)
const MaxScaleFactor = 4.0

// The band `auto_scale: true` sweeps template resample factors over, and how that
// sweep is paid for. auto_scale exists because a crop's size is decided twice — once
// by whatever was on screen when it was cut (a window, a scaled preview, a phone at
// another --max-size) and once by the frame the bot actually captures — and only one
// of those two is a number in the script. 0.5–2.0 brackets "the mirror was resized"
// and "the crop came from a preview or a HiDPI copy" without reaching the sizes that
// PlausibleScale* already refuses as typos.
//
// AutoScaleRatio is the geometric step of the ladder (every factor is 1.12x the one
// before, which is ~1/8 of an octave: fine enough that a text crop never loses more
// than a few points of score between two rungs, coarse enough that the band costs 13
// passes instead of 60). AutoScaleStride is the coarse grid step of the ranking pass:
// ranking scales does not need the exact pixel, and the stride makes the sweep about
// 9x cheaper; the winner is then re-measured at full resolution.
const (
	AutoScaleMin    = 0.5
	AutoScaleMax    = 2.0
	AutoScaleRatio  = 1.12
	AutoScaleStride = 3
)

// MinTemplateWidth is a LINT HEURISTIC, not an engine rule: the matcher never
// refuses a template for being narrow. What the engine actually requires is in
// pkg/automation/finder.go's checkScale (:204-219) — the resampled template
// must be at least a pixel on each axis and must FIT the frame it is searched
// in, and a 4 px crop satisfies both. What this number says is that a template
// rendered narrower than 24 px carries too little structure for a threshold to
// mean anything (the AGENTS.md "keep the mirror big enough to read" lesson, on
// the other axis). It therefore gates only the lint's `scale_too_small` chip,
// which is an Info: worth saying out loud, never a reason to refuse a save.
// A script that legitimately matches a 12 px crop is not wrong; the chip is.
const MinTemplateWidth = 24

// The bounds on externally-supplied target values (a YAML `target:` block or an
// HTTP request target). AGENTS.md: any path that sizes an allocation from
// YAML/JSON input needs a refusal *before* the allocation — `checkScale` in
// pkg/automation/finder.go is the model, these are its target equivalents.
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

// TargetTypeNames returns the canonical backend names in the order an error
// message should list them: the exact order zen-cap's
// pkg/target.CanonicalTypes() yields (pkg/target/target.go's canonicalTypeOrder
// — x11, vnc, adb, wda, vfb). autodsl is a pure module and cannot import
// zen-cap/pkg/target, so this list is a hand-kept mirror; the drift is caught
// by a test in plan step 6, when the bounds move alongside it.
func TargetTypeNames() []string {
	return []string{"x11", "vnc", "adb", "wda", "vfb"}
}
