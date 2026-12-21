# Watchman goal chat: control and talk to the sessions of its tree — spec

**Target:** #2986. **Design:** [2026-12-13-watchman-chat-session-control-design.md](2026-12-13-watchman-chat-session-control-design.md) (approved, ask #2525).

## Problem

The owner hands a root session with sub-sessions to Watchman and talks to it in the goal's chat (surface
`watchman`, context `watchman_goal`/<target T>). That chat mounts three proposal tools today
(`watchman_goal_set`, `watchman_instruction_set`, `watchman_agent_line`, all `AlwaysAsk`). Asked to "close and
clean up T1, T4 and the research session, leave T2 and T3 alone", Watchman could only file cards against
the root session, one card per action for the owner to approve.

Done: in the goal chat Watchman sees the goal's session tree, writes to any session in it, and stops,
restarts, closes, starts and answers asks inside that tree, right away, without a card per action.

## Decisions

- **Superseded by ask #2543 (decision #141): no card per step for the goal chat's four session tool groups, `watchman_agent_line`, `watchman_instruction_set` and `watchman_goal_set`; all run as `execute` (migration 00234). Later rows, tests and notes that say the three `watchman_*` tools are `AlwaysAsk`, and the 2-minute `starting` grace, are superseded: the grace is 5 minutes, measured from `MAX(created_at, last_active_at)`.**
- Session tools in the goal chat run as **execute** right away; Settings keeps a per-tool toggle back to a card — ask #2525.
- **`close_session`** is added (stop + cleanup + drop the row, the phone's close) — ask #2525.
- **`answer_ask`** and **`start_project_session`** are added too, scoped to the tree — ask #2525.
- The scope is the goal's session tree, not the whole workbench — conversation (controller brief).
- The tool bodies are the orchestrator's, reused; no new body except `close_session` — conversation (controller brief).
- A phone turn gets the same tools under the same rules as the orchestrator's (`--turn-origin phone`, grants) — conversation (controller brief).
- `close_session` keeps a session with unmerged work (stops it, the row stays, the kept items listed), as the phone's close does — ask #2525 (approved design: "Cleanup never removes unmerged work … same as the phone").
- Undo of a session action is the opposite tool (a stop is undone by `restart_session`), not the console's `undo` tool; a message and a close have no undo — ask #2525 (approved design's Undo column).
- Author's decisions, on record for this review (`record_decision`), each open to the owner's change here:
  - the tree takes every session with a target under the goal, finished ones included, not only armed roots (armed sessions exclude finished ones, and closing finished sub-sessions was the owner's own request);
  - a restart keeps the old session's parent on the console too (today a restarted sub-session silently becomes a root);
  - `start_project_session` without `parent_session_id` starts under the oldest live root of the tree (where the handed-over work lives);
  - `close_session` of a session with sub-sessions: refused while a child runs; with only stopped or finished children it cleans the parent up but keeps its row (as "kept") until no child row is left, so no child is cut off the tree.

## 1. The session tree

The tree of goal T is the set of agent sessions (`kind <> 'shell'`, not being deleted) that:

1. carry a target in T's subtree (`targets.parent_id` closure from T), finished or not; or
2. are armed by scope `session` and carry a target in T's subtree; or
3. descend over `terminal_sessions.parent_session_id` from a session of (1) or (2), whatever target they
   carry, finished or not.

Finished sessions are in the tree on purpose: the owner's ask was to close sessions that had already finished.

New query `db.GoalSessionTreeTx(tx *sql.Tx, targetID int64) ([]GoalTreeSession, error)`, one recursive CTE,
plus `db.GoalSessionTree(ctx, targetID)` for reads outside a transaction. Each row carries:
`ID, WorkbenchID, ParentSessionID, TargetID, Title, State (running|stopped|finished|starting|failed), LastTurnAt`.
The order is live sessions first, then finished ones, newest first.

`db.InGoalSessionTreeTx(tx, targetID, sessionID) (bool, error)` is the scope check: the same CTE with
`WHERE id = ?`.

**Tests (Task 1):** `TestGoalSessionTree_*` in `internal/db`:
- a root under T with two sub-sessions, one of them carrying an unrelated target, gives three rows;
- a finished sub-session is listed;
- a session under a sibling target of T is not listed;
- a row with a delete mark is not listed;
- a shell row is not listed;
- a three-level chain is listed whole;
- a `parent_session_id` cycle (impossible by the schema's writers, guarded by `UNION`) ends.

## 2. What Watchman sees

`watchmangoal.ComposeData` gets a `Sessions` field: the tree, one line per session, inside the existing
data fence. For example: `#433 [running] parent #424 · target #2990 · "T4 Ollama" · last turn 12 min ago`.

Titles pass through the same quoting as the rest of the block, because they are data and not instructions.
The block is bounded to 30 lines, and a 31st and later rows collapse to `… N more`. A root holds at most
6 live sub-sessions, 3 levels deep, so 30 is far above a real tree.

There is no `list_sessions` tool: the list is in the prompt and refreshed every turn. `get_agent_session`
reads one session's detail.

`chatToolRules` (watchmangoal/compose.go) and the `watchman_agent_line` description (actions.go:71) gain
three lines:
- these tools act at once;
- only on sessions in the list;
- `close_session` removes a worktree only when nothing unmerged is lost, and keeps what it would lose.

**Tests (Task 4):**
- `TestCompose_SessionTreeFenced`: a title holding a fence breaker stays inside the fence.
- `TestCompose_SessionTreeBounded`: 40 rows give 30 lines and `… 10 more`.
- `TestCompose_SessionTreeEmpty`: no tree gives the line `no sessions under this goal`.

## 3. Tools on the `watchman` surface

| Tool | Body | Trust seeded | Phone grant |
|---|---|---|---|
| `get_agent_session` | existing read (`internal/tuning/tools_read.go`), scoped to the tree | read | — |
| `message_session` | orchestrator `messageSessionTool` | execute | Typing |
| `stop_session` | orchestrator `stopSessionTool` | execute | Typing |
| `restart_session` | orchestrator `restartSessionTool` | execute | StartSessions + Typing |
| `start_project_session` | orchestrator `startProjectSessionTool`, `watchman` arg refused here | execute | StartSessions + Typing |
| `answer_ask` | orchestrator `answerAskTool` | execute | Permissions |
| `close_session` | **new**, watchman surface only | execute | Typing (the phone's close needs the same) |
| the three `watchman_*` | unchanged | card (`AlwaysAsk`) | unchanged |

### 3.1 Mounting

The five reused tools get `Surfaces: [orchestrator, watchman]`, exactly these two. `close_session` gets
`Surfaces: [watchman]`.

The reused tools come from `orchestrator.WriteTools`. They are mounted for the watchman chat from `cmd/`
(`actions_registry.go`), not from `watchmangoal.ChatTools`, because the orchestrator already imports
`watchmangoal` and an import in the other direction would be a cycle.

`orchestrator.WriteTools` and `ToolGrants` keep exactly today's set. `close_session` lives in
`orchestrator.GoalTools(deps)` (new, returns `close_session` only), and its grant lives in
`orchestrator.GoalToolGrants`. So `TestOrchestratorTools_EveryWriteToolHasAGrant` and
`…SeedEqualsWriteTools` stay as they are.

`narrowSurfaces["watchman"]` becomes the three `watchman_*` tools plus `get_agent_session`,
`message_session`, `stop_session`, `restart_session`, `start_project_session`, `answer_ask` and
`close_session`. This is the AGENT-04 amendment, owner approval ask #2525.

**Tests (Task 3):** `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` (cmd, renamed from
`TestWatchmanChat_MountsOnlyItsThreeTools`):
- the exact set of ten names;
- the three `watchman_*` tools are `AlwaysAsk`;
- every other write tool refuses outside an owner turn;
- `close_session` is not mounted on `orchestrator`, `session` or `default`.

### 3.2 Binding: workbench and goal

A `watchman_goal` chat binding today carries no workbench. `chatContextWorkbench` / `workbenchArgOf` /
`bindingOf` (registry.go:1212-1230) derive it from `targets.project_id` of the context id. They also set
`Binding.GoalTargetID = T` (new field), which is 0 on every other surface.

A target that is gone, or that has moved to another workbench, gives "this chat has no project", the
orchestrator's existing refusal.

**Test (Task 2):** `TestBinding_WatchmanGoalCarriesWorkbenchAndGoal`, including a deleted target.

### 3.3 Scope

`writeTool`'s scope step runs as today (the session or the target is in the workbench), and then, when
`Binding.GoalTargetID != 0`:

- **session tools** (message/stop/restart/close, `get_agent_session`): `InGoalSessionTreeTx(T, session)`.
  Otherwise the refusal is "session #N is not in this goal's sessions".
- **`answer_ask`**: the ask's `SessionID` (owner_asks.go:63) must be in the tree. An ask with no session
  gives "ask #N is not from this goal's sessions".
- **`start_project_session`**: `target_id` must be in T's subtree ("target #N is not under this goal").
  Passing the `watchman` hand-over argument here is refused ("hand a session over from the project chat").
  This keeps `TestMCP_NoWatchmanSettingsWrite`'s HandOver allowlist as it is.

The scope runs at execute and again under the apply lock, as every orchestrator write does today. Between
the two the session may have left the tree, for example when the owner moved its target.

**Tests (Task 3), one per tool:** a session, ask or target outside the tree is refused, and the same call
from the orchestrator surface on the same session passes. The tree changes between check and apply:
`TestGoalScope_RecheckedUnderLock` moves the target out in the scope hook's second call and expects the
refusal.

### 3.4 `start_project_session` places the new session in the tree

The orchestrator's `StartRequest` gains `ParentSessionID`, passed to `handlers.StartRequest.ParentSessionID`,
which exists and is checked by `sessionstart.checkParent`. On the watchman surface the new tool argument
`parent_session_id` must be in the tree. When it is not given, the parent is the oldest live root of the
tree. A tree with no live root gives no parent: the target under T already puts the new session in the
tree by rule 1.

On the orchestrator surface nothing changes (parent 0).

**Tests (Task 5):**
- `TestStartFromGoal_ParentIsTheRoot`;
- `TestStartFromGoal_ParentOutsideTreeRefused`;
- `TestStartFromGoal_WatchmanArgRefused`;
- `TestStartFromConsole_NoParent`, which checks that orchestrator behaviour is unchanged.

### 3.5 `restart_session` keeps the session in the tree

`watchmanact.StartPlace` gains `ParentSessionID`. `runRestart` passes the old session's
`parent_session_id`. The new session thus stays where the old one was, on both surfaces: today a restarted
sub-session became a root, a quiet bug this fixes.

The restart brief names its chat. "from the project's Watchman chat" stays for the console, and the goal
chat says "from goal #T's Watchman chat".

**Tests (Task 5):**
- `TestRestart_KeepsParent`;
- `TestRestart_BriefNamesTheGoalChat`;
- `TestRestart_StartFailsAfterStop`: a failing `StartIn` gives `failed` "stopped, not started again"; the
  old session stays stopped and stays in the tree.

### 3.6 `close_session`

The phone's close (`internal/hub/actions/handlers/session_close.go`, spec 2026-12-12) runs in the hub,
which a chat child cannot reach. The chat child runs the same steps on the same building blocks.
`ToolDeps.Close` is filled in `cmd/orchestrator_tools.go`:

1. **Stop**, if running: `stopLaunch` (the same stop as `stop_session`). A failed stop stops the close
   ("#N did not stop; nothing was cleaned").
2. **Mark**: `MarkTerminalDeleteRequested(id, stamp)`. Not marked means another close or delete got there
   first: "#N is already being closed".
3. **Clean up**: `daemonSessionClose(database, logger, closeCleanupLock(...))` (cmd/workbench_cleanup_auto.go),
   the same function the hub's close calls, which is `sessioncleanup.ApplyClose` under the cross-process
   cleanup lock. It keeps every worktree and branch with unmerged work, and returns `Kept`.
4. **Decide**: nothing kept → `DeleteMarkedTerminalSession(id, stamp)`, and the row is gone. Something kept →
   clear the mark (`ClearTerminalDeleteRequested(id, stamp)`). The row stays, shown stopped, and the result
   line lists what was kept and why.
5. **Tell the Desktop**: send `hub.ControlRequest{Op: OpSessionClosed, WorkbenchID, SessionID}` to
   `hub.sock` (new op, best effort, 1 s timeout). The supervisor relays it as the existing
   `EventSessionClosed`, and the Desktop drops the row at once (`dropClosedElsewhere`, which is idempotent).
   When no hub listens, the Desktop's 30 s reload drops it.

The new op takes only ids and writes nothing. The socket is the owner's alone (0600, peer uid), the same
as `OpDesktopView`. An unknown session id is harmless because the drop is idempotent.

**A session with sub-sessions.** Deleting a parent's row first would cut its children off the tree when
they carry no target under T, so:

- a child that is still running (or starting) refuses the close before the stop: "#N has running
  sub-sessions #A, #B; stop or close them first";
- with only stopped or finished children left (for example a child whose own close kept unmerged work),
  the close runs steps 1–3 for the parent and then keeps its row like a kept item: the mark is cleared and
  the result line says "kept the row: sub-sessions #A still exist". Once the last child row is gone (the
  owner merged or dropped its work and closed it), closing the parent again deletes it; the cleanup is
  idempotent. So a kept child never blocks the parent's cleanup, and the root can always be closed in the
  end.

A closed armed root leaves its `watchman_arming` session row to `PruneWatchmanArming` (upkeep), as a phone
close does. The goal's `target` arming is untouched, so the goal chat and the rest of the tree stay.

The result is `sessionResult{Line: "Closed #N: <summary>" | "Stopped #N, kept: <items>", Stopped: N}`.

**Failures and tests (Task 6), `internal/orchestrator` with fakes plus one `cmd` test over a real temp repo:**

| Failure | What happens | Test |
|---|---|---|
| stop fails | nothing marked, nothing cleaned, `failed` | `TestClose_StopFailsNothingTouched` |
| another close marked first | `failed` "already being closed", no cleanup run | `TestClose_LostTheMark` |
| cleanup errors part-way | mark cleared (own stamp only), row visible again, `failed` with the reason | `TestClose_CleanupFailsClearsMark` |
| the Desktop's launch recovery deleted the row first | the row is gone → `applied` "Closed", no second delete | `TestClose_DeletedElsewhereIsClosed` |
| unmerged work | kept, mark cleared, row stays | `TestClose_KeepsUnmerged` (cmd, real git) |
| a child still running | refused before the stop, nothing touched | `TestClose_RefusesParentWithRunningChild` |
| only a stopped child with kept work | parent stopped and cleaned, its row kept and unmarked, line names the child; after the child's row is deleted a second close deletes the parent | `TestClose_ParentWithKeptChildKeepsRowThenCloses` |
| armed root closed | row deleted; its session arming pruned by upkeep; target arming stays | `TestClose_ArmedRootLeavesTargetArming` |
| hub not listening | the close still `applied`; the notify error is logged, not returned | `TestClose_NoHubStillCloses` |
| the chat child dies after the mark | row stays marked; the Desktop's launch recovery of marked rows (`deletingLiveAtLaunch` path) finishes or unmarks it, as for an interrupted phone close; the action row is settled `failed` by §5 | `TestSettle_WatchmanGoalRowsFailed` (§5) |
| panic after the mark | recovered, mark cleared, `failed` | `TestClose_PanicClearsMark` |

**Hub op tests (Task 6):** `TestControl_SessionClosedRelaysEvent` and
`TestControl_SessionClosedBadIDsRefused` (zero ids → `bad_request`).

## 4. Rules the tools keep

- **The owner's turn only.** The watchman chat gets a `Binding.TurnGate` like the orchestrator's
  (cmd/mcp.go `checkedChatBinding`). The gate is `orchestrator.ParseAccess(origin, grants)`, and
  `Allows(tool)` looks up `ToolGrants`, then `GoalToolGrants`.
  - The Mac turn passes `--turn-origin mac`: Swift `WatchmanChatSurface` adds it, as `OrchestratorChatSurface` does.
  - The hub's iPhone turn passes `--turn-origin phone` with the pairing's grants (tune_runner.go `command()`
    reads the grants for `watchman` as for `orchestrator`).
  - A phone turn older than 10 minutes only reads.
  - `checkQueryCompose` (cmd/ai_query_compose.go:168,186) accepts the `--turn-*` flags when the compose
    is `watchman`.
  - `chatstore.BeginOrchestratorTurn` accepts a `watchman_goal` conversation (it refuses non-console chats
    today), so the turn row the gate reads exists.
- **Hard limits** (`checkHardLimit`) apply to `message_session` and `answer_ask`, as on the console.
- **`NoRetry`** stays on the reused tools, and `close_session` is `NoRetry` too: a failed write is never
  replayed by Retry. `close_session` joins `internal/tools/testdata/no_retry_tools.json`
  (`TestBuildToolRegistry_NoRetryToolsMatchFixture`, cmd) and Swift `ChatAgentAction.noRetryTools`
  (WatchtowerChat) and `InboxApprovalModel.noRetryTools` (WatchtowerInterface, the Inbox list on the Mac
  and the iPhone), so neither a chat card nor an Inbox row offers Retry or Reject on it. Both Swift sets are
  pinned to the fixture by their own tests (`InboxApprovalModelTests` reads the fixture; `ChatAgentAction`'s
  set is listed next to it), so the three change together.
- **The retry note follows the row's surface**, not the tool's, on both sides: Go `inboxfeed.noRetryReason`
  gets the row's surface, and Swift `ChatAgentAction.askAgainNote` reads the row's `surface` field.
  `watchman` gives "Ask Watchman to propose it again." and `orchestrator` keeps today's note.
  `message_session` failed in the goal chat thus says "Ask Watchman…" on the Mac and the phone.
- **Trust**: migration `00234_watchman_chat_session_trust.sql` inserts `(tool, 'watchman', 'execute')`
  rows for the six write tools with `INSERT OR IGNORE`, so a row the owner already set stays. Down deletes
  only rows still `execute`. Settings → Assistant tools shows them under "Watchman chat" by itself
  (`TrustSurfaces`).
- **Results are fenced**: the orchestrator result fence (internal/mcp/actions.go:153) covers the
  `watchman` surface too, because a session's title or line can carry text from outside.

**Tests (Task 2 unless noted):**
- `TestWatchmanTurn_MacWrites`;
- `TestWatchmanTurn_NoOriginReadsOnly`;
- `TestWatchmanTurn_PhoneNeedsGrants`, one row per tool, `close_session` included;
- `TestWatchmanTurn_StalePhoneReadsOnly`;
- `TestCheckQueryCompose_WatchmanTurnFlags`;
- `TestBeginOrchestratorTurn_WatchmanGoal`;
- `TestSeed00234_InsertOrIgnore`, which keeps an `ask` row (Task 7);
- `TestResultsFenced_Watchman` (Task 3);
- `TestRetryNote_BySurface` (Task 8).

## 5. Failures common to every new path

| Failure | What happens | Test |
|---|---|---|
| host (app or chat child) closed mid-action | the row stays `executing`; `orchestrator.SettleInterrupted` (and `SettleConversation` at the next turn) is extended to `watchman_goal` rows, reading the workbench through the target; they settle `failed` "interrupted" | `TestSettle_WatchmanGoalRowsFailed` (Task 2) |
| failure part-way (restart, close) | §3.5 and §3.6 tables | there |
| app restart during a turn | the turn lock dies with the child; the next turn's `SettleConversation` settles the row | `TestSettle_NextTurnSettlesWatchmanGoal` (Task 2) |
| the goal's target deleted mid-turn | binding refused, "this chat has no project" | §3.2 test |
| two writes in one turn on the same session | the per-conversation `ApplyLock` serializes them; the second sees the first's result | covered by the orchestrator's existing lock tests; `TestGoalScope_RecheckedUnderLock` runs under it |

## 6. Writers of the same data, and who wins

| Data | Writers | Who wins |
|---|---|---|
| a session's run (stop, restart) | goal chat, orchestrator chat, Mac Stop, phone close, the session's own finish, Watchman's stall restart | the session host: the first stop wins and a later one reads "not running"; a restart after a close finds no row → "not found" |
| a session row's delete mark | goal chat close, phone close, Desktop delete, auto cleanup | `MarkTerminalDeleteRequested` is compare-and-set: the first mark owns the row, the others refuse; clear and delete act only on their own stamp |
| a worktree and branch | goal chat close, phone close, auto cleanup, `workbench cleanup --apply` | `closeCleanupLock`, one cleanup at a time across processes; whoever deletes the row first wins, the other reads it gone (`TestClose_DeletedElsewhereIsClosed`) |
| lines queued to a session | goal chat, orchestrator chat, owner typing, other agents, `watchman_agent_line` | queue order; nothing overwrites |
| an ask's answer | goal chat, orchestrator chat, owner (Mac/phone), Watchman's twin | `askanswer`'s existing open-check: the first answer wins, a later one reads "not open" |
| a new session row | goal chat, orchestrator, phone start, Mac | independent rows; no race |
| `tool_trust` watchman rows | migration 00234 (`INSERT OR IGNORE`), the owner in Settings | the owner's row stays |
| the tree | arming, sessions starting sub-sessions, targets moving, cleanup | read under the apply lock; the last committed state wins |

## 7. Mac and iPhone

The card is the shared `AgentActionCard`, and there is no new screen.
- `ActionToolCatalog.swift` gets a title for `close_session` (the others have titles from the console).
- `inboxfeed/approvaltext.go` gets the phone's title.
- `ActionSummaryLines` shows `result_json.line` under a done card on the goal chat as it does on the console.

Parity: the phone turn runs the same `ai query` child with `--turn-origin phone` and grants (§4), so the
same tools, scope and refusals apply.

**Tests (Task 8):**
- Swift `ActionHeadlineTests` (WatchtowerChat, FILTER), which covers the title;
- Go `TestApprovalText_CloseSession`;
- `TestOrchestratorRunner_HubTurnIsNeverMac`, whose tail is flipped (below).

## 8. Guard tests

| Guard | Fails? | Fix |
|---|---|---|
| `TestNarrowSurfaces_Pinned` (internal/tools, AGENT-04) | yes | watchman row gets the seven names; approval ask #2525 |
| `TestWatchmanChat_MountsOnlyItsThreeTools` (cmd, AGENT-04) | yes | replaced by `TestAgent04_WatchmanChatMountsExactlyTheSpecSet` (§3.1), stronger: exact set + per-tool gate; refs in agent-actions.md and cmd/hub_tune_test.go updated |
| `TestOrchestratorRunner_HubTurnIsNeverMac` tail (internal/hub) | yes | the watchman argv now must carry `--turn-origin phone` and the grants, never `mac`; the assertion is flipped, not dropped |
| `TestRetryAction_NoRetryNamesTheToolsChat` (inboxfeed) | behaviour | expectation keyed on the row's surface; both surfaces asserted |
| `internal/mcp/actions_test.go:104` (0 chat tools on watchman) | maybe | `get_agent_session` comes from ReadTools; the count is updated to the read tools the narrow row now allows, asserted by name |
| `TestBuildToolRegistry_NoRetryToolsMatchFixture` (cmd) | yes | `close_session` added to `internal/tools/testdata/no_retry_tools.json`; Swift `noRetryTools` gets the same name (its doc comment names the fixture) |
| Swift `InboxApprovalModelTests` (WatchtowerInterface, equals the fixture) | yes | `close_session` added to `InboxApprovalModel.noRetryTools` in the same task as the fixture |
| `TestWATCHMAN06_NoActingImports` (internal/watchman) | no | nothing in `internal/watchman` changes; the new code sits in `internal/orchestrator`, `internal/db`, `internal/hub`, `internal/watchmanact` and `cmd` |
| Swift `ActionHeadlineTests` / `ChatAgentAction` tests (WatchtowerChat) | no, extended | a test per new rule: `close_session` offers no Retry, the note by surface |
| `TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP` | no | Surfaces stay `{orchestrator, watchman}`; `session` never |
| `TestAgent07_OrchestratorTrustIsSeedOnly` | no | it runs to 00225; 00234 gets its own test; AGENT-07 amended |
| `TestOrchestratorTools_SeedEqualsWriteTools`, `…EveryWriteToolHasAGrant` | no | `WriteTools`/`ToolGrants` unchanged (`close_session` in `GoalTools`/`GoalToolGrants`) |
| `TestMCP_NoWatchmanSettingsWrite` (HandOver allowlist) | no | the `watchman` arg is refused on the goal chat (§3.3) |
| `TestWatchmanChat_NoArmDisarmTool`, `TestWatchmanChat_BindingIsTheTargetsChat` | no | nothing arms; gating is at execute, not mount |
| `ActionsContract("watchman") == ""` | no | unchanged |
| compose fence tests | no | new field gets its own fence and bound tests (§2) |
| schema goldens | no | data-only migration |
| Swift `watchmanTools` pin | no | it pins `watchman_*` only |

Inventory amendments (owner approval ask #2525), written in Task 9:
- **AGENT-04**: the watchman row is the ten names, and the reused tools carry exactly
  `{orchestrator, watchman}`.
- **AGENT-07**: 00234 seeds the watchman execute rows, seed-only.
- **WATCHMAN-04**: "nothing acts on a session that is not armed" gains "except the goal chat, in an owner's
  turn, on its session tree (§1)".

## 9. Tasks and the promises they carry

| Task | Promise | Tests |
|---|---|---|
| 1. `GoalSessionTree` query | §1 | `TestGoalSessionTree_*` |
| 2. binding, turn gate, turn row, settle | §3.2, §4 gate, §5 | §3.2, §4 and §5 tests |
| 3. mount + scope + fence | §3.1, §3.3, §4 fence | `TestAgent04_WatchmanChatMountsExactlyTheSpecSet`, scope tests, `TestResultsFenced_Watchman`, guard fixes |
| 4. compose: tree in the data block, rules text | §2 | compose tests |
| 5. start/restart parent + brief | §3.4, §3.5 | start/restart tests |
| 6. `close_session` + hub op + NoRetry fixture and both Swift `noRetryTools` sets | §3.6, §4 NoRetry | close and control tests, `TestBuildToolRegistry_NoRetryToolsMatchFixture`, `make interface-test FILTER=InboxApprovalModelTests`, `ChatAgentActionTests` |
| 7. migration 00234 | §4 trust | `TestSeed00234_InsertOrIgnore` |
| 8. Mac/phone text, retry note (Go + Swift), Swift turn origin | §4 NoRetry and note, §7 | Swift `ActionHeadlineTests` + `ChatAgentActionTests` (FILTER), `TestApprovalText_CloseSession`, `TestRetryNote_BySurface`, the flipped hub runner test |
| 9. docs | watchman.md, README summary, inventory, docs/guide | `go test ./docs/guide` |

## Out of scope

- A `list_sessions` tool (the tree is in the prompt).
- Starting a session outside T's subtree from the goal chat.
- Arming or disarming from the goal chat (WATCHMAN rule unchanged).
