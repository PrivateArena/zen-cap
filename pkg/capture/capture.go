package capture

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"time"

	"zen-cap/pkg/av"

	astiav "github.com/asticode/go-astiav"
)

type CaptureConfig struct {
	Display         string
	X               int
	Y               int
	Width           int
	Height          int
	WindowID        uint32
	Interactive     bool
	WindowSelect    bool
	ClipboardAction *string // Dynamic clipboard action output pointer
	OutX            *int
	OutY            *int
	OutWidth        *int
	OutHeight       *int
	OutWindowID     *uint32

	// Delay counts down before the pixels are grabbed. For an interactive
	// (region/window) pick the countdown starts *after* the selection is drawn,
	// because drawing it needs the pointer: the user then has the remaining time
	// to summon the transient UI (Alt+Tab switcher, tooltip, hold-to-show HUD)
	// inside the area that was just chosen.
	//
	// Interactive + Delay re-reads live pixels for the selected geometry instead of
	// returning the frozen frame the selection was drawn on; doodles made during the
	// selection are composited back onto the fresh pixels.
	Delay time.Duration

	// Ctx aborts a pending Delay countdown. Only the countdown is cancellable - a
	// grab that already started runs to completion. nil means context.Background().
	Ctx context.Context
}

// Selection is what an interactive pick decided: where to capture, in root
// coordinates, plus the doodle layer the user drew on the frozen frame.
type Selection struct {
	X           int
	Y           int
	Width       int
	Height      int
	WindowID    uint32      // window picks only; 0 for a region or the fullscreen fallback
	Annotations *image.RGBA // committed doodles, full-screen bounds, nil when nothing was drawn
}

// Center is the middle of the selected rect, or the screen centre when the
// selection covers the whole root (X/Y are the -1 "whole screen" sentinels).
func (s Selection) Center() (int, int) {
	if s.Width <= 0 || s.Height <= 0 {
		return screenCenter()
	}
	return s.X + s.Width/2, s.Y + s.Height/2
}

// CaptureScreen opens the display capture device, grabs one frame,
// converts it to RGBA, and returns it as a Go image.Image.
var CaptureScreen func(cfg CaptureConfig) (image.Image, error)
var OnSavePNG func(path string)

func init() {
	CaptureScreen = captureScreenImpl
}

func captureScreenImpl(cfg CaptureConfig) (image.Image, error) {
	if cfg.Interactive {
		// First capture the entire screen
		fullCfg := cfg
		fullCfg.Interactive = false
		fullCfg.X = -1
		fullCfg.Y = -1
		fullCfg.Width = 0
		fullCfg.Height = 0
		fullCfg.WindowID = 0
		// The countdown belongs to the final grab, not to the backdrop the user
		// draws on: waiting here would only freeze a stale screen sooner.
		fullCfg.Delay = 0

		fullImg, err := CaptureScreen(fullCfg)
		if err != nil {
			return nil, fmt.Errorf("failed to capture base screen for interactive selection: %w", err)
		}

		var sel Selection
		var img image.Image
		if cfg.WindowSelect {
			img, err = InteractiveSelectWindowExt(fullImg, cfg.ClipboardAction, &sel.X, &sel.Y, &sel.Width, &sel.Height, &sel.WindowID)
		} else {
			img, sel.Annotations, err = interactiveSelectRegion(fullImg, cfg.ClipboardAction, &sel.X, &sel.Y, &sel.Width, &sel.Height)
		}
		if err != nil {
			return nil, err
		}

		sel.reportTo(cfg)

		if cfg.Delay <= 0 {
			return img, nil
		}
		return recaptureSelected(cfg, sel)
	}

	// Direct capture: wait out the delay, if any, before touching the framebuffer.
	if err := waitDelay(cfg); err != nil {
		return nil, err
	}

	devCfg := av.DeviceConfig{
		Display:  cfg.Display,
		X:        cfg.X,
		Y:        cfg.Y,
		Width:    cfg.Width,
		Height:   cfg.Height,
		FPS:      5,
		WindowID: cfg.WindowID,
	}

	device, err := av.OpenDevice(devCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to open capture device: %w", err)
	}
	defer device.Close()

	// ReadFrame also latches the real pixel format inside the device.
	srcFrame, err := device.ReadFrame()
	if err != nil {
		return nil, fmt.Errorf("failed to read frame: %w", err)
	}

	w := device.Width()
	h := device.Height()

	// FIX: Use device.PixelFormat() AFTER ReadFrame() so we get the format
	// actually present in the decoded frame, not the codec-context guess.
	srcPixFmt := device.PixelFormat()

	dstFrame := astiav.AllocFrame()
	defer dstFrame.Free()
	dstFrame.SetWidth(w)
	dstFrame.SetHeight(h)
	dstFrame.SetPixelFormat(astiav.PixelFormatRgba)
	if err := dstFrame.AllocBuffer(1); err != nil {
		return nil, fmt.Errorf("failed to allocate destination frame buffer: %w", err)
	}

	scaler, err := av.NewScaler(w, h, srcPixFmt, w, h, astiav.PixelFormatRgba, "lanczos")
	if err != nil {
		return nil, fmt.Errorf("failed to initialize scaler: %w", err)
	}
	defer scaler.Close()

	if err := scaler.Scale(srcFrame, dstFrame); err != nil {
		return nil, fmt.Errorf("failed to scale frame: %w", err)
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if err := dstFrame.Data().ToImage(img); err != nil {
		return nil, fmt.Errorf("failed to convert frame to Go image: %w", err)
	}

	return img, nil
}

// SavePNG saves an image.Image to a PNG file.
func SavePNG(img image.Image, path string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	defer f.Close()

	if err := png.Encode(f, img); err != nil {
		return fmt.Errorf("failed to encode PNG: %w", err)
	}

	if OnSavePNG != nil {
		OnSavePNG(path)
	}

	return nil
}
