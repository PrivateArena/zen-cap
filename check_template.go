package main

import (
	"flag"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/capture"
	"zen-cap/pkg/config"
)

// template-check: measure a template against one real frame.
//
// The bot's log answers "did it match" with a single number, which is why the usual
// response to a miss is to lower the threshold until something clicks. This answers the
// earlier question instead: at which size does this crop score what, where would it have
// clicked, and is the crop even present in this frame. It grabs one frame, injects
// nothing, takes no focus, runs no pipeline, and calls the engine's own matcher, so the
// numbers are the numbers a run would have produced.
//
//	zen-cap template-check automations/templates/save.png --display :55 --class scrcpy
//	zen-cap template-check shot.png -d :55 -window 0x200032 -region TR -similarity 0.85
//	zen-cap template-check -cut 330,100,110,42 -o automations/templates/plate.png -d :55 -class scrcpy
//
// The last form is the "capture that just works": it cuts the LIVE frame at the size the
// bot will capture at, then checks that crop against the frame it came from and prints
// the YAML to paste.

// templateCheckOut is the print seam, so a test can read the verdict.
var templateCheckOut io.Writer = os.Stdout

const templateCheckUsage = `usage: zen-cap template-check [template.png] [flags]

Measures one template against one captured frame. Pixels only: no clicks, no keys, no
focus change, no pipeline (no clipboard, no upload, no notification).

  template.png            the crop to check; omit it when -cut names the crop to make
  -display :55            X display to read (default $DISPLAY)
  -class scrcpy           address the window by WM_CLASS (a script's window: selector)
  -title "Pixel 3a"       ...or by title substring
  -window 0x200032        ...or by id. None of the three: the whole screen.
  -region TR              search only this part; same grammar as a step's region:
  -similarity 0.9         the threshold the step would use
  -scale-ref 682          also measure the factor this scale_ref implies
  -sweep=false            measure only 1:1 and the declared factor, no size search
  -cut X,Y,W,H            cut this rectangle out of the live frame and check THAT
  -o out.png              where -cut writes (required with -cut)
`

func handleTemplateCheck(args []string) error {
	fs := flag.NewFlagSet("template-check", flag.ContinueOnError)
	fs.SetOutput(templateCheckOut)
	fs.Usage = func() { fmt.Fprint(templateCheckOut, templateCheckUsage) }
	display := fs.String("display", os.Getenv("DISPLAY"), "X display to read")
	class := fs.String("class", "", "window class selector")
	title := fs.String("title", "", "window title selector")
	winFlag := fs.String("window", "", "window id, 0x... or decimal")
	region := fs.String("region", "", "search region: TR, full, or x,y,w,h")
	similarity := fs.Float64("similarity", 0.9, "threshold the step would use")
	scaleRef := fs.Int("scale-ref", 0, "frame width the template claims to come from")
	sweep := fs.Bool("sweep", true, "search the auto-scale band after the exact sizes")
	cut := fs.String("cut", "", "X,Y,W,H: cut a template out of the live frame and check it")
	out := fs.String("o", "", "where -cut writes")

	// Positional-first, like automation-run: `template-check shot.png -d :55`.
	tmpl := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		tmpl, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if tmpl == "" && *cut == "" {
		fs.Usage()
		return fmt.Errorf("name a template to check, or -cut X,Y,W,H to make one from the live frame")
	}
	if tmpl != "" && *cut != "" {
		fs.Usage()
		return fmt.Errorf("-cut makes the template being checked: give a path or -cut, not both")
	}

	cfg, _, err := config.LoadConfig()
	if err != nil {
		cfg = config.DefaultConfig()
	}

	frame, note, err := grabCheckFrame(*display, *class, *title, *winFlag, cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(templateCheckOut, "target: %s\n", note)

	needle := tmpl
	if *cut != "" {
		p, err := cutTemplate(frame, *cut, *out, cfg)
		if err != nil {
			return err
		}
		needle = p
		fmt.Fprintf(templateCheckOut, "cut:    %s — taken from this frame, so its scale_ref is %d\n",
			p, frame.Bounds().Dx())
	}

	tmplImg, err := automation.LoadTemplate(needle, "")
	if err != nil {
		return err
	}
	rep, err := automation.CheckTemplate(frame, tmplImg, *similarity, *region, *scaleRef, *sweep)
	if err != nil {
		return err
	}
	fmt.Fprintf(templateCheckOut, "\n%s", rep.String())
	printTemplateYAML(needle, rep)

	if !rep.Found {
		// A miss is an answer, not a crash — but a wrapper that checks before it launches
		// a bot wants the exit code to say so.
		return fmt.Errorf("template %q not matched in this frame at threshold %.2f (best %.4f)",
			needle, *similarity, rep.Best.Score)
	}
	return nil
}

// grabCheckFrame opens the named target, grabs one frame, and says what it addressed.
// A by-class/by-title selector is resolved by OpenTarget with the same largest-area rule
// a YAML window: selector uses, and AllowUnresolved stays false: checking the whole
// desktop when the mirror window is gone would produce a confident wrong answer.
func grabCheckFrame(display, class, title, winFlag string, cfg *config.Config) (image.Image, string, error) {
	var winID uint32
	if winFlag != "" {
		id, err := parseWindowID(winFlag)
		if err != nil {
			return nil, "", err
		}
		winID = id
	}
	spec := automation.TargetSpec{
		Display:         display,
		Backend:         "x11",
		WindowID:        winID,
		Config:          cfg,
		AllowUnresolved: false,
	}
	if winID == 0 && (class != "" || title != "") {
		spec.Window = &automation.WindowTarget{Class: class, Title: title}
	}
	tgt, resolved, err := automation.OpenTarget(spec)
	if err != nil {
		return nil, "", err
	}
	defer tgt.Close()

	img, err := tgt.Screenshot()
	if err != nil {
		return nil, "", fmt.Errorf("capture failed: %w", err)
	}
	note := fmt.Sprintf("whole screen %s, %dx%d", display, img.Bounds().Dx(), img.Bounds().Dy())
	if resolved != 0 {
		note = fmt.Sprintf("window 0x%x", resolved)
		if info, err := automation.DescribeWindowFromTarget(tgt, resolved); err == nil {
			note = fmt.Sprintf("window 0x%x %q class %q client %dx%d at %d,%d",
				resolved, info.Title, info.Class,
				info.Geometry.W, info.Geometry.H, info.Geometry.X, info.Geometry.Y)
		}
	}
	return img, note, nil
}

// cutTemplate writes one rectangle of a live frame as a template file. This is the
// capture half of the loop, and it is deterministic in a way an interactive drag is not:
// the crop is by construction at the size the bot will capture, which is the fact
// scale_ref exists to record.
func cutTemplate(frame image.Image, geom, out string, cfg *config.Config) (string, error) {
	var x, y, w, h int
	if _, err := fmt.Sscanf(geom, "%d,%d,%d,%d", &x, &y, &w, &h); err != nil || w <= 0 || h <= 0 {
		return "", fmt.Errorf("invalid -cut %q: want X,Y,W,H with positive W and H", geom)
	}
	if out == "" {
		return "", fmt.Errorf("-cut needs -o <path>: a template is a script asset, so say where it lives")
	}
	// CropImage clamps to the frame and reports where the crop actually landed, so a
	// rectangle hanging off an edge becomes a smaller (still usable) crop rather than a
	// black border the matcher would have to forgive.
	crop, _, _ := automation.CropImage(frame, x, y, w, h)
	path, err := automation.ResolveOutputPath(out, cfg.OutputDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("cannot create %s: %w", filepath.Dir(path), err)
	}
	if err := capture.SavePNG(crop, path); err != nil {
		return "", fmt.Errorf("cannot write %s: %w", path, err)
	}
	return path, nil
}

// printTemplateYAML is the point of the whole command: the lines to paste, with the size
// the measurement actually found.
func printTemplateYAML(path string, rep automation.TemplateCheckReport) {
	fmt.Fprintf(templateCheckOut, "paste into the script:\n  - action: if_found\n    type: image\n    target: %s\n", filepath.Clean(path))
	switch {
	case !rep.Found:
		// A size the crop was never at, or a crop of a thing that is not on screen: no
		// number in the YAML fixes that, so say so instead of suggesting one.
		fmt.Fprintf(templateCheckOut, "    # not found in this frame, so nothing below is a fix:\n")
		fmt.Fprintf(templateCheckOut, "    # re-cut the crop (or close whatever covers it), then re-run this command\n")
		fmt.Fprintf(templateCheckOut, "    auto_scale: true # tolerates a window resize once the crop is right\n")
	case rep.PinScaleRef > 0:
		fmt.Fprintf(templateCheckOut, "    scale_ref: %d # the size this frame showed it at\n", rep.PinScaleRef)
	default:
		fmt.Fprintf(templateCheckOut, "    # 1:1 matched: no scale_ref needed while the window keeps this size\n")
	}
	fmt.Fprintf(templateCheckOut, "    similarity: %.2f\n", rep.Threshold)
	if rep.Region != "" {
		fmt.Fprintf(templateCheckOut, "    region: %s\n", rep.Region)
	}
}
