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

**Never run a test binary bare.** A stale test allocated 45 GB and took the desktop down:
`FindImageScaled` had changed its last argument from a reference *width* to a *factor*, and
the test still passed `3000` — a 270000x72000 RGBA image. Wrap every run:

```bash
.scratch/memrun.sh 600 /tmp/m.log -- /tmp/auto.test -test.count=1     # kills the group at 600 MB
```

It samples the process group's RSS every 0.5 s, kills it over the limit and logs the offender.
Compiling is not the risk, *running* is. Code-side guard: `checkScale` in
`pkg/automation/finder.go` rejects an implausible resample before anything is allocated — keep
that call in front of `scaleImage`.

**Say which display, every time.** A shell started from the IDE inherits `DISPLAY=:0`, the real
desktop, so `-run Live` tests warp the user's pointer (a failure reading "click landed at root
(778,75)" was that, on a screen only 560 px wide at the time). Run the suite headless
(`env -u DISPLAY`) or on a scratch server (`DISPLAY=:99`) — never on `:55` while the Shopee bot
is looping. Headless is not total: `pkg/automation/repeat_test.go` needs a display because the
engine builds its x11 target before step 1, and now skips with that reason stated.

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
- The bot in a live session **re-reads its YAML every round**, so a script edit takes effect
  without a restart; a *binary* edit does not, because the running process is the old image.
  Restart the whole `au_save` session for that, not just the `automation-run` child: the
  wrapper's cleanup trap kills Xvfb and scrcpy when its child exits.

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
  taken from and the matcher resamples it to the frame it is looking at. Measured on the
  live mirror: 1:1 correlates 0.53 in a 464 px window, the correct ×0.680 correlates 0.94
  and the click lands on the matched pixel.
- Shrinking uses a box average (`areaScale`), not CatmullRom. On the same pixels at 112→76 px
  an unfiltered interpolator scored 0.62 where the average scored 0.916 — the location was
  right either way, which is what makes it easy to mistake for a threshold problem.
- `scale_ref` is measured against the **whole capture**, so `region:` narrows the search
  without changing the scale (that bug is pinned by
  `TestTemplateScaleUsesTheFrameNotTheRegion`). A letterboxed window does skew it: force
  `--window-width`/`--window-height` and the client area stops being the video, so `au_run`
  sets only `--max-size`.
- Keep the mirror big enough to read. Scale correction cannot invent detail: at a 326 px
  window the corrected score was 0.65, which is below any usable threshold. On a 1024x768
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
