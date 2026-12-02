package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/config"
)

// handleAutomationRun runs one YAML script from the terminal, with no picker GUI
// and no hotkey: this is the entry point a shell wrapper (or a systemd unit) uses
// to drive a long-running bot, and the counterpart of the HTTP /automation/exec
// endpoint for scripts that live in automations/.
//
//	zen-cap automation-run Auto_Save_Shopee
//	zen-cap automation-run Auto_Save_Shopee --display :55 --loop
//	zen-cap automation-run ./automations/Image_Clicker_Example.yaml
//
// Ctrl+C (or SIGTERM) aborts the running step and exits 130; a second signal exits
// immediately. With --loop the script is restarted when it finishes or fails, so a
// scrcpy window that disappears mid-shift brings the bot back rather than ending it.
func handleAutomationRun(args []string) error {
	fs := flag.NewFlagSet("automation-run", flag.ContinueOnError)
	var (
		display = fs.String("display", "", "X display to drive (default: $DISPLAY)")
		title   = fs.String("title", "", "override the script's window title selector")
		class   = fs.String("class", "", "override the script's window class selector")
		loop    = fs.Bool("loop", false, "restart the script when it ends, until interrupted")
		quiet   = fs.Bool("quiet", false, "print only the run outcome, not the step trace")
		between = fs.Duration("between", 5*time.Second, "with --loop: pause before restarting")
	)
	fs.Usage = func() {
		fmt.Println("Usage: zen-cap automation-run <script name|path.yaml> [flags]")
		fs.PrintDefaults()
	}
	// Accept the script name on either side of the flags: `automation-run Name
	// --display :55` is what people type, but Go's flag package stops parsing at
	// the first positional argument.
	positional, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positional, rest = args[0], args[1:]
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	which := positional
	if fs.NArg() > 0 {
		if which != "" {
			return fmt.Errorf("script named twice: %q and %q", which, fs.Arg(0))
		}
		which = fs.Arg(0)
	}
	if which == "" || fs.NArg() > 1 {
		fs.Usage()
		return fmt.Errorf("expected exactly one script name or path")
	}

	cfg, _, err := config.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	script, scriptDir, err := loadScript(which, cfg.AutomationDir)
	if err != nil {
		return err
	}

	// Command line beats YAML: the same script must be runnable against a
	// different display or device without editing the file.
	if *display != "" || *title != "" || *class != "" {
		if *display != "" {
			if script.Target == nil {
				script.Target = &automation.TargetConfig{Type: "x11"}
			}
			script.Target.Display = *display
		}
		if *title != "" || *class != "" {
			if script.Window == nil {
				script.Window = &automation.WindowTarget{}
			}
			if *title != "" {
				script.Window.Title = *title
			}
			if *class != "" {
				script.Window.Class = *class
			}
		}
	}

	if err := automation.ValidateScript(script); err != nil {
		return fmt.Errorf("script %q is invalid: %w", script.Name, err)
	}

	abort := make(chan struct{})
	// One signal starts a clean abort (the current step finishes its input
	// sequence, buttons are released); a second one is a hard exit.
	sigCount := 0
	sigChan := make(chan os.Signal, 2)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for range sigChan {
			sigCount++
			if sigCount > 1 {
				fmt.Println("\n[automation-run] second signal: leaving now")
				os.Exit(130)
			}
			fmt.Println("\n[automation-run] aborting after the current step...")
			close(abort)
		}
	}()

	logf := func(format string, a ...interface{}) { fmt.Printf(format+"\n", a...) }
	if *quiet {
		logf = func(string, ...interface{}) {}
	}

	for {
		start := time.Now()
		err := automation.RunScript(script, cfg, scriptDir, abort, logf)
		select {
		case <-abort:
			fmt.Printf("[automation-run] %q aborted after %s\n", script.Name, time.Since(start).Round(time.Second))
			return nil
		default:
		}
		if err != nil {
			fmt.Printf("[automation-run] %q failed after %s: %v\n", script.Name, time.Since(start).Round(time.Second), err)
		} else {
			fmt.Printf("[automation-run] %q finished in %s\n", script.Name, time.Since(start).Round(time.Second))
		}
		if !*loop {
			return err
		}
		fmt.Printf("[automation-run] restarting in %s (Ctrl+C to stop)\n", *between)
		select {
		case <-abort:
			return nil
		case <-time.After(*between):
		}
	}
}

// loadScript resolves "name" against the configured automations directory, or a
// path to a YAML file anywhere. scriptDir is what relative template paths such as
// `templates/save.png` are resolved against, so it is the file's own directory for
// a path argument and the automation dir for a name.
func loadScript(which, autoDir string) (automation.Script, string, error) {
	if ext := strings.ToLower(filepath.Ext(which)); ext == ".yaml" || ext == ".yml" {
		path, err := filepath.Abs(which)
		if err != nil {
			return automation.Script{}, "", err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return automation.Script{}, "", fmt.Errorf("read script: %w", err)
		}
		var s automation.Script
		if err := yaml.Unmarshal(data, &s); err != nil {
			return automation.Script{}, "", fmt.Errorf("parse %s: %w", path, err)
		}
		if len(s.Steps) == 0 {
			return s, "", fmt.Errorf("%s has no steps", path)
		}
		if s.Name == "" {
			s.Name = filepath.Base(path)
		}
		return s, filepath.Dir(path), nil
	}

	mgr, err := automation.NewManager(autoDir)
	if err != nil {
		return automation.Script{}, "", fmt.Errorf("open %s: %w", autoDir, err)
	}
	var match *automation.Script
	var names []string
	for _, s := range mgr.GetAll() {
		names = append(names, s.Name)
		if strings.EqualFold(s.Name, which) {
			m := s
			match = &m
		}
	}
	if match == nil {
		// The YAML `name:` and the file name are both fair ways to address a
		// script ("Auto Save Shopee" vs Auto_Save_Shopee.yaml), and a bot wrapper
		// should not break when someone edits the title line.
		for _, cand := range []string{which + ".yaml", which + ".yml"} {
			path := filepath.Join(autoDir, cand)
			if _, err := os.Stat(path); err == nil {
				return loadScript(path, autoDir)
			}
		}
		return automation.Script{}, "", fmt.Errorf("no automation named %q in %s (available: %s)",
			which, autoDir, strings.Join(names, ", "))
	}
	return *match, autoDir, nil
}
