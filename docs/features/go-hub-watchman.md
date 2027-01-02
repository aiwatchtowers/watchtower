# Go hub: Watchman from the phone

Part of [go-hub.md](go-hub.md). The phone hands a session to Watchman, takes it back, writes its goal, starts a session with Watchman, judges his decisions and talks to him. What Watchman does with a session is in [watchman.md](watchman.md); this note is the hub's side: the record, the action kinds and their refusals.

The writes are `internal/watchmangoal`'s, the ones the CLI and the Mac use, with origin `owner_phone` (`armed_by` `phone`). The sidecar, the git hooks and the daemon's wake-up follow the commit through `watchmanact.SyncArming`. `cmd/sync.go` (`phoneWatchmanDeps`) gives the hub its `Options.Watchman`; without it every kind is `not_supported`.

## The `watchman_session-<session>` record

`internal/hub/slices/sources/watchman_session.go`; one per unfinished session of the `terminal_session` window, handed over or not:

`{session_id, target_id, armed, since, armed_by, armed_target_id, armed_session_id, umbrella_session_id, waits_for_owner, instruction, goal{target_id, text, revision, reached_at, criteria[{id, text, verdict, why, evidence, history[{at, verdict, why, by, drafted_from}]}], drafted_from, decisions[{item_id, message_id, session_id, kind, outcome, question, choice, decided_at, feedback, feedback_text, judgeable}]}, merging{value, source}, reviews{design, spec, plan}, reviews_hint, progress, journal}`

- **Reviews.** Each entry is `{value, source, pre_fill}`: `value` `me` or `watchman`, `source` `project` or `default`, `pre_fill` what the sheet starts from while the project has no row. `reviews_hint` says where the pre-fill comes from, and is empty when the project stored all three.
- **What goes back in the actions**: `target_id` (0 = none) and the goal's `revision` (0 = no goal).
- **Armed through something else.** `armed_target_id` is set when the session is armed only through a target, which the phone cannot take back. `armed_session_id` is the session a sub-session is armed through ([watchman-sub-sessions.md](watchman-sub-sessions.md)); it is set only when the session is not armed in its own right, and the phone then offers no Take back.
- `umbrella_session_id` is the session that shows the Watchman view of the same goal; 0 on that session itself, without a goal and when not handed over. The key is always sent: a record without it is an older Mac's, which knows no such sessions. `waits_for_owner` is true when something in the session waits for the owner, else absent. Both rules: [watchman-view.md](watchman-view.md). So changes of `owner_asks`, `spec_reviews` and `permission_requests` also publish this record.
- `instruction` is the session's own text, absent when empty. `reached_at` is set once every criterion was met and goes away with the next goal edit (`TestWatchmanSessionSlice_PublishesOnInstructionChange`, `TestWatchmanSessionSlice_GoalReached`).

### The goal's detail

It comes from `watchmangoal.HistoryTx` and `DecisionsTx`; nothing is stored for it. An older tower sends none of it, and the phone then shows no History, tag or buttons.

- A criterion's `history` is its `watchman_criterion_events`, oldest first; the first and the newest 19 are kept.
- `drafted_from` (on the goal and on an `owner_edit` history row) is the target the hand-over's draft came from. It is written as that event's evidence `{kind: "target", label: "drafted"}`, only for a new goal (`SetRequest.DraftedFrom`). 0 or absent means typed, or an older tower.
- `decisions` are the newest 40 decision lines of the goal's Watchman chat (`client_key` `watchman:item:N`), newest first, each with its item's judgement. A line whose item is gone is left out. `judgeable` is the Desktop's own predicate (`db.WatchmanTwinDecisionSQL`).
- A corrected decision also carries one of `correction_sent_at` (it reached a session), `correction_problem` (why the Mac's courier did not send it) or `correction_unconfirmed` (it may have been sent, nothing confirmed it).

### `progress`

`watchman_progress.go`, from `watchmangoal.LoadProgressOf`; absent for a session with no target that is not armed:

`{target_id, met, total, merged, tasks, running, rounds_today, decisions, corrections, items[{target_id, title, stage, blocked, snoozed_until, now, changed_at, session_id, rounds[{start, end, sent_back}], serves, changes{pr, pr_state, branch, additions, deletions, commits}, number}], timeline[{at, kind, text, ref}], criteria[{id, tasks, merged, waits_for, uncheckable, judged_after_merge, waits_for_numbers}], held_by_rewrite}`

- `criteria` is one per criterion in the goal's order, with the tasks Watchman named for it ([watchman-goal.md](watchman-goal.md), "The tasks a criterion waits for"). `uncheckable`, `judged_after_merge` and `held_by_rewrite` are left out when false.
- `serves` is the criteria (ids, goal order) whose judge evidence names the task, its review rounds or their head commits, in the current verdict or a past judge event. `changes` is the PR cache (`workbench_pr_states`) and the newest 5 round heads. File and test counts are not stored, so the phone does not show them (`progress_changes.go`).
- It holds times and no spans, so time alone republishes nothing.
- At most 60 `items` (merged ones leave first; `tasks` is the whole count), the newest 10 rounds of each and 50 events. `number` and `waits_for_numbers` are places in the whole plan, set before the cut, so a blocker that was cut is still named. An older Mac sends none, and the phone counts the places in `items`.
- A guard denial in the timeline is its limit and the tool's name, never the command.

**The reads are bounded, because they run under the publish cycle's lock.**

- One read per (workbench, target) in a build, whatever number of sessions is on it; a session with no target has its own. A target with an armed session is read on every build, so its change goes out at once. Any other is read at most once in 30 s: there `progress` can be older than the record's `goal`, and with no commit it stays so until the next cycle (`TestWatchmanSessionSlice_ReadsProgressOncePerTarget`, `TestWatchmanSessionSlice_BoundsTheReadsOfUnarmedProgress`).
- A failed read leaves `progress` out of that target's records only, and is logged once until a read succeeds.
- `now` costs a `git worktree list` and a transcript's tail. It is read only for a task whose agent works, and only while a phone is linked: each agent at most once in 30 s (at once after a move to another target), at most 10 in a build, none started after 1 s. Between reads the last answer stands (`TestWatchmanSessionSlice_BoundsTheActivityReads`).
- The phone gets what the Watchman chat's prompt gets (`ActivityFunc.Redacted`): the call's redacted detail or the tool's name, never a shell command. An unreadable transcript is an empty `now`, and the record still goes out.

## Action kinds

`internal/hub/actions/handlers/watchman.go`, `watchman_start.go`:

| Kind | Entity, params | Grant | Result |
|---|---|---|---|
| `watchman_hand_over` | session; `target_id`, `goal`, `criteria`, `revision`, optional `instruction`, `auto_merge`, `reviews`, `only_armed`, `drafted_from`, `drafted_criteria` | `permissions` | `target_id`, `target_created`, `revision`, `warning` |
| `watchman_goal_edit` | session; `target_id`, `goal`, `criteria`, `revision`, optional `auto_merge`, `drafted_from`, `drafted_criteria` | `permissions` | the same |
| `watchman_instruction_edit` | session; `instruction` (empty clears it) | `permissions` | none |
| `watchman_take_back` | session | none | `taken_at`, `warning` |
| `watchman_undo_take_back` | session; `taken_at` | `permissions` | `warning` |
| `watchman_goal_set` | target; `goal`, `criteria`, `revision` | `typing` | `revision` |
| `watchman_goal_draft` | session | none | `target_id`, `goal`, `criteria`; writes nothing |
| `watchman_chat_start` | session; `target_id` | `chat` | `conversation_id` |
| `watchman_feedback` | `watchman_item-<id>`; `verdict` (`ok`/`corrected`), `text` | `permissions` | `feedback`, `feedback_text` |
| `watchman_start` | target or none; `workbench_id`, `brief`, `upload_ids`, `goal`, `criteria`, `revision`, optional `auto_merge`, `reviews`, `drafted_from`, `drafted_criteria` | start grants (typing included) and `permissions` | `session_id`, `target_id`, `warning` |
| `watchman_start_draft` | target or none; `workbench_id`, `text` without a target, optional `redraft` | the same | `goal`, `criteria`, `revision`, `stored`, `reached`, `clipped`, or `{reached: true, revision}`; writes nothing |

`reviews` is `{design, spec, plan}` of `me` or `watchman`: the choices the project lacks. `drafted_criteria` lists the criteria the draft wrote; absent or null marks every new criterion drafted, and a non-list is `invalid_params`.

### Grants

Grants are read when the action is applied, not when it was sent, and again right before the write, after the slow preparation (the learning estimate, the worktree lookups). A grant taken away, or a phone unlinked or linked anew in between, refuses it `not_permitted` and nothing is written (`TestHubWatchmanHandOver_NoGrantNotPermitted`, `TestWatchmanActGrant`, `TestHubWatchman_GrantReadAgainBeforeWrite`). An ordinary hub restart keeps the sidecar open (the supervisor owns it), so a held hand-over may still finish after the same second read. Once the supervisor has stopped, the grant cannot be read and the action is `write_failed`.

### Refusals

`conflict` names its cause in `result.code`. A refused hand-over writes nothing, the first-time turn-on of Watchman included.

- `stale`: the goal or the session's target changed since the phone read them, or the undo names an older Take back.
- `finished`, `not_agent`, `too_late`, `already_armed`, `taken_back`.
- `through_target`: the arming is another session's or a target's ("This session was handed to Watchman with session 12 — take that session back"). An older phone still offers Take back there.
- `merge_unset`: a new hand-over while the project has not chosen who merges, and the request brings no `auto_merge`.
- `reviews_unset`: the same for who approves the design, the spec and the plan. `reviews_changed`: a choice sent differs from one stored since the phone read it (WATCHMAN-09).

### Edits never arm

An edit of an existing goal is `watchman_goal_set`. For a session armed without a goal the phone sends `watchman_goal_edit` (`HandOver` with `OnlyArmed`; an `instruction` param is `invalid_params`, `TestHubWatchmanGoalEdit_NeverArms`) or `watchman_instruction_edit` (`watchmangoal.SetSessionInstruction`: the instruction row only, under the session's own arming in the same transaction; the goal, its revision, `reached_at` and `judge_due_at` stay, `TestHubWatchmanInstructionEdit_LeavesTheGoal`). A session taken back meanwhile is `conflict` / `taken_back`, and nothing is written.

The hand-over's `only_armed` flag means the same (`TestHubWatchmanHandOver_OnlyArmed`), but the phone does not send it: a tower that predates the flag would read it as a hand-over and arm the session again. An older tower refuses the two edit kinds as unknown, so nothing arms.

### Start with Watchman

- **Order of checks** in `watchman_start`: a Watchman (`not_supported`), the grants, the params, `startPlace` with `watchmangoal.Preflight` (before any session: `watchman_working`, `goal_reached`, and the hand-over's `stale`, `merge_unset`, `reviews_unset`, `reviews_changed`), then the uploads.
- **Launch.** It launches with `StartRequest.ForWatchman`, without plan-first. A default agent Watchman cannot take (`Caps.Unguarded`; Antigravity today) is refused before any row, `not_supported` with the agent named. Then it checks Take back again, nudges, and names an untargeted session from its brief.
- **Waiting for a plugin.** An agent whose hooks run in a plugin (OpenCode) must report first (`awaitHookPlugin`): 30 s at most from the run's own mark. A login profile and a worktree's setup come before the mark and do not count; a run without a mark is waited for 30 minutes. A silent plugin is refused by the hand-over (`conflict` / `not_agent`); a run that ended meanwhile is `session_not_running`. A session whose target is already with Watchman stays covered either way.
- **Hand-over** then goes through the ordinary path, with the phone's origin.
- **The answer.** A failed echo *with* `session_id` (and `code` on a `conflict`) means the session runs without Watchman; `session_not_running` means it ended. `outcome_unknown` with an id means the hand-over was not confirmed; without one, that a session may have started. A failed echo without an id means nothing started.
- It is claimed begun (`NonIdempotentKinds`), echoes `received`, and both kinds expire after 24 h (`sessionRequestKinds`). The heartbeat carries `capabilities.watchman_start: "on"` when the hub has a Watchman; without it the phone says "Update Watchtower on your tower".

### Judging a decision

`watchman_feedback` is **OK** or **Correct…** on a decision line. It is `db.WatchmanItemFeedback`, the compare-and-set the Desktop's `WatchmanFeedbackQueries` runs (same predicate, `TestWatchmanItemFeedback_SamePredicateAsTheDesktop`), so the first judgement wins wherever it was made.

- The same judgement again is `applied` (a replay after a lost echo); another one stored is `conflict` / `judged` ("You already judged this decision"); an item that is not a finished twin decision is `conflict` / `not_judgeable`; a gone item is `not_found`; a blank correction is `invalid_params`. A text over 4000 characters or 16000 bytes is `invalid_params` too, and the text a result echoes is clipped to the same limit.
- It nudges `watchman_session`, is idempotent (not claimed begun) and waits queued while the Mac sleeps.
- **The hub only stores the correction**, with the sending device in `feedback_device` (empty for the Mac's journal). The Mac app's courier types it into the item's session, only while that session runs on the Mac with bracketed paste and the phone still holds the typing grant (PROJ-16), read right before the try. It never starts a session and never copies ([watchman-journal.md](watchman-journal.md), "Correct…").
- The phone then reads `correction_sent_at` as "Sent to the session", `correction_problem` as "Not sent — <reason>. Retry it in the journal on your tower." and `correction_unconfirmed` as "The session did not confirm it: it may have been sent. Look at its terminal on your tower." With none (an older Mac never reports) it says only "Saved. Your tower sends it to the session when it can."
- Learning reads it like a Mac judgement (`TestJournalSource_PhoneJudgementBecomesPrecedent`).

### Draft

The draft is one model call the owner asked for, at most 90 s; past the 30 s handler deadline it is `held`. It fails with "Couldn't draft — write them yourself". A process stop in the middle is `outcome_unknown`, and the phone asks again.

## The Watchman chat

- **Which chat.** It is the Mac's own `watchman_goal` conversation of the goal the record shows (`watchmangoal.ShownGoalTarget`): the nearest goal from the session's target up when the session is handed over, itself or through a target above, or when that goal is reached; else its own target's. The record's `progress` is that goal's too. `watchman_chat_start` opens it; `conflict` / `stale` when the shown goal is another target's by now (`TestHubWatchmanChat_StartsTheShownGoalsChat`).
- **Turns** go the Tune path ([go-hub-tune.md](go-hub-tune.md)). The child runs `--compose watchman_goal --tools chat --surface watchman` bound to the target, so it has the tools of `tools.SurfaceWatchman` ([watchman-chat-sessions.md](watchman-chat-sessions.md)) and nothing else. It always carries `--turn-origin phone` with the device's grants, and no `--purpose` (`composedChats` in `tune_runner.go`, `TestTuneRunner_WatchmanTurnArgv`, `TestTuneRunner_WatchmanTurnMountsItsSurface`).
- A resend with the same `client_key` is the same turn, after a hub restart too (`TestHubWatchmanChat_RetrySameClientKeyOneTurn`).
- **Cards.** The tools run in the turn with no card; a card exists only for an owner's `ask` trust row. It is the Inbox's (`a<action id>`). Each of the newest 10 pending proposals in `tune_feed` also carries that card (`card`, the Go `inbox.Card` JSON as a string, `folder_id` 0; `inboxfeed.ProposalCards`), so the phone can answer it before its `inbox_card` record arrives: `tune_feed` publishes ahead of the Inbox kinds.
  - Only a row Needs approval shows is carried (`db.AwaitingOwnerClause`), clipped as the phone's Inbox clips it. Past the budget the cards are dropped first, oldest first, before any of the chat (`TestTuneFeed_PendingProposalCarriesItsCard`, `TestTuneFeed_CardsDropBeforeTheChat`).
  - The phone answers with `inbox_act`'s approval, the Inbox's own path: the `permissions` grant and the digest of the args the owner saw (`TestInboxAct_WatchmanChatRowNeedsPermissions`, `TestInboxAct_WatchmanChatCardRunsOnce`, `TestInboxAct_WatchmanChatApproveNeedsItsOwnDigest`).
  - A done row carries `surface` and, for a session tool, a fixed result `line`.
- **`session_closed`** (control op, `hub.OpSessionClosed`). The chat's `close_session` runs in the CLI's child, which tells the hub which session it dropped (`WorkbenchID`, `SessionID`). The hub writes nothing. It relays `EventSessionClosed` to the Desktop only after its own database confirms the row is gone. A row still there is refused (`ErrClassBadRequest`); no database or a failed read is `ErrClassFailed`. So the Desktop never drops a live row.

## Failures, replays and races

- **After the commit.** A sidecar or git hook failure does not undo a hand-over: the echo is `applied` with a `warning`, and the daemon's upkeep repairs both at its next cycle, as it does when the hub stops between the commit and the effects (`TestHubWatchmanHandOver_WarnsWhenEffectsFail`). The effects cover every armed session; the hook warnings are only those of the session acted on (`SyncResult.Hooks`, `TestHubWatchmanHandOver_WarnsOnlyAboutItsOwnHooks`). A folder outside any git repository needs no hooks; one whose checkout git cannot inspect counts as failed.
- **Undo names its Take back.** `taken_at` from the Take back's result goes back in the undo as it is. A newer Take back (the Mac's) is `stale` and stays. A Take back that found nothing has no `taken_at`, so no undo. One that released replaced sessions names them in `warning` ("Released with it: session 12"), its undo too ("Back with Watchman too: session 12").
- **A Take back supersedes what the hub accepted before it.** A hand-over or an undo still preparing, past its deadline too, does not arm a session taken back since: it ends `conflict` / `taken_back` and writes nothing, also when that Take back found nothing armed.
  - `Running.takeBacks` counts the Take backs per session. A hand-over remembers the count it was accepted at and compares it inside its `BEGIN IMMEDIATE` transaction. A Take back counts itself before it asks for the write lock, so either the check sees it, or it waits for the hand-over's commit and removes the row.
  - The count is per process, as the late work is: it outlives a hub restarted in the process, and after a process stop nothing held is left to arm (`TestHubWatchmanTakeBack_SupersedesHeldHandOver`, `TestHubWatchmanTakeBack_SupersedesHeldUndo`, `TestHubWatchmanTakeBack_SupersedesAcrossHubRestart`, `TestHubWatchmanTakeBack_RacesHandOver`).
  - A Take back on the Mac or in the CLI does not raise the count. There `HandOver` compares the arming it read when it began with the one in its transaction (`TestHubWatchmanHandOver_TakenBackElsewhere`). One made before that first read is not seen.
- **Replay** (`TestWatchmanActions_Replay`). A second delivery gets the stored echo. A hub that stopped before the outcome was stored answers a hand-over, an undo, a goal, a goal edit and an instruction edit `outcome_unknown` and never runs them again, so a cut-off edit is never replayed over a newer one. It runs a Take back again, which ends in the same state and keeps the first undo copy.
- **Expiry.** A hand-over and an undo older than 24 h expire (`sessionRequestKinds`); a Take back and a goal live the usual 7 days. Work that outlives the 30 s deadline is `held`, then echoed late ([go-hub-actions.md](go-hub-actions.md), "Late outcomes").
- **Races.** The Mac, the CLI and the phone write the same rows in `BEGIN IMMEDIATE` transactions. For a goal the first writer wins and the later one is `stale`. For arming and for the instruction the last one wins. A Take back is never refused as stale.

## `watchman_act`: his settings

One action kind carries Watchman's tower commands (`handlers/watchman_act.go`): params `{command, params}`, `params` being the command's generated request. `watchmanCommands` is a closed table, command to grant (`permissions` or `chat`) and idempotency: `watchman.settings_set` and `watchman.merged`, both `permissions` and idempotent. A new command is one more row. The handler reads the device row at each call and passes the grants it holds in `tower.Origin.Grants`.

- **Refusals**, nothing written: a missing grant `device_not_allowed`; an unreadable device row `write_failed`; a command outside the table, no tower or `MobileSync` `off` `not_supported`; unreadable params `invalid_params`. The tower's own refusal maps as for `inbox_act` (its sentence, `result.code`).
- **No result when applied.** The processor repeats a stored outcome without asking the handler, so after a revoke it would still hand out what the result held (`prev`, the old goal).
- **A 10-minute window** (`watchmanActMaxAge`): a save made while the Mac was away is `expired` instead of overriding a newer choice made on the Mac. The phone stops waiting after the same time (`WatchmanSettingsModel.answerWindow`; change both together) and withdraws the action from its outbox if it can. A Retry is a new action dated at its tap.
- The age is counted from the phone's clock, which may run `MaxClockSkew` (300 s) ahead. So a save that could not be withdrawn can still be applied up to that long after the phone gave up.
- **Taps of an older phone's project console** (`orchestrator.undo`, `.confirm`, `.clear`, `.now_refresh`, and a `tune_turn` in the `orchestrator` context) answer `not_supported` ("The project console was removed — talk to Watchman in a session's goal chat on your Mac").
- The hub publishes `orchestrator_feed` (Watchman's log and the merge cards, through a record allowlist) and `orchestrator_setup`; the `workbench_only` setting keeps both and the `watchman.*` rows.
