package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jezek/xgbutil"

	"zen-cap/pkg/automation"
)

// TestHTTPExecAndRunAreMappedOnly is the HTTP half of ITEM 5: exec and run must
// answer a selector that matches ONLY a minimized window the same way —
// exec/run one-shot with a 404, each strict loop round with a hard
// window_missing — and never by binding the minimized window the way the CLI
// rule (automation.ResolveWindow) is allowed to.
//
// There was no fake window-listing seam before this change (the existing API
// tests either assert the no-display errors or skip when $DISPLAY is set), so
// the fakes here use the two seams pkg/automation now exports for tests:
// SetWindowListingForTest (what FindWindow/ResolveWindow enumerate) and
// SetWindowResolutionForTest (what OpenTarget asks, and with which policy).
// The full POST handlers cannot be driven headless — perform() connects to X
// before it resolves — but both transports resolve through the ONE call
// asserted below (api_automation.go perform: spec.sel.lookup), which is what
// makes "answer identically" true by construction rather than by two tables.
func TestHTTPExecAndRunAreMappedOnly(t *testing.T) {
	visible := automation.WindowInfo{ID: 0x100, Title: "Visible app", Class: "visible", MapState: "viewable", Geometry: automation.WindowGeom{W: 800, H: 600}}
	mirror := automation.WindowInfo{ID: 0x200, Title: "Pixel 3a mirror", Class: "scrcpy", MapState: "unmapped", Geometry: automation.WindowGeom{W: 500, H: 1030}}

	automation.SetWindowListingForTest(
		func(*xgbutil.XUtil) ([]automation.WindowInfo, error) { return []automation.WindowInfo{visible}, nil },
		func(*xgbutil.XUtil) ([]automation.WindowInfo, error) {
			return []automation.WindowInfo{visible, mirror}, nil
		},
		func() {
			xu := &xgbutil.XUtil{} // non-nil; the fake listers never touch it
			// The read-only selector branches of the door both transports
			// walk before the gate.
			for _, sel := range []TargetSelector{
				{Window: "Pixel 3a"},                  // title/class fragment branch
				{Title: "Pixel 3a", NoActivate: true}, // read-only pid/class/title branch
			} {
				_, apiErr := sel.lookup(xu)
				if apiErr == nil || apiErr.Status != http.StatusNotFound || apiErr.Code != codeWindowNotFound {
					t.Errorf("lookup(%+v) = %v, want 404 window_not_found", sel, apiErr)
				}
			}
			// Positive control: the fake desktop is really consulted — a
			// mapped match resolves through the same door.
			id, apiErr := (TargetSelector{Title: "Visible app", NoActivate: true}).lookup(xu)
			if apiErr != nil || id != 0x100 {
				t.Fatalf("mapped control selector: id=0x%x err=%v", id, apiErr)
			}
			// And the minimized window EXISTS on this fake desktop: the CLI
			// policy binds it, so the 404 above is the policy, not absence.
			if _, err := automation.ResolveWindow(xu, &automation.WindowTarget{Title: "Pixel 3a"}); err != nil {
				t.Errorf("AllowMinimized (the CLI rule) must still bind the minimized mirror: %v", err)
			}
			// The pid/class/title branch WITHOUT no_activate is deliberately
			// not exercised: its miss sits in resolveAndActivateWindow's 5 s
			// launch wait. It calls the same MappedOnly FindWindow as the
			// branches above.
		})

	// The loop's per-round re-resolve (api_run.go RepeatOptions{StrictWindow,
	// WindowPolicy: MappedOnly} → RunSteps → openRunTarget): same selector,
	// strict failure, and the round must ask the resolver for the policy the
	// TRANSPORT set — MappedOnly, the same rule the 404 above came from. Before
	// the fix the policy was DERIVED from StrictWindow in openRunTarget; it is
	// now an explicit field, set at every call site (api_automation.go perform,
	// api_run.go / automation_run.go RunRepeated, engine.go RunScript).
	var gotPolicy automation.WindowPolicy
	asked := false
	automation.SetWindowResolutionForTest(
		func(_ string, _ *automation.WindowTarget, p automation.WindowPolicy) (automation.WindowInfo, bool, error) {
			gotPolicy, asked = p, true
			return automation.WindowInfo{}, false, errors.New(`no window matching pid=0 class="" title="Pixel 3a"`)
		},
		func() {
			var log []string
			res, runErr := automation.RunSteps(automation.RunOptions{
				Script: automation.Script{
					Name:   "bot",
					Window: &automation.WindowTarget{Title: "Pixel 3a"},
					Steps:  []automation.Step{{Action: "wait", Duration: "1ms"}},
				},
				Config:       testConfig(),
				StrictWindow: true,
				WindowPolicy: automation.MappedOnly, // what the HTTP loop now passes
				OnLog:        func(f string, args ...interface{}) { log = append(log, fmt.Sprintf(f, args...)) },
			})
			if !asked {
				t.Fatal("the strict round never asked the resolver")
			}
			if gotPolicy != automation.MappedOnly {
				t.Errorf("round asked policy %v, want MappedOnly", gotPolicy)
			}
			if runErr == nil || runErr.Code != automation.CodeWindowMissing {
				t.Fatalf("strict round on a minimized-only selector = %v, want a %s failure", runErr, automation.CodeWindowMissing)
			}
			if len(res.Steps) != 0 {
				t.Errorf("a strict miss must stop the run before step 1, ran: %+v", res.Steps)
			}
			if strings.Contains(strings.Join(log, "\n"), "(minimized)") {
				t.Errorf("a MappedOnly round must never bind a minimized window, log: %v", log)
			}
		})
}

// TestHTTPExecScriptWindowNeverBindsMinimized is the defect-A regression:
// POST /automation/exec {"script": X} whose YAML carries a `window:` block,
// re-resolved INSIDE the run with no window in the request (perform passes
// WindowID 0 and does NOT set StrictWindow). Before the fix, openRunTarget
// derived the policy from StrictWindow, so this shape inherited the script's
// AllowMinimized default and an agent could get bound to a minimized window —
// the contract ZEN_CAP_SERVER_API.md states as "HTTP is MappedOnly everywhere".
//
// The full handler cannot run headless (perform connects to X before the run),
// so the test drives the two RunOptions SHAPES the transports now build —
// perform's (MappedOnly, no StrictWindow) and RunScript's (AllowMinimized) —
// against a fake resolver that behaves exactly like resolveWindowSel on the
// windows_test.go fakeDesktop: the only match for "Pixel 3a" is minimized, so
// MappedOnly misses and AllowMinimized binds. The CLI half proves the fake
// desktop really has the minimized window: the same script run through the
// CLI entry point (automation.RunScript, what `automation-run` and the picker
// call) must bind it and SAY "(minimized)".
func TestHTTPExecScriptWindowNeverBindsMinimized(t *testing.T) {
	t.Setenv("DISPLAY", "") // headless: after the seam, target.New fails without touching X
	asked := map[automation.WindowPolicy]int{}
	automation.SetWindowResolutionForTest(
		func(_ string, _ *automation.WindowTarget, p automation.WindowPolicy) (automation.WindowInfo, bool, error) {
			asked[p]++
			if p == automation.AllowMinimized {
				return automation.WindowInfo{ID: 0x200}, true, nil // the minimized mirror
			}
			return automation.WindowInfo{}, false, errors.New(`no window matching pid=0 class="" title="Pixel 3a"`)
		},
		func() {
			script := automation.Script{
				Name:   "mirror-bot",
				Window: &automation.WindowTarget{Title: "Pixel 3a"},
				Steps:  []automation.Step{{Action: "wait", Duration: "1ms"}},
			}
			collect := func(log *[]string) func(string, ...interface{}) {
				return func(f string, args ...interface{}) { *log = append(*log, fmt.Sprintf(f, args...)) }
			}

			// (1) The HTTP exec shape: WindowID 0, no StrictWindow, policy set by
			// the transport (api_automation.go perform). The minimized window must
			// NOT be bound: the resolver is asked MappedOnly, and the "(minimized)"
			// target line must never appear.
			var httpLog []string
			_, httpErr := automation.RunSteps(automation.RunOptions{
				Script:       script,
				Config:       testConfig(),
				WindowPolicy: automation.MappedOnly, // exactly what perform passes
				OnLog:        collect(&httpLog),
			})
			if asked[automation.MappedOnly] == 0 {
				t.Fatal("the HTTP-shaped run never asked the resolver")
			}
			joined := strings.Join(httpLog, "\n")
			if strings.Contains(joined, "(minimized)") {
				t.Errorf("an HTTP-shaped run bound a minimized window: %q", joined)
			}
			if !strings.Contains(joined, "Running in absolute screen space") {
				t.Errorf("the MappedOnly miss must warn and continue (perform is not strict on misses): %q", joined)
			}
			if httpErr == nil {
				t.Error("headless run should have failed at target creation")
			}

			// (2) The CLI shape — the REAL entry point, not a mimic: RunScript is
			// what `automation-run` (one-shot) and the Alt+a picker call, and it
			// passes AllowMinimized (engine.go). The same fake desktop must bind,
			// with the minimized binding stated out loud.
			var cliLog []string
			_ = automation.RunScript(script, testConfig(), "", nil, collect(&cliLog))
			if asked[automation.AllowMinimized] == 0 {
				t.Fatal("RunScript never asked the resolver under AllowMinimized")
			}
			cliJoined := strings.Join(cliLog, "\n")
			if !strings.Contains(cliJoined, "Target window resolved: WID=512 (minimized)") {
				t.Errorf("the CLI run of the same script must bind the minimized mirror and say so, log: %q", cliJoined)
			}
		})
}
