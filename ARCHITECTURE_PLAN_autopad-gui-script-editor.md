# Architecture Plan: autopad — a Gio GUI editor for automation YAML scripts

## 0. Execution status (updated as phases land; the contract above is unchanged)

| Steps | State | Verified by |
|---|---|---|
| 1 spike, 2 P1/P3 | done | P1 needed a stronger fix than planned (see §2 P1); P3's `region` line added at `catalog.go:303` |
| 3 module + types + consts, 4 catalog data + golden + drift test | done | `pkg/autodsl` pure (`go list -deps` → stdlib only), root `go test -p 1 ./...` all ok, `TestCatalogGoldenJSON` byte-identical (`testdata/catalog.golden.json`, 41391 B, sha256 `e5b7132d…`), drift test proven red on a fake `leafActions` key |
| 5–6 audit, bounds, region, scripts reader, P2, autobox | done | audit measured **11 undocumented field reads across 6 actions** (`if_found.{language,model,output,target}`, `if_window.timeout`, `log.text`, `run.output`, `find_text.button`, `ocr.{button,offset_x,offset_y}`) — all documented, `auditExceptions` is empty; root `go test -p 1 -count=1 ./...` all ok (re-verified independently), `pkg/autodsl` deps = stdlib + `gopkg.in/yaml.v3` only, `cmd/autobox` 9 packages ok, golden re-baselined to 43188 B (`1fd860f2…`) |
| Phase A hardening (R1–R11) | done | golden comparison now runs in the ROOT module (`TestCatalogGoldenMatchesHTTPBody` + raw twin), raw golden `catalog.raw.golden.json` pins key order, audit does one hop + MatchThreshold + coverage asserts (and found `wait_until.{target,similarity}`, both documented; `target` added to `wait_until`'s anyOf — validation WIDENED, a previously-refused engine-supported shape is now accepted), `ActionInjectsInput`, validator-nil branch says `Valid=false`, manager log memoised, `Region.ToPixels` is the single half-grid copy, autobox locators re-pointed, golden re-baselined to 43465 B (`fa178085…`) / raw 28320 B (`edcdf782…`) |
| 7 (§9.1: `ref.go` only) | done | `pkg/autodsl/ref.go` + `ref_test.go`: `Ref`/`Walk`/`Flatten`/`Resolve`/`Align` + String grammar (`steps[i]/else[j]`, `fn:name.steps[i]`); `TestWalkIsDeterministicFlatten`, `TestRefStringRoundTrips`, `TestAlignInsertDeleteMoveNoOpAmbiguousTwins` green; `source.go`/roundtrip tests stay in step 8b |
| 8 (§9.1: `diag.go` + `validate.go` + `keys.go`) | done | validation now lives in `pkg/autodsl/validate.go` and returns diagnostics; `pkg/automation`'s `ValidateSteps`/`ValidateScript` are the legacy face, pinned **byte-for-byte** by `pkg/automation/testdata/validation.legacy.golden.json` (59 cases, 13758 B, sha256 `e576537f…`) — captured from the pre-move code, compared by `TestValidationLegacyGoldenMatches` in the ROOT module (plain `go test ./...`), and proven to bite: moving the enum loop before the anyOf loop turns it red on the `required beats anyOf beats enum` case. The seam is gone (`SetScriptValidator`, `pkg/automation/scripts.go`'s `init()`, the nil branch). Two corrections to the rows as written: (a) Go forbids methods on `[]Diagnostic`, so the list type is `Diagnostics` (assignable in both directions, `ValidateScript` still usable as a `[]Diagnostic`); (b) **`RunError.StepIndex` is the TOP-LEVEL ancestor's index, not the innermost one** — `validateStepList` built the RunError on the way *out*, so a bad step inside the second top-level `loop` reported `1`. `Diagnostic.ListIndex` (index in its own list) and `Diagnostic.LegacyStepIndex()` (the legacy value) are therefore different numbers for a nested step, and the legacy face uses the second. |
| 9a (`interp.go` + `MinTemplateWidth` + `scalecheck.go` + `lint.go` + `Check()` + function-body validation) | done | `autodsl.Interpolable()` is the tested symbol (`TestInterpolableMatchesEval` now compares the constant against eval.go, 21 names); `CheckScale` parity is proven against the ENGINE's `(*ExecContext).templateScale` in `pkg/automation/scalecheck_parity_test.go` (14 pairs, both directions; mutating the band to 0.9 turns it red); one table test per lint code, each with a `${…}`/`${…}` variant; the four `automations/*.yaml` carry **zero errors** and an exactly-asserted finding set (one `scale_no_ref` Info in `Image_Clicker_Example.yaml`, nothing else); `ValidateScript` now walks `Script.Functions` — the legacy golden re-baselined to 66 records with **added cases only** (the 58 pre-existing records match byte-for-byte on name/err/step_index; the 59th is the renamed "functions are not validated" case), and `automation-list` reports a broken body (`TestAutomationListReportsABrokenFunctionBody`). `pkg/autodsl` deps still stdlib + `gopkg.in/yaml.v3` (+ `image/png`, stdlib); root `go test -p 1 ./...` and `cd cmd/autobox && go test ./...` all ok. |
| 9b (`step_fields.go`) + 10 (`Category`) | done | `pkg/autodsl/step_fields.go`: `FieldNames`/`FieldsForAction`/`ActionReadsField`/`Kind`+`FieldKind`(+ the action-aware `FieldKindForAction`, because `output`/`target` mean different things per action — `run.output` is a VARIABLE name, `actions.go:689`) / `ParseFieldValue(wire, spec, raw) (*yaml.Node, Diagnostics)`. Every rule cites its engine site (runWait `actions.go:615-621`, runClick `:357-363`, runWaitUntil `:1328-1334` strict; `:500-503`/`:570-574`/`:669-673` swallow), and the table test re-proves the claim by DECODING the returned node into the `Step` field. F16 is red-proven: `scale_ref: "${w}"` is `uninterpolable` (Error, no node) and the test asserts yaml itself refuses that document; `x: "${cx}"` is accepted as a `!!str` node (F11, never 0). Step 10: `Category` on `ActionSpec` (JSON `category`, struct field **between `summary` and `injects_input`**, so the raw golden's key order moved), `Categories()` in §7's display order, all 29 actions grouped by the approved table. Goldens re-baselined (`catalog.golden.json`, `catalog.raw.golden.json`); `TestEveryActionIsCategorised`/`TestCategoryMatchesTheApprovedTable`/`TestEveryFieldHasADescription`/`TestFieldsForActionMatchesCatalog`/`TestParseFieldValuePerKind` green, and a bogus category turns both category tests red (restored). `pkg/autodsl` deps still stdlib + `gopkg.in/yaml.v3`; root `go test -p 1 -count=1 ./...` all ok (both golden comparisons included) and `cmd/autobox` 9 packages ok — no autobox assertion needed editing. |
| 11 (`enabled`) | done | `Enabled *bool` + `IsEnabled()` on `autodsl.Step` (`pkg/autodsl/types.go`), honoured in `pkg/automation/engine.go:190` **before** the `when` check, logging in the `when` path's shape; `enabled` appended to `commonFields`, so `GET /automation/actions` advertises it and every generated form renders its row; `AUTOMATION_API.md` §6 got its `### Disabling a step (enabled)` section (after `### Conditional Execution`). Two plan test-names shipped under other names: `TestShippedScriptsMarshalUnchanged` → `TestEnabledMarshalOmitsNilOnly` (`pkg/autodsl/enabled_roundtrip_test.go`) + `TestShippedScriptsHaveNoErrors`; `TestDisabledStepIsNotExecuted` and `TestDisabledStepStillResolvesGotoLabel` exist as written, plus `TestDisabledFirstStepOfShippedExampleIsSkipped` |
| 12 (`project/config.go`, `project/workspace.go`, isolation) | done | `TestConfigZeroValueGuards`, `TestUnknownThemeWarns`, `TestDetectAutomationDirPrecedence` (walks up from a temp cwd to the repo's own `config.json`), `TestAutopadImportsOnlyAllowedModules` (a `zen-cap/...` import fails it). Re-run green today inside `./pad.sh test` |
| 13 (`project/document.go`) | done | `TestSaveIsAtomicAndRefusesOnExternalEdit`, `TestSaveRefusesWithErrors`, `TestSavedFileIsLoadableByTheEngine`, `TestReloadClearsUndoAndReanchors`, `TestStaleTmpIsRemovedOnFailure` → shipped as `TestSaveRemovesTmpOnFailure`. Save = dot-prefixed tmp + `Sync` + `Rename`, error gate on `diags.Errors()`, `ErrConflict` on a hash mismatch |
| 14 (`project/ops.go`, `project/template.go`) | done | `TestUndoRedoIsInverse`, `TestStackIsBounded`, `TestTemplateOutsideDirIsNotRead`, `TestTemplateOversizedIsRefused`; the containment check runs before any read, the read is bounded |
| 15 (`ui/theme.go`, `ui/gtx_test.go`, `main.go`) | done | `TestEveryPaletteReads`, `TestNoColourLiteralsOutsideTheme`, `TestShaperIsInstalled`; `env -u DISPLAY ./out/autopad --selftest` → `selftest ok`, rc 0 (re-run today via `./pad.sh selftest`) |
| 16 (`ui/app.go`, `ui/split.go`) | done | `TestLayoutEmptyState`, `TestLayoutWithDocument`, `TestLayoutWithNestedDocument`, `TestListsAreStoredOnUI`, `TestStatusOverlayDoesNotResizePanes`, `TestSelectAndDoPaths`, `TestKeyMapCommands`, `TestSaveReflowConfirm`, `TestConflictDialog`, `TestClampFraction`, `TestSplitNeedsPress`, `TestEverySelectIsInLayer`. The §8 rows wrote these as `TestLayoutEmptyDocument`/`TestLayoutOneStep`/`TestListsAreStoredOnApp`/`TestClampFrac`/`TestAppWrapsPopups`: same promises, shipped names differ (the `App` type is `UI`, hence `…OnUI`) |
| 17 (`ui/palette.go`) | done | `TestPaletteFilterMatchesSummary`, `TestPaletteGroupsCoverCatalog` against the rendered group list |
| 18 (`ui/sequence.go`) | done | `TestGotoLinkResolvesLabel`, `TestGotoIntoDisabledWarns`, `TestLabelIndexDuplicatesFlagged` → shipped as `TestLabelIndexKeepsDuplicates`; the checkbox writes `enabled`, ▲▼ are `ReorderStep`, ✕ confirms when the row has children |
| 19 (`ui/inspector.go`, `ui/fields.go`, `ui/scalecard.go`) | done | `TestKindForEveryField`, `TestEveryFormRowHasADescription` (the §8 row's `TestFieldDescriptionPresentForAllCatalogFields`), `TestEditorModelOrderIsCatalogOrderPlusUnknowns`, `TestEditorsRebuildOnlyOnSelectionChange`, `TestEmptyTextClearsField`, `TestUnknownFieldIsShownAndEditable`, `TestDollarBraceCommitsOnXButNotOnScaleRef`, `TestEnumSelectWritesCanonicalSpelling`, `TestArgsKeyEditor`, `TestDurationLenientSiteSaysSo`, `TestScaleCardDocumentedNumbers` (AGENTS.md's `×0.545 → 61 px · ok` off the card's own facts) |
| 20 (`ui/problems.go`, `ui/source.go`, `ui/scriptmeta.go`) | done | `TestSortDiagnosticsPutsErrorsFirst`, `TestDiagnosticClickSelectsRow`, `TestJumpToProblemsSelectsDiagnostic`, `TestProblemsDockLaysOutThroughList`, `TestSourcePaneDoesNotRebuildOnKeystroke`, `TestSourceDockScrollsLongFile`, `TestTargetFieldEditorsRejectOutOfRange`, `TestMetaPaneNameAndWindowKeys`, `TestTargetTypeSelectWritesCanonical`. Kernel additions the row needed: `Source.SetScriptField/ClearScriptField/ScriptNode` (the script-level door, `SetField`'s Ref contract untouched) and the exported `CanonicalTargetType` |
| 22 (adversarial review of `cmd/autopad`: 14 findings, all fixed) | done | Two BLOCKERs were real data loss: the inspector re-seeded its buffers on `Ref.Equal` alone, so a delete above the selection left the previous step's text in the fields and one Enter wrote it onto an unrelated row (now: a document **generation** counter plus a **row signature** drive `syncInspectors`, and `deleteOp.Target()` returns the sibling that took the deleted index — `TestStaleBuffersCannotWriteTheWrongStep`, `TestDeleteSelectsTheNeighbourNotTheLastRow`); and an uncommitted field edit was dropped when the operator clicked another row (`Update` now runs **flush → reseed → update** — `TestClickAwayCommitsThePendingEdit`, `TestClickAwayOfAnInvalidEditWarnsAndWritesNothing`). `SaveForce` is wired to `Ctrl+Shift+S` behind a card that counts the errors, so the refusal message tells the truth (`TestForceSaveKeyWritesWithErrors`, `TestSaveRefusesOnErrorsThroughTheUIPath`). A document switch with unsaved work asks Save-and-switch / Discard / Cancel (`TestSwitchingScriptsWhileDirtyAsks`, `TestCancelKeepsTheCurrentDocument`). The frame now asks for its own repaints (`gtx.Execute(op.InvalidateCmd{At:})`, so the 2 s external-change poll fires on an idle window — `TestPollIsScheduledNotEventDriven`). **Finding 8's root cause, which the review could not name: every clickable was polled AFTER `Clickable.Layout`, which drains its event queue and discards the click (`widget/button.go:82-88`) — no pointer click in the program could ever have fired, on any display.** All clickables now poll before their Layout (`pendingClick`), and the dialog and row tests press through the input router with synthetic pointer events (`TestPointerClickReachesTheAction`, `TestReflowDialogButtons`, `TestConflictReloadTakesDisk`, `TestConflictOverwriteStillGates`, `TestDeleteConfirmButtons`). **Two more, found on a screenshot of the running window (`Xvfb :95` + x11grab) that no headless test could produce: (a) every scroll region is a `layout.List` FIELD, and `layout.List`'s zero `Axis` is `layout.Horizontal` (`layout/layout.go:69`) — all five lists were never configured, so the palette, the sequence, the problems dock, the inspector form and the source pane laid their items out SIDE BY SIDE (step #1, #2, #3 on one line, the rest of the pane empty: which is also why the review's pointer sweep down the "sequence pane" hit nothing); (b) a `Flexed` spacer that returns the zero `Dimensions` does not advance the Flex cursor, because `Flex` moves on by each child's RETURNED size (`layout/flex.go`) — so the status line, "pinned to the bottom by a column whose head flexes away", was painted over the toolbar and the filter read-out never reached the right edge (`flexedSpace`, `TestEveryListIsVertical`, `TestFlexedSpaceReportsItsBox`).** Fixed on the way too: the toolbar script select built its item values as `filepath.Join(ws.Dir, s.File)` on an ALREADY-absolute `ScriptSummary.File` (`autodsl/scripts.go:85`), so the path it opened did not exist and `SetValueQuiet` could never show the open script; the alias/merged row's inspector now renders read-only with the kernel's reason; `Ctrl+N` reuses an untouched template; `Ctrl+S` on a clean document writes nothing; `run.env` excludes `testdata` (the DIR entry cannot reach `pkg/autodsl/testdata/`, the REGEX one does: 3 watched `*.yaml` → 0) |

| 21 (`pad.sh`, `cmd/autopad/README.md`, `build.sh`, `AGENTS.md`, `PROJECT_OVERVIEW.md`, `AUTOMATION_OVERVIEW.md`, `ZEN_CAP_SERVER_API.md`) | done | `./pad.sh test` green from a clean shell with AGENTS.md's exports, printing the display each set used; `./build.sh` builds `zen-cap` then builds+vet `cmd/autopad` with the ffmpeg env cleared (`ldd ./zen-cap \| grep -c av` = 5, `ldd cmd/autopad/out/autopad \| grep -c libav` = 0); `./pad.sh selftest` → `selftest ok`; `./pad.sh help` lists all seven verbs one line each. No `go test` of `pkg/autodsl` was added to `build.sh` (F33) |

Rows 12–20 are recorded from the executing agents' reports plus **today's** re-run of the suites they name
(`./pad.sh test`, `./pad.sh selftest`, `./build.sh`, `go vet ./...`): the individual red-proofs each step
performed (delete a guard, watch the named test fail) are in the step logs, not re-executed here. Two
things measured during step 21 that the rows above now contradict and the code does not: some of the
plan's test names shipped under others (the full table below; the rows name the shipped ones), the §8
"Done when" names for steps 16/19/20 differ as recorded in those rows, and Phase F's `main.go`/`pad.sh` rows quote
`env -u DISPLAY ./pad.sh run -- --selftest` — `run` forwards `--` to the binary, where a lone `--` ends
Go's flag parsing, so that command opens a window instead of self-testing. The agent command is
`./pad.sh selftest`.

**Every planned test name that shipped under another.** §8 and §9 keep the PLANNED names as the
historical blueprint; the names below are what `go test -run` actually matches, and §10's Evidence cells
were rewritten to them. Measured by grepping every `Test…` identifier in this file against the three
modules' `_test.go` files.

| The plan cites | It shipped as |
|---|---|
| `TestStaleTmpIsRemovedOnFailure` | `TestSaveRemovesTmpOnFailure` (`cmd/autopad/project/document_test.go`) |
| `TestShippedScriptsMarshalUnchanged` | `TestEnabledMarshalOmitsNilOnly` + `TestShippedScriptsHaveNoErrors` (`pkg/autodsl/`) |
| `TestLabelIndexDuplicatesFlagged` | `TestLabelIndexKeepsDuplicates` (`cmd/autopad/ui/palette_sequence_test.go`) |
| `TestFieldDescriptionPresentForAllCatalogFields` | `TestEveryFormRowHasADescription` (`cmd/autopad/ui/inspector_test.go`) |
| `TestLayoutEmptyDocument` | `TestLayoutEmptyState` (`cmd/autopad/ui/app_test.go`) |
| `TestLayoutOneStep` | `TestLayoutWithDocument` |
| `TestListsAreStoredOnApp` | `TestListsAreStoredOnUI` (the type is `UI`, hence `…OnUI`) |
| `TestClampFrac` | `TestClampFraction` (`cmd/autopad/ui/split_test.go`) |
| `TestAppWrapsPopups` | `TestEverySelectIsInLayer` (`cmd/autopad/ui/theme_test.go`; v0.2.1 `selects.Layer` has no `Layout`, so the promise became "every select is built `.InLayer`") |
| `TestReloadClearsUndo` | `TestReloadClearsUndoAndReanchors` (`cmd/autopad/project/document_test.go`) |
| `TestAlign` | `TestAlignInsertDeleteMoveNoOpAmbiguousTwins` (`pkg/autodsl/ref_test.go`) |
| `TestRegistryCompleteness` | `TestRegistryMatchesProjectThemeNames` (`cmd/autopad/ui/theme_test.go`) |
| `TestCategoriesArePopulated` | `TestEveryActionIsCategorised` + `TestCategoryMatchesTheApprovedTable` |
| `TestValidationMessagesAreLegacy` | `TestValidationLegacyGoldenMatches` (root module) |
| `TestNoOpEditIsByteIdentical` | `TestNoOpEncodeIsByteIdenticalOnCanonicalFixture` |
| `TestExampleScriptRoundTripsUnchanged` | never existed, and §8 step 8b's own row says so |

Two things Phase A left behind that later steps **must** undo:

* ~~`autodsl.SetScriptValidator`~~ — a seam, because `ListStoredScripts` moved before `ValidateScript` did.
  **Undoing it was step 8, and step 8 did: the hook, `pkg/automation/scripts.go`'s `init()` and the
  `Valid=false`-because-unchecked branch are gone, and `autodsl.ListStoredScripts` calls
  `autodsl.ValidateScript` directly**, so `ScriptSummary.Valid` now means what it says for a consumer
  importing only this module (autopad, step 12+).
* Two small residuals, deliberately not chased in Phase A: `cmd/autobox/checks/checks.go:532` still
  prints `(pkg/automation/actions.go:1291-1292)` inside an *emitted* message (changing it means changing
  its assertion — cosmetic, do it whenever autobox is next touched); and `interp.go` plus
  `MinTemplateWidth`, **deferred to step 9**, landed there: `Interpolable()` is now the tested symbol
  (`TestInterpolableMatchesEval` compares the constant against eval.go's assignments instead of a
  hard-coded list) and `MinTemplateWidth` is documented in `consts.go` as a LINT HEURISTIC that gates
  only the `scale_too_small` Info.
* Root `go mod tidy` **cannot run offline** and was not run: it must add `gopkg.in/yaml.v2@v2.4.0`, a
  test-only dependency of `html-to-markdown` reached through `pkg/clipboard`, and its zip is not in the
  module cache. Verified pre-existing at HEAD in a clean worktree, so the unused
  `golang.org/x/exp/shiny` indirect stays. Decision: leave `go.mod` alone; the `require`+`replace` block
  is what this plan needs, and a cosmetic tidy is not worth unreviewed dependency churn.


Corrections measured during steps 1–4 (already reflected in the text below):
`TargetTypeNames()` order is `x11, vnc, adb, wda, vfb` (`pkg/target/target.go:124`); the scale helper is
`(*ExecContext).templateScale` (`actions.go:1302`), not `templateScaleRef`; `autodsl.MaxScaleFactor` has
**two** engine use sites (`finder.go:196` `checkScale` and `finder.go:226` `scaleImage`);
`autodsl.ActionDoc(name) → (fields []FieldSpec, anyOf [][]string, ok bool)` exists because
`validateStep` must emit errors in **field declaration order** (sorted fields would change which missing
required field a bare `if_pixel` step reports first — that order is now a contract); and
`go vet ./...` has one pre-existing, unrelated warning (`pkg/target/vnc.go:62`, IPv6 address format) that
no step should chase.

## 0.1 Review round on steps 1–6 (adversarial pass, findings and their disposition)

A review agent re-ran the extraction against `git show HEAD:` copies (2006-case region/bounds cross product,
a 26-case validation-message table, a HEAD-vs-now `CatalogJSON()` diff, a live mutation test of each new
gate). Findings, all remediated in the "Phase A hardening" hand-off unless marked deferred:

| Finding | Disposition |
|---|---|
| **[BLOCKER]** `TestCatalogGoldenJSON` lives in the nested module, which no wired command runs — deleting a *non-read* documented field (e.g. `find_image.similarity`) left the entire root suite green | fixed: the comparison is duplicated **in the root module** (`TestCatalogGoldenMatchesHTTPBody` in `pkg/automation/catalog_golden_test.go`), so `go test ./...` is the gate |
| golden normalised through `map[string]interface{}`, so *object key order* is invisible (array order does survive) | fixed: a second, raw golden `catalog.raw.golden.json` compared byte-for-byte |
| the ast audit could not see reads inside helpers ⇒ `wait_until.target` is read by the engine (`actions.go:1431,1461`) and undocumented, and `wait_until`'s `anyOf` refuses it, so the shape is dead through the CLI but alive through a direct `ExecuteStep` | fixed: one-hop helper traversal, `MatchThreshold` counts as `confidence`+`similarity`, per-action non-empty assertion, control-flow case coverage; `wait_until.target` documented **and** added to `anyOf` |
| `interp.go` was reported as delivered in step 5 and was not | **deferred to step 9**, recorded here; `TestInterpolableMatchesEval` pins the 21-name list today, step 9 makes `Interpolable()` the tested symbol |
| `TestManagerReadIsBounded` proved "refuses", not "refuses before allocating" | fixed: sparse 512 MiB file + `runtime.ReadMemStats` delta (implementation was already correct: `scripts.go:68` `io.ReadAll(io.LimitReader(f, Max+1))`) |
| `actionInjectsInput` went from a map read to an allocate-copy-sort **per step** on the HTTP path | fixed: `autodsl.ActionInjectsInput(name) bool` |
| the `SetScriptValidator` seam made `ScriptSummary.Valid` mean "not checked, but reported true" for a consumer importing only `autodsl` (i.e. autopad) | fixed: the nil branch sets `Valid=false` + `Error="not validated (no validator installed)"`; step 8 deletes the seam |
| `manager.loadScripts` now logs once per `GetAll()` (the hotkey path) | fixed: per-path last-error memo, log only on change |
| half-grid `Region` left the uneven-halves rule duplicated (engine + parity test), heading for a third copy in the scale card | fixed: `Region.ToPixels(hW, hH)` in `autodsl`; `ParseRegion` calls it; the parity test compares production against the pre-move formula |
| four stale `actions.go:1291`-style locator comments in `cmd/autobox` | fixed |
| `cmd/autopad/go.mod`'s comment claimed the `autodsl` require arrives in step 3 | fixed: the note now says step 12 wires it (`pad.sh tidy` would otherwise drop an unused require) |
| `MinTemplateWidth` not in `consts.go` | **deferred to step 9** with the lint chip that reads it |

**Syntax correction found while writing the lint (step 9a).** The variable syntax is `${name}`, not
`{{name}}` — `varRegex = \`\$\{([a-zA-Z0-9_.]+)\}\`` at `pkg/automation/eval.go:8`, and
`AUTOMATION_API.md` uses `${…}` throughout. The *catalog* was wrong: `var.summary` said "readable as
`{{name}}`", so `GET /automation/actions` (and, from step 10, every generated form) would have taught the
operator a syntax the engine does not implement. Fixed at `pkg/autodsl/catalog.go:347` and both goldens
re-baselined. `autodsl.isDynamicValue` accepts both spellings so a plan-era `{{…}}` test case still reads
as dynamic, but the plan text now says `${…}` everywhere.

## 0.2 Kernel review round (steps 7–8b: `ref.go`, `validate.go`/`diag.go`/`keys.go`, `source.go`)

A second adversarial pass hammered the kernel with its own inputs (repro YAML in `/tmp` copies; the repo
was left byte-unchanged). Two BLOCKERs and five MAJORs; every one is a **hard prerequisite for step 13**
(`project.Document`), because each is a way for the editor to write the wrong bytes or the wrong node.

| # | Finding (measured, repro in the review report) | Fix that steps 13+ rely on |
|---|---|---|
| K1 | **BLOCKER — anchor orphaning.** The anchor checks inspect only the node being touched, never its subtree: an anchor on a *field value* (`image: &tpl a.png`) survives `DeleteStep`/`ClearField`/`MoveStep`/`ReorderStep` of its owner, `Encode()` then writes a dangling `*tpl` with a **nil error** and bytes that no longer parse; `refreshLines` fails silently, so `LineOf` keeps the pre-edit numbers and the GUI highlights the wrong line. `SetField(r,"text", aliasNode)` is accepted too. | one predicate `orphanRisk(removed, added *yaml.Node) (string, bool)` (anchors defined inside the subtree minus aliases inside it), called from **every** write path; `SetField` rejects a `v.Kind == AliasNode` value unless the anchor exists; **`Encode` re-parses its own output and returns an error if it does not parse** — the cheap, total backstop |
| K2 | **BLOCKER — two Ref→step maps.** `Rows`-order came from the decoded `Script`, `StepNode` from `s.index`; a duplicate key makes `yaml.Unmarshal` into a `Script` **refuse the whole step** (measured: `mapping key "message" already defined`, step dropped) while the node tree still holds it ⇒ the lists shift by one and `SetField(steps[0], …)` wrote `message: HIJACKED` into the step the editor was **not** showing, with a nil error. Same shape for a non-mapping entry (`- oops`) and for `steps: *LList`. | `func (s *Source) Rows(script Script) ([]Ref, Diagnostics)` becomes the **only** row source; every indexed step that is not a `MappingNode` or that the decoder dropped emits `undecodable_step` (Error) so `Save` refuses; `project.Document.Rows()` builds from this, never from `Flatten(script)` alone |
| K3 | **MAJOR — `<<:` merge keys.** `StrictKeys` calls `<<` an `unknown_key` (Error) *and* the decoder actually honoured the merge, so a script using one can never be saved (F9 blocks saving on errors) and the only offered "fix" is deleting real data. Children arriving only through a merge are in the `Script` but not in the index (`Resolve` ok, `StepNode` refuses). | `StrictKeys` skips `Tag == "!!merge"`; `mapValueMerge(m, name)` resolves `<<` aliases (yaml's own order: own keys win, earlier alias wins later) so merged children are indexed; merged children are read-only, like an alias step |
| K4 | **MAJOR — `steps:` with a null value** (`steps:` then a comment) parses clean, decodes clean, and `InsertStep` refuses forever — no way for the GUI to produce the script's first step. | `rootList`/`listFor`/`fnList` replace a `!!null` scalar in place with a `SequenceNode`, keeping its comments; only a real value (mapping/alias/flow) is refused |
| K5 | **MAJOR — script-level typos are invisible.** `targt:`, `windows:`, `function:` decode to nothing and produce zero diagnostics — the exact F1 bug class, one level above the steps. | `rootKeyDiags()` checked against the `Script` tags (`name,target,window,steps,functions`); `StrictKeys` gains a `scope` (`scopeScript`/`scopeStep`) so the field set matches the level |
| K6 | **MAJOR — `Align` has three wrong-answer paths**: the signature omits the function root (`fn:b.steps[0]` → `fn:a.steps[0]` after an agent adds a function); the signature embeds `%v` of `Steps`/`Else`, so any deep edit invalidates every ancestor; and `%v` of a `*bool` prints an **address**, which will silently break twin-matching the moment step 11 adds `Enabled *bool` | signature = action + non-container fields rendered via `json.Marshal` (no addresses, stable pointers), **containers (`steps`/`else`) excluded** — nesting is already the LCS position; `Align` matches only within the same `Ref.Fn` root, falling back to any root when none matches |
| K7 | **MAJOR — API gaps that would force a rewrite in step 13/17–20**: no way to list a step's present keys (F1's "unknown keys are visible **and editable**"); no empty-vs-absent branch state (and `FieldNode` returns nil for an alias, so `Row.HasChildren` lies for alias rows); no reflow pre-flight (`Indent()` covers 1 of 5 measured reflows — CRLF→LF, leading `---` dropped, blank lines dropped, padding collapsed, trailing spaces); `Move*`/`ReorderStep` return nothing, so the sequence pane cannot re-select the row it moved | add now, before step 14 fixes the `Op` interface: `Keys(r Ref) []Key`, `BranchState(r Ref, b Branch) (BranchState, error)`, `ReflowNotes() []string`, `MoveStepIn/ReorderStep … (Ref, error)`, and `SameNode(a, b Ref) bool` (K13) |
| K8 | MINOR — `duplicate_key`'s text says "keeps one, drops the other"; it really refuses the whole step (and a root-level duplicate drops `name` **and** `steps`). | fix the message; make `Decode` re-decode siblings so one bad row does not eat the list |
| K9 | MINOR — `TestNoOpEditKeepsCommentsAndKeyOrder` counts only whole-line comments: deleting **every `LineComment`** in the document still passed on all six files. F2's guard is weaker than claimed. | compare inline comments too (`node.LineComment != ""` bag, before vs after) |
| K10 | MINOR — `TestLineOfMatchesTheFile` passes with `refreshLines` disabled; `TestDiagnosticCodesAreUsed` never calls `Parse`/`Decode`, so the four kernel codes are unguarded and a `len(...)==8` assertion actively resists covering them. | extend the LineOf test across an insert/delete/move; drive the code list from `var allCodes []string` in `diag.go` and add a `Parse`/`Decode` corpus entry per kernel code |
| K11 | MINOR — provenance: the `wait_until` anyOf widening changed an operator-visible string (`… or color` → `… or color or target`) and `validation.legacy.golden.json` (untracked) stores the **new** wording, so §0's "captured from the pre-move code" is stale for those three cases; and the accepted-action set now comes from `actionDocs` keys instead of the dispatch tables, so a doc entry added before its engine case now validates clean and fails at run time — the one direction the old code could not fail in. | record it in §0 and in `validate.go`'s comment; extend the drift test to assert "documented ⇒ dispatched" is *also* what validation will accept, or have validation consult the dispatch-derived set (it cannot: module boundary) — resolution: keep the golden's new wording, add a comment line in the golden's writer test naming the three deliberate changes, and make the drift test's failure message state which direction just broke |
| K12 | MINOR — no way to detect a stale `Ref` after a *local* edit (`steps[1]` resolves fine but names a different step after an insert at 0). `Op.Undo` in step 14 is built entirely on captured Refs. | `func (s *Source) SameNode(a, b Ref) bool`; every mutation returns the Refs the caller must re-anchor (`Edit{NewRef, Shifted}` or an explicit recompute helper) |

Verified clean by the same pass (no fix needed): flow sequences, `else` inside `else`, `functions:` bodies
containing loops, tab-indentation refusal, multi-document refusal, head-comment attribution across inserts and
deletes (including a trailing block after the last step), 10-level nesting, line numbers after two
uninterrupted structural edits, quoting/block-scalar byte-identity, and `Walk`'s sorted-`Functions`
determinism (removing `sort.Strings` fails on **run 0**, so the 100-run loop is a real test).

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
| P1 | The watcher watches `automations/*.yaml`: `run.sh:595` puts `yaml yml` in `RUN_WATCH_INCLUDE_EXT`, and the old `run.env` `RUN_WATCH_EXCLUDE_FILE="yaml"` matched nothing because `zen-run.sh:686` applies each entry as an exact `! -name "<entry>"`. **And the documented fix alone does not work**: the loop splits the value *unquoted*, so `*.yaml` is glob-expanded in the project dir into `prompts.yaml snippets.yaml`, leaving the scripts watched (measured on the live watcher) | Ctrl+S must not restart the live service | `RUN_WATCH_EXCLUDE_DIR` gains `automations` (path-based, no glob characters — the exclusion that actually takes effect), and `RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"` stays as the intended rule for the day `zen-run.sh` quotes its split. Acceptance: source `run.env`, rebuild the three `find` predicate loops exactly as `zen-run.sh:674-695` does, and assert `find … -print \| grep -E "\.ya?ml$"` is empty while `*.go` is still watched (verified: 0 yaml, 112 go) |
| P2 | `pkg/automation/manager.go:83` reads each YAML with `os.ReadFile` — **unbounded**, and `loadScripts` re-runs on every `GetAll()` (`manager.go:129-131`), which the hotkey picker reaches (`pkg/automation/picker.go:42` ← `cli.go:75`). `MaxScriptFileBytes` (`scripts.go:39`) guards the listing path only | The plan's "every read is bounded" claim, and a GUI-written file the manager cannot parse currently just *vanishes* (`manager.go:89-91` `continue`), seeding `Example_Reward_Clicker.yaml` if it was the only one (`manager.go:33-50`) | `manager.loadScripts` uses the bounded `autodsl.ReadFile`; `TestManagerReadIsBounded` writes a 5 MiB YAML and asserts a named error rather than an allocation |
| P3 | The per-action field lists in `catalog.go` under-report fields the engine reads. Confirmed on `if_found`: `region` is used at `engine.go:371`; `language`, `model`, `output` and `target` are read in the same `case` block (`engine.go:215-430`) and are **also** undocumented — so `region` is one instance, not the whole set | The GUI form is generated from those lists, so an undocumented-but-live field becomes invisible in the editor *and* would be flagged as "ignored" by the new lint | Step 5's ast audit enumerates the full set per action and step 5 adds every one it finds; `TestCatalogDocumentsEveryFieldTheActionReads` green |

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
where the engine would have substituted `${w}`, and never promises `${}` on `scale_ref`/`count`/
`offset_x`/`offset_y`/`tolerance`/`chunk_runes`, where it would fail to decode (`yaml: cannot unmarshal
!!str "${w}" into int`).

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
* `x`/`y`/`x2`/`y2` accept an integer **or** `${expr}` — `Step.X` is `interface{}` (`types.go:10`) and
  `InterpolateStep` substitutes strings (`eval.go:184-196`). Nothing else accepts `${}` (D6).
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
| `pkg/autodsl/consts.go` | create | `MaxScriptFileBytes = 4<<20` (from `scripts.go:39`) · `DefaultImageConfidence = 0.90` (`finder.go:40`) · **`PlausibleScaleMin = 0.4`, `PlausibleScaleMax = 2.5`** (`actions.go:1291-1292`) · **`MaxScaleFactor = 4.0`** (`finder.go:189`) · `MinVFBWidth/MaxVFBWidth/MinVFBHeight/MaxVFBHeight/MinTargetScale/MaxTargetScale/MaxTargetPort/MaxTargetStringLen` (`target_validate.go:22-46`) · `MinTemplateWidth = 24` (heuristic floor for the *lint chip only*, documented as a heuristic, not the engine's rule) · `func TargetTypeNames() []string` returning `x11, vnc, adb, wda, vfb` — the order `pkg/target/target.go:124 canonicalTypeOrder` yields; a step-6 test asserts the two lists stay equal | — | no numeric literal for any of these survives in `pkg/automation` or `cmd/autobox` |
| `pkg/autodsl/types.go` | create — move `pkg/automation/types.go` with `mv`, then `package autodsl` | struct bodies and **all yaml/json tags unchanged**; `func (s Step) MatchThreshold(def float64) float64` (rename of `types.go:89` `matchThreshold`) | A2 | see A4 |
| `pkg/automation/types.go` | modify — becomes the alias shim | `type Step = autodsl.Step` · `type Script = autodsl.Script` · `type WindowTarget = autodsl.WindowTarget` · `type TargetConfig = autodsl.TargetConfig` · `const defaultImageConfidence = autodsl.DefaultImageConfidence` | A3 | `go test ./pkg/automation/...` and `go test -p 1 ./...` green |
| `pkg/automation/engine.go`, `pkg/automation/actions.go` | modify (3 call sites) | `engine.go:278`, `actions.go:927`, `actions.go:1441`: `step.matchThreshold(...)` → `step.MatchThreshold(...)` | A3 | `grep -rn "matchThreshold" pkg/ \| grep -v Match` prints nothing |
| `pkg/automation/finder.go` | modify | delete `maxScaleFactor` (`:189`) and `defaultImageConfidence` (`:40`); use `autodsl.MaxScaleFactor` in `checkScale` (`:196`) and `autodsl.DefaultImageConfidence`; keep both function signatures | A3 | `go test ./pkg/automation/...` green incl. `TestDocScaleMarginsAreReproducible` |
| `pkg/automation/actions.go` | modify | delete local `plausibleScaleMin/plausibleScaleMax` (`:1291-1292`); `(*ExecContext).templateScale` (`:1302`) uses `autodsl.PlausibleScaleMin/Max`; **keep the error message text identical** | A3 | `TestTemplateScaleUsesTheFrameNotTheRegion` + `grep -rn plausibleScale pkg/` empty |
| `pkg/autodsl/bounds.go` | create | `func ValidateTargetBounds(tc TargetConfig) error` — the body of `target_validate.go:56`, **messages verbatim** | A3 | `TestTargetBoundsMessages` golden list green |
| `pkg/automation/target_validate.go` | modify | keep the **8 exported constants as forwarding consts** (`const MaxTargetStringLen = autodsl.MaxTargetStringLen`, …) because `api_automation.go:399-406` aliases them; keep `ValidateTargetType` (needs `pkg/target`); `ValidateTargetBounds` delegates; fix the now-false comment at `:15` ("All constants are single-sourced HERE") | A3 | `go build ./...` at root; `TestValidateScriptRefusesTargetBounds` (`catalog_test.go:256`) green |
| `pkg/autodsl/region.go` | create | `type Region struct{X,Y,W,H int; Shorthand bool}`<br>`func ParseRegionSyntax(s string) (Region, error)` — `FULL|SCREEN|TL|TR|BL|BR|HL|HR|HT|HB` or `x,y,w,h`; no haystack knowledge. **The half-grid rule moves here, so it exists once:** `func (r Region) ToPixels(hW, hH int) (x, y, w, h int)` applies `lw=hW/2, rw=hW-lw, th=hH/2, bh=hH-th`; `finder.ParseRegion` calls it (and keeps only the positive-extent and intersection refusals), `region_parity_test.go` asserts `ToPixels` against the **pre-move formula**, and step 19's scale card gets the same answer for free — without it the uneven-halves rule is re-implemented a third time in the GUI | A3 | `finder.go:773 ParseRegion` delegates; `TestRegionShorthandsMatchEngine` over every shorthand × odd/even haystack sizes (incl. 101×51 and 1×1) |
| `pkg/autodsl/catalog.go` | create — move the data half of `pkg/automation/catalog.go` | `type FieldSpec struct{Name,Type,Description string; Required bool; Enum []string; Default string}` (unchanged shape, `catalog.go:21`)<br>`type ActionSpec struct{Action, Summary, Category string; InjectsInput, X11Only bool; Fields []FieldSpec; Returns json.RawMessage}` (`Category` is the one added field)<br>`var actionDocs map[string]docEntry` (was `catalogDocs` `:96`; `docEntry` keeps summary/injectsInput/fields/anyOf/returns/x11Only **+ category**)<br>`var commonFields []FieldSpec` (`:60`)<br>`func Actions() []string` — the DSL's authoritative sorted name set<br>`func Catalog() []ActionSpec` — **the single builder** (fields + `commonFields`, same sort as `catalog.go:375`)<br>`func LookupAction(name string) (ActionSpec, bool)`<br>`func StepSchema() []FieldSpec` (reflects `autodsl.Step` json tags, was `:418`)<br>`var stepFieldDocs map[string]string` (was `:437`)<br>`func Categories() []string` · `func Interpolable() map[string]bool` · `var categoryOf = map[string]string{…}` | A3, P3 | `TestEveryActionIsCategorised`, `TestCategoriesArePopulated`, `TestCatalogGoldenJSON` (hash captured in step A7, re-baselined in steps 9/10) |
| `pkg/automation/catalog.go` | modify | keep `type FieldSpec = autodsl.FieldSpec`, `type ActionSpec = autodsl.ActionSpec` (**required**: `api_automation_test.go:58`, `api_target_request_test.go:384,388`, `catalog_test.go:200-201` name them); `Catalog()` = `autodsl.Catalog()` then, for any dispatch-table name missing from the DSL, append `ActionSpec{Action:n, Summary:"undocumented"}` (preserve `catalog.go:366-370`); keep `CatalogJSON`, `InjectsInput`, `LookupAction`, `ValidateSteps`, `ValidateScript` as delegations; delete `catalogDocs`, `stepFieldDocs`, `jsonTypeOf`; `stepFieldSet/StringField/FieldValue` and the `ValidateSteps`/`ValidateScript` **bodies** stay until step 8 moves validation (the row used to demand both the deletion and the delegation in one breath — that was self-contradictory) | A7 | the four `catalog_test.go` tests (`:14,:54,:94,:194`) green |
| `pkg/automation/catalog_drift_test.go` | create | `func TestDSLActionSetMatchesDispatcher(t *testing.T)` — `set(autodsl.Actions()) == set(keys(leafActions) ∪ controlFlowActions)`, both directions, missing names printed (today: 21 + 8 = 29, and `catalogDocs` already has all 29) | A7 | adding a `leafActions` key with no DSL entry fails it (prove once, revert) |
| `pkg/automation/catalog_reads_audit_test.go` | create | `func TestCatalogDocumentsEveryFieldTheActionReads(t *testing.T)` — `go/ast`: for each `leafActions` key, parse the handler function it names, collect `step.X`/`interpolatedStep.X` selectors, map `X`→wire name via the json tag, assert membership in `ActionSpecFor(name).Fields`; parse `executeStepWithControl`'s `case` blocks the same way for control flow. **Three blind spots the first version had, now required:** (a) *one hop into helpers* — if a handler calls a function in the same file that takes a `Step`, union its reads too (`runWaitUntil`→`waitUntilScreen` reads `target` at `actions.go:1431,1461`; `runWindow`→`windowGeometry`; `runScroll`→`coordinateOrDefault`); (b) a `step.MatchThreshold(...)` call counts as a read of **both** `confidence` and `similarity`; (c) assert `len(reads) > 0` per action and that every `controlFlowActions` name appears among the parsed `case` clauses, so an action can never leave the audit silently<br>`func TestInterpolableMatchesEval(t *testing.T)` — assert `autodsl.Interpolable()` equals the fields assigned in `eval.go:165-199` (same ast pass) | A7, P3 | it reports the P3 gap before the fix and goes green after; `if_found` ⇒ `region` present; deleting a field the handler *reads* turns it red (a non-read documented field is caught by the golden instead) |
| `pkg/autodsl/scripts.go` | create — move `pkg/automation/scripts.go` | `type ScriptSummary struct{…}` **field `File string \`json:"file"\`` stays `File`** (`scripts.go:26`; `automation_list.go:51` prints `file`)<br>`func ReadFile(path string) ([]byte, error)` (was `readScriptFile`, `:43`) — bound applied before the buffer grows<br>`func ListStoredScripts(dir string) ([]ScriptSummary, error)` (`:62`) · `func FilterValidScripts(…)` (`:153`) · `func FlattenSteps(…)` (`:166`) · `func LoadScript(which, dir string) (Script, string, error)` (`:181`) — **seam left by step 6**: `ListStoredScripts` validates while `ValidateScript` stayed in `pkg/automation`, so the moved code calls `autodsl.SetScriptValidator` (installed from `pkg/automation/scripts.go`'s `init()`); step 8 deletes hook + `init()` + nil-branch | A7, A5 | `automation.ListStoredScripts`/`LoadScript`/`FlattenSteps` stay 1-line delegations so `automation_list.go`, `api_run.go:1037`, `automation_run.go` are untouched; `scripts_test.go` green |
| `pkg/automation/scripts.go` | modify | `const maxScriptFileBytes = autodsl.MaxScriptFileBytes` (**required**: `scripts_test.go:299,303` use it); delegating funcs above; package comment pointing at `pkg/autodsl` | A5 | `go vet ./...` at root clean |
| `pkg/automation/manager.go` | modify (P2) | `loadScripts` (`:55`) calls `autodsl.ReadFile` instead of `os.ReadFile`; on a read/parse error, log one line naming the file instead of `continue`-in-silence (`:89-91`) | A5 | `TestManagerReadIsBounded` (5 MiB file ⇒ named error), `TestAutomationManagerSeedingAndLoading` green |
| `cmd/autobox/checks/checks.go`, `cmd/autobox/board/pin.go`, `cmd/autobox/go.mod`, `cmd/autobox/api/defects_test.go` | modify | go.mod: `require autodsl v0.0.0` + `replace autodsl => ../../pkg/autodsl`; replace the copies at `checks/checks.go:55-58` and `board/pin.go:17-18` with `autodsl.PlausibleScale*`/`autodsl.MaxScaleFactor`; update the citation in the error string asserted at `api/defects_test.go:222` from `(pkg/automation/finder.go:189)` to `(pkg/autodsl/consts.go)` **in the same commit as the message change** | A3 | `cd cmd/autobox && env -u CGO_CFLAGS -u CGO_LDFLAGS -u PKG_CONFIG_PATH go test ./...` green |
| `run.env` | modify (P1) | `RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"` + a comment naming why (the old value matched nothing) | — | watcher predicate excludes `./automations/*.yaml` |

### Phase B — structured diagnostics, validation, lint

| File | Action | Concrete signature / schema | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/diag.go` | create | `type Severity uint8; const (SeverityError Severity = iota; SeverityWarning; SeverityInfo)`<br>`type Diagnostic struct{Severity Severity; Code string; Ref Ref; ListIndex int /*index in its own step list, the value RunError.StepIndex carries today*/; Path string /*"steps[3].scale_ref"*/; Line, Column int; Field, Message, Hint string}`<br>`func (d Diagnostic) String() string` · `func (ds []Diagnostic) Errors()/Warnings()/Infos() []Diagnostic` · `Has(code string) bool` · `ByRef(r Ref) []Diagnostic`<br>codes: `unknown_action, missing_required, need_at_least_one, bad_enum, unknown_key, ignored_field, dangling_goto, goto_into_disabled, duplicate_label, missing_image, scale_no_ref, scale_out_of_band, scale_too_small, bad_region, bad_duration, bad_coord, alias_conflict, uninterpolable, empty_branch, no_terminator, target_bounds, target_type, disabled_step, x11_only, unresolved_template, multi_document, alias_step_readonly, duplicate_key, unread_field_on_this_action` | A6 | `TestDiagnosticCodesAreUsed` — every declared code is emitted by ≥1 rule and every emitted code has a constant |
| `pkg/autodsl/validate.go` | create — move the logic now living at `pkg/automation/catalog.go:150-230` (the `catalog.go:519-667` this row used to quote is the pre-move location) | `func ValidateScript(s Script) []Diagnostic` (errors only)<br>`func ValidateSteps(steps []Step) []Diagnostic`<br>`func validateStep(step Step, hasRunWindow bool) []Diagnostic` — same order as today: action name → required → anyOf → enum → recurse `Steps` → recurse `Else` (`catalog.go:557-630`) — **the order is the contract** because the legacy wrapper reports element 0<br>`func stepFieldSet(Step, string) bool`, `stepStringField`, `stepFieldValue` (reflection over json tags)<br>`func Legacy(d Diagnostic) string` reproduces **all four** current shapes: `"step %d: %s"` (`:551`), `"in %s steps: %w"` (`:623`), `"in %s else: %w"` (`:626`), `"target: %w"` (`:537`) | B1, A6, A7 | `TestValidateSteps` (`catalog_test.go:117`) green; `TestValidationMessagesAreLegacy` compares `Legacy()` against a golden list of today's strings including one nested-`else` and one target case |
| `pkg/automation/catalog.go` | modify | `func ValidateScript(s Script) error` / `ValidateSteps(steps []Step) error` = first DSL diagnostic (list order preserved) → `&RunError{Code: CodeBadRequest, Message: autodsl.Legacy(d), StepIndex: d.ListIndex}`; nil otherwise | B2 | `api_automation.go:156/160/165/726/729`, `automation_run.go:124`, `scripts.go:120` unchanged; `GET /automation/validate` body byte-comparable on a fixture set |
| `pkg/autodsl/keys.go` | create | `func strictKeys(stepNode *yaml.Node, action string) []Diagnostic` — in code: `StrictKeys(node *yaml.Node, action string) Diagnostics`. **Scope decision (measured, because it decides whether a live bot keeps running):** this rule needs the *node tree*, so it can only fire where a node tree exists — `Source.Decode` and `Check(src, baseDir)`, i.e. the editor. `ValidateScript(Script)` never sees it, so `automation-run`, `automation-list` and `POST /automation/validate` keep refusing exactly what they refuse today and accept what they accept today (the four shipped scripts are clean of stray keys, so even adoption would be a no-op today). `unknown_key` is an **error** severity so the GUI's save gate (`Document.Save` refuses on errors, F9) forces the typo to be fixed; adopting `Check` in `ListStoredScripts` (which *would* make a stray key block a run) is a deliberate policy change to ask for, not a refactor to sneak in.<brbr>• key ∉ `autodsl.FieldNames()` (every `Step` json tag) ⇒ `unknown_key` **error** (it is dropped by the decoder, so the intent is lost), with a Levenshtein ≤ 2 suggestion<br>• key ∈ `Step` but ∉ `LookupAction(action).Fields` ⇒ `ignored_field` **warning**, `Hint` naming the actions that *do* read it (safe only because A8's audit keeps those lists truthful)<br>• `similarity`+`confidence` both set ⇒ `alias_conflict` warning naming the winner (`types.go:89`) | A8, B1 | `TestTypoIsReportedWithSuggestion`, `TestKnownAliasIsNotReported`, `TestRegionOnIfFoundIsNotIgnored` (P3 regression) |
| `pkg/autodsl/lint.go` | create | `func Lint(s Script, baseDir string) []Diagnostic` — warnings/info; **also extend `ValidateScript` to walk `Script.Functions`** (each body as its own list, `hasRunWindow` inherited, diagnostics rooted at `fn:<name>`): today a broken body inside a `call` target validates clean and fails at runtime, and the editor's whole promise is to catch that while authoring. Measured: none of the four shipped scripts uses `functions:` at all, so the legacy golden re-baselines with *added* cases and *no changed* ones; if any case changes instead of being added, stop and report. Codes from B1: `dangling_goto` (label absent from **this list and every enclosing list up to the script root**, matching `engine.go:101-118`'s local-first-then-propagate search; a top-level label is therefore always a legal target from inside a `loop`/`if_found`), `duplicate_label` (same list), `goto_into_disabled`, `missing_image` (`os.Stat` of `filepath.Join(baseDir, ref)` after a containment check; `baseDir` = `filepath.Dir(scriptPath)`, the same rule `LoadScript` returns at `scripts.go:250`), `scale_no_ref`, `scale_out_of_band` (**PlausibleScale band**), `scale_too_small` (rendered width < `MinTemplateWidth`, Info), `empty_branch`, `no_terminator`, `disabled_step` (Info), `x11_only`, `unresolved_template`<br>`func Check(src []byte, baseDir string) (Script, []Diagnostic, error)` — decode (via `Source`) + `Validate` + `Lint` + `strictKeys`<br>**`{{` rule**: any value containing `{{` is never a `bad_*`/`missing_image` **error**: it is `unresolved_template` (Info) if `Interpolable()[field]` is true, else `uninterpolable` (Error, the engine will fail to decode it). `Interpolate` leaves unknown names verbatim (`eval.go:19-21`), so `duration: "${t}"` is unknowable at authoring time | B2, B3, A8 | one table test per code, each with an `${}` variant; the four `automations/*.yaml` produce **zero errors** and an exactly-asserted warning set |
| `pkg/autodsl/scalecheck.go` | create | `type ScaleVerdict struct{ScaleRef, NaturalW, CaptureW, RenderedW int; Factor float64; Band string /*ok \| out \| unknown */; Reason string}`<br>`func CheckScale(scaleRef, naturalW, captureW int) ScaleVerdict` — the arithmetic of `(*ExecContext).templateScale` (`actions.go:1302`): `scaleRef<=0 \|\| captureW<=0` ⇒ `unknown`; factor outside `PlausibleScale*` ⇒ `out` (that is what makes the step fail at runtime); plus `finder.checkScale`'s wider `[1/MaxScaleFactor, MaxScaleFactor]` (`finder.go:196`, the same band re-checked in `scaleImage` at `finder.go:226`) reported in `Reason` when it is the *outer* band that is violated | A3, B1 | `TestCheckScaleAgreesWithEngine`: for a table of (scaleRef, captureW) pairs, `Band=="out"` ⇔ `templateScale` returns a permanent error; and `Band!="out"` ⇔ `finder.checkScale` accepts |
| `pkg/autodsl/interp.go` | create | `var interpolable = map[string]bool{…}` (the `eval.go:165-199` list: text, keys, duration, image, timeout, target, command, message, title, output, region, language, model, when, color, window.title, window.class, x, y, x2, y2) + `func Interpolable() map[string]bool` | A8 | A8's ast test asserts equality against `eval.go` |
| `pkg/autodsl/step_fields.go` | create | `func FieldNames() map[string]bool` (from `StepSchema()`)<br>`func FieldsForAction(action string) []FieldSpec`<br>`func FieldKind(wire string, spec FieldSpec) Kind` with `type Kind uint8; const (KindText Kind = iota; KindBool; KindEnum; KindDuration; KindRegion; KindImageRef; KindPath; KindKeyValue; KindStepList; KindWindowSelector)`<br>`func ParseFieldValue(wire string, spec FieldSpec, raw string) (*yaml.Node, []Diagnostic)` — the **only** text→node path in the GUI; integer/float fields accept `${…}` iff `Interpolable()[wire]`, else a hard `uninterpolable` error; empty ⇒ the caller clears the key (**shipped in step 9b as `(*yaml.Node, Diagnostics)`** — `Diagnostics` is the named list type step 8 introduced, assignable both ways; plus two additions the signature could not express: `FieldKindForAction(action, wire, spec)`, because `target`/`output` are aliases whose kind depends on the action, and `DurationParseIsStrict(action, wire)`, because the duration sites differ per action — `ParseFieldValue` has no action, so it refuses every unparseable duration and the GUI may soften it where the engine only ignores it) | A8, B1, B4 | `TestParseFieldValuePerKind`, `TestParseFieldValueRejectsCurlyBracesOnScaleRef` |

### Phase C — `yaml.Node` editing kernel

| File | Action | Concrete signature / schema | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/ref.go` | create | `type Branch uint8; const (BranchSteps Branch = iota; BranchElse)` · `type Hop` · `type Ref` (as §5-D2)<br>`func (r Ref) Equal(o Ref) bool` · `IsZero()` · `Depth()` · `String()` · `Parent() (Ref, bool)` · `Child(i int, b Branch) Ref` · `MarshalText()/UnmarshalText()`<br>`func ParseRef(s string) (Ref, error)`<br>`func Walk(s Script, fn func(Ref, Step))` — **iterates `Functions` in sorted key order** (a Go map, so unsorted `Walk` would make `Align`/`Rows` non-deterministic)<br>`func Flatten(s Script) []Ref` · `func Resolve(s Script, r Ref) (Step, bool)` · `func Align(old, new Script, r Ref) Ref` | B1 | `TestWalkIsDeterministicFlatten` (100 runs, one order), `TestRefStringRoundTrips`, `TestAlign` (insert/delete/move/no-op/ambiguous-twins), nesting through `else`, function-rooted refs |
| `pkg/autodsl/source.go` | create — **DONE in step 8b; this row now records the shipped API** | `func Parse(src []byte) (*Source, Diagnostics, error)` (three returns: a fatal `multi_document` diag *and* an error, because the caller must not save what it cannot write back; `yaml.Decoder` in a loop — measured: `Unmarshal` into a Node keeps document 1 and returns nil error; a comment-only file is refused too, its text is unreachable from any node)<br>`func (s *Source) Decode() (Script, Diagnostics)` — always `doc.Content[0].Decode(&script)`; `*yaml.TypeError` → one `type_error` diag per message **and the partial Script is returned**; emits `duplicate_key` (a duplicate key gives nil error on both decode paths, so only the node walk can see it) and the fully positioned `StrictKeys` set (`unknown_key`/`ignored_field`/`alias_conflict` with `Ref`/`ListIndex`/`Context`/`Line`/`Column` and `Path` already prefixed — do not prefix twice); rebuilds the index, which is the only Ref→node map<br>`StepNode(r) (*yaml.Node, error)` (`AliasNode` ⇒ error `alias_step_readonly`) · `IsAliasStep(r) bool` · `FieldNode(r, wire) *yaml.Node` · `FieldLine(r, wire) int` · `LineOf(r) int`<br>`SetField(r, wire, v) error` (replace in place; **append** when absent; never reorder) · `ClearField(r, wire) error` (absent key ⇒ error)<br>`InsertStep(parent Ref, at int, action string) (Ref, error)` — `parent` names the OWNING step, the child goes in its `steps` (`Ref{}` ⇒ root, `Ref{Fn:x}` ⇒ that function's list); `InsertStepIn(parent, BranchElse, …)` for the else branch — one signature cannot express which list an owner's child belongs to<br>`DeleteStep(r) error` · `MoveStep(from, to Ref) error` (`to` = target step, appends at the end of its `steps`) · `MoveStepIn(from, to, Branch)` · `ReorderStep(from, to Ref) error` (same-list repositioning for the sequence pane's ▲▼; cross-list is refused with a message pointing at `MoveStep`) · `Encode() ([]byte, error)` (`SetIndent` sniffed from the input, clamped [2,9], default 2) · `Indent() int` | C1 | the plan's six tests plus `TestMultiDocumentIsRefused`, `TestEmptyFileIsRefused`, `TestAliasStepIsReadOnly`, `TestSetFieldNeverReordersKeys`, `TestAppendKeyGoesLast`, `TestTypeErrorIsReportedNotSwallowed`, `TestDuplicateKeyFoundByNodeWalk`, `TestUnknownKeyGetsRefAndLine`, `TestFlowAndBlockSequencesBothAcceptAnInsert`, `TestDeleteLastStepKeepsFileLoadable`, `TestMoveIntoOwnChildRefused`, `TestIndexIsRebuiltAfterStructuralEdit`, `TestLineOfMatchesTheFile`, `TestIndentWidthIsPreserved`, `TestWalkCoversFunctionsIndex` — all green, and `TestNoOpEditKeepsCommentsAndKeyOrder` reports **0 lost comment lines, key order held, `Decode` deep-equal** for all four shipped scripts |
| `pkg/autodsl/testdata/commented_script.yaml` | create | a fixture in the shape yaml.v3 emits (2-space indent, no inline-comment padding) plus a header comment block, a nested `loop.steps`, an `else:`, one `similarty:` typo, one `enabled: false`, one anchor+alias pair, one flow sequence | — | used by the tests above so they never depend on operator files |
| `pkg/autodsl/roundtrip_test.go` | create | `func TestNoOpEncodeIsByteIdenticalOnCanonicalFixture`<br>`func TestNoOpEditKeepsCommentsAndKeyOrder(t *testing.T)` — over `testdata/*` **and, when present, `../../automations/*.yaml`**: every comment line of the input appears in the output; each mapping's key order is unchanged; `yaml.Unmarshal(before,&Script) == yaml.Unmarshal(after,&Script)`<br>`func TestShippedScriptsMarshalUnchanged` — the invariant `types.go:74` *claims* by citing `TestExampleScriptRoundTripsUnchanged`, a test that does not exist in `manager_test.go` | C2 | green for all four real scripts |

### Phase D — `enabled` in the engine (the only behaviour change to zen-cap)

| File | Action | Signature / schema | Depends | Done when |
|---|---|---|---|---|
| `pkg/autodsl/types.go` | modify | `Enabled *bool \`json:"enabled,omitempty" yaml:"enabled,omitempty"\`` + `func (s Step) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }` — **defined in `autodsl`, never in `pkg/automation`**: with `type Step = autodsl.Step`, Go rejects "cannot define new methods on non-local type" (this is exactly why `matchThreshold` had to be exported in step 3), doc comment naming `engine.go:183` as the executor | A3, B5 | `TestShippedScriptsMarshalUnchanged` green (nil ⇒ omitted) |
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
| `cmd/autopad/main.go` | create | flags `--dir --file --config --theme --selftest --version` (`--version` reads
`runtime/debug.ReadBuildInfo()`: `gioui.org` v0.10.1 ships **no Go files at the module root**, so there is
no `gioui.org.Version` constant to print — measured in step 1).<br>`func main()` → parse flags; if `--selftest`, run `selftest()` and exit; else the shape `gioui.org v0.10.1` actually documents (`app/doc.go:20-56`, `app/window.go:43,722,883,890`, `app/app.go:146`):<br>`go func() { w := new(app.Window); w.Option(app.Title("autopad - <script>"), app.Size(unit.Dp(1280), unit.Dp(800))); for { e := w.Event(); switch e := e.(type) { case app.FrameEvent: … e.Frame(ops) case app.DestroyEvent: … } } }()`<br>`app.Main()`  // main goroutine; without it the process exits or deadlocks on X11<br>There is **no** `app.NewWindow`, no `app.WindowOptions`, no `Aspect` option, and no `w.Events()` channel method in v0.10.1; `app.Events(yield)` (`app/app.go:155`) is for app-level events only.<br>`func selftest() error` — build the model, lay out one frame on the synthetic `gtx` from `ui/gtx_test.go`, print `selftest ok` | E4, F2 | `env -u DISPLAY ./pad.sh run -- --selftest` prints `selftest ok`, exit 0; without the flag it opens exactly one window |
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
| 2 | Prerequisite P1 + P3 only (P2 needs the module, so it runs in step 6): `run.env` — `automations` added to `RUN_WATCH_EXCLUDE_DIR` (the effective fix) plus `RUN_WATCH_EXCLUDE_FILE="*.yaml *.yml"` (the intended rule), and `region` added to `if_found`'s field list in `catalog.go:293-306` | 1 | sourcing `run.env` and rebuilding `zen-run.sh:674-695`'s predicate yields **zero** watched `*.yaml`/`*.yml` while `*.go` is still watched; `if_found`'s doc entry lists `region` (step 5 adds the rest: `language`, `model`, `output`, `target`) |
| 3 | `pkg/autodsl` module + move `types.go` (`mv`, `package autodsl`) + `consts.go` (both scale bands) + root `go.mod` replace; alias shim; rewrite the 3 `matchThreshold` call sites; forward the 8 target-bound consts | — | `go build ./...`, `go vet ./...`, `go test ./pkg/automation/...` green; `grep -rn "plausibleScale\|maxScaleFactor\|matchThreshold" pkg/` shows only `autodsl` hits and `MatchThreshold` call sites |
| 4 | Move the catalog data into `autodsl/catalog.go`; `automation.Catalog()` delegates; capture `CatalogJSON()` into `pkg/autodsl/testdata/catalog.golden.json` as `TestCatalogGoldenJSON`'s baseline; add `catalog_drift_test.go` | 3 | all four `catalog_test.go` tests green; golden matches byte-for-byte; `TestDSLActionSetMatchesDispatcher` proven to fail on a temporary `leafActions` key |
| 5 | `catalog_reads_audit_test.go` (ast) + `interp.go` + fix any documented-field gaps it finds | 3,4 | the audit is green and, when a field is deliberately removed from the catalog, red |
| 6 | Move `target_validate.go` bounds → `autodsl/bounds.go`, `region` syntax → `autodsl/region.go`, `scripts.go` → `autodsl/scripts.go`, then P2 (`manager.go` bounded read via `autodsl.ReadFile` + log, don't `continue` silently), autobox re-pointing; **skip root `go mod tidy`** | 3,4,5 | `TestTargetBoundsMessages`, `TestRegionShorthandsMatchEngine`, `scripts_test.go`, `TestManagerReadIsBounded`, `cd cmd/autobox && go test ./...` all green. Root tidy is expected to fail offline (needs `gopkg.in/yaml.v2`, an unrelated test-only dep absent from the cache) — verify it fails for that reason alone, leave `go.mod`/`go.sum` untouched, and say so |
| 7 | `autodsl/ref.go` + `autodsl/source.go` + `testdata/commented_script.yaml` + `roundtrip_test.go` | 3,4,6 | `TestWalkIsDeterministicFlatten`, `TestMultiDocumentIsRefused`, `TestAliasStepIsReadOnly`, `TestSetFieldNeverReordersKeys`, `TestFlowAndBlockSequencesBothAcceptAnInsert`, `TestNoOpEncodeIsByteIdenticalOnCanonicalFixture`, `TestNoOpEditKeepsCommentsAndKeyOrder` (incl. the four real scripts) |
| 8 | `diag.go` + `validate.go` (legacy message parity) + `keys.go`; `automation.Validate*` delegates | 4,5,7 | `TestValidationMessagesAreLegacy`, `TestValidateSteps`, `TestValidateScriptRefusesTargetBounds` green; `automation-list` output byte-comparable to step 6's |
| 9 | `lint.go` + `scalecheck.go` + `step_fields.go` + `interp.go` (`Interpolable()`) + `MinTemplateWidth` + **function-body validation** | 5,6,8b | one table test per code (each with its `${}` variant), `TestCheckScaleAgreesWithEngine`, `TestShippedScriptsHaveNoErrors`, `TestParseFieldValuePerKind`, `TestInterpolableMatchesEval` now compares `autodsl.Interpolable()` against `eval.go`, `TestValidateScriptWalksFunctions` green + the legacy golden re-baselined with the new function cases |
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

### 9.1 Execution-order amendment (applies to steps 7–9)

Sequencing revealed a genuine cycle in the original ordering: `diag.go`'s `Diagnostic.Ref` needs
`ref.go`, `source.go`'s `Parse` returns `[]Diagnostic`, and `lint.Check(src, baseDir)` needs `Source` to
attach line numbers. Steps 7–9 therefore run as:

| # | Runs as | Needs | Acceptance |
|---|---|---|---|
| 7 | `autodsl/ref.go` + its tests only (`Ref`, `Walk`, `Flatten`, `Resolve`, `Align`) — no diagnostics dependency | types (`pkg/autodsl/types.go`) | `TestWalkIsDeterministicFlatten`, `TestRefStringRoundTrips`, `TestAlign` |
| 8 | `diag.go` + `validate.go` + `keys.go`; `automation.Validate*` delegates. `strictKeys` takes a `*yaml.Node` **parameter**, so it needs no `Source` | 7 | `TestValidationMessagesAreLegacy`, `TestValidateSteps`, `TestTypoIsReportedWithSuggestion` |
| 8b | `source.go` + `testdata/commented_script.yaml` + `roundtrip_test.go` (this is where `multi_document`, `alias_step_readonly`, `TypeError`, flow-vs-block-style and the one-line-diff tests live) | 8 | every `Source` test listed in Phase C, `TestNoOpEncodeIsByteIdenticalOnCanonicalFixture`, `TestNoOpEditKeepsCommentsAndKeyOrder` |
| 9 | `lint.go` + `scalecheck.go` + `step_fields.go` + `Check()` (`Check` = `Parse`+`Decode`+`Validate`+`strictKeys`+`Lint`) | 8b | per-code table tests with `${}` variants, `TestCheckScaleAgreesWithEngine`, `TestShippedScriptsHaveNoErrors` |

Steps 10–21 run as written. Step 5's ast audit runs *after* P3 was already fixed in step 2, so its
acceptance is explicitly red/green: delete one documented field, watch it fail, restore.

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
| F10 | Selection lands on the wrong row after an agent rewrite (identical sibling steps) | `Align`'s explicit tie-break: |index distance| then input order; and `Reload` clears the undo stack rather than reusing stale Refs | `TestAlignInsertDeleteMoveNoOpAmbiguousTwins`, `TestReloadClearsUndoAndReanchors` |
| F11 | Undo applies to a step that no longer exists | `Op` holds a `Ref`; `Document.Reload` ⇒ `ops.Clear()`; the stack is bounded at 200 | `TestReloadClearsUndoAndReanchors`, `TestStackIsBounded` |
| F12 | `Flatten`/`Walk`/selection non-deterministic because `Functions` is a Go map | `autodsl.Walk` iterates `Functions` in sorted key order | `TestWalkIsDeterministicFlatten` |
| F13 | `goto` names a label that does not exist | `dangling_goto` (error) computed over **this list + every enclosing list to the root**, matching `engine.go:101-118` | `TestLintDanglingGoto`, whose fixture is `AUTOMATION_API.md:921-945`'s nested example (a nested `goto` to a top-level label is legal and must **not** fire) |
| F14 | `goto` into a **disabled** label silently resumes at the next step, and the trace records it as a success (as it already does for `when`) | `goto_into_disabled` warning in the lint; D4 documents the trace behaviour instead of pretending it was fixed | `TestGotoIntoDisabledWarns`, `TestDisabledStepStillResolvesGotoLabel` |
| F15 | The lint disagrees with the engine about scale (two bands: 0.4–2.5 vs 0.25–4.0) | `consts.PlausibleScaleMin/Max` + `MaxScaleFactor`; `CheckScale` quotes the plausible band and mentions the outer one in `Reason`; autobox's copies removed | `TestCheckScaleAgreesWithEngine` |
| F16 | The lint (or a widget) treats `${var}` as a literal, or promises interpolation where the engine has none | `autodsl.Interpolable()` (ast-checked against `eval.go:165-199`); `uninterpolable` error on `scale_ref: "${w}"`; `unresolved_template` info where it is legal | `TestInterpolableMatchesEval`, `TestParseFieldValueRejectsCurlyBracesOnScaleRef` |
| F17 | `missing_image`/`bad_duration`/`bad_region` false-fire on dynamic values | the `{{` rule in `lint.go` (never an error when the field is interpolable) | per-code `${}` variants |
| F18 | A region the engine will reject costs a whole poll timeout | `ParseRegionSyntax` + `bad_region`; scope is syntax + non-positive extent only; intersection/clamping is **not** lintable (needs the runtime capture, `finder.go:826`) and says so in `Hint`; shorthands resolve against the client area in a window-scoped run (`AUTOMATION_API.md:315`) — stated in the field description the inspector prints | `TestRegionShorthandsMatchEngine`, `TestBadRegionHintMentionsRuntimeScope` |
| F19 | A wrong `region`/path/name escapes the automation dir | `InspectTemplate` containment check before any read; `Lint`'s `missing_image` stats only inside `baseDir` | `TestTemplateOutsideDirIsNotRead` |
| F20 | `vfb_width: 99999` typed into the GUI | `ui/scriptmeta.go` validates with `autodsl.ValidateTargetBounds` and blocks the commit | `TestTargetFieldEditorsRejectOutOfRange` |
| F21 | A disabled step that only *looks* disabled (a comment convention) | `Step.IsEnabled()` honoured at `engine.go:183` | `TestDisabledStepIsNotExecuted` |
| F22 | Half-typed text committed; caret stolen by a re-check; source pane rewritten under the user | `fieldEditors` rebuilt only on `sel` change; commit on Enter/focus-out; `sourcePane.shownHash` | `TestEditorsRebuildOnlyOnSelectionChange`, `TestSourcePaneDoesNotRebuildOnKeystroke` |
| F23 | An enum menu clipped by its pane, or the page jumping when it opens | `selects.Layer` wraps the frame in `App.Layout`; `InLayer(&a.popups)` on every select | `TestEverySelectIsInLayer` (planned `TestAppWrapsPopups`: v0.2.1 `selects.Layer` has no `Layout`, so what the frame owns is "every select is built `.InLayer(&u.popups)`") |
| F24 | Invisible text on a host without the Go font collection | `text.NewShaper(text.WithCollection(gofont.Collection()))` in `ui/theme.go` | `TestShaperIsInstalled` (assert `th.Shaper != nil` and that a laid-out label reports non-zero width in `testGtx`) |
| F25 | A colour literal outside `theme.go` (the dark-mode bug class) | grep-based `TestNoColourLiteralsOutsideTheme` with a brand-colour allow-list | step 15 |
| F26 | autopad built against cgo/FFmpeg and dying at exec | module topology + `TestAutopadImportsOnlyAllowedModules` + `pad.sh`'s `ldd \| grep -c libav` check | steps 1, 12 |
| F27 | A root `go test ./...` from `pad.sh` fighting over the real pointer (AGENTS.md) | `pad.sh test` runs the root set `-p 1` with `env -u DISPLAY` for the headless packages and names the display it used | step 21 output |
| F28 | `pkg/autodsl`'s own tests silently never run (nested module ∉ root `./...`) | `pad.sh test` runs all three sets explicitly | step 21 |
| F29 | An action in the engine but invisible to the palette | `TestDSLActionSetMatchesDispatcher` (both directions) + `TestPaletteGroupsCoverCatalog` | steps 4, 17 |
| F30 | A field the engine reads but the catalog omits → the GUI cannot set it, and the lint calls it `ignored_field` | `TestCatalogDocumentsEveryFieldTheActionReads` (ast audit), P3 | step 5 |
| F31 | A `*yaml.TypeError` treated as fatal blanks the editor | `Source.Decode` inspects `*yaml.TypeError`, keeps the partial `Script`, emits per-line diagnostics | `TestTypeErrorIsReportedNotSwallowed` |
| F32 | A stale `.tmp` left in `automations/` after a crash | `.<stem>.yaml.autopad-tmp` name + `os.Remove` on every failure path | `TestSaveRemovesTmpOnFailure` (planned `TestStaleTmpIsRemovedOnFailure`) |
| F33 | `build.sh` blocked by a lint-fixture failure (a test inside `set -e`) | autodsl tests are in `pad.sh test`, not `build.sh` | step 21 |
| F34 | A new autopad test popping a window on the operator's `:0` | logic lives in `project`/`autodsl`; `ui` tests use `testGtx()`; `--selftest` opens no window; `pad.sh test` unsets `DISPLAY` | `TestLayoutEmptyState` (planned `TestLayoutEmptyDocument`) |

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
* A `go vet ./...` run in the root module reports one **pre-existing**, unrelated warning
  (`pkg/target/vnc.go:62`: `address format "%s:%d" does not work with IPv6`). It is the baseline; a step is
  green when it adds no *new* warning.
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
| 8 | `${}` is not interpolable on `scale_ref`/`count`/`offset_*`/`tolerance`/`chunk_runes` ✓ (`eval.go:165-199`) | **Folded in** — `autodsl.Interpolable()` + `uninterpolable` (D6, F16) |
| 9 | Lint false-positives on dynamic values; unknown `${x}` survives interpolation (`eval.go:19-21`) ✓ | **Folded in** — the `{{` rule in `lint.go` (F17) |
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

## 13. Resolved decisions (were open questions; operator answered 2026-12-08)

1. **Default theme: `light`.** `ui/theme.go:DefaultTheme = "light"`, matching the Actiona screenshot.
   A dark palette still ships in the registry and is switchable from the toolbar and the config file;
   `TestEveryPaletteReads` covers both.
2. **`enabled` is accepted on both transports.** Because Phase D puts `Enabled` on `autodsl.Step` and in
   `commonFields`, `POST /automation/run` / `/automation/exec` honour `enabled: false` and
   `GET /automation/actions` advertises it. `AUTOMATION_API.md` documents it once (§6, after
   `### Conditional Execution (when filter)`) with a sentence saying it applies to YAML **and** HTTP, and
   `ZEN_CAP_SERVER_API.md` gets the same one line. No separate flag, no deny-list entry: a disabled step
   touches nothing, so it needs no gate that an enabled step does not already pass.

## 14. What the operator should try first (written after step 21; needs a window)

`./pad.sh run` is the operator's verb — an agent never runs it (F34). Each item below names what to
click and what the correct answer looks like, so a wrong answer is a bug report and not a mystery. The
shell checks are the ones this step ran; the numbers are `autodsl.CheckScale(682|1200|2000, 112, 372)`
and `autodsl.Parse(...).ReflowNotes()` on the real files, measured while writing this section.

1. **Open `Auto_Save_Shopee.yaml`** from the toolbar's script select. Read the header comment block: it
   is the `scale_ref` calibration essay, and it is *still there* — the point of D3 is that this file's
   prose survives an edit.
2. **The first-save notice.** Change one field (say `confidence` on the `find_image` step) and press
   `Ctrl+S`. The dialog should say *"inline-comment padding will collapse to a single space on save"* —
   that is what `ReflowNotes()` measures for this file and for `Auto_Slide_Daily_Shopee.yaml`;
   `Image_Clicker_Example.yaml` adds *"1 blank line(s) will be dropped"*, and `Example_Reward_Clicker.yaml`
   (a 4-space file, written by `yaml.Marshal`) says nothing, because `Encode` sniffs and keeps the width.
   Accept once: the diff is the line you touched plus the padding, and the comments survive.
3. **Add a `find_image` step.** Select a row, click `find_image` in the palette (group *vision*): the new
   step lands after the selection, the inspector lists every documented field whether or not the step sets
   it, and each row's subtitle is the catalog's own description. `click` carries the **moves the pointer**
   chip in the palette; `find_image` does not — it reads pixels and touches nothing.
4. **The scale card, in and out of the band.** With the new step selected, set `image:` to
   `templates/save_december_crop.png`, `scale_ref` to `682`, and the card's *capture width* field to `372`:
   it reads **`×0.545 → 61 px · ok`** (AGENTS.md's numbers, and `TestScaleCardDocumentedNumbers`). Now type
   `1200`: **`×0.310 → 35 px · out`**, the reason naming the step band (`templateScale` fails the step on
   every frame). Type `2000`: **`×0.186 → 21 px · out`** and the reason adds the outer resample band
   (`finder.checkScale` would refuse the resample too) — the two bands, in one sentence, because both are
   true of that number. Clear `scale_ref` and the card says the engine matches at 1:1 — a *fact*, not a
   verdict.
5. **The typo that today runs silently.** Add `similarty: 0.8` to a `find_image` step **with a text
   editor** (v1's form edits an unknown key's *value*, not its *name*), then let the editor poll notice
   the file: on a clean document it reloads and says *"the file changed on disk; reloaded (undo cleared)"*.
   The row now carries a red **unknown key** chip, the Problems dock says `did you mean "similarity"?`, and
   `Ctrl+S` refuses: *"refusing to save …: 1 error diagnostic(s), first is "unknown_key" at steps[N]"* —
   the F1 bug class, which today costs a run at the 0.90 default with no message. Fix it in the GUI: clear
   the typo'd row's value (empty text clears the key) and type the number into the `similarity` row below.
6. **The checkbox is a field.** Untick a step, save, and `git diff -- automations/Auto_Save_Shopee.yaml` —
   one `enabled: false` line (plus the padding reflow, if this was the file's first save). Tick it again:
   the write is `enabled: true`, **not** a key removal — deliberate, `ops.go:367` says so (the engine treats
   `true` and absent alike; the *undo* is what removes the key: `Ctrl+Z` right after a tick clears
   `enabled` entirely, `toggleOp.Undo` → `ClearField`). Then read `pkg/automation/engine.go:190`: a skipped
   step is recorded as a **success** in the trace — the thing F14 says this plan does not change.
7. **Ctrl+Alt+S.** The source dock opens showing the exact bytes `Save` would write, with the diagnostic
   line numbers pointing into *those* bytes (they are post-reflow, which is why the pane mirrors
   `Encode()` and not the file). It stays open across restarts: the flag is in
   `~/.config/autopad/config.json`.
8. **Save, and prove the service did not move.** Before the save:
   `stat -c '%y %n' zen-cap; pgrep -af 'zen-cap service'` (measured here: `2026-12-09 06:33:53 … zen-cap`,
   pid `1546200`). Save the script. Run it again: the pid is the same and the mtime is the watcher's last
   *code* rebuild — `automations/` is excluded from the watcher (P1, `run.env:36`), so `Ctrl+S` cannot
   bounce the operator's live service. By contrast, touching a file under `pkg/autodsl/` **should** move
   it, about six seconds later — that is the same watcher doing its job on what is, in fact, zen-cap code.
