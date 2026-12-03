#!/usr/bin/env bash
# box.sh — the autobox driver (blueprint row 33, plan S17/S18).
#
#   ./box.sh build            go build the autobox binary into out/autobox
#   ./box.sh up               Xvfb :99 (1280x800x24) + the autobox board window
#   ./box.sh down             reap ONLY the pids this script recorded (out/box.pids)
#   ./box.sh status           what is alive: pids, port owners, both APIs, X sockets
#   ./box.sh health           GET $BOX_API/health      (ready flag + check ledger)
#   ./box.sh geometry         GET $BOX_API/geometry    (client/frame/root, capture_w)
#   ./box.sh pins             GET $BOX_API/board       (the scene: pins, zones, render)
#   ./box.sh events [SINCE]   GET $BOX_API/events?since=SINCE (default 0)
#   ./box.sh wait SINCE [K]   GET $BOX_API/events/wait?since=&kind=&timeout= (blocks)
#   ./box.sh compare [QUERY]  GET $BOX_API/compare     (?zone=id / ?rect=x,y,w,h)
#   ./box.sh shot             board.png + truth.png from the box into out/
#   ./box.sh exec STEPS.json  POST the steps to the PRIVATE zen-cap /automation/exec
#   ./box.sh run SCRIPT.yaml  run a zen-cap script against the board (see below)
#   ./box.sh service          COPY the existing repo ./zen-cap into out/ and run it
#   ./box.sh e2e              the S18 legs (a)-(g) — ONLY with BOX_ZENCAP set
#   ./box.sh wmcheck          print the WM-dependent cases; REFUSE to act (D13)
#   ./box.sh clean            down + remove out/ artefacts (binaries stay)
#   ./box.sh help             this text
#
# PORTS — the plan's row 33 collides; this is the resolution (documented here,
# per the plan-review note that "defaults point at the operator's :0 service"
# was critique #6): the blueprint text said the private zen-cap runs on 4446,
# but autobox's own API default is 4446 too. They cannot share a port, so:
#   * autobox's API           BOX_API       = http://127.0.0.1:${BOX_API_PORT:-4446}
#   * the PRIVATE zen-cap API BOX_ZENCAP_API= http://127.0.0.1:${BOX_ZENCAP_API_PORT:-4445}
# 4445 is the port the historical lab used and the operator's service does NOT
# own it; 4444 (the operator's live service) is HARD-REFUSED for both variables
# — no escape hatch, change the port instead.
#
# SAFETY (AGENTS.md: "say which display, every time"; D13, FM25, FM26):
#   * BOX_DISPLAY defaults to :99. :0 / :0.0 are refused for every verb unless
#     AUTOBOX_ALLOW_REAL=1 (which only wmcheck treats as "a human said so").
#   * `up` pins the screen to BOX_RES=1280x800x24 via ./xvfb.sh (depth != 24 is
#     refused there: Xvfb rejects 32 outright, 16 is the silent hazard).
#   * a port already bound by a process we did not start is REFUSED, never
#     adopted (ss -ltnp, the lab.sh:130-132 pattern).
#   * `down`/`clean` reap ONLY pids recorded in out/box.pids (plus processes
#     whose /proc/<pid>/exe lives under OUR out/) — never `pkill -f`, which
#     matches the invoker's own command line and once ended a dev loop.
#   * `service` COPIES the existing repo ./zen-cap (never `go build` into
#     ./zen-cap — that is run.sh's watched file, AGENTS.md) and starts it with
#     cwd = out/ and its own config.json: pkg/config treats a path containing
#     "tmp" as a temp build and falls back to the CWD for config.json, so the
#     cwd must be out/ (the lab.sh:152-166 note).
#   * `e2e` runs ONLY when BOX_ZENCAP points at a built zen-cap binary;
#     otherwise it prints the reason and exits 0 — autobox never requires it.
#
# NO WAIT IS UNBOUNDED (lab.sh lesson): every readiness check goes through
# wait_for <seconds>, prints "TIMED OUT waiting for: <thing>", and fails.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "$HERE/../.." && pwd)"
OUT="$HERE/out"
PIDS="$OUT/box.pids"
INTEGRATION_DIR="$HERE/integration/zen-cap"

BOX_DISPLAY_RAW="${BOX_DISPLAY:-:99}"
BOX_RES="${BOX_RES:-1280x800x24}"          # pinned default; ./xvfb.sh enforces depth 24
BOX_SPEC_DEFAULT="autobox://specs/shopee_plate.yaml"
BOX_SPEC_RESOLVED="${BOX_SPEC:-$BOX_SPEC_DEFAULT}"
BOX_WINDOW_CLASS="${BOX_WINDOW_CLASS:-Autobox}"   # the WM_CLASS the board runs with

say()  { printf '\033[1;36m[box]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[box] WARN\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m[box] ERROR\033[0m %s\n' "$*" >&2; exit 1; }

# ---- guards (run before ANY verb, so "abort before starting anything" is true) ----

# normalise the display to ":N" and refuse the operator's desktop
case "$BOX_DISPLAY_RAW" in
    :*) BOX_DISPLAY_NORM="$BOX_DISPLAY_RAW" ;;
    [0-9]*) BOX_DISPLAY_NORM=":$BOX_DISPLAY_RAW" ;;
    *) die "BOX_DISPLAY must be a display number or :N (got '$BOX_DISPLAY_RAW')" ;;
esac
BOX_NUM="${BOX_DISPLAY_NORM#:}"
BOX_NUM="${BOX_NUM%%.*}"                      # ":0.0" -> 0
case "$BOX_NUM" in
    ''|*[!0-9]*) die "BOX_DISPLAY '$BOX_DISPLAY_RAW' is not a display number" ;;
esac
BOX_DISPLAY="$BOX_DISPLAY_NORM"

guard_display() {
    if [ "$BOX_NUM" -eq 0 ]; then
        if [ "${AUTOBOX_ALLOW_REAL:-0}" = 1 ]; then
            warn "AUTOBOX_ALLOW_REAL=1: proceeding on $BOX_DISPLAY — the operator's REAL desktop. Human-driven by definition (D13); keep the bot off it."
            return 0
        fi
        die "refusing display $BOX_DISPLAY: that is the operator's real desktop (AGENTS.md). Everything here belongs on a scratch server (:99). Escape hatch: AUTOBOX_ALLOW_REAL=1 (read ./box.sh wmcheck first)."
    fi
}

# refuse the operator's live service on :4444 — NO escape hatch; move ports instead
BOX_API_PORT="${BOX_API_PORT:-4446}"
BOX_ZENCAP_API_PORT="${BOX_ZENCAP_API_PORT:-4445}"
BOX_API="${BOX_API:-http://127.0.0.1:${BOX_API_PORT}}"
BOX_ZENCAP_API="${BOX_ZENCAP_API:-http://127.0.0.1:${BOX_ZENCAP_API_PORT}}"

guard_api_url() { # guard_api_url <variable-name> <url>
    case "$2" in
        *:4444|*:4444/*)
            die "$1='$2' targets the operator's LIVE zen-cap service on :4444. This driver never speaks to it. Point $1 at a private port (BOX_API_PORT / BOX_ZENCAP_API_PORT, defaults 4446 / 4445)." ;;
        *) ;;
    esac
    local port="${2##*:}"; port="${port%%/*}"
    if [ "$port" = "4444" ]; then
        die "$1='$2' targets :4444, the operator's live service (see above)."
    fi
}

guard_all() {
    guard_display
    guard_api_url BOX_API "$BOX_API"
    guard_api_url BOX_ZENCAP_API "$BOX_ZENCAP_API"
}

# ---- small helpers (wait_for / spawn / alive / own_procs ported from
# .scratch/xvfb-lab/lab.sh — READ ONLY precedent; the same incidents) ----

wait_for() { # wait_for <seconds> <description> <test-cmd...>
    local secs="$1" desc="$2"; shift 2
    local waited=0
    while ! "$@" >/dev/null 2>&1; do
        sleep 0.25; waited=$((waited + 1))
        if [ "$waited" -ge $((secs * 4)) ]; then
            say "TIMED OUT after ${secs}s waiting for: $desc"
            return 1
        fi
    done
    return 0
}

# spawn_clean <logfile> <cmd...> — detach a long-lived child AND close every
# descriptor it inherited above 0/1/2.
#
# WHY (cmd/autobox/HANG_ISSUES.md): `setsid nohup cmd </dev/null >log 2>&1 &`
# redirects the three standard fds but INHERITS ALL THE OTHERS. Started from an
# agent / IDE shell, the board therefore keeps that shell's private descriptors
# open — measured on this box with `ls -l /proc/<pid>/fd` while the board ran:
# it held the caller's fd 32 (a socket), an inotify fd, an eventpoll and a dozen
# open log files. Whoever waits for EOF on that socket waits FOREVER, so
# `./box.sh up` looks hung minutes after it printed its last line (the same
# hazard on `service` and `xvfb.sh up`). Closing the inherited set in the child
# is what makes the verb return when its own work is done.
#
# The fd list comes from /proc/self/fd: this box's `ulimit -n` is 2097152, so a
# `for fd in 3..$(ulimit -n)` loop is not an option.
spawn_clean() {
    local log="$1"; shift
    setsid nohup bash -c '
        for fd in $(ls /proc/self/fd 2>/dev/null); do
            case "$fd" in (*[!0-9]*|"") continue ;; esac
            [ "$fd" -gt 2 ] && eval "exec $fd>&-" 2>/dev/null
        done
        exec "$@"
    ' _ "$@" </dev/null >>"$log" 2>&1 &
}

# spawn_detached <name> <logfile> <cmd...> — spawn_clean plus the pid record
# (the caller sets the cwd, because the board resolves spec-relative paths).
spawn_detached() {
    local name="$1" log="$2"; shift 2
    spawn_clean "$log" "$@"
    local pid=$!
    echo "$pid $name" >>"$PIDS"
}

spawn() { # spawn <name> <cmd...> — detached, fds closed, pid recorded (lab.sh:88-94)
    local name="$1"; shift
    spawn_detached "$name" "$OUT/$name.log" "$@"
    say "started $name (pid $!) -> out/$name.log"
}

alive() { # still-running recorded children as "pid name"
    [ -f "$PIDS" ] || return 0
    local pid name
    while read -r pid name; do
        [ -n "$pid" ] || continue
        kill -0 "$pid" 2>/dev/null && printf '%s %s\n' "$pid" "$name"
    done <"$PIDS"
}

# own_procs: processes whose EXECUTABLE lives under our out/ — matched by
# /proc/<pid>/exe, never by command-line pattern (lab.sh:196-205). A
# `pkill -f zen-cap` would match the operator's service, this driver's own
# shell, and run.sh; an exe-path match can only hit binaries we built or copied.
own_procs() {
    local p exe
    for p in $(pgrep -x autobox 2>/dev/null) $(pgrep -x zen-cap 2>/dev/null); do
        exe=$(readlink "/proc/$p/exe" 2>/dev/null) || continue
        case "$exe" in
            "$OUT"/*) printf '%s %s\n' "$p" "${exe##*/}" ;;
        esac
    done
}

xvfb_for() { # Xvfb pids whose argv[1] is exactly this display (never :9 for :99)
    local want="$1" p disp
    for p in $(pgrep -x Xvfb 2>/dev/null); do
        disp=$(tr '\0' '\n' < "/proc/$p/cmdline" 2>/dev/null | sed -n 2p)
        [ "$disp" = "$want" ] && printf '%s\n' "$p"
    done
    return 0    # "no match" is an answer, not an error (set -e would abort leg (g))
}

# our_own_xvfb — an Xvfb on $BOX_DISPLAY recorded by ./xvfb.sh's OWN pid file
# (out/xvfb.pids), re-validated through /proc. "Ours" means box.sh may reuse it
# across a crashed board; anything else is foreign and refused.
our_own_xvfb() {
    local f="$OUT/xvfb.pids" pid arg
    [ -f "$f" ] || return 1
    while read -r pid arg; do
        [ -n "$pid" ] || continue
        kill -0 "$pid" 2>/dev/null || continue
        arg=$(tr '\0' '\n' < "/proc/$pid/cmdline" 2>/dev/null | sed -n 2p)
        [ "$arg" = "$BOX_DISPLAY" ] && return 0
    done <"$f"
    return 1
}

port_pid() { # the pid that owns a TCP listen port ('' when nobody does)
    ss -ltnp 2>/dev/null | grep -E ":$1([[:space:]]|$)" \
        | grep -oE 'pid=[0-9]+' | head -1 | cut -d= -f2
}

# refuse_port_adoption <port>: a port we did not bind is NEVER adopted
# (lab.sh:130-132 — the stale-binary-on-4445 incident).
refuse_port_adoption() {
    local port="$1" who
    who=$(port_pid "$port") || true
    [ -n "$who" ] || return 0
    if [ -n "$who" ]; then
        if alive | grep -q "^$who "; then
            return 0    # ours, already recorded — the caller's "already up" path handles it
        fi
        die "port $port is held by pid $who ($(tr '\0' ' ' < "/proc/$who/cmdline" 2>/dev/null | awk '{print $1}')), not started by box.sh: free it or move ours with BOX_API_PORT / BOX_ZENCAP_API_PORT"
    fi
    return 0
}

# fix_recorded_pid <name> <port> — replace the recorded pid with the one that
# actually owns the port (setsid may have forked; lab.sh's record_api_pid).
fix_recorded_pid() {
    local name="$1" port="$2" pid
    pid=$(port_pid "$port") || true
    [ -n "$pid" ] || return 0
    if [ -f "$PIDS" ]; then
        grep -v " $name\$" "$PIDS" > "$PIDS.new" || true
        mv "$PIDS.new" "$PIDS"
    fi
    echo "$pid $name" >>"$PIDS"
    say "$name pid pinned to $pid (the port's real owner)"
}

require_binary() {
    [ -x "$OUT/autobox" ] || die "no out/autobox — run ./box.sh build first"
}

api_ready() { # the autobox API answering at all?
    curl -s --max-time 2 "$BOX_API/health" >/dev/null 2>&1
}

service_ready() {
    curl -s --max-time 2 -o /dev/null "$BOX_ZENCAP_API/automation/actions" 2>/dev/null
}

require_service() {
    service_ready && return 0
    die "the private zen-cap service is not answering on $BOX_ZENCAP_API — run ./box.sh service first"
}

# ---- verbs ----

build() {
    mkdir -p "$OUT"
    say "building out/autobox (env -u CGO_* so the parent tree's ffmpeg flags cannot leak in)"
    ( cd "$HERE" && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH \
        go build -o out/autobox . )
    say "built out/autobox"
}

up() {
    require_binary
    mkdir -p "$OUT"

    # Never silently adopt a half-dead state (lab.sh up: the stale-4445 story).
    if alive | grep -q .; then
        die "children from a previous up are still running: $(alive | awk '{printf "%s ", $2}')— run ./box.sh down first"
    fi
    # A ready-file with no live owner is stale; with a live owner the check above
    # already refused. (plan row 33: `up` refuses if a ready-file exists — the
    # duplicate-class hazard FM13 is the LIVE one, which alive() covers.)
    if [ -f "$OUT/ready.json" ]; then
        warn "removing stale out/ready.json (no live child of ours owns it)"
        rm -f "$OUT/ready.json"
    fi
    rm -f "$PIDS"; : >"$PIDS"

    refuse_port_adoption "$BOX_API_PORT"

    # Xvfb: reuse ours (a crashed board leaves the server up), otherwise start
    # it through ./xvfb.sh, which pins the depth and refuses :0.
    if our_own_xvfb; then
        say "reusing our Xvfb on $BOX_DISPLAY (started by a previous ./xvfb.sh up)"
    else
        say "starting Xvfb $BOX_DISPLAY at $BOX_RES via ./xvfb.sh"
        BOX_DISPLAY="$BOX_DISPLAY" BOX_RES="$BOX_RES" "$HERE/xvfb.sh" up
    fi

    # The board itself. cwd = cmd/autobox so the spec-relative out/ paths land
    # here. spawn_detached = setsid + nohup + EVERY inherited fd closed, so a
    # board started from an agent shell cannot hold that shell's stdout open
    # (HANG_ISSUES.md: that is what made `box.sh up` look hung forever).
    say "starting the board: -spec $BOX_SPEC_RESOLVED"
    : >"$OUT/autobox.log"    # append in spawn_clean; truncate once per up
    ( cd "$HERE" && spawn_detached autobox "$OUT/autobox.log" \
        "$OUT/autobox" \
        -spec "$BOX_SPEC_RESOLVED" \
        -display "$BOX_DISPLAY" \
        -http "127.0.0.1:${BOX_API_PORT}" \
        -ready-file out/ready.json \
        -report out/last_event.txt )
    if ! wait_for "${BOX_READY_TIMEOUT:-20}" "READY on stdout (out/autobox.log)" grep -q '^READY' "$OUT/autobox.log"; then
        echo "--- last lines of out/autobox.log ---" >&2
        tail -8 "$OUT/autobox.log" >&2 || true
        die "the board never printed READY"
    fi
    fix_recorded_pid autobox "$BOX_API_PORT"
    grep '^READY' "$OUT/autobox.log" | sed 's/^/    /'
    say "API $BOX_API — ./box.sh health"
}

# kill_recorded + sweep — reap ONLY what is ours, twice over: the pid file,
# then any process whose exe lives under out/. Never pkill -f (lab.sh:196-205).
down() {
    if [ -f "$PIDS" ]; then
        local pid name
        while read -r pid name; do
            [ -n "$pid" ] || continue
            kill -0 "$pid" 2>/dev/null || continue
            kill "$pid" 2>/dev/null && say "stopped $name (pid $pid)"
        done <"$PIDS"
        for _ in 1 2 3 4; do
            alive | grep -q . || break
            sleep 0.25
        done
        while read -r pid name; do
            kill -0 "$pid" 2>/dev/null && { kill -9 "$pid" 2>/dev/null && say "SIGKILL $name (pid $pid)"; }
        done <"$PIDS"
        rm -f "$PIDS"
    else
        say "no $PIDS — nothing recorded as started by this script"
    fi
    # Sweep by executable path: covers a run whose pid file was lost.
    while read -r pid name; do
        kill "$pid" 2>/dev/null && say "swept leftover $name (pid $pid)"
    done < <(own_procs)
    sleep 0.2
    while read -r pid name; do
        kill -9 "$pid" 2>/dev/null && say "SIGKILL leftover $name (pid $pid)"
    done < <(own_procs)
    # The X server is xvfb.sh's child; it reaps only its own recorded pids.
    "$HERE/xvfb.sh" down || true
    rm -f "$OUT/ready.json"
    say "down"
}

status() {
    printf 'recorded children (alive):\n'; alive | sed 's/^/  /' | grep . || printf '  (none)\n'
    printf 'owned by executable path (out/):\n'; own_procs | sed 's/^/  /' | grep . || printf '  (none)\n'
    printf 'Xvfb for %s: %s\n' "$BOX_DISPLAY" "$(xvfb_for "$BOX_DISPLAY" | tr '\n' ' ')"
    printf 'X sockets: '; ls /tmp/.X11-unix/ 2>/dev/null | tr '\n' ' '; echo
    printf 'autobox API (%s/health): ' "$BOX_API"
    curl -s --max-time 2 -o /dev/null -w '%{http_code}\n' "$BOX_API/health" 2>/dev/null || printf 'no answer\n'
    printf 'private zen-cap API (%s/automation/actions): ' "$BOX_ZENCAP_API"
    curl -s --max-time 2 -o /dev/null -w '%{http_code}\n' "$BOX_ZENCAP_API/automation/actions" 2>/dev/null || printf 'no answer\n'
    return 0
}

health()   { curl -s "$BOX_API/health";    echo; }
geometry() { curl -s "$BOX_API/geometry";  echo; }
pins()     { curl -s "$BOX_API/board";     echo; }
events()   { curl -s "$BOX_API/events?since=${1:-0}"; echo; }
waitev()   {
    local since="${1:?usage: box.sh wait SINCE [kind]}"; local kind="${2:-}"
    local q="since=$since&timeout=${BOX_WAIT_TIMEOUT:-10s}"
    if [ -n "$kind" ]; then q="$q&kind=$kind"; fi
    curl -s "$BOX_API/events/wait?$q"; echo
}
compare()  { curl -s "$BOX_API/compare${1:+?$1}"; echo; }
shot() {
    mkdir -p "$OUT"
    curl -s -o "$OUT/board.png" "$BOX_API/board.png" || die "GET /board.png failed"
    curl -s -o "$OUT/truth.png" "$BOX_API/truth.png" || die "GET /truth.png failed"
    say "wrote out/board.png ($(wc -c <"$OUT/board.png") bytes) and out/truth.png ($(wc -c <"$OUT/truth.png") bytes)"
}

clean() {
    down
    if [ -d "$OUT" ]; then
        # artefacts go, binaries stay (rebuilding zen-cap is a full-tree cgo build).
        find "$OUT" -maxdepth 1 -type f ! -name autobox ! -name zen-cap -delete
        # service output dirs (zen-cap writes automations/ under output_dir)
        find "$OUT" -mindepth 1 -maxdepth 1 -type d -exec rm -rf {} + 2>/dev/null || true
        say "cleaned out/ (kept out/autobox, out/zen-cap if present)"
    fi
}

# service — the PRIVATE zen-cap instance. Copy, never build (AGENTS.md:
# ./zen-cap is run.sh's watched binary); config in out/ with the private port
# and :99; cwd = out/ so pkg/config finds it (lab.sh:152-166).
service() {
    mkdir -p "$OUT"
    if alive | grep -q ' zen-cap$'; then
        say "the private service is already running (recorded): $(alive | grep ' zen-cap$')"
        return 0
    fi
    if service_ready; then
        die "something ALREADY answers on $BOX_ZENCAP_API but is not recorded as ours — refuse to adopt it (find it: ss -ltnp | grep :$BOX_ZENCAP_API_PORT)"
    fi
    refuse_port_adoption "$BOX_ZENCAP_API_PORT"

    local src="${BOX_ZENCAP:-$REPO_DIR/zen-cap}"
    [ -x "$src" ] || die "no zen-cap binary at $src — build zen-cap upstream first (box.sh never builds it, and never runs 'go build' into ./zen-cap)"
    cp "$src" "$OUT/zen-cap"
    say "copied ${src#$REPO_DIR/} -> out/zen-cap"

    # config.json next to the binary wins over the repository one
    # (pkg/config.LoadConfig priority 1 = the binary directory). Derived from
    # the repo config; api_address -> the private port, display -> :99, output
    # and notifications kept inside the sandbox.
    python3 - "$REPO_DIR/config.json" "$OUT/config.json" "$BOX_ZENCAP_API_PORT" "$OUT" "$BOX_DISPLAY" <<'PY'
import json, sys
src, dst, port, out, disp = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5]
cfg = json.load(open(src))
cfg["api_address"] = "127.0.0.1:" + port      # the PRIVATE port, never :4444
cfg["display"] = disp                          # :99 — the box's own screen
cfg["output_dir"] = out                        # screenshots/steps land in out/
cfg["disable_notifications"] = True            # headless is not inert (AGENTS.md)
json.dump(cfg, open(dst, "w"), indent=2)
PY
    say "wrote out/config.json (api_address 127.0.0.1:$BOX_ZENCAP_API_PORT, display $BOX_DISPLAY)"

    # cwd MUST be out/: config discovery + the "tmp path means temp build" rule.
    # env DISPLAY=... beats the exported one so the :99 pin survives whatever the
    # calling shell inherited (AGENTS.md: an IDE shell carries DISPLAY=:0).
    ( cd "$OUT" && LD_LIBRARY_PATH="$REPO_DIR/ffmpeg8/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}" \
        spawn_detached zen-cap "$OUT/service.log" env "DISPLAY=$BOX_DISPLAY" "$OUT/zen-cap" service )
    if ! wait_for "${BOX_SERVICE_TIMEOUT:-30}" "private zen-cap API on $BOX_ZENCAP_API" service_ready_check_for_wait; then
        echo "--- last lines of out/service.log ---" >&2
        tail -8 "$OUT/service.log" >&2 || true
        die "the private service never answered on $BOX_ZENCAP_API"
    fi
    fix_recorded_pid zen-cap "$BOX_ZENCAP_API_PORT"
    say "private zen-cap service ready: $BOX_ZENCAP_API on $BOX_DISPLAY"
}

service_ready_check_for_wait() { service_ready; }

# exec STEPS.json — POST the steps to the PRIVATE zen-cap /automation/exec with
# the resolved window class (plan §4.3 / ZEN_CAP_SERVER_API.md "Run Steps").
# STEPS.json is either a bare array of steps or a full request object.
exec_steps() {
    local f="${1:?usage: box.sh exec STEPS.json}"
    [ -f "$f" ] || die "no such file: $f"
    require_service
    local body
    body=$(jq -n --arg c "$BOX_WINDOW_CLASS" --slurpfile s "$f" \
        'if ($s[0] | type) == "array" then {class: $c, steps: $s[0]} else ($s[0] + {class: $c}) end') \
        || die "STEPS.json is not valid JSON (array of steps or request object): $f"
    curl -s -X POST "$BOX_ZENCAP_API/automation/exec" -d "$body"
    echo
}

# run SCRIPT.yaml — run a zen-cap script against the board. Mechanism (printed
# so nobody has to guess): POST /automation/exec {"script": "<abs path>"} on
# the private service. That path goes through automation.LoadScript ->
# loadScriptPath (pkg/automation/scripts.go:229-248), which returns
# ScriptDir = the YAML's OWN directory, and api_automation.go resolve()
# stores it as spec.scriptDir — so the script's ./templates/ resolves from the
# script dir exactly as with `zen-cap automation-run <path.yaml>`
# (automation_run.go:96 calls the same loader). The CLI resolves script_dir
# identically; exec is chosen because it keeps the run inside the private
# service (same pointer lock, same output_dir) and returns the JSON trace.
run_script() {
    local s="${1:?usage: box.sh run SCRIPT.yaml}"
    [[ "$s" = /* ]] || s="$PWD/$s"
    [ -f "$s" ] || die "no such script: $s"
    require_service
    say "run: POST $BOX_ZENCAP_API/automation/exec {\"script\": \"$s\"} — script_dir = $(dirname "$s") (loadScriptPath); ./templates/ resolves there"
    local body
    body=$(jq -n --arg s "$s" '{script: $s}')
    curl -s -X POST "$BOX_ZENCAP_API/automation/exec" -d "$body"
    echo
}

# ---- e2e (S18 legs a, a', b, c, d, e, f, g) --------------------------------
# The step JSONs are GENERATED under out/ at run time (out/e2e_*.json), not
# committed: they embed absolute paths and are artefacts, `clean` sweeps them.
# The one committed script is integration/zen-cap/find_and_click.yaml.

E2E_FAILS=0
E2E_TOTAL=0
e2e_pass() { E2E_TOTAL=$((E2E_TOTAL + 1)); printf '  PASS  %s\n' "$*"; }
e2e_fail() { E2E_TOTAL=$((E2E_TOTAL + 1)); E2E_FAILS=$((E2E_FAILS + 1)); printf '  FAIL  %s\n' "$*" >&2; }

e2e_ensure_up() {
    if ! api_ready || ! alive | grep -q ' autobox$'; then
        say "e2e: starting the board (./box.sh up)"
        up
    fi
    if ! service_ready; then
        say "e2e: starting the private service (./box.sh service)"
        service
    fi
}

e2e_seq() { curl -s "$BOX_API/health" | jq '.seq // 0'; }

leg_a() { # /compare identical
    local r; r=$(curl -s "$BOX_API/compare")
    if [ "$(echo "$r" | jq -r .identical)" = "true" ]; then
        e2e_pass "leg (a)  /compare identical:true (max_channel_diff $(echo "$r" | jq -r .max_channel_diff))"
    else
        e2e_fail "leg (a)  /compare NOT identical: $r"
    fi
}

leg_a2() { # zen-cap's own screenshot == GET /board.png, byte for byte, right size
    local resp; resp=$(curl -s -X POST "$BOX_ZENCAP_API/automation/screenshot" \
        -d "{\"class\":\"$BOX_WINDOW_CLASS\",\"inline\":true}")
    local status; status=$(echo "$resp" | jq -r .status)
    if [ "$status" != "success" ]; then
        e2e_fail "leg (a') POST /automation/screenshot failed: $resp"; return
    fi
    echo "$resp" | jq -r .base64 | base64 -d > "$OUT/e2e_zc_shot.png"
    curl -s -o "$OUT/board.png" "$BOX_API/board.png"
    local geo w h cw ch
    geo=$(curl -s "$BOX_API/geometry")
    w=$(echo "$resp" | jq -r .width); h=$(echo "$resp" | jq -r .height)
    cw=$(echo "$geo" | jq -r '.client[2]'); ch=$(echo "$geo" | jq -r '.client[3]')
    local bytes_ok=1 size_ok=1
    cmp -s "$OUT/e2e_zc_shot.png" "$OUT/board.png" || bytes_ok=0
    [ "$w" = "$cw" ] && [ "$h" = "$ch" ] || size_ok=0
    if [ "$bytes_ok" = 1 ] && [ "$size_ok" = 1 ]; then
        e2e_pass "leg (a') /automation/screenshot PNG byte-equals GET /board.png; ${w}x${h} == /geometry.client"
    else
        e2e_fail "leg (a') bytes_ok=$bytes_ok size_ok=$size_ok (screenshot ${w}x${h}, client ${cw}x${ch}; files: out/e2e_zc_shot.png vs out/board.png)"
    fi
}

leg_b() { # the find_and_click script lands on the zone CENTRE, root==client+origin
    local script="$INTEGRATION_DIR/find_and_click.yaml"
    [ -f "$script" ] || { e2e_fail "leg (b)  missing $script"; return; }
    local before; before=$(e2e_seq)
    local out; out=$(curl -s -X POST "$BOX_ZENCAP_API/automation/exec" \
        -d "$(jq -n --arg s "$script" '{script: $s}')")
    if [ "$(echo "$out" | jq -r '.ok // false')" != "true" ]; then
        e2e_fail "leg (b)  exec did not report ok:true: $out"; return
    fi
    local step_ok; step_ok=$(echo "$out" | jq '[.steps[] | select(.action=="find_image")] | all(.ok)')
    local ev; ev=$(curl -s "$BOX_API/events/wait?since=$before&kind=click&timeout=5s" | jq '.events[0] // empty')
    if [ -z "$ev" ] || [ "$ev" = "null" ]; then
        e2e_fail "leg (b)  no click event after seq $before (did the board miss the injection?)"; return
    fi
    local zone; zone=$(echo "$ev" | jq -r '.press_hit.zone // "none"')
    local offmax; offmax=$(echo "$ev" | jq 'if .press_hit.offset then (.press_hit.offset | map(if . < 0 then -. else . end) | max) else 999 end')
    # root == client + client_origin from INDEPENDENT sources: the event's own
    # client/root pair vs /geometry's TranslateCoordinates origin (FM10).
    local geo_ok; geo_ok=$(curl -s "$BOX_API/geometry" | jq --argjson e "$ev" \
        '($e.client[0] + .client[0] == $e.root[0]) and ($e.client[1] + .client[1] == $e.root[1])')
    # the report line the historical verify.sh:141 matcher greps (the counter is
    # the sandbox's own 1-based click count, so it is not pinned here). The
    # WINDOW point is DERIVED, never hardcoded here: `click x:-1 y:-1` lands on
    # the engine's found point, which IS the match CENTRE
    # (pkg/automation/finder.go:408 `X: cx+nW/2, Y: cy+nH/2`), i.e. the centre of
    # the zone the fixture declares — exactly what GET /pins/{id} publishes as
    # zones[].center_client. On the shopee_plate board that is (309,215), the
    # number assets/specs_test.go (TestShopeePlateZoneIsWhereTheCropMatches)
    # pins to zen-cap's own matcher; read it live so this grep cannot rot.
    local want_win; want_win=$(curl -s "$BOX_API/pins/december_crop" \
        | jq -r '.zones[] | select(.id=="claim_btn") | .center_client | @csv')
    if ! echo "$want_win" | grep -Eq '^[0-9]+,[0-9]+$'; then
        e2e_fail "leg (b)  GET /pins/december_crop returned no claim_btn center_client (got '$want_win') — cannot check the report line"; return
    fi
    local report_ok=0
    grep -Eq "^click [0-9]+ at root \([0-9]+,[0-9]+\) window \($want_win\) button 1\$" "$OUT/last_event.txt" 2>/dev/null && report_ok=1
    if [ "$step_ok" = "true" ] && [ "$zone" = "claim_btn" ] && [ "$offmax" -le 2 ] \
        && [ "$geo_ok" = "true" ] && [ "$report_ok" = "1" ]; then
        e2e_pass "leg (b)  script ok, kind:click zone=$zone |offset|<=$offmax, root==client+origin, report line matches verify.sh pattern on window ($want_win) [center_client]: $(cat "$OUT/last_event.txt" 2>/dev/null)"
    else
        e2e_fail "leg (b)  step_ok=$step_ok zone=$zone max|offset|=$offmax root==client+origin:$geo_ok report:$report_ok (want window ($want_win) in $OUT/last_event.txt) — event: $(echo "$ev" | jq -c '{client,root,press_hit}')"
    fi
}

leg_c() { # the crop is gone from the board -> find_image times out, no events
    local before_count after_count
    before_count=$(curl -s "$BOX_API/health" | jq '.events.count')
    # Replace the SCENE: unpinning december_crop alone is not enough, the plate
    # paints the same artwork at the same client rect (assets/specs_test.go).
    # A decoy sprite that is NOT the crop takes the plate's place. (fit:none —
    # the 64-px synthetic sprite at engine_scale would resample 372/64, outside
    # the finder band, and POST /board says so.) The scene is written from
    # scratch, not round-tripped from GET /board: GET returns the asset name
    # without its autobox:// scheme, which POST then cannot resolve.
    local scene='{"window":{"width":372,"height":800},"capture":{"scope":"window"},"background":{"mode":"flat","color":"202020"},"pins":[{"id":"decoy_grid","image":"autobox://imgs/grid_sprite.png","at":[60,600],"fit":"none"}]}'
    local put
    put=$(curl -s -X POST "$BOX_API/board" -d "$scene" | jq -r 'if .status then .status else "ok-replaced" end')
    if [ "$put" = "error" ]; then
        e2e_fail "leg (c)  POST /board refused: $put"; return
    fi
    local steps
    steps=$(jq -n --arg t "$INTEGRATION_DIR/templates/save_december_crop.png" \
        '[{action:"find_image", image:$t, scale_ref:682, similarity:0.85, timeout:"2s"}]')
    local out; out=$(curl -s -X POST "$BOX_ZENCAP_API/automation/exec" \
        -d "$(jq -n --arg c "$BOX_WINDOW_CLASS" --argjson s "$steps" '{class:$c, steps:$s}')")
    local ok; ok=$(echo "$out" | jq -r 'if .ok != null then .ok else (.steps | all(.ok)) end')
    local err; err=$(echo "$out" | jq -r '.error // ""')
    after_count=$(curl -s "$BOX_API/health" | jq '.events.count')
    if [ "$ok" = "false" ] && echo "$err" | grep -qi "not found" \
        && [ "$before_count" = "$after_count" ]; then
        e2e_pass "leg (c)  find_image timed out ('$err'), events $before_count -> $after_count (unchanged)"
    else
        e2e_fail "leg (c)  ok=$ok error='$err' events $before_count -> $after_count"
    fi
}

leg_d() { # drag: kind:drag, a real trail, duration, moved
    local before; before=$(e2e_seq)
    local steps='[{"action":"drag","x":50,"y":600,"x2":250,"y2":600,"duration":"300ms"}]'
    curl -s -X POST "$BOX_ZENCAP_API/automation/exec" \
        -d "$(jq -n --arg c "$BOX_WINDOW_CLASS" --argjson s "$steps" '{class:$c, steps:$s}')" \
        >"$OUT/e2e_drag.json"
    local ev; ev=$(curl -s "$BOX_API/events/wait?since=$before&kind=drag&timeout=5s" | jq '.events[0] // empty')
    if [ -z "$ev" ] || [ "$ev" = "null" ]; then
        e2e_fail "leg (d)  no drag event (see out/e2e_drag.json)"; return
    fi
    local trail dur moved
    trail=$(echo "$ev" | jq '.trail | length')
    dur=$(echo "$ev" | jq -r '.duration_ms // 0')
    moved=$(echo "$ev" | jq -r '.moved')
    if [ "$trail" -ge 5 ] && [ "$dur" -gt 0 ] && [ "$moved" = "true" ]; then
        e2e_pass "leg (d)  kind:drag trail=$trail duration_ms=$dur moved:true"
    else
        e2e_fail "leg (d)  trail=$trail (need >=5) duration_ms=$dur moved=$moved — event: $(echo "$ev" | jq -c '{trail:(.trail|length),duration_ms,moved}')"
    fi
}

leg_e() { # scroll amount 3 -> exactly one scroll{ticks:3}, zero unmatched, NO second input
    local before_seq; before_seq=$(e2e_seq)
    local steps='[{"action":"scroll","direction":"down","amount":3,"x":100,"y":400}]'
    curl -s -X POST "$BOX_ZENCAP_API/automation/exec" \
        -d "$(jq -n --arg c "$BOX_WINDOW_CLASS" --argjson s "$steps" '{class:$c, steps:$s}')" \
        >"$OUT/e2e_scroll.json"
    # NO flush click, NO settle-and-sleep: §4.5 says a derived event keeps its
    # raw siblings and arrives on its OWN — the owner arms its select timer on
    # Machine.PendingDeadline (sandbox.nextWake), so the quiet scroll accumulator
    # expires --scroll-coalesce after the LAST wheel release and nothing else.
    # The old leg injected a second click to force the flush, which is exactly
    # the "the fixture needs another input to report the first" behaviour FM22
    # forbids. Ask /events/wait and MEASURE the arrival instead of sleeping.
    local t_send; t_send=$(date +%s%3N)
    local res; res=$(curl -s "$BOX_API/events/wait?since=$before_seq&kind=scroll&timeout=1s")
    local t_arr; t_arr=$(date +%s%3N)
    local delay=$(( t_arr - t_send ))
    local evs; evs=$(echo "$res" | jq '.events // []')
    local n_all n_ticks
    n_all=$(echo "$evs" | jq 'length')
    n_ticks=$(echo "$evs" | jq '[.[] | select(.scroll_ticks == 3)] | length')
    local unmatched; unmatched=$(curl -s "$BOX_API/events?since=$before_seq&kind=unmatched_press" | jq '.events | length')
    if [ "$n_ticks" = "1" ] && [ "$n_all" = "1" ] && [ "$unmatched" = "0" ]; then
        e2e_pass "leg (e)  one scroll{ticks:3}, zero unmatched_press, surfaced ${delay} ms after the step returned with NO second input (--scroll-coalesce 50ms)"
    else
        e2e_fail "leg (e)  scroll(ticks=3)=$n_ticks of $n_all scroll event(s) (need exactly 1), unmatched=$unmatched (need 0), waited ${delay} ms — $(echo "$evs" | jq -c 'map({seq,kind,scroll_ticks})') (408 = never emitted: $(echo "$res" | jq -c 'del(.events)' 2>/dev/null))"
    fi
}

leg_f() { # type "ab" -> 2 key events, or focusNotOurs explains why not
    local before_seq; before_seq=$(e2e_seq)
    local steps='[{"action":"type","text":"ab"}]'
    curl -s -X POST "$BOX_ZENCAP_API/automation/exec" \
        -d "$(jq -n --arg c "$BOX_WINDOW_CLASS" --argjson s "$steps" '{class:$c, steps:$s}')" \
        >"$OUT/e2e_type.json"
    local nkeys
    nkeys=$(curl -s "$BOX_API/events?since=$before_seq&kind=key" | jq '.events | length')
    if [ "$nkeys" = "2" ]; then
        e2e_pass "leg (f)  2 key events for type \"ab\""
        return
    fi
    local focus_note
    focus_note=$(curl -s "$BOX_API/health" | jq -r '[.checks[]? | select(.id=="focusNotOurs")] | length')
    if [ "$focus_note" != "0" ]; then
        e2e_pass "leg (f)  keys=$nkeys, but the focusNotOurs check explains it (no WM on $BOX_DISPLAY to focus our window; D13/wmcheck)"
    else
        e2e_fail "leg (f)  keys=$nkeys (need 2) and no focusNotOurs to blame — see out/e2e_type.json"
    fi
}

leg_g() { # down leaves no autobox / our Xvfb / our private zen-cap pid
    local left=""
    while read -r pid name; do left="$left $name($pid)"; done < <(own_procs)
    local xv; xv=$(xvfb_for "$BOX_DISPLAY")
    if [ -n "$xv" ]; then left="$left Xvfb($(echo "$xv" | tr '\n' ' '))"; fi
    if [ -z "$left" ]; then
        e2e_pass "leg (g)  down left no autobox / $BOX_DISPLAY Xvfb / private zen-cap pid (X sockets now: $(ls /tmp/.X11-unix/ 2>/dev/null | tr '\n' ' '))"
    else
        e2e_fail "leg (g)  leftovers:$left"
    fi
}

e2e() {
    if [ -z "${BOX_ZENCAP:-}" ]; then
        say "e2e: SKIPPED, exit 0 — the plan is emphatic that autobox never requires zen-cap."
        say "e2e: run the S18 legs with BOX_ZENCAP=<path to a built zen-cap> ./box.sh e2e"
        say "e2e: (e.g. BOX_ZENCAP=$REPO_DIR/zen-cap ./box.sh e2e)"
        exit 0
    fi
    [ -x "$BOX_ZENCAP" ] || die "BOX_ZENCAP='$BOX_ZENCAP' is not an executable — build zen-cap upstream first"
    command -v jq >/dev/null || die "e2e needs jq"
    guard_all
    mkdir -p "$OUT"
    e2e_ensure_up

    echo "== S18 e2e legs on $BOX_DISPLAY (autobox $BOX_API, private zen-cap $BOX_ZENCAP_API) =="
    leg_a
    leg_a2
    leg_b
    leg_c
    leg_d
    leg_e
    leg_f
    say "e2e: ./box.sh down (leg (g) checks the reaping)"
    down
    leg_g
    echo "== e2e summary: $((E2E_TOTAL - E2E_FAILS))/$E2E_TOTAL legs passed =="
    [ "$E2E_FAILS" -eq 0 ] || exit 1
}

wmcheck() {
    cat <<'EOF'
WM-dependent cases (D13) — these need a real window manager, i.e. the operator's
session, and they MOVE THE POINTER and STEAL FOCUS while running:
  1. activation            — the window accepts _NET_ACTIVE_WINDOW and the click
                             that follows lands focused (focus-follows-typing is
                             leg (f)'s sibling: keys reach the window only when a
                             WM gave it focus)
  2. _NET_WM_STATE_ABOVE   — always_on_top actually stacks us above the rest
  3. reparented geometry   — under a framing WM, /geometry.client stays correct
                             even though ConfigureNotify coordinates are
                             parent-relative (FM11; the frame offset must not leak)
  4. duplicate class       — a decoy reparented under a frame window is still
                             found / still flagged by the duplicateClass check
The automated path NEVER runs these (AGENTS.md: an agent-driven loop must not
touch :0). DO NOT point the Live suite at the real session:
  DISPLAY=:0 go test ./... -run Live     # WRONG — every Live test SKIPS on
                                         # display 0 BY DESIGN (row 34/FM26:
                                         # requireScratchDisplay refuses :0/:0.0
                                         # before a single X call). A green run
                                         # there is 28 SKIPs, not a test.
To exercise these cases, by hand, on the operator's real session:
  1. ./box.sh up                          # or run the binary directly:
     ./out/autobox -display :0 -allow-real-display   # the human opt-in; the
                                         # binary still refuses :0 without it
  2. with the REAL window manager: raise/activate the Autobox window (click
     its taskbar entry / alt-tab to it), then check BY HAND:
     curl -s http://127.0.0.1:4446/geometry | jq '.client, .frame, .map_state, .focus_is_ours'
       - client stays root-correct even though ConfigureNotify x/y are
         parent-relative under the framing WM (FM11);
       - focus_is_ours flips true only if the WM honoured activation;
     curl -s http://127.0.0.1:4446/health | jq '.checks'   - duplicateClass /
       obscuredAbove / focusNotOurs are the ledger's own verdicts under a WM.
  3. a decoy run (duplicate class, case 4): start a second board with the
     same WM_CLASS and read the duplicateClass check entry above.
EOF
    if [ "${AUTOBOX_ALLOW_REAL:-0}" != "1" ]; then
        die "refusing to act: the cases above are WM-dependent — they only mean something on the operator's real session, which this driver never drives (D13). Read them, then re-run with AUTOBOX_ALLOW_REAL=1 to acknowledge (this driver still runs nothing — the Live go tests do, by hand)."
    fi
    say "AUTOBOX_ALLOW_REAL=1 acknowledged. wmcheck itself runs NOTHING; walk the manual steps above (activate the board with the real WM, read GET /geometry and /health by hand, -allow-real-display on the binary). The Live go suite refuses :0 and must NOT be pointed at it."
}

usage() { sed -n '2,40p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; }

# ---- dispatch: guards FIRST, so a refusal starts nothing ----
cmd="${1:-help}"
[ $# -gt 0 ] && shift
case "$cmd" in
    help|--help|-h) usage; exit 0 ;;
esac
guard_all
case "$cmd" in
    build)   build ;;
    up)      up ;;
    down)    down ;;
    status)  status ;;
    health)  health ;;
    geometry) geometry ;;
    pins)    pins ;;
    events)  events "$@" ;;
    wait)    waitev "$@" ;;
    compare) compare "$@" ;;
    shot)    shot ;;
    exec)    exec_steps "$@" ;;
    run)     run_script "$@" ;;
    service) service ;;
    e2e)     e2e ;;
    wmcheck) wmcheck ;;
    clean)   clean ;;
    *) usage; die "unknown verb: $cmd (./box.sh help)" ;;
esac
