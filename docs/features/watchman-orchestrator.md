# Watchman orchestrator — the project console (removed by #3058)

The project console is gone: the Mac's **Watchman** tab, its chat, Now and undo, the six `orchestrator.*` tower commands, the `orchestrator_chat` hub slice and the phone's **Watchman** segment. Spec: `docs/superpowers/specs/2026-12-14-one-watchman-design.md` (owner approval ask #2622). Talk to Watchman in a session's goal chat ([watchman.md](watchman.md) "The goal's chat").

## Where each part went

| Console part | Now |
|---|---|
| The twin's journal | The Inbox's Watchman entry (`WatchmanJournalView`): nights, **Waiting for you**, **Decided** with OK / Correct…, scope menu and session filter. Home's **Journal ›**, a chip menu's and a session's **Journal** open it (`AppState.openWatchmanJournal(session:)`). |
| Merge-is-yours card, Mac | Top of **Waiting for you** in that journal (`WatchmanMergeCard`, read by `WatchmanJournalQueries.ownerMerges`). Home's Watchman row adds "N merges wait for you". |
| Merge-is-yours card, phone | Top of the workbench's **Sessions** segment, from the `orchestrator_feed` slice (`WatchmanMergeCards`); the tap is `watchman_act` `watchman.merged`. |
| Project setup, Mac | Header **⋯ → Project Setup…** and the session view's "Project" link (`AppState.openWatchmanProjectSetup`). The strip gear and the first-run card "Two things for <name>" are gone. |
| Project setup, phone | The workbench switcher menu's **Project Setup…** item (`ProjectSetupPage`). The toolbar gear is gone. |
| Coach cards | Agent analytics ([agent-coach.md](agent-coach.md)). |
| Now, project chat, Undo, Confirm | Dropped. #3048's report into the goal chat replaces Now. |

## What stays

- `watchman.merged`, `orchestrator_feed` (watchman and merge entries only) and `orchestrator_setup` (see [go-hub-watchman.md](go-hub-watchman.md)). `watchman_act`'s `orchestrator.undo`, `.confirm`, `.clear` and `.now_refresh` answer `unsupported`, and so does a `tune_turn` in the `orchestrator` context.
- Old `context_type = 'orchestrator'` chats, `orchestrator_now`, `orchestrator_undo` and the 00225 seed stay in the database with no reader; workbench delete and merge still clean them. `LLMPurposeNames` keeps the `orchestrator.*` rows.
- `ai query --compose orchestrator` refuses: "the project console was removed (#3058); talk to Watchman in a session's goal chat".
- `WorkspacePane` decodes a saved console pane as `.board`.
- Guards: WATCHMAN-04 and AGENT-04 / AGENT-07 were amended (`docs/inventory/{watchman,agent-actions,chat}.md`).

## History

The console as it was before #3058 (2026-12-12, #2731). Kept for the record; none of this code exists any more.

Spec: `docs/superpowers/specs/2026-12-09-watchman-orchestrator-design.md` (approved in ask #2351). Umbrella #2729 «Вочмен v2» (`feature/watchman-v2`), beside #2730 (project settings, [watchman.md](watchman.md) "Project setup") and #2732 (the Watchman mode of a session, [watchman.md](watchman.md) "The goal's chat").

### What it is

Every workbench has a **Watchman** tab on the Mac (the header capsule is **Session | Board | Watchman**; Files left the capsule and shows only while a file is open) and a **Watchman** segment on the iPhone. The tab holds:

- **Now** — one paragraph about the whole project, with its time and trigger and a **Refresh** button.
- **The feed** — the twin's journal folded per session (moved out of the Inbox; the Inbox keeps only WAITING FOR YOU), the merge-is-yours cards, the coach's suggestions for this workbench, and the owner's chat with the **orchestrator** with an action line under each answer.
- **Project setup…** behind the gear and the ⋯ menu (it replaced Agent Settings): Workflow (methodology, instructions, procedure, automations, `workflow.md`), Board (the column editor, moved from the Kanban header, which keeps a "Columns…" link) and Watchman (#2730's section: who merges, who approves, the goal, Limits, Learning, Learned rules).

The orchestrator acts only on the owner's message, by itself, without cards, except where it would give the Watchman more freedom (a Confirm card). It has no background initiative.

### Architecture

- **Go package `internal/orchestrator`**: the brief (`Brief`, 12 KiB, untrusted text fenced), the prompt (`SystemPrompt`), the feed and setup read models (`Feed`, `Setup`), the Now paragraph (`NowDue`, `BuildNow`, `NowRefresher`), the tool bodies (`tools*.go`), the grants of a phone turn (`access.go`), undo (`undo.go`), the sweep of interrupted calls (`settle.go`) and the tower commands (`commands.go`). It never imports the acting code of `internal/watchman` (`TestWATCHMAN06_NoActingImports`).
- **A chat turn** is the composed `ai query` child (`--compose orchestrator`), the same route as the Inbox Tune and #2732's goal chat: one process per turn, the brief rebuilt each turn, the conversation keyed by `context_type = 'orchestrator'`, `context_id = <workbench id>` (one per workbench, unique partial index in migration 00225). `project_id` stays NULL: that column points at AI Chat projects.
- **Narrow surface** `orchestrator`: one row of #2732's `narrowSurfaces`. It mounts exactly the tools of spec §6.2 (read tools bound to the workbench, `start_project_session`, `stop_session`, `restart_session`, `message_session`, `hand_over`, `take_back`, `set_goal`, `move_target`, `set_instructions`, `set_board_columns`, `set_watchman_setting`, `add_hard_limit`, `set_project_goal`, `answer_ask`, `undo`). No Slack, Jira, Linear, Confluence, mail, Quick Connection, claude.ai connector, shell, file or web tool. No tool takes a `workbench_id`; every write has a required `reason` and `NoRetry`. Its writes are `execute` through the trust that 00225 seeds.
- **The MCP child** starts only inside an owner's turn (`checkOrchestratorBinding`: the conversation, its running turn, `WATCHTOWER_ORCHESTRATOR_TURN`, no terminal or agent markers).
- **Turn origin**: `--turn-origin mac|phone` plus `--turn-grants`. A phone turn gets only the write tools the device's grants allow. A missing or unknown origin, or unreadable grants, means read-only; while the hub cannot read the device record it starts no turn (a waiting message is tried again). A phone turn older than 10 minutes is read-only.
- **First hand-over**: it turns learning and Agent analytics on inside `watchmangoal.HandOver`'s arming transaction (`PlanTurnOn` before, the write in the same transaction). A refused or crashed hand-over leaves both off.
- **Mac**: `WorkspacePane.console` / `WorkspaceView.console`, labelled "Watchman" (`WorkspaceView.watchman` is #2732's session view). The views live in `Views/Workbench/Console/` (`ProjectConsoleView`, `ProjectConsoleFeedView`) and the model in `OrchestratorFeedViewModel`. The Mac reads the tables through GRDB (`OrchestratorFeedQueries`). A Confirm card goes through `AgentActionFeed`, pinned to the shown `args_sha256`. Undo, Clear and Refresh go through the tower. Every "Journal ›" entry (the Home tile, `WatchmanCenter.openJournal`) opens `AppState.openWatchmanConsole`.
- **Phone**: three hub slices per workbench. `orchestrator_setup` (the same Go function as `orchestrator.setup`), `orchestrator_feed` (log and merge cards, in `WorkbenchOnlyKinds`; each log item carries `unsure`, which both apps count only among the twin's decisions — one rule, `WatchmanTwinDecision` in `WatchtowerInterface`, behind the Mac's `isJudgeable` and the Kit's `OrchestratorFeed.Item.isDecided` — so a park, journalled unsure like every item, reads "parked — why") and `orchestrator_chat` (Now, messages, actions, coach; only while a linked phone holds the chat grant, never under `workbench_only`). Turns use the `tune_turn` kind with `context_type` + `context_id` (the handler finds or creates the conversation). Taps go through `watchman_act` (`orchestrator.undo`, `orchestrator.confirm`, `orchestrator.clear`, `orchestrator.now_refresh`), which republishes the three slices.
- **The phone never names the tower "Mac" in a literal**: its texts take the tower's name through `TowerText` / `WatchmanTowerText` (decision #78), as other phone screens do.
- **Open PR** on a merge-is-yours card opens `pr_url`. The hub builds it from gh's `pr.URL` when it reads the PR (`watchmanact` → `db.OwnerMergeCard.PRURL`). The Kit keeps only an http(s) URL with a host, and the button is hidden without one. The feed never reads GitHub itself.

### Writers and races

| Data | Writers | Who wins |
|---|---|---|
| `watchman_arming` | owner (Mac, CLI, phone), orchestrator (`armed_by = 'orchestrator'`) | one transaction each; last commit wins |
| goal + criteria | owner, goal chat, orchestrator, judge | `Revision` CAS; `set_goal` re-reads once |
| instructions / procedure | Project setup, Settings, orchestrator, coach accept | `SwapWorkbenchInstructionTx(before, …)` |
| board columns | Project setup, orchestrator | `ReplaceBoardColumnsIf(before, …)` |
| project Watchman settings | Project setup, setup card, CLI, hand-over, orchestrator | last write wins. The read, `IsLoosening` and the write share one transaction, so a tightening never becomes a loosening. A loosening, or the default with no row, is a Confirm card |
| hard limits | owner, CLI, orchestrator (add only) | `UNIQUE (kind, pattern)`; an existing limit gets no undo |
| an open ask | owner, twin, `answer_ask` | `status = 'open'` CAS; the winner writes `orchestrator_answers` (00226) in the same transaction |
| `orchestrator_now` | the daemon sweep, Refresh | one upsert; the later build wins |
| chat turns | Mac, phone | compose turn lock; the second is `turn_running` |
| an action's apply | chat tool, Confirm tap, feed undo | the conversation's apply lock; settling needs both locks |

**Undo.** Every setup edit carries an undo row (`orchestrator_undo`) with a compare-and-set: "Changed since · undo not applied".
- **Tools whose functions commit on their own** (`hand_over`, `take_back`, `set_goal`, `add_hard_limit`) **act first and mark `undone_at` after**, so a crash never marks undone a change that still stands.
- **Take-back undo** lives 38 s (`db.WatchmanTakebackKeep`).
- **A setting undo carries its change** `{key, from, value}` inside its own args (`undoArgs.Setting`, filled by Watchtower, not the model). So the Confirm hash covers the change the phone shows, even after the undone row has left the record window.

### Failures

- **Process dies mid-call**: the row is left `executing`. The daemon sweep (`SettleInterrupted`) settles it as "interrupted — result unknown" only when both the turn lock and the apply lock are free. It has no Try again; the line shows the current state (for a start, the sessions started since).
- **A held answer**: `askanswer` holds the line in the answering process, which ends with the turn. So `answer_ask` queues it as a session message, and the daemon delivers it.
- **`SyncArming` fails after commit**: the arming stands; the line shows the warning.
- **Now build fails**: the old body is kept, with `error`/`error_at`. "Dirty" is computed from events newer than `built_at`, so a restart loses nothing. The phone gets that test as the chat record's `now.stale` (`orchestrator.NowStale`), with `now.trigger` for its header. Background AI paused → no rebuild; Refresh still works.
- **Phone tap older than 10 minutes** (`watchmanActMaxAge`): `expired`, nothing written. A stored `orchestrator.*` outcome carries no project data.
- **Workbench deleted**: its rows go. **Workbenches merged**: the target keeps its chat, and the other chat moves only when the target has none.
- **Retention**: messages and `orchestrator_turns` older than 14 days are deleted (compared with `julianday`, so a fractional-second key is never pruned before its message; survivors of a deleted parent become roots, and `chat_conversations.tail_floor` (00243) marks them roots on purpose rather than an older binary's unlinked tail); Clear keeps the action rows (shown as "Earlier actions (chat cleared)").

### Contracts

WATCHMAN-04 (the orchestrator arms only in an owner's turn; the first hand-over turns learning on inside `HandOver`), AGENT-04 (the closed `orchestrator` set), AGENT-07 (seed-only trust, the phone's `orchestrator.confirm`, undo/clear need the signed Desktop over the socket), WATCHMAN-01's limit text, the FEAT-03 note. See `docs/inventory/{watchman,agent-actions,features}.md`.

### v1 limits

- On the phone the setup is read-only except who merges, who approves and the goal. Coach Accept/Decline and OK/Correct… are Mac-only: the phone shows "Decide on the Mac", or "Decide on your tower" when the tower is not a Mac.
- A poisoned session text can still steer the chat to a wrong but in-scope write. It stays visible and one undo away (owner decision D1).
- `orchestrator.setup` has no Swift caller; the phone reads it as a slice.
- An interrupted call is never retried; the owner re-asks.
