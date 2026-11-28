# Inbox redesign — one action feed on the Mac and the iPhone, Tune, Home's new top row (design)

**Target:** #2427. **Mockups:** the chosen design is [`final.html`](../../design/mockups/inbox-redesign/final.html) (feed, Earlier, opened card, Tune, iPhone, Home H2); the compared variants A/B/C and H1/H2 are in [`index.html`](../../design/mockups/inbox-redesign/index.html). Sample data only.

Builds on: [inbox-folders.md](../../features/inbox-folders.md) (sub-project B), [inbox-card-blocks.md](../../features/inbox-card-blocks.md) (sub-project A), the phone Inbox spec [2026-11-15-mobile-inbox-design.md](2026-11-15-mobile-inbox-design.md) (one Go feed, `inbox.act`), [tuning-chat.md](../../features/tuning-chat.md), and Home zones ([first-run.md](../../features/first-run.md), [2026-10-19-home-zones-design.md](2026-10-19-home-zones-design.md)).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Inbox moves to the sidebar root, right under Home. Targets stays at the root. Catch Up stays in FOCUS. | ask #1882 |
| D2 | The list gets a real design. Several designs are drawn and compared before one is chosen. | ask #1882 |
| D3 | A **Tune** button opens a chat panel on the right, as on a workbench's Analytics pane. | ask #1882 |
| D4 | Home's Inbox block shows what waits for action (3–5 rows), the brief of the day, and a link into the Inbox. History and read items never reach Home. | ask #1882 |
| D5 | Home's current two columns are lopsided (a short left column and a long right one). This is fixed in the same work. | ask #1882 (note) |
| D6 | Variant **B**: a single column on the Mac. Entries that wait carry their own buttons. The past folds under "Earlier". Folders become filter chips. Four columns are rejected. | conversation |
| D11 | Every entry is **one line**, not a card ("Б, только с синглой"), on the Mac, the iPhone (one line plus one context line, the platform norm) and Home. | ask #1892 |
| D7 | The iPhone uses the same single-column feed. | conversation |
| D8 | An opened card fills the Inbox area, and **‹ Inbox** goes back to the feed. There is no reading pane and no detail side panel. | ask #1890 |
| D9 | Home **H2**: a full-width top row with "Waiting for you" (about 60%) and "Brief of the day" (about 40%), then three tiles of one height: Workbench, Watchman, Numbers. This keeps ask #432's "fills the whole width" and replaces its 60/40 columns. | ask #1890 |
| D10 | Colour is muted but not grey. Each automation has a tinted glyph on a soft tile of the same hue. People get soft tinted avatars. Blue is used only for the unread dot and one prominent button per card. Red is used only for `high`. | conversation ("слишком пестро", then "сильно серо") |

## Intent

Today the Inbox is unusable, for four reasons:

1. **Unread past briefs pile up.** `rootDays` (`internal/inboxfeed/legacy.go:476`) keeps every unread day at the root, so one built-in floods the list. One install showed 18 "Morning brief" rows.
2. **Every row looks the same.** Every row is a blue dot, a bold title and a grey line, with no source glyph, no time on the right and no groups.
3. **The badge means nothing.** The Mac badge sums `count`, which includes unread plain cards, so it read 213.
4. **The Inbox is buried.** It sits in the FOCUS group, even though it is the place most automations write to.

The owner sees the Inbox as the main surface of the app and the home of automation output. The redesign makes it a place where you **act**: whatever waits on you sits on top with its buttons, today's reports sit below as summaries, and the past stays out of the way. Tuning stays one sentence away, in the Tune panel.

## Goals

1. **G1 — Feed truth in Go.** Each card says whether it waits on the owner, and how many of its rows wait. The brief card carries its history. Root grouping is one rule shared by the Mac and the phone. The badge counts only what waits, on both clients.
2. **G2 — Mac single-column feed** (D6, D8). It has a chips bar, groups (Waiting for you / Today / Earlier), one-line entries with buttons on waiting ones (D11), a folded Earlier, a full-screen card with ‹ Inbox, and keyboard navigation.
3. **G3 — iPhone feed** (D7). It has the same groups and inline buttons, chips in place of folder rows, and the existing push detail.
4. **G4 — Sidebar** (D1). Inbox sits at the root under Home, and its badge counts only what waits.
5. **G5 — Tune panel** (D3). A chat proposes Inbox changes: an automation's schedule, filter or Look, a folder move, or hiding a kind of card. Each change is applied only by the owner's Accept.
6. **G6 — Home H2** (D4, D5, D9).

## Non-goals

- A new triage AI that ranks or filters cards. What waits is decided by the data the feed already holds.
- Changing what any automation writes, other than through Tune on the owner's Accept.
- Folder CRUD UI beyond chips. Create, rename and delete stay in the root ⋯ menu as sub-project B built them.
- Catch Up. It stays as it is.

## Anti-goals (a failure even if it works)

- A waiting item hidden or delayed by the redesign: approvals, Waiting-for-me rows, due reminders.
- A badge that grows with things that do not need the owner.
- A Home that still has an empty corner, or an Inbox that needs a second screen to approve something.
- A Tune edit that changes anything without Accept (COACH-01 spirit).

## Approaches considered

| | A · Mail (three panes) | **B · Action feed (picked)** | C · By automation (channels) |
|---|---|---|---|
| Act on a waiting item | open the row, then press | **press in the feed** | open the channel, then the row, then press |
| Rows on screen | ~14 | ~16 (one-line entries, D11) | ~12 channels |
| Brief history | paging inside the card | "History ›" plus the folded Earlier | the channel's timeline |
| iPhone | list → card | **the same feed** | channels → timeline → card |
| Cost | lowest | medium | highest (a new folder model) |

The owner rejected A because four columns are too many (D6). C has no "what's new" feed, and Waiting for me and approvals are not automations. B lets you act without opening anything, and the phone draws the same thing.

## Design

### 1. Feed (Go, `internal/inboxfeed`, `internal/tower/api`) — G1

All changes are **additive** to `api.Card`. `FeedVersion` does not bump (`api/inbox.go:6`).

- **`Card.Waiting int`**: the card's share of **today's** `waitingCounts()` (`counts.go`), per card instead of per folder. The set of things that wait does **not** change, so the Waiting-for-you group and the badge show exactly what the phone's badge counts today.
  - An approval (native or recipe card): 1 while it is open.
  - A reminder: 1 when due.
  - An artifact with `ref` rows: the count of rows whose record waits. `artifactCard` already computes this as `waitingRows(refs, s.refState.waits)`.
  - Waiting for me: its waiting rows.
  - Everything else: **0**. That covers the Messages stand-in, Idea finder's ideas to judge, failed-built-in notices, plain artifacts, briefs, tracks, Watchman and thread briefs. `counts.go` deliberately keeps these out of `waiting` ("count but do not wait"), and this spec keeps that rule. Each still shows in Today or Earlier with its unread dot, and still counts in `Folder.Count`.

  This replaces the phone's client heuristic `waitsOnTheOwner`, which misses unpinned artifacts with waiting rows. Test `TestFeed_CardWaitingSumsToFolderWaiting` pins `Σ Card.Waiting == Folder.Waiting == waitingCounts()` on every feed case, so the badge cannot grow by the redesign.
- **`Card.Group string`**: `waiting` | `today` | `earlier`, set in Go.
  - `waiting` when `Waiting > 0`.
  - Otherwise `today` when the card's `Stamp` falls on the client's today, using `FeedRequest.TZ` (new, an IANA name; it defaults to the tower's zone).
  - Otherwise `earlier`.

  Grouping moves from the phone's screen model into Go, so the Mac and the phone cannot drift. The screen models read `Group` and keep their order.
- **Root order:**
  1. `waiting`, ordered by approvals, then due reminders, then the others by Stamp descending.
  2. `today`, by Stamp descending.
  3. `earlier`, by Stamp descending.

  `Stamp` becomes the sort key for every card. Root sorting today uses `ChangedAt` for artifacts. A living artifact's Stamp is already its last write, so the only change is that a sort and its group can no longer disagree.
- **Brief history.** `rootDays` keeps **only today's** day card, or the newest day when today has none yet. Past days are never root cards again. The brief card gains `LegacySection.History []BriefDay{Date, Stamp, Unread, Title}`: the last 30 days from `readDays`, newest first. **Older…** at the end of the list asks for the next 30 with a new `FeedRequest.HistoryBefore` (a date), so no day becomes unreachable. A past day still opens through the existing `FeedRequest.Day`. Unread past days no longer count anywhere (see Counts, and C2).
  - **On the phone**, the hub carries only the root feed, so `Day` and `HistoryBefore` never reach it. The hub projection therefore adds one record `inbox_brief_day-<date>` for each of the **last 7 days** (the full day card, the same shape as today's, about 5–20 KB each). The phone's History lists the 30 days from `History`:
    - the last 7 open from their records;
    - older ones show their one-line title and "Open on the Mac", with no Older… on the phone.

    Test `TestInboxSource_BriefDaysLastSevenOnly` pins the 7 records and their removal when a day ages out.
- **Earlier fold.** `FeedRequest.EarlierLimit int` (new, default 0 = no cap). Cards of group `earlier` beyond the cap go to `Feed.More` with a new `More.Group = "earlier"`. The Mac and the phone ask with `EarlierLimit = 0` and fold on the client (the fold is a view state). The field exists for the hub's 300-card phone limit, see Limit.
- **Limit** (`limit.go`). The tiers become:
  - tier 0: `Waiting > 0` (approvals included);
  - tier 1: `today`;
  - tier 2: `earlier`.

  A waiting card is never cut while a non-waiting one is kept. This replaces "Needs approval, then pinned, then the rest".
- **Counts** (`counts.go`).
  - `Folder.Waiting` is unchanged: it is `waitingCounts()` as today, and it equals the sum of `Card.Waiting` over the folder's cards (the test above). The briefing never was in `waiting`.
  - The one count change: past unread brief days leave `Folder.Count`. Only today's brief adds 1 while unread (C2 under "Calls I made").
  - `Folder.Count` is kept for the folder chips' secondary number. It is unread cards that do not wait, and it no longer includes past brief days.
- **Hub projection** (`internal/hub/slices/sources/inbox*`). `Waiting`, `Group` and `History` are carried into the `inbox_card-<id>` records. History adds at most 30 × ~80 B per brief card, far under the 900 KB record cap.

### 2. Mac Inbox — G2, G4

- **Layout.** `ActionStripView` drops its `HSplitView`, the folder column and the reading-pane `PanelSplit`. The Inbox area is a navigation of two states:
  - **Feed** (the default) and **Card** (an opened card), held in `InboxCenter` as `openCardID` and restored on return (D8).
  - Tune is a `PanelSplit` on the right of either state (`inbox.tunePanelWidth`, 360–720, ideal 460, the Analytics values).
- **Header** in the feed state: the title "Inbox", the date, **Tune** (the toggle, with the selected look while open), and the root ⋯ (Learned Rules, Assistant Profile, Show Hidden Folders, New Folder, kept under INBOX-05 as amended by ask #451).
- **Chips bar**: All · Needs approval · Waiting for me · each shown owner folder (icon and title) · ＋ New Folder.
  - A chip's number is the folder's `Waiting`, or its `Count` in the secondary style when nothing waits.
  - Choosing a chip filters the feed to that folder's cards. It is the same `folder` request as today.
  - Drag a card onto a chip to move it, which keeps sub-project B's drop through `InboxFoldersCLI` and its revision conflict copy.
  - Hidden folders show only with Show Hidden Folders.
- **Feed column**: the style guide's readable width (760 pt, the Chat column), centred. No new token. The three groups have section headers, and the header of the waiting group carries the count.
- **Every entry is one line (D11)**: its height comes from `.callout` text plus `Spacing.regular` above and below, with no new token, in every group. There are no multi-line cards in the feed. Left to right:
  - the unread dot;
  - a tinted glyph tile or person avatar (D10);
  - the title, semibold while unread, at most ~44% of the width;
  - the context in tertiary colour, truncated. For an approval it is its source and reason, for a message its quote, for a report its summary (a brief: meetings, what burns, conflicts; an artifact: the first `text`/`list` block flattened, or else `Preview`);
  - the time, right-aligned in a fixed column;
  - for a waiting entry only, its buttons: the primary, plus Reject for an approval. Further actions are in the opened card and on hover ⋯. Only the **first** waiting entry's primary button is prominent (`.kitPrimary`). Every other inline button is `.kitQuiet`, so the screen keeps one prominent action (style guide).

  A click anywhere else on the line opens the card.
  - **Earlier** folds to its section header with "Show ›". Show expands it into the same one-line entries, and Hide folds it again.
  - **Read state**: a read entry's title is regular weight and secondary colour. The unread dot is the only blue mark in the line.
- **Inline buttons** by kind, all through the existing `inbox.act` verbs and the existing view-only `InboxCardButtons` / `InboxCommonRow` / approval card. No new verbs.

  | Card | Primary | Others |
  |---|---|---|
  | Approval whose content the line can show (a target, a save, a reminder) | Approve | Reject, More |
  | Approval whose content the line cannot show (a Confluence page edit, a claude.ai connector call, anything `edit_on_mac`) | **Review** (opens the card; Approve is only in the opened card, where the content is drawn) | — |
  | Waiting-for-me row | Reply | Snooze ▾, Open in Slack/Mail, Done |
  | Reminder (due) | Done | Snooze ▾ |
  | Idea to judge | Approve | Not now, Reject |
  | Notice (built-in can't run) | Turn On | Open automation |
  | Artifact with own actions | its first action | its other actions (max 3 inline, rest under ⋯) |
- **Card state (full screen)**: a bar with ‹ Inbox, the glyph, the title, the stamp, the kind's trailing buttons (Done, ⋯), and Tune. Under the bar is today's per-kind content view (`InboxReadingPane`'s switch, hosted at full width in `InboxCardColumn`).
  - The brief card adds ‹ previous day and History. History is a popover list of `History` that opens a past day.
  - The keys:
    - ↑/↓ open the neighbouring card in the current filter;
    - Esc or ⌘[ goes back;
    - ⌘↩ presses the primary button;
    - Space marks a card read in the feed.
- **Sidebar** (`SidebarDestination.rootItems`): `[.home, .inbox, .targets, .workbench, .automations, .calendar]`. FOCUS becomes `[.catchUp]`. A stale `inbox` id in `sidebar.hiddenItems` is ignored, the same way Calendar's is. The badge reads `InboxRootModel.badge` (waiting) instead of `countBadge`.
- **Removed**: `InboxFolderMenu`/`InboxFolderMenuColumn` as a column, the `inbox.readingPaneWidth` pane, and the "Select a card" empty state. The empty feed uses `ContentAwareEmptyState` with the existing copy keys.

### 3. iPhone Inbox — G3

- `InboxRootScreen` becomes the same feed: a horizontal chips row under the large title, the three groups and a folded Earlier. Each entry is a list row: the glyph, the title with the time on the right, one context line under it, and for a waiting entry its primary button on the right (D11).
- The owner folder rows (`InboxFolderLink`) are replaced by chips. `InboxRoute.folder` stays for a deep link and opens the feed with that chip chosen.
- `InboxRoute.card` and `InboxCardDetailView` stay as the push detail; this is D8 on the phone. A brief detail gets a History section from `History`.
- Inline buttons use `InboxCenter.press` and the existing outbox, with the same buttons table, except that mac-only actions show disabled with their existing note. Swipe actions on compact rows stay.
- **Tune on the phone** (phase 6): a **Tune** button in the navigation bar opens a sheet with the same `inbox_tuning` conversation through the unified chat engine (`chat.sock`, [unified-chat.md](../../features/unified-chat.md)). Proposals show as the phone's existing approval cards. The phone already approves `save_automation` only on the Mac (#2288), so that card shows "Approve on the Mac". `inbox_route` approves on the phone.
- The tab badge already counts `waiting` and keeps doing so.

### 4. Tune panel — G5

- **Surface** `inbox_tuning`. It is declared in the same six places as `tuning`: `internal/tools/surfaces.go` and its pinned `chat_surfaces.txt`, `cmd/mcp.go`, `cmd/ai.go`, the actions contract and its fixture, `AgentToolsContract.swift`, `AssistantToolSurface.swift`. Its context type is `inbox_tuning` and its context id is the folder id open when the conversation started.
- **What the chat reads**: the current feed (titles, kinds, groups, the automations behind them), the automations' recipes (`automations list/show`), the folder tree and routes, and the last 14 days of read/done/dismiss presses per automation (from the existing outputs' read and close times).
- **What the chat proposes** uses **existing approval paths only**:
  - An automation change (schedule, filter, the Look, turn off) is `save_automation`. It is AlwaysAsk already, so it lands as the existing *Save automation* approval card (`SaveAutomationCardModel`), drawn inline in the Tune panel with **Accept** (= Approve) and **Edit…** (opens the automation editor on that draft).
  - A folder move or route is a new tool `propose_inbox_route {automation_id, folder_id | new_folder_title}`. It creates an `agent_actions` proposal with a new action kind `inbox_route`. Approving it runs the existing `watchtower inbox folders route` with the current `--expect-revision`. A stale revision fails the action with sub-project B's conflict copy, and Retry re-reads. A route moves the automation's past cards too, unless a recipe set an explicit `folder` on them: the folder of an output is explicit ?? route ?? root (`inbox_artifact_folders`). The proposal card says how many past cards move.
  - **Hide this kind of card** is an automation change (turn off, or the recipe's `folder` set to a hidden folder), so it is `save_automation`.

  Nothing is applied by the chat. Every proposal also appears in Needs approval, so Tune adds no new place a proposal can hide.
- **Panel UI** is the Analytics panel: the title row (conversation picker, New, close), an empty state with figures ("Last 7 days: N cards, M opened, K never opened; noisiest: X") and up to four starters built from those figures, quiet tool lines, and proposal cards inline.
- **New contract FOLDER-02** (`docs/inventory/inbox-folders.md`). `inbox_route` **is a new write path**: an agent-proposed folder route. Rules:
  - it runs only from an owner Approve of its `agent_actions` row; the tool itself writes nothing;
  - the CLI `inbox folders route` stays refused under every agent marker (`refuseUnderAgent`); the approved action runs it as the owner's process, as other approved actions do;
  - it carries the revision it was proposed against.

  Guards:
  - `TestFolder02_RouteToolWritesNothing`: the tool call leaves `inbox_folder_routes` and the revision unchanged;
  - `TestFolder02_RouteRunsOnlyOnApprove`: a pending, rejected or expired action never routes;
  - `TestFolder02_RouteRefusedUnderAgent`: the CLI under an agent marker is refused.

  COACH-01 gets an amendment line pointing at FOLDER-02 for the Inbox Tune panel.

### 5. Home H2 — G6

- `HomeColumnsLayout` is replaced on Home (not in `ProjectDetailView`, which keeps it) by **rows**:
  - Row 1: **Waiting for you** (3 fr) + **Brief of the day** (2 fr). The row's height is the taller of the two, and the shorter one fills its height.
  - Row 2: three equal tiles — Workbench, Watchman, Numbers — each `minHeight` 150 pt and of one row height.
  - Links and Learn move under row 2 as one full-width quiet line of links (C4). Getting ready and banners stay above row 1.
  - Below `twoColumnWidth` (900 pt) everything stacks in one column, in the same order.
- **Waiting for you** reads the **Inbox feed's `waiting` group**, the same data as the badge, not `HomeFeedQueries.inboxRows`. It shows up to 5 rows with their primary button, then "N more ›", which opens the Inbox. With nothing waiting it shows one line, "All clear", and row 1 shrinks to that line's height plus Brief of the day.
  - The NOW/later lines of today's feed zone (calendar NOW, targets due) leave Home's waiting block (C3). The next meeting and targets due today appear in Brief of the day, which reads them from the brief and, before the brief exists, from the calendar and targets directly (see Brief of the day below).
- **Brief of the day**: today's brief card's summary (meetings with their times, the conflicts, what burns), plus "Whole brief ›", which opens the Inbox with that card open.
  - **Before today's brief exists**, it shows one line from `FeatureReadiness` ("Brief at 08:00", or the Getting ready / turned-off copy), and under it today's meetings and the targets due today. These are read directly with the queries Home already uses (`HomeFeedQueries` events and targets).
  - **A failed read** of the brief, the calendar or the targets shows "Couldn't read today's plan" with Retry for that part. It never shows an empty day (failed ≠ all-clear, PROJ-01). Test `HomeViewTests.briefOfTheDayBeforeBriefAndOnReadFailure`.
- **Watchman tile**: the current `WatchmanHomeRow` content. It still opens the journal in the Inbox. With Watchman off, the tile is the Connections-style "Turn on" empty state.
- The Home feed's Done/Hide hover actions on `inbox_items` rows go away with the old feed zone, because the Waiting-for-you rows press `inbox.act` instead.

## Calls I made (the owner can overturn any)

- **C1. Tune on the phone is phase 6, after the Mac Tune.** It is not cut: the owner wants the phone equal to the Mac. It comes last because it needs the unified chat engine wiring on the phone.
- **C2. A missed brief goes quietly into History.** Past unread brief days leave the root and every count. The only signal is the History list's unread dots. A brief older than a day is stale, and it was the source of the flood.
- **C3. Home's waiting block shows only what waits in the Inbox.** Calendar NOW and targets due move into Brief of the day. The old hover Done/Hide on `inbox_items` rows goes, because those rows are not in the Inbox feed any more (attention detection feeds Catch Up only since the demolition).
- **C4. Links and Learn become one quiet line under the tiles,** instead of their own zones.
- **C5. Brief History lists 30 days, with Older… for more.**

## Failure modes and races

Each failure mode below has its test in the plan.

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| `Card.Waiting`/`Group` computed in Go | the client's zone is unknown (old phone, no `TZ`) | the tower's zone; a card near midnight may group as today instead of earlier, nothing is hidden | feed case `group-no-tz` |
| Brief history | a briefing row has no parseable time | the day is listed with `Stamp` = its date at 00:00 local, never epoch 0 | `TestLegacy_HistoryUnparseableTime` |
| Brief history | the owner opens a past day that was deleted meanwhile | the existing "nothing for this day" state; back returns to the feed | Swift `InboxCardStateTests` |
| Limit tiers | more than 300 waiting cards on the phone | the newest 300 waiting cards are kept, `More` says how many waiting were cut, and the phone shows "N more waiting — open on the Mac" | `TestLimit_WaitingNeverCutBeforeOthers` |
| Inline press | the press is sent, then the tower restarts mid-act | existing `inbox.act` idempotency: the client retries the same idempotency key; the card shows its pressed state until the feed says otherwise | existing `TestInboxActIdempotencyMatchesTheContract` + Swift `InboxFeedInlinePressTests` |
| Inline press while the card changed | `ContentHash` mismatch | the existing changed-card refusal; the card redraws with "This card changed — check it again" | existing STRIP-02 set |
| Full-screen card | the opened card leaves the feed (done on the phone) | the card state shows "This card is gone" with ‹ Inbox; no automatic jump | `InboxCardStateTests.cardGone` |
| Chip drag-move | stale folder revision | sub-project B's conflict copy; no retry by itself | existing `InboxFolderDropTests` |
| Tune `inbox_route` | the revision moved between propose and approve | the action fails with the conflict copy; Retry re-reads the revision and re-runs | `TestInboxRouteAction_StaleRevision` |
| Tune `inbox_route` | the tool is called, nobody approves | nothing changes; the proposal expires like other agent actions | `TestFolder02_RouteRunsOnlyOnApprove` |
| Tune `save_automation` | the automation was edited since the draft | the existing save compare-and-set refuses; the card says so | existing automations save tests |
| Home waiting row | the feed read fails | the zone shows "Couldn't read the Inbox" with Retry, never "All clear" (failed ≠ all-clear, PROJ-01) | `HomeViewTests.waitingReadFailed` |
| Sidebar move | a stale hidden `inbox` id | ignored; the Inbox shows | `SidebarSectionTests.staleHiddenInboxIgnored` |

**Writers of the same data and who wins:**

- `inbox.act` from the Mac and from the phone (through the hub) both write output/approval/reminder state. Today's rule holds: the first act wins, and the second gets the changed or closed result.
- Folder routes are written by the Desktop drag (CLI), Tune's `inbox_route` (CLI) and the phone (no folder writes). The compare-and-set on `inbox_folder_state.revision` decides, and the loser gets the conflict copy.
- Automation recipes are written by the automation editor's Save and Tune's `save_automation`. The save's compare-and-set decides.
- Brief read state is written by the Mac card state, the phone detail, Home's "Whole brief ›" (opening marks it read) and `act read`. The read state is idempotent, so the last read wins with the same value.

## Guard tests touched (grep done; fix named)

- **Go**
  - `internal/inboxfeed/legacy_test.go` `TestLegacy_MorningBriefPerDateUnderTheUnreadRule` **fails by design**: past unread days are no longer root cards. It is rewritten as `TestLegacy_MorningBriefTodayOnlyWithHistory`. The rule changes on the owner's decision D6/G1; this spec is the record.
  - `TestLegacy_OpenDayListedOnlyWithARecord` keeps passing, because `Day` opens a past day.
  - `strip_test.go` `TestStrip01_SectionsAreProposalsTodayEarlier` **changes**: sections come from `Card.Group`. Its assertions are kept, now read from Go. STRIP-01/02/03 are otherwise unchanged: no verb changes.
  - `limit_test.go` (tier tests) **fails**: the tiers are rewritten (waiting / today / earlier). This is a behaviour change, and the new tests pin it.
  - `counts_test.go` **changes**: the briefing no longer counts.
  - `TestApproval01_*` pass unchanged.
  - `TestInboxFeedCases`, hub `TestInboxSource_RecordsMatchTheGoGolden`, `api/testdata/Feed.json` regenerate with the additive fields (`-update`), and `make gen-interface` regenerates the Swift types.
- **Swift**
  - `SidebarSectionTests` (`today.items`, `rootItems`) **fails by design**. It is updated to the D1 order.
  - `InboxRouteTests` keeps "never gated".
  - `HomeViewTests` (the 60/40 columns, the feed waiting/NOW/later order, the "N more" paging) **fails by design**. It is rewritten for H2 (D9).
  - `ActionStripFolderPaneTests`, `InboxFolderViewsTests`, `InboxReadingPaneTests` are rewritten for the feed and card states. Per-kind pane tests (`InboxMessagePaneTests`, `InboxDayPaneTests`, …) keep passing, because the content views are reused.
  - `TuningPanelViewTests` is untouched, and the new `InboxTuningPanelTests` mirror it.
  - The DesignShots `inbox-*` and `home-*` shots are re-shot and compared with the mockup.
  - Phone `ScreenshotTourTests+Inbox` slugs `inbox-root` and `inbox-owner-folder` change (chips). The others keep passing.
  - The WatchtowerInterface `InboxFolderModelTests` move from `waitsOnTheOwner` to `Card.Waiting`/`Group`.
- **Inventory**
  - INBOX-05 stays reachable from the root ⋯ (unchanged).
  - COACH-01 gets an amendment line pointing at FOLDER-02.
  - Home zones' ask #432 entry in `first-run.md` gets the D9 amendment.
  - New FOLDER-02 (above).
  - `docs/design/desktop-style-guide.md`: the Home exception (ask #432, two columns 60/40) is replaced by H2's rows (D9), and the Inbox joins Chat as a readable-width feed.
  - The owner's approval of this spec is the explicit approval these changes need.

## User guide

Pages updated in the same work:

- `docs/guide/features/inbox.md`: the feed, chips, opened card, Tune; the card blocks `nav:inbox`/`replaces` are kept valid for `cards_test.go`.
- `docs/guide/features/home.md`: H2, and the sidebar order.
- `docs/guide/features/iphone.md` (the Inbox section).
- `docs/guide/features/tuning-chat.md` (Tune in the Inbox).
- `docs/guide/reference/keyboard-shortcuts.md` (the Inbox keys).
- Any page naming "FOCUS (Catch Up, Inbox)".

Feature notes: `inbox-core.md`, `inbox-folders.md`, `tuning-chat.md`, `first-run.md`, `mobile-companion.md`, plus their summaries in `docs/features/README.md`.

## Phases (the plan will break these into tasks)

1. **Feed truth (Go)**: `Waiting`, `Group`, `TZ`, brief `History`, Limit tiers, counts, hub projection, gen-interface, goldens.
2. **Mac feed and card state**, with the sidebar move and the badge.
3. **iPhone feed.**
4. **Home H2.**
5. **Tune panel (Mac)**: the surface, `propose_inbox_route`, the `inbox_route` action kind with FOLDER-02, the panel.
6. **Tune on the phone** (C1).

Phase 1 comes first. Phases 2, 3 and 4 depend only on 1 and may run in parallel lanes. Phase 5 depends on 2, and phase 6 depends on 3 and 5.

## Left to the builder

- Exact glyph/tint per built-in and the fallback for owner automations, which get their own icon from the recipe or else `bolt`, with a hue from a stable hash of the automation id over the six tints.
- Copy, in the guide's voice (`docs/guide/WRITING.md`).
