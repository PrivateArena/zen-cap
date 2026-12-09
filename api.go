package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jezek/xgbutil"
	"github.com/jezek/xgbutil/ewmh"

	"zen-cap/pkg/automation"
	"zen-cap/pkg/capture"
	"zen-cap/pkg/config"
	"zen-cap/pkg/pipeline"
	"zen-cap/pkg/virtualdisplay"
)

type ScreenshotOptions struct {
	Output   string `json:"output"`
	Region   string `json:"region"`
	Window   string `json:"window"`
	PID      int    `json:"pid"`
	Class    string `json:"class"`
	Title    string `json:"title"`
	Launch   string `json:"launch"`
	ClipMode string `json:"clip_mode"`

	// LaunchTimeout bounds the wait for a launched program's window, in seconds.
	// 0 means the default; a program that needs longer than the default says so
	// here instead of being reported as missing.
	LaunchTimeout float64 `json:"launch_timeout"`

	// Settle is how long to wait after the window was found, in seconds, before
	// the pixels are read. A program is mapped before it paints, so the first
	// frame of a launch is usually blank, and a blank frame in a vision loop is a
	// wrong answer rather than a fast one.
	//
	// Omitted: wait until the frame stops being one flat colour (launched apps
	// only), up to a few seconds. Zero: grab immediately. Positive: wait exactly
	// that long and grab once.
	Settle *float64 `json:"settle"`

	// KillAfter stops whatever this request started once the capture is done - the
	// launched program's process group, and a virtual display this request created.
	// It applies to the failure path too, so a loop that keeps failing does not
	// accumulate apps and screens.
	KillAfter bool `json:"kill_after"`
	// Delay is the countdown before the grab, in seconds (0.5 = 500ms). Like the
	// hotkey flow, an "interactive" region/window request counts down *after* the
	// selection so the caller can watch a transient UI appear inside it.
	Delay float64 `json:"delay"`
	// Inline asks for the PNG back as base64 in the response, capped by
	// api_max_inline_bytes. Additive: without it the response is unchanged.
	Inline bool `json:"inline"`
	// Display names the X display to work on (":55", or a second seat). Empty
	// means the daemon's own $DISPLAY. Without it, a request that launches a
	// program and a request that looks for its window could not be aimed at the
	// same screen, which is the normal shape of a headless sandbox.
	//
	// It also accepts "xvfb" (or "xvfb:1280x800", "xvfb:1280x800x24"), which asks
	// for a screen this program starts, owns and can stop again: see
	// pkg/virtualdisplay.
	Display string `json:"display"`
}

// captureOutcome is what a capture answers beyond the file name: the window it
// looked at and the processes it started, so the caller can verify what it is
// being shown and clean up afterwards. Every field but Path is additive, and the
// two pids mean different things:
//
//	pid        - the program this request launched (empty when nothing was launched);
//	             kill it by its process group, which is the same number
//	window_pid - the _NET_WM_PID of the window that was captured, 0 when the
//	             toolkit does not publish one (plenty do not)
type captureOutcome struct {
	Path            string `json:"path"`
	PID             int    `json:"pid,omitempty"`
	WindowID        string `json:"window_id,omitempty"`
	WindowPID       int    `json:"window_pid,omitempty"`
	WindowClass     string `json:"window_class,omitempty"`
	WindowTitle     string `json:"window_title,omitempty"`
	MatchedBy       string `json:"matched_by,omitempty"`
	Display         string `json:"display,omitempty"`
	VirtualDisplay  bool   `json:"virtual_display,omitempty"`
	KilledApp       bool   `json:"killed_app,omitempty"`
	StoppedVDisplay bool   `json:"stopped_virtual_display,omitempty"`
}

type CollaborateRequest struct {
	URL string `json:"url"`
}

var (
	collaborateURL string
	collaborateMu  sync.Mutex
)

func checkAndTriggerCollaborate(path string) {
	collaborateMu.Lock()
	urlStr := collaborateURL
	collaborateURL = "" // Clear after one-shot trigger!
	collaborateMu.Unlock()

	if urlStr == "" {
		return
	}

	fmt.Printf("[API] Webhook triggered. Sending saved screenshot path to collaborate URL: %s\n", urlStr)

	go func() {
		absPath, err := filepath.Abs(path)
		if err != nil {
			absPath = path
		}
		payload := map[string]string{
			"path": absPath,
		}
		jsonBytes, err := json.Marshal(payload)
		if err != nil {
			log.Printf("[API] Failed to marshal collaborate payload: %v\n", err)
			return
		}
		resp, err := http.Post(urlStr, "application/json", bytes.NewBuffer(jsonBytes))
		if err != nil {
			log.Printf("[API] Webhook POST to %s failed: %v\n", urlStr, err)
			return
		}
		resp.Body.Close()
		fmt.Printf("[API] Webhook POST to %s completed successfully.\n", urlStr)
	}()
}

func startAPIServer(cfg *config.Config) {
	if cfg.APIAddress == "" {
		cfg.APIAddress = "localhost:4444"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/screenshot", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var opts ScreenshotOptions
		if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
			http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
			return
		}
		// Checked here so a bad value is a 400 rather than a capture failure.
		if _, err := requestDelay(opts.Delay, cfg); err != nil {
			http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
			return
		}
		for _, v := range []struct {
			name    string
			seconds float64
		}{
			{"launch_timeout", opts.LaunchTimeout},
			{"settle", settleOrDefault(opts.Settle)},
		} {
			if _, err := requestSeconds(v.seconds, cfg.APIMaxRunDurationSeconds, v.name); err != nil {
				http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
				return
			}
		}
		// Same rule as the automation API: a relative output path may not walk out of
		// output_dir. Checked before the capture, so the answer is 400, not a 500 after
		// a file was written somewhere nobody approved.
		if opts.Output != "" {
			if _, err := automation.ResolveOutputPath(opts.Output, cfg.OutputDir); err != nil {
				http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		out, err := captureScreenshotWithOptions(opts, cfg)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// The shape of the answer is the outcome struct's, so a field added there
		// cannot be forgotten here.
		resp := map[string]interface{}{}
		if b, merr := json.Marshal(out); merr == nil {
			_ = json.Unmarshal(b, &resp)
		}
		resp["status"] = "success"
		if opts.Inline {
			// The file was just written, so reading it back is cheaper than keeping a
			// second encoder alive in the capture path — and it is the same bytes.
			data, err := os.ReadFile(out.Path)
			switch {
			case err != nil:
				resp["inline_error"] = err.Error()
			case automation.Base64OverCap(len(data), automation.InlineLimitBytes(cfg, 0)):
				// Same cap and same measurement as the step path and
				// /automation/screenshot: the limit is on the base64 text.
				resp["truncated"] = true
				resp["bytes"] = len(data)
				resp["mime"] = "image/png"
			default:
				resp["base64"] = base64.StdEncoding.EncodeToString(data)
				resp["encoding"] = "base64"
				resp["mime"] = "image/png"
				resp["bytes"] = len(data)
				resp["truncated"] = false
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/collaborate", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req CollaborateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
			return
		}

		collaborateMu.Lock()
		collaborateURL = req.URL
		collaborateMu.Unlock()

		fmt.Printf("[API] Registered collaborate webhook URL: %s\n", req.URL)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status": "success",
		})
	})

	// The whole /automation surface lives in api_automation.go, in one place.
	newAutomationAPI(cfg).register(mux)

	// Read/write/idle deadlines: without them a client that stops reading keeps a
	// goroutine and an X connection alive forever. The write deadline has to clear
	// the longest permitted automation run, not just a screenshot.
	srv := &http.Server{
		Addr:              cfg.APIAddress,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       apiMaxRun(cfg) + 30*time.Second,
		WriteTimeout:      apiWriteTimeout(cfg),
		IdleTimeout:       120 * time.Second,
	}

	fmt.Printf("[API] Starting HTTP API server on http://%s...\n", cfg.APIAddress)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		// This used to be log.Fatalf, which killed the whole daemon — every global
		// hotkey and any automation in flight — because port 4444 was busy. A dead
		// API is bad enough; a dead desktop tool is not an acceptable cure.
		log.Printf("[API] API server stopped: %v (hotkeys keep running)\n", err)
	}
}

// defaultAPIMaxRun is the ceiling a hand-made configuration without
// api_max_run_duration_seconds gets: the same value config.DefaultConfig installs,
// repeated here because a zero must not mean "a run may take 0 seconds".
const defaultAPIMaxRun = 60 * time.Second

// apiWriteGrace is the room the write deadline leaves past the longest permitted
// blocking run: an exec that uses its whole budget must still be able to write its
// answer before the connection dies.
const apiWriteGrace = 60 * time.Second

// apiMaxRun is the longest a single blocking run may take, as configured.
func apiMaxRun(cfg *config.Config) time.Duration {
	maxRun := time.Duration(cfg.APIMaxRunDurationSeconds) * time.Second
	if maxRun <= 0 {
		return defaultAPIMaxRun
	}
	return maxRun
}

// apiWriteTimeout is the server's WriteTimeout — and therefore the deadline any
// response that outlives it (a long `wait`, an SSE stream) is measured against. It
// lives in one function on purpose: GET /automation/run used to advertise a 5-minute
// `wait` against a 120-second write deadline, and the cut that caused did not merely
// lose the response — with cancel_on_disconnect it aborted the bot.
func apiWriteTimeout(cfg *config.Config) time.Duration {
	return apiMaxRun(cfg) + apiWriteGrace
}

// requestDelay turns the JSON "delay" (seconds) into a countdown. It is capped by
// api_max_run_duration_seconds: a request that outlives that budget is a mistake,
// not a slow capture, and should fail immediately instead of pinning a worker.
func requestDelay(seconds float64, cfg *config.Config) (time.Duration, error) {
	if seconds < 0 {
		return 0, fmt.Errorf("delay must not be negative, got %g seconds", seconds)
	}
	if seconds == 0 {
		return 0, nil
	}
	if limit := cfg.APIMaxRunDurationSeconds; limit > 0 && seconds > float64(limit) {
		return 0, fmt.Errorf("delay of %g seconds exceeds api_max_run_duration_seconds (%ds)", seconds, limit)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// displayPool owns the X servers this program starts for a request that asked
// for a screen of its own. Package level because the next request is a
// different goroutine and may want the same screen back.
var displayPool = virtualdisplay.NewPool()

// captureScreenshotWithOptions takes the one frame the request asked for and
// answers what it looked at.
//
// The order matters and is the whole tool: start the screen if one was asked
// for, start the program if one was named, find its window, let it paint, grab,
// then release what this request started (kill_after). Each step reports its own
// failure, because "window not found" made a crash, a slow start, a toolkit that
// publishes no pid and a display with no screen look like one problem.
// settleOrDefault unwraps the tri-state settle for validation: "not said" is the
// same as no wait as far as a range check is concerned.
func settleOrDefault(settle *float64) float64 {
	if settle == nil {
		return 0
	}
	return *settle
}

func captureScreenshotWithOptions(opts ScreenshotOptions, cfg *config.Config) (res captureOutcome, err error) {
	delay, err := requestDelay(opts.Delay, cfg)
	if err != nil {
		return res, err
	}
	limit := cfg.APIMaxRunDurationSeconds
	launchTimeout := defaultLaunchTimeout
	if opts.LaunchTimeout != 0 {
		d, err := requestSeconds(opts.LaunchTimeout, limit, "launch_timeout")
		if err != nil {
			return res, err
		}
		if d > 0 {
			launchTimeout = d
		}
	}
	var settle *float64
	if opts.Settle != nil {
		d, err := requestSeconds(*opts.Settle, limit, "settle")
		if err != nil {
			return res, err
		}
		s := d.Seconds()
		settle = &s
	}

	var windowID uint32
	var interactive bool
	var windowSelect bool
	var app *launchedApp
	var existing map[uint32]bool
	x, y, w, h := -1, -1, 0, 0

	display := strings.TrimSpace(opts.Display)
	var screen *virtualdisplay.Lease
	if virtualdisplay.IsVirtualSpec(display) {
		if opts.Region == "interactive" || opts.Window == "interactive" {
			// An on-screen pick needs a pointer and a human. On a screen this
			// request started there is nobody, and the request would sit waiting for
			// a click until its client gave up - with the screen left behind.
			return res, fmt.Errorf("display %q is a headless screen this request starts, and %q needs someone to draw the selection: capture an explicit region or window, or use a display somebody can see", display, "interactive")
		}
		if err := virtualdisplay.Available(); err != nil {
			return res, err
		}
		lease, err := displayPool.Acquire(display)
		if err != nil {
			return res, err
		}
		screen = lease
		display = lease.Display().Name
		res.Display, res.VirtualDisplay = display, true
	}
	if display == "" {
		display = os.Getenv("DISPLAY")
	}
	res.Display = display

	// kill_after releases everything this request started, on the failure path
	// too: a loop that keeps failing must not accumulate apps and screens. The
	// screen goes after the app, and only if no other request is on it.
	defer func() {
		if app != nil && opts.KillAfter {
			if kerr := app.stop(stopGrace); kerr != nil {
				fmt.Printf("[API] kill launched %q: %v\n", app.cmdline, kerr)
			} else {
				res.KilledApp = true
			}
		}
		if screen == nil {
			return
		}
		stopped, kerr := screen.Done(opts.KillAfter)
		if kerr != nil {
			fmt.Printf("[API] release virtual display %s: %v\n", screen.Display().Name, kerr)
		}
		res.StoppedVDisplay = stopped
	}()

	xu, err := automation.Connect(display)
	if err != nil {
		return res, fmt.Errorf("failed to connect to X display %q: %w", display, err)
	}
	defer xu.Conn().Close()

	if opts.Launch != "" {
		// Recorded before the program starts: a window that was already here is not
		// the one the launched program owns, however well its title matches.
		existing = windowSnapshot(xu)
		app, err = launchApp(display, opts.Launch)
		if err != nil {
			return res, err
		}
		fmt.Printf("[API] Launched %q (pid %d, process group %d) on display %s. Waiting up to %s for its window...\n",
			opts.Launch, app.pid, app.pgid, display, launchTimeout)
	}

	if opts.Launch != "" || opts.PID > 0 || opts.Class != "" || opts.Title != "" {
		cands := windowCandidates(opts.PID, opts.Class, opts.Title, app, existing)
		info, matchedBy, err := waitForWindow(xu, cands, launchTimeout, app, true)
		if err != nil {
			return res, err
		}
		windowID = info.ID
		fillWindow(&res, info, matchedBy)
		if app != nil {
			res.PID = app.pid
		}
	} else if opts.Window != "" {
		if opts.Window == "active" {
			activeWinID, err := ewmh.ActiveWindowGet(xu)
			if err != nil {
				return res, fmt.Errorf("failed to get active window: %w", err)
			}
			windowID = uint32(activeWinID)
		} else if opts.Window == "interactive" {
			interactive = true
			windowSelect = true
		} else {
			id, err := parseWindowID(opts.Window)
			if err == nil {
				windowID = id
			} else {
				// Try matching as title or class name directly
				info, matchedBy, err := resolveWindow(xu, 0, opts.Window, opts.Window, defaultLaunchTimeout)
				if err != nil {
					return res, fmt.Errorf("failed to find window matching %q: %w", opts.Window, err)
				}
				windowID = info.ID
				fillWindow(&res, info, matchedBy)
			}
		}
	} else if opts.Region != "" {
		if opts.Region == "interactive" {
			interactive = true
		} else {
			_, err := fmt.Sscanf(opts.Region, "%d,%d,%d,%d", &x, &y, &w, &h)
			if err != nil {
				return res, fmt.Errorf("invalid region format X,Y,W,H: %w", err)
			}
		}
	}

	outputPath := opts.Output
	if outputPath == "" {
		outputPath = fmt.Sprintf("screenshot_%s.png", time.Now().Format("20060102_150405"))
	}
	if !filepath.IsAbs(outputPath) {
		outputPath = filepath.Join(cfg.OutputDir, outputPath)
	}
	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return res, fmt.Errorf("failed to create output directory: %w", err)
	}

	var chosenAction string
	capCfg := capture.CaptureConfig{
		Display:         display,
		X:               x,
		Y:               y,
		Width:           w,
		Height:          h,
		WindowID:        windowID,
		Interactive:     interactive,
		WindowSelect:    windowSelect,
		ClipboardAction: &chosenAction,
		Delay:           delay,
	}

	// A program started for this request gets the chance to paint before the frame
	// is taken; a screenshot of a window that has not drawn yet is not an early
	// answer, it is a wrong one.
	paintWait := time.Duration(0)
	if app != nil {
		paintWait = defaultPaintWait
	}
	img, err := captureSettled(capCfg, settle, paintWait)
	if err != nil {
		return res, err
	}

	if err := capture.SavePNG(img, outputPath); err != nil {
		return res, err
	}

	absPath, err := filepath.Abs(outputPath)
	if err != nil {
		absPath = outputPath
	}

	chosen := chosenAction
	if chosen == "" && opts.ClipMode != "" {
		chosen = opts.ClipMode
	}
	pipeline.Run(context.Background(), cfg, pipeline.Seed{
		Source:   pipeline.SourceCapture,
		Kind:     pipeline.KindImage,
		Image:    img,
		FilePath: absPath,
		Chosen:   chosen,
	})

	res.Path = absPath
	return res, nil
}

// resolveAndActivateWindow finds the window a request means, raises it, and hands
// back its id. It is the front door for the automation run's target selector,
// which needs the id and nothing else; captureScreenshotWithOptions goes to
// resolveWindow because it also reports what it matched.
//
// display is the screen the child is started on and the one searched afterwards.
// They must be the same screen: "launch" + "display" used to start the app on the
// daemon's display and then look for its window on the requested one, which cannot
// ever be found.
func resolveAndActivateWindow(xu *xgbutil.XUtil, display string, pid int, class string, title string, launchCmd string) (uint32, error) {
	var app *launchedApp
	var existing map[uint32]bool
	if launchCmd != "" {
		// What is on the screen before the program starts is what must not be
		// mistaken for it afterwards.
		existing = windowSnapshot(xu)
		a, err := launchApp(display, launchCmd)
		if err != nil {
			return 0, err
		}
		app = a
		fmt.Printf("[API] Launched %q (pid %d, process group %d) on display %s. Waiting up to %s for its window...\n",
			launchCmd, app.pid, app.pgid, orDefault(display, os.Getenv("DISPLAY")), runWindowWait)
	}
	info, _, err := resolveWindowWithApp(xu, pid, class, title, app, existing, runWindowWait, true, true)
	if err != nil {
		return 0, err
	}
	return info.ID, nil
}

// resolveWindow is the selector for a window that is already there: a class or
// title fragment named by a request that started no program.
func resolveWindow(xu *xgbutil.XUtil, pid int, class, title string, timeout time.Duration) (automation.WindowInfo, string, error) {
	return resolveWindowWithApp(xu, pid, class, title, nil, nil, timeout, true, false)
}

// resolveWindowWithApp is the shared wait: poll until a candidate names a mapped
// window, then optionally raise it.
//
// Matching itself belongs to automation.FindWindow — MappedOnly, deliberately:
// this path may still RAISE AND FOCUS what it finds, but activation cannot be
// trusted to map a minimized window. RaiseAndFocus (window_ops.go) asks the WM
// via _NET_ACTIVE_WINDOW and falls back to SetInputFocus — which only moves
// focus, never maps — and nothing here verifies the window became viewable
// (activateAndRaiseWindow just waits activateSettleDelay). So binding a minimized
// match could still leave a run clicking its stale geometry; a miss is the honest
// answer. That is why the same function is shared with the HTTP run, so
// /screenshot, an HTTP run and a YAML `window:` selector cannot name three
// different windows for the same string (this function used to walk the raw
// window list and take the first substring match, which on a display without a
// window manager can be a toolkit's InputOnly helper window).
//
// A program that was started for the request and whose window never appears is
// stopped again (killOnMiss): the caller got nothing from it, and leaving it
// running is how a retry loop ends up with five copies of the app and no way to
// tell which one a screenshot came from.
func resolveWindowWithApp(xu *xgbutil.XUtil, pid int, class, title string, app *launchedApp, existing map[uint32]bool, timeout time.Duration, activate, killOnMiss bool) (automation.WindowInfo, string, error) {
	info, matchedBy, err := waitForWindow(xu, windowCandidates(pid, class, title, app, existing), timeout, app, activate)
	if err != nil {
		if killOnMiss && app != nil {
			if kerr := app.stop(stopGrace); kerr != nil {
				fmt.Printf("[API] stop launched %q after a miss: %v\n", app.cmdline, kerr)
			}
		}
		return automation.WindowInfo{}, "", err
	}
	return info, matchedBy, nil
}

// fillWindow records on the answer which window the pixels came from, so a
// caller that asked for "the app I just launched" can see that it got the app it
// asked for and not the terminal it asked from.
func fillWindow(res *captureOutcome, info automation.WindowInfo, matchedBy string) {
	res.WindowID = info.IDHex
	if res.WindowID == "" {
		res.WindowID = fmt.Sprintf("0x%x", info.ID)
	}
	res.WindowPID = info.PID
	res.WindowClass = orDefault(info.Class, info.Instance)
	res.WindowTitle = info.Title
	res.MatchedBy = matchedBy
}

func orDefault(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

// activateSettleDelay is longer than the engine's clickSettleDelay on purpose: this path
// activates a window it has just *resolved* (often one that was just launched or
// restored), so it waits for a map and a repaint, not merely for a focus change.
const activateSettleDelay = 250 * time.Millisecond

// activateAndRaiseWindow is the API's front of house for "make this window the one the
// user sees". The raise-and-focus sequence itself is automation.RaiseAndFocus — the same
// one a run uses before its first click — so the two paths cannot disagree about what
// "activate" means; only the wait differs, and it is named here.
func activateAndRaiseWindow(xu *xgbutil.XUtil, winID uint32) error {
	if err := automation.RaiseAndFocus(xu, winID); err != nil {
		// Historically best effort: a WM that refuses focus must not fail a request
		// whose window was found. Reported to the caller, which puts it in the log
		// next to the request it belongs to, and returned so a capture can say that
		// the frame it took was never raised.
		return fmt.Errorf("activate 0x%x: %w (continuing without focus)", winID, err)
	}
	time.Sleep(activateSettleDelay)
	return nil
}
