# Agent bus

How the agents of one workbench find each other, share notes, say what they work on, and wake each other. `list_sessions` is the directory, `post_to_channel` and `read_channel` are the channels, `claim` marks work as taken, and a message to a stopped session makes the daemon resume it when the rules allow. Nothing crosses from one workbench to another.

Spec: `docs/superpowers/specs/2026-12-13-agent-bus-design.md`. Contracts: PROJ-23 and PROJ-26 in `docs/inventory/workbench.md`, DEV-06 in `docs/inventory/dev-surface.md`. For the user: [agents together](../guide/features/workbench/agents-together.md).

## Data

| Table | Holds | Rule |
|---|---|---|
| `channel_posts` | Posts | The daemon prunes those older than 30 days (`agentbus.RetentionDays`) |
| `channel_cursors` | The last post each session read, per channel | An upsert keeps the larger id, so two reads of one session at once never bring a read post back |
| `watchman_channel_cursors` | The same for a goal's Watchman chat | Keyed by goal and channel |
| `session_claims` | One holder per key and workbench | Primary key `(workbench_id, key)` |
| `session_wakes` | Each wake: `waking`, `resumed` or `failed`, with its reason and the message that caused it | A partial unique index allows one `waking` row per session |
| `workbench_bus_settings` | The owner's wake switch | No row means on |
| `session_messages.notice` | 1 for the deliverer's own notices to a sender | A notice never wakes anyone and expires after 7 days with no run. A child's finish or failure line wakes and never expires |
| `terminal_sessions.launch_gen` | The launch counter (below) | |

`workbench merge` moves all tables keyed by workbench (`TestMergeCoversEveryWorkbenchKeyedTable`). When both workbenches hold the same claim key, the receiving one's claim wins; the wake switch `off` wins over `on`.

## Directory

`list_sessions` (`internal/tools/workbench_sessions.go`) returns the live agent sessions. `include_stopped: true` adds the stopped ones of the last 30 days, with `target_id`, `target_text`, `branch`, `last_summary` (500 runes), `last_active_at`, `claims` and `wakeable`. `query` is a text search over the title, target, branch, summary and claim keys.

- The default list of live sessions has no limit. With `include_stopped` the live and starting sessions come first, then `limit` (50 by default, 200 at most) cuts, so a stopped session never pushes out a running one.
- The order uses `agent_state_at`, which hooks write, not `last_active_at`, which a resume changes. So a failed wake does not lift a session up the list.

## Channels

`internal/agentbus/channels.go`; tools in `internal/tools/workbench_channels.go`; CLI `watchtower workbench channel post|read`.

- A channel exists by its name: `bench`, `target:<id>` of a target in this workbench, `group:<name>` (1–40 of `a-z0-9-`). Any other name is `unknown_channel`.
- A session's home channels are `bench`, its target and that target's ancestors, and each group it posted to or read.
- **Post.** At most 4,000 runes. Control characters are removed and forged headers are quoted. A post is applied at once and audited. It is never typed into a terminal (PROJ-26).
- **Read.** Without `channel` it returns the unread posts of the home channels and the list of groups, oldest first, each marked as written by another agent and not by the owner. The read moves the cursor, unless `since_id` is given. `limit` is 1–100 (30 by default); `more: true` says there is more.
- **Hint.** The SessionStart brief and the `finish_session` result carry one line of unread counts, never post text, at most 200 runes. A failed count drops the line only. So does a SessionStart whose source is not `startup`, `resume` or `compact`.
- **After a merge** the cursors of moved sessions are put back below the other workbench's first post (`rewindChannelCursors`), so some read posts can come back once. A session's first read of a channel writes no cursor when a merge put older posts in between, so those stay unread.

**Watchman** (`internal/agentbus/watchman.go`) is not a session. Its `read_goal_channel` reads `bench` and the channels of its goal's target and the targets under it, with its own cursors. A cursor moves only in the chat's own running turn and only without `since_id`; posts of a broken turn are read again with `since_id`. `watchman_channel_post` writes only to a target under the goal, and readers see "from Watchman". A post is a note: only sessions on that target or under it get the hint. A command to a session is `message_session`.

## Claims

`internal/agentbus/claims.go`; tool `claim`; CLI `watchtower workbench claim take|release|list`.

- A key is 1–120 runes, compared in one case; a note is at most 300. A held key is refused `held_by` with the holder, the time and the note. Taking one's own key again does nothing; releasing another's is `not_yours`.
- A claim ends with `finish_session`, with the holder's row, or in the daemon's sweep each minute: the holder has no live run and its last activity is older than 24 h (`StaleAfter`).
- A `merge:` claim, taken before a merge into an umbrella branch, ends sooner: no live run, and both the claim and the activity older than 10 min (`MergeStaleAfter`). A session that lost it and merges later meets git's own refusal on the moved branch.
- Each delete checks key, holder, time and staleness in one statement, so a claim taken again is spared. A holder launched within the last minute (`launchGrace`) is spared too, because its run may be newer than the list of live runs. When that list cannot be read, the sweep does nothing.
- The printed list escapes invisible characters in keys and never deletes them, so a key can be copied into `release`.

## Messages

`internal/sessionmsg` sends, `internal/sessionmsg/delivery` is the daemon's deliverer (one per daemon), `internal/agentbus/wake.go` holds the rules, `internal/sessionstart/resume.go` does the resume.

**Send.** `send_to_session` and `workbench message send` also queue for a stopped session. The answer is `delivering` (it runs), `waking` (it will be resumed) or `waiting_for_next_run` with the reason. Refused: `self`, `not_same_workbench`, `not_found`, `folder_gone`. The owner's chat and a goal chat's line never wake: they are refused `not_running`, and a queued one fails so when its receiver stops.

**To a running session.** The line goes through the line gate, at most once. When the run has its own input channel, a peer's message, a finish or failure line and the deliverer's own notice go there and nothing is typed, so the owner's draft does not hold them. The owner's chat line, every line of a goal chat and any other kind are always pasted (`goesNative`; [workbench-native-delivery.md](workbench-native-delivery.md)).

- One goroutine per recipient: a slow session does not hold the others, and the order for one recipient stays.
- A line the channel took but could not confirm ends `unknown` and is never sent again, also after a restart. The sender is told that it may have arrived.
- A refusal before any byte was written falls back to the paste in the same call, for 10 s. Later the route is off for that run and the next attempt pastes.
- When the send never reached the host, or the host holds it, the row goes back to the queue with no failure line. When the run ended during the send, a finish line goes back and any other message fails `not_running`.

**To a stopped session.** A message past 7 days fails `expired`. A message or a finish line wakes when `Wakeable` says yes. Otherwise it waits, and the sender gets one line with the reason; the mark and the line are one write, so it is said once. Several messages for one receiver cause one wake.

## When a session may be woken

`agentbus.Wakeable` needs all of this. The reason it returns is what the sender sees.

- The row exists, is not being deleted and belongs to a workbench. Its folder is on disk; a gone folder fails the message `folder_gone`.
- The workbench's switch is on.
- The agent's `Wake` capability is on. Today only Claude Code has it. A resumed Codex run fires SessionStart only with its first prompt, so nobody would open the line gate for the message; it waits for a run the owner opens. An unknown kind is never launched.
- It has run before (below).
- A finished session is woken only by its parent.
- Its target is not done, dismissed or archived.
- No other session of the same chain of Watchman's restarts runs or starts (`replacedRule`): they share a worktree.
- Under an armed Watchman target, fewer than `parallel_sessions` others run (`targetRule`). A sub-session takes no place.
- No failed wake of it in the last hour, at most 3 wakes per session per hour and 30 per workbench per day. Failed wakes count.

**It has run** (`db.TerminalRanSQL`) means `agent_transcript_path` is set or `agent_turns` has a `since`. Without the mark a wake would race the first launch, or start a run that nothing is ever typed into.

- A session in a folder without the state hooks never gets the mark, so it needs a resume by hand.
- `/clear`, a compact and a fork keep the mark (`SwitchTerminalAgentSessionID`). The Desktop's Start fresh drops it, and its undo puts it back. A failed launch does not touch it.

**Checks right before the launch:**

- **Background AI consent** (BGAI-01). A wake starts a run that nobody asked for. While AI is paused nothing launches and no wake is counted; the message waits with that reason. `HeldByConsent` is shared with `list_sessions` and `send_to_session`, so all three agree. The woken agent gets `WATCHTOWER_AI_ORIGIN=background` and `WATCHTOWER_AI_ADMITTED=wake:<id>`.
- **Stop grace.** A session is not woken for 30 s (`WakeStopGrace`) after its run ended, and nobody is for 30 s after the daemon starts. This only saves a useless launch: the owner may be deleting the session.
- The consent, the switch and the Watchman rules are read again under the locks, with the runs the host lists then.

## The wake and its outcomes

The deliverer holds the workbench folders lock (a running merge delays the wake), opens a `waking` row and calls `sessionstart.(*Port).Resume`. The woken session's first message says that it woke the session and when.

| Outcome | What is written |
|---|---|
| Resumed | `resumed`; the message goes on a later tick, through the gate |
| The launch failed | `failed` with the error; the sender is told; the message stays queued; the cooldown is one hour. A finished child stays finished |
| Somebody else launched it first (`ErrWakeRaced`) | The wake row is dropped, nothing is counted |
| The conversation changed or the row is being deleted (`ErrWakeReplaced`) | The same; the message is decided again |
| The switch went off (`ErrWakeOff`) | The same; the message waits |
| The session host is too old to guard a row | Nothing starts; the message waits until the app restarts its host |
| The daemon died during a wake | At the next start the row is `resumed` if the session runs, else `failed` with `unknown_after_restart` |
| A later wake finds an older `waking` row still open | That row is settled as `stale_open_wake`; it is never launched again |

- **Two launches at once.** Go's reopens (a wake, the phone, `workbench session resume`) take a file lock per row ([files-outside-db.md](files-outside-db.md)). The Desktop takes no file lock; the host refuses a second run of a row (`sessionhost.ErrorRowRunning`).
- **Delete and wake.** When the Undo window ends, the Desktop writes `delete_requested_at`, stops every run of the row, then queues the clean-up. A later delete, an Undo or the quit does not cancel that stop. After the mark no wake may start, and a wake that was already on its way reads the row again and stops its own run. When it cannot confirm that the run ended, the wake is `failed`, so the cooldown holds. A row whose runs cannot be stopped stays marked until the next launch's clean-up. A wake during the window of a delete that is then undone leaves the session running; that is accepted.

## Launch generation

Each real launch raises `terminal_sessions.launch_gen` in the statement or transaction that reads the conversation id. So a slow writer can tell that somebody launched the row after it. An open that only focuses a live pane does not raise it.

**Start fresh** in the Desktop uses it. Its undo writes the old conversation back only if the row, the fresh conversation and the generation are still its own. When a wake won the row, the retry stops that run only while it still holds the generation (`stillOwns`), then takes the row back with a write bound to it (`reclaimFreshConversation`). For an agent with `caps.prepares_session` it then asks `launch-args` again, because those arguments depend on the row's conversation.

- A row that cannot be read, files that cannot be made, or a run that ended without its mark: no launch or no agent, the undo runs, and the pane says why.
- When the row cannot be read before the other run is stopped, that run goes on and its pane is shown.
- A launch that lost its connection is looked up in the host by its run token. Found: the pane continues with it. Not found: the undo, unless the row has a new run mark (`testALostStartFreshWhoseRunMarkedItselfUndoesNothing`).
- The undo is tried once. If its write fails the pane says so (`testAnUndoThatFailsIsSaidInThePane`).

## The owner's switch and log

- `watchtower workbench wakes on|off --workbench N` is the owner's: it is refused under an agent. Off stops new wakes; a run already launched goes on.
- `watchtower workbench wakes list --workbench N [--json]` shows the last 7 days: outcome, reason and cause (`null` when unknown).
- `watchtower workbench session resume --session S --json` runs the wake path by hand.

There is no switch in the app. The workbench skill tells agents that the switch is the owner's.

## Limits

- Quitting the app, or a crash, while a Start fresh retry waits loses the undo. The next run of the row repairs it.
- Between `stillOwns` and the stop there is a small window in which another launch can lose its run.
- A Codex row opened while its pane is exiting can resume the conversation from before Start fresh once. Claude repairs its row at SessionStart.
