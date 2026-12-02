package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/config"
)

// handleAutomationList prints the stored automations and whether each would run.
//
// `GET /automation/scripts` prints the same data from the same function
// (automation.ListStoredScripts); this is the human half. Both are read-only, so either
// is safe to call while a bot is clicking.
func handleAutomationList(args []string) error {
	fs := flag.NewFlagSet("automation-list", flag.ContinueOnError)
	all := fs.Bool("all", false, "include the invalid ones (shown with their error)")
	jsonOut := fs.Bool("json", false, "machine-readable output")
	fs.Usage = func() {
		fmt.Println("Usage: zen-cap automation-list [-all] [-json]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, _, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	scripts, err := listAutomationScripts(cfg.AutomationDir)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printScriptsJSON(scripts)
	}

	if len(scripts) == 0 {
		fmt.Printf("no automation scripts in %s\n", cfg.AutomationDir)
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SCRIPT\tSTEPS\tWINDOW\tVALID\tFILE")
	for _, s := range scripts {
		if !s.Valid && !*all {
			continue
		}
		status := "yes"
		if !s.Valid {
			status = s.Error
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s (%s)\n", s.Name, s.Steps, windowSelector(s.Window),
			status, s.File, time.Since(s.ModTime).Truncate(time.Minute).String()+" ago")
	}
	return w.Flush()
}

// listAutomationScripts is the single reader of the listing, shared with the HTTP
// handler so the two cannot disagree about what exists.
func listAutomationScripts(dir string) ([]automation.ScriptSummary, error) {
	return automation.ListStoredScripts(dir)
}

func printScriptsJSON(scripts []automation.ScriptSummary) error {
	enc := json.NewEncoder(os.Stdout)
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
