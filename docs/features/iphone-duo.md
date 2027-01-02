# iPhone Duo — two columns on the inner display

The iPhone app on a foldable iPhone: the outer display and every other iPhone keep one screen at a time, the inner display draws the Inbox, Chats and Workbench tabs as a list beside the opened item, and a fold keeps what is open. Design and decisions: [docs/superpowers/specs/2026-12-26-iphone-duo-design.md](../superpowers/specs/2026-12-26-iphone-duo-design.md). User guide: [docs/guide/features/iphone-foldable.md](../guide/features/iphone-foldable.md).

## Layout modes

`TabColumns` (`WatchtowerMobile/Sources/DesignSystem/TabColumns.swift`) reads the tab's width and picks a `ColumnMode`:

| Mode | Width | What is drawn |
|---|---|---|
| `.stack` | < 600 pt | the tab's `NavigationStack(path:)`, as on every iPhone |
| `.overlay` | 600–899 pt (inner portrait, 669 pt) | the opened item full width; **Show list** slides the list over it |
| `.columns` | ≥ 900 pt (inner landscape, 951 pt) | the list column, a hairline, the detail column |

The constants live in `PhoneMetrics`: `overlayMinWidth = 600`, `columnsMinWidth = 900`, `listColumn = 340`, `readableColumn = 560` (the chat's cap). The mode is in the environment as `\.columnMode`; the list column draws with `\.routeColumn == .list`.

## One path, two columns

Each tab keeps one path as the only truth; the layout only picks which column shows which part of it, so a fold re-renders over the same path. The Workbench path is typed (`[WorkbenchScreen]`); `workbenchListPath` and `workbenchDetailPath` are computed bindings over `AppNavigation.workbenchPath`. Detail destinations carry `.id(slot)`, so a screen replaced at the same depth (another session, another ask) is built again with its own state.

## Rules the code keeps

- **List-column files open through `RouteLink`.** In a list column it is a button that replaces the detail (`AppNavigation.open(_:in:)`); in a stack it is a `NavigationLink(value:)`. A `NavigationLink(value:)` in the list column would push onto a stack without destinations and do nothing.
- **Text sheets go through `TabSheetHost`.** A sheet that holds typed text (`TabSheet`: new target, start session, reply, start form, Watchman correction and goal, review comment, Tune chat) is presented with `AppNavigation.present(_:in:scope:)` on the tab's one host, above the layout, so a fold keeps it and its text. A sheet nested in a host sheet (`HandOverKeptSheet` inside `StartSessionSheet`) is driven by state outside the view (`SessionStarter.startSheetHandOvers`). A host sheet presented from a local push is owned by that push: clearing the push (an alert tap, the path under it changing) closes the sheet.
- **A dialog that acts on state outside its view goes on the host too.** SwiftUI closes a dialog of a view it builds again and writes `false` to its binding, some turns after the fold. The Automations segment's Run confirmation keeps its state on `AppNavigation` (`automationRuns`), so that write cleared it and the dialog was gone after a fold. It is presented by `TabSheetHost` for the run `AppNavigation.confirmingRun` names; the run's `flow.confirming` stays the truth. The system draws the dialog as a popover over the view that presents it, so the host presents it from a clear view behind the tab, as wide as the list column in `.columns` and in `.overlay` with the list shown over an opened item, and as the tab otherwise: the dialog opens over the list, and the view changes width on a fold without being built again. It closes when the segment is left (`workbenchSegments`), when the run is dropped with its workbench, and when the segment goes off screen under a screen above it on the path (`closeConfirmationOffScreen`: a push in one stack, a fold out of two columns with a session beside the list, Show list closed in `.overlay`). A dialog on `@State` of a rebuilt view still closes on a fold and sends nothing.
- **Screens a screen pushes itself are kept in `AppNavigation.localPushes`**, keyed by `LocalPushKey(tab:slot:scope:)`. The scope (`\.localPushScope`) is the depth of the path slot (`d<n>`) or the full slot of the push it sits in, so the same screen at two depths keeps two entries. An entry is dropped once the path under it changes (`pruneLocalPushes`).
- **Push a screen with `navigationDestination(item:)`, never `(isPresented:)`**, also when the push has no value (a session's Report uses a `Bool` item). With the flag form SwiftUI laid the Report out thousands of times in one commit and held the main thread for up to minutes (`DuoLinkGuardTests.testNoScreenOfTheColumnTabsIsPushedByAFlag`).
- **Per-session drafts** (workchat text and staged images, target comments) live on `AppNavigation` until the hub changes (`resetStacks`); a pop or a fold keeps them. The automations Run flow (`automationRuns`) is dropped with its workbench and when the hub's session is replaced (a route move).

## Guard tests

- `DuoLinkGuardTests` — source-reading: each Swift file under the Inbox, Now, Usage, Chats, Asks and Workbench folders is classified as a list-column file (no `NavigationLink(value:)`) or a detail-only file; a new file must be classified.
- `DuoSheetGuardTests` — source-reading: every `.sheet(`/`.fullScreenCover(` in those folders is classified (a text sheet goes through `TabSheetHost`, a display-only sheet keeps no text, a nested sheet's parent is built only in `App/TabSheetHost.swift`); `TabSheetHost` presents once per tab.
- `DuoLayoutTests`, `DuoFoldStateTests` — hosted, each at 402×874, 951×669 and 669×951: modes, columns, the hint, the opened row, a fold keeping each sheet and its text.
- `DuoFinalFixTests.testAFoldKeepsTheRunConfirmation` — hosted: the Run confirmation is still presented a second of run loop after a fold and after an unfold, and nothing is sent. A check made right at the resize passes on a dialog the rebuild is about to close. `AutomationRunModelTests` presses the host dialog's Run and Cancel.

## Limits

- No test folds a device: the hosted tests resize the window instead. Camera and QR rotation on the inner display can be checked only on a device.
- Ordinary iPhones stay portrait-locked; only the inner display shows `.overlay` and `.columns`.
- Staged workchat images stay until the hub changes, not until the chat is left.
