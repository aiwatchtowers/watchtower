# Watchman goal chat: control and talk to the sessions of its tree — design

**Target:** #2986. **Status:** design, waiting for the owner's approval (one ask with the decisions below).

## Problem

The owner hands a root session with sub-sessions to Watchman and talks to it in the goal's chat
(surface `watchman`, context `watchman_goal`/<target>). Today that chat has three proposal tools
(`watchman_goal_set`, `watchman_instruction_set`, `watchman_agent_line`, all `AlwaysAsk`, AGENT-04 since
ask #2332). Asked to "close and clean up T1, T4 and the research session, leave T2 and T3 alone", Watchman
could only file cards against the root session, and the owner approved each one by hand (screenshot on #2985).

Goal: in that chat Watchman sees the session tree, writes to any session in it, and stops / restarts it,
without a card per action, inside the tree only.

## The idea in one line

Reuse the orchestrator's existing session tools (`stop_session`, `restart_session`, `message_session`,
`get_agent_session`; `internal/orchestrator/tools_sessions.go`) on the `watchman` surface, with the scope
narrowed from "the whole workbench" to "the goal's session tree", and seed them `execute` on that surface,
like the orchestrator's own rows (00225). No new tool bodies.

## The session tree

The tree of a goal chat (target T) is:

1. the armed sessions under T's subtree — exactly what `db.WatchmanGoalSessionsTx` returns today, and
2. every live descendant of those sessions over `terminal_sessions.parent_session_id`, whatever target it
   carries (sub-sessions often carry their own sub-target or none).

One new query, `db.GoalSessionTreeTx(tx, targetID)` (a recursive CTE from the armed roots), answers it.
It is used twice: in the compose data block (what Watchman sees) and in the scope check (what it may touch).

Watchman sees the tree in its data block, fenced like the rest of its data, one line per session:
`#433 [running] parent #424 · target #2990 · "T4 Ollama" · last turn 12 min ago`. Bounded to 30 lines
(a root holds at most 6 live sub-sessions, 3 levels deep, so 30 is far above a real tree). So there is no
`list_sessions` tool: the list is already in the prompt, refreshed every turn.

## Tools on the `watchman` surface

| Tool | Body | Mode (proposed default) | Undo |
|---|---|---|---|
| `get_agent_session` | existing read (`internal/tuning/tools_read.go`) | read | — |
| `message_session` | orchestrator `messageSessionTool` (queues a line via `sessionmsg`) | **execute** | none (a line once typed is typed) |
| `stop_session` | orchestrator `stopSessionTool` | **execute** | `restart_session` brings it back |
| `restart_session` | orchestrator `restartSessionTool` | **execute** | `stop_session` |
| the three `watchman_*` tools | unchanged | card (`AlwaysAsk`) | unchanged |

Optional (decision 2 in the ask):

- `close_session` — stop + clean up (worktree, branch, processes) + drop the row: the phone's existing close
  (`internal/hub/actions/handlers/session_close.go` → `sessioncleanup.ApplyClose`). It runs where the phone's
  does, in the daemon, so the chat child hands it over the tower socket. Without it, "close and clean up" =
  `stop_session` now, and the daemon's hourly auto cleanup removes the worktree of a finished/quiet stopped
  session later (`sessioncleanup.AutoRun`). Cleanup never removes unmerged work: what it would lose it keeps,
  same as the phone.
- `start_project_session`, `answer_ask` — left out by default: starting new work and answering asks are
  the orchestrator's job, not the goal chat's. Say so if you want them.

"Execute" means: the action runs at once in the turn, the row is recorded `applied`/`failed` and shows in
the chat as a done card with its result line. The Settings → Assistant tools page gets a `Watchman chat`
toggle per tool by itself (`TrustSurfaces`), so the owner can turn any of them back to a card.

## Rules the reused tools keep

- **Owner's turn only.** Like the orchestrator chat: a write runs only inside a turn the owner started in
  that chat (`Binding.TurnGate`). The Mac turn passes `--turn-origin mac`; an iPhone turn passes
  `--turn-origin phone` with the pairing's grants (`ToolGrants`: message/stop need Typing, restart needs
  StartSessions + Typing). A phone turn older than 10 minutes only reads. Same rules, same code as the
  orchestrator (`orchestrator.ParseAccess`).
- **Scope = the tree**, checked at execute and again under the apply lock (the session may have left the
  tree in between: finished and rearmed elsewhere, its root disarmed). A session outside the tree:
  "session #N is not in this goal's sessions".
- **Hard limits** (`checkHardLimit`: main ref, outward sends) apply to `message_session` as on the console.
- `NoRetry` stays: a failed stop/restart/message is never replayed by Retry.

## Writers of the same data, and who wins

| Data | Writers | Race |
|---|---|---|
| a session's run (stop/restart) | goal chat, orchestrator chat, owner on Mac (Stop button), owner on iPhone (close), the session itself (finish) | the per-conversation apply lock serializes one chat; across writers the session host decides: the first stop wins, a second one is a no-op "already stopped"; a restart of a session the owner just closed finds no row → "not found" |
| lines queued to a session | goal chat, orchestrator chat, owner typing, other agents (`send_to_session`), Watchman's own `watchman_agent_line` | queue order; nothing overwrites |
| the tree itself | owner arms/disarms, sessions start sub-sessions, cleanup drops rows | the scope is re-read under the apply lock; the last state wins |

## Failures

- **Host gone mid-stop/restart.** The row is `executing`; the settle sweep (`SettleInterrupted`) fails it
  at the next turn and in the daemon — today it covers only `orchestrator` rows, it is extended to
  `watchman_goal` rows (context id = target, not workbench). Test.
- **Restart failed half-way** (stopped, start failed). The row records `failed` with the reason; the session
  stays stopped and shows so in the tree; Watchman sees it next turn. Test with a failing `Start`.
- **Phone turn too old / without grants.** Reads only; the write is refused with the access note. Test.
- **The app restarts during a turn.** Same as the orchestrator: the turn lock dies with the child, the row
  settles failed. Test.

## Mac and iPhone

The card is shared (`WatchtowerChat/…/AgentActionCard.swift`) — no new screen. Only: titles for the four
tools in `ActionToolCatalog` (Mac) and `inboxfeed/approvaltext.go` (phone), and the result line
(`result_json.line`, e.g. "Stopped #433") under a done card, as the console feed already shows. The hub
passes the iPhone turn's origin and grants for `watchman_goal` like it does for `orchestrator`.

## Guard tests this touches

| Guard | Fails? | Fix |
|---|---|---|
| `TestNarrowSurfaces_Pinned` (AGENT-04) | yes | add the new names to the watchman row — **needs your approval (this ask)** |
| `TestWatchmanChat_MountsOnlyItsThreeTools` (AGENT-04) | yes | becomes an exact-set test like `TestAgent04_OrchestratorMountsExactlyTheSpecSet`: the 3 proposals stay `AlwaysAsk`, the new ones need an owner turn |
| `TestOrchestratorRunner_HubTurnIsNeverMac` tail | yes | the watchman argv now carries the phone origin and grants |
| `TestRetryAction_NoRetryNamesTheToolsChat` | behaviour | the "ask Watchman again" note is chosen by the row's surface, not the tool's |
| `TestWATCHMAN04_OrchestratorToolsNotOnSessionMCP` | no | the tools' surfaces become exactly `{orchestrator, watchman}` |
| `TestAgent07_OrchestratorTrustIsSeedOnly` | no | new seed is migration 00233; AGENT-07 gets an amendment |
| `TestOrchestratorTools_SeedEqualsWriteTools`, `…EveryWriteToolHasAGrant` | no | `WriteTools`/`ToolGrants` unchanged |
| `TestWatchmanChat_NoArmDisarmTool`, compose fence tests | no | new tools are mounted from `cmd/`, not `ChatTools`; the tree is a new fenced, bounded field |
| `TestOrchestratorTools_ResultsFenced` | no | the fence is extended to `watchman` (+ a test) |
| schema goldens | no | data-only migration |

Inventory text that changes: AGENT-04 (watchman row), AGENT-07 (00233 seed), WATCHMAN-04 ("nothing acts
on a session that is not armed" → the goal chat acts, in an owner's turn, on its tree: armed roots and their
sub-sessions).

## Decisions

See `## Decisions` in `2026-12-13-watchman-chat-session-control.md` (the one copy; the owner's later answer is ask #2543, decision #141).
