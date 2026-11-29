# iPhone: three tabs and an Apps button — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The phone's five tabs become Inbox (Now merged in), Workbench, Chats and an Apps button; tab roots lose their large titles.

**Architecture:** `RootTabView.Tab` and `AppNavigation` are re-cut first (four tabs, `appsPath`, Now's routes on the Inbox stack); Now's screen becomes `NowSections`, composed into the Inbox root by a pure `InboxRootLayout`. Apps is a tab with its own stack and a pure `AppsModel`. One `.tabRoot()` modifier carries the header rule.

**Tech Stack:** SwiftUI (iOS 17 floor, `Tab` API behind `#available(iOS 18, *)`), XCTest, xcodegen.

**Spec:** `docs/superpowers/specs/2026-11-29-phone-three-tabs-design.md` (approved, ask #1952). Mockups: `docs/design/mockups/phone-three-tabs/`.

**Umbrella:** `feature/phone-three-tabs`. Each task runs in its own worktree on a branch off the umbrella and is merged back locally (`git merge`) after its review; no GitHub PR per task, one PR umbrella → main at the end.

## Global Constraints

- Deployment target stays iOS 17.0; Swift 5.10 language mode. iOS 18+ code sits behind `if #available(iOS 18, *)`.
- Tabs, in order: `inbox` "Inbox" `tray`; `workbench` "Workbench" `hammer`; `chats` "Chats" `bubble.left.and.bubble.right`; `apps` "Apps" `square.grid.2x2`. Launch tab: `inbox`.
- Inbox tab badge = `env.workbenchReplica.waitingCount` + the Inbox's `inboxWaiting`; orange (`PhoneTone.waitingBadgeColor`). App-icon badge unchanged.
- Apps tiles, in order: Calendar, Recordings, Towers, Settings. No Mac-only modules, no Voice note or Automations tile.
- Inbox root order: header row · Now's top blocks (Relay banner, outbox, background-AI) · Waiting for you (Now's cards, then Needs approval) · Working · Next meeting · Ended · the rest of the Inbox (outbox Inbox lines, folders, root entries).
- No test waits on wall-clock time (no `sleep`, no raised timeouts); models are tested pure.
- New Swift files: run `make mobile-gen` and commit the regenerated `.xcodeproj`.
- Inner loop per task: `make mobile-test MOBILE_FILTER='<Classes>'` and `make lint-swift`; `make lint-diff` is Go-only and does not check Swift. The full gate (`make mobile-test`, `make test-swift`, `make lint-all`, every `.github/workflows/*.yml` job run locally, `scripts/leak-check.sh`) runs once per task before its merge into the umbrella, per the owner's procedure.
- Public repo: demo data only (`DemoSeed`), no real names or ids.

## Review Focus

1. A tap on the next-meeting row or an ask card in the Inbox opens nothing because its destination was not carried from Now's stack → `InboxTabHostedTests.testInboxStackCarriesNowsDestinations` (Task 1, a live `InboxTabView`); a refused Mac's row → `NowTermRowTests` (Task 1).
2. An older hub or an Inbox turned off by policy hides the owner's asks along with the folders → `InboxRootLayoutTests.testInboxStateTouchesOnlyTheInboxPart` and `InboxTabHostedTests.testNowSectionsShowWithoutTheInbox` (Task 1).
3. A hub switch while Apps has Settings → Towers pushed leaves the old hub's screen on top → `HubSwitcherTests` Apps case (Task 1).
4. The Apps tab is read by VoiceOver as "Search" → Task 1 Step 7 (simulator check, fallback to a plain tab).
5. A tab root without a bar loses pull-to-refresh or the Chats New chat button → `FetchCadenceWiringTests.testOnePullRefreshesBoth` (Task 1), `ChatsGateModelTests` stay green and the header-row button is wired to the same `act(.newChat)` (Task 3).

---

### Task 1: Four tabs, navigation, Now merged into the Inbox

**Depends on:** none

**Files:**
- Modify: `WatchtowerMobile/Sources/App/RootTabView.swift`, `App/AppNavigation.swift`, `App/AppEnvironment.swift` (`showRecordings`), `App/AppRoot.swift` (`openNow` → `openInbox`), `Features/Onboarding/LinkSeams.swift`, `Features/Onboarding/LinkingViewModel.swift`, `Features/Now/NowModel.swift` (`NowTermRow.destination` goes, `open(_:)` arrives)
- Create: `Sources/Features/Now/NowSections.swift` (Now's parts as separate views, no stack), `Sources/Features/Now/NowStackRoute.swift` (route → screen resolver and the `.nowDestinations(replica:)` modifier), `Sources/Features/Inbox/InboxRootLayout.swift`, `Sources/Features/Apps/AppsView.swift` (skeleton: stack + four plain links), `Sources/Features/Calendar/MeetingRecordButton.swift`
- Delete: `Sources/Features/Now/NowView.swift` (its private row views move into `NowSections.swift`)
- Modify: `Features/Inbox/InboxTabView.swift` (compose the layout; the approvals row moves into Waiting for you; lines 125 and 414 `NowRoute` → `InboxRoute.notDelivered`), `Features/Calendar/AgendaView.swift` (body without its own `NavigationStack`, renamed `AgendaScreen`; line 48 `calendarPath.append(.recordings)` → `appsPath.append(CalendarRoute.recordings)`, line 91 `calendarPath.append(.event(id))` → `appsPath.append(CalendarRoute.event(id))`; its destinations move to the Apps stack)
- Test: `WatchtowerMobile/Tests/RootTabTests.swift`, `InboxTabWiringTests.swift`, `WorkbenchWiringTests.swift` (52–55), `ContinueWaitsTests.swift` (156), `HubSwitcherTests.swift` (164–171), `MultiHubRecordingTests.swift` (174–186), `NotificationRouterTests.swift` (150, 159: `.now` → `.inbox`), `RecordingsWiringTests.swift` (548–553: `appsPath`), `NowTermRowTests.swift` (42), `Support/LinkingFakes.swift` (731: `openInbox`), `ScreenshotTourTests.swift` (875, 1494: `.now` → `.inbox`; 1634: `calendarPath` → `appsPath`; every `NowView(...)` frame), `ScreenshotTourTests+Inbox.swift`, `FetchCadenceWiringTests.swift`; new `InboxRootLayoutTests.swift`, `InboxStackRouteTests.swift`, `InboxTabHostedTests.swift`, `Support/HostedStack.swift`

**Interfaces:**
- Produces:
  - `RootTabView.Tab: CaseIterable { case inbox, workbench, chats, apps }`; `func badge(waitingCount: Int, inboxWaiting: Int) -> Int` (inbox: the sum; others 0).
  - `enum AppsRoute: Hashable, CaseIterable { case calendar, recordings, macs, settings }`.
  - `InboxRoute` gains `case notDelivered`. `NowRoute` is deleted.
  - `AppNavigation`: `var tab: RootTabView.Tab = .inbox`; `var inboxPath = NavigationPath()`; `var appsPath = NavigationPath()`; `nowPath`, `calendarPath` removed; `showRecordings()` → `.apps`, path `[AppsRoute.recordings]`; `showTowerSettings(hubID:detail:)` → `.apps`, path `[AppsRoute.settings, AppsRoute.macs, MacDetailRoute?]`; `resetStacks()` clears inbox, apps, chats, workbench.
  - `NowTermRow.open(_ navigation: AppNavigation)` = `navigation.showTowerSettings(hubID: hubID, detail: false)` — a refused Mac's row in the Inbox opens Apps → Settings → Towers (it pushed `NowRoute.macs` on Now's stack before).
  - `LinkHost.openInbox()` (renamed from `openNow`).
  - Now's parts, each a view reading `env` like `NowView` did, none with a stack, a title or a `.refreshable`: `NowTopBlocks(banner: RelayBannerModel?, termRows: [NowTermRow]?, now: Date)` (Relay banner, outbox, background-AI line, term rows; owns the Relay subscription sheet), `NowWaitingCards(now: Date)` (cards and "N more on your tower"), `NowWorkingList(clockOffset: TimeInterval)` (its own 1 s `TimelineView`, the only 1 s tick on the screen), `NowEndedList(now: Date)`, `NextMeetingRow(card:)`.
  - `enum NowStackScreen: Equatable { case notDelivered, event(String), calendar(CalendarRoute), ask(String), session(String), sessionChat(SessionChatRoute), boardTarget(Int64) }` (the associated id types are those of `AskRoute.id`, `SessionRoute.id`, `BoardTargetRoute.id` — use the real ones if they differ) and `static func NowStackScreen.resolve(_ route: AnyHashable) -> NowStackScreen?` (nil for the Inbox's own routes); `View.nowDestinations(replica:)` registers one `navigationDestination` per route type (`InboxRoute.notDelivered` aside, which the Inbox stack maps), each building its view from `resolve`.
  - `MeetingRecordButton(card: NextMeetingCardModel)` — the one view that calls `env.recorder.recordMeeting(card.meetingEvent)`, disabled unless `env.canStartCapture`; used by `NextMeetingRow` and (Task 2) the Apps card.
  - `enum InboxRootSection: Equatable { case header, nowTop, waiting, working, nextMeeting, ended, inbox }`; `static func InboxRootLayout.sections(hasWorking: Bool, hasMeeting: Bool, hasEnded: Bool) -> [InboxRootSection]`; `static func InboxRootLayout.showsApprovals(_ state: InboxTabState) -> Bool` (true for `.ready` and `.macAway`, false otherwise: no feed, no Needs approval row; the state message replaces only `.inbox`); `static func InboxRootLayout.waitingCount(now: Int, approvals: Int) -> Int`; `static func InboxRootLayout.showsEmptyWaiting(now: Int, approvals: Int) -> Bool`.
  - `InboxRootScreen` draws `ForEach(InboxRootLayout.sections(...))` and nothing outside it, under one 30 s `TimelineView`; `.waiting` = `NowWaitingCards` then, when `showsApprovals(state)`, `InboxApprovalsRow`.
  - `InboxTabView(shot: InboxShot? = nil, nowShot: NowShot? = nil)` with `struct NowShot { var banner: RelayBannerModel?; var termRows: [NowTermRow]?; var clockOffset: TimeInterval }` — the screenshot tour's former `NowView(...)` overrides.
  - Test support `HostedStack` (`Tests/Support/HostedStack.swift`): `init(_ view: some View, env: AppEnvironment, linking: LinkingViewModel)` puts the view in a key `UIWindow`; `func pump(until: () -> Bool) -> Bool` runs at most 20 turns of `CATransaction.flush(); RunLoop.main.run(mode: .default, before: .distantPast)` and returns whether the predicate held — no wall-clock waits; `var navigationController: UINavigationController?` (first one in the window's hierarchy).

- [ ] **Step 1: Rewrite the tab and navigation tests (failing)**

`RootTabTests`:
```swift
func testFourTabsInOrder() {
    XCTAssertEqual(RootTabView.Tab.allCases.map(\.title), ["Inbox", "Workbench", "Chats", "Apps"])
    XCTAssertEqual(RootTabView.Tab.allCases.map(\.systemImage), ["tray", "hammer", "bubble.left.and.bubble.right", "square.grid.2x2"])
}
func testLaunchOpensTheInbox() { XCTAssertEqual(AppNavigation().tab, .inbox) }
func testSwitchToRelayOpensThisHubInSettings() // expects .apps, appsPath.count == 2 (no detail), 3 with detail
func testSettingsIsAnAppsTile() { XCTAssertEqual(AppsRoute.allCases, [.calendar, .recordings, .macs, .settings]) }
```
`InboxTabWiringTests`: tab list `[.inbox, .workbench, .chats, .apps]`; `Tab.inbox.badge(waitingCount: 9, inboxWaiting: 5) == 14`; `Tab.chats.badge(waitingCount: 9, inboxWaiting: 5) == 0`; the hub-switch reset asserts `navigation.inboxPath.isEmpty`.
`NowTermRowTests` line 42: `row.open(navigation)` → `navigation.tab == .apps`, `navigation.appsPath.count == 2`.
The other listed tests: the mechanical retargets named in **Files**.

- [ ] **Step 2: Layout, route and refresh tests (failing)**

`InboxRootLayoutTests`:
```swift
func testSectionOrder() {
    XCTAssertEqual(InboxRootLayout.sections(hasWorking: true, hasMeeting: true, hasEnded: true),
                   [.header, .nowTop, .waiting, .working, .nextMeeting, .ended, .inbox])
    XCTAssertEqual(InboxRootLayout.sections(hasWorking: false, hasMeeting: true, hasEnded: false),
                   [.header, .nowTop, .waiting, .nextMeeting, .inbox])
}
func testNextMeetingRowUnderWorking() // index(of: .nextMeeting) == index(of: .working) + 1 when both present
func testWaitingCountIsBothLists() { XCTAssertEqual(InboxRootLayout.waitingCount(now: 3, approvals: 2), 5) }
func testOneEmptyLineForBothLists() // showsEmptyWaiting(0,0) true; (1,0) false; (0,1) false
func testInboxStateTouchesOnlyTheInboxPart() // showsApprovals: .ready, .macAway → true; .loading, .empty, older hub, policy → false; sections(...) never depend on the state
```
`InboxStackRouteTests.testResolve`: `resolve` maps `InboxRoute.notDelivered` → `.notDelivered`, an event id `String` → `.event`, `CalendarRoute.recap(7)` → `.calendar(.recap(7))`, `CalendarRoute.recordings` → `.calendar(.recordings)`, an `AskRoute`, a `SessionRoute`, a `SessionChatRoute`, a `BoardTargetRoute` → their cases; `InboxRoute.folder(1)` → nil.
`InboxTabHostedTests` (demo env, `HostedStack` over `InboxTabView()`):
```swift
func testInboxStackCarriesNowsDestinations() // for each route above: env.navigation.inboxPath = NavigationPath([route]); XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 2 }, "\(route)"); then inboxPath = NavigationPath() and pump back to 1
func testNowSectionsShowWithoutTheInbox() // demo env with the Inbox capability off: host.pump { host.navigationController != nil }; the hosted view's accessibility tree contains the "Waiting for you" header label and no "Needs approval" label (walk host.window's accessibilityElements recursively)
```
If `pump` cannot bring a push in within its 20 turns on this toolchain, stop and report BLOCKED with what was tried — do not add waits and do not drop the test.
`FetchCadenceWiringTests.testOnePullRefreshesBoth`: on the wired fake hub the file's other tests use, one `env.refresh(.pull)` records exactly one fetch, and after it both `env.workbenchReplica.snapshot` and `env.inbox.feed` show the fake's new records.

- [ ] **Step 3: Run and see them fail**

Run: `make mobile-test MOBILE_FILTER='RootTabTests|InboxTabWiringTests|InboxRootLayoutTests|InboxStackRouteTests|InboxTabHostedTests|NowTermRowTests|FetchCadenceWiringTests'`
Expected: build failure (missing `.apps`, `AppsRoute`, `InboxRootLayout`, `NowStackScreen`, `HostedStack`).

- [ ] **Step 4: Implement**

- `RootTabView`: on iOS 18+ build the `TabView` with `Tab(title, systemImage:, value:)` for the first three and `Tab(value: .apps, role: .search) { AppsView() } label: { Label("Apps", systemImage: "square.grid.2x2") }` with `.accessibilityLabel("Apps")`; on iOS 17 keep the `.tabItem` loop. Badge on Inbox only.
- `AppNavigation`, `AppEnvironment.showRecordings`, `AppRoot.openInbox`, `LinkHost`, `NowTermRow.open`: per Interfaces; the term row's tap calls `row.open(env.navigation)`.
- `NowSections.swift`: split `NowView`'s content into the five views; drop its `NavigationStack`, title, gear, `.hubSwitcher()` and `.refreshable`.
- `InboxTabView`: one `.refreshable { await env.refresh(.pull) }` on the stack root; `.nowDestinations(replica:)` and `InboxRoute.notDelivered` → `NotDeliveredView` on the stack; the Inbox states keep replacing only `InboxRootList`.
- `AppsView` (skeleton): `NavigationStack(path: $navigation.appsPath)` with `.hubSwitcher()`, four `NavigationLink(value: AppsRoute.x)` rows; destinations `.calendar` → `AgendaScreen()`, `.recordings` → `RecordingsListView()`, `.macs` → `MacsView()`, `.settings` → `SettingsView()`, plus `MacDetailRoute`, `CalendarRoute` and the event `String`.
- Screenshot tour: former `NowView(...)` frames render `InboxTabView(nowShot: NowShot(...))`; `INDEX.md` rows name `InboxTabView` / `Features/Inbox/InboxTabView.swift`.
- `make mobile-gen`.

- [ ] **Step 5: Run the task's tests**

Run: the Step 3 command, then `make mobile-test MOBILE_FILTER='WorkbenchWiringTests|ContinueWaitsTests|HubSwitcherTests|MultiHubRecordingTests|NotificationRouterTests|RecordingsWiringTests|AppRootWiringTests|NowWiringTests|ScreenshotTourTests'`
Expected: all PASS (the tour reports skipped without `WATCHTOWER_SHOTS_DIR`).

- [ ] **Step 6: Lint**

Run: `make lint-swift` — Expected: no new violations.

- [ ] **Step 7: VoiceOver check of the Apps button**

Run: `make mobile-shots SIM="iPhone 18 Pro" SHOTS_DIR=build/mobile-shots/task1`, then in the simulator's Accessibility Inspector focus the Apps button.
Expected: it reads "Apps". If it reads "Search", drop `role: .search` (plain fourth `Tab`) and note it in the task's done comment.

- [ ] **Step 8: Commit**

```bash
git add -A WatchtowerMobile
git commit -m "feat(mobile): four tabs — Inbox with Now merged in, Apps tab, navigation retargeted (#2492)"
```

### Task 2: The Apps screen

**Depends on:** Task 1

**Files:**
- Create: `Sources/Features/Apps/AppsModel.swift`
- Modify: `Sources/Features/Apps/AppsView.swift`
- Test: new `WatchtowerMobile/Tests/AppsViewTests.swift`

**Interfaces:**
- Consumes: `AppsRoute`, `appsPath`, `AgendaScreen`, `MeetingRecordButton(card:)` (Task 1); `NextMeetingCardModel`, `RecordingsListModel.newCount(transcripts:seen:)`.
- Produces: `struct AppsTile: Equatable { let route: AppsRoute; let title: String; let subtitle: String; let systemImage: String; let badge: String? }`; `struct AppsModel { let meeting: NextMeetingCardModel?; let tiles: [AppsTile]; init(events: [CalendarEvent], transcripts: [MeetingTranscript], seen: Set<Int>, linkedCount: Int, now: Date, calendar: Calendar) }` (use the real element types of `env.calendarReplica.snapshot` and `env.recordingsSeen.value`).

- [ ] **Step 1: Write the failing tests**

```swift
func testTilesInOrder() // routes == [.calendar, .recordings, .macs, .settings]; titles == ["Calendar", "Recordings", "Towers", "Settings"]; images == ["calendar", "waveform", "laptopcomputer", "gearshape"]
func testCalendarSubtitleNamesTheNextEvent() // an event at 14:30 titled "Weekly sync" → "Next: Weekly sync, 14:30"; none left today → "No more events today"
func testRecordingsBadge() // one unseen recap → badge "1 new", subtitle "Recaps and voice notes"; none → badge nil
func testTowersSubtitle() // linkedCount 2 → "2 linked"; 1 → "1 linked"
func testSettingsSubtitle() // "Relay, diagnostics"
func testNextMeetingCardWithRecord() // an event in 12 min → meeting == NextMeetingCardModel(events:now:calendar:) (the Inbox row's model, so both show the same meeting) and meeting.showsRecord; no event today → meeting == nil
```
Build events and transcripts with `DemoSeed` helpers or minimal literals; pass a fixed `now` and `Calendar(identifier: .gregorian)` with a fixed time zone.

- [ ] **Step 2: Run and see them fail**

Run: `make mobile-test MOBILE_FILTER=AppsViewTests` — Expected: build failure (no `AppsModel`).

- [ ] **Step 3: Implement `AppsModel` and the view**

`AppsView` draws, under the header row: the meeting card when `meeting != nil` (title, time range, "in N min", `MeetingRecordButton(card:)` — the same view, and so the same `recordMeeting` call, as the Inbox row; no other code in `AppsView` starts a capture), then a `LazyVGrid` of two flexible columns of tiles (`NavigationLink(value: tile.route)`, icon, title, subtitle, accent `CountBadge`-style capsule for `badge`). Card and tile styles from `Sources/DesignSystem` (`.card(...)`), per the mockup `docs/design/mockups/phone-three-tabs/Apps.dc.html`.

- [ ] **Step 4: Run tests**

Run: `make mobile-test MOBILE_FILTER='AppsViewTests|RootTabTests'` — Expected: PASS. Then `make lint-swift`.

- [ ] **Step 5: Commit**

```bash
git add -A WatchtowerMobile
git commit -m "feat(mobile): Apps — next meeting with Record, Calendar, Recordings, Towers, Settings tiles (#2492)"
```

### Task 3: Headers

**Depends on:** Task 2

**Files:**
- Create: `Sources/DesignSystem/TabRoot.swift`
- Modify: `Sources/DesignSystem/FlatRow.swift` (`SectionHeader.Style.title`), `Features/Inbox/InboxTabView.swift`, `Features/Workbench/WorkbenchListView.swift`, `Features/Chats/ChatListView.swift`, `Features/Apps/AppsView.swift`, every view pushed on the four stacks (inline title mode)
- Test: new `WatchtowerMobile/Tests/TabRootTests.swift`, `DesignSystemPartsTests.swift`

**Interfaces:**
- Consumes: the four tab roots (Tasks 1–2).
- Produces: `extension View { func tabRoot() -> some View }` — hides the navigation bar on that view only (`.toolbar(.hidden, for: .navigationBar)`) and sets no title; `struct TabHeaderRow<Trailing: View>: View { init(now: Date, showsFreshness: Bool, @ViewBuilder trailing: () -> Trailing) }` — `HubSwitcherChip`, the freshness line when asked, a spacer, the trailing action; `SectionHeader.Style.title` — 20 pt bold, not uppercased, the count after it.

- [ ] **Step 1: Write the failing tests**

```swift
// TabRootTests
func testRootsHaveNoTitleAndNoBar() // for each real root — InboxTabView(), WorkbenchListView(), ChatsTabView(), AppsView() — in a HostedStack (Task 1) over the demo env: pump { navigationController != nil }; isNavigationBarHidden == true and (topViewController?.navigationItem.title ?? "") == ""
func testAPushedScreenKeepsAnInlineBar() // AppsView() hosted, env.navigation.appsPath = NavigationPath([AppsRoute.settings]); pump { viewControllers.count == 2 }; isNavigationBarHidden == false, topViewController?.navigationItem.largeTitleDisplayMode == .never
// DesignSystemPartsTests
XCTAssertEqual(SectionHeader.displayText("Waiting for you", style: .title), "Waiting for you")
```
`pushedTitle(_:)` = `.navigationTitle(_:)` + `.navigationBarTitleDisplayMode(.inline)`; add it to `TabRoot.swift` and use it on every pushed screen of the four stacks instead of a bare `.navigationTitle`. If `pump` cannot reach the state, stop and report BLOCKED — no waits, no dropping the test.

- [ ] **Step 2: Run and see them fail**

Run: `make mobile-test MOBILE_FILTER='TabRootTests|DesignSystemPartsTests'` — Expected: build failure.

- [ ] **Step 3: Implement**

- Each root: `.tabRoot()`, its first row `TabHeaderRow` (Inbox and Workbench: `showsFreshness: true`; Chats: trailing = the New chat button moved out of `.toolbar`, same `gate.showsNewChat`, `.disabled(!gate.canCreate)`, `act(.newChat)`, `ChatsGateModel.newChatLabel`; Apps: no trailing). Remove the roots' `.navigationTitle` and the now-duplicate inline `HubSwitcherChip` rows.
- Tab-root section headers use `style: .title` (the spec's "used by every tab" = every tab root); pushed screens keep `.caps`, as the spec's pushed-screen rule leaves them.
- Pushed screens: `.pushedTitle(...)` in place of `.navigationTitle(...)`.

- [ ] **Step 4: Run tests**

Run: `make mobile-test MOBILE_FILTER='TabRootTests|DesignSystemPartsTests|ChatsGateModelTests|InboxTabWiringTests|RootTabTests'` — Expected: PASS. `make lint-swift`.

- [ ] **Step 5: Look at it**

Run: `make mobile-shots SIM="iPhone 18 Pro" SHOTS_DIR=build/mobile-shots/task3` and compare the Inbox, Workbench, Chats and Apps frames with `docs/design/mockups/phone-three-tabs/`.
Expected: no large titles; one header row; pushed screens with inline titles.

- [ ] **Step 6: Commit**

```bash
git add -A WatchtowerMobile
git commit -m "feat(mobile): compact tab headers — no root titles, one header row, inline pushed titles (#2492)"
```

### Task 4: Docs, guide and screenshot tour frames

**Depends on:** Task 3

**Files:**
- Modify: `docs/features/mobile-companion.md` (Tabs bullet line 422, Inbox tab list line 407, "Workbench and Now tabs" heading line 474, Calendar read note line 566, screenshot-tour note line 585), `docs/features/README.md` (mobile companion summary), `docs/guide/features/iphone.md`, `iphone-workbench.md`, `iphone-not-delivered.md`, `iphone-relay.md`, `docs/guide/troubleshooting/iphone-not-syncing.md`, `docs/guide/README.md`
- Modify: `WatchtowerMobile/Tests/ScreenshotTourTests.swift` (new frames: Apps root, Apps with meeting card, Inbox root with Now merged, Inbox root with the Mac asleep (freshness line in the header, the "as of" line above the folders), Inbox root with the Inbox off on an older hub, Chats header row)

- [ ] **Step 1: Docs**

"Now" → "Inbox" where it names the screen; "the gear" → **Apps → Settings**; Calendar → **Apps → Calendar**; Recordings → **Apps → Recordings**; the status chip "atop Now, Workbench and Calendar" → "atop every tab". Follow `docs/guide/WRITING.md`; pages stay under the 8 KB cap.

- [ ] **Step 2: Tour frames**

Add the six frames with `IndexRow`s (view, source file, how reached).

- [ ] **Step 3: Verify**

Run: `go test ./docs/guide` — Expected: PASS. `make mobile-test MOBILE_FILTER=ScreenshotTourTests` — Expected: PASS (skipped without shots dir). `make mobile-shots SIM="iPhone 18 Pro" SHOTS_DIR=build/mobile-shots/task4` — Expected: every frame written.

- [ ] **Step 4: Commit**

```bash
git add docs WatchtowerMobile/Tests
git commit -m "docs(mobile): three tabs and Apps in the companion note and the guide; tour frames (#2492)"
```

### After Task 4 (controller)

Full gate on the umbrella (`make mobile-test`, `make test-swift`, `make lint-all`, `make test`, every `.github/workflows/*.yml` job locally, `scripts/leak-check.sh`), then the final review of the whole branch, then the single PR `feature/phone-three-tabs` → `main`.
