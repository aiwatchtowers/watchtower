# Watchman goal chat: session control — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In the goal chat (surface `watchman`, context `watchman_goal`/T), Watchman sees T's session tree and messages, stops, restarts, starts, closes and answers asks for sessions in that tree, right away, in an owner's turn only.

**Architecture:** A recursive CTE (`db.GoalSessionTree`) defines the tree. The orchestrator's five session tools get `Surfaces: [orchestrator, watchman]` and a tree scope step when `Binding.GoalTargetID != 0`. A new `close_session` (watchman only) runs the phone close's steps in the chat child and tells the Desktop over a new `hub.sock` op. Gate, settle, NoRetry, trust seed and the retry note are extended to the watchman surface.

**Tech Stack:** Go 1.26 (`internal/db`, `internal/tools`, `internal/orchestrator`, `internal/watchmangoal`, `internal/watchmanact`, `internal/hub`, `internal/inboxfeed`, `internal/chatstore`, `internal/mcp`, `cmd`), goose SQL migration, Swift (WatchtowerChat ChatWire, WatchtowerInterface, WatchtowerDesktop).

**Spec:** [docs/superpowers/specs/2026-12-13-watchman-chat-session-control.md](../specs/2026-12-13-watchman-chat-session-control.md) (approved, ask #2531). Design: [2026-12-13-watchman-chat-session-control-design.md](../specs/2026-12-13-watchman-chat-session-control-design.md) (ask #2525).

## Global Constraints

- Branch `wt/2986-watchman-list-stop-restart-start`, PR into `main`, no umbrella.
- Inner loop only: `go test ./internal/<pkg>` (and `go test ./cmd -run <Name>` for cmd), `make test-swift FILTER=…`, `make interface-test FILTER=…`, `make lint-diff`, and `make lint-swift` for any Swift change. Full gate once by the controller before the PR.
- Never weaken a guard test. The guard edits allowed are exactly the ones in spec §8.
- The reused tools carry exactly `Surfaces: [orchestrator, watchman]`; `close_session` exactly `[watchman]`; never `session` (WATCHMAN-04 guard).
- `orchestrator.WriteTools` and `orchestrator.ToolGrants` keep today's 15 entries; `close_session` lives only in `GoalTools`/`GoalToolGrants`.
- Nothing in `internal/watchman` changes (TestWATCHMAN06_NoActingImports).
- Refusal copy, verbatim: "session #N is not in this goal's sessions"; "ask #N is not from this goal's sessions"; "target #N is not under this goal"; "hand a session over from the project chat"; "#N did not stop; nothing was cleaned"; "#N is already being closed"; "#N has running sub-sessions #A, #B; stop or close them first"; "kept the row: sub-sessions #A still exist"; "this chat has no project".
- Result lines: "Closed #N: <summary>" / "Stopped #N, kept: <items>". Retry note for `watchman`: "Ask Watchman to propose it again." Restart brief on the goal chat: "from goal #T's Watchman chat".
- Tests never wait on wall-clock; process-spawning tests reap their process group; git-creating test packages call `gittest.DisableBackgroundGit()` in `TestMain`.
- Repo is public: no live ids, names, paths in tests or docs.

## Review Focus

1. **A session id that is in the workbench but not in the tree** (the owner's other project work): every session tool refuses it from the goal chat, and the same call from the console still passes. Pinned in Task 3 by the one-per-tool scope tests.
2. **A close racing the Desktop's own delete or the auto cleanup**: whoever deletes first wins, the other answers "Closed" or "already being closed", never a double delete or a stuck mark. Pinned in Task 6 (`TestClose_LostTheMark`, `TestClose_DeletedElsewhereIsClosed`).
3. **A phone turn without the Typing/StartSessions/Permissions grant**: it reads only, `close_session` included. Pinned in Task 2 (`TestWatchmanTurn_PhoneNeedsGrants` table, close row).
4. **A goal whose target moved to another workbench mid-chat**: the binding is refused, not bound to the new workbench. Pinned in Task 2 (`TestBinding_WatchmanGoalCarriesWorkbenchAndGoal` moved-target case).
5. **A title carrying prompt text** in the tree block and in a tool result: stays inside the fence. Pinned in Task 4 (`TestCompose_SessionTreeFenced`) and Task 3 (`TestResultsFenced_Watchman`).

## Dependencies

| Task | Depends on |
|---|---|
| 1 | none |
| 2 | none |
| 3 | 1, 2 |
| 4 | 1 |
| 5 | 3 |
| 6 | 3 |
| 7 | none |
| 8 | 6 |
| 10 | 3 |
| 9 | 1–8, 10 |

Lanes: {1, 2, 7} in parallel; then {3, 4}; then {5, 6}; then 8; Task 10 runs after 3, in parallel with 5/6/8; then 9. Tasks 5 and 6 both touch `internal/orchestrator/tools.go` (`ToolDeps`, `StartRequest`) and `cmd/orchestrator_tools.go`: Task 5 merges first, and Task 6's lane rebases on it before its review.

---

### Task 1: `GoalSessionTree` query

**Files:**
- Create: `internal/db/goal_session_tree.go`, `internal/db/goal_session_tree_test.go`

**Interfaces:**
- Produces:
  - `type GoalTreeSession struct { ID, WorkbenchID, ParentSessionID, TargetID int64; Title, State string; LastTurnAt sql.NullTime }` (`State` ∈ running|stopped|finished|starting|failed, read off `terminal_sessions`).
  - `func GoalSessionTreeTx(tx *sql.Tx, targetID int64) ([]GoalTreeSession, error)` — live first, then finished, newest first within each.
  - `func (d *DB) GoalSessionTree(ctx context.Context, targetID int64) ([]GoalTreeSession, error)` — read-only tx (`BeginTx(ctx, &sql.TxOptions{ReadOnly: true})`).
  - `func InGoalSessionTreeTx(tx *sql.Tx, targetID, sessionID int64) (bool, error)`.

- [ ] **Step 1: Write the failing tests** — `TestGoalSessionTree_RootWithTwoChildren` (one child carries an unrelated target → 3 rows), `_FinishedChildListed`, `_SiblingTargetNotListed`, `_DeleteMarkedNotListed`, `_ShellNotListed`, `_ThreeLevelChain`, `_ParentCycleEnds` (insert a 2-row cycle directly; query returns, no hang), `_InTreeMatchesList` (`InGoalSessionTreeTx` true for each listed id, false for the sibling's session). Seed with the existing test helpers for targets and terminal sessions in `internal/db`.
- [ ] **Step 2:** `go test ./internal/db -run TestGoalSessionTree` → FAIL (undefined).
- [ ] **Step 3: Implement.** One recursive CTE: `subtree(target)` from T over `targets.parent_id`; `seeds` = sessions with a target in `subtree` (rule 1 covers the session-armed ones, rule 2, since both need a target in the subtree; keep the arming join out); `tree` = seeds `UNION` children over `parent_session_id` (UNION, not UNION ALL, so a cycle ends). Filter `kind <> 'shell'` and no delete mark in the final select. `InGoalSessionTreeTx` is the same CTE with `WHERE id = ?` (share the SQL text as one const).
- [ ] **Step 4:** `go test ./internal/db -run TestGoalSessionTree` → PASS; `go test ./internal/db` → PASS.
- [ ] **Step 5: Commit** `feat(db): goal session tree query (#2986)`.

### Task 2: Binding, turn gate, turn row, settle

**Files:**
- Modify: `internal/tools/registry.go` (`Binding`: add `GoalTargetID int64`; `bindingOf`: `watchman_goal` case), `internal/tools/chat_workbench.go` (`chatContextWorkbench`: `watchman_goal` case), `internal/tools/workbench_scope.go` (`workbenchArgOf` passes `GoalTargetID`), `cmd/mcp.go` (`checkedChatBinding` sets the gate for watchman), `cmd/ai_query_compose.go:163-190` (`checkQueryCompose`), `internal/chatstore/embedded.go:61` (`BeginOrchestratorTurn`), `internal/orchestrator/settle.go:55,77`, `internal/orchestrator/access.go` (`Allows` falls back to `GoalToolGrants`; declare `var GoalToolGrants = map[string]Grant{"close_session": GrantTyping}` here so the gate compiles before Task 6), `internal/hub/tune_runner.go` (grants + `--turn-origin phone` for `watchman`), `cmd/ai_query*.go` (a `watchman` compose pins the MCP child's `--chat-workbench` to T's workbench read when the turn is composed), WatchtowerDesktop `WatchmanChatSurface` (append `--turn-origin mac`, as `OrchestratorChatSurface` does — here, not later, so the Mac chat never runs a turn with an unknown origin once the gate exists).
- Test: `internal/tools/…_test.go`, `cmd/mcp_watchman_turn_test.go` (new), the Desktop test of `WatchmanChatSurface`'s arguments, `cmd/ai_query_compose_test.go`, `internal/chatstore/embedded_test.go`, `internal/orchestrator/settle_test.go`, `internal/hub/tune_runner_test.go`.

**Interfaces:**
- Produces: `tools.Binding.GoalTargetID int64` (T on `watchman_goal`, 0 elsewhere); `orchestrator.GoalToolGrants`; `Access.Allows` covering goal tools; `func WatchmanTurnGate(a Access) func(tool string, args json.RawMessage) error` in `internal/orchestrator/access.go`: a tool in `ToolGrants` or `GoalToolGrants` goes through `a.Allows`; any other tool (the three `watchman_*` card tools) returns nil, as today, so a phone or unknown-origin turn keeps proposing cards.

- [ ] **Step 1: Failing tests.**
  - `TestBinding_WatchmanGoalCarriesWorkbenchAndGoal`: target T in workbench W → `WorkbenchID == W`, `GoalTargetID == T`; deleted T → error text "this chat has no project"; T moved to workbench W2 after the turn was composed with W (the `--chat-workbench` hint is W, the target now reads W2) → `chatContextWorkbench` returns 0, "this chat has no project", not rebound; the next turn composes with W2 and follows the target. `bindingOf` on a stored `watchman_goal` row rebuilds both fields.
  - `TestWatchmanTurn_MacWrites`, `_NoOriginReadsOnly`, `_PhoneNeedsGrants` (table: message/stop → Typing; restart/start → StartSessions+Typing; answer_ask → Permissions; close_session → Typing; each refused without its grant), `_StalePhoneReadsOnly` (turn older than 10 min).
  - `TestWatchmanTurn_CardToolsUngated`: `watchman_goal_set`, `watchman_instruction_set`, `watchman_agent_line` still file their cards on a phone turn with grants `none`, on a stale turn and with no origin (today's behaviour kept).
  - `TestCheckQueryCompose_WatchmanPinsChatWorkbench`: the MCP child of a `watchman` compose carries `--chat-workbench <T's workbench>`.
  - Desktop: `WatchmanChatSurface`'s argv carries `--turn-origin mac`.
  - `TestCheckQueryCompose_WatchmanTurnFlags`: `--turn-origin`/`--turn-grants` accepted with compose `watchman`.
  - `TestBeginOrchestratorTurn_WatchmanGoal`: a `watchman_goal` conversation gets its turn row.
  - `TestSettle_WatchmanGoalRowsFailed`: an `executing` row with context `watchman_goal`/T settles `failed` "interrupted", workbench read through T; `TestSettle_NextTurnSettlesWatchmanGoal` via `SettleConversation`.
  - In `internal/hub/tune_runner_test.go`, flip the tail of `TestOrchestratorRunner_HubTurnIsNeverMac`: the watchman argv carries `--turn-origin phone` and the grants, never `mac` (assertion flipped, not dropped).
- [ ] **Step 2:** run each package's tests → FAIL.
- [ ] **Step 3: Implement** per the Files list. `chatContextWorkbench` reads `targets.workbench_id` of the context id for `watchman_goal`, the same as the target case. On `watchman` the TurnGate is `orchestrator.WatchmanTurnGate(orchestrator.ParseAccess(origin, grants))`; the orchestrator keeps `ParseAccess(…).Allows`. For `watchman_goal`, `chatContextWorkbench` returns 0 when `hint != 0` and the target's workbench differs from it.
- [ ] **Step 4:** `go test ./internal/tools ./internal/orchestrator ./internal/chatstore ./internal/hub` and `go test ./cmd -run 'TestWatchmanTurn|TestCheckQueryCompose|TestOrchestratorTools|TestBuildToolRegistry'`, `make test-swift FILTER=WatchmanChatSurface`, `make lint-swift` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): goal chat binding, owner-turn gate and settle (#2986)`.

### Task 3: Mount, scope, result fence

**Files:**
- Modify: `internal/orchestrator/tools_sessions.go`, `tools_asks.go` (or wherever `answerAskTool` lives), `tools.go` (the five reused tools: `Surfaces: {orchestrator, watchman}`; `writeTool`'s scope step adds the tree check), `internal/tuning/tools_read.go` (`get_agent_session` tree scope when `GoalTargetID != 0`), `internal/tools/surfaces.go` (`narrowSurfaces["watchman"]`), `cmd/actions_registry.go:271-274` (mount), `internal/mcp/actions.go:153` (fence `watchman` too).
- Test: `cmd/watchman_chat_test.go` (rename the guard), `internal/orchestrator/goal_scope_test.go` (new), `internal/tools/surfaces_test.go`, `internal/mcp/actions_test.go`.

**Interfaces:**
- Consumes: `db.InGoalSessionTreeTx` (Task 1), `Binding.GoalTargetID` (Task 2).
- Produces: `func goalScope(tx *sql.Tx, b tools.Binding, sessionID int64) error` in `internal/orchestrator` (nil when `b.GoalTargetID == 0`), used by Tasks 5 and 6; `func GoalTools(deps ToolDeps) []*tools.Tool` (returns nil until Task 6 fills it) mounted from `cmd/actions_registry.go`.

- [ ] **Step 1: Failing tests.**
  - Rename `TestWatchmanChat_MountsOnlyItsThreeTools` → `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`: exact set of the nine names this task mounts (no skip; Task 6 adds `close_session` to the expected set and its "not on orchestrator, session, default" row, so the guard is never green without checking what is mounted); the three `watchman_*` are `AlwaysAsk`; every other write tool refuses outside an owner turn; `close_session` is not on `orchestrator`, `session`, `default`. Update its references in `docs/features/agent-actions.md` and `cmd/hub_tune_test.go`.
  - `TestNarrowSurfaces_Pinned`: the watchman row is the ten names (the narrow row allows `close_session` from here; nothing mounts it until Task 6).
  - Scope, one test per tool (`TestGoalScope_MessageSession`, `_StopSession`, `_RestartSession`, `_AnswerAsk`, `_StartProjectSession`, `_GetAgentSession`): outside the tree → the spec's refusal text; same call on the orchestrator binding → passes.
  - `TestGoalScope_RecheckedUnderLock`: the scope hook's second call (under the apply lock) sees the target moved out → refused.
  - `TestResultsFenced_Watchman`: a watchman-surface result is wrapped in the untrusted-data envelope.
  - `internal/mcp/actions_test.go:104`: the watchman count becomes the names the narrow row allows, asserted by name.
- [ ] **Step 2:** run → FAIL.
- [ ] **Step 3: Implement.** In `writeTool`'s scope step, after the workbench check: when `b.GoalTargetID != 0`, session tools call `goalScope`; `answer_ask` checks the ask's `SessionID` (0 → "ask #N is not from this goal's sessions"); `start_project_session` checks `target_id` is in T's subtree and refuses a non-empty `watchman` arg. The check runs at execute and under the apply lock, as the existing scope does.
- [ ] **Step 4:** `go test ./internal/orchestrator ./internal/tools ./internal/tuning ./internal/mcp` and `go test ./cmd -run 'TestAgent04|TestWATCHMAN04|TestMCP_NoWatchmanSettingsWrite|TestWatchmanChat_|TestOrchestratorTools'` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): goal chat mounts the session tools, scoped to its tree (#2986)`.

### Task 4: Compose — the tree in the prompt

**Files:**
- Modify: `internal/watchmangoal/compose.go` (`ComposeData.Sessions []db.GoalTreeSession`, render, `chatToolRules`), `internal/watchmangoal/actions.go:71` (`watchman_agent_line` description), the caller that builds `ComposeData` (fill `Sessions` from `db.GoalSessionTree`).
- Test: `internal/watchmangoal/compose_test.go`.

**Interfaces:**
- Consumes: `db.GoalSessionTree`, `db.GoalTreeSession` (Task 1).

- [ ] **Step 1: Failing tests** `TestCompose_SessionTreeFenced` (a title with the fence breaker stays inside), `TestCompose_SessionTreeBounded` (40 rows → 30 lines + `… 10 more`), `TestCompose_SessionTreeEmpty` (`no sessions under this goal`), and one line format check: `#433 [running] parent #424 · target #2990 · "T4 Ollama" · last turn 12 min ago` (fixed clock).
- [ ] **Step 2:** `go test ./internal/watchmangoal` → FAIL.
- [ ] **Step 3: Implement.** Titles go through the block's existing quoting. `chatToolRules` keeps its proposal line for the `watchman_*` tools and adds three lines: these tools act at once; only on sessions in the list; `close_session` removes a worktree only when nothing unmerged is lost, and keeps what it would lose.
- [ ] **Step 4:** `go test ./internal/watchmangoal` → PASS (existing fence tests included).
- [ ] **Step 5: Commit** `feat(watchman): goal chat prompt lists its session tree (#2986)`.

### Task 5: Start and restart keep the tree

**Files:**
- Modify: `internal/orchestrator/tools.go` (`StartRequest.ParentSessionID int64`), `internal/orchestrator/tools_sessions.go` (`start_project_session` arg `parent_session_id`, default oldest live root on the goal surface; `runRestart` passes the old parent and the brief by surface), `internal/watchmanact/twin.go:125` (`StartPlace.ParentSessionID int64`), `cmd/orchestrator_tools.go` (map both onto `handlers.StartRequest.ParentSessionID`).
- Test: `internal/orchestrator/tools_sessions_test.go`, `cmd/orchestrator_tools_test.go`.

**Interfaces:**
- Consumes: `goalScope` (Task 3), `db.GoalSessionTreeTx` (Task 1).

- [ ] **Step 1: Failing tests** `TestStartFromGoal_ParentIsTheRoot` (no arg → oldest live root; a tree with no live root → parent 0), `TestStartFromGoal_ParentOutsideTreeRefused`, `TestStartFromGoal_WatchmanArgRefused`, `TestStartFromConsole_NoParent`, `TestRestart_KeepsParent` (console and goal), `TestRestart_BriefNamesTheGoalChat` ("from goal #T's Watchman chat"; console keeps "from the project's Watchman chat"), `TestRestart_StartFailsAfterStop` (`StartIn` fails → `failed` "stopped, not started again", old session stopped and still in the tree), and one cmd test that `ParentSessionID` reaches `handlers.StartRequest`.
- [ ] **Step 2:** run → FAIL.
- [ ] **Step 3: Implement** per Files.
- [ ] **Step 4:** `go test ./internal/orchestrator ./internal/watchmanact` and `go test ./cmd -run 'TestOrchestratorTools|TestStart'` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): start and restart keep the session's parent (#2986)`.

### Task 6: `close_session`, the hub op, NoRetry sets

**Files:**
- Create: `internal/orchestrator/tools_close.go`, `internal/orchestrator/tools_close_test.go`, `cmd/orchestrator_close_test.go` (real temp repo).
- Modify: `internal/orchestrator/tools.go` (`ToolDeps.Close`, `ToolDeps.NotifyClosed`; `GoalTools` returns `closeSessionTool(deps)`), `internal/orchestrator/access.go` (`GoalToolGrants` already declared in Task 2 — check), `cmd/orchestrator_tools.go` (fill `Close` with the steps over `daemonSessionClose` + `closeCleanupLock` and the DB mark/delete/clear, `NotifyClosed` over `hubWrite`), `internal/hub/control.go` (`OpSessionClosed = "session_closed"`, handler relays `EventSessionClosed` via `supervisor.notifyDesktop`), `internal/tools/testdata/no_retry_tools.json`, `WatchtowerChat/Sources/ChatWire/Actions/ChatAgentAction.swift` (`noRetryTools`), `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxApprovalModel.swift` (`noRetryTools`); add `close_session` to `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`'s expected set (ten names) and its "not on orchestrator, session, default" check.
- Test: `internal/hub/control_test.go`, `WatchtowerChat/Tests/ChatWireTests/ChatAgentActionTests.swift`.

**Interfaces:**
- Consumes: `goalScope` (Task 3), `db.GoalSessionTreeTx` (children check, Task 1), `db.MarkTerminalDeleteRequested`, `ClearTerminalDeleteRequested`, `DeleteMarkedTerminalSession` (internal/db/terminal_sessions.go:299-322).
- Produces:
  - `ToolDeps.Close func(ctx context.Context, sessionID int64) (CloseOutcome, error)` with `type CloseOutcome struct { Deleted bool; Kept []string; Summary string }` — `cmd` runs steps 2–4 (mark → `daemonSessionClose` → delete or clear the own stamp; a panic after the mark clears it).
  - `ToolDeps.NotifyClosed func(ctx context.Context, workbenchID, sessionID int64) error` — 1 s timeout; its error is logged, never returned.
  - `hub.OpSessionClosed`.

- [ ] **Step 1: Failing tests** — the spec §3.6 table, one test each: `TestClose_StopFailsNothingTouched`, `_LostTheMark`, `_CleanupFailsClearsMark`, `_DeletedElsewhereIsClosed`, `_RefusesParentWithRunningChild`, `_ParentWithKeptChildKeepsRowThenCloses`, `_ArmedRootLeavesTargetArming`, `_NoHubStillCloses`, `_PanicClearsMark` (orchestrator, fakes); `TestClose_KeepsUnmerged` (cmd, real git, `gittest.DisableBackgroundGit()` in that package's TestMain); `TestControl_SessionClosedRelaysEvent`, `TestControl_SessionClosedBadIDsRefused` (zero ids → `bad_request`); result lines "Closed #N: <summary>" / "Stopped #N, kept: <items>".
- [ ] **Step 2:** run → FAIL.
- [ ] **Step 3: Implement.** Tool: `NoRetry: true`, `ApplyLock`, `Surfaces: [watchman]`, execute trust. Order: scope → running children? refuse → stop if running (same stop as `stop_session`) → `deps.Close` → if no child rows remain and nothing kept, row deleted; with child rows left, clear the mark and say "kept the row: sub-sessions #A still exist" → `NotifyClosed`. Add `close_session` to the fixture and both Swift sets.
- [ ] **Step 4:** `go test ./internal/orchestrator ./internal/hub`, `go test ./cmd -run 'TestClose_|TestBuildToolRegistry_NoRetryToolsMatchFixture|TestAgent04|TestOrchestratorTools'`, `make interface-test FILTER=InboxApprovalModelTests`, `make test-swift FILTER=ChatAgentActionTests`, `make lint-swift` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): close_session in the goal chat (#2986)`.

### Task 7: Migration 00233 — trust seed

**Files:**
- Create: `internal/db/migrations/00233_watchman_chat_session_trust.sql`, test in `internal/db/migrations_00233_test.go`.

- [ ] **Step 1: Failing test** `TestSeed00233_InsertOrIgnore`: before Up, a `(message_session, 'watchman', 'ask')` row exists → after Up it stays `ask`, the other five are `execute`; Down removes only rows still `execute`.
- [ ] **Step 2:** `go test ./internal/db -run TestSeed00233` → FAIL.
- [ ] **Step 3: Implement.** Up: `INSERT OR IGNORE INTO tool_trust (tool, surface, trust) VALUES` for `message_session`, `stop_session`, `restart_session`, `start_project_session`, `answer_ask`, `close_session` on `'watchman'` (match `tool_trust`'s real column names). Down: `DELETE … WHERE surface='watchman' AND trust='execute' AND tool IN (…)`. Data-only: no schema.sql or golden change.
- [ ] **Step 4:** `go test ./internal/db` → PASS (`TestAgent07_OrchestratorTrustIsSeedOnly` included).
- [ ] **Step 5: Commit** `feat(db): seed execute trust for the goal chat's session tools (#2986)`.

### Task 8: Mac/phone text, retry note, Mac turn origin

**Files:**
- Modify: `internal/inboxfeed/act_approval.go:212` (`noRetryReason(t *tools.Tool, surface string)`), `internal/inboxfeed/approvaltext.go` (`close_session` title), `WatchtowerChat/Sources/ChatWire/Actions/ChatAgentAction.swift` (`askAgainNote` by the row's `surface`), the WatchtowerChat `ActionToolCatalog.swift` (`close_session` title), `WatchtowerChat/Sources/ChatWire/Actions/ActionSummaryLines.swift` only if the next test fails (it should already read `result_json.line` for any surface).
- Test: `internal/inboxfeed/…_test.go`, `WatchtowerChat/Tests/ChatWireTests/ChatAgentActionTests.swift`, `ActionHeadlineTests.swift`.

- [ ] **Step 1: Failing tests** `TestRetryNote_BySurface` (watchman → "Ask Watchman to do it again." — no longer "propose", Task 10; orchestrator → today's note), `TestRetryAction_NoRetryNamesTheToolsChat` keyed on the row's surface with both surfaces asserted, `TestApprovalText_CloseSession`, Swift: `close_session` offers no Retry, the note by surface, the headline title, and `ChatAgentActionTests.testDoneGoalChatRowShowsResultLine`: a done `close_session` row on surface `watchman` with `result_json` `{"line":"Closed #12: worktree removed"}` shows that line under the card (spec §7).
- [ ] **Step 2:** run → FAIL.
- [ ] **Step 3: Implement** per Files.
- [ ] **Step 4:** `go test ./internal/inboxfeed`, `make test-swift FILTER='ChatAgentActionTests|ActionHeadlineTests'`, `make lint-swift` → PASS.
- [ ] **Step 5: Commit** `feat(watchman): goal chat titles, retry note by surface, Mac turn origin (#2986)`.

### Task 10: The three watchman_* tools run without a card (ask #2543)

Owner decision, ask #2543, «Всё 1–4 без апрува»: `watchman_agent_line`, `watchman_instruction_set` and `watchman_goal_set` execute on the goal chat's owner turn like the session tools. This changes AGENT-04.

**Files:**
- `internal/watchmangoal/actions.go`, `chatTool`: drop `AlwaysAsk: true` and keep `NoRetry`.
- `internal/tools/surfaces.go`: delete `WatchmanCardTool` and its callers.
- `internal/tools/registry.go`: the nil-gate fail-closed on surface watchman loses its card exception.
- `internal/orchestrator/access.go`:
  - `WatchmanTurnGate` loses its allowlist and becomes `a.Allows`.
  - `GoalToolGrants` gains `watchman_agent_line: Typing`, `watchman_instruction_set: Permissions` and `watchman_goal_set: Permissions`. These follow the console's `message_session`, `set_instructions` and `set_goal`.
- `internal/db/migrations/00233_watchman_chat_session_trust.sql`: seed `execute` for the three names on surface `watchman` in Up, and delete them in Down. 00233 is not in main yet, so it is edited in place.
- `internal/watchmangoal/compose.go`, `chatToolRules`:
  - Drop the proposal line.
  - All of the chat's tools act at once unless the owner's trust setting asks for a card.
  - Report what the result says.
- The instruction and goal writes record the text they replaced in the action row's result (`previous`), so the owner can see what was overwritten. agent_line has no undo, because a typed line cannot be untyped.

**Tests:**
- `TestWatchmanChat_NoArmDisarmTool` stops asserting `AlwaysAsk`. The owner approved this in ask #2543; the guard's no-arm/disarm assertion stays.
- `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` asserts that the three tools are not AlwaysAsk and are NoRetry.
- `TestWatchmanTurn_AgentLineExecutesOnMacTurn`: action applied, no card.
- `TestWatchmanTurn_GoalSetRefusedOnPhoneWithoutPermissions`.
- `TestWatchmanTurn_StaleTurnOnlyReads`.
- `TestWatchmanTurn_NoGateRefusesAll`: the former card tools are refused with no gate too.
- `TestMigration00233_SeedsNineAndDownKeepsOwnerAsk`.
- `TestInstructionSet_ResultCarriesPrevious` and `TestGoalSet_ResultCarriesPrevious`.
- `TestGoalSet_CASStillRefusesAChangedGoal`.
- Guards to run: `TestAgent04*`, `TestAgent07*`, `TestWATCHMAN04*`, `TestWatchmanChat_*`, `TestLLMTRANSPORT*`, the registry NoRetry test, and `TestSchemaGolden` if the snapshot sees the seed.

**Verify:**
- `go test ./internal/watchmangoal ./internal/tools ./internal/orchestrator ./internal/db -run 'Migration00233|SchemaGolden'`
- `go test ./cmd -run 'TestAgent04|TestAgent07|TestWATCHMAN04|TestWatchmanChat_|TestWatchmanTurn_|TestMCP_NoWatchmanSettingsWrite'`

**Commit:** `feat(watchman): goal chat's own tools act without a card (#2986, ask #2543)`.

### Task 9: Docs

**Files:**
- Modify: `docs/features/watchman.md`, `docs/features/README.md` (summary line), `docs/inventory/` AGENT-04, AGENT-07, WATCHMAN-04 entries (spec §8 wording), `docs/features/agent-actions.md` (guard rename), `docs/guide/` Watchman page (per `docs/guide/WRITING.md`). The design doc's `## Decisions` placeholder becomes one line pointing at the spec's Decisions (no second copy).

- [ ] **Step 1:** Write the changes. The guide page says what the goal chat can do to its sessions and that a close keeps unmerged work.
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB cap).
- [ ] **Step 3: Commit** `docs(watchman): goal chat session control (#2986)`.
