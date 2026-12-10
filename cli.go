package main

import (
	"fmt"
	"log"
	"os"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/capture"
	"zen-cap/pkg/config"
	"zen-cap/pkg/snippet"
	//"zen-cap/pkg/tui"
)

func runCLI() {
	capture.OnSavePNG = func(path string) {
		checkAndTriggerCollaborate(path)
	}

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	subcommand := os.Args[1]
	if subcommand == "clipboard-daemon" {
		if len(os.Args) >= 4 {
			capture.RunClipboardServer(os.Args[2], os.Args[3])
		}
		os.Exit(0)
	}

	switch subcommand {
	case "screenshot":
		if err := handleScreenshot(); err != nil {
			log.Fatalf("Screenshot failed: %v", err)
		}
	case "record":
		if err := handleRecord(); err != nil {
			log.Fatalf("Recording failed: %v", err)
		}
	case "service":
		if err := handleService(); err != nil {
			log.Fatalf("Service error: %v", err)
		}
	// case "manage":
	// 	cfg, _, err := config.LoadConfig()
	// 	if err != nil {
	// 		cfg = config.DefaultConfig()
	// 	}
	// 	snipMgr, err := snippet.NewManager(cfg.SnippetFile)
	// 	if err != nil {
	// 		log.Fatalf("Failed to initialize Snippet Manager: %v", err)
	// 	}
	// 	if err := tui.RunManager(cfg, snipMgr); err != nil {
	// 		log.Fatalf("TUI Manager failed: %v", err)
	// 	}
	case "snippet-picker":
		cfg, _, err := config.LoadConfig()
		if err != nil {
			cfg = config.DefaultConfig()
		}
		snipMgr, err := snippet.NewManager(cfg.SnippetFile)
		if err != nil {
			log.Fatalf("Failed to initialize Snippet Manager: %v", err)
		}
		if err := snippet.ShowPicker(snipMgr, cfg); err != nil {
			log.Fatalf("Snippet Picker failed: %v", err)
		}
	case "automation-picker":
		cfg, _, err := config.LoadConfig()
		if err != nil {
			cfg = config.DefaultConfig()
		}
		autoMgr, err := automation.NewManager(cfg.AutomationDir)
		if err != nil {
			log.Fatalf("Failed to initialize Automation Manager: %v", err)
		}
		if err := automation.ShowPicker(autoMgr, cfg); err != nil {
			log.Fatalf("Automation Picker failed: %v", err)
		}
	case "windows":
		// Read-only: the same listing GET /automation/windows gives.
		if err := handleWindows(os.Args[2:]); err != nil {
			log.Fatalf("Window listing failed: %v", err)
		}
	case "automation-list":
		// Read-only listing: what exists, and would it run. Same source as
		// GET /automation/scripts.
		if err := handleAutomationList(os.Args[2:]); err != nil {
			log.Fatalf("Automation list failed: %v", err)
		}
	case "automation-run":
		// Headless: the entry point a shell wrapper uses for a long-running bot.
		if err := handleAutomationRun(os.Args[2:]); err != nil {
			log.Fatalf("Automation run failed: %v", err)
		}
	case "template-check":
		// Read-only diagnosis of a template against one live frame: no input, no
		// pipeline. Exit non-zero when the crop was not found, so a wrapper can ask.
		if err := handleTemplateCheck(os.Args[2:]); err != nil {
			log.Fatalf("Template check failed: %v", err)
		}
	default:
		fmt.Printf("Unknown subcommand: %s\n", subcommand)
		printUsage()
		os.Exit(1)
	}
	os.Exit(0)
}

func printUsage() {
	fmt.Println("Usage: zen-cap <subcommand> [flags]")
	fmt.Println("\nSubcommands:")
	fmt.Println("  screenshot        Capture a screen, region, or window to PNG")
	fmt.Println("  record            Record video of a screen, region, or window to H.264 MP4")
	fmt.Println("  service           Run in background listening for global hotkeys:")
	fmt.Println("                      Ctrl+Shift+S -> Capture Fullscreen Screenshot")
	fmt.Println("                      Ctrl+Shift+R -> Toggle Recording")
	fmt.Println("                      Alt+`        -> Open Snippet Picker GUI")
	fmt.Println("                      Alt+a        -> Open Automation Picker GUI")
	fmt.Println("  manage            Launch the Snippet Manager TUI")
	fmt.Println("  snippet-picker    Open the native X11 Snippet Picker GUI")
	fmt.Println("  automation-picker Open the native X11 Automation Picker GUI")
	fmt.Println("  automation-run    Run one automation script headless: <name|path.yaml> [--display :55] [--loop] [--quiet]")
	fmt.Println("  automation-list   List stored scripts and say whether each would run [-all] [-json]")
	fmt.Println("  template-check    Measure a template image against one live frame (no input, no pipeline)")
	fmt.Println("  windows           List windows a run could address (same data as GET /automation/windows)")
}
