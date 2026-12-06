# Home with switches — two aligned columns, a day calendar, summaries instead of lists (design)

**Target:** #1198. **Mockups:** [`docs/design/mockups/home-switches/index.html`](../../design/mockups/home-switches/index.html) with one PNG per screen and state next to it. The design was approved over three rounds (asks #1072, #1073, #1074; round 3 approved in ask #1077). Sample data only.

Builds on: Home H2 in the Inbox redesign ([2026-11-28-inbox-redesign-design.md](2026-11-28-inbox-redesign-design.md) §5, D9), Home zones ([2026-10-19-home-zones-design.md](2026-10-19-home-zones-design.md)), [first-run.md](../../features/first-run.md) ("Home H2"), [learn.md](../../features/learn.md), [inbox-folders.md](../../features/inbox-folders.md) and [mobile-companion.md](../../features/mobile-companion.md).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | A mockup at real-install volumes comes before any code. | ask #1072 |
| D2 | Two columns with aligned edges. The left column (3 fr) holds Waiting for you, then Workbench. The right column (2 fr) holds Day, which spans both rows. Row 3 holds Learn Watchtower on the left and Watchman plus Numbers on the right. | ask #1073 |
| D3 | Home gets a day calendar. The **Day** block replaces Daily brief. | ask #1073 |
| D4 | Learn Watchtower comes back as a block, not a link. | ask #1073 |
| D5 | "Older" means older than 7 days. | ask #1073 |
| D6 | "Dismiss all older than 30 days" lives on Home. | ask #1073 |
| D7 | The Inbox sidebar badge counts only New, not Older. | ask #1073 |
| D8 | Home never adapts by itself to the weekday or the time of day. There is no time-of-day greeting, no "weekend, so here is Monday" and no automatic switch to weekly numbers. | ask #1074 |
| D9 | The main blocks get explicit switches instead: Waiting for you **New / Older**, Day **Today / Tomorrow / Week**, Numbers **Today / Week**. The defaults are New, Today and Today. Each switch's choice is remembered across launches. | ask #1074 |
| D10 | The header is "Home" and the date. | ask #1074 |
| D11 | The round-3 mockup is approved: "do it". | ask #1077 |
| D12 | The iPhone's Inbox tab badge also counts only New, as on the Mac. | ask #1079 |
| D13 | In the Inbox screen itself, the Waiting for you group splits too: rows older than 7 days fold under "Older ▸". | ask #1079 |
| D14 | When every Learn card is seen and the block hides, row 3 holds Numbers on the left and Watchman on the right. | ask #1079 |
| D15 | When the Workbench block is hidden and Day is taller than Waiting for you, Waiting shows more rows instead of an empty band. | ask #1079 |
| D16 | A ready-to-check session row on Home shows no PR label: Home does not read the session target's PR. | ask #1097 |
| D17 | A workbench line counts sessions that need approval or failed ("1 needs approval · 1 failed"); a line with nothing to say is not drawn. Default pending the owner's answer; the other choice drops such lines. | ask #1104 |

## Why

Home H2 (v0.30.0) broke on a real install, for four reasons:

- **The Workbench tile is uncapped.** It reuses `WorkbenchZoneView` unchanged, so it lists every ask of every workbench.
- **Row 2 has huge empty boxes.** `HomeRowsLayout` gives all row-2 tiles one height with `maxHeight: .infinity`, so Watchman and Numbers grow to the Workbench tile's height.
- **Waiting for you is flooded.** It fills with weeks-old assistant Slack drafts, each shown as a `Send to Slack` row.
- **Brief and Numbers mislead.** The brief tile renders oddly on a day without meetings, and Numbers shows zeros.

The approved design keeps the data and changes how it is presented. Each block shows a summary instead of a full list, old items fold away, and an empty block hides.

## Goals

1. **G1 — Layout** (D2). Two aligned columns, and no block taller than its content needs.
2. **G2 — Waiting for you, New / Older** (D5, D6, D7, D9). Fresh items stay on top. Stale drafts move under Older and can be dismissed in one confirmed step. The badge counts only New.
3. **G3 — Day** (D3, D9). An hour timeline for Today and Tomorrow, a seven-row Week, and the brief's urgent and due lines under the timeline.
4. **G4 — Workbench summary.** Sessions ready to check first, then one line per workbench.
5. **G5 — Learn block** (D4), with a new card, "Clear stale drafts".
6. **G6 — Watchman and Numbers sized to content**, and Numbers with Today / Week (D9).
7. **G7 — No automatic adaptation** (D8). The switches are the only way the view changes, and each choice is remembered (D9).

## Non-goals

- New data or AI. Every row and number comes from what Home or the Inbox already reads, with one exception: G2 needs the feed to say how old each waiting row is (Go, §"Go and interface changes").
- Changing what waits. The set of things that wait on the owner (`waitingCounts`, `Card.Waiting`) stays exactly as it is. Only its split by age is new.
- A Home on the iPhone. The phone has no Home tab; it gets only the New-only badge (D12) and the Inbox list's Older fold (D13), §8.
- Any other change to the Inbox list than the Older fold under All (§8).

## Anti-goals (a failure even if it works)

- A waiting item that becomes unreachable. An Older row is always one click away, under Older and in the Inbox.
- Dismiss that sends anything, or that dismisses without a confirmation naming the count.
- A read failure drawn as an empty or all-clear state (failed ≠ all-clear, PROJ-01 spirit).
- A block that grows into an empty sheet, or a view that changes by itself with the clock or the weekday.

## Layout

```
Home
Tuesday, December 8
[banners and Getting ready: unchanged, above the grid]

┌ WAITING FOR YOU [New · N|Older · M]   Inbox › ┐ ┌ DAY [Today|Tomorrow|Week]  Calendar › ┐
│ up to 5 rows · N more new ›                   │ │ hour timeline, or 7 week rows         │
│ "M older than 7 days are under Older."        │ │ (Week: a clicked day expands in place)│
└───────────────────────────────────────────────┘ │                                       │
┌ WORKBENCH  1 ready · 2 running · 10 asks Open ›┐ │                                       │
│ ready-to-check sessions (≤ 3) · Check         │ │ Urgent / Due / Overdue / overlaps     │
│ one line per workbench (≤ 5) · N more ›       │ │ Whole brief ›                         │
└───────────────────────────────────────────────┘ └───────────────────────────────────────┘
┌ LEARN WATCHTOWER  3 of N new to you   See all ›┐ ┌ WATCHMAN  one line          Journal › ┐
│ three cards · Show me                         │ ├ NUMBERS [Today|Week]                  ┤
└───────────────────────────────────────────────┘ └───────────────────────────────────────┘
Briefing · Day plan · Catch-Up · Digests  (· Learn Watchtower only while the Learn block is hidden)
```

- **Grid** (replaces `HomeRowsLayout` on Home, which is deleted; `HomeColumnsLayout` stays for `ProjectDetailView`). The new layout is `HomeGridLayout`.
  - Two columns, left 3 fr and right 2 fr, with `Spacing.page` between them.
  - Rows 1–2: the left column stacks Waiting for you, then Workbench. The right column holds Day.
  - Row 3: Learn on the left, and Watchman over Numbers on the right.
- **Aligned edges** (D2).
  - **Rows 1–2.** The left column sets the height: the sum of its blocks' natural heights (Waiting for you + `Spacing.page` + Workbench). Day fills exactly that height, and its timeline stretches to fill it (§Day).
    - **Day's content never drives the row height.** When Day's content is taller than that height (an expanded day in Week, a Today or Tomorrow range of many hours at 44 pt per hour), Day's body scrolls inside the block: the header (title, switch, "Calendar ›") and the title line stay fixed, the body (the hour timeline, or the week rows with the expanded timeline) scrolls with the system's overlay scroll indicator, and the lines under it stay pinned under the scroll area. Day never pushes Workbench (or Waiting) taller, so no left block grows an empty band for it (§Anti-goals). Test: `HomeViewTests.dayScrollsInsteadOfStretchingLeftColumn`.
    - Day has a floor: its header, the switch, six hour rows of 44 pt (a 30-minute meeting keeps one readable line), and the lines under the timeline. The floor is fixed: an expanded day or a long range never raises it (they scroll, above).
    - Only when the left column itself is shorter than that floor (in practice, Waiting for you alone with Workbench hidden) does the left column's last block (Workbench, or Waiting when Workbench is hidden) take the difference, and fills it with rows (D15):
      - **Waiting for you fills the height.** Its row cap rises from 5 to as many rows as fit in the height it is given (never fewer than 5), in both views; "N more new ›" (New) or "N more in Inbox ›" (Older) then counts the rest, and the older hint stays at the bottom. The cap is measured from the height, not from a fixed number: `HomeWaitingZoneView` lays rows until the next one would not fit. Test: `HomeViewTests.waitingFillsDayFloorWhenWorkbenchHidden`.
      - Only when fewer rows exist than fit (All clear, Nothing older, a short list) does an empty band remain under the rows; nothing else could fill it.
      - Workbench never takes the difference: when it shows, the left column is in practice taller than Day's floor; if it is not, Workbench takes it top-aligned, as before.
  - **Row 3.** It is as tall as the taller side: Learn, or Watchman + `Spacing.page` + Numbers.
    - When Learn is shorter, its cards stretch.
    - When the right side is shorter, Numbers takes the difference. Watchman never stretches.
    - **Learn hidden** (every card seen, D14): Numbers on the left (3 fr) and Watchman on the right (2 fr). Watchman takes Numbers' height with its line at the top. Test: `HomeViewTests.learnHiddenRowThreeNumbersLeftWatchmanRight`.
  - No block has `maxHeight: .infinity`. `HomeTile.minHeight` goes away.
- **Narrow** (< `HomeContent.twoColumnWidth`, 900 pt). One column in this order: Waiting for you, Day, Workbench, Learn, Watchman, Numbers, links. Each block takes its natural height. Day's timeline uses its floor of six 44 pt rows, or more when the day needs more.
- **Above the grid, unchanged.** The account purge banners, the background AI card and Getting ready.
- **Header** (D10). "Home" and the date line (`HomeContent.dateLine`, "Tuesday, December 8"). There is no greeting, and nothing in the header depends on the time.
- **Refresh.** As today: `HomeCenter` re-reads on its GRDB observations and its 30 s tick, and `HomeInboxCenter` reads the feed each minute while Home shows (`TimelineView(.everyMinute)` → `.task(id:)`).

## Switches (D8, D9)

- **Control.** Each switch is a `KitSegmentedPicker` in its block's header:
  - Waiting for you: "New · N" / "Older · M", each with its count;
  - Day: Today / Tomorrow / Week;
  - Numbers: Today / Week.
- **State.** The state lives in one app-wide `HomeSwitches` value on `HomeCenter`, so it survives tab switches (review rules, "Lifecycle & state"). It is persisted per install in `UserDefaults` by a `HomeSwitchStore`, built like `GettingReadyStore` (same file, injectable `UserDefaults`):
  - `home.waiting.view`: `new` | `older`, default `new`;
  - `home.day.view`: `today` | `tomorrow` | `week`, default `today`;
  - `home.numbers.view`: `today` | `week`, default `today`.
- **Writes.** A press writes its key at once. No code path writes a key other than the owner's press. There is no time or weekday rule (D8).
- **Unknown values.** A missing key, a value of another type or an unknown string reads as the default. Each switch decides this separately, and the store logs it once per launch (`home` logger, key name only). The value stays until the next press overwrites it. Test: `HomeSwitchStoreTests`.
- **Always one segment on.** Each switch always has exactly one segment on (`KitSegmentedPicker`, style guide). No click inside a block changes a switch: clicking a day row in Week expands that day's timeline in place (§Day), and Day stays on Week.

## 1 · Waiting for you

**Source.** The rows, as today: the Inbox feed's waiting group, read by `HomeInboxCenter` (`HomeInboxCenter.feed(strip:aside:)`: the open Inbox's `ActionStripViewModel.towerFeed` while its loader is open and its last read succeeded, else `HomeInboxCenter.readAside`), modelled by `HomeWaitingModel` on `InboxListModel`'s `.waiting` group under All. The approve gate's records come from `readHomeInboxRecords` as today.

**Two readers of one feed, and how Home stays off the Inbox's view.** The open Inbox is the second reader: its loader (`InboxFeedLoader`, request `ActionStripViewModel.feedRequest()`) reads the whole tree, and the folder the owner picked (`inbox.folder`) is a filter on the client (`InboxListModel`), as are its folds. The tower's own narrowing (`FeedRequest.Folder`, `FeedRequest.Limit`) is sent by neither Home nor the open Inbox; the badge's read sends `Limit: 1`. So:

- Home's **rows** come from `InboxListModel`'s `.waiting` group built under **All**, never from the Inbox screen's current selection or folds.
- Home's **counts** (the switch's N and M, the older hint, "N more new ›") never count rows of a feed Home displays. They are Go's numbers from the feed root: N = Σ shown folders' `Waiting − WaitingOlder`, M = Σ shown folders' `WaitingOlder` (`InboxRootModel`, `InboxFolderTree.shown`), which Go computes over every card before any `Limit` cut (`FolderMore` carries the cut part).
- **Dismiss** never plans from a feed Home has displayed: at the confirm press it does its own fresh read (§Dismiss).

**The split** (D5). A waiting row is **Older** when its stamp is more than 7 × 24 h before the tower's read time. Go decides this (`Card.WaitingOlder`, `RefFacts.Older`, `Folder.WaitingOlder`, see "Go and interface changes"). **Swift never recomputes the 7-day cutoff**, anywhere: a row's side comes from its card's or ref's `Older` flag, and every count from Go's `WaitingOlder` sums. A row's stamp (used for the age shown and the sort order, never for the split) is:

- an approval's `created_at` (`Card.Stamp` of `a<id>`; for a row drawn by the Needs approval recipe's card, `RefFacts.Stamp` of its action);
- a reminder's `remind_at`;
- a waiting thread row's record time (`RefFacts.Stamp`, new);
- any other waiting card's `Stamp`.

**Header.** "WAITING FOR YOU", the switch "New · N" / "Older · M", and "Inbox ›" (opens the Inbox as the owner left it, `HomeInboxDestination.inbox`, unchanged). The counts work like this:

- N and M are Go's sums from the latest unfiltered read (above); N + M equals the shown folders' `Waiting`, the waiting group's count under All (folded thread rows included).
- N is `InboxRootModel.newBadge`, the number the sidebar badge shows for the same read (D7). Test: `HomeWaitingInboxTests.newCountIsTheBadge`.
- An Inbox open on a folder changes neither N nor M. Test: `HomeWaitingInboxTests.countsIgnoreTheInboxFolder`.

**New** (the default):

- **Rows.** Up to 5 (more when Workbench is hidden, §Layout, D15), newest first by row stamp. This is a change: today Home keeps the Inbox's approval → reminder → other order.
- **Row content.** Who or where, the gist, the age, and one button.
  - **Who or where.** A person (`RefFacts.title`), a tool title ("Save automation") or a reminder's note.
  - **Slack drafts.** A `send_slack_message` approval shows its addressee, "→ #channel" or "→ Colleague A", from the new `Approval.Recipient`. It never shows "Send to Slack". With no recipient (an unparseable draft) it keeps the tool title.
  - **Gist.** The entry's detail: the approval's reason or summary, the card preview, the thread row's subtitle.
  - **Age.** "25 min", "3 h", "2 d", from the row stamp. A due reminder shows its time ("16:00").
- **Button.** One per row, with the rules unchanged (`HomeWaitingModel.press`): Approve only through the list's gate, Done on a due reminder, Reply or the row's own press on a thread row, Review otherwise.
  - Every row's button is `.kitSecondary` (bordered), the first row's too. No Home row carries `.kitPrimary` (C7). This is a change: today the first row's button is `.kitPrimary` (`HomeWaitingZoneView`).
  - Rows are kit rows with no dividers (style guide). The mockup draws them that way.
- **More.** Then "N more new ›" when more than 5 are New. It opens the Inbox on All (`HomeInboxDestination.all`).
- **Older hint.** When M > 0, one grey line under the rows: "M older than 7 days are under **Older**."
- **Empty.** "All clear — nothing waits for you." When M > 0, the older hint still follows it.

**Older**:

- **Lead line.** One line on top: "Older than 7 days, oldest first. Nothing here is sent until you approve it."
- **Dismiss button.** "Dismiss all older than 30 days" (`.kitSecondary`) sits beside the lead line. It shows only while at least one **proposal** in the waiting group of Home's latest read is older than 30 days. That only decides whether the button shows; the count and the ids come from the fresh read at the press (§Dismiss).
- **Rows.** Up to 5 (more when Workbench is hidden, D15), oldest first, with the age in amber (`Tone.warning`) and the button **Review** (opens its card, `HomeInboxDestination.card`). Older rows never offer Approve from Home: a draft weeks old is reviewed in its card first.
- **More.** Then "N more in Inbox ›", which opens the Inbox on All with its Older fold open (`HomeInboxDestination.allOlder`, new; §8).
- **Empty.** "Nothing older than 7 days."

**Read failure.** "Couldn't read the Inbox." with **Retry** (unchanged, `HomeInboxCenter.retry`), in both views and never All clear. The switch keeps its last counts, greyed out, and its numbers hide (`countDetail` today).

**Before the first read.** "Reading the Inbox…" (unchanged).

**Changes from v0.30.0:**

- the switch and the two views;
- New sorted newest first;
- every row button bordered (no prominent first row);
- the older hint;
- Older's own rows with Review only;
- Dismiss;
- Slack drafts named by their addressee;
- the header's count moves into the switch.

### Dismiss all older than 30 days (D6)

- **A fresh read, never the displayed feed.** The selection and its count never come from the feed Home last displayed, nor from the open Inbox's `towerFeed` (the strip branch of `HomeInboxCenter.feed(strip:aside:)` is never taken here). On the button press `HomeInboxCenter` does its own read: `HomeInboxCenter.readAside` → `TowerClient.readAside(.inboxFeed, FeedRequest(tz:))`, the `inbox.feed` tower command with no `Folder` and no `Limit` (`internal/inboxfeed` builds every card of every folder; `Limit: 0` = none), so the waiting group is whole: All folders, no card cut. It does not replace Home's shown feed. When this read fails, no dialog opens and the line under the button says "Couldn't read the Inbox." with **Retry**; nothing is sent. Older's switch counts and rows stay as last shown, because Home's own feed read did not fail (mockup: `state-dismiss-read-failed.png`).
- **Selection.** From that fresh read, every waiting **approval** row (`InboxCardClass.approval`, status `pending`) whose stamp is more than 30 × 24 h before the read's `BuiltAt`. This covers native cards and rows drawn by the Needs approval recipe. `HomeDismissPlan` (Core, pure) turns the fresh feed into the list of ids.
  - The 30-day boundary is the plan's own rule over Go's stamps; it is not the 7-day split, which stays Go's alone.
  - Older reminders, thread rows and waiting artifacts are not touched, because the block text says "only rejects proposals".
  - A failed approval (status `failed`) is not touched either: it already ran or failed, so there is nothing left to reject.
- **Confirmation.** A `confirmationDialog` (a short blocking flow, style guide):
  - title "Dismiss K proposals older than 30 days?";
  - message "They are rejected and nothing is sent. They leave the Inbox and Home.";
  - buttons "Dismiss K" (destructive) and "Cancel".
  - K is the size of the plan from the fresh read. The plan's ids are fixed when the dialog opens; "Dismiss K" rejects exactly those ids. A row that changed between the read and its reject comes back `changed` and is skipped (Results).
  - With K = 0 (everything was decided elsewhere meanwhile) no dialog opens and the next read hides the button.
- **The write.** For each selected id, oldest first, one at a time, the existing reject path runs:
  - Each reject is one `inbox.act` with `verb: approval`, `approval_verb: reject`, target `a<id>` on the app's tower (`InboxTowerWrites.act`, the writer `HomeInboxSender` already uses). `ActionStripViewModel.reject` is not called per row, because it refreshes the whole Inbox after each one.
  - After the run, one refresh: the Inbox's view model when it is attached (its refresh also refreshes the badge), else the sidebar badge, as `HomeInboxSender` does.
  - Without a tower it fails at once. Home never falls back to the CLI.
  - In Go this is `actor.reject` → `tools.Registry.Reject` → `db.TransitionAgentAction(id, ["pending"], "rejected")`. It **never runs the tool**: only approve and retry reach `runTool`. The act target resolves from the id (`KindAction`), whichever card drew the row.
  - Reject needs no AGENT-07 owner confirmation (only approve, retry and dismiss do), and no hub grant.
  - No new verb and no `make gen-interface` change for this part.
- **Progress.** While it runs, the button reads "Dismissing… i of K" and is disabled. The rows already rejected leave on the next read.
  - The run lives in `HomeInboxCenter` (app-wide), so leaving Home does not stop it or lose its result. Test: `HomeCenterSurvivesNavigationTests.dismissSurvivesNavigation`.
  - A second press while a run is going sends nothing.
- **Results.**
  - Go answers `already` for a row that is already rejected. That counts as done.
  - Go refuses with `changed` for a row decided elsewhere meanwhile (approved from the phone or the Inbox). That is skipped. It is neither a failure nor reported, because the row is no longer waiting.
  - Any other failure (a refusal or a transport error) is a failure.
- **After the run.** One read. When anything failed, a line under the button: "Dismissed D of K. F couldn't be dismissed." with **Retry**, which re-plans from a new fresh read, as the first press does. Otherwise there is no line: the rows are simply gone.
- **What stays.** The rejected rows keep status `rejected`, the value a one-by-one Reject writes today. Their chat sessions show it as "denied" (`chatstore` outcome words). A bulk dismiss is not told apart from a one-by-one Reject (C15).

### Inbox badge counts only New (D7)

- **Mac sidebar.** `ActionStripViewModel.sidebarBadge(_:)` reads a new `InboxRootModel.newBadge`: the shown folders' `waiting − waitingOlder` summed, Go's New count from the latest read. Its readers are `towerBadge` and `AppState.towerInboxBadge`, whose `limit: 1` read (no folder) carries every folder's counts, so no card list is needed and no folder filter applies.
- **No Swift cutoff, and never blank on a failure.** Swift never recomputes the 7-day cutoff for the badge.
  - **Once a tower read succeeds,** the badge shows Go's New count from the latest successful read.
  - **Before the tower first answers, and whenever the latest tower read failed or the tower is unreachable,** the badge falls back to today's local count of everything waiting (`inboxStripCount` from `awaitingOwnerCount`, as `SidebarCountsViewModel` shows today until `towerBadgeKnown`), with no age split. A failure therefore shows a larger number (New and Older together), never an empty badge that reads as "nothing waits" (failed ≠ all-clear, PROJ-01; §Anti-goals).
  - The fallback is today's local path, kept; only the age split needs the tower. The next successful read replaces the fallback with Go's New count.
  - Tests: `SidebarCountsViewModelTests.testBadgeFallsBackToLocalCountBeforeTower`, `SidebarCountsViewModelTests.testBadgeFallsBackToLocalCountWhenTowerFails`, `SidebarCountsViewModelTests.testBadgeShowsNewCountAfterTowerAnswers`.
- **Re-reads.** The badge is re-read on its existing triggers and also on a new 5-minute tick (one `limit: 1` read), so a row that ages past 7 days with no write leaves the badge within 5 minutes. Test: `SidebarCountsViewModelTests.testBadgeTickRereadsTheTower`.
- **Phone** (D12). The iPhone's Inbox tab badge (`InboxCenter.badge`) and the All row's number in its filter list (`InboxPhoneList`) read `InboxRootModel.newBadge` too. The phone has no local count: before the hub's first feed it shows no badge, as today. Its feed is read with the hub's limit, and `newBadge` sums the folders' `Waiting − WaitingOlder`, which Go computes before the cut, so cut cards count as they do today.

## 2 · Day — the day calendar and the brief (D3)

**Source.**

- **Events.** The calendar read Home already does (`HomeFeedQueries.read` → `HomeFeedData.events`, `CalendarQueries.fetchEvents`), with a wider window: from the Monday of the current week (or today, if earlier) to the later of the next Monday and today + 2 days. Then one look-ahead query for the next meeting, up to 14 days from now.
- **Filter.** Unchanged: `isShownEvent` drops all-day, cancelled and declined events.
  - All-day events that are not cancelled or declined are now read too (new `isShownAllDay`), for the all-day line.
  - Numbers keeps excluding all-day events.
- **Brief.** Urgent items come from today's brief as today (`HomeBriefOfTheDay.urgent`, from `HomeInboxCenter`'s feed).
- **Targets.** Due lines come from the targets read (`dueTargets`, `project_id IS NULL`, the PROJ-01 marker kept). It is widened to the end of tomorrow for "Due tomorrow:".
- **Builder.** A pure Core builder (`HomeDayBuilder`) turns these into `HomeDayTimeline`, `HomeWeekSummary` and `nextMeeting`. It builds a `HomeDayTimeline` for any day of the current week, so Week's expanded day (below) uses the same builder and the events Home already read.

**Header.** "DAY", the switch, and "Calendar ›" (opens the Calendar tab). The title line by view:

- Today: "Today  Tue, Dec 8 · 4 meetings · 3 h · now 11:20";
- Tomorrow: "Tomorrow  Wed, Dec 9 · 2 meetings · 1.5 h";
- Week: "This week  Dec 7 – Dec 13 · 15 meetings · 12 h".

**Today and Tomorrow — the hour timeline:**

- **Range.** From the whole hour before the first timed meeting to the whole hour after the last one ends. On Today, the range also reaches the current time when that is later. The range is clamped to the day (00:00–24:00 local, computed with `Calendar`, so a DST day has 23 or 25 hours).
- **Height.** The range stretches over the block's height (§Layout), with a floor of 44 pt per hour. When the range at 44 pt per hour is taller than the block's body (a long day), the timeline scrolls inside Day, which scrolls to the now line on Today and to the first meeting on Tomorrow only when Home opens, when the Day switch changes, or when Today rolls over to a new date. The once-a-minute now-line tick and every data refresh (the 30 s Home reload, a meeting added or moved) keep the owner's scroll position: the now line moves inside the timeline, the view does not follow it. Day keeps the left column's height (§Layout, C9).
- **Meetings.** Each meeting is a block at its time with its start time, title and length.
  - Overlapping meetings sit side by side in columns and are amber (`Tone.warning` tint). The others use the event tint.
  - A click opens the meeting in Calendar (`HomeLink.calendarEvent`, as today).
- **Now line.** A red line (`Tone.error`) at the current time. It shows on Today only.
- **All-day events.** One line above the timeline: "All day: Company offsite, Colleague B out".
- **Past midnight.**
  - A meeting that runs past midnight is drawn to the bottom edge, and its label carries the real end ("23:00 → 01:30 Release window").
  - On the next day's timeline it starts at the top edge with "→ 01:30".
- **Under Today's timeline,** in this order:
  - "Urgent:" with the brief's high-priority items;
  - "Due today:" with the targets due today (one opens itself, several open Targets, as today);
  - "Overdue:" with the targets past due, as in today's brief zone (same read, same opening rule), left out when none is overdue (C14);
  - the overlaps on one line ("16:00 Contractor call overlaps Budget review");
  - "Whole brief ›", which opens the brief in the Inbox and marks it read, as today.
- **Before today's brief exists.** The readiness line (`HomeBriefZoneView.readinessLine`, "Brief at 8:00 AM") takes Urgent's place, and the due lines come from the targets directly, as today. "Whole brief ›" hides until the brief exists.
- **Under Tomorrow's timeline.** "Due tomorrow:" and the overlaps line.
- **No meetings.** "No meetings", then "Next meeting: Mon 14, 09:30 Release sync". This is the first shown meeting after now in the next 14 days, and the line is left out when there is none. The view never switches by itself (D8).
- **Only all-day events.** The all-day line, then "No meetings" and the next meeting line.

**Week:**

- **Rows.** Seven rows, Monday to Sunday of the current week, in the owner's zone (C2). Each row has the day ("Mon 7"), "N meetings" (with " · K overlaps" when there are any), and the span "09:30 – 17:00". A day with no meetings reads "No meetings". Today's row is highlighted (the kit row's selected plate).
- **Lines under the rows.** "Next meeting: …" (the same rule as above), then the grey hint "Click a day to see its timeline."
- **Click: the day expands in place.** Clicking a day row expands that row into the day's hour timeline, right under the row; a second click on the same row collapses it. This is the approved block text: "a click on a day in Week opens its timeline" (round-3 canvas, ask #1077).
  - **The same timeline rules** as Today and Tomorrow (§Today and Tomorrow): only the hours that have events (the whole hour before the first timed meeting to the whole hour after the last), overlapping meetings side by side in amber, the all-day line above it, past-midnight labels, 44 pt per hour. The now line shows only when the expanded day is today. The lines under Today's and Tomorrow's timelines (Urgent, Due, Overdue, overlaps, Whole brief) are not repeated: the expanded day holds the all-day line and the timeline only. A day with no meetings expands to "No meetings".
  - **One day at a time.** Expanding a day collapses the one open before it.
  - **A disclosure row.** Each row carries a chevron (`IconSize.chevron`, ▸ collapsed, ▾ expanded) and is a kit row (`.kitRow`); today's row keeps its selected plate whether expanded or not. No divider between rows or around the timeline (style guide).
  - **The switch stays on Week.** Exactly one segment stays on (`KitSegmentedPicker`); expanding a day writes no switch key.
  - **Not remembered.** The expanded day is view state (`@State` in `HomeDayZoneView`), never written to `UserDefaults`; each launch, and each switch back to Week, starts with every day collapsed. When the week rolls over (Sunday → Monday midnight while Home shows), an expanded day that is no longer in the shown week collapses.
  - **Height.** Expanding a day never makes Day taller. Day keeps the left column's height (§Layout); the week list (the seven rows and the expanded timeline at 44 pt per hour) scrolls inside the block under the fixed header, switch and title line, with the lines under it ("Next meeting", the hint) pinned below the list. On expand the list scrolls the expanded row into view (its row at the top of the list area, as much of its timeline under it as fits); collapsing leaves the list where it is, clamped to its new end. Workbench stays at its natural height, with no empty band. Day's floor does not change when a day expands.
  - **Meetings.** A meeting in the expanded timeline opens in Calendar (`HomeLink.calendarEvent`), as everywhere else. A day row itself opens nothing outside Home.
  - Tests: `HomeViewTests.weekDayExpandsInline` (a click expands that row's timeline, a second click collapses it, the switch stays on Week), `HomeViewTests.weekExpandScrollsRowIntoView` (expanding a day whose row sits below the visible list scrolls it into view; Day's and Workbench's heights are unchanged), `HomeViewTests.dayScrollsInsteadOfStretchingLeftColumn`, `HomeViewTests.weekOneDayExpandedAtATime`, `HomeViewTests.weekExpandedDayNotRemembered`, `HomeViewTests.weekRolloverCollapsesExpandedDay`, `HomeDayBuilderTests.anyWeekdayTimeline` (now line only when the day is today). `HomeViewTests.dayScrollKeptOnRefresh` (scroll the timeline, fire the minute tick and a data reload: the position is unchanged), `HomeViewTests.dayScrollsToNowOnOpenAndSwitch` (opening Home and switching Tomorrow → Today scroll to the now line).
  - Mockups: `state-week-day-expanded-grid.png` (the whole grid: Day at the left column's height, the week list scrolled to the expanded Thu 10 with the rows above and below clipped and the scroll indicator on the right, Workbench at its natural height with no band) and `state-week-day-expanded.png` (the block alone, drawn at its content's height to show the expanded content whole).

**Read failure.** "Couldn't read today's plan." with **Retry**, for the parts that failed. It is never an empty day (`HomeBriefZoneView.failedParts`, extended to the calendar in every view and to the brief only on Today).

**Changes from v0.30.0:**

- Daily brief becomes Day: the timeline, the switch and Week;
- the next meeting looks up to 14 days ahead instead of the next day with meetings within 3 days;
- the all-day line;
- the overlaps line, which Home derives from the events, where today it derives no conflict;
- "Due tomorrow:".

## 3 · Workbench

**Source.**

- **Sessions.** The live session states (`HomeEnvironment.workbenchSessions`, from `SessionAgentStateCenter`).
- **Asks.** The open asks with their workbench (`HomeQueries.workbench` → `WorkbenchAskRows`; `OwnerAsk.kind` is review, check, question or folder; `OwnerAsk.createdAt`).
- **Coach.** The coach proposal (`HomeWorkbenchData.coach`, as today).
- **Builder.** A pure Core builder (`HomeWorkbenchSummary`) replaces `HomeWorkbenchBuilder`'s blocks for Home.

**Header.**

- The title is "WORKBENCH" with a summary: "1 ready · 2 running · 10 asks". A zero part is left out.
- "Open ›" opens the Workbench tab, as today's "Open →". The arrow changes to "›" like the other blocks.

**Ready to check** (top):

- Up to 3 sessions in `readyToCheck`, oldest state first.
- Each row has the session title (its task), then "workbench · ready to check", and **Check**. No PR label (D16): Home reads no target column for it.
- **Check** is `.kitSecondary` (bordered), never `.kitPrimary` (C7). It opens Branch review: `HomeLink.workbench(WorkbenchRoute(projectID:, pane: .review, subjectID: sessionID))`, the route Home uses today.

**Per workbench** (below):

- One line per workbench with live sessions or open asks.
  - **Name.**
  - **Activity.** "2 running · 4 asks · 3 questions, 1 review": the working sessions, the open asks, and the asks by kind.
  - **Sessions that need you** (D17). "1 needs approval", "1 failed" after the running part, for sessions in those states. A line with no part and no oldest age (only ready, background or spec-review sessions) is not drawn: a ready session already has its row above.
  - **Oldest.** The age of its oldest open ask ("oldest 3 h"), amber when older than 7 days.
- **Order.** The workbench with the oldest ask comes first. Workbenches with no ask follow, by name.
- **Cap.** Up to 5 lines, then "N more ›", which opens the Workbench tab.
- **Click.** A line opens that workbench with its "Waiting for you" stack: the sessions panel shown and the oldest ask opened, as the Analytics hint's **Open Waiting for You** does (`WorkbenchesViewModel+Asks`).

**Coach.** "Coach suggests" stays one line at the bottom with Accept / Decline (and Open in Analytics), unchanged except that Accept moves from `.kitPrimary` to `.kitSecondary` (C7).

**Empty.** With no sessions and no asks there is no block, as today (`HomeSnapshot.showsWorkbench`). The left column is then Waiting for you alone.

**Read failure.** One line, "Couldn't read the workbench." with **Retry** (`homeCenter.rereadNow`). It is never empty. The live sessions still show.

**Changes from v0.30.0:**

- a summary instead of every session and every ask of every workbench;
- the ready-to-check rows with Check, bordered; Coach's Accept bordered too;
- the header summary;
- Retry on the error line.

## 4 · Learn Watchtower (D4)

**Source.** `LearnCenter.zone` (`LearnSelection`) as today:

- `home` holds up to three unseen cards;
- `total` and `seenCount` give the header;
- `sections` feeds See all.

**Header.** "LEARN WATCHTOWER", then "3 of N new to you", where N = `total − seenCount`. "See all ›" opens `LearnAllSheet`, unchanged.

**Cards.**

- Three cards side by side. Each has its title, one line of text and **Show me**, the card's primary action (`LearnZoneActions.primary`, recording `action`, LEARN-01).
- There is no Got it on the block: it stays in See all.
- The cards are `Card` surfaces.

**New card.** "Clear stale drafts", added in `docs/guide/features/home.md` under Waiting for you:

```
<!-- learn
id: home-clear-stale-drafts
title: Clear stale drafts
text: Dismiss old assistant drafts from Home in one step: **Older**, then **Dismiss all older than 30 days**.
area: communication
level: basics
kind: feature
since: next
action: nav:home
-->
```

**All seen.** When `home` is empty and `total > 0`, there is no block, and "Learn Watchtower" appears at the end of the links line. It opens See all, as today's link does. Row 3 then holds Numbers on the left and Watchman on the right (§Layout, D14).

**Failed or empty catalog.** No block and no link, as today.

**Changes from v0.30.0.** Learn is a block again (it was a link since H2). The link shows only while the block is hidden.

## 5 · Watchman

**Source.** As today: `HomeSnapshot.watchman` (`WatchmanNightCounts`) and `watchmanOff`.

**Content.**

- One line: "Night: 4 decisions · 1 unsure" (`WatchmanJournalCopy.homeRow`), with the unsure part amber, or "Quiet night, nothing to decide.".
- "Journal ›" on the right opens the journal in the Inbox, unchanged.
- The block never stretches (§Layout).

**Off.** "Watchman decides for the sessions you hand to it." with **Turn On** (Settings → Profile → Watchman, unchanged). Journal › is hidden. Turn On stays `.kitPrimary`, as today (`WatchmanHomeRow`): it is Home's only prominent button (C7).

**Read failure.** Today a failed read (`HomeCenter.watchmanNight` catches it) leaves the night nil, so the tile shows the quiet line: a failure drawn as all-clear. This spec adds `HomeWatchmanRead.failed`. The line then reads "Couldn't read last night." with **Retry** (`homeCenter.rereadNow`), and it is never quiet and never off (C11).

**Changes from v0.30.0.**

- Sized to content instead of a 150 pt tile.
- Copy: `quietLine` becomes "Quiet night, nothing to decide.", and `offLine` drops ", and writes a journal each night".

## 6 · Numbers

**Source.** `HomeNumbersQueries.read`, which gains a range: today (start of day → +1 day) or the current week (Monday 00:00 → next Monday 00:00, local). AI spend comes from `HomeCenter.aiSpend`:

- for Today, `usage llm --since today`, as now;
- for Week, `usage llm --since week`, a new period value (Monday 00:00 local to now) in `cmd/usage_llm.go` and in `LLMUsagePeriod`.

**Header.** "NUMBERS" and the switch Today / Week (D9). It was "Today in numbers".

**Cells** (a four-column row, wrapping on narrow):

- messages to me / sent;
- meetings and hours ("4 · 3 h", caption "meetings · 3 h");
- AI spend, where the value itself is the link to Usage → Watchtower;
- targets new / done (the same source as today's "workbench targets new / done", workbench targets only; the label drops "workbench" for width, C16);
- meetings recorded, only when it is above 0.

The Claude plan cell (5 h · week) is removed: the limits are in the status bar.

**Zeros.** A zero shows as **0**. Nothing switches to Week by itself (D8).

**Read failure.** "—", per field, as today.

**Changes from v0.30.0:**

- the switch;
- the week range;
- the plan cell removed;
- meetings recorded hidden at 0;
- the captions shortened;
- sized to content.

## 7 · Links

- **Content.** "Briefing · Day plan · Catch-Up · Digests" on one line under the blocks, each shown while its tab is visible, unchanged (`LinksZoneView`, `HomeLinksQueries`).
- **Learn Watchtower.** It joins the line only while the Learn block is hidden.
- **Failure.** A failed links read says so, as today.
- **Help line.** The "Stuck? Press ⌘/ to ask, or open the User Guide." line under Home goes, as in the approved mockup (C13, ask #1077). ⌘/ and Help › User Guide stay reachable from the Help menu, unchanged. Test: `HomeViewTests.noHelpLine`.

## 8 · The Inbox list: Older folds (D13)

The Inbox screen's Waiting for you group (Mac and phone; both draw `InboxListModel`) splits at 7 days the same way Home does, from the same Go flags.

- **Where.** Only under the **All** filter. Under Needs approval, Waiting for me and every folder the list is unchanged: Needs approval must draw every open approval on screen (APPROVAL-01), so no fold may hide one there (C17).
- **New rows.** Rows whose card or ref is not `Older` are listed as today, in today's order.
- **The header's number is unchanged.** It counts every waiting row under every filter, as today ("Waiting for you (241)"); the fold line shows how many of them are older ("Older than 7 days · 234"). Only the badge counts New (D7, D12). Test: `InboxListModelTests.testHeaderCountsEverythingAsToday`.
- **The fold.** Rows marked `Older` leave their place and fold under one line at the end of the group: "▸ Older than 7 days · M", collapsed by default. M has one formula, the same shape as the header's count today: the older rows the fold lists (rows hidden on this device left out, `InboxHiddenRows`, which Go never sees), plus, on the phone, the older part of the cards the hub's limit cut (`FolderMore.waitingOlder` of the shown folders). Go's `Folder.WaitingOlder` is not used for M; it feeds only the badge (`newBadge`) and Home's counts.
  - **Home's Older count and the fold's M can differ by the rows hidden on this device.** Home's N and M and the badge are Go's sums, which count every waiting row; the Inbox's header and fold count the rows the list draws, hidden ones left out. This is today's rule, not a new one: today the badge (Go's `waiting`) and the Inbox header already differ the same way. With nothing hidden the two are equal, and on the Mac (no cut) M equals Σ shown folders' `WaitingOlder`. Hiding is a per-device view choice that Go never sees, so neither side can count it the other's way without moving `InboxHiddenRows` into Go; that is out of scope. Tests: `InboxListModelTests.testFoldEqualsGoSumWhenNothingHidden`, `InboxListModelTests.testFoldCountLeavesOutHiddenRows`.
  - A click (Mac) or tap (phone) opens it in place: "▾ Older than 7 days · M", then the older rows in today's order, drawn exactly like the other rows of the list, with the same buttons (the Inbox, unlike Home, keeps Approve; C10 is Home-only). A second click closes it.
  - The open state is not remembered (C18): it lives in the list's view state (`ActionStripViewModel.olderOpen` on the Mac, `InboxPhoneList` state on the phone), as a card's "▸ N more threads" fold does, and closes on relaunch. Home's "N more in Inbox ›" sets it open.
  - **A selected row is never inside a closed fold** (Mac). Whenever the list's selected entry is an `Older` row under All, the fold opens and the row is scrolled into view. This covers every way in:
    - Home's **Review** on an Older row (`HomeInboxDestination.card` → `ActionStripViewModel.openFromHome(cardID:replyTo:)`, which always shows All without saving the filter): the card is selected under All, where the fold opens on its row;
    - a notification or another route that selects an older card;
    - the selected row aging past 7 days: the next feed read moves it to the fold, and the fold opens instead of the selection vanishing into it. The fold stays open until the owner closes it; it is still not remembered.
    - Tests: `InboxListPanelTests.reviewFromHomeOpensFoldOnTheRow`, `InboxListPanelTests.selectedRowAgingIntoOlderOpensFold`.
  - The phone has no list selection: a tapped row pushes its card, and a route opens the card itself, so a closed fold never hides what the phone shows.
  - A card with both new and older thread rows splits by row (`RefFacts.Older`); its older rows go to the fold, and its thread fold counts only the rows left in place.
  - On the phone, older rows the hub's limit cut are not listed in the open fold; the existing "N more waiting — open on the Mac" line follows the group as today.
- **Nothing new.** When every waiting row is older, the group stays: its header counts every waiting row as always (here all of them older), and under it there is only the fold line, so the older rows are still reachable. Test: `InboxListModelTests.testOnlyOlderKeepsTheGroup` (asserts the header equals M, never 0). With nothing waiting at all the group is left out, as today.
- **An older tower** sends no `WaitingOlder` and no `Older` flags: every row reads as New and there is no fold.
- **Edge cases and failures** (each also in §"Failure modes and races"):
  - **Read failure or before the first read.** The list shows its existing error or loading state; no fold and no counts are drawn, never a "0" that reads as all clear (PROJ-01).
  - **Keys.** ↑/↓ skip the rows of a closed fold, as they skip a folded Earlier's rows (`ActionStripViewModel+ListKeys`); the fold line is not a row. ⌘↩ presses only what is drawn (STRIP-03), so a row inside a closed fold is never pressed. Test: `InboxListKeysTests.arrowsSkipClosedOlderFold`.
  - **Rows hidden on this device** (`InboxHiddenRows`) are left out of M by the formula above; the cut part is added on top and holds no hidden row (the phone cannot hide what it never received). Tests: `InboxListModelTests.testFoldCountLeavesOutHiddenRows`, `InboxListModelTests.testOlderFoldCountIncludesCut` (one feed with both a hidden older row and a cut older card, asserting M = listed + cut).
  - **A row in the open fold is decided** (Approve, Reject, Done, from here, the phone or Home's Dismiss). It leaves the fold at the next read and M drops; the selection moves on as today. When M reaches 0 the fold line goes and its open state resets. Test: `InboxListModelTests.testEmptyFoldDisappears`.
  - **A feed reload while the fold is open** keeps it open; a reload never closes it, only the owner or a relaunch does.
  - **A row ages past 7 days** between reads: it moves into the fold at the next read (the feed's tick), never between.
- **Tests.** `InboxListModelTests.testOlderFoldsUnderAllOnly`, `InboxListModelTests.testNeedsApprovalNeverFolds`, `InboxListModelTests.testOlderFoldCountIncludesCut`, `InboxListModelTests.testMixedCardSplitsByRow`, `InboxListModelTests.testOnlyOlderKeepsTheGroup`; Desktop `InboxListPanelTests.olderFoldOpensInPlace`, `InboxListPanelTests.homeMoreOpensOlder`; phone `InboxListScreenTests.testOlderFoldOpensInPlace`.
- **Mockups.** `state-inbox-older-folded.png`, `state-inbox-older-open.png`, `state-phone-inbox-older.png`.

## Go and interface changes

All changes are additive. `FeedVersion` does not bump.

- **`internal/tower/api`** (`inbox.go`):
  - `Card.WaitingOlder int` (`json:"waiting_older,omitempty" swift:"zero"`): the part of `Card.Waiting` whose rows are older than 7 × 24 h at the read.
  - `Folder.WaitingOlder int`: the folder's cards summed, the same shape as `Folder.Waiting`.
  - `FolderMore.WaitingOlder int`: the part of `FolderMore.Waiting` that the cut cards held.
  - `RefFacts.Stamp string` (RFC 3339 UTC): the record's own time, an inbox item's message time or an action's `created_at`.
  - `RefFacts.Older bool`.
  - `Approval.Recipient string`: a `send_slack_message` draft's addressee label ("#channel", a person's name, from the same `slackProposal` that writes the "To:" summary line), "" for other tools and for a draft whose recipient does not resolve.
- **`internal/inboxfeed`.**
  - One cutoff, `olderThan = now − 7 × 24 h`, taken once per feed build from the act/feed clock. It is used by `waitingCounts`'s new twin `waitingOlderCounts` and by each card's builder.
  - An approval's or reminder's whole `Waiting` is older or not. An artifact counts its waiting refs whose `Stamp` is older.
  - The limit cut carries `WaitingOlder` into `FolderMore`.
- **`internal/hub/slices/sources/inbox.go`.** The new card, ref and approval fields ride the `inbox_card-<id>` records, and `Folder.WaitingOlder` rides the folder record inside its embedded `Folder`, as the other fields do. The cut part does not ride by itself: the folder record sums `Feed.More` into `more` and `more_waiting` and drops the rest, so it gains `more_waiting_older` (`inboxFolderRecord.MoreWaitingOlder`, the `FolderMore.WaitingOlder` entries summed per folder, `omitempty`). A record is at most a few bytes larger. Test: `TestInboxSource_FolderRecordCarriesMoreWaitingOlder`.
- **The phone's hub decoder** (`WatchtowerMobile/…/Inbox/HubTransport.swift`, `FolderExtra` and the records-to-`Feed` rebuild) reads `more_waiting_older` into the rebuilt `FolderMore(waitingOlder:)`, 0 from an older hub (then M lists only received rows, and the badge is unchanged by it: `newBadge` reads `Folder.WaitingOlder`, which already counts the cut cards). Test: `HubTransportTests.testFolderRecordMoreWaitingOlder`.
- **These change together:** `inboxfeed`'s limit cut (`FolderMore.WaitingOlder`) → `api` + `make gen-interface` → the hub folder record → `HubTransport` → `InboxListModel`'s M. A plan task for the fold names all five.
- **`cmd/usage_llm.go`.** `--since week`. This is a CLI value only, not the interface.
- **`make gen-interface`: yes.** The `api` types change, so the generated Swift (`WatchtowerInterface/…/Generated/`) and `internal/tower/interface_version.go` are regenerated, along with `api/testdata/Feed.json` (golden `-update`). `make gen-interface-check` must pass.
- **WatchtowerInterface** (Swift, shared with the phone):
  - `InboxRootModel.newBadge`, read by the Mac sidebar and the phone's tab badge (D7, D12). `badge` stays for the counts that mean everything waiting.
  - `InboxListEntry` gains `older: Bool` and `stamp: Date?` from the card or ref, which `HomeWaitingModel` uses to split and sort.
  - `InboxListModel` gains the Older fold under All (`olderOpen` parameter, `InboxListGroup.olderFold`), §8.
- **The phone.** It reads the same feed through the hub, and has no Home. Its tab badge counts New (D12) and its Inbox list gets the Older fold under All (D13, §8). An older phone decodes a newer tower thanks to `swift:"zero"`/`omitempty` and keeps counting everything waiting; a newer phone decodes an older tower with zeros, which reads as "nothing older". `make mobile-test` runs in the gate; the badge and list expectations change as §8 lists.
- **No migration.** No table or column changes.

## Behaviour changes to existing screens and APIs, each mapped to one ask

| Change | Where | Ask |
|---|---|---|
| The grid (two aligned columns, Day spanning rows 1–2, row 3 Learn + Watchman/Numbers); `HomeRowsLayout` and `HomeTile.minHeight` go | `HomeView`, new `HomeGridLayout` | #1073 |
| Daily brief becomes Day, with a timeline and Week | `HomeBriefZoneView` → `HomeDayZoneView` | #1073 |
| Learn is a block again; the link shows only while the block is hidden | `LearnZoneView`, `LinksZoneView` | #1073 |
| Waiting for you is split at 7 days (New / Older) | `HomeWaitingModel`, Go `WaitingOlder` | #1073 |
| New is sorted newest first (today: approval → reminder → other) | `HomeWaitingModel` | #1073 (the approved block text: "fresh on top") |
| Older rows offer Review only, never Approve (C10) | `HomeWaitingModel`, `HomeWaitingZoneView` | #1077 (the approved mockup draws Older rows with Review only) |
| Dismiss all older than 30 days on Home (sends nothing, confirms with the count from a fresh unfiltered read) | `HomeInboxCenter`, `HomeDismissPlan` | #1073 |
| Dismiss touches only proposals (pending approvals), never reminders, thread rows or artifacts | `HomeDismissPlan` | #1073 (the approved block text: "Dismiss only rejects proposals, sends nothing") |
| The Mac sidebar badge counts only New, from Go's count; today's local count of everything waiting stays as the fallback before the tower answers and after a failed read (only the age split needs the tower) | `ActionStripViewModel.sidebarBadge`, `InboxRootModel.newBadge`, `SidebarCountsViewModel` | #1073 |
| The badge's 5-minute tower tick (C6) | `SidebarCountsViewModel` | #1073 (a technical consequence of the New-only badge: aging alone must move it) |
| No `.kitPrimary` on Home rows: Waiting's first-row button, Workbench's Check and Coach's Accept become `.kitSecondary`; Watchman's Turn On stays the one prominent button (C7) | `HomeWaitingZoneView`, `WorkbenchZoneView` | — (house rule: the style guide's one prominent action per screen; no new decision) |
| A click on a day row in Week expands that day's timeline in place (one day at a time, not remembered); the switch stays on Week | `HomeDayZoneView`, `HomeDayBuilder` | #1077 (the approved round-3 block text: "a click on a day in Week opens its timeline") |
| The help line under Home goes; help stays in the Help menu (C13) | `HomeView.helpLine` | #1077 (the approved picture has no such line) |
| The three switches with their defaults, remembered in `UserDefaults` | `HomeSwitches`, `HomeSwitchStore` | #1074 |
| No time-of-day greeting or weekday adaptation; the header is "Home" + date | `HomeContent.header` (already so; pinned by a test) | #1074 |
| Numbers Today / Week with `usage llm --since week`; zeros shown, never an automatic switch | `NumbersZoneView`, `HomeNumbersQueries`, `cmd/usage_llm.go` | #1074 |
| Numbers cells as drawn: plan cell removed, meetings recorded only above 0, shorter captions | `NumbersZoneView.cells` | #1077 |
| Workbench summary (ready ≤ 3, per-workbench ≤ 5, header summary) | `WorkbenchZoneView`, `HomeWorkbenchSummary` | #1077 |
| Slack drafts named by addressee | `Approval.Recipient`, `HomeWaitingModel` | #1077 |
| Watchman sized to content, copy as drawn | `WatchmanHomeRow` | #1077 |
| Watchman's read failure line (C11) | `WatchmanHomeRow`, `HomeWatchmanRead.failed` | — (house rule PROJ-01, failed ≠ all-clear; no new decision) |
| The new Learn card "Clear stale drafts" | `docs/guide/features/home.md` | #1077 |
| The iPhone's tab badge and its All row count only New | `InboxCenter.badge`, `InboxPhoneList`, `InboxRootModel.newBadge` | #1079 |
| The Inbox list (Mac and phone, All only) folds rows older than 7 days under "Older ▸"; the group header's number is unchanged; a selected older row opens the fold | `InboxListModel`, `InboxListPanel`, `InboxPhoneList` | #1079 |
| Home's "N more in Inbox ›" (Older) opens the Inbox with the fold open | `HomeInboxDestination.allOlder` | #1079 (the fold exists only because of it; without it the link would land on a closed fold) |
| Learn hidden: row 3 is Numbers left, Watchman right | `HomeGridLayout` | #1079 |
| Workbench hidden: Waiting shows as many rows as fit Day's floor | `HomeWaitingZoneView`, `HomeGridLayout` | #1079 |

## Calls I made (the owner can overturn any)

- **C1. Go decides Older.** The badge reads a `limit: 1` feed with no cards, so the count must come from Go anyway. Having Go also mark each card and ref keeps one rule for the badge, Home and a future phone.
- **C2. Week is Monday to Sunday, local.** This is what the mockup draws ("Mon–Sun"), whatever the locale's first weekday.
- **C3. The 7- and 30-day boundaries are rolling** (7 × 24 h, 30 × 24 h), not calendar days.
- **C4. The next meeting looks up to 14 days ahead.** With none, the line is left out.
- **C5. Dismiss is a loop of the existing reject, one at a time, oldest first,** not a new bulk verb. No interface change, the first decision wins on each row, and a partial failure is per row.
- **C6. The badge gets a 5-minute tower tick,** so aging alone moves it.
- **C7. No `.kitPrimary` on Home rows.** The style guide allows at most one prominent action per screen and makes no exception for empty states (its `FeatureEmptyState` draws its own action prominent). So every Waiting row button, Workbench's Check and Coach's Accept are `.kitSecondary` (bordered), and the only prominent button on Home is Watchman's Turn On, which shows only while Watchman is off. Rows are kit rows without dividers, so the repo mockup does not copy the canvas's row lines.
- **C8. The switches are per install** (`UserDefaults.standard`), not per workspace: they are view preferences.
- **C9. Day follows the left column's height; its content never sets it.** A taller Day content (an expanded Week day, a long timeline) scrolls inside Day instead of stretching the left column. Day keeps a fixed floor (header, switch, six 44 pt hour rows, the lines under); only a left column shorter than that floor is stretched, and then Waiting fills it with rows (D15).
- **C10. Older rows offer Review only, never Approve.**
- **C11. A failed Watchman read gets its own line** ("Couldn't read last night." + Retry) instead of today's quiet line, under the failed ≠ all-clear rule.
- **C13. The help line under Home goes, as in the approved mockup; help stays in the Help menu.**
- **C14. "Overdue:" stays under Today's timeline,** after "Due today:", as in today's brief zone.
- **C15. Dismiss all older than 30 days rejects exactly like a one-by-one Reject** (`rejected`); no separate status.
- **C17. The Inbox's Older fold is only under All.** Needs approval must draw every open approval (APPROVAL-01), and the other folders are the owner's own narrowing, so a fold there would hide what they picked a folder to see.
- **C18. The Inbox's Older fold is not remembered,** like a card's thread fold: it opens closed each launch, so the list always starts with what is new.
- **C16. Numbers' "targets new / done" stays workbench targets only** (today's source); the label drops "workbench" for width.
## Failure modes and races

| Path | Failure | Exit | Test |
|---|---|---|---|
| Feed read (Waiting for you) | the tower does not answer, or the read fails | "Couldn't read the Inbox." + Retry in New and Older; the switch counts hide; never All clear | `HomeViewTests.waitingReadFailed` (kept), `HomeViewTests.olderReadFailedNeverEmpty` |
| Day timeline refresh while the owner has scrolled | the minute tick or a reload re-renders the timeline | the scroll position is kept; auto-scroll happens only on open, on a Day switch change, or on a date rollover | `HomeViewTests.dayScrollKeptOnRefresh` |
| Calendar or targets read (Day) | a source throws, or a table is missing mid-migration | "Couldn't read today's plan." + Retry for the parts that failed, in every view; never "No meetings" | `HomeViewTests.dayReadFailedNeverEmpty` (replaces `briefOfTheDayBeforeBriefAndOnReadFailure`) |
| Brief read (Day, Today) | the Inbox read fails while the calendar reads | the timeline shows; the failure line names the brief with Retry; Urgent is not drawn as "none" | `HomeViewTests.dayBriefFailedKeepsTimeline` |
| Workbench read | `HomeWorkbenchData.failed` | "Couldn't read the workbench." + Retry; live sessions still show; never "no block" | `HomeViewTests.workbenchReadFailed` |
| Dismiss | the Inbox is open on a folder filter (or Home's shown feed is the open Inbox's) while Home computes Dismiss | the plan comes from Home's own fresh `readAside` (no folder, no limit), never the shown feed: K and the ids cover every pending proposal older than 30 days in All | `HomeInboxCenterTests.dismissIgnoresTheInboxFolder` |
| Dismiss | the fresh read at the press fails | no dialog; "Couldn't read the Inbox." + Retry under the button (`state-dismiss-read-failed.png`); nothing is sent | `HomeInboxCenterTests.dismissReadFailedSendsNothing` |
| Waiting counts and badge | the Inbox is open on a folder filter | N, M and the badge are Go's sums over the shown folders of an unfiltered read; the folder changes none of them | `HomeWaitingInboxTests.countsIgnoreTheInboxFolder` |
| Dismiss | one reject fails (refused, transport) | the run goes on; then "Dismissed D of K. F couldn't be dismissed." + Retry (re-plans from a fresh read) | `HomeInboxCenterTests.dismissPartlyFails` |
| Dismiss | a row is approved meanwhile from the phone or the Inbox | Go's `changed` refusal; the row is skipped, not counted as a failure; the approval stands (first decision wins, `TransitionAgentAction` from `pending` only) | Go `TestAct_RejectAfterApproveIsChanged`; Swift `HomeInboxCenterTests.dismissSkipsADecidedRow` |
| Inbox Older fold | the phone's feed was cut by the hub's limit and older rows are among the cut cards | M = the received older rows (hidden left out) + the cut part `FolderMore.waitingOlder`; the open fold lists the received older rows and the existing "N more waiting — open on the Mac" line follows | `InboxListModelTests.testOlderFoldCountIncludesCut` |
| Inbox Older fold | an older tower sends no `WaitingOlder` or `Older` | every row reads as New; no fold; the badge counts all waiting, as today | `InboxListModelTests.testOlderFoldsUnderAllOnly` (zero-field case) |
| Inbox Older fold | a row ages past 7 days while the fold is closed | the next feed read moves it into the fold and M grows; nothing is lost, the row is one click away | `InboxListModelTests.testOlderFoldsUnderAllOnly` |
| Inbox Older fold | the selected row (or the card Home's Review opens) is older than 7 days | the fold opens on it and scrolls it into view; a selection is never hidden in a closed fold | `InboxListPanelTests.reviewFromHomeOpensFoldOnTheRow`, `InboxListPanelTests.selectedRowAgingIntoOlderOpensFold` |
| Inbox Older fold | the Inbox read fails or has not answered | the existing error or loading state; no fold, no counts, never a 0 | `InboxListModelTests.testNoFoldWithoutAFeed` |
| Inbox Older fold | the last row of an open fold is decided | the fold line goes; its open state resets | `InboxListModelTests.testEmptyFoldDisappears` |
| Inbox Older fold | ↑/↓ or ⌘↩ while the fold is closed | the keys skip its rows; ⌘↩ presses only a drawn button | `InboxListKeysTests.arrowsSkipClosedOlderFold` |
| Dismiss | a row is already rejected (a double press, a second Mac window) | Go's `already`; counted done; a second press during a run sends nothing | `HomeInboxCenterTests.dismissTwiceSendsOnce` |
| Dismiss | the owner leaves Home mid-run | the run continues in `HomeInboxCenter`; the result shows on return | `HomeCenterSurvivesNavigationTests.dismissSurvivesNavigation` |
| Dismiss | no tower | fails at once with `TowerText.couldNotSend`; nothing is written; no CLI fallback | `HomeInboxCenterTests.dismissWithoutTowerSendsNothing` |
| Dismiss | the tool would run | impossible by path: reject never reaches `runTool` | Go `TestAct_RejectNeverRunsTheTool` |
| Watchman read | `watchmanNight` throws | "Couldn't read last night." + Retry; never the quiet line, never Turn On | `HomeViewTests.watchmanReadFailed` |
| Switch store | a key is missing, of another type, or an unknown string | the default for that switch only; logged once; the next press overwrites it | `HomeSwitchStoreTests.unknownValueReadsDefault` |
| Day timeline | no events | "No meetings" + the next meeting line (or none); no empty grid | `HomeDayBuilderTests.noEvents` |
| Day timeline | only all-day events | the all-day line + "No meetings" | `HomeDayBuilderTests.allDayOnly` |
| Day timeline | a meeting runs past midnight | clipped at 24:00 with its real end in the label; shown from 00:00 on the next day | `HomeDayBuilderTests.pastMidnight` |
| Day timeline | a DST day | hours from `Calendar`, 23 or 25 rows; no duplicated or missing hour | `HomeDayBuilderTests.dstDay` |
| 7-day boundary | a row crosses 7 days while Home is open | the next feed read (each minute while Home shows) moves it from New to Older; the badge follows within 5 minutes (C6) | Go `TestFeed_WaitingOlderSplitsAtSevenDays`; `HomeWaitingInboxTests.rowMovesToOlderOnTheNextRead` |
| 30-day boundary | a row crosses 30 days between the confirmation and the run | the plan is fixed from the fresh read at the press (K ids); the run rejects exactly those, never more | `HomeDismissPlanTests.planIsFixedAtThePress` |
| Day content taller than the left column | a Week day is expanded, or Today's or Tomorrow's range at 44 pt per hour is taller than the block | Day keeps the left column's height; its body scrolls under the fixed header and switch (Week: the expanded row is scrolled into view); Workbench keeps its natural height, no empty band | `HomeViewTests.dayScrollsInsteadOfStretchingLeftColumn`, `HomeViewTests.weekExpandScrollsRowIntoView` |
| Week rollover while a day is expanded | Sunday becomes Monday while Home shows Week | the week rebuilds; an expanded day outside the new week collapses; the switch stays on Week | `HomeViewTests.weekRolloverCollapsesExpandedDay` |
| Midnight while Home is open | Today becomes tomorrow | `TimelineView(.everyMinute)` rebuilds; Today shows the new day; a remembered Tomorrow shows the new tomorrow (no automatic switch) | `HomeViewTests.midnightKeepsTheSwitch` |
| Older tower, newer Mac | the feed has no `waiting_older` / `older` | decodes as 0 / false: everything is New, as in v0.30.0; nothing is hidden | `InboxRootModelTests.newBadgeWithoutWaitingOlder` |
| Badge without a tower answer | the tower has not answered yet, the latest tower read failed, or the tower is unreachable | today's local count of everything waiting (`awaitingOwnerCount`, no age split, no Swift cutoff); never an empty badge; Go's New count again after the next successful read | `SidebarCountsViewModelTests.testBadgeFallsBackToLocalCountBeforeTower`, `SidebarCountsViewModelTests.testBadgeFallsBackToLocalCountWhenTowerFails`, `SidebarCountsViewModelTests.testBadgeShowsNewCountAfterTowerAnswers` |

**Writers of the same data, and who wins:**

- **`agent_actions` status.** Written by Home's Dismiss (reject), the Inbox's Approve/Reject, the phone's `inbox.act` through the hub, and the chat surfaces. `TransitionAgentAction` moves only from `pending`, so the first decision wins and the others get `changed` or `already`.
- **The switch keys.** Written only by the owner's press on this Mac. The last press wins.

## Inventory guards this touches (grep done)

- **APPROVAL-01** (`docs/inventory/inbox-folders.md`): **intact.**
  - Needs approval still draws every open approval.
  - Home's Older shows them too, and nothing hides one.
  - Dismiss closes them by an owner decision, the same transition a manual Reject makes.
  - The Inbox's Older fold is never drawn under Needs approval (C17, `InboxListModelTests.testNeedsApprovalNeverFolds`).
  - `TestApproval01_*` pass unchanged.
- **STRIP-03** (`docs/inventory/reaction-commands.md`): **intact.** Reject goes through `inbox.act approval reject` → `Registry.Reject`, the path the Inbox's own Reject takes since the tower (`AgentActionFeed.towerDecide`). Home adds no new write path for agent-action rows.
- **STRIP-01 / STRIP-02:** **intact.** The feed read stays one pure read, and the new fields are computed in it.
- **AGENT-05 / AGENT-07** (`docs/inventory/agent-actions.md`): **intact.** Nothing is applied. Reject is not one of AGENT-07's gestures, and the Desktop carries no agent marker.
- **PROJ-01** (`docs/inventory/workbench.md`): **intact.**
  - Day's due lines keep `project_id IS NULL`, and Tomorrow's widened read keeps the `// BEHAVIOR PROJ-01` marker.
  - The Workbench block reads asks and sessions as today.
  - Numbers' targets new/done is the same count as today.
- **LEARN-01** (`docs/inventory/learn.md`): **intact.** The new card follows the card contract (`TestGuideCardsValid`). Show me records `action` only from the owner's press.
- **The badge.** Counting only what waits is not an inventory guard (it is a changelog line of 2026-11-30 under `reaction-commands.md`). Counting only New gets its own changelog line there with ask #1073. Expectation changes, none of them a guard:
  - `SidebarCountsViewModelTests` (badge values in feeds with older rows);
  - `ActionStripFeedTests.testBadgeIsTheRootModelBadge` (now `newBadge`);
  - the phone's badge tests (`InboxCenterTests`, now `newBadge`). The Inbox list's group counts do not change.

## Owner approval needed

None of the guards above has to change. The phone badge and the Inbox list's fold change phone and Inbox behaviour, approved in ask #1079 (D12, D13); no guard is touched by them.

## Tests to write

- **Go**
  - `internal/inboxfeed`:
    - `TestFeed_WaitingOlderSplitsAtSevenDays` (rows at 7 d − 1 s and 7 d + 1 s);
    - `TestFeed_FolderWaitingOlderSumsCards` (Σ `Card.WaitingOlder` = `Folder.WaitingOlder` ≤ `Folder.Waiting` on every feed case);
    - `TestFeed_RefFactsStampIsTheRecordsTime`;
    - `TestLimit_MoreCarriesWaitingOlder`;
    - `TestApprovalText_SlackRecipient`;
    - `TestAct_RejectNeverRunsTheTool`;
    - `TestAct_RejectAfterApproveIsChanged`;
    - new feed cases `waiting-older-*` in `testdata/inbox_feed_cases.json`.
  - `internal/hub/slices/sources`: `TestInboxSource_RecordsMatchTheGoGolden` regenerated; `TestInboxSource_FolderRecordCarriesMoreWaitingOlder`.
  - `internal/tower/api`: golden regenerated.
  - `cmd`: `TestUsageLLM_SinceWeekStartsMonday`.
- **WatchtowerInterface**:
  - `InboxRootModelTests.testNewBadgeLeavesOutOlder`;
  - `InboxRootModelTests.newBadgeWithoutWaitingOlder`;
  - `InboxRootModelTests.testPhoneBadgeCountsNew`;
  - `InboxListModelTests.testEntriesCarryOlderAndStamp`;
  - the §8 fold tests.
- **iPhone (`make mobile-test`)**: `HubTransportTests.testFolderRecordMoreWaitingOlder`, `InboxCenterTests.testBadgeCountsNew`, `InboxListScreenTests.testOlderFoldOpensInPlace`, `InboxListScreenTests.testAllRowNumberIsNew`.
- **Core (`Tests/Core`)**:
  - `HomeSwitchStoreTests` (defaults, remembered, unknown value);
  - `HomeDayBuilderTests` (range, overlaps in columns, now line only on Today, no events, all-day only, past midnight, DST, next meeting within 14 days, `anyWeekdayTimeline` (a timeline for any day of the week, the now line only when it is today), `overdueLineWhenTargetsAreOverdue`: the Overdue line is there when targets are overdue and absent otherwise);
  - `HomeWeekSummaryTests` (Mon–Sun, counts, overlaps, today flagged);
  - `HomeWorkbenchSummaryTests` (ready ≤ 3, per-workbench order and cap 5, ask kinds, amber after 7 d, zero parts left out);
  - `HomeDismissPlanTests` (pending approvals > 30 d only, recipe-drawn rows included, reminders, thread rows and failed rows excluded, fixed at the press, planned from the fresh feed it is given);
  - `HomeNumbersQueriesTests.testWeekRange`.
- **Desktop tests**:
  - `HomeViewTests`, rewritten: the grid order; narrow order; the switch views; All clear; Older empty; the older hint; Dismiss confirmation text with K; partial-failure line; Day failure; Day with no meetings; a Week day row expands its timeline in place and collapses on a second click, the switch staying on Week (`weekDayExpandsInline`); one day expanded at a time (`weekOneDayExpandedAtATime`); the expanded day not remembered (`weekExpandedDayNotRemembered`); expanding scrolls the row into view without changing Day's or Workbench's height (`weekExpandScrollsRowIntoView`); a Day content taller than the left column scrolls inside Day and never stretches Workbench (`dayScrollsInsteadOfStretchingLeftColumn`); the week rollover collapses it (`weekRolloverCollapsesExpandedDay`); Workbench failure; Learn hidden → link and row 3 Numbers left, Watchman right (`learnHiddenRowThreeNumbersLeftWatchmanRight`); Workbench hidden → Waiting fills Day's floor (`waitingFillsDayFloorWhenWorkbenchHidden`); Watchman off; Numbers zero shows 0; the header has no greeting; no help line (`noHelpLine`); no `.kitPrimary` on rows, Turn On the only prominent button.
  - `HomeWaitingInboxTests`: New count = badge; counts ignore the Inbox's folder; newest first; Slack addressee; the row moves to Older.
  - `HomeInboxCenterTests` (dismiss cases above, `dismissIgnoresTheInboxFolder` and `dismissReadFailedSendsNothing` included).
  - `HomeCenterSurvivesNavigationTests.dismissSurvivesNavigation`.
  - `SidebarCountsViewModelTests` (`testBadgeFallsBackToLocalCountBeforeTower`, `testBadgeFallsBackToLocalCountWhenTowerFails`, `testBadgeShowsNewCountAfterTowerAnswers`, 5-minute tick).
  - `LearnZoneViewTests` rewritten for the block.
  - `InboxListPanelTests` (`olderFoldOpensInPlace`, `homeMoreOpensOlder`, `reviewFromHomeOpensFoldOnTheRow`, `selectedRowAgingIntoOlderOpensFold`); `InboxListKeysTests.arrowsSkipClosedOlderFold`.
  - DesignShots `home-*` re-shot from these mockups, with `DesignShotFixtures+Home` gaining the states.

## Docs to update

- **`docs/guide/features/home.md`.** Rewrite "How it works" for the grid. Add a switches paragraph, a section for each block (Day replaces Daily brief; Numbers replaces Today in numbers) and Dismiss. Add the new learn card. Drop any mention of the help line under Home (help is in the Help menu).
  - The `home-daily-brief` card is replaced by `home-day` (`replaces: [home-daily-brief]`, with `changed`).
  - `home-waiting` gets `changed` for New / Older.
- **`docs/guide/features/inbox.md`.** The sidebar badge (and the iPhone's tab badge) counts what waited less than 7 days; under All, older items fold under "Older than 7 days ▸" at the end of Waiting for you, and Home's Older lists them too.
- **`docs/features/mobile-companion.md`** and the phone's guide page (`docs/guide/`, the iPhone Inbox page): the badge counts New; the Older fold.
- **`docs/features/inbox-core.md`.** `newBadge`, the Older flags and the fold in `InboxListModel`.
- **`docs/features/first-run.md`.** A "Home with switches" section after "Home H2", which amends H2's layout (ask #1073) and points here.
- **`docs/features/README.md`.** Update the first-run and learn summaries (Learn is a Home block again).
- **`docs/features/learn.md`.** The Summary and Desktop bullets: the block, and the link only while it is hidden.
- **`docs/design/desktop-style-guide.md`.** The Home exception becomes: two aligned columns at 3 : 2, Day spanning rows 1–2, row 3 Learn and Watchman/Numbers, no stretched tiles, one column below 900 pt (asks #1073, #1074).
- **`docs/inventory/reaction-commands.md`.** A changelog line: the Mac and phone badges count New only (asks #1073, #1079), no guard relaxed.
- **`docs/inventory/inbox-folders.md`.** A changelog line: the Older fold is under All only, never Needs approval (APPROVAL-01 intact, ask #1079).

## Open questions

None. Q1, Q2, Q4 and Q9 were answered in ask #1079 (D12–D15).
