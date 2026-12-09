package automation

import (
	"autodsl"
)

// The stored-script reader lives in pkg/autodsl (module `autodsl`,
// scripts.go there) so cmd/autopad lists, reads and loads the very same files
// with the very same rules — the same size bound, the same lowercase
// `.yaml`/`.yml` decision, the same listing order, the same error strings.
// What is left here is the forwarding layer: the names the CLI
// (`automation_list.go`), the HTTP API (`api_run.go`, `api_automation.go`) and
// `automation_run.go` already call, kept so those files and their observable
// output are untouched by the move.

// maxScriptFileBytes bounds one YAML the listing or the loader will read. The
// value is single-sourced in pkg/autodsl/consts.go (MaxScriptFileBytes); this
// is a forwarding const — scripts_test.go names it, and oversized files are
// refused with a named error, never parsed (AGENTS.md's bound-before-buffer rule).
const maxScriptFileBytes = autodsl.MaxScriptFileBytes

// ScriptSummary is one stored automation as the listing tools describe it; the
// type (and its `file` json tag, which automation_list.go prints) is the DSL's.
type ScriptSummary = autodsl.ScriptSummary

// ListStoredScripts reads every YAML automation in dir and says whether it would run.
// A file that does not parse is still listed — an agent needs to learn about the one
// script it just broke, not have it silently disappear from the listing.
func ListStoredScripts(dir string) ([]ScriptSummary, error) { return autodsl.ListStoredScripts(dir) }

// FilterValidScripts is the one definition of "which stored scripts would run":
// it keeps the scripts whose Valid agrees with wantValid. The predicate lives
// with the linter-side reader, not in a caller, so the two transports cannot drift.
func FilterValidScripts(scripts []ScriptSummary, wantValid bool) []ScriptSummary {
	return autodsl.FilterValidScripts(scripts, wantValid)
}

// FlattenSteps expands a step list so the children of every control-flow step are at
// the top level: used for honest step counts, never for execution.
func FlattenSteps(steps []Step) []Step { return autodsl.FlattenSteps(steps) }

// LoadScript resolves "name" against the configured automations directory, or a path
// to a YAML file anywhere, and reports the directory relative template paths resolve
// against. Both the CLI (`automation-run`) and the HTTP API go through here.
func LoadScript(which, autoDir string) (Script, string, error) {
	return autodsl.LoadScript(which, autoDir)
}
