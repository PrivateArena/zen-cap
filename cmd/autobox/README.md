# autobox — the X11 automation fixture (agent contract)

`autobox` is a standalone X11 binary that opens **one window** and paints a *declared* scene into
it: a background plus pinned images, each carrying named hit-zones. zen-cap's automation engine
treats that window like any other target — `window: {class: Autobox}` resolves it, `find_image`
matches the pinned artwork, `click`/`drag`/`scroll`/`type` land in it through XTEST — while
`autobox` records every X event and reports it over HTTP and stdout in **both** client and root
coordinates.

Its reason to exist is that two claims zen-cap's logs conflate become separate facts:

* *"the step returned ok"* — the engine's own `StepResult`;
* *"the press arrived at these root pixels, inside that zone"* — autobox's event log.

Everything below is the contract for driving it over HTTP from an agent loop. Every number quoted
was measured on this tree (see each section's locator); every command was run.

## 1. What it is, and the four things it is not

It is a **fixture**: it renders deterministic pixels, reports geometry and events, and publishes a
self-check ledger of the conditions that would make a result misleading. It is never a **judge** —
pass/fail stays with the caller (plan D4: a second matcher inside the harness agrees with itself
when both are wrong, and disagrees without saying which side is broken).

| It is NOT | Why | Where that responsibility lives |
|---|---|---|
| A matcher | A second `finder.go` inside the harness agrees with itself when both are wrong, and disagrees without saying which is broken | `pkg/automation/finder.go:95` `FindImage` |
| An assertion engine | Judgement needs policy (threshold, retries, budget) that changes per experiment | `box.sh e2e`, your own verify script, the caller of `POST /automation/exec` |
| A `pkg/target` implementation | It must *look like* a target to zen-cap, not be one | `pkg/target/x11.go:127` `X11Target.Screenshot` |
| A WM, a compositor, a screen recorder | One window, one connection, no reparenting, no overlays above other apps | — (there is no window manager on `:99`; see §8.5) |

## 2. 60-second start

Every line below runs from a fresh shell in this directory (`cmd/autobox`). Nothing here touches
the operator's desktop or the live service.

```bash
cd /media/jang/home/Deve/zen-cap/cmd/autobox
env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go build -o out/autobox .   # nested module: no cgo, no ffmpeg
./xvfb.sh up          # Xvfb :99 at 1280x800x24 (depth != 24 is refused)
./box.sh up           # the board window + its API on 127.0.0.1:4446
curl -s http://127.0.0.1:4446/health | jq '{ready,seq,checks:[.checks[].id]}'
./box.sh down         # reaps ONLY the pids box.sh recorded, then ./xvfb.sh down
```

**NEVER `go build` into the repository root's `./zen-cap`.** `cmd/autobox` is its own Go module
(`module autobox`, `cmd/autobox/go.mod`); the root `./zen-cap` binary belongs to `run.sh`'s watcher
(AGENTS.md: "Never `go build` by hand into `./zen-cap`"). `./box.sh build` is exactly the build
line above; `./box.sh service` **copies** the existing `./zen-cap` into `out/zen-cap` and runs the
copy — it never builds it.

Every verb that leaves a daemon behind (`up`, `service`, `xvfb.sh up`) starts it with **every
inherited descriptor above 0/1/2 closed** (`spawn_clean` in `box.sh`, the same wrapper in
`xvfb.sh`). A daemon that keeps a copy of its caller's stdout socket open makes that caller's
supervisor wait for an EOF that never arrives, which is how `./box.sh up` came to look hung forever
from an agent/IDE shell (`cmd/autobox/HANG_ISSUES.md`) even though the board was up and READY.

`./box.sh up` prints the board's READY line (emitted only after the first paint + X round-trip,
§4):

```
READY win=0x200003 http=127.0.0.1:4446 geom=372x800+0+0 client=0,0 root_size=1280x800 capture_w=372 spec=shopee_plate.yaml pins=2 img_at=0,40 img_size=372x767 img_center_root=186,423
```

`out/ready.json` holds the same object as JSON. Useful env for `box.sh`: `BOX_DISPLAY` (`:99`),
`BOX_RES` (`1280x800x24`), `BOX_SPEC` (`autobox://specs/shopee_plate.yaml`), `BOX_API_PORT`
(`4446`), `BOX_ZENCAP_API_PORT` (`4445`), `BOX_ZENCAP` (path to a built zen-cap, e2e only).

## 3. Coordinate spaces

There are exactly two, and the field names say which is which:

| Space | Meaning | Carried by |
|---|---|---|
| `client` | window-client pixels, origin at the client area's top-left | `Event.client`, `to_client`, `Pin.at`, `ViewPin.client_rect`, `Zone.rect_client`, `Zone.center_client`, `GET /compare?rect=`, `GET /pointer.client` |
| `root` | screen pixels, origin at the root window | `Event.root`, `Zone.center_root`, `GET /pointer.root`, `GET /geometry.client[0,1]` (the rect's root-relative origin), `READY client=` |

**1 client px == 1 root px == 1 `Step.X` unit.** There is no device-independent pixel anywhere in
this tool. A `Step.X/Y` from a *window-scoped* zen-cap run is in client space
(`pkg/target/x11.go:538` `clientOrigin`), and what XTEST is handed is root space
(`pkg/target/x11.go:566` `rootPoint`). The contrast that agents get wrong is the ADB/scrcpy path:
there `Config.Scale` resizes the screenshot and every coordinate is divided by it before injection
(`pkg/target/target.go:93-97` documents the rule; `pkg/target/adb.go:114-118` `deviceCoord` applies
it — same in `vnc.go:293` / `wda.go`). **Nothing like that happens here**: a pixel is a pixel, so a
number you read out of `/pins` can be pasted into a step unchanged.

`Event.root_from_event` is the reason the headline assertion means anything. `Event.client` comes
from `ButtonPressEvent.EventX/EventY` and `Event.root` from `ButtonPressEvent.RootX/RootY` —
straight from the event (`xwindow/pump.go:141`), never derived from a cached origin. So

```
event.root == event.client + GET /geometry.client[0,1]
```

compares **two independent sources** (the event, and a fresh `TranslateCoordinates` inside
`LiveGeometry`). If autobox computed root as `client + origin` at emit time, that check would be a
tautology and a broken client→root translation in zen-cap would sail through (plan FM10). It is
`false` only for `scope:"root"` events, where the press never touched our window (see §8.10).

## 4. The write barrier: what a `200` guarantees

`POST /pins`, `POST /board`, `POST /zones`, `PATCH /pins/{id}` and `DELETE /pins/{id}` run through
`Sandbox.Do`, which, before replying: applies the change → repaints the dirty rect → `PutImage`s it →
does one X round-trip (`Sync` = `GetGeometry(self).Reply()`, and X protocol order means every prior
request has been processed). **A 200 therefore means the pixels are in the X server: the very next
capture cannot observe a stale frame** (`sandbox.Sandbox.Do`, plan §2.1).

`READY` (and `-ready-file`) obey the same rule — they are written only after the **first**
`Present`+`Sync` (`run.go` step 5/7, `sandbox.readyLine`). The old `dummytarget` printed `READY`
with no round-trip at all (`.scratch/xvfb-lab/dummytarget/main.go:126-130`), so a script that
grepped `READY` and captured could race its own paint and match a half-drawn board.

`Peek` endpoints (`GET /geometry`, `/board.png`, `/truth.png`, `/compare`, `/events*`, `/health`,
`/pointer`) never repaint, but they are serialised on the same owner goroutine, so an `XGetImage`
can never be interleaved *inside* a chunked `PutImage` — `/compare` cannot report a false mismatch
because of a concurrent read (plan FM2).

The barrier covers **pixels only**. It says nothing about input: that is §5.

## 5. The read barrier: the sequence cursor

Events arrive asynchronously from the X server, so *no* mutation barrier can tell you an input
landed. Use the cursor, never a sleep:

```bash
BOX=http://127.0.0.1:4446
seq_before=$(curl -s $BOX/health | jq -r .seq)        # 1. where the ring is now
# 2. run the step that injects input (your side, e.g. zen-cap's API):
curl -s -X POST http://127.0.0.1:4445/automation/exec \
  -d '{"class":"Autobox","steps":[{"action":"click","x":309,"y":215}]}' >/dev/null
# 3. ask the fixture for the proof, blocking up to ?timeout=:
curl -s "$BOX/events/wait?since=$seq_before&kind=click,drag&min=1&timeout=3s" \
  | jq '.events[0] | {seq,kind,client,root,in_target,zone:.press_hit.zone,offset:.press_hit.offset}'
```

`GET /health`'s `seq` is "the seq the NEXT event will get" (`board.Board.NextSeq` post-increments,
`board/board.go:180`), and `?since=` is **inclusive** (`Seq >= since`), so `since=$seq_before`
returns exactly the events your step caused. Worked output from this board (a `find_image` +
`then: click` on the `shopee_plate` scene, §6):

```json
{"seq":2,"kind":"click","client":[309,215],"root":[309,215],"in_target":true,
 "zone":"claim_btn","offset":[0,0]}
```

Three different answers, and they must not share a response (plan §2.1):

| Answer | Meaning | What to do |
|---|---|---|
| `200 {"events":[...],"first_seq":F,"next_seq":N,"dropped":D}` | it landed | assert `press_hit.zone`, `offset`, `root` |
| `408 {"status":"no_event_yet","last_seq":M,"waited_ms":3000}` | **not yet** (or never, e.g. focus stole the keys) | widen `?timeout=`, then check `checks` (`focusNotOurs`) and `/events?kind=press` |
| `404 {"code":"no_events"}` from `GET /events/last` | **none at all** this session (or all cleared) | your step did not run, or someone reset |

If your `since` is older than `first_seq`, the events you wanted are **gone**: the ring is a fixed
cap (default 4096) and reports `first_seq` + `dropped`, so an evicted seq is distinguishable from
one that never existed. `checks.eventsOverflow` (level `error`) fires the moment `dropped > 0`, and
`/health.events` publishes `count/cap/first_seq/dropped/ring_usage_pct` live. `seq` is
process-monotonic and **never reset** — including by `POST /reset` — so a cursor you already hold
stays meaningful.

`POST /reset` (and `DELETE /events`) return `{"cleared_through_seq":N}` and answer 408-with-
`last_seq = N-1` afterwards: the clear is a **cursor move**, not an eviction — the events stay in the
ring, hidden from every reader (`api/server.go:66-80`). "Cleared" is expressed by its OWN field:
`GET /events` and `/health.events` both carry `cleared_through_seq`, while `dropped` counts **real
evictions only** — the same number `checks.eventsOverflow` reads, so the ledger and the endpoints
can never disagree (review 5a: the old fold made a 5-event clear report `dropped:5` with a quiet
`eventsOverflow`). A reset also cannot retroactively catch a press the server had not yet delivered,
which is exactly why `/events/wait?since=` is the primary read path.
`POST /reset?pins=all` additionally clears the SCENE **and paints the cleared pixels away** (it runs
through `Do` with `MarkAll`; the events-only case stays a `Peek` and never repaints — review Fix 2,
`TestResetPinsAllRepaintsGhosts`). With `?pins=all` the reply's `cleared_through_seq` still means the
event cursor; the pin removal is the same operation `DELETE /pins/{id}` performs, for every pin.

## 6. The scale rule (read this before cutting a template)

Three widths, one invariant:

| Name | Meaning | Where it comes from |
|---|---|---|
| `natural_w` | width of the decoded image **file** | `image.DecodeConfig` (`spec.ProbeAndDecode`) |
| `scale_ref_w` | the width of the capture in which this image's pixels are natural — **the number you put in the step's `scale_ref`** | the spec's `scale_ref_w` (defaults to `natural_w`), echoed by `GET /pins/{id}` as `scale_ref_w` |
| `capture_w` | the width of the frame zen-cap will actually capture | **the spec: `capture.scope`/`width` — the SANDBOX decides.** `window` scope ⇒ the client width; `screen` scope ⇒ `capture.width`. `GET /geometry.capture_w` only REPORTS the board's number (the presenter's client width is a default the owner overwrites on every refresh, `sandbox/sandbox.go` `setGeo`); it is the number an agent divides by, so it is declared, never measured |

**Source of truth (review Fix 1).** `capture_w` is a BOARD property declared by the spec (or by
`-capture-scope/-capture-width`), not an X fact. `xwindow.LiveGeometry` fills `Geometry.CaptureW`
with the client width as a documented default and the sandbox **overwrites** it with
`Board.CaptureW` on every refresh (`sandbox.setGeo`: Prime, `Do`, `Peek`, Map/Configure), so
`GET /geometry`, READY/`-ready-file`, `GET /board`'s `capture` and every `engine_scale` divide by
ONE number. A screen-scoped board (`capture: {scope: screen, width: 1280}` in a 372-px client)
answers `capture_w: 1280` everywhere — pinned by `TestGeometryCaptureWScreenScope` (`api`) and
`TestCaptureWStampedFromBoardEveryRefresh` (`sandbox`). Pre-fix `/geometry` answered the client
width there: the exact FM3 failure mode, produced by the fixture itself.

The engine computes `f = capture_w / scale_ref_w` and resamples the template by `f`
(`pkg/automation/actions.go:1301` `templateScale`, band-checked at `:1291-1292`). The fixture is
correct iff the artwork is on screen at exactly that scale:

```
render_w = round( natural_w * capture_w / scale_ref_w )      // the rule
on-screen scale = render_w / natural_w == capture_w / scale_ref_w == engine f
```

Implemented in exact integers by `board.RecommendedRenderW` (`cmd/autobox/board/geometry.go:154`),
pinned by `TestRecommendedRenderW_PlanCases` (`board/geometry_test.go:11`) for the two numbers that
matter and by `TestMirror560SpecRendersTheMirrorWidth` (`assets/specs_test.go:173`) for the mirror
case: `RecommendedRenderW(112,372,682) == 61`, `RecommendedRenderW(372,372,372) == 372`,
`RecommendedRenderW(112,560,682) == 92`.

**Worked example 1 — the crop (`assets/specs/shopee_plate.yaml`).** `save_december_crop.png` is
112×20 and was cut from a **682**-wide frame, so it declares `scale_ref_w: 682`. In the 372-px-wide
board: `render_w = round(112*372/682) = 61`, engine `f = 372/682 = 0.5455`. Measured with zen-cap's
own matcher against the committed 372-wide plate:

* at `f = 0.5455`: best match **centre** `(309,175)` in plate px, **score 0.9060**, correlation 0.9281;
* at 1:1 (the §4.1 miss): `(315,175)`, **score 0.3862**, correlation 0.1840 — the search still
  *answers* (a position, and one only 6 px away), it just means nothing: the score is far below any
  usable threshold, so the failure reads as "the matcher is flaky" rather than "the scale is wrong".

The two score/correlation pairs are pinned upstream by `TestDocScaleMarginsAreReproducible`
(`pkg/automation/doc_numbers_test.go:73-77`); the rect, the 61×11 render and the (309,215) centre are
pinned here by `TestShopeePlateZoneIsWhereTheCropMatches` (`assets/specs_test.go:303`).

`checks.pinNotAtEngineScale` (level **error**) fires whenever a pin deviates from the rule, and
`ViewPin.at_engine_scale` publishes the same fact per pin. On the *live* board the same step reports
confidence 0.9900 / correlation 0.9987 (`./box.sh run integration/zen-cap/find_and_click.yaml`),
because the artwork it now matches is the fixture's own 61×11 paint sitting on top of the plate's
copy — not the plate file. Expect the live score to be *higher* than the plate-only 0.9060; the pair
that matters for the rule is 0.9060 vs 0.3862.

**The engine anchor (the #1 trap).** `pkg/automation/finder.go:408` builds the match as
`MatchDetail{X: cx + nW/2, Y: cy + nH/2}`: the found point is the match **CENTRE**, and
`setFound`/`click x:-1 y:-1`/`then: click` click *that*. Verified on the live board — the step
reported `x:309 y:215` and the fixture logged the press at client `(309,215)`. Consequence, and the
reason the spec declares what it declares: **a zone rect is declared at the measured TOP-LEFT, so
its centre is where the engine lands, for free — no `offset_x`/`offset_y`.** So the plate's zone is
`[279,170,61,11]` (plate px: the 61×11 rect centred on `(309,175)`), and because the plate is
pinned at `[0,40]` 1:1 that is client `(279,210,61,11)` whose centre — the click point — is
**client (309,215) == root (309,215)** on `:99` with the window at (0,0):

```bash
curl -s http://127.0.0.1:4446/pins/december_crop | jq '.client_rect, .zones[0].center_client'
# [279,210,61,11]  ->  [309,215]
```

**Worked example 2 — the plate itself.** `shopee_plate_372.png` is a 372-wide *capture*:
`natural_w = 372`, `scale_ref_w` defaults to `natural_w`, `render_w = round(372*372/372) = 372`
(1:1). A crop cut from it still needs `scale_ref: 372` in the step, not 682.

**When NOT to pass a `scale_ref` — `assets/specs/two_buttons.yaml`.** That board reproduces the old
lab geometry (300×200 window at +120+520, sprite at client (60,100)) and pins both sprites
`fit: none`, `scale: 1.0`, `scale_ref_w: 300` — painted 1:1 in a 300-px client, so the engine's
`f = 300/300 = 1` and a script must pass **no `scale_ref` at all** (if a number is passed it is
300). Copying `scale_ref: 682` from the other spec would make the engine search
`round(112*300/682) = 49` px while the screen shows 112 px — the same guaranteed miss, mirrored.

**Two bands — which one `engine_scale_in_band` reports.** The **OUTER** band is the matcher's own
`checkScale` guard, `0.25..4.0` (`maxScaleFactor`, `pkg/automation/finder.go:189`): the FIXTURE
refuses it at pin time with a 400 naming `maxScaleFactor` (`board/pin.go:17-18` mirrors it), so a
pin whose factor is outside it never reaches the board at all. The **INNER** band is the
step-level `0.4..2.5` (`plausibleScaleMin/Max`, `pkg/automation/actions.go:1291-1292`, applied by
`templateScale` at `:1301`): that is what `ViewPin.engine_scale_in_band` reports, and what the
ENGINE refuses at run time — permanently, on every frame. The nesting is the point: a factor in
`0.25..0.4` or `2.5..4.0` is pinnable but unrunnable, and `checks.scaleRefOutOfBand` (warn) is the
light for that band while `scaleRefUnmatchable` stays quiet:

```bash
curl -s -XPOST http://127.0.0.1:4446/pins -d '{"id":"b","image":"autobox://imgs/play_button.png","at":[10,750],"scale_ref_w":1000}' | jq -c '{engine_scale,engine_scale_in_band}'
# {"engine_scale":0.372,"engine_scale_in_band":false}  <- pinnable, and the engine WILL refuse it;
#                                                        /health now carries scaleRefOutOfBand (warn)
curl -s -XPOST http://127.0.0.1:4446/pins -d '{"id":"b2","image":"autobox://imgs/play_button.png","at":[10,760],"scale_ref_w":1860}'
# 400 {"code":"bad_request","error":"pin \"b2\": scale 0.2 is outside the engine's maxScaleFactor band [1/maxScaleFactor, maxScaleFactor] = [0.25, 4] (pkg/automation/finder.go:189) — the engine would refuse this template, so the fixture refuses it at pin time"}
#      ^ the pin is named ONCE (the api wrapper used to repeat the `pin "b2":` the board error already carries)
```

## 7. Endpoints

Bound to `127.0.0.1` only. `box.sh up` uses `127.0.0.1:4446` (`BOX_API_PORT`); the binary's own
default is ephemeral `-http 127.0.0.1:0`, and the real port is in `READY`/`ready.json`/`/health`.
Generated from `api/routes.go` (23 routes — the same table `GET /actions` serves, and
`api/testdata/schema.golden.json` locks the JSON keys).

| Method Path | Barrier | Purpose | Errors |
|---|---|---|---|
| `GET /actions` | — | the machine-readable version of this table: every route, every param with bound+default, an example request/response, the exact error codes | 405 |
| `GET /health` | Peek | liveness, `ready`, `seq`, ring stats, counters, `held_buttons`, the check ledger | 405 504 |
| `GET /geometry` | Peek | client+frame rect, live root size, `capture_w`, map_state, depth/bpp, focus, obscured-above ids | 405 503 504 |
| `POST /board` | **Do** | replace the whole scene (the YAML shape, in JSON) | 400 405 413 415 503 504 |
| `GET /board` | Peek | the scene in the shape `POST /board` **accepts** (round-trippable; uploads come back as `sha256:<12>`) | 405 503 504 |
| `POST /pins` | **Do** | add/replace one pin (`image` **or** `image_b64`) | 400 405 413 415 503 504 |
| `GET /pins/{id}` | Peek | the resolved **ViewPin** for one pin: render, both scales, `at_engine_scale`, `clipped`, zones with `center_client`/`center_root` | 400 404 405 503 504 |
| `DELETE /pins/{id}` | **Do** | remove a pin (vacated rect repaints); unknown id → 404 naming every known id | 404 405 503 504 |
| `POST /zones` | **Do** | add one zone to a pin, rect in **source** px | 400 404 405 413 503 504 |
| `PATCH /pins/{id}` | **Do** | `{visible:bool}` — hide/show without losing zones (an invisible pin is excluded from painting **and** every hit-test, `board/hittest.go:41`, pinned by `TestHitTestInvisiblePinExcluded`) | 400 404 405 503 504 |
| `POST /images` | — (fs) | `{name,image_b64}` → store under `--upload-dir` so a frame *sequence* is uploaded once and pinned by name | 400 405 413 415 |
| `GET /images` | — | list `--images-root` + upload-dir sources (**not** the embedded `autobox://` names — see §8.13) | 405 |
| `POST /reset` | Peek, **Do with `?pins=all`** | hide events (`?pins=all` also drops pins and repaints the vacated pixels) → `{"cleared_through_seq":N}`; never resets `seq` | 400 405 503 504 |
| `DELETE /events` | Peek | hide events only → `{"cleared_through_seq":N}` | 405 504 |
| `GET /events` | Peek | `?since=` (INCLUSIVE) `&kind=csv&limit=1..500` → `{events,first_seq,next_seq,dropped,cleared_through_seq}` (`dropped` = evictions only) | 400 405 504 |
| `GET /events/last` | Peek | newest event, or 404 `no_events` | 404 405 504 |
| `GET /events/wait` | Peek, parked | `?since=&kind=&min=1&timeout=10s` (1ms..5m) → 200 or **408 `no_event_yet`**; wakes on a matching event, the timeout, the client leaving, and `POST /shutdown` | 400 405 408 503 504 |
| `GET /pointer` | Peek | `XQueryPointer`: root px, client px (`TranslateCoordinates` of that root point), `in_window` = the pointer is over our client area (containment, not the `child` flag — see §8.1) | 405 503 504 |
| `GET /board.png` | Peek | the composited **content** layer as PNG (no overlay) | 405 503 504 |
| `GET /frame.png` | Peek | content + overlay; 409 `overlay_off` naming `-overlay` when the overlay is off | 405 409 503 504 |
| `GET /truth.png` | Peek | `XGetImage` of our own client drawable — the pixels the engine's next capture sees | 405 503 504 |
| `GET /compare` | Peek | `/board.png` vs `/truth.png` over `?rect=` or `?zone=` (default whole client area) — the reply's `rect` is the CLIENT rect that was really compared; a rect outside the client area is a 400 (**read the `rect` back, see §8.14**) | 400 404 405 503 504 |
| `POST /shutdown` | — | reply, flush, delete `ready.json`, Broadcast the ring (releasing parked waiters), then the same orderly teardown as SIGTERM | 405 |

`GET /actions` is the machine-readable form of this table; ask it instead of trusting a doc:

```bash
curl -s http://127.0.0.1:4446/actions | jq '{count,actions:[.actions[]|"\(.method) \(.path)"]}'
# {"count":23,"actions":["GET /actions","GET /health","GET /geometry","POST /board","GET /board", ...]}
curl -s http://127.0.0.1:4446/actions | jq '.actions[]|select(.path=="/events/wait")|.errors'
# ["400","405","408","503","504"]
```

Error envelope (the parent's shape): `{"status":"error","error":"...","code":"..."}`. Codes by
class (`api/server.go:144-180` is the classifier): `400 bad_request` (always naming the bound or the
accepted set), `400 image_not_found` / `400 image_not_permitted` (note: **400**, not 404 — the body
names the schemes tried), `404 pin_not_found` / `zone_not_found` / `no_events`, `405` wrong method
(Go's `ServeMux`, no envelope), `408 no_event_yet`, `409 overlay_off` (the only 409 the code
emits), `413 limit_max_pins` / `limit_max_zones_per_pin` / `limit_image_bytes` / `limit_body_bytes`,
`415 undecodable_image_source`, `503 not_ready` / `run_stopped`, `504 sandbox_timeout`
(carrying `queued_ops`/`last_op`).

## 8. Gotchas

Each one is a way a green run means something other than what you think. Items 1–12 are the twelve
the plan's row 39 names; 13–18 are behaviours (and one measured limitation) this build has that the plan did not foresee.

1. **The cursor is in the capture.** `pkg/av/device.go:73` sets `draw_mouse=1` and `xcbgrab.c:479`
   draws the cursor for window-scoped grabs too, so two identical runs can score differently
   depending on where the pointer parked — and a click leaves the pointer *on* the artwork it just
   clicked. `GET /pointer` and `checks.pointerOverPin` (info) tell you; warp away before comparing.
   `in_window` IS the flag you want now: it is containment of the pointer's ROOT point in the
   client rect, computed from a fresh `TranslateCoordinates` (`xwindow/readback.go` `Pointer`,
   pinned by `TestLivePointerInWindow`), so it reads `true` with the cursor anywhere on a
   childless board's artwork — and `client` is that same translation, not root minus a cached
   origin. The retired formula was `SameScreen && Child != 0`, and `Child` names the *inferior*
   under the pointer **relative to** the queried window: measured on `:99` it answers `0x0` with
   the pointer dead centre on a childless 300×200 window, which is why the old field read
   `false` while the cursor sat on the artwork.
2. **Alpha pins are composited.** A PNG with alpha<255 paints the *composited* result over the
   background, not the template's raw RGB, so a colour-score mystery follows. `checks.pinHasAlpha`
   (warn) names the pin; the fixture's `AlphaMode` is `over` by default (`composite/render.go`).
3. **Expose/obscuring and the repaint policy.** Xvfb has no backing store: an exposed, unmapped or
   resized window's pixels are undefined until repainted. `sandbox.handleRaw` marks the exposed rect
   (or everything, on map/configure) and repaints immediately, and `CwBackPixmap=None` stops X
   clearing underneath us — but the guarantee is only "repainted by the time the next request is
   answered". If another window covers the board, `/compare` still says `identical` (both sides read
   the same clipped drawable) while the engine sees black: that is `checks.obscuredAbove` (warn, with
   `obscured_above` window ids in `/geometry`) and why e2e leg (a′) compares **zen-cap's** PNG to
   `GET /board.png` instead of trusting `/compare`.
4. **The InputOnly twin.** SDL-style toolkits map a 1×1 `InputOnly` window with the same `WM_CLASS`,
   and with no WM the enumeration walks raw root children, where that helper sorts *first*; grabbing
   it is a Match error that FFmpeg calls "Permission denied" (`.scratch/xvfb-lab/README.md`, the
   2 December post-mortem). `--helper` creates one deliberately (FM14 decoy) and
   `checks.helperPresent` (info) says so; `pkg/display/x11.go:184` filters such windows out.
5. **Focus under no WM: keys follow the pointer.** A `type` step "reports ok and delivers nothing"
   when the keys went elsewhere. zen-cap only *asks* the WM for focus
   (`pkg/target/x11.go:323-327` `ewmh.ActiveWindowReq`), and on `:99` there is no WM to ask.
   `checks.focusNotOurs` (warn) is the early-warning light and `GET /events?kind=key` makes "0 keys"
   an explicit fact. Measured here: the fresh board reports `focus_win: 1` — that is
   `xproto.InputFocusPointerRoot` (`xgb@v1.3.0/xproto/xproto.go:3227-3228`, where
   `InputFocusNone` is 0; the check's message names whichever of the two it is) — plus
   `focusNotOurs`, and e2e leg (f) still got 2 key events **because the pointer was inside the
   board** at that moment: with PointerRoot focus, *where the pointer is* decides where keys go.
6. **Largest-match window selection.** `selectWindow` takes the **largest** area match, not the
   first (`pkg/automation/windows.go:306-321`), so a stale second board with `WM_CLASS=Autobox`
   can win. `checks.duplicateClass` (warn) lists the ids (`Window.DuplicateClassWins`: EWMH first,
   bounded two-level `QueryTree` after).
7. **int16 coordinates.** The X protocol carries window positions and event coordinates in int16, so
   `-x 40000` is not a position: `Config.Validate` (`cli.go`) refuses it —
   `./out/autobox -display :99 -x 40000` exits 1 with "does not fit the int16 window coordinate the X
   protocol carries" (only `-print-config` downgrades that to a note and exits 0) — and `run.go:123`
   applies the same bound to a spec's `x/y`. Negative coordinates are legal and real (the lab's
   `-350,300` placement), which is why client coords can be negative while root coords are not.
8. **Ring eviction.** Default cap 4096 (`-max-events`); a 100-character `type` is ~200 key events.
   Read `first_seq`/`dropped` (and `cleared_through_seq`, which says "cleared", never `dropped`)
    before concluding "the click never happened" — and remember modifiers
   are counted in `Health.modifier_key_events`, not the ring, precisely so a long `type` cannot evict
   the click you came back for (FM19).
9. **The fixture's resampler is not the engine's.** `composite.Scale` offers the four
   `x/image/draw` scalers (`catmullrom|bilinear|approx_bilinear|nearest`, `-resample`) and there is
   deliberately **no** `box`: zen-cap shrinks with its area-weighted `areaScale`
   (`pkg/automation/finder.go:264`), which the module boundary forbids importing, and naming our own
   average after it would be a lie (plan D6). The fixture emulates a *device mirror*, not the
   engine's resample — `nearest` and `approx_bilinear` exist as the deliberate hostile cases: pick
   them and the on-screen artwork is aliased/blurry in ways the engine's shrink is not, and a score
   drop you see there is a resampling difference, not a bug in `finder.go`.
10. **`scope:"root"` means the click MISSED.** A press on the root window is recorded (and never
    paired into a click) so "went somewhere else" is distinguishable from "the step never ran"
    (plan D8). `root_from_event` is `false` on exactly those events.
11. **`same_screen` decides whether the cursor is drawn at all.** `xcbgrab.c:479` guards on
    `c->draw_mouse && p->same_screen` — `same_screen` is the `XQueryPointer` answer for "is the
    pointer on the same screen as the captured window". On one-screen Xvfb it is always true, so the
    cursor is *always* composited (gotcha 1); on a multi-screen server a pointer parked on another
    screen silently changes the pixels between runs.
12. **No WM: placement is exact, and keys follow the pointer.** Two consequences of the same fact.
    Placement: under Xvfb a normal (`override_redirect: false`) window lands exactly at `x,y` and *is*
    listed by `pkg/display`, while `override_redirect: true` would keep a real WM from listing it in
    `_NET_CLIENT_LIST` — so `window: {class: Autobox}` would stop resolving exactly where a human is
    watching (plan D7); `always_on_top: true` asks `ConfigureWindow(StackMode=Above)` instead, and
    `checks.alwaysOnTopUnsupported` (warn) says when the server ignored it. Keys: with no WM to set
    focus, the focus is `PointerRoot` (`xproto.InputFocusPointerRoot`, `xgb@v1.3.0/xproto/xproto.go:3228`)
    and typing goes to whatever window the pointer is over — see gotcha 5 and e2e leg (f).
13. **`GET /images` does not list the embedded assets.** It lists `--images-root` and the upload dir
    only, so on a stock board it answers `{"count":0,"images":null}` even though
    `autobox://imgs/shopee_plate_372.png` exists. The embedded names are the files in
    `assets/imgs/` + `assets/specs/` (`assets.Names()`); a bad *spec* name does list them
    (`autobox -check -spec autobox://specs/nope.yaml` → "embedded specs: specs/mirror_560.yaml, …").
14. **`GET /compare` compares exactly the rect it reports.** With `-overlay off`,
    `GET /board.png` and `GET /truth.png` are byte-identical (measured: same 487359 bytes), the
    whole-client-area `/compare` really diffs 372×800 px, and so does every narrower query:
    `?rect=279,210,61,11` and `?zone=claim_btn` both translate the CLIENT rect into the
    readback's local space (`xwindow.Readback` still answers with bounds `(0,0,dx,dy)`, so
    `compare` takes one rect per image — `api/png.go`), and the reply's `rect` is the **client**
    rect that was actually compared. A rect with no pixel inside the client area is a **400**
    naming the bound (it used to be a vacuous `{"identical":true,"rect":[0,0,0,0]}`, which is the
    one answer that must never be read as a pass); a rect that hangs off an edge is clamped and
    says so in `note`. Pinned by `TestCompareZoneComparesTheZonesPixels`,
    `TestCompareRectNotAtOrigin` and `TestCompareRectCountIsTheWholeRect`. **Still read `rect`
    back**: it is the extent the numbers cover.
15. **`GET /board` and `GET /pins/{id}` are different shapes on purpose.** `GET /board` returns the
    scene in the shape `POST /board` *accepts* (`window/capture/background/overlay/pins/report`, each
    pin `id,image,at,fit,scale_ref_w,visible,zones[{id,rect}]` in **source** px) — round-trippable,
    and it does **not** carry `render`, `engine_scale` or zone centres. The audit view is
    `GET /pins/{id}` (a `ViewPin`: `render`, `render_scale`, `engine_scale`, `at_engine_scale`,
    `client_rect`, `clipped`, and zones with `rect_source`/`rect_client`/`center_client`/
    `center_root`). To answer "where exactly will the click land", read `/pins/{id}`; to answer
    "what is the scene", read `/board`. Note also that `GET /board` returns an embedded image as
    `imgs/x.png` (scheme stripped), which `POST /board` cannot resolve — re-post `autobox://imgs/...`.
16. **A `scroll` surfaces ~50 ms after the last wheel release, with no further input.** The wheel
    presses are accumulated (`--scroll-coalesce`, default 50 ms, `board/gesture.go:83`) and the
    owner arms a timer on `Machine.PendingDeadline` (`sandbox/repaint.go:73-76`,
    `sandbox/sandbox.go:925`), so `scroll{ticks:3}` appears on its own: measured 50 ms between
    `POST /automation/exec` returning and `GET /events/wait?kind=scroll` answering (box.sh e2e leg
    (e) prints the number). Polling `/events` for 30 ms and giving up is a false negative; injecting
    a second input to "flush" it is the behaviour FM22 forbids.
17. **Hit-test rules, stated.** Overlapping pins resolve by `ZOrder`, ties to the **later-defined**
    pin; within a pin the **smallest** enclosing zone wins (`board/hittest.go:37-55` `topPinAt`, `board/hittest.go:63-79` `HitTest`, smallest-zone rule at `:75-76`). A pin with
    `visible:false` is excluded from painting and from every hit-test. So on the `shopee_plate`
    board the click resolves to `december_crop/claim_btn` (defined later), even though
    `plate_frame/claim_btn` is the identical client rect.
18. **`RootSize` is read live per connection; the RESIZE transition is only proven where the
    server can perform one.** `xwindow.LiveGeometry` re-reads `GetGeometry(root)` on every call —
    never `Setup()` (plan FM12). What `TestLiveRootResizeFollowsLiveConnection` proves on THIS box:
    two private Xvibs (1024x768 and 800x600) in one test process, each window reporting **its own**
    server's root size (no process-global cache, no cross-connection leak). What it **cannot**
    prove here: the follow-a-live-root-resize transition — plain Xvfb's RandR 1.2 exposes ONE mode
    and refuses `RRSetScreenSize` (measured: the root never changes size; the test logs the refusal
    and does not claim more). The mechanism is in place and the test passes unmodified on any
    server that honours RandR resize; on Xvfb the remaining gap is exactly "a root resize with no
    ConfigureNotify to our window".

## 9. Self-checks (`/health.checks`, `Event.checks`)

`checks.Run` produces the ledger (`cmd/autobox/checks/checks.go`); the owner re-reads
`LiveGeometry` and re-stamps the ledger for **every** op, `Do` or `Peek`
(`sandbox/sandbox.go:845-847`), plus after every repaint (`sandbox/repaint.go:180`) and every event
append (`sandbox/feedback.go:99`). Two ids are `error`, two are `info`, the other fifteen are
`warn`:

| id | level | it means |
|---|---|---|
| `pinNotAtEngineScale` | **error** | the screen shows the pin at a width the engine will not search for — the §6 rule, both numbers quoted |
| `eventsOverflow` | **error** | the ring evicted events (`dropped > 0`): a cursor reading an old `since` now reads a hole |
| `pointerOverPin` | info | the cursor sits inside a pin's rect, so it may be composited into the next capture (§8.1) |
| `helperPresent` | info | `-helper` is on: an InputOnly WM_CLASS twin exists *on purpose* |
| `pinClipped` | warn | part of the pin hangs outside the client area and is never painted |
| `boardOffscreen` | warn | the client rect is not fully on the live root: `missing_w/missing_h/lost_zones`; the engine's capture pastes black for the invisible part (`pkg/target/x11.go:168` `visibleClip`) |
| `unmapped` | warn | `map_state != viewable` — the server has no pixels for us |
| `depthUnsupported` | warn | `(depth,bpp)` outside (24,32)/(32,32): the PutImage/GetImage byte layout is not what we assume |
| `scaleRefOutOfBand` | warn | `capture_w/scale_ref_w` outside `0.4..2.5` → `templateScale` errors, the engine refuses every frame; this is the band `ViewPin.engine_scale_in_band` reports (§6) |
| `scaleRefUnmatchable` | warn | the factor is outside `0.25..4.0` → `checkScale` rejects the resample. On the HTTP path you normally see `scaleRefOutOfBand` instead, because `POST /pins` refuses the `0.25..4.0` band itself with a 400 (§6); the code's own example is that a factor of 0.1 fires both and 0.3 fires only `scaleRefOutOfBand` (`checks/checks.go:543-544`) |
| `templateTooSmallAfterScale` | warn | the scaled template's min dimension is < 8 px: too small to discriminate |
| `zoneZeroArea` | warn | a zone rect has zero area, so its centre is not a pixel of anything |
| `zoneOutsideSource` | warn | a zone rect leaves the source image |
| `pinHasAlpha` | warn | alpha is composited; the frame's RGB ≠ the template's raw RGB |
| `duplicateClass` | warn | other windows share `WM_CLASS=Autobox` and the engine picks the largest |
| `obscuredAbove` | warn | windows are stacked over us — `/compare` stays green while the engine sees black |
| `focusNotOurs` | warn | focus is not our window, so a `type` step can report ok and deliver nothing |
| `alwaysOnTopUnsupported` | warn | `always_on_top` was asked for and something is still above us |
| `notReady` | warn | no `LiveGeometry` result yet — nothing in this ledger is backed by a real read |

`Event.checks` is the ledger **stamped at the moment that event was appended**, which is what makes
a post-hoc question answerable: "was the board off-screen when this click landed?" is a property of
the past, not of now, and re-deriving it later is impossible. The stamp never *explains* the event
— it says which conditions were live, so a green `press_hit` with `checks:["obscuredAbove"]` reads
differently from one without. A fresh `./box.sh up` board carries `focusNotOurs` and `pinClipped`
(the 372×767 plate at `y=40` in an 800-px client hangs 7 px off the bottom) — both are expected on
the default scene, not a failure.

## 10. Safety

* **`:99` only.** `BOX_DISPLAY` defaults to `:99`; `xvfb.sh`, `box.sh` and the binary each refuse
  `:0`/`:0.0` on their own (verified: `DISPLAY=:0 ./out/autobox` → exit 1 with AGENTS.md quoted in
  the message; `BOX_DISPLAY=:0 ./box.sh …` → exit 1). The human opt-in is `AUTOBOX_ALLOW_REAL=1`
  (`box.sh`) / `-allow-real-display` (binary), and it is *deliberately* not enough for `wmcheck`,
  which prints the WM-dependent cases and runs nothing (plan D13).
* **Ports.** autobox API `127.0.0.1:4446` (`BOX_API_PORT`), the **private zen-cap** API
  `127.0.0.1:4445` (`BOX_ZENCAP_API_PORT`). `:4444` — the operator's live service — is
  **hard-refused for both variables with no escape hatch** (verified:
  `BOX_API=http://127.0.0.1:4444 ./box.sh health` → exit 1 "This driver never speaks to it"). A
  port already bound by a process box.sh did not start is refused, never adopted (`ss -ltnp`).
* **No input injection, ever.** The shipped binary issues no XTEST, no key grabs, no pointer warps:
  it only reads events and pixels (`Pump` calls `WaitForEvent` and nothing else). The only
  pointer-moving code in the module is in `_test.go` files behind `requireScratchDisplay`, which
  SKIPS on `:0`/`:0.0` (plan row 34 / FM26).
* **No notifications, no self-re-exec.** No dbus/notification path exists in `cmd/autobox`, and
  there is no `exec.Command(os.Executable())` — the two incidents AGENTS.md records (per-iteration
  `notify-send`; a ~1500-generation re-exec loop) are prevented by absence, not by a flag.
  `box.sh service` additionally writes `disable_notifications: true` into its private config.
* **`box.sh` owns and reaps only its own pids.** Children are recorded in `out/box.pids` and killed
  from that file, plus a sweep of processes whose `/proc/<pid>/exe` lives under this `out/` —
  never `pkill -f`, which matches the invoker's own command line (and once ended a dev loop). It
  never restarts `run.sh` and never builds into the repo's `./zen-cap`.
* **Refusals happen before anything starts.** The display/port guards run ahead of the verb
  dispatch, so a refused invocation leaves no process and no file behind.
* Limits are enforced before allocation (`spec.ProbeAndDecode` reads headers first; caps
  `maxPins 64`, `maxZonesPerPin 256`, `maxImages 256`, `maxImagePixels 16777216`, `maxImageDim 8192`,
  `maxImageBytes 32 MiB`, `maxEvents 4096`, `maxTrailPoints 256`, `maxRequestBodyBytes 40 MiB`,
  `maxIDLen 64` — `./out/autobox -print-config | jq .limits`). `0` in a limit means "unset", never
  "unlimited" — the 45 GB incident in AGENTS.md is the reason.

## 11. Cross-system e2e (optional, never required by autobox itself)

```bash
BOX_ZENCAP=/media/jang/home/Deve/zen-cap/zen-cap ./box.sh e2e     # 8/8 legs; on :99, 1280x800x24
```

Without `BOX_ZENCAP` it prints the reason and exits **0** — `autobox` never requires zen-cap at run
or build time, and `autobox -check` passes with `integration/zen-cap/` deleted (guard test
`TestRuntimeNeverReferencesIntegrationDir`, `integration_test.go:31`). It starts the board and the
private service if they are not up, and it **ends with `down`** so leg (g) can check the reaping.
Measured legs:

| Leg | What it proves | Measured |
|---|---|---|
| (a) | paint→server: `/compare` over the whole client area | `identical:true`, `max_channel_diff 0` |
| (a′) | **engine-visible** pixels: `POST /automation/screenshot {class:Autobox}` PNG byte-equals `GET /board.png`, and its `width/height` equal `/geometry.client` | byte-equal, `372x800` |
| (b) | the whole claim: script `ok`, `kind:click`, `press_hit.zone == claim_btn`, `abs(offset) <= 2`, `root == client + origin` from independent sources, and the `-report` line matching the historical `verify.sh` pattern | `click 1 at root (309,215) window (309,215) button 1`, `offset (0,0)` — the counter is PER SESSION (1-based, this leg's click is the board's first) |
| (c) | a negative: template absent → `find_image` times out **and** the event count is unchanged | best score 0.2660 vs threshold 0.85, events `3 → 3` |
| (d) | a drag is a drag: `kind:drag`, real trail, duration, `moved` | `trail=20 duration_ms=291 moved:true` |
| (e) | a scroll is one event: exactly one `scroll{ticks:3}`, zero `unmatched_press`, surfaced with **no second input** | `50 ms` after the step returned |
| (f) | keys arrive, or `focusNotOurs` explains why not | 2 key events for `type "ab"` |
| (g) | teardown leaves no `autobox`, no `:99` `Xvfb`, no private `zen-cap` pid | clean (`X sockets now: X0 X55` — the operator's, untouched) |

Leg (b) runs `integration/zen-cap/find_and_click.yaml` — read that file and
`integration/zen-cap/README.md` for why the step carries **no** `offset_x`/`offset_y`.

## 12. Layout, and where the design rationale lives

```
cli.go run.go main.go   flags → Config → the one owner goroutine → READY/teardown
board/                  Geometry, Pin, zones, hit-test, gesture machine, event ring, snapshot (pure Go, no X)
composite/              board → *image.RGBA: backgrounds, rasters, the four resamplers (pure Go, no X)
xwindow/                the Presenter seam: window, chunked PutImage, XGetImage, event pump, keymap
sandbox/                the owner goroutine: Do/Peek, repaint policy, stdout/-report feedback
checks/                 the self-check ledger (19 ids, §9)
api/                    routes.go (the table), schema.go (the JSON keys, golden-locked), handlers, png
assets/                 embedded imgs + the three example specs (autobox:// scheme)
integration/zen-cap/    a zen-cap script for the OPTIONAL e2e — never read by the binary
xvfb.sh box.sh          lifecycle drivers; make_assets.sh re-imports/verifies the asset copies
```

* `ARCHITECTURE_PLAN_autobox-automation-sandbox.md` — the plan: §1/§1.1 boundaries, §2.1 the two
  barriers, §4.1 the scale model, §4.2 the spec shape, §4.3 the API + error vocabulary, §4.4 the
  stdout protocol, §4.5 classification rules, §6 the failure-mode table (FM1…FM32), §7 D1–D13 with
  the rejected alternatives (why not Gio, why not a matcher, why no `box` resampler).
* `AGENTS.md` (repo root) — the operational rules: which display, the watcher, the two incidents,
  the template/scale numbers, "Coordinates and grabbability".
* `integration/zen-cap/README.md` — why the e2e step is written the way it is.
* `.scratch/xvfb-lab/README.md` (gitignored) — the historical harness whose findings this fixture
  encodes: the flat-panel false match at 0.914 (finding 1), the xgb value-vs-pointer trap
  (finding 4), the `CwEventMask` value-order trap (finding 6), and the scrcpy "Permission denied"
  post-mortem (InputOnly + off-screen + too-tall window).
