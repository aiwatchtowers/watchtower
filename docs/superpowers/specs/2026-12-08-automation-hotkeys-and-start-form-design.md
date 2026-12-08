# Automations: a hotkey per automation and a start form (Mac and iPhone)

**Target:** board #2683 (group #2682). **Plan approved in:** ask #2163.
**Feature note:** `docs/features/automations.md` (updated by Task 9). **Contracts:** `docs/inventory/automations.md` AUTO-06, AUTO-09 (amended, see "Guard tests").

## Goal

1. The owner binds a global hotkey to any automation on the Mac. Pressing it from any app starts that automation the way the ⌃⌘R palette does.
2. A recipe may declare a **start form** (`inputs:` in its frontmatter). Every manual run, on the Mac and on the iPhone, first shows the form as a popup. The values reach the script as `trigger.input`. The owner gets the form by asking the authoring chat for one ("I need a start form with a project picker and a note"), and the chat writes the `inputs:` block.

## Decisions

- D1 One plan for hotkeys and the start form; the form ships on the Mac and the iPhone together — ask #2163.
- D2 A hotkey is a Mac setting stored per automation, not in the recipe; it is outside `approval_hash` — conversation (proposal accepted in ask #2163).
- D3 Hotkeys are global (Carbon `RegisterEventHotKey`, no Accessibility permission) — conversation (ask #2163).
- D4 The form schema lives in the recipe's frontmatter (`inputs:`), is part of `approval_hash`; the values are not — ask #2163.
- D5 A run with input is never coalesced with another run — ask #2163.
- D6 Schedule, event and sync runs use the fields' defaults; a `required` field without a `default` on such a recipe is a parse error — ask #2163.
- D7 The Inbox card's Run Now (Mac and iPhone) shows the same form — pending ask #2166 (recommended option written here; the alternative is "defaults, refused without one").
- D8 A rerun shows the form prefilled with the original run's values — pending ask #2166 (alternative: rerun without a form).
- D9 The editor's Dry run shows the same form when the recipe has inputs — follows from D1's "every manual run".
- D10 A new form is prefilled with the newest run's values (read from `automation_runs.input_json`, so it survives a restart), falling back to defaults — pending ask #2166 (alternative: always defaults).
- D11 A hotkey is any combo with at least one of ⌘ ⌃ ⌥ plus a non-modifier key; only combos the app itself uses are refused — pending ask #2166 (alternative: at least two modifiers).
- D13 Style-guide exception: the start form is a floating panel with up to 10 fields, while the guide allows a sheet only for "a one-field form" — the owner approves this exception in this spec's review (reason in 3.1).
- D12 A run that reaches the daemon without input on a recipe whose required field has no default ends `failed`/`input` before the script; every manual entry point refuses it earlier — closes the gap D6 leaves for manual and reply runs.

## 1. The recipe: `inputs:`

```yaml
inputs:
  - key: project          # ^[a-z][a-z0-9_]{0,31}$, unique
    label: Project        # 1–60 chars
    type: select          # text | textarea | select | toggle | number
    options: [WT, OPS]    # select only: 1–20 options, each 1–80 chars, unique
    default: WT           # optional; must fit the type (and be one of options)
    required: true        # optional, default false
  - key: note
    label: Note
    type: textarea
  - key: dry
    label: Only draft, do not send
    type: toggle
    default: true
  - key: days
    label: Days back
    type: number
    min: 1                # number only, optional
    max: 90
    default: 7
```

- At most 10 fields; built-in recipes declare none. `text` is one line, `textarea` keeps newlines; both at most 4 KiB (UTF-8 bytes). `number` is a JSON number (int or float, finite). `toggle` is a boolean, its implicit default `false`.
- A `toggle` cannot be `required` (parse error: it always has a value).
- Unknown keys inside a field are parse errors, as for every other frontmatter mapping (`mappingFields`).
- D6: on a recipe whose trigger is `schedule`, `event` or `sync`, a `required` field without `default` is a parse error ("a scheduled run has no one to fill <key>; give it a default").
- `approval_hash` (D4): the canonical JSON gains `"inputs":[…]` (fields in recipe order, each with its keys in a fixed order, absent optional keys omitted) **only when the recipe has inputs**, after `artifacts`, following the `artifacts` pattern — every existing recipe keeps its hash. `ApprovalFields` gains `inputs`, so the confirm sheet's Changed block lists a form change.
- The indexer writes the normalised schema to a new column `automations.inputs_json` (`'[]'` when none). The Desktop and the hub read this column; nobody parses YAML a second time.

## 2. The run: `input`

- New column `automation_runs.input_json TEXT NULL` (one migration, the next free number when the branch is cut and rechecked before the merge into main — 00218 today; with `automations.inputs_json TEXT NOT NULL DEFAULT '[]'`; mirrored in `schema.sql`, the schema golden and `TestDatabase+Schema.swift`).
- `NULL` = no values were given (schedule, event, sync, reply, an old client). Otherwise a JSON object `{key: value}`, at most 16 KiB.
- **One validator** in Go, `automations.ValidateInput(schema, raw) (normalised, error)`: refuses unknown keys, wrong types, a select value outside `options`, a number outside `min`/`max`, an over-long string, a missing `required` field; fills absent keys with their default. Callers: CLI `run --input`, CLI `dry-run --input`, the hub's `automation_run` handler, and the executor at claim time.
- **Missing input (D12).** `NULL` input is completed with defaults; when a `required` field has no default, nothing can complete it:
  - CLI `run` without `--input` on such a recipe runs the validator on `{}`, exits non-zero with "<name> needs its start form: <label>" and queues nothing (agent callers included).
  - The hub handler and the tower's Inbox RunNow do the same before enqueueing.
  - A reply run (`trigger='reply'`, queued by an Inbox Reply press without a form) and any `NULL` row that still reaches the executor end `failed` with error_kind `input` and the same message at claim, before the script and before any token is spent.
- **Executor:** `triggerInfo` builds `trigger.input` from the run row: the validated values, or the defaults when `input_json` is `NULL`. `trigger.input` exists only when the recipe has inputs (`TestSandbox_TriggerIsReadOnly` gains the key, frozen like the rest). It validates against the **snapshot's** schema at claim: a mismatch (the recipe changed between queue and claim) ends the run `failed` with error_kind `input` and "the start form changed after this run was queued; run it again", before the script starts and before any token is spent.
- **Enqueue (D5):** `EnqueueRequest` gains `InputJSON *string`. A request with input is never coalesced (the same exemption as `TriggerReply`); concurrency still caps how many run at once, the rest wait `queued`.
- **Rerun (D8):** `run --rerun-of R --input J` queues with `J` — an explicit `--input` always wins. `run --rerun-of R` without `--input` (CLI, agents) copies R's `input_json`. The Desktop's Rerun on a recipe with inputs opens the form prefilled from R's values (filtered by the prefill rule below) and sends both flags; on a recipe without inputs it is unchanged. The claim-time check covers a recipe changed since.
- **Prefill rule** (D8, D10), one pure function `StartFormPrefill.values(schema:, from:)` in WatchtowerCore, also used by the phone through the Kit's copy of the same rule: start from each field's default; take a remembered value only when its key is still in the form and it still fits the field (type, a select value still in `options`, a number inside `min`/`max`, a string within 4 KiB); drop every other remembered key. A prefilled form is therefore always valid except for a required field that has neither a fitting remembered value nor a default.
- **CLI:** `automations run <id> --input '<json>'` and `dry-run … --input '<json>'`. Invalid input exits non-zero with the validator's message and queues nothing. `run --json` keys are unchanged. `show --json` gains `inputs` (array, `[]` when none; additive). `runs --json` gains `input` (object or `null`; additive). Agent markers: `run` stays open (D24); input from an agent is data like any other `run` argument — the recipe's manifest bounds what the run can do, and nothing in the input widens it.
- Input is owner-typed data that ends up in `llm()` prompts. It is not a new injection surface beyond what the owner can already put in the recipe; it is never written to the knowledge index or to any table other than the run row and its journal.

## 3. The Mac

### 3.1 The start form panel

- **Why a floating panel, not a `PanelSplit` side panel:** the style guide allows a sheet for a short blocking flow — a confirmation or a one-field form; a form of up to 10 fields is an exception, D13. The start form is that: it replaces today's confirm dialog and must appear over any app when a hotkey is pressed, where no Watchtower window exists to host a side panel. It holds at most 10 fields and nothing to browse.
- **Mockup:** [`docs/design/mockups/automation-start-form/index.html`](../../design/mockups/automation-start-form/index.html) — the Mac panel (light and dark, with an inline error) and the iPhone sheet. Before merge the panel and the card's Hotkey row are registered in `DesignShotCatalog` on fixture data and their shots go to the owner as a review ask (T5, T6); the iPhone sheet's shots come from `make mobile-shots` (T9).
- `AutomationStartFormPanel`: an `NSPanel` (`.nonactivatingPanel`, floating, centred on the active screen, Spotlight-like) holding a SwiftUI form built from `inputs_json`, design kit components only. Title = the automation's name; under it the description's first paragraph (the text today's confirm dialog shows). Buttons **Cancel** (Esc) and **Run** (↩; ⌘↩ inside a textarea). Run stays disabled while a required field is empty; the CLI validator is still the judge and its message is shown inline under the form.
- **One gate for every manual path.** A new `AutomationRunLauncher` (WatchtowerCore + an App-side presenter) wraps `AutomationsCLI.run`. `QuickRunCenter.launch` (palette, tray, hotkey) and `AutomationsViewModel.runNow` (card Run now, workbench ⚡ menu, Inbox Run Now) call it instead of `cli.run`. For a recipe with inputs it shows the panel and runs `automations run <id> --input <json> --json` on Run; without inputs it behaves exactly as today (same args — the existing run-args tests stay as they are).
- **Confirm:** for a `confirm: true` recipe with inputs, the form is the confirmation (one step, not a dialog then a form). Without inputs, today's dialog/alert stays.
- **Editor Dry run (D9):** the same panel, then `dry-run --input`.
- Cancel or quitting the app drops the typed values; nothing is queued. Prefill follows D10 (the newest run's `input_json`, else defaults); a rerun follows D8.

### 3.2 Hotkeys

- **Storage:** `UserDefaults` key `automations.hotkeys`, a map `<database path>|<automation id>` → `{keyCode, modifiers}` (the same keying as `AutomationFailureWatch`). Entries of automations whose row is gone are pruned on the next read of `AutomationQueries.allIDs` (same rule as the failure state).
- **Recorder:** a "Hotkey" row on the automation card: **Record** captures the next key press through a *local* `NSEvent` monitor (no TCC), **Clear** removes it. A combo follows D11. Refused at record time with a message: a combo another automation holds ("Already runs <name>"), ⌃⌥D (Quick Capture), ⌃⌘R (Run Automation…), ⌥⌘0 and the app's other menu shortcuts (`KeyboardShortcutsView`'s list).
- **Registry:** `GlobalHotKey` becomes one shared Carbon dispatcher (`GlobalHotKeyCenter`): one application event handler, one signature, a distinct `EventHotKeyID.id` per binding, dispatch by id. Quick Capture's ⌃⌥D becomes one of its bindings (same behaviour). `AutomationHotKeys` keeps the bindings in step with the map and the database on every `AutomationsViewModel` read and on `UserDefaults` change.
- **Press:** brings nothing forward by itself; it calls `QuickRunCenter.activate(row, origin: .hotkey)` — the palette's rules: a runnable row runs (through the form when it has inputs, which comes up over the current app), a dimmed one (unconfirmed, disabled, unreadable) opens its card in the main window, an active run opens the run. The finish notice fires as for palette runs.
- **Taken by another app:** `RegisterEventHotKey` fails → the card's Hotkey row says "Taken by another app — pick another" and the binding stays stored but inactive; it is retried at the next launch.

## 4. The iPhone

- **Slice:** `workbenchAutomation` (`internal/hub/slices/sources/workbench.go`) gains `inputs` (the `inputs_json` array, `[]` when none); `WorkbenchAutomation` in the Kit decodes it with a default of `[]`, so an older replica still decodes.
- **Form:** `WorkbenchAutomationsView` opens a sheet built from `inputs` before sending `automation_run`; a recipe without inputs is unchanged (same action, same params — existing wiring tests stay). The sheet is the confirmation for a `confirm: true` recipe with inputs (sends `confirmed: true`).
- **Wire:** `AutomationRunParams` gains `input` (object, omitted when absent). The hub handler `applyAutomationRun` validates it with `ValidateInput` and enqueues with it; for a recipe with inputs it does **not** return the already-active run (D5), it queues a new one. A recipe with inputs reached **without** `input` (an old phone) runs with defaults, or is refused when a required field has no default: "Update Watchtower on the iPhone to fill this automation's form".
- **Offline:** the action waits in the phone's pending actions with its input, as every action does; it is validated when the hub applies it, so a recipe changed meanwhile is refused with the validator's message and the card shows it.
- **Inbox Run Now (D7):** the Inbox card's slice entry carries the automation's `inputs` when its action is Run Now; the phone opens the same sheet and sends `inbox_act run_now` with `input`; the tower's `inbox.act` passes it to `queueRun`, which validates it. Without `input` (an old phone) the D12 rule applies: defaults, or refused with "Update Watchtower on the iPhone to fill this automation's form". On the Mac the Inbox menu's Run Now already goes through `AutomationsViewModel.runNow`, so it gets the panel.

## 5. Authoring

- `create-automation` skill (`internal/skills/shipped/create-automation.md`): a section "Start form" — when the owner asks for a form, write `inputs:`; the field types and limits; read values from `trigger.input`; give defaults on scheduled recipes; one example recipe (parsed by `skill_examples_test.go`).
- **Editor form segment:** `RecipeFrontmatter.splice` today drops every key it does not render (it already drops `artifacts`). It now carries `inputs` and `artifacts` through verbatim from the old frontmatter block, so a Form-segment save never loses the start form.

## 6. Failures (each with its test)

| Path | Failure | Behaviour | Test (task) |
|---|---|---|---|
| Form on the Mac | App quits / panel closed while open | Nothing queued; values gone | `AutomationRunLauncherTests.testCancelQueuesNothing` (T5) |
| CLI `run --input` | Invalid value | Non-zero exit, message, no row | `TestAutomationsCLI_RunInputInvalidQueuesNothing` (T3) |
| Queue → claim | Recipe edited in between | Run `failed`/`input` before the script, 0 tokens | `TestExecutor_InputCheckedAgainstSnapshot` (T2) |
| Daemon down | Run queued while the daemon is stopped | Starts when the daemon does (unchanged) | covered by `TestAuto09_RunCommandOnlyQueues` + input round-trip (T3) |
| Daemon crash mid-run | Waiting/running run resumes | Replay rebuilds `trigger.input` from the row | `TestReplay_KeepsTriggerInput` (T2) |
| Two presses with different values | Second press while first queued | Two rows, never merged | `TestRun_InputIsNeverCoalesced` (T1) |
| Hotkey | Combo held by another app | Row says so, binding inactive, retried at launch | `AutomationHotKeysTests.testRegisterFailureIsShown` (T6) |
| Hotkey | Automation deleted | Binding unregistered, entry pruned | `AutomationHotKeysTests.testDeletedAutomationIsPruned` (T6) |
| Hotkey | Automation disabled / unconfirmed | Opens its card | `AutomationHotKeysTests.testDimmedRowOpensCard` (T6) |
| Phone | Old phone, required field without default | Refused, "update" message | `TestAutomationRunWithoutInputNeedsDefaults` (T7) |
| Phone | Offline, recipe changed before apply | Refused with validator message | `TestAutomationRunInputValidatedOnApply` (T7) |
| CLI `run`, no `--input` | Required field without default | Non-zero exit, "needs its start form", no row | `TestAutomationsCLI_RunWithoutInputNeedsRequired` (T3) |
| Reply / stray `NULL` row | Required field without default | `failed`/`input` at claim, 0 tokens | `TestExecutor_NullInputMissingRequiredFails` (T2) |
| Inbox Run Now (tower) | Required field without default, no input | Refused with the update message | `TestInboxRunNowWithoutInputNeedsDefaults` (T7) |
| Inbox Run Now (phone) | Form sent | Run queued with the input | `TestInboxRunNowCarriesInput` (T7), `InboxRunNowFormWiringTests` (T9) |
| Rerun with input (Mac) | Form submitted | `run --rerun-of R --input J`, `J` stored | `AutomationRunLauncherTests.testRerunOpensPrefilledFormAndSendsBothFlags` (T5) |
| CLI rerun | `--rerun-of` with and without `--input` | explicit input wins; else R's copied | `TestAutomationsCLI_RerunInputPrecedence` (T3) |
| Prefill | Form changed since the last run (key removed, option gone, number out of range) | stale values dropped, defaults used | `StartFormPrefillTests` (T4), Kit `StartFormPrefillTests` (T9) |
| Prefill | Newest run's values | form opens with them | `AutomationRunLauncherTests.testFormPrefilledFromNewestRun` (T5) |
| Editor | Form-segment save | `inputs`/`artifacts` kept | `RecipeFrontmatterTests.testSpliceKeepsInputsAndArtifacts` (T8) |

## 7. Writers and races

- `automations.inputs_json`: written only by the indexer, from the recipe file (single writer; a rescan of an edited file replaces it).
- `automation_runs.input_json`: written once, at insert, by `EnqueueAutomationRun` (callers: CLI `run`/`dry-run`, hub handler, tower RunNow with `NULL`). Never updated. No race: each submit is its own row (D5).
- The recipe file vs a queued run: the claim-time check against the snapshot decides; the file never wins over the snapshot.
- `automations.hotkeys` (UserDefaults): written only by the card's recorder on the Mac (and the pruning on read). Two windows recording at once: last write wins; the registry re-syncs on the `UserDefaults` change, and the losing card shows the winner's combo on its next render. Two bindings to the same combo cannot coexist: the recorder refuses a held combo, and the registry, on a map that holds a duplicate (hand-edited defaults), keeps the lowest automation id and reports the other as "Already runs <name>".

## 8. Guard tests

Grep of tests reading the touched code (`recipe.go`, `hash.go`, `sandbox.go`, `executor_run.go`, `automation_runs.go`, `cmd/automations_run.go`, `handlers/automation.go`, `slices/sources/workbench.go`, `AutomationsCLI.swift`, `RecipeFrontmatter.swift`, `GlobalHotKey.swift`):

| Test | Pins | Breaks? | Fix |
|---|---|---|---|
| `TestApprovalHash_GoldenCanonicalBytes` | canonical bytes + hex | No — inputs omitted when absent | add a sibling golden with inputs |
| `TestApprovalFields_OrderAndCanonicalValues` | `ApprovalFields` list | **Yes** | append `inputs` to the expected list (AUTO-06 amended: a form change needs confirmation) |
| `TestApprovalHash_ArtifactsIsHashed` | canonical tail | No | — |
| `TestAuto06_ScheduleBudgetEditNeedsConfirmation` | a case per hashed field | No (passes); gains an `inputs` case | add case |
| `TestRecipe_RejectsUnknownKeyAndBadSlug`, `TestRecipe_FrontmatterShape`, `TestRecipe_ParsesSwiftWrittenFrontmatter` | parser | No | — |
| `TestSandbox_TriggerIsReadOnly` | trigger keys | No for recipes without inputs; gains an inputs case | add case |
| `TestExecutor_EventRunExposesTriggerEvents`, `_NonEventRunHasNoEvents` | trigger | No | — |
| `TestAutomationsCLI_RunJSONKeys` | run keys | No (unchanged) | — |
| `TestAutomationsCLI_ShowJSONKeys` | show keys | **Yes** | add `inputs` (additive, allowed by the CLI rule) |
| `TestAutomationsCLI_RunsStepsOutputsJSONKeys` | runs keys | **Yes** | add `input` |
| `TestAuto09_RunCommandOnlyQueues` | run only queues | No | — |
| `TestRun_CoalescesSecondTrigger`, `TestRun_ReplyIsNeverCoalesced` | coalescing | No | add `TestRun_InputIsNeverCoalesced`; AUTO-09 text amended ("except a Reply press or a run with input") |
| `TestSchemaDrift_*`, `TestSchemaGolden`, `TestDesktopTestSchema`, `TestAllTablesExist` | schema | Regenerated with `-update` | — |
| `TestARunningRecipeAnswersWithItsRun` | hub returns active run | No — recipe without inputs | add the inputs counterpart |
| `TestARunnableRecipeRunsThroughQuickRun`, `TestAConfirmRecipeRunsOnlyWhenThePhoneConfirmedIt`, `TestMissingAutomationParamsAreRefused` | hub params | No | — |
| `TestWorkbenchAutomationsArePublishedPerWorkbench` | slice shape | **Yes** | add `inputs` |
| `skills_test.go` phrases, `skill_examples_test.go` | skill | No (until the example is added; then it must parse) | — |
| Swift `AutomationsCLITests`, `QuickRunCenterTests`, `WorkbenchHeaderAutomationButtonsTests.testAuto09_HeaderButtonOnlyQueues`, `TrayRunAutomationMenuTests`, `BuiltinAutomationCardModelTests`, `InboxTrackPaneTests`, `CustomTrackControllingTests`, `WatchTrackControlsTests` | run args | No — no-input args unchanged | — |
| `RecipeFrontmatterTests.testRenderOnlySpecKeys`, `testRenderMatchesSharedFixture` | rendered keys | No — render unchanged, splice changes | add splice test |
| Kit `WorkbenchMirrorFixtureTests.testPermissionParams`, `workbench.json` fixture, `hub_contract_cases.json`, `RelayPayloadTests` | wire | No — `input` omitted when absent | add fixture case with input |
| `WatchtowerMobile/Tests/AutomationRunWiringTests` | phone run | No | add form test |

Two inventory texts change: AUTO-06 (inputs is a hashed field) and AUTO-09 (a run with input is never coalesced; the hub handler queues a new run for such a recipe). Both widen nothing; the review of this spec is the owner's approval for them.

## 9. Tasks (plan follows after approval)

- T1 Migration 00218 + `EnqueueRequest.InputJSON` + no-coalesce + schema mirrors.
- T2 Parser `inputs:` + validator + hash + indexer `inputs_json` + `trigger.input` + claim-time check + replay.
- T3 CLI `run`/`dry-run --input`, `show`/`runs` keys, rerun copies input.
- T4 Desktop model: `inputs_json` read, `AutomationRunLauncher` with the input path, `StartFormPrefill`.
- T5 Desktop start form panel wired into QuickRunCenter, runNow, editor Dry run, prefill/rerun; `DesignShotCatalog` entries + owner review ask with the shots.
- T6 Hotkeys: `GlobalHotKeyCenter`, recorder on the card, registry, pruning; `DesignShotCatalog` entry for the Hotkey row.
- T7 Hub: slice `inputs` (workbench automations and Inbox Run Now cards), handler `input`, `inbox.act run_now` input, D12 refusals.
- T8 Authoring: skill section + example; `splice` keeps `inputs`/`artifacts`.
- T9 iPhone: Kit model + params, the sheet (automations list and Inbox Run Now), wiring tests, `make mobile-shots` of the sheet.
- T10 Docs: feature note, inventory AUTO-06/AUTO-09, user guide page for automations.

Depends: T2→T1; T3→T2; T4→T3; T5→T4; T6→T4; T7→T2; T9→T7; T8→T2; T10 last.
