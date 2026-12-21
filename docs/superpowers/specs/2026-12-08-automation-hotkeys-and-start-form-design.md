# Automations: keyboard launcher (leader + keys) and a start form (Mac and iPhone)

**Target:** board #2683 (group #2682). **Plan approved in:** ask #2163.
**Feature note:** `docs/features/automations.md` (updated by Task 9). **Contracts:** `docs/inventory/automations.md` AUTO-06, AUTO-09 (amended, see "Guard tests").

## Goal

1. On the Mac a global leader key (default ⌥Space) opens a which-key launcher over any app; one to three keys bound on an automation's card start it the way the ⌃⌘R palette does.
2. A recipe may declare a **start form** (`inputs:` in its frontmatter). Every manual run, on the Mac and on the iPhone, first shows the form as a popup. The values reach the script as `trigger.input`. The owner gets the form by asking the authoring chat for one ("I need a start form with a project picker and a note"), and the chat writes the `inputs:` block.

## Decisions

- D1 One plan for hotkeys and the start form; the form ships on the Mac and the iPhone together — ask #2163.
- D2 Key sequences and the leader are Mac settings, not in the recipe; outside `approval_hash` — ask #2163.
- D3 Only the leader is a global hotkey (Carbon `RegisterEventHotKey`, no Accessibility permission) — ask #2163, ask #2170.
- D4 The form schema lives in the recipe's frontmatter (`inputs:`), is part of `approval_hash`; the values are not — ask #2163.
- D5 A run with input is never coalesced with another run — ask #2163.
- D6 Schedule, event and sync runs use the fields' defaults; a `required` field without a `default` on such a recipe is a parse error — ask #2163.
- D7 The Inbox card's Run Now (Mac and iPhone) shows the same form — ask #2166.
- D8 A rerun shows the form prefilled with the original run's values — ask #2166.
- D9 The editor's Dry run shows the same form when the recipe has inputs — follows from D1's "every manual run".
- D10 A new (non-rerun) form always opens with the recipe's defaults — ask #2166.
- D11 Leader + key sequences only (no per-automation combos), default leader ⌥Space, up to 3 keys with prefix groups, a ⌘K-like launcher on top that highlights the matching rows — ask #2170.
- D13 Style-guide exceptions, approved by the owner in this spec's review: (a) the start form is a floating panel with up to 10 fields, while the guide allows a sheet only for "a one-field form"; (b) the key launcher is a floating panel over any app, like the existing ⌃⌘R palette, not a side panel. Reasons in 3.1 and 3.2.
- D15 A second manual run while a form is open brings that form forward with "Finish this form first"; a CLI/agent rerun whose copied values no longer fit the changed form is refused ("the start form changed since run <R>; pass --input") — ask #2183.
- D14 Key sequences match **physical keys** (US-layout positions), not typed characters, so a Russian (or any) layout finds them — owner's comment in ask #2174.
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

- New column `automation_runs.input_json TEXT NULL` (the next free numbers when the branch is cut and rechecked before the merge into main — landed as 00250 (the `automation_runs` rebuild, `input_json`, a Go migration) and 00251 (`automations.inputs_json`, its own transactional migration); with `automations.inputs_json TEXT NOT NULL DEFAULT '[]'`; mirrored in `schema.sql`, the schema golden and `TestDatabase+Schema.swift`). The migration **rebuilds** `automation_runs` the 00150 way, as CLAUDE.md's rebuild rule says: `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;` outside any transaction (`automation_steps`, `automation_outputs` and the replay tables reference `automation_runs` with `ON DELETE CASCADE`; dropping the old table with foreign keys on would delete every step, output and replay row), then create-new/copy/drop/rename/indexes as one `BEGIN IMMEDIATE; … COMMIT;` inside one `StatementBegin`/`StatementEnd` block, then `PRAGMA foreign_keys = ON;` (`sqlite_sequence` kept, its six indexes and the `automation_runs_replay_cleanup` trigger recreated): the `error_kind` CHECK gains `'input'`, and the unique index `idx_automation_runs_queued_trigger` gains `AND input_json IS NULL`, so a queued run without input still coalesces only with another queued run without input, and a run with input never does.
- Every run of a recipe with inputs stores its normalised values, defaults included; a field with no value and no default stays absent from the object and from `trigger.input`.
- `NULL` = no values were given (schedule, event, sync, reply, an old client). Otherwise a JSON object `{key: value}`, at most 16 KiB.
- **One validator** in Go, `automations.ValidateInput(schema, raw) (normalised, error)`: refuses unknown keys, wrong types, a select value outside `options`, a number outside `min`/`max`, an over-long string, a missing `required` field; fills absent keys with their default. Callers: CLI `run --input`, CLI `dry-run --input`, the hub's `automation_run` handler, and the executor at claim time.
- **Missing input (D12).** `NULL` input is completed with defaults; when a `required` field has no default, nothing can complete it:
  - CLI `run` without `--input` on such a recipe runs the validator on `{}`, exits non-zero with "<name> needs its start form: <label>" and queues nothing (agent callers included).
  - The hub handler and the tower's Inbox RunNow do the same before enqueueing.
  - A reply run (`trigger='reply'`, queued by an Inbox Reply press without a form) and any `NULL` row that still reaches the executor end `failed` with error_kind `input` and the same message at claim, before the script and before any token is spent.
- **Executor:** `triggerInfo` builds `trigger.input` from the run row: the validated values, or the defaults when `input_json` is `NULL`. `trigger.input` exists only when the recipe has inputs (`TestSandbox_TriggerIsReadOnly` gains the key, frozen like the rest). It validates against the **snapshot's** schema at claim: a mismatch (the recipe changed between queue and claim) ends the run `failed` with error_kind `input` and "the start form changed after this run was queued; run it again", before the script starts and before any token is spent.
- **Enqueue (D5):** `EnqueueRequest` gains `InputJSON *string`. A request with input is never coalesced (the same exemption as `TriggerReply`); concurrency still caps how many run at once, the rest wait `queued`.
- **Rerun (D8):** `run --rerun-of R --input J` queues with `J` — an explicit `--input` always wins. `run --rerun-of R` without `--input` (CLI, agents) copies R's `input_json`. The Desktop's Rerun on a recipe with inputs opens the form prefilled from R's values (filtered by the prefill rule below) and sends both flags; on a recipe without inputs it is unchanged. When the recipe has since dropped its form, the rerun goes ahead without input; when R's copied values no longer validate, `run` is refused (ask #2183) with "the start form changed since run <R>; pass --input". The claim-time check covers a recipe changed after queueing.
- **Prefill rule** (D8, rerun only), one pure function `StartFormPrefill.values(schema:, from:)` in WatchtowerCore, also used by the phone through the Kit's copy of the same rule: start from each field's default; take a remembered value only when its key is still in the form and it still fits the field (type, a select value still in `options`, a number inside `min`/`max`, a string within 4 KiB); drop every other remembered key. A prefilled form is therefore always valid except for a required field that has neither a fitting remembered value nor a default.
- **CLI:** `automations run <id> --input '<json>'`, `dry-run … --input '<json>'` and `preview --stdin … --input '<json>'` (the editor's Dry run runs `preview`, not `dry-run`). `--input` on a built-in recipe is refused (built-ins have no form). `validate --json` carries the draft's form at `fields.inputs` (the normalised array, as `automations.InputsJSON` writes it); the key is absent when the draft has no form or does not parse — the editor reads the form there, and absent means no form. Invalid input exits non-zero with the validator's message and queues nothing; `--input` on a recipe without a form (a built-in included) is refused with "<Name> has no start form" by `run`, `dry-run` and `preview` alike, and on a watch recipe with "a watch run takes no start form values; its fields use their defaults". The stored value is `automations.InputValuesJSON` of `ValidateInput`'s result; `preview` passes the raw bytes as `DryRunOptions.Input` (`json.RawMessage`, nil = defaults). `dry-run` checks the values before it asks the owner to confirm an unconfirmed recipe. `run --json` keys are unchanged. `show --json` gains `inputs` (array, `[]` when none; additive). `runs --json` gains `input` (object or `null`; additive). Agent markers: `run` stays open (D24); input from an agent is data like any other `run` argument — the recipe's manifest bounds what the run can do, and nothing in the input widens it.
- Input is owner-typed data that ends up in `llm()` prompts. It is not a new injection surface beyond what the owner can already put in the recipe; it is never written to the knowledge index or to any table other than the run row and its journal.

## 3. The Mac

### 3.1 The start form panel

- **Why a floating panel, not a `PanelSplit` side panel:** the style guide allows a sheet for a short blocking flow — a confirmation or a one-field form; a form of up to 10 fields is an exception, D13(a). The start form is that: it replaces today's confirm dialog and must appear over any app when a hotkey is pressed, where no Watchtower window exists to host a side panel. It holds at most 10 fields and nothing to browse.
- **Mockup:** [`docs/design/mockups/automation-start-form/index.html`](../../design/mockups/automation-start-form/index.html) — the Mac form panel (light and dark, with an inline error), the key launcher, the card's Keys row and the iPhone sheet. Before merge the form panel, the launcher, the Keys row and the Settings Leader row are registered in `DesignShotCatalog` on fixture data and their shots go to the owner as a review ask (T5, T6); the iPhone sheet's shots come from `make mobile-shots` (T9).
- `AutomationStartFormPanel`: an `NSPanel` (`.nonactivatingPanel`, floating, centred on the active screen, Spotlight-like) holding a SwiftUI form built from `inputs_json`, design kit components only. Title = the automation's name; under it the description's first paragraph (the text today's confirm dialog shows). Buttons **Cancel** (Esc) and **Run** (↩; ⌘↩ inside a textarea). Run stays disabled while a required field is empty; the CLI validator is still the judge and its message is shown inline under the form.
- **One gate for every manual path.** A new `AutomationRunLauncher` (WatchtowerCore + an App-side presenter) wraps `AutomationsCLI.run`. `QuickRunCenter.launch` (palette, tray, hotkey) and `AutomationsViewModel.runNow` (card Run now, workbench ⚡ menu, Inbox Run Now) call it instead of `cli.run`. For a recipe with inputs it shows the panel and runs `automations run <id> --input <json> --json` on Run; without inputs it behaves exactly as today (same args — the existing run-args tests stay as they are).
- **Confirm:** for a `confirm: true` recipe with inputs, the form is the confirmation (one step, not a dialog then a form). Without inputs, today's dialog/alert stays.
- **Editor Dry run (D9):** the same panel, then `preview --input` (the editor reads the draft's form from `validate --json` `fields.inputs`; absent = no form, or the draft did not parse); the card's Dry run uses `dry-run --input`.
- A new form opens with defaults (D10); a rerun's form is prefilled from the original run (D8).
- **Failures of the panel:**
  - Cancel, Esc, a click outside or quitting the app drops the typed values; nothing is queued.
  - The CLI refuses (invalid value, the recipe changed, was disabled or deleted while the form was open, or a required field without a value): the CLI's message is shown inline, the form stays up with the typed values, Run works again after an edit; Cancel closes.
  - The daemon is not running: the run is queued and the panel closes with today's "the run starts when the daemon does" notice.
  - A second manual run while a form is open: the open panel comes forward, the second run is not started (one form at a time) and the open form shows "Finish this form first" above its buttons — ask #2183.
  - Over a full-screen app or another Space: the panel joins the current Space (`.canJoinAllSpaces`, `.fullScreenAuxiliary`).

### 3.2 Hotkeys — a leader and key sequences (D11)

Vim-style: one global **leader** opens a which-key launcher; one to three keys after it start an automation. There are no per-automation global combos.

- **Leader:** one global hotkey, default **⌥Space**, changed or turned off in Settings → Automations ("Leader key", a recorder row; at least one of ⌘ ⌃ ⌥ plus a non-modifier key; ⌃⌥D and the app's menu shortcuts refused). Stored in `UserDefaults` `automations.leaderKey` (`{keyCode, modifiers}` or `off`). Registered through `GlobalHotKeyCenter`: `GlobalHotKey` becomes one shared Carbon dispatcher (one application event handler, one signature, a distinct `EventHotKeyID.id` per binding, dispatch by id); Quick Capture's ⌃⌥D is its other binding, unchanged in behaviour.
- **Sequences (D14):** a "Keys" row on the automation card with **Record**: the next one to three key presses are captured (a local key monitor, no TCC; ↩ or a 1.5 s pause ends recording, Esc cancels) as **physical keys** — the `keyCode`s of the letter and digit keys, without modifiers — and shown with their US-layout labels (`d` `t`). A Russian layout records and matches the same keys (the key labelled В/D is `d`). Keys other than letters and digits are refused ("Use letter and digit keys"). **Clear** removes them. Stored in `UserDefaults` `automations.keySequences`, a map `<database path>|<automation id>` → the US labels, `"dt"` (the keying of `AutomationFailureWatch`; entries whose automation row is gone are pruned on the next `AutomationQueries.allIDs` read; a removed recipe's (`removed_at`) entry is kept but inactive — it neither runs nor blocks another's save, and a save that clashes with it drops it, so restoring the recipe never takes keys the owner has since given away). Refused at save, with the holder's name: the same sequence ("Already starts <name>") or a prefix either way ("d" next to "dt": "d is the start of dt (<name>)") — a prefix is a **group**, not a binding.
- **The launcher (`KeyLauncherPanel`)**, like the ⌘K Go-to palette in look: a floating non-activating `NSPanel` that can become key, at the top centre of the active screen, over any app, joining the current Space and full-screen apps (`.canJoinAllSpaces`, `.fullScreenAuxiliary`, as the form panel); design-kit components; mockup in the same file. Rows = every bound automation, sorted by sequence: key chips (`d` `t`), the automation's name, its workbench or "Personal", the palette's status hints ("asks before it runs", "needs your confirmation first", "disabled", "● running"). The launcher matches each pressed key by its `keyCode` (layout-independent), never by the typed character. Pressing a key **highlights** the rows whose sequence starts with what was typed (the typed part of each chip lit) and dims the rest; a group shows its members together. The full sequence of one runnable row runs it at once: the launcher closes and the run goes through `QuickRunCenter.activate(row, origin: .keys)` — the start form when the recipe has inputs, the confirm question for `confirm: true`, the finish notice. A dimmed row's full sequence opens its card in the main window (palette rule); an active run opens the run. ↑↓ and ↩ also pick a row, ⌫ removes the last typed key, Esc / a click outside / the leader again close it; a key that matches nothing leaves the typed keys as they were and shakes the field. No timeout. No bindings yet: "No key sequences yet — set Keys on an automation's card" with **Open Automations**.
- **Why a floating panel (D13(b)):** the launcher must appear over any app on the leader press, like the existing ⌃⌘R palette; there is no window to host a side panel.
- **Why the launcher needs no Accessibility permission:** only the leader is a global hotkey; the keys after it go to our own key panel, read with a local key handler.
- **Leader taken by another app** (⌥Space is used by some assistants): `RegisterEventHotKey` fails → the Settings Leader row says "Taken by another app — record another" and every card's Keys row says "⌥Space is taken by another app — change the leader in Settings"; it is retried at each launch and on a Settings change.
- **Leader recording refused:** a combo without ⌘/⌃/⌥ ("Use ⌘, ⌃ or ⌥ with a key"); one Watchtower uses — ⌃⌥D, ⌃⌘R, ⌥⌘0, Help › Keyboard Shortcuts' chords, the standard menu equivalents (⌘C, ⌘V, ⌘Q, ⇧⌘/ …) and the app's live menu shortcuts, each menu character resolved to every physical key that types it on the active ASCII-capable keyboard layout (its ⌘ layer for ⌘ items) and re-checked when the input source changes ("Used by Watchtower"); or one macOS takes first — ⌘Tab, ⇧⌘Tab, ⌘Space, ⌃Space, ⌃⌘Space, ⌥⌘Space ("Used by macOS"). The stored or default leader is checked the same way at each registration: when it is refused (say a menu item now uses ⌥Space) it is not registered, the Settings Leader row says "Used by Watchtower — record another" (or "Used by macOS — …"), every card's Keys row says "⌥Space is used by Watchtower — change the leader in Settings", and Help › Keyboard Shortcuts notes it on the leader line ("— used by Watchtower now; change it in Settings › General"; a taken leader: "— taken by another app now; …"). **Turn off** unregisters the leader; the launcher then cannot be opened and the cards' Keys rows say "The leader key is off — turn it on in Settings".
- **Shots:** the launcher, the Keys row and the Settings Leader row are registered in `DesignShotCatalog` (T6) and go to the owner with the form panel's shots.

## 4. The iPhone

- **Slice:** `workbenchAutomation` (`internal/hub/slices/sources/workbench.go`) gains `inputs` (the `inputs_json` array, `[]` when none); `WorkbenchAutomation` in the Kit decodes it with a default of `[]`, so an older replica still decodes.
- **Form:** `WorkbenchAutomationsView` opens a sheet built from `inputs` before sending `automation_run`; a recipe without inputs is unchanged (same action, same params — existing wiring tests stay). The sheet is the confirmation for a `confirm: true` recipe with inputs (sends `confirmed: true`).
- **Wire:** `AutomationRunParams` gains `input` (object, omitted when absent). The hub handler `applyAutomationRun` validates it with `ValidateInput` and enqueues with it; for a recipe with inputs it does **not** return the already-active run (D5), it queues a new one. A recipe with inputs reached **without** `input` (an old phone) runs with defaults, or is refused when a required field has no default: "Update Watchtower on the iPhone to fill this automation's form".
- **Offline:** the action waits in the phone's pending actions with its input, as every action does; it is validated when the hub applies it, so a recipe changed meanwhile is refused with the validator's message and the card shows it.
- **Inbox Run Now (D7):** the phone's Inbox cards come from the tower interface (`inbox.feed`), so `api.CardAutomation` gains `Inputs` and `api.ActParams` gains `Input` (regenerated with `make gen-interface`); the phone opens the same sheet and sends `inbox_act run_now` with `input`; the tower's `inbox.act` passes it to `queueRun` (`ActDeps.RunNow` gains the input), which validates it. Without `input` (an old phone) the D12 rule applies: defaults, or refused with "Update Watchtower on the iPhone to fill this automation's form". On the Mac the Inbox menu's Run Now already goes through `AutomationsViewModel.runNow`, so it gets the panel.

## 5. Authoring

- `create-automation` skill (`internal/skills/shipped/create-automation.md`): a section "Start form" — when the owner asks for a form, write `inputs:`; the field types and limits; read values from `trigger.input`; give defaults on scheduled recipes; one example recipe (parsed by `skill_examples_test.go`).
- **Editor form segment:** `RecipeFrontmatter.splice` today drops every key it does not render (it already drops `artifacts`). It now carries `inputs` and `artifacts` through verbatim from the old frontmatter block, so a Form-segment save never loses the start form.

## 6. Failures (each with its test)

| Path | Failure | Behaviour | Test (task) |
|---|---|---|---|
| Form on the Mac | App quits / panel closed while open | Nothing queued; values gone | `AutomationRunLauncherTests.testCancelQueuesNothing` (T4) |
| CLI `run --input` | Invalid value | Non-zero exit, message, no row | `TestAutomationsCLI_RunInputInvalidQueuesNothing` (T3) |
| Queue → claim | Recipe edited in between | Run `failed`/`input` before the script, 0 tokens | `TestExecutor_InputCheckedAgainstSnapshot` (T2) |
| Daemon down | Run queued while the daemon is stopped | Starts when the daemon does (unchanged) | covered by `TestAuto09_RunCommandOnlyQueues` + input round-trip (T3) |
| Daemon crash mid-run | Waiting/running run resumes | Replay rebuilds `trigger.input` from the row | `TestReplay_KeepsTriggerInput` (T2) |
| Two presses with different values | Second press while first queued | Two rows, never merged | `TestRun_InputIsNeverCoalesced` (T1) |
| Leader | Held by another app | Settings and Keys rows say so; retried at launch and on change | `LeaderHotKeyTests.testRegisterFailureIsShown` (T6) |
| Keys | Same sequence or a prefix of another | Refused at save with the holder's name | `AutomationKeySequencesTests.testDuplicateAndPrefixRefused` (T6) |
| Keys | Automation deleted | Entry pruned, row gone from the launcher | `AutomationKeySequencesTests.testDeletedAutomationIsPruned` (T6) |
| Launcher | Typed keys | Matching rows highlighted; a full unique sequence runs; no match keeps the typed keys | `KeyLauncherModelTests.testPrefixHighlightsAndFullSequenceRuns`, `testNoMatchKeepsTypedKeys` (T6) |
| Launcher | Disabled / unconfirmed / running | Opens the card / the run | `KeyLauncherModelTests.testDimmedRowOpensCard` (T6) |
| Launcher | Esc, click outside, leader again | Closes, nothing runs | `KeyLauncherModelTests.testCancelRunsNothing` (T6) |
| Phone | Old phone, required field without default | Refused, "update" message | `TestAutomationRunWithoutInputNeedsDefaults` (T7) |
| Phone | Offline, recipe changed before apply | Refused with validator message | `TestAutomationRunInputValidatedOnApply` (T7) |
| CLI `run`, no `--input` | Required field without default | Non-zero exit, "needs its start form", no row | `TestAutomationsCLI_RunWithoutInputNeedsRequired` (T3) |
| Reply / stray `NULL` row | Required field without default | `failed`/`input` at claim, 0 tokens | `TestExecutor_NullInputMissingRequiredFails` (T2) |
| Inbox Run Now (tower) | Required field without default, no input | Refused with the update message | `TestInboxRunNowWithoutInputNeedsDefaults` (T7) |
| Inbox Run Now (phone) | Form sent | Run queued with the input | `TestInboxRunNowCarriesInput` (T7), `InboxRunNowFormWiringTests` (T9) |
| Rerun with input (Mac) | Form submitted | `run --rerun-of R --input J`, `J` stored | `AutomationRunLauncherTests.testRerunOpensPrefilledFormAndSendsBothFlags` (T4) |
| CLI rerun | `--rerun-of` with and without `--input` | explicit input wins; else R's copied | `TestAutomationsCLI_RerunInputPrecedence` (T3) |
| Rerun prefill | Form changed since the original run (key removed, option gone, number out of range) | stale values dropped, defaults used | `StartFormPrefillTests` (T4), Kit `StartFormPrefillTests` (T9) |
| New form | Earlier runs exist | opens with defaults, not old values | `AutomationRunLauncherTests.testNewFormUsesDefaults` (T4) |
| Keys | Russian layout active | Recording and the launcher use the physical keys; `dt` still starts Deploy test | `AutomationKeySequencesTests.testPhysicalKeysIgnoreLayout`, `KeyLauncherModelTests.testMatchesByKeyCode` (T6) |
| Form panel | CLI refuses while the form is open (changed, disabled, deleted) | Message inline, form stays with the values | `AutomationRunLauncherTests.testValidatorMessageKeepsFormUp` (T4) |
| Form panel | A second manual run while a form is open | Open form comes forward, nothing else runs | `AutomationRunLauncherTests.testSecondFormWhileOneIsOpenIsRefused` (T4) |
| Rerun | R's values no longer fit the form | Refused, "the start form changed since run <R>" | `TestAutomationsCLI_RerunInputPrecedence` (T3) |
| Built-in | `--input` given | Refused | `TestAutomationsCLI_RunInputRefusedForBuiltin` (T3) |
| Leader | Recording ⌃⌥D, a menu shortcut, or a key without ⌘/⌃/⌥ | Refused with the message | `AutomationKeySequencesTests.testLeaderDefaultsAndOff` (T6) |
| Leader | Turned off | Not registered; Keys rows say it is off | `AutomationKeySequencesTests.testLeaderDefaultsAndOff`, `LeaderHotKeyTests.testLeaderOffUnregisters` (T6) |
| Launcher / form panel | Pressed over a full-screen app or on another Space | Panel appears on the current Space | `KeyLauncherPanelTests.testJoinsAllSpaces`, `AutomationStartFormPanelTests.testJoinsAllSpaces` (T6, T5: assert `collectionBehavior` contains both flags) |
| Editor | Form-segment save | `inputs`/`artifacts` kept | `RecipeFrontmatterTests.testSpliceKeepsInputsAndArtifacts` (T8) |

## 7. Writers and races

- `automations.inputs_json`: written only by the indexer, from the recipe file (single writer; a rescan of an edited file replaces it).
- `automation_runs.input_json`: written once, at insert, by `EnqueueAutomationRun` (callers: CLI `run`/`dry-run`, hub handler, tower RunNow with `NULL`). Never updated. No race: each submit is its own row (D5).
- The recipe file vs a queued run: the claim-time check against the snapshot decides; the file never wins over the snapshot.
- `automations.keySequences` and `automations.leaderKey` (UserDefaults): written only by the card's Keys row and the Settings Leader row on the Mac (plus pruning on read). Two windows saving at once: last write wins; the launcher and the registry re-read on the `UserDefaults` change. A map that still holds a duplicate or prefix pair (hand-edited defaults) keeps the lowest automation id's sequence active and shows the other's row as "Already starts <name>".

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
| `TestAutomationsCLI_ValidateJSONKeys` | validate keys | No — the form lives inside `fields` | `fields.inputs` (absent without a form or on a parse error), pinned by `TestAutomationsCLI_ValidateJSONFields` |
| Tower interface: `api.CardAutomation`, `api.ActParams` (`internal/tower/api`), `make gen-interface-check`, `interface_version.go`, golden testdata `internal/tower/api/testdata` + `GoldenRoundTripTests` | interface types and wire | **Yes** — new optional fields `inputs` / `input` | add fields with `omitempty`, `make gen-interface` (never hand-edit generated Swift), update the golden cases; old clients decode them as absent |
| automation_runs rebuild (CHECK, queued-trigger index) | `TestRun_CoalescesSecondTrigger`, replay-cleanup trigger tests | No — same behaviour for runs without input | run `go test ./internal/db` |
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

Contracts touched: AUTO-06, AUTO-09 (below), the tower interface (`inbox.feed` `CardAutomation.inputs`, `inbox.act` `ActParams.input`, additive), the hub `automation_run` params (`input`, additive) and the workbench automations slice (`inputs`, additive). Two inventory texts change: AUTO-06 (inputs is a hashed field) and AUTO-09 (a run with input is never coalesced; the hub handler queues a new run for such a recipe). Both widen nothing; the review of this spec is the owner's approval for them.

## 9. Tasks (plan follows after approval)

- T1 Migrations 00250 + 00251 + `EnqueueRequest.InputJSON` + no-coalesce + schema mirrors.
- T2 Parser `inputs:` + validator + hash + indexer `inputs_json` + `trigger.input` + claim-time check + replay.
- T3 CLI `run`/`dry-run --input`, `show`/`runs` keys, rerun copies input.
- T4 Desktop model: `inputs_json` read, `AutomationRunLauncher` with the input path, `StartFormPrefill`.
- T5 Desktop start form panel wired into QuickRunCenter, runNow, editor Dry run, prefill/rerun; `DesignShotCatalog` entries + owner review ask with the shots.
- T6 Keyboard launcher: `GlobalHotKeyCenter`, leader setting, Keys row on the card, `KeyLauncherPanel` + model, pruning; `DesignShotCatalog` entries for the launcher and the Keys row (go to the owner with T5's shots).
- T7 Hub: slice `inputs` (workbench automations and Inbox Run Now cards), handler `input`, `inbox.act run_now` input, D12 refusals.
- T8 Authoring: skill section + example; `splice` keeps `inputs`/`artifacts`.
- T9 iPhone: Kit model + params, the sheet (automations list and Inbox Run Now), wiring tests, `make mobile-shots` of the sheet.
- T10 Docs: feature note, inventory AUTO-06/AUTO-09, user guide page for automations.

Depends: T2→T1; T3→T2; T4→T3; T5→T4; T6→T4; T7→T2; T9→T7; T8→T2; T10 last.
