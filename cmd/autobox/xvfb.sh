#!/usr/bin/env bash
# xvfb.sh — scratch Xvfb lifecycle for autobox (blueprint row 2, step S0).
#
#   ./xvfb.sh up        start Xvfb on $BOX_DISPLAY (default :99) at
#                       ${BOX_RES:-1280x800x24} -nolisten tcp
#   ./xvfb.sh status    print the REAL geometry+depth from xdpyinfo (WxHxD)
#   ./xvfb.sh down    stop exactly what this script started — PID-file first,
#                       /proc inspection second; NEVER `pkill -f`
#
# Rules, each carrying its incident (ARCHITECTURE_PLAN §1, AGENTS.md, FM30):
#   * display :0 / :0.0 is the operator's real desktop — this script refuses to
#     touch it (up, status and down alike);
#   * only depth 24 is accepted: Xvfb refuses 32 outright and 16 is the silent
#     hazard (the verified-environment-facts row; FM30 is the xwindow-side
#     guard, this is the lifecycle-side one);
#   * PIDs are recorded under out/ and reaped ONLY from that file, or matched
#     by exact first-arg display via /proc/<pid>/cmdline — the own_procs idea
#     from .scratch/xvfb-lab/lab.sh:196-205, ported; a pattern kill once ended
#     a running dev loop because `pkill -f Xvfb :99` matches the invoker too.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT_DIR="$HERE/out"
PIDS="$OUT_DIR/xvfb.pids"

BOX_DISPLAY_DEFAULT=":99"
# Only :9.. (or a bare number that becomes one) is sane for a scratch box;
# :0 is refused below whatever the default is.
BOX_DISPLAY_RAW="${BOX_DISPLAY:-$BOX_DISPLAY_DEFAULT}"
BOX_RES_RAW="${BOX_RES:-1280x800x24}"

say() { printf '\033[1;36m[xvfb]\033[0m %s\n' "$*"; }
die() { printf '\033[1;31m[xvfb] ERROR\033[0m %s\n' "$*" >&2; exit 1; }

# Normalise the display to ":N" and refuse the operator's desktop.
case "$BOX_DISPLAY_RAW" in
    :*) BOX_DISPLAY="$BOX_DISPLAY_RAW" ;;
    [0-9]*) BOX_DISPLAY=":$BOX_DISPLAY_RAW" ;;
    *) die "BOX_DISPLAY must be a display number or :N (got '$BOX_DISPLAY_RAW')" ;;
esac
BOX_NUM="${BOX_DISPLAY#:}"
case "$BOX_NUM" in
    ''|*[!0-9]*) die "BOX_DISPLAY '$BOX_DISPLAY_RAW' is not a display number" ;;
esac
if [ "$BOX_NUM" -eq 0 ]; then
    die "refusing display :0 / :0.0 — that is the operator's real desktop (AGENTS.md); use :99 or BOX_DISPLAY=:<n>"
fi

# Parse and validate BOX_RES = WxHxD; depth MUST be 24 (FM30 lifecycle guard).
parse_res_err() { die "BOX_RES '$BOX_RES_RAW' is not WxHxD (e.g. 1280x800x24)"; }
[[ "$BOX_RES_RAW" =~ ^([0-9]+)x([0-9]+)x([0-9]+)$ ]] || parse_res_err
RES_W="${BASH_REMATCH[1]}"; RES_H="${BASH_REMATCH[2]}"; RES_D="${BASH_REMATCH[3]}"
if [ "$RES_D" -ne 24 ]; then
    # Xvfb itself refuses 32 ("Couldn't add screen 0"); 16 is accepted by Xvfb
    # and silently breaks the PutImage/GetImage byte layout — refuse both here.
    die "BOX_RES '$BOX_RES_RAW' has depth $RES_D; the only accepted depth is 24 (e.g. ${RES_W}x${RES_H}x24)"
fi
BOX_RES="${RES_W}x${RES_H}x24"

SOCK="/tmp/.X11-unix/X${BOX_NUM}"
LOCK="/tmp/.X${BOX_NUM}-lock"

mkdir -p "$OUT_DIR"

# xvfb_for <display> — PIDs of Xvfb whose SECOND cmdline argument (argv[1];
# argv[0] is the program name) is exactly this display — the own_procs idea of
# lab.sh:196-213 ported: exact equality, so :9 is never mistaken for :99, and
# never a command-line pattern match (`pkill -f Xvfb :99` matches its invoker).
xvfb_for() {
    local want="$1" p disp
    for p in $(pgrep -x Xvfb 2>/dev/null); do
        disp=$(tr '\0' '\n' < "/proc/$p/cmdline" 2>/dev/null | sed -n 2p)
        [ "$disp" = "$want" ] && printf '%s\n' "$p"
    done
}

# recorded_pids — PIDs this script wrote to $PIDS that are still alive AND
# still have our display as argv[1] (a recycled PID is skipped).
recorded_pids() {
    [ -f "$PIDS" ] || return 0
    local pid arg
    while read -r pid arg; do
        [ -n "$pid" ] || continue
        kill -0 "$pid" 2>/dev/null || continue
        arg=$(tr '\0' '\n' < "/proc/$pid/cmdline" 2>/dev/null | sed -n 2p)
        [ "$arg" = "$BOX_DISPLAY" ] && printf '%s\n' "$pid"
    done < "$PIDS"
}

up() {
    # Never adopt or duplicate a foreign server on our display.
    if [ -S "$SOCK" ]; then
        local live; live=$(xvfb_for "$BOX_DISPLAY")
        if [ -n "$live" ]; then
            die "an Xvfb for $BOX_DISPLAY is already running (pid $(echo $live | tr '\n' ' ')); this script will not adopt or kill what it did not start — run './xvfb.sh down' only if it is yours (check /proc/<pid>/cmdline first)"
        fi
        die "socket $SOCK exists but no Xvfb owns $BOX_DISPLAY — stale socket/lock; remove them manually if they are truly orphaned"
    fi
    local pid
    # lab.sh lesson: start it plainly backgrounded from THIS shell so the PID we
    # record is the Xvfb itself, then wait (bounded) for the socket.
    #
    # The `bash -c ... exec "$@"` wrapper exists for ONE reason: it closes every
    # descriptor inherited above 0/1/2 before the X server starts. A daemon that
    # keeps a copy of its caller's stdout socket open makes that caller's
    # supervisor wait for an EOF that never arrives — `./xvfb.sh up` and
    # `./box.sh up` then look hung forever although they finished (the measured
    # incident behind cmd/autobox/HANG_ISSUES.md). `exec` keeps the pid, so
    # $! below is still the Xvfb itself (lab.sh:88-94 discipline).
    bash -c '
        for fd in $(ls /proc/self/fd 2>/dev/null); do
            case "$fd" in (*[!0-9]*|"") continue ;; esac
            [ "$fd" -gt 2 ] && eval "exec $fd>&-" 2>/dev/null
        done
        exec "$@"
    ' _ Xvfb "$BOX_DISPLAY" -screen 0 "$BOX_RES" -nolisten tcp \
        >> "$OUT_DIR/xvfb.log" 2>&1 &
    pid=$!
    printf '%s %s\n' "$pid" "$BOX_DISPLAY" >> "$PIDS"
    local i
    for i in $(seq 1 40); do
        [ -S "$SOCK" ] && break
        kill -0 "$pid" 2>/dev/null || { tail -5 "$OUT_DIR/xvfb.log" >&2; die "Xvfb $BOX_DISPLAY died at once (see out/xvfb.log)"; }
        sleep 0.25
    done
    [ -S "$SOCK" ] || { kill "$pid" 2>/dev/null; die "Xvfb $BOX_DISPLAY never created $SOCK within 10s"; }
    say "Xvfb $BOX_DISPLAY up at $BOX_RES (pid $pid, recorded in ${PIDS#$HERE/})"
    status
}

status() {
    if ! command -v xdpyinfo >/dev/null 2>&1; then
        die "xdpyinfo not found — cannot report the real geometry"
    fi
    local dims depth
    # Report what the SERVER says, not what we asked for: dimensions from the
    # `dimensions:` line, depth from the `depth N planes` line of screen 0.
    dims=$(xdpyinfo -display "$BOX_DISPLAY" 2>/dev/null | awk '/^ *dimensions:/{print $2; exit}')
    depth=$(xdpyinfo -display "$BOX_DISPLAY" 2>/dev/null | awk '/depth of root window/{print $(NF-1); exit}')
    if [ -z "$dims" ] || [ -z "$depth" ]; then
        say "display $BOX_DISPLAY is not answering xdpyinfo (not up?)"
        return 1
    fi
    say "$BOX_DISPLAY geometry: ${dims}x${depth}"
}

down() {
    local killed=0 pid
    # 1) exactly what the PID file recorded (each re-validated via /proc).
    while read -r pid; do
        [ -n "$pid" ] || continue
        kill "$pid" 2>/dev/null && { say "stopped Xvfb pid $pid (recorded)"; killed=1; }
    done < <(recorded_pids)
    # 2) one second, then SIGKILL the survivors of (1).
    for _ in 1 2 3 4; do
        [ -z "$(recorded_pids)" ] && break
        sleep 0.25
    done
    while read -r pid; do
        kill -9 "$pid" 2>/dev/null && { say "SIGKILL Xvfb pid $pid"; killed=1; }
    done < <(recorded_pids)
    # A server that exits on its own removes its socket; only clear a socket
    # left behind by a server WE just killed — never one we did not own.
    rm -f "$PIDS"
    if [ "$killed" = 1 ] && [ -S "$SOCK" ] && [ -z "$(xvfb_for "$BOX_DISPLAY")" ]; then
        rm -f "$SOCK" "$LOCK" 2>/dev/null && say "removed stale $SOCK after our shutdown"
    fi
    local left live
    live=$(xvfb_for "$BOX_DISPLAY")
    if [ -n "$live" ]; then
        # An Xvfb on our display that is NOT in our (now-removed) PID file was
        # started by someone else (e.g. .scratch/xvfb-lab). We do not kill what
        # we did not record — own_procs discipline, ported from lab.sh:196.
        say "WARNING: an Xvfb for $BOX_DISPLAY (pid $(echo $live | tr '\n' ' ')) is still running but was NOT started by this script — left alone"
    fi
    left=$( { [ -S "$SOCK" ] && echo "$SOCK"; }; recorded_pids)
    if [ -z "$left" ] && [ -z "$live" ]; then
        say "down: no Xvfb owned by this script, no $SOCK"
    fi
    return 0
}

case "${1:-}" in
    up) up ;;
    down) down ;;
    status) status ;;
    *) echo "usage: $0 {up|down|status}   (env: BOX_DISPLAY default :99, BOX_RES default 1280x800x24)" >&2; exit 1 ;;
esac
