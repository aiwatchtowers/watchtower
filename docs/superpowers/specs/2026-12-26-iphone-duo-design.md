# iPhone Duo — nothing breaks, and two columns on the inner display

**Targets:** #3374 (root), stage A #3375 (A2 #3377, A3 #3378, A4 #3379), stage B #3380 (B2 #3382, B3 #3383, B4 #3384, B5 #3385).
**Design:** [docs/design/mockups/iphone-duo/README.md](../../design/mockups/iphone-duo/README.md) (approved in ask #3171).
**Branch:** umbrella `feature/iphone-duo`; one PR into main at the end.

## Decisions

| Decision | Source |
|---|---|
| Scope is stages A and B; stage C (fold features, #3386) stays in the backlog | ask #2836, decision #620 |
| The simulator may be driven through Device Hub | ask #2848 |
| The layout is the approved mockup: two columns in landscape on the inner display, a list overlay in portrait, outer display and other iPhones unchanged, chat ≤ 560 pt, a hint when nothing is selected, Apps one column | ask #3171 |
| The tab bar / rail and the trailing toolbar column are the system's; we do not draw our own or hide them | ask #3171 (design "Unchanged") |
| Our own column layout over the existing `AppNavigation` paths, not `NavigationSplitView` | own choice: see "Approaches considered" |
| The layout mode is chosen by the tab's width (< 600 stack, 600–899 overlay, ≥ 900 columns), never by size class or device model | own choice: the only signal that is the same in a hosted test on CI's iPhone 17 Pro and on the Duo |
| A fold loses nothing typed: every sheet that takes text (new target, start session, reply, automation run form (`StartFormSheet`, from the Automations segment and from an Inbox card), Watchman correction, Watchman goal (`WatchmanGoalSheet`), review comment, tune chat) is presented from the tab's host above the layout, so it stays open with its text; sheets that only show something (agents, artifact, sources, subscription) close and lose nothing | the design's promise "folding keeps the opened item" (ask #3171) |
| After a fold the list scrolls to the opened row (top when nothing is open); the exact offset is not kept | own choice: the list is rebuilt in another container on a fold; the opened row is what the owner was looking at |
| "‹" back to the workbench list keeps the right column; picking another workbench replaces it | own choice: closing what is open on the right without a word would surprise; the shape (a detail with no workbench in the left column) is the one `show()` already produces |
| Inner portrait is 669×951 pt (the inner display is 2007×2853 px in portrait at @3x, measured with `simctl`); the hosted tests run every layout at that size and at 951×669. A live fold on the device simulator was not run: it needs a Device Hub rotation under full-screen control (owner decision #739) | own choice |
| The live camera cannot be checked on the simulator; A4 names it as a device-only remainder | target #3379 intent |

## Approaches considered

1. **`NavigationSplitView` per tab** (the design note's first idea). Rejected: (a) its collapse to one column follows the horizontal size class, which on the Duo's displays we have not measured and cannot set in a hosted test; (b) a `NavigationLink(value:)` in the sidebar has no defined target column when the sidebar has no `List(selection:)`; (c) `NavigationPath` is opaque — it cannot be split into "the workbench" and "the screens above it", which the Workbench tab needs, and cannot be re-joined on a fold.
2. **Own layout over the same paths** (chosen). Each tab keeps one path as the only truth; the layout only decides which column shows which part of it. A fold changes the width, the layout re-renders, the path is untouched, so the same screen is on top. Everything is decided by plain values and runs in a hosted test at any window size.

## 1. Layout modes

`TabColumns` (new, `Sources/DesignSystem/TabColumns.swift`) reads the tab's width with a `GeometryReader` and picks a `ColumnMode`:

| Mode | Width | Where | What is drawn |
|---|---|---|---|
| `.stack` | < 600 pt | every iPhone (≤ 440 pt in portrait), Duo outer display (466 pt) | today's `NavigationStack(path:)`, unchanged |
| `.overlay` | 600–899 pt | Duo inner portrait (669 pt) | path empty: the list full width (as `.stack`'s root). Path not empty: the opened item full width, with a leading toolbar button (`sidebar.left`, label "Show list") that slides the list over it, 340 pt wide, over a dimmed backdrop; tapping the backdrop or a row closes it |
| `.columns` | ≥ 900 pt | Duo inner landscape (951 pt) | the list column (340 pt), a hairline, the detail column |

Constants live in `PhoneMetrics`: `overlayMinWidth = 600`, `columnsMinWidth = 900`, `listColumn = 340`, `readableColumn = 560`. Ordinary iPhones are portrait-locked (`project.yml:127`), so a Pro Max's 956 pt landscape never occurs; the Duo's inner display ignores the lock (seen in A1).

`TabColumns` is used by the Inbox, Chats and Workbench tabs only; Apps keeps its stack. Onboarding, settings, the recorder and sheets are untouched.

The mode is published in the environment (`\.columnMode`) for the few views that adapt (the hint, row highlight, the overlay button).

## 2. One path, two columns

- **Inbox and Chats.** The list column is the tab's root view inside its own `NavigationStack` with an empty path (the root keeps `.tabRoot()`, its header row and its `.searchable`/toolbars). The detail column is `NavigationStack(path: <the tab's path>)` whose root is the hint (§5) and whose destinations are today's (`InboxRoute` + `.nowDestinations`, `ChatRoute`).
- **Workbench.** The path becomes typed (§4). The list column is `NavigationStack(path: workbenchListPath)` over the list, holding at most `.workbench(id)`; the detail column is `NavigationStack(path: workbenchDetailPath)` holding the rest. Both are computed bindings on `AppNavigation` over the one `workbenchPath` array:
  - `workbenchListPath` get: `[first]` when the first element is `.workbench`, else `[]`; set: replaces that prefix. Back to the list (`[]`) keeps the rest, so the right column stays; another workbench (`[.workbench(other)]`) empties the rest.
  - `workbenchDetailPath` get: the array without that prefix; set: `prefix + new`, where the prefix is read at set time, not captured.
- In `.stack` every tab renders exactly as today over the same path. In `.overlay` the detail stack is drawn full width and the list is the overlay.

## 3. Opening from the list: `RouteLink`

`RouteLink(route) { label }` (new, `Sources/DesignSystem/RouteLink.swift`) replaces `NavigationLink(value:)` on screens that can sit in the list column, and on shared screens that also run in the Workbench stack (§4):

- `\.routeColumn == .stack` (default, and every screen in a detail column): a `NavigationLink(value:)` — today's behaviour, chevron, swipe back and accessibility unchanged. The value is the route, or `WorkbenchScreen(route)` when `\.routeWrap == .workbench`.
- `\.routeColumn == .list`: a `Button` that calls `navigation.open(route, in: tab)`, which replaces the detail: `inboxPath = NavigationPath([route])`, `chatsPath = [route]`, `workbenchPath = prefix + [screen]`. In `.overlay` it also closes the overlay.

Links converted (from the recon, file:line on main at b8fa45b2ec):

| File | Lines | Column it sits in |
|---|---|---|
| `Features/Inbox/InboxTabView.swift` | 420, 547, 635 | list |
| `Features/Now/NowSections.swift` | 195, 249, 476, 517, 518, 559 | list (Now sections are on the Inbox root) |
| `Features/Usage/UsageInboxLine.swift` | 13 | list |
| `Features/Inbox/InboxBriefHistory.swift` | 93 | list |
| `Features/Workbench/WorkbenchListView.swift` | 63 | list |
| `Features/Workbench/WorkbenchView.swift` | 303, 341 | list |
| `Features/Workbench/WorkbenchComponents.swift` | 112, 115 | list |
| `Features/Workbench/BoardView.swift` | 233 | list |
| `Features/Workbench/BoardTargetDetailView.swift` | 82, 171, 259, 275 | detail (wrapped in Workbench) |
| `Features/Workbench/SessionReportView.swift` | 92, 118 | detail (wrapped in Workbench) |
| `Features/Asks/AskView.swift` | 258, 259 | detail (wrapped in Workbench) |

Programmatic pushes from a root become replacements, which in `.stack` is the same thing because the root is only visible with an empty path: `InboxTabView.swift:444` → `navigation.open(route, in: .inbox)`; `ChatListView.swift:199, 217, 271` → `chatsPath = [route]`. `InboxCardDetailView.swift:270` is a detail screen and keeps appending.

Links not on these three tabs (`EventDetailView`, `RecordingsListView`, `AppsView`) are untouched.

A link that was missed would do nothing in the list column (its stack has no destinations), without an error. The guard is `DuoLinkGuardTests` (source-reading, B2). It lists every Swift file under `Features/Inbox`, `Features/Now`, `Features/Usage`, `Features/Chats`, `Features/Asks` and `Features/Workbench` as either a list-column file or a detail-only file, and fails (1) when a list-column file contains `NavigationLink(value:`, and (2) when a file there is in neither list — so a new file must be classified before it can merge. There is no runtime fallback: a destination that redirects would have to write state while SwiftUI builds the view, and the Inbox's `NavigationPath` cannot be read to redirect it.

## 4. The Workbench path becomes typed

```swift
enum WorkbenchScreen: Hashable {
    case workbench(WorkbenchRoute), target(BoardTargetRoute), session(SessionRoute),
         sessionChat(SessionChatRoute), ask(AskRoute), setup(workbenchID: Int64)
    init?(_ route: some Hashable)   // casts a plain route; nil for any other type
}
var workbenchPath: [WorkbenchScreen]   // was NavigationPath
```

- `WorkbenchListView`'s five `navigationDestination(for:)` become one `navigationDestination(for: WorkbenchScreen.self)` that switches to today's views.
- `show(destination)` appends `.ask(…)` / `.session(…)`; `openedAlert`'s depth is measured on the detail part (`workbenchDetailPath.count`), so "‹" back to the list keeps an open ask's alert; with no workbench prefix (every `.stack` case `show()` produces) it equals today's `count`. `alertOnScreen`, `sessionScreenOnTop`, `resetStacks` keep their meaning.
- `WorkbenchView`'s local pushes move onto the path in every mode, so the session lands in the right column in `.columns` and on top in `.stack`: `openSession = route` becomes `navigation.open(.session(route), in: .workbench)`; `openSetup` becomes `.setup(workbenchID)`. - The close queue keeps today's behaviour exactly: a close result is **pushed on top** (appended to `workbenchPath`), never replaces what is open, in every mode — in `.columns` that is on top of the right column's stack, in `.stack` on top of the stack, as `navigationDestination(item:)` does today. The wait condition is today's, read from the path instead of `openSession`: `open` = the top of `workbenchPath` when it is a `.session`, else nil; while that is another session the result stays queued. The queue is asked again from `onChange(of: navigation.workbenchPath.last)` when the top stops being a session (today: when `openSession` goes nil). `nextCloseOpen`'s signature is unchanged.
- Local pushes inside detail screens (`SessionScreen.swift:73`, `WorkchatView.swift:109-122`, `BoardTargetDetailView.swift:112`, `SessionChatView.swift:61`) stay local: they push within the detail stack.

## 5. Nothing selected, and the selected row

- The right column has no Back to the hint (the design: "the right side has no back button"): in `.columns` only, the first screen of the detail stack hides its back button (`navigationBarBackButtonHidden`, which also turns off swipe back) while it is the only screen; screens pushed above it keep Back. In `.stack` and `.overlay` Back stays on every screen (it leads to the list, which is the root there). Leaving it is done from the left column (another row, or "‹" in the Workbench).
- The detail stack's root, shown only in `.columns`, is one centred secondary line: "Pick a card" (Inbox), "Pick a chat" (Chats), "Pick a workbench" / "Pick a session" (Workbench, without / with a workbench in the left column). Nothing opens by itself.
- In `.columns` and `.overlay` the row whose route opened the detail is highlighted with the kit's selected fill: `navigation.isOpen(route, in: tab)` compares with `chatsPath.first`, the first detail screen of `workbenchPath`, and for the Inbox a stored `inboxOpened: AnyHashable?` that `open` sets and an empty `inboxPath` clears.
- After a change of mode the list scrolls to that row (`ScrollViewReader.scrollTo(id, anchor: .center)` on appear; rows already carry stable ids); with nothing open it starts at the top.

## 6. Readable chat

The phone's `ChatConversationView` and `WorkchatView` wrap their whole content (feed and composer) in `.frame(maxWidth: PhoneMetrics.readableColumn).frame(maxWidth: .infinity)`. At ≤ 560 pt (every iPhone, the outer display) this changes nothing; on the inner display the chat is a centred 560 pt column. `ChatUI` (shared with the Mac) is not changed; `columnMaxWidth` stays Mac-only.

## 7. Stage A

### A2 — layout fixes (#3377)

1. Buttons that stretch to the full width on the inner display get the existing cap `PhoneMetrics.gateButton`: the ask's Done/Dismiss pair, "Scan the code" (`ScanView`), "See recordings" (`RecordingView`), found from the A1 shots.
2. The Mac chip stuck to the top edge on the outer display (workbench list, Apps, old Inbox, empty chat states): its row gets the same top spacing as the other tab roots' `TabHeaderRow`.
3. Not fixed, by decision: the trailing strip where iOS puts the tab rail, Back and toolbar items on the Duo (A1 found one cause for it and for the right-side rail).
4. Checked in the B5 shots, fixed if seen: the composer and the ask's buttons above the keyboard on the outer display; dialogs shifted left (R20).

### A3 — a fold keeps state (#3378)

What survives a change of mode, and why:

| Case | Result | Why |
|---|---|---|
| Typing in a chat | the draft is in the composer after the fold | `keepDraft` on `onDisappear` (`ChatsCenter.swift:539`); the new screen's model absorbs it (`ChatsCenter.swift:384-399`) |
| Typing an ask's answer | the draft is there | `AskDraftStore` per hub, the new `AskView` builds its model from it (`AskView.swift:18-28`) |
| An ask's answer is being sent | it is sent once; the new screen shows "Sending" and its button is off | `AskAnswerer`'s `sendGuard.inFlight` (`AskAnswerer.swift:110`) outlives the view |
| Recording a meeting | the recorder stays on screen and keeps recording | its `fullScreenCover` sits on `RootTabView` above the tabs; the controller lives in the environment |
| A sheet with typed text is open | it stays open with its text | it is presented from the tab's host above the layout (`navigation.sheet`, one per tab, an enum of the eight sheets that take text; a case carries a value, or the screen's model object when the sheet edits one (`WatchmanGoalSheet`, `StartFormSheet`) — the enum holds that reference, so the model outlives the screen that moved), not from the screen that moves; the sheets' callbacks go through `AppNavigation` (e.g. "Start" opens the session through the path), never through `@State` of the presenting screen |
| A sheet that only shows something is open | it closes; nothing is lost or sent | it stays where it is |
| The app is killed right after a fold | it launches on the Inbox with nothing open, in the mode of its width | nothing navigational is persisted, as today; chat draft files stay in SQLite (`chat_draft_files`) |

Whether a fold is a resize of the same scene or a move to another scene is measured in B2's first step on the simulator. Either way the state above lives outside the views (`AppNavigation`, per-hub stores), so the result is the same; if it is a new scene the spec's note is corrected.

### A4 — camera and QR (#3379)

`QRScannerController` (`ScanView.swift:92-160`) sets no rotation, so on the inner display in landscape its preview is sideways. It gets an `AVCaptureDevice.RotationCoordinator(device:previewLayer:)` and applies `videoRotationAngleForHorizonLevelPreview` to the preview layer's connection, observed for changes, starting when the session starts. The chat camera (`UIImagePickerController`) rotates by itself and is not changed. The simulator has no camera: the result is a device-only remainder, named in the report.

## 8. Who writes the paths, and races

All writers run on the main actor (`AppNavigation` is `@MainActor`):

- `AppNavigation.show(destination)`, `show(notice:)`, `show(conversation:)`, `showTowerSettings`, `showRecordings`, `resetInbox`, `resetStacks` (hub switch);
- the `NavigationStack` bindings — Back, swipe back, a `RouteLink`/`NavigationLink` push — through the tab's path or the Workbench's two computed bindings;
- `navigation.open(_:in:)` from `RouteLink` and the root pushes in §3;
- the Workbench close queue (`closeQueue`, `CloseQueueModifier.openNextClose`), observed in two places: on `WorkbenchView` for its own workbench and on the Workbench tab (`WorkbenchListView`) for the workbench at the bottom of the path, because a `WorkbenchView` covered by a pushed screen gets no updates. Both ask the same `SessionStarter` queue on the main actor; `nextCloseOpen` marks a result handled as it returns it, so the first observer pushes it and the second finds nothing. A push also closes the Workbench's list overlay;
- the title switcher on a `WorkbenchView` opened on the path: `navigation.open(WorkbenchRoute, in: .workbench)`, which replaces the list column and empties the detail of the workbench switched from;
- `InboxCardDetailView.swift:270` (append in the detail).

`AppNavigation.columnMode`, which `show()` reads to keep or drop the list column, has one writer: `measuresColumnMode()` above the tab view in `RootTabView`, on screen whichever tab is selected, so a fold on the Apps tab still reaches it. `TabColumns` measures its own width for its layout and writes nothing. `workbenchSegments` (the segment each workbench last showed, in memory only) is written by `WorkbenchView` (a segment tap) and by `AppNavigation.showSessions` (a start's Show sessions puts the workbench on Sessions); both on the main actor, the last write wins.

The state the tasks added beside the paths, all in memory and on the main actor, the last write winning:

- `layoutRevision`: bumped only by `columnMode`'s `didSet`; `BoardView` compares it with `BoardMemory.revision` to tell a rebuild after a fold.
- `workbenchBoards` (a workbench's board filter and search): written by its `BoardView`, cleared by its `WorkbenchView` when it leaves the Board segment, forgotten with `workbenchSegments`.
- `ownPushDismissals`: bumped only by an alert tap (`show(_:)`); the Workbench screens that pushed a screen of their own close it.
- `listOverlay`: "Show list" inserts the tab; the backdrop, `open(_:in:)` and a hub switch remove it.
- `sheet` (one typed sheet per tab, A3): `present(_:in:)` from the screens that open one; `dismissSheet(in:)` from the tab's `tabSheetHost` (a close, or a sheet whose source is gone), from the prune when the path it was opened on no longer stands (an alert tap that replaces the path closes it this way) and from `resetInbox`, which keeps Tune Inbox; `resetStacks` empties it.
- `workchatDrafts` and `commentDrafts`: written by the workchat and the target screen that own them; `resetStacks` drops them.

There is no asynchronous read-modify-write: each write is one synchronous assignment, so the last write on the main thread wins. A notification tap during a fold writes the path; the new layout reads that path. The Workbench detail binding reads the prefix at set time, so a detail pop that lands after the left column changed cannot bring back the old workbench. A Back pop that SwiftUI delivers after `show()` replaced the path can overwrite it — that is today's behaviour in `.stack` and is not changed.

## 9. Failure paths

| Path | Failure | What happens | Test |
|---|---|---|---|
| Change of mode (fold) | mid-push animation | the path is the truth; after layout the top screen is the last route | `DuoLayoutTests.testFoldMidPushKeepsTop` |
| Columns | the hub disconnects | the detail screen shows its offline state, as today | covered by existing screen tests; none new |
| Columns | hub switch | `.id(activeHubID)` + `resetStacks`: both columns at their root, the hint shows | `DuoLayoutTests.testHubSwitchEmptiesBothColumns` |
| Workbench columns | the open workbench is deleted on the Mac | the left column shows `WorkbenchView`'s missing-workbench state, the right column keeps its screen until Back | `DuoLayoutTests.testDeletedWorkbenchInLeftColumn` |
| Any mode | killed and relaunched | Inbox, nothing open, the hint in `.columns` | `DuoLayoutTests.testLaunchInColumnsShowsHint` |
| Deeplink / push tap | arrives in `.columns` | chat: `chatsPath = [route]`, the row is highlighted; alert: left column at the list, ask on the right | `DuoLayoutTests.testChatPushInColumns`, `testAlertPushInColumns` |
| `RouteLink` in `.overlay` | tapped | the detail is replaced and the overlay closes | `DuoLayoutTests.testOverlayRowClosesOverlay` |
| Close queue | a close result arrives in `.columns` | the session is pushed on the right, once | `DuoLayoutTests.testCloseResultOpensOnRightOnce` |
| Close queue | a result arrives while an ask or a target is open (any mode) | pushed on top of it; Back returns to the ask or target | `DuoLayoutTests.testCloseResultPushesOverOpenTarget` (columns and stack) |
| Close queue | a result arrives while another session is on top | stays queued until that session goes | `DuoLayoutTests.testCloseResultWaitsForOtherSession` |
| A link missed in the conversion | the change is built | the guard fails before merge | `DuoLinkGuardTests` |
| Fold with a typed sheet open | — | the sheet and its text stay | `testFoldKeepsNewTargetSheetText`, `testFoldKeepsStartSessionSheetText` |

## 10. Tests

New `WatchtowerMobile/Tests/DuoLayoutTests.swift`, hosted, each test sets the window frame itself (`HostedStack(…, size:)`, a new init on `Support/HostedStack.swift`; `RootTabTests` already hosts a 390 × 844 window this way). Sizes: 951 × 669 (inner landscape), 669 × 951 (inner portrait), 466 × 678 (outer), 402 × 874 (CI's iPhone 17 Pro). They run on any simulator, CI's included, because the window size, not the device, decides the mode.

| Promise | Task | Test |
|---|---|---|
| Mode by width at the four sizes | B2 | `testModeForEachDuoSize` (pure `ColumnMode(width:)`) and `testTabsDrawColumnsAt951` |
| `.stack` is unchanged | B2 | existing `TabRootTests`, `RootTabTests`, `InboxTabHostedTests`, `UsageScreenHostedTests` stay green |
| `RouteLink` replaces in a list, pushes in a stack | B2 | `testRouteLinkInListReplacesDetail`, `testRouteLinkInStackPushes` |
| Typed Workbench path; list/detail bindings | B2 | `AppNavigationWorkbenchPathTests` (pure): prefix, rest, set-time prefix, back-to-list empties rest |
| Fold keeps the opened item (stack ↔ columns ↔ overlay) | B3, B4 | `testFoldKeepsChat`, `testFoldKeepsInboxCard`, `testFoldKeepsSession` (resize the window between pumps) |
| Hint when nothing is selected | B3, B4 | `testLaunchInColumnsShowsHint`, `testWorkbenchHintAfterSelectingWorkbench` |
| Selected row highlight | B3, B4 | `testOpenedRowIsHighlighted` |
| Chat ≤ 560 pt | B3 | `testChatColumnIsCappedAt560` (frame of the composer at 951 and at 402) |
| Workbench pushes go through the path | B4 | `testStartSessionOpensOnRight`, `testCloseResultOpensOnRightOnce`, `testCloseResultPushesOverOpenTarget`, `testCloseResultWaitsForOtherSession` |
| No Back to the hint in `.columns`; Back above the first screen; Back kept in `.stack` and `.overlay` | B3, B4 | `testFirstDetailScreenHasNoBackInColumns`, `testFirstScreenKeepsBackInStack` (402 and 466 wide), `testFirstScreenKeepsBackInOverlay` |
| "‹" keeps the right column; another workbench replaces it | B4 | `AppNavigationWorkbenchPathTests.testBackToListKeepsDetail`, `testOtherWorkbenchEmptiesDetail` |
| Every link in a list-column file is a `RouteLink`; every file is classified | B2 | `DuoLinkGuardTests` |
| After a fold the list shows the opened row | B3, B4 | `testChatsFoldScrollsListToOpenedRow`, `testWorkbenchFoldScrollsListToOpenedRow` |
| Typed sheets survive a fold — one test per sheet | A3 | `testFoldKeeps…SheetText` for each of the eight: NewTarget, StartSession, Reply, StartForm (opened from Automations and from an Inbox card — both presenters), WatchmanCorrection, WatchmanGoal, ReviewComment, TuneChat |
| A2 buttons capped, chip spacing | A2 | `testGateButtonsCappedAt951`, `testHeaderChipBelowSafeAreaAt466` |
| A3 table rows | A3 | `testFoldKeepsChatDraft`, `testFoldKeepsAskDraft`, `testFoldDuringAskSendSendsOnce`, `testFoldKeepsRecorder` |
| A4 rotation | A4 | none possible on the simulator; device-only remainder |
| Duo shots of the inner display, both orientations | B5 | `make mobile-shots SIM=<duo>`, reviewed by eye; not a CI test |

## 11. Guard tests that read the touched code

Found by grep (source-reading tests and tests on the paths):

| Test | Reads | Fails? | Fix |
|---|---|---|---|
| `ChatSendTests` 727-738 | phone `ChatConversationView.swift`: `composerAppeared` within 200 chars after the first `.onAppear {` | no, if §6 wraps outside the `.onAppear` block | keep the wrap on the outer view |
| `ChatsTabOneClockTests` (`ChatsGateModelTests.swift:295-309`) | `ChatListView.swift`: exactly one `TimelineView(` and `TabHeaderRow(now: now`; `TabRoot.swift`: no `TimelineView(`, has `HubSwitcherChip(now: now)` | no, if the list root is built once and `TabColumns` lives in its own file | `TabColumns` takes the root as a view, does not copy the header |
| `TowerTextTests` 115-140 | every phone and ChatUI source for "Mac" literals | no: new strings are "Pick a …", "Show list" | — |
| `NotificationRouterTests` 129, 216-220 | appends `UsageRoute()`, `AskRoute`, `SessionRoute` into `workbenchPath` | yes, does not compile with the typed path | append `.ask(…)`, `.session(…)`; line 129 uses `.ask(AskRoute(id: 1))` (any screen gives the depth) |
| `NotificationRouterTests` 206-209, 265; `AppRootWiringTests:407`; `FirstLoadViewTests` 557, 576, 595 | `workbenchPath.count` | no | — |
| `SessionCloseWiringTests` 467-490 | `WorkbenchView.nextCloseOpen` | no: signature unchanged | — |
| `SessionCloseHostedTests:38` | the whole `RootTabView` | should pass: at the test window's width the mode is `.stack` and the session still opens on top | if it fails, the session push in §4 is wrong — fix the code, not the test |
| `WorkbenchWiringTests`, `DemoTourFrameTests` | `RootTabView`, the workbench stack | run in B2 and B4 | fix code first |
| `ScreenshotTourTests(+ThreeTabs)` | file names as labels only | no | — |
| Inventory `session-feed.md` | lists `WorkchatView.swift` | no entry is about layout; §6 changes only its frame | — |

No guard test reads `project.yml` orientations or device family.

## 12. Tasks

| Task | Target | Weight | Depends on |
|---|---|---|---|
| B2: first step and gate — run inner portrait and a fold on the simulator (needs the owner's full-screen approval) and correct this spec if the app differs; then `ColumnMode`, `TabColumns`, `RouteLink`, `DuoLinkGuardTests`, typed `workbenchPath`, the two bindings, `HostedStack(size:)` | #3382 | hard | none |
| B3: Inbox and Chats in columns and overlay, hint, highlight, readable chat | #3383 | hard | B2 |
| B4: Workbench in columns and overlay, `WorkbenchView` pushes on the path, close queue (Apps stays one column) | #3384 | hard | B2 |
| A2: button caps, chip spacing | #3377 | mechanical | none |
| A3: the typed sheets move to the tab host (`navigation.sheet`), fold tests of §7 | #3378 | hard | B3, B4 |
| A4: QR preview rotation | #3379 | mechanical | none |
| B5: Duo shots (inner landscape and portrait, outer), guide page `docs/guide/features/iphone.md`, full gate | #3385 | mechanical | all |

B3 and B4 can run in parallel lanes after B2; A2 and A4 in parallel with anything.
