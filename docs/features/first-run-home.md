# Home

Home is the tab the app opens on: what is still getting ready, then what needs the owner now. Home makes nothing itself: no AI call and no content. Every block reads existing data, and a press goes through the CLI or the tower, except two marks the app writes itself: Remove on [Not set up](#not-set-up) (`ModuleStateStore`) and a seen Learn card (`LearnCenter`). Part of [first-run.md](first-run.md). For the owner's view see the [guide page](../guide/features/home.md).

Specs: [first run and Home](../superpowers/specs/2026-10-14-first-run-home-design.md), [Home zones](../superpowers/specs/2026-10-19-home-zones-design.md), [Inbox redesign](../superpowers/specs/2026-11-28-inbox-redesign-design.md) §5, [Home with switches](../superpowers/specs/2026-12-06-home-switches-design.md).

## Landing and links

- `SidebarDestination.home` is the first root item. It has no feature or source gate, so every install has it.
- The app starts on it. A first onboarding ends on it (`landOnHome`); a setup run again keeps the current tab.
- `SidebarDestination.fallbackDestination` returns Home for a tab that is no longer visible, a removed module's included. So a stale link to a hidden tab ends on Home.
- `AppState.homeDestination` (`App/AppState+Home.swift`) says where a ready feature opens. Briefing, day plan, tracks and ideas open their place in the Inbox (`InboxRoute.forFeature`).

## Order on the page

1. Header: "Home" and the date. No greeting and nothing that depends on the time of day.
2. `AccountPurgeBanner`: one line per account whose data will be or is being deleted ([revoke-purge.md](revoke-purge.md)).
3. `HomeBackgroundAICard`, while background AI is not allowed. It stays until that changes. It is outside Getting ready, so hiding the zone never hides the card ([background-ai-consent.md](background-ai-consent.md)).
4. `RecoveryPhraseHomeCard`, one time ([db-encryption.md](db-encryption.md)).
5. Getting ready.
6. The grid: Waiting for you, Day, Workbench, Not set up, Learn, Watchman, Numbers.
7. Links: Briefing, Day plan, Catch-Up, Digests. **Learn Watchtower** is there only while the Learn block is hidden.

## `HomeCenter`

`WatchtowerDesktop/Sources/Services/HomeCenter.swift` holds the `HomeSnapshot` on `AppState`, so a read survives a tab switch. `HomeView` only draws it.

- **Main read.** One `pool.read` of asks and the coach proposal (`HomeQueries.workbench`), due targets and calendar (`HomeFeedQueries.read`), links (`HomeLinksQueries.read`) and Watchman's night.
- **Numbers read.** Separate, with its own observation and token, so a slow count never holds the page.
- **When.** A GRDB observation sees the app's own writes. A 30 s tick reads both again for the daemon's writes. `rereadNow()` runs after a CLI write.
- **Order.** Each read takes a token; a read is used only if it started after the last one used. A numbers read that lands after the owner moved the Today/Week switch is dropped.
- **Failure.** A failed read keeps the last content and every block says so. Old content never passes as the all-clear (PROJ-01). Each source inside a read fails alone; a failure behind a link the owner cannot see is not shown.
- **Before the first read** Home shows a spinner.

## Getting ready

`GettingReadyPolicy.step` (`WatchtowerCore/Services/GettingReadyPolicy.swift`) is pure. The first match wins:

1. No readiness yet: hidden, so nothing flickers.
2. The owner pressed Hide: hidden for good.
3. Completed: "Everything's ready" if this launch showed unready cards, else hidden. So an old install that is ready at first look never sees it.
4. First shown more than 3 days ago: hidden, whatever is still waiting. Onboarding's end has no stored time, so the first showing is the anchor.
5. Nothing that opens the zone: hidden. See below.
6. Every card ready or failed: completed.
7. Else: shown.

### Cards and Connect rows

- **Cards** are the features that are not off, not paused and have their source. Features waiting for Jira boards or for the owner's identity stay cards.
- **Connect rows:** one per missing source, naming what it unlocks. Linear has no row: Jira's row is the tracker prompt, and Linear gets a card once connected.
- **Managed Macs:** a row whose every source the organization forbids is left out. The `fullSlack` row stays without a button.
- **What opens the zone:** a card with a source; a Connect row that a feature picked by goals waits for; or the `fullSlack` row. A development-only install (the knowledge index card, rows for plain sources) has none of these and sees no zone.
- **Owner unknown:** briefing, day plan and inbox cards name the owner gap, so the zone stays open.
- **Slack Digests error:** shown with **Try again** once, on the first card it concerns (`GettingReadyZoneView.digestsOfferingCards`).

### When it may not complete

- a zone with only Connect rows, or Slack only live;
- a stopped daemon: `daemonStopped` is not a final state;
- any feature paused by background AI. With nothing left to show the zone hides without completing, so its cards come back when background AI is allowed (`testPausedHoldsCompletion`, `testPausedLeavesAIFeatureCardsOut`).

### What is stored

`GettingReadyStore` keeps three `UserDefaults` keys per install. `HomeCenter` is the only writer. A missing key or a wrong type reads as false or nil.

| Key | Meaning |
|---|---|
| `home.gettingReady.hidden` | the owner pressed Hide |
| `home.gettingReady.firstShownAt` | Unix seconds, start of the 3 days |
| `home.gettingReady.completedAt` | Unix seconds, every card final |

Card text is `EmptyStateCopyTable.featureCard`. It is keyed by feature, because several tabs share one. Slack sync, stream digests, the knowledge index, Jira, Linear and Inbox have their own sentence; the others use their tab's.

## The grid

`HomeGridLayout` (`Views/Home/HomeGridLayout.swift`) makes two columns of 3 : 2 from `HomeContent.twoColumnWidth` (900 pt), filling the window.

- **Rows 1–2:** Waiting for you over Workbench on the left, Day on the right. The left column sets the height. Day fills it and scrolls inside, so a long timeline never makes the page longer. Only a left column shorter than Day's floor is stretched: its last block takes the difference.
- **Row 3:** Learn on the left, Watchman over Numbers on the right, as tall as the taller side. Numbers takes the difference; Watchman never stretches. With Learn hidden: Numbers left, Watchman right. Without Watchman's block Numbers fills its place.
- **Between rows 2 and 3**, over the whole width: [Not set up](#not-set-up), while it has a row.
- **Narrow:** one column: Waiting, Day, Workbench, Not set up, Learn, Watchman, Numbers.

No block uses `maxHeight: .infinity`; the layout gives each one its height. Every block is a `HomeZone`. Watchman's **Turn On** is the only prominent button on the page.

## Switches

One segmented control per block. `HomeSwitchStore` keeps the choice per install:

| Key | Values, default first |
|---|---|
| `home.waiting.view` | `new`, `older` |
| `home.day.view` | `today`, `tomorrow`, `week` |
| `home.numbers.view` | `today`, `week` |

Only the owner's press writes a key. A missing or unknown value reads as the default. No rule changes a switch by weekday or time.

## The blocks

### Waiting for you

`HomeWaitingZoneView`, `HomeWaitingModel` and `Services/HomeInboxCenter.swift` read the Inbox's waiting group, the same data as the badge. The split into New and Older, the dismiss of everything older than 30 days and the badge are in [inbox-core.md](inbox-core.md).

- **One button per row** (`HomeWaitingModel.press`): Approve at the digest the row showed, Done, Reply, the thread row's own press, or Review. An approval that the Inbox gate does not offer inline gets **Review**, never Approve.
- **Inbox ›** opens the Inbox as the owner left it. The other links open it on All and do not overwrite the saved filter.
- **Honest empties:** a failed read is never "All clear". The same holds when Go counts rows that this Mac hides.

### Day

`HomeDayZoneView` over the pure `HomeDayBuilder`.

- **Today and Tomorrow** are an hour timeline from the whole hour before the first timed meeting to the hour after the last. Today's reaches now. Overlaps stand side by side.
- **Week** is Monday to Sunday, local. A click opens one day in place; that is not saved.
- **No meetings:** the next meeting up to 14 days ahead.
- **Before today's brief exists** the block shows the briefing's readiness line and reads calendar and targets itself. A failed part says "Couldn't read today's plan.", never an empty day.

`HomeFeedQueries` also serves the Inbox: `openMessageRows` and `messageRows` are its message rows, and `HomeFeedBuilder.dayString` keys the action strip's day plan.

### Workbench

`WorkbenchZoneView` over `HomeWorkbenchSummary`.

- **Ready to check:** up to 3 sessions, longest waiting first; a click opens the session with its Branch review.
- **Workbenches:** up to 5 lines. The one with the oldest ask comes first; those without asks follow by name. The age is amber past 7 days. A workbench with nothing to say gets no line.
- **Sessions outside a workbench** are left out.
- **Coach suggests:** the newest open proposal. Accept and Decline run `watchtower coach accept|decline <id> --json`. A `stale` or `state_changed` answer reads again and says that the proposal changed ([agent-coach.md](agent-coach.md)).
- **Failure:** an unreadable ask marks the block failed and the rest still shows, live sessions included.

### Not set up

`HomeModulesCard` (slot `.modules`) lists the modules the owner has not set up; it is there only while `AppState.homeModuleRows` is not nil. The modules themselves: [quiet-start.md](quiet-start.md). Spec: `docs/superpowers/specs/2026-12-30-module-surfaces-design.md`.

- **Which rows** (`HomeModuleRows.make`, pure): `ModuleStateStore.notSetUp` in the table's order, without the modules a Getting ready card or Connect row is about, without those whose next step is a source Getting ready asks for or the background AI card's Allow, and without Watchman while its own block is on the page. Nothing is asked for twice.
- **Connect your sources** comes first while no source is connected, Getting ready asks for none, a module left on the list reads one and the policy allows one. Slack Live alone does not count as connected. It has no Remove.
- **Two places** (`HomeModuleRows.places`), then "N more", which unfolds in place; **Show less** or leaving Home folds it (view state, never saved). Without a workbench Watchman takes no place and is only counted.
- **Height:** folded it takes at most 15% of Home's visible height at the default window size (`testHomeSuggestionsTakeAtMost15Percent`), so a row's failure takes its note's place on one line and is whole in the tooltip.

### Learn and Watchman

Learn is described in [learn.md](learn.md). Watchman's block is drawn when Watchman was used or has something to show (`HomeModuleRows.showsWatchman`); otherwise it is a row of Not set up. `WatchmanHomeRow` shows last night: decisions and how many were unsure, or a quiet night. A failed read says so and never reads as quiet or off. **Turn On** opens the setup of the most recent workbench ([watchman.md](watchman.md)).

### Numbers

`HomeNumbersQueries.read` counts for today, or for the local week from Monday. Each source fails alone: "—" for a failed one; a source that is absent or off is left out.

- **Messages:** to the owner (direct, group, or naming the owner) and the owner's own, over every Slack account that is not removed (`OwnerQueries.ownSlackUserIDs`, OWNER-01).
- **Meetings:** count and hours rounded to 0.5, only with a calendar connected. Recorded meetings show only above 0.
- **Workbench targets** created and done, from `target_status_history`. They are only counted here; workbench targets never enter Day (PROJ-01).
- **AI spend:** `watchtower usage llm`, every 5 minutes, for the period shown. The cell opens Usage → Watchtower. `LLMUsagePeriod.week` exists for Home and is not in the Usage tab's picker.

### Links

`HomeLinksQueries.read` and `HomeLinksBuilder.links`. A link shows only while its tab is visible, its feature is on and its module is not one that only explains itself (`AppState.homeLinksAllowed`).

## Tests

- **Guards:** `WorkbenchTargetExclusionTests.testProj01_HomeSummaryNeverReturnsAProjectTarget` (Home no longer reads `TargetQueries.homeSummary`, but the query stays guarded) and `testProj01_FeedNeverReturnsAProjectTarget`.
- **Core:** `GettingReadyTests`, `HomeDayBuilderTests`, `HomeFeedBuilderTests`, `HomeFeedQueriesTests`, `HomeLinksBuilderTests`, `HomeLinksQueriesTests`, `HomeNumbersQueriesTests`, `HomeQueriesTests`, `HomeQueriesCoachTests`, `HomeWorkbenchBuilderTests`, `HomeWorkbenchSummaryTests`, `HomeBackgroundAICardTests`.
- **Desktop:** `HomeCenterTests`, `HomeCenterSurvivesNavigationTests`, `HomeViewTests`, `HomeWaitingModelTests`, `HomeWaitingInboxTests`, `HomeInboxCenterTests`, `HomeSwitchStoreTests`, `HomeLandingTests`, `HomeLinkTests`.
- **Design shots:** `home-*`, fixtures in `DesignShotFixtures+Home.swift`.
