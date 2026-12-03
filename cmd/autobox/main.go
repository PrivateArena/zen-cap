// Command autobox is a standalone X11 automation test fixture: it renders a
// declared scene into one window and reports every X event it receives, in
// both client and root coordinates, so an automation agent can prove that a
// click landed where the engine claimed. See
// ARCHITECTURE_PLAN_autobox-automation-sandbox.md (repo root) for the whole
// design; cmd/autobox/README.md (plan row 39) is the agent contract.
//
// TODO(S14): REPLACE THIS FILE WHOLESALE (blueprint row 29).
//
// This placeholder exists ONLY so `go build ./...` has a main function: the
// directory would otherwise contain nothing but _test.go files (plan rows
// 34/35 land in this step), and Go refuses to build a package main without
// main(). The real CLI (rows 27-29: flag parsing, spec load, sandbox wiring,
// HTTP API, READY line) arrives in plan step S14 and must delete everything
// below.
package main

func main() {
	panic("autobox: CLI wiring lands in plan step S14 (rows 27-29); this is a placeholder, see ARCHITECTURE_PLAN_autobox-automation-sandbox.md")
}
