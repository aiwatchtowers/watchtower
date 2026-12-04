# Inbox Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the Inbox work like the Workbench on the Mac and the iPhone: the Go feed groups cards (`waiting`/`today`/`earlier`) and counts per card, the Mac draws a list panel and a card pane in the Workbench's style, Home gets the H2 rows, and a Tune chat proposes Inbox changes that apply only on the owner's Approve.

**Architecture:** Go (`internal/inboxfeed`) becomes the single source of each card's `Waiting`, `Group`, brief `History` and root order. A Foundation-only list model in `WatchtowerInterface` turns the feed into list entries (groups, rows, status lines), and the Mac, the phone and Home all draw that one model. The Mac's list panel and card pane reuse row, header and status-bar pieces extracted from the Workbench. Tune is a new chat surface `inbox_tuning` whose only writes are existing `save_automation` proposals and a new AlwaysAsk `propose_inbox_route` tool.

**Tech Stack:** Go 1.26 (SQLCipher `database/sql`), tower interface codegen (`make gen-interface`), SwiftUI macOS 14 (DesignKit, GRDB), `WatchtowerInterface` (Foundation-only), `WatchtowerKit`, the iPhone app (SwiftUI iOS 17, xcodegen).

**Spec:** docs/superpowers/specs/2026-11-28-inbox-redesign-design.md

**Mockup (UI copy to ship):** docs/design/mockups/inbox-redesign/final.html. Sections 1–4 were redrawn after the spec was approved. Where they differ from spec §2, the mockup and the "Controller overrides" below win.

## Global Constraints

- All `api.Card` / `api.FeedRequest` / `api.FolderMore` / `api.RefFacts` / `api.LegacySection` changes are **additive**; `api.FeedVersion` stays `1` (`internal/tower/api/inbox.go:6`).
- After any `internal/tower/api` change: `make gen-interface` (never hand-edit `WatchtowerInterface/…/Generated/` or `internal/tower/interface_version.go`), then regenerate the goldens with `-update`.
- The set of things that wait does not change: `Σ Card.Waiting == Folder.Waiting == waitingCounts()` on every feed case (badge anti-goal).
- An approval is never approved or rejected by a swipe, and never from a row whose content the card cannot draw (the Confluence edit shows "Review the edit").
- The automatic selection (entering the Inbox, or after the selected card leaves) never marks anything read. Only the owner's click or ↑/↓ does.
- Every UI string is English and comes from the mockup, subject to `docs/guide/WRITING.md`.
- Panel width keys: `inbox.listPanelWidth` 280...480, ideal 340. `inbox.tunePanelWidth` uses the Analytics values (360...720, ideal 460). `inbox.listPanelHidden` (Bool). `inbox.earlierFolded` (Bool, default true).
- Sidebar root order: `[.home, .inbox, .targets, .workbench, .automations, .calendar]`. FOCUS is `[.catchUp]`.
- Home: `twoColumnWidth` stays 900 pt. Row 1 is 3 fr : 2 fr. The row-2 tiles have `minHeight` 150 pt.
- Brief history: 30 days per page. The phone gets `inbox_brief_day-<date>` records for the last **7** days only.
- Tests never wait on wall-clock time (fixed `Now`, fake clocks, `synctest`). A test that spawns a process reaps its process group in `t.Cleanup`.
- Public repo: placeholders only (`acme`, `colleague A`, `example.com`). No live ids.
- Inner loop only per task. The full gate (`make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`, `scripts/leak-check.sh`, `make mobile-test` for phone phases) runs once per phase and once before the PR. Swift lint is `make lint-swift`; `make lint-diff` checks Go only.

## Controller overrides (owner, after spec approval; amend spec §2 to match)

These override the following spec lines:
- §2 lines 127–128 (List header, All ▾): the list header uses the Workbench switcher pattern **"Inbox ⌄"** plus the current filter name ("All", "Needs approval", a folder title), with **"+"** on the right (New Automation). The menu holds All, Needs approval, Waiting for me, the owner folders with counts, New Folder…, Learned Rules, Assistant Profile (and Show Hidden Folders, INBOX-05).
- §2 line 132 (Groups): **"Waiting for you (N)"** is drawn as the Workbench's ask stack. TODAY is drawn as session rows. EARLIER is the fold button **"Earlier ▸ N"**, styled like the sessions panel's "Outside the app ▸ N closed".
- §2 lines 133–147 (Row; "Rows carry no buttons"):
  - A waiting row is an ask row. It has a kind icon, the title with grey meta (source · age), and a second line with a coloured action link ("Approve or reject", "Reply", "Review the edit", "Done") followed by context.
  - The **selected** waiting row shows inline buttons (Approve / Reject / Discuss… / Dismiss, per kind), as the Workbench's first ask does.
  - Approval rows that need their content seen show "Review the edit" and no inline Approve.
  - A TODAY row is a session row: dot, larger title, coloured status line, description, and a trailing history link ("▸ 30 days", "▸ 6 nights").
- §2 lines 149–151 (Card pane header; brief "‹ previous day and History ▾"), with the owner's final word "build it on the Workbench's layout" (the mockup's buttons are approximate):
  - The header **reuses the Workbench session view's real components** (Task 8): list toggle, title, segment tabs (Card | Automation, or Today | History | Automation for the brief), then the icon row on the right: Tune, ⋯, Go to… ⌘K.
  - Under the header is a **status bar** in the session strip's style: dot, the status breadcrumb (the brief adds "‹ Fri 27"), then bordered strip buttons on the right with the primary last (e.g. Discuss in Chat · Reject · Approve). A secondary toggle-like action is the "Hand to Watchman" pill.
  - The card pane and Tune sit on the session view's dark surface (`.detailBackground()`).
- D12's "coloured status line, one description line" still holds for TODAY rows and the phone.

## Decisions this plan makes where the spec is silent

- **P1. What "All" lists** (owner call — listed in the review ask). All lists the cards of the root and Needs approval, plus every waiting card of every shown owner folder. Today and Earlier come from the root only. So the waiting group always equals the badge, and folders still declutter.
- **P2. "Waiting for me" filter.** It is not a folder. It filters to the cards whose `automation.builtinID == "waiting-for-me"`, plus the Messages stand-in card (`legacy.kind == .messages`).
- **P3. Waiting rows are per waiting ref row.** An artifact card with `Waiting = N > 0` and ref rows becomes N waiting entries, one per open waiting ref row (Waiting for me's "Colleague A · #release-acme" rows). This keeps the "Waiting for you (N)" count equal to `Σ Card.Waiting`. Go adds the row's own words to `RefFacts` (`Title`, `Subtitle`) so clients need not parse blocks. Selecting such an entry opens its card in the pane with that row highlighted. On the phone it pushes the existing `InboxRoute.row(cardID:row:)`.
- **P3a. A Waiting for me card shows at most 5 thread rows** in the Waiting group, then a fold row "▸ N more threads" in the sessions-panel fold style (`PanelFoldButton`). It expands in place, and its state is remembered per card like Earlier's (`inbox.expandedThreadFolds`, a set of card ids in UserDefaults; a card that leaves the feed drops out of the set). The group header count stays `Σ Card.Waiting`, folded or not. The Mac and the phone do the same.
- **P3b. A thread row's actions act on that row only.** Reply, Snooze, Done and Dismiss on an exploded row send `inbox.act` with `verb: .ref` and the row's `ref_kind`/`ref_id` (`RefVerb.resolve` / `.dismiss` / `.snooze`, through `InboxRefRowModel.request`). They never send the card's own `done`/`dismiss` (closeOutput).
- **P4. Order inside the waiting group across folders.** Approvals (`approval != nil` or `approval_native`) come first, then reminders, then the rest. Feed order is kept within each rank (a stable partition, not a re-sort).
- **P5. Watchman's "▸ 6 nights"** opens the journal pane's existing nights list (`WatchmanJournalView`). There is no Go history for Watchman.
- **P6. Legacy list cards** (owner call — listed in the review ask) (Track my threads, Idea finder, Messages) open in the card pane as their item list (today's `InboxListRow` + `InboxRowActionsView`). An item opens its item pane inside the card pane with "‹ <card title>". The separate legacy split column is gone.
- **P7. Brief count.** The briefing term of `legacyCounts` counts 1 only while the latest briefing's `date` equals today (owner zone, `FeedRequest.TZ`) and it is unread. This follows spec §1 Counts and C2 rather than the Guard-tests line "the briefing no longer counts".
- **P8. `inbox_tuning` is not DirectApply, and it is no trust place.** Every write on it is an `agent_actions` proposal (FOLDER-02).
- **P9. The Automation segment** (owner call — listed in the review ask) draws the card's automation through `AutomationCardView` / `BuiltinAutomationCard`, with "Open in Automations". With no automation behind the card, the segment is not shown.

## Review Focus

1. **A card whose `Stamp` is in the future or unparseable.** Go must group it `today` when the date is today and `earlier` otherwise, never drop it. An empty `stamp` groups `earlier`. Test: feed case `group_future_and_blank_stamp` (Task 1).
2. **The owner's zone crosses midnight while the Mac is open.** The Mac sends `TZ` on every read and re-reads the feed on the day change (the existing midnight refresh). A card must move from Today to Earlier without a relaunch. Test: `InboxListModelTests.testDayChangeMovesTodayToEarlier` (Task 6).
3. **A hidden owner folder with a waiting card.** That card is not in All, and it is not in the badge (`InboxFolderTree.shown`). They must agree. Test: `InboxListModelTests.testHiddenFolderWaitingLeavesAllAndBadge` (Task 6).
4. **Removed rows, before and after a selection.** A Waiting for me row closed elsewhere while it is selected shows "This card is gone", and the selection does not jump. A row closed elsewhere before any selection never leaves an empty selected state. Test: `InboxCardPaneTests.testExplodedRowGoneKeepsSelection` (Task 10).
5. **A brief History page boundary.** `HistoryBefore` equal to a day that has a record must not repeat that day, and a page ending exactly at the oldest day gives no "Older…". Test: `TestLegacy_HistoryBeforePagesWithoutRepeat` (Task 3).

---

## Phase 1 — Feed truth (Go) and the shared list model

### Task 1: `Card.Waiting`, `Card.Group`, `FeedRequest.TZ`, root order

**Depends on:** none

**Files:**
- Modify: `internal/tower/api/inbox.go`. Add `FeedRequest.TZ`, `Card.Waiting`, `Card.Group`, and the `CardGroup` enum. Rewrite the `FeedRequest` doc ("carries no time zone" is no longer true).
- Modify: `internal/inboxfeed/build.go` (`Options.TZ` is resolved into `Now`'s location in `Build`), `internal/inboxfeed/register.go:21-24` (pass `req.TZ`), `internal/inboxfeed/cards.go` (`artifactCard`, `noticeCard`, `cards()` order), `internal/inboxfeed/approvals.go` (approval cards' `Waiting`), `internal/inboxfeed/legacy.go` (`legacyCard` → `Waiting 0`).
- Create: `internal/inboxfeed/groups.go` (group + order helpers), `internal/inboxfeed/groups_test.go`.
- Modify: `internal/inboxfeed/testdata/inbox_feed_cases.json` (new cases, `-update`), `internal/tower/api/testdata/Feed.json`, `FeedRequest.json`.
- Generated: `make gen-interface`.

**Interfaces:**
- Produces (Go):
  - `type CardGroup string` with `GroupWaiting = "waiting"`, `GroupToday = "today"`, `GroupEarlier = "earlier"`, and `EnumValues()`.
  - `Card.Waiting int \`json:"waiting"\`` and `Card.Group CardGroup \`json:"group"\``.
  - `FeedRequest.TZ string \`json:"tz,omitempty"\`` (an IANA name; "" or unknown = the tower's zone).
  - `inboxfeed.Options.TZ string`.
  - `func cardGroup(c api.Card, startOfToday, startOfTomorrow time.Time) api.CardGroup`.
  - `func sortRoot(cards []api.Card)`: stable, key `(groupRank, waitingKindRank, Stamp desc)`. `waitingKindRank` is approval 0, reminder 1, other 2.
- Produces (Swift, generated): `Card.waiting: Int`, `Card.group: CardGroup` (`.waiting/.today/.earlier/.unknown`), `FeedRequest.tz: String?`.

- [ ] **Step 1: Write the failing tests** in `groups_test.go`:

```go
func TestFeed_CardWaitingSumsToFolderWaiting(t *testing.T) {
	for _, c := range loadCases(t) { // every case, Folder nil and Limit 0 only
		feed := buildCase(t, c, api.FeedRequest{})
		sum := map[int64]int{}
		for _, card := range feed.Cards { sum[card.FolderID] += card.Waiting }
		for _, f := range feed.Folders {
			if sum[f.ID] != f.Waiting { t.Errorf("%s folder %d: Σ card.waiting %d, folder.waiting %d", c.Name, f.ID, sum[f.ID], f.Waiting) }
		}
	}
}
func TestFeed_GroupIsWaitingTodayEarlier(t *testing.T)      // approval→waiting(1); due reminder→waiting(1); WFM with 2 waiting rows→waiting(2); unread plain artifact today→today(0); brief→today(0); idea finder→today/earlier(0); notice→Waiting 0
func TestFeed_GroupFollowsTZ(t *testing.T)                 // stamp 2026-11-15T23:30:00Z, now 2026-11-16T09:00:00Z: TZ "Asia/Tokyo"→today, "America/Los_Angeles"→earlier
func TestFeed_UnknownTZFallsBackToTheTowerZone(t *testing.T) // TZ "Mars/Base" → same feed as TZ ""
func TestFeed_RootOrderGroupThenKindThenStamp(t *testing.T) // tree without Needs approval: [a1 approval, r1 reminder, o-WFM, o-today-new, o-today-old, o-earlier]
```

  Add feed cases `group-no-tz` (spec failure table: a card at 23:50 tower-local with no `tz` groups `today`, nothing hidden) and `group_future_and_blank_stamp` (Review Focus 1).

- [ ] **Step 2: Run** `go test ./internal/inboxfeed -run 'TestFeed_'`. Expected: FAIL (`card.Waiting undefined`).
- [ ] **Step 3: Implement.**
  - Add the api fields.
  - In `Build`, set `o.Now = o.Now.In(loc)` when `time.LoadLocation(o.TZ)` succeeds; otherwise keep `o.Now`'s location.
  - `artifactCard`: `Waiting = waitingRows(refs, waits)`.
  - Approval cards: `Waiting = 1` exactly for the rows of `s.needs.Open` (actions and due reminders), 0 for settled rows.
  - Every other card: 0.
  - Set `Group` for every card in `compose` after `cards()`.
  - Replace the root's `pinned`/`timed` split in `cards()` with `sortRoot`. Sort owner folders by `(groupRank, Stamp desc)`. Needs approval keeps `approvalCards` order (`TestNeedsApproval_MixedOrderMatchesSwift` must pass unchanged).
  - `Pinned` stays as it is (now redundant, but still on the wire).
- [ ] **Step 4: Run** `go test ./internal/inboxfeed -run 'TestFeed_|TestInboxFeedCases' -update`, review the JSON diff (only `waiting`/`group` fields and root/owner-folder order may change), then `go test ./internal/inboxfeed`. Then `go test ./internal/tower/... -run Golden -update`, `make gen-interface`, `go test ./internal/hub/slices/sources -run TestInboxSource_RecordsMatchTheGoGolden -update`. Expected: PASS.
- [ ] **Step 5: Guards.**
  - `go test ./internal/inboxfeed ./internal/hub/slices/sources ./internal/tower/...`, `make lint-diff`, `make gen-interface-check`, `make interface-test`.
  - `make test-swift FILTER='ActionStrip|Inbox|SidebarCounts|NotificationRoute|HomeLink|IdeaNavigation|NoOwnerEmptyState|ChatStoresAsyncWrite'` (these read `inbox_feed_cases.json` through `FeedCaseTransport`). Fix expectations only where the root order changed by design.
  - Must stay green: `TestApproval01_*`, `TestStrip01..03_*`, `TestNeedsApproval_*`.
- [ ] **Step 6: Commit** `feat(inboxfeed): per-card waiting and group, client zone, one root order (#2427)`.

### Task 2: Ref row words on `RefFacts`

**Depends on:** Task 1

**Files:**
- Modify: `internal/tower/api/inbox.go` (`RefFacts.Title`, `RefFacts.Subtitle`), `internal/inboxfeed/counts.go` (`refsOf` gains a sibling `rowTexts`), `internal/inboxfeed/reffacts.go` (fill them).
- Test: `internal/inboxfeed/reffacts_test.go`. Regenerate the goldens.

**Interfaces:**
- Produces: `RefFacts.Title string \`json:"title"\``, `RefFacts.Subtitle string \`json:"subtitle"\``. These are the list row's own `title`/`subtitle` from the block document; "" for the Messages card's items.
- Produces: `func rowTexts(blocksJSON string) map[ref]rowText` with `type rowText struct{ Title, Subtitle string }`. The first row wins for a ref listed twice.

- [ ] **Step 1: Failing test** `TestRefFacts_CarryTheRowsTitleAndSubtitle`. A WFM document with rows `{title:"Colleague A · #release-acme", subtitle:"Can you look at the release review?", ref:{kind:"inbox_item",id:1}}`. Assert `card.RefFacts[0].Title == "Colleague A · #release-acme"` and `.Subtitle == "Can you look at the release review?"`. An unreadable document has no RefFacts (unchanged).
- [ ] **Step 2: Run** `go test ./internal/inboxfeed -run TestRefFacts_`. Expected: FAIL.
- [ ] **Step 3: Implement** `rowTexts` and use it in `artifactCard`.
- [ ] **Step 4: Run** `-update` on the feed cases, `make gen-interface`, the goldens, then `go test ./internal/inboxfeed ./internal/hub/slices/sources ./internal/tower/...`, `make interface-test`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(inboxfeed): ref facts carry the row's own title and subtitle (#2427)`.

### Task 3: Brief history — today-only root card, `History`, `HistoryBefore`

**Depends on:** Task 1

**Files:**
- Modify: `internal/tower/api/inbox.go` (`LegacySection.History`, `BriefDay`, `FeedRequest.HistoryBefore`), `internal/inboxfeed/legacy.go` (`rootDays`, `readDays`, `dayCard`, `legacyCards`), `internal/inboxfeed/build.go` (`Options.HistoryBefore`), `internal/inboxfeed/register.go`, `internal/inboxfeed/counts.go:107-108` (P7).
- Test: `internal/inboxfeed/legacy_test.go`, feed cases.

**Interfaces:**
- Produces:
  - `type BriefDay struct { Date string \`json:"date"\`; Stamp string \`json:"stamp"\`; Unread bool \`json:"unread"\`; Title string \`json:"title"\` }`. `Title` is a one-line summary: "N meetings · M urgent". With no plan items or attention it is "Your day".
  - `LegacySection.History []BriefDay \`json:"history"\``: on the root brief card only, newest first, at most 30, never including the root card's own date. Every other card gets `[]`.
  - `FeedRequest.HistoryBefore string \`json:"history_before,omitempty"\`` ("2006-01-02"): the next page holds days strictly before it.
  - `LegacySection.HistoryMore bool \`json:"history_more"\``: an older page exists ("Older…").
- `rootDays()` returns at most one day: today's (or today's placeholder), else the newest. `openDay` is still listed as before (`TestLegacy_OpenDayListedOnlyWithARecord`).

- [ ] **Step 1: Failing tests.**
  - Rewrite `TestLegacy_MorningBriefPerDateUnderTheUnreadRule` as `TestLegacy_MorningBriefTodayOnlyWithHistory`. Seed briefings on 11-14 (unread), 11-15 (unread), 11-16 (read); `now` is 11-16. Assert exactly one root brief card, `brief-2026-11-16`. Its `History` dates are `["2026-11-15","2026-11-14"]` with `Unread` `[true,true]`. Root `Folder.Count` takes no term for the past unread days.
  - `TestLegacy_NewestDayWhenTodayHasNone`: briefings 11-14 and 11-15, `now` 11-16, no today placeholder (the feature is off) → the root card is `brief-2026-11-15`.
  - `TestLegacy_HistoryUnparseableTime`: a briefing with `created_at = 'garbage'` and no plan → its `BriefDay.Stamp == "2026-11-14T00:00:00Z"` for TZ UTC (the date at 00:00 local, converted to UTC), never `1970-01-01T00:00:00Z`. Fix `legacy.go:162`.
  - `TestLegacy_HistoryBeforePagesWithoutRepeat` (Review Focus 5): 35 days of briefings. Page 1 has 30 and `HistoryMore` true. `HistoryBefore` = page 1's last date gives the remaining 4, `HistoryMore` false, and no date repeats.
  - Feed case `brief_counts_today_only` (P7): an unread briefing dated yesterday is the latest → root `count` has no briefing term. An unread briefing dated today → +1.
- [ ] **Step 2: Run** `go test ./internal/inboxfeed -run 'TestLegacy_'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
  - `readDays` gains a `before string` parameter (`WHERE date < ?` when set) and reads `dayPage + 1` rows to know `HistoryMore`.
  - `day.Stamp` with nothing parseable = `time.Date(y,m,d,0,0,0,0,now.Location())`.
  - In `legacyCounts`, the briefing query compares `date = ?` (today).
- [ ] **Step 4: Run** feed cases `-update` (review: only the past day cards leave and `history` appears), `make gen-interface`, the goldens, then `go test ./internal/inboxfeed ./internal/hub/slices/sources ./internal/tower/...`, `make interface-test`, `make lint-diff`. Expected: PASS. Guard: `TestStrip02_OpeningTheDayCardMarksTheBriefingRead` stays green.
- [ ] **Step 5: Commit** `feat(inboxfeed): one brief card per day with its history (#2427)`.

### Task 4: Limit tiers, `EarlierLimit`, `More.Group`

**Depends on:** Task 1

**Files:**
- Modify: `internal/inboxfeed/limit.go` (whole `Limit`), `internal/inboxfeed/build.go:91-98` (call site, `Options.EarlierLimit`), `internal/tower/api/inbox.go` (`FeedRequest.EarlierLimit`, `FolderMore.Group`, `FolderMore.Waiting`), `register.go`.
- Create: `internal/inboxfeed/limit_test.go`.

**Interfaces:**
- Produces:
  - `func Limit(cards []api.Card, n int) (kept []api.Card, more []api.FolderMore)`. The `approvalsFolder` parameter goes. Tiers: 0 `Waiting > 0`, 1 `today`, 2 `earlier`; within a tier `Stamp` desc.
  - `func FoldEarlier(cards []api.Card, n int) (kept []api.Card, more []api.FolderMore)`: cuts `earlier` cards past `n` (n ≤ 0 = no cap).
  - `FolderMore.Group string \`json:"group,omitempty"\`` ("" = the Limit cut, "earlier" = the fold). `FolderMore.Waiting int \`json:"waiting,omitempty"\`` = `Σ Card.Waiting` of the cut cards (rows, not cards), so it is in the badge's unit.
  - `FeedRequest.EarlierLimit int \`json:"earlier_limit,omitempty"\``.

- [ ] **Step 1: Failing tests** in `limit_test.go`:

```go
func TestLimit_WaitingNeverCutBeforeOthers(t *testing.T) // 310 waiting + 5 today, n=300 → kept = newest 300 waiting, 0 today; more[root] = {Count:15, Waiting:10}
func TestLimit_MoreWaitingCountsRows(t *testing.T)    // a cut WFM card with Waiting 3 + a cut approval → more.Waiting == 4; Σ kept Card.Waiting + Σ more.Waiting == Σ Folder.Waiting
func TestLimit_TodayBeforeEarlier(t *testing.T)          // 2 today + 3 earlier, n=3 → both today + newest earlier kept
func TestLimit_KeptKeepListOrder(t *testing.T)           // kept cards keep their input order
func TestFoldEarlier_CutsOnlyEarlier(t *testing.T)       // n=1 → one earlier kept, more = [{FolderID:root, Count:2, Group:"earlier"}]; waiting/today never cut
```

  Rewrite the `limit_keeps_approvals_and_waiting_first` and `limit_keeps_needs_approval_first` feed cases' expectations with `-update` and review them.
- [ ] **Step 2: Run** `go test ./internal/inboxfeed -run 'TestLimit_|TestFoldEarlier_'`. Expected: FAIL.
- [ ] **Step 3: Implement.** In `compose`, apply `FoldEarlier` first (when `EarlierLimit > 0`), then `Limit`. Delete `isApprovalEntry` if nothing else uses it (grep first).
- [ ] **Step 4: Run** `go test ./internal/inboxfeed ./internal/hub/slices/sources`, `make gen-interface`, goldens `-update`, `make interface-test`, `make lint-diff`. Expected: PASS. Guard: `TestInboxSource_LimitAndClipOnThePhone`.
- [ ] **Step 5: Commit** `feat(inboxfeed): limit tiers waiting/today/earlier and the earlier fold (#2427)`.

### Task 5: Hub projection — `inbox_brief_day` records for the last 7 days

**Depends on:** Task 3, Task 4

**Files:**
- Modify: `internal/hub/slices/kinds.go` (`KindInboxBriefDay Kind = "inbox_brief_day"`, add it to the kinds list next to `KindInboxCard`), `internal/hub/slices/sources/inbox.go` (a third kind source), `internal/hub/slices/sources/registry.go:155` (change tables → also the new kind), `internal/hub/actions/handlers/nudge.go:56`.
- Modify: `internal/inboxfeed/build.go`: `func BriefDays(ctx context.Context, d *db.DB, now time.Time, n int) ([]api.Card, error)` returns the full day cards (same shape as `dayCard`) of the last `n` dates, newest first.
- Modify (Kit): `WatchtowerKit/Sources/WatchtowerSync/Sync/SliceRecord.swift` (`case inboxBriefDay = "inbox_brief_day"`), `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionEffectKinds.swift:42` (`"inbox_act"` adds `"inbox_brief_day"`).
- Test: `internal/hub/slices/sources/inbox_test.go`, the Kit's `SliceRecord` tests.

**Interfaces:**
- Produces: `InboxBriefDays func(ctx context.Context, now time.Time, n int) ([]api.Card, error)`, a field on the registry config next to `InboxFeed`. Its wiring sits in `registry.go:259`.
- Produces: record `inbox_brief_day-<YYYY-MM-DD>`, payload = the day `api.Card` clipped like the feed (`Clip`), checked against `inboxRecordBudget`.
- Constant: `PhoneBriefDays = 7`.

- [ ] **Step 1: Failing tests.**
  - `TestInboxSource_BriefDaysLastSevenOnly`: 9 days of briefings, a fake `now`. Exactly 7 records with ids = the 7 newest dates. Advance the fake clock one day and add a briefing → the oldest id leaves and the new date arrives.
  - `TestInboxSource_BriefCardsCarryWaitingGroupHistory`: an `inbox_card-brief-<today>` record decodes with `group == "today"`, `waiting == 0` and `legacy.history` length ≤ 30.
  - `TestInboxSource_PolicyWorkbenchOnlyPublishesNoInboxKinds` is extended to the new kind.
- [ ] **Step 2: Run** `go test ./internal/hub/slices/sources -run 'TestInboxSource_'`. Expected: FAIL.
- [ ] **Step 3: Implement** the kind source (shares `inboxFeedCache.now`, builds outside any write transaction, and a failed build keeps the last records as the other kinds do). Wire `BriefDays` in the daemon's hub registry construction (grep `InboxFeed:` in `cmd/`).
- [ ] **Step 4: Run**
  - `go test ./internal/hub/... ./internal/inboxfeed`, `go test ./cmd/... -run 'Hub|Inbox'`, `make lint-diff`.
  - `make kit-test FILTER='SliceRecord|ActionEffectKinds|Replica'`, `make lint-swift`. Expected: PASS.
  - Guards: `TestInboxSource_RecordsMatchTheGoGolden`, `TestInboxSource_EveryRecordUnder900KB` (extended to the new kind).
- [ ] **Step 5: Commit** `feat(hub): last seven brief days as inbox_brief_day records (#2427)`.

### Task 6: Shared list model in `WatchtowerInterface`

**Depends on:** Task 1, Task 2, Task 3, Task 4

**Files:**
- Create: `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxListModel.swift`, `InboxListEntry.swift` (row words, tone, next step), `InboxListFilter.swift`.
- Modify: `InboxFolderModel.swift`. `groups` reads `card.group`. Delete `waitsOnTheOwner`. The section title for `.waiting` becomes `TowerText.waitingForYou` ("Waiting for you"; delete `needsYourDecision` if nothing else uses it).
- Modify: `InboxRootModel.swift` (`countBadge` doc: kept only for the All ⌄ menu's secondary numbers), `TowerText` (new strings).
- Test: create `WatchtowerInterface/Tests/WatchtowerInterfaceTests/Inbox/InboxListModelTests.swift`. Modify `InboxFolderModelTests.swift`, `InboxRootModelTests.swift`, `TowerTextInboxTests.swift`.

**Interfaces (produces, all `public`, `Equatable, Sendable`):**

```swift
public enum InboxListFilter: Hashable, Sendable { case all, needsApproval, waitingForMe, folder(Int64) }
public enum InboxTone: Sendable { case amber, blue, purple, green, teal, pink, tertiary }   // D10 hues
public struct InboxListEntry: Identifiable {
    public enum Style: Sendable { case ask, session }        // waiting rows = .ask, the rest = .session
    public enum Dot: Sendable { case waiting, unread, read }
    public let id: String          // card id, or "<card id>#<ref kind>:<ref id>" for an exploded row (P3)
    public let cardID: String
    public let refKey: String?     // InboxRefRowModel.key of an exploded row
    public let style: Style
    public let dot: Dot
    public let symbol: String      // SF Symbol: checkmark.circle (approval), quote.bubble (reply), clock (reminder), sun.max (brief), eye (watchman), sparkles (ideas), else the automation's icon or "bolt"
    public let tint: InboxTone
    public let title: String
    public let meta: String        // ask rows: "agent · 12 min", "Slack · 25 min"; session rows: the time
    public let nextStep: String?   // ask rows: "Approve or reject" | "Reply" | "Review the edit" | "Done"
    public let status: String?     // session rows: "Daily brief", "Journal · 1 unsure", "Read"
    public let statusTone: InboxTone
    public let detail: String      // the description / context line
    public let historyLink: String? // "30 days", "6 nights", nil
    public let canDecideInline: Bool // false for an approval whose content must be seen (edit_confluence_page) and for every non-approval
    public func refRequest(_ verb: RefVerb, requestID: String, until: String? = nil) -> ActRequest?   // exploded rows only: InboxRefRowModel.request on the row's ref (P3b)
}
public struct InboxThreadFold: Equatable, Sendable { public let cardID: String; public let hidden: Int }   // drawn after the card's 5th thread row
public struct InboxListGroup { public let group: CardGroup; public let title: String; public let count: Int; public let entries: [InboxListEntry]; public let folds: [InboxThreadFold] }
public struct InboxListModel {
    public let filter: InboxListFilter
    public let title: String               // "All", "Needs approval", "Waiting for me", a folder title
    public let groups: [InboxListGroup]    // waiting, today, earlier; an empty one left out
    // init takes `expanding: Set<String> = []`: the Waiting for me cards whose "▸ N more threads" fold is open (P3a)
    public let waitingMoreLine: String?    // "N more waiting — open on the Mac" from FolderMore.waiting (phone)
    public init(feed: Feed, filter: InboxListFilter, platform: Platform, hidden: InboxHiddenRows, now: Date, timeZone: TimeZone = .current)
}
```

  Entry words follow the mockup:
  - Approvals: `title` = the approval title; `meta` = "<proposer> · <age>"; `nextStep` = "Approve or reject" ("Review the edit" when `!canDecideInline`); `detail` = the reason.
  - Exploded rows: `title` = `RefFacts.title`; `meta` = "<Slack|Gmail|…> · <age>"; `nextStep` = "Reply" when `facts.reply`, else "Done"; `detail` = `RefFacts.subtitle`.
  - Reminders: `nextStep` "Done", `detail` "reminder", `meta` "today 4:00 PM".
  - Brief: status "Daily brief" (blue), `detail` = `BriefDay`-style summary, `historyLink` "\(min(30, history.count)) days".
  - Watchman: status "Journal · N unsure" (purple), `historyLink` "N nights".
  - A read card: status "Read" (tertiary).
  - The fixed copy is the mockup's; `TowerText` holds it.

- [ ] **Step 1: Failing tests** in `InboxListModelTests` (XCTest, `InboxFixtures`):
  - `testAllListsRootApprovalsAndEveryWaitingCard` (P1): an owner folder's non-waiting card is absent from All; its waiting card is in the waiting group.
  - `testWaitingCountEqualsBadge`: `groups.first { $0.group == .waiting }!.count == InboxRootModel(feed:platform:).badge` on a WFM card with 2 waiting rows, 1 approval and 1 reminder → 4.
  - `testExplodedRowsOnePerWaitingRef` (P3): ids `o1#inbox_item:7`, `o1#inbox_item:8`; titles from `RefFacts.title`.
  - `testWaitingOrderApprovalsRemindersRest` (P4).
  - `testFilterWaitingForMe` (P2), `testFilterFolderNarrows`, `testFilterNeedsApproval`.
  - `testConfluenceEditHasNoInlineDecision`: tool `edit_confluence_page` → `canDecideInline == false`, `nextStep == "Review the edit"`.
  - `testDotWaitingStaysAmberWhenRead`: a waiting card with `unread=false` → `.waiting`.
  - `testDayChangeMovesTodayToEarlier` (Review Focus 2): the same feed rebuilt by Go with the next day's `group` moves the entry; the model never derives the group itself.
  - `testHiddenFolderWaitingLeavesAllAndBadge` (Review Focus 3).
  - `testWaitingForMeShowsFiveThreadsThenFold` (P3a): a WFM card with Waiting 8 → 5 thread entries, then `InboxListGroup.folds == [InboxThreadFold(cardID: "o1", hidden: 3)]` ("▸ 3 more threads"); after `expanding: ["o1"]`, all 8 entries show. The group `count` is 8 both times.
  - `testThreadRowRequestsTargetTheRefRow` (P3b): `entry.refRequest(.resolve, requestID:)` has `verb == .ref`, `params.refKind == .inboxItem` and the row's `refID`; no entry of an exploded row yields a card-level `.done`/`.dismiss` request.
  - `testWaitingMoreLineFromFolderMore`: `FolderMore(folderID: root, count: 15, waiting: 10)` → "10 more waiting — open on the Mac".
  - In `InboxFolderModelTests`, replace `testTodayEarlierFollowsTheClientZone` with `testSectionsReadCardGroup` (sections follow `card.group`, not the stamp). Add `testUnpinnedArtifactWithWaitingRowsIsWaiting` (the case `waitsOnTheOwner` missed).
- [ ] **Step 2: Run** `make interface-test FILTER='InboxListModelTests|InboxFolderModelTests'`. Expected: FAIL.
- [ ] **Step 3: Implement** the types above.
- [ ] **Step 4: Run** `make interface-test FILTER='Inbox|TowerText'`, `make kit-test FILTER=Inbox`, `make lint-swift`. Expected: PASS. Guard: `GoldenRoundTripTests` (`make interface-test`).
- [ ] **Step 5: Commit** `feat(interface): one Inbox list model for the Mac, the phone and Home (#2427)`.

**Phase 1 gate (controller):** `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`, `scripts/leak-check.sh`.

---

## Phase 2 — Mac list panel and card pane (parallel lane A)

Every Phase 2 brief carries `docs/review/review-rules.md` "Swift / Desktop conventions" and `docs/design/desktop-style-guide.md`. The implementer runs `make desktop-shots DESKTOP_SHOTS=<dir>` on the touched screens before hand-back.

### Task 7: Extract the sessions panel's row pieces

**Depends on:** none (Workbench only); Phase 2 starts after Phase 1

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Shared/PanelRows/PanelAskRow.swift`, built from the label of `OwnerAskStackRow.openButton` (`Views/Workbench/Asks/OwnerAskStackSection.swift:166-196`) plus its inline actions slot (`OwnerAskQuickActions` placement, `.padding(.leading, 34)`).
- Create: `PanelSessionRow.swift`, built from `TerminalSessionRow`'s dot column, title, details line and trailing slot (`Views/Workbench/TerminalSessionRow.swift`, `dotColumn = 16`).
- Create: `PanelFoldButton.swift`, built from `OwnerAskClosedButton`'s look (`.kitQuiet`, `.caption2`, secondary): "Earlier ▸ N".
- Modify: `OwnerAskStackSection.swift`, `TerminalSessionRow.swift`, `OwnerAskClosedList.swift` to use them. There must be no visual change.
- Test: `WatchtowerDesktop/Tests/PanelRowsTests.swift`, plus the existing Workbench DesignShots.

**Interfaces (produces):**

```swift
struct PanelAskRow<Actions: View>: View {
    init(symbol: String, symbolTint: Color, title: String, meta: String, nextStep: String, nextStepTint: Color,
         context: String, isSelected: Bool, open: @escaping () -> Void, @ViewBuilder actions: () -> Actions)
}
struct PanelSessionRow<Trailing: View>: View {
    init(dot: PanelDot, title: String, status: String?, statusSymbol: String?, statusTint: Color,
         detail: String?, isSelected: Bool, @ViewBuilder trailing: () -> Trailing)
}
enum PanelDot { case filled(Color), hollow }
struct PanelFoldButton: View { init(title: String, count: Int, isFolded: Bool, toggle: @escaping () -> Void) }
```

- [ ] **Step 1: Failing test** `PanelRowsTests`. Each piece renders its texts (host it in `NSHostingView` and read the accessibility labels, as the repo's view tests do). `PanelAskRow` hides `actions` when `isSelected == false`.
- [ ] **Step 2: Run** `make test-swift FILTER=PanelRowsTests`. Expected: FAIL.
- [ ] **Step 3: Implement**, then switch the three Workbench views over.
- [ ] **Step 4: Run**
  - `make test-swift FILTER='PanelRowsTests|OwnerAsk|TerminalSessionRow|SessionsPanel|WorkbenchSessionsPanel|DesignShots'` and `make lint-swift`. Expected: PASS.
  - The workbench DesignShots must be pixel-equal. If a shot moved, the extraction changed the look: fix the extraction, not the shot.
- [ ] **Step 5: Commit** `refactor(desktop): share the sessions panel's ask row, session row and fold (#2427)`.

### Task 8: Extract the Workbench session view's header and status-bar components into DesignKit

**Depends on:** none (Workbench only); runs before Task 10

Owner: "build it on the Workbench's layout". The card pane must use the session view's real components, not look-alikes. What DesignKit already holds is used as is:
- `.kitIcon(isOn:)` (`DesignKit/KitButtonStyles.swift:133`), used by the header's analytics/split/⋯ (`WorkbenchHeaderControls.swift:120-230`);
- `SegmentedToggleStyle` + `.segmentCapsule()` (`DesignKit/SegmentedToggleStyle.swift`, `KitSegmentedPicker.swift:95`), used by the header tabs and the strip's Terminal / Report / Review;
- `.kitSecondary`, the "Hand to Watchman" pill (`WatchmanArmControl.swift:244-262`);
- `.detailBackground()` (`DesignKit/Surface.swift:47`), the session view's dark working surface.

What is Workbench-only today, and moves:
- **`KitGoToButton`**: the magnifying glass + "Go to…" + "⌘K" button inlined in `WorkbenchTitleRow` (`Views/Workbench/WorkbenchesView.swift:402-413`, `.borderless`, `.fixedSize()`).
- **`KitStripToggle`**: a `Toggle` + `SegmentedToggleStyle(showsIcon:isHovered:onHover:)` + `.segmentCapsule()` with its own hover state, the pattern `WorkbenchSessionStrip.viewToggle`/`segmentStyle` (`WorkbenchSessionStrip.swift:101-127`) and `WorkbenchHeaderControls`' tabs (lines 98, 110) each repeat.
- **`KitSegmentTabs<Value>`**: a row of `KitStripToggle` acting as one exclusive picker, the header's `Session | Board | Files` look. The Inbox's Card | Automation and Today | History | Automation use it.
- **`KitPaneHeader<Leading, Center, Trailing>`**: the title row's layout (`WorkbenchTitleRow`: `HStack(spacing: Spacing.cozy)`, `.padding(.horizontal, Spacing.medium)`, `.padding(.vertical, Spacing.regular)`, the controls' `layoutPriority(-1)` so the name truncates first, never a tab).
- **`KitPaneStrip<Leading, Trailing>`**: `WorkbenchSessionStrip`'s slim bar (its height, padding and divider). The leading slot takes a dot and crumbs, the trailing slot takes `KitStripToggle`s and buttons.

**Files:**
- Create: `WatchtowerDesktop/Sources/DesignKit/KitPaneHeader.swift` (`KitPaneHeader`, `KitGoToButton`), `KitPaneStrip.swift` (`KitPaneStrip`, `KitStripToggle`, `KitSegmentTabs`).
- Modify: `Views/Workbench/WorkbenchesView.swift` (`WorkbenchTitleRow` uses `KitPaneHeader` + `KitGoToButton`), `WorkbenchHeaderControls.swift` (its tabs use `KitStripToggle`), `WorkbenchSessionStrip.swift` (`KitPaneStrip` + `KitStripToggle`). There must be no visual change.
- Modify: `WatchtowerDesktop/Sources/DesignKitCatalog/CatalogPages/PatternPages.swift` (a gallery page for the four pieces, `make design-gallery`), `docs/design/desktop-style-guide.md` (list them as the pane header/strip components).
- Test: create `WatchtowerDesktop/Tests/KitPaneHeaderTests.swift`. Add DesignShots `kit-pane-header`, `kit-pane-strip` (each piece alone, light and dark). The existing workbench header/strip shots must be pixel-equal.

**Interfaces (produces, `public` in DesignKit):**

```swift
public struct KitPaneHeader<Leading: View, Center: View, Trailing: View>: View {
    public init(@ViewBuilder leading: () -> Leading, @ViewBuilder center: () -> Center, @ViewBuilder trailing: () -> Trailing)
}
public struct KitGoToButton: View { public init(isDisabled: Bool = false, action: @escaping () -> Void) }
public struct KitStripToggle: View { public init(_ title: String, systemImage: String? = nil, isOn: Binding<Bool>, help: String) }
public struct KitSegmentTabs<Value: Hashable>: View { public init(selection: Binding<Value>, tabs: [KitSegment<Value>]) }   // reuses KitSegment
public struct KitPaneStrip<Leading: View, Trailing: View>: View {
    public init(@ViewBuilder leading: () -> Leading, @ViewBuilder trailing: () -> Trailing)
}
```

- [ ] **Step 1: Failing tests:**
  - `KitPaneHeaderTests.testGoToButtonLabelAndHelp`: "Go to…", "⌘K", help "Go to… (⌘K)".
  - `testStripToggleReflectsBinding`.
  - `testSegmentTabsIsExclusive`: picking a second tab turns the first off; the lit tab does nothing when pressed again.
  - `testHeaderTruncatesTitleBeforeControls`: at 400 pt the trailing icons and tabs keep their size.
- [ ] **Step 2: Run** `make test-swift FILTER=KitPaneHeaderTests`. Expected: FAIL.
- [ ] **Step 3: Implement**, then move the three Workbench views onto the pieces.
- [ ] **Step 4: Run** `make test-swift FILTER='KitPaneHeaderTests|WorkbenchHeader|WorkbenchSessionStrip|WorkbenchTitleRow|WorkbenchPage|DesignShots'`, `make design-gallery` (it opens, and the new page shows), `make lint-swift`. Expected: PASS, and the workbench shots are unchanged.
- [ ] **Step 5: Commit** `refactor(desktop): pane header, Go to…, strip toggles and segment tabs in DesignKit (#2427)`.

### Task 9: The list panel — "Inbox ⌄", groups, ask rows and session rows

**Depends on:** Task 6, Task 7

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Inbox/List/InboxListPanel.swift` (header + groups), `InboxListSwitcher.swift` ("Inbox ⌄ <filter>" menu and "+"), `InboxWaitingRow.swift` (`PanelAskRow` + inline buttons through the existing `InboxCardButtons`/approval decision row), `InboxSessionRow.swift` (`PanelSessionRow` + history link).
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/ActionStripViewModel.swift`:
  - `listFilter: InboxListFilter` replaces the folder pick, persisted under the existing `folderKey`; `.all` is the default.
  - `listModel: InboxListModel?`.
  - `selectedEntryID: String?`.
  - `func selectListEntry(_ id: String?, byOwner: Bool) async`. It marks read only when `byOwner` is true.
  - `func autoSelect()` picks the first waiting entry and never writes.
  - The feed request carries `tz: TimeZone.current.identifier`.
- Modify: `ActionStripView.swift`:
  - Remove `InboxFolderMenuColumn` (line 277), `NeedsApprovalPane` (line 668) and `legacySplit`.
  - One `PanelSplit` with the list as the panel, `PanelSplitWidth(key: "inbox.listPanelWidth", range: 280...480, ideal: 340)`.
- Modify: `Folders/InboxFolderMenu.swift`. Its model feeds the switcher menu (`InboxFolderMenuModel` keeps the counts, the drop target and the revision conflict copy).
- Create: `List/InboxRowContextMenu.swift` lists, in order:
  - the primary action, only when `canDecideInline` or the card is not an approval;
  - Mark as Read / Mark as Unread;
  - Move to Folder ▸, listing the shown owner folders and Root;
  - Done, where the card has it.
- `ActionStripViewModel.moveCard(_ cardID: String, to folderID: Int64) async` calls `InboxFoldersCLI.route(automationID: card.automation.id, to: .folder(folderID), expectRevision: folderMenu.revision)` (`WatchtowerCore/Services/Inbox/InboxFoldersCLI.swift:136`). A route moves the automation's cards, as the drop always did, so the item is named for what it does: **"Move Automation to Folder ▸"**, and the submenu's first line (disabled) says "Moves “<automation title>” and its N cards" (N = the automation's cards in the feed). The card ⋯ item in Task 10 uses the same wording. On `.menuChanged` it shows sub-project B's conflict copy. The drag of a row onto a switcher item calls the same method.
- Delete: `Folders/InboxFolderMenuColumn.swift`, `Folders/NeedsApprovalPane.swift` (keep `NeedsApprovalNote` if the pane uses it), `InboxSplitView.swift`'s list column (move `inboxPaneWidth` out if still referenced).
- Test: rewrite `WatchtowerDesktop/Tests/ActionStripFolderPaneTests.swift` → `InboxListPanelTests.swift`, `InboxFolderViewsTests.swift` → `InboxListSwitcherTests.swift`. Keep `InboxFolderDropTests`.

- [ ] **Step 1: Failing tests:**
  - `InboxListPanelTests.testGroupsAreWaitingTodayEarlierWithEarlierFolded`: titles "Waiting for you (6)", "Today", and a fold "Earlier ▸ 9"; earlier entries are not rendered while folded.
  - `testSelectedWaitingRowShowsInlineButtons`: only the selected row shows "Approve", "Reject", "Discuss…", "Dismiss".
  - `testConfluenceEditRowOffersNoInlineApprove`.
  - `testTodayRowShowsHistoryLink`: "▸ 30 days" on the brief.
  - `InboxListSwitcherTests.testMenuItems`: "All", "Needs approval", "Waiting for me", folders with counts (`waiting` primary, else `count` secondary), "New Folder…", "Learned Rules", "Assistant Profile", "Show Hidden Folders".
  - `testPickingAFolderSetsTheHeaderFilterName`.
  - `testPlusOpensNewAutomation`.
  - `InboxCardPaneTests.autoSelectionDoesNotMarkRead`: entering the Inbox with an unread first waiting card sends no `inbox.act read` (`FeedCaseTransport` records acts). A click sends one.
  - `testRowContextMenu`: an approval with `canDecideInline` → "Approve", "Mark as Read"; no "Move Automation to Folder ▸" and no "Done"; a Confluence edit has no "Approve"; an artifact lists "Move Automation to Folder ▸" (its first line "Moves “<title>” and its N cards", then each shown owner folder) and "Done".
  - `testMoveToFolderRoutesTheAutomation`: choosing "Release acme 2.0" calls `InboxFoldersCLI.route(automationID: 2, to: .folder(10), expectRevision: <menu revision>)`.
  - `testMoveToFolderStaleRevisionShowsConflictCopy`: the CLI answers `.menuChanged` → sub-project B's conflict copy, with no retry by itself.
  - `testDropRowOnSwitcherItemRoutes`: drag a row onto a switcher menu item → the same route call.
  - `testMoveToFolderDisabledWithoutAutomation`: approvals and legacy cards offer no "Move Automation to Folder ▸".
  - `testThreadFoldExpandsInPlace` (P3a): "▸ 3 more threads" opens the hidden rows under it, and the header stays "Waiting for you (8)".
  - `testDoneOnThreadTwoLeavesThreadOneAndTheCard` (P3b): Done on thread 2 sends one `inbox.act` `ref` / `resolve` for thread 2's ref; thread 1 and the card stay listed, and no card-level `done` is sent.
- [ ] **Step 2: Run** `make test-swift FILTER='InboxListPanelTests|InboxListSwitcherTests|InboxCardPaneTests|InboxFolderDropTests'`. Expected: FAIL.
- [ ] **Step 3: Implement.** The view model reads `InboxListModel(feed:filter:platform: .mac, …)`. Inline buttons press through the existing `inbox.act` paths (`InboxCardPress`); there are no new verbs.
- [ ] **Step 4: Run** `make test-swift FILTER='Inbox|ActionStrip|NotificationRoute|HomeLink|IdeaNavigation|NoOwnerEmptyState'`, `make lint-swift`. Expected: PASS. Guards: `ActionStripActionsViewTests`, `InboxRouteTests` (never gated), `TestStrip01..03` (Go, unchanged).
- [ ] **Step 5: Commit** `feat(desktop): Inbox list panel in the Workbench's style (#2427)`.

### Task 10: The card pane — header, segments, status bar, history, gone states

**Depends on:** Task 8, Task 9

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Inbox/Card/InboxCardPane.swift`, `InboxCardHeader.swift`, `InboxCardStatusBar.swift`, `InboxBriefHistoryList.swift`, `InboxLegacyListPane.swift` (P6).
  - `InboxCardHeader` = `KitPaneHeader`:
    - leading: the list toggle (`sidebar.leading`, help "Hide List Panel (⌥⌘S)", as `WorkbenchTitleRow`);
    - center: the title, then `KitSegmentTabs` (Card | Automation, or Today | History | Automation);
    - trailing: the icon row `.kitIcon(isOn:)` Tune (lit while Tune is open), ⋯, then `KitGoToButton` (opens the app's Go to… palette).
  - `InboxCardStatusBar` = `KitPaneStrip`:
    - leading: the dot + status crumbs (the brief adds "‹ Fri 27");
    - trailing: the kind's buttons as `KitStripToggle`-styled bordered buttons, primary last (Discuss in Chat · Reject · Approve);
    - a secondary toggle-like action uses the `.kitSecondary` pill ("Hand to Watchman" style), e.g. Snooze ▾.
  - The card pane and the Tune panel sit on `.detailBackground()`, the session view's dark surface. No new colours.
- Modify: `InboxReadingPane.swift` (it becomes the Card segment's body: no own header, filling `InboxCardColumn` up to the readable width), `ActionStripViewModel.swift`:
  - `cardSegment: InboxCardSegment`.
  - `func openHistoryDay(_ date: String) async` (sends `FeedRequest.day`).
  - `func loadOlderHistory() async` (`historyBefore`).
- Test: create `WatchtowerDesktop/Tests/InboxCardPaneTests.swift` (shared with Task 9's case) and `InboxCardStateTests.swift`.

**Interfaces (produces):** `enum InboxCardSegment: String { case card, today, history, automation }` and `static func segments(for card: Card) -> [InboxCardSegment]`. An approval or artifact gives `[.card, .automation]`, the brief gives `[.today, .history, .automation]`, any other card gives `[.card]`. `.automation` appears only when the card has an automation (P9).

- [ ] **Step 1: Failing tests:**
  - `InboxCardPaneTests.testApprovalHeaderAndStatusBar`: segments "Card", "Automation"; the status bar crumbs "Needs approval · agent · workbench acme-api · 12 min"; buttons in the order "Discuss in Chat", "Reject", "Approve".
  - `testBriefSegmentsAndPreviousDay`: "Today", "History", "Automation"; the crumbs end with "‹ Fri 27"; pressing it requests `day: "2026-11-27"`.
  - `testHistoryListsThirtyAndOlder`: 30 rows, "Older…" sends `history_before`.
  - `cardGone`: the selected card leaves the feed → "This card is gone", and the selection stays.
  - `cardGoneWithListHidden`: the same with the list hidden → "This card is gone" plus "Show List".
  - `testExplodedRowGoneKeepsSelection` (Review Focus 4).
  - `testLegacyTracksCardShowsItsItems` (P6).
  - `InboxCardStateTests.testDeletedPastDayShowsNothingForThisDay`: open a history day the feed no longer lists → the existing "nothing for this day" state, and back returns to the feed.
  - `testCardMoreMenuMoveToFolder`: the header's ⋯ holds "Move to Folder ▸" and calls `moveCard` (Task 9), with the same conflict copy.
  - `testChangedCardRedraws`: a `changed` act result shows "This card changed — check it again" (existing STRIP-02 copy).
- [ ] **Step 2: Run** `make test-swift FILTER='InboxCardPaneTests|InboxCardStateTests'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make test-swift FILTER='Inbox|ActionStrip|AgentActionCard|SaveAutomation|Watchman'`, `make lint-swift`. Expected: PASS. Guards: `InboxReadingPaneTests`, `InboxMessagePaneTests`, `InboxDayPaneTests` (the pane bodies are unchanged).
- [ ] **Step 5: Commit** `feat(desktop): Inbox card pane with the Workbench header and status bar (#2427)`.

### Task 11: Keys, the shared ⌥⌘S item, sidebar move, badge

**Depends on:** Task 10

**Files:**
- Modify: `WatchtowerDesktop/Sources/App/WorkbenchCommands.swift:21,95-98`. The item's title and target follow the page in front. Add an `InboxMenuContext` `FocusedValueKey` with `panelToggleTitle` "Hide List Panel"/"Show List Panel", and the item is disabled elsewhere. The item lives in the "Workbench" CommandMenu today, not View; keep one item in the menu it is in.
- Modify: `ActionStripView.swift`. Add `.onKeyPress` handlers: ↑/↓ call `selectListEntry(byOwner: true)`; ⌘↩ presses the primary; Space toggles read.
- Modify: `SidebarDestination.swift:90-91` (rootItems), `SidebarSection.swift:35` (`.today: [.catchUp]`).
- Modify: `SidebarCountsViewModel.swift:129`, `AppState+Tower.swift:66`, `ActionStripViewModel.swift:376`: read `.badge`, not `.countBadge`.
- Modify: `WatchtowerCore/Models/KeyboardShortcutCatalog.swift` (Inbox keys).
- Test: create `WatchtowerDesktop/Tests/WorkbenchCommandsTests.swift`. Modify `SidebarSectionTests.swift`, `SidebarCountsViewModelTests.swift`, `ActionStripViewTests` (keys).

- [ ] **Step 1: Failing tests:**
  - `WorkbenchCommandsTests.panelToggleFollowsThePage`: the Inbox context gives "Hide List Panel" and toggles `inbox.listPanelHidden`; the workbench context gives "Hide Sessions Panel"; none gives disabled.
  - `SidebarSectionTests.testRootItemsInboxUnderHome`: `rootItems == [.home, .inbox, .targets, .workbench, .automations, .calendar]`; `SidebarSection.today.items == [.catchUp]`.
  - `SidebarSectionTests.staleHiddenInboxIgnored`: `sidebar.hiddenItems = ["inbox"]` → the Inbox shows.
  - `SidebarCountsViewModelTests.testInboxBadgeCountsOnlyWaiting`: a feed with 3 unread plain cards and 2 waiting → 2.
  - `testArrowKeysSelectAndMarkRead`, `testCommandReturnPressesPrimary`, `testSpaceTogglesRead`.
- [ ] **Step 2: Run** `make test-swift FILTER='WorkbenchCommandsTests|SidebarSectionTests|SidebarCountsViewModelTests|ActionStripView'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same filter plus `KeyboardShortcut|InboxRouteTests`, then `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(desktop): Inbox at the root, waiting-only badge, list keys and the shared ⌥⌘S item (#2427)`.

### Task 12: DesignShots and the English copy pass

**Depends on:** Task 11

**Files:**
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+InboxFolderMenu.swift` → `+InboxList.swift`, `+InboxApprovals.swift`, `+InboxFeedStates.swift`, `DesignShotsTests.swift`.
- Add shots: `inbox-list-waiting-selected`, `inbox-brief-today`, `inbox-brief-history`, `inbox-switcher-menu`, `inbox-list-hidden`, `inbox-card-gone`, `inbox-empty`. Retire `inbox-folder-menu-*`.

- [ ] **Step 1:** Write the fixtures with the mockup's sample data (acme, colleague A/B).
- [ ] **Step 2: Run** `make test-swift FILTER=DesignShots` (expected: the new shots record), then `make desktop-shots DESKTOP_SHOTS=build/inbox-shots`. Compare each shot with mockup sections 1–4 and list every difference in the task report.
- [ ] **Step 3:** Grep the Inbox views for non-English or old copy (`"Needs your decision"`, `"Back to Inbox"`, the Russian mockup captions) and fix it.
- [ ] **Step 4: Run** `make test-swift FILTER='DesignShots|Inbox'`, `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `test(desktop): Inbox DesignShots for the Workbench-style list and card (#2427)`.

**Phase 2 gate (controller):** the full gate on the lane's worktree before merging it into the umbrella.

---

## Phase 3 — iPhone list (parallel lane B)

Every Phase 3 brief uses a per-worktree `-derivedDataPath` (parallel phone lanes share Xcode DerivedData otherwise).

### Task 13: Sessions-style list with "All ▾"

**Depends on:** Task 5, Task 6

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Inbox/InboxTabView.swift`:
  - `InboxRootScreen` (line 154) draws `InboxListModel`: a large title "Inbox" with an "All ▾" `Menu` trailing.
  - Section headers "WAITING FOR YOU 6", "TODAY 3" and a folded "EARLIER 9" (`@AppStorage("inbox.earlierFolded")`).
  - Rows in inset grouped plates, reusing `SessionRowView`'s look (`Features/Workbench/WorkbenchComponents.swift:6`). Extract `PhoneStateRow` there if `SessionRowView` is session-bound, with no visual change to the workbench list.
  - `InboxFolderLink` (line 280) leaves the root. `InboxRoute.folder` opens the list with `.folder(id)` chosen.
- Modify: `InboxFolderView.swift` (an owner folder = the same list with a fixed filter).
- Test: `WatchtowerMobile/Tests/ScreenshotTourTests+Inbox.swift` (slugs `inbox-root`, `inbox-owner-folder` re-shot), new `WatchtowerMobile/Tests/InboxListScreenTests.swift`.

- [ ] **Step 1: Failing tests:**
  - `InboxListScreenTests.testRootDrawsGroupsAndFoldedEarlier`.
  - `testAllMenuNamesFiltersAndFolders`.
  - `testFolderRouteOpensFilteredList`.
  - `testWaitingMoreLine`: the 300-card cut shows "N more waiting — open on the Mac".
  - `testThreadFoldOnThePhone` (P3a): 5 thread rows, then "▸ N more threads" expanding in place; the header count is unchanged.
  - `testExplodedRowPushesRowRoute`: tapping `o1#inbox_item:7` pushes `.row(cardID: "o1", row: "inbox_item:7")`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=InboxListScreenTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='InboxListScreenTests|InboxTabWiringTests|ScreenshotTourTests|SessionRowTests|WorkbenchSessionsOrderTests'`, `make kit-test FILTER=Inbox`, `make lint-swift`. Expected: PASS. The tour slugs `inbox-root` and `inbox-owner-folder` change by design; the others must stay unchanged.
- [ ] **Step 5: Commit** `feat(mobile): Inbox list like the workbench sessions list (#2427)`.

### Task 14: Swipe table, press states, brief History detail

**Depends on:** Task 13

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Inbox/InboxSwipeActions.swift` (`struct InboxSwipeActions { static func leading(_ e: InboxListEntry, card: InboxCardModel) -> [InboxSwipe]; static func trailing(…) -> [InboxSwipe] }`).
- Modify: `InboxCardDetailView.swift` (the brief's History section reads `legacy.history`; the last 7 days open from `inbox_brief_day-<date>` records; older days show their title and "Open on the Mac", with no Older…), `InboxCenter.swift` (read the new record kind).
- Test: create `WatchtowerMobile/Tests/InboxSwipeActionsTests.swift`, `InboxListPressTests.swift`, `InboxBriefHistoryTests.swift`.

`enum InboxSwipe { case open, reply, snooze, done, markRead, markUnread }`. Table (spec §3):

| Entry | leading | trailing |
|---|---|---|
| approval | `[.open]` | `[]` |
| WFM row | `[.reply]` | `[.snooze]` |
| due reminder | `[.done]` | `[.snooze]` |
| brief, watchman, artifact, idea | `[.markRead]` or `[.markUnread]` | `[.done]` only where the card has Done |

A Mac-only action is never a swipe.

- [ ] **Step 1: Failing tests:**
  - `InboxSwipeActionsTests.approvalHasNoApproveSwipe`: an approval entry → leading `[.open]`, trailing `[]`, and no case of the table yields approve/reject.
  - `testWaitingForMeRowSwipes` (Reply, and Snooze send the row's `ref` verbs, never card-level, P3b), `testReminderSwipes`, `testReadCardOffersMarkUnread`, `testMacOnlyActionNeverASwipe`.
  - `InboxListPressTests.testPressRetriesSameIdempotencyKeyAfterRestart`: the first send fails with a transport drop → the retry carries the same `requestID`, and the row shows pressed until the feed changes.
  - `InboxBriefHistoryTests.testSevenOpenOlderSayOpenOnTheMac`: 30 history days and 7 records → 7 tappable rows, 23 with "Open on the Mac", no "Older…".
  - `testRecordMissingShowsNothingForThisDay`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='InboxSwipeActionsTests|InboxListPressTests|InboxBriefHistoryTests'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** the same filter plus `InboxOutboxWiringTests|InboxApprovalSharedCardTests|ScreenshotTourTests`, `make kit-test FILTER='Inbox|SliceRecord'`, `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): Inbox swipes and brief history (#2427)`.

**Phase 3 gate (controller):** the full gate plus `make mobile-test`.

---

## Phase 4 — Home H2 (parallel lane C)

### Task 15: H2 layout and "Waiting for you" from the Inbox feed

**Depends on:** Task 6

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Home/HomeRowsLayout.swift`: `struct HomeRowsLayout: Layout`. Row 1 has two children at 3:2, heights equalised to the taller. Below `HomeContent.twoColumnWidth` everything stacks.
- Create: `HomeWaitingZoneView.swift`. Up to 5 `InboxListModel` waiting entries, each with its primary button (`inbox.act` through the app's tower client). The same `canDecideInline` rule applies: a row that cannot decide inline shows "Review", which opens the card in the Inbox. Thread rows act on their ref (P3b); a thread row's **Reply** opens the Inbox with that thread row selected and its existing inline Reply composer open (`ActionStripViewModel.replyDrafts` seeded with an empty draft for the row's item through a new `onOpenInbox(cardID:, replyTo: Int?)` parameter). No composer is extracted or duplicated, so Home never writes `reply_propose` itself. Test `testHomeThreadReplyOpensTheInboxComposer` (the navigation lands on the Inbox with `replyState(itemID) == .composing(text: "", error: nil)`). The draft is **not** seeded at navigation time: the Inbox keeps a pending `replyTo` (`ActionStripViewModel.pendingReply: Int?`), switches the filter to **All** (so no folder filter hides the card), and seeds the empty draft only after the next feed read that contains the item as an open record, so `dropLeftRowErrors` cannot drop it. If that read no longer has the item (it was answered elsewhere), the pending reply is cleared and the card pane shows "This card is gone". Tests: `testHomeReplyOnColdInboxOpensAfterFirstRead`, `testHomeReplySwitchesFilterToAll`, `testHomeReplyItemGoneShowsGone`. Then "N more ›" (opens the Inbox). "All clear — nothing waits for you." when empty. "Couldn't read the Inbox." with Retry when the feed read failed.
- Modify: `HomeView.swift`. `columns(_:)` (lines 110–122) is replaced by rows on Home only; `HomeColumnsLayout` stays for `ProjectDetailView.swift:63`. `HomeContent` gains `inboxList: InboxListModel?`, `inboxError: String?`, `onInboxAct`, `onOpenInbox(cardID: String?, replyTo: Int?)`. The NOW/later lines and the `inbox_items` Done/Hide hover leave Home (`FeedZoneView` is no longer used on Home; delete it if nothing else uses it).
- Modify: `HomeFeedQueries.swift`. Drop `inboxRows` (line 111) if it is unused after this task.
- Test: rewrite `WatchtowerDesktop/Tests/HomeViewTests.swift` for H2.

- [ ] **Step 1: Failing tests (`HomeViewTests`):**
  - `testRowOneIsWaitingThenBrief`, `testWaitingShowsFiveThenMore` ("1 more ›" with 6).
  - `testAllClearShrinksRowOne`.
  - `waitingReadFailed`: an `inboxError` shows "Couldn't read the Inbox." and Retry, never "All clear".
  - `testNarrowWindowStacksInOrder` (899 pt: waiting, brief, workbench, watchman, numbers, links).
  - `testApproveFromHomeSendsInboxAct`.
  - `testHomeRowThatCannotDecideInlineShowsReview`: a Confluence edit row (`canDecideInline == false`) shows "Review", never "Approve"; pressing it calls `onOpenInbox(cardID:)` with that card.
  - `testHomeThreadRowDoneActsOnTheRow`: Done on a Waiting for me thread row sends the row's `ref`/`resolve` (P3b).
- [ ] **Step 2: Run** `make test-swift FILTER=HomeViewTests`. Expected: FAIL.
- [ ] **Step 3: Implement.** `AppState` feeds `inboxList` from the same tower feed the sidebar badge reads, so Home and the badge agree.
- [ ] **Step 4: Run** `make test-swift FILTER='Home|ProjectDetail|SidebarCounts'`, `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(desktop): Home H2 top row with Waiting for you from the Inbox feed (#2427)`.

### Task 16: Brief of the day, the three tiles, the links line

**Depends on:** Task 15

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Home/HomeBriefZoneView.swift`:
  - With today's brief card: meetings with times, conflicts, urgent, and "Whole brief ›" (opens the Inbox with `brief-<today>` selected; that is an owner open, so it marks read).
  - Before the brief: the `FeatureReadiness` line ("Brief at 8:00 AM" / Getting ready / off copy), then today's meetings and "Due today: …" from `HomeFeedQueries` events and targets.
  - Each of the three reads failing shows "Couldn't read today's plan." with Retry for that part.
- Modify: `WorkbenchZoneView.swift`, `WatchmanHomeRow.swift` (the tile, still opening the journal; with Watchman off, the Connections-style "Turn on" empty state), `NumbersZoneView.swift` (tile, `minHeight: 150`), `LinksZoneView.swift` + `LearnZoneView.swift` (one quiet line "Briefing · Day plan · Catch Up · Learn Watchtower").
- Test: `HomeViewTests`, plus the DesignShots `home-*` re-shot.

- [ ] **Step 1: Failing tests:**
  - `HomeViewTests.briefOfTheDayBeforeBriefAndOnReadFailure`: no brief → "Brief at 8:00 AM" plus meetings; a calendar read failure → "Couldn't read today's plan." with Retry, and never an empty day.
  - `testWholeBriefOpensTheInboxOnTheBrief`.
  - `testTilesShareOneHeight`.
  - `testWatchmanOffShowsTurnOn`.
  - `testLinksAreOneLine`.
- [ ] **Step 2: Run** `make test-swift FILTER=HomeViewTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make test-swift FILTER='Home|Watchman|FeatureReadiness|DesignShots'`, `make desktop-shots DESKTOP_SHOTS=build/home-shots` (compare with mockup §6 and the states block), `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(desktop): Home brief of the day and equal tiles (#2427)`.

**Phase 4 gate (controller):** the full gate.

---

## Phase 5 — Tune on the Mac

### Task 17: The `inbox_tuning` surface in its six places

**Depends on:** Task 12

**Files:**
- Modify:
  - `internal/tools/surfaces.go` (`const SurfaceInboxTuning = "inbox_tuning"`, appended to `ChatSurfaces()`), `internal/tools/testdata/chat_surfaces.txt`.
  - `internal/tools/registry.go:394,471,491`: named-only like tuning; refused in `trustSurfaceErr` with "inbox tuning tools only file an approval card, and the owner's Approve is the approval"; left out of `TrustSurfaces`; **not** DirectApply (P8).
  - `cmd/mcp.go:270`, `cmd/ai.go:329`, `cmd/generator.go:241,299`.
  - `internal/chat/actions_contract.go:25` + `internal/chat/testdata/actions_contract_inbox_tuning.txt`.
  - `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/AgentToolsContract.swift` (`AgentSurface.inboxTuning`), `WatchtowerDesktop/Sources/WatchtowerCore/Models/AssistantToolSurface.swift:12`.
  - `internal/automations/authoring/save.go:94`: `save_automation` gains `tools.SurfaceInboxTuning`.
- Create: `internal/inboxtune/inboxtune.go` (`const ContextType = "inbox_tuning"`; the context id is the folder id open at start), `internal/inboxtune/tools_read.go`. Two read tools on the surface:
  - `inbox_overview {}`: feed titles, kinds, groups, automation ids.
  - `inbox_presses {days:14}`: per automation, the cards written, opened (read_at), done, dismissed and never opened, from `automation_outputs`.
  - Automations and folders are read with the existing `automations list/show` and `inbox folders list` tools; add the surface to them.
- Test: `internal/tools/surfaces_test.go`, `internal/chat/actions_contract_test.go`, `internal/inboxtune/tools_read_test.go`, Swift `AssistantToolSurfaceTests`, `AgentToolsContractTests`.

- [ ] **Step 1: Failing tests:**
  - `TestChatSurfaces_PinnedOrder`: the file reads `main,target,automation_editor,tuning,inbox_tuning`.
  - `TestInboxTuning_NamedOnlyAndNoTrust`: `SetTrust("save_automation", "inbox_tuning", execute)` → `ErrSurfaceNotOffered`; a surface-less source read is not visible on it.
  - `TestInboxTuning_NotDirectApply`: the binding the CLI builds has `DirectApply == false`.
  - `TestActionsContract_InboxTuningGolden`.
  - `TestInboxPresses_FourteenDays` (fixed `Now`).
  - Swift: `AssistantToolSurfaceTests.testChatSurfacesMatchGo`, `AgentToolsContractTests.testInboxTuningMatchesGo`.
- [ ] **Step 2: Run** `go test ./internal/tools ./internal/chat ./internal/inboxtune`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/tools ./internal/chat ./internal/inboxtune ./internal/automations/... ./internal/tuning`, `go test ./cmd/... -run 'MCP|AI|Generator'`, `make lint-diff`, `make test-swift FILTER='AssistantToolSurface|AgentToolsContract|TuningPanelViewTests'`, `make lint-swift`. Expected: PASS. `TuningPanelViewTests` stays untouched and green.
- [ ] **Step 5: Commit** `feat(tools): inbox_tuning chat surface (#2427)`.

### Task 18: `propose_inbox_route` and FOLDER-02

**Depends on:** Task 17

**Files:**
- Create: `internal/inboxtune/tools_route.go`, `internal/inboxtune/tools_route_test.go`.
- Modify: `cmd/inbox_folders.go` (no change to `checkInboxFolderWrite`: `refuseUnderAgent` stays; a test pins it), the tool registry construction (`buildToolRegistry`) to add the tool.
- Modify (Desktop): the approval card text for the tool through `internal/inboxfeed/approvaltext.go` cases (`testdata/approval_text_cases.json`): "Folder · <title>", "Move “<automation>” here, with its N past cards".

**Interfaces (produces):**
- Tool `propose_inbox_route`: `Access: tools.AccessWrite`, `AlwaysAsk: true`, `Surfaces: []string{tools.SurfaceInboxTuning}`.
- Args `{automation_id int64, folder_id *int64, new_folder_title string, reason string}`. Exactly one of `folder_id`/`new_folder_title`.
- `Normalize` stamps `expect_revision` = the current `inbox_folder_state.revision` and `past_cards` = the count of the automation's open outputs with `folder_id IS NULL` at proposal time. These are stored in `args_json`, so the approve digest pins them.
- `Execute` (runs only from Apply after the owner's Approve, in the owner's process) calls `inboxfolders.Store.Route(ctx, automationID, inboxfolders.RouteRequest{FolderID, NewTitle, ExpectRevision})`. A revision mismatch returns sub-project B's conflict error; the action is `failed` with that copy, and Retry re-reads the revision (a new proposal from the card's Retry).
- The agent action row is `agent_actions.tool = 'propose_inbox_route'`. That is the spec's "inbox_route action kind"; agent_actions has no separate kind column.

- [ ] **Step 1: Failing tests:**
  - `TestFolder02_RouteToolWritesNothing`: propose → `inbox_folder_routes` rows and `inbox_folder_state.revision` unchanged; one `agent_actions` row `pending`.
  - `TestFolder02_RouteRunsOnlyOnApprove`: for `pending`, `rejected` and `failed` rows, running the apply path refuses and no route is written. Only an approved row routes. (There is no `expired` status in `agent_actions`; see the report.)
  - `TestFolder02_ApprovedRouteRunsInProcess`: Apply calls `Store.Route` with the stored `expect_revision` (the same compare-and-set as the CLI) and spawns no `watchtower` subprocess.
  - `TestFolder02_RouteRefusedUnderAgent`: `watchtower inbox folders route` with `WATCHTOWER_AGENT=1` (the marker `refuseUnderAgent` reads) exits refused. Run it in-process through the cobra command, not a subprocess.
  - `TestInboxRouteAction_StaleRevision`: propose at revision 3, bump it to 4, approve → `failed` with the conflict copy, routes unchanged.
  - `TestInboxRouteAction_PastCardsCountedAndExplicitStay`: 6 unplaced outputs plus 1 with an explicit `folder_id` → `past_cards = 6`; after approve, the explicit one keeps its folder.
  - `TestInboxRoute_TrustCannotBeExecute`: `SetTrust` → `ErrAlwaysAsk`.
- [ ] **Step 2: Run** `go test ./internal/inboxtune -run 'TestFolder02_|TestInboxRoute'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/inboxtune ./internal/inboxfolders ./internal/inboxfeed ./internal/tools ./internal/agentactions/...` (grep the apply package), `go test ./cmd/... -run 'InboxFolders|Actions'`, `make lint-diff`. Expected: PASS. Guards: `TestApproval01_*`, `TestRoute_*`, `TestAgentActions*` (AGENT-05/07).
- [ ] **Step 5: Commit** `feat(inboxtune): propose_inbox_route, approved routes only (FOLDER-02) (#2427)`.

### Task 19: The Tune panel in the Inbox

**Depends on:** Task 18

**Files:**
- Create: `WatchtowerDesktop/Sources/Services/ChatSurfaces/InboxTuningChat.swift` + `InboxTuningChatSurface.swift`, mirroring `TuningChat.swift` / `TuningChatSurface.swift` with context type `inbox_tuning`. Proposal cards come from `agent_actions` of the conversation (`save_automation` → the existing `SaveAutomationCardModel` with **Accept** (= Approve), **Edit…** and **Decline**; `propose_inbox_route` → the agent action card with Accept/Decline).
- Create: `WatchtowerDesktop/Sources/Views/Inbox/Tune/InboxTuningPanel.swift`. It reuses `TuningPanelView`'s title row, `TuningEmptyState`, `TuningFiguresLine`, the quiet tool lines and the composer. The figures line reads "Last 7 days: N cards, M opened, K never opened; noisiest: X". There are up to four starters built from the figures.
- Modify: `ActionStripView.swift` (a second `PanelSplit` with `PanelSplitWidth(key: "inbox.tunePanelWidth", range: 360...720, ideal: 460)` takes the card pane's place while open; the Tune icon in `InboxCardHeader` toggles it).
- Test: create `WatchtowerDesktop/Tests/InboxTuningPanelTests.swift`.

- [ ] **Step 1: Failing tests:**
  - `InboxTuningPanelTests.testEmptyStateFiguresAndStarters`.
  - `testSaveAutomationProposalShowsAcceptEditDecline`.
  - `testRouteProposalShowsPastCardsLine`.
  - `testAcceptSendsApproveOnly`: Accept calls the agent-action approve path and nothing else.
  - `testProposalAlsoListedInNeedsApproval`: the same id is in the feed's approvals.
  - `testTunePanelReplacesTheCardPane`.
- [ ] **Step 2: Run** `make test-swift FILTER=InboxTuningPanelTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make test-swift FILTER='InboxTuning|TuningPanelViewTests|SaveAutomation|AgentActionCard|Inbox'`, `make lint-swift`, and a DesignShot `inbox-tune` compared with mockup §4. Expected: PASS.
- [ ] **Step 5: Commit** `feat(desktop): Tune panel in the Inbox (#2427)`.

**Phase 5 gate (controller):** the full gate.

---

## Phase 6 — Tune on the phone (C1)

### Task 20: The Tune sheet on the iPhone

**Superseded by Tasks 20a–20e (ask #1997).** This task assumed the phone could open an `inbox_tuning` conversation on the main-chat engine. It cannot: the engine and the hub's `chat_*` kinds serve the main chat only. Its tests and copy move into Task 20e, and the design is the spec's section "Phone Tune over the hub (ask #1997)". Read that section before any of 20a–20e.

**Order:** 20a → (20b ∥ 20c) → 20d → 20e. **20a and 20b wait for Task 19 to merge**: the Go prompt is copied from the Swift text Task 19 merges, and 20b edits Task 19's files.

### Task 20a: Tune prompts in Go, `ai query --compose inbox_tuning`, the compose-only turn lock and SIGPIPE

**Depends on:** Task 19 (merged into the umbrella)

**Files:**
- Create: `internal/inboxtune/prompt.go` (`SystemPrompt(tools bool) string`, `TurnBlock(folderID string, tools bool) string`, `OutcomesBlock`, `ChatPurpose` if Task 19 did not add it), `internal/inboxtune/compose.go` (`Compose(ctx, d *db.DB, conv int64, turnID, text string, ownerRow bool, tools, ownerInstructions bool) (system, prompt string, err error)`: refuses a conversation whose `context_type` is not `inbox_tuning`; the floor is the newest owner row before the turn's owner row; then outcomes → turn block → `chat.BuildEmbeddedReplay(rows without the current turn, text, readsHistory)` → text; `withOwnerInstructions` when the flag is set, appended once), `prompt_test.go`, `compose_test.go`, and goldens `testdata/system_tools.txt` and `testdata/system_draft.txt` holding the Task 19 Swift text exactly.
- Create: `internal/chat/embedded_replay.go` (`BuildEmbeddedReplay(rows, currentText string, readsHistory bool)`, a port of Swift's `EmbeddedChatReplay.block`), `embedded_replay_test.go`, `testdata/embedded_replay_cases.json` (generated once from the Swift implementation's outputs; it covers system rows, error replies, the trailing-owner dedupe — a send, a Retry, and a new message with different text after a failed reply —, the cap, and the omitted-line hint with and without history tools, per chat.md:468).
- Create: `cmd/ai_query_compose.go`. The `--compose` flag is valid only with `--persist` and only takes `inbox_tuning`. It refuses a non-empty stdin `system_prompt`. The turn's text is stdin `prompt`; `owner_text` only decides the owner row. Tools = `--tools chat --surface inbox_tuning` present; the context flags must match the conversation row.
- Modify: `cmd/ai.go` (flag registration; the generic owner-instructions step is skipped under `--compose`), `cmd/ai_query_persist.go`, for a `--compose` child only:
  - `signal.Ignore(syscall.SIGPIPE)`;
  - `os.MkdirAll(<db dir>/chat_turns, 0o700)`, then `fsutil.LockFile` on `<conv>.lock` with an injectable wait (2 s in production), before `BeginEmbedded`, held to exit. On timeout it emits an `error` event with code `internal`, reason `conversation_busy`, retryable, and writes nothing;
  - under the lock, a row with its `turn_id` already in the conversation → an `error` event (code `internal`, reason `turn_exists`) and nothing written;
  - after `BeginEmbedded` commits and before `started` is written, the remember half of `chatstore.runPrefixes` runs in-process, for the owner row only, with no knowledge prefix. Its real outcome (`added` with the line id, `already_present`, `too_long`, `empty`, `not_owner_text`, `failed`) goes into `instruction_chat_outcomes` by owner message id (`db.RecordRememberOutcome`).
- Create: the next goose migration `internal/db/migrations/<N>_instruction_chat_outcomes.sql` (the table as the spec gives it), mirrored in `internal/db/schema.sql`, `TestAllTablesExist`, and the regenerated snapshot and Swift test schema (`go test ./internal/db/ -run 'TestSchemaGolden|TestDesktopTestSchema' -update`; follow the `add-migration` skill).
- Create: `internal/fsutil` `ProbeLockFile(path) (held bool, err error)`: open without `O_CREAT` (`O_RDONLY|O_CLOEXEC`), missing = free, `flock(LOCK_EX|LOCK_NB)` released at once.
- Modify: `internal/chat/events.go` (the reasons `conversation_busy` and `turn_exists` as constants; **no new code**), `internal/chatstore/embedded.go` (an `EmbeddedTurn` option: the title-if-empty — the first owner line, newlines joined, 60 characters — written in the `complete` end transaction only), `internal/chatstore/commands.go` (`chat.delete` of an `inbox_tuning` chat removes its lock file after commit).
- Modify: `internal/db/live01_test.go` (`displayOnlyReadersAt` gains the compose readers and the title read, each with its reason).

- [ ] **Step 1: Failing tests:**
  - `TestInboxTuneCompose_SystemPromptMatchesGolden` (tools and draft-only; contains `chat.ActionsContract`'s `inbox_tuning` block and `chat.QuestionsContract()`), `TestInboxTuneCompose_TurnBlockNamesTheFolder`, `TestInboxTuneCompose_RefusesANonTuneConversation`.
  - `TestInboxTuneCompose_OutcomesSaysDismissedPerRow`, `TestInboxTuneCompose_OutcomesSincePreviousOwnerMessage`, `TestInboxTuneCompose_OutcomesReportADismissal` (the moved Swift assertions), `TestInboxTuneCompose_RetryFloorIsTheOwnerRowBeforeTheRetried`.
  - `TestInboxTuneCompose_OrderOutcomesTurnReplayText`, `TestEmbeddedReplay_MatchesTheSwiftCases`.
  - `TestQueryCompose_RefusesASystemPromptOnStdin`, `TestQueryCompose_OnlyInboxTuning`, `TestQueryCompose_NeedsPersist`, `TestQueryCompose_OwnerInstructionsReachTheSystemPrompt`, `TestQueryCompose_OwnerInstructionsAppearOnce`, `TestQueryCompose_RetryWritesNoOwnerRow`.
  - `TestQueryCompose_ExistingTurnIdWritesNothing`, `TestQueryCompose_RememberWritesTheLineOnce`, `TestQueryCompose_RememberRecordsEveryOutcome` (added with line id; `already_present`; `too_long` with a full store; `empty`), `TestQueryCompose_RememberOutcomeBeforeStarted`, `TestQueryCompose_RememberOwnWordsAcceptedInALiveSlackChat`, `TestRecordRememberOutcome_*`, `TestMigration<N>_InstructionChatOutcomes`.
  - `TestProbeLockFile_MissingIsFreeAndCreatesNothing`, `TestProbeLockFile_HeldIsRunning`, `TestProbeLockFile_FreeIsReleasedAtOnce`.
  - `TestQueryCompose_SecondTurnInOneConversationIsBusy` (a held lock and a zero wait: reason `conversation_busy` on code `internal`, no `started`, no row written), `TestQueryCompose_LockFreedWhenTheProcessDies` (subprocess killed → `ProbeLockFile` says free; the test reaps its process group), `TestQueryCompose_OtherConversationsDoNotWait`, `TestQueryPersist_NonComposeTakesNoLock`.
  - `TestQueryCompose_ClosedStdoutStillFinalizes` (the reader closed under a live composed child: the reply ends `complete`, the child exits, the lock frees); `TestQueryPersist_NonComposeTakesNoLock` also asserts that a non-compose child still dies on a closed stdout.
  - `TestEmbeddedTurn_ComposedCompleteSetsAnEmptyTitle`, `TestEmbeddedTurn_TitleKeptWhenSet`, `TestEmbeddedTurn_ErrorEndWritesNoTitle`.
  - `TestChatDelete_RemovesTheTuneLockFileAfterCommit`.
- [ ] **Step 2: Run** `go test ./internal/inboxtune ./internal/chat -run 'Compose|EmbeddedReplay'`, `go test ./internal/chatstore -run 'EmbeddedTurn|ChatDelete'`, `go test ./cmd -run 'QueryCompose|QueryPersist'`. Expected: FAIL.
- [ ] **Step 3: Implement.** No wall-clock waits in tests: the lock wait is injected (zero in tests).
- [ ] **Step 4: Run** `go test ./internal/inboxtune ./internal/chat ./internal/chatstore`, `go test ./internal/db -run 'LIVE01|AllTablesExist|SchemaGolden|DesktopTestSchema|Migration|Remember'`, `go test ./internal/tools -run 'CodeQuestionGuard|InboxTuning|Surface'`, `go test ./cmd -run 'QueryCompose|QueryPersist|AIQuery|InboxTuning|MCP|Instructions'`, `go test ./internal/fsutil`, `make gen-interface-check`, `make lint-diff`. Expected: PASS. Guards: `TestQueryPersist_EmbeddedChatTurnWritesItsRows`, `TestQueryPersist_MainChatIsRefusedAndWritesNothing`, `TestEmbeddedTurn_*` (`OnlyACompletedReplyTouchesTheConversation` included), `TestEmbeddedWrites_RefusedForTheHubAndForTheMainChat`, `TestLIVE01_ReaderList`, `actions_contract_pin_test.go`.
- [ ] **Step 5: Commit** `feat(inboxtune): Tune prompts in Go, ai query --compose, one turn per Tune chat (#2427)`.

### Task 20b: The Mac's Tune panel composes in Go

**Depends on:** Task 20a (and Task 19 merged)

**Files:**
- Modify: `WatchtowerDesktop/Sources/Services/ChatSurfaces/InboxTuningChatSurface.swift`:
  - the spec sends no system prompt; `turnPrompt` returns `input.text`; `runOptions.compose = "inbox_tuning"`; `historyInPrompt: false`; `ownerInstructions` stays true;
  - delete `systemPrompt`, `toolsRules`, `noToolsRules`, `turnContext`, `outcomesBlock`;
  - `AgentToolsContract.promptBlock(surface: .inboxTuning)` is **kept**.
- Modify: `InboxTuningChat.swift`:
  - **no new poll.** On **every** `feedRevision` bump (`watchFeed`; the daemon's `inbox.watch` sends other processes' commits as table-less changes) it calls `engine.refresh()`, which is skipped only while its own turn streams, and probes the lock;
  - a 15 s backstop tick (injected clock) runs only while "Answering from your iPhone…" shows;
  - while another process holds the turn: that line, and no Retry;
  - it stops calling `chat.set_title` for Tune;
  - it stops the Tune spec's own remember on `onOwnerMessageStored`. The composed child writes the line and its outcome. The panel calls the new `RememberCenter.loadOutcomes(messageIDs:)` after `started` and after every refresh:
    - `instruction_chat_outcomes`, with a fallback to the ledger line, maps into the existing `RememberMark` cases;
    - Undo for `added`, the label for a refusal.
- Modify: `Sources/Services/RememberCenter.swift` (`loadOutcomes`), `WatchtowerCore/Database/Queries/InstructionChatLineQueries.swift` (the outcomes read).
- Modify: `EmbeddedChatEngine.swift`'s `StreamCursor.started()` and its start-failure path: the structured `ChatSessionError` is kept (no `ChatWriteError(sentence:)` for it) and classified, so reason `conversation_busy` reaches the classifier.
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Chat/Embedded/ChatTurnLockProbe.swift`: `<db dir>/chat_turns/<conv>.lock`, opened `O_RDONLY|O_CLOEXEC` without `O_CREAT` (a missing file or directory means free), then `flock(LOCK_EX|LOCK_NB)` and an immediate unlock. This is Go's `ProbeLockFile` rule.
- Modify: `WatchtowerCore/Services/Chat/Embedded/ChatSurfaceSpec.swift` (`historyInPrompt: Bool = true`; `ChatRunOptions.compose: String?`), `EmbeddedChatEngine.swift` (no replay block when `historyInPrompt` is false; `offerRetryOfStoredReply` skipped while a probe says another process holds the turn; `refresh()` recomputes `canRetry`/`lastRequest` from the newest stored reply), `WatchtowerCore/Services/WatchtowerAIService.swift` (`buildArgs` adds `--compose`), `EmbeddedChatErrorClassifier.swift` (reason `conversation_busy` on code `internal` → the busy sentence, text back to the composer).
- Create: `WatchtowerDesktop/Tests/Core/EmbeddedChatReplayFixtureTests.swift` (reads `internal/chat/testdata/embedded_replay_cases.json`).
- Modify: `WatchtowerDesktop/Tests/InboxTuningPanelTests.swift` (the three moved outcome tests deleted; new ones below), `LiveSlack01GuardTests`' `displayOnly` list (the refresh's reads), if not already listed.

- [ ] **Step 1: Failing tests:**
  - `InboxTuningPanelTests.testTurnArgsComposeInGo`: the args carry `--compose inbox_tuning` and `--owner-instructions`; stdin has no `system_prompt`; the prompt is the text only, with no replay block.
  - `testRetryComposesWithTheRetriedText`: no `owner_text`; the prompt is the retried message.
  - `testPhoneTurnShowsWhileStreaming`: rows written through an independent `DatabaseQueue` on the same file appear after a table-less watch event.
  - `testBackstopOnlyWhileAForeignTurnShows`, `testCoalescedForeignTurnStillRefreshes`, `testRememberUndoAfterAMacSend`, `testRememberFullStoreLabel`, `testPhoneTurnRememberMarkShows`, `testBusyReasonOnTheStartPathIsClassified`, `testOtherStartFailureIsUnchanged`.
  - `EmbeddedChatEngineTests.testRefreshAfterAForeignTurnDropsTheOldRetry`, `ChatTurnLockProbeTests` (missing file = free and nothing created; held = running).
  - `testNoRetryWhileAnotherProcessHoldsTheTurn`: the test holds the lock file.
  - `testBusySendKeepsTheText`: a `conversation_busy` event before `started` puts the text back in the composer with "A reply is already running in this chat. Wait for it or stop it.".
  - `EmbeddedChatEngineTests.testOtherSurfacesStillSendTheirReplay`.
  - `EmbeddedChatReplayFixtureTests.testMatchesTheGoCases`.
- [ ] **Step 2: Run** `make test-swift FILTER='InboxTuningPanelTests|EmbeddedChatEngineTests|EmbeddedChatReplayFixtureTests'`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make test-swift FILTER='InboxTuning|EmbeddedChat|ChatPersistTiming|LiveSlack01Guard|ChatTablesWriteGuard|AgentToolsContract|WatchtowerAIService|Remember|InstructionChatLine'`, `make lint-swift`. Expected: PASS. Guards: `ChatPersistTimingTests.testEmbeddedPathFirstTextNoWorseThanTwentyMilliseconds`, `ChatTablesWriteGuardTests`, `LiveSlack01GuardTests.testReaderList`, `AgentToolsContractTests.testInboxTuningMatchesGo`.
- [ ] **Step 5: Commit** `feat(desktop): the Tune panel composes its turns in Go (#2427)`.

### Task 20c: Hub Tune kinds, the `tune_feed` record, and the Kit's kinds

**Depends on:** Task 20a

**Files:**
- Create: `internal/hub/actions/handlers/tune.go` and `tune_test.go`:
  - `tuneKinds()` behind `chatGate`;
  - an `inbox_tuning` context check on every conversation-naming kind;
  - `tune_start` through the tower's `chat.new` with origin `hub`;
  - `tune_turn`: turn id `hub-<client_key>`, per-conversation serialization, the resend lookup by `turn_id`, spawn, wait for `started`, the start classified by events and reasons (never by exit status), with the ambiguous-start lookup, `turn_exists` → `already`, and a `turn_id` re-check on `conversation_busy`;
  - `tune_cancel`.
- Create: `internal/hub/tune_runner.go` and `tune_runner_test.go`:
  - the child (the spec's argv): the daemon's binary, `--config` and `--db-path`; tools by `providers.RunsChild` with `--context-type inbox_tuning --context-id <folder>`; `--owner-instructions`; env `aiconsent.OwnerEnv`; its own process group;
  - at most 2 children; SIGTERM on cancel and on the hub's stop through `ChatDeps.Spawn`;
  - stdout events nudge `tune_feed` at most once a second; a `save_error` line is kept as the notice;
  - the tests use a stub `watchtower` binary, and every test reaps the stub's process group in `t.Cleanup`.
- Create: `internal/hub/slices/sources/tune_feed.go` and `tune_feed_test.go`:
  - `TuneFeed{feed, running, stoppable, proposals, notice, more}` from the conversation's linear rows, steps and `agent_actions`;
  - the context check on each read;
  - `running` by `fsutil.ProbeLockFile`;
  - full parts on every message (`chatengine.BuildParts`), with its text-parsed `remember_mark`/`knowledge_mark` replaced by the mark of the recorded outcome (`instruction_chat_outcomes`, else the ledger line), `outcome` in the payload; no knowledge mark;
  - the whole-record budget: notice 2 000 B, the newest 50 proposals, oldest messages dropped with `more`, then `fitFeed`'s shrink and `clearSteps`;
  - no items while chat is unavailable;
  - watches like `ChatWatches`.
- Modify: `internal/hub/slices/kinds.go` (`KindTuneFeed`, classed like `KindChatFeed`), `internal/hub/slices/sources/registry.go` (only the existing `agent_actions` entry gains `KindTuneFeed`; no `chat_*` key), `internal/hub/chat_wiring.go` (`chatKinds` gains `KindTuneFeed`; the chat timer's signature gains each watched Tune conversation's lock state — no row fingerprint, since `ChangeWatch` already dirties every database-backed kind; a capability change publishes `KindTuneFeed` as well as `KindHeartbeat`), `internal/hub/secure/record.go` (`dataKinds` gains `tune_feed`), the handlers' `NudgeTable`, `internal/hub/wire` (heartbeat `capabilities.inbox_tune` = `"on"` while chat is on and the kinds are served; the `TuneFeed` and params types), `internal/hub/wiring.go` (register the kinds, the runner and the source), `cmd/sync.go` (the hub's binary, `--config` and DB path for the runner).
- Kit, in this task so the shared fixture never lags `NudgeTable`:
  - `WatchtowerKit/Sources/WatchtowerSync/Relay/ActionRequestPayload.swift` (`tuneStart`, `tuneTurn`, `tuneCancel`, `tuneFeedRequest`), `Sync/SliceRecord.swift` (`tuneFeed`), `Relay/ActionEffectKinds.swift` (their entries), the heartbeat payload (`inboxTune: String?`);
  - `WatchtowerKit/Tests/Fixtures/link/hub_contract_cases.json` (four rows), `WatchtowerKit/Tests/Fixtures/chat/tune.json` (one sample of each kind's params, a `TuneFeed`, a refusal);
  - `KitFixtureTests` (count 45 → 49), `SliceKindTests`, `RelayPayloadTests`.
- Modify: `internal/db/live01_test.go` (`displayOnlyReadersAt`: the newest-Tune lookup, the context check, the turn-id lookup, the `tune_feed` builder), `internal/hub/actions/handlers/automation_test.go` (`TestNudgeTableCoversEveryRegisteredKind`'s `registered` gains the four kinds), `TestAChangeMarksEveryDatabaseKind`'s expectation and the chat timer tests.

- [ ] **Step 1: Failing tests:**
  - `TestTuneStart_ReusesTheNewestOrCreates`, `TestTuneStart_NeedsTheChatGrant`, `TestTuneStart_RefusedWhileChatIsOff`.
  - `TestChat04_TuneTurnArgvCarriesNoContent`, `TestTuneTurn_DraftOnlyOnARuntimeBProvider`, `TestBGAI02_TuneChildIsOwner`, `TestTuneRunner_ToolTurnPassesTheRealBindingCheck` (the real `cmd` check), `TestTuneRunner_ChildUsesTheHubsWorkspace`.
  - `TestTuneTurn_ResendWithTheSameKeyIsAnsweredWithTheFirstTurn`, `TestTuneTurn_StartCommittedThenChildDiedIsApplied`, `TestTuneTurn_BusyWhenTheMacHoldsTheTurn` (the test holds the lock), `TestTuneTurn_ThirdConcurrentTurnIsBusy`.
  - `TestTuneTurn_FailedStartWritesNothing` (stubs that exit 0 and exit 1 before `started`), `TestTuneTurn_ErrorAfterStartShowsInTheFeed`, `TestTuneTurn_GoneOrNotATuneChatIsNotFound`, `TestTuneTurn_TextOverTheCapIsRefused`, `TestTuneTurn_RestartBeforeTheFirstCommitAnswersTheFirstTurn`, `TestTuneTurn_BusyOnAnOrphanThatCommittedIsApplied`.
  - `TestTuneStart_RevokedDeviceIsRefusedWhileAnotherPhoneHoldsChat`.
  - `TestTuneCancel_StopsOnlyTheHubsTurn`, `TestTuneCancel_AfterTheEndIsAlready`.
  - `TestTuneRunner_StopEndsChildrenAsPartial`, `TestTuneRunner_OrphanedChildFinishesItsTurn` (the runner's pipe closed under a live stub that ignores SIGPIPE: the stub finishes and the lock frees).
  - `TestTuneFeed_PublishedOnlyWhileWatchedAndGranted`, `TestTuneFeed_RefusesANonTuneConversation`, `TestTuneFeed_RunningFollowsTheLock`, `TestTuneFeed_ProposalsOfTheConversation`, `TestTuneFeed_WholeRecordStaysUnderTheBudget`, `TestTuneFeed_OversizedStepsAreCleared`, `TestTuneFeed_MacTurnAndDecisionRepublish`, `TestTuneFeed_DroppedOnGrantRevoke`, `TestTuneFeed_NoItemsWhileChatIsOff`, `TestTuneFeed_PublishedThroughTheRealSealer`, `TestTuneFeed_OwnerMessageKeepsItsTextBesideTheMark`, `TestTuneFeed_RefusedRememberShowsItsLabel`.
  - `TestHeartbeat_CarriesInboxTuneCapability` (absent while chat is off), `TestTuneKinds_MatchTheKitFixture`.
  - Kit: `TuneKindsTests.testKindsAndSliceRoundTrip`, `testHeartbeatDecodesInboxTune` (absent = off).
- [ ] **Step 2: Run** `go test ./internal/hub/... -run 'Tune|Chat04_Tune|BGAI02_Tune|InboxTune'`, `make kit-test FILTER=TuneKindsTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/hub/...`, `go test ./internal/db -run LIVE01`, `go test ./internal/chatstore ./internal/chatengine -run 'Chat|Embedded|Relay'`, `go test ./cmd -run 'Sync|Hub|AIQuery|QueryCompose'`, `make kit-test FILTER='Tune|KitFixture|SliceKind|RelayPayload|Heartbeat|ActionEffect'`, `make gen-interface-check`, `make lint-diff`, `make lint-swift`. Expected: PASS. Guards: `TestBGAI02_HubAndChatEngineMakeNoInProcessModelCall`, `TestEmbeddedWrites_RefusedForTheHubAndForTheMainChat`, `TestChatRelayOps_*`, `TestNudgeTableCoversEveryRegisteredKind`, `TestNudgeTableMatchesTheSharedFixture`, `TestPhoneRefusal_UnknownKindIsAnHonestRefusal`, `TestLIVE01_ReaderList`, `TestChatSources_NoChatTablesInChangeWatch` (unchanged).
- [ ] **Step 5: Commit** `feat(hub): the Inbox Tune chat over the relay (#2427)`.

### Task 20d: Phone wire types for the Tune kinds

**Depends on:** Task 20c

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Inbox/TuneWire.swift` (`TuneStartParams`, `TuneTurnParams`, `TuneCancelParams`, `TuneFeedRequestParams` as `ActionParams`; `TuneFeed` decoding `feed` as ChatWire's `ChatFeed`), beside `ChatWireKitConformances.swift`.
- Modify: `WatchtowerChat/Sources/ChatWire` `ChatRememberPayload` (optional `outcome`; absent = added, so the main chat is unchanged) and `ChatUI/Parts/RememberMarkPartView.swift` (the refusal sentence for any other outcome; no Undo on the phone).
- Test: create `WatchtowerMobile/Tests/TuneWireTests.swift`; `WatchtowerChat` `RememberMarkPartTests` (`testAbsentOutcomeIsTheMainChatsMark`, `testRefusedOutcomeShowsItsSentence`).
- Run `make mobile-gen` and commit the regenerated `WatchtowerMobile/WatchtowerMobile.xcodeproj`.

- [ ] **Step 1: Failing tests:** `TuneWireTests.testParamsMatchTheGoFixture`, `testTuneFeedDecodesTheGoFixture`, `testRefusalDecodes`.
- [ ] **Step 2: Run** `make mobile-gen`, then `make mobile-test MOBILE_FILTER=TuneWireTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='TuneWire|ChatWireKitConformances'`, `make chat-test`, `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): Tune wire types (#2427)`.

### Task 20e: The Tune sheet on the iPhone

**Depends on:** Task 20d, Task 14

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Inbox/TuneChatClient.swift`, a `ChatClient` over the Tune kinds: new, send, stop while `stoppable`, and the `tune_feed` record. Every other op answers `unsupported` without sending.
- Create: `InboxTuneSheet.swift`:
  - ChatUI's conversation view and composer;
  - "Tune Inbox" title, Close leading, "Tell me what to change…" placeholder;
  - no paperclip, routing pill or pickers;
  - Stop only while `stoppable`;
  - the proposals strip above the composer through the existing `InboxApprovalCard` for the Needs approval card with that approval id, else the status line only;
  - the offline copy's "Waiting for your Mac…" holds Send.
- Modify: `InboxTabView.swift` (a Tune toolbar button, shown only when the heartbeat's `inbox_tune` is `"on"`, opens the sheet with the open folder's id), `InboxCenter.swift` if the sheet needs its snapshot by approval id.
- Test: create `WatchtowerMobile/Tests/InboxTuneSheetTests.swift`.
- Run `make mobile-gen` and commit the regenerated `.xcodeproj`.

- [ ] **Step 1: Failing tests:**
  - `testSheetStartsInboxTuningConversation` (`tune_start` with the open folder's id, `new: false`).
  - `testRouteProposalApprovesOnThePhone` (`inbox.act` approve through its Needs approval card), `testSaveAutomationSaysApproveOnTheMac` (the `draftOnMac` note), `testNoPermissionsGrantSaysApproveOnTheMac` (Decline still live).
  - `testDecidedOnTheMacShowsTheOutcome`, `testProposalNotInTheInboxShowsItsStatus`.
  - `testBusyKeepsTheTextAndSaysWhy`, `testFailedStartKeepsTheText`, `testOfflineHoldsSendAndKeepsTheText`, `testReconnectShowsTheFinishedReply`, `testSheetClosedMidStreamReopensOnTheResult`.
  - `testStopOnlyForThePhonesOwnTurn`, `testOlderMacHidesTune`, `testHiddenWithoutThisPhonesChatGrant`, `testHiddenWithoutAGrantRecord` (`grant?.chatAllowed == true` is required), `testRevokeWhileOpenHidesTheContent`, `testUnsupportedOpsSendNothing`, `testRememberMarkShows` (no Undo on the phone, as the main chat), `testRefusedRememberShowsItsLabel`.
- [ ] **Step 2: Run** `make mobile-gen`, then `make mobile-test MOBILE_FILTER=InboxTuneSheetTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='InboxTuneSheetTests|TuneWire|Chat|Inbox'`, `make kit-test FILTER='Chat|Inbox|Tune'`, `make lint-swift`. Expected: PASS. Phone screenshot slug `inbox-tune-sheet` added to `ScreenshotTourTests+Inbox`.
- [ ] **Step 5: Commit** `feat(mobile): Tune the Inbox from the phone (#2427)`. The report carries the material Task 21 adds:
  - the lines for `docs/guide/features/iphone.md`;
  - the AGENT-04 amendment line (`inbox_tuning` and the hub as a second tool-mode caller, ask #1997);
  - the CHAT-01 extension lines: the composed child's lock, in-process remember and title; and the busy refusal (reason `conversation_busy`) for a Tune send on both devices;
  - the v1 limits for `docs/features/`: no push for a reply that ends after the sheet closed; per-device revocation as the main chat's; each device stops only its own turns;
  - the `files-outside-db.md` entry for `<db dir>/chat_turns/`;
  - the `embedded-chat.md` and `go-hub.md` lines.

#### Original Task 20 text (superseded, kept for the record)

**Depends on:** Task 14, Task 19

**Files:**
- Create: `WatchtowerMobile/Sources/Features/Inbox/InboxTuneSheet.swift`. It is the unified chat (`chat.sock` engine through the hub) on surface `inbox_tuning` with the shared ChatUI. "Tune Inbox" is the title, Close leading, and "Tell me what to change…" is the composer placeholder.
- Proposal cards: a route proposal → Approve / Decline through `inbox.act` on its Needs approval card (needs the `permissions` grant; "Approve on the Mac" without it). A `save_automation` → "Approve on the Mac" (the existing `draftOnMac` rule in `InboxApprovalModel`).
- Modify: `InboxTabView.swift` (a Tune toolbar button opens the sheet), and the Kit chat surface list if the phone filters surfaces (grep `chatSurfaces` in `WatchtowerKit`).
- Test: create `WatchtowerMobile/Tests/InboxTuneSheetTests.swift`.

- [ ] **Step 1: Failing tests:**
  - `testRouteProposalApprovesOnThePhone`.
  - `testSaveAutomationSaysApproveOnTheMac`.
  - `testNoPermissionsGrantSaysApproveOnTheMac`.
  - `testSheetStartsInboxTuningConversation` (context type `inbox_tuning`).
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=InboxTuneSheetTests`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='InboxTuneSheetTests|Chat|Inbox'`, `make kit-test FILTER='Chat|Inbox'`, `make lint-swift`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): Tune the Inbox from the phone (#2427)`.

---

## Phase 7 — Docs, guide, inventory

### Task 21: User guide, feature notes, inventory

**Depends on:** Task 12, Task 14, Task 16, Task 19, Task 20e (Task 20e's report carries its `iphone.md` lines and the AGENT-04 amendment line)

**Files:**
- Guide: `docs/guide/features/inbox.md` (the list, Inbox ⌄, the card pane, the toggle, Tune; keep the `nav:inbox`/`replaces` blocks valid for `cards_test.go`), `home.md` (H2, sidebar order), `iphone.md` (Inbox section), `tuning-chat.md` (Tune in the Inbox), `docs/guide/reference/keyboard-shortcuts.md` (↑/↓, ⌘↩, Space, ⌥⌘S "Show/Hide List Panel"), and every page naming "FOCUS (Catch Up, Inbox)" (grep).
- Feature notes: `docs/features/inbox-core.md` (Waiting, Group, TZ, History, Limit tiers, More.Group, RefFacts title, brief-day records), `inbox-folders.md` (All ⌄, FOLDER-02), `tuning-chat.md` (`inbox_tuning` as the seventh place set), `first-run.md` (ask #432 entry amended to H2, D9), `mobile-companion.md`, and their summaries in `docs/features/README.md`.
- Inventory:
  - `docs/inventory/inbox-folders.md`: new **FOLDER-02** with its guards, plus a changelog line citing ask #1898. Its text says: the approved action calls `inboxfolders.Store.Route` in the owner's process with the proposal's revision (the same compare-and-set); the `inbox folders route` CLI stays refused under every agent marker (`refuseUnderAgent`).
  - `docs/inventory/coach.md`: a COACH-01 amendment line pointing at FOLDER-02 for the Inbox Tune panel.
  - `docs/inventory/chat.md`: a **CHAT-01 extension** changelog line (ask #1997), no guard relaxed. A Tune send refused by the turn lock writes nothing and keeps its text on both devices (reason `conversation_busy` on code `internal`). The composed `ai query --persist` child also takes the turn lock, runs the remember line in-process and writes the title-if-empty, in its own process.
  - `docs/inventory/agent-actions.md`: an **AGENT-04 extension** line naming `inbox_tuning` (the Tune panel's `.actions(surface: "inbox_tuning")`) and the hub as a second tool-mode caller of `ai query --tools chat --surface inbox_tuning`, under the same `providers.RunsChild` rule (ask #1997).
  - `docs/inventory/workbench.md` (PROJ-22(b) **extension**, ask #1997): the composed Tune child runs the remember code in-process, as the main-chat engine does, and records each outcome in `instruction_chat_outcomes` by owner message. Both clients draw the mark from that record.
  - `docs/guide/features/iphone.md` and `docs/features/iphone-chat.md`: on the phone a remember mark has **no Undo**, in the main chat and in Tune; Undo is on the Mac.
  - `docs/features/iphone-chat.md` (and `go-hub.md`'s chat paragraph): the **v1 limit** that chat records (`chat_feed`, `tune_feed`) publish while *any* linked phone holds `chat` (`AnyChatPhone`) and are sealed with the one data key every phone shares, so revoking one of two phones gates its actions and its app, not its replica.
  - `docs/inventory/inbox-pulse.md` / `reaction-commands.md`: a changelog line only where a guard name changed (grep `TestLegacy_MorningBriefPerDateUnderTheUnreadRule`, `Strip01`).
- `docs/design/desktop-style-guide.md`: the Home exception becomes H2's rows; the Inbox joins Chat as a readable-width surface; the shared `PanelAskRow`/`PanelSessionRow`/`PanelFoldButton` are listed (Task 8 lists its DesignKit pieces itself).

- [ ] **Step 1:** Write the pages following `docs/guide/WRITING.md`.
- [ ] **Step 2: Run** `go test ./docs/guide` (8 KB page cap, card blocks) and `go test ./internal/inboxfeed -run Cards`. Expected: PASS.
- [ ] **Step 3: Run** `scripts/leak-check.sh` over the branch. Expected: clean.
- [ ] **Step 4: Commit** `docs: Inbox redesign in the guide, feature notes and inventory (#2427)`.

**Final gate (controller, before the umbrella PR):** `make test`, `make test-swift`, `make lint-all`, `go test ./cmd/...`, `make mobile-test`, `scripts/leak-check.sh`, and every other `.github/workflows/*.yml` job by its own command.

---

## Task graph

| # | Title | Depends on |
|---|---|---|
| 1 | Card.Waiting / Group / TZ / root order | none |
| 2 | RefFacts row words | 1 |
| 3 | Brief history | 1 |
| 4 | Limit tiers + earlier fold | 1 |
| 5 | Hub brief-day records | 3, 4 |
| 6 | Interface list model | 1, 2, 3, 4 |
| 7 | Extract sessions panel row pieces | none (runs in Phase 2) |
| 8 | Extract session header/strip into DesignKit | none (runs in Phase 2) |
| 9 | Mac list panel | 6, 7 |
| 10 | Mac card pane | 8, 9 |
| 11 | Keys, ⌥⌘S, sidebar, badge | 10 |
| 12 | Mac DesignShots + copy | 11 |
| 13 | Phone list | 5, 6 |
| 14 | Phone swipes + brief history | 13 |
| 15 | Home H2 + waiting zone | 6 |
| 16 | Home brief + tiles | 15 |
| 17 | inbox_tuning surface | 12 |
| 18 | propose_inbox_route + FOLDER-02 | 17 |
| 19 | Mac Tune panel | 18 |
| 20 | Phone Tune (superseded by 20a–20e, ask #1997) | — |
| 20a | Tune prompts in Go, `--compose`, compose-only turn lock, SIGPIPE | 19 (merged) |
| 20b | Mac panel composes in Go | 20a |
| 20c | Hub Tune kinds + `tune_feed` + Kit kinds | 20a |
| 20d | Phone wire types | 20c |
| 20e | Phone Tune sheet | 14, 20d |
| 21 | Docs + inventory | 12, 14, 16, 19, 20e |

Parallel lanes after Phase 1: Phase 2 (7 and 8 in parallel → 9 → 10 → 11 → 12), Phase 3 (13 → 14), Phase 4 (15 → 16). Tasks 2, 3 and 4 may run in parallel after Task 1. Tasks 20b and 20c may run in parallel after Task 20a.
