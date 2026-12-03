package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/config"
)

// listOut is where `automation-list` writes. os.Stdout in a real run; a test points it
// at a buffer, because "which scripts does the operator end up seeing" is the whole
// content of this command.
var listOut io.Writer = os.Stdout

// handleAutomationList prints the stored automations and whether each would run.
//
// `GET /automation/scripts` prints the same data from the same function
// (automation.ListStoredScripts); this is the human half. Both are read-only, so either
// is safe to call while a bot is clicking.
//
// The broken ones are shown by default: the listing exists so an agent (or a human)
// learns about the script it just broke, which hiding them by default undid.
func handleAutomationList(args []string) error {
	fs := flag.NewFlagSet("automation-list", flag.ContinueOnError)
	all := fs.Bool("all", false, "also include the ones that would not run (already the default; kept so existing wrappers work)")
	validOnly := fs.Bool("valid", false, "show only the scripts that would run")
	jsonOut := fs.Bool("json", false, "machine-readable output, the same selection as the table")
	fs.Usage = func() {
		fmt.Println("Usage: zen-cap automation-list [-valid] [-json] [-all]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	// -all is what the listing does by default now. Reading the flag rather than
	// deleting it keeps `automation-list -all` working for the wrappers that pass it
	// today; the note is here so nobody gives it a second meaning by surprise.
	_ = all

	cfg, _, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	scripts, err := automation.ListStoredScripts(cfg.AutomationDir)
	if err != nil {
		return err
	}
	// -json gets the same selection as the table: a script that is hidden from the
	// human must not survive into the machine-readable answer (and vice versa).
	if *jsonOut {
		return writeScriptsJSON(listOut, selectScripts(scripts, *validOnly))
	}
	return writeScriptListing(listOut, cfg.AutomationDir, scripts, selectScripts(scripts, *validOnly))
}

// selectScripts applies the CLI's one filter. validOnly is opt-in: the default listing
// shows what is broken, because a script that does not parse is often the reason
// someone ran the command (scripts.go: "an agent needs to learn about the one script it
// just broke, not have it silently disappear from the listing").
//
// The predicate itself lives in automation.FilterValidScripts, next to the lister, so
// `GET /automation/scripts ?valid=` filters by the very same rule instead of a copy.
func selectScripts(scripts []automation.ScriptSummary, validOnly bool) []automation.ScriptSummary {
	if !validOnly {
		return scripts
	}
	return automation.FilterValidScripts(scripts, true)
}

// writeScriptListing prints the table. `all` is the directory's full listing and
// `shown` the selected part of it, because "there are no scripts here" and "everything
// here was filtered out" are different answers — the old code checked the count before
// filtering, so an all-invalid directory printed a bare header and nothing else.
func writeScriptListing(w io.Writer, dir string, all, shown []automation.ScriptSummary) error {
	if len(shown) == 0 {
		if len(all) == 0 {
			fmt.Fprintf(w, "no automation scripts in %s\n", dir)
			return nil
		}
		fmt.Fprintf(w, "no script in %s matches the filter (%d stored, all of them invalid: drop -valid to see them)\n", dir, len(all))
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SCRIPT\tSTEPS\tWINDOW\tVALID\tFILE")
	for _, s := range shown {
		status := "yes"
		if !s.Valid {
			status = s.Error
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s (%s)\n", s.Name, s.Steps, windowSelector(s.Window),
			status, s.File, ago(s.ModTime))
	}
	return tw.Flush()
}

// ago renders a modification time the way the table wants it, and says so when there is
// no mtime to talk about: a file whose stat failed keeps a zero ModTime, and "53 years…"
// is not an honest answer.
func ago(t time.Time) string {
	if t.IsZero() {
		return "unknown mtime"
	}
	return time.Since(t).Truncate(time.Minute).String() + " ago"
}

// writeScriptsJSON is the machine-readable half of the same selection.
func writeScriptsJSON(w io.Writer, scripts []automation.ScriptSummary) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if scripts == nil {
		scripts = []automation.ScriptSummary{} // an empty list, not null
	}
	return enc.Encode(map[string]interface{}{"scripts": scripts})
}

// windowSelector renders a script's window target the way it is written in YAML,
// because that is the string an agent will paste into a request body.
func windowSelector(t *automation.WindowTarget) string {
	if t == nil {
		return "-"
	}
	var parts []string
	if t.Class != "" {
		parts = append(parts, fmt.Sprintf("class=%q", t.Class))
	}
	if t.Title != "" {
		parts = append(parts, fmt.Sprintf("title=%q", t.Title))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " in ")
}
