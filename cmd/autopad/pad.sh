#!/usr/bin/env bash
# pad.sh — the autopad driver. All seven verbs landed by plan step 21.
#
#   ./pad.sh build     build out/autopad (ffmpeg env cleared), then the libav leak check
#   ./pad.sh run       OPERATOR ONLY: build, then exec out/autopad in the foreground on $DISPLAY
#   ./pad.sh test      the THREE module sets (pkg/autodsl, cmd/autopad, root -p 1), headless
#   ./pad.sh vet       go vet ./... in the same environment
#   ./pad.sh tidy      go mod tidy in the same environment
#   ./pad.sh selftest  build, then out/autopad --selftest with DISPLAY unset: one frame,
#                      "selftest ok", rc 0 — the agent-safe probe, NEVER opens a window
#   ./pad.sh help      this text
#
# `run` forwards its arguments to the binary, so `./pad.sh run --theme dark` is a flag to
# autopad. It is NOT a way to self-test: `./pad.sh run -- --selftest` hands the binary a lone
# `--`, which ends Go's flag parsing before `--selftest`, so the window opens anyway. The verb
# for that is `selftest` (plan F34).
#
# WHY THE `env -u` (plan §3, AGENTS.md "Autobox"): the parent tree exports CGO_CFLAGS,
# CGO_LDFLAGS and PKG_CONFIG_PATH at the bundled ffmpeg8 (run.sh does, and a shell that ran
# `./run.sh` inherits them). autopad imports none of that, so the variables are cleared for
# every go command here and `ldd out/autopad | grep -c libav` must stay 0 — that check is the
# reason this line is written down instead of trusted:
#
#   cd cmd/autopad && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go build -o out/autopad .
#
# Never `go build` into the repo root's ./zen-cap (that is run.sh's watched binary, AGENTS.md);
# everything this script produces lands in cmd/autopad/out/. `go build ./...` (multiple packages,
# the offline gate of plan step 1 and what build.sh runs) DISCARDS the executable rather than
# writing one — measured: a bare ./autopad left by the step-1 spike kept its mtime across a
# `go build ./...`. It is gitignored anyway, and build() below always uses -o out/autopad.
#
# BUILD TAGS — the answer plan step 1 was asked to decide: NO tag is needed on this box.
# gioui.org v0.10.1's wayland files are behind `!nowayland` (X11 behind `!nox11`), and all ten
# pkg-config modules gioui asks for (x11 xkbcommon xkbcommon-x11 x11-xcb xcursor xfixes egl
# wayland-client wayland-cursor wayland-egl) resolve even with PKG_CONFIG_PATH unset, so the
# plain build below is the winning choice. On a box without the wayland headers, set
# BUILD_TAGS="-tags nowayland" here and change nothing else.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BUILD_TAGS=""
GOENV=(env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH)

usage() {
  cat <<'EOF'
pad.sh — the autopad driver (run every go command with the ffmpeg env cleared)

  ./pad.sh build     build out/autopad (ffmpeg env cleared), then the libav leak check
  ./pad.sh run       OPERATOR ONLY: build, then exec out/autopad in the foreground on $DISPLAY
  ./pad.sh test      the THREE module sets (pkg/autodsl, cmd/autopad, root -p 1), headless
  ./pad.sh vet       go vet ./... in the same environment
  ./pad.sh tidy      go mod tidy in the same environment
  ./pad.sh selftest  build, then out/autopad --selftest with DISPLAY unset: one frame,
                     "selftest ok", rc 0 — the agent-safe probe, NEVER opens a window
  ./pad.sh help      this text

`run` forwards its arguments to the binary (./pad.sh run --theme dark); it is not a way to
self-test — `run -- --selftest` opens a window, because the lone `--` ends flag parsing. See
cmd/autopad/README.md for the operator contract and AGENTS.md for the display rules.
EOF
}

build() {
  echo "building $HERE/out/autopad (ffmpeg env cleared)"
  ( cd "$HERE" && "${GOENV[@]}" go build $BUILD_TAGS -o out/autopad . )
  # The FFmpeg-leak check: autopad's import graph must contain no zen-cap package, so no libav*.
  local n
  n="$(ldd "$HERE/out/autopad" | grep -c libav || true)"
  echo "ldd out/autopad | grep -c libav = ${n} (expected 0)"
  [ "$n" = "0" ] || { echo "FAIL: out/autopad links FFmpeg"; exit 1; }
}

vet() {
  ( cd "$HERE" && "${GOENV[@]}" go vet $BUILD_TAGS ./... )
  echo "vet ok"
}

# tidy is the only verb this step did not run for real (it rewrites go.mod/go.sum, and
# offline that is a dependency-graph decision, not a check). What it would do today,
# measured with `go mod tidy -diff` (GOPROXY=off, ffmpeg env cleared, rc 1 = a diff exists):
# move `golang.org/x/image v0.28.0` from the direct require block to // indirect — nothing in this
# module imports it any more: the PNG header read lives in pkg/autodsl/scalecheck.go (`TemplateNaturalSize`, stdlib
# image/png), and project/isolation_test.go only names the prefix in its allow-list.
tidy() {
  ( cd "$HERE" && "${GOENV[@]}" go mod tidy )
  echo "tidy ok"
}

# test runs the three module sets plan §11 fixes, and SAYS which display each
# ran on (AGENTS.md: a shell started from the IDE inherits DISPLAY=:0, and a
# root-suite live test would then move the operator's pointer). The two pure
# modules run with DISPLAY and the ffmpeg env unset; the root set needs the
# ffmpeg env exported (AGENTS.md) and runs -p 1 (parallel packages fight over
# the real cursor even headless — the serialisation also keeps the run honest).
test_all() {
  local ROOTDIR
  ROOTDIR="$(cd "$HERE/../.." && pwd)"
  # AGENTS.md: say which display, every time. The inherited value is printed so the
  # operator can see what this run AVOIDED (an IDE shell carries DISPLAY=:0).
  echo "inherited DISPLAY=${DISPLAY:-<unset>} — all three sets below run with DISPLAY unset"
  echo "== 1/3 pkg/autodsl — display: headless (env -u DISPLAY, ffmpeg env unset)"
  ( cd "$ROOTDIR/pkg/autodsl" && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH -u DISPLAY go test -count=1 ./... )
  echo "== 2/3 cmd/autopad — display: headless (env -u DISPLAY, ffmpeg env unset)"
  ( cd "$HERE" && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH -u DISPLAY go test -count=1 ./... )
  echo "== 3/3 zen-cap root — display: headless, serialised (env -u DISPLAY, go test -p 1, ffmpeg env exported)"
  (
    export FFMPEG_ROOT="${FFMPEG_ROOT:-$ROOTDIR/ffmpeg8}"
    export PKG_CONFIG_PATH="$FFMPEG_ROOT/lib/pkgconfig"
    export CGO_CFLAGS="-I$FFMPEG_ROOT/include"
    export CGO_LDFLAGS="-L$FFMPEG_ROOT/lib -Wl,-rpath-link,$FFMPEG_ROOT/lib -Wl,-rpath,\$ORIGIN/ffmpeg8/lib -Wl,-rpath,$FFMPEG_ROOT/lib -Wl,--disable-new-dtags"
    cd "$ROOTDIR" && env -u DISPLAY go test -p 1 -count=1 ./...
  )
  echo "all three sets green (root set ran -p 1, all sets with DISPLAY unset)"
}

# selftest is the headless probe (plan F34): DISPLAY is stripped for the run
# as well as the build, so a regression that opened a window would fail HERE
# instead of over the operator's desktop.
selftest() {
  build
  echo "running out/autopad --selftest (display: headless, env -u DISPLAY)"
  ( cd "$HERE" && env -u DISPLAY ./out/autopad --selftest )
}

# run opens the real window on the operator's display. Agents must not call
# it; it is the human's verb (AGENTS.md: say which display, every time).
run() {
  build
  echo "executing out/autopad on DISPLAY=${DISPLAY:-<unset: would fail>} — close the window to exit"
  ( cd "$HERE" && exec ./out/autopad "$@" )
}

case "${1:-help}" in
  build) build ;;
  vet)   vet ;;
  test)  test_all ;;
  tidy)  tidy ;;
  selftest) selftest ;;
  run)   shift; run "$@" ;;
  help|-h|--help) usage ;;
  *) echo "unknown verb: $1"; usage; exit 2 ;;
esac
