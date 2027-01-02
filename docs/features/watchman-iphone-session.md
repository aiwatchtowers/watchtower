# Watchman — a handed session on the iPhone

The session screen, the hand-over, the start with Watchman, progress and judging decisions on the iPhone. Part of [watchman.md](watchman.md). The goal's chat there: [watchman-iphone.md](watchman-iphone.md). Settings: [watchman-settings.md](watchman-settings.md). Wire formats: [go-hub-watchman.md](go-hub-watchman.md). Guide: [iphone-watchman.md](../guide/features/iphone-watchman.md).

Specs: `docs/superpowers/specs/2026-12-26-phone-watchman-design.md`, `docs/superpowers/specs/2026-12-29-watchman-manager-design.md` §5.6.

## The session screen

Kit `WatchmanSession` decodes the record `watchman_session-<session>`. `WatchmanSessionViewModel` (one per session, from `WatchmanSessionCenter`) and `WatchmanGoalForm` hold the screen. `SessionScreen` opens everywhere a session opens.

- **Armed with a goal, and no other session shows it**: the Watchman screen (goal card, **Chat with Watchman**, latest journal lines). Otherwise the workchat.
- **The goal's other sessions** (`umbrella_session_id` of the record) open their own workchat, where the owner can write. A line on top, **With Watchman · “…”** (`WithWatchmanLine`), opens the session that has the Watchman screen. The Watchman menu stays as the shield in the header.
- **When the goal's Watchman screen moves** to another session, an open overview, chat or drill-in follows it (`GoalFollow`, `AppNavigation.goalsOnScreen`). An older tower sends no umbrella: each session of the goal has the Watchman screen, and an open screen stays with its own session.
- **The goal shown** may stand above the session's own task (`watchmangoal.ShownGoalTarget`, the Mac's `shownGoalTarget`), when it is held through a target or its parent. Progress, chat and **Goal and criteria…** then belong to that target. The chat pane is keyed on it, so a move opens the new chat.
- **Armed without a goal**: the workchat; **Goal and criteria…** sends `watchman_goal_edit`, **Instruction…** `watchman_instruction_edit`.
- **A reached goal** shows **Finish**, **New goal…** and **Progress** over the workchat.
- **The ⋯ menu** has **Hand to Watchman** while not armed; while armed **Progress**, **Goal and criteria…**, **Instruction…**, **Journal for this session** and **Take back**. A session held only through its parent or target has neither **Instruction…** nor **Take back** (`hasOwnArming`).
- **Journal for this session** is the record's `journal`: today's finished items this session raised itself, merges left out, at most 50 (`watchmangoal.LoadJournals`). `[]` is nothing today; a failed read or an older tower sends no field, shown as "Journal unavailable", never as the goal's shared timeline (`TestWatchmanSessionSlice_JournalAbsentOnlyWhenUnread`, `TestWatchmanSessionSlice_JournalIsTheSessionsOwn`).
- **Take back** shows a toast for 8 s. Its **Undo** works only until 30 s after the applied take back (the tower keeps it 38 s) and sends `taken_at` back unchanged. A session still held through a target above gets the "#N is still handed over…" line instead.
- Progress, task and criterion pages hang off the session screen, so a take back elsewhere keeps them open; they say "gone" when their item leaves the record.

## Start with Watchman

Watchman always has the shield (`shield.lefthalf.filled`), never colour alone.

- A workbench lists its armed sessions in **With Watchman** below **Asks**: one row per goal, and under it a line such as **2 sessions** with **1 waiting for you** that opens the goal's other sessions (`WatchmanFoldStore` keeps it per tower and goal, on this phone only). A session whose umbrella is not in the list has a row of its own. The workchat header has a shield button exactly when **⋯** has **Hand to Watchman**. Of a board target's **Sessions on it** only the session that shows the goal has the shield. A board target has a **Watchman** button, and **New session** has **Who runs it** (**Me**, **Watchman**).
- **Start with Watchman** sends `watchman_start`; the form's draft is `watchman_start_draft`. The tower answers `held` with the session as soon as it runs. A launch slower than the handler's deadline answers `held` without a session, and the id comes with the late final echo.
- One start of either kind per target or workbench is on its way at a time: another press sends nothing.
- **A start that did not finish** stays on the phone with its goal and criteria. Only **Dismiss**, an applied hand-over, a record that shows it, or a new Watchman start of the same target or workbench removes it. An ordinary start never does. A start whose target left the board shows in New session, and a new start there does not remove it. **Not delivered** offers no **Retry** for a start the tower answered and never finished.
- An applied hand-over sent from the form that start filled settles it. That link does not survive a relaunch; then only the same goal, target and workbench settle it.

## Hand-over

- **Which agents**: `canHandOver` reads the agent from the `terminal_session` record and `caps.unguarded` of the bundled registry (`AgentSessionCapabilities.canBeHandedToWatchman`), the Mac's rule. An agent this build does not know, or a session without a record yet, is not offered. A session already held shows as held whatever its agent.
- **Who merges**: the sheet never arms past a choice nobody made. `merging` unset asks **Who merges on this project** and sends `auto_merge`; stored is read-only; missing (an older Mac, unreadable) gives no **Hand over** and a line that says why. Go checks it too (`merge_unset`), and a choice stored between the send and the write stays.
- A drafted goal is tagged **drafted from #N** and sends `drafted_from` with `drafted_criteria`: only the criteria the draft wrote get the mark. Without the list, from an older phone, every new criterion does.

## Progress

- The With Watchman row, the panel and the goal line say "7 of 10 tasks", or "No tasks under the goal yet". No bar of criteria is drawn.
- `WatchmanProgressRows` builds the screen: groups that are elsewhere (facts only), the tasks with the tower's `number` (the place in the whole plan; an older tower sends none and the place in the list is used), and each criterion with what it waits for.
- A task has one second line: Watchman's line that waits 5 min or failed, else the stall, else the open call with its time. The stall line needs the published `stalled_since`.
- The words and rules are `WatchmanGoalProgress` in `WatchtowerInterface`, shared with the Mac.
- "All tasks merged · 1 criterion needs a rewrite" needs both `held_by_rewrite` and the payload's own count with every task merged, because the tower reads the flag before it counts.
- **While the Mac sleeps** times stop at the later of the data's time in its last heartbeat (`MacReachability.asOf`) and the record's own (`WatchmanClock`), since the heartbeat can be older than the record.

## Judging a decision

- A decision line of the chat (`goal.decisions[].message_id`) and its detail carry **OK** and **Correct…** while it is new (`WatchmanJudgeRow`; Kit `WatchmanFeedbackModel`, one per hub).
- A sent judgement says "Sent — waits for your tower" until the record shows it, after a relaunch too. A refusal shows the hub's sentence with **Dismiss**. The record's judgement wins over the phone's own.
- A refusal whose decision no record shows any more (`strayProblems(in:)`) shows over its own session's screen, or over every session's when none is known, until **Dismiss**.
- The task detail has **Serves** and **Changes**, the criterion detail **History**. **In chat** does not scroll to the line.

How a phone's correction reaches the session: [watchman-journal.md](watchman-journal.md).

## Who wins

The record is the truth: a hand-over, take back or goal written elsewhere moves the screen when the record arrives. A goal edit carries the revision it was made on; an older one is refused `stale` and the sheet says "Changed elsewhere — reload". A refusal that lands after the sheet closed shows over the screen, and **Dismiss** drops its outbox row.

## Limits

- The phone says "blocked" for both of the Mac's words ("needs you", "waiting").
- It does not show finished sessions, so a finished parent is taken back on the Mac.
