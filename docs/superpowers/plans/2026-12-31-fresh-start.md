# The fresh start: implementation plan (quiet start, Task 10)

**Spec:** [2026-12-31-fresh-start-design.md](../specs/2026-12-31-fresh-start-design.md)

Replaces the steps of Task 10 in [the quiet start plan](2026-12-27-quiet-start.md); its list of tests still holds, with the spec's changes. Decision numbers of this plan start at 140.

## Constraints

- No database but temporary test ones is ever opened. No new migration.
- Off limits until T7 merges: `ActionStripView.swift`, `InboxAuxPaneView.swift`, Tune, Learned Rules, `AppState*.swift`, `Navigation.swift`, `cmd/inbox_setup_draft.go`, `internal/inboxsetup/draft.go`, `docs/features/{README,inbox-core,files-outside-db,tower-interface}.md`, `internal/db/queued_drafts_setup_test.go`. Also others' files: `InboxListPanel.swift` (T19), `ChatReadingPlaceStore`, `ChatPanelModel`, `WorkbenchesViewModel+Tuning` (#1496), `docs/guide` (T20a).
- Guard tests of `INBOX-*`, `FOLDER-*`, `APPROVAL-01`, `AOH-01` are run, never edited.
- `T` is whole Unix seconds. "Before" is `< T` everywhere.
- Each task: tests first, then code, only the touched packages, one commit per item. Mutation checks after the commit.

## Order

Lane A: 1, then 2 → 3. Lane B: 4. Lane C: 5 → 6. Then 7. At most three agents, each in its own worktree and branch; the controller merges.

| Task | Depends on |
|---|---|
| 1. The storing time under the lock | none |
| 2. `freshstart.Run` | none |
| 3. The daemon's step | 2 |
| 4. Cards of old runs, and the host's card into a deleted folder | none |
| 5. Older rows and the gone card in Go | none |
| 6. The Mac | 5 |
| 7. Together: races, handover, documents | 1–6 |

## Task 1: The storing time under the lock

`internal/sync/search_sync.go`: `upsertSearchPage` stamps the page's messages after `Begin` returned (`BEGIN IMMEDIATE`: the lock is held), with `stampSyncedAt`; the caller no longer sets `SyncedAt`. The value's rule (C71) does not change. `message_sync.go` already does this: a test pins it.

Tests: `TestSearchPage_StampedUnderTheLock` (fetched before `T`, written after; and a write that waits while another connection holds the lock past `T`), `TestHistoryPage_StampedUnderTheLock`, `TestSearchPage_OldMessageSyncedAgain`, the existing `synced_at_test.go` unchanged.

## Task 2: `freshstart.Run`

`internal/freshstart/run.go`:

```go
// ErrLeaseLost: the fence refused; nothing was written, no error is stored
// and it does not count as a try.
var ErrLeaseLost = errors.New("the writer lease was lost")

type Options struct {
	Now   func() time.Time
	Fence func() error // asked once, under the write lock; never touches the database
}
func Run(ctx context.Context, d *db.DB, o Options) (done bool, err error)
```

- Import direction: check that `internal/db` does not import `freshstart`; the statements that need `db`'s `fault` seam live in `internal/db/fresh_start.go` as functions on `*sql.Tx`, and `Run` orders them.
- Owner email from `db.ResolveOwner().Email`, read before the transaction (one connection: a read inside would block). Empty = unknown.
- Order: `pending` again, fence, `T`, the marker with `T` (`('google', 0, 'cleared', 'inbox')`), remembered rows (`INSERT … SELECT … ORDER BY` the key: 5 times faster than unordered; events and IMAP refs read into memory, sorted, then written; the briefs dated yesterday, today and tomorrow, those that exist, as `('google', 0, 'brief', <date>)`, kind `KindBrief`), track links, items, cards of kind `inbox`, briefs, routes, folders by depth, revision, `done`.
- A calendar event whose attendees cannot be read is remembered with owner unknown, never a failure.
- A deadline of 4 s from the moment the lock is held (C147).
- On an error: a second transaction stores the step's name and SQLite's reason, cut to 200 characters, only while `pending`. If that fails too, both errors are returned. A cancelled context (the app quits) stores nothing.

Tests: `DeletesExactlyTheList` (a row in every table; a new table without one fails it; `chat_queued_drafts` with `inbox_setup.draft` unchanged), `SetupDraftStays`, `SetupDoneWhilePending`, `FaultAtEachStatement`, `ErrorCannotBeWritten`, `KilledBeforeCommit`, `OnlyOnce` (two handles at once), `NotOnANewInstall`, `LeaseLostInside`, `UsedModulesStaySetUp`, `AccountlessCalendar`, `UnreadableAttendees`, `NestedFolders`, `LinksCopied`, `WrittenRefsAreSeen` (the real `Run` in place of `clear()` in `fresh_start_detect_test.go`, so T9's whole table runs on it), `TooLongIsUndone`, `TimeOf200k` (logs the time, with the always-on triggers and without; skipped with `-short`).

## Task 3: The daemon's step

`internal/daemon/fresh_start.go`: `func (d *Daemon) FreshStart(ctx context.Context) error`, set in `cmd/sync.go` by `SetOnLeaseHeld` in place of `RematchInbox`.

- One try per process; a lease lost inside is not a try. The host's role by `offOnAOH` (fails closed).
- `RematchInbox` runs in the end whatever the clearing did, and only its error is returned: a failed clearing is logged and must not repeat at the next phase.
- The brief's gate (`shouldRunBriefingAt`) also refuses a date remembered as `KindBrief`; a read error keeps it refused. `briefingFresh` is false once `fresh_start_at` is set, and so is its Swift mirror (`FeatureReadiness.swift`, Task 6; change both together). A clearing that removed today's brief writes `last_briefing.txt` too, so the Mac's texts are right.
- The fence compares held and epoch with the ones the step began under (`leaseSnapshot`), and never calls `AutomationsWriter` (its mutex is held).

Tests: `FreshStartWaitsForTheLease` (before the first detector and any built-in; a later loss and return: no second run), `HostNeverRunsIt`, `UnreadableLinkNeverRunsIt`, `FailureLetsTheDaemonStart`, `NoSecondBriefAfterTheClearing` (made here; made on the other host; none made yet: one comes; Run Now works), `ClearedIsNotANewInstall`, `cmd/fresh_start_test.go` (the order in `runSync`: before `wireBuiltins`).

## Task 4: Cards of old runs, and the host's card into a deleted folder

- `FinishAutomationRun`: with a commit and `started_at < T`, outputs of kind `inbox` are dropped before `commitRunTx`, with one journal step, "The Inbox was cleared while this ran, so its card was not added". State, removals, reports and briefs stay. `RunFinish.Card` and `SettleStrandedEffectUnknown` are not touched (C141).
- `TestApply_CardIntoADeletedFolder` first, on today's code. If the batch waits, `internal/aoh/journal/apply.go` writes `folder_id` as NULL when that folder is not here, on the primary only and only for a card that is new there; the card then follows its route or goes to the main Inbox. If the test passes as is, only the test stays.

Tests: `RunStartedBefore` (both sides of the second, a run with no commit, system cards, a living card), the one above.

## Task 5: Older rows and the gone card in Go

- `api.LegacyItem.Older bool` (`json:"older,omitempty" swift:"zero"`), then `make gen-interface` and the golden files.
- `internal/inboxfeed/legacy.go`: `readLegacy` reads `T`; tracks and ideas get `Older` as the spec defines it; old rows are not `Unread`, are left out of the counts and are placed after the others, stopped tracks where they are today. Nothing else reads the flag: the short brief keeps its lines about old threads.
- `internal/hub/slices/sources/inboxlegacy/project.go`: "Older · N" as the last section. The iPhone needs no code.
- `sentences.go`: an Inbox reason, "it's no longer in the Inbox.", for items, cards and briefs in `act.go`; `screens.go` keeps its own words. The iPhone shows the same sentence.

Tests: `OlderTracksAndIdeas`, `DayPlansStayAfterT`, `TestAct_GoneCard`, `TestProject_OlderIsLast`, `NoClearingNothingIsOlder` (the feed of every existing case is byte for byte the same), `ApprovalsAndLinksSurvive` (approve, edit, dismiss an action naming a deleted item; the native card is drawn).

## Task 6: The Mac

- `InboxTowerEntries.sections`: the Older fold after Stopped, for tracks and ideas; `InboxLegacyListPane` keeps which folds are open.
- `InboxCardPane.swift`: "This card is no longer in the Inbox" in place of both lines.
- `InboxDayPane.swift`, `HomeDayZoneView.swift`: the texts of C145.
- `TrackEventQueries.sourcePermalink` and its caller: the item's link, else `source_permalink`.

Tests: `testOlderGroupIsLastAndClosed`, `testOldRowOpens`, `testOpenCardGoneAfterFreshStart`, `testNextBriefTomorrowLine`, `testNoBriefForTodayYet`, `testClearedIsNotANewInstall`, `testOldTrackEventKeepsItsSlackLink`; shots of screens 1–5 and 7.

## Task 7: Together

- `TestAOH_HandoverAfterFreshStart`, `TestFreshStart_SeenBeforeDeletes`: the real step, then pack, ship and apply on the host's copy.
- A real search sync and a real `/sync` run against a fake Slack while the clearing runs.
- `INBOX-11` in `docs/inventory/inbox-pulse.md`, the one-time exception (ask #3265) in `inbox-folders.md`.
- Corrections: spec §1.7 (day plans, tracks and ideas; runs of the same second; Slack), P13; plan decisions 71 and 72, Task 10 ("what commits later stays"). `docs/features/*` that T7 holds: after its merge.
- Independent review of the whole branch, fixes, review again. Then T7 and T8 are merged in, the full gate runs once under the claim `quiet-start:full-gate`, with race and test-cover, and the branch is merged into the umbrella.

## Handed on

**To T20a, the guide:**

| Page of `docs/guide` | What changes |
|---|---|
| `features/inbox.md` | the one-time clearing and what stays; line 224 still quotes "This card is gone": now "This card is no longer in the Inbox", for any reason. D148 needs no words here: it takes a host that syncs Slack itself, and the guide says Slack syncs only on the Mac |
| the pages on tracks and ideas | "Older · N": last, closed, not counted; on the iPhone always open |
| `features/briefings.md` | line 97 quotes "No briefings yet" for today: now "No brief for today yet."; no brief is made again on the day of the clearing, **Make today's brief** makes one |
| `features/day-plan.md`, `features/home.md` | today's plan stays; "Next brief tomorrow at 8:00 AM" |
| `troubleshooting/no-briefing-or-day-plan.md` | the day of the clearing; after Reset AI data the brief comes at its hour or, past it, at once |

**To T20b, the rehearsal on the copy**, beside Step 2 of Task 20 in [the quiet start plan](2026-12-27-quiet-start.md):

1. Before: the row count of every table, the open approvals, the `chat_queued_drafts` row `inbox_setup.draft`, `inbox_setup.fresh_start` = `pending`.
2. **The time under the lock.** Open the copy for the first time after a restart of the Mac, so the disk cache is cold. The daemon writes "fresh start: the old Inbox was cleared" to its log. The time is `hold_ms` of the clearing's transaction in `<copy's workspace>/dblock.jsonl` (`watchtower db lockstats` sums it up; a transaction under 200 ms leaves no line). It contains the commit. Under 3000: good. From 3000 up: stop and make the work under the lock smaller before the release; the limit of 4 seconds is the owner's (C147). When the log says "the old Inbox stays", the clearing was undone, and the reason is in `inbox_setup.fresh_start_error`.
3. Repeat on a fresh copy with an always-on host's journal on: in tests that took about 2.5 times as long.
4. After: only the tables of `TestInbox11_DeletesOnlyTheList` differ; approvals and the draft are the same; `inbox_fresh_seen` has one row per stored mail, event, issue and comment, one for each brief of yesterday, today and tomorrow, and the marker with `T`.
5. A second start clears nothing, and `T` is the same.
6. One detector pass without syncing: no item for anything stored before. No brief is due today; tomorrow's is due at its hour.
7. On the screen: tracks and ideas under "Older · N", none of them unread; today's day plan; an open approval that names a deleted message can be approved.
