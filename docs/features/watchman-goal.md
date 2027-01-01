# Watchman — the goal: hand-over, judge, goal reached

A session is handed to Watchman with a goal and a list of criteria. The judge decides which criteria are met, and when all are met and the plan is finished, Watchman gives the session back. This note covers the goal tables, the hand-over, the judge, the links between criteria and tasks, the close after a merge, and who approves design, spec and plan.

Overview: [watchman.md](watchman.md). Contracts WATCHMAN-07, -08, -09 in [docs/inventory/watchman.md](../inventory/watchman.md). Guide: [watchman-view.md](../guide/features/watchman-view.md). Specs: `docs/superpowers/specs/2026-12-09-watchman-mode-design.md`, `2026-12-10-watchman-checkpoints-design.md`, `2026-12-29-watchman-manager-design.md`.

## Tables

- `watchman_goals` (00224): one row per target. `goal` (1..500 runes), `revision`, `updated_by` (`owner_ui`/`owner_chat`/`owner_phone`/`watchman_start`; `orchestrator` stays in the CHECK for old rows), `judge_due_at`, `judge_failures`, `judge_runs_day`/`judge_runs`, `judged_at`, `reached_at`, `plan_finished` (00284), `merge_cap` (00286), and the check-in and start-turn columns ([watchman-checkin.md](watchman-checkin.md)).
- `watchman_criteria`: at most 12 per goal, 300 runes each; `verdict` `open`/`met`/`not_met`, `why`, `evidence` JSON, `uncheckable`, `rewrite_card_rev` (00284).
- `watchman_criterion_events`: append-only; `by` `judge`/`owner_edit`/`watchman_start`. It feeds a criterion's History and the timeline.
- `watchman_criterion_tasks` (00284): which tasks deliver a criterion.
- `watchman_takebacks`: what Undo of a Take back restores.

A target's deletion takes its goal and criteria with it (`ON DELETE CASCADE`) and, through the trigger `targets_watchman_chat_ad`, its goal chat and queued drafts. Events and takebacks have no foreign key: the upkeep prunes the events of gone goals (`PruneWatchmanCriterionEvents`) and old takebacks (`PruneWatchmanTakebacks`).

## Writers

| Data | Writers | Who wins |
|---|---|---|
| Goal text, criteria texts and order | the hand-over sheet and Goal and criteria… (`watchman goal set`, `arm --hand-over-file`), the phone (hub actions), an approved card of the goal's chat, the start turn once | one transaction replaces the goal and the whole list and bumps `revision`. Every writer passes the revision it read; a moved one is `ErrStale` ("Changed elsewhere — reload"). An unchanged criterion keeps its row and verdict; a changed or new one starts `open` and logs an event |
| Verdicts, `why`, `evidence`, `judged_at`, `uncheckable` | the judge only (WATCHMAN-07) | compare-and-set on `revision`: an owner edit during a run makes the run's write a no-op, and the next trigger judges again |
| `plan_finished` | the judge alone, as its run ends (`judgeRun.settle`) | the same compare-and-set. An edit does not clear it but makes a run due, and a reader trusts it only while no run is due |
| `rewrite_card_rev` | `orchestrator.CheckinAdmit`, in the transaction that files the card of a goal rewrite | a second card for that criterion at that revision is refused; an edit makes a new row and a new revision |
| `watchman_criterion_tasks` | the chat tool of the same name; the goal's writer (keeps the rows of an unchanged text); the cascades | one transaction each, the last one wins; a list made from an older revision is refused |
| `watchman_arming` | the owner (CLI, hub, `HandOver`, `TakeBack`), goal reached, `PruneWatchmanArming` | goal reached deletes a row only if its `armed_at` is the one the judge read, so a Take back and Undo in between wins. The prune never takes the row of a session whose close after its merge is owed (`watchmanCloseDueSQL`) |
| `watchman_takebacks` | `TakeBack`, `UndoTakeBack`, the upkeep prune, a new hand-over | one transaction with its arming change; an Undo after a prune or a new hand-over is refused |
| The goal's chat | the owner's turns, the twin's lines, the goal-reached report | see the table in [watchman-checkin.md](watchman-checkin.md) |

## The hand-over

`watchmangoal.HandOver` (`internal/watchmangoal/handover.go`) is one transaction: the goal, the criteria, the session's instruction, a target for a session that has none (made from the goal), `auto_merge` only while the project has no row, the review choices, and the arming. A failure writes nothing.

- **Adoption**, only for a session that had no target: the session's own targets move under the new one (`db.SessionAdoptableTargetsTx`). One moves when it is top-level and open, this session wrote a status to it, and neither it nor anything below it has a goal, another bound session or another session's status (a session being deleted does not count). Take back leaves them where they are.
- **The line**: `**Handed over** · <session title> · N criteria` in the goal's chat, in the same transaction, key `watchman:handover:<armed_at ns>`. A session that an arming above already covered gets no line and no message.
- **The message**: after the commit, `HandedOverText(goal)`, the text the brief carries too, is queued for the session and tied to the armed goal, so it is not typed into a session taken back meanwhile. A session with no live run gets none; its next brief says the same. A failed insert is logged, not retried. The text asks what done means, which tasks are left and what blocks the work; the start turn reads the answer.
- **Who merges, who approves** are checked first, in that order: a new hand-over is refused until the project has chosen both (`ErrAutoMergeUnset` with hub code `merge_unset`, then `ErrReviewsUnset`). The Mac's sheet and the phone ask for the choices and send them with the hand-over. Exceptions and storage: "Who approves the design, the spec and the plan" below.
- **Without a goal** `arm` is refused. A session armed earlier with no goal keeps the plain look, with no decision lines and no judge, until Goal and criteria… gives it one. `arm --all-running` refuses the whole batch and names the blocking sessions; only the tray filters those out, counts them and passes `--only`.

**A handed session's own targets** (`internal/tools`): `create_targets` puts the new top-level targets of a session handed over with a goal under that goal and returns a `note`; a failed session or goal lookup fails the call with nothing written. `set_session_target` warns when the new target is outside the goal's subtree, or when the session has no target any more; it is never refused.

**CLI**: `watchman goal get|set --target N` (`set` takes the revision it replaces, `0` for none), `watchman goal draft` with exactly one of `--target N` or `--session N` (one model call; writes nothing), `watchman goal merge-cap`, `watchman arm --hand-over-file F`, `watchman progress --workbench W --session S`. `goal set`, `goal merge-cap`, `arm` and `disarm` are owner verbs, refused under an AI agent's markers; `goal get`, `goal draft` and `progress` are open to agents.

## Take back and Undo

Take back removes the arming row and keeps a copy for Undo; the goal, criteria and instruction stay. The copy lives 38 s (`db.WatchmanTakebackKeep`: the 8 s toast and 30 s of grace). A later Undo is `ErrTooLateToUndo`, as is one for a session that finished or was armed again.

## Which goal a session shows

`watchmangoal.ShownGoalTarget` and `shownGoalTarget` in `WatchmanGoalQueries.swift` are the same rule in Go and Swift: under an armed target, handed over itself or covered from above (`db.WatchmanSessionRowCovers`, `WatchmanArmingQueries.rowCovers`), or when that goal is reached (its card stays after the reach deletes the arming), it is the nearest goal from the session's target up. Change both together.

## The judge (`internal/watchmanact/judge.go`)

- **Triggers** set `judge_due_at` to now + 2 min, and a later trigger never moves it later: a target under the goal going `done` or `dismissed`; a task created under, moved into or out of, or deleted from the goal's tree (`markGoalsDueOnParents`); a task's review round ending; the agent going idle with no open task; the owner editing the criteria.
- **Loop**: its own daemon loop (`internal/daemon/watchman_judge.go`), once at start and then every 60 s, one pass at a time under `watchman-judge.lock`, outside the twin's pass lease. The due time is in the database, so a restart loses nothing.
- **Which goals**: `WatchmanDueGoals` through `WatchmanGoalArmed`. Armed means an arming row on the goal's target or a target under it, or on a session bound to one of them that is not being deleted, or a target-scope arming above. The walk down stops at a target with a goal of its own: it counts for that goal only. A session armed on a target above does not count, and a parent loop counts as not armed.
- **One model call per run**, purpose `watchman.judge`, with no daily limit (`judge_runs` only counts).
- **Evidence**: Go checks a criterion's first 12 refs (`judgeRefsMax`); later ones are dropped and do not matter. A `met` with no ref, and any verdict with a checked ref that does not check out, is written `open` ("evidence not found"); only an `open` verdict keeps the refs that are good. For a `not_met`, a review ref needs no approval and a target ref needs no `done`.
- **Failure**: a failed call writes nothing and moves `judge_due_at` 2 min times the failures ahead. The third failure shows "Couldn't judge · retry"; the daemon retries, there is no button.

## Goal reached (`internal/watchmanact/goal_reached.go`)

The goal is reached when every criterion is `met` and the plan is finished (`readPlan`).

- **The plan** is the leaf targets under the goal's target, without that target itself and without `dismissed` ones. A leaf is a target with no sub-target other than dismissed ones (`watchmanLeafSQL`, `WatchmanGoalTasks`).
- **A task is finished** when its status is `done`, or, with `auto_merge` `off` only, when it is `in_review` with an open PR whose review converged. Anything else keeps the goal open.
- **The umbrella**: with `auto_merge` `all` and an umbrella branch that is not the default one, the umbrella must also have landed in the default branch with no work on it since. With `umbrella` its PR may stay open; with `off` it is not looked at.
- **The writes**, in one transaction: the arming rows go (compare-and-set on `armed_at`), `reached_at` is set, the report goes into the chat. A notification follows. It never merges and never closes the session (WATCHMAN-08). A session still waiting for its close after a merge stays open for the owner, because the arming that allowed the close is gone.
- Any owner write of the goal clears `reached_at`.

## The tasks a criterion waits for (`internal/watchmangoal/criterion_tasks.go`)

- **The tool** `watchman_criterion_tasks(criterion, revision, target_ids)` replaces the task list of one criterion, named by its position from 1. Only an explicit `[]` clears it; `null` or a missing list is refused. At most 30 tasks, each a leaf under the goal now. It changes no text, verdict or revision, so it makes no judge run due. It runs without a card (trust seeded by 00284) and needs the Typing grant from the phone.
- **A task that leaves**: a dismissed task, one moved out of the goal, and one that got tasks of its own keep their row, and every reader leaves them out (`criterionLinks`), so they count again when they come back. A deleted target takes its rows with it.
- **Uncheckable**: the judge answers `checkable` for each criterion. `false` means that nothing could settle the text; a missing answer means it can be checked, so a later run may take the mark away. The verdict stays `open`, and an edit of the text removes the mark.
- **The new text of an uncheckable criterion** goes through `watchman_goal_set`: a card in a check-in, or the start turn's one write. One card per criterion and revision: `rewrite_card_rev` commits with the card's row, so a crash leaves both or neither, a rerun files no second one, and a declined card is not filed again. Goal cards from the owner's own turns carry no mark and are counted by their row at that revision. One function (`rewriteProposed`) answers for the data's `rewrite_proposed`, for the admission of a card and for the quiet slot.
- **A missed card is tried again**: while a criterion is uncheckable with nothing proposed, an unchanged slot is not quiet (`RewriteCardMissing`), for up to three check-ins (`maxRewriteTries`) since it was judged or the goal was edited. They are counted from the chat's trigger rows, so a restart does not start them again.
- **A card that fails**: a check-in's card whose approval fails leaves its mark, so no check-in files another at that revision and the owner asks for a new text in the chat. An owner's card that fails frees the criterion.
- **Progress** (`Progress.Criteria`, one per criterion): `tasks`, `merged`, `waits_for`, `uncheckable`, and `judged_after_merge` (all its tasks are merged, the judge read it after the last merge, no run is due). `held_by_rewrite`: the plan is finished, no run is due, and every criterion not met is uncheckable, so only a new text can end the goal; never set with no task. It uses the judge's stored `plan_finished`, so it is as fresh as the last run: a task that went back to work is seen at once, one that went back to review is not.
- **Failures**: the tool checks the goal, the board and, in a check-in, the turn and the hand-over again inside its write transaction. A reader one version ahead of its tower takes a missing field for none.

## Close after merge (`internal/watchmanact/close_merged.go`)

- **Due** when the session's target is a done leaf and its last merge item landed, not by "Settle anyway" (`watchmanCloseDueSQL`, the rule of `MergedHeads`; items of the target's own repository folder only). The upkeep prune reads the same test, so the arming row stays only while the close can happen.
- **A refused close** (uncommitted or unmerged work, another session in the worktree) keeps the session and its arming row, and is tried again until the owner clears what holds it or takes the session back.
- **The Kept line** in the goal's chat says why. It is written when the reason differs from the last Kept line, or when the close stopped the agent since. A change of only a number or a commit id is no new reason. A close cut by the daemon stopping writes no line.
- **Who wins on `delete_requested_at`**: writers are the twin (`CloseMerged`, `SettleCloses`), a check-in's or the chat's `close_session`, the app's launch requeue, the owner's close, and a Take back or disarm (`db.LiftUncoveredCloses`, which lifts only a close the twin or a check-in recorded). The delete re-checks its own stamp and that the session is still handed over: the first to delete the row or change the stamp wins.
- **Recovery**: the twin records its close in `watchman_cursors` (`close_session:<id>`) with the mark, so the next pass runs a half-dead close again, and a row the app deleted first still gets its one "Closed" line. A check-in's close is recorded as `checkin`: the twin never finishes that one, the app's launch requeue does.
- **A Take back during a close** lifts the mark in its own transaction when nothing else covers the session: it is shown again and no "Closed" line follows. Not undone: the agent's stop, and a worktree or branch already removed. The close reads the coverage after the session host answered, last before each removal.
- **Limits**: a cleanup of a requeued row that already runs in the app is not stopped by a Take back. Merging two workbenches drops the `close_session:<id>` cursors, so a close that died half-way before the merge is left to the app's launch requeue.

## Who approves the design, the spec and the plan

Contract WATCHMAN-09; guide [watchman.md](../guide/features/watchman.md), "Who approves".

- **Keys** in `watchman_project_settings`: `review_design`, `review_spec`, `review_plan`, values `me` or `watchman`. A missing row reads `watchman`, so a session handed over before the choice goes on; an unlisted value reads `me`. A release is always the owner's and has no key; merges have `auto_merge`.
- **Pre-fill** (`ReviewPreFill`, `ReviewPreFillHint`, computed in Go for the Mac and the phone, never stored): the project's own value; else `watchman` when work is already handed over there; else the last project's saved value; else `me`.
- **The check** (`db.StoreWatchmanReviews`) runs in the hand-over's transaction before the arming row. A key the project has not stored is stored from the request, or the hand-over is refused with `ErrReviewsUnset`; a stored key that the request contradicts refuses with `ErrReviewsChanged`. The Mac's sheet and `arm --hand-over-file` send `reviews`; a target panel stores them first with `settings set --if-unset`; the phone gets `conflict` with `reviews_unset` or `reviews_changed`. `arm --all-running` refuses the batch and names the sessions (`WithoutReviews`); the tray leaves them out and counts them.
- **No check** for Undo of a Take back, a session under a target Watchman already has, and saving a goal on a session that is already armed. The same exceptions apply to who merges.
- **The twin** parks a review the project leaves to the owner, with no model call ([watchman-twin.md](watchman-twin.md)). Switching to `watchman` later does not take a parked review back.
- **Order of documents** (`internal/tools/workbench_doc_order.go`, every workbench session, handed over or not): design, spec, plan. A document is refused while an earlier one waits for an answer or was sent back; an approval or the owner's Dismiss lets the next one through, and an earlier one cannot be filed beside an open later one. The check runs again in the insert's transaction. `doc_type: design` is a mockup or layout; it has no reviewer agent, and a file named `…-design.md` stays a spec.
- **Writers of the keys**: Project setup and `settings set` (the last save wins per key; a screen sends only the rows it shows), the hand-over and `--if-unset` (neither overwrites), a workbench merge (keeps the stricter value; when only the merged-in project stored one, `me` moves over and `watchman` does not). No session tool writes them (`TestMCP_NoWatchmanSettingsWrite`).

## Limits

- The reached report has no duration, because its `since` goes with the arming.
- `watchmangoal.ClearTx` (and `watchman_cleared_goals`, which carries the revision over a cleared goal) has no caller outside tests: no product action takes a goal away from a target today.

## Tests

`TestWATCHMAN07_*`, `TestWATCHMAN08_GoalReachedDisarmsOnly`, `TestWATCHMAN09_*`, `TestHandOver_*` (`internal/watchmangoal/handover_test.go`), `TestPreflight_MatchesHandOver`, `cmd/watchman_reviews_test.go`.
