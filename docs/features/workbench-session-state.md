# Workbench: what a session is doing

Agent hooks record in the database whether a session works, ended its turn or asks for a permission; the Desktop, the phone and the Stream Deck show one state from it. This note covers the hooks, the order in which their writes win, background work and the displayed states. What each state means to the owner: [the guide](../guide/features/workbench/sessions.md#session-states). Overview: [workbench.md](workbench.md).

Contract: PROJ-11 in [the inventory](../inventory/workbench.md). Specs: `docs/superpowers/specs/2026-10-03-session-agent-state-design.md`, `docs/superpowers/specs/2026-10-10-session-background-agents-design.md`.

## The hooks

- `watchtower workbench session-state --workbench N` is installed async (timeout 5 s) under eight Claude Code events (`stateHookSpecs` in `internal/devpack/workbench_settings.go`). Four are **core**: `UserPromptSubmit`, `Notification`, `PostToolUse`, `StopFailure`. The others are `SubagentStop`, `SubagentStart`, `PreToolUse`, `PostToolUseFailure`.
- Only the core four gate the Stop hook's state write and the run mark (`HasCoreStateHooks`), so a folder with an older setup keeps recording. `integrate status` reports `state_hooks` only with all eight, and the Desktop then offers Repair.
- The **Stop** state is not a hook of its own. Claude Code runs an event's hooks in parallel, and only the process that decides the drift block knows that the turn really ended. So `workbench check --stop-hook` writes `waiting` after its decision, and writes nothing when it blocks.
- Without `WATCHTOWER_TERMINAL_SESSION_ID` the hooks do nothing. They write only workbench N's row whose stored session id equals the payload's, so a nested `claude -p` that inherited the variable never moves it.
- They never print to stdout (the agent would read it), always exit 0 and recover panics. A failure is one stderr line.
- Codex hooks are synchronous and have no `PostToolUseFailure`; other agents report in their own way. See [adding-a-harness.md](adding-a-harness.md) and [workbench-codex.md](workbench-codex.md).

## What is stored

Columns of `terminal_sessions`. Go writes them; the Desktop only reads, except that **Start fresh** clears them.

| Column | Meaning |
|---|---|
| `agent_state`, `agent_state_at` | `working`, `waiting` or `approval`, and the event time; NULL state with a time is the **run mark** |
| `agent_failed_at`, `agent_error` | the StopFailure that set the state, and its error type |
| `finished_at`, `finish_summary` | `finish_session` ([workbench-session-report.md](workbench-session-report.md)) |
| `agent_turn_end`, `agent_tool_run` | the turn order, below |
| `agent_background`, `agent_background_shells`, `agent_background_at` | background agents and shells, below |
| `agent_turns` | open turns of subagents and teammates; only the hooks read it |

- **Writes:** `db.SetTerminalAgentState`, one guarded `UPDATE`. An event not later than the stored time writes nothing, and an unchanged state is not written again.
- **Locks:** an async hook waits 2 s for the write lock and retries once, all its writes inside 4.5 s (`stateHookBudget`), the state first. The sync Stop hook waits 1 s, so it never holds up the owner's turn end.

## Which event gives which state

- `UserPromptSubmit`: `working`. `Notification`: `permission_prompt` and `elicitation_dialog` give `approval`, `idle_prompt` gives `waiting`, others nothing.
- Main-thread `PreToolUse`: `working`, never over `approval`. Main-thread `PostToolUse`: `working` from any state. Both are needed because a turn may start with no prompt event (a teammate's message, a wakeup) and then sit in one long tool.
- A subagent's `PostToolUse` ends only `approval`. A subagent's `PreToolUse` writes nothing.
- `StopFailure`: `waiting` with the error. A plain `waiting` never clears an error; only `working`, `approval` or a new run does.
- `PostToolUseFailure` counts as `PostToolUse`, except when the owner interrupted the tool: no Stop follows, so on the main thread it writes `waiting`.
- `SessionStart` with `startup` or `resume` is a new run: it clears the state and stamps the run mark. `compact` keeps the run.
- A change into `working` clears `finished_at` and the background counts. A `working` over `working` clears `finished_at` only for a new prompt, so `finish_session`'s own tool result does not undo it.

## Turn order

An async tool hook may start after the sync Stop hook of the same turn. So a turn's Stop and its main-thread tool hooks are ordered by the transcript, not by time.

- The Stop hook stores the transcript's size as `agent_turn_end`, before the drift check and again with its `waiting`.
- A main-thread tool hook finds its `tool_use_id` in the transcript (`toolCallTurn`, `cmd/workbench_turn_order.go`, at most 16 MiB each way). A call before the turn end writes nothing, and the write lands only while the turn end it read still holds.
- The Stop's `waiting` wins over a `working` that came from a tool (`agent_tool_run`) even when that one has a later stamp.
- **An owner's interrupt ends the turn too.** Its `waiting` stores the end of the interrupted turn in the same `UPDATE`, read from the transcript (`interruptedTurnEnd`), never from the file size: the next prompt may already be there.
- A call the transcript cannot place falls back to time order. Prompts, notices and subagent results always use time order.
- `/clear` and a fork change the transcript, so they drop the turn order.

## Background agents and shells

A turn can be over while subagents or background commands still run. That is not a stored state: it is `waiting` plus counts.

- **Who may start a count: only the Stop hook.** It counts `background_tasks` of type `subagent` and `workflow` whose turn is not closed, and teammates only while they handle a message. Entries of type `shell` are counted apart. Monitors and idle teammates count as nothing.
- `SubagentStart` and `SubagentStop` record each agent's turns in `agent_turns` (at most 256, per run). `SubagentStop` only lowers a count (`db.LowerTerminalBackground`). `SubagentStart` may raise one the Stop started, 0 included, never NULL (`db.RaiseTerminalBackground`).
- **Nested agents:** an implementer that waits for its own reviewers still counts. The parent comes from `parentAgentId` in the session's `subagents/agent-<id>.meta.json`, because no hook input names it.
- A subagent's `PostToolUse` over a count is a heartbeat: it moves only `agent_background_at`.
- `idle_prompt` over counted shells sets the agents to 0 and keeps the shells.
- **Ends on the clock:** shells stop counting 2 h after their last report (`BackgroundShellCap` in Go, `SessionBackgroundPolicy.shellCap` in Swift), because a CI wait and a dev server look the same. Agents never end on the clock. A count lowered to 0 shows for 120 s more, as the main agent is about to wake.
- **Probe:** a count with no report for 30 minutes is checked by `watchtower workbench session-probe`, which reads Claude Code's registry in `~/.claude/sessions` and never `CLAUDE_CONFIG_DIR`. `busy` and `waiting` keep it, `shell` ends only the agents, and everything else ends the count, by a compare-and-clear on the stamp it read.
- The Desktop decides when to probe (`SessionBackgroundProber`): one at a time per session, a failed probe again after 60 s. Two failures show the count as over without a write, until a new report.

## The displayed state

- **Order, first match wins:** needs approval, error, working, agents working (shells included), ready to check, finished, waiting for you, spec review, idle, running, not running. An idle session, or a finished one with no ask, that has live sub-sessions shows **Sub-sessions working**.
- **Dual path:** Go `sessionstate.Resolve` (phone, tower, session tools) and Swift `SessionAgentStatus.effective`, pinned by the shared fixture `internal/sessionstate/testdata/status_cases.json`. Change both.
- **Never an old run's state:** a stored hook state counts only when the session is live and `agent_state_at` is not before the run's start. Finished, open asks and spec review are not tied to a run and show as a ring when the session is not live.
- The idle state is called **Idle** on screen and `stopped` in code, on the wire and in fixtures. Keep the id.
- Ready to check means that all open asks are checks or reviews; one open question makes it Waiting for you.
- `SessionStatePresentation` is the one place for colour, glyph and caption.
- `SessionAgentStateCenter` belongs to the app state, so it runs with the window closed. It polls once a second while an agent session is live, since database observation does not see another process's writes, and publishes only changes. It also reads on app activation, when the tab appears and after an answer to an ask.

## Notices

- `SessionAgentNoticePolicy` posts for needs approval, error, idle and finished, each once per state stamp, only with the app inactive and only for a state of the current run. Waiting on an ask posts nothing: the ask's own notice did.
- Background agents hold the idle notice back until they end. Shells do not: the notice comes at the Stop, and their end is no second notice.
- The identifier is `workbench-session-<id>`, so a newer state replaces the notice; working again or not live removes it. A click opens the session (`WorkbenchesViewModel.reveal`) and never starts a stopped one.

## The conversation follows `/clear`

- `/clear`, a compaction or a resume into another conversation gives Claude Code a new session id. Every agent process gets `WATCHTOWER_TERMINAL_SESSION_ID=<row id>` (a dual path: Swift `TerminalLaunch.sessionRowEnv`, Go `terminalSessionEnv`), and the `SessionStart` hook (`workbench brief`) stores the new id on the row (`db.SwitchTerminalAgentSessionID`).
- It acts on `clear`, `compact`, `resume` and `fork`, never on `startup`: the launch id is stored already, and a nested headless agent inherits the variable.
- Every relaunch reads the row again, so it resumes the last conversation. A failure is one stderr line and the brief prints as usual.

## Limits

- Esc or Ctrl+C while no tool runs fires no hook, so a Claude row reads Working until the idle notice or the next prompt.
- One state for the whole session: when a parallel tool or a subagent's tool ends while another permission dialog is open, Needs approval clears early.
- A subagent is known only by `agent_id` in the hook input. Without it the event counts as the main agent's.
- After a Stop that another Stop hook blocked (the owner's own, or the ask guard), the row reads Idle until the next tool starts.
- A nested `claude --resume` that the agent runs from its shell inherits the row id and reports `resume`, as the in-session picker does, so the row moves to that conversation. Only a nested `startup` is told apart.
- The Stop hook checks the folder's settings file for the state hooks (`devpack.HasCoreStateHooks`), not the hooks the running session loaded. So a repair in the middle of a session takes full effect only after a restart.
- A folder without the state hooks shows no state until Repair.

## Tests

`cmd/workbench_session_state_tooluse_test.go`, `cmd/workbench_turn_order_test.go`, `internal/db/terminal_sessions_test.go`, `internal/devpack/workbench_state_hooks_test.go` and the `TestProj11_…` / `testProj11_…` guards. Captured hook inputs are in `cmd/testdata` (`stop_background_tasks.json`, `stopfailure_rate_limit.json`).
