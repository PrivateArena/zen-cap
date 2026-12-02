package main

import (
	"encoding/json"
	"flag"
	"fmt"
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

	kept := []automation.WindowInfo{} // a JSON client should never see null for a list
	for _, w := range list {
		if *class != "" && !has(w.Class, *class) && !has(w.Instance, *class) {
			continue
		}
		if *title != "" && !has(w.Title, *title) {
			continue
		}
		kept = append(kept, w)
	}

	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		shown := *display
		if shown == "" {
			shown = os.Getenv("DISPLAY")
		}
		return enc.Encode(map[string]interface{}{"display": shown, "count": len(kept), "windows": kept})
	}
	if len(kept) == 0 {
		fmt.Println("no matching window")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tCLASS\tTITLE\tCLIENT\tFRAME\tDEPTH\tPIXELS\tVISIBLE\tMAPPED\tACTIVE")
	for _, win := range kept {
		fmt.Fprintf(w, "%s\t%s\t%s\t%dx%d+%d+%d\t%dx%d+%d+%d\t%d\t%v\t%v\t%s\t%v\n",
			win.IDHex, orDash(win.Class), orDash(win.Title),
			win.Geometry.W, win.Geometry.H, win.Geometry.X, win.Geometry.Y,
			win.FrameGeometry.W, win.FrameGeometry.H, win.FrameGeometry.X, win.FrameGeometry.Y,
			win.Depth, win.HasPixels, win.FullyVisible, win.MapState, win.Active)
	}
	return w.Flush()
}

// has is a case-insensitive substring test, the same matching a window selector uses.
func has(hay, needle string) bool {
	return strings.Contains(strings.ToLower(hay), strings.ToLower(needle))
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	if len(s) > 22 {
		return s[:22]
	}
	return s
}
