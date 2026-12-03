# zen-cap integration (blueprint row 32)

A **zen-cap script + template copy** for the optional `box.sh e2e` leg (b). It
lives under `cmd/autobox/` but is NOT part of autobox's runtime: the autobox
binary never reads this directory, and `autobox -check` passes with it deleted
(pinned by `cmd/autobox/integration_test.go`). `templates/save_december_crop.png`
is its own committed copy of the artwork (same sha256 as
`assets/imgs/save_december_crop.png` and the upstream
`automations/templates/` file — `./make_assets.sh verify` checks all three).

## Running it

Against a board started by `./box.sh up` and a private service started by
`./box.sh service` (autobox API `127.0.0.1:4446`, private zen-cap API
`127.0.0.1:4445`, display `:99` — never the operator's `:0`/`:4444`):

```bash
./box.sh run integration/zen-cap/find_and_click.yaml
# which is POST $BOX_ZENCAP_API/automation/exec {"script": "<abs path to the YAML>"}:
# the service loads it with the same loader as `zen-cap automation-run <path.yaml>`,
# and script_dir = this directory, so ./templates/ resolves from here.
# Equivalent by hand, from cmd/autobox:
zen-cap automation-run integration/zen-cap/find_and_click.yaml --display :99
```

`box.sh e2e` (the full S18 leg list) runs it only when `BOX_ZENCAP` points at a
built zen-cap binary; without it, e2e prints the reason and exits 0. The e2e is
**optional** — autobox itself never requires zen-cap at run or build time.

## Why the step looks the way it does

The step is `find_image` + `then: click` with NO offsets:

* the engine's found point is the match **centre** —
  `pkg/automation/finder.go:408` returns `MatchDetail{X: cx + nW/2, Y: cy + nH/2}`
  and `setFound` stores it, so `click x:-1 y:-1` clicks THAT. The live board
  confirms it: the step lands on client **(309,215)**, which is exactly the
  `claim_btn` zone centre of the rect (279,210,61,11) — a zone declared at the
  measured top-left therefore has its centre on the click point for free, and
  **no `offset_x`/`offset_y` is needed**. The plan/task brief call the found
  point the top-left and prescribe `offset_x: 30`/`offset_y: 5`; measured, that
  pushes the click from the centre (309,215) to (339,220) — the rect's last
  column and row — and the board reports `press_hit.offset (30,5)`, a
  half-template counted twice. The offsets therefore stay absent
  (leg (b) asserts |offset| <= 2);
* `if_found` would NOT work with `then:` — the engine's `if_found` handler
  (pkg/automation/engine.go) implements only `steps`/`else` and silently
  ignores `then`/`offset_x`/`offset_y`. Only `find_image`/`find_text`/
  `wait_until` act on `then`;
* `scale_ref: 682` is the frame width the crop was cut at: the engine resamples
  the 112-px crop by `372/682 = 0.5455` to 61 px — measured score 0.9060 vs 0.3862
  at 1:1 (the §4.1 miss the plan is built around), the match centred on
  plate-source (309,175) in a 61x11 rect whose top-left is (279,170).
