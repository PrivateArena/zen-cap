# Zen-Cap Local HTTP API Reference

The `zen-cap` background service daemon runs a local HTTP API server designed to let external applications, user automation scripts, and AI agents control window captures programmatically.

---

## One implementation, two transports

The daemon's HTTP surface and `zen-cap automation-run` are meant to be two ways of saying
the same thing, so they share the code that decides anything:

| decision | the one place it lives |
|---|---|
| resolving a script name or path | `automation.LoadScript` |
| listing scripts, and "would it run" | `automation.ListStoredScripts` |
| restarting a script forever (`--loop`, background runs) | `automation.RunRepeated` |
| request → script, validation, input policy, timeout ceiling | `automationAPI.resolve` (it does **not** take the pointer gate) |
| one pass: connect → resolve the window to an id → gate → run | `automationAPI.perform` (used by `exec` and by a single background run) |
| many rounds: gate per round → run | `automation.RunRepeated` (used by `--loop` and `{"loop":true}`), which resolves the window from the selector *every round* instead of once |

`POST /automation/run` and `POST /automation/exec` differ only in whether a client is
waiting on the socket. `automation-run --loop` and a background `{"loop":true}` differ only
in whether the log goes to stdout or into a readable tail. A capability that exists on one
side only is a defect to fix, not a feature to document — see the parity notes at the end
of this file.

## Configuration

The API server address is configured via `api_address` in the `config.json` file (typically stored at `~/.config/zen-cap/config.json`):

```json
{
  "api_address": "localhost:4444"
}
```

*Default fallback is `localhost:4444`.*

Three more keys govern the API, all optional:

```json
{
  "deny_api_input": false,               // true = refuse any request that would synthesise a click or keypress
  "api_max_run_duration_seconds": 60,    // hard ceiling of one /automation/exec run
  "api_max_inline_bytes": 8388608,       // cap of a base64 image returned inline (8 MiB)
  "api_pointer_lock_wait_seconds": 30    // how long a run queues for the per-display pointer lock (see "The pointer lock")
}
```

**Gotcha:** `./run.sh` watches `go`, `mod`, `sum`, `yaml`, `yml` and `toml` files only.
Editing `config.json` does **not** restart the daemon — restart it by hand for a config
change to take effect.

---

## API Endpoints

### 1. Capture Screenshot (`POST /screenshot`)
Takes a screenshot according to target parameters, raises/focuses the window if targeted, and writes the output file.

#### Request Body Schema
```json
{
  "output": "/tmp/screenshot.png",     // Destination path (defaults to auto-generated name in output_dir)
  "region": "100,200,800,600",         // Specific X,Y,W,H box OR "interactive" to prompt user region select
  "window": "active",                  // "active", "interactive" (user select), window ID (hex/dec), or class/title substring
  "pid": 1234,                         // Focus and capture a specific Process ID
  "class": "firefox",                  // Focus and capture window matching WM_CLASS
  "title": "GitHub",                   // Focus and capture window matching Title
  "launch": "firefox --new-window",    // Command to launch if the targeted window isn't open yet
  "display": ":55",                     // X display to work on; default = the daemon's $DISPLAY.
                                         // "xvfb" (or "xvfb:1280x800") = start a headless screen for this call
  "clip_mode": "none",                 // Post-capture clipboard action: "image", "path", "ocr", "translate", "none"
  "delay": 2,                          // Seconds to wait before the grab (0.5 = 500ms), max api_max_run_duration_seconds
  "launch_timeout": 10,                // Seconds to wait for a launched program's window (default 10)
  "settle": 1,                         // Seconds to let the app paint after its window appears (see below)
  "kill_after": false,                 // true = stop what this request started once the capture is done
  "inline": false                      // true = also return the PNG as base64 in the response
}
```

With `"delay"`, a countdown box is drawn over the area being captured and removed just
before the grab, so the box itself is never in the image. Combined with
`"region": "interactive"` or `"window": "interactive"` the wait starts **after** the
selection is drawn, which is how a transient UI (an Alt+Tab switcher, a hold-to-show
HUD) gets captured: select the area, then summon the UI while the counter runs.

#### Response (Success - 200 OK)
```json
{
  "status": "success",
  "path": "/tmp/screenshot.png"
}
```

A capture that resolved a window also answers what it looked at, so the caller can
verify it got the app it asked for and can clean up afterwards:

```json
{
  "status": "success",
  "path": "/tmp/screenshot.png",
  "pid": 4242,                              // the program THIS request launched; kill its process group
  "window_id": "0x400001",
  "window_pid": 0,                          // the window's _NET_WM_PID; 0 when the toolkit publishes none
  "window_class": "autopad",
  "window_title": "autopad — Auto_Slide_Daily_Shopee.yaml",
  "matched_by": "program name \"autopad\"",  // which lookup won
  "display": ":98",
  "virtual_display": true,                   // this request started the screen
  "killed_app": true,                       // kill_after: the app was stopped
  "stopped_virtual_display": true           // kill_after: the screen was stopped too
}
```

`pid` and `window_pid` are different numbers and mean different things: the first
is the process the request started, the second is what the window claims owns it.
A toolkit that sets no `_NET_WM_PID` (a Gio app, a raw X client) reports
`window_pid: 0`, which is why a launched app is not found by pid alone.

With `"inline": true` the response additionally carries `base64`, `encoding`, `mime`,
`bytes` and `truncated` (true, with no `base64`, when the image exceeds
`api_max_inline_bytes` — the file is written either way).

#### Response (Error - 500 Internal Server Error)
```json
{
  "error": "no window matched launched pid=4242, program name \"brokenui\" after 1.6s (launched \"/tmp/brokenui\": pid 4242 exited (exit status 127); last stderr: bash: line 1: /tmp/brokenui: No such file or directory); the program this request launched exited, so no window can appear: fix the command or the startup error above, then ask again"
}
```

A `delay`, `settle` or `launch_timeout` that is negative or longer than
`api_max_run_duration_seconds` is rejected with `400 Bad Request` before anything
is captured.

#### Launching a program and looking at it

`"launch"` starts the program, waits for its window, lets it paint, and captures
that window. It is the shape a UI debugging loop takes, so the three waits are
separate knobs — `delay` counts down before the grab (and draws a countdown box
that is removed first), `launch_timeout` bounds the search for the window, and
`settle` is the paint wait:

| `settle` | behaviour |
|---|---|
| omitted | grab, and if the frame is one flat colour grab again, up to 4 s. A program is mapped before it draws anything, so the first frame of a launch is usually blank. |
| `0` | grab immediately. |
| `1.5` | wait 1.5 s, then grab once. |

The window is looked for by, in order: the selector the request named
(`class`/`title`/`pid`), the pid of the launched program, then the program's own
name against `WM_CLASS` and the title. The last step is what makes
`{"launch": "/path/to/autopad"}` work with no `class` and no `title`: plenty of
toolkits publish no `_NET_WM_PID`, so a launched app whose window is only findable
by pid is not findable at all.

When nothing matches, the answer says which of the real causes it was — a program
that died on startup (with the last lines of its stderr), a program that is still
starting, or a display whose windows have other names (they are listed) — and the
launched program is stopped again if `kill_after` was set, so a failing loop does
not stack up apps.

A launched program is started in its own process group, which is what lets
`kill_after` take its helpers with it and what keeps a Ctrl+C aimed at this
daemon from stopping an app a request is looking at.

#### `"display": "xvfb"` — a screen this program owns

`":55"` names a screen somebody else started and reaps. `"xvfb"` asks for one
this daemon starts on a free display number (`:97`..`:199`) and can stop again:
`kill_after` releases the app *and* the screen, while leaving `kill_after` out
keeps both for the next request, which reuses the same screen for the same
geometry. Geometry defaults to 1280x800x24; `"xvfb:1920x1080"` says otherwise.
Without a window manager the window search falls back to enumerating the root
window's children, so nothing extra has to be running for a capture to work. If
Xvfb is not installed the answer says so instead of timing out.

> This endpoint runs the **capture pipeline** (clipboard, upload, LLM, annotation
> overlay) according to your `after_capture_tasks`. For a bare capture with no
> side effects — the one an automation loop wants — use
> [`POST /automation/screenshot`](#post-automationscreenshot--capture-without-the-pipeline).

---

### 2. Register Collaborative Session (`POST /collaborate`)
Registers a one-shot webhook URL. The next manual capture performed by the user (via hotkeys or daemon signal) will POST the captured file path to this webhook, and clear the registration.

#### Request Body Schema
```json
{
  "url": "http://localhost:3001/api/collaborate?id=collab_session_123"
}
```

#### Response (Success - 200 OK)
```json
{
  "status": "success"
}
```

#### Webhook POST Payload (Sent to the registered URL)
```json
{
  "path": "/tmp/zen-cap/screenshot_20260608_130000.png"
}
```

---

## Automation API

`zen-cap` is not only a capture tool: it contains a desktop automation engine, and
`/automation/*` exposes it so an AI agent (or a script) can drive the app it is
debugging — enumerate a window, click a button it located in a screenshot, type
into a field, scroll a list, read back what the window manager actually did.

Requirements and shape of the design, stated up front because they are not guesses:

* **X11 only.** Input synthesis needs the XTEST extension, so there is nothing to
  automate on a Wayland session.
* **Stateless.** Every request names its target window; nothing survives a daemon
  restart, and no session id or TTL exists. Variables are returned by each run and
  re-sent in the next request's `vars`.
* **No authentication.** The daemon binds localhost for a single trusted user; that
  is the threat model. See [Security](#security-and-the-residual-risk).
* **No pipeline** on automation captures.

**Coordinate space — read this before sending a coordinate.** A window-scoped
request addresses the **client area**: `(0, 0)` is the top-left of the window's
client rectangle, which is the same origin `Screenshot()` captures from. The title
bar and borders are *not* included, and `window_id`/`geometry` in every response
are reported in that same client space. The frame rectangle (what the window
manager drew around the window) is only ever shown by the window-picker UI.

**One pointer.** XTEST drives the real, global pointer, so `POST /automation/exec`
requests are serialised: a second run waits for the first to finish, and if its own
timeout expires first it is answered `429 busy_timeout`. Reads
(`/automation/windows`, `/window`, `/state`, `/actions`, `/screenshot`) never wait.

### The pointer lock (cross-process)

The gate above is one daemon's in-process queue. The **pointer lock** is the real
cross-process one: a per-display `flock(2)` on a lock file, taken by *every* path
that injects — HTTP `exec`, a background run, the CLI `automation-run` (one-shot
and `--loop`), and the picker — so a CLI bot and an HTTP run on the same X
display can no longer inject into each other's clicks. Details:

* **Scope.** One lock per display, held across the window *resolution* of a run
  and, separately, across each single *leaf action* (one click, one `find_image`,
  one `wait_until`). The HTTP layer takes it *before* the pre-gate window lookup,
  so focus is no longer stolen while another run holds the pointer. Locking order
  is fixed: the in-process gate first, the flock second — a resolve-phase lock is
  dropped *before* a caller queues for the gate and re-taken once the gate is
  held, and a `--loop` round takes its lock after its gate — so no path ever
  waits for the gate while owning the flock. A leaf action waiting for the
  pointer can therefore only be blocked by another *process* (a CLI bot, a second
  daemon), which never queues on this gate, and the two waits cannot form a
  cycle. A caller that already holds the lock hands it down
  (`RunOptions.HeldDisplayLock`) instead of re-acquiring — flock conflicts across
  open file descriptions even within one process, so re-acquiring would be a
  self-deadlock.
* **Per action, not per bot.** A `--loop` / `loop:true` bot holds the lock for
  one action at a time and yields it in between — including *inside* a round,
  because `forever: true` is legal on a step and such a round never returns to
  release a per-round lock. An all-day bot queues for the mouse; it never owns
  the display for its whole life. Control flow (`loop`, `call`, `if_*`) and a
  `wait` hold nothing at all, which is what lets a script that sleeps between
  clicks leave the pointer free for everyone else.
* **Timeout.** A run queues for `api_pointer_lock_wait_seconds` (default 30) and
  then answers busy. `0` means *unset* (the plain-int zero cannot tell "absent"
  from "zero", so 0 gets the default); a **negative** value (`-1`) means *do not
  queue*: a held pointer is an immediate busy answer. There is no "lock disabled"
  value — the knob sizes the wait; the lock is skipped only when there is no
  shared X pointer to serialise (see below).
* **The answer.** Timeout is the SAME machine-readable code as the in-process
  gate: HTTP `429 busy_timeout`, and the engine code `pointer_busy` maps to it,
  so one code means "someone else has the pointer" whichever lock said so. The
  message names the display, the wait and the lock file; the CLI prints that
  sentence on the terminal ("another automation holds the pointer on :55; waited
  30s …"). A starved `--loop` round is a failed round that is *exempt* from the
  instant-fail runaway guard, exactly like a round whose window is not there yet:
  waiting for the pointer is the bot behaving correctly, so it retries for as
  long as the operator lets it, whatever `api_pointer_lock_wait_seconds` says.
* **Lock file location.** `$XDG_RUNTIME_DIR` when set and non-empty, else
  `os.TempDir()`; file `zen-cap-pointer-<sanitised-display>.lock` (`:` and `/`
  replaced, length bounded), mode 0600. The holder writes its pid and the display
  into the file *after acquiring* (waiters never truncate it), so `cat`-ing the
  path from a busy message shows who held the pointer last. The kernel drops the
  lock if the holder dies — that is why flock, not a pid-file convention.
* **Which runs lock.** x11 (and an explicitly-named `vfb` display): yes — their
  input is XTEST on that display. `adb`, `wda`, `vnc`: **no** — their input never
  crosses the host X pointer (adb runs `adb shell input tap` on the device,
  wda POSTs to the device's HTTP endpoint, vnc sends RFB pointer messages over
  its socket), so they cannot corrupt an x11 run's clicks. The backend is matched
  by its **canonical** name: every accepted alias is normalised once at the edge
  (`local`→x11, `android`/`scrcpy`→adb, `ios`→wda, `xvfb`/`virtualdisplay`→vfb,
  `pkg/automation` `backendOf`/`TargetSpecFromScript`; the HTTP layer writes the
  canonical type back into the merged target in `resolve`), so `type: local`
  locks exactly like `type: x11` — an alias spelling can never opt out of the
  lock of the display its input moves. Empty display (a
  headless run): no lock — there is nothing to serialise, and this is what keeps
  the headless test suite from queueing on a synthetic key.
* **What is NOT locked.** The read-only HTTP endpoints (`windows`, `state`,
  `screenshot`) take no lock: reading pixels or the window list does not conflict
  with whoever owns the mouse. A read-only *step* (`screenshot`, `find_image`,
  `wait_until`) does, because it is a leaf action and its answer must belong to
  the same instant as the clicks around it. Control flow does not: `if_found`,
  `if_pixel` and `if_window` poll their condition (which can take minutes) with
  no lock at all, so a bot waiting for a mirror to come back is not the thing
  holding everyone else off the screen.
* **Residual gap.** A process that is not zen-cap (a human dragging a window,
  `xdotool`, another automation suite) cannot see the lock and is not covered —
  the flock orders zen-cap's own injectors against each other, nothing more.

### `GET /automation/actions` — learn the vocabulary

The machine-readable catalog of every action, its `category` (the editor palette's
grouping: pointer, keyboard, waiting, vision, window, flow, system), its fields,
types, enums, defaults and example `data` payloads, plus the wire schema of a
step. Every action also carries the common `enabled` bool: `false` makes the
engine skip the step without running it (the editor's checkbox), honoured
alike in YAML scripts and in these request bodies. It is generated from
`pkg/autodsl`'s tables — **the same `Catalog()` data the `cmd/autopad` GUI builds its
property forms from**, so this endpoint and the editor cannot teach two dialects — and
`TestDSLActionSetMatchesDispatcher` (root module) fails if that table and the engine's
dispatch tables disagree, so it cannot be out of date.

```bash
curl -s localhost:4444/automation/actions | jq -r '.actions[].action'
curl -s localhost:4444/automation/actions | jq '.actions[] | select(.action=="scroll")'
```

```json
{
  "status": "success",
  "actions": [
    {
      "action": "scroll",
      "summary": "Scroll wheel clicks at a point (X buttons 4-7).",
      "category": "pointer",
      "injects_input": true,
      "fields": [
        { "name": "direction", "type": "string", "description": "Scroll direction.", "required": true, "enum": ["up", "down", "left", "right"] },
        { "name": "amount", "type": "integer", "description": "Ticks, clamped to 50.", "default": "3" },
        { "name": "enabled", "type": "bool", "description": "false = the engine skips this step without running it (the editor's checkbox). Default true." }
      ]
    }
  ],
  "step_schema": [ { "name": "x", "type": "integer", "description": "Primary x coordinate (target space)." } ]
}
```

### `POST /automation/exec` — run steps

The only write endpoint. `steps` is **exactly** the step object the YAML scripts use
(see `AUTOMATION_API.md`), so the whole script vocabulary — `loop`, `if_found`,
`if_pixel`, `if_window`, `var`, `call`, `goto`, `stop` and `${variable}`
interpolation — works over HTTP with no translation layer.

#### Request Body Schema
```json
{
  "window": "gnome-terminal",          // "active", a window id (hex 0x… or decimal), or a title/class substring
  "window_id": "0x400001",             // an explicit window id (takes precedence over "window")
  "pid": 1234,                         // target by process id
  "class": "firefox",                   // target by WM_CLASS substring
  "title": "GitHub",                    // target by title substring
  "launch": "firefox --new-window",     // start this, then wait for its window
  "target": { "type": "adb", "serial": "…" }, // optional backend selector; see "Inline target" below
  "script": "Auto Save Shopee",         // OR steps: a stored automation, resolved like the CLI's
  "last_found": {"x":309,"y":176},      // seed "the last match" for a bare click {-1,-1}
  "display": ":0",                      // X display: aimed at launch, capture and search alike
  "no_activate": false,                 // true = never raise or focus the window (neither while resolving the target, nor before a click)
  "steps": [ { "action": "click", "x": 480, "y": 320, "clicks": 2 } ],
  "timeout": "30s",                     // clamped by api_max_run_duration_seconds
  "stop_on_error": true,                // default true, like a YAML script
  "vars": { "counter": 3 },             // variables to seed this run with
  "with_log": false                      // true = include the run's log lines in the response
}
```

Omit every target field for a full-screen run (`window_id: 0` is *not* the same thing
— it is rejected, because "no window" and "window zero" are different requests). Note
the asymmetry when you thread a target through requests: responses report
`window_id`/`id` as JSON **numbers**, while requests accept them as a **string**
(decimal or `0x…`) — `jq -r '.window_id'` gives you a value you can paste straight
into `"window_id": "…"`.

#### Inline `target` — naming a non-x11 backend on the wire

`POST /automation/exec` and `POST /automation/run` accept a `target` object: the
request-level mirror of a YAML `target:` block (`AUTOMATION_API.md` section 2),
field for field. It lets an agent name the backend — an Android device, an iOS
device, a VNC server — instead of only a window on the local X display.

```json
{
  "target": {
    "type": "adb",             // x11 | vnc | adb | wda | vfb (aliases: android, ios, scrcpy, virtualdisplay, xvfb, local)
    "display": ":0",           // x11 only: which X display
    "scale": 0.5,              // capture scale factor
    "host": "192.168.1.5",     // vnc
    "port": 5900,              // vnc
    "password": "…",           // vnc (sent in clear over the localhost socket)
    "serial": "emulator-5554", // adb / vfb
    "wda_host": "localhost:8100", // wda
    "vfb_display": ":99",      // vfb: the private Xvfb display
    "vfb_serial": "…",         // vfb: the device scrcpy mirrors
    "vfb_width": 1024,         // vfb: virtual screen size
    "vfb_height": 768
  },
  "steps": [ … ]
}
```

* **Precedence.** The request merges over the stored script's `target:` block *per
  field*: a field the request sets beats the script; a field the request omits
  keeps the script's value (the same rule as the CLI's flags over YAML — a script
  named by `script:` keeps every field the request does not mention). Because the
  fields are pointers, `"serial": ""` explicitly *clears* the script's serial,
  while omitting `serial` keeps it. Display resolution: the selector's `display`
  field first, then `target.display`, then the script's — first one set wins.
* **Validation happens before any side effect.** An unknown `type` is a 400
  `bad_request` naming the accepted list; no connection, focus change, or the
  pointer gate is reached.
* **Bounds** (refused with 400 before any allocation — the `checkScale` rule
  applied to JSON **and YAML** input: the same
  `automation.ValidateTargetBounds` runs here, from `automation.ValidateScript`
  when `automation-run` / `POST /automation/validate` validate a script, and
  in front of `target.New` for every run, so a stored `vfb_width: 99999` never
  reaches Xvfb from either side): `vfb_width` 64..7680 and `vfb_height` 64..4320 px
  (Xvfb allocates w·h·4 bytes of framebuffer up front; 8K UHD is the ceiling),
  `scale` finite and in 0.05..4.0 (it resizes every capture of the run; 0 =
  unset), `port` a TCP port (1..65535), and `display`/`host`/`password`/
  `serial`/`wda_host`/`vfb_display`/`vfb_serial` at most 256 bytes (these
  strings reach `adb`/Xvfb argv and socket dials).
* **Window selectors are x11-only.** `window`, `window_id`, `class`, `title`,
  `pid` or `launch` alongside a non-x11 `target.type` is a 400: there is no
  window to select, and silently dropping the selector would let the run click
  the whole device while the caller believed it was scoped to a window. (A
  *script's* own `window:` block stays inert-but-accepted on a non-x11
  backend, as it has always been for YAML runs.)
* **Actions a non-x11 backend cannot use.** `window`, `window_state`,
  `if_window`, and `wait_until` with `wait_for: window`/`window_gone` need an X
  window: refused with a 400 naming the action and the backend when the merged
  target is `adb`, `wda` or `vnc`, and the engine raises the same named error at
  execution (`x11` and `vfb` — a real X screen — run them fine). Everything
  else — `click`, `move`, `hold`, `release`, `drag`, `type`, `key`, `scroll`,
  `wait`, `screenshot`, `find_image`, `find_text`, `ocr`, `wait_until` with
  image/text/pixel, `notify`, `log`, `run`, `file`, `clipboard`, `var`, `loop`,
  `if_found`, `if_pixel`, `goto`, `stop` — works on every backend. `GET
  /automation/actions` marks the unconditional ones with `"x11_only": true`.
* **Loops.** `loop: true` on a non-x11 backend needs no window selector: there
  is no X window for a round to re-resolve, and a looping android bot (mirror
  drops, device reappears) is a legitimate thing. The pointer gate still
  serialises every backend against every other — one daemon, one pointer model.
* **Strictness knobs keep working.** `deny_api_input` still refuses
  input-injecting batches before anything opens, whatever the backend.
  `StrictWindow` (set by looping runs) only applies to the x11 window path and
  is never silently applied to a device backend.

Headless note: a non-x11 request never touches X, so on a machine with no
display it gets past display resolution and fails (or succeeds) at the
*backend* — e.g. 500 `x_error` "failed to create automation target: adb:
initial screencap failed" rather than 503 `no_display`.

#### Response (Success - 200 OK)
```json
{
  "status": "success",
  "ok": true,
  "run_id": "r9c4d-1",
  "window_id": 4194305,
  "window_title": "Preview",
  "window_class": "org.gnome.Nautilus",
  "geometry": { "x": 100, "y": 100, "w": 800, "h": 600 },
  "screen": [1920, 1080],
  "steps": [
    { "index": 0, "action": "click",  "ok": true, "elapsed_ms": 12, "x": 480, "y": 320 },
    { "index": 1, "action": "find_text", "ok": true, "elapsed_ms": 210, "x": 812, "y": 233,
      "data": { "x": 812, "y": 233, "confidence": 0.97 } }
  ],
  "variables": { "counter": 3 },
  "stopped": false
}
```

`steps` is a trace of **every** step that ran, in execution order, including the body
of a `loop` or `if_found`; the entry for the enclosing step comes after its children
(it is recorded when it finishes). `data` is whatever the action produced — match
coordinates, a screenshot path, a window state. `x`/`y` are the coordinates the step
used, so the next request can be built from them.

A runaway `loop` cannot grow the response without limit: past 4096 trace entries (or
2048 log lines) the arrays stop and `steps_truncated` / `log_truncated` say so. Entries
are also bounded in **bytes** (16 MiB of step `data` per run): once a run's inline image
payloads have filled that budget, later entries keep their small fields and replace the
image with `data_dropped_bytes` (the size of the base64 that was dropped), so a
`screenshot inline: true` in a `loop forever` cannot accumulate megabytes per round. The
file at `path` is always complete.

#### Response (Error)
```json
{
  "status": "error",
  "error": "text \"Submit\" not found within timeout",
  "code": "step_failed",
  "step_index": 1,
  "run_id": "r9c4d-2",
  "ok": false,
  "steps": [ /* the partial trace, exactly as in a success response */ ]
}
```

`stopped_at` is the index at which execution halted — for a `stop`, for a failure that
stopped the run, and for a watchdog timeout alike. A failure still returns the partial
trace, because "how far did it get, and what did it match before that" is the useful
part of the answer; even when the target could not be opened at all the body keeps
`ok`, `run_id` and an empty `steps`.

| Status | `code` | Meaning |
|---|---|---|
| 400 | `bad_request` | malformed body, empty `steps`, unparsable `timeout` |
| 400 | `unknown_action` | the action name does not exist (`GET /automation/actions`) |
| 400 | `dangling_goto` | `goto` out of the top-level step list; never a silent success |
| 403 | `input_disabled` | `deny_api_input` is set and the batch injects input |
| 404 | `window_not_found` | the selector matched no window |
| 404 | `run_not_found` | `GET /automation/run?id=` named a run the table does not hold (finished runs are kept for 30 minutes, at most 32 of them) |
| 404 | `no_output_dir` | `GET /automation/files` on a daemon whose `output_dir` is missing or unreadable |
| 400 | `no_automation_dir` | `GET /automation/scripts` on a daemon with no `automation_dir` configured — a missing knob, not a server fault (the old 500 `x_error` read as a crash and invited retries) |
| 409 | `window_gone` | the window died between requests |
| 429 | `busy_timeout` | another run held the pointer and this request ran out of time — the in-process gate's queue AND the cross-process pointer lock answer with this one code |
| 413 | `too_large` | an explicit `max_inline_bytes` was exceeded |
| 503 | `no_display` | the daemon has no usable X connection (e.g. a Wayland session) |
| 504 | `timeout` | the run hit its deadline or `api_max_run_duration_seconds` |
| 500 | `x_error` | X protocol failure, target creation failed |
| 500 | `step_failed` | a step failed (with `stop_on_error: true`) |
| 200 | `aborted` | someone called `POST /automation/abort`; `ok` is `false` |

### `POST /automation/screenshot` — capture without the pipeline

Same target fields as `exec`, and no `after_capture_tasks` side effects whatsoever —
no clipboard write, no upload, no LLM call, and above all no annotation overlay,
which grabs the pointer and keyboard and would deadlock the agent's own input.

```json
{
  "window": "active",
  "output": "/tmp/after.png",           // path under output_dir, or an absolute path
  "region": "0,0,800,600",              // "x,y,w,h" or a shorthand (full/TL/BR/…), against the captured area
  "inline": true,
  "max_inline_bytes": 262144            // optional, never above api_max_inline_bytes (both caps are measured on the base64 text, not the PNG bytes)
}
```

```json
{
  "status": "success",
  "path": "/tmp/after.png",
  "width": 800, "height": 600, "bytes": 41233,
  "mime": "image/png", "encoding": "base64", "base64": "iVBORw0…",
  "truncated": false,
  "window_id": 4194305, "window_title": "Preview"
}
```

`output` is resolved inside `output_dir`, and a relative path that walks out of it
(`"../../etc/x"`) is refused with `bad_request` (400), before any capture is attempted. An absolute path is taken as given:
an agent that names `/tmp` gets `/tmp`.

### `GET /automation/windows` — read the window list

Every viewable client window, including untitled ones — unlike the picker listing,
which drops them.

```json
{
  "status": "success",
  "active_window_id": 4194305,
  "count": 3,
  "windows": [
    {
      "id": 4194305, "id_hex": "0x400001",
      "pid": 31337, "class": "firefox", "instance": "Firefox",
      "title": "New Tab — Mozilla Firefox",
      "geometry": { "x": 0, "y": 27, "w": 1707, "h": 933 },
      "state": { "fullscreen": false, "maximized": true, "minimized": false,
                 "demands_attention": false, "states": ["_NET_WM_STATE_MAXIMIZED_HORZ", "_NET_WM_STATE_MAXIMIZED_VERT"] },
      "active": true, "map_state": "viewable",
      "frame_geometry": { "x": 0, "y": 0, "w": 1707, "h": 960 },
      "has_pixels": true, "depth": 24, "override_redirect": false, "fully_visible": true
    }
  ]
}
```

| field | what it is, and why it is here |
|---|---|
| `geometry` | the **client** rectangle in root coordinates — the space a window-scoped run captures and clicks in |
| `frame_geometry` | the **decorated** rectangle the user sees. Different from `geometry` exactly when a window manager reparented and drew a title bar; equal on a bare `Xvfb` |
| `has_pixels` | `false` for an `InputOnly` window. SDL2, GTK and friends map a 1x1 `InputOnly` helper carrying the *app's own* `WM_CLASS`, and on a display without a window manager that helper is enumerated **before** the visible one. Grabbing one fails with an X Match error that FFmpeg reports as `failed to read frame: Permission denied`. Such windows are excluded from this list, and the reason is now reported instead of silent |
| `depth` | the window's own colour depth (bits); `0` means there is nothing to read |
| `fully_visible` | Whether the client rectangle lies wholly inside the virtual screen. X reads pixels off the screen, so a window hanging off an edge cannot be grabbed in full: the capture pastes the visible part onto a black canvas and a template in the clipped-away part will never be found |
| `override_redirect` | `true` for popups, menus and tooltips, which the window manager does not manage |

A minimized window is unmapped as far as X is concerned, so it is **not** in this
list; address it by id with `GET /automation/window?id=` instead.
Selection over this list takes the **largest** match, not the first: see
[Window targeting](AUTOMATION_API.md).

### `GET /automation/window` — read one window

`?id=0x400001` (hex or decimal) or `?class=`/`?title=`/`?pid=`. Class and title use
the engine's own matching rule: case-insensitive substring, and among several matches the
**largest by client area** — not the first in `_NET_CLIENT_LIST` order, because a toolkit
helper window (SDL's 1x1 `InputOnly`, GTK's hidden window) is often mapped first and carries
the app's own `WM_CLASS`. Several matches are listed under `candidates`, so "which window did
I get" is answerable without a second request.

### `GET /automation/state` — read the whole display

Never blocked by the input gate, so it answers while a run is mid-click.

```json
{
  "status": "success",
  "display": ":0",
  "screens": [ { "index": 0, "name": "Screen 0", "geometry": { "x": 0, "y": 0, "w": 1920, "h": 1080 } } ],
  "active_window": { "…": "as in /automation/windows" },
  "pointer": { "x": 812, "y": 233 },
  "held_buttons": [],
  "deny_api_input": false,
  "active_runs": ["r9c4d-1"],
  "max_run_seconds": 60
}
```

`held_buttons` is the pointer's live button mask, read from the X server. After a
clean run it is `[]`; a non-empty list means something left a button down, which is
what `POST /automation/abort` is for.

### `POST /automation/abort` — stop everything

Cancels every in-flight run, **every looping background run** (see
`POST /automation/run`: a run that restarts itself forever is not something
"stop everything" may leave going), *and* force-releases pointer buttons 1-3, so an
aborted `drag` cannot leave the desktop acting as if the mouse were held. It never
queues behind the run it is trying to kill. A *single-pass* background run is the one
thing left alone — it ends on its own, and stopping it mid-flight is done by name.

```json
{ "status": "success", "aborted": 1, "run_ids": ["r9c4d-1"], "released_buttons": true }
```

An optional body names **one** run, which is what an agent wants when a second
automation is also clicking on the same desktop:

```bash
curl -s $BASE/automation/state | jq -r '.active_runs[]'        # what is running
curl -s -X POST $BASE/automation/abort -d '{"run_id":"r9c4d-1"}'    # stop that one only
```

An unknown id is `400` with the ids still in flight, and an empty or absent body
means: abort every in-flight run and every looping background run. The ids of the
background loops stopped appear in `run_ids` alongside the token ids.

#### `launch` and `display` together

`display` names one screen for the whole request: the program starts there, and the
window is looked for there. That pairing is what makes a headless sandbox drivable
over HTTP — `{"display":":55","class":"scrcpy","launch":"scrcpy --window-title 'Pixel 3a'"}`
starts the mirror on a virtual display and finds it. Two details matter:

- The command runs through a shell, so **quoted arguments survive** (they used to be
  split on every space, which silently truncated `--window-title "Pixel 3a"`).
- It is then `exec`'d, so the started process *is* the program and `_NET_WM_PID`
  matching still works. If the command contains shell syntax (`;`, `|`, `&&`) it is
  not `exec`'d, and the window is then owned by a child of the pid the API waited on —
  pass `class` or `title` in that case. The same goes for an app that does not set
  `_NET_WM_PID` at all (any raw X client, a Gio app, anything on a bare `Xvfb`) —
  though the search also tries the launched program's own name against `WM_CLASS`
  and the title, so `{"launch":"/path/to/autopad"}` finds its window unaided. See
  [Launching a program and looking at it](#launching-a-program-and-looking-at-it).
- The child is reaped; launched programs no longer accumulate as zombies.
- It is started in its own process group, and a program whose window never appears
  is stopped again: the caller got nothing from it, and five copies of an app is
  the normal outcome of a retry loop that leaves them running.

### `POST /automation/run` — start it and walk away

`/automation/exec` blocks and is capped by `api_max_run_duration_seconds`, which is right
for "click this and tell me what happened" and wrong for the other half of automation: a
bot that waits for a phone window and keeps clicking all day. `POST /automation/run`
starts the same request in the background and answers immediately with an id, so a script
with `loop: forever` is now runnable over HTTP — the thing only the CLI could do before.

```bash
curl -s -X POST $BASE/automation/run -d '{
  "script": "Auto Save Shopee", "display": ":55",
  "loop": true, "between": "20s"}'
# {"status":"started","run_id":"b7e3a-1","timeout_applied":"none","watch":"/automation/run?id=b7e3a-1","abort_by":"POST /automation/abort {"run_id":"b7e3a-1"}"}
```

| field | meaning |
|---|---|
| everything `/automation/exec` takes | same body, same validation, same `resolve()`; `script` and `steps`, selectors, `vars`, `last_found`. The `loop` rows below then **add** refusals (selectors a round cannot re-resolve) and a different `timeout` default |
| `loop` | restart the script when a round ends — `automation-run --loop`, same function (`automation.RunRepeated`) |
| `between` | pause between rounds, default `5s` (the CLI default); `RunRepeated` floors it at 100 ms (a fast-failing round must not hot-spin) and a negative value is a 400 |
| `timeout` | the ceiling of **one round** for a loop (of the whole run otherwise). **A loop with no `timeout` has no ceiling**, like `automation-run --loop` without `--timeout`; an explicit one is still capped by `api_max_run_duration_seconds`, and `"none"` is accepted for a background run and not for a blocking one. A *single* background pass with no `timeout` keeps the blocking default of `30s` — it is the exec body over another transport |
| `timeout_applied` (response) | which of those the run actually got: a duration, or `"none"` — also on `GET /automation/run` |

A looping run's `window` must be something each round can find again: a `class`, a
`title`, or a plain fragment — which is adopted as the script's title selector,
**overriding** a `title:` the stored script carries, exactly as `--title` overrides the
file on the command line. What names one concrete window is refused with a 400 that
starts nothing: `window_id`, a `window` that parses as an id (`0x…` hex or decimal —
the same parser every other endpoint uses), `window:"active"`/`"interactive"`,
`window:"screen"`/`"root"`/`"none"` (the whole-screen aliases), a `pid`, and a `launch`.
Reinterpreting one of those as a title fragment — which an earlier build did — sends a
`StrictWindow` bot clicking whatever window contains the text.

These re-resolution rules are X rules. A run whose merged `target.type` is a
non-x11 backend (see "Inline `target`" above) is exempt: it has no X window for a
round to find again, so a looping `adb`/`wda`/`vnc` bot needs no selector at all —
it just retries the device each round.

A round that ends with a top-level `action: stop` is the script's own last word: it ends
the **loop**, not just the round, and the run finishes as a success. `abort` is the
other ending — the current step finishes, the round is reported as `aborted`, and no
next round starts.

The third ending is the supervisor's: **five rounds in a row that each fail in under a
second end the run as `failed`**, with the reason in `error` and in the log. A round
that fast never reached the display, so its successor fails the same way, and the
between-floor turns that into a slow permanent flood. Rounds that fail because the
window is not there *yet* (`window_not_found`, `window_gone`) are the reason a loop
exists — waiting for the phone mirror — and they never count toward the cap.

Watching one, three ways:

```bash
curl -s "$BASE/automation/run?id=b7e3a-1&since=0"          # status + log tail + cursor
curl -s "$BASE/automation/run?id=b7e3a-1&since=18412"      # only what is new (cheap polling)
curl -s "$BASE/automation/run?id=b7e3a-1&since=7&wait=40s" # block up to 40s, return on finish
curl -s "$BASE/automation/run?id=b7e3a-1&trace=1"          # include the finished round's step trace
curl -N "$BASE/automation/run?id=b7e3a-1&stream=1"         # Server-Sent Events until it ends
curl -s "$BASE/automation/runs"                       # what is running, and its last log line
```

(`GET /automation/runs` carries no log body and takes no cursor parameter — the per-run
`since` cursor belongs to `GET /automation/run?id=`; an earlier `since_all` parameter
here was parsed, used, and thrown away, and has been removed.)

```json
{ "status": "success",
  "run": { "run_id": "b7e3a-1", "script": "Auto Save Shopee", "display": ":55", "loop": true,
           "timeout_applied": "none", "status": "running", "round": 3,
           "round_started_at": "…", "steps": 9,
           "next": 18420, "lines": ["[Automation] Loop iteration 3", "…"],
           "finished": false } }
```

`status` is `running` while the bot works; the **terminal states** are `done`, `failed`,
`aborted`, `timeout` and `error` (mapped from the engine's outcome by `backgroundStatus`).
The *why* — the engine's own code (`step_failed`, `window_gone`, …) — lives in `error`,
never in `status`, so "is it still going" is a comparison against six strings.
`ended_at` and `round_started_at` are **absent** while they have no value (a finished
run carries `ended_at`; a run between rounds may still omit `round_started_at`) — a
missing field means "not set", never a zero timestamp.

`id` is required on `GET /automation/run` (its absence is a 400 pointing at
`GET /automation/runs`; an unknown id is 404 `run_not_found`). `since` must be a plain
non-negative integer — `1e5`, `1.5` and `12abc` are 400s, not silently `1` — and it
applies to **`stream=1` too**: a reconnecting stream that sends its last cursor resumes
there instead of replaying the retained log.

`wait` returns as soon as the run **ends**; if the wait expires first you get the current
state and the same cursor, which is what makes polling cheap without a subscription. Its
ceiling is **the deadline the server actually enforces**, not a number typed into the
handler: `api_max_run_duration_seconds + 60s` (the server's write timeout), less the
15 s the answer needs to be written — `1m45s` with the shipped default of 60 — and
never more than `5m` (past that, `stream=1` is the form built for it). A `wait` longer
than the limit is a 400 that names the limit, rather than an EOF arriving later.

`next` is an absolute line count, not an index into the returned tail, so a client that
polls every few seconds ships a few hundred bytes instead of the whole log. The tail
keeps 4000 lines (`dropped_lines` says how many went by). A finished run keeps its trace
for 30 minutes **or until the table overflows**: reclamation runs on every read as well
as on every start, and the table holds at most 32 finished runs, oldest-ended first —
so the retention window is a promise about freshness, and 32 is the promise about memory.
At most 8 background runs may be live; a 9th `POST /automation/run` is refused with
**429 `busy_timeout`** — the same wire code the pointer gate uses, so check the `code`
against a "the queue timed out" 429 only on `exec`. `GET /automation/runs` says which
bots are holding the slots.

`cancel_on_disconnect=1` on the streaming form stops the bot when the reader hangs up.
It is that one run and never another: a stream that closes — client or network —
aborts the run it watched and nothing else. A stream is **not** cut by the server's
write deadline (which is sized for the longest *blocking* request, not for an all-day
bot): the response re-arms its own deadline on every tick, so the stream lives as long
as the run, while a reader that stops draining the connection still loses the stream
after 60 s without losing the bot.

Stopping one:

```bash
curl -s -X POST $BASE/automation/abort -d '{"run_id":"b7e3a-1"}'
```

A background run's id is its own: `abort` looks there first, then in the in-flight token
table. **Name the run** — that is the documented way to stop a background bot.

**Run-id format.** Ids are minted per process, not guessed: a background run gets
`b<hex>-<counter>` (`newBackgroundRuns` in `api_run.go`) and an in-flight engine token
`r<hex>-<counter>` (`RunRegistry.idPrefix` in `pkg/automation/run.go`), where `<hex>` is
a 4-digit per-process nonce (`b7e3a-1`, `r9c4d-3`) so ids from two daemons cannot
address each other's runs. The examples in this document are placeholders in exactly
that shape — copy the id out of the response, never a printed example: `?id=b1` is not
a possible id and answers 404 `run_not_found`. An abort
with no body stops every in-flight run *and every looping background run*: a run that
restarts itself forever is the one job "stop everything" must be able to end, because
nothing else does (a `loop:true` body can re-write a file or re-run a program on every
round). A *single-pass* background run is the one thing a body-less abort leaves alone —
it ends on its own — so stop one by id.

### `GET /automation/scripts` — what exists, and would it run

```bash
curl -s "$BASE/automation/scripts" | jq '.scripts[] | {name, steps, valid, error}'
curl -s "$BASE/automation/scripts?valid=true" | jq '.count'   # only the ones that would run
```

Reads `automation_dir` and validates every YAML, from the *same function* as
`zen-cap automation-list` (`automation.ListStoredScripts`). With **no `automation_dir`
configured** the answer is `400 no_automation_dir`, not a 500: nothing was looked up and
nothing crashed. A file that does not parse is
listed with its error rather than disappearing, and a file with **no steps** is listed
with `valid: false` — that is what the loader does with it (`"… has no steps"`), so the
listing never calls runnable a script that cannot run. Names are compared with the
extension lowercased on both sides, so `Foo.YAML` is listed and resolved under the same
name.

`?valid=` is the HTTP half of `automation-list -valid`, filtered by the same predicate
(`automation.FilterValidScripts`): `true` keeps only the runnable scripts, `false` keeps
only the broken ones ("which script did I just break?"), and an unparseable value is a
`400 bad_request` rather than a silent return of everything. `count` is the number of
scripts the response actually carries — post-filter when one was asked for — so a client
never reads a directory total as a selection size. With no `valid` in the query the
answer is what it always was: every stored script, broken included.

Every path that reaches this directory from HTTP is read-only: an empty `automation_dir`
stays empty, and no endpoint writes the example script into it. The example is created by
the picker (`automation-picker`), which is where a human asks for it. A `script` name that
is not there is a `400` naming the missing script and listing what is.

### `GET /automation/files` — where did that screenshot go

```bash
curl -s "$BASE/automation/files?kind=image&limit=5"
# {"files":[{"name":"v_files_probe.png","path":"/media/…/out/v_files_probe.png","kind":"image","bytes":…,"mtime":…}]}
```

`kind` is `image | video | text | other`, newest first. `limit` accepts 1..500 (default
**50** when absent; anything else — including `1e3` or `2.5`, which a lenient parser
would silently read as 1 and 2 — is a 400). The answer exists
because a `screenshot` *step* writes to `output_dir` and the log only printed it; an agent
should not have to scrape its own stdout to find a file it asked for.

### `POST /automation/validate` — check a script without running it

Same validation `/automation/exec` performs internally, run *before* anything moves
a pointer, waits for a window, or costs a template read. It answers the question an
agent normally has to guess at: is this body even a script?

```bash
curl -s -X POST $BASE/automation/validate -d '{"script":"Auto Save Shopee"}'
# {"status":"success","ok":true,"script":"Auto Save Shopee","dir":"…/automations","steps":7}
curl -s -X POST $BASE/automation/validate -d '{"steps":[{"action":"wait_until","wait_for":"window"}]}'
# {"status":"error","ok":false,"steps":1,"error":"step 0: action \"wait_until\" needs at least one of window or image or text or color or target","code":"bad_request"}
```

| request | meaning |
|---|---|
| `{"script":"Name or file.yaml"}` | loads from `automation_dir` (name or file stem, as the CLI does) and validates the script, nested steps included |
| `{"steps":[…]}` | validates an inline list |
| `{"steps":[…], "class":"scrcpy"}` | validates it *as it would run*: a `wait_until`/`if_window` step may then inherit the window the request names, exactly like a YAML `window:` block |

`200` and `{"ok":true}` when it would run; `400` with the first offending step
otherwise. Nothing is executed and no display is opened.

### New actions and step fields

These exist because an HTTP agent has nothing else to lean on. They work in YAML
scripts too.

| Step | What it does |
|---|---|
| `scroll` | `direction` (up/down/left/right), `amount` (default 3, clamped to 50), optional `x`/`y` (default: last match, else the centre of the capture) |
| `screenshot` | `output`, `region`; writes a PNG and returns `path`/`width`/`height`/`bytes` |
| `wait_until` | `wait_for`: `window`, `window_gone`, `image`, `text`, `pixel`; `timeout` (default 10s). The timeout error says what was wanted *and* what was seen |
| `window_state` | reads the window back: client `geometry`, `map_state`, the `_NET_WM_STATE` atoms |
| `click: clicks` | `clicks: N` press/release pairs at **one** pointer warp (`2` is a real double-click), `click_gap` between them (default `40ms`) |
| `click: no_activate` | over HTTP the default raises and activates the window before the first press, which is what makes a later `type` land in the field you clicked. `no_activate: true` turns that off. **YAML runs never activate** — the flag is per-request, so a focusless script written before this existed still never touches focus |
| `type: chunk_runes` | runes per injection batch (default 200); the abort channel is checked between batches, so a 5000-character paste is cancellable |

### Variables across requests

There is no server-side session. A run returns its variable table, and the next
request sends it back:

```bash
curl -s -XPOST localhost:4444/automation/exec -d '{"steps":[{"action":"var","name":"n","value":1}]}' | jq .variables
# {"n":1} → send it forward:
curl -s -XPOST localhost:4444/automation/exec -d '{"vars":{"n":1},"steps":[{"action":"log","message":"n is ${n}"}]}'
```

The interpolation syntax is `${name}` — the same as in YAML scripts.

### Security and the residual risk

There is **no authentication**, by decision: the daemon binds localhost and the
machine has one trusted user. That has consequences worth stating plainly:

* `{"action":"run","command":"…"}` is arbitrary shell. So are the `file` and
  `clipboard` actions. A malicious web page that can make a simple cross-origin POST
  to `localhost:4444` (or a DNS-rebinding attack) could use them. Not mitigated.
* `deny_api_input` refuses actions that synthesise pointer or keyboard input. It does
  **not** cover `run`, `file` or `clipboard`, because those inject no X input. To
  block them too: stop the daemon. `automation.InjectsInput` is the single place to
  broaden that predicate if the policy ever changes.
* Synthetic keystrokes can re-trigger zen-cap's own global hotkeys, including the
  `Control-Shift-x` kill switch. Accepted; `GET /automation/state`'s `active_runs` is
  the hook for suppressing them if it ever bites.
* Focus cannot be verified generically (focus-follows-mouse, embedding, WMs without
  `_NET_ACTIVE_WINDOW`). Rather than pretend to detect it, the API makes the click
  focus the window by default (`no_activate` opts out, request-wide or per step) and reports the
  window it resolved (`window_id`, `geometry`, `screen`) so the coordinates in the response can
  be checked against them. Read focus and mapped state back with `GET /automation/window?id=`
  or `GET /automation/state`; that is the reality check, not an assumption in the response.


---

### The golden path

The reason all of this exists: make a windowed app fullscreen and look at the
result, from code, without a human touching the mouse.

```bash
BASE=http://localhost:4444
# 0. learn the vocabulary (once)
curl -s $BASE/automation/actions | jq -r '.actions[].action'
# 1. find the app
W=$(curl -s $BASE/automation/windows | jq -r '.windows[]|select(.class=="org.gnome.Nautilus")|.id')
# 2. confirm it is NOT fullscreen yet
curl -s "$BASE/automation/window?id=$W" | jq '.window.state'
# 3. double-click its canvas, then wait for the fullscreen transition, then look
curl -s -XPOST $BASE/automation/exec -H 'Content-Type: application/json' -d '{
  "window_id": "'"$W"'",
  "steps": [
    { "action": "click", "x": 480, "y": 320, "clicks": 2 },
    { "action": "wait_until", "wait_for": "window", "window": { "title": "Preview" }, "timeout": "5s" },
    { "action": "window_state" },
    { "action": "screenshot", "output": "/tmp/after.png" }
  ] }' | jq '{ok, steps: [.steps[] | {action, ok, data}]}'
curl -s $BASE/automation/window?id=$W | jq '.window.state.fullscreen'   # → true
```

Why this shape: the `window_id` from step 1 is a decimal string, accepted as decimal
or `0x…`; `clicks: 2` is one XTEST double-click at a single warp, so a fast app does
not see two single clicks; `wait_until` means the agent never sleeps blindly;
`window_state` asks whether the window manager *honoured* the fullscreen request
rather than whether it was sent; and the response carries the resolved coordinates so
the next request can be built from them.

### Checking a build

```bash
bash scripts/automation_api_smoke.sh                 # against localhost:4444
BASE=http://localhost:4444 bash scripts/automation_api_smoke.sh
```

It polls for readiness first (the dev watcher restarts the daemon mid-test), then
exercises enumeration, capture, `window_state`, a click, a scroll, a `wait_until` that
must time out **quickly** (the regression tripwire for the old unbounded poll loop),
abort and state. It exits non-zero on the first failure with the offending body.
Steps that need a window are skipped on a display that has none. To keep the input
steps off your own desktop, point a scratch daemon at Xvfb:

```bash
Xvfb :99 -screen 0 1280x800x24 &
DISPLAY=:99 LD_LIBRARY_PATH=$PWD/ffmpeg8/lib ./zen-cap service &
BASE=http://localhost:4444 bash scripts/automation_api_smoke.sh
```

---

## Integration Examples

### Curl
#### Capture Active Window
```bash
curl -X POST http://localhost:4444/screenshot \
  -H "Content-Type: application/json" \
  -d '{"window": "active", "output": "/tmp/active_win.png"}'
```

#### Focus and Capture Application by WM_CLASS (Launch if missing)
```bash
curl -X POST http://localhost:4444/screenshot \
  -H "Content-Type: application/json" \
  -d '{
    "class": "chromium",
    "launch": "chromium-browser",
    "output": "/tmp/chromium.png"
  }'
```

---

### Node.js / TypeScript
```typescript
import axios from 'axios';

async function captureActiveWindow(outputPath: string): Promise<string> {
  const response = await axios.post('http://localhost:4444/screenshot', {
    window: 'active',
    output: outputPath
  });
  return response.data.path;
}

async function startCollaborativeSession(webhookUrl: string) {
  await axios.post('http://localhost:4444/collaborate', {
    url: webhookUrl
  });
  console.log('Registered webhook. Waiting for user screenshot...');
}
```

---

### Python
```python
import requests

def capture_by_pid(pid: int, output_path: str):
    payload = {
        "pid": pid,
        "output": output_path
    }
    response = requests.post("http://localhost:4444/screenshot", json=payload)
    if response.status_code == 200:
        return response.json().get("path")
    else:
        raise Exception(f"Failed to capture: {response.json().get('error')}")
```

---

## Parity: what each side can do

Measured against the same script, the same display and the same coordinates. "Shared"
names the function both sides call, so a row cannot rot on one side without an edit there.

| capability | CLI | HTTP | shared implementation |
|---|---|---|---|
| run a stored script by name, stem, or path | `automation-run <which>` | `{"script":"…"}` (exec **and** run) | `automation.LoadScript` |
| run an inline step list | — (a file is the CLI's unit) | `{"steps":[…]}` | `automationAPI.resolve` |
| restart forever with a pause | `--loop --between 20s` | `{"loop":true,"between":"20s"}` | `automation.RunRepeated`; same per-round timeout rule — no `--timeout`/`timeout` means no ceiling |
| override display / class / title | `--display --class --title` | `display`, `class`, `title` | `resolve` (request beats file, both directions) |
| say whether it would run, first | `automation-list [-valid]`, `automation-run --dry-run` | `POST /automation/validate`, `GET /automation/scripts` | `LoadScript`, `ValidateScript` |
| watch progress live | stdout | log tail with a cursor, or `stream=1` | `RunOptions.OnLog` |
| stop it | `Ctrl+C`, second one exits | `POST /automation/abort {"run_id":…}` | `RunToken` / `RunRegistry`, `spec.stop` |
| step trace after the fact | stdout | always in `steps`; `?trace=1` on `GET /automation/run` | `RunResult.Steps` |
| thread state between runs | variables live inside one *run* only (a restart starts clean) | `vars` in, `variables` out; `last_found` in | `RunOptions.SeedVars`, `SeedLastFound` |
| read the screen | `zen-cap screenshot -w/-d/-r` (screen or window via `capture` + the clip/clipboard/upload pipeline; `-o` follows the API's containment — a relative path that walks out of `output_dir` is refused, an absolute path is honoured) | `POST /automation/screenshot` (`pkg/target`, region crops, `inline`) | **not shared**: different reader, shared `ResolveOutputPath` and region parser. `-w` takes `active|list|interactive|<id>`, not a class |
| list/describe windows | `zen-cap windows [-json] [-class] [-title]` | `GET /automation/windows`, `/window` | `automation.ListWindows` |
| describe one window, including a minimized one | — (`zen-cap windows` lists mapped windows; `-all` adds unmapped) | `GET /automation/window?id=` | `automation.DescribeWindow` |
| discover output files | `ls $output_dir` | `GET /automation/files` | `cfg.OutputDir` |
| one run at a time on the pointer | the cross-process pointer lock (`flock`, per display, per resolve and per leaf action) | the lock + `inputGate`, 429 `busy_timeout` | `acquireRunLock` / `withPointerLock` (`pkg/automation/display_lock.go`), `automationAPI.gate` |

Deliberate asymmetries, not debt:

- **The CLI has what the daemon cannot be:** a picker GUI (`automation-picker`), hotkeys,
  recording, and a `Ctrl+C` that aborts between steps without an HTTP client.
- **HTTP has what the CLI must not do:** refuse input when `deny_api_input` is set, cap a
  run that would hang a socket, queue instead of fighting another caller for the pointer,
  and answer 4xx *before* touching X. Those live in `guardInput`, `runTimeout`, `gate`.
- **A background run may be uncapped (`timeout: none`); a blocking one may not.** The cap
  exists to protect a client waiting on a socket, and a background run instead has an id,
  a listing and an abort. A **loop with no `timeout`** is uncapped per round on both
  sides now (the CLI's `--timeout` default is 0 = none); an explicit HTTP `timeout` is
  the ceiling of one round, still capped by `api_max_run_duration_seconds`, and the
  answer states which applied (`timeout_applied`).
- **`abort` without a body stops in-flight runs and looping background bots**, not the
  single-pass ones (see above): a loop is what "stop everything" must be able to end.
- **The runaway guard lives in `RunRepeated`, not in the HTTP supervisor.** 5
  consecutive rounds that each fail in under 1s of starting end the loop on both
  transports: a background `loop:true` run finishes as `failed` with the reason in
  its log ("Stopping run <id>: …"), and `automation-run --loop` prints the same
  sentence on the terminal and exits nonzero — a round that fast never reached the
  display, so the next one would fail the same way. Rounds that fail because the
  window is not there *yet* (window_not_found / window_gone) are exempt — that is
  the loop waiting for its mirror — and so are rounds that could not get the
  pointer (`pointer_busy`): queueing for the mouse is the bot behaving correctly,
  so a busy display never ends a loop, whatever `api_pointer_lock_wait_seconds`
  says. Any other fast failure resets on a round that took its time. The numbers
  are the constants `automation.DefaultInstantFailLimit` and
  `automation.InstantRoundWindow` (pinned against this page by
  `TestDocsQuoteTheRunawayGuardNumbers`); a caller can tune the cap through
  `RepeatOptions.InstantFailLimit` (0 = the default, negative = guard off).

Still open, in rough order of value (each of these is a real behavioural difference,
not a missing convenience):

1. **A selector that matches nothing.** There is now ONE window resolver
   (`resolveWindowSel` in `pkg/automation`: filtered listing, largest-area best
   match), and the transports differ only by an explicit `WindowPolicy`, set by
   the TRANSPORT on `RunOptions.WindowPolicy` / `RepeatOptions.WindowPolicy`
   (never derived from another flag).
   **HTTP is `MappedOnly` everywhere** — `POST /automation/exec` and a
   one-shot `POST /automation/run` resolve through the same read-only door
   (`TargetSelector.lookup`) and 404 before they touch focus; the *in-run*
   re-resolution of a loaded script's own `window:` block (`OpenTarget` under
   `perform`) is asked under `MappedOnly` too, so no HTTP shape can bind a
   minimized window; and each round of a looping run re-resolves `MappedOnly`
   and fails the round (`StrictWindow` for the miss, `WindowPolicy` for the
   minimized axis) instead of clicking whatever is under the pointer. A
   selector whose only match is a **minimized** (unmapped) window therefore
   404s / strict-fails / simply never binds
   over HTTP: an agent is never left clicking the stale root coordinates where
   that window used to be. **The one remaining, deliberate difference: the
   CLI/YAML path (`window:` selector, `TargetSpecFromScript` →
   `OpenTarget`/`ResolveWindow`) runs under `AllowMinimized`** — a script that
   is about to restore or activate its minimized window must still be able to
   name it, and a human watching a terminal can correct a wrong binding; when
   the unmapped pass wins, the run's target log says so
   (`Target window resolved: WID=… (minimized)`) rather than letting the
   geometry lie. On a genuine miss the CLI still warns and continues in
   absolute screen coordinates, which is what YAML scripts have always done.
   A bot that needs both strict rules — no absolute-space fallback *and* no
   minimized binding — must be started over HTTP.
2. **The cross-process pointer lock is in.** A CLI bot and an HTTP run on the same
   display now serialise for real: every injecting path takes a per-display `flock`
   (`pkg/automation/display_lock.go`) for the window resolution of a run and again
   for every single leaf action, so a `--loop` bot — or a `forever: true` step
   inside one round — queues for the mouse instead of owning the display, and a
   starved caller gets `429 busy_timeout` / the same sentence on the terminal after
   `api_pointer_lock_wait_seconds` (default 30; negative = do not queue, and a
   starved round is exempt from the runaway guard either way). See "The pointer
   lock" above for the file-location rule and the policy of which backends lock.
   Residual gaps: readers (`windows`, screenshots) are not locked — reading does not
   conflict — and non-zen-cap input (a human, `xdotool`) cannot see an advisory
   flock and is not covered.
3. **`GET /automation/state` does not list background runs**, so two calls are needed for
   "what is touching my desktop" (`/state` for in-flight tokens, `/runs` for bots).
4. **The reader behind "take a screenshot" differs**: `zen-cap screenshot` runs the capture
   pipeline (clipboard, upload, overlay) over `pkg/capture`, while `/automation/screenshot`
   and a `screenshot` step read through `pkg/target` with region crops. Same pixels for a
   window grab, different side effects — do not assume the CLI's flags map one-to-one.
5. **Two error vocabularies, joined by a switch.** The engine's codes (`CodeTimeout`, …)
   and the HTTP codes (`timeout`, …) are separate constant lists with a mapping whose
   `default` answers 500. `TestEveryEngineCodeHasAnHTTPStatus` keeps the lists aligned;
   adding a code without a case now fails a test rather than silently mis-reporting.
6. **Nothing tells an agent which templates a script references**, so a "template not
   found" still requires reading the YAML.
