# Watchman — the session's Watchman view on the Mac

One session of a goal, the umbrella, shows `WatchmanSessionView` in place of its terminal (`SessionWatchmanView`): the side panel with the goal and its tasks, and the goal's chat. The goal's other sessions keep their own terminal and Workchat, and the owner can write there ([watchman-owner-lines.md](watchman-owner-lines.md)). So does a session handed over with no goal; the plain `WatchmanLegacyPane` is only what a view left open shows when there is no goal to read.

Overview: [watchman.md](watchman.md). Guide: [watchman-view.md](../guide/features/watchman-view.md). The chat: [watchman-chat.md](watchman-chat.md). Specs: `docs/superpowers/specs/2026-12-09-watchman-mode-design.md`, `2026-12-25-watchman-fewer-handoffs-design.md` part 2, `2026-12-29-watchman-manager-design.md` part 5, `2026-12-31-watchman-sub-sessions-view-design.md` parts 1 to 3.

## Which session shows the view

- **The order**, among one workbench's live covered sessions that show the same goal: one with its own arming row, then one bound to the goal's target, then one with no parent, then the lowest id. It is computed on every read and never stored.
- **Twins**: Go `db.WatchmanUmbrellas` (the phone's record) and Swift `WatchmanUmbrellaQueries` (the Mac) share the cases in `internal/db/testdata/watchman_umbrella_cases.json`.
- **Two questions.** "Watchman has it" is `WatchmanArmedState.isArmed`. "It shows the view" is `showsWatchmanView`. A covered session that is not the umbrella keeps its terminal, strip and ask drawer, and is still guarded.
- **When the umbrella changes** (the old one finishes, a better one is handed over) an open view moves to the new one with all it holds: Progress, a drill-in, folds, a correction being written (`movedViews`, `WorkspaceLayout.reconcile`, `WatchmanOpenViews.follow`). A split that would show the view twice closes to one pane. After a finish the next session by the order takes the view; a session taken back stays in its own mode.
- A notice of a task and the menu bar's count go by goal: the notice opens the umbrella, and the count has one per goal.
- **Waits for the owner** (`db.WatchmanSessionsWaiting`, the same fixture): an item left to the owner that is still open, a merge that is the owner's and has not landed, or an open ask or permission prompt that Watchman is not deciding.

### The line in the other sessions

`WithWatchmanLink` on the strip says `With Watchman · “<title>”` and opens the umbrella (`openUmbrella` reads the list again first; one that is gone says "That session no longer exists.").

- It stands in place of the **Watchman** button. Its context menu has **Instruction…** and **Journal**. A session with an arming row of its own keeps a short **Watchman** button, whose menu starts with the line and ends with **Take back**.
- **Take back** of a session without its own row is where the hand-over is: on the umbrella's **Watchman** button or on the target's panel.
- It replaces **↖ from** when that names the same session. In a split it is the shield alone. On a narrow strip **↖ from** is cut first, then the line; the buttons never are.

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

- The oldest session at work can be the umbrella. Its own conversation is then behind the view, and the owner writes to it through the goal's chat.
- A change of the umbrella while the app is closed is not followed at the next start: the old one opens in its own mode.
- The "Serves" line and commit hashes are not stored, so they are not shown.
- "Couldn't judge · retry" has no button; the daemon retries.
- A split of a session's terminal and Workchat becomes one Watchman view when Watchman takes the session. Once the layout changes meanwhile, Take back brings back one pane, not the split.
