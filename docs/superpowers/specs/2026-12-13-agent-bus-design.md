# Agent directory, channels, claims and wake-up messages — design

**Target:** #2965 · **Status:** draft for review · **Date:** 2026-12-13

## 1. Why

Agents of one workbench coordinate badly today (measured in this session's recon of the transcripts and the code):

- `list_sessions` shows only *live* sessions, with id, title, folder and state — no target, branch or summary. An agent cannot find who did what or who is on a target.
- A message to a stopped session is refused (`not_running`) or, when queued, dies with `not_running`/`expired`. The parent learns that a sub-session finished only at its own next run, so controllers poll every 30 minutes (memory rule "trains as sub-sessions").
- Parallel lanes collide on shared resources (a migration number, a shared file such as `buildToolRegistry`) because nothing says "I am on it".
- Every message is pushed into a terminal, so there is no way to say something non-urgent without spending the receiver's turn.

The owner wants an address book of the workbench, a broadcast channel for non-urgent notes read at certain stages, and direct messages that poke the receiver — waking it when stopped.

## 2. Goals, non-goals, anti-goals

**Goals (v1)**
1. **Find who did what:** `list_sessions` lists stopped sessions too, with target, branch, folder, state, parent, last summary and claims, and filters by a text query.
2. **A message is never lost:** a direct message to a stopped session wakes it (resume) and is delivered; when a wake is not allowed it waits for the receiver's next run.
3. **The parent knows at once:** a sub-session's finish line wakes a stopped parent.
4. **Lanes do not collide:** `claim` takes a named resource for the session; a second claimant is refused with the holder's id.
5. **Non-urgent broadcast:** channels an agent posts to and reads by cursor; a hook line tells the agent how many unread posts wait, nothing more.

**Non-goals (v1)**
- Anything across workbenches: every read and write stays inside the caller's workbench (ask #2493).
- A Desktop or iPhone *channel reader*. In v1 the owner reads channels and claims with the CLI (`workbench channel read`, `workbench claim list`); a full channel view is a follow-up. v1 adds no new Desktop control or view: a wake is visible in the woken session's existing feed as part of the message text, and the switch that turns wakes off is a CLI verb (§4.5). A Desktop toggle comes with the channel view, after its mockup is approved.
- Owner posts in channels. Owner decisions keep going through asks.

**Anti-goals (failure even if it works)**
- Agents burning turns on each other's chatter: broadcast content is never pushed into a terminal or into context by a hook.
- A wake loop: two agents waking each other forever, or a wake storm eating the subscription limits.
- A channel post or message carrying owner authority, answering an ask or approving anything.
- A wake fighting the owner: resuming a session the owner is typing into, or resuming over a live run.

## 3. Approaches considered

**Reading the broadcast (ask #2498, owner picked A).**
- **A — read on demand + a hint line (picked).** Hooks at session start, resume and compaction, and the `finish_session` result, carry one line: `Channels: 3 unread in bench, 1 in #2850 — read_channel`. The agent decides whether to read. Cost is one line.
- B — hook injects unread posts into context. Every agent pays for every post, and it is a direct cross-session injection path. Rejected.
- C — push every post into terminals like messages. Chatter and token burn. Rejected.

**A direct message to a stopped session (ask #2498, owner picked "wake it").**
- **Wake it (picked):** the daemon resumes the session with its conversation, then delivers. Amends PROJ-23 and needs wake limits.
- Wait for the next run: keeps PROJ-23, keeps polling.
- Wake only the parent: narrower, still polling between peers.

**Registry as a new tool vs. extending `list_sessions`:** extending `list_sessions` (my call) — it is the tool agents already use, keeps the DEV-06 count, and a second listing tool would split the address book.

## 4. Design

### 4.1 Directory: `list_sessions` grows

`list_sessions(include_stopped?, query?, limit?)`:
- Default stays as today (live sessions only), so existing callers see no change in volume.
- `include_stopped: true` adds non-deleted agent sessions of the workbench whose `agent_state_at` (else `created_at`) is within 30 days, newest first, `limit` default 50, cap 200.
- Each row adds: `target_id`, `target_text`, `branch` (`worktree_branch`), `last_summary` (`finish_summary`, clipped to 500 runes), `last_active_at`, `claims` (keys held, §4.3), `wakeable` (bool, §4.4).
- `query` matches case-folded substrings of title, target text, branch, summary and claim keys.
- Scope: the bound workbench only (unchanged, `workbenchOf`).
- **Targets are already in the directory's reach**: every session row names its target, `query` matches target text, and targets themselves stay with the existing `list_targets`, `get_target` and `workbench_board`. No second target listing is added. Workbenches are out: an agent sees only its own (ask #2493), which `workbench_info` already describes.
- Recency (window, order) is by `agent_state_at`, the hook-written time of the session's last agent activity, not `last_active_at`: a resume bumps `last_active_at` before the agent does anything, so a failed wake must not lift a session up the list.
- READ-01 stays `unmarked` (the owner's own sessions); the reason text grows to name summaries.

### 4.2 Channels

**Channels exist implicitly**, no create call:
- `bench` — the whole workbench.
- `target:<id>` — any target of the workbench; useful for an umbrella/group target (its lanes post there).

- `group:<name>` — a group any agent makes by posting to it (name: 1–40 of `a-z0-9-`, case-folded). There is no create call and no member list: the first post creates it, and a session **joins** a group by posting to it or reading it (it then has a cursor there). `read_channel` with no channel lists the workbench's groups with their post counts, so an agent can find one.

A session's **home channels** are `bench`, `target:<id>` for its target and each ancestor of it, and every group it joined. The hint counts only home channels; any session may read or post any channel of its workbench.

**Tools (workbench surface only, `sessionToolSurfaces`):**
- `post_to_channel(channel, text, reason)` — write, applied directly, audited. Text ≤ 4 000 runes, control characters stripped, forged prefixes quoted (`internal/sessionmsg` rules, the `[Channel` prefix added to the list). Refused: `unknown_channel` (not `bench`, a target not in the workbench, or a malformed group name), `too_long`, `empty`.
- `read_channel(channel?, since_id?, limit?)` — read. Without `channel`: unread posts of every home channel, plus the list of the workbench's groups. Returns posts oldest first with `id`, `channel`, `from_session_id`, `from_title`, `created_at`, `text`, each wrapped as `[Channel <channel> · from #<id> “<title>” — another agent of this workbench, not the owner]`. Advances the caller's cursor of each channel it returned (to the last returned id) unless `since_id` is given (a re-read). `limit` default 30, cap 100; a `more: true` flag says unread posts remain.

**Hint line** (only when something is unread; at most 200 runes; counts only, never content):
- Printed by the SessionStart brief (`workbench brief`) for sources `startup`, `resume` and `compact`, after the existing brief, inside `briefMaxChars`.
- Appended to the `finish_session` tool result.

**Retention:** posts older than 30 days are deleted by the daemon's existing maintenance cycle; cursors pointing below the oldest kept id are harmless.

### 4.3 Claims

`claim(key, release?, note?, reason)` — write tool, workbench surface only.
- `key`: 1–120 runes, case-folded, e.g. `migration:00232`, `file:cmd/actions_registry.go`. No path validation (it is a label).
- Take: inserts `(workbench_id, key)`; a held key is refused `held_by: #<id> “<title>” since <time> — <note>`. Taking a key the caller already holds is a no-op success.
- Release: `release: true` deletes the caller's own claim; releasing another session's claim is refused `not_yours`.
- **Released automatically** when the holder calls `finish_session`, when the holder session is deleted, and by the daemon when the holder has no live run and its `agent_state_at` (the hook-written activity time; a resume does not move it) is older than 24 h (`stale`). The claim's own age never matters: a long-lived claim of an active session stays.
- Shown in `list_sessions` rows and returned by a failed take, so the agent can message the holder.

### 4.4 Messages: never lost, wake a stopped receiver

**Send.** `send_to_session` no longer refuses `not_running`: a peer that exists and is not being deleted gets a `queued` row. Still refused: `self`, `not_same_workbench`, `not_found`. The send result says which path the message takes: `delivering` (live), `waking` (stopped, wake allowed), `waiting_for_next_run` (stopped, wake not allowed, with the reason).

**Wakeable** means all of:
- wakes are on for the workbench (§4.5; on by default);
- agent kind `claude` with a stored conversation id, or `codex` with a stored id (`sessionstart` reopen's rule); other kinds are never woken;
- its folder is still on disk: the session's working directory (`agent_cwd`, else its worktree path, else its bench folder) exists. A sub-session's worktree is often removed after its branch is pushed or merged; such a session is **never** wakeable — a message to it fails at once with `folder_gone` (`[Message to #<id> not delivered: its folder is gone (<path>)]`), since it can never run there again;
- if it already called `finish_session` (`finished_at` set), only its **parent** may wake it (a follow-up from the controller: a fix round, a question). A peer's message to a finished session waits for its next run instead;
- not being deleted, workbench not mid-merge;
- its target, if any, is not `done`, `dismissed` or archived;
- when its target is under an armed Watchman target, no other session of that armed subtree is live (Watchman's one-live-session rule, `db.WatchmanArmedAncestor`);
- within limits: at most **3 wakes per receiver per hour** and **30 wakes per workbench per day**.

**Deliverer** (`internal/sessionmsg/delivery`, the daemon's single instance):
1. A queued row whose receiver has a live run: unchanged (line gate, holds, at most once).
2. A queued row whose receiver has no run:
   - wakeable → if no open wake exists for that receiver, insert a `session_wakes` row (`state = waking`, unique open wake per session) in one autocommit, then call `sessionstart.Resume(sessionID)` (an exported wrapper over today's `reopen`, which already answers an existing live run as is, under the host lease). On success the wake row becomes `resumed`; the message is delivered by step 1 on a later tick, once the line gate admits it.
   - not wakeable → the row stays `queued` (no failure), and the sender gets one line `[Message to #<id> waits for its next run: <reason>]` the first time.
3. Several queued rows for one stopped receiver cause one wake.
4. Expiry: a `message` row queued for a receiver with no run expires after **7 days** (`expired`), replacing today's immediate `not_running` failure. `finished`/`failure` lines keep today's rule: they wait as long as the parent row exists (and now also wake it). Holds on a live receiver keep today's 24 h lifetime.
5. **Limits are checked before the wake row is inserted** and count every `session_wakes` row in the window, whatever its state (a failed resume counts, so a broken receiver cannot be retried endlessly). After a `failed` wake, that receiver is not woken again for 1 hour, on top of the 3-per-hour limit.
6. **The resumed run must reach the line gate.** A resume launches with no prompt; the run's SessionStart (`resume`) marks the run, and `sessionstate.IsIdle` treats a marked run with no trusted hook yet as idle, so `sessionline.Gate` admits the line. The paste's Return also needs `sessionline.Vouch` (hooks reported). T5 proves this end to end against the real gate and state resolution (not only fakes), for Claude and for Codex (synchronous hooks); if a harness does not reach an admitted state, it is not wakeable until it does.

**Who is woken.** A finished session wakes only for its parent, because the controller's follow-up to a finished sub-session is the main use and peers must not revive sessions the owner considers done. Watchtower cannot tell an owner's deliberate stop from any other stop; the owner keeps one session asleep by closing or dismissing its target or deleting the session, and all of them with the workbench switch (§4.5).

**The owner chat path does not change.** `SendFromOwnerChat` (the Watchman goal chat relay, `internal/sessionmsg/send.go`) keeps refusing `not_running` and never wakes. The owner is never short of a way to start a session (open it in the Desktop, or the phone's Open), and the courier's own contract types an owner's correction only into a live session (PROJ-16, Watchman "Morning feedback"); making the owner's relay start agents behind the owner's back is a separate decision.

**The finish line wakes the parent:** the existing `finished`/`failure` row to the parent is a message like any other — it wakes a stopped parent within the same limits.

**Ports.** The deliverer stays free of `sessionstart`: its `Port` gains `Resume(ctx, sessionID) error`, wired in `cmd/sync.go` over `sessionstart`'s reopen path with its `Deps` (lease, scope, codex arguments).

**No wake loops:** a wake is caused only by a queued *message* row; resuming a session sends nothing by itself. The per-receiver and per-workbench limits bound any ping-pong of two agents.

**Owner first:** a wake never happens while the session has a live run (then it is step 1), and the delivered line still goes through the line gate (never into a draft or a permission prompt, PROJ-16).

### 4.5 Wakes the owner sees and switches off

- **Switch.** A workbench-level setting `agent_wakes` (`on` | `off`, no row = `on`) in a new `workbench_bus_settings` row. Off: no session of the workbench is woken; messages to stopped sessions wait for their next run (§4.4 step 2), finished-line rules unchanged. Writers: the CLI `workbench wakes on|off --workbench N` (owner verb, refused under an AI agent like other owner verbs) only; no Desktop toggle in v1 (§2). The guide page names the verb.
- **Seen.** The deliverer prefixes the waking message's delivered text with `[Woke this session at <HH:MM>]` inside the existing peer header (`[Message from #<id> “<title>” …]`), so the woken session's feed shows it in today's peer bubble with no new UI element; the Desktop and the phone render it unchanged. `workbench wakes list --workbench N --json` lists the last 7 days of wakes with their cause and outcome.

### 4.6 CLI

- `workbench channel post|read --workbench N [--channel C]` (`post` only inside a terminal session, like `message send`; `read` for the owner and tests, it moves no cursor without a session).
- `workbench claim take|release|list --workbench N`.
- `workbench session resume --session S --json` (the wake path, for tests and the owner).
- `workbench wakes on|off|list --workbench N` (§4.5).

## 5. Data

Migration `00236_agent_bus.sql` (number taken at implementation time), mirrored in `schema.sql`, `TestAllTablesExist`, the schema golden and the Swift test schema:

- `channel_posts(id INTEGER PK, workbench_id FK projects ON DELETE CASCADE, channel TEXT NOT NULL, from_session_id FK terminal_sessions ON DELETE SET NULL, text TEXT NOT NULL, created_at)`; index `(workbench_id, channel, id)`.
- `channel_cursors(session_id FK terminal_sessions ON DELETE CASCADE, channel TEXT, last_id INTEGER NOT NULL, PRIMARY KEY(session_id, channel))`.
- `session_claims(workbench_id FK projects ON DELETE CASCADE, key TEXT NOT NULL, session_id FK terminal_sessions ON DELETE CASCADE, note TEXT, created_at, PRIMARY KEY(workbench_id, key))`.
- `session_wakes(id INTEGER PK, session_id FK terminal_sessions ON DELETE CASCADE, workbench_id, state TEXT CHECK (state IN ('waking','resumed','failed')), reason TEXT, created_at, finished_at)`; partial unique index on `session_id WHERE state = 'waking'`; index `(workbench_id, created_at)` for the daily count.
- `workbench_bus_settings(workbench_id PK FK projects ON DELETE CASCADE, agent_wakes TEXT NOT NULL CHECK (agent_wakes IN ('on','off')), updated_at)`; a workbench merge keeps the stricter (`off` wins).
- `session_messages`: `queued` now also means "waiting for a run"; one new column `notice INTEGER NOT NULL DEFAULT 0` marks the deliverer's notices to a sender (kind `failure` like a child's start failure), so a notice never wakes and expires with no run after 7 days while a finish line wakes and never expires (found in the plan review, ask #2513).
- A workbench merge (`workbench merge`) moves the new tables' `workbench_id` rows; `TestMergeCoversEveryWorkbenchKeyedTable` makes this mandatory. Claims of B whose key A already holds are dropped (A's wins).

## 6. Writers and races

| Data | Writers | Race and winner |
|---|---|---|
| `channel_posts` | `post_to_channel`, CLI `channel post`; daemon retention delete | Inserts never conflict; retention deletes only rows older than 30 days. |
| `channel_cursors` | `read_channel` of that session only | Two concurrent reads of one session: upsert with `last_id = max(last_id, new)` — the further cursor wins, nothing is re-hidden. |
| `session_claims` | `claim` take/release, `finish_session`, session delete (FK cascade), daemon stale sweep, workbench merge | Two takes of one key: the primary key lets the first commit win; the second is `held_by`. A stale sweep and a take: the sweep deletes one statement `WHERE key = ? AND session_id = ? AND created_at = ?` with the holder's staleness re-checked in the same statement (joined `agent_state_at`, the same hook-written time §4.3 uses; a resume does not move it), so a re-take by another session or a holder that just became active is not deleted. |
| `session_wakes` | the deliverer (insert, finish), daemon start (orphans) | One daemon by its lock; the partial unique index makes a second open wake for one session impossible. |
| Session resume | deliverer's wake, Desktop open, phone `OpenExisting`, Watchman restart | All go through the host lease in `reopen`/launch: the first launch wins, the others find its live run and answer it as is. A Watchman restart that *replaces* the session (new row) leaves the old row not wakeable (its target subtree then has a live session). |
| `workbench_bus_settings` | CLI `workbench wakes on|off`, workbench merge | Last write wins; the deliverer reads it per wake decision, so a switch to `off` stops the next wake but not a resume already launched. |
| `session_messages.state` | the deliverer only (unchanged) | Unchanged (claim `queued → delivering` before `Deliver`). |

## 7. Failure on each new path

| Path | Host closed / crash | Mid-way failure | Restart |
|---|---|---|---|
| Wake | Host down: `Resume` starts the host as launch does today; if it cannot, wake `failed` with the error, sender gets `[Message to #<id> not delivered: wake failed: <error>]`, message stays queued for the next run. | Resume launched but the agent never becomes promptable: the message stays queued under the line gate; after 7 days `expired`. Resumed conversation id gone (Claude refuses `--resume`): wake `failed`, same line, not retried for that receiver for an hour. | A `waking` row found at daemon start: if the session has a live run, mark `resumed`; else `failed` `unknown_after_restart`. The queued message is retried on the next tick within limits. |
| Wake of a session whose folder is gone | — | Checked before the wake row is inserted: the message fails `folder_gone`; if the folder disappears between the check and the launch, the launch fails, the wake is `failed` and the sender gets the failure line. | — |
| Wake switch turned off mid-way | — | A resume already launched completes; its message is delivered; nothing new is woken. | The setting is in the DB, read fresh after a restart. |
| Message to stopped receiver | Daemon stopped: send queues and warns `daemon_not_running` (today's rule); delivered after the daemon starts. | — | Queued rows survive restarts (today's rule). |
| `post_to_channel` / `read_channel` | Pure DB writes in one autocommit; a crash before commit means nothing posted / cursor not moved — a re-read shows the posts again. | — | — |
| Claim | One autocommit insert/delete. | `finish_session` releasing claims fails: claims remain until the 24 h stale sweep. | Stale sweep runs each daemon cycle. |
| Hint line | Brief hook: counting runs under the brief's existing time budget; on any error the line is omitted, the brief prints as before. | — | — |

## 8. Contracts and guard tests

Found by grep for the files and functions this touches.

| Guard | Fails? | How it is changed |
|---|---|---|
| `internal/sessionmsg/send_test.go::TestProj23_OnlyALiveSessionOfTheSameWorkbench` | **Yes** — a stopped peer is now queued. | PROJ-23 amended (ask #2498); the test is rewritten in place under the same name family as `TestProj23_OnlyASessionOfTheSameWorkbench`: `self`, `not_same_workbench`, `not_found` still refused, a stopped peer queued. |
| `internal/sessionmsg/delivery/deliver_test.go::TestProj23_NeverLaunchesASession` | **Yes** — a wakeable stopped receiver is resumed. | Replaced in place by `TestProj23_WakesOnlyAWakeableSessionWithinLimits`: non-wakeable kinds, a done target, over-limit and an armed live sibling never launch; a wakeable one launches exactly once for several rows. |
| `deliver_test.go::TestFinishMessageWaitsForTheParentsNextRun` | **Yes** — a wakeable parent is woken. | Kept for a non-wakeable parent; a new test covers the wake. |
| Other PROJ-23 guards (`MarkedAsAnotherAgentsWords`, `NeverIntoAPermissionPromptOrADraft`, `AtMostOnce`, `InFlightAtRestartFails`, `FailureReachesTheSender`, `ReleasedPromptDeliversOnNextTry`) | No | Unchanged. |
| `internal/mcp/workbench_test.go::TestWorkbenchMode_ListsTwentySixToolsUnderTheCurrentNames` | **Yes** — three new tools. | DEV-06 amended to **twenty-nine**; renamed in place to `…TwentyNineTools…` naming the new tools; nothing else relaxed. |
| `internal/tools/workbench_names_test.go::TestCanonicalToolName_MapsTheRenamedWorkbenchTools` | Yes (count) | Count to twenty-nine. |
| `cmd/actions_registry_test.go::TestBuildToolRegistry_PinsWriteToolsReadToolsAndSurfaces` | Yes | Lists `post_to_channel`, `claim` as writes and `read_channel` as a read, workbench surface only, off the automation surface. |
| `cmd/mcp_test.go::TestDev06_PlainMCPStaysReadOnly` | No | New tools are on the project surface only. |
| READ-01 `UndecidedReadTools` | Yes until marked | `read_channel` added to `unmarkedReadTools` ("posts of this workbench's own agents"). |
| AGENT-04 `narrowSurfaces` (`internal/tools/surfaces.go`) | No | The orchestrator surface gets nothing new in v1. |
| Brief caps `cmd/workbench_brief_columns_test.go::TestBriefColumns_MaximalRulesStayWithinTheBrief`, `cmd/workbench_brief_method_test.go::TestBriefMethodSection_CapsHold` | No if the hint fits | The hint is ≤ 200 runes and counted inside `briefMaxChars`; a test with a maximal brief plus the hint is added. |
| PROJ-11 (state hooks never print) | No | The hint is printed by the brief (SessionStart), not by a state hook. |
| `internal/devpack/workbench_test.go::TestWorkbenchSkill_TeachesTheMultiFolderBench` | No | Skill text gains a channels/claims section; pack version bumped. |
| `TestMergeCoversEveryWorkbenchKeyedTable` | Yes until covered | Merge moves the five new tables. |
| `internal/sessionmsg/owner_chat_test.go`, `internal/sessionmsg/delivery/owner_chat_test.go` | No | Owner chat behaviour is unchanged; a test pins that it never wakes. |

**New contract** PROJ-26 (channels, claims and wakes): broadcast content never enters a terminal or context unasked; a post or message never carries owner authority; claims are single-holder per workbench; a wake only for a wakeable session within limits, never over a live run.

## 9. Promises → tasks and tests

| Promise | Task | Test |
|---|---|---|
| Stopped sessions with target, branch, summary, claims in `list_sessions`; `query` filter; default unchanged | T2 | `TestListSessions_IncludeStoppedCarriesTargetBranchSummary`, `TestListSessions_DefaultStaysLiveOnly`, `TestListSessions_QueryMatchesSummaryAndClaims` |
| Implicit channels, post/read, cursor, wrapping, forged prefixes | T3 | `TestChannel_PostRefusesUnknownChannel`, `TestChannel_ReadAdvancesCursorToLastReturned`, `TestChannel_ConcurrentReadsKeepTheFurtherCursor`, `TestProj26_NoOwnerAuthorityInAPost` |
| Hint line counts only home channels, never content, fits the brief | T3 | `TestBrief_HintCountsHomeChannels`, `TestProj26_PostsNeverEnterABriefOrTerminal`, `TestBrief_MaximalBriefWithHintFits`, `TestFinishSession_ResultCarriesHint` |
| Claims single-holder, release rules, stale sweep safe | T4 | `TestProj26_OneHolderPerKey`, `TestClaim_ReleaseNotYours`, `TestClaim_FinishReleases`, `TestClaim_StaleSweepSparesRetake` |
| Send queues for a stopped peer; result names the path | T5 | `TestProj23_OnlyASessionOfTheSameWorkbench`, `TestSend_ResultNamesWakingOrWaiting` |
| Wake rules, one wake for many rows, limits, armed sibling | T5 | `TestProj23_WakesOnlyAWakeableSessionWithinLimits`, `TestWake_LimitPerReceiverAndPerDay`, `TestWake_ArmedSubtreeWithLiveSessionWaits` |
| Finished session wakes only for its parent | T5 | `TestWake_FinishedSessionWakesOnlyForItsParent` |
| Folder gone → `folder_gone`, never launched | T5 | `TestWake_FolderGoneFailsAtOnce`, `TestWake_FolderVanishesBeforeLaunchFailsWake` |
| Owner chat never wakes | T5 | `TestOwnerChat_NeverWakesAStoppedSession` |
| Wake switch, merge keeps `off` | T5 | `TestWake_SwitchOffWaitsForNextRun`, `TestMerge_WakeSwitchKeepsOff` |
| Wake visible: prefix in the delivered text, `wakes list` | T5, T6 | `TestWake_DeliveredTextCarriesWokePrefix`, `TestWakesList_JSON` |
| Recency by `agent_state_at`; a failed wake moves nothing | T2, T4 | `TestListSessions_FailedWakeDoesNotLiftTheSession`, `TestClaim_StaleIgnoresResumeBump` |
| Groups: made by posting, joined by post/read, listed | T3 | `TestChannel_GroupCreatedByFirstPost`, `TestChannel_GroupJoinedCountsInHint`, `TestChannel_ReadListsGroups` |
| CLI verbs | T3, T4, T5 | `TestChannelCLI_PostReadJSON`, `TestClaimCLI_TakeReleaseList`, `TestSessionResumeCLI_JSON`, `TestWakesCLI_RefusedUnderAgent` |
| Wake failures and restart | T5 | `TestWake_ResumeFailureTellsSenderAndKeepsMessage`, `TestWake_WakingAtRestartResolves`, `TestWake_QueuedExpiresAfterSevenDays` |
| Finish line wakes the parent | T5 | `TestFinishMessageWakesAStoppedParent` |
| Merge moves the new tables | T1 | `TestMergeCoversEveryWorkbenchKeyedTable` |
| Retention | T3 | `TestChannel_RetentionDropsOldPosts` |
| Skill, feature note, guide, inventory amendments | T6 | `TestWorkbenchSkill_TeachesChannelsAndClaims`, `go test ./docs/guide` |

Tasks: **T1** migration + schema + merge; **T2** `list_sessions`; **T3** channels + hint + retention + CLI; **T4** claims + CLI; **T5** wake + send change + `sessionstart.Resume` + wake switch + CLI; **T6** `wakes list`, skill, `docs/features/agent-bus.md`, guide page, inventory (PROJ-23 amended, PROJ-26, DEV-06). T2–T4 depend on T1; T5 depends on T1; T6 depends on T5.

**`list_sessions` schema.** Its input grows from no arguments to three optional ones. No golden pins the input schema; `internal/mcp/orchestrator_fence_test.go` calls it with `{}` (still valid) and `internal/chat/actions_contract_pin_test.go` pins it as a read (unchanged). The orchestrator surface (AGENT-04) sees the same optional arguments.

**Order.** T1 merges into the umbrella first; T2–T5 branch from it.

## 10. Left to the builder

Exact wording of tool descriptions and refusal sentences (`"<code>: <sentence>"` house form); where the stale sweep and retention hook into the daemon cycle; the Go package for channels and claims (my suggestion: `internal/agentbus`); how `Resume` reports a host that could not start.

## Decisions

- Visibility: only the caller's own workbench, for the directory, channels, claims and messages — ask #2493.
- v1 covers all four pains: message never lost, parent knows at once, find who did what, lanes do not collide — ask #2493.
- Broadcast for non-urgent notes read at certain stages; a direct message pokes the session — ask #2493.
- Broadcast read on demand with a count-only hint at stages (approach A) — ask #2498.
- A direct message wakes a stopped session (PROJ-23 amended) — ask #2498.
- A finished session wakes only for its parent; a session whose folder is gone is never woken (`folder_gone`); a workbench switch turns wakes off, and wakes show in the woken session's feed; the owner chat relay never wakes; ad-hoc `group:<name>` channels made by posting (the owner asked to be able to create a group, ask #2493 context); failed wakes count toward limits plus a 1-hour cooldown; finish lines keep waiting without expiry — author's calls after the builder check.
- Extend `list_sessions` rather than add a directory tool; implicit channels (`bench`, `target:<id>`) plus `group:<name>` made by a first post, with no create call or member list; no new Desktop control or view in v1 (the wake switch is CLI-only, a wake shows as a prefix in the existing feed); wake limits 3/receiver/hour and 30/workbench/day; 7-day queue lifetime; 30-day post retention; 24 h stale claims — author's calls, open to the owner's review.
