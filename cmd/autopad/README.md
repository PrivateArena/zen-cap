# autopad — the automation YAML editor (operator contract)

`autopad` is an Actiona-style desktop editor for `automations/*.yaml`. Its action palette, its
per-step property form and its warnings are **generated from `pkg/autodsl`** — the same table that
answers `GET /automation/actions` (`api_automation.go:185` → `automation.CatalogJSON()` →
`pkg/autodsl/catalog.go:613` `Catalog()`), so the field list in the form, the validator behind it and
the HTTP contract cannot disagree with the editor. The point of the program is that the operator stops
reading `AUTOMATION_API.md` side-by-side while typing: each field's row carries the catalog's own
description as its subtitle (`ui/inspector.go:662` `fieldRow`), and a key the engine will silently drop
is shown as an `unknown key` row instead of vanishing.

It writes YAML and nothing else.

## 1. What it is not

| It is NOT | Why not | Where that responsibility lives |
|---|---|---|
| A runner | Running injects real input. A v1 "Run" button would be a lie anyway: a live `automation-run` does **not** re-read the YAML (AGENTS.md "Dev loop") | `automation_run.go`, `pkg/automation/repeat.go`; plan §5-D5 |
| A matcher | A second copy of the matcher inside the editor agrees with itself when both are wrong | `pkg/automation/finder.go`; the check the editor *can* do is `pkg/autodsl/scalecheck.go` `CheckScale`, proven against the engine |
| A capture tool | It never grabs a screen, never cuts a template, never looks at a live frame. The scale card's "capture width" is a number **you** type | `cmd/autobox` + `.scratch/xvfb-lab` (plan §1: autopad is how a script is *written*, autobox is how it is *proven*) |
| A YAML formatter | It edits the node tree and re-encodes; it has no opinion about your layout, and `Encode` reflows what yaml.v3 cannot reproduce (§4's reflow notice) | `pkg/autodsl/source.go`; plan §5-D3 |

## 2. 60-second start

Every line below except `./pad.sh run` was executed in this directory (`cmd/autopad`) while writing this
file; `run` is marked operator-only and was not executed by an agent.

```bash
cd /media/jang/home/Deve/zen-cap/cmd/autopad
./pad.sh build      # → "ldd out/autopad | grep -c libav = 0 (expected 0)"
./pad.sh run        # OPERATOR ONLY: opens one window on $DISPLAY. Agents: use selftest.
./pad.sh selftest   # agent-safe: builds, then lays out ONE frame headless → "selftest ok", rc=0
./pad.sh test       # the three module sets (§3); ends "all three sets green (root set ran -p 1, …)"
./pad.sh vet        # go vet ./... in the same cleared environment → "vet ok"
```

`./pad.sh run` is the human verb. It execs `out/autopad` in the foreground on the display in
`$DISPLAY`; nothing else about it is special, and it never runs headless (see §6).
`./pad.sh tidy` exists but was not run while writing this file: it rewrites `go.mod`/`go.sum`, and what
it would change today is recorded in the comment above `tidy()` in `pad.sh`.

The editor finds the scripts the same way the CLI does: `--dir` wins, else the `automation_dir` key of
a `config.json` (beside the binary, in the cwd, then every ancestor of the cwd — so launching it from
`cmd/autopad` finds the repo root's `config.json` and therefore `/media/jang/home/Deve/zen-cap/automations`),
else `<cwd>/automations` (`project/config.go` `DetectAutomationDir`, pinned by
`TestDetectAutomationDirPrecedence`).

**Settings are portable: `config.json` beside the binary.** The search order is the one zen-def and
zen-ufw use — beside the executable, then the working directory, then
`$XDG_CONFIG_HOME/autopad/config.json` (`project/configpath.go` `ResolveConfig`; `--config` overrides
the whole search). Whatever file was read is the one a change is written back to, so moving the folder
moves the settings; with no file anywhere, the first location that can be *written* is the target, which
is the binary's own folder on a normal install (`TestResolveConfigWithNoFileTargetsTheBinaryFolder`).
A `go run` binary lives in a temp folder, so its settings come from the working directory instead
(`BinaryDir`, `TestBinaryDirEscapesTheTempFolder`).

The guard that makes this safe in *this* repository: zen-cap has its own `config.json` at the repo root
(the service's hotkeys, recorder, transform_rules) and that root is a plausible cwd. A candidate is read
or written only when it names at least one key autopad writes; zen-cap's file is named in a startup note,
skipped, and refused by `Save` (`TestResolveConfigSkipsAFileThatIsNotAutopads`,
`TestTheRepoRootConfigIsRecognisedAsForeign`). A `config.json` that does not parse is treated the same
way: autopad starts on defaults and will not overwrite it.

**`portable.dat` pins the folder.** An existing `config.json` outranks an absent one, so a machine that
already has `~/.config/autopad/config.json` keeps using it. Drop an empty `portable.dat` beside the
binary and the user directory is then neither read nor written — the settings live beside the executable
and nothing else, which is what "copy the folder, keep the settings" means
(`TestPortableLockKeepsTheSettingsBesideTheBinary`). The startup line on stderr always names the file in
use: `autopad: settings /path/to/out/config.json (beside the binary)`.

**The env rule.** The two pure modules (`pkg/autodsl`, `cmd/autopad`) build and test with the FFmpeg
variables *cleared*; the root set needs AGENTS.md's four exports:

```bash
env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go build ./...                     # rc=0
env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH GOPROXY=off GOFLAGS=-mod=mod go build ./...   # the offline gate, rc=0
ldd out/autopad | grep -c libav     # 0   (grep exits 1: nothing matched, which is the pass)
```

Clearing them is not cosmetic: the parent tree exports `CGO_CFLAGS`/`CGO_LDFLAGS`/`PKG_CONFIG_PATH` at
the bundled `ffmpeg8`, and a GUI binary that inherits them is plan F26 — a binary that dies at exec with
`libavdevice.so.62: cannot open shared object file` on any box without the bundle.

## 3. Three modules, and why the middle one is nested

```
zen-cap (root module, cgo + FFmpeg)
  └── imports autodsl ──────────────┐
cmd/autobox (module autobox) ───────┤
  └── imports autodsl ──────────────┼──► pkg/autodsl  (module autodsl: pure Go + yaml.v3)
cmd/autopad (module autopad, Gio) ──┘         types · catalog · validate · lint · yaml.Node editing
```

`pkg/autodsl` is a nested module so that the GUI's build list is Gio's, not zen-cap's (plan §5-D1:
one shared module inside the root would put zen-cap's `golang.org/x/exp/shiny` pin into Gio's graph, and
one stray `import "zen-cap/pkg/capture"` would turn a GUI build into an FFmpeg build).

The consequence, said plainly because it bites: **the root `go test ./...` does not cover
`pkg/autodsl`** — a nested directory is invisible to `./...`. `./pad.sh test` is the command that runs
all three sets and prints which display each one used:

```
inherited DISPLAY=:0.0 — all three sets below run with DISPLAY unset
== 1/3 pkg/autodsl — display: headless (env -u DISPLAY, ffmpeg env unset)
== 2/3 cmd/autopad — display: headless (env -u DISPLAY, ffmpeg env unset)
== 3/3 zen-cap root — display: headless, serialised (env -u DISPLAY, go test -p 1, ffmpeg env exported)
```

The other direction matters too: `pkg/autodsl` **is** zen-cap's source. An edit there is an edit to the
live service's code, and `run.sh`'s watcher rebuilds and restarts `zen-cap service` about six seconds
later. That is intended (plan §3), and it is why `automations/` — but *not* `pkg/autodsl` — is excluded
from the watcher (AGENTS.md "Dev loop", plan P1).

## 4. The editing contract, from the keyboard

* **Save refuses on errors.** `Ctrl+S` writes nothing while any **error** diagnostic exists; the status
  line quotes the count, the first code and its path (`project/document.go:157` `save`). Measured on a
  script with a typo'd key:
  `project: refusing to save typo.yaml: 1 error diagnostic(s), first is "unknown_key" at steps[0].similarty — fix them (or Ctrl+Shift+S to save anyway)`.
  **`Ctrl+Shift+S` is the escape hatch** (measured, so the message is the truth): on a document with
  errors it opens a card that counts them, and only its answer reaches `Document.SaveForce`. It exists
  because a plan §5 Error is supposed to be something the engine truly refuses — a false positive must
  not brick the editor. `Ctrl+S` itself never takes that path.
* **The conflict card.** On save, the file on disk is re-hashed; a mismatch means an agent (or git, or
  you, in another window) rewrote it, and nothing was written. The card offers **Reload** (re-read,
  re-anchor the selection, **undo stack cleared**) and **Overwrite** (write anyway — the error gate
  stays on: winning a conflict is not permission to save a broken file) and Cancel
  (`ui/app.go:978` `conflictDialog`, plan F3).
* **The first-save reflow notice.** `yaml.v3` does not reproduce its input byte-for-byte. Before the
  first save of a document, autopad lists what will move, from `Source.ReflowNotes()`
  (`pkg/autodsl/source.go:2448`): inline-comment **padding** collapses to one space, blank lines are
  dropped, CRLF becomes LF, a leading `---` goes, a sequence written at its key's indent is re-indented,
  trailing whitespace goes. **Comments (their text), key order and semantics survive** — the invariant is
  "no semantic change, diff limited to what you touched", not byte identity (plan §5-D3, §10 F2). Once
  you have accepted it for that document, you are not asked again. A clean `Ctrl+S` writes nothing at
  all — no new bytes, no new mtime. Measured on the shipped scripts:
  `Auto_Save_Shopee.yaml` and `Auto_Slide_Daily_Shopee.yaml` each report exactly one note (the padding
  one), `Image_Clicker_Example.yaml` adds "1 blank line(s) will be dropped", and
  `Example_Reward_Clicker.yaml` — the 4-space file — reports nothing, because `Encode` keeps the width.
* **Variables are `${name}`, not `{{name}}`.** `pkg/automation/eval.go:9` `varRegex` is the authority and
  the catalog says so in `var.summary` (it once said `{{name}}`; plan §0.1). Interpolation happens on a
  fixed field set — `autodsl.Interpolable()` — so `x: "${cx}"` is fine and `scale_ref: "${w}"` is an
  **error** the form refuses to commit, not a value that silently becomes 0 — `ParseFieldValue`
  (`pkg/autodsl/step_fields.go:381`) returns `uninterpolable` and no node (plan F16).
* **Step comments.** Any step may carry `comment:` — an authoring note the engine ignores and the editor
  owns. The sequence row shows its first line (markdown flattened) where the catalog sentence would sit,
  and hovering that text opens a card that renders the note: hard line breaks, `#` headings, `-`/`1.`
  lists, `>` quotes, `**bold**`, `code`, links (`ui/markdown.go`, `ui/chrome.go` `mdTip`). In the
  inspector the `comment:` box is the form's only multi-line editor: Enter inserts a newline there
  (every other text row still commits on Enter), and a value with line breaks is written back as a
  YAML literal block (`pkg/autodsl/step_fields.go` `textNode`). Unlike a `#` head comment, the note
  travels WITH its step through reorder and delete — that is the whole reason the field exists.
* **"moves the pointer".** Every palette row whose action has `injects_input: true` carries that chip
  (`ui/palette.go:398`). It means: when this step runs, XTEST moves your cursor or types. It says nothing
  about whether the step will run — that is `enabled` and `when`.
* **Read-only rows.** A step that is a YAML **alias** (`- *common`) shows the kernel's reason instead of
  a checkbox and the ▲▼⎘✕ buttons — editing it would edit every user of the anchor. A key arriving
  through a `<<` **merge** shows a `from << merge` chip and no widget
  (`pkg/autodsl/source.go:979` `ReadOnlyReason`, plan K3/F7).
* **The scale card.** For an image-bearing step the inspector draws the crop's real size (read from the
  PNG header, containment-checked before any read), `scale_ref`, an editable *capture width you expect to
  run at* (never written to the file), and the verdict: for `templates/save_december_crop.png`
  (**112×20**) with `scale_ref: 682` and capture width **372** the card reads
  **`×0.545 → 61 px · ok`** — AGENTS.md's own numbers, pinned by `TestScaleCardDocumentedNumbers`.
  **Two bands exist and they are different facts:**
  * `0.4–2.5` (`autodsl.PlausibleScaleMin/Max`, `pkg/autodsl/consts.go:33`) — the **step** band. Outside
    it `(*ExecContext).templateScale` returns a permanent error and the step **fails on every frame**:
    `scale_ref: 1200` at capture 372 reads **`×0.310 → 35 px · out`**;
  * `0.25–4.0` (`autodsl.MaxScaleFactor = 4.0`, `consts.go:41`, applied by `finder.checkScale`) — the
    **resample** band. A factor in `0.25–0.4` or `2.5–4.0` is a step the engine refuses even though the
    matcher would have resized it happily. `scale_ref: 2000` (**`×0.186 → 21 px · out`**) violates both,
    and the card's `Reason` says so in one sentence — "…outside the step band 0.40..2.50:
    (*ExecContext).templateScale fails the step with a permanent error; the outer resample band 0.25..4.00
    is violated as well, so finder.checkScale would refuse the resample too". Clear `scale_ref` and the
    band is `unknown`, which is the engine's 1:1 branch, not a verdict.

Keys: `Ctrl+S` save · `Ctrl+Shift+S` save anyway, behind a card that counts the errors · `Ctrl+Alt+S`
source pane (persisted) · `Ctrl+Z` undo (the field's own undo while a text box has the caret) ·
`Ctrl+Y` redo · `Ctrl+N` new script (it reuses a template nobody has touched) · `Alt+↑/↓` move the
selected step, and the selection follows the row it moved · `Delete` delete it · `/` focus the palette
filter · `Esc` close a menu / a dialog / clear the status · `Ctrl+=` / `Ctrl+-` / `Ctrl+0` the size of
the whole interface (`ui/app.go` `keyFilters`, `ui/zoom.go`).

**The text size is the interface size.** `Ctrl+=` (also `Ctrl++`) grows, `Ctrl+-` shrinks, `Ctrl+0` goes
back to the desktop's own size; the toolbar's `ZOOM` readout shows the number and clicking it does what
`Ctrl+0` does. Both spellings of each pair are registered because a printable key arrives as the
character it produces, and the chords work while the caret is in a field and while a dialog is up — they
are chords no text field wants. Each press steps 10% inside 70%–200% (`project.FontZoomStep`, the same
band `font_zoom` is clamped to on load), scales the frame's metric (`ui/theme.go` `zoomed`, applied by
`Layout`) so every dp inset, row height and column grows with the glyphs, and is written to the settings
file at once — a press at either end moves nothing and writes nothing, so holding the key down cannot
rewrite the file every repeat (`TestZoomPressAtTheEdgeWritesNothing`).

Two guards stand in front of lost work, both as Stacked cards: **switching scripts** (the toolbar
select or `Ctrl+N`) while the document is dirty asks *Save and switch / Discard / Cancel*, and Cancel
puts the toolbar back to the script that is really open; and **an edit you typed but never pressed Enter
on** is committed to the row you typed it in when you click away — or, if the kernel refuses the value,
said out loud as "discarded the edit in `<field>`: <why>" instead of vanishing.

## 5. Gotchas

Each one is a way a green editor means something other than what you think.

* **Never build into `./zen-cap`.** That file belongs to `run.sh`'s watcher; a hand-run
  `go build -o zen-cap` races it and, without AGENTS.md's rpath flags, produces a binary that dies at
  exec. Everything autopad produces lands in `cmd/autopad/out/`. The sanctioned rebuild is `./build.sh`,
  which now also builds and vets this module.
* **`Ctrl+S` cannot restart the live service.** `automations/` is in `RUN_WATCH_EXCLUDE_DIR`
  (`run.env:36`, plan P1). The old `RUN_WATCH_EXCLUDE_FILE="yaml"` matched nothing and the value is still
  split unquoted, so the directory entry is the one that actually holds — read the comment in `run.env`
  before "fixing" it.
* **Saving does not disturb a running bot.** A live `automation-run` loaded its YAML once
  (`automation.LoadScript` before the loop; `RunRepeated` re-runs that struct), so your save takes effect
  on the **next** `au_save` session, not the current round. Conversely, an edit to `pkg/autodsl` *does*
  restart the service — see §3.
* **An error is always something the engine refuses.** The lint's severity discipline
  (`pkg/autodsl/lint.go:24`): an **Error** means "this script fails, or does not what the text says" —
  an unknown key (the decoder drops it), a `scale_ref` outside the step band, a `goto` to a label that
  does not exist, `${}` on a field the engine never interpolates. **Warnings and Infos are judgement**:
  `ignored_field` (real field, this action does not read it), `goto_into_disabled`, `disabled_step`,
  `unresolved_template`, `scale_too_small`. That asymmetry is why the save gate may trust the errors —
  and if a rule ever fires on a working script, it is a bug in the rule, not a warning you should heed.
* **`enabled: false` skips the step; it does not remove it.** The engine logs
  `Skipping step <action> (enabled: false)` and returns (`pkg/automation/engine.go:190`) — and the run
  trace records that skipped step **as a success**, exactly as the existing `when` skip does (plan F14).
  A disabled step keeps its `label`, so a `goto name:` still resolves and resumes at the step *after* the
  disabled one; the lint warns about that (`goto_into_disabled`) instead of pretending it was fixed.
  Re-ticking writes **`enabled: true`**, it does not remove the key (`project/ops.go:367`): a tick and an
  untick is still a diff. Only `Ctrl+Z` removes the key again (`toggleOp.Undo` → `ClearField`), and the
  engine's own default is "absent" (`Step.IsEnabled()`).
* **Line numbers describe what Save would write.** After any edit the diagnostics are re-derived from
  `Source.Encode()`'s bytes (`pkg/autodsl/source.go:2166`), not from the file on disk. So before the
  first save of a file that will reflow, the source pane and the Problems dock show the line numbers the
  saved file will have, not the ones `cat -n` gives you today.
* **The scale card's capture width is an assumption.** It is a UI field, not a YAML key, and it is the
  only number in the card you invent. The engine's real `captureW` is the frame it grabs at run time
  (`pkg/automation/actions.go:1300` `templateScale`); the card answers "if you run at 372, does this crop
  survive", which is the question AGENTS.md's template section tells you to ask.
* **The undo stack dies on reload.** A reload (or a conflict "Reload") clears it on purpose: an `Op`
  holds `Ref`s, and after an external rewrite those `Ref`s address different steps (plan F11). Undo after
  an agent rewrite is worse than no undo.

## 6. For agents

* **`./pad.sh selftest` is the only headless-safe run of the binary**, and it is the one to use:
  `env -u DISPLAY ./out/autopad --selftest` prints `selftest ok` and exits 0; it never opens a window
  (plan F34). `--selftest` on the binary is the same thing without the script.
* **The test inventory is `cmd/autopad/ui/*_test.go` — 56 tests**
  (`grep -h '^func Test' ui/*_test.go | wc -l` → 56), plus 30 in `project/*_test.go` and the kernel's own
  suite in `pkg/autodsl`. All of them run headless:
  `env -u DISPLAY go test -count=1 ./...` in each module.
* **Anything new must be testable without a window** (plan F34): logic belongs in `project` or
  `pkg/autodsl`; a `ui` test lays out on the synthetic `testGtx()` (`ui/gtx_test.go`) and must call
  `r.Frame(gtx.Ops)` before dispatching a synthetic event, or "the click did nothing" reads like a widget
  bug. There is no `-run Live` autopad suite, and `pad.sh test` unsets `DISPLAY` for every set.
* **Never run `./pad.sh run`.** It is the only verb that opens a window, and it forwards its arguments
  to the binary on `$DISPLAY` — so `./pad.sh run -- --selftest` does **not** self-test: a lone `--` ends
  Go's flag parsing, `--selftest` is never seen, and the process opens a window. Use `./pad.sh selftest`.
* `pkg/autodsl` is the single source for the YAML contract: a new step field goes in
  `pkg/autodsl/catalog.go` **and** must be a field the action actually reads
  (`TestCatalogDocumentsEveryFieldTheActionReads`, plan F30). The GUI renders the result for free.

## 7. Layout, and where the rationale lives

```
main.go            flags (--dir --file --config --theme --selftest --version), the one window, app.Main()
pad.sh             build run test vet tidy selftest help — every go command with the ffmpeg env cleared
project/           no Gio: Config (+ its portable path in configpath.go, its zoom band in zoom.go),
                   Workspace, Document (node tree + save + diagnostics), Op stack, TemplateInfo
ui/                theme, app shell, palette, sequence, inspector+fields, scalecard, problems, source,
                   scriptmeta, and the Ctrl chord that sizes the window (zoom.go)
```

* `ARCHITECTURE_PLAN_autopad-gui-script-editor.md` — the plan: §0 the execution log (what changed and
  what was measured against the plan text), §5 the decisions with the alternatives they killed, §10 the
  F1…F34 failure modes and the guard for each, §11 the test policy.
* `AGENTS.md` — the operational rules: which display, the watcher, the two scale bands, the template
  numbers this README quotes.
* `cmd/autobox/README.md` — the fixture that proves a script against pixels. Writing a script here,
  proving it there, is the loop.
* `AUTOMATION_API.md` — the wire format for humans and agents; `ZEN_CAP_SERVER_API.md` §
  `GET /automation/actions` — the same data over HTTP.
