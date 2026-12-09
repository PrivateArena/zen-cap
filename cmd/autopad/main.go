// autopad — the Gio editor for zen-cap automation YAML scripts.
//
// This is plan step 15's main.go, replacing the step-1 toolchain spike. The
// window loop is exactly the shape gioui.org v0.10.1 documents
// (app/doc.go:20-56): the window's Event loop runs in a goroutine, and
// app.Main() blocks on the main goroutine because some platforms demand the
// GUI on thread 0. There is no app.NewWindow / WindowOptions / Aspect in
// v0.10.1; w.Event() is a method, not a channel.
//
// --selftest NEVER opens a window (plan F34): it builds the model, lays out
// ONE frame on a synthetic gtx and exits — that is what makes it the
// command an agent may run on the operator's machine.
package main

import (
	"flag"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"gioui.org/app"
	"gioui.org/io/input"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"autodsl"

	"autopad/project"
	"autopad/ui"
)

var (
	dirFlag    = flag.String("dir", "", "automation directory to edit (default: detected, see project.DetectAutomationDir)")
	fileFlag   = flag.String("file", "", "script to open at startup (default: the config's last_script)")
	configFlag = flag.String("config", "", "config file (default: config.json beside the binary, then the cwd, then $XDG_CONFIG_HOME/autopad)")
	themeFlag  = flag.String("theme", "", "theme name, overriding the config (see --list-themes)")
	selftest   = flag.Bool("selftest", false, "build the model, lay out one frame headless, print 'selftest ok', exit — NEVER opens a window")
	versionFl  = flag.Bool("version", false, "print the version line and exit")
)

func main() {
	flag.Parse()

	if *versionFl {
		fmt.Println(versionLine())
		return
	}
	if *selftest {
		if err := runSelftest(); err != nil {
			fmt.Fprintf(os.Stderr, "selftest FAILED: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("selftest ok")
		return
	}

	// Startup order (plan §6/§7): config → theme → workspace → document.
	// Every failure from here on is a STATUS MESSAGE, never an os.Exit: the
	// operator must always get a window they can read the error in, and the
	// config's own notes (a clamped zoom, an unknown theme) are said out
	// loud the same way (the gio-design "say the fallback" rule).
	// The portable search (project/configpath.go): config.json beside the binary
	// wins, then the cwd, then $XDG_CONFIG_HOME/autopad. Whatever file is read is
	// the one a change is written back to, so the operator can move the folder and
	// keep the settings — and a config.json that belongs to zen-cap (the repo
	// root has one) is named and skipped, never overwritten.
	cfgPath, cfgWhere, cfgNotes := project.ResolveConfigPath(*configFlag)
	for _, n := range cfgNotes {
		fmt.Fprintf(os.Stderr, "autopad: %s\n", n)
	}
	cfg, notes, err := project.LoadConfig(cfgPath)
	if err != nil {
		// A corrupt config must not erase the operator's settings silently —
		// keep the file, run on defaults, SAY so.
		fmt.Fprintf(os.Stderr, "autopad: %v — starting on defaults\n", err)
		cfg = project.DefaultConfig()
		notes = append(notes, fmt.Sprintf("config not loaded: %v", err))
	}
	if *themeFlag != "" {
		if !knownTheme(*themeFlag) {
			notes = append(notes, fmt.Sprintf("unknown --theme %q (known: %s); using %q",
				*themeFlag, strings.Join(ui.PaletteNames(), ", "), cfg.Theme))
		} else {
			cfg.Theme = *themeFlag
		}
	}

	cwd, _ := os.Getwd()
	dir, dirErr := project.DetectAutomationDir(*dirFlag, cwd)
	var ws *project.Workspace
	if dirErr == nil {
		ws, dirErr = project.OpenWorkspace(dir)
	}

	u := ui.New(cfg, cfgPath, ws)
	// Where the settings live is the first thing the operator needs when they
	// wonder which file a Ctrl+= just rewrote. The problems pane shows a note
	// only while NO script is open, so the terminal gets it as well — pad.sh run
	// is a foreground command.
	fmt.Fprintf(os.Stderr, "autopad: settings %s (%s)\n", cfgPath, cfgWhere)
	u.Note("settings "+cfgPath+" ("+cfgWhere+")", autodsl.SeverityInfo)
	// Two kinds of note. The resolver's are explanations of a CHOICE (a folder it
	// skipped, a layer portable.dat removed) — info. LoadConfig's are values it
	// repaired or a file it refused — the operator should look at those.
	for _, n := range cfgNotes {
		u.Note(n, autodsl.SeverityInfo)
	}
	for _, n := range notes {
		u.Note(n, autodsl.SeverityWarning)
	}
	if ws == nil {
		u.Note("no automation directory: "+dirErr.Error(), autodsl.SeverityError)
	}

	file := *fileFlag
	if file == "" && cfg.LastScript != "" {
		file = cfg.LastScript
		if !filepath.IsAbs(file) && ws != nil {
			file = filepath.Join(ws.Dir, file)
		}
	}
	if file != "" {
		// Open failures land in the status bar (Open does that itself).
		u.Open(file)
	}
	if ws != nil && u.DocPath() != "" {
		cfg.LastScript = relTo(u.DocPath(), ws.Dir)
	}

	title := "autopad"
	if p := u.DocPath(); p != "" {
		title = "autopad — " + filepath.Base(p)
	}

	go func() {
		w := new(app.Window)
		w.Option(app.Title(title), app.Size(unit.Dp(1280), unit.Dp(800)))
		var ops op.Ops
		for {
			switch e := w.Event().(type) {
			case app.FrameEvent:
				gtx := app.NewContext(&ops, e)
				u.Update(gtx)
				u.Layout(gtx)
				e.Frame(gtx.Ops)
			case app.DestroyEvent:
				// Persist the last script on the way out (the config owns
				// it; the UI only reports the selection).
				if p := u.DocPath(); p != "" && ws != nil {
					cfg.LastScript = relTo(p, ws.Dir)
					if err := cfg.Save(cfgPath); err != nil {
						fmt.Fprintf(os.Stderr, "autopad: saving the config: %v\n", err)
					}
				}
				if e.Err != nil {
					fmt.Fprintf(os.Stderr, "autopad: window: %v\n", e.Err)
					os.Exit(1)
				}
				os.Exit(0) // reached, but never RETURNED to: app.Main() on Unix
				// ends in `select {}` (os_unix.go:41) and never comes back, so this
				// exit is what stops the process once the window goroutine has run
				// out of events. Delete it and the binary keeps running with no
				// window — for the wrong reason, but still.
			}
		}
	}()
	app.Main()
}

func relTo(path, dir string) string {
	if r, err := filepath.Rel(dir, path); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return path
}

func knownTheme(name string) bool {
	for _, n := range ui.PaletteNames() {
		if n == name {
			return true
		}
	}
	return false
}

// versionLine: gioui.org ships no Go files at the module root, so there is
// no gioui.Version constant to print — the versions come from the build
// info the binary was linked with, which cannot drift from go.mod.
func versionLine() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "autopad version unknown (no build info)"
	}
	ver := bi.Main.Version
	if ver == "" {
		ver = "(devel)"
	}
	line := "autopad " + ver
	var gio, sel string
	for _, d := range bi.Deps {
		switch d.Path {
		case "gioui.org":
			gio = d.Version
		case "github.com/gunir/gio-select":
			sel = d.Version
		}
	}
	if gio != "" {
		line += " (gioui.org " + gio
		if sel != "" {
			line += ", gio-select " + sel
		}
		line += ")"
	}
	return line
}

// runSelftest is --selftest: the model end to end, ONE frame laid out on a
// synthetic gtx (the same construction ui/gtx_test.go pins, duplicated here
// because a production binary cannot import a _test.go file), and a print.
// It never opens a window, never touches DISPLAY, and needs no display —
// plan F34's proof that the shell works headless.
func runSelftest() error {
	dir, err := os.MkdirTemp("", "autopad-selftest-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	const script = `name: selftest
steps:
  - action: log
    message: hello
`
	path := filepath.Join(dir, "selftest_script.yaml")
	if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
		return err
	}
	doc, err := project.OpenDocument(path, "")
	if err != nil {
		return fmt.Errorf("OpenDocument: %w", err)
	}
	if errs := doc.Diags().Errors(); len(errs) > 0 {
		return fmt.Errorf("%d error diagnostic(s), first: %s", len(errs), errs[0])
	}
	if rows := doc.Rows(); len(rows) != 1 {
		return fmt.Errorf("Rows = %d, want 1", len(rows))
	}
	cfg := project.DefaultConfig()
	ws, err := project.OpenWorkspace(dir)
	if err != nil {
		return err
	}
	u := ui.New(cfg, "", ws)
	u.SetDocument(doc)

	var r input.Router
	gtx := layout.Context{
		Ops:         new(op.Ops),
		Source:      r.Source(),
		Constraints: layout.Exact(image.Pt(1280, 800)),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
	}
	u.Update(gtx)
	d := u.Layout(gtx)
	if d.Size.X == 0 || d.Size.Y == 0 {
		return fmt.Errorf("the frame laid out %v", d.Size)
	}
	r.Frame(gtx.Ops) // the §11 contract: hit areas exist only after Frame
	return nil
}
