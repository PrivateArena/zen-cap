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
	"os/exec"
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
	Display string `json:"display"`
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
		// Same rule as the automation API: a relative output path may not walk out of
		// output_dir. Checked before the capture, so the answer is 400, not a 500 after
		// a file was written somewhere nobody approved.
		if opts.Output != "" {
			if _, err := automation.ResolveOutputPath(opts.Output, cfg.OutputDir); err != nil {
				http.Error(w, "Bad request: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		path, err := captureScreenshotWithOptions(opts, cfg)
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		resp := map[string]interface{}{"status": "success", "path": path}
		if opts.Inline {
			// The file was just written, so reading it back is cheaper than keeping a
			// second encoder alive in the capture path — and it is the same bytes.
			data, err := os.ReadFile(path)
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

func captureScreenshotWithOptions(opts ScreenshotOptions, cfg *config.Config) (string, error) {
	delay, err := requestDelay(opts.Delay, cfg)
	if err != nil {
		return "", err
	}

	var windowID uint32
	var interactive bool
	var windowSelect bool
	x, y, w, h := -1, -1, 0, 0

	xu, err := automation.Connect(opts.Display)
	if err != nil {
		return "", fmt.Errorf("failed to connect to X: %w", err)
	}
	defer xu.Conn().Close()

	if opts.Launch != "" || opts.PID > 0 || opts.Class != "" || opts.Title != "" {
		winID, err := resolveAndActivateWindow(xu, opts.Display, opts.PID, opts.Class, opts.Title, opts.Launch)
		if err != nil {
			return "", err
		}
		windowID = winID
	} else if opts.Window != "" {
		if opts.Window == "active" {
			activeWinID, err := ewmh.ActiveWindowGet(xu)
			if err != nil {
				return "", fmt.Errorf("failed to get active window: %w", err)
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
				winID, err := resolveAndActivateWindow(xu, opts.Display, 0, opts.Window, opts.Window, "")
				if err != nil {
					return "", fmt.Errorf("failed to find window matching %q: %w", opts.Window, err)
				}
				windowID = winID
			}
		}
	} else if opts.Region != "" {
		if opts.Region == "interactive" {
			interactive = true
		} else {
			_, err := fmt.Sscanf(opts.Region, "%d,%d,%d,%d", &x, &y, &w, &h)
			if err != nil {
				return "", fmt.Errorf("invalid region format X,Y,W,H: %w", err)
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
		return "", fmt.Errorf("failed to create output directory: %w", err)
	}

	var chosenAction string
	capCfg := capture.CaptureConfig{
		Display:         opts.Display,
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

	img, err := capture.CaptureScreen(capCfg)
	if err != nil {
		return "", err
	}

	if err := capture.SavePNG(img, outputPath); err != nil {
		return "", err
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

	return absPath, nil
}

// resolveAndActivateWindow optionally starts launchCmd and waits for its window.
//
// display is the screen the child is started on and the one searched afterwards.
// They must be the same screen: "launch" + "display" used to start the app on the
// daemon's display and then look for its window on the requested one, which cannot
// ever be found.
func resolveAndActivateWindow(xu *xgbutil.XUtil, display string, pid int, class string, title string, launchCmd string) (uint32, error) {
	var spawnedPID int
	if launchCmd != "" {
		// Run it through a shell so a quoted argument survives: "scrcpy
		// --window-title 'Pixel 3a'" used to be split on every space, which reached
		// the program as four arguments and a truncated title. The command is then
		// exec'd, so the process started here becomes the program itself and
		// _NET_WM_PID still identifies it (a plain shell wrapper would leave the
		// window owned by a child of the pid being waited on).
		shell := "bash"
		if _, err := exec.LookPath(shell); err != nil {
			shell = "sh"
			if _, err2 := exec.LookPath(shell); err2 != nil {
				return 0, fmt.Errorf("no shell available to launch %q", launchCmd)
			}
		}
		line := launchCmd
		if !strings.ContainsAny(line, ";|&") && !strings.HasPrefix(line, "exec ") {
			line = "exec " + line
		}
		cmd := exec.Command(shell, "-c", line)
		if display != "" {
			// The child inherits this daemon's environment, so without this an app
			// asked for on ":55" appears on the daemon's display instead — and the
			// window search then runs on ":55", so it can never be found.
			cmd.Env = append(os.Environ(), "DISPLAY="+display)
		}
		if err := cmd.Start(); err != nil {
			return 0, fmt.Errorf("failed to launch application: %w", err)
		}
		spawnedPID = cmd.Process.Pid
		// Reap it: nothing here ever waited, so every launched program that exited
		// left a zombie child on a long-lived daemon.
		go func() { _ = cmd.Wait() }()
		shown := display
		if shown == "" {
			shown = os.Getenv("DISPLAY")
		}
		fmt.Printf("[API] Launched %q (PID %d) on display %s. Waiting for its window...\n",
			launchCmd, spawnedPID, shown)
	}

	if pid == 0 && class == "" && title == "" {
		// Nothing but the process we just started: find the window it owns.
		pid = spawnedPID
	}

	// Matching itself belongs to automation.FindWindow — MappedOnly, deliberately:
	// this path may still RAISE AND FOCUS what it finds, but activation cannot be
	// trusted to map a minimized window. RaiseAndFocus (window_ops.go) asks the WM
	// via _NET_ACTIVE_WINDOW and falls back to SetInputFocus — which only moves
	// focus, never maps — and nothing here verifies the window became viewable
	// (activateAndRaiseWindow just waits activateSettleDelay). So binding a
	// minimized match could still leave a run clicking its stale geometry; a miss
	// is the honest answer. That is why the same function is shared with the HTTP
	// run, so /screenshot, an HTTP run and a YAML `window:` selector cannot name
	// three different windows for the same string (this function used to walk the
	// raw window list and take the first substring match, which on a display
	// without a window manager can be a toolkit's InputOnly helper window). This
	// function keeps only what is specific to it: launching, waiting for the app to
	// map, and raising.
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := automation.FindWindow(xu, class, title, pid)
		if err == nil {
			_ = activateAndRaiseWindow(xu, info.ID)
			return info.ID, nil
		}
		// A failed ENUMERATION (dead connection, X I/O error) is not a miss:
		// polling a broken connection for the whole 5 s window answered "window
		// not found" while the truth was "the X server is gone". Surface it now;
		// the caller's retry (and the HTTP 404) must not pretend otherwise.
		if errors.Is(err, automation.ErrWindowEnumeration) {
			return 0, err
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	if spawnedPID > 0 && pid == 0 && class == "" && title == "" {
		return 0, fmt.Errorf("timeout waiting for window with PID %d", spawnedPID)
	}
	return 0, fmt.Errorf("window not found (pid=%d, class=%q, title=%q)", pid, class, title)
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
		// whose window was found. Reported instead of swallowed.
		fmt.Printf("[API] activate 0x%x: %v (continuing without focus)\n", winID, err)
	}
	time.Sleep(activateSettleDelay)
	return nil
}
