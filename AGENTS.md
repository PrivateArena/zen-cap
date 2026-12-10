# Zen-Cap Project Notes

## Running test

```bash
export FFMPEG_ROOT=/media/jang/home/Deve/zen-cap/ffmpeg8; export PKG_CONFIG_PATH="$FFMPEG_ROOT/lib/pkgconfig"; export CGO_CFLAGS="-I$FFMPEG_ROOT/include"; export CGO_LDFLAGS="-L$FFMPEG_ROOT/lib -Wl,-rpath-link,$FFMPEG_ROOT/lib -Wl,-rpath,\$ORIGIN/ffmpeg8/lib -Wl,-rpath,$FFMPEG_ROOT/lib -Wl,--disable-new-dtags"; go test ./pkg/automation/... 2>&1 | tail -20
```

Those four exports are not optional. Without `-Wl,-rpath` (or an `LD_LIBRARY_PATH`
pointing at `ffmpeg8/lib`) the test binary aborts at load time with
`libavdevice.so.61/62: cannot open shared object file` — the `ffmpeg8` bundle is
built for this tree, and the system FFmpeg is a different soname major.

**Live tests move the real pointer and send real keys.** `go test ./...` runs
packages in *parallel*, so `pkg/capture`'s interactive-selection tests and
`pkg/target`'s live tests will fight over the same cursor and fail
(`TestInteractiveSelectRegionAndAbort` is the usual victim). Run them per package,
or serialise with `go test -p 1 ./...`. A test that fails only inside `./...` and
passes alone is that collision, not a regression.

Live-X tests (`-run Live`) are part of `./pkg/target/...`, `./pkg/automation/...` and
`./pkg/capture/...` (region/window selection and the delayed-capture re-grab) and
**self-skip when `$DISPLAY` is empty**, so the plain command above is safe on a
headless machine. To run them without disturbing your own pointer or desktop, point
them at a scratch server:

```bash
Xvfb :99 -screen 0 1280x800x24 &
DISPLAY=:99 go test ./pkg/target/... ./pkg/automation/... -run Live -v
```

The tests that need a window manager (EWMH move of a managed window, minimize
verification) skip themselves when `_NET_SUPPORTED` is absent — i.e. under Xvfb.
Run them against your real session once before shipping a window-management change.

**A test must be unable to hurt the machine — from inside the code, not from a wrapper.** There used
to be a `memrun.sh` that sampled RSS and killed the process group. It is gone, because it patched
symptoms: on 2026-12-02 a plain `go test ./pkg/pipeline` rebooted the box while that guard reported
`killed=0`. Do not bring the wrapper back; fix whatever makes a run dangerous.

Two incidents, two permanent rules:

*Unbounded allocation.* A stale test allocated 45 GB: `FindImageScaled` had changed its last
argument from a reference *width* to a *factor*, and the test still passed `3000` — a
270000x72000 RGBA image. Guard: `checkScale` in `pkg/automation/finder.go` rejects an implausible
resample before `scaleImage` allocates; keep that call in front of it. Any new path that sizes an
image from YAML/JSON input needs the same refusal *before* the allocation, and a test that asserts
the refusal (not just that the call returns).

*A test binary must never spawn itself.* `capture.SpawnClipboardDaemon` re-executes
`os.Executable()`, which under `go test` is the test binary — whose generated `main` ignores the
subcommand argument and re-runs the whole package, reaching the same spawn again. ~1500
generations of a 20 MB process is what killed the session: not memory, but PIDs and D-Bus
file descriptors, with `notify-send` on every generation. Guard:
`pkg/capture/clipboard.go:isSelfReplicating` refuses that re-exec, pinned by
`TestSpawnClipboardDaemonRefusesSelfReExec`. Any future "spawn ourselves in the background" helper
needs the same check *and* a `Wait`/context, because `cmd.Start()` with no reaper also leaves a
child that outlives the test binary, its wrapper and its timeout. `os.Executable()` is not "the
zen-cap binary" in a test — never assume it is.

**Headless is not inert — notifications do not use `DISPLAY`.** `notify-send` talks to the desktop
over `DBUS_SESSION_BUS_ADDRESS`, so `env -u DISPLAY` still reaches the user's notification daemon.
`pkg/config.SendNotification` now returns early when there is no session bus (or
`ZEN_CAP_NO_NOTIFICATIONS` is set), and `pkg/pipeline` / `pkg/clipboard` tests set
`config.NotificationsDisabled`. When a package's code can notify, its tests disable it — a side
effect that fires once manually is a side effect that fires thousands of times in a loop.

**Say which display, every time.** A shell started from the IDE inherits `DISPLAY=:0`, the real
desktop, so `-run Live` tests warp the user's pointer (a failure reading "click landed at root
(778,75)" was that, on a screen only 560 px wide at the time). Run the suite headless
(`env -u DISPLAY`) or on a scratch server (`DISPLAY=:99`) — never on `:55` while the Shopee bot
is looping. Headless is close to total now: the loop tests in `pkg/automation/repeat_test.go`
drive a fake target (`TargetOverride`) instead of the engine's default x11 target, so they
*run* headless rather than skipping; what still needs a screen is the `-run Live` tests, which
self-skip without one.

## Dev loop (edit → probe)

`./run.sh` is the whole loop: it watches the sources, rebuilds and restarts
`zen-cap service` on change.

- `RUN_WATCH_POLL_MS` (default `1000`) — how often the tree is polled.
- `RUN_WATCH_DELAY_MS` (default `4000`) — debounce after the last change before a
  rebuild starts, so a burst of edits is one build.
- Practically: **edit, wait ~6s, then probe the running service.**
- That restart is automatic: **do not restart `run.sh` and do not tell the user to
  do it** — the watcher already replaced the `zen-cap service` process, so the
  change is live. Verify by probing, not by restarting.
- A build failure keeps the **last good binary running** — check the watcher's
  console for `build failed` rather than trusting that your change is live. If
  `./zen-cap` is older than your edits, the watcher is not rebuilding (a second
  `run.sh` instance racing for the same output file does this) — say so instead of
  assuming your code is running.
- The watcher excludes `_test.go`, so tests never trigger a restart.
- **Never `go build` by hand** into `./zen-cap`: you will race the watcher over the
  same output file, and a manual build without the rpath flags above produces a
  binary that dies at exec time.
- Edits to `../zen-bashrc/src/*.sh` (the `au_run` / `au_save` wrappers) are **inert until
  `./stitch.sh` runs**: `~/.bashrc` is a symlink to the generated `zen-bashrc/bashrc`, not to
  `src/`. When a launcher change appears to do nothing, compare what the shell actually
  loaded — `bash -lic 'declare -f au_run'` — against the file you edited.
- The bot in a live session does **not** re-read its YAML. `automation-run` loads the script
  once — `automation.LoadScript` runs before the loop (`automation_run.go`) and
  `RunRepeated` re-runs that loaded struct every round (`repeat.go`) — so a script edit
  only takes effect after the `automation-run` child is restarted. A *binary* edit needs
  the same, because the running process is the old image. Restart the whole `au_save`
  session, not just the child: the wrapper's cleanup trap kills Xvfb and scrcpy when
  its child exits.

## Autobox (automation sandbox)

`cmd/autobox` is a nested Go module (`module autobox`): one window that paints a *declared* scene and
reports every X event over HTTP, so "the step returned ok" and "the press landed at root (x,y)" stay
separate facts. The agent contract is `cmd/autobox/README.md`; the short version:

- Build the fixture, never the parent's binary: `cd cmd/autobox && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go build -o out/autobox .`
  (`./box.sh build` is that line). **Never `go build` into `./zen-cap`** — that is `run.sh`'s watched
  file; `box.sh service` *copies* it to `out/zen-cap` and runs the copy. `run.env:36` excludes `cmd`
  from the watcher, so an autobox edit does not restart the live service — do not "verify" by restarting it.
- Driver, from `cmd/autobox`: `./box.sh build up down status health geometry pins events wait compare shot exec run service e2e wmcheck clean`;
  Xvfb lifecycle `./xvfb.sh up|status|down` (`:99`, 1280x800x24; a non-24 depth is refused).
- Two ports: autobox API `127.0.0.1:4446` (`BOX_API_PORT`), the **private** zen-cap API `127.0.0.1:4445`
  (`BOX_ZENCAP_API_PORT`). `:4444` is the operator's live service and is hard-refused — no opt-in.
- `:99` only. `:0`/`:0.0` are refused by `xvfb.sh`, `box.sh` and the binary; `AUTOBOX_ALLOW_REAL=1`
  (`-allow-real-display` on the binary) is a human saying "I am watching" — `wmcheck` still runs nothing.
- **The fixture reports, the agent judges** (plan D4): there is no matcher in autobox, because a second
  `finder.go` inside the harness agrees with itself when both are wrong. Run zen-cap's matcher, then read
  `/events/wait?since=`, `/pins/{id}` and `/health.checks`.
- Scale: `render_w = round(natural_w * capture_w / scale_ref_w)` — the 112-px crop with
  `scale_ref_w: 682` in a 372-px board renders **61**, the 372-wide plate renders **372** (1:1); pass the
  pin's `scale_ref_w` as the step's `scale_ref`. `pkg/automation/finder.go:614` returns the match
  **CENTRE**, so a zone is declared at the measured top-left and its centre is where `click x:-1 y:-1` lands.
- Headless as everything else: `cd cmd/autobox && env -u DISPLAY go test ./...` — the `-run Live` files
  skip on an empty `$DISPLAY` and on `:0`/`:0.0`; run them for real on `:99` after `./xvfb.sh up`.
- `.scratch/xvfb-lab` stays as the historical harness its findings are cited from, and it is stale in one
  known way: `lab.sh:40` points `SAVE_PNG` at `automations/templates/save.png`, which does not exist —
  `save_december_crop.png` (112×20) is the file that stands in for it.

## Autopad (YAML script editor)

`cmd/autopad` is a second nested Go module (`module autopad`, Gio): the desktop editor for
`automations/*.yaml`. Its forms and warnings are generated from `pkg/autodsl` — module `autodsl`, a
**third** nested module (pure Go + `yaml.v3`) that holds the automation *language*: `Step`/`Script`, the
29-action catalog, validation, the lint, and the comment-preserving `yaml.Node` editing. The operator
contract is `cmd/autopad/README.md`; the agent facts:

- Three modules, three test commands. `cd pkg/autodsl && env -u DISPLAY go test -count=1 ./...` and
  `cd cmd/autopad && env -u DISPLAY go test -count=1 ./...` are headless and need the ffmpeg vars
  **cleared** (`env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH`). The root set needs AGENTS.md's
  four exports and `-p 1`. `cd cmd/autopad && ./pad.sh test` runs all three and prints the display each
  used; measured: `ok autodsl`, `ok autopad / autopad/project / autopad/ui`, root all `ok`, ending
  `all three sets green (root set ran -p 1, all sets with DISPLAY unset)`.
- **A nested module is invisible to `./...`.** Root `go test ./...` does NOT run `pkg/autodsl`'s own
  tests — that is why the *contract* tests (catalog golden, legacy-message golden, the ast read audit)
  live in `pkg/automation` and `cmd/autobox`, which the root/`box.sh` sets do run. A test that exists only
  under `pkg/autodsl/` runs when a command names that module — `pad.sh test` does; `go test ./...` at the
  root does not.
- **Editing `pkg/autodsl` restarts the live service — intended.** It is zen-cap's code; `run.sh`'s
  watcher rebuilds `zen-cap service` from it about 6 s later (§ "Dev loop"). `cmd/**` is excluded
  (`run.env:36`) and so is `automations/` (P1, same line) — the last one is what makes autopad's
  Ctrl+S unable to bounce the service. Before P1 the watcher *did* watch the scripts: `run.env`'s old
  `RUN_WATCH_EXCLUDE_FILE="yaml"` matched nothing and the value is still split unquoted, so the
  directory entry is the one that holds.
- **`pkg/autodsl` is the single source for the YAML contract.** A new step field goes in
  `pkg/autodsl/catalog.go` **and** must be a field the action actually reads —
  `TestCatalogDocumentsEveryFieldTheActionReads` (root module, `pkg/automation/catalog_reads_audit_test.go`)
  parses the handler with `go/ast` and refuses a documented-but-unread or read-but-undocumented field, so
  the form, the lint and `GET /automation/actions` cannot drift from the engine. The GUI renders the
  result for free; nothing in `cmd/autopad` hand-writes a field list.
- **The script-level kernel door is `Source.SetScriptField(wire, v)`** (`pkg/autodsl/source.go:1433`,
  used by `project.Document.SetScriptField` for `name`, `window.*`, `target.*`). Do not loosen
  `SetField`'s `Ref` contract to reach the root mapping: `lookup` refusing a zero `Ref` is what stops a
  step write from landing on the script and vice versa. The script path shares the same guards
  (orphan/rollback, null⇒promotion, merged-parent refusal) by way of `setDotted`/`clearDotted` taking an
  owner phrase, not a `Ref`.
- **The variable syntax is `${name}`, not `{{name}}`.** `pkg/automation/eval.go:9` `varRegex` is the
  authority. The catalog once advertised `{{name}}` in `var.summary`, which would have taught every
  generated form a syntax the engine does not implement; both catalog goldens caught it **because they
  run in the root module** (`pkg/automation/catalog_golden_test.go`), not in `pkg/autodsl` — the
  argument for putting contract tests where `go test ./...` reaches.
- Never `go build` into `./zen-cap` (the watched file); autopad builds into `cmd/autopad/out/`. `pad.sh
  run` opens a window on `$DISPLAY` and is a human verb — the agent-safe probe is `./pad.sh selftest`
  (`selftest ok`, rc 0, no window, plan F34). `./build.sh` now builds *and vets* `cmd/autopad` after the
  zen-cap build, and deliberately does not test `pkg/autodsl` there (plan F33: `set -e` would let a
  lint-fixture failure block the operator's binary).

## Image-match / click testing under Xvfb

`.scratch/xvfb-lab/lab.sh` (gitignored) drives the whole loop: `build`, `up`
(Xvfb :99 + two target windows + a private zen-cap API on 127.0.0.1:4445),
`shot NAME`, `exec steps.json`, `run <script>`, `clicks`, `down`. The target
windows report every X button event they receive to `out/target_*.log`, so "the
step reported success" and "the click actually landed" are separate facts. Use
`--display :99` (or `LAB_DISPLAY=:99`) for anything that injects input; the live
`./pkg/{target,automation,capture}` tests move the real pointer otherwise.

## Templates and scale (read before re-cutting an image)

- A template carries a scale. `scale_ref` on an image step says which frame the crop was
  taken from and the matcher resamples it to the frame it is looking at. The numbers the
  docs quote are re-measured by `TestDocScaleMarginsAreReproducible` on the committed
  372 px capture (`pkg/automation/testdata/shopee_plate_claimable.png`): `save_december_crop.png`
  scores 0.39 at 1:1 (correlation 0.18) and 0.91 at the correct ×0.545 = 372/682
  (correlation 0.93) — matching at 1:1 there depends on geometry, not content. (The
  older 464 px-mirror figures, 0.53 at 1:1 against 0.94 at ×0.680, were measured before
  the area-weighted resample; the mechanism is the same, the digits are not re-derivable
  from files in this repo.)
- Shrinking uses a box average (`areaScale`), not CatmullRom. An unfiltered interpolator
  aliases when shrinking and the *location* stays right while the score collapses —
  which is what makes it easy to mistake for a threshold problem. The current average is
  area-weighted and pinned by `TestAreaScaleIsAreaWeighted` (0.9920 against the old
  whole-pixel bins' 0.9862 on the f=0.7 scene).
- `scale_ref` is measured against the **whole capture**, so `region:` narrows the search
  without changing the scale (that bug is pinned by
  `TestTemplateScaleUsesTheFrameNotTheRegion`). A letterboxed window does skew it: force
  `--window-width`/`--window-height` and the client area stops being the video, so `au_run`
  sets only `--max-size`.
- A step coordinate is pixels **or a share of the frame**: `x: 58%`, `y: 80%` resolve
  against `Target.ScreenSize` in `resolveCoord` (`pkg/automation/eval.go`), which every
  pointer and pixel action reads through (`resolvePoint` in `actions.go`). Percentages are
  how a script names a *place on the phone* — the lane between the chat column and the
  buttons, four fifths down — without knowing the mirror's width today. `window: geometry`
  stays root pixels (it moves a window, not a pointer). Pinned by
  `TestDragPercentSurvivesAResizedMirror` and measured on the autobox board.
- `auto_scale: true` is the version of `scale_ref` for a crop whose source width is
  unknown. After the exact (or declared) pass misses, `FindImageAutoScale`
  (`pkg/automation/finder.go`) re-measures the template at every rung of a x0.5..x2.0
  ladder (`autodsl.AutoScale*`), ranked on a coarse grid and then narrowed by golden
  section, and keeps the best. It costs ~10 exact passes on a miss and nothing on a hit,
  so the exact pass still runs first — and a wrong rung costs real score (x1.387 against a
  true x1.40 scored 0.82 there, `TestAutoScaleFindsACropOfUnknownSize`), which is why the
  refinement exists. It widens false positives: a state that must stay under the threshold
  at 1:1 can clear it at another size, so it is opt-in per step, never a default.
- `au_check` shows the mirror window's CLIENT rectangle, unscaled, because that is the
  picture a window-scoped run captures (`au_mirror_rect` in `../zen-bashrc/src/32_automation.sh`
  asks `zen-cap windows` for the rect; xwininfo is the fallback). A region crop dragged over
  that preview is therefore already at capture scale and matches with no `scale_ref`. The
  version it replaced grabbed the whole 560x1120 virtual screen and scaled it to 900 px, so
  the phone was drawn at x0.80 of its real size and every template cut from it was silently
  the wrong size — which is the same bug as `scale_ref` misspelled, but introduced by the
  *viewer*. `au_run` now also sizes the Xvfb screen from the desktop height, so the mirror
  fills the height instead of hanging off it. The contract is the printed
  `Mirror window is 464x955 at 0,0` line, never the `--max-size` that produced it.
- `zen-cap template-check` (root `check_template.go` + `pkg/automation/template_check.go`)
  is how a template gets diagnosed or made, and it uses the engine's own matcher, so it
  cannot disagree with a run. `template-check crop.png -d :55 -class scrcpy` prints the
  score of every size tried, where the click would land, and the `scale_ref:` to pin;
  `-cut X,Y,W,H -o templates/x.png` crops the LIVE frame, which puts the crop at the
  capture's scale by construction. A crop taken out of the `au_check` ffplay preview is at
  the *preview's* scale, not the mirror's — the usual reason a fresh template scores 0.72
  at every threshold.
- A sub-24 px crop carries colour, not picture. The number is `autodsl.MinTemplateWidth`
  (the `scale_too_small` lint chip, the `template-check` note, and the service's
  `templateHint` all read it from there). A 15x12 fragment of the reward plate was the
  real case: its best score anywhere in the x0.5..x2.0 band stayed under 0.75 while the
  same plate as a 52x16 crop of the label correlates at 0.98 on its own frame
  (`TestAutoScaleFindsACropOfUnknownSize` shows the shape of the curve). Cut the label,
  text included, not a piece of it.
- Keep the mirror big enough to read. Scale correction cannot invent detail: at a 326 px
  window the plate text itself is gone, and no factor recovers what the encoder threw
  away — the corrected score stayed below any usable threshold. On a 1024x768
  virtual screen scrcpy shrinks to fit the *height*, which is why a YAML script starts a
  560x1120 screen instead.

## Coordinates and grabbability (read before touching capture or input)

X can only read pixels it is displaying. `GetImage` on a *window* is a screen read:
the requested rectangle must lie inside the part of that window that is currently
visible, and any part outside it is a **Match error** — not a partial success, and
not a permission problem even though FFmpeg says `failed to read frame: Permission
denied`. Measured on a 1280x800 root for a 500x1030 window: positioned `-350,300`
even a 1x1 read at the window's origin fails; at `400,0` (fully horizontal, taller
than the screen) the whole-rectangle read fails while `1x1@0,0` works.

So a window-scoped capture needs *both* a drawable with pixels and a rectangle on
screen. `pkg/target.X11Target.Screenshot` therefore: picks the visible part when the
client rectangle does not fit, reads it as a screen region, and pastes it into a
client-sized canvas (off-screen pixels stay black) after logging one `[Target]`
warning. Coordinates a script uses stay client-relative in both paths.

An `InputOnly` window (SDL2, GTK and friends map a 1x1 one carrying the app's
WM_CLASS) has no pixels at all and cannot be grabbed. `pkg/display` excludes such
windows from every listing, and window selection takes the **largest** match rather
than the first, because a display without a window manager enumerates raw root
children in stacking order and the helper sorts first there.



A window-scoped run addresses the **client area**: `Screenshot()` grabs the client
drawable (FFmpeg `xcbgrab window_id=`) and input is offset by the client origin
(`TranslateCoordinates(client → root)` in `pkg/target/x11.go`). The decorated
**frame** origin (`DecorGeometry`) is used only by `pkg/display`'s window listing,
which must show what the user sees. Mixing the two is the bug that
`ARCHITECTURE_PLAN_x11-coordinate-and-engine-fixes.md` exists to fix — keep both
sides in client space, and say so in the comment when you change either.
