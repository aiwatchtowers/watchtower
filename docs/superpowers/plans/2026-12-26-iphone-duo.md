# iPhone Duo Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The iPhone app works on the iPhone Duo without breaking (stage A) and shows two columns on the inner display in landscape, a list overlay in inner portrait (stage B).

**Architecture:** A `TabColumns` container reads the tab's width and draws the tab's one existing path as a stack (< 600 pt), a list overlay (600–899) or two columns (≥ 900). The Workbench path becomes a typed `[WorkbenchScreen]` so it can be split into "the workbench" and "the screens above it". Links in the list column become `RouteLink`s that replace the detail instead of pushing. Typed-text sheets move to a per-tab host above the layout so a fold does not close them.

**Tech Stack:** SwiftUI, iOS 17+, `WatchtowerMobile/` (xcodegen `project.yml`, committed `.xcodeproj`), XCTest hosted tests (`Tests/Support/HostedStack.swift`).

**Spec:** `docs/superpowers/specs/2026-12-26-iphone-duo-design.md` (approved in ask #3181). Design: `docs/design/mockups/iphone-duo/README.md` (ask #3171).

## Global Constraints

- Mode by width only: `.stack` < 600 pt, `.overlay` 600–899 pt, `.columns` ≥ 900 pt; never by size class or device model.
- `PhoneMetrics.overlayMinWidth = 600`, `columnsMinWidth = 900`, `listColumn = 340`, `readableColumn = 560`.
- `.stack` renders exactly as today over the same path; ordinary iPhones and the Duo outer display (466 pt) do not change.
- `TabColumns` is used by Inbox, Chats and Workbench only; Apps, onboarding, settings, the recorder keep their stack.
- The tab bar / rail and the trailing toolbar column are the system's; never drawn or hidden by us.
- Hint copy: "Pick a card" (Inbox), "Pick a chat" (Chats), "Pick a workbench" / "Pick a session" (Workbench). Overlay button: `sidebar.left`, label "Show list".
- `ChatUI` (shared with the Mac) is not changed; `columnMaxWidth` stays Mac-only.
- Nothing navigational is persisted.
- Adding a test or source file: `make mobile-gen` regenerates the committed `.xcodeproj`; commit both.
- Inner loop: `make mobile-test MOBILE_FILTER=<TestClass>` (StoreKit tests hang on iOS 27.2: pass `MOBILE_DEST` with OS=26.4 for unfiltered runs), `make lint-swift` (lint-diff does not check Swift). Long commands run in the background.
- Repo files in English; no live-install data.

## Review Focus

1. **Fold mid-typing in a sheet that is not in the eight** (a new sheet added later on a list-column screen) — expected: it closes without sending anything. Task 6 adds `DuoSheetGuardTests`: every `.sheet(` / `.fullScreenCover(` under the six feature folders must sit in `TabSheetHost.swift` or in a listed display-only presenter, so a new sheet must be classified (text → the host, display-only → the list) before it merges.
2. **Hub switch while the overlay is open** — expected: overlay closes, both columns at root. Task 2 extends `testHubSwitchEmptiesBothColumns` to open the overlay first.
3. **Notification tap for a session while the Workbench left column shows another workbench** — expected: left column keeps that workbench, the session opens on the right on top. Task 3 adds `testSessionPushWithOtherWorkbenchInList`.
4. **Rotation between overlay and columns while a `RouteLink` tap is in flight** — expected: the tapped route is open after layout. Task 2's `testFoldMidPushKeepsTop` runs once from `.overlay` with the overlay open.
5. **Inbox search active when folding** — expected: the query stays, the list is filtered in the new container. Task 2 adds `testFoldKeepsInboxSearch`.

---

### Task 1: B2 — gate run, layout core, typed Workbench path (#3382)

**Depends on:** none. **Weight:** hard.

**Files:**
- Create: `WatchtowerMobile/Sources/DesignSystem/TabColumns.swift` (`ColumnMode`, `TabColumns`, `\.columnMode`, `\.routeColumn`, `\.routeWrap`)
- Create: `WatchtowerMobile/Sources/DesignSystem/RouteLink.swift`
- Create: `WatchtowerMobile/Sources/App/WorkbenchScreen.swift`
- Create: `WatchtowerMobile/Sources/DesignSystem/DetailHint.swift` (`DetailHint(text:)`, `View.detailRoot(isFirst:)` hiding Back on the first detail screen in `.columns` only, `View.selectedRow(_:)` with the kit's selected fill and the `.isSelected` trait)
- Modify: `WatchtowerMobile/Sources/DesignSystem/Metrics.swift` (four constants)
- Modify: `WatchtowerMobile/Sources/App/AppNavigation.swift` (typed `workbenchPath`, `workbenchListPath`, `workbenchDetailPath`, `open(_:in:)`, `isOpen(_:in:)`, `inboxOpened`)
- Modify: `WatchtowerMobile/Sources/Features/Workbench/WorkbenchListView.swift` (one `navigationDestination(for: WorkbenchScreen.self)`)
- Modify: `WatchtowerMobile/Tests/NotificationRouterTests.swift:129,216-220` (append `.ask(AskRoute(id: 1))`, `.session(…)`)
- Modify: `WatchtowerMobile/Tests/Support/HostedStack.swift` (`init(_:env:linking:size:)`)
- Create: `WatchtowerMobile/Tests/DuoLayoutTests.swift`, `WatchtowerMobile/Tests/AppNavigationWorkbenchPathTests.swift`, `WatchtowerMobile/Tests/DuoLinkGuardTests.swift`

**Interfaces — Produces:**
- `enum ColumnMode: Equatable { case stack, overlay, columns; init(width: CGFloat) }`
- `struct TabColumns<List: View, Detail: View>: View` — `init(tab: AppTab, hasDetail: Bool, @ViewBuilder list: () -> List, @ViewBuilder detail: () -> Detail)`; publishes `\.columnMode`; in `.stack` renders `detail()` only (the detail stack's root is the list there — callers pass the stack). `hasDetail` is the detail path being non-empty: `inboxPath`/`chatsPath` non-empty, and for the Workbench `workbenchDetailPath` non-empty — so in `.overlay` a picked workbench with nothing above it shows the list column (the workbench) full width, with no Show list button, like an empty path.
- The overlay's shown state lives on `AppNavigation`: `var listOverlay: Set<AppTab>`; the Show list button inserts the tab, the backdrop removes it, `open(_:in:)` removes it (so a `RouteLink` tap closes it), `resetStacks` empties it.
- `enum RouteColumn { case stack, list }`, `enum RouteWrap { case none, workbench }`; environment keys `\.routeColumn` (default `.stack`), `\.routeWrap` (default `.none`).
- `struct RouteLink<Route: Hashable, Label: View>: View` — `init(_ route: Route, @ViewBuilder label: () -> Label)`.
- `enum WorkbenchScreen: Hashable` exactly as spec §4, with `init?(_ route: some Hashable)`.
- `AppNavigation`: `var workbenchPath: [WorkbenchScreen]`; `var workbenchListPath: Binding<[WorkbenchScreen]>`-backing get/set pair (as computed properties `workbenchListPath`, `workbenchDetailPath` of type `[WorkbenchScreen]`); `func open(_ route: some Hashable, in tab: AppTab)`; `func isOpen(_ route: some Hashable, in tab: AppTab) -> Bool`; `var inboxOpened: AnyHashable?`.
- `HostedStack.init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel, size: CGSize)`; `func resize(to: CGSize)`.
- `struct DetailHint: View { init(text: String) }`; `View.detailRoot(isFirst: Bool)`; `View.selectedRow(_ isSelected: Bool)` — Tasks 2 and 3 use them.

- [ ] **Step 1: Gate — run inner portrait and a fold on the simulator.** Needs the owner's full-screen approval (file `ask_owner` if not granted in this session). On `duo-3376-inner`: rotate inner display to portrait in Device Hub, shoot `xcrun simctl io <udid> screenshot --display=3`, measure the window width (expect 669 pt), and fold/unfold once with the app open, noting whether the scene is resized or replaced (log `UIScene` connect/disconnect via the app's existing logging or the simulator console). If width ≠ 669 or the scene is replaced, correct spec §1/§7 and record a decision before Step 2. Release full-screen control.
- [ ] **Step 2: Failing pure tests.** `DuoLayoutTests.testModeForEachDuoSize`: `ColumnMode(width: 951) == .columns`, `669 → .overlay`, `466 → .stack`, `402 → .stack`, `599.9 → .stack`, `600 → .overlay`, `899.9 → .overlay`, `900 → .columns`. `AppNavigationWorkbenchPathTests`: with `workbenchPath = [.workbench(w1), .target(t), .session(s)]` → `workbenchListPath == [.workbench(w1)]`, `workbenchDetailPath == [.target(t), .session(s)]`; with `[.session(s)]` → list `[]`, detail `[.session(s)]`; `testBackToListKeepsDetail`: set list `[]` → path `[.target(t), .session(s)]`; `testOtherWorkbenchEmptiesDetail`: set list `[.workbench(w2)]` → path `[.workbench(w2)]`; `testDetailSetReadsPrefixAtSetTime`: change list to `[.workbench(w2)]`, then set detail `[.ask(a)]` → `[.workbench(w2), .ask(a)]`; `WorkbenchScreen(SessionRoute(...)) == .session(...)`, `WorkbenchScreen(UsageRoute()) == nil`.
- [ ] **Step 3: Run** `make mobile-test MOBILE_FILTER='DuoLayoutTests|AppNavigationWorkbenchPathTests'` — expected: does not compile.
- [ ] **Step 4: Implement** `ColumnMode`, the metrics, `WorkbenchScreen`, the typed path and the two computed properties, `open`/`isOpen`/`inboxOpened`/`listOverlay` per spec §2, §3, §5. `openedAlert`'s depth is measured on `workbenchDetailPath.count` (set in `show(destination)`, compared in `alertOnScreen` and in `workbenchPath`'s `didSet`), so dropping the workbench prefix with "‹" keeps the alert; in `.stack` with no workbench prefix the numbers are today's. `open` in `.inbox` sets `inboxPath = NavigationPath([route])` and `inboxOpened = route`; `inboxPath` becoming empty clears `inboxOpened` (`didSet`). Convert `WorkbenchListView`'s destinations and every `workbenchPath.append` writer (`show(destination)`, `NotificationRouterTests`). Run `make mobile-gen`.
- [ ] **Step 5: Run** the same filter plus `NotificationRouterTests|AppRootWiringTests|FirstLoadViewTests|SessionCloseWiringTests|SessionCloseHostedTests|WorkbenchWiringTests|DemoTourFrameTests` — expected: PASS.
- [ ] **Step 6: Failing hosted tests.** `HostedStack(size:)` sets `window.frame = CGRect(origin: .zero, size: size)`. `testRouteLinkInListReplacesDetail`: a `RouteLink(ChatRoute(id: 2))` under `.environment(\.routeColumn, .list)` with `chatsPath = [ChatRoute(id: 1)]` → tap → `chatsPath == [ChatRoute(id: 2)]`. `testRouteLinkInStackPushes`: under `.stack` in a `NavigationStack(path:)` → tap → path `[route1, route2]`. `testOverlayEmptyShowsListFullWidth` (669 × 951, `hasDetail: false` → `tabColumns.list` spans the window, no "Show list"); `testOverlayOpenShowsDetailAndButton` (`hasDetail: true` → detail spans, "Show list" present; tap → list shown; `open(...)` → `listOverlay` empty). `AppNavigationWorkbenchPathTests.testBackToListKeepsAlert`: `show(destination: .ask(a))` with `[.workbench(w)]` open, then set list `[]` → `alertOnScreen(.workbench) == .ask(a)`. `testTabsDrawColumnsAt951`: a `TabColumns` at 951 × 669 has both an element with identifier `tabColumns.list` and `tabColumns.detail`; at 402 × 874 only the detail. `DuoLinkGuardTests`: two static arrays `listColumnFiles`, `detailOnlyFiles` (the spec §3 table's files plus every other Swift file under the six folders, classified); fails when a list file contains `NavigationLink(value:` or a file under those folders is in neither array.
- [ ] **Step 7: Implement** `DetailHint`/`detailRoot`/`selectedRow`, `TabColumns` (`GeometryReader` → `ColumnMode`; `.columns`: `HStack(spacing: 0) { list.frame(width: listColumn); hairline; detail }`; `.overlay`: `hasDetail == false` → the list full width; `hasDetail == true` → detail full width with a leading toolbar item "Show list", and while `listOverlay` holds the tab the list over a dimmed backdrop 340 wide; tap on backdrop closes) and `RouteLink` per spec §3. The guard test lists files as they are now; files still containing `NavigationLink(value:` that Tasks 2–3 convert are listed under `detailOnlyFiles` with a `// moves to listColumnFiles in Task N` comment until then.
- [ ] **Step 8: Run** `make mobile-test MOBILE_FILTER='DuoLayoutTests|DuoLinkGuardTests|TabRootTests|RootTabTests|InboxTabHostedTests|UsageScreenHostedTests'` and `make lint-swift` — expected: PASS.
- [ ] **Step 9: Commit** `feat(mobile): column modes, RouteLink and a typed Workbench path (#3382)`.

### Task 2: B3 — Inbox and Chats in columns and overlay (#3383)

**Depends on:** Task 1. **Weight:** hard. May run in parallel with Task 3 (own worktree).

**Files:**
- Modify: `WatchtowerMobile/Sources/App/RootTabView.swift` (Inbox and Chats tabs inside `TabColumns`)
- Modify: `Features/Inbox/InboxTabView.swift:420,444,547,635`, `Features/Now/NowSections.swift:195,249,476,517,518,559`, `Features/Usage/UsageInboxLine.swift:13`, `Features/Inbox/InboxBriefHistory.swift:93` (→ `RouteLink`; `:444` → `navigation.open(route, in: .inbox)`)
- Modify: `Features/Chats/ChatListView.swift:199,217,271` (→ `chatsPath = [route]`)
- Modify: `Features/Chats/ChatConversationView.swift` (readable column, outside the `.onAppear` block — `ChatSendTests` 727-738 reads it)
- Modify: `Tests/DuoLinkGuardTests.swift` (move the converted files to `listColumnFiles`)
- Test: `Tests/DuoLayoutTests.swift`

**Interfaces — Consumes:** Task 1's `TabColumns`, `RouteLink`, `open`, `isOpen`, `DetailHint`, `detailRoot`, `selectedRow`, `HostedStack(size:)`.

- [ ] **Step 1: Failing tests** in `DuoLayoutTests`: `testLaunchInColumnsShowsHint` (RootTabView at 951 × 669 → text "Pick a card" visible, `inboxPath` empty); `testFoldKeepsChat` (open `ChatRoute` at 402 × 874, `resize(to: 951×669)`, pump → conversation still visible, `chatsPath` unchanged; resize to 669×951 → still visible); `testFoldKeepsInboxCard` (same for an Inbox card); `testFoldMidPushKeepsTop` (push then resize before pump; once more from `.overlay` with the overlay shown); `testOpenedRowIsHighlighted` (open chat 2 → row 2 has accessibility trait `.isSelected`, row 1 not); `testFoldScrollsListToOpenedRow` (40 fake chats, open #35 at 402, resize to 951 → row 35 is within the list column's visible frame); `testChatColumnIsCappedAt560` (composer frame width ≤ 560 at 951, == window width minus margins at 402); `testFirstDetailScreenHasNoBackInColumns`, `testFirstScreenKeepsBackInStack` (402 and 466), `testFirstScreenKeepsBackInOverlay`; `testOverlayRowClosesOverlay`; `testChatPushInColumns` (`show(conversation:)` → `chatsPath == [route]`, row highlighted); `testHubSwitchEmptiesBothColumns` (open the overlay first at 669, then switch hub → overlay gone, both roots, hint at 951); `testFoldKeepsInboxSearch`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=DuoLayoutTests` — expected: the new tests FAIL.
- [ ] **Step 3: Implement.** Inbox and Chats each: `TabColumns(tab:) { NavigationStack { <today's root>.environment(\.routeColumn, .list) } } detail: { NavigationStack(path: <path>) { DetailHint(...) .destinations } }`; in `.stack` the detail stack's root is today's root (no hint). Rows wrap in `.id(route)` and `.selectedRow(navigation.isOpen(route, in: tab))`; the list scrolls via `ScrollViewReader` on appear. Readable column per spec §6 on `ChatConversationView` (and `WorkchatView` in Task 3).
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='DuoLayoutTests|DuoLinkGuardTests|ChatSendTests|ChatsGateModelTests|TowerTextTests|TabRootTests|RootTabTests|InboxTabHostedTests|UsageScreenHostedTests|NotificationRouterTests'` and `make lint-swift` — expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): Inbox and Chats in two columns on the Duo (#3383)`.

### Task 3: B4 — Workbench in columns and overlay (#3384)

**Depends on:** Task 1. **Weight:** hard. May run in parallel with Task 2 (own worktree); both touch `RootTabView.swift` and `DuoLinkGuardTests.swift` in separate tabs/entries — the controller merges Task 2 first and resolves.

**Files:**
- Modify: `Sources/App/RootTabView.swift` (Workbench tab in `TabColumns` with `workbenchListPath` / `workbenchDetailPath`)
- Modify: `Features/Workbench/WorkbenchView.swift` (`openSession`/`openSetup` → path; close queue per spec §4; links 303, 341 → `RouteLink`), `WorkbenchListView.swift:63`, `WorkbenchComponents.swift:112,115`, `BoardView.swift:233` (→ `RouteLink`), `BoardTargetDetailView.swift:82,171,259,275`, `SessionReportView.swift:92,118`, `Features/Asks/AskView.swift:258,259` (→ `RouteLink` with `\.routeWrap == .workbench`)
- Modify: `Features/Workbench/WorkchatView.swift` (readable column)
- Modify: `Tests/DuoLinkGuardTests.swift`
- Test: `Tests/DuoLayoutTests.swift`, `Tests/SessionCloseWiringTests.swift` (unchanged signature; must stay green)

**Interfaces — Consumes:** Task 1 (`WorkbenchScreen`, the two bindings, `open(.session(_:), in: .workbench)`, `DetailHint`, `detailRoot`, `selectedRow`).

- [ ] **Step 1: Failing tests:** `testFoldKeepsSession`; `testWorkbenchHintAfterSelectingWorkbench` ("Pick a workbench" → select → "Pick a session"); `testStartSessionOpensOnRight`; `testCloseResultOpensOnRightOnce`; `testCloseResultPushesOverOpenTarget` (at 951 and at 402: target open, result arrives → path ends `[.target, .session]`, Back → target); `testCloseResultWaitsForOtherSession`; `testAlertPushInColumns` (`show(destination: .ask)` → list column at the list, ask on the right); `testDeletedWorkbenchInLeftColumn`; `testSessionPushWithOtherWorkbenchInList` (Review Focus 3); Workbench variants of the Back tests from Task 2.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=DuoLayoutTests` — expected: new tests FAIL.
- [ ] **Step 3: Implement** per spec §2, §4. The close queue's `open` argument = `workbenchPath.last` when it is `.session(r)` → `r`, else nil; result appended; re-asked from `.onChange(of: navigation.workbenchPath.last)`.
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='DuoLayoutTests|DuoLinkGuardTests|AppNavigationWorkbenchPathTests|SessionCloseWiringTests|SessionCloseHostedTests|WorkbenchWiringTests|DemoTourFrameTests|NotificationRouterTests|AppRootWiringTests|FirstLoadViewTests'` and `make lint-swift` — expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): Workbench in two columns on the Duo (#3384)`.

### Task 4: A2 — button caps and chip spacing (#3377)

**Depends on:** none. **Weight:** mechanical.

**Files:** `Features/Asks/AskView.swift` (Done/Dismiss pair), `Features/Onboarding/ScanView.swift` ("Scan the code"), `Features/Recording/RecordingView.swift` ("See recordings") → `.frame(maxWidth: PhoneMetrics.gateButton)`; Mac chip rows on the workbench list, Apps, old Inbox, empty chat states → the top spacing `TabHeaderRow` uses. Test: `Tests/DuoLayoutTests.swift`.

- [ ] **Step 1: Failing tests** `testGateButtonsCappedAt951` (each button's frame width ≤ `PhoneMetrics.gateButton` at 951 × 669) and `testHeaderChipBelowSafeAreaAt466` (chip's minY ≥ window safe-area top + the `TabHeaderRow` top spacing at 466 × 678).
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=DuoLayoutTests` — FAIL.
- [ ] **Step 3: Implement** the caps and the spacing.
- [ ] **Step 4: Run** the filter plus `TabRootTests|TowerTextTests`, `make lint-swift` — PASS.
- [ ] **Step 5: Commit** `fix(mobile): cap wide buttons and space the Mac chip on the Duo (#3377)`.

### Task 5: A4 — QR preview rotation (#3379)

**Depends on:** none. **Weight:** mechanical.

**Files:** `Features/Onboarding/ScanView.swift:92-160` (`QRScannerController`).

- [ ] **Step 1: Implement** an `AVCaptureDevice.RotationCoordinator(device:previewLayer:)` created when the session starts; set `previewLayer.connection?.videoRotationAngle = coordinator.videoRotationAngleForHorizonLevelPreview` and observe that key path (KVO) for changes; drop the observation in `deinit`/stop. No test is possible on the simulator (no camera).
- [ ] **Step 2: Run** `make mobile-build` and `make lint-swift` — PASS.
- [ ] **Step 3: Commit** `fix(mobile): rotate the QR preview with the device (#3379)`. The report names the live camera as a device-only remainder.

### Task 6: A3 — typed sheets on the tab host; fold tests (#3378)

**Depends on:** Tasks 2, 3. **Weight:** hard.

**Files:**
- Create: `WatchtowerMobile/Sources/App/TabSheetHost.swift` (`enum TabSheet: Identifiable` with the eight cases; `View.tabSheetHost(_ tab: AppTab)` presenting `navigation.sheet[tab]`)
- Modify: `AppNavigation.swift` (`var sheet: [AppTab: TabSheet]`, `func present(_:in:)`, `func dismissSheet(in:)`)
- Modify presenters: `WorkbenchView.swift:102,105` (new target, start session), `BoardTargetDetailView.swift:104,109`, `WorkchatView.swift:138`, `WorkbenchAutomationsView.swift:55` and `InboxCardDetailView.swift:101` (`StartFormSheet`), `InboxRefRow.swift:202`, `InboxTabView.swift:332`, `InboxCardDetailView.swift:98` (reply), `SessionScreen.swift:79` (Watchman goal), `WatchmanDecisionViews.swift:38` (correction), `ReviewAskView.swift:44` (review comment), `InboxTuneSheet.swift:385` (tune chat)
- Modify: `RootTabView.swift` (`.tabSheetHost(tab)` on each of the three tabs, outside `TabColumns`)
- Create: `Tests/DuoSheetGuardTests.swift`; Test: `Tests/DuoLayoutTests.swift`

**Interfaces — Produces:** `enum TabSheet: Identifiable { case newTarget(workbenchID: Int64), startSession(StartSessionRequest), reply(ReplyRequest), startForm(StartFormSheetModel, StartFormOrigin), watchmanCorrection(WatchmanCorrectionRequest), watchmanGoal(WatchmanGoalModelRef), reviewComment(ReviewCommentRequest), tuneChat(TuneChatRequest) }` — each request struct carries the values today's `@State` holds; a model-backed case holds the model object (class reference) so it outlives the presenting screen. Callbacks act through `AppNavigation` (e.g. start session → `open(.session(r), in: .workbench)`), never through presenter `@State`.

- [ ] **Step 1: Failing tests:** one `testFoldKeeps<Name>SheetText` per sheet (NewTarget, StartSession, Reply, StartForm ×2 presenters, WatchmanCorrection, WatchmanGoal, ReviewComment, TuneChat): open at 402 × 874, type "duo-draft" into its first text field, `resize(to: 951×669)`, pump → the sheet is presented and the field reads "duo-draft". `testFoldClosesDisplayOnlySheet` (artifact sheet closes, nothing sent). `testFoldKeepsChatDraft`, `testFoldKeepsAskDraft`, `testFoldDuringAskSendSendsOnce` (fake answerer counts 1 send; new screen's button disabled), `testFoldKeepsRecorder`. `DuoSheetGuardTests`: every `.sheet(` / `.fullScreenCover(` in a Swift file under the six feature folders is in `TabSheetHost.swift` or in a file:line-free list `displayOnlyPresenters` (file name + presented view name: agents, artifact, sources, subscription, camera); any other presenter fails with "classify this sheet: text → TabSheetHost, display-only → displayOnlyPresenters".
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='DuoLayoutTests|DuoSheetGuardTests'` — FAIL.
- [ ] **Step 3: Implement** the host, the enum and move each presenter.
- [ ] **Step 4: Run** the filter plus `SessionCloseWiringTests|WorkbenchWiringTests|InboxTabHostedTests|ChatSendTests|NotificationRouterTests`, `make lint-swift` — PASS.
- [ ] **Step 5: Commit** `feat(mobile): typed sheets survive a fold (#3378)`.

### Task 7: B5 — Duo shots, guide, gate (#3385)

**Depends on:** Tasks 1–6. **Weight:** mechanical.

**Files:** `docs/guide/features/iphone.md` (a short "iPhone Duo" section: two columns in landscape on the inner display, list button in portrait, folding keeps what is open; `go test ./docs/guide` 8 KB cap), shots under the scratchpad (not committed).

- [ ] **Step 1:** `make mobile-shots SIM=duo-3376-inner` for inner landscape, inner portrait (Device Hub rotation, needs full-screen approval) and outer display; look at every shot; fix anything from spec §7 A2.4 (composer above keyboard on the outer display, dialogs shifted left) as its own commit with a hosted test.
- [ ] **Step 2:** Update the guide page; `go test ./docs/guide` — PASS.
- [ ] **Step 3: Gate** on the umbrella: `make test`, `make test-swift`, `make lint-all`, `make mobile-test` (OS=26.4 destination), `go test ./cmd/... -timeout 20m`, `scripts/leak-check.sh`, every other `.github/workflows/*.yml` job by its own command — all green.
- [ ] **Step 4: Commit** `docs(guide): iPhone Duo (#3385)`; delete the `duo-3376-inner` simulator.
- [ ] **Step 5: Umbrella PR.** Push `feature/iphone-duo`, open one PR into main (all stage A and B targets in its body), run the final review (debate-review, codex beside it) and watch CI to green; then merge per the owner's standing OK, move the targets to done.
