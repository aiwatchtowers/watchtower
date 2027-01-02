# Watchman — the session's Watchman view on the Mac

A session handed over with a goal shows `WatchmanSessionView` in place of its terminal (`SessionWatchmanView`): the side panel with the goal and its tasks, and the goal's chat. A session with no goal keeps the plain `WatchmanLegacyPane`.

Overview: [watchman.md](watchman.md). Guide: [watchman-view.md](../guide/features/watchman-view.md). The chat: [watchman-chat.md](watchman-chat.md). Specs: `docs/superpowers/specs/2026-12-09-watchman-mode-design.md`, `2026-12-25-watchman-fewer-handoffs-design.md` part 2, `2026-12-29-watchman-manager-design.md` part 5.

## Model

`WatchmanSessionViewModel`, one per session, reads `WatchmanSessionSnapshot.read` every 2 s (`WatchmanGoalQueries.panel`, `WatchmanJournalQueries.decisions`), and Progress when the goal moved, else every 15th tick (`WatchmanCenter.progress`, that is `watchman progress --workbench W --session S --json`).

- A failed later read keeps the last good one and shows the stale banner; a failed first one offers Retry. A cut-off Progress reply is `progressUnreadable`, never a half table.
- A drill-in whose criterion or decision is gone after a goal edit closes. Words are in `WatchmanSessionCopy`.
- The view only reads the panel's rows; the writers are the judge, the owner's goal edit and a Take back ([watchman-goal.md](watchman-goal.md)).

## Side panel (`WatchmanSidePanel`)

- **Sections**: the goal with `WatchmanProgressBars`, Done when, In work, Next, merged, Decisions, Merging. `WatchmanPanelPlan` (WatchtowerCore) groups the tasks by `WatchmanPanelStage`; merged wins over blocked. A goal without sub-tasks that is itself held is the one row of In work.
- **A held task** has a second line with its question or step and is `needs you` or `waiting`, as `watchmanblock` says ([watchman-blocks.md](watchman-blocks.md)); its card `WatchmanBlockCard` is in the task's detail.
- **Layout**: `WatchmanBarLayout` gives a stage with a task at least 3 pt. `WatchmanRowLayout` caps a trailing note at 40% of the row and never reports more than the offered width. Unfolded lists are view state keyed by the goal's target (`WatchmanPanelFolds`). Shots: `watchman-panel-*`.
- **Criterion lines** (`line(of:)`) come from `Progress.Criteria`; tasks are named by their numbers in the plan. "All tasks merged · 1 criterion needs a rewrite" shows only when `held_by_rewrite` agrees with the panel's own count, because the flag can outlive a task that went back to review.
- **A row's second line** for a task that is not blocked is the first of: a line of Watchman's that failed or waits 5 minutes (`AgentLineState`), a stall, the open tool call (`now_since`, `long_call`). The task's detail says the same (`stuckNote`).
- **A stall** reads "Stalled: no step for 12 min · restarted at 12:31", from `stalled_since` (`watchman_stalls.stopped_at`) and `restarted_at` (the last `watchman_starts` row with cause `restart` that did not fail). Without `stalled_since` there is no line. A restart that failed half-way shows only the first half.
- **The session on the goal itself** has no row: its stuck line (`Progress.RootLine`) stands under the bar; on a reached goal only a failed one.
- **"The tasks are elsewhere"** lists `Progress.Elsewhere`; a press opens the target ([watchman-board.md](watchman-board.md)).
- **Decisions said in the chat** (`SessionDecisionQueries.saidInWatchmanChat`, the mirror of Go's `db.OwnerChatDecisionSQL`) join the Decisions list, are never new, and open `WatchmanOwnerDecisionDetail`.

## The feed

`WatchmanFeed.messages` turns Watchman's notes (`client_key` `watchman:item:<id>`, `watchman:reached:<rev>:<ns>` and the other `watchman:` keys) into system rows: decision lines and the reached report.

**OK / Correct…** on a decision line write the same `watchman_feedback` row as the journal. Writers: the journal, this view and the CLI; the first write wins and the rest read it back. An OK shows from the press on (`isOKd`), before any reread; a failed save brings the buttons back with its line.

## Goal reached

The report card offers **Finish session** (the Mac's cleanup screen), **New goal…** (the hand-over sheet again) and **Progress ›**. The workspace keeps the Watchman pane of a session whose goal was reached across a restart (`WorkspaceLayout`, `testReachedGoalKeepsWatchmanPane`).

## Limits

- The "Serves" line and commit hashes are not stored, so they are not shown.
- "Couldn't judge · retry" has no button; the daemon retries.
- A split of a session's terminal and Workchat becomes one Watchman view when Watchman takes the session. Once the layout changes meanwhile, Take back brings back one pane, not the split.
