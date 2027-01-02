# Workbench: the Desktop page, menus and terminal view

How the Workbench tab is put together on the Mac: the panel and the switcher, the page layout, Go to…, opening a folder, the menu shortcuts, the terminal view and what happens when the workbenches are set up again. The sessions list itself is in [workbench-sessions-panel.md](workbench-sessions-panel.md). Use: [guide](../guide/features/workbench/README.md). Spec: [header navigation](../superpowers/specs/2026-10-02-workbench-header-nav-design.md). Part of [workbench.md](workbench.md).

## Panel and switcher

- The panel has two levels: all workbenches (with the standalone terminals), then one workbench's sessions. `WorkbenchesViewModel.panelVisible` and the width are kept in `projects.panelVisible` and `projects.panelWidth`.
- The workbench switcher (`WorkbenchSwitcherPopover`) reads its rows when it opens. **N working** comes from `SessionAgentStateCenter`, never from the database. A pick opens the live focused session, else the most recent one.
- Back to the list: the `‹` button, ⌘[, or a swipe right over the panel (`WorkbenchBackSwipeCatcher`), all only while `canShowAllWorkbenches`.
- The list scrolls to the session on screen when the selection changes or its row first appears, never because the asks above it changed (`PanelSelectionScrollPolicy`, shared with the chat list).

## Layout

- `WorkspaceLayout` (WatchtowerCore, pure) is **the only record of what is on screen**: one pane or a split, which pane is expanded, the divider. It is stored per workbench in `projects.layout.<id>`; saved layouts depend on its encoded case names.
- Both panes stay in the view tree while one is expanded, so a pane keeps its state.
- Every placement of a session goes through `WorkbenchesViewModel.Placement`: `show` (panel click), `keeping` (Work on It, the Session tab), `replacing` (a pane's own picker), `inPlace` (Resume, Restart), `beside` (⌘Return in Go to…), `background`.
- `background` is a start that must not take the page: a Watchman correction, an automation's session, the tuning session, a relaunch after a host restart. It takes no switch ticket, focus or layout change; its failure is logged and never shown on the owner's page.

## Open Folder…

- The one way to make or open a workbench in the app (`WorkbenchesViewModel.openFolder`), decided on a freshly read list. A failed read stops it, and nothing is created.
- A folder that some workbench already has, home or added, opens that workbench. The comparison ignores case and drops `/private` on both sides: Go's `EvalSymlinks` keeps it and Foundation strips it.
- A new folder under a protected location (`WorkbenchFolderPolicy`) asks first, because macOS will attribute Claude Code's file access there to Watchtower. An already bound folder opens without the warning.
- When the CLI refuses the create because the folder was taken meanwhile, the app reloads and opens that workbench.

### The first workbench is explained

While the list was read and is empty (`explainsFirstWorkbench`, `WorkbenchesViewModel+FirstFolder.swift`), also after the last workbench was deleted, the tab draws `FirstWorkbenchView`.

- **Choose Folder…** there is the only button that opens the Open Folder panel. `addWorkbench(from:openPanel:)` decides: `.openFolder` (list header, switcher) with no workbench gives `.explain`, everything else `.openPanel`. Terminals "in Folder…" keep their own panel.
- A cancelled panel changes nothing; a failed create shows `errorMessage` on the explanation and not in the list too.
- Remove is drawn only while the module's presence is `notSetUp` ([quiet-start.md](quiet-start.md)).
- `AppState.turnOnWatchman` with no workbench adds the Watchman line (`explainsForWatchman`), dropped when the explanation leaves the screen or the tab is left.
- Before the first read the tab draws nothing, after a failed one the reason with Try Again.

## Go to…

- `GoToRanking` orders this workbench's sessions, then other workbenches and their sessions. It searches names and `#id` only, never files or targets.
- Opening another workbench's session checks the page again after its read, so an owner who moved away meanwhile stays where they are.
- Closing gives the keyboard back to the view that had it (`PreviousFirstResponder`).
- While the Files editor has the keyboard, Monaco keeps ⌘K and ⌘[; the **Go to…** button still works.

## Menu and shortcuts

- The **Workbench** menu (`WorkbenchCommands`) and the View menu's ⌘1–⌘9 and ⌘[ (`ItemShortcutCommands`, which also serves Chats) are the only binding of these keys. Do not add `.keyboardShortcut` to the matching buttons.
- `WorkbenchesView` publishes a `WorkbenchMenuContext` as a focused scene value, so the items are on only while the Workbench tab is in the key window.
- `KeyboardShortcutCatalog` (WatchtowerCore) is the one table of the app's shortcuts. The "By area" part of the [guide page](../guide/reference/keyboard-shortcuts.md) is its output; `KeyboardShortcutCatalogTests` keeps them the same.

## The terminal view

- SwiftTerm draws with Metal from the view's first window on, and a session that is switched away keeps its renderer, because a start costs 40–60 ms on the main thread. Where Metal cannot start, Core Graphics draws. Every redraw request goes through one entry in `PalettedTerminalView+Metal.swift`: a request at zero size would be lost. Limit: under Metal the margin can miss a program's own background colour.
- **Programs cannot read the clipboard through escape sequences.** `TerminalClipboardReadGuard` refuses an OSC 52 read and every step of the kitty clipboard (OSC 5522); an OSC 52 write still works. It is a delegate proxy because SwiftTerm's `clipboardRead` is not `open`. A program can still run `pbpaste`.
- **On a SwiftTerm update, check the delegate protocol.** A new requirement with a default implementation compiles without a forward in the proxy. `TerminalClipboardReadGuardTests` pins the current ones.
- SwiftTerm sends an owner's paste on the path of the terminal's own replies. `PalettedTerminalView.paste` collects it there and sends it as the owner's input, in order with the keys (`TerminalReplyGateTests`).
- Focus: `TerminalCenter.requestKeyboardFocus` gives each request a serial that is honoured once. The focus waits for the terminal's window and gives way to typing that began after the request. The rules are in [the sessions panel note](workbench-sessions-panel.md).

## Setting up again

- `AppState.initWorkbenches` runs again after a setup re-run. It calls `stop()` on the old view model and the old `WorkbenchNotificationCenter` first, so nothing polls or notifies twice.
- **The stop is permanent, also across an `await`** (`isStopped`): a stopped object starts no watch, sends no notice and reloads no list, even from a call already in flight. One-shot work still finishes: a delete after its Undo window, a cleanup, a reattach.

## Notices

- `WorkbenchNotificationCenter` polls every 30 s, also with no window; only the list reload waits for a window. `WorkbenchNotificationPolicy` (pure) keeps a watermark per workbench, joins bursts and never reports the owner's own writes. Kinds and routing: [notifications.md](notifications.md).
