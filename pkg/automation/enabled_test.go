package automation

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"autodsl"
	"zen-cap/pkg/config"
)

// enabled_test.go is plan step 11 (§5-D4, F21): `enabled: false` is honoured
// by the engine, not just drawn as a checkbox. No test here needs a display —
// the fake target from repeat_test.go (newLoopTarget / newMockTarget) records
// every injected input, so "did not run" is a fact about a slice, not about a
// skipped test.

func boolOff() *bool { f := false; return &f }
func boolOn() *bool  { o := true; return &o }

// logCollector is a Logger that keeps every formatted line.
type logCollector struct{ lines []string }

func (l *logCollector) logf(format string, args ...interface{}) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logCollector) contains(sub string) int {
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

func TestDisabledStepIsNotExecuted(t *testing.T) {
	mt := newMockTarget(nil)
	logs := &logCollector{}
	ctx := &ExecContext{
		Target:    mt,
		AbortChan: make(chan struct{}),
		Logger:    logs.logf,
		Config:    &config.Config{OutputDir: t.TempDir()},
		Variables: map[string]interface{}{},
	}
	// A click the mock WOULD record (compare TestScrollDirections' pattern):
	// the assertion "the step did not run" is the empty clicks slice.
	steps := []Step{{Action: "click", X: 10, Y: 20, Enabled: boolOff()}}
	if err := executeStepList(steps, ctx); err != nil {
		t.Fatalf("a skipped step is not an error: %v", err)
	}
	if len(mt.clicks) != 0 {
		t.Errorf("the disabled click reached the target: %+v", mt.clicks)
	}
	if n := logs.contains("Skipping step click (enabled: false)"); n != 1 {
		t.Errorf("want one skip line, got %d in %v", n, logs.lines)
	}
	// §5-D4's accepted consequence (F14): the skip returns nil, so the caller
	// records the step like any success. With no tracker nothing is appended,
	// but the list continued past the step — the run ended clean above.
}

func TestEnabledStepStillRuns(t *testing.T) {
	// The control: the same click with the key absent (nil) and with
	// `enabled: true` both reach the target, and neither logs a skip.
	for _, tc := range []struct {
		name string
		on   *bool
	}{
		{"nil means enabled", nil},
		{"explicit true", boolOn()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mt := newMockTarget(nil)
			logs := &logCollector{}
			ctx := &ExecContext{
				Target:    mt,
				AbortChan: make(chan struct{}),
				Logger:    logs.logf,
				Config:    &config.Config{OutputDir: t.TempDir()},
				Variables: map[string]interface{}{},
			}
			steps := []Step{{Action: "click", X: 10, Y: 20, Enabled: tc.on}}
			if err := executeStepList(steps, ctx); err != nil {
				t.Fatalf("enabled click: %v", err)
			}
			if len(mt.clicks) != 1 {
				t.Fatalf("the step did not reach the target: %+v", mt.clicks)
			}
			if n := logs.contains("(enabled: false)"); n != 0 {
				t.Errorf("an enabled step logged a skip: %v", logs.lines)
			}
		})
	}
}

func TestDisabledStepStillResolvesGotoLabel(t *testing.T) {
	// §10 F14, measured here rather than asserted from the plan: the label
	// search in executeStepList never consults Enabled, so `goto` to a
	// disabled label RESOLVES (it is not a dangling goto), execution lands on
	// the disabled step, the engine skips it, and the list resumes at the NEXT
	// step. The guard: if the label search ever learns to refuse disabled
	// steps, this run ends with a goto_target_not_found error instead.
	mt := newMockTarget(nil)
	logs := &logCollector{}
	ctx := &ExecContext{
		Target:    mt,
		AbortChan: make(chan struct{}),
		Logger:    logs.logf,
		Config:    &config.Config{OutputDir: t.TempDir()},
		Variables: map[string]interface{}{},
	}
	steps := []Step{
		{Action: "var", Name: "hops", Value: 0},
		{Action: "click", Label: "retry", X: 5, Y: 5, Enabled: boolOff()},
		{Action: "var", Name: "hops", Value: "${hops} + 1"},
		{Action: "goto", Target: "retry", When: "${hops} < 2"},
		{Action: "log", Message: "landed"},
	}
	if err := executeStepList(steps, ctx); err != nil {
		t.Fatalf("the goto into the disabled label must resolve, got: %v", err)
	}
	// Two visits (initial pass + one hop back), each skipped, each as the
	// enabled:false skip — never as a click.
	if len(mt.clicks) != 0 {
		t.Errorf("the disabled label's click ran: %+v", mt.clicks)
	}
	if n := logs.contains("Skipping step click (enabled: false)"); n != 2 {
		t.Errorf("want the skip logged twice (initial pass + goto visit), got %d: %v", n, logs.lines)
	}
	if n := logs.contains("landed"); n != 1 {
		t.Errorf("execution must resume AFTER the disabled step exactly once, got %d: %v", n, logs.lines)
	}
}

// TestDisabledFirstStepOfShippedExampleIsSkipped is the acceptance-d proof on
// a REAL file: a temp-dir copy of Example_Reward_Clicker.yaml with
// `enabled: false` on its first step still validates, still loads through
// autodsl.LoadScript, and the engine skips that step instead of waiting 3s.
// automations/ itself is only ever READ.
func TestDisabledFirstStepOfShippedExampleIsSkipped(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "automations", "Example_Reward_Clicker.yaml"))
	if err != nil {
		t.Fatalf("read the shipped example: %v", err)
	}
	// The first step is `- action: wait` + `duration: 3s`; toggle it off.
	patched := strings.Replace(string(src),
		"    - action: wait\n      duration: 3s\n",
		"    - action: wait\n      duration: 3s\n      enabled: false\n", 1)
	if patched == string(src) {
		t.Fatal("the shipped example no longer starts with the wait step this test patches; re-anchor the edit")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "Example_Reward_Clicker.yaml")
	if err := os.WriteFile(path, []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}

	script, scriptDir, err := autodsl.LoadScript(path, dir)
	if err != nil {
		t.Fatalf("LoadScript on a script with enabled: false: %v", err)
	}
	if script.Steps[0].IsEnabled() {
		t.Fatal("the key was dropped by the decoder (the F1 bug class)")
	}
	if diags := autodsl.ValidateScript(script); len(diags.Errors()) > 0 {
		t.Fatalf("enabled: false must validate clean, got %v", diags.Errors())
	}

	mt := newMockTarget(nil)
	logs := &logCollector{}
	ctx := &ExecContext{
		Target:    mt,
		AbortChan: make(chan struct{}),
		Logger:    logs.logf,
		Config:    &config.Config{OutputDir: t.TempDir()},
		ScriptDir: scriptDir,
		Variables: map[string]interface{}{},
	}
	start := time.Now()
	if err := executeStepList(script.Steps, ctx); err != nil {
		t.Fatalf("running the patched example: %v", err)
	}
	if n := logs.contains("Skipping step wait (enabled: false)"); n != 1 {
		t.Errorf("the patched first step was not skipped: %v", logs.lines)
	}
	// The rest of the script still ran — the mock saw the click and the type,
	// and the SECOND wait (500ms) is what bounds the elapsed time: the 3s
	// first wait was skipped, not slept through.
	if len(mt.clicks) != 1 || len(mt.types) != 1 || len(mt.keys) != 1 {
		t.Errorf("the enabled steps did not run: clicks=%d types=%d keys=%d", len(mt.clicks), len(mt.types), len(mt.keys))
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("the disabled 3s wait looks like it slept: %v", el)
	}
}
