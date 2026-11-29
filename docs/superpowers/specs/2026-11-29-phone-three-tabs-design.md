# iPhone: three tabs and an Apps button

**Target:** #2492 · **Branch:** `feature/phone-three-tabs` · **Mockups:** `docs/design/mockups/phone-three-tabs/` (`Main`, `Apps`, `Headers` `.dc.html`; live canvas https://claude.ai/artifact/NKooCDzuZFT3FYX9uyT6sS)

## Problem

The phone has five tabs: Now, Inbox, Workbench, Chats and Calendar. Now and Inbox both answer the question "what is waiting for me", in two places with two badges. Calendar takes a tab for something the owner opens a few times a day. There is no place for anything else the phone gains later. Every tab root also opens with a 34 pt large title ("Now", "Workbenches", "Calendar") that repeats the tab bar and pushes content ~90 pt down.

## Decisions

- Now merges into Inbox; the Calendar tab goes. — conversation
- A button leads to the rest of the phone's screens. — conversation
- The tab-root large titles go. — conversation ("заглавия модулей — хуйня")
- Direction approved, write the spec. — ask #1949
- The next meeting with **Record** shows in both places: a row in the Inbox right under Working, and a card with **Record** at the top of Apps (as the Apps mockup drew it). — ask #1949 ("Ещё и строкой в Inbox под Working")
- Apps lists only what works on the phone; no Mac-only modules, no "coming soon". — ask #1949
- Apps is a fourth tab drawn as the detached round button next to the tab bar (iOS 26 `Tab(role: .search)` slot), not a sheet: a tab keeps its own stack, so Settings → Towers and Recordings push the way they do today. — this spec (the mockup's first version drew a sheet)
- Apps holds four tiles: Calendar, Recordings, Towers, Settings. "Towers" is the name the app already uses for that screen (`MacsView`'s title, Settings → Towers, the guide); the mockup's "Macs" was a slip. Voice note is not a tile (it is **Record a voice note** at the bottom of Recordings, #1789); Automations is not a tile (it is a per-workbench segment of Workbench, ask #692). — this spec

## Design

### 1. Tabs

`RootTabView.Tab` becomes `inbox, workbench, chats, apps`:

| Tab | Title | SF Symbol | Badge |
|---|---|---|---|
| `inbox` | Inbox | `tray` | Now's `waitingCount` + the Inbox's `inboxWaiting` (orange) |
| `workbench` | Workbench | `hammer` | none |
| `chats` | Chats | `bubble.left.and.bubble.right` | none |
| `apps` | Apps | `square.grid.2x2` | none |

- **iOS 18+:** `TabView` with the `Tab` API; `apps` is `Tab(value: .apps, role: .search)` so iOS 26 draws it as the detached round button and iOS 18–25 as the last item. Its label is "Apps" with `square.grid.2x2`; the accessibility label is "Apps" (the `.search` role must not make VoiceOver say "Search" — checked on the simulator in Task 1; if it does, the tab drops the role and becomes a plain fourth item, nothing else changes).
- **iOS 17:** the current `.tabItem` path, four plain tabs.
- The selected tab at launch is `inbox` (was `now`). Nothing persists the tab today and nothing will.
- The app-icon badge (`AppEnvironment.openAskTotal`) is unchanged: it counts Now's things over every hub, as before. The Inbox tab badge now adds the Inbox's waiting rows to it, so with one Mac the tab badge is the icon badge plus the Inbox approvals — the same two numbers the two tabs showed before, summed.

### 2. The Inbox root (Now merged in)

One `ScrollView` on the Inbox stack, top to bottom:

1. **Header row** (§4): the hub switcher chip, the freshness line.
2. Now's top blocks, unchanged: Relay banner, Waiting to send (outbox), background-AI line.
3. **Waiting for you** — one section header whose count is the tab badge. Under it Now's waiting cards (asks, permission requests, failed sessions to continue; `NowModel.waitingForYou`, "N more on your tower"), then the Inbox's **Needs approval** cards (`InboxRootList`'s approval/reminder cards). The empty text shows only when both are empty.
4. **Working** — Now's, unchanged.
5. **Next meeting** — Now's `NextMeetingRow` with **Record**, unchanged, right under Working (ask #1949).
5a. **Ended** — Now's, unchanged, after the meeting.
6. The rest of the Inbox root: the outbox's Inbox lines, folders, root entries — as `InboxRootList` draws them today minus Needs approval.

The Inbox's own states (loading, empty, older hub, organization policy, Mac away) replace only part 6 (and the Needs approval cards), never 1–5a: an older hub without the Inbox still shows the owner's asks and sessions.

**Everything Now's stack does today moves to the Inbox stack** — nothing is dropped:

| Now today | On the Inbox stack |
|---|---|
| `.navigationDestination(for: NowRoute.self)` `.notDelivered` | `InboxRoute.notDelivered` (the Inbox already maps `NowRoute` to `NotDeliveredView`; that mapping becomes the only one) |
| `NowRoute.settings`, `.macs`, `MacDetailRoute` | move to the Apps stack (§3), not the Inbox |
| `for: String.self` → `EventDetailView` (the next-meeting row's tap) | same destination on the Inbox stack |
| `for: CalendarRoute.self` (`.event`, `.recap` — Open recap from an event; `.recordings`) | same on the Inbox stack |
| `AskRoute`, `SessionRoute`, `SessionChatRoute`, `BoardTargetRoute` | same on the Inbox stack |
| `.refreshable { await env.refresh(.pull) }` | one `.refreshable` on the Inbox root `ScrollView`, the same call; the Inbox's own `.refreshable` already calls `env.refresh(.pull)`, which fetches every slice (Now's replica and the Inbox feed) in one pass, so one gesture refreshes both parts. Exactly one `.refreshable` sits on the composed screen; `NowSections` has none. |
| `.sheet(isPresented: $showsSubscription)` → `RelaySubscriptionView` (the Relay banner's Subscribe) | the sheet moves with the banner into `NowSections`, unchanged |
| the toolbar gear → `NowRoute.settings` | gone; Settings is an Apps tile |
| a refused Mac's term row (`NowTermRow.destination = NowRoute.macs`) | the row opens Apps → Settings → Towers (`showTowerSettings(hubID:detail: false)`), the screen it opened before, now on the Apps stack |

A test pins it: `InboxTabWiringTests.testInboxStackCarriesNowsDestinations` pushes each route above onto `inboxPath` in a hosted `InboxTabView` and asserts the pushed screen's type (the same hosting helper the screenshot tour uses).

Code shape: `NowView` stops being a tab. Its content becomes separate views (top blocks, waiting cards, Working with its own 1 s `TimelineView` — the only 1 s tick on the screen — Ended, the meeting row) with the same overrides the screenshot tour uses (`banner:`, `termRows:`, `clockOffset:`). `InboxRootScreen` composes header, `NowSections`, approvals and the rest. The 30 s Inbox tick and the 1 s Now tick stay separate views so the Inbox list does not re-render every second.

### 3. Apps

`AppsView`: its own `NavigationStack(path: appsPath)`, the header row (§4), the **next meeting card** (when there is one today: title, time, "in N min", **Record** — the same `NextMeetingCardModel` and Record action as the Inbox row, drawn as a card), then a 2-column grid of four tiles, each a `NavigationLink`:

| Tile | Subtitle | Opens |
|---|---|---|
| Calendar | the next event ("Next: Weekly sync, 14:30"), or "No more events today" | the agenda (today's `AgendaView` body, without its own stack) |
| Recordings | "Recaps and voice notes"; accent badge "N new" (`RecordingsListModel.newCount`) | `RecordingsListView` |
| Towers | "N linked" | `MacsView` |
| Settings | "Relay, diagnostics" | `SettingsView` |

The agenda keeps its **Recordings** toolbar button and its event → recap pushes; they push on the Apps stack.

### 4. Headers

- One modifier, `.tabRoot()`, applies the rule below to each of the four roots, so no root sets a title or hides its bar by hand.
- A **tab root** (Inbox, Workbench, Chats, Apps) has no navigation title and hides its navigation bar (`.toolbar(.hidden, for: .navigationBar)` on the root content only). Its first row is the header row: the hub switcher chip on the left, the freshness line next to it where the tab shows one, and at most one action on the right. Chats' **New chat** moves from the toolbar into that row; Inbox, Workbench and Apps have none. The Now gear goes: Settings is an Apps tile.
- Section headers on the tab roots carry the hierarchy: a new `SectionHeader` style, 20 pt bold with its count, used on every tab root; pushed screens keep today's caps headers.
- A **pushed screen** keeps its navigation bar with an inline (17 pt, centred) title and Back: `.navigationBarTitleDisplayMode(.inline)` on every destination of the four stacks.

### 5. Navigation

`AppNavigation`:

- `tab` defaults to `.inbox`.
- `nowPath` and `calendarPath` go; `appsPath` (`NavigationPath`) arrives. `inboxPath` becomes a `NavigationPath`, since it now also carries Now's routes (`AskRoute`, `SessionRoute`, `SessionChatRoute`, `BoardTargetRoute`, `CalendarRoute.event/.recap` from the next-meeting row, the Not delivered screen).
- `NowRoute` is split: `.notDelivered` → `InboxRoute.notDelivered`; `.settings`, `.macs` → `AppsRoute.settings`, `.macs`, plus `AppsRoute.calendar`, `.recordings`.
- `showRecordings()` → `tab = .apps`, `appsPath = [AppsRoute.recordings]` (one list, never a stack of them — as today).
- `showTowerSettings(hubID:detail:)` → `tab = .apps`, `appsPath = [.settings, .macs, MacDetailRoute?]`.
- `AppRoot.openNow()` (a link finished) → `tab = .inbox`; renamed `openInbox()` with `LinkHost`.
- `show(_ destination:)` and `show(conversation:)` are unchanged (Workbench, Chats).
- `resetStacks()` clears `inboxPath`, `appsPath`, `chatsPath`, `workbenchPath`, keeps the tab.

**Who writes `tab` and the paths.** The owner's tab taps (the `TabView` selection), a notification or alert tap (`show`), the recorder's **See recordings** (`showRecordings`), the Chats tab's **Switch to Relay…** (`showTowerSettings`), a finished link (`openInbox`) and a hub switch (`resetStacks`, paths only). All run on the main actor; the last write wins, exactly as today. A hub switch and a notification tap arriving together: `AppRoot.open` activates the hub first (which resets the stacks) and then pushes, so the push survives — unchanged by this spec.

## Failure and restart paths

| Event | What happens | Test |
|---|---|---|
| Cold launch, killed app | Inbox selected, every stack at its root | `RootTabTests.testLaunchOpensTheInbox` |
| Hub switch while Apps has Settings → Towers pushed | `appsPath` empties, the Apps tab stays selected | `HubSwitcherTests` (the Calendar case, rewritten for Apps) |
| Hub switch while the Inbox has an ask pushed | `inboxPath` empties, Inbox stays | `InboxTabWiringTests` (extended) |
| **See recordings** pressed twice (recorder minimized, any tab) | Apps, one Recordings screen | `MultiHubRecordingTests` (rewritten) |
| Older hub / Inbox off by policy / Inbox still loading | Waiting for you, Working, Next meeting still show; the state message replaces only the folders part | `InboxTabWiringTests.testNowSectionsShowWithoutTheInbox` |
| Mac asleep / away | freshness line in the header; the Inbox's "as of" line above the folders, as today | screenshot tour frames |
| Both lists empty | one "Nothing waiting" line, no empty Needs approval | `InboxTabWiringTests.testOneEmptyLineForBothLists` |
| A notification tap for an ask while Apps is on screen | Workbench tab with the ask on top (unchanged) | `AppRootWiringTests` line 406 still passes |
| iOS 17 device | four plain tabs | `RootTabTests` checks the tab metadata; the iOS 17 path is compiled in CI's mobile build |

## Guard tests

No `docs/inventory/` file covers the phone's tabs. Tests that read the touched code:

| Test | Breaks? | Fix |
|---|---|---|
| `RootTabTests.testExactlyFiveTabsInOrder` | yes | becomes `testFourTabsInOrder`: titles Inbox, Workbench, Chats, Apps; symbols as §1 |
| `RootTabTests.testSwitchToRelayOpensThisHubInSettings` | yes | expects `.apps` and `appsPath.count == 2` |
| `RootTabTests.testSettingsIsReachedFromNow` | yes | becomes `testSettingsIsAnAppsTile` (`AppsRoute.allCases`) |
| `RootTabTests.testAChatOpensOnTheChatsTabFromItsRoot`, `testTheBadgeIsOrangeOnEveryTabBarLayout` | no | — |
| `InboxTabWiringTests` lines 37, 55–57 | yes | tab list; the Inbox badge is `waitingCount + inboxWaiting` (9 + 5 → 14) |
| `InboxTabWiringTests` lines 41–43 (`inboxPath` reset) | compile | `NavigationPath` count instead of array equality |
| `WorkbenchWiringTests` lines 52–55 | yes | `.now`/`.calendar` cases move to `.inbox`/`.apps` |
| `ContinueWaitsTests` line 156 | yes | `.inbox.badge(waitingCount:)` |
| `HubSwitcherTests` lines 164–171 | yes | Apps tab with `appsPath` |
| `MultiHubRecordingTests` lines 174–186 | yes | `.apps`, `appsPath == [.recordings]` |
| `FetchCadenceWiringTests` line 58 (every tab) | no | iterates `allCases` |
| `AppRootWiringTests` line 406 | no | — |
| `ScreenshotTourTests` (+`Inbox`) — `NowView(...)` frames 01*, S59*, S61*, tab frames | compile | frames render `InboxTabView` / `NowSections` with the same overrides; new frames for Apps and the header row; `INDEX.md` rows renamed |
| `LinkingViewModel` / `LinkSeams` fakes of `openNow` | compile | renamed `openInbox` |

## Docs

- `docs/features/mobile-companion.md`: the **Tabs** bullet, the Inbox section's tab list, "Workbench and Now tabs" heading, the Calendar read note, the screenshot-tour note.
- `docs/guide/features/iphone.md`, `iphone-workbench.md`, `iphone-not-delivered.md`, `iphone-relay.md`, `troubleshooting/iphone-not-syncing.md`, `README.md`: "Now" → "Inbox", the gear → **Apps → Settings**, Calendar → **Apps → Calendar** (per `docs/guide/WRITING.md`; `go test ./docs/guide`).
- `docs/features/README.md` summary line for the mobile companion.

## Out of scope

The Mac app; Mac-only modules on the phone; an Automations tile; persisting the selected tab; changing what Now's or the Inbox's rows show.

## Promises → tasks and tests

| Promise | Task | Test |
|---|---|---|
| Four tabs, Apps as the round button, launch on Inbox | 1 | `RootTabTests.testFourTabsInOrder`, `testLaunchOpensTheInbox` |
| Inbox badge = both counts | 1 | `InboxTabWiringTests` badge case |
| Now merged into the Inbox root, states touch only the Inbox part | 2 | `InboxTabWiringTests.testNowSectionsShowWithoutTheInbox`, `testOneEmptyLineForBothLists` |
| Next meeting row in the Inbox, right under Working | 2 | new `InboxTabWiringTests.testNextMeetingRowUnderWorking` (section order) |
| Now's destinations, refresh and subscription sheet carried to the Inbox stack | 2 | `InboxTabWiringTests.testInboxStackCarriesNowsDestinations`; pull-to-refresh: `testOnePullRefreshesBoth` (one `refresh(.pull)` per gesture, counted on a fake) |
| Next meeting card with Record in Apps | 3 | `AppsViewTests.testNextMeetingCardWithRecord` (shown with an event today, hidden without; Record starts the same capture as the Inbox row) |
| Apps tiles and their pushes | 3 | `AppsViewTests` (tiles, subtitles, Recordings badge) |
| Navigation helpers retargeted | 3 | `RootTabTests`, `HubSwitcherTests`, `MultiHubRecordingTests` |
| Headers: no root titles, inline pushes, one header row | 4 | `TabRootTests.testRootsHaveNoTitleAndNoBar`: each of the four roots hosted in a `UINavigationController` has `isNavigationBarHidden == true` and an empty `navigationItem.title`; a pushed screen has its bar and `.inline` display mode; screenshot tour frames by eye; `ChatsGateModelTests` keep `showsNewChat`/`canCreate` (the button only moves) |
| Docs and guide | 5 | `go test ./docs/guide` |
