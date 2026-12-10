package automation

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jezek/xgbutil"

	"zen-cap/pkg/config"
)

// RunScript starts the sequential execution of a Script.
//
// It is a thin adapter over RunSteps — the HTTP API and the YAML/picker path
// share one implementation, so per-step results, abort handling and the panic
// release cannot drift between them. The signature is load-bearing: the picker
// (picker.go) and `zen-cap run` call it directly.
func RunScript(script Script, cfg *config.Config, scriptDir string, abortChan chan struct{}, logger func(string, ...interface{})) error {
	token := NewRunToken("script:" + script.Name)
	if abortChan != nil {
		// Bridge the historical channel form to the token, so the picker's abort
		// hotkey can still cut a running script short. finished retires the bridge
		// when the run ends: callers create abortChan and never close it, so
		// without it the goroutine would park for the life of the process.
		finished := make(chan struct{})
		defer close(finished)
		go func() {
			select {
			case <-abortChan:
				token.Cancel()
			case <-finished:
			}
		}()
	}

	logger("[Automation] Starting script: %q", script.Name)
	res, runErr := RunSteps(RunOptions{
		Script:      script,
		Config:      cfg,
		ScriptDir:   scriptDir,
		StopOnError: true, // a failing step has always aborted a YAML script
		// The CLI/YAML policy: a script about to restore or activate its
		// minimized window must be able to name it, and the operator sees the
		// "(minimized)" target line. The HTTP transports set MappedOnly instead
		// (api_automation.go perform, repeat.go via RepeatOptions).
		WindowPolicy: AllowMinimized,
		OnLog:        logger,
		Token:        token,
	})
	if runErr != nil {
		return fmt.Errorf("script execution failed: %w", runErr)
	}
	if res != nil && res.Stopped {
		// `action: stop` ended the run on purpose (RunSteps logged why): reported
		// as success, exactly what this function did before the extraction.
		return nil
	}

	logger("[Automation] Script %q finished successfully!", script.Name)
	return nil
}

type GotoError struct {
	Target string
}

func (e GotoError) Error() string {
	return "goto: " + e.Target
}

type StopError struct {
	Message string
}

func (e StopError) Error() string {
	if e.Message != "" {
		return "stopped: " + e.Message
	}
	return "stopped"
}

func executeStepList(steps []Step, ctx *ExecContext) error {
	for i := 0; i < len(steps); {
		select {
		case <-ctx.AbortChan:
			return ErrAborted
		default:
		}

		step := steps[i]
		ctx.logf("[Automation] Step %d/%d: %s", i+1, len(steps), step.Action)
		start := time.Now()
		ctx.beginResult()
		err := executeStepWithControl(step, ctx)

		if gotoErr, ok := err.(GotoError); ok {
			// A jump inside the current block is control flow, not a failure; it
			// is recorded as a completed step so the trace shows the visit.
			ctx.recordResult(step.Action, start, nil)
			// Search for target label in the current block first (local jump)
			targetIdx := -1
			for idx, s := range steps {
				if s.Label == gotoErr.Target {
					targetIdx = idx
					break
				}
			}
			if targetIdx != -1 {
				i = targetIdx
				continue
			}
			// Otherwise propagate GotoError upwards
			return gotoErr
		}
		if _, isStop := err.(StopError); isStop {
			// `stop` did exactly what it was asked: recorded as a success, and it
			// ends the run (RunSteps turns that into OK + Stopped).
			ctx.recordResult(step.Action, start, nil)
			return err
		}
		ctx.recordResult(step.Action, start, err)
		if err != nil {
			// Cancellation is never "an error to continue past": every later step
			// would fail instantly and spin against the X server.
			if isAbortErr(err) {
				return err
			}
			// Neither is a busy pointer, even for a caller that continues past
			// failures: the display belongs to another automation right now, so
			// every remaining leaf action would wait (and fail) the same way.
			// Ending the round here is what lets the looping caller retry later.
			if pointerBusyErr(err) {
				return err
			}
			if ctx.stopOnError {
				return err
			}
			ctx.logf("[Automation] Step %d (%s) failed, continuing: %v", i+1, step.Action, err)
		}
		i++
	}
	return nil
}

// ResolveWindow turns a YAML `window:` selector into a window id.
//
// It is FindWindow's sibling: one resolver (resolveWindowSel), one difference —
// the AllowMinimized policy. A YAML script that is about to restore or activate
// its (currently minimized) window has to be able to name it first, and a
// human watching the terminal sees the "(minimized)" marker in the target log
// and can correct a wrong binding; the HTTP paths answer with FindWindow's
// MappedOnly instead, so an agent never clicks stale geometry it cannot see.
//
// The shared rule it leans on: selection goes through the same filtered,
// largest-match listing as an HTTP selector (pkg/display removed the InputOnly
// helper windows and zero-size windows from both passes; see FindWindow and
// selectWindow). The old implementation walked the raw window list and took the
// first substring match, which on a display without a window manager means "the
// first root child in stacking order" — where SDL parks its 1x1 WM_CLASS=scrcpy
// event window before the real 500x1030 one.
//
// It is a package-level var so tests can stub resolution; no production caller
// should reassign it.
var ResolveWindow = func(xu *xgbutil.XUtil, target *WindowTarget) (uint32, error) {
	if target == nil {
		return 0, nil
	}
	if target.Title == "" && target.Class == "" {
		return 0, fmt.Errorf("no window matching: the selector has neither title nor class")
	}
	info, _, err := resolveWindowSel(xu, target, 0, AllowMinimized)
	if err != nil {
		return 0, err
	}
	return info.ID, nil
}

func executeStepWithControl(step Step, ctx *ExecContext) error {
	// 0. Editor toggle (§5-D4): `enabled: false` skips the step WITHOUT
	// interpolating it — an absent key means enabled (Step.IsEnabled). This is
	// deliberately identical to the `when` path below in every respect,
	// including the one that looks like a bug: a nil return makes the caller
	// record the step as a SUCCESS in the trace (§10 F14 documents that
	// limitation; changing it is a separate, pre-existing decision).
	if !step.IsEnabled() {
		ctx.logf("[Automation] Skipping step %s (enabled: false)", step.Action)
		return nil
	}

	// 1. Interpolate string fields in a copy of the step
	interpolatedStep := InterpolateStep(step, ctx.Variables)

	// 2. Check conditional expression "when"
	if interpolatedStep.When != "" {
		condMet, err := evaluateCondition(interpolatedStep.When, ctx.Variables)
		if err != nil {
			return err
		}
		if !condMet {
			ctx.logf("[Automation] Skipping step %s (condition %s not met)", interpolatedStep.Action, interpolatedStep.When)
			return nil
		}
	}

	switch strings.ToLower(interpolatedStep.Action) {
	case "loop":
		count := interpolatedStep.Count
		if interpolatedStep.Forever {
			// An unbounded loop is what a bot is, not what a helper is: the trace is
			// throttled so an overnight run does not fill a terminal with 30k lines.
			ctx.logf("[Automation] Loop: forever (Ctrl+C or the abort channel stops it)")
			for i := 1; ; i++ {
				select {
				case <-ctx.AbortChan:
					return ErrAborted
				default:
				}
				if i == 1 || i%20 == 0 {
					ctx.logf("[Automation] Loop iteration %d", i)
				}
				if err := runNested(interpolatedStep.Steps, ctx); err != nil {
					return err
				}
			}
		}
		if count <= 0 {
			count = 1
		}
		ctx.logf("[Automation] Loop: entering count=%d", count)
		for i := 0; i < count; i++ {
			select {
			case <-ctx.AbortChan:
				return ErrAborted
			default:
			}
			ctx.logf("[Automation] Loop iteration %d/%d", i+1, count)
			if err := runNested(interpolatedStep.Steps, ctx); err != nil {
				return err
			}
		}
		return nil
	case "if_found":
		found := false
		findType := interpolatedStep.Find
		if findType == "" {
			findType = interpolatedStep.Type
		}
		findType = strings.ToLower(findType)

		targetVal := interpolatedStep.Image
		if targetVal == "" {
			targetVal = interpolatedStep.Target
		}
		if targetVal == "" {
			targetVal = interpolatedStep.Text
		}

		var needle image.Image
		if findType == "image" {
			if targetVal == "" {
				return fmt.Errorf("missing template image path in if_found step")
			}
			var err error
			if needle, err = decodeTemplate(targetVal, ctx.ScriptDir); err != nil {
				return err
			}
		}

		var waitTimeout time.Duration
		if interpolatedStep.WaitTimeout != "" {
			if d, err := time.ParseDuration(interpolatedStep.WaitTimeout); err == nil {
				waitTimeout = d
			}
		}

		// One probe per poll attempt, chosen by find type. An unknown find type
		// is a script error and must surface before anything is captured, just
		// as the hand-rolled loop this replaces did.
		var probe func(haystack image.Image, offX, offY int) (bool, error)
		// Best near-miss, so a "not met" branch can say how close it got instead of
		// leaving the author to guess between a wrong threshold and a wrong template.
		var bestMiss MatchDetail
		var bestMissScore = -1.0
		var imageThreshold = interpolatedStep.MatchThreshold(defaultImageConfidence)
		switch findType {
		case "image":
			confidence := imageThreshold
			probe = func(haystack image.Image, offX, offY int) (bool, error) {
				d, err := matchTemplate(ctx, interpolatedStep, haystack, needle, confidence)
				if d.Score > bestMissScore {
					bestMissScore = d.Score
					bestMiss = d
					bestMiss.X += offX
					bestMiss.Y += offY
				}
				if err != nil {
					if isPermanentMatch(err) {
						return false, err
					}
					return false, nil
				}
				// Same trace as find_image: without the position and the score there
				// is nothing to debug when a branch takes the wrong way.
				ctx.logf("[Automation] Match found at (%d, %d) score %.4f (colour %.4f, correlation %.4f%s)",
					d.X+offX, d.Y+offY, d.Score, d.ColourScore, d.Correlation, scaleNote(d.Scale))
				ctx.setFound(d.X+offX, d.Y+offY)
				ctx.setData(map[string]interface{}{
					"x": d.X + offX, "y": d.Y + offY,
					"confidence": d.Score, "correlation": d.Correlation, "scale": d.Scale,
				})
				return true, nil
			}
		case "text", "ocr":
			if targetVal == "" {
				return fmt.Errorf("missing target text in if_found step")
			}
			ocrAddr := "http://localhost:8765"
			ocrLang := "ch"
			if ctx.Config != nil {
				ocrAddr = ctx.Config.OCRAddress
				ocrLang = ctx.Config.OCRLanguage
			}
			if interpolatedStep.Language != "" {
				ocrLang = interpolatedStep.Language
			}
			ocrModel := interpolatedStep.Model
			probe = func(haystack image.Image, offX, offY int) (bool, error) {
				fx, fy, bounds, _, err := FindTextWithBounds(haystack, ocrAddr, ocrLang, ocrModel, targetVal)
				if err != nil {
					return false, nil
				}
				ctx.setFound(fx+offX, fy+offY)

				if interpolatedStep.Output != "" {
					minX, minY := bounds.Min.X, bounds.Min.Y
					maxX, maxY := bounds.Max.X, bounds.Max.Y
					rw := maxX - minX
					rh := maxY - minY

					textboxImg, _, _ := CropImage(haystack, minX, minY, rw, rh)

					outputPath := interpolatedStep.Output
					if !filepath.IsAbs(outputPath) && ctx.ScriptDir != "" {
						outputPath = filepath.Join(ctx.ScriptDir, outputPath)
					}
					// Best-effort, as before: a failed debug dump must not fail the branch.
					if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err == nil {
						if outF, err := os.Create(outputPath); err == nil {
							if err := png.Encode(outF, textboxImg); err == nil {
								ctx.logf("[Automation] if_found cropped textbox image saved to %s", outputPath)
							}
							outF.Close()
						}
					}
				}
				return true, nil
			}
		default:
			return fmt.Errorf("unknown find target in if_found step: %q", findType)
		}

		// if_found never errors out on a miss — taking the else branch *is* the
		// result. It does error when it never got to look: "the button is not on
		// screen" and "the screen cannot be read" have opposite meanings for a bot,
		// and reporting the second as the first turns a broken window selector into a
		// forever loop that asks a question it cannot answer twice a second.
		// The poller still supplies the cadence, the abort check and a deadline that
		// capture failures cannot outrun.
		poller := newScreenPoller(ctx, waitTimeout, statePollInterval)
		var res outcome
		for {
			var err error
			res, err = poller.step(interpolatedStep.Region, probe)
			if err != nil {
				return err
			}
			if res != outMissed {
				found = res == outDone
				break
			}
		}
		// A run is not allowed to be told "absent" when nobody looked: keep the
		// documented contract (a condition never breaks a run, the else branch is
		// the answer) but say "blind" instead of "not found", and record it, so a
		// forever loop that cannot see is diagnosable from its own log.
		unreadable := res == outCaptureFailed

		var targetSteps []Step
		if found {
			ctx.logf("[Automation] Condition MET (found %s)", findType)
			targetSteps = interpolatedStep.Steps
		} else {
			if unreadable {
				ctx.logf("[Automation] Condition NOT MET (found %s): nothing could be read%s — the branch below is taken because the screen was blind, not because the target is absent",
					findType, poller.captureNote())
				ctx.setData(map[string]interface{}{
					"unreadable":    true,
					"captures":      poller.captures,
					"capture_error": poller.lastCapErr,
				})
			} else {
				ctx.logf("[Automation] Condition NOT MET (found %s)", findType)
			}
			if findType == "image" && bestMissScore >= 0 && !unreadable {
				ctx.logf("[Automation] closest was (%d, %d) score %.4f: colour %.4f, correlation %.4f, threshold %.2f%s%s",
					bestMiss.X, bestMiss.Y, bestMiss.Score, bestMiss.ColourScore, bestMiss.Correlation,
					imageThreshold, scaleNote(bestMiss.Scale), poller.captureNote())
			}
			targetSteps = interpolatedStep.Else
		}

		if err := runNested(targetSteps, ctx); err != nil {
			return err
		}
		return nil
	case "if_pixel":
		x, err := resolveCoord(ctx, interpolatedStep.X, true, -1)
		if err != nil {
			return err
		}
		y, err := resolveCoord(ctx, interpolatedStep.Y, false, -1)
		if err != nil {
			return err
		}
		if x == -1 || y == -1 {
			return fmt.Errorf("invalid or missing pixel coordinate for if_pixel: x=%v, y=%v", interpolatedStep.X, interpolatedStep.Y)
		}

		img, err := ctx.Target.Screenshot()
		if err != nil {
			return fmt.Errorf("failed to capture screen for if_pixel: %w", err)
		}

		got, ok := pixelAt(img, x, y)
		if !ok {
			return fmt.Errorf("pixel coordinate (%d, %d) out of bounds (%v)", x, y, img.Bounds())
		}

		want, err := parseHexColor(interpolatedStep.Color)
		if err != nil {
			return err
		}

		tolerance := 0
		if interpolatedStep.Tolerance > 0 {
			tolerance = interpolatedStep.Tolerance
		}

		match := colorNear(got, want, tolerance)
		ctx.logf("[Automation] if_pixel at (%d, %d): color is %s, target is %s, tolerance=%d, match=%v",
			x, y, got.Hex(), want.Hex(), tolerance, match)
		ctx.setData(map[string]interface{}{"x": x, "y": y, "color": got.Hex(), "match": match})

		var targetSteps []Step
		if match {
			targetSteps = interpolatedStep.Steps
		} else {
			targetSteps = interpolatedStep.Else
		}

		if err := runNested(targetSteps, ctx); err != nil {
			return err
		}
		return nil
	case "if_window":
		if interpolatedStep.Window == nil {
			return fmt.Errorf("missing window target in if_window step")
		}
		// An X lookup on a backend with no X windows must fail, not answer "no such
		// window": the old fall-through silently took the NOT-MET branch, so an
		// adb bot read "the window is gone" forever for a condition that could
		// never be evaluated at all.
		if ctx.x11ctx() == nil {
			return fmt.Errorf("if_window needs an x11 or vfb backend; this run targets %q", ctx.backendName())
		}

		var waitTimeout time.Duration
		if interpolatedStep.WaitTimeout != "" {
			if d, err := time.ParseDuration(interpolatedStep.WaitTimeout); err == nil {
				waitTimeout = d
			}
		} else if interpolatedStep.Timeout != "" {
			if d, err := time.ParseDuration(interpolatedStep.Timeout); err == nil {
				waitTimeout = d
			}
		}

		checkAbsent := strings.ToLower(interpolatedStep.Mode) == "absent" || strings.ToLower(interpolatedStep.Mode) == "not_exists"

		// The condition is a window lookup, not a screen capture, so it drives the
		// poller's capture-free tick: same bounded cadence and abort handling as
		// every other poll site, without a second hand-rolled deadline loop.
		poller := newScreenPoller(ctx, waitTimeout, statePollInterval)
		found := false
		for {
			res, err := poller.tick(func() (bool, error) {
				var exists bool
				if x11 := ctx.x11ctx(); x11 != nil {
					_, err := ResolveWindow(x11.XUtil(), interpolatedStep.Window)
					exists = (err == nil)
				}
				if checkAbsent {
					return !exists, nil
				}
				return exists, nil
			})
			if err != nil {
				return err
			}
			if res != outMissed {
				found = res == outDone
				break
			}
		}

		var targetSteps []Step
		if found {
			ctx.logf("[Automation] if_window condition MET (mode: %s)", interpolatedStep.Mode)
			targetSteps = interpolatedStep.Steps
		} else {
			ctx.logf("[Automation] if_window condition NOT MET (mode: %s)", interpolatedStep.Mode)
			targetSteps = interpolatedStep.Else
		}

		if err := runNested(targetSteps, ctx); err != nil {
			return err
		}
		return nil
	case "var":
		ctx.Variables[interpolatedStep.Name] = evaluateValue(interpolatedStep.Value, ctx.Variables)
		return nil
	case "call":
		funcSteps, exists := ctx.Functions[interpolatedStep.Target]
		if !exists {
			return fmt.Errorf("function not found: %q", interpolatedStep.Target)
		}
		// Shadow params and restore afterwards
		backup := make(map[string]interface{})
		backupExists := make(map[string]bool)
		for k, v := range interpolatedStep.Args {
			val, exists := ctx.Variables[k]
			if exists {
				backup[k] = val
				backupExists[k] = true
			}
			ctx.Variables[k] = evaluateValue(v, ctx.Variables)
		}
		defer func() {
			for k := range interpolatedStep.Args {
				if backupExists[k] {
					ctx.Variables[k] = backup[k]
				} else {
					delete(ctx.Variables, k)
				}
			}
		}()

		if err := runNested(funcSteps, ctx); err != nil {
			return err
		}
		return nil
	default:
		// The LEAF dispatch: every action that touches input or pixels goes
		// through ExecuteStep, which takes the cross-process pointer lock for the
		// duration of that single action (actions.go). Control flow deliberately
		// does not hold the lock: a `loop`/`call`/`if_*` step re-enters this same
		// leaf path, so each iteration yields the pointer — which is what keeps a
		// `forever: true` bot from owning the display.
		return ExecuteStep(interpolatedStep, ctx)
	}
}
