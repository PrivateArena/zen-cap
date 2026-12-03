#!/usr/bin/env bash
# make_assets.sh — DEV-TIME ONLY (blueprint row 41). Never invoked at run time:
# the binary reads assets through //go:embed (row 40), never from these paths.
#
#   ./make_assets.sh copy          re-import the three sample PNGs from the zen-cap
#                                  parent tree into assets/imgs/ (data, never code)
#   ./make_assets.sh gen-grid      regenerate the synthetic assets/imgs/grid_sprite.png
#                                  (exists nowhere else in the repo — the fixture is
#                                  not merely a mirror of the parent tree)
#   ./make_assets.sh verify        print each sha256; exit 1 on drift between the
#                                  embedded copies and their upstream sources, so a
#                                  re-cut template upstream becomes a loud diff
#
# --from DIR points the upstream side at an alternate repo root (used to
# demonstrate drift without touching the real automations/templates/*).
#
# Mapping (fixed by row 40; the destination names are what the specs and the
# `autobox://` scheme use):
#   <from>/pkg/automation/testdata/shopee_plate_claimable.png -> assets/imgs/shopee_plate_372.png
#   <from>/automations/templates/save_december_crop.png       -> assets/imgs/save_december_crop.png
#   <from>/automations/templates/save_december_crop.png       -> integration/zen-cap/templates/save_december_crop.png
#   <from>/automations/templates/play_button.png             -> assets/imgs/play_button.png
# The integration/ destination is the zen-cap script's OWN copy (row 32): the
# same artwork bytes again, so `verify` screams if upstream re-cuts the crop and
# either local copy stayed behind.
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
IMGS="$HERE/assets/imgs"
DEFAULT_FROM="$(cd "$HERE/../.." && pwd)"   # repo root of zen-cap
FROM="$DEFAULT_FROM"

verb=""
while [ $# -gt 0 ]; do
    case "$1" in
        --from) shift; [ $# -gt 0 ] || { echo "ERROR: --from needs a directory" >&2; exit 1; }
                FROM="$(cd "$1" && pwd)" ;;
        --from=*) FROM="$(cd "${1#--from=}" && pwd)" ;;
        copy|gen-grid|verify) verb="$1" ;;
        *) echo "usage: $0 {copy|gen-grid|verify} [--from REPO_ROOT]" >&2; exit 1 ;;
    esac
    shift
done
[ -n "$verb" ] || { echo "usage: $0 {copy|gen-grid|verify} [--from REPO_ROOT]" >&2; exit 1; }

# src -> dst pairs, in the row-40 mapping order.
map_pairs() {
    printf '%s\t%s\n' \
        "$FROM/pkg/automation/testdata/shopee_plate_claimable.png" "$IMGS/shopee_plate_372.png"
    printf '%s\t%s\n' "$FROM/automations/templates/save_december_crop.png" "$IMGS/save_december_crop.png"
    printf '%s\t%s\n' "$FROM/automations/templates/play_button.png"        "$IMGS/play_button.png"
    # row 32: the integration script's committed template copy (same artwork).
    printf '%s\t%s\n' "$FROM/automations/templates/save_december_crop.png" \
        "$HERE/integration/zen-cap/templates/save_december_crop.png"
}

sha() { sha256sum "$1" | awk '{print $1}'; }

copy() {
    mkdir -p "$IMGS"
    local src dst
    while IFS=$'\t' read -r src dst; do
        [ -f "$src" ] || { echo "ERROR: source missing: $src" >&2; exit 1; }
        mkdir -p "$(dirname "$dst")"
        cp "$src" "$dst"
        echo "copied ${src#$FROM/} -> ${dst#$HERE/}  $(sha "$dst")"
    done < <(map_pairs)
}

# gen-grid writes a 64x64 synthetic sprite with go run (stdlib image/png only,
# so it needs no module downloads): flat #101010 field, #404040 grid lines
# every 16 px, a magenta 4x4 registration block at the origin. Byte-stable:
# same input, same PNG, so verify can pin it.
gen_grid() {
    mkdir -p "$IMGS"
    local tmp; tmp="$(mktemp -d)"
    cat > "$tmp/gen.go" <<'EOF'
package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
)

func main() {
	const n = 64
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	bg := color.NRGBA{0x10, 0x10, 0x10, 0xff}
	line := color.NRGBA{0x40, 0x40, 0x40, 0xff}
	mark := color.NRGBA{0xff, 0x00, 0xff, 0xff}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			c := bg
			if x%16 == 0 || y%16 == 0 {
				c = line
			}
			if x < 4 && y < 4 {
				c = mark
			}
			img.SetNRGBA(x, y, c)
		}
	}
	if err := png.Encode(os.Stdout, img); err != nil {
		panic(err)
	}
}
EOF
    if ! go run "$tmp/gen.go" > "$IMGS/grid_sprite.png"; then
        echo "ERROR: gen-grid: go run failed" >&2
        rm -f "$IMGS/grid_sprite.png"
        rm -rf "$tmp"
        exit 1
    fi
    rm -rf "$tmp"
    echo "generated assets/imgs/grid_sprite.png  $(sha "$IMGS/grid_sprite.png")"
}

verify() {
    local rc=0 src dst
    while IFS=$'\t' read -r src dst; do
        if [ ! -f "$dst" ]; then
            echo "MISSING  ${dst#$HERE/} — run ./make_assets.sh copy" >&2
            rc=1
            continue
        fi
        if [ ! -f "$src" ]; then
            echo "DRIFT    ${dst#$HERE/}: upstream source missing ($src)" >&2
            rc=1
            continue
        fi
        local s d
        s="$(sha "$src")"; d="$(sha "$dst")"
        if [ "$s" = "$d" ]; then
            echo "ok       ${dst#$HERE/}  $d"
        else
            echo "DRIFT    ${dst#$HERE/}" >&2
            echo "           embedded $d" >&2
            echo "           upstream $s  (${src#$FROM/})" >&2
            rc=1
        fi
    done < <(map_pairs)
    # The synthetic sprite has no upstream; verify only asserts it exists and
    # prints its digest (row 40 requires it to exist nowhere else).
    if [ -f "$IMGS/grid_sprite.png" ]; then
        echo "ok       assets/imgs/grid_sprite.png  $(sha "$IMGS/grid_sprite.png")  (synthetic)"
    else
        echo "MISSING  assets/imgs/grid_sprite.png — run ./make_assets.sh gen-grid" >&2
        rc=1
    fi
    return $rc
}

case "$verb" in
    copy) copy ;;
    gen-grid) gen_grid ;;
    verify) verify ;;
esac
