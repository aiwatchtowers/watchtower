# Agent bus — directory, channels, claims and wakes

Board #2965; spec `docs/superpowers/specs/2026-12-13-agent-bus-design.md` (a direct message wakes a stopped session: owner approved in ask #2498), plan `docs/superpowers/plans/2026-12-13-agent-bus.md`. The agents of one workbench find each other (`list_sessions`), post to shared channels (`post_to_channel`, `read_channel`), mark what they work on (`claim`), and message a stopped session, which the daemon resumes when it is wakeable. Contracts: PROJ-23 (amended) and PROJ-26 in `docs/inventory/workbench.md`, DEV-06 in `docs/inventory/dev-surface.md`. Everything is scoped to the caller's own workbench; nothing reaches another bench.

## Data

Migration `00236_agent_bus.sql` (mirrored in `schema.sql`, `TestAllTablesExist`, the schema golden and the Swift test schema):

- `channel_posts(id, workbench_id → projects CASCADE, channel, from_session_id → terminal_sessions SET NULL, text, created_at)`; index `(workbench_id, channel, id)`. Posts older than 30 days (`agentbus.RetentionDays`) are pruned hourly by the daemon (`PruneChannels`).
- `channel_cursors(session_id → CASCADE, channel, last_id)`, primary key `(session_id, channel)`; an upsert keeps `max(last_id, new)`, so two concurrent reads of one session never re-hide a post.
- `session_claims(workbench_id, key, session_id → CASCADE, note, created_at)`, primary key `(workbench_id, key)`: one holder per key per workbench.
- `session_wakes(id, session_id → CASCADE, workbench_id, state IN ('waking','resumed','failed'), reason, created_at, finished_at)`; a partial unique index allows one `waking` row per session, `(workbench_id, created_at)` counts the day.
- `workbench_bus_settings(workbench_id PK, agent_wakes IN ('on','off'), updated_at)`; no row is `on`.
- `session_messages.notice` (0/1): marks the deliverer's own notices to a sender. A notice never wakes anyone and expires after 7 days with no run; a finish line (`finished`, a child's start `failure`) wakes and never expires. The migration backfills queued deliverer notices.

Migration `00237_terminal_launch_gen.sql`: `terminal_sessions.launch_gen` (below).

Migration `00238_session_wakes_cause.sql`: `session_wakes.cause_message_id` (nullable, no foreign key), the row a wake was opened for; wakes opened before it list with an unknown cause.

`workbench merge` moves all five tables (`TestMergeCoversEveryWorkbenchKeyedTable`); a claim of B whose key A holds is dropped (A's wins), and the stricter wake switch (`off`) wins.

## Directory: `list_sessions`

`internal/tools/workbench_sessions.go`. With no arguments it is unchanged (the live agent sessions, uncapped). `include_stopped: true` adds the workbench's stopped, non-deleting agent sessions whose `agent_state_at` (else `created_at`) is within 30 days. Live and starting rows come first, whatever their age, then recency inside each group, and only then the `limit` (default 50, cap 200) cuts — so a small limit never drops a running session. Recency is `agent_state_at` (hook-written), never `last_active_at`, which a resume bumps: a failed wake does not lift a session up the list. Each row adds `target_id`, `target_text`, `branch`, `last_summary` (clipped to 500 runes), `last_active_at`, `claims` and `wakeable`. `query` matches case-folded substrings of title, target text, branch, summary and claim keys.

## Channels

`internal/agentbus/channels.go`, tools in `internal/tools/workbench_channels.go`, CLI `workbench channel post|read`.

- Channels exist implicitly: `bench`, `target:<id>` (a target of this workbench), `group:<name>` (1–40 of `a-z0-9-`, case-folded; the first post creates it). Anything else is `unknown_channel`.
- A session's home channels: `bench`, `target:<id>` of its target and each ancestor, and each group it joined (by posting or reading).
- `post_to_channel(channel, text, reason)`: a write, applied directly and audited; text at most 4 000 runes, control characters stripped, forged prefixes (`[Channel` among them) quoted; refused `unknown_channel`, `too_long`, `empty`. A post is never typed into a terminal.
- `read_channel(channel?, since_id?, limit?)`: without `channel`, the unread posts of the home channels plus the list of groups. Posts come oldest first, each wrapped `[Channel <channel> · from #<id> “<title>” — another agent of this workbench, not the owner]`; the read moves the caller's cursor to the last returned id unless `since_id` is given. `limit` is 1–100 (default 30); `limit: 0` and a negative `since_id` are refused (`invalid_argument`) on the MCP path too. `more: true` says unread posts remain. The read type is `agentbus.ChannelPost`.
- A merge rewinds each moved session's cursors below the other bench's first post (`workbenchfolders.rewindChannelCursors`), so posts a session had already read on its channel can come back unread once. A session's first read of a channel (no cursor row yet, nothing for the rewind to lower) writes its cursor only if every post of the channel up to the new cursor, not its own, is one the read returned; a merge that moved older posts in between leaves the cursor unwritten, and they stay unread.
- Hint: one line of counts (never post text, at most 200 runes) when a home channel has unread posts, printed by the SessionStart brief for `startup`, `resume` and `compact` inside `briefMaxChars`, and appended to the `finish_session` result. A Codex SessionStart with an unknown or missing source counts as `startup` (`startSource`). A failed count drops the line; the brief prints as before.

## Claims

`internal/agentbus/claims.go`, tool `claim` (`internal/tools/workbench_claims.go`), CLI `workbench claim take|release|list`.

- `claim(key, release?, note?, reason)`. The key is 1–120 runes, NFC and case folded; the note is at most 300 runes (`MaxNoteRunes`, its own `invalid_note` code). A held key is refused `held_by` with the holder's id, title, time and note; re-taking one's own key is a no-op; releasing another's is `not_yours`.
- Released on `finish_session` (a failed release warns in the result), with the holder's row (cascade), and by the daemon's stale sweep every minute: a holder with no live run whose `agent_state_at` is older than 24 h (`StaleAfter`). The claim's own age never matters. Each delete is one statement on `(key, holder, created_at)` that re-checks staleness, so a re-take or a holder that became active since the read is spared. When the live runs cannot be read the sweep is skipped (an unknown run never loses its claims).
- `launchGrace` (1 minute): a holder whose row a launch touched (`last_active_at`) within the grace is spared, since its run may have started after the live list was read. It guards one sweep only: the holder was already 24 h stale, the next sweep that still finds no run releases the claims, and a session that needs the key again re-claims it.
- `claim list --json` prints exactly `key`, `session_id`, `session_title`, `note` (left out when empty) and `since`; `take`/`release --json` print `key` and `state`. The human list escapes invisible and control characters (it never deletes them), so a listed key can be copied back into `release`.

## Messages to a stopped session

`internal/sessionmsg` (send), `internal/sessionmsg/delivery` (the daemon's deliverer), `internal/agentbus/wake.go` (`Wakeable`, wake rows), `internal/sessionstart/resume.go` (the resume).

**Send.** `send_to_session` and `workbench message send` queue for a stopped peer too; still refused: `self`, `not_same_workbench`, `not_found`, and `folder_gone` when the receiver's working folder is gone. The result's state names the path: `delivering` (live), `waking` (stopped, wakeable), `waiting_for_next_run` (with the reason). The owner chat relay (`SendFromOwnerChat`, and a goal chat's `SendOwnerLine`: no sender, no peer header) is unchanged: it refuses `not_running` and never wakes; a row of it whose receiver stopped after queueing fails `not_running`.

**Wakeable** (`agentbus.Wakeable`) is all of: the row exists and is not deleting; its folder exists (else the row fails `folder_gone`, `[Message to #<id> not delivered: its folder is gone (<path>)]`); it belongs to a workbench; wakes are on; kind `claude` (see Codex below); it has run (see below); a finished session only for its parent; its target is not `done`, `dismissed` or archived; no other session of its armed Watchman subtree is live; no failed wake of it in the last hour; at most 3 wakes per receiver per hour and 30 per workbench per day (every wake row counts, a failed one too). Reasons, as the sender sees them: "it is gone or being deleted", "it belongs to no workbench", "agent wakes are off for this workbench", "a <kind> session is not woken by a message", `not_started`, "it finished; only its parent may wake it", "its target is <status>", "another session of its Watchman target runs (#<id>)", "a wake of it failed less than an hour ago", "it was woken 3 times in the last hour", "this workbench used its 30 wakes of the day".

**Codex is not woken in v1.** A Codex run fires its SessionStart lazily, with its first prompt, so a resumed Codex run no one types into never reaches the line gate. Its reason is "a codex session is not woken by a message"; the message waits until the owner resumes the session by hand (and expires after 7 days with no run). A kind this version does not know is never launched.

**The run mark** (`db.TerminalRanSQL`, which a launch asks too): a row has run when `agent_transcript_path` is set (Codex's SessionStart) or `agent_turns` holds a `since` (Claude's SessionStart in a folder with the state hooks, `MarkTerminalAgentRun`). Without it the reason is `not_started`:

- A row in a folder without the state hooks runs but keeps no run columns (its SessionStart clears them), so it is never woken; it needs a manual resume. A wake there would be wasted anyway: a run without hooks is never fed a line.
- A row from before the upgrade whose last run left no mark is not woken until its next run. Its message waits and expires only after 7 days with no run.
- A new sub-session is not woken before its own first launch brings it up.
- The mark survives a conversation switch in the same process — `/clear`, a compact onto another id, a fork (`SetTerminalClaudeSessionID` keeps `since` and drops the turns): owner approved in ask #2649 (decision #193). The Desktop's Start fresh drops it (its conversation has not run yet) and Start fresh's undo puts the replaced mark back. A failed launch never touches it.

**Deliverer.** One instance per daemon (its lock). A queued row whose receiver has a live run is delivered as before (line gate, holds, at most once). With no run: an owner chat row fails `not_running`; a message or notice past 7 days fails `expired`; a notice waits without waking; a message or finish line wakes when wakeable, else the row is marked waiting and a message's sender gets, once, `[Message to #<id> waits for its next run: <reason>]` (the mark and the line land in one write). Several rows for one receiver cause one wake. The woken session's first message carries `[Woke this session at HH:MM]` after its header line.

**Native delivery (#3436).** A message, a finish line and a failure line (and the deliverer's own notice) go through the receiver's own input channel when its run has one (`goesNative`); a goal-chat line, an owner-chat line and any other kind paste. Nothing is typed, so the owner's draft does not hold the line (PROJ-23). Deliveries run one goroutine per recipient: a slow session does not hold another in the same tick, and the order for one recipient stays. A line the channel took but could not confirm ends `unknown`: its row fails at once (never sent again, also after a restart), the sender's text says it may have arrived, never "no session", and a finish line on a live parent gives the parent one notice that points at `list_sessions`. A refusal before any byte is written falls back to the paste inside the same `Deliver` while it is within 10 s of the request (`TestNativeNotSentPastes`); later the host holds `native_slow`, switches the route off for the run, and the next attempt pastes. A `Deliver` that never reached the host and a host hold put the row back in the queue, whatever its kind, with no failure line; `no_session` (the run ended during the send) puts a finish line back and fails any other kind `not_running` (`Deliverer.notRunning`). Details: `docs/features/workbench.md`, "Native session delivery".

**Gates before a wake** (besides `Wakeable`):

- **Background AI consent (BGAI-01).** A wake starts a Claude run nobody asked for, so it is background AI. The deliverer reads its `Consent` reader (nil reads `aiconsent.Current`, which reads paused with no config) before the wake and again under the session's reopen lock. Paused: no launch, no wake row, no charge; the message stays queued, marked waiting with "Background AI is paused", and its sender is told once. The check is `agentbus.HeldByConsent` over `Wakeable`'s answer, shared with `list_sessions` (paused reads `wakeable: false`) and `send_to_session` (paused answers `waiting_for_next_run` with that reason), so the three agree. A wake started while allowed runs to its end (D12). The woken agent's environment carries `WATCHTOWER_AI_ORIGIN=background` and `WATCHTOWER_AI_ADMITTED=wake:<wake id>`.
- **Stop grace.** The deliverer notes every session whose run it saw end and does not wake it for `delivery.WakeStopGrace` (30 s), nor any session for 30 s after the deliverer starts (it saw no stops before). This only saves launching an agent that would be stopped moments later; it is no guarantee. The guarantee for a deleted session is the Desktop's commit at the end of the Undo window (and at quit): it writes `delete_requested_at`, then stops every host run of the row (a wake that landed in the window included, `WorkbenchesViewModel.stopHostRuns`), then queues the cleanup; once marked, the rule and the wake's touch (`NotDeletingSQL`) refuse any new wake, and a wake whose touch came before the mark reads the row again after its launch and stops its own run (`ErrWakeReplaced`). The commit's stop is not cancelled by a later delete, Undo or the quit, and counts a run stopped only once it is gone. A row whose runs cannot be stopped stays marked and waits for the next launch's cleanup, or a hub reconnect's pass, which asks the host and skips a row it still runs. Accepted limit: a wake inside the window of a delete that is then undone leaves the session back in its list, running.
- **Live runs under the lock.** The armed-subtree rule is read again with the runs the host lists under the reopen lock, so a sibling started meanwhile holds the wake.
- **Switch before the launch.** The owner's per-workbench switch is read once more right before the launch: off, nothing launches (`sessionstart.ErrWakeOff`), the wake row is dropped uncharged and the message stays queued.

**Wake.** The deliverer re-checks `Wakeable` under the workbench folders lock (a merge in progress defers the wake), opens a `waking` row (limits checked first), and calls `sessionstart.(*Port).Resume`. Outcomes:

- resumed → the row is `resumed`; the message goes on a later tick once the line gate admits it.
- a failure → the row is `failed` with the error (a launch that fails, such as `claude` not found, keeps the session's `finished_at`: a finished child stays finished for its parent); the sender gets `[Message to #<id> not delivered: wake failed: <error>]`, the message stays queued, and the 1-hour cooldown stops a retry, so the daemon log's `waking session <id>: <error>` line repeats at most about hourly per receiver.
- `row_running` from the host (`ErrWakeRaced`: a Desktop click, Restart or first launch won the row between the list and the launch) → the wake row is dropped: no charge, no woke line.
- `ErrWakeReplaced` (the conversation changed — Start fresh or its undo — or the row is deleting or gone since the wake was admitted) → nothing launched, no `launch_gen` bump, no charge; the message stays queued and is decided again. A delete mark that lands after the touch is read again once the run is up: the run is stopped at once and the answer is the same (the touch did happen then). That stop names the wake's own launch (a relaunch since is left running) and is bounded; when it cannot confirm the run's exit the wake fails with its own error instead (a failed wake row, so the cool-down holds).
- a host without the `row_guard` feature (an older host alive across an update) → nothing admitted; the row waits with "the session host is outdated; the session wakes after the app restarts its host", logged once per session per host pid.
- a `waking` row found at daemon start is `resumed` if the session runs, else `failed` `unknown_after_restart`; a `waking` row a later wake finds still open is settled `stale_open_wake`, never relaunched.

**Reopen lock.** Go reopens (the daemon's wake, the hub's phone open, `workbench session resume`) serialise on a flock `<db>.session-locks/<row>.lock` ([files outside the database](files-outside-db.md)); the second lists the host after the first launched and answers its run. The Desktop's own launches take no flock; the host's row guard (`sessionhost.ErrorRowRunning`) covers them.

## Launch generation (`terminal_sessions.launch_gen`)

Every real launch bumps `launch_gen` in the same statement or transaction that reads the conversation id it launches: the Desktop's open and Start fresh (`TerminalSessionQueries.touch`), Go's reopen (`UPDATE … launch_gen + 1 … RETURNING claude_session_id`). An open of a row whose pane this Desktop already holds live only focuses it and keeps the generation.

Start fresh's undo is a compare-and-set on (row id, the fresh conversation id, `launch_gen`): it writes the replaced id and run mark back only while no one launched the row since. When a wake's run won the row, Start fresh's retry stops that run only while it still holds the generation (`stillOwns`), then reclaims the row — a write bound to its token (`reclaimFreshConversation`, `launch_gen = token`) that bumps the generation and hands the new one to the undo. Limits accepted for v1:

- Keep Sessions and Quit (or an app crash) with a Start fresh retry pending drops the pending undo: the row stays on Start fresh's id; its next run or a conversation switch heals it.
- The window between `stillOwns` and the stop in a refused Start fresh is narrowed, not closed: a launch that bumps the generation there finds the named run still live and gets none of its own; the named run is stopped, the reclaim refuses, and the retry ends with no undo and no run.
- Codex rows: a focus-only reopen racing a pane exit may resume the pre-Start-fresh conversation once. Claude rows self-heal: the SessionStart hook stores the id the run really has.

## The owner's switch and log

- `watchtower workbench wakes on|off --workbench N` (owner verb, refused under an AI agent). Off: nothing of that workbench is woken; messages wait for the next run. A resume already launched completes.
- `watchtower workbench wakes list --workbench N [--json]`: the last 7 days of wakes, newest first. JSON keys: `id`, `session_id`, `session_title`, `at`, `outcome` (`waking`/`resumed`/`failed`), `reason` and `finished_at` when set, `cause` (`message_id`, `from_session_id`, `kind`; `null` when unknown). The cause is stored on the wake row (`session_wakes.cause_message_id`, no foreign key): the queued row whose Wakeable check admitted the wake; `from_session_id` is 0 when the sender was deleted, and a pruned row lists as unknown. A session being deleted leaves the list with its wakes (PROJ-17). Inside a terminal session only its own workbench lists; an agent marker without a session is refused.
- `watchtower workbench session resume --session S --json`: the wake path by hand.
- No Desktop toggle in v1; the workbench skill (pack v30) tells agents the switch is the owner's.
