# Zen-Cap Desktop Automation Architecture Overview

Zen-Cap contains a native, YAML-based focusless automation engine that drives GUI actions without stealing keyboard/mouse focus. Below is the structural layout, component maps, and integration details.

---

## 1. File Structure

The runtime lives in `pkg/automation/`; the **script language** it executes lives in `pkg/autodsl/`
(nested Go module `autodsl`, pure Go + `yaml.v3`, shared with `cmd/autopad` and `cmd/autobox`). The
two are not self-contained separately: `pkg/automation` aliases the DSL's types
(`pkg/automation/types.go` is now `type Step = autodsl.Step`, …) and delegates its catalog, validation
and script listing to it.

- **`pkg/autodsl/`** — the script language: types, catalog, validation, lint, node-preserving editing.
  - **`types.go`** — `Script`, `Step`, `WindowTarget`, `TargetConfig` and their yaml/json tags, moved
    out of `pkg/automation` (`ExecContext` stayed there: `pkg/automation/actions.go:30` holds the runtime
    target). Also `Step.IsEnabled()` and `Step.MatchThreshold()`.
  - **`catalog.go`** — the 29-action contract (`Catalog()`, `ActionSpec`, `FieldSpec`, `Category`). It is
    the same table `GET /automation/actions` answers with and the table `cmd/autopad` renders its forms
    from, so a field is documented once or not at all (`TestCatalogDocumentsEveryFieldTheActionReads`).
  - **`consts.go`** — every numeric bound, including **both** scale bands: `PlausibleScaleMin/Max`
    (0.4–2.5, the step band `templateScale` enforces) and `MaxScaleFactor` (4.0, the resample band
    `finder.checkScale` enforces).
  - **`validate.go`** / **`keys.go`** / **`lint.go`** / **`diag.go`** — errors in the historical order
    (that order is the wire contract), the node-tree key check that catches a `similarty:` typo the
    decoder drops, the authoring lint (an Error only where the engine refuses), and the structured
    finding with `Ref`/`Path`/`Line`.
  - **`source.go`** / **`ref.go`** — comment-preserving `yaml.Node` editing (what the GUI writes), and the
    positional `Ref` that addresses a step in a format with no ids.
  - **`scripts.go`** / **`region.go`** / **`bounds.go`** / **`scalecheck.go`** / **`interp.go`** /
    **`step_fields.go`** — the bounded script reader the CLI and the GUI share, the `region:` syntax,
    the `target:` bounds, the scale verdict proven against the engine, the `${name}` field set, and the
    only text→node path.
- **`pkg/automation/`** — the runtime.
  - **`types.go`** — alias shim to `autodsl` (`type Step = autodsl.Step`); the structs themselves moved, so
    a field added there is added once and is visible to the engine, the HTTP API and the editor alike.

- **`pkg/automation/manager.go`**
  - Implements folder-based storage (`automation_bank`).
  - Scans files inside `automations/` and parses individual `.yaml` / `.yml` scripts.
  - Automatically seeds `automations/Example_Reward_Clicker.yaml` on first startup.
  - Features real-time disk polling and thread-safe hot-reloading using `sync.RWMutex`.

- **`pkg/automation/engine.go`**
  - The core orchestrator.
  - Spawns the execution stack (`RunScript`), manages contexts, and translates relative windows using native X11 window listing (EWMH/ICCCM).

- **`pkg/automation/actions.go`**
  - Implements the dispatch engine.
  - Simulates keyboard keypresses, typing, clicks, clipboard, command execution, and notification routing.
  - Translates visual matches dynamically.

- **`pkg/automation/finder.go`**
  - Vision system.
  - Implements Sum of Absolute Differences (SAD) pixel template matching.
  - Integrates OCR substring text finding by querying `zen-lights` PaddleOCR JSON bounds.

- **`pkg/automation/picker.go`**
  - The native X11 select GUI.
  - Implements custom `override_redirect` floaters, double-buffered screen rendering to eliminate flicker, scroll mechanics, and key navigation maps.

- **`cmd/autopad/`** — the desktop editor for `automations/*.yaml` (nested module, Gio). It is an editor
  only: it validates and writes YAML, and injects no input, grabs no screen and runs no script.
  - **`project/`** — no Gio: workspace discovery, the open `Document` (node tree + diagnostics + atomic
    save + undo stack), template inspection.
  - **`ui/`** — palette, sequence (checkbox / reorder / delete), the generated property form, the scale
    card, the Problems dock, the source mirror, the script-level (`name` / `window` / `target`) pane.
  - **`pad.sh`** — build / run / test / vet / tidy / selftest / help; `cmd/autopad/README.md` is the
    operator contract, `ARCHITECTURE_PLAN_autopad-gui-script-editor.md` the rationale.

### Read triggers

| If you need to... | Open these files |
|---|---|
| Change the automation YAML contract | `pkg/autodsl/types.go` (the fields), `pkg/autodsl/catalog.go` (what each action documents), `pkg/autodsl/validate.go` + `keys.go` (what is refused), then re-baseline via `pkg/automation/catalog_golden_test.go` |
| Add an action so the editor shows it | `pkg/automation/actions.go` (the handler), `pkg/autodsl/catalog.go` (its doc entry); `TestDSLActionSetMatchesDispatcher` fails if either half is missing |
| Change how a script is executed | `pkg/automation/engine.go`, `pkg/automation/actions.go`, `pkg/automation/eval.go` |
| Change what the editor allows you to save | `cmd/autopad/project/document.go` (the save gate), `pkg/autodsl/lint.go` (severity discipline) |

---

## 2. Dynamic Control Flow Architecture

```mermaid
graph TD
    Hotkey[Alt+a Hotkey] -->|Spawns subprocess| Subcommand[zen-cap automation-picker]
    Subcommand -->|Connects X11| X11[X Server Conn]
    Subcommand -->|Loads bank| Manager[NewManager]
    Manager -->|Reads folder| Bank[automations/*]
    Subcommand -->|Double Buffered Draw| Window[Centered Popup GUI]
    Window -->|Keyboard/Mouse Events| Selection{User Selects Script}
    Selection -->|Escape/RightClick| Abort[Close & Ungrab]
    Selection -->|Enter/LeftClick| Execute[RunScript]
    Execute -->|EWMH/ICCCM query| TargetWin[Resolve Window ID]
    Execute -->|Sequential Dispatch| Steps[ExecuteStep]
    Steps -->|Actions| Simulator[Focusless Actions Simulation]
```

---

## 3. Focusless Execution Design

To automate tasks while you work, Zen-Cap avoids taking cursor or desktop focus:
1. **Window Queries**: If `WindowTarget` is defined, Zen-Cap queries window properties via EWMH/ICCCM APIs to resolve the OS-level `WindowID`.
2. **Context Captures**: Screenshot routines capture frame buffers restricted to the coordinates of that `WindowID` natively.
3. **Vision Calculations**: Pixel and OCR matching results return coordinates relative to the target window frame.
4. **Input Simulation**:
   - Window activation is bypassed for background tasks, or triggered via `_NET_ACTIVE_WINDOW` requests.
   - Mouse inputs target the window frame by resolving absolute screen coordinates using the window's geometry, followed by XTest pointer and button simulation.
   - Keyboard inputs are targeted using XTest key press and release event sequences.

---

## 4. Key Architectural Decisions

- **Subprocess Spawning for GUI Picker**: The global hotkey `Alt-a` triggers a quick standalone `zen-cap automation-picker` process. This isolates X11 GUI dependencies, avoids long-running resource leaks, and guarantees absolute daemon stability.
- **Double Buffering**: Graphic frames are fully pre-rendered in a memory `image.RGBA` canvas before uploading in chunks to an X11 `bufPixmapID`. This ensures perfectly smooth scrolling and UI navigation without screen tearing.
- **Folder-based Bank (`automation_bank`)**: Replacing monolithic files with single YAML files per script facilitates direct script sharing, prevents mass parsing corruptions, and allows scalable storage of embedded binary contents (like template image matrices).
