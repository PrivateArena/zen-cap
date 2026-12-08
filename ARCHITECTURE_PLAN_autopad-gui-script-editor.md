# Architecture Plan: autopad — a Gio GUI editor for automation YAML scripts

## 1. Summary

Authoring an automation YAML today means keeping `AUTOMATION_API.md` (1071 lines) open beside the
editor, because the format carries ~50 wire fields, per-action required/enum rules, alias pairs
(`confidence`/`similarity`), a two-tier scale contract (`scale_ref`: 0.4–2.5 plausible per
`pkg/automation/actions.go:1291-1292`, 0.25–4.0 survivable per `pkg/automation/finder.go:189-201`),
and a region mini-language — while a typo in a key name is **silently dropped** (`yaml.Unmarshal` is
non-strict: `pkg/automation/manager.go:89`, `pkg/automation/scripts.go:100`, `scripts.go:239`), so
`similarty: 0.8` runs at 0.90 and reports nothing.

This plan builds `cmd/autopad`, an Actiona-style desktop editor (action palette on the left; step
sequence with enable/reorder/delete plus a generated property form on the right) whose only job is to
author and repair YAML scripts. It is a second nested Go module, like `cmd/autobox`, and shares exactly
one thing with zen-cap: a new pure-Go module `pkg/autodsl` (module path `autodsl`) holding the
automation *language* — the `Step`/`Script` types, the 29-action catalog, structured validation, a
line-accurate lint, and comment-preserving `yaml.Node` editing.

The property form is **generated from the same `[]FieldSpec` that answers `GET /automation/actions`**
(`pkg/automation/catalog.go:355`), so the HTTP contract, the validator, the doc and the editor share one
table. The lint only ever reports rules the engine itself enforces, and never reports a rule it cannot
derive from the code (see §5-D6 and the audit in Phase A step 5).

**Explicitly out of scope for v1:** running scripts, capturing the screen, cutting templates from a live
frame, and editing anything but `*.yaml`. `cmd/autobox` and `.scratch/xvfb-lab` stay the way a script is
proven against pixels; autopad is the way a script is written.

## 2. Prerequisite fixes (these are bugs today; the plan depends on them)

| # | Fix | Why this plan needs it | Acceptance |
|---|---|---|---|
| P1 | `run.env:33` `RUN_WATCH_EXCLUDE_FILE="yaml"` does nothing: `run.sh:687` applies it as `! -name "yaml"` (an exact filename), while `run.sh:595` includes `yaml yml` in the watched extensions, so **`automations/*.yaml` is a watched source file** — saving a script from the GUI would rebuild and restart the operator's live `zen-cap service` | Ctrl+S must not restart a running service | `run.env` reads `RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"`. Discriminating command, run from the repo root (non-zero before the fix, `0` after): `find . -type f \( -name "*.go" -o -name "*.yaml" \) ! -name "*.yaml" -print | grep -c "^\./automations/"` |
| P2 | `pkg/automation/manager.go:83` reads each YAML with `os.ReadFile` — **unbounded**, and `loadScripts` re-runs on every `GetAll()` (`manager.go:129-131`), which the hotkey picker reaches (`pkg/automation/picker.go:42` ← `cli.go:75`). `MaxScriptFileBytes` (`scripts.go:39`) guards the listing path only | The plan's "every read is bounded" claim, and a GUI-written file the manager cannot parse currently just *vanishes* (`manager.go:89-91` `continue`), seeding `Example_Reward_Clicker.yaml` if it was the only one (`manager.go:33-50`) | `manager.loadScripts` uses the bounded `autodsl.ReadFile`; `TestManagerReadIsBounded` writes a 5 MiB YAML and asserts a named error rather than an allocation |
| P3 | The per-action field lists in `catalog.go` under-report fields the engine reads: `if_found` accepts `region` (used at `engine.go:371` `poller.step(interpolatedStep.Region, probe)`) but does not document it | The GUI form is generated from those lists, so an undocumented-but-live field becomes invisible in the editor *and* would be flagged as "ignored" by the new lint | `pkg/automation/catalog_reads_audit_test.go` (new) proves `if_found` documents `region`; the whole audit runs clean |

## 3. System boundaries

```mermaid
graph TD
    subgraph M1["module zen-cap  (root: cgo, bundled FFmpeg)"]
        ENG["pkg/automation — engine<br/>actions.go:256 leafActions (21)<br/>actions.go:282 controlFlowActions (8)<br/>engine.go:87 executeStepList<br/>engine.go:183 executeStepWithControl"]
        APIF["api_automation.go:514 GET /automation/actions<br/>api_automation.go:156 ValidateScript<br/>api_automation.go:399 bound aliases"]
        MGR["manager.go:55 loadScripts (P2)"]
        BOX["cmd/autobox (module autobox)<br/>checks/checks.go:55-58 scale copies"]
    end

    subgraph M2["module autodsl  (pkg/autodsl) — NEW · pure Go + yaml.v3"]
        TY["types.go — Step, Script, WindowTarget, TargetConfig"]
        CAT["catalog.go — FieldSpec, ActionSpec(+Category), actionDocs"]
        VAL["validate.go — Validate() []Diagnostic"]
        LNT["lint.go — Lint() []Diagnostic"]
        SRC["source.go — yaml.Node tree: decode / edit / encode"]
        RF["ref.go — Ref, Walk, Flatten, Align"]
        LIS["scripts.go — ListStoredScripts, ReadFile, LoadScript"]
        CON["consts.go — both scale bands, bounds, MaxScriptFileBytes"]
    end

    subgraph M3["module autopad  (cmd/autopad) — NEW · Gio + gio-select"]
        PROJ["project/ — Workspace, Document, Op stack, TemplateInfo (no Gio)"]
        UI["ui/ — theme, app, palette, sequence, inspector, problems, source"]
        MAIN["main.go — flags, app.Main(), one window"]
    end

    YAML[("automations/*.yaml<br/>automations/templates/*.png")]

    ENG -->|replace autodsl| M2
    APIF --> M2
    MGR -->|ReadFile| CON
    BOX -->|replace autodsl: scale bands only| CON
    UI -->|imports| M2
    PROJ -->|imports| M2
    UI --> PROJ
    MAIN --> UI
    PROJ -->|read; atomic rename on save| YAML

    WATCH["run.sh watcher — excludes cmd/ (run.env:32);<br/>pkg/autodsl edits DO rebuild zen-cap (intended);<br/>automations/*.yaml excluded by P1"]
    WATCH -.-> M1
    WATCH -.->|rebuild| M2
```

Hard rule, machine-checked by `cmd/autopad/project/isolation_test.go`: **autopad's import graph
contains no `zen-cap/...` path** — only `autodsl`. That is what makes
`libavdevice.so.61/62: cannot open shared object file` impossible for this binary, and what lets
`pad.sh` build with `env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH` like `cmd/autobox/box.sh` does.

## 4. Module topology (exact contents)

`pkg/autodsl/go.mod` — new (bare module path, the `cmd/autobox` precedent):

```
module autodsl

go 1.24.0

require gopkg.in/yaml.v3 v3.0.1
```

Root `go.mod` — append:

```
require autodsl v0.0.0

replace autodsl => ./pkg/autodsl
```

`cmd/autopad/go.mod` — new, plus `replace autodsl => ../../pkg/autodsl`:

```
module autopad
go 1.24.0
require (
    autodsl v0.0.0
    gioui.org v0.10.1
    github.com/gunir/gio-select v0.2.1
    golang.org/x/image v0.28.0
    gopkg.in/yaml.v3 v3.0.1
)
```

`cmd/autobox/go.mod` — modify: add the same `require autodsl v0.0.0` + `replace autodsl =>
../../pkg/autodsl` and reference `autodsl.PlausibleScaleMin/Max` / `autodsl.MaxScaleFactor` instead of
the local copies at `cmd/autobox/checks/checks.go:55-58` and `cmd/autobox/board/pin.go:17-18`.

Go-sum / network facts (verified against `$(go env GOMODCACHE)`):

* A directory `replace` needs no `go.sum` entry **for `autodsl` itself**, and no network for it. Its own
  requirement `gopkg.in/yaml.v3 v3.0.1` must still be hashed: the root `go.sum:110-111` already has it
  (zen-cap imports yaml directly), and **`cmd/autopad/go.sum` must be generated** by `go mod tidy` in
  step 1 — that file does not exist yet.
* `gioui.org@v0.10.1` and every dependency MVS selects for it are present **as `.zip`s** in the module
  cache: `gioui.org/shader@v1.0.8`, `eliasnaur.com/font@v0.0.0-20230308162249`,
  `github.com/go-text/typesetting@v0.3.4`, `golang.org/x/net@v0.48.0`, `x/sys@v0.39.0`, `x/text@v0.32.0`,
  `x/image@v0.26.0`, `x/exp@v0.0.0-20250408133849`, `github.com/gunir/gio-select@v0.2.1`.
* cgo prerequisites for `gioui.org/app` on Linux (all confirmed resolvable by `pkg-config` on this box):
  `gioui.org@v0.10.1/app/os_x11.go:13` → `x11 xkbcommon xkbcommon-x11 x11-xcb xcursor xfixes`;
  `app/egl_wayland.go:18` → `egl wayland-egl`; `app/os_wayland.go:53` → `wayland-client wayland-cursor`.
  The wayland files are behind `!nowayland` (not `!no_wayland`); X11 is behind `!nox11`. Step 1 decides
  whether to keep wayland or add `-tags nowayland`, and records the answer in `pad.sh`.
* Do **not** add a `go.work` (`.gitignore` already lists `go.work`/`go.work.sum`): a workspace merges
  the graphs and re-imports the MVS hazard §5-D1 exists to avoid.

## 5. Key decisions (each with the alternative it killed)

### D1 — The shared kernel is a third nested module: `pkg/autodsl`

* **Chosen**: `pkg/autodsl`, module `autodsl`, pure Go + yaml.v3; zen-cap, autopad and autobox each
  `replace` it to the local directory.
* **Rejected — `pkg/autolint` inside the root module + `replace zen-cap => ../../` in autopad**: MVS
  would put zen-cap's pins in the GUI's build list (root `go.mod:16` requires
  `golang.org/x/exp/shiny@v0.0.0-20250606033433`; Gio requires `@v0.0.0-20250408133849`; the newer wins,
  and `gioui.org/widget/material/theme.go:8` then compiles against a version Gio never tested), and one
  stray `import "zen-cap/pkg/capture"` turns a GUI build into a FFmpeg build.
* **Rejected — the GUI reads `GET /automation/actions` over HTTP instead of a package**: it needs the
  service up to edit, it cannot get **line numbers** (the endpoint validates a decoded `Script`, not the
  file), and AGENTS.md's posture toward the operator's live `:4444` service is "hard-refused, no
  opt-in". Also the operator asked for a shared lint package, not for a running daemon.
* **Rejected — a generated `catalog.json` snapshot**: exactly the drift the catalog was designed
  against ("It is *derived*, not written prose", `pkg/automation/catalog.go:11-18`).
* **Cost accepted and mitigated**: a nested module is invisible to the parent's `./...` (verified: root
  `go list ./...` lists 18 packages, zero `autobox` entries), so `go test ./...` at the root does not
  cover autodsl's own tests. Mitigation: the *drift/contract* tests live in `pkg/automation` and
  `cmd/autobox`, which the root/`box.sh` sets do run; `pad.sh test` runs all three module sets, with the
  root set `-p 1` per AGENTS.md's pointer-fighting caveat (§11).

### D2 — Step identity is a positional `Ref`; no `id:` field in the YAML

"Our yaml doesn't expose id, so organizing actions can be tricky" is a missing *address type*, not a
missing field. `autodsl.Ref` names a step exactly, survives undo/redo, and prints:

```go
type Branch uint8
const (BranchSteps Branch = iota; BranchElse)   // which list of its own step a child lives in
type Hop struct{ Index int; Branch Branch }      // "the Index-th step of the Branch list of the step so far"
type Ref struct{ Fn string; Hops []Hop }         // Fn=="" ⇒ Script.Steps; else Script.Functions[Fn]
```

`steps[3]/steps[0]` reads "the first step of the else-branch…" — `String()` is defined in §8 `ref.go`
and always round-trips through `ParseRef`.

* **Rejected — persisted `id: a1b2c3`**: changes the agent-facing contract, the engine would ignore it
  so duplicate/dangling ids are undetectable at runtime, and it dirties every line of the four shipped
  scripts. It survives a *move* but not an agent rewriting the file — the stability it buys is the
  stability this workflow does not have.
* **Rejected — YAML comment anchors `# pad:x`**: an agent regenerating a script strips comments, and
  `yaml.v3` attaches comments to nodes in ways that break under reordering.
* **Complement — `Align`**: after an *external* reload, `autodsl.Align(old, new Script, r Ref) Ref`
  re-anchors the selection: LCS over the two `Flatten()` sequences keyed by
  `(action, sorted field signature)`, tie broken by **|index distance|** then by input order, falling
  back to "next sibling after the nearest preceding match" rather than to "nothing selected".
* **Display rule**: the sequence pane numbers rows (`#7`) and shows the existing `label:` — Actiona's
  "Line/Label" column needs nothing new in the format.

### D3 — Persistence edits the `yaml.Node` tree; never decode→encode

`autodsl.Source` keeps the document node as the thing written; the typed `Script` is a projection
re-decoded from that node after every mutation. The alternative — `yaml.Marshal(Script)` — deletes the
~40% comment prose of `automations/Auto_Slide_Daily_Shopee.yaml` (the `scale_ref` calibration essay),
reorders keys to struct order, and drops any key the struct lacks.

**Honest limit, measured by the red-team pass and re-measured in step 7**: `yaml.v3`'s encoder does not
reproduce its input byte-for-byte. Sequence indentation, inline-comment padding
(`Image_Clicker_Example.yaml:11` `similarity: 0.9            # alias…`) and 4-space-indented files
(`Example_Reward_Clicker.yaml`, written by `yaml.Marshal` at `manager.go:110`) come out differently.
So the invariant is **"no semantic change, comments and key order preserved, diff limited to the lines
you touched"**, not byte identity, and `Source.Encode` sets `yaml.Encoder.SetIndent(2)` and sniffs the
input's indentation to keep even that diff small. §9 step 7 asserts the achievable version; a
first-save-that-reflows-the-file is called out in §10 (F2) so it is a known cost, not a surprise.

### D4 — "Disable this step" is a real `enabled: false` field

`Enabled *bool` on `autodsl.Step` (`yaml/json:"enabled,omitempty"`), honoured in
`pkg/automation/engine.go:183` `executeStepWithControl` immediately before the `when` check at
`engine.go:187`, logging in the same shape as `engine.go:193` does today. `nil` ⇒ enabled, so existing
scripts marshal unchanged.

* **Rejected — comment the step out**: re-enabling means reconstructing node text, the diff is huge, and
  a half-commented block is a silent semantic change.
* **Rejected — `when: "false"`**: `when` is *interpolated* (`engine.go:185`, `eval.go:179`) — using a
  runtime condition as an editor toggle conflates "off in this script" with "off in this variable state".
* **Known, accepted consequence** (§10 F14): a disabled step keeps its `label`, so `goto` to it is
  still valid and execution resumes at the step after it; and the trace records a skipped step as a
  success, exactly as the `when` path does today (`engine.go:100` `beginResult`,
  `engine.go:126` `recordResult`). The lint adds `goto_into_disabled` (warning) so the editor says it
  out loud; changing the trace's skip/success distinction is a separate, pre-existing decision this
  plan declines to make.

### D5 — No Run button in v1

* **Rejected — "Run" shelling to `zen-cap automation-run`**: it injects real input (AGENTS.md requires a
  scratch display and an explicit opt-in for that class), and the operator's mental model ("my bot is
  running this") differs from what the button would actually do (a live loop does **not** re-read YAML —
  AGENTS.md "Dev loop").
* **Chosen**: in-process `Validate` only. If Run is wanted later the shape already exists:
  `project.Runner{Bin, Display string}` plus the `:0`-refusal rule `cmd/autobox/box.sh` implements.

### D6 — Forms and lint rules come from tables the engine already owns

29 hand-built action forms would move the documentation into the GUI, where it rots. `ui/inspector.go`
renders `autodsl.LookupAction(name).Fields`; the palette groups by one added field (`Category`).

To keep "the lint only reports what the engine enforces" honest, Phase A adds
`pkg/automation/catalog_reads_audit_test.go`: for every `leafActions` key, parse the *named* handler
(`runClick`, …) with `go/ast`, collect selector expressions on the `Step` value, and assert each is in
that action's documented `fields`. Control flow (`if_found`…) is parsed out of
`executeStepWithControl`'s `case` blocks. This is what catches the P3 class of bug in CI instead of in
production. Interpolation is the other half of the same rule: `autodsl.Interpolable()` returns the
**exact** field list `eval.go:165-199` `InterpolateStep` touches, so the GUI never demands an integer
where the engine would have substituted `{{w}}`, and never promises `{{}}` on `scale_ref`/`count`/
`offset_x`/`offset_y`/`tolerance`/`chunk_runes`, where it would fail to decode (`yaml: cannot unmarshal
!!str "{{w}}" into int`).

### D7 — Reorder with buttons + Alt↑/↓ in v1; pointer drag is a later additive step

A row's drag gesture fights `layout.List`'s scroll gesture in Gio, and a botched drag *reorders steps* —
the worst failure this app can have. The model already exposes only `MoveOp`, so drag is additive: a `⣿`
handle owning its own `layout.Area`, a drop-indicator line, no Gio DnD API. Not in v1.

### D8 — Theme: the `gio-design` skill's `Palette`, not `material` defaults

`ui/theme.go` implements `Palette`/`rgb`/`mix`/`Faded`/`Dim`/`Tint`/`Selected`/`Hover`, a registry keyed
by config constants, `Space{XXS..XL}`, `zoomed(unit.Metric, k)` and `syncTheme(Palette)`; contract tests
assert WCAG contrast on the *measured* surfaces and that no colour literal exists outside `theme.go`.
The skill lives at `/media/jang/home/Deve/zen-mcp/resources/skills/gio-design.md` (sections 9–19 are the
theme contract; 5–8 are layout/spacing/combo-box rules) and `gio-select`'s own skill documents the combo
box. `material`'s palette has only `Bg/Fg/ContrastBg/ContrastFg`, so a recessed strip, muted summary text
and `OK/Warn/Error` diagnostic chips need named roles regardless.

## 6. Data flow and state

```mermaid
sequenceDiagram
    participant U as Operator
    participant UI as ui.App (fieldEditors, sel)
    participant D as project.Document
    participant S as autodsl.Source (yaml.Node)
    participant C as autodsl Check()
    participant F as automations/foo.yaml

    U->>UI: click "find_image" in palette
    UI->>D: Apply(NewInsertOp(parentRef, at, "find_image"))
    D->>S: InsertStep(parent, at, action)  → new Ref, node {- action: find_image}
    D->>S: Decode()  (whole document node → Script, *yaml.TypeError aware)
    D->>C: Check(src.Encode(), baseDir)
    C-->>D: []Diagnostic (code, severity, Ref, Line, Field)
    D-->>UI: Rows(), Diags(), Dirty()
    UI->>UI: sel = new Ref → syncEditors() rebuilds once
    U->>UI: type "682" in scale_ref
    UI->>UI: ParseFieldValue → inline error, no commit yet
    U->>UI: Enter / focus-out
    UI->>D: Apply(NewSetFieldOp(ref,"scale_ref",682))
    D->>C: re-check (scale_out_of_band appears live)
    U->>UI: Ctrl+S
    UI->>D: Save()
    D->>F: sha256(disk)==base ? Encode() : ErrConflict
    D->>F: write .foo.yaml.tmp → Sync → Rename
```

State ownership — one writer per decision:

| State | Owner | Explicitly *not* held by |
|---|---|---|
| YAML text, comments, key order | `autodsl.Source` node tree | `ui` |
| typed `Script`, `[]Diagnostic`, `dirty`, `base` hash | `project.Document` (derived cache) | `ui` |
| selection `Ref`, filter text, collapsed groups, editor buffers | `ui.App` | `project` |
| theme name, split fractions, automation dir, text zoom | `project.Config` (JSON) | `ui` |
| the action/field/category table | `autodsl` | autopad (it renders it) |

```mermaid
stateDiagram-v2
    [*] --> Clean: Open()
    Clean --> Dirty: Apply(op)
    Dirty --> Dirty: Apply(op) / Undo() / Redo()
    Dirty --> Clean: Save() ok
    Dirty --> Conflict: Save() and sha256(disk) != base
    Clean --> Reload: ExternalChange() and clean
    Reload --> Clean: Reload + Align(sel) + ops.Clear()
    Dirty --> ReloadForced: ExternalChange() and dirty
    ReloadForced --> Dirty: "Keep mine" (base := new hash)
    ReloadForced --> Clean: "Discard" → Reload + ops.Clear()
    Conflict --> Dirty: "Overwrite"
    Conflict --> Clean: "Discard and reload" (ops.Clear())
```

`Reload` **clears the undo stack** in every branch: an `Op` holds `Ref`s, and after an external rewrite
those Refs address different steps than `Align` would choose. Losing undo after an out-of-band edit is
cheaper than applying an inverse to the wrong node.

## 7. UI specification

```
┌───────────────────────────────────────────────────────────────────────────────────────┐
│ [script ▾ Auto_Save_Shopee]  New  Save(Ctrl+S)  Undo  Redo       filter:[      ] theme│
├───────────────┬───────────────────────────────────────────┬───────────────────────────┤
│ PALETTE       │ SEQUENCE                                  │ INSPECTOR  (row #7)       │
│ [search……]    │ # ☑ action      label    summary           │ action: find_image        │
│ ▸ pointer     │ 1 ☑ wait_until  —        Block until …     │ image   [templates/x.png] │
│   click       │ 2 ☑ wait        settle   Sleep. Cancellable│ find_image · Poll the …   │
│   drag        │ 3 ☐ find_image  claim    Poll for a templ. │ scale_ref [ 682 ] 0.4–2.5 │
│ ▸ keyboard    │ 4 ☑ click   ⚠ —          Click at a point  │ confidence[ 0.9 ] region[..]│
│ ▸ waiting     │ 5 ☑ loop    —            Repeat steps …    │ then ▾ [click]            │
│ ▸ vision      │   └ 6 ☑ click —          …                 │ ┌────────┐ 112×20 crop    │
│ ▸ window      │ 7 ☑ goto → claim (→ #3)                    │ │thumb   │ ×0.545 → 61 px │
│ ▸ flow        │ 8 ☐ stop                                   │ └────────┘ band: ok        │
│ ▸ system      │ [▲][▼][⎘][✕][+ after]                     │ + 1 unknown key (edit)    │
├───────────────┴───────────────────────────────────────────┴───────────────────────────┤
│ PROBLEMS  ✕ steps[3].scale_ref: factor 0.31 is below 0.4 — the engine refuses the step │
│           ⚠ steps[2].similarty: unknown key (did you mean "similarity"?)              │
│           ⚠ step "claim" is a goto target but is disabled (enabled: false)            │
└───────────────────────────────────────────────────────────────────────────────────────┘
```

Pane mapping to the request: the user's **left sidebar** = PALETTE; the user's **right sidebar**
(editing, moving, deleting) = SEQUENCE (list, checkbox, ▲▼⎘✕, drag-free reorder) **+** INSPECTOR (the
generated field form). Two panes on the editing side because a list and a property form cannot share one;
neither is a third concept.

Interaction contract:

* Palette click = `InsertOp` **after** the selection in the selection's own list; with a `loop`/
  `if_found`/`if_pixel`/`if_window` selected, `+ after` inserts as its first child of `steps`.
* `sel` change ⇒ `syncEditors()` rebuilds buffers once; the UI owns them until the next change. Field text
  validates on every keystroke (`autodsl.ParseFieldValue`) and **commits on Enter/focus-out**, so a
  half-typed `sca` never reaches the file.
* Problems row click ⇒ select that `Ref`; if `Line > 0`, the source pane scrolls to and highlights it.
* Rows for actions with `InjectsInput` (`catalog.go:37`, the flag `deny_api_input` obeys at
  `api_automation.go:227`) carry a warn chip: "this moves your pointer" is visible while authoring.
* `x`/`y`/`x2`/`y2` accept an integer **or** `{{expr}}` — `Step.X` is `interface{}` (`types.go:10`) and
  `InterpolateStep` substitutes strings (`eval.go:184-196`). Nothing else accepts `{{}}` (D6).
* Status line is a `layout.Stacked` overlay (skill rule), never a rigid Flex child.
* Scroll `layout.List`s are `App` fields (`paletteList`, `seqList`, `probList`) — a per-frame `List` resets
  the scroll position.
* Enum fields use `github.com/gunir/gio-select` v0.2.1: `selects.New(items, idx).InLayer(&popups)`,
  `Update(gtx)` in the update pass, `LayoutFunc(style)` in the draw pass, and **`ui.App.popups
  selects.Layer` must wrap the whole frame** or every menu is clipped by its pane.
* `material.NewTheme()` registers **no fonts**: `th.Shaper = text.NewShaper(text.WithCollection(gofont.Collection()))`.

## 8. Implementation blueprint

*Depends* names §9 step numbers. Every signature is a contract — bodies are the implementer's job.

### Phase A — extract `pkg/autodsl`; zen-cap's behaviour unchanged

| File | Action | Concrete signature / schema (pseudocode) | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/go.mod` | create | `module autodsl`; `require gopkg.in/yaml.v3 v3.0.1` | — | `cd pkg/autodsl && go build ./...` |
| `go.mod` (root) | modify | `require autodsl v0.0.0` + `replace autodsl => ./pkg/autodsl` | A1 | `go build ./...` at root |
| `pkg/autodsl/consts.go` | create | `MaxScriptFileBytes = 4<<20` (from `scripts.go:39`) · `DefaultImageConfidence = 0.90` (`finder.go:40`) · **`PlausibleScaleMin = 0.4`, `PlausibleScaleMax = 2.5`** (`actions.go:1291-1292`) · **`MaxScaleFactor = 4.0`** (`finder.go:189`) · `MinVFBWidth/MaxVFBWidth/MinVFBHeight/MaxVFBHeight/MinTargetScale/MaxTargetScale/MaxTargetPort/MaxTargetStringLen` (`target_validate.go:22-46`) · `MinTemplateWidth = 24` (heuristic floor for the *lint chip only*, documented as a heuristic, not the engine's rule) · `func TargetTypeNames() []string` | — | no numeric literal for any of these survives in `pkg/automation` or `cmd/autobox` |
| `pkg/autodsl/types.go` | create — move `pkg/automation/types.go` with `mv`, then `package autodsl` | struct bodies and **all yaml/json tags unchanged**; `func (s Step) MatchThreshold(def float64) float64` (rename of `types.go:89` `matchThreshold`) | A2 | see A4 |
| `pkg/automation/types.go` | modify — becomes the alias shim | `type Step = autodsl.Step` · `type Script = autodsl.Script` · `type WindowTarget = autodsl.WindowTarget` · `type TargetConfig = autodsl.TargetConfig` · `const defaultImageConfidence = autodsl.DefaultImageConfidence` | A3 | `go test ./pkg/automation/...` and `go test -p 1 ./...` green |
| `pkg/automation/engine.go`, `pkg/automation/actions.go` | modify (3 call sites) | `engine.go:278`, `actions.go:927`, `actions.go:1441`: `step.matchThreshold(...)` → `step.MatchThreshold(...)` | A3 | `grep -rn "matchThreshold" pkg/ \| grep -v Match` prints nothing |
| `pkg/automation/finder.go` | modify | delete `maxScaleFactor` (`:189`) and `defaultImageConfidence` (`:40`); use `autodsl.MaxScaleFactor` in `checkScale` (`:196`) and `autodsl.DefaultImageConfidence`; keep both function signatures | A3 | `go test ./pkg/automation/...` green incl. `TestDocScaleMarginsAreReproducible` |
| `pkg/automation/actions.go` | modify | delete local `plausibleScaleMin/plausibleScaleMax` (`:1291-1292`); `templateScaleRef` (`:1301-1310`) uses `autodsl.PlausibleScaleMin/Max`; **keep the error message text identical** | A3 | `TestTemplateScaleUsesTheFrameNotTheRegion` + `grep -rn plausibleScale pkg/` empty |
| `pkg/autodsl/bounds.go` | create | `func ValidateTargetBounds(tc TargetConfig) error` — the body of `target_validate.go:56`, **messages verbatim** | A3 | `TestTargetBoundsMessages` golden list green |
| `pkg/automation/target_validate.go` | modify | keep the **8 exported constants as forwarding consts** (`const MaxTargetStringLen = autodsl.MaxTargetStringLen`, …) because `api_automation.go:399-406` aliases them; keep `ValidateTargetType` (needs `pkg/target`); `ValidateTargetBounds` delegates; fix the now-false comment at `:15` ("All constants are single-sourced HERE") | A3 | `go build ./...` at root; `TestValidateScriptRefusesTargetBounds` (`catalog_test.go:256`) green |
| `pkg/autodsl/region.go` | create | `type Region struct{X,Y,W,H int; Shorthand bool}`<br>`func ParseRegionSyntax(s string) (Region, error)` — `FULL|SCREEN|TL|TR|BL|BR|HL|HR|HT|HB` or `x,y,w,h`; no haystack knowledge | A3 | `finder.go:773 ParseRegion` delegates the syntax half and keeps the geometry half; `TestRegionShorthandsMatchEngine` over the full shorthand list |
| `pkg/autodsl/catalog.go` | create — move the data half of `pkg/automation/catalog.go` | `type FieldSpec struct{Name,Type,Description string; Required bool; Enum []string; Default string}` (unchanged shape, `catalog.go:21`)<br>`type ActionSpec struct{Action, Summary, Category string; InjectsInput, X11Only bool; Fields []FieldSpec; Returns json.RawMessage}` (`Category` is the one added field)<br>`var actionDocs map[string]docEntry` (was `catalogDocs` `:96`; `docEntry` keeps summary/injectsInput/fields/anyOf/returns/x11Only **+ category**)<br>`var commonFields []FieldSpec` (`:60`)<br>`func Actions() []string` — the DSL's authoritative sorted name set<br>`func Catalog() []ActionSpec` — **the single builder** (fields + `commonFields`, same sort as `catalog.go:375`)<br>`func LookupAction(name string) (ActionSpec, bool)`<br>`func StepSchema() []FieldSpec` (reflects `autodsl.Step` json tags, was `:418`)<br>`var stepFieldDocs map[string]string` (was `:437`)<br>`func Categories() []string` · `func Interpolable() map[string]bool` · `var categoryOf = map[string]string{…}` | A3, P3 | `TestEveryActionIsCategorised`, `TestCategoriesArePopulated`, `TestCatalogGoldenJSON` (hash captured in step A7, re-baselined in steps 9/10) |
| `pkg/automation/catalog.go` | modify | keep `type FieldSpec = autodsl.FieldSpec`, `type ActionSpec = autodsl.ActionSpec` (**required**: `api_automation_test.go:58`, `api_target_request_test.go:384,388`, `catalog_test.go:200-201` name them); `Catalog()` = `autodsl.Catalog()` then, for any dispatch-table name missing from the DSL, append `ActionSpec{Action:n, Summary:"undocumented"}` (preserve `catalog.go:366-370`); keep `CatalogJSON`, `InjectsInput`, `LookupAction`, `ValidateSteps`, `ValidateScript` as delegations; delete `catalogDocs`, `stepFieldDocs`, `jsonTypeOf`, `stepFieldSet/StringField/FieldValue` | A7 | the four `catalog_test.go` tests (`:14,:54,:94,:194`) green |
| `pkg/automation/catalog_drift_test.go` | create | `func TestDSLActionSetMatchesDispatcher(t *testing.T)` — `set(autodsl.Actions()) == set(keys(leafActions) ∪ controlFlowActions)`, both directions, missing names printed (today: 21 + 8 = 29, and `catalogDocs` already has all 29) | A7 | adding a `leafActions` key with no DSL entry fails it (prove once, revert) |
| `pkg/automation/catalog_reads_audit_test.go` | create | `func TestCatalogDocumentsEveryFieldTheActionReads(t *testing.T)` — `go/ast`: for each `leafActions` key, parse the handler function it names, collect `step.X`/`interpolatedStep.X` selectors, map `X`→wire name via the json tag, assert membership in `LookupAction(name).Fields`; parse `executeStepWithControl`'s `case` blocks the same way for control flow<br>`func TestInterpolableMatchesEval(t *testing.T)` — assert `autodsl.Interpolable()` equals the fields assigned in `eval.go:165-199` (same ast pass) | A7, P3 | it reports the P3 gap before the fix and goes green after; `if_found` ⇒ `region` present |
| `pkg/autodsl/scripts.go` | create — move `pkg/automation/scripts.go` | `type ScriptSummary struct{…}` **field `File string \`json:"file"\`` stays `File`** (`scripts.go:26`; `automation_list.go:51` prints `file`)<br>`func ReadFile(path string) ([]byte, error)` (was `readScriptFile`, `:43`) — bound applied before the buffer grows<br>`func ListStoredScripts(dir string) ([]ScriptSummary, error)` (`:62`) · `func FilterValidScripts(…)` (`:153`) · `func FlattenSteps(…)` (`:166`) · `func LoadScript(which, dir string) (Script, string, error)` (`:181`) | A7, A5 | `automation.ListStoredScripts`/`LoadScript`/`FlattenSteps` stay 1-line delegations so `automation_list.go`, `api_run.go:1037`, `automation_run.go` are untouched; `scripts_test.go` green |
| `pkg/automation/scripts.go` | modify | `const maxScriptFileBytes = autodsl.MaxScriptFileBytes` (**required**: `scripts_test.go:299,303` use it); delegating funcs above; package comment pointing at `pkg/autodsl` | A5 | `go vet ./...` at root clean |
| `pkg/automation/manager.go` | modify (P2) | `loadScripts` (`:55`) calls `autodsl.ReadFile` instead of `os.ReadFile`; on a read/parse error, log one line naming the file instead of `continue`-in-silence (`:89-91`) | A5 | `TestManagerReadIsBounded` (5 MiB file ⇒ named error), `TestAutomationManagerSeedingAndLoading` green |
| `cmd/autobox/checks/checks.go`, `cmd/autobox/board/pin.go`, `cmd/autobox/go.mod`, `cmd/autobox/api/defects_test.go` | modify | go.mod: `require autodsl v0.0.0` + `replace autodsl => ../../pkg/autodsl`; replace the copies at `checks/checks.go:55-58` and `board/pin.go:17-18` with `autodsl.PlausibleScale*`/`autodsl.MaxScaleFactor`; update the citation in the error string asserted at `api/defects_test.go:222` from `(pkg/automation/finder.go:189)` to `(pkg/autodsl/consts.go)` **in the same commit as the message change** | A3 | `cd cmd/autobox && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go test ./...` green |
| `run.env` | modify (P1) | `RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"` + a comment naming why (the old value matched nothing) | — | watcher predicate excludes `./automations/*.yaml` |

### Phase B — structured diagnostics, validation, lint

| File | Action | Concrete signature / schema | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/diag.go` | create | `type Severity uint8; const (SeverityError Severity = iota; SeverityWarning; SeverityInfo)`<br>`type Diagnostic struct{Severity Severity; Code string; Ref Ref; ListIndex int /*index in its own step list, the value RunError.StepIndex carries today*/; Path string /*"steps[3].scale_ref"*/; Line, Column int; Field, Message, Hint string}`<br>`func (d Diagnostic) String() string` · `func (ds []Diagnostic) Errors()/Warnings()/Infos() []Diagnostic` · `Has(code string) bool` · `ByRef(r Ref) []Diagnostic`<br>codes: `unknown_action, missing_required, need_at_least_one, bad_enum, unknown_key, ignored_field, dangling_goto, goto_into_disabled, duplicate_label, missing_image, scale_no_ref, scale_out_of_band, scale_too_small, bad_region, bad_duration, bad_coord, alias_conflict, uninterpolable, empty_branch, no_terminator, target_bounds, target_type, disabled_step, x11_only, unresolved_template, multi_document, alias_step_readonly, duplicate_key, unread_field_on_this_action` | A6 | `TestDiagnosticCodesAreUsed` — every declared code is emitted by ≥1 rule and every emitted code has a constant |
| `pkg/autodsl/validate.go` | create — move the logic of `catalog.go:519-667` | `func ValidateScript(s Script) []Diagnostic` (errors only)<br>`func ValidateSteps(steps []Step) []Diagnostic`<br>`func validateStep(step Step, hasRunWindow bool) []Diagnostic` — same order as today: action name → required → anyOf → enum → recurse `Steps` → recurse `Else` (`catalog.go:557-630`) — **the order is the contract** because the legacy wrapper reports element 0<br>`func stepFieldSet(Step, string) bool`, `stepStringField`, `stepFieldValue` (reflection over json tags)<br>`func Legacy(d Diagnostic) string` reproduces **all four** current shapes: `"step %d: %s"` (`:551`), `"in %s steps: %w"` (`:623`), `"in %s else: %w"` (`:626`), `"target: %w"` (`:537`) | B1, A6, A7 | `TestValidateSteps` (`catalog_test.go:117`) green; `TestValidationMessagesAreLegacy` compares `Legacy()` against a golden list of today's strings including one nested-`else` and one target case |
| `pkg/automation/catalog.go` | modify | `func ValidateScript(s Script) error` / `ValidateSteps(steps []Step) error` = first DSL diagnostic (list order preserved) → `&RunError{Code: CodeBadRequest, Message: autodsl.Legacy(d), StepIndex: d.ListIndex}`; nil otherwise | B2 | `api_automation.go:156/160/165/726/729`, `automation_run.go:124`, `scripts.go:120` unchanged; `GET /automation/validate` body byte-comparable on a fixture set |
| `pkg/autodsl/keys.go` | create | `func strictKeys(stepNode *yaml.Node, action string) []Diagnostic`<br>• key ∉ `autodsl.FieldNames()` (every `Step` json tag) ⇒ `unknown_key` **error** (it is dropped by the decoder, so the intent is lost), with a Levenshtein ≤ 2 suggestion<br>• key ∈ `Step` but ∉ `LookupAction(action).Fields` ⇒ `ignored_field` **warning**, `Hint` naming the actions that *do* read it (safe only because A8's audit keeps those lists truthful)<br>• `similarity`+`confidence` both set ⇒ `alias_conflict` warning naming the winner (`types.go:89`) | A8, B1 | `TestTypoIsReportedWithSuggestion`, `TestKnownAliasIsNotReported`, `TestRegionOnIfFoundIsNotIgnored` (P3 regression) |
| `pkg/autodsl/lint.go` | create | `func Lint(s Script, baseDir string) []Diagnostic` — warnings/info; codes from B1: `dangling_goto` (label absent from **this list and every enclosing list up to the script root**, matching `engine.go:101-118`'s local-first-then-propagate search; a top-level label is therefore always a legal target from inside a `loop`/`if_found`), `duplicate_label` (same list), `goto_into_disabled`, `missing_image` (`os.Stat` of `filepath.Join(baseDir, ref)` after a containment check; `baseDir` = `filepath.Dir(scriptPath)`, the same rule `LoadScript` returns at `scripts.go:250`), `scale_no_ref`, `scale_out_of_band` (**PlausibleScale band**), `scale_too_small` (rendered width < `MinTemplateWidth`, Info), `empty_branch`, `no_terminator`, `disabled_step` (Info), `x11_only`, `unresolved_template`<br>`func Check(src []byte, baseDir string) (Script, []Diagnostic, error)` — decode (via `Source`) + `Validate` + `Lint` + `strictKeys`<br>**`{{` rule**: any value containing `{{` is never a `bad_*`/`missing_image` **error**: it is `unresolved_template` (Info) if `Interpolable()[field]` is true, else `uninterpolable` (Error, the engine will fail to decode it). `Interpolate` leaves unknown names verbatim (`eval.go:19-21`), so `duration: "{{t}}"` is unknowable at authoring time | B2, B3, A8 | one table test per code, each with an `{{}}` variant; the four `automations/*.yaml` produce **zero errors** and an exactly-asserted warning set |
| `pkg/autodsl/scalecheck.go` | create | `type ScaleVerdict struct{ScaleRef, NaturalW, CaptureW, RenderedW int; Factor float64; Band string /*ok \| out \| unknown */; Reason string}`<br>`func CheckScale(scaleRef, naturalW, captureW int) ScaleVerdict` — the arithmetic of `templateScaleRef` (`actions.go:1302-1310`): `scaleRef<=0 \|\| captureW<=0` ⇒ `unknown`; factor outside `PlausibleScale*` ⇒ `out` (that is what makes the step fail at runtime); plus `finder.checkScale`'s wider `[1/MaxScaleFactor, MaxScaleFactor]` reported in `Reason` when it is the *outer* band that is violated | A3, B1 | `TestCheckScaleAgreesWithEngine`: for a table of (scaleRef, captureW) pairs, `Band=="out"` ⇔ `templateScaleRef` returns a permanent error; and `Band!="out"` ⇔ `finder.checkScale` accepts |
| `pkg/autodsl/interp.go` | create | `var interpolable = map[string]bool{…}` (the `eval.go:165-199` list: text, keys, duration, image, timeout, target, command, message, title, output, region, language, model, when, color, window.title, window.class, x, y, x2, y2) + `func Interpolable() map[string]bool` | A8 | A8's ast test asserts equality against `eval.go` |
| `pkg/autodsl/step_fields.go` | create | `func FieldNames() map[string]bool` (from `StepSchema()`)<br>`func FieldsForAction(action string) []FieldSpec`<br>`func FieldKind(wire string, spec FieldSpec) Kind` with `type Kind uint8; const (KindText Kind = iota; KindBool; KindEnum; KindDuration; KindRegion; KindImageRef; KindPath; KindKeyValue; KindStepList; KindWindowSelector)`<br>`func ParseFieldValue(wire string, spec FieldSpec, raw string) (*yaml.Node, []Diagnostic)` — the **only** text→node path in the GUI; integer/float fields accept `{{…}}` iff `Interpolable()[wire]`, else a hard `uninterpolable` error; empty ⇒ the caller clears the key | A8, B1, B4 | `TestParseFieldValuePerKind`, `TestParseFieldValueRejectsCurlyBracesOnScaleRef` |

### Phase C — `yaml.Node` editing kernel

| File | Action | Concrete signature / schema | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/ref.go` | create | `type Branch uint8; const (BranchSteps Branch = iota; BranchElse)` · `type Hop` · `type Ref` (as §5-D2)<br>`func (r Ref) Equal(o Ref) bool` · `IsZero()` · `Depth()` · `String()` · `Parent() (Ref, bool)` · `Child(i int, b Branch) Ref` · `MarshalText()/UnmarshalText()`<br>`func ParseRef(s string) (Ref, error)`<br>`func Walk(s Script, fn func(Ref, Step))` — **iterates `Functions` in sorted key order** (a Go map, so unsorted `Walk` would make `Align`/`Rows` non-deterministic)<br>`func Flatten(s Script) []Ref` · `func Resolve(s Script, r Ref) (Step, bool)` · `func Align(old, new Script, r Ref) Ref` | B1 | `TestWalkIsDeterministicFlatten` (100 runs, one order), `TestRefStringRoundTrips`, `TestAlign` (insert/delete/move/no-op/ambiguous-twins), nesting through `else`, function-rooted refs |
| `pkg/autodsl/source.go` | create | `type Source struct{ doc *yaml.Node; index map[string]*yaml.Node /*Ref.String() → the step's MappingNode*/; style seqStyle; diags []Diagnostic }`<br>`func Parse(src []byte) (*Source, []Diagnostic)` — `yaml.Decoder` **in a loop**: a stream with >1 document is a fatal `multi_document` diagnostic (measured: `yaml.Unmarshal` into a Node returns **nil error** and keeps only document 1, so a naive Parse silently truncates a two-script file on save)<br>`func (s *Source) Decode() (Script, []Diagnostic)` — `s.doc.Content[0].Decode(&script)`; a `*yaml.TypeError` is **not** fatal: keep its per-line messages as `duplicate_key`/type diagnostics and return the partial `Script` (measured: partial decode succeeds), so the GUI shows what parsed instead of blanking; the index is rebuilt here and is the *only* Ref→node map<br>`func (s *Source) StepNode(r Ref) (*yaml.Node, error)` — `Kind == yaml.AliasNode` ⇒ error `alias_step_readonly` (an alias shares its anchor's node, so writing through it would mutate every other user of the anchor)<br>`func (s *Source) SetField(r Ref, wire string, v *yaml.Node) error` — replace in place if the key exists; **otherwise append at the end of that mapping and never reorder existing keys** (yaml.v3 recomputes `Line`/`Column` on encode, so "put it on line N" is not a thing; preserving the operator's key order is what keeps the diff small)<br>`func (s *Source) ClearField(r Ref, wire string) error`<br>`func (s *Source) InsertStep(parent Ref, at int, action string) (Ref, error)` — creates a `!!seq` entry mapping with `action` as the first key; honours the sequence's existing `Style` (`yaml.FlowStyle` vs `BlockStyle`: deleting the last step yields `steps: []`, and inserting into a flow sequence needs `[` / `]` handling, not `- `)<br>`func (s *Source) DeleteStep(r Ref) error` · `MoveStep(from, to Ref) error` (refuse `to` inside `from`, refuse across an alias) · `SetEnabled(r Ref, on bool) error` · `LineOf(r Ref) int` · `Encode() ([]byte, error)` (indent sniffed from the source, `SetIndent(2)` default) | C1 | `TestMultiDocumentIsRefused`, `TestAliasStepIsReadOnly`, `TestSetFieldNeverReordersKeys` (assert exactly one changed line), `TestFlowAndBlockSequencesBothAcceptAnInsert`, `TestDeleteLastStepKeepsFileLoadable`, `TestTypeErrorIsReportedNotSwallowed` |
| `pkg/autodsl/testdata/commented_script.yaml` | create | a fixture in the shape yaml.v3 emits (2-space indent, no inline-comment padding) plus a header comment block, a nested `loop.steps`, an `else:`, one `similarty:` typo, one `enabled: false`, one anchor+alias pair, one flow sequence | — | used by the tests above so they never depend on operator files |
| `pkg/autodsl/roundtrip_test.go` | create | `func TestNoOpEncodeIsByteIdenticalOnCanonicalFixture`<br>`func TestNoOpEditKeepsCommentsAndKeyOrder(t *testing.T)` — over `testdata/*` **and, when present, `../../automations/*.yaml`**: every comment line of the input appears in the output; each mapping's key order is unchanged; `yaml.Unmarshal(before,&Script) == yaml.Unmarshal(after,&Script)`<br>`func TestShippedScriptsMarshalUnchanged` — the invariant `types.go:74` *claims* by citing `TestExampleScriptRoundTripsUnchanged`, a test that does not exist in `manager_test.go` | C2 | green for all four real scripts |

### Phase D — `enabled` in the engine (the only behaviour change to zen-cap)

| File | Action | Signature / schema | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/types.go` | modify | `Enabled *bool \`json:"enabled,omitempty" yaml:"enabled,omitempty"\`` + `func (s Step) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }`, doc comment naming `engine.go:183` as the executor | A3, B5 | `TestShippedScriptsMarshalUnchanged` green (nil ⇒ omitted) |
| `pkg/automation/catalog.go` | modify | append to `commonFields`: `{Name:"enabled", Type:"bool", Description:"false = the engine skips this step (the editor's checkbox). Default true."}` | D1 | `TestCatalogFieldsExistOnStep` green; `GET /automation/actions` carries it; **`TestCatalogGoldenJSON` re-baselined in the same commit** |
| `pkg/automation/engine.go` | modify | in `executeStepWithControl` (`:183`), before `InterpolateStep`: if `!step.IsEnabled()`, `ctx.logf("[Automation] Skipping step %s (enabled: false)", step.Action)` and `return nil` — deliberately identical to the `when` path (`:187-196`), including the fact that the caller then records a success (§5-D4) | D1 | `pkg/automation/enabled_test.go:TestDisabledStepIsNotExecuted` using the fake target from `repeat_test.go`; `TestDisabledStepStillResolvesGotoLabel` documents §10 F14 |
| `AUTOMATION_API.md` | modify | new `### Disabling a step (\`enabled\`)` under **§6 "Advanced Scripting Extensions" (`:873`), after `### Conditional Execution (\`when\` filter)` (`:911`)** — *not* under `### Common Fields` (`:51`), which documents *target* fields under §2 | D2 | the doc states the default and names the engine site once |

### Phase E — `cmd/autopad` model layer (pure Go, no Gio)

| File | Action | Concrete signature / schema | Depends | Done when |
|---|---|---|---|---|
| `cmd/autopad/go.mod`, `go.sum` | create | §4 | E1, A9 | `cd cmd/autopad && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go mod tidy && go build ./...`; then `GOFLAGS=-mod=mod GOPROXY=off go build ./...` also succeeds (the offline gate is on **build**, after `tidy` has written go.sum) |
| `cmd/autopad/project/config.go` | create | `type Config struct{Theme string; FontZoom float64; Splits SplitFractions; AutomationDir, LastScript string; PaletteCollapsed []string; SourcePaneOpen bool}` · `type SplitFractions struct{Palette, Inspector float64}`<br>`func LoadConfig(path string) (*Config, []string /*notes*/)` — `FontZoom` clamped to [0.7,2.0]; split fractions clamped [0.08,0.50], defaults 0.18/0.30; an unknown theme name is **said out loud** and replaced by the default<br>`func (c *Config) Save(path string) error` · `func DefaultConfigPath() string` (`$XDG_CONFIG_HOME/autopad/config.json`, else `$HOME/.config/autopad/config.json`) | E1 | `TestConfigZeroValueGuards`, `TestUnknownThemeWarns` |
| `cmd/autopad/project/workspace.go` | create | `type Workspace struct{ Dir string }`<br>`func OpenWorkspace(dir string) (*Workspace, error)`<br>`func (w *Workspace) Scripts() ([]autodsl.ScriptSummary, error)` → `autodsl.ListStoredScripts`<br>`func (w *Workspace) Images() ([]string, error)` — `*.png` under `Dir` (incl. `templates/`), bounded by `const maxImageListing = 512`, sorted<br>`func (w *Workspace) NewPath(name string) (string, error)` — `sanitizeFileName` semantics copied from `manager.go:149` into autodsl as `autodsl.SanitizeFileName` (single source), `_2` suffix on collision<br>`func DetectAutomationDir(cliFlag, cwd string) (string, error)` — precedence `--dir` → `automation_dir` from a `config.json` beside the binary or in cwd (the key at `config.json:58`), decoded with a **3-field anonymous struct** (importing `pkg/config` would drag cgo) → `<cwd>/automations` | E2, A5 | `TestDetectAutomationDirPrecedence` finds the repo's `config.json` value from the repo root |
| `cmd/autopad/project/document.go` | create | `type Document struct{ Path, Dir string; src *autodsl.Source; script autodsl.Script; diags []autodsl.Diagnostic; base [sha256.Size]byte; baseMod time.Time; dirty bool; ops *Stack }`<br>`var ErrConflict error`<br>`func OpenDocument(path string) (*Document, error)` (Dir = `filepath.Dir(path)`, the same base `LoadScript` hands the engine)<br>`func (d *Document) Save() error` — hash the file on disk; mismatch ⇒ `ErrConflict` (never a silent overwrite); else refuse if `d.diags.Errors()` is non-empty unless `force`; `Encode()` → `.<stem>.yaml.autopad-tmp` (dot-prefixed so no listing rule can pick it up) in the same dir → `f.Sync()` → `os.Rename`; `os.Remove` the tmp on any failure path; update `base`/`baseMod`<br>`func (d *Document) Reload() error` — re-open + `sel`-reanchor is the caller's job; **always `d.ops.Clear()`**<br>`func (d *Document) ExternalChange() (bool, error)`<br>`func (d *Document) Script()/Diags()/Dirty()/Rows()/Recheck()`<br>`func (d *Document) Apply(o Op) error` · `Undo()` · `Redo()` · `CanUndo()`<br>`type Row struct{ Ref autodsl.Ref; Depth int; Action, Label, Summary string; Enabled bool; Worst autodsl.Severity; HasChildren bool }` | C2, B5, E2, E3 | `TestSaveIsAtomicAndRefusesOnExternalEdit`, `TestSaveRefusesWithErrors`, `TestSavedFileIsLoadableByTheEngine` (`autodsl.LoadScript` on the result), `TestReloadClearsUndo`, `TestStaleTmpIsRemovedOnFailure` |
| `cmd/autopad/project/ops.go` | create | `type Op interface{ Apply(*Document) error; Undo(*Document) error; Describe() string; Target() autodsl.Ref }`<br>`func NewInsertOp(parent autodsl.Ref, at int, action string) Op` · `NewDeleteOp(r Ref) Op` (captures the removed subtree's YAML text to restore it verbatim) · `NewMoveOp(from, to Ref) Op` · `NewSetFieldOp(r Ref, wire string, oldVal, newVal *yaml.Node) Op` · `NewToggleEnabledOp(r Ref, on bool) Op`<br>`type Stack struct{ undo, redo []Op; limit int /*200*/ }` + `Push/Undo/Redo/Clear/Len` | E3 | `TestUndoRedoIsInverse` (sequence: insert, set, move, delete → undo×4 → bytes equal the start), `TestStackIsBounded` |
| `cmd/autopad/project/template.go` | create | `type TemplateInfo struct{ Rel, Abs string; W, H int; Outside, Missing bool; Err error }`<br>`func InspectTemplate(baseDir, imageRef string) TemplateInfo` — containment check **before** any read (`filepath.Rel` + `..` refusal); bounded read ≤ `const maxTemplateBytes = 2<<20`; `image.DecodeConfig` (png)<br>`func ScaleCard(t TemplateInfo, scaleRef, captureW int) autodsl.ScaleVerdict` | E3, B6 | `TestTemplateOutsideDirIsNotRead`, `TestTemplateOversizedIsRefused` |
| `cmd/autopad/project/isolation.go` + `isolation_test.go` | create | `func importedModules(root string) (map[string]bool, error)` (walks the module's own `.go` files with `go/parser`)<br>`func TestAutopadImportsOnlyAllowedModules(t *testing.T)` — allowed prefixes: `autodsl`, `gioui.org`, `github.com/gunir/gio-select`, `golang.org/x/image`, `gopkg.in/yaml.v3`, stdlib | E1 | a deliberately added `import "zen-cap/pkg/automation"` fails it (prove, revert) |

### Phase F — `cmd/autopad` Gio layer

| File | Action | Concrete signature / schema | Depends | Done when |
|---|---|---|---|---|
| `cmd/autopad/main.go` | create | flags `--dir --file --config --theme --selftest --version`.<br>`func main()` → parse flags; if `--selftest`, run `selftest()` and exit; else the shape `gioui.org v0.10.1` actually documents (`app/doc.go:20-56`, `app/window.go:43,722,883,890`, `app/app.go:146`):<br>`go func() { w := new(app.Window); w.Option(app.Title("autopad - <script>"), app.Size(unit.Dp(1280), unit.Dp(800))); for { e := w.Event(); switch e := e.(type) { case app.FrameEvent: … e.Frame(ops) case app.DestroyEvent: … } } }()`<br>`app.Main()`  // main goroutine; without it the process exits or deadlocks on X11<br>There is **no** `app.NewWindow`, no `app.WindowOptions`, no `Aspect` option, and no `w.Events()` channel method in v0.10.1; `app.Events(yield)` (`app/app.go:155`) is for app-level events only.<br>`func selftest() error` — build the model, lay out one frame on the synthetic `gtx` from `ui/gtx_test.go`, print `selftest ok` | E4, F2 | `env -u DISPLAY ./pad.sh run -- --selftest` prints `selftest ok`, exit 0; without the flag it opens exactly one window |
| `cmd/autopad/ui/theme.go` | create | D8's `Palette` + `rgb/mix/Faded/Dim/Tint/Selected/Hover` + `palettes` registry + `PaletteNames()/ResolveTheme()/DefaultTheme="light"` + `Space{XXS:2,XS:4,SM:8,MD:12,LG:16,XL:24}` + `zoomed(m unit.Metric, k float64) unit.Metric` + `syncTheme(p Palette)` + `func selectStyle(p Palette) selects.Style` (`Layout(gtx, Style)` takes `Style` **by value**, `select.go:386`) | F1 | `TestEveryPaletteReads` (contrast bars on the *measured* surfaces), `TestNoColourLiteralsOutsideTheme` (scan `ui/*.go` for `color.NRGBA{`/`rgb(0x`), `TestRegistryCompleteness` |
| `cmd/autopad/ui/gtx_test.go` | create | `func testGtx(t *testing.T) (layout.Context, *input.Router, func())` — the **complete** synthetic context, copying the pattern Gio uses in its own tests (`gioui.org@v0.10.1/widget/button_test.go:17-38`):<br>`var r input.Router` · `gtx := layout.Context{Ops: new(op.Ops), Source: r.Source(), Constraints: layout.Exact(image.Pt(1280, 800)), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}` — `Ops` and `Source` are the *embedded* field names of `*op.Ops` and `input.Source` (`layout/context.go:35-36`); a zero `Constraints` means 0×0, so "assert a non-zero size" is impossible without it, and a nil `Source` panics on the first pointer or key query.<br>The returned closure is `gtx.Reset(); paint(); r.Frame(gtx.Ops)` — a widget's input areas only exist after `Router.Frame`.<br>Theme: a `material.Theme` whose `Shaper` is `text.NewShaper(text.WithCollection(gofont.Collection()))` (`material.NewTheme()` installs an *unconfigured* `&text.Shaper{}`, which measures nothing) | F1 | a trivial `material.Label` lays out without panicking |
| `cmd/autopad/ui/app.go` | create | `type App struct{ th *material.Theme; pal Palette; popups selects.Layer; cfg *project.Config; ws *project.Workspace; doc *project.Document; sel autodsl.Ref; filter string; collapsed map[string]bool; paletteList, seqList, probList layout.List; editors *fieldEditors; status string; statusSev autodsl.Severity; source sourcePane; split Splitter }`<br>`func New(deps…) *App` · `func (a *App) Layout(gtx layout.Context) layout.Dimensions` — wraps everything in `a.popups` (menus must escape their pane) then Flex(column): toolbar, Flex(row): palette｜split｜sequence｜split｜inspector, problems dock; status as `layout.Stacked` overlay<br>`func (a *App) Update(gtx layout.Context) bool` (the `selects` update pass)<br>`func (a *App) handleKeys(gtx) bool` — Ctrl+S/Z/Y, Alt+↑/↓, Delete, Ctrl+N, `/` focus filter, Esc (close open menu first: `a.popups` / `Close()`), and a **file-change poll** (`ExternalChange` at most once per 2 s, not every frame)<br>`func (a *App) select(r autodsl.Ref)` · `func (a *App) do(o project.Op)` | F1..F3 | `TestLayoutEmptyDocument`, `TestLayoutOneStep`, `TestListsAreStoredOnApp` (assert the `List`s are `App` fields by laying out twice and checking the scroll `Position` survives) |
| `cmd/autopad/ui/split.go` | create | `type Splitter struct{ dragging bool }`<br>`func (s *Splitter) Layout(gtx layout.Context, frac *float64) layout.Dimensions` — 6 dp `layout.Area`; while pressed `*frac = clampFrac(*frac + float64(dx)/float64(width))`; persist to `cfg` on release<br>`func clampFrac(f float64) float64` | F2 | `TestClampFrac`, `TestSplitNeedsPress` |
| `cmd/autopad/ui/palette.go` | create | `type paletteGroup struct{ Name string; Actions []autodsl.ActionSpec }`<br>`func paletteGroups(all []autodsl.ActionSpec, filter string, collapsed map[string]bool) []paletteGroup` — case-insensitive substring over `Action` + `Summary`; groups in `autodsl.Categories()` order; collapsed groups render their header only<br>`func (a *App) palettePane(gtx) layout.Dimensions` · `func (a *App) insertFromPalette(name string)` | A9, E5, F2 | `TestPaletteFilterMatchesSummary` ("double" → `click`), `TestPaletteGroupsCoverCatalog` (∪ groups == `autodsl.Actions()`, and the category set == `Categories()` — no orphan, no empty group) |
| `cmd/autopad/ui/sequence.go` | create | `func (a *App) sequencePane(gtx) layout.Dimensions` (`a.seqList`, row = `#n`, `enabled` checkbox, action, `label`, one-line `Summary`, severity chip, `⚠` input chip)<br>`func (a *App) rowActions(gtx, r project.Row) layout.Dimensions` — ▲ ▼ ⎘ ✕ (confirm when `HasChildren`)<br>`func labelIndex(s autodsl.Script) map[string][]autodsl.Ref` (a slice: duplicates are legal YAML and a lint error)<br>`func (a *App) gotoTarget(s autodsl.Script, r autodsl.Ref) (autodsl.Ref, bool)` — walks the enclosing-list chain, matching `engine.go:101-118` | E5, F2, F3 | `TestGotoLinkResolvesLabel`, `TestLabelIndexDuplicatesFlagged`, `TestGotoIntoDisabledWarns` |
| `cmd/autopad/ui/inspector.go` | create | `type fieldEditors struct{ sel autodsl.Ref; order []string; by map[string]*fieldEditor }`<br>`type fieldEditor struct{ ed *material.EditorStyle; sel *selects.Select; err autodsl.Diagnostic }`<br>`func (a *App) inspectorPane(gtx) layout.Dimensions`<br>`func (a *App) syncEditors()` — rebuild **only** when `a.sel` changed<br>`func (a *App) commitField(wire string)` — `ParseFieldValue`, then `NewSetFieldOp`/`ClearField`<br>`func unknownKeysOf(d *project.Document, r autodsl.Ref) []string` — rendered as editable rows so an unknown key is *visible and fixable*, never silently dropped | B3, B7, E5, F4 | `TestEditorsRebuildOnlyOnSelectionChange` (pointer identity across two calls), `TestEmptyTextClearsField`, `TestUnknownFieldIsShownAndEditable` |
| `cmd/autopad/ui/fields.go` | create | `func kindFor(f autodsl.FieldSpec) autodsl.Kind` (table, from `autodsl.FieldKind`)<br>`func (a *App) fieldRow(gtx, spec autodsl.FieldSpec, ed *fieldEditor) layout.Dimensions` — label = `Name`, **subtitle = `Description`** (this is the doc-reading the user does today), placeholder = `Default`, band hint for `scale_ref` from `PlausibleScale*`, error line in `pal.Error`<br>`func itemsFor(f autodsl.FieldSpec) []selects.Item` · `func (a *App) enumField(gtx, f, cur string) layout.Dimensions` — `selects.New(items, idx).InLayer(&a.popups)`; `Update` in `App.Update`, `LayoutFunc(style)` in the draw pass | B7, F1 | `TestKindForEveryField` (walks `autodsl.Catalog()`: no documented field maps to a kind this renderer cannot paint), `TestFieldDescriptionPresentForAllCatalogFields` (an empty `Description` fails — that is what makes the form self-documenting) |
| `cmd/autopad/ui/scalecard.go` | create | `func (a *App) scaleCard(gtx, ref string, scaleRef, captureW int) layout.Dimensions` — `project.InspectTemplate` + `autodsl.CheckScale`; shows crop WxH, factor, rendered px, band chip (`OK/Warn/Error`); `captureW` comes from a small editable field (default: `scale_ref`, i.e. 1:1) labelled "capture width you expect to run at", because the engine's `captureW` is the *runtime* full-frame width (`actions.go:41`) which the editor cannot know<br>`func (a *App) imageRow(gtx, spec, ed) layout.Dimensions` | B6, E6, F4 | with `templates/save_december_crop.png` (112×20), `scale_ref: 682`, capture width `372`: the card reads `×0.545 → 61 px · ok` — AGENTS.md's own numbers |
| `cmd/autopad/ui/problems.go` | create | `func (a *App) problemsPane(gtx) layout.Dimensions`<br>`func sortDiagnostics(ds []autodsl.Diagnostic) []autodsl.Diagnostic` — Error → Warning → Info, then Line, then `Ref.String()` | E5, F2 | `TestSortDiagnosticsPutsErrorsFirst`, `TestDiagnosticClickSelectsRow` (d.Ref round-trips through `Rows()`) |
| `cmd/autopad/ui/source.go` | create | `type sourcePane struct{ ed widget.Editor; shownHash [sha256.Size]byte; selLine int }`<br>`func (s *sourcePane) Layout(gtx, p Palette, text string, line int) layout.Dimensions` — read-only mirror of `Encode()`; re-set text only when `shownHash != encoded hash`, so a keystroke in the inspector never rewrites the pane or steals the caret<br>`func (a *App) refreshSource()` | E3, F2 | `TestSourcePaneDoesNotRebuildOnKeystroke` |
| `cmd/autopad/ui/scriptmeta.go` | create | `func (a *App) metaPane(gtx) layout.Dimensions` — `name`, `window.title`, `window.class`, and the `target:` block rendered from `TargetConfig`'s yaml tags; `vfb_width/height` and `scale` validate through `autodsl.ValidateTargetBounds` and **do not commit** while their diagnostic is an error | B2, F4 | `TestTargetFieldEditorsRejectOutOfRange` (`99999` ⇒ `target_bounds`, nothing written) |

### Phase G — contracts, docs, dev loop

| File | Action | Content | Depends | Done when |
|---|---|---|---|---|
| `cmd/autopad/pad.sh` | create | verbs `build` (`env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go build -o out/autopad .`, plus the tags step 1 chose), `run` (build + foreground exec), `test` (`env -u DISPLAY go test ./...` in `pkg/autodsl` and `cmd/autopad`, then `go test -p 1 ./...` at the root per AGENTS.md, printing which display each set ran on), `vet`, `tidy`, `selftest`<br>`ldd out/autopad \| grep -c 'libav'` must be 0 | all | `./pad.sh test` green from a clean shell; `./pad.sh selftest` exits 0 with `DISPLAY` unset |
| `cmd/autopad/README.md` | create | the contract in `cmd/autobox/README.md`'s shape: what it is and the four things it is **not** (not a runner, not a matcher, not a capture tool, not a YAML formatter); 60-second start; the three-module topology and why `pkg/autodsl` exists; the exact test commands and display policy; "never `go build` into `./zen-cap`"; the scale-card formula with AGENTS.md's numbers and **both bands** (0.4–2.5 plausible / 0.25–4.0 survivable); the known `Encode` reflow limit (D3) | all | every command in it was executed |
| `build.sh` | modify | after the zen-cap build: `cd cmd/autopad && env -u … go build ./... && go vet ./...` — **no `go test` of `pkg/autodsl` inside `build.sh`** (it runs under `set -e`; a lint-fixture failure must not block the operator's binary — tests belong to `pad.sh`) | F1 | `./build.sh` still produces `zen-cap` and now also vets autopad |
| `AGENTS.md` | modify | an "Autopad (YAML script editor)" section: `pkg/autodsl` is the shared language kernel (nested module ⇒ **not** in the root `./...`; run `./pad.sh test`), `pkg/autodsl` edits rebuild the live service (intended — it is zen-cap code), `cmd/` edits do not; a new step field belongs in `pkg/autodsl/catalog.go` **and** must be read by the action it is documented on (the audit test enforces the pairing); the P1 watcher caveat | all | the commands listed are exactly `pad.sh`'s |
| `PROJECT_OVERVIEW.md`, `AUTOMATION_OVERVIEW.md` | modify | Component Roles rows for `pkg/autodsl/*` and `cmd/autopad/*`; a Read-Triggers row "Change the automation YAML contract → `pkg/autodsl`"; AUTOMATION_OVERVIEW §1 lists `pkg/autodsl` as "the script language: types, catalog, validation, lint, node-preserving editing" | A, F | no claim contradicts the layout |

## 9. Ordered build steps

| # | Step | Depends | Acceptance (run it, do not eyeball it) |
|---|---|---|---|
| 1 | Toolchain spike: `cmd/autopad/{go.mod,main.go}` opening a Gio window with `gioui.org v0.10.1` + `gio-select v0.2.1`; `pad.sh` skeleton | — | `go mod tidy` then `go build -o out/autopad .` succeed with the ffmpeg vars unset; a second build with `GOPROXY=off` succeeds; `pkg-config --exists` passes for `x11 xkbcommon xkbcommon-x11 x11-xcb xcursor xfixes egl wayland-client wayland-cursor wayland-egl` (or the step records `-tags nowayland` in `pad.sh`); `ldd out/autopad \| grep -c libav` == 0; keep `go.mod`/`go.sum`, replace the spike `main.go` in step 15 |
| 2 | Prerequisite P1 + P3 only (P2 needs the module, so it runs in step 6): `run.env` `RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"`, and add `region` to `if_found`'s field list in `catalog.go:293-306` | 1 | the watcher's own `find` predicate excludes `./automations/Auto_Save_Shopee.yaml`; `if_found`'s doc entry lists `region` (`TestCatalogDocumentsEveryFieldTheActionReads` goes green in step 5) |
| 3 | `pkg/autodsl` module + move `types.go` (`mv`, `package autodsl`) + `consts.go` (both scale bands) + root `go.mod` replace; alias shim; rewrite the 3 `matchThreshold` call sites; forward the 8 target-bound consts | — | `go build ./...`, `go vet ./...`, `go test ./pkg/automation/...` green; `grep -rn "plausibleScale\|maxScaleFactor\|matchThreshold" pkg/` shows only `autodsl` hits and `MatchThreshold` call sites |
| 4 | Move the catalog data into `autodsl/catalog.go`; `automation.Catalog()` delegates; capture `CatalogJSON()` into `pkg/autodsl/testdata/catalog.golden.json` as `TestCatalogGoldenJSON`'s baseline; add `catalog_drift_test.go` | 3 | all four `catalog_test.go` tests green; golden matches byte-for-byte; `TestDSLActionSetMatchesDispatcher` proven to fail on a temporary `leafActions` key |
| 5 | `catalog_reads_audit_test.go` (ast) + `interp.go` + fix any documented-field gaps it finds | 3,4 | the audit is green and, when a field is deliberately removed from the catalog, red |
| 6 | Move `target_validate.go` bounds → `autodsl/bounds.go`, `region` syntax → `autodsl/region.go`, `scripts.go` → `autodsl/scripts.go`, then P2 (`manager.go` bounded read via `autodsl.ReadFile` + log, don't `continue` silently), autobox re-pointing, root `go mod tidy` | 3,4 | `TestTargetBoundsMessages`, `TestRegionShorthandsMatchEngine`, `scripts_test.go`, `TestManagerReadIsBounded`, `cd cmd/autobox && go test ./...` all green; root `go mod tidy` run once with the diff reviewed (root `go.mod` currently carries an unused `golang.org/x/exp/shiny` indirect; if tidy wants to *add* anything absent from the module cache, stop and report instead of reaching the network) |
| 7 | `autodsl/ref.go` + `autodsl/source.go` + `testdata/commented_script.yaml` + `roundtrip_test.go` | 3,4,6 | `TestWalkIsDeterministicFlatten`, `TestMultiDocumentIsRefused`, `TestAliasStepIsReadOnly`, `TestSetFieldNeverReordersKeys`, `TestFlowAndBlockSequencesBothAcceptAnInsert`, `TestNoOpEncodeIsByteIdenticalOnCanonicalFixture`, `TestNoOpEditKeepsCommentsAndKeyOrder` (incl. the four real scripts) |
| 8 | `diag.go` + `validate.go` (legacy message parity) + `keys.go`; `automation.Validate*` delegates | 4,5,7 | `TestValidationMessagesAreLegacy`, `TestValidateSteps`, `TestValidateScriptRefusesTargetBounds` green; `automation-list` output byte-comparable to step 6's |
| 9 | `lint.go` + `scalecheck.go` + `step_fields.go` | 5,6,8 | one table test per code (each with its `{{}}` variant), `TestCheckScaleAgreesWithEngine`, `TestShippedScriptsHaveNoErrors`, `TestParseFieldValuePerKind` |
| 10 | `Category` on `ActionSpec` + `Categories()`; fill all 29; re-baseline `TestCatalogGoldenJSON` | 4,5 | `TestEveryActionIsCategorised`, `TestPaletteGroupsCoverCatalog` (pure, in autodsl) |
| 11 | `enabled` field: `Step.Enabled`, `IsEnabled()`, engine skip, `commonFields`, `AUTOMATION_API.md`; re-baseline the golden | 3,4,8 | `TestDisabledStepIsNotExecuted`, `TestShippedScriptsMarshalUnchanged`, `go test ./pkg/automation/...` |
| 12 | `project/config.go` + `project/workspace.go` + isolation test | 1,6 | `TestConfigZeroValueGuards`, `TestDetectAutomationDirPrecedence`, `TestAutopadImportsOnlyAllowedModules` |
| 13 | `project/document.go` (+ atomic save, external change, `Rows`, `Recheck`) | 7,9,12 | `TestSaveIsAtomicAndRefusesOnExternalEdit`, `TestSavedFileIsLoadableByTheEngine`, `TestStaleTmpIsRemovedOnFailure` |
| 14 | `project/ops.go` + `project/template.go` | 13 | `TestUndoRedoIsInverse`, `TestStackIsBounded`, `TestTemplateOutsideDirIsNotRead` |
| 15 | `ui/theme.go` + `ui/gtx_test.go` + `main.go` (`--selftest`, `app.Main()`) | 1,12 | `TestEveryPaletteReads`, `TestNoColourLiteralsOutsideTheme`, `env -u DISPLAY ./out/autopad --selftest` exits 0 |
| 16 | `ui/app.go` shell (3 panes, `split.go`, status overlay, key map, `selects.Layer` wrap) | 13,15 | `TestLayoutEmptyDocument`, `TestLayoutOneStep`, `TestListsAreStoredOnApp` |
| 17 | `ui/palette.go` (search, groups, click-to-insert) | 10,13,16 | `TestPaletteFilterMatchesSummary`, `TestPaletteGroupsCoverCatalog` against the *rendered* group list; manual: click `drag` → `steps[k+1]` |
| 18 | `ui/sequence.go` (checkbox, ▲▼⎘✕, Alt↑/↓, goto arrows) | 11,14,16,17 | `TestGotoLinkResolvesLabel`, `TestGotoIntoDisabledWarns`; the ops themselves tested in step 14 |
| 19 | `ui/inspector.go` + `ui/fields.go` + `ui/scalecard.go` | 9,10,14,16,17 | `TestKindForEveryField`, `TestFieldDescriptionPresentForAllCatalogFields`, `TestEditorsRebuildOnlyOnSelectionChange`, `TestEmptyTextClearsField`, `TestUnknownFieldIsShownAndEditable`; scale card shows `×0.545 → 61 px` for the shipped crop |
| 20 | `ui/problems.go` + `ui/source.go` + `ui/scriptmeta.go` | 13,15,19 | `TestSortDiagnosticsPutsErrorsFirst`, `TestDiagnosticClickSelectsRow`, `TestSourcePaneDoesNotRebuildOnKeystroke`, `TestTargetFieldEditorsRejectOutOfRange` |
| 21 | `pad.sh` full verbs, `cmd/autopad/README.md`, `build.sh`/`AGENTS.md`/`PROJECT_OVERVIEW.md`/`AUTOMATION_OVERVIEW.md` updates | all | `./pad.sh test` runs three sets and prints the display each used; every README command was executed once |

## 10. Failure modes and the specific guard

| # | Failure | Guard (file / function) | Evidence |
|---|---|---|---|
| F1 | A typo'd key silently dropped today (`manager.go:89`, `scripts.go:100,239`) | `pkg/autodsl/keys.go:strictKeys` → `unknown_key` (error) with line + suggestion; `ui/inspector.go:unknownKeysOf` shows it as an editable row | `TestTypoIsReportedWithSuggestion`, `TestUnknownFieldIsShownAndEditable` |
| F2 | A GUI save reflows the file (yaml.v3 does not reproduce its input: sequence indent, inline-comment padding, 4-space files) | `Source.Encode` sniffs indentation, never reorders keys, appends new keys; D3 states the limit; the *prose* is protected by `TestNoOpEditKeepsCommentsAndKeyOrder` | `TestSetFieldNeverReordersKeys` (one changed line), `TestNoOpEditKeepsCommentsAndKeyOrder` |
| F3 | A GUI save silently overwrites an agent's concurrent edit | `Document.base` + `ExternalChange()` + `Save()` re-hash → `ErrConflict` → Overwrite/Discard | `TestSaveIsAtomicAndRefusesOnExternalEdit` |
| F4 | Ctrl+S restarts the live service (the watcher *does* watch `*.yaml` today) | `run.env` P1 fix (`RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"`) | step 2's predicate check |
| F5 | A torn read by `automation-list` / the X11 picker while the GUI writes | `Document.Save` = dot-prefixed tmp in the same dir + `Sync` + `Rename` | `TestSaveIsAtomicAndRefusesOnExternalEdit` |
| F6 | A multi-document YAML silently truncated to its first document on save | `autodsl.Parse` uses `yaml.Decoder` in a loop and refuses `>1` documents | `TestMultiDocumentIsRefused` |
| F7 | Editing a step that is a YAML alias mutates every user of the anchor | `Source.StepNode` refuses `AliasNode` (`alias_step_readonly`); the row renders read-only | `TestAliasStepIsReadOnly` |
| F8 | A 4 GiB file in `automations/` (AGENTS.md's OOM precedent) — on **both** paths | `autodsl.ReadFile` (bounded, used by `ListStoredScripts` **and** `manager.loadScripts` per P2); `InspectTemplate` ≤ 2 MiB | `TestManagerReadIsBounded`, `TestTemplateOversizedIsRefused` |
| F9 | A GUI-written file the manager cannot parse silently disappears from the picker, and `NewManager` seeds a demo script into the dir (`manager.go:33-50`) | `Document.Save` refuses while error diagnostics exist; `manager.loadScripts` logs the failing file instead of `continue` | `TestSaveRefusesWithErrors`, `TestManagerLogsUnreadableFile` |
| F10 | Selection lands on the wrong row after an agent rewrite (identical sibling steps) | `Align`'s explicit tie-break: |index distance| then input order; and `Reload` clears the undo stack rather than reusing stale Refs | `TestAlign`, `TestReloadClearsUndo` |
| F11 | Undo applies to a step that no longer exists | `Op` holds a `Ref`; `Document.Reload` ⇒ `ops.Clear()`; the stack is bounded at 200 | `TestReloadClearsUndo`, `TestStackIsBounded` |
| F12 | `Flatten`/`Walk`/selection non-deterministic because `Functions` is a Go map | `autodsl.Walk` iterates `Functions` in sorted key order | `TestWalkIsDeterministicFlatten` |
| F13 | `goto` names a label that does not exist | `dangling_goto` (error) computed over **this list + every enclosing list to the root**, matching `engine.go:101-118` | `TestLintDanglingGoto`, whose fixture is `AUTOMATION_API.md:921-945`'s nested example (a nested `goto` to a top-level label is legal and must **not** fire) |
| F14 | `goto` into a **disabled** label silently resumes at the next step, and the trace records it as a success (as it already does for `when`) | `goto_into_disabled` warning in the lint; D4 documents the trace behaviour instead of pretending it was fixed | `TestGotoIntoDisabledWarns`, `TestDisabledStepStillResolvesGotoLabel` |
| F15 | The lint disagrees with the engine about scale (two bands: 0.4–2.5 vs 0.25–4.0) | `consts.PlausibleScaleMin/Max` + `MaxScaleFactor`; `CheckScale` quotes the plausible band and mentions the outer one in `Reason`; autobox's copies removed | `TestCheckScaleAgreesWithEngine` |
| F16 | The lint (or a widget) treats `{{var}}` as a literal, or promises interpolation where the engine has none | `autodsl.Interpolable()` (ast-checked against `eval.go:165-199`); `uninterpolable` error on `scale_ref: "{{w}}"`; `unresolved_template` info where it is legal | `TestInterpolableMatchesEval`, `TestParseFieldValueRejectsCurlyBracesOnScaleRef` |
| F17 | `missing_image`/`bad_duration`/`bad_region` false-fire on dynamic values | the `{{` rule in `lint.go` (never an error when the field is interpolable) | per-code `{{}}` variants |
| F18 | A region the engine will reject costs a whole poll timeout | `ParseRegionSyntax` + `bad_region`; scope is syntax + non-positive extent only; intersection/clamping is **not** lintable (needs the runtime capture, `finder.go:826`) and says so in `Hint`; shorthands resolve against the client area in a window-scoped run (`AUTOMATION_API.md:315`) — stated in the field description the inspector prints | `TestRegionShorthandsMatchEngine`, `TestBadRegionHintMentionsRuntimeScope` |
| F19 | A wrong `region`/path/name escapes the automation dir | `InspectTemplate` containment check before any read; `Lint`'s `missing_image` stats only inside `baseDir` | `TestTemplateOutsideDirIsNotRead` |
| F20 | `vfb_width: 99999` typed into the GUI | `ui/scriptmeta.go` validates with `autodsl.ValidateTargetBounds` and blocks the commit | `TestTargetFieldEditorsRejectOutOfRange` |
| F21 | A disabled step that only *looks* disabled (a comment convention) | `Step.IsEnabled()` honoured at `engine.go:183` | `TestDisabledStepIsNotExecuted` |
| F22 | Half-typed text committed; caret stolen by a re-check; source pane rewritten under the user | `fieldEditors` rebuilt only on `sel` change; commit on Enter/focus-out; `sourcePane.shownHash` | `TestEditorsRebuildOnlyOnSelectionChange`, `TestSourcePaneDoesNotRebuildOnKeystroke` |
| F23 | An enum menu clipped by its pane, or the page jumping when it opens | `selects.Layer` wraps the frame in `App.Layout`; `InLayer(&a.popups)` on every select | `TestAppWrapsPopups` (the popups Layer field is used in `Layout`) |
| F24 | Invisible text on a host without the Go font collection | `text.NewShaper(text.WithCollection(gofont.Collection()))` in `ui/theme.go` | `TestShaperIsInstalled` (assert `th.Shaper != nil` and that a laid-out label reports non-zero width in `testGtx`) |
| F25 | A colour literal outside `theme.go` (the dark-mode bug class) | grep-based `TestNoColourLiteralsOutsideTheme` with a brand-colour allow-list | step 15 |
| F26 | autopad built against cgo/FFmpeg and dying at exec | module topology + `TestAutopadImportsOnlyAllowedModules` + `pad.sh`'s `ldd \| grep -c libav` check | steps 1, 12 |
| F27 | A root `go test ./...` from `pad.sh` fighting over the real pointer (AGENTS.md) | `pad.sh test` runs the root set `-p 1` with `env -u DISPLAY` for the headless packages and names the display it used | step 21 output |
| F28 | `pkg/autodsl`'s own tests silently never run (nested module ∉ root `./...`) | `pad.sh test` runs all three sets explicitly | step 21 |
| F29 | An action in the engine but invisible to the palette | `TestDSLActionSetMatchesDispatcher` (both directions) + `TestPaletteGroupsCoverCatalog` | steps 4, 17 |
| F30 | A field the engine reads but the catalog omits → the GUI cannot set it, and the lint calls it `ignored_field` | `TestCatalogDocumentsEveryFieldTheActionReads` (ast audit), P3 | step 5 |
| F31 | A `*yaml.TypeError` treated as fatal blanks the editor | `Source.Decode` inspects `*yaml.TypeError`, keeps the partial `Script`, emits per-line diagnostics | `TestTypeErrorIsReportedNotSwallowed` |
| F32 | A stale `.tmp` left in `automations/` after a crash | `.<stem>.yaml.autopad-tmp` name + `os.Remove` on every failure path | `TestStaleTmpIsRemovedOnFailure` |
| F33 | `build.sh` blocked by a lint-fixture failure (a test inside `set -e`) | autodsl tests are in `pad.sh test`, not `build.sh` | step 21 |
| F34 | A new autopad test popping a window on the operator's `:0` | logic lives in `project`/`autodsl`; `ui` tests use `testGtx()`; `--selftest` opens no window; `pad.sh test` unsets `DISPLAY` | `TestLayoutEmptyDocument` |

## 11. Test policy

* `cd pkg/autodsl && env -u DISPLAY go test ./...` — pure, headless, from step 3 onward.
* `cd cmd/autopad && env -u DISPLAY go test ./...` — `project` is pure; `ui` tests use
  `ui/gtx_test.go:testGtx()`, which must supply `Constraints`, an `input.Source` and a configured
  `text.Shaper` (§8 F row) — a bare `layout.Context{}` measures 0×0 and panics on the first pointer query.
* Root: `go test -p 1 ./...` with `env -u DISPLAY` (AGENTS.md: parallel packages fight over the real
  cursor; live tests self-skip without a display).
* `cd cmd/autobox && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go test ./...` after step 6.
* No autopad test opens a window, injects input, or spawns a process. There is **no** `-run Live`
  autopad suite in v1. If one is added later, first prove Gio can get a GL context under
  `Xvfb :99 -screen 0 1280x800x24` — that is untested today and the test must self-skip if it fails.
* A UI test that exercises input must call `r.Frame(gtx.Ops)` before dispatching a synthetic
  pointer/key event (`ui/gtx_test.go`): Gio's hit areas are recorded during layout and only become
  queryable when the router frames the ops. Without it a "click did nothing" failure reads like a bug in
  the widget.
* The four committed `automations/*.yaml` are lint fixtures: zero **error** diagnostics, and their
  **warning** set is asserted exactly, so a new rule that fires on real work is a decision made in
  review, not a surprise discovered in the GUI.

## 12. Red-team critique summary

Source: `subagent({role:'review'})` over this plan plus `AGENTS.md`, `PROJECT_OVERVIEW.md`,
`pkg/automation/{types,catalog,scripts,target_validate,manager,engine,finder,actions,eval}.go`,
`run.sh`, `go.mod`, `cmd/autobox/go.mod`. The child hit its turn limit while reporting; the findings
below are what came back. Fact-checking of each cited line was repeated by this agent where marked ✓.

| # | Finding | Disposition |
|---|---|---|
| 1 | `matchThreshold` is unexported; 3 call sites break; the plan claimed "call sites unchanged" ✓ (`engine.go:278`, `actions.go:927`, `:1441`) | **Folded in** — Phase A row "engine.go, actions.go (3 call sites)" + `grep` acceptance |
| 2 | Deleting `ActionSpec`/`FieldSpec` breaks `api_automation_test.go:58`, `api_target_request_test.go:384,388`, `catalog_test.go:200-201` | **Folded in** — alias rows in `pkg/automation/catalog.go` |
| 3 | Deleting the target-bound constants breaks `api_automation.go:399-406` ✓ (it aliases all 8) | **Folded in** — forwarding consts required |
| 4 | `scripts_test.go:299,303` uses the unexported `maxScriptFileBytes` | **Folded in** — forwarding const row |
| 5 | Moved files need `package autodsl`; the "unchanged" wording hid it; `target_validate.go:15`'s comment becomes false | **Folded in** — "mv, then `package autodsl`", comment fix in the row |
| 6 | Two scale bands exist; the plan quoted the wrong one ✓ (`actions.go:1291-1292` = 0.4–2.5; `finder.go:189` = 4.0) and invented `maxScaleFactorUsedByCheckScale` | **Folded in** — `PlausibleScale*` **and** `MaxScaleFactor` in consts; the invented symbol removed; F15 |
| 7 | `dangling_goto` as written contradicts the engine's local-first-then-propagate search (`engine.go:101-118`) and `AUTOMATION_API.md:921-945` | **Folded in** — lint walks the enclosing-list chain; the test fixture is the doc example (F13) |
| 8 | `{{}}` is not interpolable on `scale_ref`/`count`/`offset_*`/`tolerance`/`chunk_runes` ✓ (`eval.go:165-199`) | **Folded in** — `autodsl.Interpolable()` + `uninterpolable` (D6, F16) |
| 9 | Lint false-positives on dynamic values; unknown `{{x}}` survives interpolation (`eval.go:19-21`) ✓ | **Folded in** — the `{{` rule in `lint.go` (F17) |
| 10 | `unknown_key` rule as written was vacuous; and `if_found` reads `region` without documenting it ✓ (`engine.go:371`) | **Folded in** — split `unknown_key` (error) vs `ignored_field` (warning) + P3 + the ast audit (F1, F30) |
| 11 | `Legacy()` covered 2 of 4 message shapes; emission order unspecified ✓ (`catalog.go:626` else-wrap) | **Folded in** — all four shapes + "emission order is the contract" |
| 12 | `diags[0].Index()` undefined; `RunError.StepIndex` is the innermost-list index | **Folded in** — `Diagnostic.ListIndex` and its meaning |
| 13 | Root `go.mod` is not tidy (`go.mod:16` unused `x/exp/shiny` indirect, version absent from the cache); the plan never ran tidy | **Folded in** — step 6 runs tidy with a reviewed diff and an explicit "stop, do not reach the network" rule |
| 14 | "no go.sum, no network" imprecise: `cmd/autopad/go.sum` must be created; `GOPROXY=off` applies to build, not the first tidy | **Folded in** — §4 go.sum paragraph + step 1/12 acceptance wording |
| 15 | Nested modules are invisible to root `./...` (✓ verified) but `pad.sh test` invoking the root suite contradicts AGENTS.md's parallel-pointer caveat | **Folded in** — `-p 1` + `env -u DISPLAY` (F27) |
| 16 | `cmd/autobox` keeps a third copy of the scale constants citing the very lines being moved (`checks/checks.go:55-58`, `board/pin.go:17-18`, `api/defects_test.go:222`) | **Folded in** — Phase A autobox row: autobox replaces `autodsl`, references the shared constants, and the asserted message text is updated in the same step |
| 17 | `TestNoOpEditIsByteIdentical` over the shipped scripts cannot pass (measured: 0 of 4 byte-identical; inline-comment padding, sequence indentation, the 4-space `Example_Reward_Clicker.yaml`) | **Folded in** — D3 rewritten around the achievable invariant; two separate tests (canonical fixture = bytes; real scripts = comments/key order/semantics); F2 |
| 18 | A multi-document file is silently truncated (`yaml.Unmarshal` into a Node returns nil error, keeps doc 1) | **Folded in** — `Parse` uses a Decoder loop, `multi_document` fatal (F6) |
| 19 | Anchors/aliases unhandled by `StepNode`/`SetField` | **Folded in** — `alias_step_readonly` + fixture (F7) |
| 20 | Ref/Align instability: map-order `Functions`, ambiguous twins, no reload→undo edge, unclear `Hop` semantics | **Folded in** — sorted `Walk`, explicit tie-break, `Reload ⇒ ops.Clear()`, documented `Hop` meaning (F10-F12) |
| 21 | `*yaml.TypeError` is partial, not fatal; duplicate-key severity must match `automation-list` | **Folded in** — `Source.Decode` TypeError branch; `duplicate_key` is an error (F31) |
| 22 | Flow vs block sequence style | **Folded in** — `InsertStep`/`DeleteStep` style handling + tests |
| 23 | **[BLOCKER] Ctrl+S restarts the live service**: `run.env:33` exclude is applied as `-name "yaml"` and matches nothing while `run.sh:595` watches `yaml` ✓ (`run.sh:687`, `run.sh:595` read directly) | **Folded in** as prerequisite P1 + F4 |
| 24 | "bounds every read" false: `manager.go:83` uses `os.ReadFile`, re-run on every `GetAll()`; a GUI-saved unparseable file vanishes and the manager may seed a demo script ✓ | **Folded in** as prerequisite P2 + F8/F9 |
| 25 | Tmp file naming/cleanup unspecified | **Folded in** — `.<stem>.yaml.autopad-tmp`, removed on failure (F32) |
| 26 | Extracting the catalog isn't required for sharing; two `Catalog()` builders; alternative: consume `GET /automation/actions` over HTTP | **Partially folded, alternative rejected.** The double-builder criticism is correct: `autodsl.Catalog()` is now the single builder and `automation.Catalog()` only *filters/annotates* it. Over-HTTP is rejected: it needs a running service (AGENTS.md hard-refuses `:4444` for tooling), and it cannot produce line numbers or unknown-key diagnostics, which require the `yaml.Node` tree the GUI already owns. |
| 27 | `enabled` + `Category` both invalidate step 4's golden; `label` on a disabled step is still a live `goto` target; the trace can't tell skipped from run | **Folded in** — re-baseline the golden in steps 10 and 11; `goto_into_disabled`; D4 and F14 state the trace limitation instead of silently inheriting it. Not folded: changing the trace's skipped/success distinction, which pre-exists for `when` and is out of scope |
| 28 | `autodsl` scope creep; `pkg/autodsl` edits restart the live service; `build.sh` must not run lint tests under `set -e` | **Partially folded.** Watcher consequence acknowledged in §3 (it is intended — the DSL is zen-cap code) instead of contradicting itself in §2; `build.sh` vets but does not test autodsl (F33). **Rejected** — splitting `source.go`/`lint.go` out of the module: line numbers come from the node tree, so `ListStoredScripts`' `Error` string can only gain them if the tree lives with the linter; two modules would mean the CLI and the GUI disagreeing about the script's health, which is the drift AGENTS.md keeps re-litigating |
| 29 | **[BLOCKER] `app.NewWindow`/`WindowOptions`/`Aspect` do not exist in v0.10.1; `app.Main()` omitted** ✓ (`app/app.go:146`, `app/window.go:43,722,883,890`) | **Folded in** — Phase F `main.go` row rewritten with the real API and the goroutine/`app.Main()` requirement |
| 30 | `selects.Model[string]` doesn't exist; the popup needs a `selects.Layer` wrapper ✓ (`select.go:44,115,128,380,386`, `doc.go`) | **Folded in** — `selects.New(items, idx).InLayer(&a.popups)`, `Update`/`LayoutFunc` passes, `popups` on `App` (F23) |
| 31 | Synthetic `layout.Context` is insufficient (zero `Constraints` ⇒ 0×0; nil `input.Source` ⇒ panic; `material.NewTheme()`'s shaper is unconfigured) | **Folded in** — `ui/gtx_test.go` row spells the required fields |
| 32 | pkg-config citations off by file (`os_x11.go:13` needs `x11 xkbcommon xkbcommon-x11 x11-xcb xcursor xfixes`) | **Folded in** — §4 lists the real per-file requirements; step 1 checks all ten |
| 33 | "Anchor the new key on the line after the last known key" is impossible in `yaml.Node`; "catalog order" conflicts with the shipped key order | **Folded in** — append-only, never reorder (`TestSetFieldNeverReordersKeys`) |
| 34 | `Decode()` unspecified (whole doc vs index) | **Folded in** — always re-decode `doc.Content[0]`; the index is Ref→node only |
| 35 | `baseDir` undefined for the lint; `24` px floor unsourced | **Folded in** — `baseDir = filepath.Dir(scriptPath)` (the `scripts.go:250` rule); floor renamed `MinTemplateWidth`, Info-level, labelled a heuristic |
| 36 | "29 actions" unsourced | **Folded in** — measured: 21 leaf + 8 control flow = 29, and `catalogDocs` already documents all 29; the category test asserts the set equality |
| 37 | `zcodegraph -a files` acceptance criterion is not runnable in this repo; two tests had no described mechanism | **Folded in** — dropped; `TestShaperIsInstalled`/`TestListsAreStoredOnApp` now state their mechanism |
| 38 | Wrong doc heading: `### Common Fields` (`:51`) is under §2 *Target Backends* | **Folded in** — Phase D names §6 `:873`/after `:911` |
| 39 | `ScriptSummary.Path` vs `File` rename would break `automation-list`'s `file` key | **Folded in** — `File` kept |
| 40 | `bad_region` scope undefined for a geometry-free parser | **Folded in** — F18 states what is and is not lintable, and puts it in the `Hint` |
| 41 | Citation fixes (`manager.go:89`, `scripts.go:100/239`, `api_run.go:1037`, `catalog.go:37`, `target_validate.go:22-46`) | **Folded in** — corrected throughout |
| — | Reviewer could not locate the `gio-design` skill | **Folded in** — §5-D8 gives the absolute skill path and the section numbers; `gio-select`'s own skill named too |

## 13. Open questions

1. **Default theme name.** `ui/theme.go:DefaultTheme = "light"` matches the Actiona screenshot the
   operator is working from; a dark default may suit the actual desk better. Nothing in the repo answers
   this, and the change is one constant plus the contrast test. Everything structural (palette type,
   registry, config switch, `syncTheme`) is decided.
2. **Should `enabled` be settable over the HTTP API?** Phase D makes both transports decode the same
   `Step`, so the engine will honour `enabled:false` in an HTTP request the moment it lands, and the
   field appears in `GET /automation/actions` because it joins `commonFields`. The plan recommends
   accepting it (zero extra code, one doc line); it is listed because it widens a published contract
   that the operator did not ask to widen, and deleting one `FieldSpec` plus one doc line is the
   rollback if they disagree.
