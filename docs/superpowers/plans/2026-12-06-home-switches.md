# Home with Switches Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Home becomes two aligned columns (Waiting for you + Workbench | Day; row 3 Learn | Watchman + Numbers) with explicit, remembered switches (Waiting New/Older, Day Today/Tomorrow/Week, Numbers Today/Week), Go splits waiting rows at 7 days, the Mac and phone badges count only New, and the Inbox list folds rows older than 7 days under All.

**Architecture:** Go's feed (`internal/inboxfeed`) marks each waiting card and ref row older or not with one cutoff per build and sums the older part per folder and per limit cut; `make gen-interface` carries the fields to Swift. `WatchtowerInterface` turns them into `InboxRootModel.newBadge` and the Older fold of `InboxListModel`, which the Mac list, the phone list and Home's Waiting zone all draw. Home's blocks are rebuilt on a new `HomeGridLayout` with pure Core builders (`HomeDayBuilder`, `HomeWorkbenchSummary`, `HomeDismissPlan`) and an app-wide `HomeSwitches` value persisted by `HomeSwitchStore`.

**Tech Stack:** Go 1.26 (`internal/inboxfeed`, `internal/tower/api`, `internal/hub/slices/sources`, `cmd`), Swift 5.10 mode (WatchtowerInterface, WatchtowerCore, SwiftUI Desktop with DesignKit, iPhone app), XCTest + ViewInspector.

**Spec:** `docs/superpowers/specs/2026-12-06-home-switches-design.md` (approved, ask #1091). Mockups: `docs/design/mockups/home-switches/index.html` and its PNGs.

### Changes to the suggested decomposition (why)

- **Generated Swift ripples in Task 1.** The generator writes memberwise initializers without defaults (`RefFacts(…, title:, subtitle:)` today), so adding fields to `Card`, `Folder`, `FolderMore`, `RefFacts`, `Approval` breaks every Swift call site that builds them (tests in WatchtowerInterface, Desktop, the phone, and `HubTransport.swift`/`DemoSeed+Inbox.swift`). Task 1 fixes those call sites with zero values so every tree still compiles; the meaning lands in later tasks.
- **`--since week` merged into the Numbers task (Task 12).** It is ~10 lines of Go plus the Swift `LLMUsagePeriod.week` that only Numbers reads; a task of its own would not deserve a review gate.
- **Tasks renumbered** (13 tasks, not 14): 1 Go feed · 2 Interface · 3 Mac badge · 4 iPhone · 5 Mac Inbox fold · 6 Home skeleton · 7 Waiting · 8 Dismiss · 9 Day · 10 Workbench · 11 Learn · 12 Watchman + Numbers · 13 Docs + shots.
- **HomeViewTests per block.** Every Home task adds its tests in its own extension file `WatchtowerDesktop/Tests/HomeViewTests+<Block>.swift` (`extension HomeViewTests`, the pattern of `Tests/Core/WatchmanJournalQueriesTests+Learning.swift`), so parallel lanes do not collide in one test file. Lanes 7–12 all touch `HomeView.swift` (`HomeContent.init` and `grid(_:)`), `HomeCenter.swift`, `Home.swift` (`HomeSnapshot`, `HomeLink`), `AppState+Home.swift` and `HomeCenter.makeSnapshot`. To keep those conflicts additive, Task 6 gives `HomeSnapshot` one stored property per block (`waiting`, `day`, `workbench`, `learn`, `watchman`, `numbers`) of a per-block type declared in that block's own file (`Home+Day.swift`, …) with today's values, and `HomeLink` the new cases Tasks 9 and 10 use, with their payloads, up front: `HomeLink.calendar` (Task 9's "Calendar ›") and `HomeLink.workbenchWaiting(projectID: Int64)` (Task 10's row click), each with its routing in `AppState+Home.swift` (Task 6's Interfaces); Tasks 9 and 10 consume them and do not add them. `HomeInboxDestination.allOlder` is not a `HomeLink`: it stays Task 5's (Inbox side) and Task 7 consumes it. A later task then edits its own file plus one line in `makeSnapshot`. Each lane rebases on the umbrella before hand-back, and the controller merges lanes one at a time and runs the touched filters after each merge.
- **XCTest names.** The spec names tests `Class.fooBar`; XCTest needs the `test` prefix, so `HomeViewTests.noHelpLine` is `HomeViewTests.testNoHelpLine` (same for `InboxListPanelTests`, `HomeInboxCenterTests`, `HomeDayBuilderTests`, …). Go names are used as written.

## Global Constraints

- English only in the repo; UI copy exactly as below. No live-install data, real names, ids, emails or absolute paths; samples use "Colleague A", "#release-acme", `acme`.
- Cutoffs are rolling: Older = stamp more than `7 × 24 h` before the read (Go only, `olderThan = now − 7×24h`, one per feed build); Dismiss = stamp more than `30 × 24 h` before the fresh read's `BuiltAt` (Swift `HomeDismissPlan` only). **Swift never recomputes the 7-day cutoff.**
- New api fields, all additive, `FeedVersion` stays `1`, every one tagged `omitempty` + `swift:"zero"` so an older tower decodes as 0/false/"": `Card.WaitingOlder int` (`waiting_older`), `Folder.WaitingOlder int` (`waiting_older`), `FolderMore.WaitingOlder int` (`waiting_older`), `RefFacts.Stamp string` (`stamp`, RFC 3339 UTC), `RefFacts.Older bool` (`older`), `Approval.Recipient string` (`recipient`).
- Hub folder record field `more_waiting_older` (`inboxFolderRecord.MoreWaitingOlder`, `omitempty`).
- UserDefaults keys (per install, `UserDefaults.standard`): `home.waiting.view` ∈ `new`|`older` (default `new`); `home.day.view` ∈ `today`|`tomorrow`|`week` (default `today`); `home.numbers.view` ∈ `today`|`week` (default `today`). Written only by the owner's press. Nothing on Home depends on the weekday or time of day (D8).
- Grid: columns 3 fr : 2 fr, `Spacing.page` between; one column below `HomeContent.twoColumnWidth` (900 pt). Day floor = header + switch + 6 hour rows × 44 pt + the lines under the timeline. An hour row is never shorter than 44 pt; on Today and Tomorrow the timeline stretches to the block's height (hour height = max(44, body height ÷ hours shown)), and scrolls only when hours × 44 pt exceed the body.
- Row caps: Waiting 5 (more when it fills Day's floor, never fewer than 5); Workbench ready ≤ 3, per-workbench lines ≤ 5.
- Week = Monday 00:00 to next Monday 00:00 local (C2), whatever the locale's first weekday.
- Next meeting look-ahead: 14 days.
- No `.kitPrimary` on any Home row (Waiting, Workbench Check, Coach Accept); Watchman's **Turn On** is Home's only `.kitPrimary`. Kit rows, no dividers.
- Copy (exact):
  - Header "Home" + date line ("Tuesday, December 8"). No greeting. The help line "Stuck? Press ⌘/ …" is removed.
  - Waiting: title "Waiting for you"; segments "New · N" / "Older · M"; "Inbox ›"; "N more new ›"; older hint "M older than 7 days are under **Older**."; empty "All clear — nothing waits for you."; Older lead "Older than 7 days, oldest first. Nothing here is sent until you approve it."; "N more in Inbox ›"; Older empty "Nothing older than 7 days."; failure "Couldn't read the Inbox." + "Retry"; before first read "Reading the Inbox…".
  - Dismiss: button "Dismiss all older than 30 days"; progress "Dismissing… i of K"; dialog title "Dismiss K proposals older than 30 days?", message "They are rejected and nothing is sent. They leave the Inbox and Home.", buttons "Dismiss K" (destructive) and "Cancel"; partial "Dismissed D of K. F couldn't be dismissed." + "Retry".
  - Day: title "Day"; segments "Today" / "Tomorrow" / "Week"; "Calendar ›"; title lines "Today  Tue, Dec 8 · 4 meetings · 3 h · now 11:20", "Tomorrow  Wed, Dec 9 · 2 meetings · 1.5 h", "This week  Dec 7 – Dec 13 · 15 meetings · 12 h"; "All day: Company offsite, Colleague B out"; "Urgent:", "Due today:", "Overdue:", "Due tomorrow:"; overlap line "16:00 Contractor call overlaps Budget review"; "Whole brief ›"; "No meetings"; "Next meeting: Mon 14, 09:30 Release sync"; week row "Mon 7", "N meetings", " · K overlaps", "09:30 – 17:00"; hint "Click a day to see its timeline."; past midnight "23:00 → 01:30 Release window" and "→ 01:30"; failure "Couldn't read today's plan." + "Retry".
  - Workbench: title "Workbench"; header "1 ready · 2 running · 10 asks"; "Open ›"; ready row detail "acme · ready to check · PR #412"; "Check"; activity "2 running · 4 asks · 3 questions, 1 review"; "oldest 3 h"; "N more ›"; failure "Couldn't read the workbench." + "Retry".
  - Learn: title "Learn Watchtower"; "3 of N new to you"; "See all ›"; "Show me".
  - Watchman: "Journal ›"; quiet "Quiet night, nothing to decide."; off "Watchman decides for the sessions you hand to it."; failure "Couldn't read last night." + "Retry".
  - Numbers: title "Numbers"; segments "Today" / "Week"; captions "messages to me / sent", "meetings · 3 h", "AI spend", "targets new / done", "meetings recorded".
  - Inbox fold: "Older than 7 days · M" with ▸ collapsed / ▾ open.
- Inner loop only per task (`go test ./internal/<pkg>`, `make test-swift FILTER=…`, `make interface-test FILTER=…`, `make kit-test FILTER=…`, `make mobile-test MOBILE_FILTER=…`, `make lint-diff`); the controller runs the full gate once at the end. Every command's log goes to a file with `; echo "exit=$?"`.
- Inventory guard tests run unchanged and are never edited: `TestApproval01_*`, `TestStrip0*`/`strip*_test.go`, `TestAgent05_*`, `TestAgent07_*`, `testProj01_*`/`TestProj01_*`, `TestGuideCardsValid` (LEARN-01).
- Every commit message ends with the line `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **A waiting row without a stamp** (an older tower, an empty or unparseable `stamp`): it reads as New, sorts after every stamped row in both views, shows no age, and never crashes or disappears. Tests: Task 2 `InboxListModelTests.testEntryWithoutStampHasNilStamp`, Task 7 `HomeWaitingModelTests.testRowWithoutStampSortsLast`.
2. **Dismiss over hundreds of proposals**: progress counts up one by one to K, the button stays disabled for the whole run, and the result line adds up (D + F + skipped = K). Test: Task 8 `HomeInboxCenterTests.testDismissLargePlanCountsUp` (K = 250).
3. **Proposals in a hidden folder**: Home neither lists nor counts nor dismisses them (the same scope as Home's rows). Test: Task 8 `HomeDismissPlanTests.testHiddenFolderIsNotPlanned`.
4. **A meeting past midnight in Week**: counted once, on the day it starts, while the next day's expanded timeline still draws its "→ 01:30" tail. Test: Task 9 `HomeWeekSummaryTests.testPastMidnightCountsOnItsStartDay`.
5. **A ready session's PR stored as a URL or free text**: a number or a `/pull/<n>` URL reads "PR #n"; anything else drops the PR part, never prints a raw URL. Test: Task 10 `HomeWorkbenchSummaryTests.testPRLabelFromNumberOrPullURL`.

## Dependencies

| task | depends on |
|---|---|
| 1 Go feed, api, hub record | none |
| 2 WatchtowerInterface: newBadge, entry age, Older fold | 1 |
| 3 Mac sidebar badge | 2 |
| 4 iPhone badge, hub decode, phone fold | 1, 2 |
| 5 Mac Inbox Older fold | 2 |
| 6 Home skeleton: grid, switches, header | none |
| 7 Waiting zone New / Older | 2, 6 |
| 8 Dismiss all older than 30 days | 7 |
| 9 Day block | 6 |
| 10 Workbench summary | 6 |
| 11 Learn block | 6 |
| 12 Watchman + Numbers (+ `usage llm --since week`) | 6 |
| 13 Docs, inventory lines, style guide, DesignShots | 1–12 |

Suggested lanes (max 3): {1, 6} → {2, 9, 10} → {3, 5, 11} → {4, 7, 12} → {8} → {13}.

---

### Task 1: Go feed — Older split, stamps, Slack recipient, limit cut, hub record

**Depends on:** none

**Guards touched:** STRIP-01/02 (the feed stays one pure read; new fields computed inside it), STRIP-03, APPROVAL-01, AGENT-05/07 (reject path tests only read them). `approval01_test.go`, `strip_test.go`, `strip02_test.go`, `strip03_rows_test.go`, `TestAgent05_*`, `TestAgent07_*` run unchanged.

**Files:**
- Modify: `internal/tower/api/inbox.go` (`Card`, `Folder`, `FolderMore`, `RefFacts`, `Approval`)
- Modify: `internal/inboxfeed/build.go` (snapshot gets `olderThan time.Time`, set once from `s.now`; `s.waitingOlder` computed beside `s.waiting` at line ~248)
- Modify: `internal/inboxfeed/counts.go` (new `waitingOlderCounts`)
- Modify: `internal/inboxfeed/cards.go` (`artifactCard`: `WaitingOlder`), `internal/inboxfeed/approvals.go` (`approvalCard`, `reminderCard`, `approvalOf`), `internal/inboxfeed/reffacts.go` (`refFacts`: `Stamp`, `Older`), `internal/inboxfeed/folders.go:143` (`WaitingOlder: s.waitingOlder[f.ID]`)
- Modify: `internal/inboxfeed/approvaltext.go` (`ApprovalText.Recipient`, set in the `toolSlackSend` branch)
- Modify: `internal/inboxfeed/limit.go` (`cut`: sum `WaitingOlder` into `FolderMore`)
- Modify: `internal/inboxfeed/testdata/inbox_feed_cases.json` (new cases `waiting-older-approval`, `waiting-older-reminder`, `waiting-older-thread-rows`, `waiting-older-limit`; existing expects regenerated with `-update`)
- Modify: `internal/tower/api/testdata/Feed.json` (hand-maintained golden: add the six fields with non-zero sample values)
- Modify: `internal/hub/slices/sources/inbox.go` (`inboxFolderRecord.MoreWaitingOlder`, summed per folder like `MoreWaiting` at line ~320)
- Generated: `WatchtowerInterface/Sources/WatchtowerInterface/Generated/*`, `internal/tower/interface_version.go` (`make gen-interface`)
- Modify (compile only, zero values): every Swift call site of the generated `Card(`, `Folder(` (the api type), `FolderMore(`, `RefFacts(`, `Approval(` initializers — at least `WatchtowerInterface/Tests/WatchtowerInterfaceTests/Inbox/*Tests.swift`, `WatchtowerDesktop/Tests/Support/TestInboxFeeds*.swift`, `WatchtowerDesktop/Tests/InboxListFeeds.swift`, `WatchtowerDesktop/Tests/Core/ActionStripFeedTests.swift`, `WatchtowerMobile/Sources/Features/Inbox/HubTransport.swift` (`FolderMore(…, waitingOlder: 0)`), `WatchtowerMobile/Sources/App/DemoSeed+Inbox.swift`, `WatchtowerMobile/Tests/*.swift`; find them with the compiler, not by hand
- Test: `internal/inboxfeed/build_test.go`, `internal/inboxfeed/limit_test.go`, `internal/inboxfeed/approvaltext_test.go`, `internal/inboxfeed/act_test.go`, `internal/hub/slices/sources/inbox_test.go`

**Interfaces:**
- Produces (Go): the six api fields above; `func waitingOlderCounts(t tree, artifacts map[int64][]output, refs map[int64][]ref, waits map[ref]bool, older map[ref]bool, olderApprovals int) map[int64]int`; `ApprovalText.Recipient string`; `inboxFolderRecord.MoreWaitingOlder int \`json:"more_waiting_older,omitempty"\``.
- Produces (Swift, generated): `Card.waitingOlder: Int`, `Folder.waitingOlder: Int`, `FolderMore.waitingOlder: Int`, `RefFacts.stamp: String`, `RefFacts.older: Bool`, `Approval.recipient: String`.
- Rules the code must follow:
  - A ref row's `Stamp`: an inbox item's message time, an action's `created_at`, a reminder's `remind_at`, else the record's own time column already read by `readRefState`; `Older` = `Stamp` parsed and before `olderThan` (false when `Stamp` is "").
  - An approval card or reminder card: `WaitingOlder` = `Waiting` when its stamp (`created_at` / `remind_at`; a recipe-drawn approval uses its action's `created_at`) is before `olderThan`, else 0. An artifact: `WaitingOlder` = its waiting refs whose `Older` is true. Always `WaitingOlder ≤ Waiting`.
  - `Folder.WaitingOlder` = `waitingOlderCounts` over the same inputs as `waitingCounts` (the approvals term counts only older open approvals).
  - `Approval.Recipient` for `send_slack_message`: the target's `label` ("#release-acme", "Colleague A"); with only workspace candidates, "" (an addressee that does not resolve to one place is empty, spec §1, and the row keeps the tool title); "" when `slackSend` returns false and for every other tool. Never the "To:" line, never a user id.

- [ ] **Step 1: Write the failing Go tests**
  - `TestFeed_WaitingOlderSplitsAtSevenDays` (build_test.go): seed one pending action at `now − 7×24h + 1s` and one at `now − 7×24h − 1s`; assert the first card `WaitingOlder == 0`, the second `WaitingOlder == 1`; same pair for a reminder's `remind_at` and for two waiting thread rows of one artifact (`RefFacts[i].Older` false/true, card `Waiting == 2`, `WaitingOlder == 1`).
  - `TestFeed_FolderWaitingOlderSumsCards`: for every case in `inbox_feed_cases.json`, for every folder `Σ Card.WaitingOlder (cards in folder) == Folder.WaitingOlder` and `Folder.WaitingOlder ≤ Folder.Waiting` (run on the unlimited build).
  - `TestFeed_RefFactsStampIsTheRecordsTime`: an inbox item ref's `Stamp` equals its message time in RFC 3339 UTC; an action ref's equals the action's `created_at`.
  - `TestLimit_MoreCarriesWaitingOlder` (limit_test.go): cards with `Waiting` 1/1/2 and `WaitingOlder` 0/1/1, `Limit(cards, 1)` → the folder's `FolderMore` (group "") has `Waiting == 3`, `WaitingOlder == 2`.
  - `TestApprovalText_SlackRecipient` (approvaltext_test.go): channel args → `Recipient == "#release-acme"`; DM args with label "Colleague A" → `"Colleague A"`; candidates-only args → `Recipient == ""`; args without a recipient → `""`; `save_automation` → `""`.
  - `TestAct_RejectNeverRunsTheTool` (act_test.go): a pending action whose tool records each run (stub registry tool counting `Execute`); `inbox.act` `verb: approval`, `approval_verb: reject`, target `a<id>` → result ok, row status `rejected`, run count 0.
  - `TestAct_RejectAfterApproveIsChanged`: approve the row, then reject it → refusal code `changed`, row status stays approved/applied; a second reject of a rejected row → `already: true`.
  - Hub: `TestInboxSource_FolderRecordCarriesMoreWaitingOlder` (inbox_test.go): a feed whose limit cut leaves two `FolderMore` entries for folder F with `WaitingOlder` 1 and 2 → F's record decodes `more_waiting_older == 3`; a folder with none omits the key.
- [ ] **Step 2: Run them to see them fail**
  Run: `go test ./internal/inboxfeed ./internal/hub/slices/sources > <scratch>/t1.log 2>&1; echo "exit=$?"`. Expected: compile errors on the missing fields.
- [ ] **Step 3: Add the api fields, then the feed logic and the hub field** per Interfaces. Add the four `waiting-older-*` cases (seed rows at fixed offsets from the case's `now`), then `go test ./internal/inboxfeed -run TestInboxFeedCases -update`, and add the fields to `internal/tower/api/testdata/Feed.json` by hand.
- [ ] **Step 4: Regenerate the interface** — `make gen-interface`, then `make gen-interface-check` (exit 0).
- [ ] **Step 5: Fix the Swift call sites** with zero values (`waitingOlder: 0`, `stamp: ""`, `older: false`, `recipient: ""`) until these compile and pass: `make interface-test FILTER=GoldenRoundTripTests`, `make test-swift FILTER=ActionStripFeedTests`, `make mobile-test MOBILE_FILTER=HubTransportTests`.
- [ ] **Step 6: Run the Go packages**
  Run: `go test ./internal/inboxfeed ./internal/tower/... ./internal/hub/slices/sources > log 2>&1; echo "exit=$?"`. Expected: exit=0, including the regenerated `TestInboxSource_RecordsMatchTheGoGolden` and every guard test.
- [ ] **Step 7: `make lint-diff`** — no new issues.
- [ ] **Step 8: Commit** — `feat(inboxfeed): split waiting rows at 7 days, stamps on refs, Slack recipient` (body ends with the Co-Authored-By line).

---

### Task 2: WatchtowerInterface — newBadge, entry age, the Older fold

**Depends on:** Task 1

**Guards touched:** APPROVAL-01 (Needs approval never folds; `TestApproval01_*` in Go unchanged).

**Files:**
- Modify: `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxRootModel.swift`
- Modify: `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxListEntry.swift`
- Modify: `WatchtowerInterface/Sources/WatchtowerInterface/Inbox/InboxListModel.swift`
- Test: `WatchtowerInterface/Tests/WatchtowerInterfaceTests/Inbox/InboxRootModelTests.swift`, `.../InboxListModelTests.swift`

**Interfaces:**
- Consumes: Task 1's generated fields.
- Produces:
  - `InboxRootModel.newBadge: Int` = Σ over `InboxFolderTree.shown(feed.folders)` of `waiting − waitingOlder`. `badge` unchanged.
  - `InboxListEntry.older: Bool` and `InboxListEntry.stamp: Date?`: a thread row from its `RefFacts` (`older`, `stamp`), every other row from its card (`card.waitingOlder > 0`, `card.stamp`); `stamp` nil when empty or unparseable.
  - `InboxListModel.init(…, expanding: Set<String> = [], olderOpen: Bool = false)`.
  - `InboxListGroup.olderFold: InboxOlderFold?` (nil on every group but Waiting for you under `.all`, and nil when no older row and no older cut).
  - `public struct InboxOlderFold: Equatable, Sendable { public let count: Int; public let isOpen: Bool; public let entries: [InboxListEntry] }` — `entries` always holds every listed older row in today's order (the All ranking), whether open or not; the view draws them only when `isOpen`. No thread cap inside the fold.
  - Under `.all`: `InboxListGroup.entries` holds only the New rows; a card with new and older thread rows splits by row and its `InboxThreadFold` counts only the rows left in place. `InboxListGroup.count` is unchanged (every waiting row, older included, the formula of today).
  - `count` of the fold (M): listed older rows (hidden left out) + on `.phone` Σ `FolderMore.waitingOlder` of the shown folders' Limit entries (group ""); on `.mac` the cut part is 0. Go's `Folder.waitingOlder` is never used for M.
  - The waiting group is kept when it has no New row but a fold (header = M in that case).
- Rule (only under `.all`): `filter != .all` → `olderFold == nil` and `entries` exactly as today.

- [ ] **Step 1: Write the failing tests**
  - `InboxRootModelTests.testNewBadgeLeavesOutOlder`: folders with `waiting` 5/3 and `waitingOlder` 2/0 → `badge == 8`, `newBadge == 6`; a hidden folder's numbers count in neither.
  - `InboxRootModelTests.newBadgeWithoutWaitingOlder` → method `testNewBadgeWithoutWaitingOlder`: decode a folder JSON without `waiting_older` → `newBadge == badge`.
  - `InboxRootModelTests.testPhoneBadgeCountsNew`: `InboxRootModel(feed:, platform: .phone).newBadge` equals the Mac's for the same feed with cut cards (`FolderMore` present).
  - `InboxListModelTests.testEntriesCarryOlderAndStamp`: an approval card with `waitingOlder: 1`, `stamp: "2026-11-20T09:00:00Z"` → entry `older == true`, `stamp == that date`; a thread row whose ref has `older: false, stamp: …` → `older == false`.
  - `testEntryWithoutStampHasNilStamp` (Review Focus 1): `stamp: ""` → `stamp == nil`, `older == false` when `waitingOlder == 0`.
  - `testOlderFoldsUnderAllOnly`: under `.all` older rows leave `entries` and appear in `olderFold.entries`; under `.folder(id)` and `.waitingForMe` `olderFold == nil` and `entries` equal today's list; zero-field case (all `waitingOlder` 0, `older` false) → `olderFold == nil` everywhere; a feed read where a row turned older moves it into the fold.
  - `testNeedsApprovalNeverFolds`: `.needsApproval` with older approvals → every approval in `entries`, `olderFold == nil`.
  - `testHeaderCountsEverythingAsToday`: 7 waiting rows, 4 older → group `count == 7` under every filter.
  - `testFoldEqualsGoSumWhenNothingHidden`: Mac, nothing hidden → `olderFold.count == Σ shown folders' waitingOlder`.
  - `testFoldCountLeavesOutHiddenRows`: one older thread row hidden in `InboxHiddenRows` → M drops by 1, Go's sum does not.
  - `testOlderFoldCountIncludesCut`: phone feed with one hidden older row, two listed older rows and `FolderMore(waitingOlder: 3)` → `count == 2 + 3`; the Mac model of the same feed → `2`.
  - `testMixedCardSplitsByRow`: a card with 2 new and 3 older waiting refs → 2 rows in `entries`, 3 in the fold; its `InboxThreadFold` (if any) counts only the 2.
  - `testOnlyOlderKeepsTheGroup`: every waiting row older → the waiting group exists, `entries` empty, `count == olderFold.count`, never 0.
  - `testEmptyFoldDisappears`: the same feed after the last older row is decided → `olderFold == nil`.
  - `testNoFoldWithoutAFeed`: a feed with no waiting cards → no waiting group and no fold (the model is only built from a feed; the error/loading state is the caller's).
  - `testOlderOpenSetsIsOpen`: `olderOpen: true` → `olderFold.isOpen == true`; entries identical to the closed build.
- [ ] **Step 2: Run them to see them fail** — `make interface-test FILTER='InboxRootModelTests|InboxListModelTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces (split in `waitingGroup` before ranking: partition entries by `older`, keep the All ranking within each side).
- [ ] **Step 4: Run them to pass**, plus the consumers' compile: `make interface-test FILTER='InboxRootModelTests|InboxListModelTests'`, `make test-swift FILTER=ActionStripFeedTests`, `make mobile-test MOBILE_FILTER=InboxListScreenTests`.
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(interface): New-only badge, entry age and the Inbox Older fold`.

---

### Task 3: Mac sidebar badge counts New, local fallback, 5-minute tick

**Depends on:** Task 2

**Guards touched:** PROJ-01 (`SidebarCountsViewModelTests.testProj01_TargetsBadgeIgnoresProjectTargets` runs unchanged).

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/ActionStripViewModel.swift:409-420` (`sidebarBadge` → `newBadge`)
- Modify: `WatchtowerDesktop/Sources/ViewModels/SidebarCountsViewModel.swift`
- Test: `WatchtowerDesktop/Tests/SidebarCountsViewModelTests.swift`, `WatchtowerDesktop/Tests/Core/ActionStripFeedTests.swift`

**Interfaces:**
- Consumes: `InboxRootModel.newBadge`.
- Produces:
  - `ActionStripViewModel.sidebarBadge(_ feed: Feed) -> Int` returns `InboxRootModel(feed:, platform: .mac).newBadge` (signature unchanged; `towerBadge` and `AppState.towerInboxBadge` follow).
  - `SidebarCountsViewModel`: a tower read that returns nil sets `towerBadgeKnown = false` and puts back the last local count (keep it in a new `private var localInboxCount: Int`, written by `apply`); a non-nil read sets `towerBadgeKnown = true` and Go's New count. `static let towerBadgeTick: Duration = .seconds(300)`; `var towerBadgeTickSleep: @Sendable (Duration) async -> Void` (injectable, like `HomeCenter.tickSleep`); `startObserving()` also starts a loop calling `requestTowerBadge()` every tick; `stopObserving()` cancels it.

- [ ] **Step 1: Write the failing tests**
  - `testBadgeFallsBackToLocalCountBeforeTower`: local count 4 (two pending actions, two reminders), `towerInboxBadge` suspended → `inboxStripCount == 4`.
  - `testBadgeShowsNewCountAfterTowerAnswers`: tower answers 3 → `inboxStripCount == 3`.
  - `testBadgeFallsBackToLocalCountWhenTowerFails`: tower answers 3, then nil → `inboxStripCount == 4` (never 0, never stale 3); then 2 → `2`.
  - `testBadgeTickRereadsTheTower`: tick sleep driven by hand; after one tick `towerInboxBadge` was called twice (load + tick) and the badge shows the second answer.
  - `ActionStripFeedTests.testBadgeIsTheRootModelBadge`: expectation becomes `InboxRootModel(...).newBadge` on a feed with `waitingOlder > 0`.
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='SidebarCountsViewModelTests|ActionStripFeedTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run to pass** (same command; `testProj01_*` included and unchanged).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(desktop): sidebar Inbox badge counts New, falls back to the local count`.

---

### Task 4: iPhone — New badge, `more_waiting_older`, the phone's Older fold

**Depends on:** Task 1, Task 2

**Guards touched:** APPROVAL-01 (Needs approval list unchanged on the phone).

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Inbox/InboxCenter.swift:171-176` (`badge(capability:)` → `newBadge`)
- Modify: `WatchtowerMobile/Sources/Features/Inbox/HubTransport.swift` (`FolderExtra.moreWaitingOlder`, key `more_waiting_older`; the rebuild passes it to `FolderMore(waitingOlder:)`)
- Modify: `WatchtowerMobile/Sources/Features/Inbox/InboxPhoneList.swift` (init gains `olderOpen: Bool`; `Item.olderFold(OlderFold)` after the waiting section's rows; open → the fold's entries follow as `.row`; the All row's number = `newBadge`)
- Modify: `WatchtowerMobile/Sources/Features/Inbox/InboxTabView.swift` (the view holding `earlierFolded` gets `@State private var olderOpen = false`, toggled by the fold row, reset when the model has no fold), `InboxFolderView.swift` (passes `olderOpen: false`; folders never fold)
- Create: `WatchtowerMobile/Tests/InboxCenterTests.swift` (then `make mobile-gen` so the committed `.xcodeproj` lists it)
- Test: `WatchtowerMobile/Tests/HubTransportTests.swift`, `WatchtowerMobile/Tests/InboxListScreenTests.swift`, `WatchtowerMobile/Tests/InboxTabWiringTests.swift` (expectations only)

**Interfaces:**
- Consumes: `InboxRootModel.newBadge`, `InboxListGroup.olderFold`, `InboxOlderFold`.
- Produces: `InboxPhoneList.init(feed:filter:hidden:now:timeZone:expanding:earlierFolded:olderOpen:)`; `InboxPhoneList.OlderFold { count: Int; isOpen: Bool }`.

- [ ] **Step 1: Write the failing tests**
  - `HubTransportTests.testFolderRecordMoreWaitingOlder`: a folder record with `"more_waiting_older": 3` → rebuilt `FolderMore.waitingOlder == 3`; without the key → `0`.
  - `InboxCenterTests.testBadgeCountsNew`: a feed with folders `waiting` 7, `waitingOlder` 4 → `badge(capability: "on") == 3`; before any feed → `0`.
  - `InboxListScreenTests.testOlderFoldOpensInPlace`: All with 2 older rows → the waiting section ends with `.olderFold(count: 2, isOpen: false)` and no older row; with `olderOpen: true` → `.olderFold(isOpen: true)` followed by the 2 rows; under a folder filter → no fold item.
  - `InboxListScreenTests.testAllRowNumberIsNew`: filter list All row `number == newBadge`, `waits == (newBadge > 0)`.
  - `InboxTabWiringTests`: badge expectations switched to New where its feeds carry older rows (no other change).
- [ ] **Step 2: Run to fail** — `make mobile-test MOBILE_FILTER='HubTransportTests|InboxCenterTests|InboxListScreenTests|InboxTabWiringTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces; `make mobile-gen` after adding the test file.
- [ ] **Step 4: Run to pass** (same command), then `make mobile-build`.
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Look at the screen** — add a demo feed `DemoSeed.Inbox.olderFoldFeed(now:)` (`WatchtowerMobile/Sources/App/DemoSeed+Inbox.swift`: 7 New rows, older Slack drafts summing to "Older than 7 days · 234" with a cut part, sample names only) reachable through the app's existing demo mode; `make mobile-build`, boot `SIM`, launch in demo mode, open Inbox (All), and save `xcrun simctl io booted screenshot <scratch>/phone-inbox-older.png` with the fold closed and a second one after tapping it. Compare both with `docs/design/mockups/home-switches/state-phone-inbox-older.png` (badge = New count, fold line at the group's end, header unchanged); fix until they match. Both PNG paths go into the hand-back, and the task reviewer and the controller look at them before the task is `done`.
- [ ] **Step 7: Commit** — `feat(mobile): New-only Inbox badge and the Older fold under All`.

---

### Task 5: Mac Inbox list — the Older fold

**Depends on:** Task 2

**Guards touched:** STRIP-03 (⌘↩ presses only what is drawn; `ShownPrimary` untouched), APPROVAL-01.

**Files:**
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/ActionStripViewModel.swift` (`olderOpen`, `ListKey` gains it, `listModel` passes it, `listEntries` include the fold's entries, open-on-selection rule)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/ActionStripViewModel+ListKeys.swift` (`shownListEntries` adds the fold's entries only while open)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/Actions/ActionStripViewModel+HomeOpen.swift` (`openFromHome(cardID:replyTo:openOlder:)`)
- Modify: `WatchtowerDesktop/Sources/Views/Inbox/List/InboxListPanel.swift` (draws the fold line at the end of Waiting for you, like the card's "▸ N more threads" fold control; the older rows under it while open)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeWaitingZoneView.swift` (`HomeInboxDestination.allOlder`, new case), `WatchtowerDesktop/Sources/App/AppState+HomeInbox.swift` (`openInboxFromHome(.allOlder)` → `openFromHome(cardID: nil, replyTo: nil, openOlder: true)`)
- Create: `WatchtowerDesktop/Tests/InboxListKeysTests.swift`
- Test: `WatchtowerDesktop/Tests/InboxListPanelTests.swift`

**Interfaces:**
- Consumes: `InboxListModel(olderOpen:)`, `InboxListGroup.olderFold`.
- Produces:
  - `package var olderOpen: Bool` on `ActionStripViewModel` (view state, never persisted, `false` at launch); `package func toggleOlderFold()`.
  - Rule: whenever `selectedEntryID` names an entry in the waiting group's `olderFold.entries` while `listFilter == .all`, set `olderOpen = true` and scroll the row into view (only when the selection changes or a read moves the selected row into the fold — never as a standing condition, so the owner can close it; run where `earlierOpenedByRoute` is set today, line ~1151, and after `selectListEntryNow`). A reload never sets it false; when the model's `olderFold` becomes nil, `olderOpen` resets to false.
  - Closing with the selection inside: `toggleOlderFold()` while `selectedEntryID` is in `olderFold.entries` closes the fold and moves the selection to the last New row of the waiting group (or clears it when there is none, the pane showing its no-selection state), so a selection is never hidden and the fold does not reopen. Test: `InboxListPanelTests.testClosingFoldWithSelectionInsideMovesSelection` (selected older row → toggle → `olderOpen == false`, selection = last New row; with no New rows → selection nil).
  - `package func openFromHome(cardID: String?, replyTo: Int?, openOlder: Bool = false) async`.
  - `enum HomeInboxDestination { case inbox, all, allOlder, card(String), reply(cardID: String, itemID: Int) }`.

- [ ] **Step 1: Write the failing tests**
  - `InboxListPanelTests.testOlderFoldOpensInPlace`: All with 3 older rows → one "Older than 7 days · 3" line, no older row drawn; tap it → the line reads ▾ and the 3 rows are drawn with their own buttons (Approve kept); tap again → closed. Under Needs approval → no line.
  - `testHomeMoreOpensOlder`: `openInboxFromHome(.allOlder)` → filter All on screen, `olderOpen == true`, saved filter unchanged.
  - `testReviewFromHomeOpensFoldOnTheRow`: `openFromHome(cardID: <older card>)` → after the read, that row selected and `olderOpen == true`.
  - `testSelectedRowAgingIntoOlderOpensFold`: a selected New row; the next feed marks it older → `olderOpen == true`, selection unchanged.
  - `testFoldStaysOpenOnReload`: open the fold, receive a new feed with older rows → still open; a feed with no older row → `olderOpen == false`.
  - `InboxListKeysTests.testArrowsSkipClosedOlderFold`: rows N1, N2 + closed fold (O1, O2), selection N2 → `adjacentListEntryID(1) == nil`; with the fold open → `O1`; the fold line is never returned.
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='InboxListPanelTests|InboxListKeysTests|HomeWaitingInboxTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run to pass** (same command; `HomeWaitingInboxTests` must stay green).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(desktop): Inbox list folds rows older than 7 days under All`.

---

### Task 6: Home skeleton — grid, switches, header

**Depends on:** none

**Files:**
- Create: `WatchtowerDesktop/Sources/Views/Home/HomeGridLayout.swift`
- Delete: `WatchtowerDesktop/Sources/Views/Home/HomeRowsLayout.swift`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Models/HomeSwitches.swift`
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/HomeAge.swift`
- Modify: `WatchtowerDesktop/Sources/Services/HomeCenter.swift` (`HomeSwitchStore` in the same file as `GettingReadyStore`; `HomeCenter.switches`, `setSwitches(_:)`; init gains `switchStore: HomeSwitchStore`)
- Modify: `WatchtowerDesktop/Sources/App/AppState.swift:74` (builds `HomeSwitchStore(defaults: homeDefaultsOverride ?? .standard)`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/Home.swift` (`HomeLink.calendar`, `HomeLink.workbenchWaiting(projectID: Int64)`), `WatchtowerDesktop/Sources/App/AppState+Home.swift` (their routing); Test: `WatchtowerDesktop/Tests/HomeLinkRoutingTests.swift` (new)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (`HomeContent`: `grid(_:)` on `HomeGridLayout` with each existing block tagged by slot; `switches: HomeSwitches` + `onSwitches: (HomeSwitches) -> Void`; remove `helpLine` and `onAsk`; `HomeZone` loses `minHeight` and `maxHeight: .infinity`; delete `HomeTile`)
- Modify: `WatchtowerDesktop/Sources/Views/Home/WorkbenchZoneView.swift`, `WatchmanHomeRow.swift`, `NumbersZoneView.swift` (drop `minHeight: HomeTile.minHeight`)
- Create: `WatchtowerDesktop/Tests/HomeSwitchStoreTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests+Grid.swift`, `WatchtowerDesktop/Tests/Core/HomeAgeTests.swift`
- Modify: `WatchtowerDesktop/Tests/HomeViewTests.swift` (delete the H2 row tests `testTilesShareOneHeight`, `testRowOneIsWaitingThenBrief`, `testNarrowWindowStacksInOrder`, which the grid tests replace; keep the `HomeColumnsLayout` tests — `ProjectDetailView` still uses it)

**Interfaces:**
- Produces (Core, `HomeSwitches.swift`):
  - `package enum HomeWaitingView: String, Sendable { case new, older }`, `package enum HomeDayView: String, Sendable { case today, tomorrow, week }`, `package enum HomeNumbersView: String, Sendable { case today, week }`.
  - `package struct HomeSwitches: Equatable, Sendable { var waiting: HomeWaitingView = .new; var day: HomeDayView = .today; var numbers: HomeNumbersView = .today }`.
- Produces (Core, `HomeAge.swift`): `package enum HomeAge { static func short(from: Date, now: Date) -> String }` — "N min" under 60 min (≥ 1), "N h" under 24 h, else "N d"; floors.
- Produces (Desktop): `@MainActor final class HomeSwitchStore { static let waitingKey = "home.waiting.view"; static let dayKey = "home.day.view"; static let numbersKey = "home.numbers.view"; init(defaults: UserDefaults = .standard); var switches: HomeSwitches { get }; func write(_ switches: HomeSwitches) }` — `write` sets only the keys whose value differs from what it last read; a missing key, another type or an unknown string reads that switch's default and logs once per launch per key (`Logger(subsystem: Constants.bundleID, category: "home")`, key name only), leaving the stored value in place.
- Produces (`Models/Home.swift`, `App/AppState+Home.swift`): `HomeLink.calendar` → `selectedDestination = .calendar`; `HomeLink.workbenchWaiting(projectID: Int64)` → Workbench tab, that workbench selected, `workbenchesViewModel.showWaitingForYou(projectID:)`. Test: `HomeLinkRoutingTests.testCalendarAndWorkbenchWaitingRoute`.
- Produces: `HomeCenter.switches: HomeSwitches` (observable, read from the store at init); `HomeCenter.setSwitches(_ next: HomeSwitches)` (assigns and calls `store.write`).
- Produces (`HomeGridLayout.swift`):
  - `enum HomeGridSlot: Hashable { case waiting, workbench, day, learn, watchman, numbers }`; `extension View { func homeGridSlot(_ slot: HomeGridSlot) -> some View }` (a `LayoutValueKey`).
  - `struct HomeGridHeights: Equatable { var waiting: CGFloat; var workbench: CGFloat?; var dayFloor: CGFloat; var dayNatural: CGFloat; var learn: CGFloat?; var watchman: CGFloat; var numbers: CGFloat? }` (nil = the block is absent).
  - `struct HomeGridLayout: Layout { var spacing: CGFloat; static func frames(width: CGFloat, spacing: CGFloat, heights: HomeGridHeights) -> [HomeGridSlot: CGRect] }`. The Layout measures each slot at its column width with a nil height (natural) and Day also with height 0 (its floor: `HomeDayZoneView` sets its own `minHeight` to its floor), then places each subview at `frames(...)`.
  - Frames rule (two columns, `width ≥ HomeContent.twoColumnWidth`):

```
left = round((width − spacing) · 3/5); right = width − spacing − left
leftNatural = waiting + (workbench.map { spacing + $0 } ?? 0)
rows = max(leftNatural, dayFloor)          // dayNatural never enters
last left block (workbench, else waiting) gets + (rows − leftNatural)
day = (left + spacing, 0, right, rows)
y3 = rows + spacing
learn present: rightSide = watchman + spacing + (numbers ?? 0)   // numbers nil → watchman alone
               h3 = max(learn, rightSide); learn = h3; watchman natural at top;
               numbers = h3 − watchman − spacing (Watchman never stretches)
learn absent:  numbers left (left, h3), watchman right (right, h3), h3 = max(numbers, watchman)
narrow: one column in order waiting, day (max(dayFloor, dayNatural)), workbench, learn, watchman, numbers; natural heights
```

  - `HomeZone` fills the height the grid proposes (`.frame(maxWidth: .infinity, alignment: .topLeading)` plus the proposed height), so only the blocks the frames rule stretches grow.

- [ ] **Step 1: Write the failing tests**
  - `HomeSwitchStoreTests.testDefaults`: empty suite → `HomeSwitches()` (`.new`, `.today`, `.today`), no key written.
  - `testRemembered`: `write(HomeSwitches(waiting: .older, day: .week, numbers: .week))` → a new store on the same suite reads it back; only changed keys were written (a write with one change sets one key).
  - `testUnknownValueReadsDefault`: `home.waiting.view = "later"`, `home.day.view = 3` (Int), `home.numbers.view` missing → `.new`, `.today`, `.today`; the stored `"later"` and `3` are still there after the read; the log callback fired once per bad key across two reads.
  - `HomeAgeTests.testShortAges`: 25 min → "25 min", 3 h 10 min → "3 h", 2 d 5 h → "2 d", 30 s → "1 min".
  - `HomeViewTests+Grid`: `testGridLeftColumnSetsRowHeight` (waiting 300, workbench 200, dayFloor 400 → day height 520, workbench 200); `testGridDayNeverDrivesRowHeight` (dayNatural 1200 → day height still 520); `testGridLeftShorterThanDayFloorStretchesLastLeftBlock` (no workbench, waiting 260, dayFloor 430 → waiting frame 430); `testGridRowThreeNumbersTakesDifference` (learn 300, watchman 60, numbers 120 → numbers 220, watchman 60); `testLearnHiddenRowThreeNumbersLeftWatchmanRight` (learn nil → numbers x 0 width left, watchman x left+spacing, both height max); `testGridColumnsThreeToTwo` (width 1000, spacing 20 → 588 / 392); `testNarrowOrder` (width 800 → y order waiting < day < workbench < learn < watchman < numbers); `testHeaderShowsHomeAndDateOnly` (texts "Home", "Tuesday, December 8"; no text containing "Good"); `testNoHelpLine` (no "Stuck?" text, no "User Guide" link).
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='HomeSwitchStoreTests|HomeViewTests|HomeAgeTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces; wire `HomeView` to pass `appState.homeCenter.switches` / `setSwitches`.
- [ ] **Step 4: Run to pass** (same command, plus `HomeCenterTests`).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): aligned two-column grid and remembered switches`.

---

### Task 7: Waiting for you — New / Older

**Depends on:** Task 2, Task 6

**Guards touched:** STRIP-03 (Approve only through `InboxRowActions.approveDigest`, unchanged), APPROVAL-01 (Home hides no approval: Older lists them).

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeWaitingZoneView.swift` (`HomeWaitingModel`, `HomeWaitingZoneView`)
- Modify: `WatchtowerDesktop/Sources/Services/HomeInboxCenter.swift` (`state(now:)`; records for every New approval row)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (Waiting slot gets `switches.waiting` and `onSwitches`)
- Create: `WatchtowerDesktop/Tests/HomeWaitingModelTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests+Waiting.swift`
- Test: `WatchtowerDesktop/Tests/HomeWaitingInboxTests.swift`

**Interfaces:**
- Consumes: `InboxListEntry.older/.stamp`, `InboxListGroup.olderFold`, `InboxRootModel.newBadge`, `Approval.recipient`, `HomeAge.short`, `HomeWaitingView`, `HomeGridLayout` fill.
- Produces:
  - `HomeWaitingModel` (replaces `rows/count/more`): `let newRows: [HomeWaitingRow]` (newest first by `entry.stamp`, nil stamps last, ties in list order), `let olderRows: [HomeWaitingRow]` (oldest first, nil last; every press `.review`), `let newCount: Int` (`InboxRootModel(feed:, platform: .mac).newBadge`), `let olderCount: Int` (Σ shown folders' `waitingOlder`), `let showsDismiss: Bool` (`!HomeDismissPlan.ids(feed).isEmpty` — Task 8 adds the type; until then `false`), `func rows(_ view: HomeWaitingView, cap: Int) -> [HomeWaitingRow]`, `func more(_ view: HomeWaitingView, cap: Int) -> Int` (`newCount − shown` / `olderCount − shown`, never below 0), `static let rowsShown = 5`, `static func rowCap(available: CGFloat, chrome: CGFloat, rowHeight: CGFloat) -> Int` (`max(5, floor((available − chrome) / rowHeight))`), `static func newApprovalIDs(_ feed: Feed, now: Date) -> [Int64]` (replaces `shownApprovalIDs`).
  - `HomeWaitingRow` gains `let who: String` (Slack approval with a non-empty `recipient` → "→ " + recipient; else `entry.title`) and `let age: String` (due reminder → its time "HH:mm" in the calendar's zone; else `HomeAge.short(from: stamp, now:)`, "" without a stamp).
  - `HomeWaitingZoneView(state:view:onView:onAct:onOpen:onRetry:onDismiss:)`: header `KitSegmentedPicker` segments "New · N" / "Older · M" (counts hidden while `readFailed`, segments greyed via `.disabled`), "Inbox ›"; the view measures the height the grid gives it (`onGeometryChange`) and uses `rowCap`.
  - Every row button `.kitSecondary`; Older ages in `Tone.warning`.

- [ ] **Step 1: Write the failing tests**
  - `HomeWaitingModelTests.testNewestFirst`: three New rows stamped 3 h, 25 min, 2 d ago (an approval, a reminder, a thread row) → order 25 min, 3 h, 2 d.
  - `testOlderOldestFirstReviewOnly`: two older approvals → oldest first, both `press == .review` even when the gate would allow Approve.
  - `testRowWithoutStampSortsLast` (Review Focus 1): a row with nil stamp is last in New, `age == ""`.
  - `testSlackDraftNamedByRecipient`: `send_slack_message` with `recipient "#release-acme"` → `who == "→ #release-acme"`; `recipient ""` → `who == entry.title`; never "Send to Slack" when a recipient exists.
  - `testMoreCountsFromGo`: `newCount` 12, 5 shown → `more(.new, cap: 5) == 7`; `olderCount` 234 → `more(.older, cap: 5) == 229`.
  - `testRowCap`: available 600, chrome 80, row 40 → 13; available 100 → 5.
  - `HomeWaitingInboxTests.testNewCountIsTheBadge`: N == `ActionStripViewModel.sidebarBadge(feed)` for the same feed.
  - `testCountsIgnoreTheInboxFolder`: Inbox open on a folder (`listFilter = .folder(id)`) → N and M unchanged.
  - `testRowMovesToOlderOnTheNextRead`: the second read marks the row older → it leaves `newRows`, joins `olderRows`, N −1, M +1.
  - `HomeViewTests+Waiting`: `testWaitingSwitchViews` (New shows the lead-less list and the older hint "234 older than 7 days are under Older."; Older shows the lead line); `testAllClearWithOlderHint` ("All clear — nothing waits for you." then the hint); `testOlderEmpty` ("Nothing older than 7 days."); `testOlderReadFailedNeverEmpty` (readFailed + `.older` → "Couldn't read the Inbox." + Retry, no "Nothing older"); `testWaitingReadFailed` kept; `testMoreNewOpensAll` ("7 more new ›" → `.all`); `testMoreInInboxOpensOlder` ("229 more in Inbox ›" → `.allOlder`); `testNoPrimaryOnRows` (no `.kitPrimary` button in the Waiting zone); `testWaitingFillsDayFloorWhenWorkbenchHidden` (given 600 pt and 20 New rows, the zone draws `rowCap(600, …)` rows and "N more new ›" counts the rest; with 3 rows, 3 rows and no more line); `testPressWritesWaitingKey` (selecting "Older" calls `onSwitches` with `.older` only).
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='HomeWaitingModelTests|HomeWaitingInboxTests|HomeViewTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run to pass** (same command).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): Waiting for you splits New and Older`.

---

### Task 8: Dismiss all older than 30 days

**Depends on:** Task 7

**Guards touched:** AGENT-05/07, STRIP-03, APPROVAL-01 — Home adds no write path: each reject is the existing `inbox.act approval reject`. `TestAgent05_*`, `TestAgent07_*`, `TestApproval01_*` run unchanged (Go tests for this path are in Task 1).

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/HomeDismissPlan.swift`
- Modify: `WatchtowerDesktop/Sources/Services/HomeInboxCenter.swift` (dismiss state and run)
- Modify: `WatchtowerDesktop/Sources/App/AppState+HomeInbox.swift` (wires `readFresh`, `reject`, `refreshAfterDismiss`)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeWaitingZoneView.swift` (Older's Dismiss button, dialog, progress, lines)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (passes the dismiss state and closures)
- Create: `WatchtowerDesktop/Tests/Core/HomeDismissPlanTests.swift`, `WatchtowerDesktop/Tests/HomeInboxCenterTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests+Dismiss.swift`
- Test: `WatchtowerDesktop/Tests/HomeCenterSurvivesNavigationTests.swift`

**Interfaces:**
- Consumes: `HomeWaitingModel.showsDismiss`, `InboxListModel` (All scope, Mac, no hidden rows), `InboxTowerWrites`, `TowerClient.act`, `RefusalCode.changed`.
- Produces:
  - `package enum HomeDismissPlan { static func ids(_ feed: Feed) -> [Int64] }` — the waiting group under `.all` (entries + `olderFold.entries`) of `InboxListModel(feed:, filter: .all, platform: .mac, hidden: InboxHiddenRows(), now: builtAt)`; keep entries with `cardClass == .approval` and `card.approval?.status == "pending"`; id = `a<id>` card → that id, else the card's `.action` ref id (the rule of `InboxRowActions.actionID`); stamp = the entry's `stamp`; keep `stamp < builtAt − 30×24h`; oldest first; unique ids. Empty when `builtAt` does not parse.
  - `enum HomeDismissStep: Equatable { case done, skipped, failed }` (Desktop, in `HomeInboxCenter.swift`).
  - `HomeInboxCenter.init(readFeed:readRecords:send:retryTower:readFresh: @escaping () async -> Feed?, reject: @escaping (Int64) async -> HomeDismissStep, refreshAfterDismiss: @escaping () async -> Void)`.
  - `struct HomeDismissState: Equatable { var confirm: [Int64]?; var progressDone: Int?; var progressOf: Int?; var readFailed = false; var resultLine: String? }` — exposed as `HomeInboxCenter.dismiss: HomeDismissState` (observable); `progressDone != nil` = a run is going.
  - `func planDismiss() async` (fresh read via `readFresh`; nil → `readFailed = true`, no dialog; K = 0 → nothing, `refresh()`; else `confirm = ids`); `func confirmDismiss() async` (rejects exactly `confirm`'s ids oldest first, one at a time, counting `done`/`skipped`/`failed`; a second call while running returns at once; then one `refreshAfterDismiss()` and one `refresh()`; `resultLine` = "Dismissed D of K. F couldn't be dismissed." only when F > 0, D = done count); `func cancelDismiss()`; Retry = `planDismiss()`.
  - App wiring: `readFresh` = `HomeInboxCenter.readAside(towerClient)` (never `feed(strip:aside:)`); nil when `screenTower == nil`. `reject(id)`: no tower → `.failed` at once (no CLI); else `towerClient.act(.inboxAct…)` with `ActRequest(target: "a\(id)", verb: .approval, params: ActParams(approvalVerb: .reject))` → `.ok` (already or not) = `.done`, `.refused` with code `.changed` = `.skipped`, anything else `.failed`. `refreshAfterDismiss` = `actionStripViewModel?.refresh()` when attached, else `sidebarCountsViewModel?.refresh()`.

- [ ] **Step 1: Write the failing tests**
  - `HomeDismissPlanTests.testOnlyPendingApprovalsOlderThanThirtyDays`: builtAt T; pending approvals at T−31 d and T−29 d, a failed approval at T−40 d, a reminder at T−40 d, a thread row at T−40 d → `[id(T−31d)]`.
  - `testRecipeDrawnRowsIncluded`: a recipe card whose `.action` ref is stamped T−35 d → its action id.
  - `testOldestFirst`: three qualifying → ascending stamps.
  - `testPlanIsFixedAtThePress` (spec `planIsFixedAtThePress`): the plan from feed F1 is unchanged when a later feed F2 adds a 31-day row; `ids(F1)` is what the center rejects.
  - `testPlannedFromTheFeedItIsGiven`: two feeds → two plans; no global state.
  - `testHiddenFolderIsNotPlanned` (Review Focus 3): a qualifying approval in a hidden folder is not in the plan.
  - `HomeInboxCenterTests.testDismissIgnoresTheInboxFolder`: Home's shown feed is a folder-narrowed one; `readFresh` returns the whole feed → `confirm` holds every qualifying id of All; `readFeed` was not used for the plan.
  - `testDismissReadFailedSendsNothing`: `readFresh` nil → `readFailed == true`, `confirm == nil`, `reject` never called, Home's `feed` and `readFailed` (the shown read's) unchanged.
  - `testDismissPartlyFails`: steps `.done, .failed, .done` → `resultLine == "Dismissed 2 of 3. 1 couldn't be dismissed."`.
  - `testDismissSkipsADecidedRow`: steps `.done, .skipped` → no result line; `reject` called twice.
  - `testDismissTwiceSendsOnce`: two concurrent `confirmDismiss()` → each id rejected once.
  - `testDismissWithoutTowerSendsNothing`: app-wiring reject with no tower → `.failed`, no `TowerClient` call, no CLI.
  - `testDismissLargePlanCountsUp` (Review Focus 2): K = 250 → `progressDone` observed 1…250 in order, `progressOf == 250` throughout, button disabled until the end.
  - `testZeroPlanOpensNoDialog`: fresh plan empty → `confirm == nil`, one `refresh()`.
  - `HomeCenterSurvivesNavigationTests.testDismissSurvivesNavigation`: start a run, drop the Home view (navigate away), finish the steps → `HomeInboxCenter.dismiss` holds the result when Home is shown again.
  - `HomeViewTests+Dismiss`: `testDismissButtonOnlyWithOldProposals` (Older + `showsDismiss` → "Dismiss all older than 30 days"; New → none); `testDismissConfirmationText` (title "Dismiss 3 proposals older than 30 days?", message, buttons "Dismiss 3" destructive and "Cancel"); `testDismissProgressDisablesButton` ("Dismissing… 2 of 3", disabled); `testDismissPartialLine`; `testDismissReadFailedLine` ("Couldn't read the Inbox." + Retry under the button, Older rows still shown).
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='HomeDismissPlanTests|HomeInboxCenterTests|HomeCenterSurvivesNavigationTests|HomeViewTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces; set `HomeWaitingModel.showsDismiss` from `HomeDismissPlan.ids`.
- [ ] **Step 4: Run to pass** (same command, plus `HomeWaitingInboxTests`).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): dismiss proposals older than 30 days from Older`.

---

### Task 9: Day — timeline, Tomorrow, Week

**Depends on:** Task 6

**Guards touched:** PROJ-01 — `dueTargets` keeps `project_id IS NULL` and its `// BEHAVIOR PROJ-01` marker while its bound widens to the end of tomorrow; `HomeFeedQueriesTests.testProj01_FeedNeverReturnsAProjectTarget` runs unchanged.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/HomeDayBuilder.swift` (`HomeDayBuilder`, `HomeDay`, `HomeDayTimeline`, `HomeTimelineMeeting`, `HomeWeekSummary`, `HomeWeekDay`, `HomeNextMeeting`, `HomeDayScroll`, `HomeWeekExpansion`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/HomeFeedQueries.swift` (window, `isShownAllDay`, `allDayEvents`, `nextMeetingEvent` look-ahead, `dueTargets` bound `tomorrow + "T24:00"`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Services/HomeFeedBuilder.swift` (`HomeFeed.due` keeps overdue + today; new `HomeFeed.dueTomorrow`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/HomeFeed.swift` (`dueTomorrow: [FeedDue]`), `WatchtowerDesktop/Sources/WatchtowerCore/Models/Home.swift` (`HomeSnapshot.day: HomeDay`; consumes `HomeLink.calendar` from Task 6)
- Rename/rewrite: `WatchtowerDesktop/Sources/Views/Home/HomeBriefZoneView.swift` → `HomeDayZoneView.swift` (`HomeBriefOfTheDay`, `HomeBriefPart`, `HomeBriefState`, `FeedTime` kept; `readinessLine`, `failedParts` become `HomeDayZoneView` statics)
- Modify: `WatchtowerDesktop/Sources/Services/HomeCenter.swift` (`makeSnapshot` builds `day`), `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (Day slot)
- Create: `WatchtowerDesktop/Tests/Core/HomeDayBuilderTests.swift`, `WatchtowerDesktop/Tests/Core/HomeWeekSummaryTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests+Day.swift`
- Modify: `WatchtowerDesktop/Tests/Core/HomeFeedQueriesTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests.swift` (remove the Brief-of-the-day tests the Day tests replace: `testBriefOfTheDayBeforeBriefAndOnReadFailure` → `testDayReadFailedNeverEmpty`, `testBriefWithoutMeetingsHasNoMeetingsLine`, `testTomorrowTitleNeverToday`)

**Interfaces:**
- Produces (Core):
  - `HomeFeedData` gains `allDayEvents: [CalendarEvent]` and `nextMeetingEvent: CalendarEvent?`; `HomeFeedQueries.isShownAllDay(_ event: CalendarEvent) -> Bool` (all-day, not cancelled, not declined). Window: from `min(weekStart(now), startOfDay(now))` to `max(weekStart + 7 d, startOfDay(now) + 2 d)`; the look-ahead reads the first shown timed event starting after `now` and before `now + 14 d`.
  - `HomeDayBuilder.weekStart(containing: Date, calendar: Calendar) -> Date` (Monday 00:00 local, C2).
  - `HomeDayBuilder.timeline(day: Date, events: [CalendarEvent], allDay: [CalendarEvent], now: Date, calendar: Calendar) -> HomeDayTimeline`.
  - `HomeDayBuilder.week(events: [CalendarEvent], now: Date, calendar: Calendar) -> HomeWeekSummary`.
  - `HomeDayBuilder.nextMeeting(_ event: CalendarEvent?, calendar: Calendar) -> HomeNextMeeting?` (line "Next meeting: Mon 14, 09:30 Release sync").
  - `HomeDayBuilder.day(_ data: HomeFeedData, now: Date, calendar: Calendar) -> HomeDay` with `today`, `tomorrow: HomeDayTimeline`, `week: HomeWeekSummary`, `nextMeeting: HomeNextMeeting?`.
  - `HomeDayTimeline { day: Date; hours: [Date]  // hour starts, from Calendar (23/25 on DST); meetings: [HomeTimelineMeeting]; allDayLine: String?; nowLine: Date?  // only when day is today; overlapLines: [String]; titleLine: String; isEmpty: Bool }`.
  - `HomeTimelineMeeting { id: String; title: String; start: Date; end: Date; column: Int; columns: Int; overlaps: Bool; label: String; link: HomeLink }` — `label` "09:30 Budget review", past midnight "23:00 → 01:30 Release window" (clipped at 24:00) and "→ 01:30 Release window" on the next day (from 00:00).
  - Range rule: hour floor of the first timed meeting's start − 1 h … hour ceiling of the last end + 1 h; on today also through `now`; clamped to the day's `Calendar` start and next day start.
  - Overlap: two meetings overlap when `a.start < b.end && b.start < a.end`; overlapping meetings get columns side by side; overlap line "16:00 Contractor call overlaps Budget review" (the later-starting meeting first).
  - `HomeWeekSummary { start: Date; end: Date; days: [HomeWeekDay]; meetings: Int; hours: Double; titleLine: String }`, `HomeWeekDay { date: Date; title: String  // "Mon 7"; meetings: Int; overlaps: Int; span: String?  // "09:30 – 17:00"; isToday: Bool }` — a meeting counts on the day it starts.
  - Title lines exactly as in Global Constraints; hours rounded to 0.5 and printed "3 h", "1.5 h".
  - `enum HomeDayScrollEvent { case opened, switched, dateRolled, minuteTick, dataReload, expanded(Date), collapsed }`; `enum HomeDayScroll { static func target(_ event: HomeDayScrollEvent, view: HomeDayView, today: HomeDayTimeline, tomorrow: HomeDayTimeline) -> HomeDayScrollTarget? }` — opened/switched/dateRolled → now line (Today), first meeting (Tomorrow), top (Week); `.expanded(d)` → that week row; minuteTick/dataReload/collapsed → nil (keep position).
  - `enum HomeWeekExpansion { static func toggle(_ current: Date?, tapped: Date) -> Date?; static func kept(_ current: Date?, in week: HomeWeekSummary) -> Date? }`.
- Produces (Desktop): `HomeDayZoneView(day:feed:state:view:onView:onLink:onOpenBrief:onRetry:calendar:)`; header `KitSegmentedPicker` Today/Tomorrow/Week + "Calendar ›" (`HomeLink.calendar`); fixed header and title line, body in a `ScrollView` (overlay indicator) with `ScrollViewReader` driven by `HomeDayScroll`, lines under it pinned; `@State expandedDay: Date?` (never persisted); `.frame(minHeight: floor)` where floor = header + switch + 6 × 44 pt + lines under. Hour height: `HomeDayBuilder.hourHeight(bodyHeight: CGFloat, hours: Int) -> CGFloat` = max(44, bodyHeight ÷ hours); the timeline fills the body with no band under it, and the body scrolls only when the result is 44 and hours × 44 > bodyHeight. Tests (`HomeDayBuilderTests`): `testHourHeightStretchesToBody` (body 440, 5 hours → 88), `testHourHeightNeverBelow44` (body 300, 10 hours → 44); Desktop `HomeViewTests.testTimelineFillsDayHeight` (no empty band: the last hour row's bottom equals the body's bottom when hours × 44 < body). Week rows are `.kitRow(isSelected: day.isToday)` with a chevron (`IconSize.chevron`, `chevron.right` / `chevron.down`). `failedParts(_ feed: HomeFeed, _ state: HomeBriefState, view: HomeDayView) -> Set<HomeBriefPart>`: calendar in every view, targets always, brief only on Today.

- [ ] **Step 1: Write the failing tests**
  - `HomeDayBuilderTests`: `testRange` (meetings 10:00–11:00 and 15:30–16:00, now 09:00 → hours 09:00…17:00); `testRangeReachesNowOnToday` (now 19:20 → through 20:00); `testOverlapsInColumns` (14:00–15:00 and 14:30–15:30 → columns 0/1 of 2, both `overlaps`, one overlap line); `testNowLineOnlyToday`; `testNoEvents` (`isEmpty`, no hours, `nextMeeting` line when an event exists within 14 d, nil past 14 d); `testAllDayOnly` (`allDayLine == "All day: Company offsite, Colleague B out"`, `isEmpty`); `testPastMidnight` (23:00–01:30 → today's label "23:00 → 01:30 Release window" ending at 24:00; tomorrow's "→ 01:30 Release window" from 00:00); `testDstDay` (a Europe/Berlin spring-forward day with meetings 00:30–04:30 → no duplicated or missing hour start, 23-hour day yields hour starts from `Calendar`); `testNextMeetingWithinFourteenDays`; `testAnyWeekdayTimeline` (Thursday of the current week builds; `nowLine == nil` unless that day is today); `testOverdueLineWhenTargetsAreOverdue` (feed with an overdue target → `HomeFeed.due` has `overdue == true` entry and the Overdue line renders; none → no Overdue line); `testTitleLines` (the three exact strings of Global Constraints for a sample day).
  - `HomeWeekSummaryTests`: `testMondayToSunday` (a Sunday `now` with a US locale calendar → days Mon…Sun of the week containing it); `testCountsAndOverlaps`; `testTodayFlagged`; `testNoMeetingsDay` (`span == nil`); `testPastMidnightCountsOnItsStartDay` (Review Focus 4).
  - `HomeFeedQueriesTests.testWindowCoversWeekAndTwoDays`, `testDueTomorrowRead` (a target due tomorrow is read; a project target due tomorrow is not).
  - `HomeViewTests+Day`: `testWeekDayExpandsInline` (tap "Thu 10" → its timeline drawn under the row; tap again → gone; `onView` never called); `testWeekOneDayExpandedAtATime` (`HomeWeekExpansion.toggle` and the view: expanding Fri collapses Thu); `testWeekExpandedDayNotRemembered` (no `UserDefaults` key written; a fresh view starts collapsed); `testWeekRolloverCollapsesExpandedDay` (`kept(_:in:)` with next week's summary → nil; switch stays Week); `testWeekExpandScrollsRowIntoView` (`HomeDayScroll.target(.expanded(thu), …)` is Thu's row; grid frames for Day and Workbench unchanged); `testDayScrollsInsteadOfStretchingLeftColumn` (dayNatural ≫ left column → Day frame = left height; the Day body is a `ScrollView` and the header is outside it); `testDayScrollKeptOnRefresh` (`target(.minuteTick)` and `target(.dataReload)` are nil); `testDayScrollsToNowOnOpenAndSwitch` (`target(.opened, view: .today)` and `target(.switched, view: .today)` are the now line); `testMidnightKeepsTheSwitch` (switch `.tomorrow`, `today` moves past midnight → title line is the new tomorrow, `onView` not called); `testDayReadFailedNeverEmpty` (calendar failed → "Couldn't read today's plan." + Retry in every view, never "No meetings"); `testDayBriefFailedKeepsTimeline` (brief failed on Today → timeline shown, failure line names the brief, no "Urgent:" drawn as empty); `testDayNoMeetings` ("No meetings" + next meeting line); `testDayBeforeBrief` (readiness "Brief at 8:00 AM" in Urgent's place, "Whole brief ›" hidden); `testTomorrowLines` ("Due tomorrow:" and the overlaps line only).
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='HomeDayBuilderTests|HomeWeekSummaryTests|HomeFeedQueriesTests|HomeFeedBuilderTests|HomeViewTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run to pass** (same command; `testProj01_FeedNeverReturnsAProjectTarget` unchanged).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): Day block with Today, Tomorrow and Week`.

---

### Task 10: Workbench summary

**Depends on:** Task 6

**Guards touched:** PROJ-01 — asks and sessions read as today; the one new read is `targets.pr` of a ready session's `terminal_sessions.target_id` (see Spec ambiguities, item 3). `testProj01_*` in `Tests/Core/WorkbenchTargetExclusionTests.swift` run unchanged.

**Files:**
- Create: `WatchtowerDesktop/Sources/WatchtowerCore/Services/HomeWorkbenchSummary.swift`
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/HomeQueries.swift` (`workbench(_:lastOpened:)` also reads `sessionPRs`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/Home.swift` (`HomeWorkbenchData.sessionPRs: [Int64: String]`; `HomeSnapshot.workbenchSummary: HomeWorkbenchSummary` replacing `workbench: [HomeWorkbenchBlock]`; consumes `HomeLink.workbenchWaiting(projectID: Int64)` from Task 6)
- Modify: `WatchtowerDesktop/Sources/Services/HomeCenter.swift` (`makeSnapshot`)
- Modify: `WatchtowerDesktop/Sources/Views/Home/WorkbenchZoneView.swift` (rewritten for the summary; Coach row kept, Accept `.kitSecondary`; failure line with Retry)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (Workbench slot; `onRetryWorkbench` → `homeCenter.rereadNow()`)
- Delete if unused afterwards: `HomeWorkbenchBuilder.blocks` and `HomeWorkbenchBlock` (keep `HomeWorkbenchBuilder.link(for:)` if still referenced) and `Tests/Core/HomeWorkbenchBuilderTests.swift` cases that test only `blocks`
- Create: `WatchtowerDesktop/Tests/Core/HomeWorkbenchSummaryTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests+Workbench.swift`
- Modify: `WatchtowerDesktop/Tests/Core/HomeQueriesTests.swift`, `WatchtowerDesktop/Tests/HomeViewTests.swift` (drop `testWorkbenchBlocksShowSessionsAndAsks`; keep the coach tests with `.kitSecondary` expectations)

**Interfaces:**
- Consumes: `SessionAgentStatus` (`sessionID`, `workbenchID`, `workbenchName`, `title`, `state.kind`, `at`), `WorkbenchAskRows`, `OwnerAsk.kind`/`.createdAt`, `HomeAge.short`.
- Produces:
  - `package struct HomeWorkbenchSummary: Equatable, Sendable { ready: [HomeReadySession]; lines: [HomeWorkbenchLine]; moreLines: Int; header: String; isEmpty: Bool }`.
  - `package struct HomeReadySession { sessionID: Int64; workbenchID: Int64; title: String; detail: String  // "acme · ready to check · PR #412"; link: HomeLink  // .workbench(WorkbenchRoute(projectID:, pane: .review, subjectID: sessionID)) }`.
  - `package struct HomeWorkbenchLine { workbenchID: Int64; name: String; activity: String; oldest: String?  // "oldest 3 h"; oldestStale: Bool  // older than 7×24h; link: HomeLink  // .workbenchWaiting(projectID:) }`.
  - `HomeWorkbenchSummary.build(sessions: [SessionAgentStatus], asks: WorkbenchAskRows, prs: [Int64: String], now: Date) -> HomeWorkbenchSummary` — ready: `.readyToCheck` sessions, oldest `at` first (nil last), ≤ 3; header "R ready · W running · A asks" with R = all ready sessions, W = `.working`, A = open asks, zero parts left out; lines: one per workbench with sessions in `HomeWorkbenchBuilder.shownKinds` or open asks; activity "W running · A asks · 3 questions, 1 review" (kinds in the order question, review, check, folder; singular at 1; zero parts out); order: oldest open ask first, then workbenches without an ask by name; ≤ 5, `moreLines` the rest. PR label: digits → "PR #n"; a URL whose path ends `/pull/<n>` → "PR #n"; otherwise no PR part.
  - `HomeQueries.workbench` adds `sessionPRs`: `SELECT ts.id, t.pr FROM terminal_sessions ts JOIN targets t ON t.id = ts.target_id WHERE t.pr != ''` restricted to sessions in a workbench; a failure marks `failed` like the other reads.

- [ ] **Step 1: Write the failing tests**
  - `HomeWorkbenchSummaryTests`: `testReadyCappedAtThreeOldestFirst` (5 ready → 3, ascending `at`); `testHeaderLeavesOutZeroParts` (1 ready, 0 running, 10 asks → "1 ready · 10 asks"); `testPerWorkbenchOrderAndCap` (7 workbenches → 5 lines, oldest-ask first, ask-less by name, `moreLines == 2`); `testAskKinds` ("2 running · 4 asks · 3 questions, 1 review"); `testOldestAmberAfterSevenDays` (`oldestStale` at 7 d + 1 s, not at 7 d − 1 s); `testPRLabelFromNumberOrPullURL` (Review Focus 5: "412" → "PR #412", "https://example.com/acme/repo/pull/77" → "PR #77", "see branch" → no PR part); `testEmpty` (no sessions, no asks → `isEmpty`).
  - `HomeQueriesTests.testSessionPRsReadsBoundTargets` (a bound session with `pr "412"` → `[sid: "412"]`; unbound → absent).
  - `HomeViewTests+Workbench`: `testWorkbenchSummaryRows` (header text, "Check" is `.kitSecondary` and links to the review route, "Open ›"); `testWorkbenchLineOpensWaitingStack` (tap a line → `onLink(.workbenchWaiting(projectID:))`); `testWorkbenchReadFailed` ("Couldn't read the workbench." + Retry calls the retry closure; live sessions still drawn); `testCoachAcceptIsSecondary`; `testNoWorkbenchBlockWhenEmpty`.
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='HomeWorkbenchSummaryTests|HomeQueriesTests|HomeWorkbenchBuilderTests|HomeViewTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run to pass** (same command, plus `WorkbenchTargetExclusionTests`).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): Workbench block shows a summary`.

---

### Task 11: Learn block, links line, "Clear stale drafts" card

**Depends on:** Task 6

**Guards touched:** LEARN-01 — `TestGuideCardsValid` (`internal/learn`) and the Show me → `action` record from the owner's press only; both unchanged.

**Files:**
- Modify: `WatchtowerDesktop/Sources/Views/Home/LearnZoneView.swift` (new `struct LearnZoneView: View`, the block)
- Modify: `WatchtowerDesktop/Sources/Views/Home/LinksZoneView.swift` (unchanged API; `HomeView` passes `learn` only while the block is hidden)
- Modify: `WatchtowerDesktop/Sources/Views/Home/HomeView.swift` (Learn slot when `learn.home` is non-empty; links get `learn` when `home.isEmpty && total > 0`)
- Modify: `docs/guide/features/home.md` (the `home-clear-stale-drafts` card under Waiting for you, block exactly as the spec gives it)
- Test: `WatchtowerDesktop/Tests/LearnZoneViewTests.swift` (rewritten for the block), `WatchtowerDesktop/Tests/HomeViewTests+Learn.swift`

**Interfaces:**
- Consumes: `LearnSelection` (`home`, `total`, `seenCount`, `sections`), `LearnZoneActions.primary`, `LearnAllSheet`, `LearnText.text(_:)`.
- Produces: `LearnZoneView(selection: LearnSelection, actions: LearnZoneActions)` — header "Learn Watchtower", detail "\(home.count) of \(total − seenCount) new to you", "See all ›" opens `LearnAllSheet`; the cards side by side on `Card` surfaces with title, one line of text, the card's primary button, labelled and acting as the Learn screen's own primary for that card (`LearnPrimary`: "Show me" for `nav:`, the connect/turn-on/chat/hotkey label otherwise), calling `actions.primary(pick)`; no Got it; cards stretch to the height the grid gives.

- [ ] **Step 1: Write the failing tests**
  - `LearnZoneViewTests.testBlockShowsThreeCards` (three picks → three titles, three "Show me"); `testHeaderCounts` (total 12, seen 4, 3 picks → "3 of 8 new to you"); `testShowMeCallsPrimary`; `testButtonLabelFollowsLearnPrimary` (a `connect:` card → its connect label, a `turnOn:` card → its turn-on label, each as `LearnPrimary` gives it on the Learn screen, never "Show me"; a `nav:` card → "Show me"); `testSeeAllOpensTheSheet`; `testNoGotItOnTheBlock`; `testHiddenWithoutASelection` kept.
  - `HomeViewTests+Learn`: `testLearnHiddenShowsLink` (`home` empty, `total > 0` → no Learn block, links line ends with "Learn Watchtower", and the grid's row 3 is Numbers left / Watchman right); `testFailedCatalogNoBlockNoLink` (`learn == nil` → neither).
  - Go: `go test ./internal/learn ./docs/guide` covers the new card (`TestGuideCardsValid`).
- [ ] **Step 2: Run to fail** — `make test-swift FILTER='LearnZoneViewTests|HomeViewTests' > log 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces; add the card to `home.md`.
- [ ] **Step 4: Run to pass** — the Swift command, then `go test ./internal/learn ./docs/guide > log 2>&1; echo "exit=$?"`.
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): Learn Watchtower is a block again`.

---

### Task 12: Watchman row and Numbers Today / Week (with `usage llm --since week`)

**Depends on:** Task 6

**Guards touched:** PROJ-01 — Numbers' targets new/done keeps today's workbench-target source and query; guard tests unchanged.

**Files:**
- Modify: `cmd/usage_llm.go` (`usageLLMSince` accepts `week`; flag help "period: today, week, 7d or 30d"; error "--since must be today, 7d or 30d (or week), not %q" — keeps the substring `TestUsageLLM_RejectsUnknownPeriod` asserts)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/LLMUsageReport.swift` (`LLMUsagePeriod.week = "week"`, title "Week", `start` = Monday 00:00 local via `HomeDayBuilder.weekStart`-equivalent rule; `static let tabPeriods: [LLMUsagePeriod] = [.today, .sevenDays, .thirtyDays]`)
- Modify: `WatchtowerDesktop/Sources/Views/Usage/WatchtowerUsageView.swift:63` (`LLMUsagePeriod.tabPeriods` instead of `allCases`)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/HomeNumbersQueries.swift` (`HomeNumbersRange`, `read(_:now:calendar:range:)`; `plan5h`/`planWeek` fields, their read and `plan_usage_status` in `observedTables` removed)
- Modify: `WatchtowerDesktop/Sources/WatchtowerCore/Models/Home.swift` (`HomeNumbers.fieldNames` without plan fields; `HomeSnapshot.numbersWeek: HomeNumbers?`; `HomeSnapshot.watchmanFailed: Bool`)
- Modify: `WatchtowerDesktop/Sources/Services/HomeCenter.swift` (`HomeWatchmanRead.failed`; `rereadNumbers` reads only the range the switch shows; `spendUsageWeek = LLMUsageViewModel(period: .week)`, refreshed only while Week is shown; `aiSpend(_ view: HomeNumbersView) -> HomeAISpend`; `refreshAISpend` runs the shown period's loop only; a switch change triggers one read of the new range, and until it lands the cells keep today's first-load placeholder, never the other range's numbers). Test: `HomeCenterTests.testNumbersReadsOnlyTheShownRange` (Today shown → no week query and no week `usage llm` call; switch to Week → exactly one week read)
- Modify: `WatchtowerDesktop/Sources/Views/Home/WatchmanHomeRow.swift`, `WatchtowerDesktop/Sources/Views/Home/NumbersZoneView.swift`, `WatchtowerDesktop/Sources/Views/Home/HomeView.swift`
- Test: `cmd/usage_llm_test.go`, `WatchtowerDesktop/Tests/Core/HomeNumbersQueriesTests.swift`, `WatchtowerDesktop/Tests/HomeAISpendTests.swift`, `WatchtowerDesktop/Tests/HomeCenterTests.swift`, create `WatchtowerDesktop/Tests/HomeViewTests+WatchmanNumbers.swift`

**Interfaces:**
- Produces: `func usageLLMSince(period string, now time.Time) (time.Time, error)` — `"week"` → Monday 00:00 local of `now`'s week (Sunday → the Monday six days before).
- Produces: `package enum HomeNumbersRange: Sendable { case today, week }`; `HomeNumbersQueries.read(_ db: Database, now: Date, calendar: Calendar, range: HomeNumbersRange = .today) -> HomeNumbers` (week: Monday 00:00 → next Monday 00:00 local).
- Produces: `WatchmanHomeRow(counts:off:failed:onOpen:onTurnOn:onRetry:)`; `static let offLine = "Watchman decides for the sessions you hand to it."`, `static let quietLine = "Quiet night, nothing to decide."`, `static let failedLine = "Couldn't read last night."`; failed wins over off and quiet; Journal › hidden while off.
- Produces: `NumbersZoneView(numbers:aiSpend:view:onView:onLink:)`; title "Numbers"; `KitSegmentedPicker` Today/Week; `static func cells(_ numbers: HomeNumbers, aiSpend: HomeAISpend) -> [Cell]` — messages to me / sent; meetings "4 · 3 h" caption "meetings · 3 h"; AI spend (value is the link to Usage → Watchtower); targets new / done; meetings recorded only when > 0; a zero shows "0"; a failed field "—".

- [ ] **Step 1: Write the failing tests**
  - `TestUsageLLM_SinceWeekStartsMonday`: `now` Wed 2026-12-09 15:00 local → Mon 2026-12-07 00:00 local; Mon 00:30 → same Mon 00:00; Sun 2026-12-13 23:00 → Mon 2026-12-07 00:00. `TestUsageLLM_RejectsUnknownPeriod` unchanged and green.
  - `HomeNumbersQueriesTests.testWeekRange`: messages on Mon 09:00 and the previous Sun 23:00 → week counts only Monday's; today counts only today's.
  - `HomeCenterTests.testWatchmanReadFailedIsFlagged`: a throwing `homeNight` → `snapshot.watchmanFailed == true`, `watchmanOff == false`.
  - `HomeAISpendTests.testWeekSpendReadsSinceWeek`: the week view model's arguments are `["usage", "llm", "--since", "week", "--json"]`.
  - `HomeViewTests+WatchmanNumbers`: `testWatchmanReadFailed` ("Couldn't read last night." + Retry; no quiet line, no Turn On); `testWatchmanOffTurnOnIsTheOnlyPrimary` (Turn On `.kitPrimary`; no other `.kitPrimary` anywhere on Home); `testWatchmanQuietLine`; `testNumbersZeroShowsZero` (all-zero numbers → "0" values, switch stays Today); `testNumbersNoPlanCellAndRecordedHiddenAtZero`; `testNumbersSwitchWritesOnlyNumbersKey`; `testUsageTabHasNoWeekSegment` (Usage picker segments = Today, 7 days, 30 days).
- [ ] **Step 2: Run to fail** — `go test ./cmd -run 'TestUsageLLM' > log 2>&1; echo "exit=$?"` and `make test-swift FILTER='HomeNumbersQueriesTests|HomeCenterTests|HomeAISpendTests|HomeViewTests' > log2 2>&1; echo "exit=$?"`.
- [ ] **Step 3: Implement** per Interfaces.
- [ ] **Step 4: Run to pass** (same two commands).
- [ ] **Step 5: `make lint-diff`**
- [ ] **Step 6: Commit** — `feat(home): Numbers Today/Week and Watchman's failure line`.

---

### Task 13: Docs, inventory lines, style guide, DesignShots

**Depends on:** Tasks 1–12

**Files:**
- Modify: `docs/guide/features/home.md` (How it works for the grid; a switches paragraph; one section per block — Day replaces Daily brief, Numbers replaces Today in numbers; Dismiss; drop the help line; `home-daily-brief` → `home-day` with `replaces: [home-daily-brief]` and `changed`; `home-waiting` gets `changed` for New / Older), `docs/guide/features/inbox.md` (badge counts what waited less than 7 days, Mac and iPhone; the Older fold under All; Home's Older), `docs/guide/features/iphone.md` (badge New; the Older fold)
- Modify: `docs/features/mobile-companion.md`, `docs/features/inbox-core.md` (`newBadge`, Older flags, the fold), `docs/features/first-run.md` ("Home with switches" section after "Home H2", ask #1073, pointing to the spec), `docs/features/learn.md` (Summary and Desktop bullets), `docs/features/README.md` (first-run and learn summaries)
- Modify: `docs/design/desktop-style-guide.md:11` (the Home exception: two aligned columns at 3 : 2, Day spanning rows 1–2, row 3 Learn and Watchman/Numbers, no stretched tiles, one column below 900 pt, asks #1073, #1074)
- Modify: `docs/inventory/reaction-commands.md` (changelog: the Mac and phone badges count New only, asks #1073, #1079, no guard relaxed), `docs/inventory/inbox-folders.md` (changelog: the Older fold is under All only, never Needs approval, APPROVAL-01 intact, ask #1079), `docs/inventory/workbench.md` (changelog note under PROJ-01: Home reads `targets.pr` of a ready session's bound target for the "PR #n" label — only if the owner confirms Spec ambiguity 3; otherwise the controller removes the PR part from Task 10 before merge)
- Modify: `WatchtowerDesktop/Tests/DesignShots/DesignShotCatalog.swift`, `WatchtowerDesktop/Tests/DesignShots/DesignShotFixtures+Home.swift` (re-shoot `home-wide`, `home-narrow`, `home-waiting-all-clear`, `home-waiting-read-failed`, `home-watchman-off`; replace `home-brief-before` with `home-day-before-brief`; add `home-older`, `home-dismiss-confirm`, `home-day-tomorrow`, `home-week-expanded`, `home-learn-done`, `home-workbench-failed`, `home-watchman-failed`, `home-numbers-week`, `home-older-empty`, `home-dismiss-progress`, `home-dismiss-partial`, `home-dismiss-read-failed`, `home-workbench-empty`, `home-day-failed`, `home-day-no-meetings`, `inbox-older-folded`, `inbox-older-open`, mirroring the mockup PNGs one to one; the phone's state (`state-phone-inbox-older.png`) is checked by Task 4 Step 6's simulator screenshots, which the controller re-takes here on the merged umbrella and compares once more, since the phone has no DesignShots)

- [ ] **Step 1: Write the docs** per `docs/guide/WRITING.md`; UI words exactly as Global Constraints.
- [ ] **Step 2: Guide checks** — `go test ./docs/guide ./internal/learn > log 2>&1; echo "exit=$?"` (exit 0).
- [ ] **Step 3: Shots** — `make test-swift FILTER=DesignShotsTests > log 2>&1; echo "exit=$?"`, then `make desktop-shots DESKTOP_SHOTS=<scratch dir>` and compare each `home-*` against its mockup PNG by eye; fix fixtures, not the views, unless a view is wrong.
- [ ] **Step 4: `make lint-diff`** and `bash scripts/leak-check.sh origin/main..HEAD`.
- [ ] **Step 5: Commit** — `docs(home): Home with switches — guide, feature notes, inventory, shots`.

---

## Final gate (controller, once)

`make test`, `make test-swift`, `make lint-all` (includes `make gen-interface-check`), `make mobile-test`, `go test ./cmd/...`, `bash scripts/leak-check.sh origin/main..HEAD`, and every other job in `.github/workflows/*.yml` by its own command; a job that cannot run locally is named in the report.

## Spec ambiguities (decided here, open to the owner)

1. `HomeSwitchStore` is "built like `GettingReadyStore` (same file)", which is the Desktop target's `Services/HomeCenter.swift`, while the spec lists `HomeSwitchStoreTests` under Core. The plan keeps the store in `HomeCenter.swift`, the value types in Core, and the store tests in `WatchtowerDesktop/Tests/`.
2. The spec says Home's Review on an older proposal goes through `ActionStripViewModel.open(folder:select:)` and opens Needs approval. In the code Home's Review is `openFromHome(cardID:replyTo:)`, which always shows All. The plan keeps `openFromHome` and opens the fold on the selected older row (the spec's "a selected row is never inside a closed fold" covers it).
3. The ready-to-check "PR #412" reads `targets.pr` of a workbench session's target, a workbench-target column read by a non-board reader, while the spec states PROJ-01 intact. The plan reads only that column, keyed by session id, and asks the owner to confirm (a PROJ-01 changelog note in Task 13) or drop the PR part.
4. `Approval.Recipient` for a draft whose recipient matches several workspaces (candidates only): "", as the spec's "does not resolve" rule says (review of ask #1096).
5. Thread rows inside the Older fold: the spec does not say whether the five-thread cap applies. The plan lists every older row in the fold (no cap).
6. The Learn block's button follows `LearnPrimary` ("Show me" for a `nav:` card, the action's own label otherwise), so the label never promises something else than the press does (review of ask #1096).
7. HomeZone: "no block has `maxHeight: .infinity`" vs blocks the grid must stretch (Learn, Numbers, the left column's last block, Watchman when Learn is hidden). The plan lets `HomeGridLayout` propose the exact height and `HomeZone` fill only what it is proposed.
8. Week counts a past-midnight meeting on the day it starts only (unspecified).
9. Workbench activity kind order is unspecified; the plan uses question, review, check, folder (the spec's example order).
10. Numbers reads only the range the switch shows; a switch triggers one read of the other range (review of ask #1096).
11. `LLMUsagePeriod` is `CaseIterable` and feeds the Usage tab's picker; adding `.week` would add a segment there, so the plan adds `tabPeriods`.
12. Feed goldens: `internal/tower/api/testdata/Feed.json` is hand-maintained (no `-update`); only `inbox_feed_cases.json` regenerates with `-update`.
13. Tests the spec names in files that do not exist: `InboxCenterTests` (the phone's badge tests live in `InboxTabWiringTests`), `InboxListKeysTests`, `HomeInboxCenterTests` — created new.
14. Removing the plan cell: the plan also removes `HomeNumbers.plan5h/planWeek` and their read (no other reader); the spec only says the cell goes.

## Coverage

| Spec section / item | Task |
|---|---|
| D1 (mockup first) | done before this plan |
| D2, G1, §Layout grid, aligned edges, narrow, Day floor, C9 | 6 (frames), 9 (Day scroll), 7 (fill) |
| D3, G3, §2 Day, C2, C4, C14 | 9 |
| D4, G5, §4 Learn, LEARN-01 | 11 |
| D5, C1, C3, §1 split, §Go changes (api, inboxfeed, limit) | 1 |
| D6, C5, C15, §Dismiss, failure rows Dismiss ×8 | 8 (Go reject tests in 1) |
| D7, §Badge (Mac), C6, failure row "Badge without a tower answer" | 3 |
| D8, D9, D10, G7, §Switches, C8, header, failure row "Switch store" | 6 (switch views per block in 7, 9, 12) |
| D11 | — (approval) |
| D12, §Badge (phone), `HubTransport` `more_waiting_older` | 4 (hub record in 1) |
| D13, §8 Inbox Older fold, C17, C18, fold failure rows | 2 (model), 5 (Mac), 4 (phone) |
| D14 (Learn hidden → Numbers left, Watchman right) | 6 (frames), 11 (view) |
| D15 (Waiting fills Day's floor) | 6 (frames), 7 (row cap) |
| G2, §1 Waiting New / Older, C7 (rows), C10, Slack addressee | 7 |
| G4, §3 Workbench, C7 (Check, Accept) | 10 |
| G6, §5 Watchman, C11 | 12 |
| §6 Numbers, C16, `cmd/usage_llm.go --since week` | 12 |
| §7 Links, C13 (help line) | 6 (help line), 11 (Learn link) |
| Failure: feed read (Waiting) | 7 |
| Failure: Day refresh / calendar / brief | 9 |
| Failure: Workbench read | 10 |
| Failure: 7-day boundary, older tower | 1, 2, 7 |
| Failure: 30-day boundary | 8 |
| Failure: DST, past midnight, no events, all-day only, rollover, midnight | 9 |
| Inventory guards (APPROVAL-01, STRIP-01/02/03, AGENT-05/07, PROJ-01, LEARN-01) | named per task; changelog lines 13 |
| Tests to write — Go | 1, 12 |
| Tests to write — WatchtowerInterface | 2 |
| Tests to write — iPhone | 4 |
| Tests to write — Core | 6, 8, 9, 10, 12 |
| Tests to write — Desktop | 3, 5, 6–12 |
| DesignShots `home-*` | 13 |
| Docs to update | 11 (learn card), 13 |
