package automation

import (
	"fmt"
	"strings"
	"testing"
)

// The policy axis of ITEM 5: WHO may bind a minimized window is decided here,
// at the seam between a transport and the shared resolver. These tests stub
// resolveSpecWindow (the one place a by-title/class spec meets the X server)
// and pin which WindowPolicy each transport asks for — the part of the rule
// that the matching table in windows_test.go cannot see.

// TestOpenRunTargetPolicyFollowsTransport pins the fixed rule: the policy is
// the TRANSPORT's field on RunOptions, copied verbatim into the spec — it is
// no longer derived from StrictWindow (that derivation is how an HTTP exec of a
// script, whose perform() call sets no StrictWindow, silently inherited the
// script's AllowMinimized and could bind a minimized window). The table uses
// the exact shapes the three transports now pass:
// perform (MappedOnly, no StrictWindow), a looping HTTP round (MappedOnly +
// StrictWindow), the CLI (AllowMinimized).
func TestOpenRunTargetPolicyFollowsTransport(t *testing.T) {
	titled := func() RunOptions {
		return RunOptions{Script: Script{Name: "s", Window: &WindowTarget{Title: "mirror"}}}
	}
	cases := []struct {
		name string
		opts func() RunOptions
		want WindowPolicy
		// strictMiss: the stubbed miss must end the run as window_missing
		// instead of falling back to absolute screen space.
		strictMiss bool
	}{
		// The HTTP exec / one-shot run shape (api_automation.go perform): the
		// transport says MappedOnly even though it does not set StrictWindow.
		{"http exec (perform) is MappedOnly", func() RunOptions {
			o := titled()
			o.WindowPolicy = MappedOnly
			return o
		}, MappedOnly, false},
		// The HTTP loop round (repeat.go runOnce ← RepeatOptions ← api_run.go):
		// MappedOnly AND a miss is a hard window_missing — never a click on
		// stale minimized geometry.
		{"http strict round is MappedOnly", func() RunOptions {
			o := titled()
			o.StrictWindow = true
			o.WindowPolicy = MappedOnly
			return o
		}, MappedOnly, true},
		// The CLI/YAML path keeps AllowMinimized (RunScript, a RunRepeated round
		// from automation-run): a script about to restore its window must still
		// be able to name it.
		{"script (CLI) is AllowMinimized", func() RunOptions {
			o := titled()
			o.WindowPolicy = AllowMinimized
			return o
		}, AllowMinimized, false},
		// The zero value is the SAFE answer: a caller that forgets the field gets
		// MappedOnly, never a surprise minimized binding.
		{"forgotten field defaults to MappedOnly", titled, MappedOnly, false},
		// StrictWindow alone must NOT grant AllowMinimized — the axis that used
		// to be derived. (And the reverse of the old bug: a strict round asking
		// for AllowMinimized is bound by the policy it asked for, which is why
		// the transports, not this function, decide.)
		{"StrictWindow does not imply the policy", func() RunOptions {
			o := titled()
			o.StrictWindow = true
			o.WindowPolicy = AllowMinimized
			return o
		}, AllowMinimized, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []WindowPolicy
			var lines []string
			old := resolveSpecWindow
			defer func() { resolveSpecWindow = old }()
			resolveSpecWindow = func(_ string, _ *WindowTarget, p WindowPolicy) (WindowInfo, bool, error) {
				got = append(got, p)
				return WindowInfo{}, false, fmt.Errorf("no window matching pid=0 class=%q title=%q", "", "mirror")
			}
			logf := func(f string, args ...interface{}) { lines = append(lines, fmt.Sprintf(f, args...)) }
			opts := tc.opts()
			_, _, err := openRunTarget(opts, NewRunToken(""), logf)
			if len(got) != 1 {
				t.Fatalf("resolver consulted %d times (%v), want once", len(got), got)
			}
			if got[0] != tc.want {
				t.Errorf("policy asked for = %v, want %v", got[0], tc.want)
			}
			if err == nil {
				t.Fatal("openRunTarget succeeded with no display and no target")
			}
			if tc.strictMiss {
				if err.Code != CodeWindowMissing {
					t.Errorf("strict miss = %v (code %s), want a %s RunError", err, err.Code, CodeWindowMissing)
				}
			} else if !strings.Contains(strings.Join(lines, "\n"), "Running in absolute screen space") {
				t.Errorf("the lenient miss must warn and continue, log: %v", lines)
			}
		})
	}
}

// TestOpenTargetReportsMinimizedBinding pins the log of ITEM 5: a run that
// scoped itself to an unmapped window must SAY so ("WID=… (minimized)"), so a
// stale-geometry click is visible in the trace instead of a silent lie. A
// mapped binding stays unmarked.
func TestOpenTargetReportsMinimizedBinding(t *testing.T) {
	cases := []struct {
		name      string
		minimized bool
		want      string
	}{
		{"mapped", false, "[Automation] Target window resolved: WID=1365"},
		{"minimized", true, "[Automation] Target window resolved: WID=1365 (minimized)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var lines []string
			old := resolveSpecWindow
			defer func() { resolveSpecWindow = old }()
			resolveSpecWindow = func(_ string, _ *WindowTarget, _ WindowPolicy) (WindowInfo, bool, error) {
				return WindowInfo{ID: 0x555}, tc.minimized, nil
			}
			spec := TargetSpec{
				Window:       &WindowTarget{Title: "mirror"},
				WindowPolicy: AllowMinimized,
				Logf:         func(f string, args ...interface{}) { lines = append(lines, fmt.Sprintf(f, args...)) },
			}
			// Headless, the target creation after the resolve fails;
			// what is under test is the line written before it.
			_, _, _ = OpenTarget(spec)
			joined := strings.Join(lines, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Errorf("log = %q, want it to contain %q", joined, tc.want)
			}
		})
	}
}

// TestOpenRunTargetEnumerationIsNotWindowMissing pins defect D at the policy
// consumer: when the enumeration FAILED (dead connection), a strict run must
// report an X error the agent can act on — NOT CodeWindowMissing, whose whole
// advice is "re-enumerate windows", bad advice for a server that is gone. The
// listing seam returning a plain miss keeps the window_missing answer (that
// half is pinned by the table above).
func TestOpenRunTargetEnumerationIsNotWindowMissing(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string // run code
	}{
		{"enumeration failed", fmt.Errorf("%w: x: connection gone", ErrWindowEnumeration), CodeXError},
		{"selector missed", fmt.Errorf("no window matching pid=0 class=%q title=%q", "", "mirror"), CodeWindowMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := resolveSpecWindow
			defer func() { resolveSpecWindow = old }()
			resolveSpecWindow = func(_ string, _ *WindowTarget, _ WindowPolicy) (WindowInfo, bool, error) {
				return WindowInfo{}, false, tc.err
			}
			_, _, err := openRunTarget(RunOptions{
				Script:       Script{Name: "s", Window: &WindowTarget{Title: "mirror"}},
				StrictWindow: true,
				WindowPolicy: MappedOnly,
			}, NewRunToken(""), func(string, ...interface{}) {})
			if err == nil {
				t.Fatal("openRunTarget succeeded on a resolve failure")
			}
			if err.Code != tc.want {
				t.Errorf("code = %s (%v), want %s", err.Code, err, tc.want)
			}
			if tc.want == CodeXError && strings.Contains(err.Message, "no window matching") {
				t.Errorf("the enumeration failure must not surface the not-found wording: %q", err.Message)
			}
		})
	}
}

// TestOpenRunTargetRefusesBoundsBeforeAllocation is defect C's last line: the
// SAME automation.ValidateTargetBounds the HTTP 400 wraps runs in front of
// target.New for every path (the picker reaches the allocation with no
// ValidateScript in its chain), and the refusal names the field and range.
func TestOpenRunTargetRefusesBoundsBeforeAllocation(t *testing.T) {
	cases := []struct {
		name    string
		target  *TargetConfig
		wantMsg string
	}{
		{"vfb_width", &TargetConfig{Type: "vfb", VFBWidth: 99999}, "vfb_width"},
		{"vfb_height", &TargetConfig{Type: "vfb", VFBHeight: 9000}, "vfb_height"},
		{"scale", &TargetConfig{Type: "adb", Scale: 100}, "scale"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := openRunTarget(RunOptions{
				Script: Script{Name: "bomb", Target: tc.target, Steps: []Step{{Action: "log", Message: "x"}}},
			}, NewRunToken(""), func(string, ...interface{}) {})
			if err == nil {
				t.Fatalf("openRunTarget accepted an out-of-range %s", tc.name)
			}
			if err.Code != CodeBadRequest {
				t.Errorf("code = %s, want %s", err.Code, CodeBadRequest)
			}
			if !strings.Contains(err.Message, tc.wantMsg) || !strings.Contains(err.Message, "outside") {
				t.Errorf("the refusal must name the field and the range: %q", err.Message)
			}
		})
	}
}
