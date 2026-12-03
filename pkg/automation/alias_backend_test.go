package automation

import (
	"testing"
)

// The alias table of defect B: every accepted spelling of a backend must take
// the SAME path as its canonical name — the pointer-lock key included. The
// hazard was that backendOf (and TargetSpecFromScript's Backend) returned the
// RAW type string, while pointerLockKey matches only "", "x11", "vfb": a script
// with `target: {type: local}` therefore did XTEST injection on a REAL display
// with NO LOCK, and `type: xvfb` escaped the explicit-display lock. The
// canonicalisation now happens once at the edge (backendOf normalises;
// TargetSpecFromScript writes the canonical name into TargetSpec.Backend), so
// every comparison downstream may assume canonical values.
//
// The table is NOT vacuous: before the fix, "local" and "xvfb"/"virtualdisplay"
// produce a DIFFERENT lock key ("" instead of the display) than their
// canonical forms, and "local" skipped OpenTarget's window resolution
// entirely — the alias rows below fail on the old code by construction.
func TestAliasBackendsMatchCanonicalForms(t *testing.T) {
	const display = ":9"
	cases := []struct {
		alias   string
		canon   string
		lockKey string // pointerLockKey result for an x11/vfb backend on `display`
	}{
		{"local", "x11", display},          // XTEST on the real display: MUST lock
		{"x11", "x11", display},            // canonical control
		{"android", "adb", ""},             // device input: never the host pointer
		{"scrcpy", "adb", ""},              // alias of android: same answer
		{"adb", "adb", ""},                 // canonical control
		{"ios", "wda", ""},                 // device endpoint: no host pointer
		{"wda", "wda", ""},                 // canonical control
		{"xvfb", "vfb", display},           // XTEST on an EXPLICIT display: MUST lock
		{"virtualdisplay", "vfb", display}, // alias of vfb: same answer
		{"vfb", "vfb", display},            // canonical control
	}
	for _, tc := range cases {
		t.Run(tc.alias, func(t *testing.T) {
			script := Script{Target: &TargetConfig{Type: tc.alias, Display: display}}

			// 1. The canonicalised backend name every comparison uses.
			if got := backendOf(script); got != tc.canon {
				t.Errorf("backendOf(type=%q) = %q, want the canonical %q", tc.alias, got, tc.canon)
			}

			// 2. The pointer-lock key of a run with this script (the exact call
			// chain runLockKey/acquireRunLock use): identical to the canonical
			// spelling's answer.
			got := pointerLockKey(backendOf(script), scriptLockDisplay(script))
			wantScript := Script{Target: &TargetConfig{Type: tc.canon, Display: display}}
			want := pointerLockKey(backendOf(wantScript), scriptLockDisplay(wantScript))
			if got != tc.lockKey || got != want {
				t.Errorf("lock key for type=%q = %q, want %q (the canonical %q gives %q)",
					tc.alias, got, tc.lockKey, tc.canon, want)
			}

			// 3. The lock key the RUN takes (runLockKey on RunOptions), which is
			// what an alias escaped before the fix.
			if key := runLockKey(RunOptions{Script: script}); key != want {
				t.Errorf("runLockKey for type=%q = %q, want %q", tc.alias, key, want)
			}

			// 4. TargetSpec.Backend is canonical: this is the value OpenTarget's
			// `Backend == "x11"` window gate and target.Config carry downstream.
			if b := TargetSpecFromScript(script, nil).Backend; b != tc.canon {
				t.Errorf("TargetSpecFromScript(type=%q).Backend = %q, want %q", tc.alias, b, tc.canon)
			}
		})
	}
}

// TestBackendOfQuoting: an unknown type is returned verbatim (target.New and
// the HTTP 400 refuse it, quoting what the user typed), and an omitted target
// stays the documented x11 default.
func TestBackendOfUnknownAndDefault(t *testing.T) {
	if got := backendOf(Script{Target: &TargetConfig{Type: "nintendo"}}); got != "nintendo" {
		t.Errorf("unknown type = %q, want it verbatim for the error message", got)
	}
	if got := backendOf(Script{}); got != "x11" {
		t.Errorf("no target = %q, want the x11 default", got)
	}
	// Case and space tolerance comes from NormalizeType: " X11 " is x11.
	if got := backendOf(Script{Target: &TargetConfig{Type: " Local "}}); got != "x11" {
		t.Errorf("type=%q = %q, want x11", " Local ", got)
	}
}
