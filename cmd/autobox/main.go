// Command autobox is a standalone X11 automation test fixture: it renders a
// declared scene into one window and reports every X event it receives, in
// both client and root coordinates, so an automation agent can prove that a
// click landed where the engine claimed. See
// ARCHITECTURE_PLAN_autobox-automation-sandbox.md (repo root) for the whole
// design; cmd/autobox/README.md (plan row 39) is the agent contract.
//
// main.go is blueprint row 29: ParseFlags → the headless early exits
// (-version, -print-config, -check: ALL open no X connection) → signal-
// bound Run → os.Exit(1) with the error printed on failure. The exit
// decision lives HERE and only here — no handler, no subsystem ever calls
// os.Exit (row 28's teardown contract).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	cfg, err := ParseFlags(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "autobox: %v\n%s\n", err, Usage())
		os.Exit(2)
	}

	if cfg.Version {
		fmt.Printf("autobox %s\n", Version)
		return
	}

	// -print-config: deterministic resolved config as JSON, NO X (row 29).
	if cfg.PrintConfig {
		if err := cfg.Validate(); err != nil {
			// The display guard etc. must still be visible in the doc;
			// print-config reports the refusal as data, not as a failure,
			// so it stays usable for a lab that greps it before deciding.
			fmt.Fprintf(os.Stderr, "autobox: note: config would refuse to run: %v\n", err)
		}
		b, err := printConfigJSON(cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "autobox: print-config: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(b))
		return
	}

	// -check: resolve the whole scene HEADLESS, print the ledger as JSON,
	// exit 0 unless an error-level check fired (row 29 "Done when").
	if cfg.Check {
		ledger, err := CheckScene(cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "autobox: check: %v\n", err)
			os.Exit(1)
		}
		b, err := json.MarshalIndent(ledger, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "autobox: check: marshal ledger: %v\n", err)
			os.Exit(1)
		}
		if ledger == nil {
			fmt.Println("[]")
		} else {
			fmt.Println(string(b))
		}
		if LedgerHasError(ledger) {
			fmt.Fprintln(os.Stderr, "autobox: check: error-level checks fired")
			os.Exit(1)
		}
		return
	}

	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "autobox: %v\n", err)
		os.Exit(1)
	}

	// SIGINT/SIGTERM cancel the run context; Run's teardown (srv.Shutdown,
	// flush, win.Close) is the ONLY shutdown path (row 28).
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := Run(ctx, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "autobox: %v\n", err)
		os.Exit(1)
	}
}
