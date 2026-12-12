# Watchman mode Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A third session view — the owner hands a session to Watchman with a goal and acceptance criteria, follows it in a Watchman chat with a status panel and a Progress screen (Mac and iPhone), and gets the session back when the goal is reached.

**Architecture:** Goals and criteria live on the target (migration 00224) behind a new Go package `internal/watchmangoal` (every write one transaction, revision CAS). The twin's loop in `internal/watchmanact` runs the judge and goal reached. The Mac reads through GRDB + the CLI; the phone through a hub slice and hub actions.

**Tech Stack:** Go 1.26 (SQLCipher, goose, cobra), SwiftUI macOS 14 (GRDB, DesignKit), WatchtowerKit + WatchtowerMobile (iOS 17).

**Spec:** `docs/superpowers/specs/2026-12-09-watchman-mode-design.md` (approved, ask #2264). Mockups: `docs/design/mockups/watchman-mode/` (approved v8, ask #2250), live https://claude.ai/artifact/V4WunjxKFtato8TY4y82wC.

**Branches:** umbrella `feature/watchman-v2` (local). Each task: its own worktree + branch `wt/2732-tN` off the umbrella; merged into the umbrella locally after its review. One PR umbrella → main at the end.

## Global Constraints

- Migration number **00224** (00222 = #2730 settings, 00225 = #2731 orchestrator, 00223 stays unused). No rebuild of existing tables.
- Limits: goal 1..500 runes trimmed; criterion 1..300 runes trimmed; at most 12 criteria; at least 1 criterion (D15).
- `updated_by` ∈ `owner_ui | owner_chat | owner_phone | orchestrator`; `armed_by` gains `phone`, `orchestrator`, `watchman` (no CHECK today — do not add one).
- Judge: `judge_due_at` = now + 2 min, a later trigger never moves it later; at most 12 runs per goal per local day; failure backoff 2 min × `judge_failures`; banner after the 3rd consecutive failure; ledger tag `watchman.judge`.
- Undo window: toast 8 s; `watchman_takebacks` rows live 38 s (8 s + 30 s grace).
- Copy (verbatim): `Watchman`, `◈ Watchman · 2/5 · 6 h ▾`, `◈ Watchman · since HH:MM ▾`, `Goal and criteria…`, `Instruction…`, `Journal`, `Take back`, `Session is yours · Undo`, `Hand over needs a goal and a criterion`, `Changed elsewhere — reload`, `Too late to undo`, `Drafting…`, `Couldn't draft — write them yourself`, `Message Watchman…`, `Judging paused until tomorrow`, `Couldn't judge · retry`, `Goal changed — ask again`, `Watchman has this session — Take back to switch`, `Sent — waits for your Mac`, `Hand to Watchman` (phone ⋯ menu only).
- New code that acts lives in `internal/watchmangoal` or `internal/watchmanact`, never `internal/watchman` (WATCHMAN-06).
- Owner verbs refuse under an agent (`refuseUnderAgent`, AGENT-07); `watchman goal draft` and `watchman progress` are read-only and allowed.
- Desktop screens from DesignKit only (`docs/design/desktop-style-guide.md`); Swift tasks run `make lint-swift` (lint-diff is Go-only).
- Tests never wait on wall-clock: inject a clock (`time.Time` param or the package's test clock).
- Inner loop per task only (`go test ./internal/<pkg>`, `make test-swift FILTER=…`); the full gate runs once per phase and before the umbrella PR.

## Review Focus

1. **A session armed on its target, not directly** (target-scope row) — Take back is offered only for a direct row; the view still shows Watchman; goal reached deletes the target row too. Test in Task 3 (`TestGoalReached_DisarmsTargetScopeRow`) and Task 6 (`WatchmanArmingTests.testTargetArmedSessionHasNoTakeBack`).
2. **Two sessions armed on one target** — both open one chat, both disarmed by goal reached, the side panel lists both. Tests: Task 3 `TestGoalReached_DisarmsEverySessionOfTarget`, Task 5 `TestWatchmanChat_OneConversationPerGoal`.
3. **The target is deleted while armed** — goal, criteria cascade; the slice drops the goal; the Mac pane falls back to the phase 2 look, no crash. Tests: Task 1 `TestGoalCascadeOnTargetDelete`, Task 9 `TestWatchmanSessionSlice_TargetDeleted`.
4. **Criteria text with only whitespace / duplicates / >12 items from a draft** — trimmed, blank lines dropped, `Set`/`HandOver` refuse exact duplicates (same trimmed text) with `ErrDuplicateCriterion` naming the line — nothing is dropped silently, the sheet shows the message under the list; a draft drops exact duplicates before the sheet shows it (the owner sees the result before saving), draft clipped to 12. Tests: Task 1 `TestGoalSet_TrimsAndDropsBlank`, `TestGoalSet_RefusesDuplicate`, Task 2 `TestDraft_ClipsToTwelve`, `TestDraft_Dedupes`.
5. **Model output for the judge names a criterion id that is not in the goal** — ignored, the rest written. Test: Task 3 `TestJudge_UnknownCriterionIgnored`.

---

### Task 1: Migration 00224 + `watchmangoal` core + CLI

**Depends on:** #2730's settings task merged into the umbrella (`db.WatchmanEffectiveSettings(q, workbenchID)` and `db.SetWatchmanProjectSetting(q, workbenchID, key, value, now) (prev, err)`, both taking a querier — pass the tx; read `s.Values["auto_merge"].Source`; no project on/off key exists, a hand-over is never refused for the project). Task 1 does not start before that merge — no building on an unmerged branch.

**Files:**
- Create: `internal/db/migrations/00224_watchman_goals.sql`, `internal/db/watchman_goals.go` (row SQL helpers, Tx variants), `internal/watchmangoal/goal.go` (Get/Set), `handover.go` (HandOver/TakeBack/UndoTakeBack), `board.go` (GoalBoard), `errors.go`, tests alongside; `cmd/watchman_goal.go`, `cmd/watchman_goal_test.go`
- Move: the post-write arming effects out of `cmd/watchman_arming.go` (sidecar refresh, `watchmanEnsureHooks`, `watchmanRestoreHooks`, `watchmanArmedRoots`, the daemon nudge; today at :273-310, :522-532, :673-705) into `internal/watchmanact/arming_sync.go` as `SyncArming`; CLI arm/disarm call it instead of the inline steps (output fields `sidecar_error`, `hooks_warning`, `armed` unchanged — `TestWatchmanArm_JSONKeysPinned` stays green).
- Modify: `cmd/watchman_arming.go` `disarm --session` → `watchmangoal.TakeBack` (so every Take back, the Mac's included, stores the Undo copy; disarm of a target stays a plain delete), `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), schema golden + `WatchtowerDesktop/Tests/Support/TestDatabase+Schema.swift` (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`), `cmd/watchman_arming.go` (`--hand-over-file`, `--undo-take-back`, refusal without goal), `internal/watchmanact` upkeep (prune `watchman_takebacks` older than 38 s, prune orphan criterion events), `cmd/watchman_arming_test.go`, `cmd/watchman_test.go`, `cmd/watchman_instruct_test.go` (fixtures set a goal first)

**Interfaces — Produces:**
```go
package watchmangoal
var ErrStale = errors.New("Changed elsewhere — reload")
var ErrEmpty = errors.New("Hand over needs a goal and a criterion")
var ErrDuplicateCriterion = errors.New("Criterion repeats") // wrapped with the line
var ErrSessionNotAgent, ErrSessionFinished, ErrTooLateToUndo, ErrAlreadyArmed error
type Criterion struct{ ID int64; Pos int; Text, Verdict, Why string; Evidence []Evidence; JudgedAt *time.Time }
type Evidence struct{ Kind, Ref, Label string } // kind: commit|test|file|review|target
type Goal struct{ TargetID int64; Goal string; Revision int; UpdatedAt time.Time; UpdatedBy string; Criteria []Criterion; JudgeDueAt, JudgedAt, ReachedAt *time.Time; JudgeFailures, JudgeRuns int }
type SetRequest struct{ TargetID int64; Goal string; Criteria []string; By string; Revision int }
type HandOverRequest struct{ SessionID, TargetID int64; Goal string; Criteria []string; Instruction, AutoMerge *string; Origin string; Revision int }
type HandOverResult struct{ TargetID int64; TargetCreated bool; Goal Goal; Sync SyncResult }
type TakeBackResult struct{ Scope string; RefID int64; ArmedBy string; TakenAt time.Time; Sync SyncResult }
// Arming effects (sidecar, git hooks, daemon nudge) run after the tx commits — never inside it
// (git and the sidecar are not transactional). watchmangoal must NOT import watchmanact
// (watchmanact imports watchmangoal: judge, goal reached, review context), so the effects are
// injected as a function. Callers (cmd, hub, orchestrator) set
// Sync = func(ctx, before) SyncResult { return watchmanact.SyncArming(ctx, ws, d, before, nudge) }.
type SyncResult struct{ Armed []watchman.ArmedEntry; SidecarError, HooksWarning string }
var ErrNoArmingSync = errors.New("watchman: arming effects not wired") // a nil Sync or ArmedRoots; tests pass a recording fake, never nil
type Deps struct {
	DB         *db.DB
	ArmedRoots func(ctx context.Context) (map[string]bool, error) // read before the write
	Sync       func(ctx context.Context, armedBefore map[string]bool) SyncResult // required: nil → ErrNoArmingSync before any write
}
// in package watchmanact (imports watchmangoal, never the reverse):
// func ArmedRoots(ctx context.Context, d *db.DB) (map[string]bool, error)
// func SyncArming(ctx context.Context, workspace string, d *db.DB, armedBefore map[string]bool, nudge func()) watchmangoal.SyncResult
// Goal reached (Task 3, inside watchmanact) calls SyncArming directly.
type GoalRow struct{ TargetID int64; Goal string; Revision, Met, Total int; State string /* working|stuck|goal_reached|learning */; Sessions []int64 }
func Get(ctx context.Context, d *db.DB, targetID int64) (Goal, error)            // sql.ErrNoRows-wrapped when absent
func Set(ctx context.Context, d *db.DB, r SetRequest) (Goal, error)
func SetTx(tx *sql.Tx, r SetRequest, now time.Time) (Goal, error)
func HandOver(ctx context.Context, deps Deps, r HandOverRequest) (HandOverResult, error)
func TakeBack(ctx context.Context, deps Deps, sessionID int64, origin string) (TakeBackResult, error)
func UndoTakeBack(ctx context.Context, deps Deps, sessionID int64) (SyncResult, error)
func GoalBoard(ctx context.Context, d *db.DB, workbenchID int64) ([]GoalRow, error)
func MarkJudgeDue(tx *sql.Tx, targetID int64, now time.Time) error // triggers.go: now+2 min, never later than an existing value; Set uses it, Task 3 wires the other triggers
func ConversationFor(tx *sql.Tx, targetID int64) (convID int64, err error) // conversation.go: create if absent, context_type='watchman_goal', context_id = target id; Tasks 3 and 5 use it
```
CLI: `watchman arm --session N --hand-over-file - --json`, `watchman arm --undo-take-back --session N --json`, `watchman goal get --target N --json`, `watchman goal set --target N --file - [--revision R] --json` (file JSON `{goal, criteria[]}`; hand-over file `{target_id, goal, criteria[], instruction, auto_merge?, revision}`; `target_id` required, 0 = the caller saw no target; `HandOverRequest.TargetID` has the same meaning, and any difference from the session's target now → `ErrStale`).

- [ ] **Step 1: Migration + mirrors.** Write 00224 with the four tables exactly as spec §1 (Down drops all four). Mirror into `schema.sql`, add the tables to `TestAllTablesExist`, regenerate goldens. Test `TestMigration00224_UpDown` (up, insert a goal + criterion, down, tables gone) and `TestGoalCascadeOnTargetDelete` (delete target → goal and criteria gone).
- [ ] **Step 2: Failing tests for Set/Get:** `TestGoalSet_StaleRevisionRefused` (Set rev 0 → rev 1; Set with rev 0 again → `ErrStale`, row unchanged), `TestGoalSet_EmptyRefused` (empty goal; `[]` criteria; `["  "]` → `ErrEmpty`), `TestGoalSet_TrimsAndDropsBlank` (`[" a ", "", "b"]` → `["a","b"]`; 13 items → error; 501-rune goal → error), `TestGoalSet_RefusesDuplicate` (`["a","a ","b"]` → `ErrDuplicateCriterion`, row unchanged; `["a","A"]` accepted — case differs), `TestGoalSet_KeepsVerdictOfUnchangedCriterion` (judge-set `met` on "a"; Set `["a","c"]` → "a" stays `met`, "c" `open`, one `owner_edit` event for "c"), `TestGoalSet_ClearsReachedAt`, `TestWATCHMAN07_EditResetsVerdict` (change "a" text → `open`, event `owner_edit`). Owner edit also sets `judge_due_at` (now+2 min unless already earlier) — assert it.
- [ ] **Step 3: Implement** `Get`, `Set`, `SetTx`. Exact duplicates (same trimmed text, case kept) are refused with `ErrDuplicateCriterion`, so the text match that keeps a verdict is unique; re-number `pos` 0..n-1; bump `revision`; clear `reached_at`.
- [ ] **Step 4: Failing tests for HandOver/TakeBack/Undo:** `TestHandOver_AtomicOnFailure` (inject failing instruction write via a test hook → no goal, no arming, no target), `TestHandOver_CreatesTargetForLooseSession` (session with no target → new target text = goal, session bound, `TargetCreated`), `TestHandOver_RefusedForNonAgentSession`, `TestHandOver_RefusedForFinishedSession`, `TestHandOver_SyncsArmingAfterCommit` (temp git worktree: hooks installed, sidecar lists the session, nudge called once; a refused hand-over calls none), `TestTakeBack_RestoresHooks` (hooks restored, sidecar drops the session), `TestUndoTakeBack_ReinstallsHooks`, `TestSyncArming_TxFailedNoEffects` (the tx fails → Sync not called), `TestHandOver_NilSyncRefused` (nil Sync or nil ArmedRoots → `ErrNoArmingSync`, no row written; same for TakeBack/UndoTakeBack); `go list -deps ./internal/watchmangoal | grep -c internal/watchmanact` = 0 (no import cycle), `TestHandOver_AutoMergeOnlyWhenNotSet` (Source≠project → written; Source=project → untouched even if passed), `TestHandOver_GoalForArmedGoallessSession` (already armed legacy row kept, goal added), `TestTakeBack_StoresCopyInSameTx`, `TestUndoTakeBack_RestoresGoallessLegacy`, `TestUndoTakeBack_Refusals` (table: finished → `ErrSessionFinished`; taken_at 39 s ago → `ErrTooLateToUndo`; copy absent → `ErrTooLateToUndo`; already armed → `ErrAlreadyArmed`), `TestUpkeep_PrunesOldTakebacks`. HandOver of a session deletes its `watchman_takebacks` row.
- [ ] **Step 5: Implement** HandOver (one `WithTx`: create/bind target → `SetTx` → `db.SetWatchmanInstructionTx` → `db.SetWatchmanProjectSetting(tx, wb, "auto_merge", v, now)` when `AutoMerge != nil` and `db.WatchmanEffectiveSettings(tx, wb).Values["auto_merge"].Source != "project"` → arm with `ArmedBy` = origin mapped `owner_ui→desktop`, `owner_phone→phone`, `orchestrator→orchestrator`, `cli→cli`; delete takeback copy), TakeBack, UndoTakeBack. Add `armWatchmanTx`/`deleteWatchmanArmingTx` exported Tx variants in `internal/db/watchman_arming.go`.
- [ ] **Step 5b: Shared helpers.** `TestMarkJudgeDue_NeverLater` (an earlier due stays; a later one moves to now+2 min; no goal row → no-op, nil) and `TestConversationFor_OnePerTarget` (two calls → one id; another target → another id). Implement both.
- [ ] **Step 6: GoalBoard.** `TestGoalBoard_OneQuery` (3 targets with goals, a query counter on the handle asserts exactly 1 query; met/total and sessions correct). State: `goal_reached` if `reached_at`; `stuck` if `judge_failures>=3` or any task `blocked`; `learning` if the workbench is learning; else `working`.
- [ ] **Step 7: CLI.** Tests in `cmd/watchman_goal_test.go`: `TestWatchmanArm_RefusedWithoutGoal` (old flags, target without goal → exit≠0, message `Hand over needs a goal and a criterion`), `TestWatchmanArm_HandOverFile`, `TestWatchmanArm_UndoTakeBack`, `TestWatchmanDisarm_SessionStoresUndoCopy` (disarm --session then arm --undo-take-back within the window → armed again with the same `armed_by`), `TestWatchmanGoal_GetSetJSON`, `TestWatchmanGoalSet_RefusedUnderAgent`. Update `TestWatchmanArm_JSONKeysPinned` additively (`goal`). Fix the arm fixtures in the three cmd test files to set a goal first.
- [ ] **Step 8: Run** `go test ./internal/db ./internal/watchmangoal ./internal/watchmanact` and `go test ./cmd -run 'Watchman'`, `make lint-diff`. Expected: PASS, no new lint.
- [ ] **Step 9: Commit** `feat(watchman): goals and criteria on the target, hand-over and take back (#2732)`.

### Task 2: Drafting

**Depends on:** Task 1.
**Files:** Create `internal/watchmangoal/draft.go`, `draft_test.go`, prompt via the `add-ai-prompt` skill (cheap tier, both providers); Modify `cmd/watchman_goal.go` (`goal draft`).
**Interfaces — Produces:** `type DraftSource struct{ Text, Intent string }`; `func DraftSourceFor(ctx, d *db.DB, targetID, sessionID int64) (DraftSource, error)` (target text+intent; for a session without a target its title + first owner prompt); `func Draft(ctx context.Context, p llm.Provider, src DraftSource) (goal string, criteria []string, err error)`; CLI `watchman goal draft --target N|--session N --json` → `{goal, criteria}`, allowed under agents.

- [ ] **Step 1: Failing tests:** `TestDraft_SessionWithoutTarget` (source = title + first prompt), `TestDraft_ClipsToTwelve` (fake provider returns 15 criteria and a blank → 12, trimmed, non-blank, each ≤300 runes), `TestDraft_Dedupes`, `TestDraft_ProviderErrorReturned`, `TestWatchmanGoalDraft_AllowedUnderAgent`.
- [ ] **Step 2: Implement** with the prompt registered through `add-ai-prompt` (tagged call site, ledger tag `watchman.draft`).
- [ ] **Step 3: Run** `go test ./internal/watchmangoal ./internal/prompts/...` and `go test ./cmd -run WatchmanGoalDraft`; include the prompts golden/guard suite the skill names. Expected PASS.
- [ ] **Step 4: Commit.**

### Task 3: Judge, triggers, goal reached, decision lines

**Depends on:** Task 1.
**Files:** Create `internal/watchmanact/judge.go`, `goal_reached.go`, `decision_line.go` + tests; judge prompt via `add-ai-prompt` (twin tier); Modify the twin loop entry in `internal/watchmanact` (run due goals under the pass lease), the sub-target status writer and review-round end and agent-idle hooks to call `MarkJudgeDue`, `internal/watchman` journal finish path to call the decision-line insert (through an interface so WATCHMAN-06 holds), `docs/inventory/watchman.md` (WATCHMAN-07/08 entries go in Task 11; the guard tests land here).
**Interfaces — Produces:** `func RunDueJudges(ctx context.Context, deps JudgeDeps, now time.Time) error`; `type JudgeDeps struct{ DB *db.DB; Provider llm.Provider; Ledger ...; Notify func(targetID int64) }`; `func InsertDecisionLine(ctx, d *db.DB, itemID int64) error`. Consumes `watchmangoal.MarkJudgeDue` and `ConversationFor` (Task 1).

- [ ] **Step 1: Failing judge tests:** `TestJudge_OwnerEditMidRunWins` (read rev 1, owner Set → rev 2, judge write is a no-op, `judge_due_at` still set), `TestJudge_MissingEvidenceStaysOpen` (commit ref not in git / test name not in gate log → `open`, why "evidence not found"), `TestJudge_UnknownCriterionIgnored`, `TestJudge_DailyCap` (12 runs today → 13th skipped, panel state "Judging paused until tomorrow"; an owner edit runs once over the cap), `TestJudge_SuccessResetsFailures`, `TestJudge_FailureWritesNothing` (due moves 2 min × failures ahead), `TestJudge_ThirdFailureFlags`, `TestJudge_DaemonStartRequeuesStaleGoals` (due in the past at start → runs), `TestWATCHMAN07_OnlyJudgeWritesVerdicts` (grep-style: only `judge.go` writes a verdict other than `open`; `Set`'s reset to `open` is the one other writer — assert via a source scan like WATCHMAN-06), `TestJudge_OnlyArmedGoals`, `TestJudge_TakeBackMidRunStillWrites` (disarm between read and write → verdicts written, goal reached posts the report, deletes nothing).
- [ ] **Step 2: Implement** the judge (one LLM call; inputs per spec §5; Go-side evidence checks; write verdicts + events + clear due in one tx with CAS on revision; ledger `watchman.judge`).
- [ ] **Step 3: Failing goal-reached tests:** `TestGoalReached_AutoMergeOff` (in_review with open converged PR counts), `TestGoalReached_Umbrella`, `TestGoalReached_All` (umbrella not merged → not reached), `TestGoalReached_DismissedCountsBlockedHolds` (blocked/snoozed keep it open), `TestGoalReached_SetsReachedAt`, `TestGoalReached_UndoRearmWins` (armed_at changed → that row kept), `TestGoalReached_DisarmsEverySessionOfTarget`, `TestGoalReached_DisarmsTargetScopeRow`, `TestWATCHMAN08_GoalReachedDisarmsOnly` (no merge call, session not finished, report message present), `TestWATCHMAN04_GoalReachedHandsBack`, `TestGoalReached_EmptyPlanCriteriaDecide` (no sub-targets, all criteria met → reached), `TestGoalReached_RestoresHooks` (hand-back deletes arming → hooks restored, sidecar drops the session), `TestGoalReached_NotifiesAfterCommit` (fake notifier called once with the target id, only after the tx committed; not called when the tx fails).
- [ ] **Step 4: Implement** goal reached (one tx: CAS-delete arming rows, `reached_at`, report message; push notify after commit).
- [ ] **Step 5: Failing decision-line tests:** `TestDecisionLine_Inserted` (metadata `{watchman_item_id}`), `TestDecisionLine_SkippedWithoutGoal`, `TestDecisionLine_InsertFailureIgnored` (item still finished), extend `TestWATCHMAN03_SourcesAreOwnerOnly` to assert an OK from the chat lands on the journal row.
- [ ] **Step 6: Triggers.** Failing tests first: `TestTrigger_SubTargetDoneMarksDue` (through the real target status writer), `TestTrigger_ReviewRoundEndMarksDue` (in_review → in_progress / done through the same writer), `TestTrigger_AgentIdleNoOpenTaskMarksDue` (through the twin's idle path); the criteria-edit trigger is Task 1's Set assertion. Then wire the three hooks.
- [ ] **Step 6b: Judge's why in the twin's context.** Failing test `TestTwinReviewContext_CarriesNotMetWhy` (a `not_met` criterion with why "tests missing" → the twin's review prompt for that session contains the criterion text and the why; a goal-less session's prompt unchanged — keep `TestProj12_BriefCarriesWatchmanLineWhileArmed` green). Implement in the twin's review-context builder in `internal/watchmanact` (reads `watchmangoal.Get`).
- [ ] **Step 7: Run** `go test ./internal/watchmanact ./internal/watchmangoal ./internal/watchman ./internal/db`, guard suites `-run 'WATCHMAN'`, `make lint-diff`. PASS.
- [ ] **Step 8: Commit.**

### Task 4: Progress

**Depends on:** Task 1.
**Files:** Create `internal/watchmangoal/progress.go`, `progress_test.go`; Modify `cmd/watchman_goal.go` (`watchman progress --workbench W --session S --json`).
**Interfaces — Produces:**
```go
type TaskProgress struct{ TargetID int64; Title, Stage string /* plan|code|review|merged */; Blocked bool; SnoozedUntil *time.Time; Now string; SinceChange time.Duration; SessionID int64; Rounds []Round }
type Round struct{ Start, End time.Time; SentBack bool }
type TimelineEvent struct{ At time.Time; Kind, Text string; Ref string }
type Progress struct{ TargetID int64; Met, Total, Merged, Tasks, Running, RoundsToday, Decisions, Corrections int; Items []TaskProgress; Timeline []TimelineEvent }
func LoadProgress(ctx context.Context, d *db.DB, workbenchID, sessionID int64, now time.Time) (Progress, error)
```
- [ ] **Step 1: Failing tests:** `TestProgress_StagesFromStatusHistory`, `TestProgress_SentBackRound`, `TestProgress_BlockedKeepsLastStage`, `TestProgress_SnoozedShowsPlan`, `TestProgress_DismissedHidden`, `TestProgress_TimelineTodayNewestFirstCap50`, `TestWatchmanProgress_JSON` (cmd, allowed under agents).
- [ ] **Step 2: Implement** reading the target subtree + `target_status_history` + session report `Now` (read-only; no import of `sessionreport` internals beyond its exported reader).
- [ ] **Step 3: Run** `go test ./internal/watchmangoal`, `go test ./cmd -run WatchmanProgress`, sessionreport guards `go test ./internal/sessionreport -run TestProj14`. PASS.
- [ ] **Step 4: Commit.**

### Task 5: Watchman chat compose surface

**Depends on:** Task 1 (and Task 4 for Progress in the prompt — stub if parallel, wire on merge).
**Files:** Create `internal/watchmangoal/compose.go`, `actions.go` + tests; Modify `cmd/ai_query_compose.go`: replace the Tune-only checks with a `composeKinds map[string]composeKind{Surface, ContextID, NotThisKind, Compose}` registry (shared with #2731's `orchestrator` row — whichever task reaches the umbrella first introduces it, the other adds a row; existing Tune compose tests stay green unedited) and add `watchman_goal` (#2731's `--turn-origin` / `--turn-grants` flags are for its `orchestrator` row only: this chat files proposals, never writes); the hub's compose actions read the same registry by `context_type`, `internal/agentactions` (three proposal-only kinds), `cmd` surface wiring if the compose surface needs a CLI entry like Tune.
**Interfaces — Produces:** `func Compose(ctx context.Context, d *db.DB, conv int64, turnID, text string, ownerRow, withTools bool, logf func(string, ...any)) (system, prompt string, err error)` (same shape as `inboxtune.Compose`); action kinds `watchman_goal_set {target_id, goal, criteria, revision}`, `watchman_instruction_set {scope, ref_id, text}`, `watchman_agent_line {session_id, text}` — filed `pending`, executed only on the owner's Approve with origin `owner_chat`.
- [ ] **Step 1: Failing tests:** `TestWatchmanChat_OneConversationPerGoal` (two armed sessions of one target → one conversation id), `TestWatchmanCompose_IncludesGoalCriteriaProgressLast20` (21 items → 20, each tagged with session id), `TestWatchmanChatActions_PendingUntilApprove` (no write before Approve; Approve writes with `owner_chat`), `TestWatchmanChatActions_StaleGoalCard` (revision moved → card result "Goal changed — ask again"), `TestWatchmanChat_NoArmDisarmTool`.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Run** `go test ./internal/watchmangoal ./internal/agentactions ./internal/chat/...` plus the AGENT/actions guard suites (`-run 'AGENT'`). PASS.
- [ ] **Step 4: Commit.**

### Task 6: Strip, double button, menu, pane, observation, Take back toast (Swift)

**Depends on:** Task 1.
**Files:** Modify `WatchtowerKit/Sources/WatchtowerDesign/Tokens.swift` (`StripButton.width`, `StripButton.doubleWidth`; `DesignKit/Tokens.swift` is only the re-export), the split-pane picker (offers "Watchman" for an armed session instead of Workchat/Terminal), `DesignKit/KitPaneStrip.swift` (`KitStripToggle` fixed width), `Views/Workbench/WorkbenchSessionStrip.swift`, `Views/Workbench/WatchmanArmControl.swift` (double button + menu), `WatchtowerCore/Services/WorkspaceLayout.swift` (`WorkspacePane.sessionWatchman(Int64)`), `Services/WatchmanCenter.swift` (GRDB observation of `watchman_arming`; take back = `watchman disarm --session N`, which Task 1 routes through `TakeBack`; undo = `watchman arm --undo-take-back --session N`), `WatchtowerCore/Services/WatchmanArmingCopy.swift` (rename), tests in `Tests/` named below; the copy tests listed in spec §8.
**Interfaces — Produces:** `WorkspacePane.sessionWatchman(id)`; `WatchmanCenter.takeBack(sessionID:) async throws`, `WatchmanCenter.undoTakeBack(sessionID:) async throws`, `WatchmanCenter.armedState(sessionID:) -> ArmedState` (`.none | .direct(since:) | .viaTarget(since:)` + goal met/total).
- [ ] **Step 1: Failing tests:** `WorkbenchSessionStripTests.testArmedStripHasOneDoubleWatchmanButton`, `testStripGroupWidthConstant`, `testLegacyGoallessKeepsPhase2Pane`; `WorkspaceLayoutTests.testArmedSessionPaneIsWatchman`, `testTakeBackRestoresMode`; `WatchmanCenterTests.testArmingObservationFlipsPane`; `WatchmanArmingTests.testTakeBackUndoRearms`, `testUndoRefusalShown`, `testTargetArmedSessionHasNoTakeBack`; `WorkspaceLayoutTests.testSplitPickerOffersWatchmanForArmed`; Kit `TokenTests.testStripButtonDoubleWidth` (double = 2 × width + strip spacing); update `testChipReadsLearningWhileTheWorkbenchLearns`, `testStripAndPanelArmWithoutOnly`, `WatchmanArmingCopyTests.testSpecCopyIsVerbatim` and the other copy tests in spec §8 to `Watchman`.
- [ ] **Step 2: Implement**; the Watchman pane body is a placeholder view until Task 8.
- [ ] **Step 3: Run** `make kit-test FILTER=TokenTests`, `make test-swift FILTER='WorkbenchSessionStripTests|WorkspaceLayoutTests|WatchmanCenterTests|WatchmanArming|WatchmanMockCopyTests|WatchmanJournalViewModelTests|WatchmanJournalCopyTests'`, `make lint-swift`. PASS.
- [ ] **Step 4: Shot** `make desktop-shots DESKTOP_SHOTS=<dir>` → `strip-armed-double` matches mockup §2.
- [ ] **Step 5: Commit.**

### Task 7: Hand-over sheet (Swift)

**Depends on:** Tasks 1, 2, 6.
**Files:** Modify `Views/Workbench/WatchmanArmSheet.swift` (+ a `WatchmanArmSheetModel` in `WatchtowerCore` for testability), `WatchmanCenter.swift` (`handOver(_:)`, `draft(target:session:)`, `effectiveAutoMerge(workbench:)` via `watchman settings get --json`).
**Interfaces — Consumes:** CLI `goal draft`, `arm --hand-over-file` (send the `target_id` and revision the sheet was opened with; `ErrStale` → "Changed elsewhere — reload"), `settings get` (#2730).
- [ ] **Step 1: Failing tests:** `WatchmanArmSheetTests.testDraftFills`, `testDraftFailureKeepsFields`, `testLateDraftDropped`, `testHandOverDisabledUntilGoalAndCriterion`, `testExistingGoalOpensWithoutDraft`, `testMergingPickerOnlyOnFirstHandOver`, `testCLIFailureKeepsSheetOpen`.
- [ ] **Step 2: Implement** per spec §3 and mockup §3.
- [ ] **Step 3: Run** `make test-swift FILTER=WatchmanArmSheetTests`, `make lint-swift`; shot `hand-over-sheet-goal`.
- [ ] **Step 4: Commit.**

### Task 8: Watchman view — chat, side panel, drill-ins, Progress, journal filter (Swift)

**Depends on:** Tasks 3, 4, 5, 6.
**Files:** Create `Views/Workbench/Watchman/WatchmanSessionView.swift` (PanelSplit: embedded chat + side panel), `WatchmanSidePanel.swift`, `WatchmanCriterionDetail.swift`, `WatchmanDecisionDetail.swift`, `WatchmanTaskDetail.swift`, `WatchmanProgressView.swift`; `WatchtowerCore/Database/Queries/WatchmanGoalQueries.swift` (GRDB read of goal/criteria/events), `ViewModels/WatchmanSessionViewModel.swift`; Modify `WatchmanJournalQueries.swift` (`nights(session:)` filter), the embedded chat compose options (`context_type 'watchman_goal'`), the decision-line row renderer (one-line event + OK / Correct… wired to `WatchmanFeedbackQueries`).
- [ ] **Step 1: Failing tests:** `WatchmanJournalQueriesTests.testNightsFilterBySession`, `WatchmanSessionViewModelTests.testPanelRowsFromGoal`, `testCriterionRowOpensDetail`, `testProgressRouteAndBack`, `testDecisionLineOKWritesFeedback`, `testJudgingPausedBanner`, `testCouldntJudgeBanner`, `testGoalReachedShowsReport`.
- [ ] **Step 2: Implement** per spec §4/§6 and mockup §1/§4/§5.
- [ ] **Step 3: Run** `make test-swift FILTER='WatchmanSession|WatchmanJournalQueriesTests'`, `make lint-swift`; shots `watchman-view`, `progress`, `goal-reached`.
- [ ] **Step 4: Commit.**

### Task 9: Hub slice and actions (Go)

**Depends on:** Task 1 (Tasks 2, 4, 5 for draft/progress/chat — wire what is merged, the rest on merge).
**Files:** Create `internal/hub/slices/sources/watchman_session.go` + test; `internal/hub/actions/handlers/watchman.go` + test; Modify `internal/hub/slices/kinds.go` (`KindWatchmanSession = "watchman_session"`), `internal/hub/wire/payloads.go`, the chat-kinds routing for `context_type 'watchman_goal'` (Tune pattern: `tune_feed.go`, `handlers/tune.go`); then `make gen-interface` if any `internal/tower/api` type changes.
**Interfaces — Produces:** slice payload `{session_id, target_id /* 0 = none; sent back by watchman_hand_over */, armed, since, armed_by, goal{target_id, text, revision, criteria[{id,text,verdict,why,evidence}]}, progress, merging{value, source}}`; actions `watchman_hand_over`, `watchman_take_back`, `watchman_undo_take_back`, `watchman_goal_set`, `watchman_goal_draft` (origin `owner_phone`, each carrying the revision read).
- [ ] **Step 1: Failing tests:** `TestWatchmanSessionSlice_PublishesOnArmingChange`, `TestWatchmanSessionSlice_PublishesOnCriteriaChange`, `TestWatchmanSessionSlice_TargetDeleted`, `TestWatchmanSessionSlice_PublishesOnSubtreeChange` (a sub-target status change → republished with new Progress), `TestHubWatchmanHandOver_OriginPhone`, `TestHubWatchmanHandOver_StaleRevision`, `TestHubWatchmanUndoTakeBack_TooLate`, `TestHubWatchmanTakeBack_StoresUndoCopy`, `TestHubWatchmanHandOver_InstallsHooks` (phone hand-over → hooks installed and sidecar refreshed through `SyncArming`), `TestHubWatchmanGoalSet_OriginPhoneAndStale`, `TestHubWatchmanGoalDraft_ReturnsDraft`, `TestHubWatchmanChat_RoutesToGoalConversation`, `TestHubWatchmanChat_RetrySameClientKeyOneTurn` (the shared compose kinds keep `tune_turn`'s replay guard: `client_key` → turn id `hub-<client_key>`, not `NonIdempotentKinds`), `TestHubWatchmanChat_PhoneApproveNeedsPermissions` (a chat turn writes nothing itself; Approve of its card from a phone without `permissions` → `not_permitted`, nothing written).
- [ ] **Step 1b: Grants (same rule as #2730's `watchman.settings_set`: loosening needs `permissions`, tightening none).** `GrantFor`: `watchman_hand_over` and `watchman_undo_take_back` → `permissions` (they give the twin autonomy and may write `auto_merge`); `watchman_goal_set` → `typing`; `watchman_take_back`, `watchman_goal_draft` → none. Failing tests `TestWatchmanActGrant` (table over the five actions) and `TestHubWatchmanHandOver_NoGrantNotPermitted` (no `permissions` grant → `not_permitted`, nothing written); the phone sheet (Task 10) shows the refusal reason inline — `HandOverSheetTests.testNotPermittedShowsReason`.
- [ ] **Step 2: Implement.**
- [ ] **Step 3: Run** `go test ./internal/hub/...`, `make gen-interface-check`, LIVE/relay contract guards (`go test ./internal/hub/actions/handlers -run 'Contract|NotAllowed'`). PASS.
- [ ] **Step 4: Commit.**

### Task 10: iPhone screens (Kit + Mobile)

**Depends on:** Tasks 5, 9.
**Files:** Kit: `WatchtowerKit/Sources/WatchtowerKit/Watchman/WatchmanSessionViewModel.swift` + slice decoding in `WatchtowerSync`; Mobile: `WatchtowerMobile/Sources/Features/Workbench/Watchman/` (chat with status card, Progress, task, criterion, ◈ sheet, hand-over sheet, goal reached), the session ⋯ menu entry `Hand to Watchman`; `make mobile-gen` if files are added to `project.yml` groups.
- [ ] **Step 1: Failing tests:** Kit `WatchmanSessionViewModelTests.testArmedOpensWatchmanView`, `testUnarmedKeepsWorkchat`, `testSentWaitsForMac`, `testStaleRevisionReloads`, `testUndoToast`, `testLegacyGoallessKeepsWorkchatWithGoalEntry`; Mobile `WatchmanSheetTests.testHandOverDisabledUntilGoalAndCriterion`.
- [ ] **Step 2: Implement** per spec §7 and mockup §6.
- [ ] **Step 3: Run** `make kit-test FILTER=WatchmanSessionViewModelTests`, `make mobile-test MOBILE_FILTER=WatchmanSheetTests`, `make lint-swift`; `make mobile-shots` for the 7 screens.
- [ ] **Step 4: Commit.**

### Task 11: Docs and inventory

**Depends on:** Tasks 1–10.
**Files:** Modify `docs/inventory/watchman.md` (WATCHMAN-07, WATCHMAN-08 with their guard tests), `docs/features/watchman.md` (Watchman mode section; a section "Who approves the design, the spec and the plan" from `docs/superpowers/specs/2026-12-10-watchman-checkpoints-design.md`: the three keys and their defaults, the check on every new hand-over and its exceptions, what the twin does with an owner's review, the order of documents, every writer of the keys and who wins a race), `docs/features/README.md` (summary line: migration 00224, CLI verbs, `watchman_session` slice, the three review keys, WATCHMAN-09), the guide page for workbench sessions under `docs/guide/` (per `WRITING.md`).
- [ ] **Step 1:** Write the entries; `go test ./docs/guide` (8 KB cap) and the inventory consistency test if any (`go test ./internal/... -run Inventory`). PASS.
- [ ] **Step 2: Commit.**

## Phase gate

After Tasks 1–5 + 9 (Go) and again after 6–8, 10: full `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`, `scripts/leak-check.sh`; with phone changes `make mobile-test`. Before the umbrella PR: the whole gate once more.
