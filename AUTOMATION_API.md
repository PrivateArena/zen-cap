# Zen-Cap Desktop Automation Engine YAML API Specification

Zen-Cap features a YAML-driven, focusless desktop automation engine. Scripts are stored individually as `.yaml` files inside the `automations/` directory next to the binary or in your workspace.

---

## 1. Script Schema Root

Every automation script represents a single YAML document with the following top-level keys:

```yaml
# The user-facing name displayed in the GUI selector
name: "Daily Game Rewards"

# Optional: target backend (see Section 2). Omit for default local X11.
target:
  type: x11

# Optional window targeting (X11/VFB targets only)
window:
  title: "MyGame"
  class: "my-game-client"

# Ordered list of execution steps
steps:
  - action: wait
    duration: 1s
```

### `window` Configuration
If a `window` block is provided, Zen-Cap queries window properties via EWMH/ICCCM APIs to resolve the active `WindowID`:
- **`title`**: String to match against window title.
- **`class`**: String to match against window class name.
- Zen-Cap runs all input actions (`click`, `type`, `key`, etc.) directly against the resolved `WindowID`'s coordinate space, without stealing mouse focus or switching desktops. **One exception, twice over:** a run started over HTTP raises and activates its window **at target resolution — before the pointer gate is taken** — and again before the *first click* (so a click cannot land on a window the WM had stacked under another). The resolve-time raise is the focus-steal the gate exists to prevent: an HTTP run addressed by `class`/`title`/`pid`/`launch` can move the WM's focus while another run is mid-click. A YAML script run by `automation-run` or the picker never touches focus, and `no_activate: true` opts out of both raises — per request on the API, per step in YAML.
- If omitted, coordinates and actions target the active fullscreen coordinate system.

---

## 2. Target Backends

The `target:` block selects the I/O backend used for screenshots and input injection. **Omitting the block defaults to `x11`**, preserving full backward compatibility with existing scripts. The same object is also accepted at request level — `POST /automation/exec` and `POST /automation/run` take a `target` field that mirrors this block field for field (`ZEN_CAP_SERVER_API.md`, "Inline `target`"); whatever it sets wins over the script per field, and fields it omits keep the script's values.

Most actions work on every backend — `click`, `move`, `hold`, `release`, `drag`, `type`, `key`, `scroll`, `screenshot`, `find_image`, `find_text`, `ocr`, `wait_until` (with `wait_for: image`/`text`/`pixel`), `if_found`, `if_pixel` and friends address the captured frame, which every backend provides. **The exceptions need an X window and run only on `x11` and `vfb`** (vfb is a real X screen): `window`, `window_state`, `if_window`, and `wait_until` with `wait_for: window`/`window_gone`. On `adb`, `wda` or `vnc` they are refused — at request validation over HTTP, and by the engine at execution — with an error naming the action and the backend; `if_window` in particular never silently answers "no such window" on a device backend.

> `scroll` is a real action (`target.Target.Scroll` plus the `scroll` step). Its
> counts are wheel *ticks*, not pixels: vertical scroll is X button 4 (up) / 5
> (down), horizontal 6 (left) / 7 (right). Non-X11 backends map those ticks onto
> whatever their protocol offers, so a large `amount` may behave differently over
> VNC/ADB than locally.

### Common Fields

| Field | Type | Description |
|-------|------|-------------|
| `type` | string | Backend selector: `x11`, `vnc`, `adb`, `wda`, `vfb` (aliases accepted everywhere: `android`/`scrcpy` → `adb`, `ios` → `wda`, `virtualdisplay`/`xvfb` → `vfb`, `local` → `x11`) |
| `scale` | float | Coordinate scale factor. Set to `0.5` if your templates were captured at half resolution. Default: `1.0`. A value outside 0.05..4.0 is refused before the run **on both paths** — a 400 over HTTP, and a validation error from `automation-run` / `POST /automation/validate` for a YAML `target:` block (`vfb_width`/`vfb_height` likewise bounded 64..7680 / 64..4320) |

---

### `type: x11` — Local Linux Display (default)

Drives the local X server via XTEST. No cursor theft; all events are injected directly into the target window.

```yaml
target:
  type: x11
  display: ":0"    # Optional. Defaults to $DISPLAY env var.
```

**Full example — local game automation:**
```yaml
name: "Local Reward Clicker"
target:
  type: x11
window:
  title: "MyGame"
steps:
  - action: if_found
    type: image
    target: "templates/reward_btn.png"
    wait_timeout: 10s
    steps:
      - action: click
        x: -1
        y: -1
```

---

### `type: vfb` — Virtual Framebuffer (headless Android via scrcpy)

Launches a private Xvfb display and optionally starts scrcpy into it. The Android device window is captured and driven entirely off-screen — **no physical cursor movement, no visible window**.

The display number is auto-selected (`:99`–`:199`); a socket poll ensures Xvfb is ready before scrcpy launches.

```yaml
target:
  type: vfb
  vfb_serial: "192.168.1.10:5555"  # ADB serial of the Android device
  vfb_width: 540                    # Virtual display width (default: 1024)
  vfb_height: 1140                  # Virtual display height (default: 768)
  vfb_display: ":99"               # Optional: force a specific display number
  scale: 0.5                        # Optional: if templates captured at 270x570
```

**Full example — headless Android shop automation:**
```yaml
name: "Shopee Daily Rewards"
target:
  type: vfb
  vfb_serial: "192.168.1.10:5555"
  vfb_width: 540
  vfb_height: 1140
steps:
  - action: wait
    duration: 3s
  - action: if_found
    type: image
    target: "templates/collect_btn.png"
    confidence: 0.88
    wait_timeout: 15s
    steps:
      - action: click
        x: -1
        y: -1
      - action: notify
        title: "Rewards"
        message: "Collected!"
  - action: loop
    count: 3
    steps:
      - action: key
        keys: "back"
      - action: wait
        duration: 1s
```

> **Requirements:** `Xvfb` and `scrcpy` must be installed. The ADB daemon must be running (`adb start-server`).

---

### `type: adb` — Android (Direct ADB Wire Protocol)

Speaks directly to the ADB host daemon on `localhost:5037` without requiring the `adb` binary in `PATH`. Screenshots use `screencap -p`; input uses `input tap/swipe/text/keyevent`.

```yaml
target:
  type: adb
  serial: "emulator-5554"   # Optional. Omit for single-device mode.
  scale: 0.5                # Optional coordinate scale
```

**Full example — multi-step Android login:**
```yaml
name: "Android Auto Login"
target:
  type: adb
  serial: "192.168.1.5:5555"
  scale: 0.5
steps:
  - action: if_found
    type: image
    target: "templates/login_field.png"
    wait_timeout: 8s
    steps:
      - action: click
        x: -1
        y: -1
      - action: type
        text: "myuser@example.com"
      - action: key
        keys: "tab"
      - action: type
        text: "p@ssw0rd"
      - action: key
        keys: "return"
```

**Supported key names for `action: key`:**

| Name | Android Keycode |
|------|----------------|
| `return` / `enter` | `KEYCODE_ENTER` |
| `backspace` | `KEYCODE_DEL` |
| `back` | `KEYCODE_BACK` |
| `home` | `KEYCODE_HOME` |
| `escape` | `KEYCODE_ESCAPE` |
| `tab` | `KEYCODE_TAB` |
| `up/down/left/right` | `KEYCODE_DPAD_*` |
| `volumeup/volumedown` | `KEYCODE_VOLUME_*` |

> **Requirements:** ADB daemon must be running (`adb start-server`). Network ADB requires the device to be paired (`adb connect <ip>:5555`).

---

### `type: wda` — iOS (WebDriverAgent)

Controls an iOS device via the WebDriverAgent HTTP server running on-device. No jailbreak required. Supports screenshot, tap, type, key, and scroll.

```yaml
target:
  type: wda
  wda_host: "localhost:8100"  # WDA server address (after port forwarding)
  scale: 1.0
```

**Setup:** Start WDA on device, then forward the port:
```bash
# Using tidevice (recommended, no Xcode required):
tidevice wdaproxy -B com.facebook.WebDriverAgentRunner.xctrunner --port 8100

# Or with iproxy (from libimobiledevice):
iproxy 8100 8100
```

**Full example — iOS app automation:**
```yaml
name: "iOS Daily Check-in"
target:
  type: wda
  wda_host: "localhost:8100"
steps:
  - action: wait
    duration: 2s
  - action: if_found
    type: image
    target: "templates/checkin_btn.png"
    confidence: 0.90
    wait_timeout: 10s
    steps:
      - action: click
        x: -1
        y: -1
      - action: wait
        duration: 1s
      - action: key
        keys: "home"
```

> **Requirements:** WebDriverAgent must be installed on the device and running. Use `tidevice` or `iproxy` to forward port 8100.

---

### `type: vnc` — Remote Desktop (VNC/RFB)

Connects to any VNC-compatible server (Windows, macOS, Linux, Android via VNC app) using pure Go RFB 3.8 protocol. Supports `None` and `VNCAuth` security. Screenshots use RAW pixel encoding for maximum performance.

```yaml
target:
  type: vnc
  host: "192.168.1.20"
  port: 5900              # Default VNC port
  password: "secret"      # Optional. Leave empty for no-auth servers.
  scale: 1.0
```

**Full example — remote Windows machine automation:**
```yaml
name: "Remote PC Task"
target:
  type: vnc
  host: "192.168.1.20"
  port: 5900
  password: "mypassword"
steps:
  - action: if_found
    type: image
    target: "templates/start_button.png"
    wait_timeout: 10s
    steps:
      - action: click
        x: -1
        y: -1
      - action: wait
        duration: 500ms
      - action: type
        text: "notepad"
      - action: key
        keys: "Return"
```

> **Notes:** The remote display must have VNC enabled. For macOS, enable "Remote Management" or "Screen Sharing" in System Preferences. For Windows, use TigerVNC or RealVNC server. SSL/TLS tunneling (e.g. via SSH port forwarding) is recommended for remote targets.

---

### Scale Factor Reference

The `scale` field handles template resolution mismatches between capture and playback:

| Scenario | `scale` value |
|----------|--------------|
| Templates captured at full device res, playing back at full res | `1.0` (default) |
| Templates captured at 540px width on a 1080px device | `0.5` |
| Playing back on a 4K display but templates from 1080p | `0.5` |

Internally, coordinates sent to `Click`/`Move` are divided by `scale` before delivery to the device, so your template images remain platform-independent.

---


## Coordinate space

Every coordinate in a script — `x`/`y` on `click`, `hold`, `drag`, `if_pixel`, `region` bounds, and the offsets that `find_image`/`ocr` produce — is expressed in **the pixel space of the screenshot the same run takes**. Which screenshot that is depends on the target:

| Run | `Screenshot()` returns | `(0, 0)` is | `ScreenSize()` |
|-----|------------------------|-------------|----------------|
| Full screen (no `window:` block) | the whole X root / display | the top-left of the monitor | monitor size |
| Window-scoped (top-level `window:` block) | the **client area** of that window only, decorations excluded | the top-left of the client area | the client area size |

Consequences worth knowing:

- **A `find_image` → `click` round trip always lands.** The template is matched inside the captured image and the resulting coordinates are injected with the same origin, so a match found at `(x, y)` is clicked at `(x, y)`. Under a reparenting window manager this was not true for window-scoped runs: capture used the client origin while input used the decorated frame origin, so clicks landed one title-bar and border too far down and right.
- **Window-scoped scripts are position-independent.** A script written against a window's client area keeps working after the window is moved, and never clicks through to whatever is behind it.
- **Title bars and window borders are not addressable** in a window-scoped run. They are not part of the captured image, so no coordinate can reach them. Use a full-screen run to drive window chrome.
- **A coordinate can be a share of the frame instead of a pixel.** `x`, `y`, `x2` and `y2` take a plain number (pixels, in the target's own space: client coordinates for a window-scoped run) **or a percentage string** — `x: 58%`, `y: 80%` — measured against the size of that frame (`target.Target.ScreenSize`, the same number the click is checked against). It is legal on `click`, `move`, `hold`, `release`, `drag`, `scroll`, `if_pixel` and `wait_until: pixel`. Written unquoted in YAML (`y: 80%`), it is still a string; `${var}%` interpolates first, so a lane can be a variable.

  ```yaml
  # the lane between the chat column and the button column, from four fifths down to a
  # quarter — the same place whether the mirror is 372 px wide or 552 px
  - action: drag
    x: 58%
    y: 80%
    x2: 58%
    y2: 25%
    duration: 450ms
  ```

  `100%` is the LAST pixel, not one past the frame (a coordinate equal to the extent is outside the window, and a click that leaves the mirror lands on whatever is under it). A percentage outside 0–100, or a string that is neither a number nor a share (`5o%`), is a step error naming the field: the old behaviour was to fall through to `-1`, which every pointer action reads as "where the last match was" — a wrong place, silently. `window: geometry` is the exception; it moves a window in ROOT pixels, where a share of the client would mean nothing. Measured against the autobox board (client 372x800), whose fixture reports every X event: `drag x: 58%, y: 80% → x2: 58%, y2: 25%` produced press (215,639) and release (215,200) — 0.580 of the width, 0.7998 and 0.2503 of the height — and `click x: 50%, y: 10%` produced (186,80). Re-run it with `./box.sh exec` and `GET /events/wait?kind=press,release`.

- **Region shorthands resolve against that same image.** In a window-scoped run `region: BR` is the bottom-right quadrant of the *client area*, `region: "0,0,200,120"` is a box measured from the client top-left. The words are `TL TR BL BR` (quadrants), `HL HR HT HB` (halves), and `FULL` (or `SCREEN`) for all of it — the last one is what to write when a template might be anywhere, and it is a no-op alias for leaving `region` out: no crop, no copy of the frame. A numeric box that does not intersect the capture, or has a non-positive width or height, is a step error naming the region and the capture size (a typo fails loudly instead of costing the whole timeout as a "not found"); a box that hangs partly off an edge is clamped to the overlap. On an odd-sized capture the right/bottom halves own the last row/column, so every pixel is reachable through some shorthand.
- `window` mode `geometry` reports and accepts **client-area** `x`/`y` too, so a geometry you read back can be reused as a click origin without conversion.
- **A template can outgrow the size it was cut at; `scale_ref` fixes that.** A mirrored phone is drawn at whatever `--max-size`/`-r` happens to produce, so the same crop is a different number of pixels in the capture. Matching at 1:1 then depends on geometry, not content: on the committed 372 px capture `pkg/automation/testdata/shopee_plate_claimable.png` — every number in this bullet re-measured by `TestDocScaleMarginsAreReproducible` — the December plate scores **0.39** at 1:1 (correlation 0.18) and **0.91** (correlation 0.93) at the correct ×0.545 = 372/682, and no threshold bridges that gap. Say which frame the crop came from and the matcher resamples it to the frame it is looking at:

  ```yaml
  image: templates/save_december_crop.png
  scale_ref: 682        # width of the capture this template was cropped from
  ```

  The factor is `captured width / scale_ref` — computed against the **whole** capture, so `region: TR` narrows the search without changing the scale. Shrink uses a box average; an interpolator without a pre-filter aliases at these sizes and loses most of the score while still finding the right pixel (`TestAreaScaleIsAreaWeighted`). Reported coordinates stay in the capture's space, so `x: -1` still clicks the middle of what was found, and `Match found …` logs `template resampled x0.545`. Omitted or 0 means 1:1, exactly as before. A factor outside the plausible band **0.4–2.5** — a typo'd `scale_ref: 68` on a 1080 px capture is x15.9, not a resized mirror — is refused with an error and the step fails immediately (a permanent match error: polling stops rather than burning the timeout), instead of degrading to a quiet 1:1 miss; the matcher's own last line of defence (`checkScale`) additionally refuses any factor outside **0.25–4.0** and any resample that would make the template bigger than the image it is searched in, per axis (the region crop when `region:` narrows the search, the whole capture otherwise). Both the 1:1 and the resampled pass are run and the **better score** acts, so a resample that merely clears the threshold cannot discard a sharper 1:1 match (an exact tie keeps 1:1); the `scale` in the log, the step data and the HTTP response is always the factor of the pass that produced the returned match.

- **`auto_scale: true` finds a crop whose original size you do not know.** `scale_ref` is the exact correction, and it needs a number you may not have: the crop can come from a scaled preview, another monitor, or a mirror that got resized since. With `auto_scale`, the step first matches at 1:1 and at the declared factor, and only if both miss does the matcher re-measure the template at every size of a fixed ladder — x0.5 to x2.0, rungs x1.12 apart — and keep the best (`TestAutoScaleFindsACropOfUnknownSize`, `TestAutoScaleEngineClicksAPlateOfUnknownSize`):

  ```yaml
  image: templates/surprise_button.png
  auto_scale: true        # after a miss: search x0.5..x2.0 and take the best size
  ```

  The size is decided on a coarse grid first and the winner's bracket is then narrowed by golden section at full resolution, because the score curve is steep: on the 0.7x test scene a rung 1% off the true factor still costs several points, and a rung 12% off loses the threshold outright. Cost is ~10 exact passes per probe **on a miss** and nothing on a hit, which is why the exact pass goes first and why a step that never matches is the expensive case. Both `scale_ref` and `auto_scale` are legal together: the declared factor is the first hypothesis and the ladder is the fallback, so a mirror resized off the number the script named keeps working. A `scale_ref` outside the plausible band is still a permanent error and is never swept over. The winning factor is logged (`template resampled x1.404`), returned as `scale`, and a miss reports the size of its closest attempt. Because the sweep maximises the score over size, it also widens the door for a false positive: a state that must stay below the threshold at 1:1 can clear it at another size, so keep the region narrow and prefer `scale_ref` when you know the number.

- **`zen-cap template-check` says why a template missed.** A miss has four causes — wrong size, wrong content, covered by something else, genuinely absent — and the run's log shows one score, which is how a threshold ends up lowered onto the wrong button. The command grabs one frame (no input, no focus change, no pipeline), runs the engine's own matcher over the size band, and prints the curve, the click point, the `scale_ref` worth pinning, and which cause it is. `-cut X,Y,W,H -o templates/x.png` crops the LIVE frame instead, which is the deterministic way to make a template: the crop is then at the capture's scale by construction.

- **Only windows with pixels are candidates, and the largest match wins.** SDL2, GTK and friends map a 1x1 `InputOnly` helper window carrying the same `WM_CLASS` as the real window, and on a display without a window manager (any `Xvfb`) that helper is enumerated *before* the visible one. `window: {class: scrcpy}` therefore resolves by area, not by first match, and `InputOnly` windows are excluded from every listing.
- **A window-scoped run reads the part of the window that is on screen.** X can only return pixels it is displaying: `GetImage` of a rectangle that leaves the visible region is an error, not a partial read (FFmpeg renders it as `failed to read frame: Permission denied`, which is not a permission problem). When the client rectangle does not fit the screen, zen-cap reads the visible part and pastes it into a client-sized canvas, so coordinates keep their meaning; the pixels that are not displayed come back black and nothing drawn there can be found. A window taller than its screen — a portrait phone mirrored into a 1024x768 `Xvfb` — hits this on every frame, and says so once:

```
[Target] window 0x800001 (500x1030, depth 24, InputOutput, map_state 2) at 400,0 on root is
         only partly on screen: reading 500x800 at offset 0,0 of a 500x1030 window; off-screen pixels read as black
```

- **A blind condition is reported as blind.** `if_found` still takes its `else` branch when nothing could be captured (a condition never breaks a run), but the log and the step data say the screen could not be read, rather than implying the target was absent:

```
[Automation] Condition NOT MET (found image): nothing could be read, and all 4 screen capture
             attempt(s) failed (…) — the branch below is taken because the screen was blind,
             not because the target is absent
```

The one place frame (decorated) geometry is still reported is the window-picker API (`pkg/display`), which lists windows the way the user sees them on screen. Those coordinates are for display, not for clicking.

---

## 3. Core Actions

### `wait`
Pauses execution for a specified duration.
```yaml
action: wait
duration: 1.5s  # Supports "ns", "us", "ms", "s", "m", "h" (Go time format)
```

### `click`
Simulates a mouse click at window-relative (or screen) coordinates.
```yaml
action: click
x: 450
y: 320
button: left     # "left", "middle", "right", or a raw X button number (e.g. "8" = browser Back)
clicks: 1        # Press/release pairs at ONE pointer warp: 2 is a real double-click
click_gap: 40ms  # Gap between the repeated presses
no_activate: false
```
Omitting `x`/`y` clicks the last match made by `find_image`/`find_text`/`ocr`/`wait_until`.

`clicks: N` sends N press/release pairs without re-warping between them, which is what
makes the pair a double-click to a fast application instead of two single clicks.

An **HTTP** run raises and activates the run's target window (`_NET_ACTIVE_WINDOW`,
plus a 150 ms settle) before the first press, so `click` in a field followed by `type`
lands where it was aimed. **YAML scripts never do this** — activation is chosen by the
caller, not by an absent step field, so a script written to be focusless stays
focusless. `no_activate: true` switches it off for a single step of an HTTP run.
Focus cannot be *verified* generically (focus-follows-mouse, embedded windows, WMs
without `_NET_ACTIVE_WINDOW`), which is why the engine acts on the assumption instead of
detecting it.

### `move`
Moves the cursor to specific coordinate bounds.
```yaml
action: move
x: 100
y: 200
```

### `hold`
Presses and **keeps the pointer button held down** at a coordinate. Use it
together with `move` and `release` to build drag-and-drop, sliding (e.g.
scrcpy phone screen swipes), and long-press gestures step by step.
```yaml
action: hold
x: 450
y: 320
button: left     # "left", "middle", "right"
```

### `release`
Lets the held pointer button go at a coordinate. Releasing a button that was
never pressed is tolerated. Coordinates are optional — they fall back to the
last-found match position when omitted.
```yaml
action: release
x: 700
y: 500
button: left
```

### `drag`
Performs a full **hold → move → release** gesture in one step: presses the
button at `(x, y)`, moves to `(x2, y2)` along a smooth interpolated path
spread over `duration`, then releases. Ideal for one-shot slides and drags on
any target. When `(x2, y2)` equals `(x, y)` it degrades to a **long press**.
```yaml
action: drag
x: 450
y: 320
x2: 450
y2: 800
button: left
duration: 500ms   # Optional. Default 300ms. Controls path smoothness.
```

**Example — slide an scrcpy phone screen (swipe to the next page):**
```yaml
steps:
  - action: drag
    x: 540
    y: 900
    x2: 540
    y2: 200
    button: left
    duration: 300ms
```

**Example — drag-and-drop an icon:**
```yaml
steps:
  - action: hold
    x: 120
    y: 400
    button: left
  - action: move
    x: 360
    y: 640
  - action: release
    x: 360
    y: 640
    button: left
```

> **Backend notes:** `drag`/`hold`/`release` work on all targets. On X11/VFB
> (including scrcpy) they are injected as native press/motion/release events.
> On ADB they use Android's `input motionevent` (Android 10+). On VNC/WDA they
> use the protocol's button-mask / W3C pointer actions.

### `type`
Simulates focusless text input typing.
```yaml
action: type
text: "admin_login"
delay: 12ms          # Per-key delay
chunk_runes: 200     # Runes per injection batch
```
`chunk_runes` exists because a single `Type` call cannot be interrupted: the run is
cancelled *between* chunks, so a 5000-character paste stops when you ask it to rather
than when it finishes.

### `key`
Simulates special keyboard shortcut keypresses.
```yaml
action: key
keys: "Return"   # Supports single keys (e.g. "Tab", "space") or shortcuts (e.g. "ctrl+shift+t")
```

### `notify`
Triggers native OS notifications via standard desktop notification services.
```yaml
action: notify
title: "Automation Started"
message: "Now executing rewards loop..."
```

### `log`
Logs a message to the application standard output (stdout/stderr) for silent/agent debugging.
```yaml
action: log
message: "Clicking target element..."
# Fallback field:
# text: "Clicking target element..."
```


### `run`
Runs a shell command (the string goes to `bash -c`), waits for it, and reports what
it printed.
```yaml
action: run
command: "adb devices; echo done"
output: devices          # optional variable name for the combined stdout+stderr
timeout: 10s             # default 10s
```
The first 8 KiB of combined stdout and stderr land in the step's
`data.output` (`data.output_truncated` when there was more) and in the `output`
variable if you named one, so a script can read a program's answer without
redirecting it to a file and following up with a `file` step.

The command inherits the *daemon's* environment, including its `DISPLAY`: a
`run` step aimed at a virtual screen has to say so itself, `DISPLAY=:55 scrcpy …`.
Use `launch` to start a program *as the target* — that one honours `display`.

### `clipboard`
Manipulates the system clipboard (copy, clear, and read-back).
```yaml
# Copy text to clipboard
action: clipboard
mode: copy             # Options: "copy", "clear", "read" (or fallback via 'action_type')
text: "Copied value"

# Read text from clipboard into a variable
action: clipboard
mode: read
name: my_variable
```

### `file`
Performs file operations (reading, writing, appending).
```yaml
# Write text to a file (overwrites existing file content)
action: file
mode: write            # Options: "write", "append", "read"
target: "logs.txt"     # Relative to script directory, or absolute path
text: "Initialized log file\n"

# Append text to a file
action: file
mode: append
target: "logs.txt"
text: "Append this log message\n"

# Read file contents into a variable
action: file
mode: read
target: "logs.txt"
name: file_contents
```

### `window`
Manages native OS window state, stack placement, and geometry coordinates focuslessly.
```yaml
action: window
mode: activate         # Options: "activate", "close", "minimize", "maximize", "fullscreen", "restore", "raise", "lower", "geometry"
window:                # Optional target filter (defaults to current window context)
  title: "VLC media player"
```
For `geometry` mode, window position and dimensions are adjusted (omitted coordinates retain original window values). `x`/`y` address the **client area** origin — the same `(0, 0)` the screenshots of that window start from, so the value can be used as a click origin without conversion. `offset_x`/`offset_y` are the target width and height.
```yaml
action: window
mode: geometry
x: 100                 # Target X position of the client area (variables supported)
y: 150                 # Target Y position of the client area
offset_x: 800          # Target width
offset_y: 600          # Target height
```

**Requests are verified, and a refusal is an error.** A window manager is free to ignore, clamp or adjust any of these requests, and it used to be able to do so silently. The action now reads the answer back from the X server and fails when the window did not end up where it was asked to:

| `mode` | what is verified | typical failure text |
|--------|------------------|----------------------|
| `minimize` | the window actually left the screen (frame unmapped, or `_NET_WM_STATE_HIDDEN`) | `did not become off screen (iconified or unmapped) … the window manager ignored the request` |
| `fullscreen` | `_NET_WM_STATE` really contains `_NET_WM_STATE_FULLSCREEN` (maximized is cleared first, because a maximized window keeps its work-area constraint) | `did not enter _NET_WM_STATE_FULLSCREEN …` |
| `maximize` / `restore` | the state atom, and that the window is viewable again | as above |
| `geometry` | the client rectangle the window manager applied (±2 px, 1 s budget) | `did not reach geometry 800x600+100+150 within 1s (still 1707x960+64+64) …` |

Two consequences for scripts:

- Requests outside the 16-bit geometry range (a position beyond ±32767, or a size beyond 65535) are **rejected before anything is sent**. X encodes window geometry in 16 bits, so such a request used to wrap around into a tiny or misplaced window.
- A `minimize` on a window manager that does not iconify (some tiling WMs) now reports an error instead of succeeding. Guard it with `when:`/`if_window` or accept the failure.

Under a window manager there is no way to force a managed window's geometry, so `geometry` asks politely via `_NET_MOVERESIZE_WINDOW` and then measures what happened. With no window manager at all (a bare `Xvfb`, or an `override_redirect` window) it configures the window directly, which is what makes headless runs deterministic.

### `scroll`
Sends wheel-button clicks at one point.
```yaml
action: scroll
direction: down      # "up", "down", "left", "right"
amount: 3            # Wheel ticks; default 3, clamped to 50
x: 640               # Optional; default: the last match, else the centre of the capture
y: 400
```
`amount` is a tick count, not a distance: how far a tick scrolls is the scrolled
widget's decision, not the engine's. An unknown `direction` is an error, so a typo
never becomes a silent no-op.

### `screenshot`
Writes one capture of the run's target to disk.
```yaml
action: screenshot
output: "state/after.png"   # Under output_dir, or an absolute path (`ocr`/`if_found` resolve against the script directory; a capture is machine output, not a script asset)
region: "0,0,800,600"       # Optional crop, resolved against the captured image
inline: true                # Also hand the PNG back as base64 (capped by api_max_inline_bytes)
```
The step's `data` is `{path, width, height, bytes}`. The capture writes no pipeline side
effects — no clipboard copy, no upload, no overlay (see `ZEN_CAP_SERVER_API.md`); from
YAML it is equally inert.

With `inline: true` the data also carries `encoding: base64` and the image itself, which is
what lets a script look at a frame without a file round trip — the same thing
`POST /automation/screenshot` does with `"inline": true`. Past `api_max_inline_bytes` the
step still succeeds and says `"truncated": true`, and the file at `path` is complete.

The run trace is also bounded in **bytes** (16 MiB per run, next to the 4096-entry cap):
inline images are kept in the trace until that budget is spent, and afterwards the trace
entry keeps the step's `path`, `width`, `height`, `bytes` plus `data_dropped_bytes` (the
size of the base64 that was dropped) instead of the image. A one-shot `exec` with a few
inline shots therefore still returns the images; a `loop forever` with `inline: true`
cannot accumulate them (measured: 11.2 MB of base64 per step × 4096 entries = 45.8 GB
retained). The file at `path` is always complete.

### `wait_until`
Blocks on a condition, so a script waits for a state instead of guessing a duration.
```yaml
action: wait_until
wait_for: window       # "window", "window_gone", "image", "text", "pixel"
window:                # for window / window_gone; omit to reuse the script's
  title: "Preview"     # own selector (one place to change, no drift)
timeout: 10s           # default 10s
```
| `wait_for` | also needs | succeeds when |
|------------|----------|---------------|
| `window` | `window:` (default: the script's own `window:` selector) | a window matches |
| `window_gone` | `window:` (same default) | no window matches any more |
| `image` | `image:` (template), optional `confidence:` (0.9), `region:`, `scale_ref:` | the template is on screen |
| `text` | `text:` (or `target:`), optional `language:`/`model:`/`region:` | OCR reads the string |
| `pixel` | `x:`, `y:`, `color:` (`#rrggbb`), optional `tolerance:` | the pixel matches |

`target:` is accepted as the alias for `image` / `text`, whichever `wait_for` names (the same
alias `ocr` documents for its `text`) — `wait_for: image, target: tpl.png` waits like `image: tpl.png`.

> **A template must match the state worth acting on — not just something stable-looking.**
> Two exhibit crops of the same claim plate live under `docs/examples/` (they document,
> they are not referenced by any script), and both frames are committed under
> `pkg/automation/testdata/` — every margin below is re-measured by
> `TestDocScaleMarginsAreReproducible` against those exact bytes.
> `save_ready_label.png` (the "Nhấn để nhận" label, 96x20) scores **0.98** on the claimable
> frame and **0.70** once the plate reads "Xem 10 mins để nhận"; `save_unfinished_reward.png`
> (that second label) scores **1.00** on its own frame and **0.70** on the claimable one.
> Neither crosses the 0.85 threshold in the wrong state — but that is the *entire* safety
> margin: ~0.15 of score, one threshold edit away from a bot that taps a finished plate,
> and a tap on the wrong plate leaves the live stream and lands on the reward collection
> page — acting when it should have waited is worse than doing nothing. What the live bot
> uses instead (`save_december_crop.png`) separates the states by **0.91 vs 0.70** on the
> same two frames, because its crop contains the state's *whole* label, not a fragment
> shared by both. The crop that works is the one that appears only in the state to act in,
> and it is expected to miss most of the time. (Digits, timers, clocks and avatars are the
> other classic way a template goes blind on its own; none of the committed crops contains
> any — a counter crop is easy to describe and hard to defend.)
>
> Size matters the same way: a template belongs to the window geometry it was cut for, and
> thin text at 1 pixel high is mostly video-compression artefacts, so include some stable
> surrounding area rather than tracing the glyphs.

On success the match coordinates are recorded exactly as `find_image`/`find_text`
records them, and `data` carries them. On failure the message names both halves of
the mismatch — what was wanted, and what was actually seen — because over HTTP that
string is the whole diagnostic. Every condition is bounded by `timeout` *and* by the
run's own deadline, and a capture that has started failing (a window that died) cannot
outrun either.

### `window_state`
Reads a window back from the X server: the client rectangle, the map state and the
`_NET_WM_STATE` atoms.
```yaml
action: window_state
window:                # Optional; defaults to the run's own window
  class: "firefox"
```
Use it after a `window` mutation to learn whether the window manager *obeyed*, rather
than whether the request was sent — `window` modes already verify, but this is how a
script asserts the state it expects.

### `stop`
Terminates the script execution prematurely with a success status.
```yaml
action: stop
message: "Execution successfully finished early"
```
In a restarting run (`automation-run --loop`, `POST /automation/run {"loop":true}`) it ends
the *loop*, not just the round: it is how a script says "done for today" and the bot
exits 0 instead of starting another round. `stop` inside a `loop`/`if_found` body ends the
round like anywhere else — only a top-level `stop` is the script's last word.

### `ocr`
Performs OCR to find a target text substring on the active window or screen, saves the cropped bounding box (textbox) to the specified output file, and optionally triggers click/move actions on it.
```yaml
action: ocr
text: "Play"                  # Target text substring to locate (or 'target' / 'find')
output: "templates/play.png"  # Optional path to save the cropped textbox image to
region: "BL"                 # Optional region search bounds (e.g. "TL", "BL", "x,y,w,h")
language: "ja"               # Optional language override (e.g. "ja", "ch", "en")
model: "ja"                  # Optional OCR model identifier override
timeout: 5s                  # Max wait time for the text to appear
then: click                  # Optional action to execute if found: "click", "move", "none"
button: left                 # Optional mouse button for click action
offset_x: 10                 # Optional horizontal click offset
offset_y: 5                  # Optional vertical click offset
```

---

## 4. Control Flow & Branching

### `loop`
Repeats a sequence of nested steps. Loops can be nested infinitely.
```yaml
action: loop
count: 5
steps:
  - action: click
    x: 150
    y: 200
  - action: wait
    duration: 500ms
```

For a bot that runs until it is stopped, use `forever` instead of guessing a count.
`Ctrl+C` on `zen-cap automation-run`, or `POST /automation/abort`, ends it between
steps; the iteration trace is throttled to one line per 20 iterations so an
overnight run does not fill a terminal.

```yaml
action: loop
forever: true          # counts are ignored
steps:
  - action: if_found
    ...
```
Over HTTP the run is still bounded by `api_max_run_duration_seconds`, so a
`forever` loop ends at the ceiling instead of holding the pointer forever.

### `if_found` (Conditionals)
Performs vision-based search queries on the targeted window (or screen) and branches execution based on existence.

**Example 1: Image Template Matching (`type: image`)**
```yaml
action: if_found
type: image                  # Options: "image", "text", "ocr"
target: "templates/play.png" # Path to template image
region: "BL"                 # Optional search bounds: e.g. "x,y,w,h" OR quick-dirty templates:
                             # "TL" (Top Left), "TR" (Top Right), "BL" (Bottom Left), "BR" (Bottom Right)
                             # "HL" (Left Half), "HR" (Right Half), "HT" (Top Half), "HB" (Bottom Half)
similarity: 0.85             # Visual threshold (0.0 to 1.0)
scale_ref: 682               # Width of the capture this template was cut from, so the
                             # matcher resamples it to the size being looked at (0/omitted = 1:1)
wait_timeout: 5s             # Max wait time for element to appear
steps:
  - action: click            # Executes if target is found
    x: -1                    # -1 means auto-click the detected target center!
    y: -1
    button: left
else:
  - action: notify           # Executes if target is not found
    title: "Not Found"
    message: "Could not find play button"
```

**Example 2: OCR Text Matching (`type: ocr` or `type: text`)**
```yaml
action: if_found
type: ocr                     # Options: "image", "text", "ocr"
target: "target text"        # Target text substring
region: "BL"                 # Optional search bounds
similarity: 0.85             # Visual threshold
language: "ja"               # OCR specific: language code (e.g., "ch", "en", "ja", "ko")
model: "ja"                  # OCR specific: model selector
output: "cropped_textbox.png"# OCR specific: Path to save the cropped textbox image if found
wait_timeout: 5s             # Max wait time for element to appear
steps:
  - action: click            # Executes if target is found
    x: -1                    # -1 means auto-click the detected target center!
    y: -1
    button: left
else:
  - action: notify           # Executes if target is not found
    title: "Not Found"
    message: "Could not find text"
```

### `if_pixel` (Pixel Color Check)
Samples the color at a coordinate on the targeted window (or screen) and checks it against a target hex color within a tolerance threshold.

```yaml
action: if_pixel
x: 450                         # X coordinate (variables/expressions supported)
y: 320                         # Y coordinate
color: "#FF0000"               # Target hex color (starts with #)
tolerance: 10                  # Allowed RGB channel difference (0 to 255)
steps:
  - action: log
    message: "Red pixel detected!"
else:
  - action: log
    message: "Color mismatched."
```

### `if_window` (Window Condition Check)
Checks if a window matching title/class exists, waits for it, and branches execution.

```yaml
action: if_window
mode: exists                   # Options: "exists" (or "present"), "absent" (or "not_exists")
window:
  title: "Firefox"             # Substring to match window title
  class: "firefox"             # Substring to match window class
wait_timeout: "5s"             # Maximum time to wait for condition to be met (Go duration format)
steps:
  - action: log
    message: "Firefox detected, performing tasks..."
else:
  - action: log
    message: "Firefox was not found."
```

---

## 5. Vision Engine Mechanics

### Image Template Matching (`type: image`)
- Two terms are combined into the score the step threshold is compared against:
  1. **Colour** — Sum of Absolute Differences (SAD) between the template and the
     candidate patch, mapped to `1 - SAD / (255*3*N)`. Answers *how close are the
     pixels*.
  2. **Correlation** — zero-mean normalised cross-correlation over the same
     pixels, kept between `corrZero` (rejected) and `corrFull` (passes the colour
     score through, with half the colour score kept at zero correlation). Answers
     *is this the same picture*.
- Why both: colour alone rates a flat dark panel as a good match for a small dark
  glyph (measured 0.914, above the 0.90 default). With correlation the same
  comparison scores ~0.47, while the real glyph still scores 1.000 and a copy
  shifted by +10 brightness scores 0.945. Thresholds written against the old
  colour-only score therefore still work; false positives on flat areas do not.
- A template with no structure (per-channel stddev < 4, e.g. a solid colour)
  cannot be correlated and keeps the colour-only score. The run logs a warning
  when such a template matches, because nothing can tell "found it" from "found
  the same colour".
- The trace always names both terms, on a hit and on a miss:
  `Match found at (236, 630) score 1.0000 (colour 1.0000, correlation 1.0000)` /
  `closest was (147, 542) score 0.4718: colour 0.9435, correlation 0.0000, threshold 0.85`.
- The match lands in the step's `data` (and therefore in the HTTP response): `find_image`
  and the `if_found` image branch record `{x, y, confidence, correlation, scale}`,
  `wait_until: image` records `{x, y, confidence, scale}`. `scale` is the factor of the
  pass that produced the match — `1` for the 1:1 pass, `captured width / scale_ref` for
  the resampled one — so "at what size did it match" is machine-readable, not only in
  the log line.
- Automatically handles downsampling (step 3 above 500 px) and early-exit
  thresholds to ensure high-performance evaluations; the best 16 distinct coarse
  positions are re-scored locally, so a coarse grid still lands on the exact pixel.
- Paths are resolved relative to the script's directory.

### Threshold field names
`confidence` and `similarity` are the same setting; `confidence` wins if both are
present. Both were accepted silently-by-the-parser or documented respectively
until both became real fields — a script that set `similarity: 0.75` used to run
at the 0.90 default.

### OCR Substring Finding (`type: text` or `type: ocr`)
- Communicates natively with the local `zen-lights` PaddleOCR server (`http://localhost:8765/recognize` or `/ocr`).
- Extracts precise bounding-boxes (`Bounds`) matching substrings.
- Supports coordinates re-mapping: automatically converts text coordinates into focusless mouse clicks.
- Supports step-level `language` and `model` overrides.
- Supports cropping and saving the matched bounding-box image to the file specified in the `output` field for hybrid workflow integration (e.g. `output: "textbox.png"`).

---

## 6. Advanced Scripting Extensions

Zen-Cap includes a powerful declarative scripting layer to handle dynamic state, conditional logic, and reusable code blocks without requiring external scripting dependencies.

### Variables & Expressions (`action: var`)
Variables are stored in a persistent execution scope and can be set, updated, and interpolated dynamically using the `${variable_name}` syntax.

#### Setting Variables
Use the `var` action to assign or calculate values:
```yaml
action: var
name: counter
value: 0
```

#### Math & Arithmetic
Basic binary arithmetic operations (`+`, `-`, `*`, `/`) are supported:
```yaml
action: var
name: counter
value: "${counter} + 1"
```

#### String Interpolation
Variables can be embedded within string parameters and are automatically resolved prior to step execution:
```yaml
action: log
message: "Current loop iteration is ${counter}"
```

#### Dotted Path Navigation
For structured outputs, nested fields can be traversed using dotted path notation:
```yaml
action: var
name: ocr_x
value: "${last.ocr.bounds.Min.X}"
```

### Conditional Execution (`when` filter)
Any automation action can include a `when` clause. The step will only execute if the condition evaluates to `true`.
```yaml
action: click
x: 100
y: 200
when: "${counter} < 5"
```
Supported operators: `<=`, `>=`, `==`, `!=`, `<`, `>` for numbers, booleans, and strings.

### Disabling a step (`enabled`)
Any step can carry `enabled: false` to make the engine skip it without running it — the persistent form of the editor's checkbox, off in the *script* rather than off in the variable state (that is what `when` is for). An absent key means enabled, so existing scripts are unaffected.
```yaml
- action: click
  x: 100
  y: 200
  enabled: false   # skipped: the engine logs "Skipping step click (enabled: false)" and moves on
```
This applies to **both transports**: YAML scripts and `POST /automation/exec` / `/automation/run` request bodies honour it alike (`GET /automation/actions` advertises the field). Note the two documented consequences: a disabled step keeps its `label`, so a `goto` to it still resolves and resumes at the *next* step; and the run trace records the skipped step as a success, exactly as the `when` skip does today.

### Step comments (`comment`)
Any step can carry `comment:` — an authoring note the editor shows and the engine ignores.
It is the clean alternative to a `#` block above the step: the note lives inside the step's own mapping, so it travels WITH the step through reorder and delete, where a head comment stays glued to the position.
The autopad sequence row shows the comment's first line (flattened) in place of the catalog sentence, and hovering the row opens a card that renders the rest.
```yaml
- action: wait
  duration: 5s
  comment: |
    Why we wait:
    - scrcpy needs a moment to settle
    - measured: **5s** is enough
```
Multi-line values are written back as YAML literal blocks (`comment: |-`), and the viewer renders a small markdown subset: `#` headings, `-`/`*`/`1.` lists, `>` quotes, `**bold**`, `` `code` ``, `[label](url)`.
The engine never reads the field, which means a note may quote a `${placeholder}` as prose without the linter refusing it.

### Control Flow Jumps (`label` and `goto`)
You can define custom execution labels and jump to them conditionally or unconditionally, enabling loops, retries, and custom branches.

```yaml
steps:
  - label: retry_start
    action: log
    message: "Attempting task..."

  - action: if_found
    type: image
    target: "success.png"
    wait_timeout: "2s"
    steps:
      - action: goto
        target: success_done
    else:
      - action: var
        name: retries
        value: "${retries} + 1"
      - action: goto
        target: retry_start
        when: "${retries} < 3"

  - label: success_done
    action: notify
    title: "Success"
    message: "Task completed successfully"
```

### Reusable Functions (`functions` & `action: call`)
Procedures can be defined under the top-level `functions` block and called via `action: call`. Parameters passed via `args` shadow variables within the function's scope but restore their caller-level state when the procedure finishes.

```yaml
name: "Reusable Procedure Example"
functions:
  click_target:
    steps:
      - action: log
        message: "Clicking target text: ${target_text}"
      - action: if_found
        type: ocr
        target: "${target_text}"
        steps:
          - action: click
            x: -1
            y: -1

steps:
  - action: call
    target: click_target
    args:
      target_text: "Submit"
```
---

## 7. Running a script from the shell

`zen-cap windows` lists what a script could address — the same listing function as
`GET /automation/windows` (`automation.ListWindows`) and the same facts: `has_pixels`
(the PIXELS column), `depth`, `fully_visible` (VISIBLE), `map_state` (MAP_STATE — a
state string, not a flag; `-all` switches to `ListWindowsIncludingUnmapped`, which also
answers with the minimized windows the API never lists). `-class`/`-title` combine as an
AND (two flags, two constraints — unlike the selector's class-OR-title rule), and a
filter that matches nothing exits non-zero:

```
zen-cap windows -display :55
zen-cap windows -class scrcpy -json
zen-cap windows -all            # include unmapped (minimized) windows
```

`zen-cap template-check` diagnoses one template against one live frame — the sizes it was
tried at, the score of each, where a click would land, and the `scale_ref` to pin. Pixels
only: no click, no key, no focus change, no pipeline (no clipboard, no upload, no
notification). `--cut X,Y,W,H -o PATH` writes a crop of the live frame as a template, so a
crop can never be at the wrong scale:

```bash
zen-cap template-check templates/save_december_crop.png -d :55 -class scrcpy -region TR
zen-cap template-check crop.png -d :55 -scale-ref 682 -similarity 0.85   # the size a wrong scale_ref implies
zen-cap template-check -cut 330,100,110,42 -o automations/templates/plate.png -d :55 -class scrcpy
```

Exit status is non-zero when the crop was not found, so a wrapper can refuse to start a
bot on a template that does not match.

The capture side of that loop is `au_check` (in `../zen-bashrc/src/32_automation.sh`), which
grabs the mirror window's CLIENT rectangle — the pixels a window-scoped run captures — and
shows it unscaled. A region crop dragged over it is therefore at capture scale, and matches
with no `scale_ref` and no size search. `au_tpl <crop.png>` is the same command with `:55`
and `scrcpy` filled in. Two things break that agreement, and both say so: `au_check 55
full` (the whole virtual screen, scaled to fit the desktop: the note names the factor) and a
mirror resized after the crop was cut (`auto_scale: true` searches for it again).

`zen-cap automation-run` executes one script with no picker GUI, which is what a
wrapper (or a systemd unit) needs for an unattended bot:

```bash
zen-cap automation-run Auto_Save_Shopee                  # by name, or by file stem
zen-cap automation-run ./automations/Auto_Save_Shopee.yaml
zen-cap automation-run Auto_Save_Shopee --display :55    # a virtual X screen
zen-cap automation-run Auto_Save_Shopee --class scrcpy --loop
zen-cap automation-run Auto_Save_Shopee --display :55 --timeout 90s   # ceiling per round
zen-cap automation-run Auto_Save_Shopee --between 20s --loop          # pause between rounds
zen-cap automation-run Auto_Save_Shopee --dry-run                     # resolve and validate, run nothing
zen-cap automation-run Image_Clicker_Example --quiet     # outcome only, no step trace

zen-cap automation-list                                  # what exists, and would it run
zen-cap automation-list -valid                            # only the ones that would run
zen-cap automation-list -json                             # same data as GET /automation/scripts
```

| flag | meaning |
|---|---|
| `--display` | X display to drive (default `$DISPLAY`), overrides `target.display` |
| `--title` / `--class` | override the script's window selector |
| `--loop` | restart the script when it ends *or fails*, `--between` apart (default 5 s, floor 100 ms, negative refused) — a disappeared scrcpy window retries instead of ending the bot. Not forever-retry: 5 rounds in a row that each fail in under 1 s end the loop (`automation.RunRepeated`'s runaway guard; window-not-found rounds are exempt, see `ZEN_CAP_SERVER_API.md`) |
| `--between` | with `--loop`: the pause before a restart (default `5s`, floored at 100 ms, negative refused) |
| `--timeout` | ceiling for **one round** (`0` = none, the historical behaviour); a round that hits it is reported as `timeout`, not as an abort |
| `--dry-run` | resolve and validate the script, print what would run, and stop: no display, no input |
| `--quiet` | suppress the step trace; errors and the run outcome are still printed |

A step that fails **aborts the round**, exactly as it always did through the picker:
`automation-run` passes `StopOnError: true`, so a `find_image` that cannot find its
template is not followed by the next step's click. The round is then reported once — for
a one-shot run by the command's exit status, for a `--loop` run by the round line, which
also says when the next round starts. A round that ends with `action: stop` ends the loop.

`Ctrl+C`/`SIGTERM` aborts the current step, releases the pointer buttons and exits
0; a second signal exits at once. Relative template paths resolve against the
script's own directory, so a YAML outside `automations/` must name `../…`.

`zen-cap automation-list` shows every stored script **including the ones that would not
run**, each with the reason in its `VALID` column — a listing that hid broken files would
hide the one file the caller is looking for. `-valid` narrows it to the runnable ones,
`-json` prints the same selection as the table, and `-all` (which used to be the flag that
included invalid scripts) is now the default and is kept so existing wrappers keep working.

The shell wrapper in `zen-bashrc` (`au_save`) uses this: it starts Xvfb + scrcpy
like `au_run` does, then hands over to the YAML.

## 8. Over HTTP

Everything in this document is also reachable without a YAML file: the daemon exposes
the same step vocabulary at `POST /automation/exec`, where `steps` is exactly the step
object described above. Full wire format, error codes, the read endpoints
(`/automation/actions`, `/automation/windows`, `/automation/window`,
`/automation/state`, `/automation/abort`) and the security notes live in
**[`ZEN_CAP_SERVER_API.md`](ZEN_CAP_SERVER_API.md)**; `GET /automation/actions` is the
machine-readable version of this specification, generated from the engine's own
dispatch table.

One behavioural difference matters, and it is the only one:

> **Variables do not survive a request.** Within one `POST /automation/exec`, `${name}`,
> `loop`, `if_found`, `var` and `call` behave exactly as in a script. Across requests
> there is no server state: the response returns the run's `variables`, and the next
> request sends them back in `vars`. There is deliberately no session registry, no TTL
> and nothing to expire — which is also why restarting the daemon mid-loop is harmless.

Two smaller things worth knowing before writing an agent:

- **Requests are serialised, not concurrent.** One run may inject input at a time, and
  a queued request that runs out of time is answered `429 busy_timeout`. This is not a
  limitation to work around: XTEST drives the single global pointer, so two "parallel"
  runs would interleave into garbage gestures.
- **A run has a hard ceiling** (`api_max_run_duration_seconds`, default 60 s), and a
  cancelled or timed-out run force-releases the pointer buttons before responding, so
  `loop: count: 1000000` cannot hold the desktop hostage.

Actions that produce no X input (`screenshot`, `window_state`, `file`, `clipboard`,
`run`) are still accepted when `deny_api_input` is set; see the security section of
`ZEN_CAP_SERVER_API.md` for what that implies.
