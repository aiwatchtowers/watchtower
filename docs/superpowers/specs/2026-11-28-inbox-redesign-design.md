# Inbox redesign — a Workbench-style list and card on the Mac and the iPhone, Tune, Home's new top row (design)

**Target:** #2427. **Mockups:** the approved design is [`final.html`](../../design/mockups/inbox-redesign/final.html) (list and card, the brief, the All ▾ menu, Tune, iPhone list/card/swipe/brief with History/Tune sheet, Home H2 with its All clear and Couldn't read states; owner approval ask #1898); the compared variants A/B/C and H1/H2 are in [`index.html`](../../design/mockups/inbox-redesign/index.html). Sample data only.

Builds on: [inbox-folders.md](../../features/inbox-folders.md) (sub-project B), [inbox-card-blocks.md](../../features/inbox-card-blocks.md) (sub-project A), the phone Inbox spec [2026-11-15-mobile-inbox-design.md](2026-11-15-mobile-inbox-design.md) (one Go feed, `inbox.act`), [tuning-chat.md](../../features/tuning-chat.md), and Home zones ([first-run.md](../../features/first-run.md), [2026-10-19-home-zones-design.md](2026-10-19-home-zones-design.md)).

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Inbox moves to the sidebar root, right under Home. Targets stays at the root. Catch Up stays in FOCUS. | ask #1882 |
| D2 | The list gets a real design. Several designs are drawn and compared before one is chosen. | ask #1882 |
| D3 | A **Tune** button opens a chat panel on the right, as on a workbench's Analytics pane. | ask #1882 |
| D4 | Home's Inbox block shows what waits for action (3–5 rows), the brief of the day, and a link into the Inbox. History and read items never reach Home. | ask #1882 |
| D5 | Home's current two columns are lopsided (a short left column and a long right one). This is fixed in the same work. | ask #1882 (note) |
| D6 | Four columns are rejected (the app sidebar, folders, list and card). The past folds under "Earlier". | conversation |
| D7 | The iPhone draws the same design as the Mac. | conversation |
| ~~D8~~ | ~~An opened card fills the Inbox area with ‹ Inbox~~ (ask #1890). **Superseded by D12.** | — |
| ~~D11~~ | ~~One-line entries with inline buttons~~ (ask #1892). **Superseded by D12** ("too dense"). | — |
| D12 | **Like the Workbench**, not one column: on the left a list whose entries look like the workbench sessions panel's rows. Each row has a state dot, the title with the time, a coloured status line, and one short description line. On the right is the opened card, with its buttons. Folders and filters go into an **All ▾** menu above the list; there is no folder column. The iPhone looks like the workbench sessions list on the phone. | conversation ("по примеру веркбенчей"), approved in ask #1898 |
| D13 | Every control and every piece of UI copy is in English. | conversation |
| D14 | Panel toggles sit where the Workbench has them: the app sidebar's toggle in its top-left corner, and the list's hide/show toggle at the left of the card's header. | conversation (screenshot), ask #1898 |
| D15 | **Built on the Workbench's own layout and components** (owner's screenshots): the list header is the workbench switcher pattern, the "Waiting for you" rows are the sessions panel's ask rows, the other rows are session rows, and the card pane has the session view's header (segmented control, icon buttons) and status bar (bordered buttons). The working area (the card pane, Tune) is **black** like the session view. Where the mockup's buttons differ from the Workbench's, the Workbench wins. | conversation, ask #1905 |
| D9 | Home **H2**: a full-width top row with "Waiting for you" (about 60%) and "Brief of the day" (about 40%), then three tiles of one height: Workbench, Watchman, Numbers. This keeps ask #432's "fills the whole width" and replaces its 60/40 columns. | ask #1890 |
| D10 | Colour is muted but not grey. Each automation has a tinted glyph on a soft tile of the same hue. People get soft tinted avatars. Blue is used only for the unread dot and one prominent button per card. Red is used only for `high`. | conversation ("слишком пестро", then "сильно серо") |

## Intent

Today the Inbox is unusable, for four reasons:

1. **Unread past briefs pile up.** `rootDays` (`internal/inboxfeed/legacy.go:476`) keeps every unread day at the root, so one built-in floods the list. One install showed 18 "Morning brief" rows.
2. **Every row looks the same.** Every row is a blue dot, a bold title and a grey line, with no source glyph, no time on the right and no groups.
3. **The badge means nothing.** The Mac badge sums `count`, which includes unread plain cards, so it read 213.
4. **The Inbox is buried.** It sits in the FOCUS group, even though it is the place most automations write to.

The owner sees the Inbox as the main surface of the app and the home of automation output. The redesign makes it work like the Workbench, which the owner uses all day. Whatever waits on you sits on top of the list with a coloured status. A click opens it on the right with its buttons. Today's reports sit below, and the past stays folded out of the way. Tuning stays one sentence away, in the Tune panel.

## Goals

1. **G1 — Feed truth in Go.** Each card says whether it waits on the owner, and how many of its rows wait. The brief card carries its history. Root grouping is one rule shared by the Mac and the phone. The badge counts only what waits, on both clients.
2. **G2 — Mac list and card** (D6, D12, D14). The list panel works like the workbench sessions panel and has an All ▾ menu, groups (Waiting for you / Today / Earlier) and a folded Earlier. The card pane carries the buttons. The panel toggles, keyboard navigation and English copy (D13) come with it.
3. **G3 — iPhone list** (D7, D12). It looks like the workbench sessions list on the phone, with the same groups, swipe actions, the All ▾ menu in place of folder rows, and the existing push detail.
4. **G4 — Sidebar** (D1). Inbox sits at the root under Home, and its badge counts only what waits.
5. **G5 — Tune panel** (D3). A chat proposes Inbox changes: an automation's schedule, filter or Look, a folder move, or hiding a kind of card. Each change is applied only by the owner's Accept.
6. **G6 — Home H2** (D4, D5, D9).

## Non-goals

- A new triage AI that ranks or filters cards. What waits is decided by the data the feed already holds.
- Changing what any automation writes, other than through Tune on the owner's Accept.
- Folder CRUD UI beyond the All ▾ menu. Create, rename and delete stay in the root ⋯ menu as sub-project B built them.
- Catch Up. It stays as it is.

## Anti-goals (a failure even if it works)

- A waiting item hidden or delayed by the redesign: approvals, Waiting-for-me rows, due reminders.
- A badge that grows with things that do not need the owner.
- A Home that still has an empty corner, or an Inbox where approving something takes more than selecting it and pressing Approve.
- A Tune edit that changes anything without Accept (COACH-01 spirit).

## Approaches considered

| | A · Mail (three panes) | B · Action feed (one column) | C · By automation (channels) | **W · Workbench-style (picked)** |
|---|---|---|---|---|
| Layout | folders, list, card | one column, cards or lines | channels, timeline, card | **list, card** |
| Act on a waiting item | select, then press | press in the feed | channel, then row, then press | **select, then press** |
| What a row says | title, preview | title, context | the channel's last line | **state dot, title, coloured status, description** |
| iPhone | list → card | the same feed | channels → timeline → card | **sessions-style list → card** |
| Cost | lowest | medium | highest | **low: the list/reading split exists today** |

The owner rejected A because four columns are too many (D6). C has no "what's new" feed, and Waiting for me and approvals are not automations. B was tried in two forms: big cards were too loose, and one-line entries were too dense; a single column felt wrong (D12). W matches the screen the owner already lives in, and it reuses today's list/reading-pane split without the folder column.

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
  - `Folder.Count` is kept for the All ▾ menu's secondary number. It is unread cards that do not wait, and it no longer includes past brief days.
- **Hub projection** (`internal/hub/slices/sources/inbox*`). `Waiting`, `Group` and `History` are carried into the `inbox_card-<id>` records. History adds at most 30 × ~80 B per brief card, far under the 900 KB record cap.

### 2. Mac Inbox — G2, G4

- **Layout** (D6, D12). `ActionStripView` drops the folder column (`InboxFolderMenuColumn`) and keeps one `PanelSplit`: the **list panel** on the left and the **card pane** on the right.
  - The list panel is 340 pt by default (`inbox.listPanelWidth`, 280–480, the same range as the workbench sessions panel).
  - The card pane is today's `InboxReadingPane`.
  - Tune is a second `PanelSplit` that takes the card pane's place while it is open (`inbox.tunePanelWidth` for its width when the window is wide; it uses the Analytics values).
    - *Amended (Task 19, controller ruling):* Tune replaces the card pane outright (mockup §4), so it has no `PanelSplit` and no `inbox.tunePanelWidth` width key; it fills the pane's place, and closing it shows the selected card again.
- **Panel toggles** (D14).
  - The app sidebar's toggle is in the sidebar's top-left corner, as it is today.
  - The list's toggle is at the **left of the card pane's header**, before the card's title, as the Workbench puts its sessions-panel toggle at the left of the session header. It hides or shows the list; the state is remembered (`inbox.listPanelHidden`).
  - The list header has no toggle.
- **List header** (D15): the workbench switcher pattern. **Inbox ⌄** opens the folder menu below, and its current filter name sits next to it. **＋** on the right is New Automation.
- **All ▾ menu**: All, Needs approval, Waiting for me, a divider, the shown owner folders (icon, title, count), a divider, New Folder…, and the root ⋯ items (Learned Rules, Assistant Profile, Show Hidden Folders; INBOX-05 as amended by ask #451).
  - A folder's count is its `Waiting`, or its `Count` in the secondary style when nothing waits.
  - Choosing an item filters the list to that folder. It is the same `folder` request as today, and the header shows the folder's name in place of "All".
  - A card is moved to a folder through its ⋯ (Move to Folder ▸). Drag a list row onto a menu item to move it there; this keeps sub-project B's drop through `InboxFoldersCLI` and its revision conflict copy.
- **Groups**: WAITING FOR YOU, TODAY and EARLIER, each a section header with its count on the right, as the sessions panel's groups have. EARLIER starts folded, like the sessions panel's Finished group, and its fold state is remembered.
- **Waiting for you (N)** rows (D15) are the sessions panel's **ask rows**, reused, not imitated.
  - Each row has a kind icon (amber check for an approval, blue quote for a reply, clock for a reminder), the title, and a grey meta (source · age).
  - The second line is a coloured action link: "Approve or reject", "Reply", "Review the edit" or "Done". The context follows it.
  - The **selected** waiting row shows its buttons inline, as the workbench's selected ask does:
    - Approve / Reject / Discuss… / Dismiss for an approval;
    - Reply… / Snooze / Done for a message;
    - Done / Snooze for a reminder.

    An approval whose content the row cannot show (a Confluence edit, a connector call) has no inline Approve; its link is "Review the edit".
- **Other rows** (TODAY, EARLIER) are built like `TerminalSessionRow`: three lines inside a rounded row with the selected fill.
  1. A **state dot**, then the **title** (semibold; regular and secondary once read), then the **time** on the right.
     - The dot is **amber** when the card waits (`Card.Waiting > 0`).
     - It is the **accent colour** when the card is unread.
     - It is **hollow** when the card is read.
  2. The **status line**: a small SF Symbol and a short status, in the colour of its kind.
     - Waiting kinds are amber: "Needs approval · agent", "Needs approval · from chat", "Needs review · Confluence", "Waiting for your reply", "Reminder · today 4:00 PM".
     - The brief is blue: "Daily brief".
     - Watchman is purple: "Journal · 1 unsure".
     - A read card is tertiary: "Read".

     The colours come from `Tone`, with the same hues as the glyph tints in D10.
  3. The **description**: one tertiary line, truncated. For an approval it is the reason, for a message the quote, for a report its summary (a brief: meetings, what is urgent, conflicts; an artifact: the first `text`/`list` block flattened, or else `Preview`).

  Apart from the selected waiting row's inline buttons, actions live in the card pane and on the row's context menu (the card's primary action, Mark as Read/Unread, Move to Folder ▸, Done). A session-style row may end with a history link ("▸ 30 days" on the brief, "▸ 6 nights" on Watchman), the way a session row ends with "▸ N closed".
- **Card pane** (D15). It reuses the session view's header and status bar, and its background is black.
  - Header: the list toggle, the title, a segmented control, then on the right the icon buttons Tune (⚲), ⋯ and Go to… ⌘K.
    - The segmented control is Card | Automation for most cards, and Today | History | Automation for the brief. Automation shows the automation's own settings, as the automation editor would.
  - Status bar: a state dot and the status breadcrumb, then the bordered buttons on the right with the primary last (for example Discuss in Chat · Reject · Approve).
  - If those views are workbench-only today, a task first extracts their shared parts (header icon buttons, segmented control, status bar buttons) into DesignKit with design shots, and the Workbench switches to them in the same task.
- **Card pane details**:
  - The header has the list toggle, the glyph, the title, the stamp, the kind's trailing buttons (Done, ⋯) and **Tune**.
  - Under it is the status line again, then the per-kind content (`InboxReadingPane`'s switch, in `InboxCardColumn`, filling the pane up to the readable width), and the kind's buttons under the content.
  - The brief adds ‹ previous day and **History ▾** (a menu of `History` that opens a past day).
  - With nothing selected, the pane opens the first waiting card; with nothing at all, it shows the empty state (`ContentAwareEmptyState` with the existing copy keys).
  - **When a card becomes read.** A card is marked read when the owner selects it (a click, or ↑/↓). The automatic selection on entering the Inbox, or after the selected card leaves, **never** marks anything read. Space toggles read. Waiting cards keep their amber dot whatever their read state, because `Waiting` comes from the data, not from reading. Test `InboxCardPaneTests.autoSelectionDoesNotMarkRead`.
- **Buttons** by kind, all through the existing `inbox.act` verbs and today's view-only `InboxCardButtons` / `InboxCommonRow` / approval card. There are no new verbs. The primary button is the pane's one prominent action (`.kitPrimary`).

  | Card | Primary | Others |
  |---|---|---|
  | Approval | Approve | Reject, More. An approval whose content the card cannot draw keeps today's rule and is approved on the Mac with the content shown. |
  | Waiting-for-me row | Reply | Snooze ▾, Open in Slack/Mail, Done |
  | Reminder (due) | Done | Snooze ▾ |
  | Idea to judge | Approve | Not now, Reject |
  | Notice (built-in can't run) | Turn On | Open automation |
  | Artifact with its own actions | its first action | its other actions (max 3, the rest under ⋯) |
- **Keys**:
  - ↑/↓ move the selection in the list and open the card;
  - ⌘↩ presses the primary button;
  - Space toggles read;
  - ⌥⌘S hides or shows the list. It is the **same Workbench-menu item** the Workbench uses today (`CommandMenu("Workbench")`) (`WorkbenchCommands`, "Show/Hide Sessions Panel"). Its title and target follow the page in front: "Show/Hide List Panel" on the Inbox, the sessions panel on a workbench, disabled elsewhere. There is one item and one shortcut, so nothing clashes. Test `WorkbenchCommandsTests.panelToggleFollowsThePage`.
- **Sidebar** (`SidebarDestination.rootItems`): `[.home, .inbox, .targets, .workbench, .automations, .calendar]`. FOCUS becomes `[.catchUp]`. A stale `inbox` id in `sidebar.hiddenItems` is ignored, the same way Calendar's is. The badge reads `InboxRootModel.badge` (waiting) instead of `countBadge`.
- **English copy** (D13): every label, menu item, status and empty state in the mockup is the copy to ship, subject to `docs/guide/WRITING.md`.
- **Removed**: the folder column (`InboxFolderMenu`/`InboxFolderMenuColumn` as a column; its model feeds the All ▾ menu), the full-width Needs approval pane (it becomes a filter of the same list), and the legacy split's separate list (one list for every kind).

### 3. iPhone Inbox — G3

- `InboxRootScreen` becomes the workbench-style list (D7, D12):
  - a large title "Inbox" with **All ▾** on the right;
  - section headers WAITING FOR YOU / TODAY / EARLIER with their counts;
  - rows in inset grouped plates, like the workbench sessions list on the phone. Each row has the state dot, the title with the time on the right, the coloured status line and one description line.
  - EARLIER is folded.
- The owner folder rows (`InboxFolderLink`) go into the All ▾ menu. `InboxRoute.folder` stays for a deep link and opens the list with that filter chosen.
- **Swipe actions** on a row, per kind. An approval is **never** approved or rejected from a swipe, because its content is only seen in the card (anti-goal):

  | Card | Leading swipe | Trailing swipe |
  |---|---|---|
  | Approval | Open (pushes the card) | — |
  | Waiting-for-me row | Reply (opens the reply sheet) | Snooze ▾ |
  | Reminder (due) | Done | Snooze ▾ |
  | Brief, Watchman, artifact, idea | Mark as Read / Unread | Done (only where the card has Done) |

  Mac-only actions are not offered in a swipe, and the card says why (the existing note). Test `InboxSwipeActionsTests.approvalHasNoApproveSwipe` pins the first row.
- A tap pushes `InboxCardDetailView` (`InboxRoute.card`) with the buttons at the bottom. A brief detail has a History section from `History`.
- The tab badge already counts `waiting` and keeps doing so.

### 4. Tune panel — G5

- **Surface** `inbox_tuning`. It is declared in the same six places as `tuning`: `internal/tools/surfaces.go` and its pinned `chat_surfaces.txt`, `cmd/mcp.go`, `cmd/ai.go`, the actions contract and its fixture, `AgentToolsContract.swift`, `AssistantToolSurface.swift`. Its context type is `inbox_tuning` and its context id is the folder id open when the conversation started.
- **What the chat reads**: the current feed (titles, kinds, groups, the automations behind them), the automations' recipes (`automations list/show`), the folder tree and routes, and the last 14 days of read/done/dismiss presses per automation (from the existing outputs' read and close times).
- **What the chat proposes** uses **existing approval paths only**:
  - An automation change (schedule, filter, the Look, turn off) is `save_automation`. It is AlwaysAsk already, so it lands as the existing *Save automation* approval card (`SaveAutomationCardModel`), drawn inline in the Tune panel with **Accept** (= Approve) and **Edit…** (opens the automation editor on that draft).
  - A folder move or route is a new tool `propose_inbox_route {automation_id, folder_id | new_folder_title}`. It creates an `agent_actions` proposal (its `tool` is `propose_inbox_route`; there is no separate kind column) — called the `inbox_route` action below. Approving it calls `inboxfolders.Store.Route` in the owner's process with the revision the proposal carries (the same compare-and-set the `watchtower inbox folders route` CLI uses). A stale revision fails the action with sub-project B's conflict copy, and Retry re-reads. A route moves the automation's past cards too, unless a recipe set an explicit `folder` on them: the folder of an output is explicit ?? route ?? root (`inbox_artifact_folders`). The proposal card says how many past cards move.
  - **Hide this kind of card** is an automation change (turn off, or the recipe's `folder` set to a hidden folder), so it is `save_automation`.

  Nothing is applied by the chat. Every proposal also appears in Needs approval, so Tune adds no new place a proposal can hide.
- **Panel UI** is the Analytics panel: the title row (conversation picker, New, close), an empty state with figures ("Last 7 days: N cards, M opened, K never opened; noisiest: X") and up to four starters built from those figures, quiet tool lines, and proposal cards inline.
- **New contract FOLDER-02** (`docs/inventory/inbox-folders.md`). `inbox_route` **is a new write path**: an agent-proposed folder route. Rules:
  - it runs only from an owner Approve of its `agent_actions` row; the tool itself writes nothing;
  - the approved action calls `inboxfolders.Store.Route` in the owner's process, as other approved actions run their tools; the `inbox folders route` CLI stays refused under every agent marker (`refuseUnderAgent`);
  - it carries the revision it was proposed against.

  Guards:
  - `TestFolder02_RouteToolWritesNothing`: the tool call leaves `inbox_folder_routes` and the revision unchanged;
  - `TestFolder02_RouteRunsOnlyOnApprove`: a pending, rejected or failed action never routes;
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

- **C1. Tune on the phone is phase 6, after the Mac Tune.** It is not cut: the owner wants the phone equal to the Mac. It comes last because the phone needs its own path to the Tune chat: the hub runs the Mac's embedded `ai query --persist` turn, with the prompts in Go (see "Phone Tune over the hub (ask #1997)" below; the main-chat engine is not used).
- **C2. A missed brief goes quietly into History.** Past unread brief days leave the root and every count. The only signal is the History list's unread dots. A brief older than a day is stale, and it was the source of the flood.
- **C3. Home's waiting block shows only what waits in the Inbox.** Calendar NOW and targets due move into Brief of the day. The old hover Done/Hide on `inbox_items` rows goes, because those rows are not in the Inbox feed any more (attention detection feeds Catch Up only since the demolition).
- **C4. Links and Learn become one quiet line under the tiles,** instead of their own zones.
- **C5. Brief History lists 30 days, with Older… for more.**
- **C6. The full-width Needs approval pane goes.** Needs approval becomes a filter in All ▾ of the same list: its approvals are the amber rows, and each one opens in the card pane with today's approval card. Nothing is lost, because the approval card and its buttons are the same view. It is the same filter on the phone.

## Failure modes and races

Each failure mode below has its test in the plan.

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| `Card.Waiting`/`Group` computed in Go | the client's zone is unknown (old phone, no `TZ`) | the tower's zone; a card near midnight may group as today instead of earlier, nothing is hidden | feed case `group-no-tz` |
| Brief history | a briefing row has no parseable time | the day is listed with `Stamp` = its date at 00:00 local, never epoch 0 | `TestLegacy_HistoryUnparseableTime` |
| Brief history | the owner opens a past day that was deleted meanwhile | the existing "nothing for this day" state; back returns to the feed | Swift `InboxCardStateTests` |
| Limit tiers | more than 300 waiting cards on the phone | the newest 300 waiting cards are kept, `More` says how many waiting were cut, and the phone shows "N more waiting — open on the Mac" | `TestLimit_WaitingNeverCutBeforeOthers` |
| Card or swipe press | the press is sent, then the tower restarts mid-act | existing `inbox.act` idempotency: the client retries the same idempotency key; the card shows its pressed state until the feed says otherwise | existing `TestInboxActIdempotencyMatchesTheContract` + Swift `InboxListPressTests` |
| Press while the card changed | `ContentHash` mismatch | the existing changed-card refusal; the card redraws with "This card changed — check it again" | existing STRIP-02 set |
| Card pane | the selected card leaves the list (done on the phone) | the pane shows "This card is gone"; the selection does not jump by itself | `InboxCardPaneTests.cardGone` |
| List toggle | the list is hidden and the shown card leaves | the pane shows "This card is gone" with Show List | `InboxCardPaneTests.cardGoneWithListHidden` |
| Drag-move onto the All ▾ menu | stale folder revision | sub-project B's conflict copy; no retry by itself | existing `InboxFolderDropTests` |
| Tune `inbox_route` | the revision moved between propose and approve | the action fails with the conflict copy; Retry re-reads the revision and re-runs | `TestInboxRouteAction_StaleRevision` |
| Tune `inbox_route` | the tool is called, nobody approves | nothing changes; the proposal stays pending until approved or rejected | `TestFolder02_RouteRunsOnlyOnApprove` |
| Tune `save_automation` | the automation was edited since the draft | the existing save compare-and-set refuses; the card says so | existing automations save tests |
| Home waiting row | the feed read fails | the zone shows "Couldn't read the Inbox" with Retry, never "All clear" (failed ≠ all-clear, PROJ-01) | `HomeViewTests.waitingReadFailed` |
| Sidebar move | a stale hidden `inbox` id | ignored; the Inbox shows | `SidebarSectionTests.staleHiddenInboxIgnored` |

**Writers of the same data and who wins:**

- `inbox.act` from the Mac and from the phone (through the hub) both write output/approval/reminder state. Today's rule holds: the first act wins, and the second gets the changed or closed result.
- Folder routes are written by the Desktop drag (CLI), Tune's `inbox_route` (CLI) and the phone (no folder writes). The compare-and-set on `inbox_folder_state.revision` decides, and the loser gets the conflict copy.
- Automation recipes are written by the automation editor's Save and Tune's `save_automation`. The save's compare-and-set decides.
- Brief read state is written by the Mac card pane, the phone detail, Home's "Whole brief ›" (opening marks it read) and `act read`. The read state is idempotent, so the last read wins with the same value.

## Guard tests touched (grep done; fix named)

- **Go**
  - `internal/inboxfeed/legacy_test.go` `TestLegacy_MorningBriefPerDateUnderTheUnreadRule` **fails by design**: past unread days are no longer root cards. It is rewritten as `TestLegacy_MorningBriefTodayOnlyWithHistory`.   The rule changes on the owner's approval of the design with one brief entry per day and its History (ask #1898, G1, C2); this spec is the record.
  - `TestLegacy_OpenDayListedOnlyWithARecord` keeps passing, because `Day` opens a past day.
  - STRIP-01/02/03 are unchanged: no verb changes, and `TestStrip01_SectionsAreProposalsTodayEarlier` asserts no sections.
  - The Limit tiers change (waiting / today / earlier); the feed cases that pin the old tiers change, and a new `limit_test.go` pins the new ones.
  - Counts are pinned by the feed cases (`testdata/inbox_feed_cases.json`): the brief counts 1 only while the latest briefing is today's (plan P7).
  - `TestApproval01_*` pass unchanged.
  - `TestInboxFeedCases`, hub `TestInboxSource_RecordsMatchTheGoGolden`, `api/testdata/Feed.json` regenerate with the additive fields (`-update`), and `make gen-interface` regenerates the Swift types.
- **Swift**
  - `SidebarSectionTests` (`today.items`, `rootItems`) **fails by design**. It is updated to the D1 order.
  - `InboxRouteTests` keeps "never gated".
  - `HomeViewTests` (the 60/40 columns, the feed waiting/NOW/later order, the "N more" paging) **fails by design**. It is rewritten for H2 (D9).
  - `ActionStripFolderPaneTests` and `InboxFolderViewsTests` are rewritten for the list panel and the All ▾ menu. `InboxReadingPaneTests` and the per-kind pane tests (`InboxMessagePaneTests`, `InboxDayPaneTests`, …) keep passing, because the card pane is today's reading pane.
  - `TuningPanelViewTests` is untouched, and the new `InboxTuningPanelTests` mirror it.
  - The DesignShots `inbox-*` and `home-*` shots are re-shot and compared with the mockup.
  - Phone `ScreenshotTourTests+Inbox` slugs `inbox-root` and `inbox-owner-folder` change (the list style, the All ▾ menu). The others keep passing.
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

- `docs/guide/features/inbox.md`: the list, the All ▾ menu, the card pane, the panel toggle, Tune; the card blocks `nav:inbox`/`replaces` are kept valid for `cards_test.go`.
- `docs/guide/features/home.md`: H2, and the sidebar order.
- `docs/guide/features/iphone.md` (the Inbox section).
- `docs/guide/features/tuning-chat.md` (Tune in the Inbox).
- `docs/guide/reference/keyboard-shortcuts.md` (the Inbox keys).
- Any page naming "FOCUS (Catch Up, Inbox)".

Feature notes: `inbox-core.md`, `inbox-folders.md`, `tuning-chat.md`, `first-run.md`, `mobile-companion.md`, plus their summaries in `docs/features/README.md`.

## Phases (the plan will break these into tasks)

1. **Feed truth (Go)**: `Waiting`, `Group`, `TZ`, brief `History`, Limit tiers, counts, hub projection, gen-interface, goldens.
2. **Mac list and card pane**, with the All ▾ menu, the toggles, the sidebar move and the badge.
3. **iPhone list.**
4. **Home H2.**
5. **Tune panel (Mac)**: the surface, `propose_inbox_route`, the `inbox_route` action kind with FOLDER-02, the panel.
6. **Tune on the phone** (C1).

Phase 1 comes first. Phases 2, 3 and 4 depend only on 1 and may run in parallel lanes. Phase 5 depends on 2, and phase 6 depends on 3 and 5.

## Left to the builder

- The status line's exact wording per kind (the mockup's are the defaults).
- Exact glyph/tint per built-in and the fallback for owner automations, which get their own icon from the recipe or else `bolt`, with a hue from a stable hash of the automation id over the six tints.
- Copy, in the guide's voice (`docs/guide/WRITING.md`).

## Phone Tune over the hub (ask #1997)

Owner decision (ask #1997): the phone's Tune chat runs on the **same embedded path the Mac's Tune panel uses**. Each turn is one `watchtower ai query --events v2 --persist` child. The main-chat engine (`internal/chatengine`, `chat.sock`) is **not** used and gets no change: it serves the main chat only, by design (unified-chat.md: "Embedded chats ... keep their own engines"; the hub's `chat_*` kinds answer only a main chat, `chat_action_answer.go`). This section replaces the plan's old Task 20 with Tasks 20a–20e. Review round 1 (codex + prosecutor) is resolved in the list at the end.

**Contracts:** none changed. Extended (each gets a changelog line in Task 21, no guard relaxed):
- **AGENT-04**: `inbox_tuning` and a second tool-mode caller, the hub.
- **PROJ-22(b)** (`docs/inventory/workbench.md`, ask #522): a second ledger, `instruction_chat_outcomes`, records each `remember:` outcome by owner message, so a client never has to guess the outcome from the text. The (b) rule itself (who writes the line, verbatim, the mark with Undo and Open in Settings on the Mac) is unchanged.
- **CHAT-01**, in two places:
  - the embedded-writer wording: the composed child also takes the turn lock, runs the remember line in-process and writes the title-if-empty, all in its own process;
  - chat.md:36/45 ("a refused or failed send writes nothing and the text stays"; `conversation_busy` as the phone's refusal) now also covers a Tune send refused because the Mac's or the phone's turn holds the conversation.

Unchanged and pinned: PROJ-22(a) (the owner-instructions amendment in `docs/inventory/workbench.md`, ask #522), `docs/inventory/chat.md:468` (the embedded replay's omitted-line rule), BGAI-02, CHAT-04, LIVE-01, FOLDER-02, APPROVAL-01, COACH-01. There are no new v2 error codes: busy travels as the reason `conversation_busy` on the existing code `internal`.

### Where the prompt lives: one Go copy

- **`internal/inboxtune/prompt.go`** holds:
  - the Tune system prompt: the tools and no-tools rules, `chat.ActionsContract`'s `inbox_tuning` block, `chat.QuestionsContract()`;
  - its per-turn block: "=== INBOX === Open folder: …";
  - its outcomes block: decisions on the conversation's proposals since the previous owner message, a dismissed failure said as `dismissed`.
  They move from Task 19's Swift (`InboxTuningChatSurface.systemPrompt`, `turnContext`, `outcomesBlock`), copied exactly as Task 19 merges them. Goldens in `internal/inboxtune/testdata/` pin them, and so do the three Swift outcome tests, moved to Go with the same assertions.
- **The embedded replay is ported, not re-used.** `chat.BuildReplay` (the main chat's) differs from Swift's `EmbeddedChatReplay`: system rows, error replies, the trailing-owner dedupe, and the omitted-line hint that names the history tools only on a chat that mounts them (chat.md:468: a draft-only chat keeps the bare "[N earlier messages omitted]").
  - Go gets `chat.BuildEmbeddedReplay(rows, currentText string, readsHistory bool)` in `internal/chat/embedded_replay.go`, a port of `EmbeddedChatReplay.block`.
    - `rows` excludes the current turn's rows (by `turn_id`).
    - `currentText` is the turn's text, because Swift drops a trailing owner row only when its text equals the prompt (the Retry case).
    - The fixture covers a send, a Retry, and a new message with different text after a failed reply.
  - A shared fixture, `internal/chat/testdata/embedded_replay_cases.json`, is read by Go's `TestEmbeddedReplay_MatchesTheSwiftCases` and by a new Swift `EmbeddedChatReplayFixtureTests`. Same cap, same header and footer.
  - The Swift `EmbeddedChatReplay` stays for every other embedded surface. chat.md:468 is unchanged.
- **`ai query --compose inbox_tuning`** is valid only with `--persist`, and it refuses a non-empty stdin `system_prompt`. Any other value is refused.
  - **The turn's text** is always stdin `prompt`: the owner's words, the new message on a send, the retried message on the Mac's Retry. `owner_text` decides only whether a new owner row is written (absent on a Retry, as today: `TestEmbeddedTurn_FollowUpWritesNoOwnerRow`).
  - **The CLI builds, from the database:**
    - the system prompt for its tool mode;
    - the outcomes block;
    - the turn block, with the folder from the conversation's `context_id`; the CLI refuses a conversation whose `context_type` is not `inbox_tuning`;
    - the embedded replay of the earlier rows;
    - then the text.
  - **The outcomes floor** is the newest owner row *before* the turn's owner row. On a Retry, which writes no owner row, that turn's owner row is the newest owner row, so the floor is the owner row before it. The replay leaves the turn's own owner row out (the Swift trailing-owner rule, pinned by the shared fixture).
  - **Owner instructions.** Compose calls `withOwnerInstructions` itself when `--owner-instructions` is set: the existing step at `cmd/ai.go:388` runs only for a non-empty stdin system prompt, which compose forbids. So the workbench.md (ask #522) rule "the embedded chats get it through `ai query --owner-instructions`" holds unchanged. The generic step is skipped under `--compose` (`!aiFlagCompose`), so the slot is appended **once** (`TestQueryCompose_OwnerInstructionsAppearOnce`).
    - The Mac's Tune spec already sets `ownerInstructions: true`, so it keeps passing the flag.
    - The hub passes it on every Tune turn.
    - Guard: `TestQueryCompose_OwnerInstructionsReachTheSystemPrompt`.
- **The Mac switches** (Task 20b, on Task 19's files once merged):
  - `InboxTuningChatSurface.spec` sends no system prompt;
  - its `turnPrompt` returns `input.text`;
  - `ChatRunOptions` gains `compose` (`buildArgs` adds `--compose inbox_tuning`);
  - `ChatSurfaceSpec` gains `historyInPrompt: Bool` (default `true`; Tune sets `false`), so `EmbeddedChatEngine` sends no Swift replay block for Tune;
  - the Swift `systemPrompt`/`toolsRules`/`noToolsRules`/`turnContext`/`outcomesBlock` are deleted;
  - every other embedded surface is unchanged.
  `AgentToolsContract.promptBlock(surface: .inboxTuning)` and its pin `AgentToolsContractTests.testInboxTuningMatchesGo` are **kept**. The Swift contract table covers every `AssistantToolSurface` case, and its pin compares them all against Go. Deleting one case would leave a hole in that check.

### Hub actions (relay kinds) and the record

All four kinds live in their own `tuneKinds()` map, apart from `chatKinds()`, so `relay_ops.json` and the engine's op lists do not change. Params are snake_case. Answers are the applied echo's `result`. Refusals use the existing chat reasons and sentences.

| Kind | Params | Applied result | Refusals |
|---|---|---|---|
| `tune_start` | `{folder_id int64, new bool, client_key string}` | `{conversation_id}` | `not_supported` (chat off), `device_not_allowed`, `write_failed` |
| `tune_turn` | `{conversation_id int64, text string, client_key string}` | `{conversation_id, turn_id, owner_message_id, already bool}` | `conversation_busy`, `not_found` (gone, or `context_type` ≠ `inbox_tuning`), `invalid_params` (empty, or over 32 000 runes), `not_supported`, `device_not_allowed`, `write_failed` (the child failed before `started` and wrote nothing) |
| `tune_cancel` | `{conversation_id, turn_id}` | `{already bool}` | `not_found` (not a Tune chat), `not_permitted` "This reply runs on the Mac — stop it there" (a turn the hub did not start) |
| `tune_feed_request` | `{conversation_id, purpose: open\|prefetch}` | `{}` | `not_found` (not a Tune chat), plus `tune_start`'s refusals |

- **Every kind that names a conversation checks that it is an `inbox_tuning` chat before acting.** `tune_feed_request` checks when the watch is registered, and the `tune_feed` source checks again on each read. A main chat, or any other embedded chat, is `not_found` and never reaches the relay (`TestTuneFeed_RefusesANonTuneConversation`, `TestTuneTurn_GoneOrNotATuneChatIsNotFound`).
- **`tune_start`** with `new = false` answers the newest `inbox_tuning` conversation of any folder (the Mac panel's rule). With none, or with `new = true`, it creates one through the tower's **`chat.new`**: `Context{Type: "inbox_tuning", ID: <folder_id>}`, origin `hub`, grant `chat`. `chat.new` is not one of the Mac-only embedded writes. A repeated `client_key` within the hub's life answers the first id.
- **`tune_turn`:**
  - The turn id is `hub-<client_key>`. A resend with the same key finds that owner row (`chat_messages.turn_id`) and answers it with `already: true`; no second turn starts.
  - The hub serializes `tune_turn` per conversation in-process, so a resend waits for the first turn's `started`.
  - It spawns the child and waits for its `started` line (the handlers' deadline) before it answers.
  - At most **2** hub Tune children run at once. A third answers `conversation_busy` with "Your Mac is answering two Tune chats — try again in a moment".
  - **The turn id is checked under the lock.** A replacement hub can spawn a second child for the same key before the first child (an orphan of the old hub) commits. The flock serializes the two, but it does not dedupe them. So the composed child, once it holds the lock and before `BeginEmbedded`, looks for an owner or reply row with its `turn_id` in the conversation. If one exists, it writes nothing and emits `error` (code `internal`, reason `turn_exists`). The hub then answers `applied` with `already: true` from its own lookup (`TestQueryCompose_ExistingTurnIdWritesNothing`, `TestTuneTurn_RestartBeforeTheFirstCommitAnswersTheFirstTurn`).
  - **A Retry's reply is checked under the lock too** (review t20b r2). The Mac's Retry passes `--expect-reply <reply id>` (valid only with `--compose`). Once the child holds the lock, a newer reply in the conversation (another device's turn landed while the Retry waited), or a failed lookup, makes it write nothing and emit `error` (code `internal`, reason `stale_retry`); the Mac drops that Retry and re-reads the chat (`TestQueryCompose_StaleRetryWritesNothing`). The hub never passes the flag.
  - **Busy, then re-check.** A replacement hub's child can wait out its 2 s on an orphan that has already committed the owner row for the same `turn_id`. So on a `conversation_busy` start the hub looks the `turn_id` up again before it answers. If the row is there, the answer is `applied` with `already: true`, never `conversation_busy` (`TestTuneTurn_BusyOnAnOrphanThatCommittedIsApplied`).
  - **An ambiguous start.** `beginQueryPersist` commits the owner and reply rows *before* it writes `started`, so a child can die in between. On any start that ends without `started`, the hub first looks up `turn_id = hub-<client_key>`. If the owner row exists, the turn did start: the answer is `applied` with that row (and `already: false`), and its reply stays `partial`, shown Stopped. Only with no row is it `write_failed`. So a resend never duplicates (`TestTuneTurn_StartCommittedThenChildDiedIsApplied`).
- **`tune_cancel`** sends SIGTERM to the hub's own child. `ai query` treats SIGTERM as the owner's Stop: the reply ends `partial`.
- **Record `tune_feed-<conversation>`** (new `SliceKind` `tune_feed`).
  - **When it is published:** it is nudged and near-live like `chat_feed`, and published only while an open or prefetch watch holds (5 min / 2 min; the phone repeats open every 60 s) and only to a device with the `chat` grant.
  - **Payload** `TuneFeed{feed, running, stoppable, proposals, notice, more}`:
    - `feed`: the `chat_feed` conversation and message shape **with full parts** on every message, from the conversation's linear rows and steps.
      - The parts are built by `chatengine.BuildParts` (text, attachments, steps, sources, published links, error).
      - Its text-parsed `remember_mark` and `knowledge_mark` are then replaced by the **recorded** remember outcome's mark (below), and a Tune chat has no knowledge mark.
      - ChatWire uses `parts ?? flatFieldParts` per message (`FlatFieldsParts.swift:7-8`), so sending only a mark would drop the text. Full parts never do (`TestTuneFeed_OwnerMessageKeepsItsTextBesideTheMark`).
    - `running`: the conversation's turn lock is held (below);
    - `stoppable`: the running turn is the hub's own;
    - `proposals`: `[{action_id, tool, status, message_id}]`, the conversation's `agent_actions` rows;
    - `notice`: the hub child's last `save_error` line while the hub lives;
    - `more`: older messages were cut.
  - **Budget.** The whole encoded record stays at most 600 000 bytes, not only `feed`:
    - `notice` is clipped to 2 000 bytes;
    - `proposals` keeps the newest 50;
    - the oldest messages are then dropped until the encoded record fits, and `more = true` says so;
    - the newest message is never dropped. If it alone still does not fit, the record falls back to `chat_feed`'s `fitFeed` steps on what is left: shrink the largest text, then clear the largest steps (`clearSteps`).
    `TestTuneFeed_WholeRecordStaysUnderTheBudget` and `TestTuneFeed_OversizedStepsAreCleared` build records near the limit.
  - **Re-reads.** The source re-reads:
    - on each hub-child stdout event, at most once a second;
    - at a child's exit;
    - on **any other process's commit**: the existing `agent_actions` entry of `sources.ChangeTables` (`internal/hub/slices/sources/registry.go:149`) gains `KindTuneFeed`, which makes `tune_feed` a database-backed kind. The hub's `ChangeWatch` marks *every* database-backed kind dirty when `data_version` moves (`internal/hub/slices/change.go:24-26,97`). So a Mac turn's rows and steps, and a decision on the Mac, all republish a watched sheet (`TestTuneFeed_MacTurnAndDecisionRepublish`). No `chat_*` key is added: `TestChatSources_NoChatTablesInChangeWatch` (`chat_sources_test.go:930`) forbids them, and it stays unchanged;
    - on a **lock transition** with no commit (a child killed with `kill -9`): the chat timer's signature carries each watched Tune conversation's lock state (below). There is no row fingerprint.
  - **Cleanup.** `KindTuneFeed` joins the hub's chat slice kinds (`chatKinds` in `internal/hub/chat_wiring.go:27`). The chat timer's `check` then drops and republishes it, as it does the chat records, on a grant change or a watch lapse (`TestTuneFeed_DroppedOnGrantRevoke`).
  - **Chat turning off.** The timer publishes only `KindHeartbeat` on a capability change (`chat_wiring.go:162-163`). So for Tune it also publishes `KindTuneFeed` there, and the `tune_feed` source returns no items while chat is unavailable (`TestTuneFeed_NoItemsWhileChatIsOff`, separate from the revoke test).
  - **Per-device revocation reuses the main chat's behaviour (v1 limit, shared).** Verified:
    - the chat sources publish while *any* linked phone holds `chat` (`state.Store.AnyChatPhone`, `devices.go:347`; `registry.go:254`);
    - data records are sealed with the hub's one data key, not per device.
    So revoking `chat` on one of two phones does not stop records reaching its replica, for `chat_feed` today and for `tune_feed` alike. What stops it:
    - every action is gated per requesting device (`chatGate` reads that device's `ChatAllowed`), so the revoked phone cannot start, send, stop or watch;
    - the phone app hides chats from its own `device_grant` (`ChatsGateModel`). Tune is stricter: `ChatsGateModel.notAllowed(grant: nil, refusal: nil)` is `false`, so the Tune button **and** the sheet's content are shown only when `grant?.chatAllowed == true`. A missing grant record hides Tune. A revoke while the sheet is open replaces its content with the not-allowed state (`InboxTuneSheetTests.testHiddenWithoutAGrantRecord`, `testRevokeWhileOpenHidesTheContent`).
    Tune adds no gating of its own. Per-device record gating would be a change to the main chat as well, and is out of scope (`TestTuneStart_RevokedDeviceIsRefusedWhileAnotherPhoneHoldsChat`). Task 21 writes this shared v1 limit into `docs/features/iphone-chat.md` (one data key for every phone; records publish while any phone holds `chat`).
  - **Sealing.** `tune_feed` is added to `secure.Sealer`'s `dataKinds` (`internal/hub/secure/record.go:134`). Without it `Sealer.Data` refuses the kind (`ErrUnknownKind`, `:204`) and the record is never delivered (`TestTuneFeed_PublishedThroughTheRealSealer`).
  - **`running`.** The timer's signature also carries each watched Tune conversation's lock state, so `running` follows the lock whoever holds it. A Mac child killed with `kill -9` frees the lock, and the next tick republishes `running: false` (`TestTuneFeed_RunningFollowsTheLock`).
- **Heartbeat.** `capabilities.inbox_tune = "on"` (a string, as every capability is: `wire.HeartbeatCapabilities`, `internal/hub/wire/payloads.go:197`; Swift `HeartbeatPayload`). It is set only from a hub that serves these kinds while chat is on, and absent otherwise. The phone shows Tune only with `"on"`. An older Mac answers the kinds as unknown (`TestPhoneRefusal_UnknownKindIsAnHonestRefusal`).

### Who writes which rows

| Rows / files | Writer |
|---|---|
| `chat_conversations` (create) | the tower's `chat.new`: the Mac over its socket; the hub with origin `hub` under the `chat` grant |
| `chat_conversations.title` | the composed `ai query` child, inside its end transaction on every end (complete, error or stopped, so a failed first turn still names the chat, as the Mac panel's title after each turn did; review t20b r1): `UPDATE … SET title = <first owner line, 60 chars> WHERE id = ? AND title = ''`, the rule of `TuningChatSurface.setTitleIfEmpty`. The Mac's Tune panel stops calling `chat.set_title` for Tune. Extends CHAT-01's embedded-writer wording; no new process writes |
| owner row, reply row, `chat_turn_steps`, usage, the reply's end | that turn's own `ai query --persist` child, as today (`chatstore.BeginEmbedded`/`EmbeddedTurn`). The hub never calls `chat.reply.finish` or `chat.message.append`: both stay Mac-only (`TestEmbeddedWrites_RefusedForTheHubAndForTheMainChat`) |
| `instruction_chat_lines` and `instruction_chat_outcomes` (`remember:`) | the **composed child, in-process**, after `BeginEmbedded` commits and **before it writes `started`**. It runs the remember half of `chatstore`'s `runPrefixes` (`internal/chatstore/prefix.go:22-46`, the code the main-chat engine runs and `instructions remember` runs: `ParseRemember`, `LiveSlackOwnerLineOK`, `db.RememberChatLine`). It then records the **real outcome** in the new table `instruction_chat_outcomes`, keyed by owner message id:<br>`(message_id INTEGER PRIMARY KEY, conversation_id INTEGER, outcome TEXT CHECK (outcome IN ('added','already_present','too_long','empty','not_owner_text','failed')), line_id INTEGER NULL, added_at TEXT)`<br>Like `instruction_chat_lines`, it has no foreign key. One goose migration, mirrored into `schema.sql` with the regenerated goldens.<br>No knowledge prefix: the Tune chat saves none. A failure never undoes the turn; it is recorded as `failed` (best effort) and logged with ids only. The Mac's Tune spec stops its own `onOwnerMessageStored` remember call, so a line is written once.<br>**Readers:**<ul><li>the `tune_feed` builder: the mark below;</li><li>the Mac panel: below.</li></ul>A missing outcome row with a ledger line for the message reads as `added` with that line id; this covers a crash between the two writes.<br>Guards: `TestQueryCompose_RememberWritesTheLineOnce`, `TestQueryCompose_RememberRecordsEveryOutcome` (added with line id, `already_present`, `too_long` with a full store, `empty`), `TestQueryCompose_RememberOwnWordsAcceptedInALiveSlackChat` (`LiveSlackOwnerLineOK` accepts the owner's own words verbatim, as `TestLIVE01_LiveSlackOwnerLineOK` pins; the negative case, mismatched text, is that helper's, unchanged) |
| `agent_actions` proposals | the provider's `watchtower mcp --chat --surface inbox_tuning` child (`Registry.Propose`), unchanged |
| decisions on proposals | `inbox.act` (the Mac panel, Needs approval, the phone's card through the hub); Go's claim lets the first decider win |
| `<db dir>/chat_turns/<conv>.lock` | the composed `ai query` child (flock); created with `MkdirAll` 0700 |

### The turn lock (Mac and phone in one conversation)

- **Taking it.** Only a **`--compose`** child (`ai query --persist --compose inbox_tuning`) takes an exclusive flock on `<db dir>/chat_turns/<conversation>.lock`. It is taken *before* `BeginEmbedded` and held until the process exits:
  - `fsutil.LockFile`, with an injectable wait of at most 2 s;
  - `<db dir>` is the directory of the `--db-path` it runs on;
  - the directory is created 0700;
  - the kernel drops the lock if the process dies.
  Every other embedded surface's `--persist` turn is unchanged: no lock, no wait, no new refusal (`TestQueryPersist_NonComposeTakesNoLock`).
- **Who wins:** the first child to take the lock. The second writes nothing. Before `started` it emits an `error` event with the **existing** code `internal`, **reason `conversation_busy`**, `retryable: true`, the way `quota_exhausted` rides on `rate_limit` (`internal/chat/failure_code.go:26`; Swift reads `reason` in `ChatSessionError`, `ChatEvent.swift:117-123`). The v2 code set stays fixed: Swift's `ChatErrorCode` maps an unknown code to `.internalError`.
  - The Mac's engine returns the text to the composer with "A reply is already running in this chat. Wait for it or stop it." (`EmbeddedChatErrorClassifier` reads the reason).
  - The hub answers `conversation_busy` with the existing `chatBusyMessage`, and the phone keeps the text.
  - This is CHAT-01's "a refused or failed send writes nothing and the text stays", extended to a Tune send (Contracts above).
- **Reading a failed start.** `ai query` reports a failure before the turn starts as an `error` event and **exits 0** (`emitError` returns nil, `cmd/ai.go:338-345`). The hub therefore judges a start by its events, never by the exit status:
  - **`started` seen:** the turn started.
  - **No `started`, with an error event:** its reason decides: reason `conversation_busy` → `conversation_busy`; reason `turn_exists` → `applied` with `already: true`; reason `not_found` (a gone or non-Tune conversation, checked before the lock) → `not_found`; anything else → `write_failed` "Your Mac couldn't start this reply".
  - **Neither:** the ambiguous-start lookup above.
- **Running or stopped: one probe rule on both sides.** The lock is the only liveness signal. A probe opens the lock file **without `O_CREAT`** (`O_RDONLY|O_CLOEXEC`).
  - A missing file or directory means free.
  - Otherwise it tries `flock(LOCK_EX|LOCK_NB)`: busy means running, and a success is released at once.
  `fsutil.TryLockFile` is not used: it creates the file and fails without `chat_turns/` (`internal/fsutil/lock.go:53-56`). Go gets `fsutil.ProbeLockFile(path) (held bool, err error)`; Swift gets `ChatTurnLockProbe` (same open flags, same rule); the two are pinned by `TestProbeLockFile_*` and `ChatTurnLockProbeTests`.
  - A reply row left `partial` while the lock is free is a stopped reply ("Stopped"), and nothing rewrites it.
  - A probe holds the lock for microseconds; that is why a child waits up to 2 s before it answers busy.
- **The Mac sees a phone turn without a new poll.** The Mac's Inbox already holds `inbox.watch`.
  - The daemon's data_version poll (250 ms, only while a watch is open) publishes another process's commits as table-less changes, and a table-less change meets every watch (`internal/tower/watch.go:15-31,79-84`). Each one re-reads the feed, and `receiveTowerFeed` bumps `feedRevision` (`ActionStripViewModel.swift:335`), which `InboxTuningChat.watchFeed` already follows.
  - On **every** bump the panel calls `EmbeddedChatEngine.refresh()` (skipped only while its own turn streams) and probes the lock. A phone turn can start and finish between two watch events, so a free → free bump still refreshes; tool steps are never missed (`testCoalescedForeignTurnStillRefreshes`).
  - A slow backstop tick (15 s, injected clock) runs **only** while "Answering from your iPhone…" shows. It covers a foreign child killed with `kill -9`, whose death commits nothing.
  - While the lock is held by a turn that is not its own, the panel shows the streaming reply with "Answering from your iPhone…". It offers neither Retry nor its stored-reply Retry (`offerRetryOfStoredReply` is skipped while the lock is held), so a still-streaming row is never called "stopped early".
  - After a foreign turn, `refresh()` recomputes `canRetry` and `lastRequest` from the newest stored reply: an older Mac failure's Retry never resends its old text over a newer phone turn (`EmbeddedChatEngineTests.testRefreshAfterAForeignTurnDropsTheOldRetry`).
  - **Remember marks on the Mac.** `RememberCenter` gains `loadOutcomes(messageIDs:)`, which reads `instruction_chat_outcomes` (falling back to the ledger line) into its existing marks:
    - `added` → `.remembered(lineID:)`, with Undo;
    - `already_present`, `too_long` → `.full`, `empty`, `not_owner_text` and `failed` → `.failed(sentence)`.
    The panel calls it after `started` (the owner id is known, and the child wrote the outcome before `started`) and after every refresh. So a Mac send shows Undo at once, and a phone turn's mark shows too (`testRememberUndoAfterAMacSend`, `testRememberFullStoreLabel`, `testPhoneTurnRememberMarkShows`).
  - **The busy reason survives the pre-start path.** `StreamCursor.started()` today turns a `.failure(ChatSessionError)` into `ChatWriteError(sentence:)`, dropping `reason` (`EmbeddedChatEngine.swift:1077-1089`), and the start-failure handler calls `report`, not the classifier. Task 20b keeps the structured `ChatSessionError` through `started()` and classifies it there: reason `conversation_busy` gives the busy sentence and the text back; any other failure is unchanged (`testBusyReasonOnTheStartPathIsClassified`, `testOtherStartFailureIsUnchanged`).
  - Tests: `testPhoneTurnShowsWhileStreaming` (writes through an independent connection and delivers a table-less watch event), `testNoRetryWhileAnotherProcessHoldsTheTurn`, `testBackstopOnlyWhileAForeignTurnShows`.
- **Why a flock and not `chat_turn_leases`** (`internal/db/chat_lease.go`, the main chat's turn lease):
  1. The table is scheduled to go. It is kept "for one release of compatibility" and "the next release drops the table" (unified-chat.md, "Legacy lease, one release"). New work would pin it.
  2. Its rows go stale only after 60 s of missed heartbeats (`ChatLeaseStaleMS`). A crashed child would block the next Tune turn for up to a minute; a flock frees at the process's death.
  3. The engine's startup sweep releases `hub`-owned leases and marks their turns `session_lost` (`internal/chatengine/sweep.go`). A Tune lease would need an owner id the sweep never matches and a heartbeat loop in `ai query`.
  The lease would give cross-device Stop through `cancel_requested_at_ms`, but only with that 15 s heartbeat-and-poll loop in every Tune child, and the Mac → phone direction would still need a new tower command, since Swift writes no chat table. That is not cheaper. **v1: each device stops its own turns.** `tune_cancel` answers `not_permitted` for a Mac turn; the Mac's Stop stops only its own child; the other device shows the running reply with no Stop.
- **Lock files** are empty and kept. Deleting a held lock file would let a waiter lock an unlinked inode (the `fsutil.LockFile` comment).
  - `chat.delete` of an `inbox_tuning` chat removes its file *after* its commit (the existing after-commit file removal). That is safe because `BeginEmbedded` refuses a gone conversation.
  - `docs/features/files-outside-db.md` gains the folder (Task 21).

### Grant

Starting, sending, stopping and watching need the device's **`chat` grant**, through the existing `chatGate` (chat on, the organization's policy, the `chat` grant).
- **Why `chat`:** it is an AI chat that spends the owner's provider quota and reads the Inbox through its tools, the same exposure as the main chat on the phone.
- **Why not `permissions`:** a Tune turn applies nothing. Its proposals are pending rows.
- **Deciding** a proposal is `inbox.act` with its own grants: Approve, Retry and Dismiss need `permissions` ("Approve on the Mac" without it); Decline does not.
- `chatGate` also requires the engine to be up. While it is down, Tune is refused with the chat-off sentence too. This is simpler than a second gate.

### The child's argv and environment

```
<the daemon's own watchtower binary> ai query --prompt-stdin --events v2 --persist
  --conversation N --turn hub-<key> --compose inbox_tuning --owner-instructions
  --config <the daemon's --config> --db-path <the hub's database> --purpose inbox_tune.chat
  [--tools chat --surface inbox_tuning --context-type inbox_tuning --context-id <folder>]
```
- **Workspace and config.** They are the daemon's own (P1-2): `--config` and `--db-path` as `cmd/sync.go` resolved them, never the CLI's defaults. Test: `TestTuneRunner_ChildUsesTheHubsWorkspace` sets a different default config and a different hub workspace.
- **The tools bracket.** It appears only for a provider the registry runs as a CLI child (`providers.RunsChild`, never a provider name, LLMTRANSPORT-01); otherwise the turn is draft-only (AGENT-04). It carries the context flags because `checkTuningBinding` (`cmd/mcp.go:296`, called at `cmd/ai.go:330` before stdin is read) refuses a tool-mode turn on a tuned surface without `--context-type`. Compose also checks the conversation row against them.
  - Test: `TestTuneRunner_ToolTurnPassesTheRealBindingCheck` runs the real `cmd` check, not a stub.
- **Content and consent.** The text goes on stdin only (CHAT-04). The env is `aiconsent.OwnerEnv` (BGAI-02: an owner gesture hosted by the daemon). The child gets its own process group.
- **CHAT-03.** It is not an engine session: CHAT-03's bound of 3 does not count it, as it never counted the Mac's embedded children.

### Cancel, restart, disconnect

- **Stop on the phone:** `tune_cancel` sends SIGTERM to the hub's child. The reply ends `partial`, and the feed shows Stopped.
- **The hub stops** (daemon quit, update): the runner sends SIGTERM to every child on the hub's tracked background (`ChatDeps.Spawn`) and waits for them (bounded, as the hub's stop waits for its chat work). Each ends `partial`.
- **The hub dies mid-turn** (crash, kill -9). The child is in its own process group and runs on. A **`--compose`** child **ignores SIGPIPE** (`signal.Ignore(syscall.SIGPIPE)`, set only under `--compose`): `chat.EventWriter.Emit` writes stdout *before* `Observe` and `Finalize` run (`internal/chat/events.go:243-251`, `cmd/ai.go:694-717`), so without this the turn-end event itself would kill the child before its rows were final.
  - With it, a write to the closed pipe returns `EPIPE`, which `Emit`'s callers already ignore (`_ = out.Emit(…)`). The turn streams to its end, writes its final rows and exits.
  - The lock frees and the next hub's feed shows the finished reply.
  - **Only under `--compose`.** Every other embedded surface keeps dying on a closed stdout. Those surfaces have no turn lock: after a Mac crash an orphan running to its end would spend quota and run tools, and a Retry after relaunch would write a second turn into the same conversation. The hub only spawns `--compose` children.
  - Tests: `TestQueryCompose_ClosedStdoutStillFinalizes` (the reader closed under a live child: the reply ends `complete` and the lock frees); `TestQueryPersist_NonComposeTakesNoLock` also asserts that a non-compose child still dies on a closed stdout.
- **v1 limit: no push for a reply that ends after the sheet closed.** The `chat_answer` push is main-chat only (`internal/hub/chat_turn_watch.go:103,151-153`). The owner sees the answer the next time they open the sheet.
- **The phone disconnects or the relay is offline mid-stream:** the turn runs to its end on the Mac. The newest `tune_feed` record replaces the older one when the phone is back. Send is held with the Chats tab's offline copy ("Waiting for your Mac…"), the text is kept, and nothing is queued twice.
- **The sheet closes mid-stream:** the turn goes on (as on the Mac). Reopening shows the result. The watch lapses 5 min after the last open request.

### Interface and the relay/Kit client

- **No tower interface change.** `chat.new`, `chat.delete` and `inbox.act` already exist, and nothing in `internal/tower/api` changes. `make gen-interface` produces no diff, and `make gen-interface-check` and `GoldenRoundTripTests` stay green; Tasks 20a and 20c run the check to prove it.
- **The Kit's kinds land in Task 20c with the hub's**, because `TestNudgeTableMatchesTheSharedFixture` pins `NudgeTable` to `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json`, and the Kit's `ActionEffectKinds.table` reads the same cases. 20c adds:
  - `ActionKind`: `tuneStart`, `tuneTurn`, `tuneCancel`, `tuneFeedRequest` (`KitFixtureTests`' count 45 → 49);
  - `SliceKind.tuneFeed`;
  - the four fixture rows;
  - the `ActionEffectKinds` entries;
  - the heartbeat's `inbox_tune` decode.
- **Phone wire types (Task 20d).** The params and `TuneFeed` types live in the phone app beside `ChatWireKitConformances.swift` (ChatWire imports nothing of ours). A shared fixture, `WatchtowerKit/Tests/Fixtures/chat/tune.json`, holds one sample of each kind's params, a `TuneFeed` and a refusal; Go's `TestTuneKinds_MatchTheKitFixture` and the phone's `TuneWireTests` both read it.
- **The phone's client (Task 20e):** `TuneChatClient`, a `ChatClient` over those kinds.
  - Supported: new (`tune_start`), send (`tune_turn`), stop (`tune_cancel`, only while `stoppable`), and the feed (the `tune_feed` record).
  - Every other op (regenerate, edit, branches, pickers, attachments, routing, manage) answers `unsupported` without sending, as `RelayChatClient` does for Mac-only ops. So the composer has no paperclip, no routing pill and no `@`/`/` pickers.
  - The sheet is ChatUI's conversation view and composer with this client.
  - It draws `proposals` in a strip above the composer, oldest first. Each one uses the phone's existing `InboxApprovalCard` for the Needs approval card with that approval id, read from the `InboxCenter` snapshot, so Approve and Decline are `inbox.act` with today's rules: `save_automation` → the `draftOnMac` note; no `permissions` → "Approve on the Mac".
  - A proposal not on the phone's Inbox (cut by the 300-card limit) shows its status line only.
- **The Xcode project.** Tasks 20d and 20e run `make mobile-gen` and commit the regenerated `WatchtowerMobile/WatchtowerMobile.xcodeproj`, which lists the new files.

### Failure modes (each has its test in Tasks 20a–20e)

| Path | Failure | Behaviour | Test |
|---|---|---|---|
| Hub turn | the hub stops mid-turn | children get SIGTERM, replies end `partial`, the feed shows Stopped after restart | `TestTuneRunner_StopEndsChildrenAsPartial` |
| Hub turn | the hub dies mid-turn | the child ignores SIGPIPE, finishes and writes its end; the lock frees; the next hub shows the finished reply | `TestQueryCompose_ClosedStdoutStillFinalizes`, `TestTuneRunner_OrphanedChildFinishesItsTurn`, `TestTuneFeed_RunningFollowsTheLock` |
| Hub turn | the child dies after committing its rows but before `started` | the hub finds the owner row by turn id and answers `applied`; no duplicate on resend; the reply shows Stopped | `TestTuneTurn_StartCommittedThenChildDiedIsApplied` |
| Phone | disconnects or relay offline mid-stream | the turn ends on the Mac; the newest record arrives on reconnect; Send held, text kept | `InboxTuneSheetTests.testOfflineHoldsSendAndKeepsTheText`, `testReconnectShowsTheFinishedReply` |
| Phone | the sheet closes mid-stream | the turn goes on; reopening shows the result | `InboxTuneSheetTests.testSheetClosedMidStreamReopensOnTheResult` |
| Same conversation | the Mac and the phone send at once | the first composed child to take the lock wins; the other writes nothing and keeps its text with the busy sentence | `TestQueryCompose_SecondTurnInOneConversationIsBusy`, `TestTuneTurn_BusyWhenTheMacHoldsTheTurn`, `InboxTuningPanelTests.testBusySendKeepsTheText`, `InboxTuneSheetTests.testBusyKeepsTheTextAndSaysWhy` |
| Same conversation | a phone turn streams while the Mac panel is open | the Mac shows it streaming, "Answering from your iPhone…", no Retry | `InboxTuningPanelTests.testPhoneTurnShowsWhileStreaming`, `testNoRetryWhileAnotherProcessHoldsTheTurn` |
| Proposal | decided on the Mac while the phone shows it | the change republishes `tune_feed` and the Inbox records, and the phone's card shows the outcome; a racing phone press gets `inbox.act`'s `already`/changed result (first decider wins) | `TestTuneFeed_MacTurnAndDecisionRepublish`, `InboxTuneSheetTests.testDecidedOnTheMacShowsTheOutcome`, existing `TestInboxActIdempotencyMatchesTheContract` |
| `ai query` | fails before `started` (error event, exit 0) | nothing written; classified by the event's reason; the phone keeps the text | `TestTuneTurn_FailedStartWritesNothing` (both exit 0 and exit 1 stubs), `InboxTuneSheetTests.testFailedStartKeepsTheText` |
| `ai query` | fails after `started` (non-zero exit) | it wrote the error end itself (text and code); the feed shows the error row; a `save_error` line is the record's `notice` | `TestTuneTurn_ErrorAfterStartShowsInTheFeed` |
| Resend | the same `client_key` again (lost echo) | answered with the first turn, `already: true` | `TestTuneTurn_ResendWithTheSameKeyIsAnsweredWithTheFirstTurn` |
| Phone | asks for a chat that is not a Tune chat | `not_found`; nothing published | `TestTuneFeed_RefusesANonTuneConversation` |
| Grant | `chat` revoked while a sheet watches | the `tune_feed` record is dropped with the chat records | `TestTuneFeed_DroppedOnGrantRevoke` |
| Old Mac | no `inbox_tune` capability | no Tune button on the phone | `InboxTuneSheetTests.testOlderMacHidesTune` |
| Hub restart | a replacement hub spawns a second child for the same key before the first commits | the second child finds the `turn_id` under the lock, writes nothing (`turn_exists`), and the hub answers the first turn | `TestQueryCompose_ExistingTurnIdWritesNothing`, `TestTuneTurn_RestartBeforeTheFirstCommitAnswersTheFirstTurn` |
| Chat off | chat turns off (policy, engine down) while a sheet watches | `tune_feed` publishes no items; the sheet shows the chat-off state | `TestTuneFeed_NoItemsWhileChatIsOff` |
| Hub restart | the replacement hub's child times out busy on an orphan that already committed the turn | the hub re-checks the `turn_id` and answers `applied`, `already: true` | `TestTuneTurn_BusyOnAnOrphanThatCommittedIsApplied` |
| Remember | the store is full (or the line is already there, or empty) | nothing added; both clients show the recorded outcome's label, never "Remembering" | `TestQueryCompose_RememberRecordsEveryOutcome`, `TestTuneFeed_RefusedRememberShowsItsLabel`, `InboxTuningPanelTests.testRememberFullStoreLabel` |
| Grant | no `device_grant` record yet on the phone | Tune hidden | `InboxTuneSheetTests.testHiddenWithoutAGrantRecord` |
| Grant | `chat` revoked on one of two phones | that phone's actions are refused; its app hides Tune; records still reach its replica (the main chat's v1 behaviour) | `TestTuneStart_RevokedDeviceIsRefusedWhileAnotherPhoneHoldsChat` |
| Provider | runtime B (Ollama) | the turn runs draft-only, no `--tools` | `TestTuneTurn_DraftOnlyOnARuntimeBProvider` |

### Inventory entries this touches

| Entry | Verdict |
|---|---|
| `docs/inventory/workbench.md`, owner-instructions amendment (ask #522) (a): embedded chats get the slot through `ai query --owner-instructions` | **unchanged**: compose applies `withOwnerInstructions`; the Mac and the hub pass the flag |
| same, (b) (PROJ-22(b)): `remember:` appends the owner's words verbatim to the chat text, shown in the chat as a mark with **Undo** and **Open in Settings** | **extended, not changed.** The composed child runs the same Go code `instructions remember` runs, in-process, as the main-chat engine already does (`chatstore.runPrefixes`), and records the real outcome in the new `instruction_chat_outcomes` ledger. On the Mac the Tune panel shows the mark with Undo (or the refusal label) from that record. The phone gets the same mark in `tune_feed`, from the record, never from the text. `ChatRememberPayload` gains an optional `outcome` (absent = added, so the main chat is unchanged), and `RememberMarkPartView` shows the refusal sentence for any other outcome. **Verified:** the phone has no Undo for any remember mark today, the main chat included (`RememberMarkPartView`, no relay verb for `forget`). So the phone shows the mark without Undo, and Undo stays on the Mac. Task 21 documents this for both chats |
| `docs/inventory/chat.md:468`: the embedded replay names the history reads only on a chat that mounts them | **unchanged**: the Go port is pinned to the Swift cases by a shared fixture |
| CHAT-01 amendment (embedded rows written by their own `ai query --persist` turn and the `chat.*` commands) | **extended**: the composed child also takes the turn lock, runs the remember line in-process and writes the title-if-empty in its own end transaction; same process, no new writer |
| CHAT-01, chat.md:36/45 (a refused send writes nothing and the text stays; `conversation_busy` is the phone's refusal) | **extended** to a Tune send refused by the turn lock, on both devices; carried as reason `conversation_busy` on code `internal` |
| CHAT-03, CHAT-04, CHAT-05 | unchanged (CHAT-04 gains `TestChat04_TuneTurnArgvCarriesNoContent`) |
| AGENT-04 (`docs/inventory/agent-actions.md:54`) | **extended**: its Observable lists neither `inbox_tuning` nor the hub. Task 21 adds both: the Tune panel's `.actions(surface: "inbox_tuning")`, and the hub as a second caller of `ai query --tools chat --surface inbox_tuning`, by the same `providers.RunsChild` rule |
| BGAI-02 | unchanged (gains `TestBGAI02_TuneChildIsOwner`) |
| LIVE-01 | unchanged (allow-list entries, below) |
| LLMTRANSPORT-01, FILES-01, FOLDER-02, APPROVAL-01, COACH-01 | unchanged |
| v2 error codes | **unchanged**: no new code; `conversation_busy`, `turn_exists`, `not_found` and `stale_retry` are reasons on `internal` |

### Guard tests the change reads (grep done)

| Guard | Reads | Verdict |
|---|---|---|
| CHAT-01: `TestQueryPersist_EmbeddedChatTurnWritesItsRows`, `TestQueryPersist_MainChatIsRefusedAndWritesNothing` | `cmd/ai_query_persist.go` (SIGPIPE ignore and lock both compose-only) | pass unchanged |
| `TestChatSources_NoChatTablesInChangeWatch` | `ChangeTables` | unchanged and passing: no `chat_*` key is added; `KindTuneFeed` rides on `agent_actions` |
| `TestAllTablesExist`, `TestSchemaGolden`, `TestDesktopTestSchema` | the schema | extended with `instruction_chat_outcomes` (regenerated with `-update`, the add-migration skill) |
| `secure` sealer kind tests | `dataKinds` | `tune_feed` added with the Kit's `SliceKind` in the same change (the list's own rule) |
| CHAT-01: `TestEmbeddedTurn_*` | `chatstore/embedded.go` (title-if-empty added to the end transaction, only when the turn was composed) | pass; `TestEmbeddedTurn_OnlyACompletedReplyTouchesTheConversation` holds: only `complete` moves `updated_at`; the title-if-empty is written on every end of a composed turn (`TestEmbeddedTurn_EveryEndTitlesAnEmptyChat`) |
| CHAT-01: `TestEmbeddedWrites_RefusedForTheHubAndForTheMainChat`, `chat_writes.json` | `chatstore/commands.go` (`chat.delete` removes a Tune chat's lock file after commit) | pass; the hub calls neither `chat.reply.finish` nor `chat.message.append` |
| CHAT-01: `ChatPersistTimingTests.testEmbeddedPathFirstTextNoWorseThanTwentyMilliseconds` | a non-compose `--persist` start | untouched by the lock (compose-only); runs in 20b, where the Mac's arguments change |
| `ChatTablesWriteGuardTests` (Swift) | Desktop sources | the Mac adds reads only; pass |
| CHAT-03: `TestChat03_AdmitNeverExceedsTheBound` | `chatengine` | untouched; pass |
| CHAT-04: `TestChat04_*` | argv | untouched; added `TestChat04_TuneTurnArgvCarriesNoContent` |
| `TestChatRelayOps_EveryEngineOpIsRoutedOrListed`, `TestChatRelayOps_TurnParamsReachTheEngine`, `RelayChatClientTests.testRelayOpsContract` | `chatKinds()` (handlers), `relay_ops.json` | tune kinds are in `tuneKinds()`; pass |
| `ChatQuestionsContractFixtureTests`, `internal/chat/actions_contract_pin_test.go`, `AgentToolsContractTests.testInboxTuningMatchesGo` | contract blocks | Go reuses the pinned blocks; the Swift `.inboxTuning` block is kept; pass |
| `EmbeddedChatReplay` tests (Swift) | `EmbeddedChatReplay.swift` | unchanged; the new shared-fixture test is added beside them |
| LIVE-01: `TestLIVE01_ReaderList` | Go functions naming `chat_messages`/`chat_conversations` | **fails until** the new readers join `displayOnlyReadersAt` with reasons: compose's replay, floor and context reads (the turn's own history, like `ActiveChatPath`); the hub's newest-Tune, context-check and turn-id lookups; the `tune_feed` builder (display only). The title write is in `chatstore/embedded.go`, reading only the first owner line for the title. An extension, no relaxation |
| LIVE-01: `LiveSlack01GuardTests.testReaderList` (Swift) | Desktop readers | the panel's poll reads → `displayOnly` (extension) |
| `TestCodeQuestionGuard_NoGoToolReadsChatHistory` | `internal/tools`, `internal/mcp`, `internal/kb`, `db/chat_knowledge.go` | no new reader there; pass |
| AGENT-04 guards: `TestMCP_SurfaceFlagRejectsUnknown`, `cmd/inbox_tuning_surface_test.go`, `internal/tools/inbox_tuning_surface_test.go` | surfaces, binding | unchanged; added `TestTuneTurn_DraftOnlyOnARuntimeBProvider`, `TestTuneRunner_ToolTurnPassesTheRealBindingCheck` |
| BGAI-02: `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall` | the hub's imports | the runner spawns a CLI and imports no model leaf, and the hub does not import `internal/inboxtune`; pass; added `TestBGAI02_TuneChildIsOwner` |
| Hub: `TestNudgeTableCoversEveryRegisteredKind`, `TestNudgeTableMatchesTheSharedFixture` | `NudgeTable`, the shared cases | both extended in 20c together with the fixture and `ActionEffectKinds` |
| Hub: `TestAChangeMarksEveryDatabaseKind`, the chat timer tests | `kinds.go`, `ChangeTables`, `chat_wiring.go` | `tune_feed` joins the database kinds and the chat kinds; expected lists extended |
| Hub: heartbeat capability tests, `TestPhoneRefusal_UnknownKindIsAnHonestRefusal` | heartbeat, handlers | an absent `inbox_tune` keeps today's payload; pass; added `TestHeartbeat_CarriesInboxTuneCapability` |
| Kit: `KitFixtureTests` (count 45), `SliceKindTests`, `RelayPayloadTests` | kind enums | count → 49, lists gain the kinds; no assertion weakened |
| Tower interface: `make gen-interface-check`, `GoldenRoundTripTests` | `internal/tower/api` | untouched; pass |
| FOLDER-02 (`TestFolder02_*`), APPROVAL-01, COACH-01 | route tool, approval, coach | untouched; pass |
| Task 19's `testOutcomesTextSaysDismissedPerRow`, `testNextTurnCarriesTheOutcomes`, `testNextTurnReportsADismissal` (not inventory guards) | the Swift blocks | moved to Go with the same assertions |

### Review resolution

Round 1 (eca9921a8):
- **F1 (SIGPIPE).** A `--compose` child ignores SIGPIPE and finishes an orphaned turn (line 529).
- **F2 (owner instructions).** Applied by compose, appended once (line 377; argv line 513).
- **F3 (Retry).** The text is stdin `prompt`; `owner_text` only decides the owner row; the floor is defined (line 368).
- **F4 (replay).** A Go port pinned by a shared fixture (line 361).
- **F5 (lock scope).** `--compose` only (line 468).
- **F6 (flock vs lease).** Flock, with the reasons at line 494.
- **F7 (Mac running signal).** line 482.
- **F8 (cleanup).** line 435.
- **F9 (stale `running`).** line 445.
- **F10 (capability).** line 446.
- **F11 (exit status).** Judged by events, never the exit status (line 472).
- **F12 (title).** line 453.
- **F13 (lock path).** line 499.
- **F14 (timing test).** Stays in 20b; the lock does not touch a non-compose start.
- **F15 (Swift `.inboxTuning` block).** line 388.
- **P1-1, P1-2 (binding check, workspace).** line 513.
- **P1-3 (context check).** line 401.
- **P1-4 (Mac cross-process).** line 482.
- **P2-5 (ambiguous start).** line 410.
- **P2-7 (budget).** line 424.
- **P2-8 (fixture order).** line 541.
- **P2-9 (Xcode project).** line 554.

Round 2 (534d4646c):
- **N1.** SIGPIPE is ignored only under `--compose` (line 529).
- **N2.** Reason `conversation_busy` on code `internal`; no new code (line 468). The CHAT-01 extension is in the Contracts list (line 345) and in Task 21.
- **N3.** No new poll: `inbox.watch` → `feedRevision`, plus a backstop only while a foreign turn shows (line 482).
- **N4.** In-process remember, recorded and shown on both clients (see round 3, B1/B2).
- **N5.** One non-creating probe rule (line 476).
- **N6.** No push after the sheet closes is a v1 limit (line 534).
- **Codex P1-1 (sealer).** line 444.
- **Codex P1-2 (per-device revoke).** The main chat's behaviour, reused and documented (line 437).
- **Codex P1-3.** Moot: no CLI is spawned.
- **Codex P1-5 (restart before the first commit).** line 408.
- **Codex P2-6 (no `chat_*` keys).** line 430.
- **Codex P2-7 (instructions once).** line 377.
- **Codex P2-8 (replay current text).** line 361.
- **Codex P2-10 (budget steps).** line 424.
- **Codex P2-11 (steps in the Mac refresh).** line 484.
- **Codex P2-12 (stale Retry).** line 487.
- **Codex P2-13 (chat off).** line 436.

Round 3 (bcb2e94fb):
- **B1 (text dropped beside the mark).** `tune_feed` sends full parts on every message, and the remember mark comes from the recorded outcome (line 415).
- **B2 (no Undo on the Mac).** The child records the real outcome before `started`. `RememberCenter.loadOutcomes` runs after `started` and on every refresh, giving Undo for an insert and a label for a refusal (line 455, line 488).
- **Codex plan:788 (outcome lost).** The same record; the phone never infers success from the text (line 455, line 587).
- **Codex P1 (busy on a committed orphan).** The `turn_id` is re-checked on busy → `applied`, `already: true` (line 409).
- **Codex P2 (coalesced watch event).** The panel refreshes on every bump (line 484).
- **Codex P2 (busy reason dropped before `started`).** The structured error is kept and classified (line 492).
- **Codex P2 (Live Slack test).** Replaced by an own-words-accepted case; the negative stays in `TestLIVE01_LiveSlackOwnerLineOK` (line 455).
- **Codex P2 (nil grant).** Tune requires `grant?.chatAllowed == true`, on the button and the sheet's content (line 442).
- **Codex P3 (fingerprint).** Dropped: `ChangeWatch` dirties every database-backed kind; the timer keeps only the lock state (line 430).
- **Prosecutor nits.**
  - No text-parsing helper is needed: marks come from the record.
  - The test names in the failure table now match the SIGPIPE bullet.
  - "Classified by the event's reason."
  - The N2 reference is fixed.
  - Task 21 gains "no Undo on the phone (main chat and Tune)" and the `AnyChatPhone` shared-key v1 limit (line 437).
