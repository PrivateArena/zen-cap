Autobox - automation sandbox is an utility program for testing zen-cap's automation capabiltities, it's designed to work greate with Xvfb to be able to test without annoyance to main desktop.

Here is the architectural plan for the **Gio Automation Test Board**.

---

## Architecture Overview

The application runs two concurrent loops sharing a thread-safe state store (`sync.RWMutex`):

1. **Gio UI Loop (Main Thread):** Renders pinned textures, draws coordinate crosshairs, paints click/drag telemetry overlays, and captures pointer/keyboard events.
2. **Control & Telemetry HTTP Server (Background Goroutine):** Listens on `localhost:<port>` (e.g., `:8085`) so your automation suite or AI agent can programmatically place targets, reset the board, and query exact hit results.

```
[Automation / AI Agent]
   │  ├── 1. POST /targets (Pin button.png at x:300, y:400)
   │  ├── 2. [Performs Vision Search & OS Click/Drag]
   │  └── 3. GET /events/last ──► Returns { "hit": true, "target_id": "btn_1", "offset": [2, -1] }
   ▼
[Go-Gio Binary]
   ├── HTTP API Server (net/http) ◄──► [Thread-Safe Board State] ◄──► Gio Render & Input Loop

```

---

## Core Data Models

Keeping the state model minimal makes both rendering and JSON serialization straightforward:

* **PinnedTarget:**
* `ID` (`string`): e.g., `"scrcpy_frame"` or `"login_btn"`
* `ImagePath` / `Base64` (`string`): Source image (e.g., a small button sprite or an entire `scrcpy` screenshot).
* `Position` (`image.Point`): Top-left `(X, Y)` coordinate on the canvas.
* `Scale` (`float32`): Default `1.0` (useful for testing template matching under DPI/size variations).
* `Hitboxes` (`[]TargetZone`): Optional sub-regions inside the pinned image. *Crucial for full-window mockups*: if you pin a full `scrcpy` screenshot, you can define a clickable zone specifically over the "Settings" icon inside that screenshot.


* **RecordedAction:**
* `Type` (`string`): `"click"`, `"right_click"`, `"double_click"`, `"drag"`, `"scroll"`, `"key"`.
* `StartPos` / `EndPos` (`image.Point`): Coordinates relative to the window (plus screen-space coordinates if needed).
* `DurationMs` (`int64`): Time between `Press` and `Release` (verifies smooth drag interpolation vs. instant jump).
* `HitTargetID` (`string`): ID of the target/zone that caught the event (empty if missed).
* `OffsetFromCenter` (`image.Point`): Exact pixel delta `(dx, dy)` from the target's center—great for scoring vision accuracy.
* `Timestamp` (`time.Time`)



---

## Implementation Phases

### Phase 1: Project Setup & Gio Window Canvas

* Initialize Go module with `gioui.org` (`app`, `op`, `layout`, `f32`, `io/pointer`, `io/key`, `op/paint`, `op/clip`).
* Set up a clean, resizable window with a subtle background grid (e.g., 50px faint grid lines) so coordinate spaces are visually readable at a glance.
* **CLI Flags:** `--port 8085`, `--width 1280`, `--height 800`, `--always-on-top` (if supported/needed), `--image <initial.png>`.

### Phase 2: Image Pinning & Sub-Target Support

* Decode PNG/JPEG assets into `image.Image` and cache them as `paint.ImageOp` textures so Gio renders them at 60+ FPS with zero per-frame allocation.
* Support **two pinning modes**:
1. **Sprite Mode:** Pin a small button/icon at `(x, y)`. Its entire bounding box acts as the hit target.
2. **Mock Window Mode (e.g., `scrcpy`):** Pin a full application screenshot at `(0, 0)` (or centered), and register specific named sub-rectangles (`TargetZone`) over UI elements inside the screenshot.


* Allow dragging pinned images manually with the mouse while holding `Alt`/`Ctrl` (so normal left-clicks always count as test clicks).

### Phase 3: Input Capture & Visual Telemetry Overlay

Attach a `pointer.InputOp` across the entire root canvas (`clip.Rect{Max: gtx.Constraints.Max}`) to capture raw pointer events:

* **Click / Tap (`pointer.Press` + `pointer.Release` within threshold):**
* Paint a **red circle** (`#EF4444`) at the exact click coordinate (or **green** `#22C55E` if it landed inside an active target zone).
* Draw a small crosshair at the exact pixel center and an optional coordinate label `(x, y)`.


* **Drag & Drop (`pointer.Drag` distance > threshold):**
* Draw a **red vector line** from `StartPos` to `EndPos` with a directional arrowhead at the drop point.
* Optionally render faint dots along the intermediate `pointer.Move` points so you can visually inspect the mouse movement curve/easing.


* **Keyboard & Scroll HUD:**
* Render a translucent status pill in the bottom-right corner displaying the last received keystroke, modifier combo, or scroll delta.



### Phase 4: Local HTTP API (Source of Truth for Agents)

Implement clean, standard-library REST endpoints returning JSON:

| Method | Endpoint | Purpose |
| --- | --- | --- |
| `POST` | `/reset` | Clears all painted dots, drag lines, and event logs (also bound to `Esc` or `R` key). |
| `POST` | `/targets` | Pins an image (by file path or base64) at `(x, y)` with optional scale and named hit zones. |
| `DELETE` | `/targets/{id}` | Removes a pinned image. |
| `GET` | `/events` | Returns all recorded clicks, drags, and key events since the last reset. |
| `GET` | `/events/last` | Returns the most recent action with `hit`, `target_id`, `zone_id`, and `offset_from_center`. |
| `GET` | `/screenshot` | Exports the current annotated board (including red dots/lines) as a PNG for failure artifacts. |

*(Note: Whenever an HTTP endpoint mutates board state, call `window.Invalidate()` so Gio immediately repaints the window).*

---

## Suggested Directory Structure

```text
testboard/
├── go.mod
├── main.go              # CLI flags, startup, spawns HTTP server + app.Main()
├── state/
│   └── board.go         # Thread-safe state, hit-testing logic, event history
├── ui/
│   ├── window.go        # Gio event loop, pointer/key handlers
│   └── canvas.go        # Drawing grid, pinned images, red dots, drag arrows, HUD
└── api/
    └── server.go        # net/http handlers for agent assertions & setup

```

---

## Key Gio Gotchas to Keep in Mind

1. **DPI Scaling (`gtx.Metric.PxPerDp`):** Gio distinguishes between device-independent pixels (`Dp`) and physical pixels (`Px`). For screen automation testing, **always work in physical pixels (`Px`)** for image sizing and pointer coordinates so coordinates match what OS screenshot tools (`scrcpy`, `mss`, `BitBlt`) see 1:1.
2. **Thread-Safe Invalidation:** When the HTTP server updates a pinned image or clears the canvas, call `w.Invalidate()` on the `app.Window` instance so Gio wakes up and renders the update even when the mouse isn't moving.

If this plan aligns with what you want, we can start writing the actual Go code—either as a clean multi-file project or a single-file MVP to get a working window + HTTP API running right away. Which would you prefer?