# Automation keyboard launcher and start form — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A recipe may declare a start form (`inputs:`); every manual run on the Mac and the iPhone (palette, tray, card Run now, workbench ⚡, Inbox Run Now, Rerun, Dry run) first shows the form, and the values reach the script as `trigger.input`. On the Mac a global leader (default ⌥Space) opens a ⌘K-like launcher where 1–3 keys start an automation (spec §3.2, ask #2170).

**Architecture:** The schema is parsed once in Go (`internal/automations/inputs.go`), hashed into `approval_hash` only when present, and indexed into `automations.inputs_json`; every reader (CLI, Desktop, hub, tower) reads that column. Values travel as one JSON object (`automation_runs.input_json`), validated by one Go function `ValidateInput` at every entry (CLI, hub handler, tower Run Now) and again at claim against the run's snapshot. The Mac goes through one `AutomationRunLauncher` (WatchtowerCore) with an App-side `NSPanel` presenter; the phone uses one sheet for the workbench list and Inbox Run Now.

**Tech Stack:** Go 1.26 (goose migration, cobra CLI, hub handlers, tower interface), SwiftUI/AppKit (WatchtowerCore + App), WatchtowerKit, WatchtowerInterface (generated), WatchtowerMobile (xcodegen).

**Spec:** `docs/superpowers/specs/2026-12-08-automation-hotkeys-and-start-form-design.md` (approved, asks #2163, #2166, #2168, #2170, #2183, #2185). Board #2683. Mockup: `docs/design/mockups/automation-start-form/index.html`.

## Global Constraints

- Field schema: `key` `^[a-z][a-z0-9_]{0,31}$`, unique; `label` 1–60 runes; `type` ∈ `text | textarea | select | toggle | number`; `options` select only, 1–20, each 1–80 runes, unique; `default` optional, fits the type (select: one of `options`); `required` optional, default false; `min`/`max` number only; at most 10 fields; unknown field keys are parse errors.
- `text` one line, `textarea` keeps newlines, both ≤ 4096 UTF-8 bytes; `number` finite JSON number; `toggle` boolean, implicit default `false`, cannot be `required`.
- D6 parse error on `schedule`/`event`/`sync` triggers, verbatim: `a scheduled run has no one to fill <key>; give it a default`.
- `approval_hash` gains `,"inputs":[…]` after `artifacts` only when the recipe has inputs; every existing recipe keeps its hash. Field keys in canonical order `key,label,type,options,default,required,min,max`, absent optional keys omitted.
- `automations.inputs_json TEXT NOT NULL DEFAULT '[]'`; `automation_runs.input_json TEXT NULL` (`NULL` = no values given), a JSON object ≤ 16384 bytes.
- New `error_kind` value `input`. Messages, verbatim: missing required `<name> needs its start form: <label>`; snapshot mismatch `the start form changed after this run was queued; run it again`; old phone / tower Run Now without input `Update Watchtower on the iPhone to fill this automation's form`.
- D5: a run with input is never coalesced; `--input` always wins over `--rerun-of`'s copy (D8); a new form opens with defaults (D10); a rerun form is prefilled by `StartFormPrefill` (D8).
- `run --json` keys unchanged; `show --json` gains `inputs` (array, `[]`); `runs --json` gains `input` (object or `null`); `validate --json` carries the draft's form at `fields.inputs` (Task 2), absent when the draft has no form or does not parse — the editor reads it there; no top-level `inputs` key. Additive only. Names as landed: migrations 00221 (`automation_runs` rebuild, `input_json`) and 00222 (`automations.inputs_json`); `DryRunOptions.Input json.RawMessage`; the stored values are `automations.InputValuesJSON(values)`.
- Input is never written to the knowledge index or any table other than the run row and its journal.
- Only Task 6 touches hotkey code (`GlobalHotKey` → `GlobalHotKeyCenter`, leader, key sequences, launcher); the only global hotkeys are the leader and Quick Capture's ⌃⌥D.
- Public repo: fixtures and shots use neutral samples (`acme`, `ACME`, `example.com`).
- Inner loop only per task (`go test ./internal/<pkg>`, `go test ./cmd -run …`, `make test-swift FILTER=…`, `make kit-test FILTER=…`, `make interface-test FILTER=…`, `make mobile-test MOBILE_FILTER=…`, `make lint-diff`, Swift tasks also `make lint-swift`). The full gate runs per phase by the controller. Tests never wait on wall-clock (test clocks, fakes); a test that spawns a process reaps its process group in `t.Cleanup`.
- Review checklist for implementers and reviewers: `docs/review/review-rules.md` (Go sections + "Swift / Desktop conventions" for Swift tasks), `docs/design/desktop-style-guide.md` for Mac views, `docs/inventory/automations.md` AUTO-06/AUTO-09.

## Review Focus

1. **Rerun after the form changed or was removed.** `--rerun-of R` without `--input` on a recipe that has since dropped its form must still rerun (no input), and on a recipe whose form changed must refuse with a clear message instead of a raw validator error (Task 3: `TestAutomationsCLI_RerunCopyAfterFormChanged`).
2. **Garbage `--input`**: `null`, an array, a string, a JSON number, duplicate keys, > 16 KiB, or `--input` on a recipe without a form / a built-in — refused with a message, nothing queued (Task 2: `TestValidateInput` rows; Task 3: `TestAutomationsCLI_RunInputOnRecipeWithoutForm`).
3. **Multibyte text at the 4 KiB limit** — 4096 bytes of emoji accepted, 4097 refused by bytes not runes, and the Mac panel shows the message inline instead of closing (Task 2: `TestValidateInput/multibyte_boundary`; Task 4: `testValidatorMessageKeepsFormUp`).
4. **Number typed as text** on the Mac and the phone (`7,5` — accepted where the locale's decimal separator is a comma, on both platforms alike —, `1e400`, empty) — never sent as a string, out-of-range shown before send; the CLI still refuses a string `"7"` (Task 2 row `number_as_string`; Task 4 `StartFormModelTests.testNumberTextParsing`; Task 9 `StartFormSheetModelTests.testNumberBounds`).
5. **Two forms at once on the Mac** (palette and card Run now pressed while a panel is up) — the open panel comes forward, the second request ends `.cancelled`, nothing is queued twice (Task 4: `AutomationRunLauncherTests.testSecondFormWhileOneIsOpenIsRefused`).

---

### Task 1: Migrations 00250 + 00251 (planned as 00218), `input_json`, no-coalesce for input runs

Depends on: none

**Files:**
- Create: `internal/db/migrations/00218_automation_inputs.sql` (recheck the number; 00217 is the last today) — landed as `migration_00250.go` (the `automation_runs` rebuild, `input_json`; a Go migration so it carries the hub's `host`/`origin_id`) and `00251_automation_inputs_column.sql` (`automations.inputs_json`)
- Create: `internal/db/automation_inputs_migration_test.go`
- Modify: `internal/db/automation_runs.go` (`EnqueueRequest`, `enqueueRunTx`, `AutomationRun`, scan, `ErrKindInput`), `internal/db/automations.go` (`Automation.InputsJSON`, `scanAutomation`, `withAutomationDefaults`, `UpsertAutomationIndex`), `internal/db/schema.sql`, schema golden, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift`
- Test: `internal/db/automation_runs_test.go`

**Interfaces:**
- Produces: `db.EnqueueRequest.InputJSON *string`; `db.AutomationRun.InputJSON *string`; `db.Automation.InputsJSON string` (`"[]"` default); `const db.ErrKindInput = "input"`.

- [ ] **Step 1: Write the failing tests**
  - `TestRun_InputIsNeverCoalesced`: two `EnqueueAutomationRun` (`Trigger: TriggerManual`, `InputJSON: ptr({"a":1})`, then `{"a":2}`) → two distinct ids, both `coalesced == false`, both rows `queued`; a third request without input returns a fresh id (it does not coalesce onto an input row); a fourth without input coalesces onto the third (`coalesced == true`).
  - `TestRun_InputJSONRoundTrip`: `GetAutomationRun(id).InputJSON` equals the stored text; a request without input reads `nil`.
  - `TestMigration00218_AutomationInputs` (pattern of `automation_inbox_actions_migration_test.go`): migrate a file at 00217 holding a run with `rerun_of`, steps and a `resume_pending` row → after 00218 every row and step survives with the same ids, `input_json IS NULL`, `automations.inputs_json = '[]'`, `sqlite_sequence` kept, an `UPDATE … error_kind='input'` succeeds, the `automation_runs_replay_cleanup` trigger still fires, and two queued manual rows with non-NULL `input_json` insert without a unique-index error.
  - `TestUpsertAutomationIndex_InputsJSON`: an `Automation` with `InputsJSON: ""` stores `'[]'`; a non-empty value round-trips through `GetAutomation`.

- [ ] **Step 2: Run them to verify they fail**
  Run: `go test ./internal/db -run 'TestRun_Input|TestMigration00218|TestUpsertAutomationIndex_InputsJSON'`
  Expected: FAIL (unknown fields / no migration).

- [ ] **Step 3: Write the migration.** `ALTER TABLE automations ADD COLUMN inputs_json TEXT NOT NULL DEFAULT '[]'`, then rebuild `automation_runs` (it needs a wider `error_kind` CHECK and a new index predicate — SQLite cannot alter either) following `00150_builtin_automations.sql` and CLAUDE.md's rebuild rule: `-- +goose NO TRANSACTION`, `PRAGMA foreign_keys = OFF;`, one `StatementBegin…StatementEnd` block with `BEGIN IMMEDIATE; … COMMIT;` that creates `automation_runs_new` (today's columns + `input_json TEXT`, `error_kind` CHECK + `'input'`), copies every column, carries `sqlite_sequence`, drops, renames, recreates all six indexes and the `automation_runs_replay_cleanup` trigger, with `idx_automation_runs_queued_trigger … WHERE status = 'queued' AND trigger <> 'reply' AND input_json IS NULL`; then `PRAGMA foreign_keys = ON;`. Down rebuilds the table back the same FK-off way, first making the rows fit the old constraints: `UPDATE automation_runs SET error_kind = 'not_runnable' WHERE error_kind = 'input'`, and every queued run (with or without input, `trigger <> 'reply'`) other than the oldest per `(automation_id, trigger)` is set `status = 'cancelled'`, `error_kind = 'cancelled'`, `finished_at = now` before the old unique index is recreated — the old index allows one queued run per pair whatever its input; `input_json` is dropped, every row is kept. Test `TestMigration_AutomationRunsInputDown`, table-driven: (a) an `input` failure → `not_runnable`; (b) two queued input runs of one automation → the oldest stays queued, the other cancelled; (c) a queued run without input and a newer one with input → the oldest stays, the newer cancelled; (d) a queued input run older than one without → the oldest (the input run) stays; every case: down succeeds and step/output rows of all runs are still present. Mirror into `schema.sql` (comment on `input_json` and the index).

- [ ] **Step 4: Implement the Go side.** `enqueueRunTx`: skip the queued-row lookup when `r.InputJSON != nil`; the lookup otherwise adds `AND input_json IS NULL`; INSERT writes `input_json` (NULL when nil). `AutomationRun` scan reads `input_json`. `Automation.InputsJSON` in `scanAutomation`, `UpsertAutomationIndex` (`'[]'` via `withAutomationDefaults`).

- [ ] **Step 5: Regenerate schema mirrors and run the package**
  Run: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update && go test ./internal/db`
  Expected: PASS, including `TestSchemaDrift_*`, `TestAllTablesExist`, `TestRun_CoalescesSecondTrigger`, `TestRun_ReplyIsNeverCoalesced`, `TestEnqueue_*`.
  Also: `go test ./internal/automations -run 'Scheduler|Coalesc'` (scheduler coalescing guards) and `make lint-diff`.

- [ ] **Step 6: Commit** — `feat(db): automation start form columns and input runs never coalesce (#2683)` with the files above.

---

### Task 2: Parser `inputs:`, `ValidateInput`, hash, indexer, `trigger.input`, claim check

Depends on: Task 1

**Files:**
- Create: `internal/automations/inputs.go`, `internal/automations/inputs_test.go`, `internal/automations/executor_input_test.go`
- Modify: `internal/automations/recipe.go` (`topLevelKeys`, `Recipe.Inputs`, `applyFields`), `hash.go` (`approvalCanonical`, `ApprovalFields`), `indexer.go` (row build ~l.409, `indexFields`/`fieldsOf`), `sandbox.go` (`TriggerInfo.Input`, `jsObject`), `executor_run.go` (`triggerInfo`, `prepare`), `dryrun_memory.go` (`DryRunOptions.Input`)
- Test: `recipe_test.go`, `indexer_test.go`, `sandbox_test.go`

**Interfaces:**
- Consumes: Task 1's `db.AutomationRun.InputJSON`, `db.Automation.InputsJSON`, `db.ErrKindInput`.
- Produces:
  - `type InputType string` with `InputText, InputTextarea, InputSelect, InputToggle, InputNumber`.
  - `type InputField struct { Key, Label string; Type InputType; Options []string; Default any; Required bool; Min, Max *float64 }` with JSON tags `key,label,type,options,omitempty,default,omitempty,required,omitempty,min,omitempty,max,omitempty` (a toggle's normalised `Default` is always set, so `false` is written).
  - `Recipe.Inputs []InputField` (nil when none).
  - `func InputsJSON(fields []InputField) string` — `"[]"` for none; the normalised array otherwise (same bytes as the hash's `inputs` value).
  - `func ParseInputsJSON(s string) ([]InputField, error)` — reads the column (`""` and `"[]"` → nil).
  - `func ValidateInput(schema []InputField, raw []byte) (map[string]any, error)` — `raw == nil` means "no values given": returns defaults, or `*MissingInputError` for a required field without a default. Non-nil `raw` must be a JSON object ≤ `MaxInputJSONBytes`; refuses unknown keys, wrong types, select value outside options, number outside min/max or non-finite, string over 4096 bytes, `text` with a newline, a missing required field; fills absent keys with defaults (an optional field without a default stays absent). On an empty schema any non-nil `raw` is refused: `<this automation> has no start form`.
  - `type MissingInputError struct{ Label string }` — `Error()` is `needs its start form: <label>`; callers prefix the name (`<name> needs its start form: <label>`).
  - Constants `MaxInputFields = 10`, `MaxInputStringBytes = 4096`, `MaxInputJSONBytes = 16384`.
  - `TriggerInfo.Input map[string]any` — non-nil exactly when the recipe has inputs; `jsObject` writes `"input"` only then.
  - `DryRunOptions.Input json.RawMessage` (as landed; the raw `--input` bytes, validated inside) — nil = defaults (no required check: an in-memory draft preview is not a run).

- [ ] **Step 1: Parser tests** in `inputs_test.go`:
  - `TestRecipe_InputsParse`: the spec §1 example parses to four `InputField`s in order; `dry` has `Default == true`; `note` has `Default == nil`; a toggle without default normalises to `false`; `InputsJSON(r.Inputs)` equals a pinned string.
  - `TestRecipe_InputsRefused` table, each a `*ParseError` with a line and the pinned message: unknown field key (`unknown key "inputs[0].color"`, prefix `inputs[<i>].` passed to `mappingFields`), bad key pattern, duplicate key, 11 fields, `select` without options, 21 options, duplicate option, `options` on `text`, `min` on `text`, `min > max`, default not a number for `number`, default outside options, default outside min/max, `toggle` with `required: true`, label of 61 runes, `inputs` not a list, `required` without default on `trigger: {schedule: …}` → `a scheduled run has no one to fill project; give it a default` (same for `event` and `sync`), the same field on `trigger: {manual: true}` parses.

- [ ] **Step 2: Validator tests** — `TestValidateInput` table over the §1 schema: `nil` raw with a required-no-default field → `*MissingInputError{Label: "Project"}`; `{"project":"WT"}` → `{project:"WT", dry:true, days:7}` (no `note` key); `{"project":"XX"}` refused; `{"days":0}`/`{"days":91}`/`{"days":"7"}` (row `number_as_string`) refused; `{"dry":"yes"}` refused; `{"zzz":1}` refused; `null`, `[]`, `"x"`, `7` refused (`must be a JSON object`); a 4096-byte emoji `note` accepted and 4097 bytes refused (row `multibyte_boundary`); `text` with `\n` refused, `textarea` with `\n` accepted; raw of 16385 bytes refused; empty schema + `{}` refused with `has no start form`.

- [ ] **Step 3: Hash tests** in `recipe_test.go`:
  - `TestApprovalHash_InputsGoldenCanonicalBytes` — sibling of `TestApprovalHash_GoldenCanonicalBytes`: the §1 recipe's `approvalCanonical` ends `…,"concurrency":1,"inputs":[{"key":"project","label":"Project","type":"select","options":["WT","OPS"],"default":"WT","required":true},…]}` and its hex is pinned.
  - `TestApprovalHash_GoldenCanonicalBytes` and `TestApprovalHash_ArtifactsIsHashed` pass unchanged.
  - `TestApprovalFields_OrderAndCanonicalValues`: expected list becomes `…"artifacts", "inputs", "outputs", …` (inputs right after artifacts, mirroring the canonical order) with value `"[]"` for a recipe without inputs. AUTO-06 is amended in Task 10.
  - `indexer_test.go` `TestAuto06_ScheduleBudgetEditNeedsConfirmation`: add a case editing one input's `options` → needs confirmation.

- [ ] **Step 4: Run to verify failure** — `go test ./internal/automations -run 'TestRecipe_Inputs|TestValidateInput|TestApproval|TestAuto06'` → FAIL.

- [ ] **Step 5: Implement** `inputs.go` (`applyInputs(f map[string]*yaml.Node, r *Recipe) error`, called from `applyFields` after `applyTrigger`; each list item through `mappingFields(item, "inputs[i].", fieldKeys)`), add `"inputs"` to `topLevelKeys`, write `,"inputs":` in `approvalCanonical` when `len(r.Inputs) > 0`, add `{"inputs", InputsJSON(r.Inputs)}` to `ApprovalFields`. Re-run Step 4's command → PASS.

- [ ] **Step 6: Indexer + executor tests** (`executor_input_test.go`, with the existing executor fixture; every case asserts `run.InputTokens == 0` and no `automation_run_steps` rows when the run fails):
  - `TestIndexer_WritesInputsJSON` (`indexer_test.go`): no inputs → `'[]'`; §1 recipe → `InputsJSON(r.Inputs)`; a rescan after editing one label rewrites the column (`indexFields` includes `InputsJSON`).
  - `TestExecutor_TriggerInputFromRow`: a run with `input_json {"project":"OPS"}` → script `return trigger.input` yields `{project:"OPS", dry:true, days:7}`; a `NULL` row on a recipe whose required field has a default yields the defaults; a recipe without inputs → `trigger.input === undefined`.
  - `TestExecutor_InputCheckedAgainstSnapshot`: queue with `{"project":"OPS"}`, then the snapshot the run claims has options `[WT]` → `failed`, `error_kind = "input"`, error `the start form changed after this run was queued; run it again`.
  - `TestExecutor_NullInputMissingRequiredFails`: a `trigger='reply'` run and a `trigger='manual'` NULL run on a recipe with required-no-default → `failed`/`input`, error `<name> needs its start form: Project`.
  - `TestReplay_KeepsTriggerInput`: a run that waits (ask) and resumes through `prepareResume` sees the same `trigger.input`.
  - `sandbox_test.go` `TestSandbox_TriggerIsReadOnly`: add an inputs case — assigning `trigger.input.project` and `trigger.input = {}` both throw / stay unchanged, like the other keys.
  - `TestDryRunInMemory_InputDefaults` (`dryrun_memory_test.go`): `DryRunOptions{Input: nil}` → defaults; a given map is exposed as is.

- [ ] **Step 7: Implement.** `triggerInfo` computes `t.Input` first, before the `RunsAtSlot`, reply and event branches: when `r.Inputs` is non-empty, `ValidateInput(r.Inputs, rawOrNil(run.InputJSON))`; a `*MissingInputError` or a validation error becomes a typed `inputError` that `prepare` maps to `failedEnd(db.ErrKindInput, …)` with the two pinned messages (NULL → missing message with `a.Name`; stored → "changed" message). `jsObject` adds `"input"` when `t.Input != nil` (freeze it like `events`). `DryRunInMemory` fills `Trigger.Input` from `opts.Input` or the defaults.

- [ ] **Step 8: Run** — `go test ./internal/automations` → PASS (including `TestExecutor_EventRunExposesTriggerEvents`, `_NonEventRunHasNoEvents`, `TestRecipe_RejectsUnknownKeyAndBadSlug`, `TestRecipe_FrontmatterShape`, `TestRecipe_ParsesSwiftWrittenFrontmatter`, built-in hash pins under `internal/automations/builtin`: also `go test ./internal/automations/...`). `make lint-diff` clean.

- [ ] **Step 9: Commit** — `feat(automations): start form schema, validator and trigger.input (#2683)`.

---

### Task 3: CLI `--input` on `run`/`dry-run`/`preview`, `show`/`runs` keys, rerun copy

Depends on: Task 2

**Files:**
- Modify: `cmd/automations.go` (flags `autoFlags.Input`, `show --json` `inputs`), `cmd/automations_run.go` (`queueRun`, `runAutomationsRun`, `runAutomationsDryRun`, `queueBuiltinRun`/`queueWatchRun` refusals), `cmd/automations_list.go` (`runs --json` `input`), `cmd/automations_preview.go` (`--input` → `DryRunOptions.Input` through `authoring.EvaluateDraft`; add the option to `authoring.DraftTarget` or its options struct — the implementer picks the existing carrier), `cmd/sync.go` (`towerActDeps.RunNow` passes `nil` input for now)
- Test: `cmd/automations_test.go`, `cmd/automations_preview_test.go`

**Interfaces:**
- Consumes: `automations.ValidateInput`, `ParseInputsJSON`, `MissingInputError`, `db.EnqueueRequest.InputJSON`.
- Produces: `func queueRun(cfg *config.Config, database *db.DB, a *db.Automation, since string, rerunOf int64, input json.RawMessage) (queuedRun, error)` — `input == nil` means "not given"; refusals are `*inboxfeed.CannotRunError`; a missing required field is a `CannotRunError` wrapping `*automations.MissingInputError` (`errors.As` works) with text `<name> needs its start form: <label>`. Flag `--input '<json object>'` on `run`, `dry-run`, `preview`.

- [ ] **Step 1: Write the failing tests** (`cmd/automations_test.go`, with `newAutoCLI` + `indexRecipe`; recipe = spec §1 with `trigger: {manual: true}`):
  - `TestAutomationsCLI_RunInputInvalidQueuesNothing`: `run <id> --input '{"days":0}'` exits non-zero, stderr contains `days`, `SELECT COUNT(*) FROM automation_runs` = 0.
  - `TestAutomationsCLI_RunWithoutInputNeedsRequired`: `run <id>` (no `--input`, also under the agent marker env) → non-zero, `Acme needs its start form: Project`, no row.
  - `TestAutomationsCLI_RunInputStored`: `run <id> --input '{"project":"OPS"}' --json` → keys exactly `TestAutomationsCLI_RunJSONKeys`' set, the row's `input_json` = `{"days":7,"dry":true,"project":"OPS"}` (normalised, sorted keys); a second identical run → a second row (`coalesced:false`).
  - `TestAutomationsCLI_RerunInputPrecedence`: R stored `{"project":"OPS"}`; `run --rerun-of R` → new row with R's input; `run --rerun-of R --input '{"project":"WT"}'` → `WT`.
  - `TestAutomationsCLI_RerunCopyAfterFormChanged`: R has input, recipe re-indexed without `inputs` → `run --rerun-of R` queues with `input_json IS NULL`; recipe re-indexed with options `[WT]` and R holds `OPS` → refused `the start form changed since run R; pass --input` (pinned text), no row.
  - `TestAutomationsCLI_RunInputOnRecipeWithoutForm`: `--input '{}'` on a recipe without inputs → refused `<name> has no start form`; on a built-in → same message; on a watch recipe → `a watch run takes no start form values; its fields use their defaults`.
  - `TestAutomationsCLI_DryRunInput`: `dry-run <id> --input '{"project":"OPS"}' --json` runs `return trigger.input` and the run's `input_json` is stored; invalid input → non-zero, no row.
  - `TestAutomationsCLI_ShowJSONKeys`: add `"inputs"`; value `[]` for the existing recipe, the normalised array for §1.
  - `TestAutomationsCLI_RunsStepsOutputsJSONKeys`: add `"input"` (`null` for a run without input).
  - `validate --json` is unchanged: the form is already at `fields.inputs` (Task 2; absent without a form or on a parse error, pinned by `TestAutomationsCLI_ValidateJSONFields`) — the editor's Look-step Dry run reads it there (Task 5).
  - `cmd/automations_preview_test.go` `TestAutomationsPreview_Input`: `preview --stdin --json --input '{"project":"OPS"}'` → the result's script return shows `OPS`; invalid input → error before any model call.

- [ ] **Step 2: Run to verify failure** — `go test ./cmd -run 'TestAutomationsCLI_(RunInput|RunWithoutInput|Rerun|DryRunInput|ShowJSONKeys|RunsSteps)|TestAutomationsPreview_Input'` → FAIL.

- [ ] **Step 3: Implement.** In `queueRun`, after `notRunnableReason`: parse `a.InputsJSON`; when `input == nil && rerunOf != 0` copy `prev.InputJSON` (skip when the schema is empty); `ValidateInput(schema, input)`; marshal the normalised map (sorted keys) into `EnqueueRequest.InputJSON` for every run of a recipe with inputs — defaults included, so `runs --json` shows what ran and the run is never coalesced; a recipe without inputs keeps `InputJSON == nil`. A copied input that fails validation is refused with `the start form changed since run <R>; pass --input`. `runTrigger` keeps returning the trigger and also returns `prev` so the copy does not read the run twice. `dry-run` validates before `EnqueueAutomationRun` and passes `InputJSON`. Update the one other caller (`cmd/sync.go` RunNow) to pass `nil`.

- [ ] **Step 4: Run** — `go test ./cmd -run 'Automations|Auto0|Inbox|Tower'` → PASS (guards: `TestAuto09_RunCommandOnlyQueues`, `TestAutomationsCLI_RunJSONKeys`, the reply/builtin/watch run tests). `make lint-diff` clean.

- [ ] **Step 5: Commit** — `feat(cli): automations run/dry-run/preview --input (#2683)`.

---

### Task 4: Desktop core — models, CLI args, `StartFormPrefill`, `StartFormModel`, `AutomationRunLauncher`

Depends on: Task 3

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/StartForm.swift` (`StartFormField`, `StartFormValue`, `StartFormPrefill`), `WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/StartFormModel.swift`, `WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/AutomationRunLauncher.swift`, `WatchtowerKit/Tests/Fixtures/automations/start_form_prefill_cases.json` (shared with Task 9)
- Modify: `Sources/WatchtowerCore/Models/AutomationModels.swift` (`Automation.inputs` from `inputs_json`, `AutomationRun.input` from `input_json`), `Sources/WatchtowerCore/Services/Automations/AutomationsCLI.swift` (`Op.run`, `Op.dryRun`, `Op.preview` + methods), `Sources/WatchtowerCore/Services/Automations/AutomationSavePlan.swift` (`"inputs"` Changed line)
- Test: `WatchtowerDesktop/Tests/Core/StartFormPrefillTests.swift`, `StartFormModelTests.swift`, `AutomationRunLauncherTests.swift`, `AutomationsCLITests.swift`, `AutomationQueriesTests.swift`

**Interfaces:**
- Consumes: CLI flags `--input` on `run`/`dry-run`/`preview` (Task 3); columns from Task 1.
- Produces:
  - `package struct StartFormField: Codable, Equatable, Sendable { key, label: String; type: Kind; options: [String]; defaultValue: StartFormValue?; required: Bool; min, max: Double? }`, `Kind: String` = `text, textarea, select, toggle, number` (unknown kind decodes and renders as `text`).
  - `package enum StartFormValue: Codable, Equatable, Sendable { case string(String), number(Double), bool(Bool) }`.
  - `package enum StartFormPrefill { static func defaults(_ schema: [StartFormField]) -> [String: StartFormValue]; static func values(schema: [StartFormField], from remembered: [String: StartFormValue]?) -> [String: StartFormValue] }` — the spec §2 rule (fit = type, select option still present, number in bounds, string ≤ 4096 UTF-8 bytes).
  - `Automation.inputs: [StartFormField]` (`[]` on `'[]'` or undecodable), `AutomationRun.input: [String: StartFormValue]?`.
  - `AutomationsCLI.Op.run(Int64, rerunOf: Int64? = nil, input: [String: StartFormValue]? = nil)`, `.dryRun(Int64, input: …? = nil)`, `.preview(slug:workbench:builtin:input: …? = nil)`; `--input <sorted-keys JSON>` appended last, only when non-nil. Methods gain the same defaulted parameter.
  - `@MainActor @Observable package final class StartFormModel` — `init(subject: StartFormSubject, initial: [String: StartFormValue], prefilled: Bool)`; `values`, `numberText[key]`, `inlineError: String?`, `notice: String?` ("Finish this form first", shown above the buttons, cleared on the next edit), `var canRun: Bool` (false while a required field is empty or a number text does not parse/fit), `func payload() -> [String: StartFormValue]`.
  - `package struct StartFormSubject: Equatable, Sendable { id: Int64; name: String; lead: String; inputs: [StartFormField]; mode: Mode }`, `Mode = run, dryRun, preview(text: String, slug: String?, workbench: Int64?, builtin: String?)`; `lead` = the description's first paragraph (the existing confirm dialog's text helper).
  - `@MainActor package protocol StartFormPresenting: AnyObject { func present(_ model: StartFormModel, submit: @escaping @MainActor ([String: StartFormValue]) async -> String?) async; func bringForward() }` — `submit` returns nil on success (the presenter closes) or the message to show inline; `present` returns when the panel closes.
  - `@MainActor package final class AutomationRunLauncher` — `init(cli: AutomationsCLI, presenter: StartFormPresenting?)`; `enum Outcome: Equatable { case ran(AutomationsCLI.RunResult), dryRan(AutomationsCLI.DryRunResult), previewed(AutomationDraftEntry.Result), cancelled }`; `func run(_ subject: StartFormSubject, rerunOf: Int64? = nil, remembered: [String: StartFormValue]? = nil) async throws -> Outcome`; `var formIsOpen: Bool`; `static func formIsConfirmation(_ inputs: [StartFormField]) -> Bool` (`!inputs.isEmpty`).

- [ ] **Step 1: Write the failing tests**
  - `StartFormPrefillTests`: reads `start_form_prefill_cases.json` (repo-relative from `#filePath`, as `RecipeFrontmatterTests.testRenderMatchesSharedFixture` does) — each case `{schema, remembered, want}`; cases: key removed, option gone, number out of range, string over 4096 bytes, type changed (number→toggle), nil remembered → defaults, required with neither → absent.
  - `StartFormModelTests`: `testRunDisabledWhileRequiredEmpty`; `testNumberTextParsing` (`"7"` → 7, `"7.5"` ok, one rule on both platforms: `.` and the injected locale's decimal separator are accepted — under `ru_RU` `"7,5"` → 7.5, under `en_US` `"7,5"` → `canRun == false`; `""`/`"1e400"` → false; out of min/max → false with the field's message); `testTextStripsNoNewlineTextareaKeeps`.
  - `AutomationsCLITests`: `testRunArgsWithInput` → `["automations","run","5","--json","--input","{\"days\":7,\"project\":\"OPS\"}"]` (match today's arg order, `--input` last); `testRerunArgsWithInput` has both `--rerun-of` and `--input`; `testDryRunArgsWithInput`; `testPreviewArgsWithInput`; every existing no-input args test unchanged.
  - `AutomationQueriesTests.testAutomationInputsDecoded`: a row with `inputs_json` of the §1 schema → four fields; `'[]'` → empty; garbage → empty.
  - `AutomationRunLauncherTests` (fake presenter + fake CLI runner recording args):
    - `testNoInputsRunsWithSameArgs` — no presenter call, args equal today's.
    - `testCancelQueuesNothing` — presenter closes without submit → `.cancelled`, runner saw no `run` call.
    - `testSubmitSendsInputJSON` — submit `{project: OPS}` → one `run … --input` call, `.ran`.
    - `testValidatorMessageKeepsFormUp` — runner throws the CLI message → `submit` returns it (inline), the presenter is still open, a second submit succeeds.
    - `testRerunOpensPrefilledFormAndSendsBothFlags` — `remembered` from run R → the model's initial values equal `StartFormPrefill.values(…)`, `prefilled == true`, args carry `--rerun-of R --input J`.
    - `testNewFormUsesDefaults` — no `remembered` → initial values equal `StartFormPrefill.defaults`, even when the subject's earlier run had other values.
    - `testSecondFormWhileOneIsOpenIsRefused` — a second `run` while `formIsOpen` → `bringForward()` called, the open model's `notice == "Finish this form first"`, `.cancelled`, one CLI call in total.
    - `testDryRunAndPreviewModes` — modes route to `dryRun(_:input:)` / `preview(…input:)`.
  - `AutomationProposalDraftTests.testInputsChangeLine` (the file that pins `AutomationSavePlan`'s Changed lines): an `"inputs"` change reads `Start form changed`.

- [ ] **Step 2: Run to verify failure** — `make test-swift FILTER='StartFormPrefillTests|StartFormModelTests|AutomationRunLauncherTests|AutomationsCLITests|AutomationQueriesTests|AutomationProposalDraftTests'` → FAIL (build errors).

- [ ] **Step 3: Implement** the types and the launcher (no AppKit in WatchtowerCore; the presenter is injected). Write the shared fixture first, from the Go validator's rules.

- [ ] **Step 4: Run** the Step 2 command → PASS; also `make test-swift FILTER='QuickRunCenterTests|TrayRunAutomationMenuTests|BuiltinAutomationCardModelTests|WorkbenchHeaderAutomationButtonsTests'` (no-input args guards) → PASS. `make lint-swift` clean.

- [ ] **Step 5: Commit** — `feat(desktop): start form model, prefill and run launcher (#2683)`.

---

### Task 5: Mac start form panel, wired into every manual path

Depends on: Task 4

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Automations/StartFormView.swift` (SwiftUI, DesignKit only), `WatchtowerDesktop/Sources/App/AutomationStartFormPanel.swift` (`NSPanel` presenter implementing `StartFormPresenting`)
- Modify: `Sources/WatchtowerCore/Services/Automations/QuickRunCatalog.swift` (`QuickRunRow.inputs`), `QuickRunCenter.swift` (`launch` through the launcher; `activate` skips `pendingConfirm` when the row has inputs), `TrayRunAutomationMenu.swift` (no alert for a row with inputs), `AutomationsViewModel.swift` (`runNow`, `rerun`, `dryRun` through the launcher), `WorkbenchAutomationButtonsModel.swift` (`.confirmThenRun` becomes `.run` when the button's automation has inputs; `AutomationHeaderButton` gains `hasInputs`), `AutomationEditorCenter.swift` (Look-step Dry run through the launcher in `.preview` mode), `Sources/App/AppState+Automations.swift` (build one launcher with the panel, hand it to `QuickRunCenter` and `AutomationsViewModel`), `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`
- Test: `WatchtowerDesktop/Tests/Core/QuickRunCenterTests.swift`, `TrayRunAutomationMenuTests`, `AutomationsViewModelTests`, `WorkbenchHeaderAutomationButtonsTests`, `AutomationEditorCenterTests`, `WatchtowerDesktop/Tests/AutomationStartFormPanelTests.swift` (top-level `Tests/`, where the App-target tests such as `ActivationPolicyTests` live)

**Interfaces:**
- Consumes: Task 4's `AutomationRunLauncher`, `StartFormModel`, `StartFormPresenting`, `StartFormSubject`, `Automation.inputs`, `AutomationRun.input`.
- Produces: `QuickRunRow.inputs: [StartFormField]`; `AutomationHeaderButton.hasInputs: Bool`; `AutomationStartFormPanel` (App) — Task 6 reuses it for launcher presses.

- [ ] **Step 1: Write the failing tests**
  - `QuickRunCenterTests.testInputsRecipeRunsThroughForm`: a runnable row with inputs and `asksFirst == true` → no `pendingConfirm`, presenter shown once, submit → `.started`, watch registered with the right origin.
  - `QuickRunCenterTests.testInputsFormCancelledRunsNothing`: the presenter closes without a submit → new `Outcome.cancelled`, `lastError == nil`, nothing watched.
  - `TrayRunAutomationMenuTests.testInputsRecipeOpensFormNotAlert`.
  - `AutomationStartFormPanelTests.testJoinsAllSpaces`: the panel's `collectionBehavior` contains `.canJoinAllSpaces` and `.fullScreenAuxiliary`; `testBecomesKey`: `canBecomeKey == true`, and after `present` the panel is the key window with the first field as first responder.
  - `AutomationsViewModelTests.testRunNowWithInputsGoesThroughLauncher` (covers card Run now, workbench ⚡ and the Inbox menu's Run Now, which all call `runNow`), `testRerunPrefillsFromRun` (`rerun(id, runID:)` reads that run's `input` and passes it as `remembered`), `testDryRunWithInputsShowsForm`, `testRunNowWithoutInputsUnchanged`.
  - `WorkbenchHeaderAutomationButtonsTests.testConfirmRecipeWithInputsRunsThroughFormOnly`; `testAuto09_HeaderButtonOnlyQueues` unchanged.
  - `AutomationEditorCenterTests.testLookDryRunWithInputsShowsForm` — the draft's form comes from the `validate --json` result the editor already holds, at `fields.inputs` (absent = no form, or the draft did not parse); Dry run with a non-empty list opens the form and runs `preview … --input`.

- [ ] **Step 2: Run to verify failure** — `make test-swift FILTER='QuickRunCenterTests|TrayRunAutomationMenuTests|AutomationsViewModelTests|WorkbenchHeaderAutomationButtonsTests|AutomationEditorCenterTests|AutomationStartFormPanelTests'` → FAIL.

- [ ] **Step 3: Implement the panel.** `NSPanel` subclass with `.nonactivatingPanel`, `canBecomeKey == true` (a non-activating panel over another app gets no keyboard input otherwise: fields, Esc and ↩ would be dead), `makeKeyAndOrderFront` on present, the first field focused, `collectionBehavior` `.canJoinAllSpaces` + `.fullScreenAuxiliary`, floating level, centred on the screen holding the mouse/key window (Spotlight-like), hosting `StartFormView`: title = name, lead paragraph, one DesignKit row per field (select = picker, textarea = multi-line editor, toggle, number = text field with the min–max hint), inline error under the form (the validator's message), "Rerun: values from run #<R>" note when `prefilled` (the mockup's text), **Cancel** (Esc) and **Run** (↩; ⌘↩ inside a textarea), Run disabled while `!model.canRun`. Closing the panel or quitting the app ends `present` without a submit. Follow `docs/design/desktop-style-guide.md` (tokens, components) — the floating panel itself is exception D13.

- [ ] **Step 4: Wire the paths** listed under Files; existing no-input paths keep their current code path.

- [ ] **Step 5: Run** Step 2's command → PASS; plus `make test-swift FILTER='BuiltinAutomationCardModelTests|InboxTrackPaneTests|CustomTrackControllingTests|WatchTrackControlsTests|RunAutomationCommandTests|RunAutomationShortcutTests'`. `make lint-swift` clean.

- [ ] **Step 6: Shots.** Register in `DesignShotCatalog.all` on fixture data (neutral `ACME` sample from the mockup): `automation-start-form` (`make desktop-shots` renders light and dark), `automation-start-form-error` (Days back 120 → inline error), `automation-start-form-prefilled`. Run `make desktop-shots DESKTOP_SHOTS=build/desktop-shots/start-form` and compare by eye with the mockup.

- [ ] **Step 7: Owner review.** The controller files a review ask with the four shots attached (D13's exception is approved in the spec; this ask is the look of the panel). Fixes from it land in this task before it is merged into the umbrella.

- [ ] **Step 8: Commit** — `feat(desktop): start form panel on every manual run (#2683)`.

---

### Task 6: Keyboard launcher — leader + key sequences (spec §3.2, D11, D14)

Depends on: Task 4

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/AutomationKeySequences.swift` (storage + conflict rules), `WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/KeyLauncherModel.swift` (pure matcher/selection), `WatchtowerDesktop/Sources/App/GlobalHotKeyCenter.swift` (replaces `GlobalHotKey.swift`), `WatchtowerDesktop/Sources/App/KeyLauncherPanel.swift` (`NSPanel` presenter), `WatchtowerDesktop/Sources/Views/Automations/KeyLauncherView.swift`, `WatchtowerDesktop/Sources/Views/Automations/AutomationKeysRow.swift`
- Modify: `Sources/App/TrayAppDelegate.swift` (⌃⌥D through the center), `Sources/WatchtowerCore/Services/Automations/QuickRunCenter.swift` (`Origin.keys`), `Sources/Views/Automations/AutomationCardView.swift` (Keys row), `Sources/Views/Settings/GeneralSettings.swift` ("Automation leader key" row, recorder through a local `NSEvent` monitor), `Sources/Views/Common/KeyboardShortcutsView.swift` (lists the leader), `AutomationsViewModel.swift` (prune on the `allIDs` read, next to `AutomationFailureWatch`)
- Delete: `WatchtowerDesktop/Sources/App/GlobalHotKey.swift`
- Test: `WatchtowerDesktop/Tests/Core/AutomationKeySequencesTests.swift`, `KeyLauncherModelTests.swift`, `LeaderHotKeyTests.swift` (App target tests, fake registrar)

**Interfaces:**
- Consumes: `QuickRunCenter.activate(_:origin:)` (exists today; once Task 5 is in the umbrella it shows the start form — Task 6 does not wait for it, it runs in parallel with Task 5), `QuickRunCatalog` rows (`QuickRunRow`, its runnable/dimmed state and reasons).
- Produces:
  - `package struct KeyCombo: Codable, Equatable, Sendable { keyCode: UInt32; modifiers: UInt32 }` (Carbon values); `KeyCombo.defaultLeader` = ⌥Space (`kVK_Space`, `optionKey`).
  - `package enum PhysicalKey { static func label(keyCode: UInt16) -> Character?; static func keyCode(label: Character) -> UInt16? }` — a fixed table of the ANSI letter and digit key codes (`kVK_ANSI_A`… `kVK_ANSI_9`, hard-coded values so WatchtowerCore needs no Carbon) ↔ their US labels `a–z 0–9`; every other key → nil. Layout-independent by construction (D14).
  - `package final class AutomationKeySequences` — `init(defaults: UserDefaults, databasePath: String)`; keys `automations.keySequences` (`[String: String]`, key `<database path>|<automation id>`) and `automations.leaderKey` (`KeyCombo` JSON, or the string `"off"`; absent = `defaultLeader`); `func sequence(for id: Int64) -> String?`; `func set(_ seq: String?, for id: Int64, names: [Int64: String]) throws(KeySequenceError)` (`seq` = US labels from `PhysicalKey.label`); `func all() -> [Int64: String]`; `func prune(keeping ids: Set<Int64>)`; `var leader: KeyCombo?` (nil = off); `func setLeader(_ combo: KeyCombo?) throws(KeySequenceError)`.
  - `package enum KeySequenceError: Error, Equatable { case invalid; case notLetterOrDigit; case leaderNeedsModifier; case duplicate(name: String); case prefix(other: String, name: String); case reservedLeader }` — messages `Use 1–3 letters or digits`, `Use letter and digit keys`, `Use ⌘, ⌃ or ⌥ with a key` (`leaderNeedsModifier`), `Already starts <name>`, `<a> is the start of <b> (<name>)` (either direction), `Used by Watchtower` (⌃⌥D, ⌃⌘R, ⌥⌘0 and `KeyboardShortcutsView`'s list; a leader without ⌘/⌃/⌥ is `.leaderNeedsModifier`; a combo Watchtower uses is `.reservedLeader`).
  - `@MainActor @Observable package final class KeyLauncherModel` — `init(rows: [KeyLauncherRow])`; `typed: String`; `var visible: [KeyLauncherRow]` (all rows, sorted by sequence) with `func state(of row) -> .match(litCount: Int) | .dimmed`; `selection: Int64?`; `func press(keyCode: UInt16) -> Action?` (maps through `PhysicalKey.label`; a non-letter/digit key → `.shake`), `backspace()`, `moveSelection(by:)`, `confirm() -> Action?`, `cancel() -> Action`; `enum Action: Equatable { case activate(QuickRunRow), close, shake }`. A typed key that matches no row returns `.shake` and leaves `typed` unchanged; the full sequence of one row returns `.activate(row)` (QuickRunCenter decides run / open card / open run, as for the palette).
  - `package struct KeyLauncherRow: Equatable { row: QuickRunRow; sequence: String }`.
  - `@MainActor final class GlobalHotKeyCenter` (App) — one `InstallEventHandler`, signature `'WTHK'`; `func register(_ combo: KeyCombo, handler: @escaping () -> Void) -> Registration?` (nil when `RegisterEventHotKey` fails), `Registration.unregister()`; dispatch on `EventHotKeyID.id`. A `HotKeyRegistering` protocol wraps it so `LeaderHotKeyTests` can use a fake.
  - `QuickRunCenter.Origin.keys` — watched and notified like `.palette`.

- [ ] **Step 1: Write the failing tests**
  - `PhysicalKeyTests.testTableRoundTrips` (every `a–z 0–9` label round-trips; `kVK_ANSI_D` (2) ↔ `d`; Space/Slash/F1 → nil).
  - `AutomationKeySequencesTests.testPhysicalKeysIgnoreLayout`: a recording fed key codes 2 and 17 (`d`, `t`) stores `"dt"` whatever characters the event carried (`в`, `е` from a Russian layout); a key code outside the table → `.notLetterOrDigit`.
  - `AutomationKeySequencesTests`: `testValidSequences` (`"r"`, `"dt"`, `"a1z"` ok; `""`, `"abcd"`, `"D"` normalised to `"d"`, `"é"`/`" "`/`"-"` → `.invalid`); `testDuplicateAndPrefixRefused` (with 5→`"dt"` (Deploy test): `"dt"` → `.duplicate(name: "Deploy test")`, `"d"` → `.prefix(other: "dt", name: "Deploy test")`, `"dts"` → `.prefix`; `"ds"` ok); `testDeletedAutomationIsPruned` (`prune(keeping: [5])` drops 6's entry, keys of another database path untouched); `testLeaderDefaultsAndOff` (absent → ⌥Space, `setLeader(nil)` → stored `"off"`, ⌃⌥D → `.reservedLeader`, plain `A` → `.leaderNeedsModifier` with the message `Use ⌘, ⌃ or ⌥ with a key`); `testHandEditedDuplicateKeepsLowestID` (map with 5 and 9 both `"r"` → `all()` keeps 5's, 9 reported `.duplicate`).
  - `KeyLauncherModelTests` (rows `r` Release, `ds` Deploy stage, `dt` Deploy test, `m` Mail digest disabled): `testPrefixHighlightsAndFullSequenceRuns` (press key code of `d` → `ds`/`dt` `.match(litCount: 1)`, `r`/`m` `.dimmed`, no action; key code of `t` → `.activate(Deploy test row)`); `testMatchesByKeyCode` (the same key codes match while the event's characters are Cyrillic — the model never sees characters); `testNoMatchKeepsTypedKeys` (`d` then `x` → `.shake`, `typed == "d"`); `testBackspace`; `testArrowsAndReturnPickRow` (↓↓ ↩ → `.activate` of the second visible match); `testDimmedRowOpensCard` (`m` → `.activate(row)` whose row is the disabled one — QuickRunCenter's existing rule opens the card; assert through `QuickRunCenterTests`-style fake that the CLI saw no `run`); `testCancelRunsNothing` (`cancel()` → `.close`, no activate); `testEmptyState` (no rows → `visible.isEmpty`).
  - `LeaderHotKeyTests`: `testRegisterFailureIsShown` (fake registrar returns nil → `leaderStatus == .taken`, the card Keys row reads `⌥Space is taken by another app — change the leader in Settings` and the Settings row reads `Taken by another app — record another`; a later `setLeader` retries); `testLeaderPressOpensLauncherOnce` (second press while open closes it); `testQuickCaptureStillRegistered`; `testLeaderOffUnregisters` (`setLeader(nil)` → the fake registrar's registration is removed, a leader press is impossible, `leaderStatus == .off`, the card Keys row reads `The leader key is off — turn it on in Settings`, the Settings row shows `Off`) (⌃⌥D registered through the same center, its handler opens Quick Capture).

  - `KeyLauncherPanelTests.testJoinsAllSpaces`: the panel's `collectionBehavior` contains `.canJoinAllSpaces` and `.fullScreenAuxiliary`.

- [ ] **Step 2: Run to verify failure** — `make test-swift FILTER='PhysicalKeyTests|KeyLauncherPanelTests|AutomationKeySequencesTests|KeyLauncherModelTests|LeaderHotKeyTests'` → FAIL (build errors).

- [ ] **Step 3: Implement** `KeyCombo`, `AutomationKeySequences`, `KeyLauncherModel` in WatchtowerCore (no AppKit), then `GlobalHotKeyCenter` (moves `GlobalHotKey`'s Carbon code; one handler; check `hotKeyID.signature` and dispatch by `id`), switch `TrayAppDelegate` to it, delete `GlobalHotKey.swift`.

- [ ] **Step 4: Implement the launcher panel** — `NSPanel` (`.nonactivatingPanel`, `canBecomeKey == true`, floating, top-centre of the screen with the key window or the mouse, width 560), hosting `KeyLauncherView` (DesignKit: key chips lit up to `litCount`, name, workbench or "Personal", the palette's hint texts, dimmed rows at reduced opacity, selection highlight, shake on `.shake`, empty state `No key sequences yet — set Keys on an automation's card` + **Open Automations**). Keys reach the model through the panel's `keyDown` as `event.keyCode` only (local, no TCC; `characters` is never read). Esc, `resignKey` (click outside) and the leader again close it. `.activate(row)` closes the panel first, then calls `QuickRunCenter.activate(row, origin: .keys)` (Task 5's form panel appears for a recipe with inputs).

- [ ] **Step 5: Wire** the Keys row on the card (`AutomationKeysRow`: **Record** captures up to 3 key presses by `keyCode` through a local `NSEvent` monitor — ↩ or 1.5 s without a press ends it (a `Clock` injected for tests, no real waits), Esc cancels —, **Clear**, the `KeySequenceError` message or the leader-taken line under it, shows `⌥Space then w r` when set), the Settings leader row (record / **Turn off**), the pruning call, and the `UserDefaults` change observation that re-registers the leader and refreshes open launchers.

- [ ] **Step 6: Run** Step 2's command → PASS; plus `make test-swift FILTER='QuickRunCenterTests|TrayRunAutomationMenuTests|RunAutomationCommandTests|RunAutomationShortcutTests|AutomationsViewModelTests'`. `make lint-swift` clean.

- [ ] **Step 7: Shots.** `DesignShotCatalog`: `automation-key-launcher` (typed `d`; light and dark come from `make desktop-shots`), `automation-key-launcher-empty`, `automation-keys-row` (set, recording, prefix refusal, not a letter key, leader taken, leader off), `automation-leader-setting` (set, taken, off). They join Task 5's owner review ask if Task 5's has not been filed yet; otherwise a second review ask with these shots.

- [ ] **Step 8: Manual check (controller, at the phase gate):** ⌥Space from another app (Finder, Terminal) opens the launcher over it and typing reaches it without an Accessibility prompt; a run with a form shows the form over the same app.

- [ ] **Step 9: Commit** — `feat(desktop): automation key launcher — leader and key sequences (#2683)`.

---

### Task 7: Hub and tower — slice `inputs`, `automation_run` `input`, `inbox.act run_now` input, D12 refusals

Depends on: Task 3

**Files:**
- Modify: `internal/hub/slices/sources/workbench.go` (`workbenchAutomation.Inputs`, query reads `a.inputs_json`), `internal/hub/actions/handlers/automation.go` (`applyAutomationRun`), `internal/tower/api/inbox.go` (`ActParams.Input json.RawMessage \`json:"input,omitempty"\``, `CardAutomation.Inputs json.RawMessage \`json:"inputs,omitempty"\``), `internal/inboxfeed/cards.go` (fill `CardAutomation.Inputs` from `automations.inputs_json`, omitted when `'[]'`), `internal/inboxfeed/act.go` (`ActDeps.RunNow` signature, `runNow` passes `a.req.Params.Input`), `cmd/sync.go` (`towerActDeps.RunNow` → `queueRun(…, input)`; a `MissingInputError` with `input == nil` becomes the update message), `internal/tower/api/testdata/ActRequest.json` + `Feed.json` (a case with `input`/`inputs`), `internal/inboxfeed/testdata/inbox_feed_cases.json` if its cards carry automations, generated `WatchtowerInterface/…/Generated/*` and `internal/tower/interface_version.go` via `make gen-interface`
- Test: `internal/hub/slices/sources/workbench_test.go`, `internal/hub/actions/handlers/automation_test.go`, `internal/inboxfeed/act_test.go`, `internal/inboxfeed/cards_test.go` (or the feed test that pins `CardAutomation`), `cmd/inbox_approvals_tower_test.go` (or a new `cmd/tower_run_now_test.go`)

**Interfaces:**
- Consumes: `automations.ValidateInput`, `ParseInputsJSON`, `MissingInputError`; Task 3's `queueRun(…, input json.RawMessage)`.
- Produces:
  - Slice: `workbenchAutomation.Inputs json.RawMessage \`json:"inputs"\`` — always present, `[]` when none (the `inputs_json` text as is).
  - Hub param `input` (JSON object) on `automation_run`; refusals `failed(reasonInvalidParams, <validator message>)` and `failed(reasonConflict, "Update Watchtower on the iPhone to fill this automation's form")`.
  - `inboxfeed.ActDeps.RunNow func(ctx context.Context, automationID int64, input json.RawMessage) (int64, error)`.
  - Tower interface: `ActParams.input` (`RawJSON?` in Swift), `CardAutomation.inputs` (`RawJSON?`).

- [ ] **Step 1: Write the failing tests**
  - `TestWorkbenchAutomationsArePublishedPerWorkbench`: every automation carries `"inputs"` — `[]` for the existing rows, the normalised array for a row seeded with the §1 schema.
  - `TestAutomationRunWithoutInputNeedsDefaults`: no `input` param on a recipe whose required field has no default → `failed`, the update message, no run row; on a recipe whose fields all have defaults → applied, row `input_json` = the defaults.
  - `TestAutomationRunInputValidatedOnApply`: `input {"project":"OPS"}` after the row's `inputs_json` changed to options `[WT]` (the offline case) → `failed` with the validator's message, no row.
  - `TestAutomationRunWithInputQueuesWhileOneIsActive` (inputs counterpart of `TestARunningRecipeAnswersWithItsRun`): an active run exists → a new row with the input, `coalesced:false`. `TestARunningRecipeAnswersWithItsRun` unchanged.
  - `TestAutomationRunInputOnRecipeWithoutForm` → `failed` `has no start form`.
  - `TestInboxRunNowCarriesInput` (`act_test.go`): `inbox.act run_now` with `params.input` → the fake `RunNow` receives those bytes; without → `nil`.
  - `TestCardAutomationCarriesInputs`: a card of a recipe with inputs has `automation.inputs` equal to `inputs_json`; a recipe without inputs omits the key.
  - `TestInboxRunNowWithoutInputNeedsDefaults` (cmd, real `towerActDeps`): required-no-default, no input → refused `unsupported` with `Update Watchtower on the iPhone to fill this automation's form`, no row; with a valid input → a row holding it.

- [ ] **Step 2: Run to verify failure** — `go test ./internal/hub/... ./internal/inboxfeed -run 'Workbench|AutomationRun|InboxRunNow|CardAutomation' && go test ./cmd -run 'InboxRunNow'` → FAIL.

- [ ] **Step 3: Implement.** In `applyAutomationRun`, after the confirmation switch: parse `a.InputsJSON`; when the schema is non-empty, skip the `activeRun` early return (D5), call `ValidateInput(schema, r.Action.Params["input"] or nil)`, map a `MissingInputError` on a nil param to the update message, enqueue with `InputJSON`; a non-empty `input` on an empty schema is refused. `asksFirst && !confirmed` stays first (the phone sends `confirmed:true` with the sheet). Then `make gen-interface`.

- [ ] **Step 4: Run** — `go test ./internal/hub/... ./internal/inboxfeed ./internal/tower/... && go test ./cmd -run 'Inbox|Tower|Automations'` → PASS; `make gen-interface-check`; `make interface-test FILTER=GoldenRoundTripTests` → PASS (golden testdata updated). `make lint-diff` clean.

- [ ] **Step 5: Commit** — `feat(hub): start form values over automation_run and inbox run_now (#2683)`.

---

### Task 8: Authoring — skill section and splice keeps `inputs`/`artifacts`

Depends on: Task 2

**Files:**
- Modify: `internal/skills/shipped/create-automation.md` (section "Start form"), `WatchtowerDesktop/Sources/WatchtowerCore/Services/Automations/RecipeFrontmatter.swift` (`splice`)
- Test: `internal/automations/authoring/skill_examples_test.go` (the new example must parse), the skills phrase test (`grep -rn create-automation internal/skills/*_test.go`), `WatchtowerDesktop/Tests/Core/RecipeFrontmatterTests.swift`

**Interfaces:**
- Consumes: Task 2's parser (the skill's example must parse with `ParseRecipe`).
- Produces: `RecipeFrontmatter.splice(_:into:)` (same signature) that carries top-level `inputs:` and `artifacts:` blocks from the old frontmatter.

- [ ] **Step 1: Write the failing tests**
  - `RecipeFrontmatterTests.testSpliceKeepsInputsAndArtifacts`: a recipe whose frontmatter holds `artifacts: living` and a 2-field `inputs:` block (nested lists, comments) → after `splice(f, into:)` both blocks appear byte-identical before the closing `---`, the rendered keys are `f`'s, description and script unchanged. `testRenderOnlySpecKeys`, `testRenderMatchesSharedFixture` unchanged.
  - Skill: the phrase test asserts the section contains `trigger.input`, `inputs:`, and `give it a default`; `skill_examples_test.go` parses the new example recipe.

- [ ] **Step 2: Run to verify failure** — `go test ./internal/automations/authoring ./internal/skills && make test-swift FILTER=RecipeFrontmatterTests` → FAIL.

- [ ] **Step 3: Implement.** Skill section "Start form": when the owner asks for a form, write `inputs:`; the five types and every limit from Global Constraints; read values from `trigger.input` (an optional field without a default may be absent: `trigger.input.note ?? ""`); scheduled/event/sync recipes need a default for every required field; one example recipe (a manual "Weekly project report" with a select, a textarea, a toggle and a number; sample `ACME`). `splice`: collect each top-level `inputs:`/`artifacts:` key line with its indented continuation lines from the old block and insert them before the closing `---` of `render(f)`.

- [ ] **Step 4: Run** Step 2's command → PASS. `make lint-diff`, `make lint-swift` clean.

- [ ] **Step 5: Commit** — `feat(automations): authoring a start form (#2683)`.

---

### Task 9: iPhone — Kit models and params, the sheet, wiring tests, shots

Depends on: Task 7, Task 4

**Files:**
- Create: `WatchtowerKit/Sources/WatchtowerKit/Models/StartForm.swift` (Kit `StartFormField`, `StartFormPrefill` — same rule as Task 4, same fixture), `WatchtowerKit/Tests/WatchtowerKitTests/StartFormPrefillTests.swift`, `WatchtowerMobile/Sources/Features/StartForm/StartFormSheet.swift` + `StartFormSheetModel.swift`, `WatchtowerMobile/Tests/InboxRunNowFormWiringTests.swift`, `WatchtowerMobile/Tests/StartFormSheetModelTests.swift`, `WatchtowerMobile/Tests/ScreenshotTourTests+StartForm.swift`
- Modify: `WatchtowerKit/Sources/WatchtowerKit/Models/Workbench.swift` (`WorkbenchAutomation.inputs`, decoded with default `[]`), `WatchtowerKit/Sources/WatchtowerKit/Models/WorkbenchActionParams.swift` (`AutomationRunParams.input: [String: JSONValue]?`, `encodeIfPresent`), `WatchtowerKit/Tests/Fixtures/workbench/workbench.json` (one automation with `inputs`), `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json` (an `automation_run` case with `input`), `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxCardModel.swift` (`request(_:requestID:input:)`), `WatchtowerMobile/Sources/Features/Workbench/WorkbenchAutomationsView.swift`, `WorkbenchAutomationsModel.swift`, `BoardWriter.swift` (`runAutomation(_:workbenchID:confirmed:input:)`), `WatchtowerMobile/Sources/Features/Inbox/InboxCardDetailView.swift` (Run Now), the committed `.xcodeproj` via `make mobile-gen`
- Test: `WatchtowerKit/Tests/WatchtowerKitTests/WorkbenchMirrorFixtureTests.swift`, `WatchtowerKit/Tests/WatchtowerSyncTests/RelayPayloadTests.swift` (if it iterates `hub_contract_cases.json`), `WatchtowerMobile/Tests/AutomationRunWiringTests.swift`, `internal/hub/wire/contract_test.go` (reads the same fixture)

**Interfaces:**
- Consumes: slice `inputs` and hub `input` (Task 7); `ActParams.input`, `CardAutomation.inputs` as `RawJSON?` (Task 7's generated code); fixture `start_form_prefill_cases.json` (Task 4).
- Produces: `public struct StartFormField` (Kit, `Codable, Hashable, Sendable`, same JSON as Go's `InputField`), `public enum StartFormPrefill` (Kit), `WorkbenchAutomation.inputs: [StartFormField]`, `AutomationRunParams(workbenchID:confirmed:input:)` (`input` defaults to nil), `InboxCardModel.request(_ verb: ActVerb, requestID: String, input: RawJSON? = nil) -> ActRequest`; the phone decodes `card.automation?.inputs` (`RawJSON`) into `[StartFormField]` in `StartFormSheetModel`.

- [ ] **Step 1: Write the failing tests**
  - Kit `StartFormPrefillTests`: the same fixture cases as Task 4's Core test, same results.
  - `WorkbenchMirrorFixtureTests.testAutomationInputsDecoded` (fixture row with inputs) and `testAutomationWithoutInputsDecodes` (a payload without the key → `[]`); `testPermissionParams` gains `AutomationRunParams(workbenchID: 7, confirmed: true, input: ["project": .string("OPS")])` encoding `"input":{"project":"OPS"}`, and the existing two cases encode without an `input` key.
  - `hub_contract_cases.json` new case decodes in Kit and passes `go test ./internal/hub/wire`.
  - `AutomationRunWiringTests`: `testHubRefusalShownOnRow` (the hub refuses with "the start form changed…" or "Update Watchtower on the iPhone…" → the row shows that message with Dismiss, as today's refusals do); `testInputsRecipeOpensSheetAndSendsInput`; `testConfirmRecipeWithInputsSheetIsTheConfirmation` (no confirmation dialog, `confirmed: true` sent); `testNoInputsRecipeUnchanged` (same action, same params as today).
  - `InboxRunNowFormWiringTests`: `testRunNowWithInputsOpensSheet`; `testSheetSendsRunNowWithInput` (`ActRequest.params.input` holds the values); `testRunNowWithoutInputsSendsAsToday`; `testCancelSendsNothing`; `testRefusalShownOnCard` (the tower refuses `run_now` → the card shows the message).
  - `StartFormSheetModelTests`: `testRunDisabledWhileRequiredEmpty`, `testNumberBounds` (stepper clamps to min/max; a typed number follows Task 4's rule — `.` and the locale's decimal separator, the same cases as `testNumberTextParsing`), `testNewSheetUsesDefaults`.

- [ ] **Step 2: Run to verify failure** — `make kit-test FILTER='StartFormPrefillTests|WorkbenchMirrorFixtureTests|RelayPayloadTests' && make interface-test FILTER=InboxCardModel && make mobile-test MOBILE_FILTER='AutomationRunWiringTests|InboxRunNowFormWiringTests|StartFormSheetModelTests'` → FAIL.

- [ ] **Step 3: Implement.** One SwiftUI sheet per the mockup's iPhone frame (Cancel / name / Run in the nav bar, a `Form` with one row per field, select as a navigation picker, number with a stepper, footer "Runs on your Mac. You'll get a notice when it ends."). Values encode as `JSONValue`. Run disabled while a required field is empty. `make mobile-gen` after adding files.

- [ ] **Step 4: Run** Step 2's command → PASS; `go test ./internal/hub/wire` → PASS; `make lint-swift` clean (covers Kit, Interface and the phone).

- [ ] **Step 5: Shots.** `ScreenshotTourTests+StartForm.swift` adds the sheet from the workbench list and from Inbox Run Now on fixture data; `make mobile-shots` and compare with the mockup. Attach the two shots to Task 5's review ask (or a follow-up ask if it is closed).

- [ ] **Step 6: Commit** — `feat(mobile): start form sheet for workbench runs and Inbox Run Now (#2683)`.

---

### Task 10: Docs, inventory, user guide

Depends on: Task 5, Task 6, Task 7, Task 8, Task 9

**Files:**
- Modify: `docs/features/automations.md` (section "Start form": schema, `inputs_json`/`input_json`, `ValidateInput` and its four callers, claim-time check, D5/D8/D10/D12, the Mac launcher and panel, the phone sheet, hub/tower params), `docs/features/README.md` (the automations summary names `inputs_json`, `input_json`, migrations 00221 and 00222, `--input`, error_kind `input`), `docs/inventory/automations.md` (AUTO-06: `inputs` is a hashed field, guard `TestApprovalFields_OrderAndCanonicalValues` + `TestApprovalHash_InputsGoldenCanonicalBytes`; AUTO-09: "except a Reply press or a run with input", the hub queues a new run for a recipe with inputs, guard `TestRun_InputIsNeverCoalesced`, `TestAutomationRunWithInputQueuesWhileOneIsActive`), any note that pins the workbench slice or `AutomationRunParams` (`grep -rln 'automation_run\|AutomationRunParams' docs/features`)
- Create: `docs/guide/features/automations-start-form.md` (follow `docs/guide/WRITING.md`; ≤ 8192 bytes without learn cards), linked from `docs/guide/features/automations.md`, `docs/guide/features/iphone-workbench.md` and the guide index (`docs/guide/README.md`)

- [ ] **Step 1: Write** the docs above; the guide page covers asking the chat for a form, what the form looks like on the Mac and the iPhone, Rerun prefill, scheduled recipes using defaults, and the "Update Watchtower on the iPhone" message.
- [ ] **Step 2: Run** — `go test ./docs/guide` → PASS (size cap, links); `make lint-diff` clean.
- [ ] **Step 3: Commit** — `docs(automations): start form (#2683)`.

---

## Notes for the controller

- Parallel lanes: after Task 3, Task 4 and Task 7 can run in parallel; Task 8 can run in parallel with Task 3 onward (it needs only Task 2). Task 9 waits for Task 7 and Task 4: Task 4 is the only writer of `start_form_prefill_cases.json`, Task 9 only reads it. Task 6 runs after Task 4, in parallel with Task 5. Both touch `QuickRunCenter.swift` and `AutomationsViewModel.swift`: Task 5 merges into the umbrella first; Task 6's lane then merges the umbrella into its branch (resolving there, keeping Task 5's launcher path and adding `Origin.keys` and the pruning call), reruns its Step 6 filters, and only then merges into the umbrella. If Task 6 finishes first it waits for Task 5.
- Phase gate after Task 3 (Go phase) and once Tasks 5, 6, 8 and 9 are all in the umbrella (Swift phase; whichever lands last triggers it): full `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `scripts/leak-check.sh`.
