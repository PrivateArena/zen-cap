package autodsl

// interp.go is the second half of §5-D6: the exact set of wire fields the
// ENGINE substitutes ${name} in. pkg/automation/eval.go's InterpolateStep is
// the authority (it is the function the engine runs on every step before it
// dispatches), and this map is its mirror — pinned from the other side by
// TestInterpolableMatchesEval in pkg/automation, which reads the assignments
// out of eval.go with go/ast and compares them against Interpolable(). The
// drift test is the whole point: a GUI that promises `{{…}}` on a field the
// engine never touches writes a value that reaches the engine verbatim, and a
// GUI that refuses it on a field the engine DOES touch withholds the one
// spelling that works.
//
// Two fields the engine substitutes but that are NOT in this list, because
// they reach interpolation by another route and the lint must not call them
// dead:
//
//   - `value` (action: var) — evaluateValue calls Interpolate itself
//     (eval.go), so `value: "${a} + 1"` works;
//   - `args` (action: call) — each argument goes through evaluateValue too.
//
// The names are wire names (`window.title`, not `window`), because that is
// what the inspector addresses.

var interpolable = map[string]bool{
	"text":     true,
	"keys":     true,
	"duration": true,
	"image":    true,
	"timeout":  true,
	"target":   true,
	"command":  true,
	"message":  true,
	"title":    true,
	"output":   true,
	"region":   true,
	"language": true,
	"model":    true,
	"when":     true,
	"color":    true,
	// The window selector's two members, addressed as the inspector does.
	"window.title": true,
	"window.class": true,
	// The interface{} coordinates: InterpolateStep substitutes only when the
	// value it found is a string.
	"x":  true,
	"y":  true,
	"x2": true,
	"y2": true,
}

// Interpolable returns a copy of the wire-name set that
// pkg/automation/eval.go's InterpolateStep substitutes ${name} into. It is a
// copy: a caller that wrote into the returned map would silently change what
// the lint believes about the engine.
//
// A name absent from this map is a field the engine hands to its handler
// verbatim: `scale_ref: "${w}"` cannot even decode (the field is an int), and
// `button: "${b}"` reaches runClick as the five-character string. The lint
// calls the first case `uninterpolable` (lint.go).
func Interpolable() map[string]bool {
	out := make(map[string]bool, len(interpolable))
	for k, v := range interpolable {
		out[k] = v
	}
	return out
}

// interpolableWire is the internal, non-copying lookup used by the lint on a
// hot path (one call per dynamic field per step).
func interpolableWire(name string) bool { return interpolable[name] }
