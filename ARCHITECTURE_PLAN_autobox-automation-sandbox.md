# Architecture Plan: `autobox` — automation test sandbox for zen-cap

> Supersedes `cmd/autobox/DRAFT.md`. Same goal — a window that renders the artwork zen-cap's
> automation matches and clicks, under Xvfb, driven by an agent. Three load-bearing decisions
> from the draft are reversed (renderer, concurrency model, who may judge a result) and the
> scale model is rewritten after a red-team pass found that the draft's version of it would
> have produced a guaranteed image-match failure while reporting success. All reversed
> decisions carry the rejected alternative and the reason (§7).

## Summary

`autobox` is a standalone X11 binary in a new nested Go module at `cmd/autobox`. It opens one
window and paints a *declared* scene into it: a background plus any number of pinned images — a
template sprite, or a whole app screenshot standing in for a scrcpy mirror — each carrying named
hit-zones expressed in the **source image's own pixels**. zen-cap's engine treats that window like
any other target: `window: {class: Autobox}` resolves it (`pkg/automation/windows.go:215`),
`find_image`/`if_found` match the pinned artwork through `pkg/target.X11Target.Screenshot`
(`pkg/target/x11.go:127`), and `click`/`drag`/`scroll`/`type` land in it via XTEST. `autobox`
records every X event and reports it over HTTP and stdout in **both client and root** coordinates
— root coordinates taken from the event (`ButtonPressEvent.RootX/RootY`), never derived from a
cached origin, so "the engine's client→root translation was right" stays a falsifiable claim. The
tool is a *fixture*, never a *judge*: it renders deterministic pixels, reports geometry, and
publishes a self-check ledger of the conditions that would make a result misleading; pass/fail
stays with the caller. Its reason to exist is that two claims zen-cap's own logs conflate become
separate facts — "the step returned ok" (the engine's `StepResult`, `pkg/automation/run.go:341`)
and "the press arrived at these root pixels, inside that zone" (autobox's event log) — with runtime
control (pin, unpin, rescale, reset) instead of `dummytarget`'s one-restart-per-change.

Verified environment facts (measured this session, re-measured by the review pass):

| Fact | Evidence |
|---|---|
| Xvfb on this box gives GLX + `direct rendering: Yes` (llvmpipe, GLES 3.2, `Accelerated: no`) | `Xvfb :97` + `DISPLAY=:97 glxinfo -B` |
| A bare `Xvfb :99` is **1280x1024x24**, not the lab's 1280x800x24 | `Xvfb :97` + `xdpyinfo` → `dimensions: 1280x1024` |
| `Xvfb -screen 0 WxHx32` is refused outright; **16** is accepted and is the real depth hazard | `Xvfb :98 -screen 0 1280x800x32` → `Fatal server error: Couldn't add screen 0` |
| xgb is documented thread-safe → one Conn, a reader goroutine + a request goroutine is legal | xgb `doc.go:7` ("and is thread safe") |
| xgb v1.3.0 has **no** `keysym` package; `keybind.KeysymToStr` (keybind.go:231) is a pure keysym→name function needing no keymap | module cache listing; `keybind.go:231` |
| `golang.org/x/image/font/drawtext` **does not exist** (removed years ago); `font/basicfont` does | `$GOMODCACHE/golang.org/x/image@v0.28.0/font/` → `basicfont gofont inconsolata opentype plan9font sfnt` |
| `x/image/draw` scalers are `CatmullRom, BiLinear, ApproxBiLinear, NearestNeighbor` — there is **no box scaler** | `draw/scale.go:177-183` |
| Nested modules stay out of the parent's `./...` | `go list ./...` → no `.scratch/xvfb-lab/...` (module `xvfb-lab`, `go.mod:4`) |
| The watcher rebuilds on `cmd/**/*.go` but can only build `PKG=.` | `run.env:2-3`, `run.env:29` (`RUN_WATCH_EXCLUDE_DIR` has no `cmd`) |
| Chunked-PutImage pattern to copy | `pkg/capture/x11.go:32` `uploadImageChunked` (32-74) |
| `draw_mouse` is on for window-scoped grabs too | `pkg/av/device.go:73`; `xcbgrab.c:479-480` + `:357-362` (clipped to the captured rect) |
| The scale story's real assets exist upstream | `pkg/automation/testdata/shopee_plate_claimable.png` (372×767), `automations/templates/save_december_crop.png` (112×20) — **copied into `cmd/autobox/assets/imgs/` at dev time (row 41) and embedded (row 40); `autobox` never reads those paths at run time** |
| gioui is not a dependency and was already ruled out for this project | `go.mod:6-25`; `ARCHITECTURE_PLAN_gio-migration-analysis.md:7` |

**Correction inherited from the lab, not repeated here:** `.scratch/xvfb-lab/lab.sh:40` points
`SAVE_PNG` at `automations/templates/save.png`, which does not exist; `dummytarget` would
`log.Fatal` on it. The lab's *geometry numbers* correspond to `save_december_crop.png`
(112×20 → centre root `(236,630)`). `autobox` never references that path.

---

## 1. System boundaries

```mermaid
graph TD
    subgraph AGENT["Agent / driver (the customer, out of scope)"]
        A1["curl / box.sh"]
        A2["verify / e2e script (the only judge)"]
    end

    subgraph AUTOBOX["autobox binary — nested module cmd/autobox"]
        CLI["cli.go: flags -> Config<br/>run.go: wiring, lifecycle"]
        SPEC["spec: YAML/JSON scene -> validated model + caps<br/>image sources: autobox:// embedded, --images-root, uploads"]
        API["api: HTTP/JSON on 127.0.0.1 only"]
        SB["sandbox: the ONE owner goroutine<br/>Do/Peek queue, repaint policy"]
        BOARD["board: Geometry, Rect, Pin, Zone, hit-test,<br/>gesture machine, event ring, snapshot (pure Go)"]
        COMP["composite: board -> *image.RGBA (pure Go)"]
        XW["xwindow: Presenter — window, chunked PutImage,<br/>XGetImage, event pump, keymap, root watch"]
        CHK["checks: self-check ledger"]
    end

    subgraph X["X server (Xvfb 1280x800x24 recommended)"]
        WIN["autobox client window (InputOutput, WM_CLASS=Autobox, _NET_WM_PID)"]
        ROOT["root window (read-only event watch for missed clicks)"]
        CUR["pointer + keyboard, moved by zen-cap's XTEST"]
    end

    subgraph ZENCAP["zen-cap — unchanged, separate process"]
        ENG["pkg/automation engine"]
        TGT["pkg/target.X11Target: xcbgrab window_id= + XTEST"]
    end

    A1 -->|"POST /pins /board /images"| API
    A2 -->|"GET /events/wait?since="| API
    CLI --> SPEC --> BOARD
    API -->|"closure over channel; returns after Present+Sync"| SB
    SB --> BOARD
    SB --> COMP
    SB -->|"sole caller of X requests"| XW
    XW -->|PutImage dirty rect| WIN
    WIN -->|"ButtonPress/Motion/Key/Expose/Configure"| XW
    ROOT -->|"press that missed the board"| XW
    XW -->|"board.Raw (client + root, both from the event)"| SB
    SB --> CHK
    API -->|"via SB.Peek only"| CHK
    ENG --> TGT
    TGT -->|"captures WIN pixels"| WIN
    TGT -->|XTEST| CUR
    CUR --> WIN

    classDef pure fill:#e8f5e9,stroke:#2e7d32;
    class BOARD,COMP pure;
```

Boundary rules, each with the failure it prevents:

* **`board` and `composite` import neither X11 nor `net/http`.** Every geometry, hit-test,
  classification and pixel-output test then runs with `env -u DISPLAY` (AGENTS.md's headless
  mandate).
* **The owner goroutine is the only caller of X *requests*.** Reads the agent needs
  (`/compare`, `/truth.png`, `/geometry`, `/pointer`) go through `Sandbox.Peek`, so an
  `XGetImage` can never be interleaved inside a chunked `PutImage` — otherwise the fidelity gate
  would be racy by construction and would report a false failure on a correct board. The Pump
  goroutine calls only `WaitForEvent` (xgb is thread-safe, `doc.go:7`); it never issues requests.
* **`autobox` is a complete application on its own: no import of any `zen-cap` package, and no
  runtime read of any path outside `cmd/autobox` unless the operator passes it explicitly.** The
  nested module makes the import direction structural, not a policy; `//go:embed` (blueprint row
  40) makes the *file* direction structural too — every sample spec, sample image and default
  asset ships inside the binary, so `go build && ./autobox` boots and serves a real board from an
  empty directory with no repo checkout, no `--images-root`, and no FFmpeg/cgo environment
  (`build.sh:36-43`). The reverse holds as well: zen-cap imports nothing from `autobox`. The one
  coupling that remains is *deliberate and optional* — `box.sh e2e` may point at a zen-cap binary
  via `BOX_ZENCAP`/`BOX_API`; without it, every other verb and every test still runs.
* **No XTEST, no key grabs, no pointer warps in the shipped binary.** `autobox` only reads. The
  one pointer-moving code allowed is in a `_test.go` (`requireScratchDisplay` guard, §8 S7).
* **No notifications, no self-re-exec.** AGENTS.md's two kill-the-session incidents
  (`notify-send` per iteration; `os.Executable()` re-exec loop) are prevented by absence: there is
  no dbus path and `cmd/autobox` must contain no `exec.Command(self)`; `box.sh` starts the binary
  and owns its PID.

### 1.1 What `autobox` explicitly is not

| Not | Why | Where that responsibility lives |
|---|---|---|
| A matcher | A second `finder.go` inside the harness agrees with itself when both are wrong, and disagrees without saying which is broken | `pkg/automation/finder.go:95 FindImage` |
| An assertion engine | Judgement needs policy (threshold, retries, budget) that changes per experiment | `box.sh e2e`, a `verify`-style script, the caller of `POST /automation/exec` |
| A `pkg/target` implementation | It must *look like* a target to zen-cap, not be one | `pkg/target/x11.go:127` |
| A WM, a compositor, a screen recorder | One window, one connection, no reparenting, no overlays above other apps | — |

---

## 2. Data flow and state

### 2.1 Two barriers, and the one thing that cannot be barriered

**Write barrier (pixels).** `POST /pins` returning 200 means *the pixels are in the X server*, so
the next capture cannot observe a stale frame. `dummytarget` prints `READY` with no round-trip
(`.scratch/xvfb-lab/dummytarget/main.go:126-130`), so a script that greps `READY` and captures can
race its own paint; `autobox` does not.

```mermaid
sequenceDiagram
    participant H as "api handler (goroutine N)"
    participant Q as "reqs chan request"
    participant O as "owner goroutine (sandbox.Run)"
    participant B as "board.Board"
    participant C as "composite"
    participant P as "xwindow.Presenter"

    H->>Q "request{name, fn, done}"
    Q->>O "fn(*Ctx) error"
    O->>B "fn: upsert pin, Mark(dirty)"
    O->>C "Render(content, board, dirtyRows)"
    O->>P "Present(content, dirty)  (clamped, chunked PutImage)"
    O->>P "Sync()  -- GetGeometry(self).Reply(); protocol order => every prior request processed"
    P-->>O "reply"
    O-->>H "done <- nil"
    H-->>H "200 ViewPin"
    Note over H,P: after 200, any xcbgrab / XGetImage of the window sees the new pin
```

```go
// cmd/autobox/sandbox/sandbox.go
// Ctx is handed to a callback that executes in the owner goroutine. Content/Frame are the
// composited buffers as of the last successful Present.
type Ctx struct {
    B       *board.Board
    P       Presenter          // the ONLY way to reach the X server from a handler
    Content *image.RGBA        // what was painted (never contains overlay)
    Frame   *image.RGBA        // content + overlay, valid only when overlay is on
    Now     time.Time
}

// Do runs fn, repaints the union of dirty rects, performs one X round-trip, then replies.
// nil error == "the screen now shows what fn asked for".
func (s *Sandbox) Do(ctx context.Context, name string, fn func(*Ctx) error) error

// Peek runs fn without repainting: still serialised on the owner, so a Readback can never land
// inside a Present. Used by GET /geometry, /pointer, /compare, /truth.png, /events, /health.
func (s *Sandbox) Peek(ctx context.Context, name string, fn func(*Ctx) error) error
```

There is no `Op` interface, no `ops.go`, no `view` package: a closure plus a name is enough and
removes an import cycle the first draft had.

**Read barrier (events) — and the honest limit.** Events arrive asynchronously from the X server,
so a mutation barrier cannot tell you an *input* landed. The pattern the README must mandate is a
sequence cursor, not a sleep:

```
seq_before = (GET /health).seq
POST /automation/exec { class: "Autobox", steps: [find_image, click] }
GET /events/wait?since=<seq_before>&kind=click,drag&min=1&timeout=3s
    -> 200 Event                 the click landed; assert press_hit.zone and offset
    -> 408 {"status":"no_event_yet","last_seq":M,"waited_ms":3000}   nothing arrived in 3s
```

`408` versus `404 no_events` versus a `Health.SeqCursorFirstSeq`: "nothing yet", "no events at all
this session" and "the event you want was evicted" are three different answers and must not share
a response. `seq` is **process-monotonic and never reset**, including by `POST /reset`; the ring
reports `first_seq` and `dropped`, so an evicted `seq` is distinguishable from one that never
existed. `POST /reset` returns `{"cleared_through_seq":N}` and cannot retroactively catch a press
that the server had not yet delivered — which is exactly why `/events/wait?since=` is the primary
read path.

### 2.2 Input → report path

```mermaid
flowchart LR
    XE["X server: ButtonPress / Release / Motion / KeyPress / Expose / Map / Configure"] --> PUMP["xwindow.Pump goroutine<br/>WaitForEvent only, no requests"]
    PUMP --> RAW["sandbox owner: select on raw chan"]
    RAW --> CL["classify scope: client window vs root<br/>(a press on the root means the click MISSED)"]
    CL --> GM["board.Machine.Feed<br/>press/release pairing, trail, click vs drag vs double_click,<br/>scroll coalescing, key press-only"]
    GM --> HIT["board.Board.HitTest(client pt)<br/>topmost pin, then smallest enclosing zone, offset from centre"]
    HIT --> RING["board.EventRing.Append (cap, first_seq, dropped)"]
    RING --> STDOUT["stdout EVENT seq=.. line (always)"]
    RING --> APIE["GET /events, /events/last, /events/wait"]
    RING -.->|"optional -events-log file"| ND["NDJSON artifact"]
    HIT --> STAMP["Event.checks = cached check ids at that seq<br/>(post-hoc 'was the board off-screen when this landed?')"]
    RAW -->|"Expose / Map / Configure"| REP["Mark(exposed rect or full) + repaint immediately<br/>(repaint policy, NOT the gesture path)"]
```

Default `-overlay off` means the on-screen drawable **never** contains telemetry, so `/board.png`,
`/truth.png` and what zen-cap captures are the same bytes. That is a deliberate reversal of
`dummytarget`, which paints 9×9 red squares into the window on every press
(`.scratch/xvfb-lab/dummytarget/main.go:338`, called from `:159`): 81 px of new content landing
inside the next step's search region is an observer that changes the observed.

### 2.3 State inventory

| State | Written by | Read by | Freshness rule |
|---|---|---|---|
| `board.Board` (pins, zones, bg, ring, seq) | owner goroutine only | owner; handlers see values captured inside `Do`/`Peek` callbacks | live |
| `content` / `frame *image.RGBA` | owner, on repaint | owner (`Present`), `Peek` (`/board.png`, `/compare`) | per repaint |
| `dirty image.Rectangle` | `Board.Mark` | owner; **cleared only by a successful full-or-partial Present that covers it** | per frame |
| `geometry board.Geometry` | owner, on `ConfigureNotify`, on `Map`, and **re-read on every `Peek`** | `checks`, `/geometry` | live; never cached across a `Peek` |
| `checks []checks.Check` | owner, after every repaint, every event append, every `Peek` | `/health`, `Event.Checks` stamp | recomputed, cached between recomputes |
| gesture machine (pending press, trail, scroll accumulator) | owner | owner | between press and release |
| `served` (port, win id, ready flag) | once, after first Present+Sync | `READY`, `-ready-file`, `/health` | ready flag only |

No package-level mutable state anywhere (the parent's `runOut` global at
`automation_run.go:25` is the pattern this avoids). No `Board` pointer escapes the owner.

---

## 3. Concurrency model — and why not `sync.RWMutex` + paint-later

The draft's model was "two concurrent loops sharing a thread-safe state store (`sync.RWMutex`)"
(`cmd/autobox/DRAFT.md`, Architecture Overview). Rejected for a fixture:

* A paint that happens when the toolkit feels like it makes "the moment the API returned" and "the
  moment the pixels exist" different instants, and nothing in the log can recover which one a
  capture saw. Every consumer then needs its own poll loop, and the harness's core property —
  *the board was in state X when the step ran* — is unrecoverable after the fact.
* `RWMutex` gives memory safety, not **sequence** safety: unpin A + pin B between two reads can
  render a frame no request asked for.
* Two goroutines issuing X requests on one connection is legal (`xgb doc.go:7`) but the server sees
  one global order; a `PutImage` of a stale frame can be ordered after a newer one.

Model used: **one writer, one queue, immutable answers, and a strict event/request ordering.**

```
const (
    maxEventsPerWakeup   = 64   // drain raw events first: a lost Expose is a wrong board
    maxRequestsPerWakeup = 32   // then serve the queue: a drag's ~18 motions cannot starve Do
)
```

One iteration of `sandbox.Run`:

```
1. if raw readable: take up to maxEventsPerWakeup Raw and handle each
     - Expose / Map / ConfigureNotify  -> Mark + repaint + Present + Sync  (immediately, per event)
     - input events                    -> gesture machine -> ring -> stdout -> (overlay? Mark)
2. if reqs readable: take up to maxRequestsPerWakeup requests and run each
     - Do   -> fn(B) -> Render(dirty) -> Present -> Sync -> reply
     - Peek -> fn(B, P)                                   -> reply
3. else block in select on {raw, reqs, ctx.Done, time.After(unmatched_press deadline)}
```

Fairness is *events first* because an unhandled `Expose` leaves undefined pixels that the next
capture will blame on the matcher, whereas a `Do` delayed by one event batch is merely late.
`raw` is buffered (256); when it fills, the Pump blocks (back-pressure, never drop: a dropped
motion is a truncated drag trail, a dropped press is a missing click).

Deadlock analysis: `Do`/`Peek` block on the owner; the owner blocks only on its own select and on X
round-trips; neither path waits on a handler. Every handler carries `context.Context` and an
`--op-timeout` (default 5 s) → `504 {"code":"sandbox_timeout","queued_ops":N,"last_op":"..."}` so
a stuck owner is distinguishable from a busy one (the parent's `codeBusy`/429 at
`api_automation.go:219` is for "another run holds the display", a different condition).

---

## 4. Concrete contracts

### 4.1 The scale model (read this before cutting any template)

Three widths, one invariant:

| Name | Meaning | Source |
|---|---|---|
| `natural_w` | width of the decoded image file | fact, from `image.DecodeConfig` |
| `scale_ref_w` | **the width of the capture in which this image's pixels have their natural size** — i.e. the number to put in the step's `scale_ref`. Defaults to `natural_w` (the source *is* that capture) | spec, or defaulted |
| `capture_w` | the width of the frame zen-cap will actually capture | window client width (window-scoped run) or `--capture-width` (screen-scoped run); reported by `GET /geometry` |

The engine computes `f = capture_w / scale_ref_w` and resamples the template by `f`
(`pkg/automation/actions.go:1301 templateScale`, band-checked at `:1291-1292`). So the fixture is
correct iff the artwork appears on screen at exactly that scale:

```
render_w = round( natural_w * capture_w / scale_ref_w )      // the rule
on-screen scale = render_w / natural_w  ==  capture_w / scale_ref_w   == engine f
```

`checks.pinNotAtEngineScale` (level `error`) fires whenever a pin deviates from that rule, because
the alternative failure mode is silent: pin `save_december_crop.png` (112 px wide, cut from a
682-wide frame) at 1:1 into a 372-px-wide window with `scale_ref: 682` and the engine looks for a
61 px button while the screen shows a 112 px one — a guaranteed miss that reads as "the matcher is
broken".

Both real cases reduce to the one rule:

* **whole-frame source** — `autobox://imgs/shopee_plate_372.png` (a copy of the committed
  `shopee_plate_claimable.png`) is a 372-wide *capture*: `natural_w = 372`,
  `scale_ref_w` defaults to 372, `render_w = round(372*372/372) = 372` (1:1). A crop taken from a
  682-wide frame still needs `scale_ref: 682` in the step, and the engine will shrink that crop by
  0.545 — which is precisely the documented ×0.545 = 372/682 case, reproduced with committed
  assets and no re-encoded PNG.
* **crop / sprite source** — `save_december_crop.png`: `natural_w = 112`, `scale_ref_w: 682`
  (declared), `render_w = round(112*372/682) = 61`.

Zones are declared in the **source image's own pixels** and mapped by `render_w/natural_w`, so a
scale change never invalidates them.

### 4.2 Board spec file

```yaml
# cmd/autobox/specs/shopee_plate.yaml  (data shape reference)
window:
  name: Autobox              # WM_NAME and WM_CLASS instance
  class: Autobox             # WM_CLASS class -> what window:{class:Autobox} resolves
  width: 372                 # client px; == capture_w for a window-scoped run
  height: 800
  x: 0
  y: 0
  override_redirect: false   # true => a real WM will not list the window in _NET_CLIENT_LIST
  helper: false              # true => also map a 1x1 InputOnly twin with the same WM_CLASS (SDL trap)
  always_on_top: false       # ConfigureWindow(StackMode=Above) after every ConfigureNotify
capture:
  scope: window              # window | screen : decides which width the engine will see
  width: 0                   # 0 => window width; set for a screen-scoped run (e.g. 1280)
background:
  mode: flat                 # flat | checker | noise | image
  color: "202020"
  seed: 1                    # noise only; deterministic
  image: ""
overlay:
  mode: off                  # off | events  (off => on-screen bytes == GET /board.png)
  grid: 0                    # 0 = no grid; N = N-px grid lines (drawn into the overlay layer only)
  resample: catmullrom       # catmullrom | bilinear | approx_bilinear | nearest
pins:
  - id: plate_frame
    image: autobox://imgs/shopee_plate_372.png   # EMBEDDED asset: no file needed at run time
    at: [0, 40]                            # client px, top-left
    fit: engine_scale                      # engine_scale / capture_width / exact / none
    # scale_ref_w omitted -> 372 == natural_w
    zones:
      - id: claim_btn
        rect: [61, 220, 61, 11]            # SOURCE px (of the pinned file)
        note: "the CLAIM glyph of the December save card"
  - id: december_crop
    image: autobox://imgs/save_december_crop.png # 112x20, cut from a 682-wide frame
    scale_ref_w: 682
    at: [0, 40]
    fit: engine_scale                      # -> render_w = round(112*372/682) = 61
report:
  events_file: out/last_event.txt          # dummytarget -report compatible text line
  ready_file: out/ready.json               # written only after first Present+Sync
```

```go
// cmd/autobox/spec/spec.go  -- one tag set drives YAML, POST bodies and GET /board (JSON only)
type File struct {
    Window     Window     `yaml:"window"     json:"window"`
    Capture    Capture    `yaml:"capture,omitempty" json:"capture,omitempty"`
    Background Background `yaml:"background" json:"background"`
    Overlay    Overlay    `yaml:"overlay,omitempty" json:"overlay,omitempty"`
    Pins       []Pin      `yaml:"pins"       json:"pins"`
    Report     Report     `yaml:"report,omitempty" json:"report,omitempty"`
}
type Window struct {
    Name string `yaml:"name,omitempty" json:"name,omitempty"` // default "Autobox"
    Class string `yaml:"class,omitempty" json:"class,omitempty"` // default = Name
    Width int   `yaml:"width,omitempty"  json:"width,omitempty"`
    Height int  `yaml:"height,omitempty" json:"height,omitempty"`
    X int      `yaml:"x,omitempty" json:"x,omitempty"`
    Y int      `yaml:"y,omitempty" json:"y,omitempty"`
    OverrideRedirect bool `yaml:"override_redirect,omitempty" json:"override_redirect,omitempty"`
    Helper bool `yaml:"helper,omitempty" json:"helper,omitempty"`
    AlwaysOnTop bool `yaml:"always_on_top,omitempty" json:"always_on_top,omitempty"`
}
type Capture struct {
    Scope string `yaml:"scope,omitempty" json:"scope,omitempty"` // "window"(default)|"screen"
    Width int    `yaml:"width,omitempty" json:"width,omitempty"` // 0 => client width
}
type Pin struct {
    ID       string `yaml:"id" json:"id"`                       // ^[A-Za-z0-9_.:/-]{1,64}$
    Image    string `yaml:"image,omitempty" json:"image,omitempty"`
    ImageB64 string `yaml:"image_b64,omitempty" json:"image_b64,omitempty"` // POST-only; never echoed back
    ScaleRefW int   `yaml:"scale_ref_w,omitempty" json:"scale_ref_w,omitempty"` // 0 => natural_w
    At       []int  `yaml:"at" json:"at"`                                   // len 2
    Fit      string `yaml:"fit,omitempty" json:"fit,omitempty"`             // engine_scale(default)|capture_width|exact|none
    Width    int    `yaml:"width,omitempty" json:"width,omitempty"`         // for fit:exact
    Scale    float64 `yaml:"scale,omitempty" json:"scale,omitempty"`        // for fit:none + explicit scale
    Visible  *bool  `yaml:"visible,omitempty" json:"visible,omitempty"`
    Zones    []Zone `yaml:"zones,omitempty" json:"zones,omitempty"`
}
type Zone struct {
    ID   string `yaml:"id" json:"id"`
    Rect []int  `yaml:"rect" json:"rect"` // [x,y,w,h] in SOURCE px
    Note string `yaml:"note,omitempty" json:"note,omitempty"`
}

// Limits: every cap enforced BEFORE any allocation. 0 in a Limits field means "unset"
// and DefaultLimits() substitutes; there is no "unlimited".
type Limits struct {
    MaxPins, MaxZonesPerPin, MaxImages, MaxImagePixels, MaxImageDim, MaxImageBytes,
    MaxEvents, MaxTrailPoints, MaxRequestBodyBytes, MaxIDLen int
}
func DefaultLimits() Limits // {64, 256, 256, 16<<20 /*== maxTemplatePixels, actions.go:1591*/,
                            //  8192, 32<<20, 4096, 256, 40<<20 /*== MaxBytesReader, api_automation.go:590*/, 64}

func Load(path, root string, l Limits) (*File, error)   // yaml.v3 KnownFields(true)
func Parse(data []byte, root string, l Limits) (*File, error)
func (f *File) Validate(l Limits) error                 // dup ids, id charset, rect fit, fit coherence

// Source names where an image's bytes come from, in resolution order:
//   autobox://imgs/<name>   embedded in the binary   (scheme "embed")
//   <relative path>         under --images-root      (scheme "file")
//   <name>                  under --upload-dir        (scheme "upload")
//   image_b64 on the request                          (scheme "body")
// A bare name is tried in that order; the winner is recorded on the pin (ImageOrigin), so
// GET /board never has to guess and an agent can tell an embedded sample from its own upload.
type Source struct{ Scheme, Name string }   // "embed"|"file"|"upload"|"body"
func (s Source) Read(l Limits) (image.Image, error)

// Header-only image.DecodeConfig, checked against MaxImagePixels/MaxImageDim, BEFORE Decode.
// Same discipline as pkg/automation/finder.go:196 checkScale and the 45 GB incident in AGENTS.md.
func ProbeAndDecode(src Source, l Limits) (*board.PinImage, error)  // -> *image.RGBA + NaturalW/H

// ResolveImage rejects ".." escapes out of --images-root/--upload-dir (error code
// "image_not_permitted", naming every root tried) and never touches the "embed" scheme's name
// space with a filesystem lookup. Roots are created lazily: --upload-dir defaults to
// os.TempDir()/autobox-uploads-<pid> and is created on the first POST /images, so the binary works
// from a read-only checkout with no flags at all.
func ResolveImage(root, uploadDir, p string) (Source, error)
```

`Pin.ScaleRefW` defaults to `natural_w` during `Validate`, so a plain capture pin needs no extra
field and a crop declares exactly one number.

### 4.3 HTTP API

Bound to `127.0.0.1`; default `--http 127.0.0.1:0` (ephemeral; the real port is reported by
`READY`, `-ready-file`, `/health`). Go 1.24 `http.ServeMux` method+wildcard patterns, so no router
dependency. Success/error envelope copies the parent's:
`api_automation.go:1432 writeJSON`, `:1443 writeAPIError` → `{"status":"error","error":...,"code":...}`.
Integer query params follow `api_run.go:1081-1090` (`strconv.Atoi`; reject `n<1||n>500` with a 400
naming the bound), never `fmt.Sscanf`.

| Method Path | Purpose | Barrier |
|---|---|---|
| `GET /actions` | self-describing catalog: every route, every param with its bound and default, a **concrete example request and example response**, and the **exact error codes that route can return** (mirrors `GET /automation/actions`, `api_automation.go:185`) | — |
| `GET /health` | liveness, `ready`, counters, `held_buttons`, self-check ledger | Peek |
| `GET /geometry` | client+frame rect, **root size**, `capture_w`, map_state, depth/bpp, focus, obscured-above window ids | Peek |
| `POST /board` | replace the whole scene (same shape as the YAML file, JSON) | **Do** |
| `GET /board` | current scene, JSON, same shape `POST /board` accepts (path or `sha256:`-digest for uploaded pins) | Peek |
| `POST /pins` | add/replace one pin; accepts `image` **or** `image_b64` | **Do** |
| `DELETE /pins/{id}` | remove a pin; unknown id → 404 naming the id and every known id | **Do** |
| `POST /zones` | `{pin_id, zone}` in source px | **Do** |
| `PATCH /pins/{id}` | `{visible:bool}` — hide a pin without losing its zones | **Do** |
| `POST /images` | `{name, image_b64}` → store under the upload dir so a frame *sequence* is uploaded once and pinned by name | — (fs only) |
| `GET /images` | list readable sources under `--images-root` and the upload dir | — |
| `POST /reset` | clear events (and pins with `?pins=all`); returns `{"cleared_through_seq":N}` | Peek (no repaint) |
| `DELETE /events` | clear events only | Peek |
| `GET /events` | `?since=SEQ&kind=...&limit=1..500` → `{"events":[...],"first_seq":F,"next_seq":N,"dropped":D}`. Every element carries `client`, `root`, `in_target`, `press_hit`/`release_hit` — one `jq` expression is enough to assert a click | Peek |
| `GET /events/last` | last classified event, or 404 `{"status":"no_events"}` | Peek |
| `GET /events/wait` | `?since=SEQ&kind=&min=1&timeout=3s` → 200 event or **408 `no_event_yet`**. Wakes on: a matching event, `timeout`, the client going away (`r.Context().Done()`), **and** `POST /shutdown` — a parked waiter is released, never left to hold exit hostage | Peek, parked |
| `GET /pointer` | `XQueryPointer`: root, client, `in_window` | Peek |
| `GET /board.png` | exactly what `composite` produced (content layer, no overlay) | Peek |
| `GET /frame.png` | content + overlay (409 if overlay is off, naming the flag) | Peek |
| `GET /truth.png` | `XGetImage` of our own client drawable | Peek |
| `GET /compare` | `/board.png` vs `/truth.png` over `?rect=` or a whole client area; `?zone=id` narrows it | Peek |
| `POST /shutdown` | cancels the run context; replies, flushes, then teardown runs in order | — |

Response schemas (fields are the contract; JSON tags shown):

```go
// cmd/autobox/api/schema.go
type ViewPin struct {
    ID        string `json:"id"`
    Image     string `json:"image"`             // source path, or "sha256:<12>" for uploads
    ImageOrigin string `json:"image_origin"`    // "spec"|"http"|"flag"
    Natural   []int  `json:"natural"`           // decoded file size
    ScaleRefW int    `json:"scale_ref_w"`       // PASS THIS AS THE STEP's scale_ref
    At        []int  `json:"at"`                // client px
    Render    []int  `json:"render"`            // px actually painted
    Fit       string `json:"fit"`
    RenderScale float64 `json:"render_scale"`   // Render[0]/Natural[0]
    EngineScale float64 `json:"engine_scale"`   // capture_w/scale_ref_w
    AtEngineScale bool  `json:"at_engine_scale"`// false => checks has pinNotAtEngineScale(error)
    EngineScaleInBand bool `json:"engine_scale_in_band"` // false => the engine WILL refuse (actions.go:1291)
    ClientRect []int `json:"client_rect"`
    Clipped   bool   `json:"clipped"`           // true => part of the pin is outside the client area
    Zones     []ViewZone `json:"zones,omitempty"`
}
type ViewZone struct {
    ID string `json:"id"`
    RectSource []int `json:"rect_source"`  // what was asked (source px)
    RectClient []int `json:"rect_client"`  // what it became (client px)
    CenterClient []int `json:"center_client"` // a window-scoped script clicks THIS
    CenterRoot   []int `json:"center_root"`   // XTEST lands HERE (client origin + center_client)
    AreaSourcePx int  `json:"area_source_px"` // 0 => checks emits zoneZeroArea
}
type Event struct {
    Seq   uint64 `json:"seq"`
    Kind  string `json:"kind"`   // press|release|click|double_click|drag|scroll|key|unmatched_press|pin_moved|scope_note
    Scope string `json:"scope"`  // "client"|"root"  -> root means the click MISSED the board
    InWindow bool  `json:"in_window"`   // pointer/press inside the client drawable
    InTarget bool  `json:"in_target"`   // press_hit.found — "did it land on a pin/zone at all"
    Moved    bool  `json:"moved"`       // exceeded the drag threshold
    DistPx   int   `json:"dist_px"`     // press->release distance; with DragThresholdPx, says WHY kind is what it is
    DragThresholdPx int `json:"drag_threshold_px"`
    MonoMS int64   `json:"mono_ms"`
    Client []int   `json:"client"`            // window-client px: the space of Step.X/Y (window scope)
    Root   []int   `json:"root"`              // root px: from the EVENT, the space XTEST used
    OriginFromEvent bool `json:"root_from_event"`  // always true for button events; false only for root-scope
    Button string  `json:"button,omitempty"`
    To     []int   `json:"to_client,omitempty"`
    DurationMS int64 `json:"duration_ms,omitempty"`
    PressHit  *Hit `json:"press_hit,omitempty"`
    ReleaseHit *Hit `json:"release_hit,omitempty"`
    Trail   []TrailPoint `json:"trail,omitempty"`      // capped + decimated
    GapFromPrevClickMS *int64 `json:"gap_from_prev_click_ms,omitempty"` // click_gap evidence (actions.go:378-392)
    Key  string `json:"key,omitempty"`   // keysym name; modifiers excluded (counted, see checks)
    ReleaseMS *int64 `json:"release_ms,omitempty"`      // filled in when the matching release arrives
    ScrollTicks int    `json:"scroll_ticks,omitempty"`
    ScrollDir   string `json:"scroll_dir,omitempty"`    // up|down|left|right in zen-cap's convention
    State uint16 `json:"state_mask,omitempty"`
    Held []string `json:"held"`           // buttons still down at report time: stuck-button evidence
    Checks []string `json:"checks"`       // check ids that were active at this seq (post-hoc truth)
}
type Hit struct {
    Found bool `json:"found"`
    Pin  string `json:"pin,omitempty"`
    Zone string `json:"zone,omitempty"`      // smallest enclosing zone
    Center []int `json:"center,omitempty"`
    Offset []int `json:"offset,omitempty"`    // hit point - zone centre, client px
    Distance int `json:"distance_px,omitempty"`
}
type Health struct {
    Status string `json:"status"`; Ready bool `json:"ready"`; Version, Display, WinID, HTTP string
    PID int `json:"pid"`; UptimeMS int64 `json:"uptime_ms"`; Seq uint64 `json:"seq"`
    Events RingStat `json:"events"`   // {count,cap,first_seq,dropped,ring_usage_pct}
    Pins CountStat `json:"pins"`; ModifierKeys uint64 `json:"modifier_key_events"`
    HeldButtons []string `json:"held_buttons"`
    Checks []checks.Check `json:"checks"`   // package name is `checks`
}
// Geometry has exactly ONE definition, in cmd/autobox/board/geometry.go (blueprint row 3), and is
// aliased here so xwindow, checks and api can never each own a drifting copy:
//     type Geometry struct {
//         WinID       string   `json:"win_id"`
//         Client      Rect     `json:"client"`       // root-relative x,y + client w,h (TranslateCoordinates)
//         Frame       Rect     `json:"frame"`        // decorated/frame rect (DecorGeometry equivalent)
//         RootSize    Rect     `json:"root_size"`    // LIVE xproto.GetGeometry(root), not cached Setup()
//         CaptureW    int      `json:"capture_w"`    // the width the engine divides by scale_ref
//         MapState    string   `json:"map_state"`    // "viewable"|"unviewable"|"none"
//         Depth, BPP  byte     `json:"depth","bpp"`
//         FocusWin    uint32   `json:"focus_win"`
//         FocusOurs   bool     `json:"focus_is_ours"`
//         ObscuredAbove []uint32 `json:"obscured_above"` // stacking-order windows drawn over us
//     }
type Geometry = board.Geometry
type Compare struct {
    Status string `json:"status"`; Identical bool `json:"identical"`
    MaxChannelDiff int `json:"max_channel_diff"`; DiffPixels int `json:"diff_pixels"`
    Rect []int `json:"rect"`; Note string `json:"note,omitempty"`
}
```

Error-code vocabulary, published by `GET /actions` per route so nothing has to be guessed at
runtime: `400` (bad param/body, always with the bound or the accepted set in the message),
`404` (unknown pin, no events this session), `405` (method), `408` (`no_event_yet`, from
`/events/wait` only), `409` (`/frame.png` with overlay off, `board_busy_replacing`), `413`
(`limit_max_pins`, `limit_image_bytes`, `limit_body_bytes`), `415` (`undecodable_image_source`),
`504` (`sandbox_timeout`, carrying `queued_ops`/`last_op`), `503` (`not_ready`).

**Coordinate-space rule**, enforced by field naming: `*_client` / `client` is window-client space
(== `Step.X/Y` for a window-scoped run, `pkg/target/x11.go:538 clientOrigin`); `*_root` / `root`
is root space (== what `xtest.FakeInput` received, `pkg/target/x11.go:566 rootPoint`) and comes
from the event itself. There is no device-independent pixel anywhere in this tool: 1 client px ==
1 root px == 1 `Step.X` unit — unlike the ADB/scrcpy path, which divides by `Config.Scale`
(`pkg/target/target.go:114-119`). That sentence belongs in the README because it is the assumption
an agent gets wrong.

### 4.4 stdout protocol (grep-compatible with the existing lab)

`READY` keeps `dummytarget`'s key names (`main.go:126-130`) because `lab.sh:158` waits on it;
`-report` writes the byte-same text line `verify.sh:141` matches. One line per event, flushed.

```
READY win=0x3a00001 http=127.0.0.1:4471 geom=372x800+0+0 client=0,0 root_size=1280x800 capture_w=372 spec=shopee_plate.yaml pins=2 img_at=0,40 img_size=372x767 img_center_root=186,424
NOTE december_crop pinned at render 61x11 (scale_ref_w=682, capture_w=372)
CHECK warn pinHasAlpha pin=december_crop hint="alpha is composited; the frame's RGB != the template's raw RGB"
EVENT seq=4 kind=click win=186,220 root=186,220 button=left in_target=1 hit=plate_frame/claim_btn offset=2,-1 dist=0 dur=18ms
EVENT seq=5 kind=drag win=10,700->120,700 root=10,700->120,700 in_target=0 hit=plate_frame/none dist=110 moved=1 trail=41 dur=212ms
EVENT seq=6 kind=press scope=root win=0,0 root=900,120 button=left note="MISSED the board"
```

* `READY` is emitted **after** the first `Present`+`Sync`, and `-ready-file` holds the same object
  as JSON.
* `NOTE`/`CHECK` are rate-limited to 8 per distinct message, then one suppression line — the 1.8 GB
  log incident at `.scratch/xvfb-lab/dummytarget/main.go:147-152`.
* `-report <file>` overwrites with the last click, text-compatible with
  `dummytarget`'s `click %d at root (%d,%d) window (%d,%d) button %d`.
* `-events-log` (NDJSON) is **off by default**: `/events` plus stdout already carry the data.

### 4.5 Event mask and event classification

Event mask, stated exactly (the mask `dummytarget` uses selects no motion — with it every drag
trail is empty and every drag degrades to a click):

```
ButtonPressMask | ButtonReleaseMask | PointerMotionMask | EnterWindowMask | LeaveWindowMask
| KeyPressMask | KeyReleaseMask | ExposureMask | StructureNotifyMask
// deliberately NOT PointerMotionHintMask: with it the server may collapse a motion
// sequence into one hint event, silently destroying the drag trail.
// ChangeWindowAttributes value list must be ordered by increasing mask-bit index (X protocol);
// wrong order silently installs the mask as another attribute (.scratch/xvfb-lab/README.md finding 6).
```

```
on RawPress(detail, client, root, scope):                 // root coords from ButtonPressEvent.RootX/Y
    emit raw Event{kind:"press", scope}
    if scope == "root": continue                          // a missed click is recorded, never paired
    if detail in {4,5,6,7}: accumulate into pending scroll (same button, gap <= --scroll-coalesce 50ms)
    else: pending = {button: detail, t0, p0: client, trail: [client], moved:false}
on RawRelease(detail, client, root):
    emit raw Event{kind:"release"}
    if detail in {4,5,6,7}: finalise pending scroll (ticks, direction from the sign table); return
    if pending and pending.button == detail:
        kind = "drag"  if pending.moved or dist(client,p0) > --drag-threshold (3px)
             = "double_click" if kind would be "click" and gap_from_prev_click < --double-click-gap (300ms) and dist <= 3
             = "click" otherwise
        press_hit = HitTest(p0); release_hit = HitTest(client)
        // The classification INPUTS travel with the classification: kind alone makes a 2 px
        // nudge unexplainable. moved, dist_px and drag_threshold_px are set on every press-paired
        // event, clicks included (dist=0, moved=false), so a caller can tell "the engine jumped"
        // from "the engine interpolated 2 px and the fixture correctly called it a click".
        append Event{kind, duration_ms, press_hit, release_hit, trail, gap_from_prev_click_ms,
                     in_target: press_hit.found, moved, dist_px: dist(client,p0), drag_threshold_px}
        pending = nil
    else: append Event{kind:"release", note:"unmatched"}   // e.g. ReleaseAllButtons (pkg/target/x11.go:612)
on RawMotion(client, root):
    if pending == nil: drop                                 // motion without a held button is not evidence
    append trail (decimate to --max-trail 256); moved ||= dist(client,p0) > threshold
on RawKey(keycode, state, press=true):
    if KeysymToStr(name) is a modifier (Shift_L/Shift_R/Control_L/...): modifierCount++; return  // not ring noise
    if press: append Event{kind:"key", key:name, state_mask}   // releases are folded into ReleaseMS
on pending older than --unmatched-after (750ms) with no release:
    append Event{kind:"unmatched_press", held:[...]}            // the "aborted mid-drag" case
```

Every derived event keeps its raw `press`/`release` siblings (scope `client`), so nothing an agent
depends on is inferred-only. A `type` step of N characters produces ~2N key events
(`pkg/target/x11.go:349-397` emits shift+key per character); modifiers are counted in
`Health.modifier_key_events` instead of the ring, and `--max-events` defaults to **4096** so a long
`type` cannot evict the click the agent came to read. Scroll sign convention follows
`pkg/target/x11.go:482` (`:497-509` vertical, `:511-521` horizontal): `dy<0`=up=button 4,
`dy>0`=down=button 5, `dx<0`=left=6, `dx>0`=right=7, matching `runScroll`
(`pkg/automation/actions.go:1173-1197`, `amount` default 3, clamp 50).

**Keymap decoding, self-contained (no `keybind.Initialize`, no `xevent`).** `keybind.Initialize`
installs an `xevent.MappingNotify` handler that only fires under `xu.EventLoop()`, which this
program never runs (the Pump owns the stream); `keybind.KeysymGet` would then dereference a nil
keymap. Instead:

```go
// cmd/autobox/xwindow/keymap.go
type KeyMap struct{ first, perKeycode uint8; syms []xproto.Keysym; modMap map[xproto.Keycode]uint16 }
func LoadKeyMap(c *xgb.Conn) (*KeyMap, error)      // xproto.GetKeyboardMapping + GetModifierMapping
func (k *KeyMap) Keysym(keycode uint8, state uint16) xproto.Keysym   // column = shift?1:0 (+2 if Lock)
func (k *KeyMap) Name(keycode uint8, state uint16) string            // keybind.KeysymToStr, else "keysym=0x%x"
func (k *KeyMap) IsModifier(keycode uint8) bool
```

`keybind.KeysymToStr` (`keybind.go:231`) is a pure table lookup and needs no keymap state.
Keymap changes mid-session are not tracked (documented limitation; `MappingNotify` is reported as a
`NOTE`, never handled). Whether XTEST key injection can trigger server auto-repeat is *assumed not
to happen* and pinned by a test that types `"aaaa"` and expects exactly 4 key events.

### 4.6 Hit-test (`board/hittest.go`, pure)

```go
func (p *Pin) MapRect(src board.Rect) board.Rect        // source px -> client px via render_scale
func (p *Pin) ClientRect() board.Rect
func (p *Pin) ZoneClient(z Zone) board.Rect
func (p *Pin) ExpectedCenter(z Zone) image.Point        // client px
// Topmost first (descending ZOrder, tie -> later-defined); within a pin the SMALLEST enclosing
// zone wins so a fine zone inside a coarse one still reports the fine one.
func (b *Board) HitTest(client image.Point) Hit
```

Rounding is integer truncation of the mapped rect, with the origin pinned to `at` — the rule is
stated in the comment and asserted by a test, because "which pixel does a ×0.545 sprite occupy" is
the exact question the matcher answers.

---

## 5. Implementation blueprint

One row per file. `Depends on` refers to row numbers. All rows in a row-group land in one commit
per sequence step (§8).

| # | File | Action | Concrete signature / schema | Depends on | Done when |
|---|---|---|---|---|---|
| 1 | `cmd/autobox/go.mod`, `go.sum` | create | `module autobox`; `go 1.24.0`; require `github.com/jezek/xgb v1.3.0`, `github.com/jezek/xgbutil v0.0.0-20260124183602-9fd151d6a51a`, `golang.org/x/image v0.28.0` (all in the parent's graph already) | — | `cd cmd/autobox && go build ./...` succeeds with `env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH unset`; root `go list ./...` still lists no `autobox` path |
| 2 | `cmd/autobox/xvfb.sh` | create | verbs `up/down/status`; `Xvfb "$BOX_DISPLAY" -screen 0 "${BOX_RES:-1280x800x24}" -nolisten tcp`; refuses a `BOX_RES` whose depth ≠ 24; records PIDs; reaps only PIDs whose `/proc/<p>/exe` is under `cmd/autobox/out` or a recorded Xvfb pid (port of `lab.sh:196-205 own_procs`, never `pkill -f`) | — | `./xvfb.sh up && ./xvfb.sh status` prints `1280x800x24` from `xdpyinfo`; `./xvfb.sh down` leaves no `Xvfb` owned by it and no `/tmp/.X11-unix/X99` |
| 3 | `cmd/autobox/board/geometry.go` | create | `type Rect struct{ X, Y, W, H int }` with `MarshalJSON`/`UnmarshalJSON` to the array shape `[x,y,w,h]` (one shape for every rect in the API and the spec); `type Geometry` exactly as quoted in §4.3 (this file is its only definition); `func (r Rect) Contains(image.Point) bool`, `Center() image.Point`, `Intersect(Rect) Rect`, `Empty() bool`, `Clamp(inside Rect) (Rect, bool)`; `func MapRect(src Rect, scale float64, at image.Point) Rect`; `func RecommendedRenderW(naturalW, captureW, scaleRefW int) int` | 1 | headless: design zone `[250,410,120,46]` at render scale `372/682` maps to the hand-computed rect; `RecommendedRenderW(112,372,682) == 61` and `RecommendedRenderW(372,372,372) == 372` |
| 4 | `cmd/autobox/board/pin.go` | create | `type PinImage struct{ RGBA *image.RGBA; W,H int; Origin,SHA256 string }`; `type Zone struct{ ID string; Rect Rect; Note string }`; `type Pin struct{ ID string; Src *PinImage; NaturalW,NaturalH,ScaleRefW int; At image.Point; RenderW,RenderH int; Fit string; Scale float64; Visible bool; ZOrder int; Zones []Zone }`; `func NewPin(id string, src *PinImage, o PinOpts) (*Pin, error)`; `func (p *Pin) ResolveRender(captureW int) error`; `func (p *Pin) RenderScale() float64`; `EngineScale(captureW int) float64`; `ClientRect() Rect`; `MapRect(Rect) Rect`; `ZoneClient(Zone) Rect`; `ExpectedCenter(Zone) image.Point` | 3 | headless: `fit:engine_scale` yields `RenderW==61` for the 112-px crop at capture_w 372/scale_ref 682; `Visible:false` excluded from hit-test; a scale outside `0.25..4.0` (`pkg/automation/finder.go:189`) is an error naming `maxScaleFactor` |
| 5 | `cmd/autobox/board/board.go` | create | `type Board struct{ W,H,CaptureW int; BG Background; Pins []*Pin; Seq uint64; Ring *EventRing; dirty image.Rectangle; hasDirty bool }` (owner-only, no mutex); `func New(w,h,captureW int, bg Background) *Board`; `Upsert(*Pin) error`; `Remove(id string) bool`; `SetVisible(id string, v bool) error`; `PinAt(image.Point) *Pin`; `HitTest(image.Point) Hit`; `Mark(image.Rectangle)`; `TakeDirty() (image.Rectangle, bool)`; `MarkAll()`; `NextSeq() uint64` (post-increments `Seq`) | 3,4 | headless: overlapping pins resolve to higher ZOrder; zone-in-zone resolves to the smaller zone; `Mark` unions two rects to their bounding box |
| 6 | `cmd/autobox/board/events.go` | create | `type Event struct{...}` (§4.3, the JSON is the contract); `type EventRing struct{ buf []Event; n,next,cap int; firstSeq, dropped uint64; mu sync.Mutex }`; `func NewEventRing(cap int) *EventRing`; `Append(Event)`; `Since(seq uint64, kinds KindSet, limit int) ([]Event, uint64)`; `Last() (Event, bool)`; `Wait(ctx context.Context, since uint64, kinds KindSet, min int) ([]Event, error)` (woken by an append, by `ctx`, or by `Broadcast()`); `Broadcast()` (called on `POST /shutdown` and on ctx cancel, so a parked `/events/wait` can never hold the process open); `HeldButtons() []string`; `MarkButton(byte, bool)` | 3 | headless: append cap+10 → len==cap, dropped==10, first_seq advanced; `Wait` returns the instant a matching event appears, `context.DeadlineExceeded` on timeout, and `errRingClosed` the moment `Broadcast()` runs while a waiter is parked |
| 7 | `cmd/autobox/board/gesture.go` | create | `type RawKind uint8` (`RawPress,RawRelease,RawMotion,RawKeyPress,RawKeyRelease,RawExpose,RawMap,RawConfigure`); `type Raw struct{ Kind RawKind; Scope string; Detail uint8; Client, Root image.Point; State uint16; T time.Time; Region image.Rectangle }`; `type GestureCfg struct{ DragThreshold int; UnmatchedAfter, ScrollCoalesce, DoubleClickGap time.Duration; MaxTrail int }`; `type Machine struct{...}`; `func NewMachine(c GestureCfg, ring *EventRing) *Machine`; `func (m *Machine) Feed(r Raw, hit func(image.Point) Hit) []Event`; `func (m *Machine) Tick(now time.Time) []Event` | 4,5,6 | headless table test: 1-px press+release → `click`; press+12 motions+release 120 px → `drag` with `trail<=MaxTrail`; press then no release past `UnmatchedAfter` → `unmatched_press`; **3× (press4,release4) within 50 ms → exactly one `scroll{dir:up,ticks:3}` and ZERO unmatched releases**; two clicks 35 ms apart at the same point → second is `double_click`; root-scope press → recorded, never paired |
| 8 | `cmd/autobox/spec/spec.go` | create | the types + funcs of §4.2 (`File/Window/Capture/Background/Overlay/Pin/Zone/Report/Limits`, `Load/Parse/Validate/ProbeAndDecode/ResolveImage`, `DefaultLimits`) | 3,4 | headless: unknown YAML key rejected; duplicate pin id rejected; id outside `^[A-Za-z0-9_.:/-]{1,64}$` rejected; `ProbeAndDecode` refuses an 8193² header *without allocating* (test asserts the error names the limit and `runtime.ReadMemStats` heap delta stays below 8 MB); `..` path rejected with `image_not_permitted`; `specs/shopee_plate.yaml` validates |
| 9 | `cmd/autobox/composite/resample.go` | create | `type Algorithm string` (`catmullrom/bilinear/approx_bilinear/nearest` — the four `x/image/draw` scalers); `func Scale(src *image.RGBA, w,h int, a Algorithm) *image.RGBA`; `func ToRGBA(src image.Image) *image.RGBA` (`draw.Draw` with `draw.Src` into a fresh RGBA — **never touch `Pix`**, palette/NRGBA/Gray/16-bit sources are not in RGBA byte order); `func IsIdentity(src *image.RGBA, w,h int) bool` | 1 | headless: `ToRGBA` of a palette and of an NRGBA image round-trips to the expected RGB; identity copy byte-exact; two calls on the same input are byte-identical (determinism) |
| 10 | `cmd/autobox/composite/background.go` | create | `type Background struct{ Mode string; Color color.RGBA; Seed int64; Amount int; Image *image.RGBA }`; `func Paint(dst *image.RGBA, b Background) error`; `func newNoise(seed int64, amount int) *image.RGBA` | 1,9 | headless: same seed → identical bytes; `flat "202020"` sets every pixel to exactly `0x20,0x20,0x20` (the flat panel that fooled the matcher once, `.scratch/xvfb-lab/README.md` finding 1) |
| 11 | `cmd/autobox/composite/raster.go` | create | `func Line(dst *image.RGBA, a, b image.Point, c color.RGBA, w int)`; `Circle(dst, ctr, r, c)`; `Cross(dst, p, size, c)`; `Rect(dst, r board.Rect, c, w)`; `Label(dst *image.RGBA, s string, p image.Point, c color.RGBA)` via `font.Drawer{Dst, Src: image.NewUniform(c), Face: basicfont.Face7x13, Dot: fixed.P(x, y+13), Text: s}` (**no `drawtext`** — it no longer exists) | 1 | headless: r=5 circle covers the four axis pixels; nothing writes outside `dst`; `Label` with an ASCII string mutates exactly the expected bbox |
| 12 | `cmd/autobox/composite/render.go` | create | `type AlphaMode string` (`over` default, or `src`); `type Options struct{ BG Background; Grid int; Overlay OverlayOpts; Rows image.Rectangle; Alpha AlphaMode }`; `type OverlayOpts struct{ Events []board.Event; LastKey string; Crosshair, Labels bool; Colors OverlayColors }`; `func Render(dst *image.RGBA, b *board.Board, o Options) error`; `func RenderRows(dst *image.RGBA, b *board.Board, o Options, rows image.Rectangle) error` — Render reads the Board, not a `View`, so S5 does not depend on the snapshot row | 4,5,9,10,11 | headless golden: `composite/testdata/plate_372.png` re-renders byte-identically; overlay-off output is byte-equal to overlay-on **content** layer (the `-overlay off` invariant); `Alpha:over` documented + a 50 %-alpha fixture shows the predicted composite value |
| 13 | `cmd/autobox/board/snapshot.go` | create | `type View struct{ W,H,CaptureW int; BG Background; Pins []PinView; Seq uint64; EventsSince uint64; Geo Geometry }`; `type PinView struct{ Pin-derived exported fields; ZonesOut []ZoneView }`; `func (b *Board) View() *View`; `func (b *Board) ViewPin(id string) (PinView, bool)` | 4,5,6 | headless: the returned View is unchanged by subsequent Board mutation (test asserts after unpin+repin) — this replaces the `view` package and the import cycle it created |
| 14 | `cmd/autobox/xwindow/window.go` | create | `type Config struct{ Display, Name, Class string; W,H,X,Y int; BGHex string; OverrideRedirect, Helper, AlwaysOnTop bool; MotionHint bool /*must be false*/ }`; `type Window struct{ conn *xgb.Conn; xu *xgbutil.XUtil; id, gc, helper, root xproto.Window; w,h int; depth byte; bpp int; km *KeyMap }`; `func New(cfg Config) (*Window, error)` — CreateWindow (`InputOutput`, `CwBackPixel/CwBorderPixel/CwEventMask` in increasing bit order, **`CwBackPixmap=None`** so X never clears underneath us), WM_NAME, WM_CLASS, `_NET_WM_PID`, `WM_CLIENT_MACHINE`, optional helper, MapWindow, wait MapNotify, `LoadKeyMap`; assert `xproto.Setup(c).ImageByteOrder == xproto.OrderLSB` (error on MSB) and `(depth,bpp) ∈ {(24,32),(32,32)}` | 1 | Live (`xvfb.sh up` then `DISPLAY=:99`): map_state Viewable, depth 24/bpp 32, `ClientOrigin()` == requested x,y, and `zen-cap windows`-style enumeration by class finds it |
| 15 | `cmd/autobox/xwindow/present.go` | create | `func (w *Window) Present(src *image.RGBA, r image.Rectangle) error` — `r = r.Intersect(src.Bounds()).Intersect(image.Rect(0,0,w.w,w.h))`, `ErrRectOutsideWindow` if that changed `r`; `rowBytes := r.Dx()*4` (**not** the whole-window width — the copied `pkg/capture/x11.go:32` derives stride from `w`, which is wrong for a sub-rect); BGRA row buffer for `r` only, copied **row by row from `src.Pix[y*src.Stride + x*4:][:r.Dx()*4]` so a non-dense `image.RGBA` (`src.Stride > Dx*4`) cannot smear**; chunked `xproto.PutImage` using `MaximumRequestLength*4-1024` rows (`pkg/capture/x11.go:32-74`) | 14 | Live: present a 372×800 buffer, `Readback` the same rect, bytes equal; present rows 200..260 only, neighbours untouched; a rect hanging 12 px off the right edge returns `ErrRectOutsideWindow` and the visible part still matches |
| 16 | `cmd/autobox/xwindow/readback.go` | create | `func (w *Window) Readback(r image.Rectangle) (*image.RGBA, error)` — `xproto.GetImage(xproto.ImageFormatZPixmap, w.id, 0,0,w,h)` clipped to `r`, `left_pad==0` asserted, `len(reply.Bits)==4*r.Dx()*r.Dy()` asserted (error names the actual length); `func (w *Window) Pointer() (root image.Point, inWindow bool, err error)`; `func (w *Window) Focus() (uint32, byte, error)`; `func (w *Window) LiveGeometry() (board.Geometry, error)` — client origin **always** `TranslateCoordinates(win→root)` (`pkg/automation/window_ops.go:97`), frame from `DecorGeometry`, root size from `xproto.GetGeometry(root)` (live, not `Setup()`), plus `ObscuredAbove(r)` from `QueryTree(root).Children` in stacking order; `func (w *Window) DuplicateClassWins() ([]uint32, error)` — `ewmh.ClientListGet` first, then a bounded two-level `QueryTree` (root children + their children, because a reparenting WM puts the class on the grandchild), filtered like `pkg/display/x11.go:157-196` | 14 | Live: `Readback` after `Present` equals the composited bytes; `LiveGeometry().RootSize` follows a root resize even without a `ConfigureNotify` on our window |
| 17 | `cmd/autobox/xwindow/pump.go` | create | `func (w *Window) Pump(ctx context.Context, out chan<- board.Raw) error` — one goroutine, `WaitForEvent` only, **no requests**; `case xproto.ButtonPressEvent:` (value, not pointer — `xgb` v1.3.0, README finding 4); `Client = (EventX, EventY)`, **`Root = (RootX, RootY)` straight from the event**, `Scope="client"`; root-window events → `Scope="root"`; `Expose` → `Raw{Kind:RawExpose, Region}`; `MapNotify`/`UnmapNotify`/`ConfigureNotify` → `RawMap`/`RawConfigure` (carrying size only — never `e.X/e.Y` as root coords, they are parent-relative under a reparenting WM); `(nil,nil)` from WaitForEvent → `return errServerGone` exactly once | 14,3 | Live: an XTEST click the test itself injects at a known root point arrives with both client and root coords **as delivered**; killing the X server ends `Pump` with one `NOTE` and no spin |
| 18 | `cmd/autobox/xwindow/rootwatch.go`, `helper.go` | create | `func (w *Window) WatchRoot() error` — best-effort `ChangeWindowAttributes(root, ButtonPress/Motion)`, on `BadAccess` returns a typed `ErrRootNotSelectable` (a `NOTE`, not fatal) — port of `dummytarget/main.go:228-232`; `func (w *Window) CreateHelper() error` — mapped 1×1 InputOnly root child at `-10,-10` with the same WM_CLASS, `StackModeBelow` (port of `dummytarget/main.go:251-287`) | 14,17 | Live with `-helper`: two windows share WM_CLASS and `pkg/display/x11.go:184` filters the InputOnly one; with a second X window placed over ours, a root press is reported with `scope:"root"` |
| 19 | `cmd/autobox/sandbox/sandbox.go` | create | `type Presenter interface{ Present(src *image.RGBA, r image.Rectangle) error; Sync() error; Readback(r image.Rectangle) (*image.RGBA, error); LiveGeometry() (board.Geometry, error); Pointer() (image.Point, bool, error); Focus() (uint32, byte, error) }`; `type Ctx struct{ B *board.Board; P Presenter; Content, Frame *image.RGBA; Now time.Time }`; `type Config struct{ OverlayMode string; Grid int; Gesture board.GestureCfg; OpTimeout time.Duration; MaxEventsPerWakeup, MaxRequestsPerWakeup int; ReportFile, EventsLog string }`; `func New(cfg Config, b *board.Board, p Presenter) *Sandbox`; `func (s *Sandbox) Run(ctx context.Context) error`; `Do(ctx, name string, fn func(*Ctx) error) error`; `Peek(ctx, name string, fn func(*Ctx) error) error`; `Queued() int`, `LastOp() string` | 5,7,12,13,14 | `-race` headless with a `fakePresenter`: `Do` returns only after `Sync` was called; ctx expiry while the presenter blocks returns `ErrOpTimeout` and leaves no goroutine behind (`runtime.NumGoroutine` delta); scripted interleaving asserts events-before-requests ordering |
| 20 | `cmd/autobox/sandbox/repaint.go` | create | `func (s *Sandbox) handleRaw(r board.Raw)` with the explicit repaint policy: `RawExpose` → `Mark(r.Region)`; `RawMap`/`RawConfigure` → `MarkAll()` (+ reallocate `Content`/`Frame` on size change); then `repaintNow()` — Render(dirty rows) → Present → Sync, **outside** the gesture path | 12,19 | Live: cover the board with another window, move it away, and `GET /compare` is `identical:true` within one round-trip (no stale/black region) |
| 21 | `cmd/autobox/sandbox/feedback.go` | create | `func (s *Sandbox) emitEvents(evs []board.Event)` — ring append, stdout `EVENT` line (flushed), optional NDJSON, `-report` line, `s.lastChecks` stamp, `Mark` the overlay rect only when overlay on; `func (s *Sandbox) stampChecks()` recomputes+ caches the ledger on repaint, event append and `Peek` | 6,7,19,20 | headless: a synthetic `Raw` burst produces stdout lines and ring entries with identical `seq`s; `-report` holds the last click in `dummytarget`'s text format |
| 22 | `cmd/autobox/checks/checks.go` | create | `type Check struct{ ID, Level, Msg, Hint, Pin string }`; `type Input struct{ B *board.Board; G board.Geometry; Dups []uint32; Obscured []uint32; FocusWin uint32; OurWin uint32; Overlay bool; RingFirst, RingDropped uint64; Pointer image.Point }`; `func Run(in Input) []Check`; one pure function per id: `pinNotAtEngineScale`(error), `pinClipped`, `boardOffscreen` (returns `missing_w/missing_h/lost_zones` and names `pkg/target/x11.go:168 visibleClip`), `unmapped`, `depthUnsupported`, `scaleRefOutOfBand` (0.4..2.5, `pkg/automation/actions.go:1291-1292`), `scaleRefUnmatchable` (0.25..4.0, `finder.go:189`), `templateTooSmallAfterScale` (<8 px min dim), `zoneZeroArea`, `zoneOutsideSource`, `pinHasAlpha`, `pointerOverPin`(info), `helperPresent`(info), `duplicateClass`, `obscuredAbove`, `focusNotOurs`, `eventsOverflow`(error), `alwaysOnTopUnsupported`, `notReady` | 5,13,14 | each check has a table case (absent when healthy, present with the right Level when triggered); clipped pin ⇒ `/health.checks` contains `pinClipped` with the pixel delta; wrong scale rule ⇒ `pinNotAtEngineScale` quotes both numbers |
| 23 | `cmd/autobox/api/server.go` | create | `type Server struct{ sb *sandbox.Sandbox; cfg Config; lim spec.Limits; cancel context.CancelFunc; log *slog.Logger; started time.Time }`; `func New(sb *sandbox.Sandbox, cfg Config, l spec.Limits) *Server`; `func (s *Server) Handler() http.Handler` (Go 1.24 patterns: `mux.HandleFunc("DELETE /pins/{id}", s.handleUnpin)`); `func writeJSON(w, status, v)`; `func writeError(w, status int, code, msg string)` (shape of `api_automation.go:1443`); `func (s *Server) decode(r, into) error` (`http.MaxBytesReader`, pattern `api_automation.go:590`); `func parseSeq/parseLimit/parseKind` (`strconv.Atoi`, bounds → 400, pattern `api_run.go:1081-1090`) | 19 | `httptest` with a stub sandbox: 405 wrong method, 400 bad param naming the bound, 404 unknown pin, 413 over-limit, 504 `sandbox_timeout` carrying `queued_ops`/`last_op`; `GET /actions` covers every registered route (test enumerates the same table) |
| 24 | `cmd/autobox/api/schema.go` | create | `ViewPin, ViewZone, Event, Hit, Health, Geometry, Compare, EventsResponse{Events,FirstSeq,NextSeq,Dropped}, ActionDoc{Method,Path,Summary string; Params []ParamDoc; Example string}` — exactly the fields of §4.3 | 6,13,22 | schema-lock test: every response type marshals to the documented key names (compare against a committed golden JSON), so an API change fails loudly |
| 25 | `cmd/autobox/api/handlers.go` | create | one method per endpoint; each is `decode → limits → sb.Do/Peek(closure captures the reply value) → writeJSON`; no geometry logic (it lives in `board`), no X access except through `Ctx.P` | 8,19,22,23,24 | `httptest`: `POST /pins` returns 200 only when the stubbed `Do` returned; `POST /board` with 65 pins → 413 `code:"limit_max_pins"` naming the flag; `/events/wait` returns 408 on timeout and 200 on a queued event |
| 26 | `cmd/autobox/api/png.go` | create | `handleBoardPNG`, `handleFramePNG` (409 when overlay off), `handleTruthPNG` (`Ctx.P.Readback`), `handleCompare`, `func compare(a, b *image.RGBA, r image.Rectangle) CompareResult` | 15,16,19,25 | `httptest` with a stub presenter: identical pair → `identical:true`; 1-off pair → `max_channel_diff:1`; `-race` test hammering `POST /pins` concurrently with `GET /compare` for 200 iterations always reports `identical:true` (proves reads cannot interleave a Present) |
| 27 | `cmd/autobox/cli.go` | create | `type Config struct{ Display, Spec, HTTPAddr, ImagesRoot, UploadDir, EventsFile, EventsLog, ReadyFile, ReportFile, CaptureScope string; CaptureW int; Overlay, Grid, Resample string; Limits spec.Limits; ... }`; `func ParseFlags(args []string) (Config, error)` — `-display -spec -http -images-root -upload-dir -name -class -x -y -width -height -bg -capture-scope -capture-width -overlay off/events -grid N -resample … -report -events-log -ready-file -helper -override-redirect -always-on-top -manual-drag -max-pins -max-events -allow-real-display -print-config -check -version -presenter`; `-presenter` accepts `x11` in v1 and exists so a Gio presenter becomes a new *value*, not a new CLI (D1); `func (c Config) Validate() error` | 1,8 | headless: `-print-config` opens no X connection; unknown enum → error listing accepted values; `$DISPLAY` is `:0`/`:0.0` and no `-allow-real-display` → refusal quoting AGENTS.md |
| 28 | `cmd/autobox/run.go` | create | `func Run(ctx context.Context, cfg Config) error` — Load spec → `ProbeAndDecode` every source → build Board → `xwindow.New` → `WatchRoot` → buffers → first `Render`+`Present`+`Sync` → `READY` + `-ready-file` → `http.Server{Addr, Handler, ReadHeaderTimeout}` in a goroutine → `sandbox.Run` → on ctx done: `srv.Shutdown`, flush `-report`/log, `xwindow.Close` | 14,15,19,20,21,23,27 | Live: SIGTERM exits 0 after `Shutdown` returns; killing Xvfb exits non-zero with a single `NOTE`; `POST /shutdown` replies, flushes, and the same orderly teardown runs (no `os.Exit` from a handler) |
| 29 | `cmd/autobox/main.go` | create | `func main()` = `ParseFlags(os.Args[1:])` → `-print-config`/`-check` early exit (headless) → `signal.NotifyContext(SIGINT,SIGTERM)` → `Run` → `os.Exit` on error | 1-28 | `./autobox -check -spec specs/shopee_plate.yaml` prints the ledger as JSON and exits 0 **with `DISPLAY` unset** |
| 30 | `cmd/autobox/specs/shopee_plate.yaml`, `specs/two_buttons.yaml`, `specs/mirror_560.yaml` | create | data per §4.2. Every image reference is an **`autobox://imgs/...` embedded asset** (row 40), so a spec resolves with no filesystem and no repo layout; `shopee_plate.yaml` pairs the 372-wide plate with the `save_december_crop.png` crop at `scale_ref_w: 682`; `two_buttons.yaml` reproduces the lab geometry (`300x200+120+520`, image at client `(60,100)` ⇒ centre root `(236,630)`); `mirror_560.yaml` reproduces the 560×1120 scrcpy shape from AGENTS.md. The three files double as `//go:embed` seeds, so `-spec autobox://specs/<name>.yaml` works | 8,40 | `autobox -check` clean (no `error`-level) on all three, run from `/tmp`; the plate spec's crop pin reports `at_engine_scale:true` and `scale_ref_w:682` |
| 31 | `cmd/autobox/composite/testdata/` | create | `plate_372.golden.png`, `crop_scale_0545.golden.png`, `alpha50.png`, `flat202020_372x800.golden.png` — generated **by the step's own test** from the *embedded* assets (row 40), never from a path outside `cmd/autobox`, then committed | 9,10,12,40 | the S5 golden test passes with the repo's `automations/` and `pkg/` directories deleted |
| 32 | `cmd/autobox/integration/zen-cap/find_and_click.yaml` | create | a **zen-cap-side script, deliberately outside autobox's runtime**: `window:{class:Autobox}` + `if_found{type:image, target: ./templates/save_december_crop.png, scale_ref:682, similarity:0.85, wait_timeout:2s}` → `click x:-1 y:-1` → `log`, with its own `templates/` copy so paths resolve from the script dir (`pkg/automation/actions.go:1596-1601`) and nothing reaches into `automations/` | 40 | `box.sh e2e --only find` reports a click inside `claim_btn` with `abs(offset) <= 2`; `autobox -check` still passes with this directory deleted |
| 33 | `cmd/autobox/box.sh` | create | verbs `build up down status health geometry pins events wait compare shot exec run e2e clean service`; `BOX_API=http://127.0.0.1:${BOX_API_PORT:-4446}`; `service` copies the **existing** `./zen-cap` into `cmd/autobox/out/` (never `go build` into `./zen-cap`, AGENTS.md) and starts it from `out/` with `api_address localhost:4446` and `display ":99"` (pattern `lab.sh:152-166`); `up` pins `BOX_RES=1280x800x24` via `xvfb.sh`; **hard refusal if `$BOX_API` ends in `:4444` or the target display is `:0`/`:0.0`** unless `AUTOBOX_ALLOW_REAL=1`; port adoption refused by `ss -ltnp` check (pattern `lab.sh:130-132`); `e2e` runs **only** with `BOX_ZENCAP=<path to a built zen-cap>` and otherwise prints the reason and exits 0; `wmcheck` prints the WM-dependent case list and refuses to act without `AUTOBOX_ALLOW_REAL=1` (D13) | 29,30,2,32 | `./box.sh up && ./box.sh health` → `ready:true`, no `error` checks; `./box.sh down` leaves zero processes it owns; `BOX_API` pointing at 4444 aborts before starting anything; `e2e` and `wmcheck` both refuse when unconfigured |
| 34 | `cmd/autobox/livetest_test.go` (package `main`) | create | `func requireScratchDisplay(t *testing.T) string` — `t.Skip` when `$DISPLAY` empty **or `:0`/`:0.0`** (AGENTS.md: Live tests must not touch the operator's desktop), skip when `/tmp/.X11-unix/X<n>` missing; `func liveMu()` process-wide mutex; the file also holds `startXvfbIfAbsent`. All Live tests in the module live in `package main` test files (`live_xwindow_test.go`, `live_e2e_test.go`) so this guard exists once and no import cycle is possible | 2 | `go test -run Live ./...` on `DISPLAY=:0` reports SKIP for every Live test, not FAIL and not a moved cursor |
| 35 | `cmd/autobox/live_xwindow_test.go`, `live_e2e_test.go` (package `main`) | create | Live suites for rows 14-21 through the real `sandbox`+`api` stack: present/readback/compare, expose recovery, click arrival (root coords **as delivered**), key decode, mismatched-release, scroll ticks, `duplicateClass`, `always_on_top` | 34 + all runtime rows | `env -u DISPLAY go test ./... -run Live` → SKIP; with `DISPLAY=:99` (after `./xvfb.sh up`) → PASS; each test self-deletes its scratch windows |
| 36 | `.gitignore` | modify | append `cmd/autobox/out/` **after** the `!*.*` / `!*/` block (git honours the last match; the existing note is at `.gitignore:63-65`) | 33 | `git status --porcelain` clean after `box.sh e2e` writes PNGs/logs |
| 37 | `run.env` | modify | add `cmd` to `RUN_WATCH_EXCLUDE_DIR` (`run.env:29`) with a comment: the watcher builds `PKG=.` (`run.env:2-3`) so it can never build `cmd/autobox`, but today every autobox edit restarts the operator's live service | 1 | `touch cmd/autobox/main.go` while `./run.sh` watches does **not** trigger a rebuild |
| 38 | `AGENTS.md` | modify | new "Autobox (automation sandbox)" section under *Dev loop*: `box.sh` verbs, `:99`-only rule, the private-service-on-4446 rule, "the fixture reports, the agent judges", the scale rule `render_w = round(natural_w*capture_w/scale_ref_w)`, and that `.scratch/xvfb-lab` stays as the historical harness (with its stale `save.png` path noted) | 30,33 | the commands in the section are copy-paste runnable from a fresh shell |
| 39 | `cmd/autobox/README.md` | create | the agent contract: coordinate spaces, the write barrier, the **sequence-cursor read pattern with `/events/wait`**, the scale rule with the two worked numbers (372-plate and 112→61 crop), the endpoint table, the 12 gotchas (draw_mouse, alpha, expose, InputOnly twin, focus under no-WM, largest-match window selection, int16 coords, ring eviction, resampler ≠ `areaScale`, `same_screen`, root-scope misses, "no WM ⇒ keys follow the pointer") | all | a reader who has never seen this plan can name the `scale_ref` to pass and the exact `curl` that proves a click landed |
| 40 | `cmd/autobox/assets/assets.go`, `assets/imgs/*.png`, `assets/specs/*.yaml` | create | `//go:embed imgs specs` + `var FS embed.FS`; `func Names() []string`; `func Open(name string) (io.ReadCloser, error)`; `func Exists(name string) bool` — the backing store of the `autobox://` scheme. Seeds: `imgs/shopee_plate_372.png`, `imgs/save_december_crop.png`, `imgs/play_button.png` (copies of the zen-cap assets — data, never code, made by row 41) plus a synthetic `imgs/grid_sprite.png` that exists nowhere else, so the fixture is not merely a mirror of the parent tree | 1 | `cd /tmp && ./autobox -spec autobox://specs/shopee_plate.yaml -http 127.0.0.1:0` reaches `ready` with **no files present**; `go list -deps ./...` contains no `zen-cap/` path |
| 41 | `cmd/autobox/make_assets.sh` | create | dev-time only, never called at run time: `copy` re-imports the sample PNGs from the parent tree into `assets/imgs/`; `verify` prints each `sha256` and fails on drift, so a re-cut template upstream becomes a loud diff instead of a silently diverging fixture | 40 | `make_assets.sh verify` exits 0 in sync and 1 after touching `automations/templates/save_december_crop.png` |

---

## 6. Failure modes

| # | Mode | Consequence if unguarded | Guard (file / function) | Proof |
|---|---|---|---|---|
| 1 | API returns before the paint lands | next `find_image` sees a stale board — the harness lies | `sandbox.Sandbox.Do` + `xwindow.Window.Sync`; `READY`/`-ready-file` after first Present+Sync (row 19, 28) | `TestDoReturnsOnlyAfterSync` (fake presenter records call order) |
| 2 | A read interleaves a chunked `Present` | `/compare` reports a false mismatch on a correct board; the flake is blamed on X | all X requests, reads included, run in the owner (`Ctx.P`), `Peek` vs `Present` serialization (rows 19, 26) | `-race` 200× `POST /pins` ∥ `GET /compare` always `identical` (row 26) |
| 3 | Scale rule silently violated by the author | engine resamples to 61 px, screen shows 112 px → guaranteed miss reported as "matcher broken" | `Pin.ResolveRender`, `checks.pinNotAtEngineScale` (error), `ViewPin.at_engine_scale` (rows 4, 22) | headless test of both worked examples; `-check` on `shopee_plate.yaml` clean |
| 4 | Telemetry marker lands on the artwork and changes the next match | runs that pass before a click and fail after | default `-overlay off`; content/Frame separation; `RenderRows` writes content only (row 12) | overlay-off render byte-equals overlay-on content layer |
| 5 | `Expose` / remap / resize not repainted | Xvfb has no backing store; the client area is undefined; zen-cap captures garbage | `sandbox.handleRaw` repaint policy (row 20) + `CwBackPixmap=None` (row 14) | Live: obscure the board, move away, `/compare` true within one round trip |
| 6 | Board partly off-screen | `pkg/target/x11.go:143-155` pastes black for the invisible part; template "cannot be found" | `checks.boardOffscreen` reporting `missing_w/missing_h/lost_zones`, live root size from `xproto.GetGeometry(root)` (rows 16, 22) | Live test at `(-350,300)` on 1280×800 (AGENTS.md's measured case) asserts the check plus the missing size |
| 7 | Pin clipped by the client rect | artwork truncated; zone centre points at a non-existent pixel | `board.Rect.Clamp`, `checks.pinClipped`, `ViewPin.clipped` (rows 3, 5, 22) | clipped pin ⇒ `/health.checks` names the delta |
| 8 | Sub-rect `Present` stride / out-of-bounds rect | PutImage clips silently: dirty rect cleared, pixels never arrive; wrong stride skews rows | `xwindow.Present` clamp + `rowBytes := r.Dx()*4` + `ErrRectOutsideWindow` (row 15) | row 15 acceptance |
| 9 | Obscured-but-on-screen window | both `/board.png` and `/truth.png` are clipped identically and still say `identical`, while the engine sees black | `checks.obscuredAbove` from `QueryTree` stacking order (row 22); `box.sh e2e` compares zen-cap's `POST /automation/screenshot` PNG against `GET /board.png` (row 33) | e2e leg (a′): the two PNGs are byte-equal and the screenshot's `width/height` (`api_automation.go:1037-1050`) equal `/geometry.client` |
| 10 | Root coordinate derived from a cached origin | the headline assertion becomes a tautology and never detects a bad client→root translation | `Pump` sets `Raw.Root` from `RootX/RootY` (row 17); `ClientOrigin` used only for `/geometry` | e2e leg (b): `root == client + client_origin` computed from *independent* sources |
| 11 | `ConfigureNotify` coordinates used as root | a reparenting WM shifts them by the frame border | row 17 "size only"; origin always `TranslateCoordinates` (row 16) | Live test: reparent under a frame offset `(30,50)`, `/geometry.client` still correct |
| 12 | Screen resized without resizing our window | cached geometry says "fits" | `LiveGeometry` reads root size per call; `/health` re-runs checks (rows 16, 22) | Live: `xdpyinfo` differs from the cached `Setup()` after a resize |
| 13 | Stale second board with the same WM_CLASS | `selectWindow` takes the **largest** match (`pkg/automation/windows.go:319-321`) → clicks go to the wrong window | `Window.DuplicateClassWins`: EWMH first, bounded two-level `QueryTree` fallback (row 16) + `checks.duplicateClass` (row 22); `box.sh up` refuses if a ready-file exists | Live: decoy reparented under a frame window is still found |
| 14 | InputOnly twin wins the class selector | `zen-cap windows` shows it; the engine's own filter (`pkg/display/x11.go:184`) rejects it, so the run fails to resolve | `-helper` default false; `checks.helperPresent` (info, "intentional") (row 18) | row 18 acceptance |
| 15 | Cursor composited into the capture (`pkg/av/device.go:73`; `xcbgrab.c:479-480`) | two identical runs score differently depending on where the pointer parked | `GET /pointer`, `checks.pointerOverPin` (info) with the hint to warp away before comparing | README shows a score taken with the pointer on vs off the template |
| 16 | Alpha PNG pin composited | the frame's RGB differs from the template's raw RGB — colour-score mystery | `AlphaMode` decision recorded; `checks.pinHasAlpha`; `ToRGBA` normalisation (rows 9, 12, 22) | a 50 %-alpha fixture predicts the composited value |
| 17 | `scale_ref` outside the engine's bands | engine fails permanently (`actions.go:1291-1292`, `finder.go:196`) and the agent blames the matcher | `checks.scaleRefOutOfBand`, `scaleRefUnmatchable`, `ViewPin.engine_scale_in_band` (rows 4, 22) | a 0.1 board reports `engine_scale_in_band:false` before any run |
| 18 | Huge/malicious image or body (the 45 GB class) | OOM / reboot | `spec.ProbeAndDecode` (header before allocation), `Limits` incl. `MaxImages:256`, `http.MaxBytesReader` (`api_automation.go:590` pattern), trail/ring caps | row 8 + row 25 tests assert refusal *before* allocation |
| 19 | Event ring eviction during a long loop or a 100-char `type` | the click the agent came to read is gone | `MaxEvents:4096`, modifiers excluded, `first_seq`/`dropped`/`ring_usage_pct`, `checks.eventsOverflow` (error), `Event.checks` stamp (rows 6, 7, 21, 22) | `TestTypeDoesNotEvictClick`: 100-char type then read back the click |
| 20 | Motion flood starves the queue (or vice versa) | API looks hung during a `drag` (≈18 motions, `actions.go:524-546`) | `maxEventsPerWakeup=64` / `maxRequestsPerWakeup=32` with events first; `raw` buffered, back-pressure never drop (rows 17, 19) | `TestFairnessUnderMotionFlood` |
| 21 | Engine aborts mid-drag, button stays held | every later click is a drag | `Machine.Tick` → `unmatched_press`; `Event.held`; `Health.held_buttons` (rows 7, 22) | synthetic press-only burst ⇒ `unmatched_press` + `held:["1"]` |
| 22 | A wheel release counted as unmatched | 3 spurious events per `scroll` step, false `eventsOverflow` | release path routes 4-7 to the scroll accumulator (row 7) | row 7 table test |
| 23 | Keys land in another window (no WM ⇒ focus follows the pointer; `pkg/target/x11.go:323-328` only *asks* the WM) | a `type` step reports ok, nothing arrives | `checks.focusNotOurs`, `Health.modifier_key_events`, `/events?kind=key` so "0 keys" is an explicit fact (rows 16, 22) | Live: without a preceding click, `focusNotOurs` present; after one, keys arrive |
| 24 | X server dies (Xvfb reaped by a trap) | infinite spin + gigabytes of log (`dummytarget/main.go:147-152`) | `Pump` treats `(nil,nil)` as terminal → `Run` cancels → exit 1; `NOTE` rate limiter (rows 17, 21) | row 35 kills Xvfb and asserts one `NOTE` and a non-zero exit |
| 25 | Port collision with the operator's 4444 service | the driver talks to the wrong daemon (and injects into `:0`) | default `127.0.0.1:0`; `box.sh` refuses `:4444`/`:0` and any port it did not bind (`lab.sh:130-132` pattern) (row 33) | `box.sh up` twice → second refuses; `BOX_API=…:4444` → abort before start |
| 26 | Live test runs on the operator's desktop | the real cursor moves during a Shopee run (AGENTS.md's explicit incident) | `requireScratchDisplay` skips `:0`/`:0.0`; tests confined to `package main` so the guard exists once (row 34) | `DISPLAY=:0 go test -run Live` → all SKIP |
| 27 | Editing `cmd/**` restarts the live service | the operator's bot session dies | row 37 (`run.env` exclusion) | `touch cmd/autobox/main.go` → watcher quiet |
| 28 | Fixture grows a matcher and the two judges disagree | "is the harness or the engine wrong?" | no matcher, no assertion in `autobox` (§1.1); only self-checks about its own coherence | grep-enforced: no `Score`/`Correlat`/`SAD` symbols under `cmd/autobox` |
| 29 | A notification or a self-exec sneaks in | desktop spam, or the PID/fd fork-bomb from AGENTS.md | no dbus/notification code; no `exec.Command(os.Executable())`; `box.sh` owns the child | grep-enforced in `box.sh clean`; FM stated in README |
| 30 | Odd depth (16) or MSB server | PutImage/GetImage byte layout assumptions break | `xwindow.New` refuses `(depth,bpp)` outside `{(24,32),(32,32)}` and asserts `ImageByteOrder==LSB`; `Readback` asserts `len(Bits)` (rows 14, 16) | Live test with `-screen 0 …x16` refuses with the accepted list in the message |
| 31 | A parked `GET /events/wait` outlives `POST /shutdown` / a client disconnect | the process never exits, or the handler leaks until `timeout` | `EventRing.Wait(ctx)` woken by `Broadcast()` on ctx cancel and on shutdown; `r.Context()` wired into the `Peek` call (rows 6, 25, 28) | headless test: park a waiter, cancel the context, assert the handler returns within milliseconds and `NumGoroutine` returns to baseline |
| 32 | A spec references an asset that is not embedded and not on disk | confusing "decode error" for what is really a typo, or a silent empty board | `ResolveImage` returns `image_not_found` naming the scheme, the name, and `GET /images` as the way to list what does exist; `-check` resolves every image at startup, headless (rows 8, 29) | `autobox -check -spec` with a bad `autobox://` name fails before any window is created, listing the embedded names |

---

## 7. Key decisions and rejected alternatives

**D1 — Renderer: software composite + `xproto.PutImage`, not Gio.**
The draft assumed Gio. Overturned for this one binary, on evidence, and flagged for reversal:
1. *Pixel promise.* The fixture must be able to say "the bytes I composited are the bytes you
   matched". A GPU path can re-filter, re-blend, and may not survive `XGetImage`; keeping both
   sides of `/compare` under our own code is what makes that sentence checkable. (Scope
   corrected by the review pass: `/compare` proves *paint→server*, not *server→engine capture* —
   obscured-window reads are clipped on both legs. The engine-visible claim is therefore made by
   e2e leg (a′), comparing zen-cap's own screenshot PNG to `/board.png`.)
2. *Availability.* A fixture must start on any bare Xvfb. This box happens to have GLX+llvmpipe,
   so Gio is *possible*; a CI Xvfb without Mesa makes the harness fail to start, which is a
   finding about the harness, never about zen-cap.
3. *The repo already decided.* `ARCHITECTURE_PLAN_gio-migration-analysis.md:7` is a NO-GO for Gio
   here; `gioui.org` is not in `go.mod`. Reversing that through a test tool is the wrong lever.
4. *Reuse over novelty.* The proven path in this tree is chunked PutImage
   (`pkg/capture/x11.go:32`, `pkg/magnifier/overlay.go`, `dummytarget`).
**Reversal cost kept near zero:** `sandbox.Presenter` (row 19) is the seam — 6 methods, all X
traffic, nothing else. A `GioPresenter` implementing the same interface is admissible behind a
build tag or `-presenter gio`, **gated on the `/compare` paint test plus e2e leg (a′) passing for
GL-composited pixels**; `board`, `composite`, `sandbox` and `api` do not change either way.
*Confirmed by the owner after this plan's first pass* — software stays the default.

**D2 — Nested module `cmd/autobox/go.mod`, not a package in the `zen-cap` module.**
Rejected: same-module `cmd/autobox`. It would drag the fixture through the FFmpeg/cgo build
environment for no reason (`build.sh:36-43`), give `go test ./...` a second binary to compile, and
make "the fixture must not import the code under test" a style rule instead of a boundary.
Precedent: `.scratch/xvfb-lab/go.mod`. Cost: one extra `go.sum`, one extra build command (`box.sh build`).

**D3 — Single owner goroutine + `Do`/`Peek` closures, not `RWMutex` + paint-later, and not an `Op`
interface.** Rejected (a): the draft's model — no moment at which "the API returned" equals "the
pixels exist" (§3). Rejected (b): the first revision of this plan, which had an `Op` interface,
`ops.go`, and a separate `view` package. The review pass showed the `view` package existed only to
re-export `board` types and created a `board→view→spec→board` cycle; a name string plus a closure
gives the same diagnostics with two fewer files. The owner goroutine and the queue stay: they are
what buys sequence safety and request ordering.

**D4 — Report, never judge.** Rejected: `GET /probe/match?image=…` scoring a template against the
board. It duplicates `pkg/automation/finder.go`; agreement would prove nothing, disagreement would
not say which side is wrong. The fixture reports pixels, geometry and its own coherence; the
caller runs the matcher (usually zen-cap itself) and decides.

**D5 — Zones in source-image pixels; three separate widths for the scale model.**
Rejected: client-pixel zone rects (they stop covering the button the moment the pin is rescaled)
and rejected: a single `design_width` field meaning both "the width of the capture this came from"
and "my own pixel width". Those two differ exactly in the crop case, which is the case that matters;
conflating them makes `save_december_crop.png` at 1:1 a guaranteed miss.

**D6 — Resampler set = the four `x/image/draw` scalers; no `box`.**
The first revision offered `-resample box` as "zen-cap's own averaging". Rejected on verification:
`x/image/draw` has no box scaler (`draw/scale.go:177-183`) and the module boundary forbids
importing `finder.go:264 areaScale`, so `box` would have been *our* average wearing *zen-cap's*
name. `nearest` and `approx_bilinear` are the deliberate hostile cases; the README states plainly
that the fixture's resampler is not the engine's and that this asymmetry is the point — the
fixture emulates a device mirror, not zen-cap's resample.

**D7 — `override_redirect` default false; `always_on_top` offered separately.**
Rejected: always override-redirect for exact placement. On a real desktop such a window never
enters `_NET_CLIENT_LIST`, and `pkg/display/x11.go:158` prefers EWMH — so
`window:{class:Autobox}` would stop resolving exactly where a human is watching. Under Xvfb (no
WM) a normal window already lands exactly where asked. `always_on_top` (`ConfigureWindow
StackMode=Above`) is the milder mitigation for obscuring, and `checks.alwaysOnTopUnsupported`
says when the server ignored it.

**D8 — Root/scope event watch kept from `dummytarget`.** Rejected: reading only our own window.
Without root presses, "the click went somewhere else" is indistinguishable from "the step never
ran" — both are an empty client event list.

**D9 — Self-checks inside the fixture, stamped onto events.** Rejected: leaving all sanity
checking to `box.sh`/the agent. The fixture is the only party that can see map_state, depth,
stacking order, its own alpha and its own dirty rect; `Event.checks` makes "was the board
off-screen when that click landed?" answerable after the fact rather than re-derivable never.

**D10 — Sequence cursor (`/events/wait`) instead of `sleep` + `GET /events`.** Rejected: a
`drain_ms` parameter on `/reset` (proposed by the review pass) — an X round-trip cannot retroactively
catch an event the server had not yet sent, so a "drain" would be theatre. `since=<seq>` + a parked
`wait` with a timeout and a 408 is honest about the one thing that cannot be barriered.

**D11 — `GET /actions` catalog.** Rejected: README-only. The parent already answers "what can I
call" with `GET /automation/actions` (`api_automation.go:185`, `pkg/automation/catalog.go:355`);
an agent holding only a port should interrogate `autobox` the same way.

**D12 — `autobox` is self-contained: embedded assets (`autobox://`), never a path into the parent
tree** *(owner-directed)*. Rejected: sample specs pointing at
`pkg/automation/testdata/shopee_plate_claimable.png` and `automations/templates/…`, which is what
this plan said before the review. A fixture that needs the repo layout is not a fixture, it is a
second head of the application: it cannot be copied to a CI image, it breaks when the upstream
asset is re-cropped, and `-check` would fail outside the repo root. Now: assets are *copied* in by
a dev-time script (row 41, with a `sha256` drift check so divergence is loud), embedded with
row 40, and referenced as `autobox://imgs/<name>`; `--images-root` and `--upload-dir` stay for the
operator's own images, with `--upload-dir` defaulting to a per-pid temp dir created on first
`POST /images`, so the binary runs read-only with zero flags. The zen-cap script under
`integration/zen-cap/` is data for the *optional* e2e step and autobox's `-check` passes with that
directory deleted.

**D13 — automated runs are `:99`-only; the real desktop is opt-in and human-driven**
*(owner-directed)*. Rejected: running the WM-dependent cases (activation, `_NET_WM_STATE_ABOVE`,
reparented geometry, focus-follows-typing) from `box.sh e2e`, which AGENTS.md arguably asks for
before shipping a window-management change. Under a real WM those cases are the only way to see
reparenting behaviour at all, so the coverage is real — but an agent-driven loop must never move
the operator's pointer or steal focus mid-bot-run. Resolution: `box.sh wmcheck` prints the
case list and refuses without `AUTOBOX_ALLOW_REAL=1`; the default test path never touches `:0`
(rows 33, 34; FM26).

---

## 8. Execution sequence

Each step is one hand-off. *(headless)* = must pass under `env -u DISPLAY go test ./...`.
Live steps assume `./xvfb.sh up` and are run with `DISPLAY=:99`; per row 34 they SKIP on `:0`.

| Step | Rows | Depends on | Acceptance gate |
|---|---|---|---|
| **S0** Xvfb lifecycle | 2 | — | `xvfb.sh up/status/down` clean cycle; refuses non-24 depth; reports `1280x800x24` |
| **S1** module + geometry + embedded assets *(headless)* | 1,3,40,41 | — | `go build ./...` with the FFmpeg env unset; `go test ./board/` green; `RecommendedRenderW` cases; the binary boots a board from `/tmp` with `-spec autobox://specs/shopee_plate.yaml` and no files present |
| **S2** pins + board + hit-test *(headless)* | 4,5 | S1 | z-order, zone-nesting, invisible pin, dirty-rect union, scale-rule errors |
| **S3** events + gesture machine *(headless)* | 6,7 | S2 | every §4.5 rule incl. scroll releases, `double_click`, `unmatched_press`, root-scope non-pairing, ring `Wait` |
| **S4** spec + limits *(headless)* | 8 | S2 | strict YAML, charset, dup ids, `ProbeAndDecode` refuses without allocating, path escape |
| **S5** composite + testdata *(headless)* | 9,10,11,12,31 | S2 | golden PNGs under `composite/testdata` (no dependency on `specs/`); `ToRGBA` of palette/NRGBA; overlay-off invariant |
| **S6** snapshot *(headless)* | 13 | S2,S3 | View unchanged by later Board mutation |
| **S7** xwindow core *(Live)* | 14,15,16,34 | S5 | with `DISPLAY=:99`: map/depth/bpp/origin; `Present`→`Readback` byte-identical (**paint gate**); clamp + stride cases; guard skips on `:0` |
| **S8** pump + keys + root watch + helper *(Live)* | 17,18 | S7 | injected click arrives with root coords *as delivered*; keys decode; expose/map/configure reach the owner; X death ends the pump once |
| **S9** sandbox loop *(headless)* | 19 | S3,S6,S7(`Presenter`) | `-race`: write barrier order, timeout, no leak, events-before-requests fairness |
| **S10** repaint policy *(Live)* | 20 | S9,S12,S7 | obscure-then-unobscure ⇒ `/compare` identical within one round trip |
| **S11** event feedback *(Live)* | 21 | S6,S9 | stdout + ring + `-report` carry the same `seq`s; overlay-off leaves content untouched |
| **S12** checks ledger *(headless)* | 22 | S4,S13,S16-types | one table case per check id; `pinNotAtEngineScale` quotes both numbers |
| **S13** HTTP API | 23,24,25,26 | S9,S11,S12 | `httptest` suite (405/400/404/413/504/408), schema-lock golden, `/actions` completeness, concurrent `POST /pins` ∥ `GET /compare` clean |
| **S14** CLI + wiring + main | 27,28,29 | S4,S13,S18,S20,S21 | `./autobox -check -spec specs/…` (written in S16 — until then a temp spec) exits 0 headless; `-print-config` deterministic; SIGTERM orderly |
| **S15** repo plumbing | 36,37 | — (may run any time after S1) | `git status` clean after artifacts; `touch cmd/autobox/main.go` does not restart the service |
| **S16** example specs + the optional zen-cap script | 30,32 | S14 | `-check` clean on all three specs **run from `/tmp`**; `at_engine_scale:true` for the crop pin; the integration script's own `templates/` copy resolves from its script dir |
| **S17** `box.sh` driver | 33 | S0,S14 | `up/health/geometry/down` cycle; refuses `:4444`, `:0`, and foreign ports; `service` starts a private zen-cap on 4446; `e2e` and `wmcheck` both refuse when unconfigured |
| **S18** **cross-system e2e — optional, never required by `autobox` itself** | S17 + `BOX_ZENCAP` | S16,S17 | Runs **only** when `BOX_ZENCAP` points at a built zen-cap binary and `BOX_API_PORT` is free; otherwise it prints the reason and exits 0. On `:99`, 1280x800x24: (a) `/compare` `identical:true`; (a′) `POST /automation/screenshot {window:{class:Autobox}}` PNG byte-equals `GET /board.png` and its `width/height` equal `/geometry.client`; (b) `POST /automation/exec {"class":"Autobox","steps":[{find_image … scale_ref:682},{click x:-1 y:-1}]}` → step ok **and** `/events/wait?since=<pre>` gives `kind:click`, `press_hit.zone=="claim_btn"`, `abs(offset) <= 2`, `root == client + client_origin` from independent sources; (c) template not on the board → `find_image` times out **and** the event count is unchanged; (d) `drag` → `kind:drag`, `trail>=n`, `duration_ms>0`, `moved:true`; (e) `scroll amount:3` → one `scroll{ticks:3}`, zero unmatched; (f) `type:"ab"` → 2 key events or `focusNotOurs` explains why not; (g) `down` leaves no `autobox`/`Xvfb`/private `zen-cap` pid |
| **S19** docs | 39,38 | all | README's scale worked examples match S18's numbers; AGENTS.md section is copy-paste runnable |

Commit boundaries: **C1** S0–S6 (pure + lifecycle, no X), **C2** S7–S11 (X layer + runtime),
**C3** S12–S14 (checks + API + binary), **C4** S15–S17 (specs + drivers + plumbing),
**C5** S18–S19 (proof + docs). Each commit is independently testable: C1's gate is headless, C2's
is `DISPLAY=:99`.

---

## 9. Red-team critique summary

Source: a `review` subagent pass over this file plus the real sources cited in it
(`.scratch/xvfb-lab/{README.md,lab.sh,dummytarget/main.go}`, `pkg/{target,automation,display,capture}`,
`api_automation.go`, `api_run.go`, `run.env`, `.gitignore`, `AGENTS.md`), which re-measured the
environment claims (`glxinfo` under Xvfb, bare-Xvfb resolution, accepted screen depths,
`x/image/draw` scaler list, absence of `drawtext`, `keybind.Initialize`'s xevent dependency).
The user waived the interview round, so points that would have gone back for a decision are marked
**resolved by owner override** with the call that was made.

| # | Critique | Disposition |
|---|---|---|
| 1 | Reads issued from handler goroutines break the single-owner claim and make `/compare` racy | **Folded in** — all X access via `Ctx.P` inside the owner; `-race` concurrency test added (rows 19, 26; FM2) |
| 2 | Root coords derived ⇒ the headline assertion is a tautology | **Folded in** — `Raw.Root` from `RootX/RootY`; `root_from_event` field; cached origin used only for `/geometry` (row 17, FM10) |
| 3 | `board→view→spec→board` import cycle; `Geometry` defined in three packages | **Folded in** — `view` package deleted, `Snapshot`→`board/snapshot.go`, one `board.Geometry` (rows 3, 13; D3) |
| 4 | `Sandbox.View` specified twice; `Presenter.Expose()` implemented by no row | **Folded in** — single `Do`/`Peek` pair; `Expose()` removed from the interface, `SendExpose` not needed (FM5 is handled by the repaint policy) |
| 5 | Nothing repaints on Expose/Map/Resize | **Folded in** — explicit repaint policy row 20, `CwBackPixmap=None`, obscure/unobscure live test, FM5 |
| 6 | `box.sh e2e` had no defined zen-cap endpoint; defaults point at the operator's `:0` service | **Folded in** — `service` verb, private 4446/`:99`, hard refusals (row 33, FM25) |
| 7 | "Skip when `$DISPLAY` empty" runs Live tests on the real desktop | **Folded in** — `requireScratchDisplay` skips `:0`/`:0.0` too (row 34, FM26) |
| 8 | `design_width` conflates two numbers; the load-bearing render formula was never stated | **Folded in** — §4.1's three-width model, `RecommendedRenderW`, `checks.pinNotAtEngineScale`; the example spec rewritten to the committed 372-plate + 682-crop numbers |
| 9 | Example referenced a non-existent 682 px PNG; golden test depended on a later step | **Folded in** — uses `pkg/automation/testdata/shopee_plate_claimable.png` + `save_december_crop.png`; testdata moved into S5 (rows 30, 31) |
| 10 | Event mask never specified; the model mask selects no motion | **Folded in** — explicit mask + the `PointerMotionHintMask` prohibition (§4.5, row 14) |
| 11 | Wheel releases classified as `unmatched` | **Folded in** — release path routes buttons 4-7 to the scroll accumulator (row 7, FM22) |
| 12 | `DuplicateClassWins` via root `QueryTree` misses reparented clients | **Folded in** — EWMH first, bounded two-level fallback (row 16, FM13) |
| 13 | Root press watch dropped → a missed click looks like "no events" | **Folded in** — `WatchRoot`, `Event.scope`, FM8 |
| 14 | No event-side barrier / correlation primitive; `seq` semantics undefined | **Folded in** — `/events/wait`, monotonic `seq`, `first_seq`/`dropped`, 408 `no_event_yet` (§2.1) |
| 14b | Proposed `POST /reset {"drain_ms":200}` | **Rejected** — a round-trip cannot catch an event the server has not yet emitted; the cursor is the correct primitive (D10) |
| 15 | base64 upload dropped without reason; upload/path rules | **Folded in** — `image_b64` on `POST /pins`, `POST /images` for frame sequences, `ResolveImage` with `image_not_permitted` (§4.2, row 25) |
| 16 | `Limits.MaxImages` had no default | **Folded in** — 256 + "0 means unset, never unlimited" (§4.2) |
| 17 | `-resample box` cannot be what D6 claimed | **Folded in** — dropped `box`; plus the reviewer's *golden-equals-`areaScale`* test is **Rejected** (generating it needs the parent module, which D2 forbids) |
| 18 | `x/image/font/drawtext` does not exist | **Folded in** — `font.Drawer` + `basicfont.Face7x13`; id charset rule added (row 11) |
| 19 | Palette/NRGBA/16-bit `Pix` is not RGBA order; "byte-identical copy" unsafe | **Folded in** — `ToRGBA` via `draw.Draw`, Board stores `*image.RGBA` (rows 4, 9) |
| 20 | Alpha compositing stated as prose, not a decision | **Folded in with a different call** — `AlphaMode over` (default) because a rounded sprite must composite the way an overlay does, and opaque sources are identical under either mode; `pinHasAlpha` warns and the README tells the agent to re-cut templates without alpha |
| 21 | `/compare` cannot see obscuring (both legs clipped) | **Folded in** — `obscuredAbove` check + e2e leg (a′) comparing zen-cap's own screenshot to `/board.png`; D1.1 claim narrowed |
| 22 | `boardOffscreen` under-specified; §2.3 contradicted FM15 freshness | **Folded in** — `missing_w/missing_h/lost_zones`, recomputed per `Peek` |
| 23 | RandR resize does not `ConfigureNotify` our window | **Folded in** — root size read live via `xproto.GetGeometry(root)`; no RandR binding added |
| 24 | `ConfigureNotify.X/Y` are parent-relative | **Folded in** — size only; origin always `TranslateCoordinates` (row 17) |
| 25 | Fairness rule contradicted itself (events first vs requests first) | **Folded in** — one order, events first, constants named (§3) |
| 26 | `POST /shutdown` calling `os.Exit` skips teardown and the reply | **Folded in** — cancel + flush; orderly teardown in `Run` (rows 25, 28) |
| 27 | `GET /board` cannot echo `image:` for uploads | **Folded in** — `SrcPath`/`SHA256`/`ImageOrigin`, `image: "sha256:<12>"` (rows 4, 25) |
| 28 | Depth 32 is refused by this Xvfb; depth 16 is the real hazard; stride/byte-order unhandled | **Folded in** — `(depth,bpp)` allow-list at `New`, LSB assertion, `Readback` length check (rows 14, 16, FM30) |
| 29 | A bare `Xvfb :99` is 1280x1024, not the lab's 1280x800x24 | **Folded in** — `xvfb.sh` pins `1280x800x24 -nolisten tcp` (row 2) |
| 30 | Key/modifier event volume will evict the click | **Folded in** — press-only keys, modifiers counted, `MaxEvents 4096`, `ring_usage_pct`, `TestTypeDoesNotEvictClick` (rows 6, 7, FM19) |
| 31 | `keybind.Initialize` installs a dead `xevent` handler; `KeysymGet` derefs a nil keymap | **Folded in** — own `KeyMap` from `GetKeyboardMapping`, pure `KeysymToStr` (§4.5, row: `xwindow/keymap.go`) |
| 32 | `Present` must clamp; stride must come from the rect | **Folded in** — clamp + `ErrRectOutsideWindow` + `rowBytes := r.Dx()*4` (row 15, FM8) |
| 33 | Drop the `Op` interface, `ops.go`, `view` package; make NDJSON optional; drop `MarshalYAML` | **Folded in** — all four (D3, rows 13, 25, 39) |
| 33b | Drop `--spec`/YAML layer down to a thin `ReadFile`→`Parse` | **Partly rejected** — the YAML file stays (it is the *committed fixture* an agent diffs and reuses, and `-check` needs it headless), but `GET /board` returns JSON only and there is exactly one serializer |
| 34 | Draft features dropped silently: base64, Alt-drag, DPI note, always-on-top, key HUD, `double_click` | **Folded in** — base64 (#15), `double_click`, `OverlayOpts.LastKey`, the px-equality note, `always_on_top` (D7); **manual Alt-drag resolved by owner override** — kept as `-manual-drag` default **off**, because a stray injected `Move` mid-run must never move the artwork, and when enabled it emits `pin_moved` so the log stays honest |
| 35 | Row 37 would create a test-only import cycle | **Folded in** — all Live tests in `package main` (`live_xwindow_test.go`, `live_e2e_test.go`), one guard file (rows 34, 35) |
| 36 | Sequence: S13→S16→S15→S13 cycle; S5 golden depends on S16; Live tests had no `:99` before S15; S14 gate needed a running zen-cap | **Folded in** — S0 added for the Xvfb lifecycle, testdata moved to S5, plumbing decoupled (S15 has no deps), S16's gate validates via `autobox -check` and inline `POST /automation/validate` steps instead of script-file loading, template paths made script-relative (`pkg/automation/actions.go:1596-1601`) |
| 37 | Naming drift: `check` vs `checks`, `RawInput` vs `Raw`, `yaml:",inline"` on scalars, `json:"..."` placeholder | **Folded in** — `checks` package, `board.Raw`, explicit per-field tags |
| 38 | `/events?limit=` unbounded; param parse convention | **Folded in** — `strconv.Atoi`, 1..500 with a 400, per `api_run.go:1081-1090` |
| 39 | No `_NET_WM_PID`/`WM_CLIENT_MACHINE` | **Folded in** — row 14 (also makes `{"window":{"pid":…}}` selection possible) |
| 40 | `POST /reset` forced through the paint barrier | **Folded in** — routed through `Peek` |
| 41 | `eventsOverflow` reports too late to be evidence | **Folded in** — level `error` + `Event.checks` stamp (D9) |
| 42 | 503 is the wrong code for a timed-out owner | **Folded in** — 504 `sandbox_timeout` with `queued_ops`/`last_op` (§3, row 23) |
| 43 | Stale/wrong locators and facts (14 line-number drifts, `drawtext`, 682 px PNG, depth 32, bare-Xvfb resolution, `lab.sh`'s `save.png`, and the plan's own `engine_scale=3.29` example line contradicting its spec) | **Folded in** — every locator re-quoted from the review's verified table; the `CHECK` example line deleted; the stale `lab.sh` path disclosed up front rather than inherited |
| — | "Xvfb GLX works here, so Gio is viable" | **Folded in as a narrowing, not a reversal** — the environment fact stays in the table, but D1 no longer rests on it |

**Second pass (owner review of the plan, after answering the two open questions):**

| Critique | Disposition |
|---|---|
| Sample specs read images out of the zen-cap tree, so the tool is not standalone | **Folded in** — D12, rows 40/41 (`//go:embed` + `autobox://` + dev-time asset copy with `sha256` drift check), rows 30/31/32 re-pointed, S1 gate changed to "boots from `/tmp` with no files" |
| Single binary must not quietly need external files | **Folded in** — same as above; plus `--upload-dir` defaults to a per-pid temp dir created lazily, so no flag and no pre-existing directory is required |
| The zen-cap automation script lives in `autobox/examples/` and implies a dependency | **Folded in** — moved to `integration/zen-cap/` with its own `templates/` copy; S18 e2e is now explicitly optional and gated on `BOX_ZENCAP` |
| `/events/wait` must not hold process exit hostage | **Folded in** — `EventRing.Broadcast()` wakes parked waiters on shutdown/ctx cancel (row 6, FM31) |
| Agent ergonomics: `client`+`root`+`hit`+`in_target` in one place, incl. stdout | **Folded in** — `in_target`, `moved`, `dist_px`, `drag_threshold_px` added to `Event` and to the `EVENT` line format (§4.3, §4.4, §4.5) |
| `GET /actions` must carry examples and the error-code list | **Folded in** — row for examples+codes per route, and the full vocabulary (`400/404/405/408/409/413/415/503/504`) written into §4.3 |
| Micro-drag (1–2 px) classification must be explainable | **Folded in** — the classification inputs ship with the classification (`moved`/`dist_px`/`drag_threshold_px`), so a caller sees why a nudge stayed a click (§4.5) |
| Sub-rect `Present` must respect `image.RGBA` stride | **Folded in** — row-by-row copy from `src.Pix[y*src.Stride…]`, asserted by a non-dense-buffer case (row 15) |
| Focus/root diagnostics must stay prominent | **Already in** — `checks.focusNotOurs`, `root_from_event`, `/geometry.focus_win` (§4.3, FM10, FM23) |

---

## 10. Resolved decisions and remaining unknowns

Both questions this plan carried are now **answered by the owner** and are no longer open:

1. **Renderer = software composite + `xproto.PutImage` as the default. Confirmed.**
   Byte-predictable pixels, no GLX/Mesa startup dependency, no ambiguity about whether a mismatch
came from GL filtering or from the matcher. `sandbox.Presenter` stays as the swap seam, so a
   `GioPresenter` (build tag or `-presenter gio`) can be added later — gated on `/compare` plus
   e2e leg (a′) — without touching `board`, `composite`, `sandbox` or `api`. See D1.
2. **Automated `box.sh e2e` and all `go test` stay on `:99`, with hard guards against `:0`,
   `:0.0` and `:4444`. Confirmed.** WM-dependent coverage is an explicit human opt-in
   (`box.sh wmcheck` + `AUTOBOX_ALLOW_REAL=1`), never an agent default. See D13, FM26, row 33.

What is genuinely *unverified* (not open questions — each is an assumption with a test that
settles it during the step named):

| Assumption | Where it gets settled |
|---|---|
| Whether XTEST key injection can trigger the server's auto-repeat | S3 table test, then S18 leg (f): `type "ab"` must produce exactly 2 key events |
| What `XGetImage(window)` returns for an **obscured but on-screen** sub-rect on this server | S7 documents the observed behaviour; the claim that matters is made independently by e2e leg (a′), which does not depend on the answer |
| Whether a non-composited Xvfb ever needs `always_on_top` at all | S8 live test asserts `checks.alwaysOnTopUnsupported` when the server ignores `StackMode=Above` |
