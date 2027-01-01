# Watchman — session control from the goal's chat

The goal's chat can list, read, stop, restart, start, close and message the sessions of its goal, and answer their asks. The tool bodies live in `internal/orchestrator`. The chat itself is in [watchman-chat.md](watchman-chat.md).

Spec: `docs/superpowers/specs/2026-12-13-watchman-chat-session-control.md`. Overview: [watchman.md](watchman.md).

## The session tree

- `db.GoalSessionTreeTx` and `db.InGoalSessionTreeTx`: agent sessions with a target in the goal's subtree, finished ones included, plus every descendant over `parent_session_id`.
- `InGoalSessionTreeTx` leaves out `deleting` and `shell` rows. Every session tool runs it at the proposal and again under the apply lock, and refuses a session outside the tree.
- The prompt lists the tree with a state per session (`running`, `stopped`, `finished`, `starting`, `failed`). The database has no `stopped`, so compose overlays the host's liveness. `last active` is `agent_state_at`.

## Grants and origin

- A phone turn runs as `--turn-origin phone` and its writes need grants. `GoalToolGrants`: `close_session`, `watchman_agent_line`, `watchman_criterion_tasks`, `watchman_channel_post`, `create_targets`, `update_target` need Typing; `watchman_instruction_set` and `watchman_goal_set` need Permissions. `ToolGrants` for the shared tools: `message_session` and `stop_session` Typing; `start_project_session` and `restart_session` Start sessions and Typing; `answer_ask` Permissions.
- A `stale` or unknown origin is read-only. The Mac may do everything.
- The origin comes from `--turn-origin`, never from the environment. `aiconsent.AgentEnvMarkers` is the one list of agent markers; the hub and the Desktop strip them from an owner turn's environment, because an app started from an agent's shell must not look like an agent.

## Start, restart, stop

- `start_project_session` takes no `watchman` argument: a start hands nothing over. The owner hands a session over with the strip's Watchman button.
- **Parent**: an explicit parent must be in the tree; with none, it is the oldest live root. A start bound to a target under the goal with no live root has no parent (`goalParentIn`), because the target already puts it in the tree. A prompt-only start with no live root takes the oldest live session of the tree and is refused when there is none.
- **Restart** keeps the old session's parent, as the twin's stall restart does (`internal/watchmanact/stall_restart.go`). A child with no target cannot be restarted, since there is no brief to replay.
- **Undo** is the opposite tool (restart for a stop). A message and a close have none, and `close_session` offers no Retry (`no_retry_tools.json`, Swift `noRetryTools`).

## Answering an ask

`answer_ask` stores the answer through `internal/askanswer` and writes the `orchestrator_answers` row in the same transaction, so the learner never takes the answer as the owner's own. The ask must still be open: the first answer wins, and a later one is refused.

**A held answer.** When the session cannot take the line now, the Answerer holds it only in its own process, which ends with the turn. So the tool queues the line as a session message, and the daemon types it after the owner's line.

- It goes to the session that the ask named at the write, not to the one read before: a stall restart may have carried the ask to its replacement.
- When the queueing fails, the answer stays stored and the result says that the line was not queued. Nothing tries it again.

## A call that was interrupted

A process that dies inside a call leaves its `agent_actions` row in `executing`. The daemon settles it each cycle (`SettleInterrupted`, `internal/orchestrator/settle.go`) as failed, `interrupted — result unknown`, and so does the chat's next turn.

- The daemon does it only while both locks of the conversation are free: the turn lock and the apply lock. A running call or Approve holds one of them, so it is never settled under itself.
- It covers only the tools of this chat that finish inside their own call. The call is never repeated by itself.

## Close

`close_session` stops the session, cleans it up as the phone's close does (unmerged work and a shared worktree or branch are kept) and drops the row.

- **A running child** refuses the close. A `starting` child counts as running when the host lists its run, or when `MAX(created_at, last_active_at)` is under 5 minutes old.
- **With child rows** (deleting ones included) it stops and cleans up and never deletes the row, so no child is cut off the tree.
- **Without children**: mark, clean up, then `DeleteMarkedChildlessTerminalSession`. If its childless guard blocks, the row stays and the mark is cleared. Another close's mark is honoured; a panic rolls the mark back.
- **Kept work** (`out.Kept`): `settleMarked` clears the mark and the row stays, shown stopped with the reason. Close it again once the kept work is merged or removed; nothing schedules another close.
- **When clearing the mark fails** twice, the row stays hidden and marked. The Desktop's next launch, or its hub watch on reconnect, queues it for cleanup once (`requeueDeletingRows`). That cleanup's result decides (`SessionAutoCleanupOutcome`): work kept on purpose still deletes the row; an item it could not clean, a failed or timed-out run, or a failed final delete leaves it "Not fully cleaned", and the owner runs **Clean Up Again**.
- After the row is gone the tool sends the hub the `session_closed` op ([go-hub.md](go-hub.md)); the hub tells the Desktop only after its own database confirms it.

## The result line

A done card carries `surface`. A `line` goes out only for surface `watchman` and the six session tools (`chatengine.ResultLine`, mirrored by Swift `ActionSummaryLines.lineTools`). It never carries error text: a fixed phrase, or a typed refusal's fixed `Line`. Logs carry ids plus `%T` or the refusal code (FILES-01).

## The name `orchestrator`

The word in code and table names comes from a chat about a whole project, which the product does not have. This chat uses some of its parts; the rest is old data.

- Chats with `context_type = 'orchestrator'` are shown nowhere. Once a day the daemon deletes their messages and turn keys older than 14 days (`phaseOrchestratorRetention`); action rows, and the turn keys of a goal's chat, stay. A message whose parent was deleted becomes a root, and `chat_conversations.tail_floor` (00243) marks it as one on purpose.
- `orchestrator_now` and `orchestrator_undo` have no reader. Deleting or merging a workbench drops its `orchestrator_now` row; an `orchestrator_undo` row goes with its action.
- `ai query --compose orchestrator` is refused. The taps `orchestrator.undo`, `.confirm`, `.clear` and `.now_refresh` of an older phone answer `not_supported`. The Mac opens a saved console pane as the board.
- In use: `orchestrator_turns`, `orchestrator_answers`, and the hub slices `orchestrator_feed` and `orchestrator_setup` ([go-hub.md](go-hub.md)).

## Accepted races and limits

- The limit of 6 live sub-sessions is not under `start_session`'s process-local lock: two starts at once can give a 7th.
- A restart is stop then start, not atomic. What would refuse the start is asked first and stops nothing; what is left is "stopped, not started again", one manual restart.
- A card stays `applied` when its line later fails to type.
- An owner's `ask` card is not rebound at apply when its target moved to another workbench; the tree check still refuses a session outside the goal's tree.
- A failed Desktop reopen writes `last_active_at`, so it can block the parent's close for up to 5 minutes.
- A crash between a close's check and its mark can let the Desktop's launch recovery orphan a new child (PROJ-17 has no child guard).
- A host read error on any tree row refuses a target start. `--db-path` and a broken host handshake mark sessions `stopped` in the prompt.
- The states are coarse: `running` covers an idle live session, so Watchman cannot tell idle from busy by it.
- A parent kept by its children keeps its worktree too; the owner cleans it by hand.
- The silent-peer read deadline of a close is not tested.

`TestProj17_*` (`internal/db/deleting_rows_guard_test.go`) allowlists the reads that must see deleting rows, each with its reason (`goalSessionTreeCTE`, `startedWithin`, `childRows`, `sessionIDsOf`, `handOverWorktreeTx`, `DeleteMarkedChildlessTerminalSession`).
