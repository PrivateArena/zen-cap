package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"zen-cap/pkg/automation"
)

// handleWindows lists the windows a run could address — the CLI form of
// `GET /automation/windows`, and the same function behind both (automation.ListWindows).
//
// It is not the same listing as `zen-cap screenshot -w list`, which drops untitled windows
// for the picker; this one is what an agent reads before choosing a target, so it reports
// the fields that decide whether a window can be captured or clicked at all.
func handleWindows(args []string) error {
	fs := flag.NewFlagSet("windows", flag.ContinueOnError)
	display := fs.String("display", "", "X display to ask (default: $DISPLAY)")
	class := fs.String("class", "", "keep windows whose class contains this")
	title := fs.String("title", "", "keep windows whose title contains this")
	jsonOut := fs.Bool("json", false, "machine-readable output, the API's fields verbatim")
	all := fs.Bool("all", false, "include unmapped (minimized) windows too")
	fs.Usage = func() {
		fmt.Println("Usage: zen-cap windows [-display :55] [-class scrcpy] [-title Pixel] [-json] [-all]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}

	xu, err := automation.Connect(*display)
	if err != nil {
		return err
	}
	defer xu.Conn().Close()

	var list []automation.WindowInfo
	if *all {
		list, err = automation.ListWindowsIncludingUnmapped(xu)
	} else {
		list, err = automation.ListWindows(xu)
	}
	if err != nil {
		return err
	}

	kept := filterWindows(list, *class, *title)
	return reportWindows(os.Stdout, kept, list, *class, *title, *jsonOut, *display)
}

// reportWindows renders the filtered listing (table or JSON) and reports whether
// anything matched. Split from handleWindows (which owns the X connection) so the
// "no matching window" contract is testable headless.
func reportWindows(out io.Writer, kept, list []automation.WindowInfo, class, title string, jsonOut bool, display string) error {
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		shown := display
		if shown == "" {
			shown = os.Getenv("DISPLAY")
		}
		if err := enc.Encode(map[string]interface{}{"display": shown, "count": len(kept), "windows": kept}); err != nil {
			return err
		}
	} else if len(kept) > 0 {
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		// MAPPED used to head a column printing map_state strings ("Unmapped",
		// "Viewable"…) — not a flag. The column is named after what it prints; the
		// boolean facts have their own headers (PIXELS, VISIBLE).
		fmt.Fprintln(w, "ID\tCLASS\tTITLE\tCLIENT\tFRAME\tDEPTH\tPIXELS\tVISIBLE\tMAP_STATE\tACTIVE")
		for _, win := range kept {
			fmt.Fprintf(w, "%s\t%s\t%s\t%dx%d+%d+%d\t%dx%d+%d+%d\t%d\t%v\t%v\t%s\t%v\n",
				win.IDHex, orDash(win.Class), orDash(win.Title),
				win.Geometry.W, win.Geometry.H, win.Geometry.X, win.Geometry.Y,
				win.FrameGeometry.W, win.FrameGeometry.H, win.FrameGeometry.X, win.FrameGeometry.Y,
				win.Depth, win.HasPixels, win.FullyVisible, win.MapState, win.Active)
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if len(kept) == 0 {
		// Non-zero exit (cli.go turns a returned error into exit 1): "no matching
		// window" is the answer the caller ran the filter to avoid, and printing it
		// with status 0 told scripts the listing succeeded. The JSON body above is
		// still emitted, so a JSON caller can parse the empty list and check $?.
		if class != "" || title != "" {
			return fmt.Errorf("no window matches the filter (-class=%q -title=%q); %d window(s) listed", class, title, len(list))
		}
		return fmt.Errorf("no windows to list")
	}
	return nil
}

// filterWindows applies the CLI's -class/-title flags. The two flags are a
// CONJUNCTION: a window must satisfy every filter that was given. That is
// deliberately not the selector rule — automation.MatchWindowTitleClass treats
// class OR title, because one request string naming both must match either — but
// on a command line two flags are two constraints, and an OR would keep windows
// the user just excluded. Within one flag the test is the same case-insensitive
// substring match the selector uses (the class filter checks WM_CLASS and the
// instance name, as the selector does).
func filterWindows(list []automation.WindowInfo, class, title string) []automation.WindowInfo {
	kept := []automation.WindowInfo{} // a JSON client should never see null for a list
	for _, w := range list {
		if class != "" && !has(w.Class, class) && !has(w.Instance, class) {
			continue
		}
		if title != "" && !has(w.Title, title) {
			continue
		}
		kept = append(kept, w)
	}
	return kept
}

// has is the case-insensitive substring test one filter flag applies, the same
// matching MatchWindowTitleClass does per field (see filterWindows for why the
// CLI combines the two flags with AND instead of OR).
func has(hay, needle string) bool {
	return strings.Contains(strings.ToLower(hay), strings.ToLower(needle))
}

// titleColumnRunes is the width of the TITLE column. Runes, not bytes: the window
// titles on this desktop are Vietnamese, and cutting at a byte offset can split a
// multi-byte rune and print half of one (the old `s[:22]` byte slice did exactly that).
const titleColumnRunes = 22

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	if r := []rune(s); len(r) > titleColumnRunes {
		return string(r[:titleColumnRunes])
	}
	return s
}
