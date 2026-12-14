# Coach v2 Phase A — measure an edit by its own signal — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every new coach proposal names the signal it should move. The verdict compares that signal per session before and after Accept, and a cut is filed only when the edit's own signal did not move.

**Architecture:** Signal counters live next to the hints in `internal/agentreport`, fed by the same `HintInput` that `BuildOverview` already assembles. `coach.Measure` sums them across workbenches and `Metrics.OfSignal` turns them into rates. `coach_proposals` gains `signal`, `signal_arg`, `context_baseline` and `context_value`, and its verdict CHECK gains `not_measured`. On a v2 row, the existing `baseline` and `verdict_value` columns hold the deciding signal, and the `context_*` columns hold the workbench-wide metric for display. The verdict write becomes a compare-and-set on the verdict, so two writers never both decide one row.

**Tech Stack:** Go 1.26 with SQLite (goose migrations, SQLCipher driver); SwiftUI Desktop (WatchtowerCore, GRDB).

**Spec:** `docs/superpowers/specs/2026-12-03-coach-v2-design.md` (approved, ask #2065)

## Global Constraints

- Signal ids, exactly: `repeat_runs`, `fail_streaks`, `serial_subagents`, `owner_wait`, `compactions`, `repeat_reads`, `denied`, `interrupts`, `spec_findings`, `none`.
- `signal_arg` is empty, or 1–64 characters of `[A-Za-z0-9_.:/-]`. Only `denied` takes an arg; every other id requires it empty.
- Thresholds stay as they are: `judgeAfter` 14 days, `judgeGiveUp` 42 days, `judgeMinSessions` 5, `judgeImprovement` 0.10, `baselineWindow` 14 days. Lower is better for every signal.
- `metric` stays required with the same CHECK (`corrections`, `task_cost`, `owner_loop`, `review_findings`).
- Pre-v2 rows (`signal = ''`) are never cut by the judge and keep their verdict on the metric. They are never re-measured *on a signal* (none was recorded). The existing one-time per-agent re-measure (`RemeasureMixedBaselines`) still applies to them exactly as today; it skips only rows that have a signal.
- Hints keep their evidence (AGENTLOG-07). Transcripts store no text, and `signal_arg` is a name, never text (AGENTLOG-01).
- Copy: the tile caption is "Desktop review comments per first round". The pre-v2 label is "judged by the workbench-wide metric (before v2)". The `not_measured` line is "not measured · the coach cannot count this edit".
- The 3-slot weekly cap and the COACH-01 destination sets do not change.
- Public repo: no live-install data in tests, fixtures or docs.
- Inner loop: run only the touched package's tests (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make lint-diff`, plus `make lint-swift` for Swift). The full gate runs once, on the umbrella, before its PR.

## Review Focus

1. **A pre-v2 proposal that is still open at upgrade time and gets accepted afterwards** has no signal. It must be measured and judged on its metric, show the pre-v2 label, and never be cut. Test: Task 4 `TestJudge_PreV2OpenAcceptedAfterUpgradeNotCut`.
2. **`RemeasureMixedBaselines` on an install whose one-time key is not yet written** (a fresh install, or one restored from an old backup) would overwrite a v2 row's signal baseline with the metric. It must skip rows with a signal. Test: Task 4 `TestRemeasureSkipsSignalRows`.
3. **`denied` with an arg that never fired before Accept** gives a zero baseline. That must end as `too_little_data`, never `works` (no division by zero, no false win). Test: Task 4 `TestJudge_ZeroSignalBaselineIsTooLittleData`.
4. **An owner-customised `coach.propose` prompt** that predates v3 returns proposals without `signal`. The weekly pass must write none of them, keep running, and fail nothing. Test: Task 3 `TestValidate_ReplyWithoutSignalWritesNothing`.
5. **The Desktop reading rows or CLI JSON without the new fields** (Home reads the table directly; an older CLI omits the fields) must show the pre-v2 presentation instead of crashing. Test: Task 6 `testDecodesWithoutSignalFields`.

## Lanes

Task 1 and Task 2 have no dependencies and run in parallel. Tasks 3, 4, 5 and 6 each depend on both Task 1 and Task 2 (Task 6 on Task 1 for the signal-label golden file, on Task 2 for the generated test schema) and run in parallel lanes after them. Task 7 depends on 3–6. Each lane gets its own worktree off `feature/coach-v2`, and the controller merges each lane locally.

---

### Task 1: Signal counters in agentreport, `Metrics.OfSignal` in coach

**Depends on:** none

**Files:**
- Create: `internal/agentreport/signals.go`, `internal/agentreport/signals_test.go`, `internal/agentreport/testdata/signal_labels.json`
- Modify: `internal/agentreport/hints.go` (Hint fields, fill in `Hints`), `internal/agentreport/build.go` (`Overview.Signals`), `internal/coach/metrics.go`, `internal/coach/metrics_test.go`

**Interfaces:**
- Produces (agentreport):
  - `const SignalRepeatRuns = "repeat_runs"`, and the same for every id in Global Constraints (`SignalFailStreaks`, `SignalSerialSubagents`, `SignalOwnerWait`, `SignalCompactions`, `SignalRepeatReads`, `SignalDenied`, `SignalInterrupts`, `SignalSpecFindings`, `SignalNone`).
  - `func ValidSignal(id, arg string) bool`
  - `var HintSignal = map[string]string{"H1": SignalRepeatRuns, "H3": SignalSerialSubagents, "H4": SignalOwnerWait, "H5": SignalFailStreaks, "H6": SignalCompactions, "C3": SignalRepeatReads, "T2": SignalDenied, "T3": SignalInterrupts}`
  - `func SignalLabel(id, arg string) string` returns English copy. `repeat_runs` → "repeat build/test runs per session"; `fail_streaks` → "runs in failure streaks per session"; `serial_subagents` → "back-to-back subagents per session"; `owner_wait` → "owner-wait share of active time"; `compactions` → "compactions per session"; `repeat_reads` → "repeat file reads per session"; `denied` → "denied calls per session", or "denied <arg> calls per session" when arg is set; `interrupts` → "interrupts per session"; `spec_findings` → "findings per first-round spec review"; `none` → "not counted".
  - `internal/agentreport/testdata/signal_labels.json`: `[{"id","arg","label"}]` for every id (plus `denied` with arg `"git"`), written by `TestSignalLabels_Golden` under `-update` and compared otherwise. The Swift label table (Task 6) is tested against this file, so the Mac and the CLI never show different labels.
  - `type SignalCounts struct { RepeatRuns, FailStreaks, SerialSubagents, Compactions, RepeatReads, Denied, Interrupts int; DeniedByVerb, DeniedByTool map[string]int }`, plus `func (c *SignalCounts) Add(o SignalCounts)`.
  - `func CountSignals(in HintInput, sessions []string) SignalCounts`
  - `Hint` gains `Signal string \`json:"signal,omitempty"\`` and `Value float64 \`json:"value,omitempty"\``.
  - `Overview` gains `Signals SignalCounts \`json:"-"\``.
- Produces (coach): `Metrics` gains `Signals agentreport.SignalCounts`, and `func (m Metrics) OfSignal(id, arg string) Value`.

- [ ] **Step 1: Write the failing tests** in `signals_test.go`, reusing the `evset`/`tl` helpers from `hints_test.go`. Each test builds fixed events and asserts the exact count.
  - `TestCountSignals_RepeatRuns`: same task, `go test` run 3 times → `RepeatRuns == 2`. The same verb in another task scope adds nothing.
  - `TestCountSignals_FailStreaks`: same verb fails 3 times in a row, then succeeds → `FailStreaks == 3`. A streak of 2 → 0.
  - `TestCountSignals_SerialSubagents`: matches what H3 counts on its own fixture from `TestHintH3_SerialSubagents`.
  - `TestCountSignals_Compactions`: compactions across two sessions are summed.
  - `TestCountSignals_RepeatReads`: read A, read A → 1. Read A, edit A, read A → 0.
  - `TestCountSignals_DeniedByVerbAndTool`: Bash `git push` denied twice, `WebFetch` denied once → `Denied == 3`, `DeniedByVerb["git"] == 2`, `DeniedByTool["Bash"] == 2`, `DeniedByTool["WebFetch"] == 1`, and `DeniedByVerb["Bash"] == 0` (the two maps never mix).
  - `TestCountSignals_Interrupts`: equals `Trouble.Interrupts + Trouble.Rejections`.
  - `TestValidSignal`: `("denied","git")` true; `("denied","")` true; `("repeat_runs","x")` false; `("denied", strings.Repeat("a",65))` false; `("denied","a b")` false; `("nope","")` false; `("","")` false.
  - `TestHints_ValueOnMappedHints`: on `allRulesInput()`, every fired hint whose ID is in `HintSignal` has that `Signal` and `Value > 0`, and every other hint has `Signal == ""`.
  - `TestSignalLabels_Golden`: the golden file matches `SignalLabel` for every id.
  - In `metrics_test.go`, add `TestOfSignal`: with `Sessions: 4`, `Signals.RepeatRuns: 6`, `OfSignal("repeat_runs","") == Value{1.5, 4, true}`; `OfSignal("denied","git")` reads `DeniedByVerb["git"]`; `OfSignal("denied","WebFetch")` reads `DeniedByTool["WebFetch"]`; with an arg present in both maps it reads the verb map only (never a sum: verbs are lower-case shell names, tools are tool names, and a clash means the verb was meant); `owner_wait` returns `OwnerLoop`; `spec_findings` returns `SpecFindings`; `none` and an unknown id return `Value{}`; `Sessions: 0` gives Known false.
- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/agentreport ./internal/coach -run 'CountSignals|ValidSignal|ValueOnMapped|OfSignal'`. Expected: compile failures for the undefined names.
- [ ] **Step 3: Implement.**
  - Each counter reuses its hint's own grouping so the two never disagree. `RepeatRuns` comes from `repeatedScope` (runs beyond the first per scope and verb). `FailStreaks` uses `failingLoops`' streak logic. `SerialSubagents` uses `serialSubagents`' logic. `RepeatReads` uses `repeatedReads`. If a hint function only returns prose, extract its counting part into a helper both can call; the hint's output must not change.
  - `Hints` fills `Signal` and `Value` for the mapped IDs. `Value` is the period's count divided by the number of sessions; for H4 it is the owner share.
  - `BuildOverview` sets `ov.Signals = CountSignals(sameInput, sessions)`.
  - `Measure` sums `ov.Signals` with `Add`.
- [ ] **Step 4: Run the tests and see them pass.** Run `go test ./internal/agentreport ./internal/coach`. Expected: PASS, including `TestHints_CiteEvidence`, `TestHintsC_CiteEvidence`, `TestHintsT_CiteEvidence` and `TestHintsS_CiteEvidence`, unchanged.
- [ ] **Step 5: Commit** with message `feat(agentreport): signal counters and per-hint value (#2594)`.

### Task 2: Migration, `db.CoachProposal` fields, verdict compare-and-set

**Depends on:** none

**Files:**
- Create: `internal/db/migrations/00218_coach_signal.sql`. Use the next free number on the umbrella at implementation time; check with `ls internal/db/migrations | tail -1` after merging `origin/main`.
- Modify: `internal/db/schema.sql`, `internal/db/coach.go`, `internal/db/coach_test.go`, the golden snapshot, `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (generated), and the callers below (a mechanical change with no behaviour change).
- Callers: `internal/coach/apply.go:181,200`, `internal/coach/repopr.go:241,403`, `internal/coach/judge.go:90,111`, plus every test that calls `MarkCoachAccepted` or `SetCoachVerdict` (grep for them).

**Interfaces:**
- Produces:
  - `CoachProposal` gains `Signal, SignalArg string` and `ContextBaseline, ContextValue *float64`. They are read by `coachCols`/`scanCoachProposal` and written by both insert paths.
  - `type CoachBaseline struct { Value *float64; N int; Context *float64 }`
  - `func (db *DB) MarkCoachAccepted(id int64, after, branch, prURL string, b CoachBaseline, now time.Time) error` writes `baseline`, `baseline_n` and `context_baseline`.
  - `func (db *DB) SetCoachVerdict(id int64, verdict string, value, context *float64, now time.Time) error` writes `verdict`, `verdict_value`, `context_value` and `verdict_at`, using `WHERE id = ? AND status = 'accepted' AND verdict IN ('', 'too_little_data')`. A miss returns `ErrCoachStateChanged`.

- [ ] **Step 1: Write the failing tests** in `internal/db/coach_test.go`:
  - `TestCoachProposal_SignalRoundTrip`: insert with `Signal "denied"` and `SignalArg "git"`. Accept with `CoachBaseline{Value: 2.0, N: 7, Context: 1.5}`. Set the verdict to `no_effect` with value 2.1 and context 1.4. Reading the row back gives all six values.
  - `TestCoachProposal_PreV2LeavesContextNull`: insert with no signal, accept with `Context: nil`, set a verdict with context nil → `ContextBaseline` and `ContextValue` are nil and `Signal == ""`.
  - `TestSetCoachVerdict_DecidedRowRefused`: after `works`, a second `SetCoachVerdict(no_effect)` returns `ErrCoachStateChanged` and the row keeps `works`.
  - `TestSetCoachVerdict_TooLittleDataRejudged`: `too_little_data`, then `works` → no error, and the row says `works`.
  - `TestSetCoachVerdict_NotMeasuredAccepted`: the CHECK accepts `not_measured`.
  - `TestMigration_CoachSignal`: open a DB at the version before the new one, insert an accepted row with a verdict plus a `prompt_additions` row pointing at it, migrate up. The rows survive unchanged, the new columns read `''`/NULL, `PRAGMA foreign_key_check` is empty, and the `coach_proposals_conversation` index exists. Follow the existing migration tests' helper.
  - `TestMigration_CoachSignalFailsWhole`: make the **last** statement of the rebuild fail, after the INSERT…SELECT, DROP and RENAME have run. Before migrating, drop the old `coach_proposals_conversation` index and create an index with that name on another table, so the final `CREATE INDEX coach_proposals_conversation` fails. Expected: `db.Open` returns the error and a nil `*DB`, so the connection that ran `PRAGMA foreign_keys = OFF` is never handed to a caller (that is how the repo's rebuild migrations stay safe; a check on a fresh handle would prove nothing, since every new connection turns foreign keys on). Then open the file raw (`sql.Open` on the driver, no migrations) and check: `coach_proposals` has its old columns and every row; no `coach_proposals_new` table exists; `PRAGMA foreign_key_check` is empty; and a write (`UPDATE coach_proposals SET title = title`) succeeds, so the failed transaction was rolled back and left no lock.
- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/db -run 'CoachProposal_|SetCoachVerdict_|Migration_CoachSignal'`. Expected: compile failures.
- [ ] **Step 3: Write the migration.** Follow the `add-migration` skill and the pattern in `00150_builtin_automations.sql`: `-- +goose NO TRANSACTION`, then `PRAGMA foreign_keys = OFF`, then one StatementBegin/End block of `BEGIN IMMEDIATE; CREATE TABLE coach_proposals_new (…the current columns…, signal TEXT NOT NULL DEFAULT '', signal_arg TEXT NOT NULL DEFAULT '', context_baseline REAL, context_value REAL) with the verdict CHECK IN ('','works','no_effect','too_little_data','not_measured'); INSERT … SELECT; DROP; RENAME; CREATE INDEX coach_proposals_conversation …; COMMIT;`, then `PRAGMA foreign_keys = ON`. Write the Down migration the same way, in reverse. Mirror the change in `schema.sql`.
- [ ] **Step 4: Update the db functions and the callers.** Callers pass `db.CoachBaseline{Value: baseline, N: n}` and a nil context, so behaviour is unchanged until Task 4.
- [ ] **Step 5: Regenerate the schema.** Run `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`, then `go test ./internal/db ./internal/coach ./internal/tuning`. Expected: PASS. Every existing judge, repopr and remeasure test passes untouched.
- [ ] **Step 6: Commit** with message `feat(db): coach_proposals signal and context columns, verdict CAS (#2594)`.

### Task 3: Proposer — prompt v3, signal validation, `propose_tuning_edit`

**Depends on:** Task 1, Task 2

**Files:**
- Modify:
  - `internal/coach/propose.go`: `reply`, `Validate`, and a new helper `signalFits`.
  - `internal/coach/signals.go`: `hintSignals` text.
  - `internal/coach/chat.go`: `ChatEdit` and `ValidateChatProposal`.
  - `internal/prompts/defaults.go`: the prompt text, `DefaultVersions` set to 3, the description.
  - `internal/tuning/tools_propose.go`: `proposeArgs`, the input schema, `chatEditOf`.
- Test:
  - `internal/coach/propose_test.go`
  - `internal/coach/chat_test.go`
  - `internal/prompts/defaults_extra_test.go`
  - `internal/tuning/tools_propose*_test.go`

**Interfaces:**
- Consumes: `agentreport.ValidSignal`, `agentreport.HintSignal`, `agentreport.SignalNone`, `Hint.Signal`/`Hint.Value`, `db.CoachProposal.Signal`/`SignalArg`.
- Produces:
  - Reply JSON fields `"signal"` and `"signal_arg"`.
  - `ChatEdit` gains `Signal, SignalArg string`.
  - The tool argument `signal` is required: an enum of the ten ids. `signal_arg` is optional.
  - `func signalFits(signal string, evidence []db.CoachEvidence) bool` is false when the signal is `none` and any evidence has kind `hint` whose hint ID (the ref `hint:<ID>@wb<n>`, with the prefix and `@wb…` stripped) is in `HintSignal`.

- [ ] **Step 1: Write the failing tests.**
  - `TestValidate_SignalStored`: a valid reply with `"signal":"repeat_runs"` → the proposal has `Signal "repeat_runs"`.
  - `TestValidate_UnknownSignalRejected`: `"signal":"speed"` → no proposal, and the next valid proposal in the same reply is still written.
  - `TestValidate_BadSignalArgRejected`: `"denied"` with arg `"git push"` → rejected. With `"git"` → kept.
  - `TestValidate_NoneWithHintEvidenceRejected`: `"none"` citing `hint:H1@wb1` plus two session refs → rejected. `"none"` citing only session or ask refs → kept, with `Signal "none"`.
  - `TestValidate_ReplyWithoutSignalWritesNothing` (Review Focus 4): an otherwise valid reply with no `signal` field → `Validate` returns zero proposals and no error.
  - `TestHintSignals_TextNamesSignal`: a fired H1 hint's signal text contains `"Signal: repeat_runs, now "` and `" per session"`.
  - In `chat_test.go`: `TestValidateChatProposal_SignalRequired`: an empty signal → `ErrRefused` with the message `signal is required`. `none` with hint evidence → `ErrRefused`. `"denied"` with `"git"` → stored on the proposal.
  - `TestCoachProposePromptRegistered`: change the version assertion to `3` (a planned version bump, not a weakening) and add the strings `"signal"`, `"repeat_runs"`, `"spec_findings"` and `"none" only when` to the wants list.
  - In the tuning tool test: `signal` is missing from the call → validation error. `signal` is passed → the stored row has it.
- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/coach ./internal/prompts ./internal/tuning -run 'Signal|None|CoachProposePrompt|Propose'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `Validate`: skip a proposal on `!agentreport.ValidSignal(m.Signal, m.SignalArg) || !signalFits(m.Signal, evidence)`.
  - `ValidateChatProposal`: apply the same rules with refusal messages.
  - `hintSignals`: append `fmt.Sprintf(" Signal: %s, now %.2f per session.", h.Signal, h.Value)` when `h.Signal != ""`.
  - Prompt v3: in the JSON shape, list each signal id with its `SignalLabel`. State that `metric` is still picked and is shown as context. State: "pick the signal the edit is meant to lower; a hint's `Signal:` names it; `none` only when no counter can move with the edit". The prompt contains no `%` and does not mention either agent by name.
- [ ] **Step 4: Run the tests and see them pass.** Run `go test ./internal/coach ./internal/prompts ./internal/tuning`. Expected: PASS, including the `TestCOACH01_*` tests unchanged.
- [ ] **Step 5: Commit** with message `feat(coach): proposals name their signal, prompt v3 (#2594)`.

### Task 4: Accept baseline, judge on the signal, cut rule, re-measure, PR sync

**Depends on:** Task 1, Task 2

**Files:**
- Modify:
  - `internal/coach/apply.go`: `Applier.baseline`.
  - `internal/coach/judge.go`: `judge`, `verdictOf`, `cutWhy`, `writeCut`.
  - `internal/coach/remeasure.go`.
  - `internal/coach/repopr.go:403`.
- Test:
  - `internal/coach/judge_test.go`
  - `internal/coach/apply_test.go`
  - `internal/coach/remeasure_test.go`
  - `internal/coach/repopr_test.go`
  - test helpers: a `d.toolRuns` events helper next to `d.session`, and `judgeFixture` gaining a `signal string` parameter.

**Interfaces:**
- Consumes: `Metrics.OfSignal`, `agentreport.SignalLabel`, `db.CoachBaseline`, and the new `SetCoachVerdict`.
- Produces:
  - `func (a *Applier) baseline(p db.CoachProposal, now time.Time) (db.CoachBaseline, error)`. On a v2 row: `Value` and `N` come from `OfSignal`, `Context` from `Of(p.Metric)`. On a pre-v2 row: `Value` and `N` come from `Of(p.Metric)` and `Context` is nil.
  - `func verdictOf(...) (verdict string, value, context *float64, err error)`.
  - `judge(d, al, home, now, beforeCAS func(db.CoachProposal))`: the hook runs between `verdictOf` and `SetCoachVerdict`. It is nil in production (mirrors `remeasure`). `Judge` passes nil.

- [ ] **Step 1: Write the failing tests.** Fixtures build sessions with repeat test runs through `d.toolRuns`.
  - `TestAccept_V2StoresSignalAndContextBaseline`: 6 sessions with 2 repeat runs each before Accept → `Baseline == 2`, `BaselineN == 6`, and `ContextBaseline` equals that window's `Of(metric)`.
  - `TestAccept_PreV2KeepsMetricBaseline`: a row without a signal → `Baseline == Of(metric)` and `ContextBaseline == nil`.
  - `TestJudge_SignalWorks`: baseline 2, after Accept 1 repeat run per session over 5 sessions → `works`, `VerdictValue == 1`, `ContextValue` set, no cut.
  - `TestJudge_SignalNoEffectCuts`: the signal stays at 2 → `no_effect` plus one cut. The cut's `why` contains `"repeat build/test runs per session: before 2.00, after 2.00"`.
  - `TestJudge_NoneIsNotMeasured`: `Signal "none"`, 14 days later → `not_measured`, `ContextValue` set when known, no cut, and the row is not judged again on the next pass.
  - `TestJudge_PreV2NoEffectNotCut`: a pre-v2 row whose metric did not improve → `no_effect` with no cut (G4).
  - `TestJudge_PreV2OpenAcceptedAfterUpgradeNotCut` (Review Focus 1): an open row with no signal, accepted through `Applier.Accept` and judged with no improvement → `no_effect`, no cut, `ContextBaseline` nil.
  - `TestJudge_ZeroSignalBaselineIsTooLittleData` (Review Focus 3): `denied` with arg `"git"`, and no `git` denials in the baseline window → `too_little_data`.
  - `TestJudge_EmptyAgentlogTooLittleData`: no sessions → `too_little_data`, no cut.
  - `TestJudge_EventsReplacedMidWindow`: the baseline is stored, then the window's events are deleted and re-inserted with other counts → the verdict uses the new events and the baseline stays as stored.
  - `TestJudge_RaceOneVerdictOneCut`: `beforeCAS` runs a full nested `judge` on the same DB once. Afterwards the row has exactly one verdict, there is exactly one cut with `RevertsID == id`, and the outer judge returns no error.
  - Extend `TestJudge_ClaudeDestinationIgnoresCodexRows` with a signal row: Codex sessions only → `too_little_data`.
  - `TestRemeasureSkipsSignalRows` (Review Focus 2): the key is not yet written, and a v2 row has baseline 2 → after `RemeasureMixedBaselines` the baseline is still 2. A pre-v2 row in the same run is still re-measured.
  - `TestSyncPRs_VerdictAlreadyDecided`: a PR row that has stayed open past `repoCommitWait`. The judge (or a direct `SetCoachVerdict`) decides it after the sync has read it — use the existing gh fake's hook, or call the sync's per-row function on the stale row → no error, and the verdict is unchanged.
  - Guard fixture change (approved with the spec, ask #2065): `TestJudge_CutWrittenWhileThreeChatProposalsOpen` passes `signal: "repeat_runs"` to `judgeFixture`, with steady repeat runs so the verdict is `no_effect`. Its assertions do not change.
- [ ] **Step 2: Run them and see them fail.** Run `go test ./internal/coach -run 'Accept_|Judge|Remeasure|SyncPRs'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `verdictOf`: signal `""` → today's rule on the metric, with context nil. Signal `none` → `not_measured`, with value nil and context set to the metric when known. Otherwise apply today's rule to `OfSignal`, with context from `Of(metric)`.
  - `judge`: `judged` counts `works`, `no_effect` and `not_measured`. `writeCut` runs only when `verdict == "no_effect" && p.Signal != "" && p.Signal != agentreport.SignalNone`.
  - `cutWhy(p db.CoachProposal, after float64)`: "This edit was accepted on <date> to lower <label>: before <%.2f>, after <%.2f> (correlation, not proof). Removing it keeps the text shorter."
  - `remeasure`: `continue` on `p.Signal != ""`.
  - `repopr.go`: an `errors.Is(err, db.ErrCoachStateChanged)` result from `SetCoachVerdict` returns `true, nil`.
- [ ] **Step 4: Run the tests and see them pass.** Run `go test ./internal/coach`. Expected: PASS, including every `TestCOACH01_*`, `TestJudge_NoCutForCodexRulesAllow`, `TestJudge_NoCutForRepoFile`, `TestJudge_TooLittleDataIsFinalAfterGiveUp` and `TestRemeasureMixedBaselines`.
- [ ] **Step 5: Run the bounded race check.** Run `go test -race ./internal/coach -run 'Race|Judge'`. Expected: PASS.
- [ ] **Step 6: Commit** with message `feat(coach): judge each edit on its own signal; cut only signal rows (#2594)`.

### Task 5: Go surfaces — CLI JSON and text, the MCP tool

**Depends on:** Task 1, Task 2

**Files:**
- Modify:
  - `cmd/coach.go`: the struct at line 387, the status text.
  - `internal/tuning/tools_skills.go`: the output struct at line 486, and the `list_coach_proposals` description at lines 99–102.
- Test:
  - `cmd/coach_test.go`
  - `internal/tuning/tools_skills_test.go`, or the existing test that covers `list_coach_proposals`.

**Interfaces:**
- Produces JSON fields (read by Task 6): `signal`, `signal_arg`, `signal_label` (from `agentreport.SignalLabel`, or `""` on a pre-v2 row), `context_baseline` and `context_value` (null when unset).

- [ ] **Step 1: Write the failing tests.**
  - `TestCoachList_JSONCarriesSignal`: a v2 row's JSON has `signal`, `signal_label "repeat build/test runs per session"`, `context_baseline` and `context_value`. A pre-v2 row's JSON has `signal ""`, `signal_label ""` and `context_baseline null`.
  - The status text prints `not measured` for a `not_measured` row.
  - In the tuning tool test, `list_coach_proposals` returns the new fields, and its description lists `not_measured`.
- [ ] **Step 2: Run them and see them fail.** Run `go test ./cmd -run 'TestCoach' ./internal/tuning -run 'CoachProposals'`. Expected: FAIL.
- [ ] **Step 3: Implement** the fields and the description. The description adds `not_measured` to the list of verdicts and says that a not_measured row's dot is grey.
- [ ] **Step 4: Run the tests and see them pass.** Run the same command. Expected: PASS.
- [ ] **Step 5: Commit** with message `feat(coach): CLI and MCP show the signal and context (#2594)`.

### Task 6: Desktop — card, dot, pre-v2 label, tiles

**Depends on:** Task 1 (the signal-label golden file), Task 2 (the generated test schema). Task 5's field names are fixed in its Interfaces block, so Task 6 does not wait for Task 5.

**Files:**
- Modify:
  - `WatchtowerDesktop/Sources/WatchtowerCore/Models/Coach.swift`: fields and decoding.
  - `WatchtowerDesktop/Sources/WatchtowerCore/Models/CoachProposal+Row.swift`.
  - `WatchtowerDesktop/Sources/WatchtowerCore/Models/CoachPresentation.swift`.
  - `WatchtowerDesktop/Sources/Views/Workbench/Analytics/CoachAcceptedLogView.swift`.
  - `WatchtowerDesktop/Sources/Views/Workbench/Analytics/CoachMetricTilesView.swift:58`.
  - Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/CoachSignalLabel.swift`, `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+CoachSignals.swift`; modify `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`.
- Test:
  - `WatchtowerDesktop/Tests/Core/CoachPresentationTests.swift`
  - `WatchtowerDesktop/Tests/Core/CoachDecodingTests.swift`
  - `WatchtowerDesktop/Tests/Core/HomeQueriesCoachTests.swift`

**Interfaces:**
- Consumes: Task 5's JSON fields and Task 2's columns.
- Produces:
  - `CoachProposal` gains `signal: String`, `signalArg: String`, `signalLabel: String`, `contextBaseline: Double?` and `contextValue: Double?`. Decoding uses `decodeIfPresent`; a missing value becomes `""` or nil.
  - `CoachProposal+Row` reads the columns with `?? ""`.
  - `package enum CoachSignalLabel { static func label(_ id: String, arg: String) -> String }` is the Swift copy of `SignalLabel`. Both paths use it: `signalLabel` is computed from it, so Home and the Analytics pane show the same text, and the CLI's `signal_label` field is not decoded.
  - `package var contextLine: String?` returns "context: <metric> <base> → <value>" when either context value is set, and nil otherwise.
  - `package var preV2Label: String?` returns "judged by the workbench-wide metric (before v2)" when `signal.isEmpty` and the verdict is `works` or `no_effect`, and nil otherwise.
  - `package enum CoachVerdictDot { case works, noEffect, notMeasured, pending }` and `package var verdictDot: CoachVerdictDot`.
  - `verdictLine`:
    - `works` on a v2 row: "works · <signalLabel> <base> → <value> since this edit".
    - `no_effect` on a v2 row: "no effect · <signalLabel> <base> → <value>", plus " · a cut is proposed" when there is a cut.
    - `not_measured`: "not measured · the coach cannot count this edit".
    - Pre-v2 rows keep today's text.

- [ ] **Step 1: Write the failing tests.**
  - `testDecodesWithoutSignalFields` (Review Focus 5): JSON with no signal fields → `signal == ""`, `contextBaseline == nil`, and `preV2Label` set for `works`.
  - `testDecodesSignalFields`.
  - `testVerdictLineV2Works`, `testVerdictLineV2NoEffectWithCut`, `testVerdictLineNotMeasured`.
  - `testContextLine`.
  - `testPreV2LabelOnlyOnDecidedRows`.
  - `testVerdictDotNotMeasuredIsOwnState`: `not_measured` → `.notMeasured`, distinct from `no_effect` → `.noEffect`.
  - `testTrendPrecisionSmallPrevious`: previous 0.03, value 0.05 → the label contains "was 0.03". Previous 2.0 → "was 2.0", as today.
  - In `HomeQueriesCoachTests`: a row inserted with `signal = 'repeat_runs'` reads back `signal`, and its `signalLabel` is "repeat build/test runs per session".
  - `testSignalLabelsMatchGo`: read `internal/agentreport/testdata/signal_labels.json` (repo path, as `GoldenRoundTripTests` reads `internal/tower/api/testdata`) and assert that `CoachSignalLabel.label` gives each row's label.
- [ ] **Step 2: Run them and see them fail.** Run `make test-swift FILTER='CoachPresentationTests|CoachDecodingTests|HomeQueriesCoachTests'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `CoachTrend`: when `previous` is non-zero and `String(format: "%.1f", previous)` reads as `"0.0"`, format it with `"%.2g"`.
  - Tile caption: "per code review's first round" becomes "Desktop review comments per first round".
  - `CoachAcceptedLogView`: map `verdictDot` to its look: works → filled success, noEffect → filled secondary, pending → filled warning (as today), notMeasured → its own hollow grey ring (stroked `Circle` in `.tertiary`, same size) so it never reads as no effect. On notMeasured add `.help("The coach cannot count this edit: no counter moves with it.")`. Show `contextLine` and `preV2Label` as secondary lines on the card.
- [ ] **Step 4: Run the tests and see them pass.** Run the same FILTER, then `make lint-swift`. Expected: PASS, with no lint findings. Then add the new card states to the shots: create `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+CoachSignals.swift` (enum `CoachSignalsShotFixtures`, built like `CoachRepoPRsShotFixtures`) with four accepted rows: v2 `works` with context, v2 `no_effect` with a cut, `not_measured`, and pre-v2 `no_effect` (label shown). Register its `shots` and `cleanUp()` in `DesignShotCatalog.swift` next to `CoachRepoPRsShotFixtures`. Run `make desktop-shots DESKTOP_SHOTS=<dir>` and look at those four rows. Fixture text is neutral samples only.
- [ ] **Step 5: Commit** with message `feat(desktop): coach card shows the signal, context and not-measured (#2594)`.

### Task 7: Docs, inventory, guide

**Depends on:** Tasks 3–6

**Files:**
- Modify:
  - `docs/features/agent-coach.md`
  - `docs/features/README.md`: the agent-coach summary.
  - `docs/inventory/coach.md`: the COACH-01 guard list and the changelog.
  - `docs/guide/features/agent-coach.md`
  - `docs/guide/features/agent-analytics.md`: only if it quotes the old caption.

- [ ] **Step 1: Write the docs.**
  - Feature note: the signal catalogue, the verdict on the signal with the metric as context, `not_measured`, pre-v2 rows (kept, labelled, never cut), and the verdict compare-and-set with its three writers.
  - README: one summary line naming migration 00218 (or the number actually used) and the `signal` fields.
  - Inventory changelog: "2026-12 — the judge cuts only rows with a signal other than none; `TestJudge_CutWrittenWhileThreeChatProposalsOpen` fixture gained `signal: repeat_runs` (assertions unchanged), owner-approved with the spec, ask #2065". Add the new tests `TestJudge_RaceOneVerdictOneCut` and `TestJudge_PreV2NoEffectNotCut` to the COACH-01 guard list.
  - Guide: what "signal" and "context" mean on a card, and what "not measured" means. Follow `docs/guide/WRITING.md`.
- [ ] **Step 2: Check the guide.** Run `go test ./docs/guide`. Expected: PASS (8 KB cap, links).
- [ ] **Step 3: Commit** with message `docs(coach): v2 signal verdicts — feature note, inventory, guide (#2594)`.

---

## Phase gate (controller, once on the umbrella before the PR)

Run, each in the background with its exit code recorded:
- `make test`
- `make test-swift`
- `make lint-all`
- `go test ./cmd/...`
- `scripts/leak-check.sh`
- every other job in `.github/workflows/*.yml`

Any failure blocks the PR.
