# Workbench: sessions panel and panes

The sessions panel lists a workbench's sessions and terminals; the page beside it shows one or two panes. This note covers the list, deletes, the keyboard, switching between sessions, plain terminals, and where an ask's drawer goes in a split. For the owner: [the guide](../guide/features/workbench/sessions.md). States are in [workbench-session-state.md](workbench-session-state.md), sub-session rows in [workbench-folders.md](workbench-folders.md), the overview in [workbench.md](workbench.md).

Contracts: PROJ-11 and PROJ-17 in [the inventory](../inventory/workbench.md). Spec: `docs/superpowers/specs/2026-10-12-sessions-panel-design.md`.

## The list

- `SessionPanelSections` (WatchtowerCore, pure) splits the rows: the main list in the saved drag order, and **▸ N finished** for sessions finished with no open ask, newest first. The fold is kept in `projects.finishedSessionsExpanded.<id>`.
- **The session on screen never jumps.** One that finishes in view keeps its place until another is shown. One shown from a folded group appears as a pinned row under the header. A resumed one returns to the main list.
- ⌘1…⌘9 number the main list, with the folded rows of a goal only while that fold is open, then the group's rows only while it is open; a pinned row has no number. The switcher and Go to… always list every session, the finished ones after the others.
- A row's second line comes from the [session report](workbench-session-report.md).

### A goal's other sessions

- While Watchman has a goal with several live sessions, all but the one that shows the view ([watchman-view.md](watchman-view.md)) fold under its row: `▸ 3 sessions · 1 waiting for you` (`GoalFold`). Closed by default; kept per goal and workbench in `projects.openGoalFolds.<id>`.
- The fold is flat and in the saved order, whatever session started which. Rows can be dragged inside an open fold. ↑ and ↓ pass over the line itself.
- **The session on screen stays visible** under a closed fold, as in the finished group. It has no number.
- The umbrella's row shows no count of sub-sessions. A finished session of the goal goes to **N finished**, not under its parent.
- A session whose umbrella is not listed has a row of its own. Nothing folds before the arming was read.
- **Limit**: in a split of two folded sessions, a closed fold shows only the one the panel highlights.

## Delete with Undo (PROJ-17)

- **✕ and ⌘⌫ ask nothing** only when the agent is not working: not live, or live and finished, idle or failed (`SessionDeletePolicy.isQuick`). Every other live session and every standalone terminal asks first.
- The row is hidden and its process stopped at once. The database is written only when the batch's 5 s Undo window ends (`PendingSessionDeletes.window`) or the app quits. **Undo** or ⌘Z brings the whole batch back untouched, not running.
- After the window the row is marked and its worktrees are cleaned up in the background; the row goes only after that. See "Deleting a session" in [workbench-cleanup.md](workbench-cleanup.md).
- **At quit** the marks are written in the quit's async phase, never on the main thread, for at most 8 s, with a panel after 0.5 s.
- A failed delete brings the row back with an error and never leaves it hidden.
- A close from the phone also writes `terminal_sessions.delete_requested_at`, and takes back only a mark with its own stamp.

## Keyboard

- A row click sends the keyboard into the session's terminal; Return on the panel's cursor opens the row and keeps the keyboard in the panel. A click on empty space, a header, ✕ or Undo gives it to the panel (`SessionsPanelKeyView`).
- The panel then takes ⌘⌫, ↑, ↓ (the cursor never starts a session), Return, Esc (back to the terminal), ⌘Z and Tab. It works only in the key window with no sheet up.
- **The latest action wins.** A click's request carries the keyboard event number of the click (`TerminalContainerView.keyboardEventCount`), so typing or a panel claim after the click beats it, also when the terminal appears later. A terminal covered by an ask drawer or a page screen takes nothing.
- AppKit gotcha: the list's table makes itself first responder on a mouse-down, whatever `refusesFirstResponder` says. The key view gives the keyboard back on the next turn. A move into the list from the keyboard (Tab, Full Keyboard Access) is left alone. The chat sidebar uses the same view and rule.

## Fast switches

- Switches finish out of order: a list load, a write that waits, **Start fresh** that waits for the old process. So each takes a ticket before its first `await` (`WorkbenchesViewModel.beginSwitch`, per workbench), and so does every layout change by the owner.
- Only the latest ticket moves the focus and the layout and shows an error (`reportSwitchError`). An older one still starts its session, which then runs in the list only, and may become the most recently active.
- **A new entry point that shows a session must take a ticket.** Guard: `WorkbenchSessionSwitchTests`.

## Plain terminals in a workbench

- **New Terminal** (⇧⌘T) adds a row with `kind = shell` and the workbench's id (`WorkbenchesViewModel.newShell`). It is never AI-titled, has no target and cannot be handed to Watchman.
- **It opens in the root of the context session's folder, never in that session's worktree:** a shell left in a worktree would block its cleanup. If that folder left the workbench, it opens in the home folder with a notice.
- A shell has no Workchat, Report or Review. `WorkbenchesViewModel.offersSessionViews` is the one gate; use it for anything new that assumes an agent.
- It sends no hooks, so it only reads Running or Not running, never goes to Finished, and its place comes from its own `folder_path`. It is not shown on the phone.
- Spec: `docs/superpowers/specs/2026-11-27-workbench-shell-session-design.md`.

## A drawer in a split

- With two panes on screen, an ask, the closed asks list or the agent browser covers the pane that is not its host, at that pane's width. With one pane it is a third column. `WorkspaceDrawer.placed` (WatchtowerCore, pure) decides, and `WorkbenchesViewModel.splitDrawer(projectID:)` is the one value every reader takes.
- The covered pane stays in the view tree at its size, hidden, so its terminal keeps its view. Title row and strip light only `uncoveredPanes`. The page's own session is never the covered one.
- **By itself** a drawer opens only where it fits, never over the pane in which the owner types, and never in place of another session's drawer.
- **When the owner asks for the covered pane** the drawer closes and keeps its draft. So every new action of the owner that shows a pane must pass `asking:` to `setLayout`; a layout change nobody asked for passes none. An action that awaits passes the drawers that were open when it began, so one that came meanwhile stays.
- A file link in an ask shows Files and closes the ask to its banner.
- Spec: `docs/superpowers/specs/2026-12-27-ask-replaces-side-pane-design.md`. Tests: `WorkspaceDrawerTests`, `SplitDrawerTests`.
