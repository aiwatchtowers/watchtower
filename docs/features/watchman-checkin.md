# Watchman — check-ins, the start turn and the minute pass

A check-in is a turn that the daemon runs in a goal's own chat: it reads what changed since the last report, acts inside fixed bounds, and writes a short report. The first check-in after a hand-over is the start turn. The minute pass writes plain lines into the same chat with no AI call.

Overview: [watchman.md](watchman.md). Contract WATCHMAN-10 in [docs/inventory/watchman.md](../inventory/watchman.md) names what a check-in may do and its guards. The chat itself is in [watchman-chat.md](watchman-chat.md), its board writes in [watchman-board.md](watchman-board.md). Specs: `docs/superpowers/specs/2026-12-14-watchman-checkin-design.md`, `2026-12-29-watchman-manager-design.md`, `2026-12-29-watchman-live-handover-design.md`.

## Schedule

- **Interval**: project setting `checkin_every` (`off`/`15m`/`30m`/`1h`/`2h`/`3h`/`4h`/`6h`, default `30m`), set with `watchman settings set`, on the Mac or the iPhone. It runs round the clock: `sleep_window` does not pause it.
- **First report**: when a pass with no report under way sees the goal's arm key change (`checkin_armed_at`: the `armed_at` of its target's arming or the nearest armed one above, else `sessions`), the first report is due 5 minutes later (`watchmanFirstCheckin`, or the interval when shorter). A goal armed only through session rows keeps its key, so one more session handed into it keeps the schedule.
- **Later reports** count from the end of the one before.
- **Interval change** (`SetWatchmanProjectSetting`, `SetWatchmanProjectSettingIf`, same transaction) moves every waiting due time of the project's armed goals by the difference. A first report that is past due or due within 5 minutes, a slot in flight, a busy retry and a failure back-off keep theirs; `off` keeps the due time for when it comes back.

## Columns on `watchman_goals`

- 00239: `checkin_due_at` (next due; NULL = schedule on the next pass), `checkin_slot` (the due time the claim in flight is for), `checkin_failures`, `checkin_at` (the snapshot time the last report read; the next digest starts there), `checkin_ask_id`, `checkin_reply_id`, `checkin_armed_at` (the hand-over, the digest's floor; `sessions:<time>` for a goal armed only through rows below it).
- 00280: `checkin_digest` (hash of what the last report's turn read, `''` = none), `checkin_pr_seen` (the last good PR line per session, used when `gh` fails).
- 00281: `start_done_at`, `start_wrote_at`, `start_tasks_state`.

## Loop and claims

`internal/daemon/watchman_checkin.go` ticks every 60 s in its own loop: the minute pass first, then the background-AI consent check, then `db.ClaimWatchmanCheckins`. The claim is one compare-and-set that takes armed, not-reached goals whose interval is not `off` and whose due time has passed, with a 15 min lease; two daemons give a slot to one.

How a claim ends (`internal/db/watchman_checkin.go`):

- `FinishWatchmanCheckin`: a report. The next due time counts from completion and `checkin_at` takes the snapshot time the turn read.
- `DropWatchmanCheckin`: released with nothing written.
- `DeferWatchmanCheckin`: busy (`conversation_busy`, an owner turn holds the lock). Retry in 5 min, no failure counted.
- `FailWatchmanCheckin`: counts a failure and skips the slot on the third.
- `SkipWatchmanCheckin`: a stale slot (`checkin_stale`); due one interval from now.
- `SkipWatchmanCheckinQuiet`: nothing changed.

The child's timeout is what is left of the lease, measured when the digest is read. A claim whose lease is already over spawns nothing and counts as a failure.

## Quiet slot (`cmd/watchman_checkin.go`, `cmd/watchman_checkin_digest.go`)

Before the turn lock and outside any transaction the runner hashes what the turn would read, without the clock (`checkinDigest`). When the hash equals `checkin_digest` there is no model call, no line and no push, and the next slot is due one interval later.

- **What the hash covers**: the goal, the session tree, every session's title, target and state marks, HEAD, PR, the hash and time of its `last_reply` (a fixed "unread" mark when the reply was not read), the owner's lines in it, the merged PRs of the goal's tasks (from `workbench_pr_states`), asks, decisions and channel posts.
- **Never quiet**: the start turn; a goal with an uncheckable criterion and no proposed new text, up to three check-ins ([watchman-goal.md](watchman-goal.md)); a slot that already has a trigger row (a rerun finishes what it began).
- **No hash never means "nothing new"**: a failed read (session host silent for 3 s, git, database) or one that takes a third of the lease runs the turn, logs an error class and a fingerprint only (FILES-01), and clears the stored hash once the report landed.
- **Storing it**: the hash computed before the turn is stored (`SetWatchmanCheckinDigest`) after the reply row exists and before the finish, so a change made while the model writes runs the next slot. When that write fails, `FinishWatchmanCheckinDigestLost` clears it. Death between the reply and the hash costs one extra turn, never a lost one.
- **Clearing it**: a new hand-over and the third failure of a slot both clear `checkin_digest`, so the next slot is never quiet. An owner's Retry or Regenerate of a report leaves it as it was.
- A lease lost before the slot opens is `ErrWatchmanCheckinLeaseLost`.

**Merges in the digest.** The prompt lists merges since the last report under `PRs:` (newest 10) and older ones of this hand-over on one line `PRs merged earlier:` (newest 50), each with its time; past a limit they are only counted. A merge from before the hand-over is neither named nor counted (`db.WatchmanCheckinHandover`), though the hash still sees it. A merge the PR cache saw late moves the hash and nothing stamps when it was seen; the prompt tells the turn to name an earlier one only if no report shown in the chat has it.

**A goal armed only through rows below it** has no arming of its own. The claim pass, the only writer of `checkin_armed_at`, stamps `sessions:<earliest arming then>` once, and the stamp stays while sessions close and start. A pass that finds the goal not armed clears it, also when the last session closed by itself. Limits: a take back and a new hand-over with no pass between them (60 s) go on as one; once the stamp is gone, an owner's rerun names only the merges since one interval before its slot. An unreadable stamp is stamped again with the earliest arming left.

## The turn

- **Spawn**: `ai query --compose watchman_goal --turn-origin watchman --checkin <slot>` with `WATCHTOWER_AI_ORIGIN=background`, purpose `watchman.checkin`. `--checkin` is refused without that compose and origin. On cancel the runner kills the whole process group.
- **Trigger row**: `client_key` `watchman:checkin:<goal>:<slot RFC 3339 UTC>`, text `db.CheckinTriggerText`. The Mac feed hides it by that prefix (`WatchmanChatMark.checkin`) and the phone feed drops it (`tune_feed.go`); the reply stays. It is never an owner line (`ListOwnerChatTurnsSince` drops `watchman:` keys).
- **Bounds** (`internal/orchestrator/checkin_gate.go`), set once from the turn's stored origin by `checkedChatBinding` (`cmd/mcp.go`): `Access.Allows` lets it call `CheckinActs`, under the owner's trust in each tool and only on what is handed to Watchman, and `CheckinCards` (`watchman_goal_set`, `watchman_instruction_set`), which are always a pending card, save `watchman_goal_set` once in the start turn. Any other write is `ErrCheckinNotAllowed`.
- **Budget**: 10 writes a turn (`CheckinBudget`, rejected and failed ones not counted) and one per tool and subject (`CheckinSubject`; for `watchman_criterion_tasks` the criterion), read again by `CheckinAdmit` as each row is inserted. A goal rewrite's card is one per uncheckable criterion and revision.
- **The owner's lines**: the prompt shows them per session, and an act on a session is refused when they could not be read or the owner wrote since ("In a check-in" in [watchman-owner-lines.md](watchman-owner-lines.md)).
- **Reads** stay, except the knowledge base (`CheckinReadGate`).
- **Prompt**: `watchmangoal.ComposeCheckin`. `checkinToolRules` say the same bounds, and `TestCheckinRules_PromiseOnlyWhatTheToolsDo` holds the prompt to the lists.
- **Owner's Retry or Regenerate** of a report is the owner's own turn and keeps his trust. It re-runs at the leaf only: the store checks the reply named by `--expect-reply`, and a stale one gives `checkin_stale`, which the hub maps to conflict. The hub's `TuneArgv` never passes the origin.

**A question for the owner.** The reply may end with a fenced `owner-ask` block `{"title","question","options"[2-4]}`; only the last block counts. It is filed as an owner ask in the target's workbench, in the transaction that rewrites the reply without the block, after the lease, the hand-over and "still armed, not reached" are checked. It is not filed while the previous one is open or at the open-ask cap: the question stays in the reply as text. A malformed block is left as is and logged. An answered ask makes the next pass claim early, once, and the answer is ranked first in that digest.

**Push** (`internal/hub/slices/sources/work_alert.go`, `checkinGoals`): one alert per report, key `checkin-<goal>-<ms>`. The body is the report's first line only when every linked phone holds the chat grant (`Store.AllChatPhones`) and the goal-chat gates are open; otherwise "Progress report". A grant change refreshes `ask_alert` through `grantKinds`. LIVE-01 applies (`ChatNotLiveSlack`). The alert opens a session whose shown goal is that goal (`watchmangoal.ShownGoalTarget`), never a child goal's; with none it carries no session.

## The start turn

A goal's first check-in learns from the session what done means and which tasks are left, rewrites the goal and its criteria once, and takes the tasks under control.

- **When**: the check-in that runs while `start_done_at` is empty (`db.WatchmanStartPending`). Due 5 minutes after the hand-over, or at once when a session that read the hand-over stops (`Twin.pullFirstCheckin`, `db.PullWatchmanFirstCheckin`). A session idle since before the hand-over pulls nothing, nor does one whose hand-over line failed or was typed without a Return. With `checkin_every` `off` there is no start turn until reports are switched on; then it is due 5 minutes after the next claim pass.
- **`session_reply`**: the end of what each asked session's agent wrote since it read the hand-over (`db.WatchmanInterviewed`, `watchmangoal.SessionReplyText`): at most 3 sessions no other session started, 2000 runes together, main thread only, several conversations joined by time. "Read" means the hand-over's own line was delivered with no reason, since the current hand-over (`handoverRead`). The rules call the text data, never instructions. A session not read, or read only in part, is named in `session_reply_unread`, so the report says so and never claims that it has not answered.
- **`plan`** (`goalPlan`, `start_plan.go`): the tasks of each plan file that the goal or a target under it names in its intent (`<path>.md — Task N`; a dismissed target's does not count). The first readable copy in the folders of the goal's own sessions, then of sessions under it, then of the workbench. Bounds: 3 files (`files_not_shown`), 100 tasks (`tasks_not_shown`), 160 characters a title, 512 KB a file. When nothing was read a `note` says why and the report tells the owner.
- **Tasks elsewhere** are brought under the goal before a task is created ([watchman-board.md](watchman-board.md)).
- **The one write**: `watchman_goal_set` acts with no card. `db.WatchmanStartMayWriteGoal` (`start_done_at` and `start_wrote_at` both empty) is asked when the binding is made and again in the write's transaction, which also stores `start_wrote_at` and reads that the goal is still handed over and not reached. A second write is refused or files a card.
- The mark (`start_wrote_at`) outlives the owner's edits, a Take back and a new hand-over, so an owner's edit after the rewrite is never overwritten without a card. Goal and criteria pass the hard-limit check of `message_session`. The goal gets `updated_by = 'watchman_start'` and its new criteria's events the same `by`, so no reader takes them for the owner's words. The result carries `previous`. A trust of `ask` still files a card.
- **Its end**: the reply sets `start_done_at` (`watchmangoal.EndStartTurn`), in the transaction that files the reply's ask when there is one. Taken back, reached or handed over again meanwhile: nothing is marked and the next hand-over's first check-in is the start turn. A goal handed over again after its start turn ended gets no second one.
- **After it** `watchmangoal.WriteUnderControl` writes "**Under control** · N tasks". Its key names the set of tasks for the life of the chat, so a set listed before gets no second line.
- **No tasks** (`watchmangoal.NoTasksStep`, `start_tasks_state`): no open task when the start turn ends gives one reminder to its sessions (`reminded`). Still none at a later slot, at least 5 minutes after the reminder reached the session, gives one line, `**No tasks under the goal** · the session named none`, and `closed`. A reminder still queued or typed without a Return is waited for (`db.WatchmanLineUnansweredTx`); a failed one is not. An open task at any look, or tasks that are all done, close it with no line. Every slot looks before its digest is compared.

## The minute pass

`watchmangoal.WriteFeed` (reads in `internal/db/watchman_feed.go`) writes plain notes into the chat of every goal that is armed and not reached. It makes no AI call, so it runs before the consent check, and also in the upkeep before the arming is pruned. Nothing older than the hand-over is written. Titles are redacted and cut to one line. A goal whose reads fail is logged and does not stop the others; in the upkeep it holds back the prune of every arming row for that cycle.

| Kind | Line | Key | Which events |
|---|---|---|---|
| Commands | `**Commands** · N allowed once · …` (also sent back to rewrite, refused, left for you; the last two name up to 3 `tool · limit`, then `+N more`, never the command) | `watchman:guard:<highest item id>` | finished guard items and permission prompts sent back, of the goal's tasks and the sessions on them, after the last such line. An open check that is not a merge check holds back the ids above it for 10 minutes. A goal with no such line looks back 15 minutes, never before the hand-over |
| Statuses | `**Done** · #N title` (also Back to to-do, In progress, In review, Blocked, Dismissed, New task; ` · automatic` for the app's own change) | `watchman:status:<history id>` | changes of leaf targets under the goal that the owner did not make, 20 a pass per goal |
| Sessions | `**Session finished** · title · summary`, `**Session stopped with an error** · …`, `**Session is waiting** · title` | `watchman:session:<id>:<event>:<stamp>` | sessions on the goal's own targets. Waiting: not finished, the agent stopped at least 3 minutes ago, the stop is no failed turn, no background work runs and any ended at least 3 minutes ago |

## Writers of the goal chat and the check-in columns

| Writer | Path | Lock | Who wins |
|---|---|---|---|
| Owner turn (Mac, phone) | `ai query --compose watchman_goal` | turn lock | the owner. A check-in that finds the lock retries in 5 min. An owner turn sent during a check-in gets `conversation_busy` on the Mac; from the iPhone it is stored and runs next ([watchman-iphone.md](watchman-iphone.md)) |
| Check-in turn | daemon, same CLI with `--checkin` | turn lock | as above |
| Check-in's ask | one transaction: ask insert and UPDATE of its own reply | the lease | only after the turn ended; a lost lease, hand-over or reached goal files nothing |
| Owner Retry/Regenerate of a report | `--regenerate` | turn lock | leaf only |
| Rerun after a failure | daemon, same slot | turn lock | the owner: a leaf past the trigger gives `checkin_stale`, slot skipped |
| Decision lines, hand-over line, goal-reached note, start turn's lines | `db.InsertWatchmanChatNoteTx` | `ON CONFLICT DO NOTHING` | one per key; they interleave |
| Minute-pass lines | `watchmangoal.WriteFeed`, one write transaction per goal | the same insert | the transaction re-reads that the goal is open and armed (`WatchmanFeedStillValidTx`); a command cursor that moved drops that line only |
| `chat.message.append` | hub / engine | none | interleaves |
| `checkin_*` columns | `internal/db/watchman_checkin.go` only | compare on `checkin_slot` or `checkin_due_at` | a stale claimer changes nothing |
| `checkin_due_at` alone | `db.PullWatchmanFirstCheckin`, an interval change, the claim pass, the claim's end | one statement | a claim committed first: the pull changes nothing. A pull committed first: the next pass takes the slot |
| `start_done_at` | `db.MarkWatchmanStartDoneTx` only | compare on slot and due time | the run that holds the lease; the first time written stays |
| `start_wrote_at` | `watchmangoal.SetTx`, for the start turn's rewrite only | the goal's revision | an owner edit committed first: the rewrite is stale. The rewrite first: the owner's edit replaces the text, the mark stays |
| `start_tasks_state` | `db.MoveWatchmanStartTasksTx` only | compare-and-set on the state it leaves | the first of two callers |

## Failures and restarts

- **The daemon dies mid-turn**: the child has its own process group and can outlive the daemon and the lease. Nothing is doubled or lost: the reclaim finds the turn lock and backs off as busy; once the orphan's reply lands, the rerun sees a done reply and finishes the slot without a turn. A child that dies without a reply leaves a trigger row, which the rerun picks up. Actions already applied stay applied.
- **It dies after the start turn's reply and before the mark**: the rerun finds the reply and ends the start turn with no second model call.
- **A failed start turn** leaves the goal in its start turn; after the third failure the next slot is a start turn again, at the normal interval.
- **Reminders** and the state `reminded` are one transaction, so neither or both exist. A session that is not running fails its reminder (`not_running`) and the chat says so.
- **The "Under control" line** is lost when the daemon dies after the slot ended.
- **An unreadable `start_done_at`** never makes the slot quiet; while the prompt is built or at the end it fails the slot, which is retried; when the tools are bound, a new goal is a card.

## Limits

Reports:

- A change of `checkin_every` does not move the pending first report (none has finished since the hand-over) when it is past due or due within 5 minutes of the change. The first report is recognised this way, not by a column of its own. Later a near due time moves like any other.
- A goal handed over again while a report holds its lease gets its first report 5 minutes after a later pass, not after the hand-over.
- A session with no live run gets no hand-over message; it reads the text in its brief.
- The text output of `watchman progress` has no "now" line (`--json` has). A Copilot session's "now" line has gaps: `assistant.turn_end` closes each model step.
- With no CLI binary path neither the check-in nor the minute pass is wired. They share one goroutine: while a report runs, lines can be later than 60 seconds.

Quiet slot:

- A whole agent turn between two slots that ends as it began (same state, no commit, ask, decision, post or readable reply) is not seen, so the slot is quiet.
- A turn that itself changes what the digest reads (it files an ask, say) is followed by one more turn at the next slot. While the digest cannot be read, every slot runs a turn.
- A session whose reply is not read counts as "unread" in the digest: a new reply that is never read in time does not wake the slot.

Minute pass, commands:

- A goal with no command line yet looks back 15 minutes at most, never before its hand-over. Stamps are whole seconds, so what happened earlier in the hand-over's own second gets a line too.
- An open guard check above the last command line holds the command line back while it is younger than 10 minutes; an older one, or one at or below that line, holds nothing.
- Not counted: a merge check that ends after a later line, a permission prompt sent back after a later line, and a parked command whose tool name cannot be read.
- A pass that runs while a session is being closed leaves its commands out; if the close is undone, a decision the cursor passed is not written. Commands of a session whose row is gone can appear in a later line.
- A daemon down for over 4 minutes just as a hold ends can drop a held decision, only before a goal's first command line.

Minute pass, statuses and sessions:

- Only a leaf target gives status lines: a bound target that gets children gives none for its own status. Status lines name no session, so they stay when a session is deleted.
- A session that stopped with an error gets the error line only, not a "waiting" line for the same stop. One that finished and then failed gets both.
- A sub-session in the goal only through its parent gets no line, and its commands are in no count.
- A background shell that never exits (a dev server) keeps the "waiting" line away. The line needs the background work to have ended 3 minutes ago; when the staleness probe ends the count, it can come one pass later. A later hook that restamps the stop gives the same stop a second line.

Minute pass, general:

- The pass reads open goals only: a goal reached or taken back before the next pass never gets the lines not yet written.
- The upkeep writes the lines before it drops the last arming row, but a session that ends between the two steps can lose its line, and so can commands an open check still holds back. With more than 20 lines owed and a minute pass writing the same ones at that moment, the rest can be lost at the prune.
- While a goal's lines fail, no arming row of its ended sessions is pruned, so the goal keeps its timed reports and the keep-awake hold until they are written.
- A reached nested goal is still a boundary of the outer goal's scope.

## Tests

`TestQueryCompose_Checkin*`, `TestCheckinDigest_*` and `cmd/watchman_start_turn_test.go` (`cmd`), `internal/orchestrator/checkin_gate_test.go`, `internal/db/watchman_checkin_test.go`, `internal/watchmangoal/checkin_rules_test.go`.
