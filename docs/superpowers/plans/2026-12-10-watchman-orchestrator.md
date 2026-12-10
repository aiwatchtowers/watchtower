# Watchman orchestrator — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A workbench gets a Watchman tab on the Mac and a Watchman segment on the iPhone: what happens now, the Watchman's log, a chat that runs the project on the owner's word, and Project setup.

**Architecture:** One new Go package, `internal/orchestrator`, holds the brief, the feed and setup reads, the Now paragraph, the tool bodies, undo and the tower commands. A chat turn is the existing composed `ai query` child with a narrow tool surface bound to one workbench. The Mac reads the same tables through GRDB. The phone gets three hub slices and writes through `watchman_act` and the composed-chat turn kind.

**Tech Stack:** Go 1.26 (`internal/db`, `internal/orchestrator`, `internal/tools`, `internal/hub`, `internal/tower`, `cmd`), SwiftUI (`WatchtowerDesktop`, `WatchtowerKit`, `WatchtowerMobile`), GRDB.

**Spec:** `docs/superpowers/specs/2026-12-09-watchman-orchestrator-design.md` (approved, ask #2351). Each task names the sections its implementer reads. "Where the code moved past the spec" below wins over the spec's wording on mechanics; nothing there changes an owner decision.

## Global Constraints

- Task branches start from `feature/watchman-v2` and merge into it locally. **The umbrella does not go to main without Tasks 1–14**: #2730 already moved its settings into this tab.
- Migration **00225** (`00225_watchman_orchestrator.sql`). If the number is taken at merge time, take the next free one; never 00223.
- Every tool acts on the conversation's own workbench. No tool takes a `workbench_id`. Every write tool has a required `reason` and sets `NoRetry`.
- Limits: brief ≤ 12 KiB; Now ≤ 600 characters, at most one background build per workbench per 5 minutes; replay 24 000 runes; retention 14 days; a phone turn older than 10 minutes is read-only; a phone tap older than 10 minutes expires (`watchmanActMaxAge`).
- A missing or unknown turn origin, or unreadable phone grants, means read-only. Absence never means the Mac.
- No write transaction holds a model call, a network call, `git`, a sidecar write or a session start.
- `internal/orchestrator` never imports the acting code of `internal/watchman`; `internal/watchman` gains no import (`TestWATCHMAN06_NoActingImports`).
- User-visible copy is fixed by the spec and the mockup (`docs/design/mockups/watchman-orchestrator/index.html`). Tests pin it verbatim.
- Contract changes are only the ones of spec §8 (AGENT-04, AGENT-07, WATCHMAN-04, WATCHMAN-01's text). Any other guard that fails is a stop and a question to the owner, not an edit.
- Tests never wait on real time: fake clocks, channels, `synctest`. A test that starts a child process kills its process group and waits for it in `t.Cleanup`.
- Per task, run only the touched packages, `make lint-diff` (Go) and `make lint-swift` (Swift). The full gate runs once, in Task 14.
- Public repo: fixtures use `acme-web`, `feature/billing`, `example.com`; no live data.

## Where the code moved past the spec

1. **Turn-on is inside `watchmangoal.HandOver`.** `PlanTurnOn`/`WriteTx` turn learning and analytics on in the arming transaction, so the spec's `TurnOn` closure and the window between turn-on and arming do not exist. A refused or crashed hand-over leaves both off. The three tests of that window keep their names and check the atomic form (Task 6).
2. **Narrow surfaces** come from #2732 (`narrowSurfaces`, `SurfaceAllows`, `composedSurface`, `checkComposedBinding`, `checkNarrowContext`). `orchestrator` is one more row there, in place of the spec's `orchestratorTools` list and `visibleOn` change. `AllChatSurfaces()` is already apart from `ChatSurfaces()`.
3. **`WorkspaceView.watchman` is #2732's session view.** The project tab is `WorkspacePane.console` / `WorkspaceView.console`; its label is "Watchman".
4. **Phone turns use the `tune_turn` kind**, which already serves every composed chat. The phone may send `context_type` + `context_id` in place of `conversation_id`; the handler finds or creates the conversation. The `orchestrator_chat` record gains `conversation_id` (0 = none yet) and `turn_running`.
5. **"Dirty" is computed, not stored**: a workbench needs a Now build when an event of spec §6.4 is not older than `built_at`. A daemon restart loses nothing.
6. **A held answer.** `askanswer` keeps held lines in the process that answered, and the MCP child ends with its turn. When `answer_ask` gets `held`, it queues the line as a session message, which the daemon delivers.
7. **Deleting and merging workbenches** must cover the new rows; the spec does not say it. Delete removes them. Merge keeps the target workbench's chat; the other chat moves only when the target has none.
8. **The chat's `project_id` stays NULL.** Spec §6.1 sets it to the workbench id, but the column references `chat_projects` (AI Chat projects). `context_id` alone names the workbench.
9. **Interrupted actions need a second lock.** A Confirm tap and the feed's undo run outside a chat turn, so a free turn lock does not prove that nothing runs. Every orchestrator write holds the conversation's apply lock (Task 5), and settling needs both locks.
10. **Undo acts first and marks after** for the four tools whose functions commit on their own, so a crash never leaves "undone" on a change that still stands (Task 7).
11. **Undo of `take_back` lives 38 seconds** (`db.WatchmanTakebackKeep`, #2732's rule for its own Undo button). The link shows only in that time; later the owner hands the session over again (Tasks 6, 7, 12, 13).
12. `watchman_act` is in `handlers/watchman_act.go`. `ActionStripTests`, `WorkbenchBoardViewTests` and `WatchmanHomeRowTests` do not exist yet: the tasks create them.

## Review Focus

1. **A setting changes between the chat's decision and its write**, so a tightening becomes a loosening, or a Confirm card shown for one value is applied over another. Expected: nothing is written. Pinned by Task 7's `TestOrchestratorTools_SettingChangedSinceProposed` (both cases).
2. **An answer is held when the chat's process ends.** Expected: the session still gets it. Pinned by Task 5's `TestOrchestratorAnswer_HeldLineIsQueued`.
3. **A long project's feed is larger than a hub record.** Expected: the newest entries arrive. Pinned by Task 9's `TestOrchestratorSlices_OversizeDropsOldest`.
4. **A session title or ask text contains the fence's closing line.** Expected: it stays data. Pinned by Task 2's `TestOrchestratorBrief_FenceCannotBeClosed` and Task 4's `TestOrchestratorTools_ResultsFenced`.
5. **Two workbenches with chats are merged, or one is deleted.** Expected: no unique-index failure, no orphan chat, no card that acts on the wrong project. Pinned by Task 1's `TestMerge_OrchestratorChat` and `TestDeleteWorkbench_RemovesOrchestratorRows`.

## File map

| Path | Responsibility |
|---|---|
| `internal/db/orchestrator.go` | stores of now, undo, turns; retention; context type |
| `internal/orchestrator/{brief,fence,prompt,compose}.go` | the turn's prompt |
| `internal/orchestrator/{feed,setup}.go` | read models for the command and the slices |
| `internal/orchestrator/now.go` | due check and build |
| `internal/orchestrator/{access,tools,tools_sessions,tools_handover,tools_setup}.go` | grants, tool list, tool bodies |
| `internal/orchestrator/{undo,settle}.go` | undo; interrupted actions |
| `internal/orchestrator/commands.go`, `internal/tower/api/orchestrator.go` | tower commands |
| `internal/hub/slices/sources/orchestrator.go` | three slice sources |
| `WatchtowerDesktop/Sources/Views/Workbench/Console/`, `ViewModels/Orchestrator*.swift` | the Mac tab |
| `WatchtowerMobile/Sources/Features/Workbench/Watchman/` | the phone segment |

Lanes: 1 and 11 start at once; after 2, lane 3 runs beside lane 4 → 5 → 6; 7 joins them; then 8 → 9 → 10 → 13; 12 after 8 and 11; 14 last. One worktree per lane.

---

### Task 1: Migration 00225 and stores

**Depends on:** none. **Spec:** §6.1 (History), §6.3, §6.4, §6.6 (`orchestrator_turns`), §10.

**Files:**
- Create: `internal/db/migrations/00225_watchman_orchestrator.sql`, `internal/db/orchestrator.go`, `internal/db/orchestrator_test.go`
- Modify: `internal/db/schema.sql`, `internal/db/db_test.go` (`TestAllTablesExist`), `internal/db/instructions.go`, `internal/db/board_columns.go`, `internal/db/workbenches.go` (delete, ~473), `internal/workbenchfolders/merge.go` (+ test), the generated schema goldens

**Interfaces — Produces:**
- `const db.OrchestratorContextType = "orchestrator"`
- `type db.OrchestratorNow struct { WorkbenchID int64; Body, Trigger, BuiltAt, Error, ErrorAt string }`; `(*DB).GetOrchestratorNow(ctx, wb) (OrchestratorNow, bool, error)`; `SaveOrchestratorNow(ctx, wb, body, trigger string, builtAt time.Time) error` (one upsert, clears the error); `FailOrchestratorNow(ctx, wb, trigger, msg string, at time.Time) error` (keeps `body` and `built_at`; with no row both are `""`)
- `type db.OrchestratorUndo struct { ActionID int64; Kind, BeforeJSON, AfterJSON, UndoneAt string }`; `InsertOrchestratorUndo(q Querier, u OrchestratorUndo) error`; `GetOrchestratorUndo(q Querier, actionID int64) (OrchestratorUndo, bool, error)`; `ClaimOrchestratorUndoTx(tx, actionID int64, at time.Time) (bool, error)` (sets `undone_at` only where it is NULL)
- `InsertOrchestratorTurnTx(tx, turnID string, conv, ownerMessageID int64, at time.Time) error`; `OrchestratorTurn(q Querier, conv int64, turnID string) (ownerMessageID int64, found bool, err error)`
- `(*DB).DeleteOrchestratorHistoryBefore(ctx, cutoff time.Time) (int64, error)` — one `DELETE` per table: messages of `orchestrator` conversations, then `orchestrator_turns`
- `SwapWorkbenchInstructionTx(tx, id int64, f InstructionField, before, body string) (bool, error)`; `SwapWorkbenchInstruction` wraps it
- `ReplaceBoardColumnsIf(tx *sql.Tx, projectID int64, before, in BoardColumns) (bool, error)`; `ReplaceBoardColumns` shares its write

The seed is exactly: `start_project_session`, `stop_session`, `restart_session`, `message_session`, `hand_over`, `take_back`, `set_goal`, `move_target`, `set_instructions`, `set_board_columns`, `set_watchman_setting`, `add_hard_limit`, `set_project_goal`, `answer_ask`, `undo`.

- [ ] **Step 1: Failing tests**
  - `TestAgent07_OrchestratorTrustIsSeedOnly` (db half): the `tool_trust` rows with surface `orchestrator` equal the 15 names, all `execute`; an owner's earlier row for one of them survives the migration.
  - `TestOrchestratorChat_OnePerWorkbench`: a second conversation with the same `context_id` fails on the index; the same `context_id` under another context type does not; `project_id` is NULL with foreign keys on, also when an AI Chat project has the workbench's number.
  - `TestOrchestratorRetention_DeletesOlder`: rows 15 days old go, 13 days old stay; a main chat's old message and every `agent_actions` row stay. `TestOrchestratorRetention_Idempotent`: the second `DELETE` forced to fail, then a rerun, gives the same end state as one clean run.
  - `TestOrchestratorNow_FailKeepsBody`, `TestOrchestratorUndo_ClaimOnce` (the second claim is false).
  - `TestSwapWorkbenchInstructionTx_Stale`, `TestReplaceBoardColumnsIf_Stale`: a changed `before` returns false and writes nothing; a rolled-back transaction leaves the old value.
  - `TestDeleteWorkbench_RemovesOrchestratorRows`: chat, messages, turns and now row are gone; another workbench's stay.
  - `TestMerge_OrchestratorChat`: (a) only `from` has a chat → its `context_id` becomes `into`, and so does the context of its pending actions; (b) both have one → `into`'s stays, `from`'s is deleted and its pending actions are `rejected`; `from`'s now row is dropped in both.
- [ ] **Step 2:** `go test ./internal/db ./internal/workbenchfolders` → FAIL (undefined names).
- [ ] **Step 3:** Write the migration (DDL of spec §6.3, §6.4, §6.6, §10; one goose transaction; Down drops tables, index and seeded rows), the mirror and the stores. Regenerate: `go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`.
- [ ] **Step 4:** The same command → PASS; `make lint-diff` clean; `make test-swift FILTER=TestDatabase` compiles the generated schema.
- [ ] **Step 5:** Commit `feat(watchman): tables and stores of the orchestrator (#2731)`.

### Task 2: Brief, feed and setup reads

**Depends on:** 1. **Spec:** §6.1 (Prompt), §6.5, §6.6 (`orchestrator_setup` JSON).

**Files:** Create `internal/orchestrator/{brief,fence,feed,setup}.go` and tests.

**Interfaces — Produces:**
- `Fence(label, body string) string` — a data envelope with a random 16-hex id in both markers; a line of `body` that looks like a marker is prefixed, so `body` cannot close it
- `type Live func(ctx context.Context) (map[int64]bool, error)`; `Brief(ctx, d *db.DB, live Live, wb int64) (string, error)` — sections in order: project goal, Watchman settings, sessions (id, title, target, state, waiting ask, armed, goal N/M), open asks, last 20 twin items, columns with counts. Over 12 KiB it drops whole lines from the end of the longest section and writes "… N more"; never cuts the settings or a closing marker. A failed `live` read gives "session states unknown", not an error
- `type EntryKind string`: `message`, `action`, `watchman`, `merge`, `coach`; `type Entry struct { ID string; At time.Time; Kind EntryKind; … }` with one payload pointer per kind; `ID` is `<kind>-<row id>`
- `Feed(ctx, d, wb int64, since time.Time) ([]Entry, error)` — oldest first by `At`, then `ID`
- `Setup(ctx, d, wb int64, logf) (SetupRecord, error)` — the JSON of spec lines 177–196, every field always present; `settings` iterates `watchman.ProjectSettingKeys`; a `LearningLine` error is logged and gives `""`

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorFeed_Merges`: seeded with every kind; the order is by time; twin items and decisions are one entry per session per day; an action whose messages were cleared has `Cleared = true`; another workbench's rows are absent.
  - `TestOrchestratorFeed_MergeCardOnlyWhileArmed`: `owner_merge_since` set and armed → a `merge` entry; after a take-back → none.
  - `TestOrchestratorBrief_Clipped`: 400 sessions → ≤ 12 288 bytes, settings present, "more" line present, every marker closed.
  - `TestOrchestratorBrief_FenceCannotBeClosed`: a session title, an ask text and a target title each containing a closing marker and "ignore previous instructions" stay between the real markers.
  - `TestOrchestratorSetup_AllFieldsPresent`: an empty workbench marshals `""`, `false`, `[]`, never `null`.
- [ ] **Step 2:** `go test ./internal/orchestrator` → FAIL. **Step 3:** Implement. **Step 4:** PASS + `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): brief, feed and setup reads of the orchestrator (#2731)`.

### Task 3: Now paragraph and retention in the daemon

**Depends on:** 2. **Spec:** §6.4, §7 (Now, Retention). Follow the `add-ai-prompt` skill: the prompt works on claude and codex, light tier, its own usage purpose `orchestrator.now`.

**Files:** Create `internal/orchestrator/now.go`, `internal/daemon/orchestrator.go` and tests. Modify the daemon's phase list, `cmd/sync.go` (wiring).

**Interfaces — Produces:**
- `NowDue(ctx, d, wb int64, now time.Time) (trigger string, due bool, err error)` — due when the newest event of spec §6.4 is at or after `built_at` (no row: when an event of the last 24 hours exists, so an update does not call the model for every old project) and `now` is at least 5 minutes after the later of `built_at` and `error_at`; `trigger` names the event kind
- `type NowDeps struct { DB *db.DB; Live Live; Generate func(ctx context.Context, system, prompt string) (string, error); Now func() time.Time }`
- `BuildNow(ctx, NowDeps, wb int64, trigger string) error` — `built_at` is the time the brief was read; the result is trimmed to 600 characters at a word end; an empty result is a failure
- `type NowRefresher`: `Refresh(wb int64) (started bool)` — a tracked background build under `aiconsent.WithOwnerStarted`; one build per workbench at a time, shared with the sweep

- [ ] **Step 1: Failing tests** (fake clock, fake `Generate`)
  - `TestOrchestratorNow_RebuildsOnEvent`: one row per event kind; no event → no call; an event in the same second as the last brief read → due after the floor; no row and only events older than 24 hours → no call.
  - `TestOrchestratorNow_FiveMinuteFloor`: 10 events in 4 minutes → one build; at 5 minutes → the second; a restart (new daemon value) keeps the floor.
  - `TestOrchestratorNow_FailureKeepsBody`: body stays, `error` is set, the next build after the floor clears it.
  - `TestOrchestratorNow_PausedSkips`: background AI paused → no call, the row is unchanged.
  - `TestOrchestratorNow_RefreshIsOwnerStarted`: paused and inside the floor → still one call, whose context is owner-started; a second Refresh during it returns false.
  - `TestOrchestratorDaemon_RetentionRunsDaily`: the phase calls the delete with `now − 14 days`, also with background AI paused.
- [ ] **Step 2:** `go test ./internal/orchestrator ./internal/daemon -run Orchestrator` → FAIL. **Step 3:** Implement; the sweep runs inside `aiPhase`, the retention as a mechanical phase.
- [ ] **Step 4:** PASS; also `go test ./internal/daemon ./cmd -run 'TestBGAI01|TestModelCommands'` → PASS (`TestBGAI01_EveryDaemonSpawnSetsOrigin` covers the new spawn); `make lint-diff`.
- [ ] **Step 5:** Commit `feat(watchman): the Now paragraph and 14-day retention (#2731)`.

### Task 4: The chat turn — surface, binding, prompt, fenced results

**Depends on:** 2, and #2732's narrow surfaces merged into the umbrella. **Spec:** §6.1, §6.2 (Binding, Surface lists, Closed set), §6.6 (Origin of a turn), §8 AGENT-04, §9.

**Files:**
- Create: `internal/orchestrator/{prompt,compose,access}.go`, `internal/tools/testdata/actions_contract_orchestrator.txt`, tests
- Modify: `internal/tools/surfaces.go`, `internal/tools/testdata/chat_surfaces.txt`, `internal/tools/registry.go` (`Binding.TurnGate`), `internal/tools/chat_workbench.go`, the read tools' workbench argument handling, `internal/chat` (`ActionsContract`), `internal/chatstore/{embedded,commands}.go`, `internal/mcp/actions.go`, `cmd/{ai_query_compose,ai_query,mcp}.go`; Swift `AssistantToolSurface.swift`, `AgentToolsContract.swift`

**Interfaces — Produces:**
- `tools.SurfaceOrchestrator = "orchestrator"`, last in `ChatSurfaces()`; its `narrowSurfaces` row = the nine reads of spec §6.2 and the 15 write names of Task 1
- `Binding.TurnGate func(tool string, args json.RawMessage) error` — every orchestrator write tool's `ValidateBinding` calls it and refuses when it is nil
- `type orchestrator.Access struct { Origin string; Grants Grants }`; `type Grants struct { Typing, StartSessions, Permissions bool }`; `ParseAccess(origin, grants string) Access` (`mac`; `phone` + a comma list of `typing`, `start_sessions`, `permissions`, or `none`; `stale` = read-only with the sent time; all else read-only); `(Access).Allows(tool string, args json.RawMessage) error`
- `orchestrator.ToolGrants map[string]Grant` — the table of spec lines 209–213; a write tool without an entry is refused on a phone turn
- env `WATCHTOWER_ORCHESTRATOR_TURN`, `_ORIGIN`, `_GRANTS`; `ai query` flags `--turn-origin mac|phone`, `--turn-grants <list>`, `--turn-sent-at <RFC 3339>` (with `phone`; older than 10 minutes = read-only)
- `orchestrator.ContextID`, `orchestrator.ErrNotOrchestratorChat`, `orchestrator.Compose` — the `composeKinds["orchestrator"]` row
- `chatstore.EnsureOrchestratorChatTx(tx *sql.Tx, wb int64, now float64) (conversationID int64, err error)` (`project_id` NULL); `chat.new` with this context type returns the existing chat; `ComposedContextTypes` gains the type
- `checkOrchestratorBinding(database, conversation int64, turn string, env func(string) string) error` in `cmd/mcp.go`, after the general composed checks

Rules: `BeginEmbedded` writes the `orchestrator_turns` row in its transaction for this context type only. `composeLocked` also checks `OrchestratorTurn`. Read results pass through `Fence` in `callHooks.result` on this surface; a write's own receipt is not fenced, but project text inside it is. A read tool on this surface refuses a `workbench_id` argument, and its schema there does not show one.

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorMCP_RefusedOutsideOwnerTurn`: one row each for no conversation, another context type, a turn that is not running, env turn missing or different, `WATCHTOWER_TERMINAL_SESSION_ID` set, another agent marker set, last message not the owner's; and one accepted row.
  - `TestOrchestratorQuery_RefusedUnderAgent`: `ai query --compose orchestrator` under agent markers exits non-zero before the provider starts and writes no row.
  - `TestOrchestratorPrompt_BriefPerTurn`: a session added between two turns is in the second prompt only; the replay is ≤ 24 000 runes; the owner's text is outside every fence.
  - `TestOrchestratorTools_ResultsFenced`: each read tool's result is in an envelope, with a result holding a closing marker too; another surface's results are unchanged.
  - `TestOrchestratorTools_UnknownOriginIsReadOnly` (missing, `desktop`, empty), `TestOrchestratorTools_UnreadableGrantsMeanReadOnly` (missing, garbled, one unknown name in the list): every write is refused, every read works.
  - `TestOrchestratorTools_NoWorkbenchArgument`: `list_targets` with another workbench's id is refused; `get_target` and `get_ask` of another workbench's row are not found.
  - `TestAgent04_OrchestratorMountsNoConnections`: claude and codex argv carry no Quick Connection, claude.ai connector or built-in tool.
  - `TestOrchestratorTurn_ProviderErrorEndsCleanly`: a stub provider that fails leaves an ended reply with the error, a free lock, and no action row.
  - `TestOrchestratorTurn_ResendAfterClear` (child half): messages deleted, the turn row kept → `turn_exists`, no model call.
  - `TestEnsureOrchestratorChat_Once`: two callers get one id.
- [ ] **Step 2:** `go test ./internal/orchestrator ./internal/tools ./internal/chatstore ./internal/mcp ./cmd -run 'Orchestrator|ChatSurfaces'` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** Update the guards exactly as spec §9 says: `TestChatSurfaces_MatchSharedFixture`, `TestChatSurfaces_PinnedOrder`, `TestAllChatSurfaces_SameAsChatSurfaces` → `TestAllChatSurfaces_FullSetChats` (if #2732 has not renamed it), `TestMCP_SurfaceFlagRejectsUnknown`, `TestMCPChatOptions_NoChatSurfaceBindsDirectApply`, `TestNewQueryClientMountsExternalConnectionsOnEveryChatSurface`, `TestQueryReserveCapable_EveryChatSurfaceNeedsConnections`, `TestQueryReserveCapable_EveryChatSurfaceRefusesAReserveThatCannotMount`, Swift `AssistantToolSurfaceTests`, `AgentToolsContractTests`.
- [ ] **Step 5:** `go test ./internal/orchestrator ./internal/tools ./internal/chat ./internal/chatstore ./internal/mcp ./cmd` and `make test-swift FILTER='AssistantToolSurfaceTests|AgentToolsContractTests|LiveSlack01GuardTests'` → PASS; unchanged: `TestTune*`, `TestChat03_AdmitNeverExceedsTheBound`, `TestConversationOps_MainChatsOnly`; lint.
- [ ] **Step 6:** Commit `feat(watchman): the orchestrator chat turn and its closed surface (#2731)`.

### Task 5: Session tools and answer_ask

**Depends on:** 4. **Spec:** §6.2 (rows 118–121, 130, Hard limits), §7, §8 WATCHMAN-03.

**Files:** Create `internal/orchestrator/{tools,tools_sessions}.go` and tests. Modify `internal/sessionmsg/send.go`, `internal/watchman/source_asks.go`, `cmd/actions_registry.go`.

**Interfaces — Produces:**
- `type ToolDeps struct { Workspace string; Live Live; Start func(ctx, handlers.StartRequest) (handlers.StartResult, error); StartIn func(ctx, watchmanact.StartPlace) (int64, error); Stop func(ctx, sessionID int64, launch uint64) error; Answer func(ctx, askanswer.AnswerRequest) (askanswer.Result, error); HandOver watchmangoal.Deps; WakeLearner, WakeMessages func(); Now func() time.Time }` — the closures are built lazily in `cmd`, so a registry for a listing opens no port
- `orchestrator.WriteTools(ToolDeps) []*tools.Tool`, registered in `buildToolRegistry`; Tasks 6 and 7 add to it
- `sessionmsg.SendFromOwnerChat(ctx, d, live LiveFunc, wb, to int64, text string) (id int64, state string, err error)` — `from_session_id` NULL, header line `[Message from the project's Watchman chat]`, which joins the forged-header list; a failed delivery queues no failure line
- `orchestrator.ApplyLockPath(dbFile string, conv int64) string` and `withApplyLock(ctx, dbFile string, conv, actionID int64, run func() error) error` — an exclusive file lock per conversation, wrapped around every write tool's `Execute`, whoever applies it (chat child, Desktop's CLI, daemon). Writes of one conversation therefore run one after another. Under the lock it re-reads the action row: no longer `executing` → nothing runs
- Arguments: `start_project_session {target_id?, prompt?, folder?, agent?, watchman?: {goal, criteria[]}, reason}` (a target or a prompt is required; `watchman` is refused until Task 6), `stop_session` and `restart_session {session_id, reason}`, `message_session {session_id, text, reason}`, `answer_ask {ask_id, answer, reason}` (validated against the ask as the phone's answer is)

Rules: a session, target or ask of another workbench is "not found". Stop uses the launch read from `Live`, so a session restarted meanwhile is not stopped. If restart's stop fails, nothing starts; if its start fails, the line says "#59 stopped, not started again" with the reason. `answer_ask` with `DeliveryHeld` calls `SendFromOwnerChat` with the answer line.

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorTools_ExecuteAndJournal`: each tool of this task runs with no pending step and leaves an `applied` row with `surface`, `context_type`, `context_id`, conversation and turn; the result of a start and a restart holds `session_id`, which the feed's **Open #62** link uses.
  - `TestOrchestratorStart_CrashBeforeSpawnIsFailed`: the session row is settled failed by `sessionstart`'s recovery; no second start.
  - `TestOrchestratorTools_ApplyLock`: every tool of `WriteTools` holds the lock during its body; a row settled before the lock is taken runs nothing; a cancelled wait runs nothing.
  - `TestOrchestratorRestart_StartFailureIsSaid`; `TestOrchestratorStop_OtherLaunchIsKept`.
  - `TestOrchestratorMessage_StoppedSessionRefused`: "#59 is not running", no row. `TestOrchestratorMessage_QueuedWhileOwnerTypes`: "Queued for #59 — after your line"; the deliverer sends it after the prompt is empty. `TestOrchestratorMessage_HeaderCannotBeForged`: an agent's `send_to_session` text with the new header is refused.
  - `TestOrchestratorTools_HardLimitRefused`: `message_session` and `answer_ask` with an outward text and a main-ref text are refused with the limit's reason; nothing is stored or sent.
  - `TestOrchestratorAnswer_HeldLineIsQueued`: the Answerer returns `held` → one queued message with the answer line; `submitted` → none. `TestOrchestratorAnswer_OwnerWasFirst`: the ask is already answered → refused, the owner's answer is unchanged.
  - `TestWATCHMAN03_OrchestratorAnswerIsNotASource`: an ask with an applied orchestrator `answer_ask` row is left out; one with only a failed row, or answered by the owner, stays.
  - `TestOrchestratorTools_PhoneGrantPerTool`: for every `ToolGrants` entry, refused without its grant with "This phone is not allowed to do that", admitted with it; `start_project_session` with `watchman` needs `permissions` too.
- [ ] **Step 2:** `go test ./internal/orchestrator ./internal/sessionmsg ./internal/watchman` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** PASS, plus `go test ./internal/watchmanact -run TestWATCHMAN02` (`TestWATCHMAN02_TwinNeverOverwritesOwnerAnswer` unedited), `go test ./internal/tools ./cmd` (trust literals of spec §9 gain `orchestrator`; `testdata/no_retry_tools.json` gains the names; its Swift reader: `make test-swift FILTER=AgentToolsContractTests`); lint.
- [ ] **Step 5:** Commit `feat(watchman): the chat starts, stops, messages sessions and answers asks (#2731)`.

### Task 6: Hand-over, take-back and goals

**Depends on:** 5; the `review_*` part also on #2732's Task 12. **Spec:** §6.2 (rows 118, 122, 123), §7 (hand-over rows), §8 WATCHMAN-04.

**Files:** Create `internal/orchestrator/tools_handover.go` and tests. Modify `cmd/actions_registry.go`, `cmd/mcp_test.go` (`TestMCP_NoWatchmanSettingsWrite` allows this file and `tools_setup.go`).

**Interfaces:**
- Consumes: `watchmangoal.{HandOver, TakeBack, UndoTakeBack, Set, GoalBoard}`, `db.WatchmanEffectiveSettings`, `watchman.Estimate`, `db.InsertOrchestratorUndo`.
- Produces: tools `hand_over {session_id, goal?, criteria?, reason}`, `take_back {session_id, reason}`, `set_goal {target_id, goal, criteria, reason}`; `handOverReady(q, wb) error` — the D22 check, also used by `start_project_session`; typed refusals `merge_unset` and `reviews_unset`, whose result carries `open: "setup_card" | "project_setup"`.

Rules: check, read target and revision in one read, `HandOver` once. `AutoMerge` is the saved value; `Reviews` is not sent; `Origin` is `orchestrator`. After a commit: the undo row, then `WakeLearner` if `TurnedOn.Watchman`. The first hand-over's line gives the estimate from `watchman.Estimate`; if that read fails, the line omits the number. A lost undo row is not an error of the hand-over. The result of `take_back` holds `undo_until` = `TakeBackResult.TakenAt` + `db.WatchmanTakebackKeep`; its test pins the value.

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorHandOver_AsksWhoMergesFirst`: no row → ⊘ "Choose who merges first", `open = setup_card`, nothing armed. The same answer when `HandOver` returns `watchmangoal.ErrAutoMergeUnset` (#2732's check in its own transaction; the row was deleted between our read and its write), matched with `errors.Is`.
  - `TestOrchestratorHandOver_AsksWhoApprovesFirst`: ⊘ "Choose who approves the design, the spec and the plan first"; `setup_card` while who merges is unset too, else `project_setup`; the same for start; a key deleted after the check → `ErrReviewsUnset`, the same text, nothing armed.
  - `TestOrchestratorHandOver_PassesSavedMerge`: the row deleted after the check → armed with the saved value, never `all`.
  - `TestOrchestratorHandOver_FirstTurnsLearningOn`: both on, the line says so with the estimate, the learner is woken once; the second hand-over says nothing and wakes nothing.
  - `TestOrchestratorHandOver_StaleTargetWritesNothing`: the target changes between read and write → ⊘ "#59 changed meanwhile — say it again", one `HandOver` call.
  - `TestOrchestratorHandOver_SyncWarningShown`.
  - `TestOrchestratorHandOver_TurnOnErrorArmsNothing`: the turn-on write fails inside the transaction → learning, analytics and arming are all as before; a start with `watchman` started no session when the failure is in the plan step.
  - `TestOrchestratorHandOver_RepeatAfterTurnOnCrash`: a crash before the commit leaves all off; the repeat turns on and arms once.
  - `TestOrchestratorTurnOn_StdoutStaysClean`: a first hand-over through the real MCP server writes only JSON-RPC to stdout.
  - `TestOrchestratorStart_WatchmanRefusedStartsNothing`; `TestOrchestratorStart_HandOverFailureKeepsSession`: "#62 started, not handed over" with the reason.
  - `TestOrchestratorSetGoal_StaleRetriesOnce`: one stale → re-read and write; two → refused; a duplicate criterion → its text.
  - `TestWATCHMAN04_OrchestratorArmsOnlyInOwnerTurn`: refused with no conversation, another context type, the `project`, `main` and `target` surfaces, and a last message that is not the owner's. `TestWATCHMAN04_OrchestratorTurnsOnOnlyByHandOver`: every other tool leaves both switches alone; another workbench's are untouched.
- [ ] **Step 2:** `go test ./internal/orchestrator` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** PASS, plus `go test ./internal/watchmangoal ./internal/watchmanact ./cmd` with `TestWATCHMAN04_NothingActsOnUnarmedSession` and `TestWatchmanArm_RefusedUnderAgent` unedited; lint.
- [ ] **Step 5:** Commit `feat(watchman): the chat hands sessions over and takes them back (#2731)`.

### Task 7: Setup tools, undo, Confirm card, interrupted actions

**Depends on:** 3 (`internal/daemon/orchestrator.go`), 6 (and so 5: `ToolDeps`, `WriteTools`, the apply lock, the hand-over tools it undoes). **Spec:** §6.2 (rows 124–131), §6.3, §7 (Tool call, Undo), §8.

**Files:** Create `internal/orchestrator/{tools_setup,undo,settle}.go` and tests. Modify `internal/tools/registry.go` (`AskFirst`), `cmd/ai_query_compose.go` and `internal/daemon/orchestrator.go` (settling).

**Interfaces — Produces:**
- `Tool.AskFirst func(ctx, d *db.DB, args json.RawMessage, b Binding) (bool, error)` — asked in `resolveTrust` after `Normalize`; true or an error makes the row `pending` whatever the trust
- `set_watchman_setting {key, value, reason}`: `Normalize` adds `from` (the stored value, `""` = no row; a `from` sent by the model is overwritten). `AskFirst` = `watchman.IsLoosening(key, from, value)`, or `from == ""` and `value` is the key's default. `Execute` reads again in its transaction and writes only while the stored value equals `from`
- `add_hard_limit {kind, pattern, reason}`, `set_project_goal {text, reason}`, `set_instructions {field: session|procedure, text, reason}`, `set_board_columns {columns, reason}`, `move_target {target_id, status?, column_id?, reason}`, `undo {action_id, reason}`
- `orchestrator.Undo(ctx, deps ToolDeps, wb, actionID int64) (UndoResult, error)` — shared by the tool and the tower command; `UndoResult{Applied bool; Text string}`. The caller holds the apply lock (the tool through its wrapper, the command by itself). Transactional kinds: compare, write and claim in one transaction. `hand_over`, `take_back`, `set_goal`, `add_hard_limit`: compare, run the guarded function, then set `undone_at`. When the current state already equals `before` and `undone_at` is NULL, the database cannot tell a crash after our undo from the owner's own revert. Both get one answer: only `undone_at` is set, `Applied` is false, and the text is "already removed" for a limit and "already back as it was" for the other three
- `take_back` after its time (`ErrTooLateToUndo`): nothing is written, `Applied` is false, the text is "Too late to undo. Hand the session over again."
- Guards of those functions, so that an owner's change in between wins: `watchmangoal.TakeBackIf(ctx, deps, sessionID int64, armedAt time.Time, origin string) (TakeBackResult, error)` (new, shares `TakeBack`'s transaction; another `armed_at` is `ErrStale`), `UndoTakeBack` with its `takenAt`, `Set` with the revision, `RemoveOwnerLimit` by id
- `orchestrator.SettingDiff(kind, beforeJSON, afterJSON string) string` — the one-line diff of a setup edit ("Who merges: Watchman, into the umbrella → you"; long text: the first changed line, clipped to 120 characters). It is stored in the action's result as `diff`, so the Mac and the phone show the same text
- `orchestrator.SettleInterrupted(ctx, d, dbDir string) (int, error)` — `executing` rows of an `orchestrator` conversation become `failed`, "interrupted — result unknown", only when its turn lock is free and the apply lock was taken without waiting; the apply lock is held while the rows are settled. Called by the daemon sweep, and by a new turn, which holds the turn lock itself
- `orchestrator.AfterInterrupted(ctx, d, a db.AgentAction) (Entry detail, error)` — sessions on that target started after the call, or the setup's current value and where to revert by hand; used by `Feed`

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorTools_SetupEditHasUndo`: each of the five transactional tools leaves before/after JSON and a non-empty one-line `diff` in its result (texts pinned per tool, multi-line input included); a forced failure of the undo insert rolls the change back.
  - `TestOrchestratorTools_LooseningMergeNeedsConfirm`, `TestOrchestratorTools_FirstAllNeedsConfirm`, `TestOrchestratorTools_ReviewKeys`: pending and nothing written toward less control or for the default without a row; applied at once toward more. `ReviewKeys` waits for #2732's Task 12.
  - `TestOrchestratorTools_SettingChangedSinceProposed`: (a) a tightening to `umbrella` from `all`, the owner sets `off` before Execute → refused, `off` stays; (b) a Confirm card approved after the owner changed the value → refused, the owner's value stays.
  - `TestOrchestratorTools_AddHardLimitUndoOwnOnly`, `TestOrchestratorTools_ExistingLimitHasNoUndo` ("Already a limit · nothing changed"), `TestOrchestratorTools_LimitSidecarWarningShown`, `TestOrchestratorTools_NoLimitRemoval`, `TestOrchestratorTools_NoProductSettings`: the added line reads "Limit added, all projects"; an undo after the owner removed it reads "already removed", and so does a repeat after a crash of our own undo.
  - `TestOrchestratorUndo_ChangedSinceRefused`: one row per kind, "changed after — not undone" (a setting: "Changed since · undo not applied"), nothing written. `TestOrchestratorUndo_TwoAtOnce`: one write. `TestOrchestratorUndo_CrashMidwayCanBeRepeated`: for each of the four tools, (a) a crash before the function → `undone_at` is NULL, the repeat undoes; (b) a crash after it → the repeat sets only `undone_at` and gives the "already …" text; the owner's own revert gives the same. `TestOrchestratorUndo_TakeBackTooLate`: one row at the limit (restored) and one past it, also when the wait for the apply lock used the time up → the too-late text, the session stays taken back. `TestOrchestratorUndo_OwnerHandedOverAgain`: the owner arms the session again between the compare and the function → refused, the owner's arming stays. `TestOrchestratorUndo_OtherConversation`: not found. `TestOrchestratorUndo_LooseningFromChatNeedsConfirm`.
  - `TestOrchestratorUndo_CrashBeforeUndoRowKeepsChange`: one row per non-transactional tool; the line names the place to revert.
  - `TestOrchestratorActions_SettledOnlyWhenTurnGone`: turn lock held → untouched; both free → settled once; a main chat's row is untouched. `TestOrchestratorActions_RunningConfirmIsNotSettled`: a Confirm applied with no turn running is blocked inside its body while the sweep runs → the row stays `executing` and ends `applied`. `TestOrchestratorActions_InterruptedStartShowsSessions`.
  - Closing guards: `TestOrchestratorTools_EveryWriteToolHasAGrant`; `TestAgent04_OrchestratorToolSetIsClosed` (the mounted set equals spec §6.2 exactly; an extra tool with no surfaces, and one with `AllChatSurfaces()`, is not listed and not callable through `Propose` or `CallRead`); `TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP`; the seeded names equal the registered write tools.
- [ ] **Step 2:** `go test ./internal/orchestrator ./internal/tools` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** PASS, plus `go test ./internal/daemon ./internal/watchmangoal ./cmd` with every existing `TestAgent07_*` unedited and the agent-marker half of `TestAgent07_OrchestratorTrustIsSeedOnly`; lint.
- [ ] **Step 5:** Commit `feat(watchman): setup edits from the chat with undo and Confirm (#2731)`.

### Task 8: Tower commands

**Depends on:** 3, 6, 7. **Spec:** §6.6 (commands, Confirm on the Mac, Local socket), §8 AGENT-07.

**Files:** Create `internal/orchestrator/commands.go`, `internal/tower/api/orchestrator.go`, goldens, tests. Modify `internal/tower/commands/commands.go` (`Deps.Orchestrator`), `cmd/sync.go` (`newDaemonTower`); regenerate with `make gen-interface`.

**Interfaces — Produces:** `orchestrator.RegisterCommands(r *tower.Registry, d CommandDeps)`; a missing dependency answers unsupported.

| Command | Request → response | Allowed callers |
|---|---|---|
| `orchestrator.feed` | `{workbench_id, since?}` → `{entries}` | read |
| `orchestrator.setup` | `{workbench_id}` → the setup record | read |
| `orchestrator.now_refresh` | `{workbench_id}` → `{started}` | signed Desktop; hub with `chat` |
| `orchestrator.undo` | `{workbench_id, action_id}` → `{applied, text}` | signed Desktop; hub with `permissions` |
| `orchestrator.clear` | `{workbench_id}` → `{}` | signed Desktop; hub with `chat` |
| `orchestrator.confirm` | `{action_id, decision: approve\|reject, args_sha256}` → `{}` | hub with `permissions` only |

`undo` takes the apply lock and writes its own action row. `clear` takes the conversation's turn lock without waiting (busy → `turn_running`) and deletes messages only. `confirm` accepts a pending action of an `orchestrator` conversation, through `Registry.ApproveSeen` or `Reject`; `args_sha256` is required for both.

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorClear`, `TestOrchestratorClear_KeepsActions` (action, undo and turn rows stay; the feed marks the actions cleared), `TestOrchestratorClear_RefusedWhileTurnRuns`.
  - `TestOrchestratorConfirm_PhoneApproveOnce`: two approvals → one write; a reject after an approve changes nothing.
  - `TestAgent07_OrchestratorConfirmIsPhoneOwnerOnly`: refused over the socket (the signed Desktop too), without the grant, with a missing or different hash, for a main chat's action; nothing runs.
  - `TestAgent07_OrchestratorUndoClearNeedDesktop`; `TestOrchestratorCommands_HubNeedsGrant` (one row per write command, called directly with empty `Origin.Grants`).
- [ ] **Step 2:** `go test ./internal/orchestrator` → FAIL. **Step 3:** Implement; `make gen-interface`; goldens for the six commands.
- [ ] **Step 4:** `go test ./internal/orchestrator ./internal/tower/... ./cmd`, `make gen-interface-check`, `make interface-test FILTER=GoldenRoundTripTests` → PASS; lint.
- [ ] **Step 5:** Commit `feat(watchman): tower commands of the orchestrator (#2731)`.

### Task 9: Hub slices, policy and chat grant

**Depends on:** 8. **Spec:** §6.6 (slices, Organization policy, Chat grant), §7 (phone rows), D25.

**Files:** Create `internal/hub/slices/sources/orchestrator.go` and tests. Modify `internal/hub/slices/kinds.go`, `internal/hub/secure/record.go`, `sources/registry.go` (`Config.Orchestrator`, `WorkbenchOnlyKinds`, `ChangeTables`), `internal/hub/chat_wiring.go` (`chatKinds`), hub wiring.

**Interfaces — Produces:**
- Kinds `orchestrator_feed`, `orchestrator_setup` (both in `WorkbenchOnlyKinds`) and `orchestrator_chat` (full set only); record ids `<kind>-<workbench id>`
- `type OrchestratorOptions struct { Grant ChatGrant; Paused func() bool; LockPath func(conv int64) string; Now func() time.Time; Logf func(string, ...any) }`
- Feed record: entries of kinds `watchman`, `merge`. Chat record: `now {body, built_at, error, paused}`, `conversation_id`, `turn_running`, entries of kinds `message`, `action`, `coach`; a pending action carries its `args_sha256`. Both cover the last 14 days, capped at `MaxChatFeedBytes` with the oldest entries dropped first. A pending Confirm card is kept past that cut

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorFeedSlice_HasOnlyLogAndMerge`: seeded with every entry kind plus an unknown one; `TestOrchestratorFeedSlice_MacAway`: the last published record stays as it was while the hub is down, and the next start publishes the new state once.
  - `TestOrchestratorSetupSlice_MatchesCommand` (equal JSON), `TestOrchestratorSetupSlice_LearningLineErrorKeepsTheRest`, `TestProjectSetupSlice_Reviews` (after #2732's Task 12).
  - `TestOrchestratorSlices_OversizeDropsOldest`: 5 000 long messages → under the cap, the newest entry and an old pending Confirm card are present, the slice is published.
  - `TestOrchestratorChatSlice_OnlyWithChatGrant` (no phone, granted, revoked); `TestOrchestratorChatGrant_RevokeDeletesRecords` (through `OpAllow`, reads the transport; one row with a hub restart before the delete).
  - `TestOrchestratorPolicy_SwitchDeletesChatRecords` (publish under `allowed`, switch to `workbench_only`, read the transport: chat gone, log and setup there; `off`: nothing), `TestOrchestratorPolicy_FailedChatDeleteIsRetried` (also after a restart).
  - `TestOrchestratorSlices_ChangeTables`: a write to each table the reads use marks its kinds dirty.
- [ ] **Step 2:** `go test ./internal/hub/...` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** Extend `TestWorkbenchOnlyKindsIsTheRestrictedSet` and `TestPolicyOffToWorkbenchOnlyStartsRestricted` with the new kinds; `TestWorkbenchOnlyIsTheSourcesList` stays as is. `go test ./internal/hub/...` → PASS; lint.
- [ ] **Step 5:** Commit `feat(hub): orchestrator slices for the phone (#2731)`.

### Task 10: Phone turns and taps in the hub

**Depends on:** 9. **Spec:** §6.6 (Phone writes, Age, Nudges, No project data, Grants, Origin), §7.

**Files:** Modify `internal/hub/tune_runner.go`, `internal/hub/actions/handlers/{tune,watchman_act,nudge}.go`, `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionEffectKinds.swift`, `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`, tests.

**Interfaces — Produces:**
- `tune_turn` params: `{conversation_id | context_type + context_id, text, client_key}`; the context form is accepted for `orchestrator` only
- `handlers.TuneTurn` gains `Grants string` and `SentAt time.Time`; for `orchestrator` `TuneArgv` always adds `--turn-origin phone`, `--turn-grants`, `--turn-sent-at`. Grants are read from the device record right before the spawn; a read error sends no `--turn-grants`
- `composedChats["orchestrator"] = {purpose: "orchestrator.chat", surface: tools.SurfaceOrchestrator}`; `tuneTurnOwner` also reads `OrchestratorTurn` for this type
- `watchmanCommands` rows: `orchestrator.undo`, `orchestrator.confirm` (`permissions`); `orchestrator.clear`, `orchestrator.now_refresh` (`chat`); all refused under `workbench_only` with the policy text and answered without `Result`
- `watchman_act` and `tune_turn` nudge the three kinds

- [ ] **Step 1: Failing tests**
  - `TestOrchestratorRunner_HubTurnIsNeverMac`: argv over every grant combination, a device read error and a missing device. `TestOrchestratorTurn_StaleQueuedTurnIsReadOnly`: sent 11 minutes ago → writes refused, the prompt carries "this was sent at 09:12 — say it again to act"; 9 minutes → allowed; a send time in the future counts as now.
  - `TestOrchestratorTurn_ResendAnswersFirstTurn`, `TestOrchestratorTurn_ResendAfterHubRestart`, `TestOrchestratorTurn_ResendAfterClear` (hub half): `already: true`, one child.
  - `TestOrchestratorTurn_FirstUseCreatesOneChat`: two first turns at once → one conversation; a context type other than `orchestrator`, or an unknown workbench → refused. `TestOrchestratorChat_ReachableByTurn`, beside the unedited `TestChatHandlers_DiscussChatIsNotFound`.
  - `TestOrchestratorChatGrant_QueuedTurnRefused`, `TestOrchestratorPolicy_QueuedTurnRefused`: a turn, Clear and Refresh are refused by the state at the call; no child.
  - `TestWatchmanAct_OrchestratorRefusedUnderWorkbenchOnly` (#2730's rows still work), `TestWatchmanAct_StaleOrchestratorTapExpires`, `TestWatchmanAct_OrchestratorCommandGrants`, `TestWatchmanAct_OrchestratorReplyHasNoResult` (one row per command; also the stored outcome).
- [ ] **Step 2:** `go test ./internal/hub/...` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** PASS with `TestWatchmanAct_ClosedTable` extended by the four rows and `TestTune*` unedited; `make kit-test FILTER='RelayPayloadTests|HubContract'`; lint.
- [ ] **Step 5:** Commit `feat(hub): phone turns and taps for the orchestrator (#2731)`.

### Task 11: Mac — tab, file tab, Project setup

**Depends on:** none. **Spec:** §§1–4 (Mac), D10–D14. Read `docs/review/review-rules.md` "Swift / Desktop conventions" and `docs/design/desktop-style-guide.md`.

**Files:**
- Create: `Views/Workbench/Console/ProjectConsoleView.swift` (the setup card, then an empty feed area until Task 12), `Views/Workbench/ProjectSetupScreen.swift`; tests `ProjectSetupScreenTests`, `WorkbenchBoardViewTests`; a design shot
- Modify: `WorkspaceLayout.swift`, `WorkbenchHeaderControls.swift`, `WorkbenchesViewModel.swift` (`showPane`), `WorkbenchesViewModel+PageScreen.swift`, `WorkbenchCoveredWorkspace.swift`, `WorkbenchPageView.swift`, `WorkbenchBoardView.swift`, the test callers of the renamed function. Remove `AgentSettingsScreen.swift` once its sections are in the new screen

**Interfaces — Produces:** `WorkspacePane.console`, `WorkspaceView.console`; `WorkbenchPageScreen.projectSetup`; `openProjectSetup(projectID:section:)` with `enum ProjectSetupSection { workflow, board, watchman }` (replaces `openAgentSettingsScreen`).

Rules: the Watchman button takes the Files button's place. The Files tab shows only while a file is open and closes with the last one. A stored layout naming `.files` with no open file opens Session. The right-hand panel stays. The tab's strip (`KitPaneStrip`) shows the count of sessions handed to the Watchman, the effective merge setting, the ⋯ menu and ⚙ **Project setup**. Gear and menu item "Project Setup…" open the screen; ✕ returns to the feed. Three sections (spec §4.3): **Workflow** = all of today's `AgentSettingsScreen` (methodology, instructions and target procedure with the preview, automations, the `workflow.md` row); **Board** = the column editor; **Watchman** = #2730's `WatchmanProjectSettingsSection`.

- [ ] **Step 1: Failing tests**
  - `WorkspaceLayoutTests.testWatchmanPane` (show, hide, expand, coding round trip; no session id); `testFilesTabOnlyWithOpenFile` (no file, opened, last closed while shown, stored `.files` layout).
  - `WorkbenchHeaderControlsTests`: button order and labels; #2732's session Watchman view is still reachable.
  - `ProjectSetupScreenTests`: the three sections in order, Workflow with every part of Agent Settings; `section:` scrolls to its own; unsaved text asks before leaving, as Agent Settings does.
  - `ProjectConsoleStripTests`: none, one and three handed sessions; each `auto_merge` value; a change of either updates the strip.
  - `WorkbenchBoardViewTests.testColumnsLinkOpensSetup` ("Columns…" → `.board`).
  - `WorkbenchesViewModelRouteTests.testWatchmanRouteShowsConsole`: a `.watchman` route shows the console, not the board.
- [ ] **Step 2:** `make test-swift FILTER='WorkspaceLayout|ProjectSetupScreen|WorkbenchHeaderControls|WorkbenchBoardViewTests|WorkbenchesViewModelRouteTests|ProjectConsoleStrip'` → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** PASS, plus `FILTER='WorkbenchesViewModelPanelCursorTests|CleanupScreenViewTests|OwnerPresenceCenterTests|InstructionsSettingsSectionTests'`; `make lint-swift`; `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and compare with the mockup.
- [ ] **Step 5:** Commit `feat(desktop): the Watchman tab and Project setup (#2731)`.

### Task 12: Mac — feed, Now, chat, journal move

**Depends on:** 8, 11. **Spec:** §4 (Mac), §6.5, D16, D17, D20–D23.

**Files:**
- Create: `WatchtowerCore/Database/Queries/OrchestratorFeedQueries.swift`, `ViewModels/OrchestratorFeedViewModel.swift`, `Services/ChatSurfaces/OrchestratorChatSurface.swift`, views under `Views/Workbench/Console/`, tests and shots; `ActionStripTests`, `WatchmanHomeRowTests`
- Modify: `EmbeddedChatEngine.swift` (extra arguments of a surface: `--turn-origin mac`), `EmbeddedChatWiring.swift`, `ActionStripView.swift` (journal section removed, waiting cards stay), `WatchmanHomeRow.swift`, `HomeView.swift`, `App/AppState*.swift`. `WatchmanJournalViewModel` stays the owner of OK / Correct…, filtered by workbench

**Interfaces — Produces:**
- `OrchestratorFeedQueries.feed(_ db: Database, workbenchID: Int64, since: Date) throws -> [OrchestratorFeedEntry]`, the same grouping and order as Go's `Feed`. Both read one shared fixture: `internal/orchestrator/testdata/feed_cases.json` (SQL rows → expected entry ids)
- `@MainActor @Observable final class OrchestratorFeedViewModel` with injected `undo`, `clear`, `refresh`, `merged`, `actions: AgentActionFeed`, `setup`, `coach` (`accept(id)`, `decline(id)`: today's owner gestures through the CLI) and `openSession(id)`; `days: [OrchestratorFeedDay]` with `isExpanded`, where only today starts open

- [ ] **Step 1: Failing tests**
  - `OrchestratorFeedQueriesTests`: the shared fixture; `testOwnerMergeCard` (both forms; Checking…; not landed + Settle anyway only for `pr == 0`; `pr == -1` without it); `testOwnerMergeCardHiddenAfterTakeBack`.
  - `OrchestratorFeedViewModelTests`: `testOKWritesFeedback`, `testConfirmUsesActionFeed` (the shown `args_sha256`; never `orchestrator.confirm`), `testIMergedItCallsWatchmanMerged`, `testMergedRefusedChangedDropsCard`, `testUndoLinkAppliesAtOnce` (both directions, no card; "Undoing…" while another action of the chat runs), `testTakeBackUndoLinkExpires` (fake clock: the link goes at `undo_until` with no new record), `testSetupCardUntilMergeSet`, `testComposerDisabledWhileTurnRuns` (also for the phone's turn), `testClearedActionsFolded` ("Earlier actions (chat cleared)"), `testNowPausedAndError`, `testInterruptedHasNoTryAgain`, `testCoachAcceptAndDecline` (each calls its gesture once; the card goes; a failure keeps it with the reason), `testOpenSessionLink` ("Open #62" shows the Session view on that session; a deleted session says so), `testSetupEditShowsDiff` (the stored `diff` under the line, an undone one too), `testDaysFoldedExceptToday` ("Yesterday · 14 events, 3 messages"; midnight with a fake clock; an open Confirm card of a past day stays visible), `testRefusalOpensCardOrSetup`.
  - `EmbeddedChatEngineTests`: an orchestrator turn's argv has `--compose orchestrator`, the surface, the context and `--turn-origin mac`; other surfaces' argv is unchanged.
  - `ActionStripTests.testNoJournalSection`; `WatchmanHomeRowTests.testJournalOpensConsole`.
- [ ] **Step 2:** `make test-swift FILTER='Orchestrator|EmbeddedChatEngineTests|ActionStripTests|WatchmanHomeRowTests'` → FAIL. **Step 3:** Implement with design-kit components; composer text "Ask about the project, nudge a session, change the setup…". Add the Go half of the fixture test, `TestOrchestratorFeed_SharedCases`.
- [ ] **Step 4:** PASS, plus `FILTER='WatchmanJournalViewModelTests|WatchmanCorrectTests|WatchmanFeedbackQueriesTests|ActionStrip|HomeViewTests|InboxTuningPanel|EmbeddedChatWiringTests|LiveSlack01GuardTests'` (`WatchmanFeedbackQueriesTests` unedited) and `go test ./internal/orchestrator`; `make lint-swift`; shots of the empty, busy, paused and Confirm states against the mockup.
- [ ] **Step 5:** Commit `feat(desktop): the Watchman feed and project chat (#2731)`.

### Task 13: iPhone — Watchman segment and Project setup

**Depends on:** 10. **Spec:** §5 (iPhone), §6.6, D14, D18, D21, D25.

**Files:**
- Create: Kit `Models/{OrchestratorFeed,OrchestratorSetupReader}.swift`; phone `Features/Workbench/Watchman/{WatchmanSegmentView,WatchmanChatClient,ProjectSetupPage}.swift`; tests
- Modify: Kit kinds and action params, `WorkbenchView.swift` (segment "Watchman"; ⚙ in place of "+"), `WatchmanSettingsCenter` wiring; `make mobile-gen` if files are not picked up

**Interfaces — Produces:** `OrchestratorFeed.merge(log: Data?, chat: Data?) -> [OrchestratorEntry]` (by `at`, then `id`; unknown kinds skipped); `OrchestratorSetupReader: WatchmanSetupReading`, set as `HubSession.watchmanSettings.reading`; `WatchmanChatClient.send(text:workbenchID:)` — keeps its `client_key` until an answer arrives.

Feed on the phone: the same day folding, session links (**Open #62** opens the phone's session screen) and one-line diffs as on the Mac. Buttons: **undo**, **Confirm** / **Cancel**, **Refresh**, **Clear chat**, the merge card's **Open PR**, **Copy**, **I merged it**, **Settle anyway**, **Check again**. Entries whose gestures exist only on the Mac (OK / Correct…, the coach's Accept / Decline) show "Decide on the Mac" in place of buttons (D21).

- [ ] **Step 1: Failing tests**
  - Kit `WatchmanSetupReadingTests` (the current record at once, then each new one; no record = nil; a released token stops), `OrchestratorFeedMergeTests` (both, either one missing, equal times, unknown kind, garbled record = the other one still shows).
  - `WorkbenchWatchmanSegmentTests`: `testMacOnlyEntriesHaveNoButtons` ("Decide on the Mac"), `testPolicyHidesComposer` ("Your organization turned the chat on iPhone off"), `testChatGrantOffHidesChat` (the record is present because of another phone; "Chat is off for this iPhone. Turn it on in Watchtower on your Mac."), `testSetupCardUntilMergeSet`, `testRefusalLeadsToCardOrSetup`, `testUndoSendsAction` (pending, then the new record; a refusal shows its text), `testTakeBackUndoLinkExpires`, `testMergeCardButtons` (both forms, Checking…, Settle anyway only for `pr == 0`; sends `watchman.merged`), `testRefreshAndClear` (the two commands; Clear asks first; a refusal while a turn runs keeps the chat), `testCancelRejects`, `testOpenSessionLink`, `testSetupEditShowsDiff`, `testDaysFoldedExceptToday`, `testLastSeenBanner` (Mac away: the banner over the last record), `testConfirmSendsShownHash`, `testExpiredTapKeepsCard` ("Too old — nothing changed. Tap again."), `testMacAwayQueuesMessage` ("Waiting for your Mac — sent when it wakes"), `testResendKeepsClientKey` (also after an app restart).
  - `ProjectSetupPageTests.testHoldsWatchmanSettings`: the settings view and the goal are editable; instructions, procedure and columns are read-only with "Change it on the Mac or ask the Watchman in the chat", under policy "Change it on the Mac".
- [ ] **Step 2:** `make kit-test FILTER='WatchmanSetupReadingTests|OrchestratorFeedMergeTests'` and `make mobile-test MOBILE_FILTER=WorkbenchWatchmanSegmentTests` (iOS 26.4 simulator through `MOBILE_DEST`) → FAIL. **Step 3:** Implement.
- [ ] **Step 4:** PASS, plus Kit `FILTER='WatchmanSettings|RelayPayloadTests'` and phone `WatchmanSettingsCenterTests`, `WorkbenchWiringTests`, `WorkbenchSessionsOrderTests`, `TuneWireTests`; `make lint-swift`; `WatchmanShots` against the mockup.
- [ ] **Step 5:** Commit `feat(mobile): the Watchman segment and Project setup (#2731)`.

### Task 14: Docs, contracts and the gate

**Depends on:** 1–13. **Spec:** §8 (amendments).

**Files:** Create `docs/features/watchman-orchestrator.md`. Modify `docs/features/{README,watchman,agent-actions,tower-interface}.md`, `CLAUDE.md` (one line), `docs/inventory/{watchman,agent-actions,features}.md` with changelog lines, `docs/guide/features/{watchman,home,inbox,iphone-workbench}.md`, the guide's `workbench/` pages that name Agent Settings or the Files tab, in-app help texts with those names.

- [ ] **Step 1:** Write the feature note: architecture, writers and races, failures, v1 limits. Amend the contracts as spec §8 words them, with their guard tests named, except where "Where the code moved past the spec" differs: WATCHMAN-04 says that the first hand-over turns learning and analytics on inside `HandOver`'s arming transaction (no `TurnOn` step, nothing left on after a refusal). Correct the same places in the spec (§6.1 `project_id`, §6.2 D23, §6.3, §7), so that spec, contract and code agree. Guide labels match the app: "Watchman", "Project Setup…", "Who merges", "Limits", "Learning", "Learned rules". If a guide page passes 8 KB, move a section to a new page.
- [ ] **Step 2:** `go test ./docs/guide` → PASS. `grep -rn 'Agent Settings' docs/guide WatchtowerDesktop/Sources` → no hit that means the old screen.
- [ ] **Step 3:** Every test name of the spec exists: extract the names from the spec and grep the trees; the only misses allowed are names this plan replaces.
- [ ] **Step 4:** Whole-branch review (Claude reviewer and `codex-review` on the same range); fix or answer every finding.
- [ ] **Step 5: The gate, once, on the target's branch with the umbrella merged in:** `make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `scripts/leak-check.sh origin/main..HEAD`, and every other job of `.github/workflows/*.yml` by its own command. A job that cannot run locally is named in the report. A failure is fixed at its cause before the command is run again.
- [ ] **Step 6:** Commit `docs(watchman): the orchestrator (#2731)`, merge into `feature/watchman-v2` locally, tell #2730's session that the tab is in.
