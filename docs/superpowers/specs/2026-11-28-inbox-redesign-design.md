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

- **C1. Tune on the phone is phase 6, after the Mac Tune.** It is not cut: the owner wants the phone equal to the Mac. It comes last because it needs the unified chat engine wiring on the phone.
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
