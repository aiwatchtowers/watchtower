# iPhone: a screen for the first sync after linking (board #3549)

Mockup (approved): [docs/design/mockups/phone-first-sync/](../../design/mockups/phone-first-sync/README.md)

## Problem

After the first link the phone says "Linked", the owner taps Continue and gets a spinner, "Getting your Inbox
from …". Nothing says how much is left, whether it still moves, or whether it stopped.

## What the owner sees

The five frames of the mockup. The new screen takes the place of "Linked" + Continue.

| State | Screen |
|---|---|
| Loading | "Linked to Acme Mac", bar, "1,240 of 2,000", "62%", three rows (Workbenches and sessions / Inbox / Calendar and recordings), "Keep Watchtower open. This happens only once.", **Open now** |
| Total not known | the same rows and a moving bar, with no number and no percent |
| Slow | after 30 s with no new data: "Taking longer than usual. Check that Acme Mac is awake."; goes away when data moves |
| Stopped | "Loading stopped at 62%. It will go on from here.", **Try again**, **Open now**. The title is "No internet connection" only when iOS reports no network; for any other failure it is "Couldn't load your data" |
| After Open now | the Inbox with a thin strip (label, percent) under the tower chip; a tap reopens the screen; gone when loading ends |

- When loading ends the Inbox opens by itself.
- The notification prompt comes when the screen appears, before the owner starts to watch the bar.
- Shown when a tower is linked that the phone did not have: the first link, or a link after an unlink. A re-scan of a
  tower the phone still has keeps today's "Linked" screen, since its data is already there.
- An Inbox the organization's policy turns off has no Inbox row.

## Finding that shapes the design

While no phone is linked, the hub publishes only `device_grant`. The first cycle that sees a phone
(`newlyLinked`, `internal/hub/slices/publisher.go`) fills the whole zone **while the phone already pulls it**. So for
the first phone:

- the hub's `slice_state` row count is not the total: it grows during the load;
- the relay's last page (`more = false`) is not the end: the hub may still be writing.

For a second phone the zone is full already and both are correct. The hub must therefore say two things: how many
records to expect, and that the fill is complete.

## Approaches

1. **Hub hint in the mailbox heartbeat copy (chosen).** The hub counts, and sends the count and "ready" in the small
   per-phone record it already writes (#2771), which the phone reads mid-load. No Relay change. Costs one extra read
   of the sources per first link.
2. **Phone only, a spinner with a count.** Cheap, but has no percent and ends too early for the first phone.
3. **A total in the Relay's `ChangesResult`.** Needs a protocol change in a separate repo, and is still wrong for the
   first phone, because the Relay does not know what the hub has not written yet.

## Design

### Hub

`wire.HeartbeatStamp` gets an optional `first_load`:

```json
{"updated_at": "…", "first_load": {"link": "<link nonce>", "ready": false, "kinds": {"workbench": 3, "inbox_card": 240}}}
```

- `link`: the nonce of this phone's link, so a copy left from an earlier link is ignored.
- `kinds`: records per kind to expect. The total is their sum. Absent while the hub has no count.
- `ready`: the zone is filled.

**Count.** In a `newlyLinked` cycle, after `UrgentKinds` are published (the link confirmation must not wait), the
publisher reads every source once and counts the items, then publishes as today. `Items` is already read by each
60 s full diff, so one more read is safe. A source whose read fails is left out of the count. Once ready, `kinds`
comes from `slice_state` instead.

**Ready.** In memory, false at start. Set when a cycle over all kinds, with a phone linked, leaves nothing unsaved.
A kind whose *source read* keeps failing stops blocking 2 minutes after the fill began, so one broken source cannot
hold the phone; a failed *save* always blocks. A cycle that sees no phone linked clears it.

**When it is sent.** With every heartbeat copy, plus an extra copy when: the count is taken, `ready` turns true, or a
`device_grant` is saved (a second phone was linked). The extra copies carry the last built heartbeat stamp, not a
new one. A failed copy is now retried after 5 s, 30 s and 2 min; after that it waits for the next restamp (at most
15 min).

**Capability.** The heartbeat's `capabilities` gets `first_load: "on"`, so the phone can tell a hub whose hint is
late from an older hub that never sends one.

### Phone

**Pending mark.** `AppRoot.linked` writes a mark with the link nonce into the tower's replica (`replica_meta`) when
the tower was not in the registry before. It holds also: the hint, the highest percent shown, and whether Open now
was tapped. The mark is what brings the screen or the strip back after a restart.

**Received** is the row count of `slice_records` by kind. Rows are applied page by page during a first load, and they
survive a restart, so the bar goes on from the same place.

**Percent** is received / total, at most 99 until the load ends, and never goes back: when the total grows, the
percent waits. The two numbers beside it are always the real ones.

**Rows.** Kinds are grouped into the three sections on the phone; kinds outside them count only in the total. A row
is done when its received count reaches the hint's; all are done at the end. Without a hint no row is ticked early.

**The end.** The last fetch succeeded, `dataLoadComplete()` is true, the data is applied, and:

| Link | Also needed |
|---|---|
| Relay, `first_load` capability on | a hint with this link's nonce and `ready: true` |
| Relay, older hub (heartbeat here, no capability) | nothing more |
| iCloud | the heartbeat is in the replica (no copy exists there, so the capability is ignored) |

With no heartbeat in the replica yet, the load is never over. With an older hub the end can come early for the first
phone; that is today's behaviour and is accepted.

**Slow** counts 30 s from the last movement: a page, an attachment (`loadProgressAt`) or a new applied row.
**Stopped** is a failed last fetch with none running. Try again starts a fetch; the normal background retry also
clears it. iOS network state comes from `NWPathMonitor` behind a protocol, only for the title.

## Failures

| What happens | Result |
|---|---|
| Mac sleeps or the hub closes mid-fill | the count stops, Slow after 30 s; the hub goes on after wake |
| Hub restarts mid-fill | `ready` is false again; the first full diff publishes the rest and sets it. That hub sends no count until ready, and the phone keeps the one it has |
| One source is broken | `ready` after 2 minutes, without it |
| Saves are refused (quota, lapsed entitlement) | never ready: Slow or Stopped, Open now works |
| Copy lost, or skipped because the phone's key epoch is not confirmed | retries, then the next restamp. Until then a moving bar, or 99% |
| Phone loses network, or a fetch fails | Stopped; goes on from the same place |
| App killed or restarted mid-load | screen, or strip after Open now, with the same percent |
| Relay token expired, zone read again from the start | applied rows stay, the percent does not drop |
| Link ended from either side mid-load | the mark goes with the replica or is cleared; screen and strip close |
| Second tower linked while the first loads | each tower has its own mark; the screen is for the newly linked one, the strip for the tower on screen |

## Writers and races

| Data | Writers | Who wins |
|---|---|---|
| Hub's count and `ready` | the publisher's cycle only, under its cycle lock | the last cycle; the copier reads a snapshot |
| The mailbox copy | the copier only, one copy at a time | the newest; pending requests merge into one |
| Phone's hint | mid-load peek and the fetch-end route, both on the feed's actor | `ready: true` is final for this link; otherwise the later read. An older not-ready copy cannot undo ready |
| The pending mark | link (creates), Open now (flag), the end or an unlink (removes) | removal: a late hint or flag never creates a mark |
| `mailbox_heartbeat_at` | unchanged | unchanged: the hint is stored separately, so an equal or refused stamp does not lose it |

## Compatibility

Old phone, new hub: the extra JSON fields are ignored. New phone, old hub: the moving bar. No Relay change, no
migration on either side (the hub's state is in memory; the phone uses `replica_meta`).

## Guard tests

Found by grep; none has been run against this change yet.

| Tests | Verdict |
|---|---|
| `heartbeat_copier_test.go` | constructor call changes (compile). `LogsOncePerFailureStreak` and `DataSavedCopyFailedKeepsDataTruth` meet the retries: they get a fake timer, their assertions stay |
| `actions/heartbeat_copy_test.go` | `CopyHeartbeat` call changes (compile); assertions stay |
| `heartbeat_copy_runtime_test.go` | `UnchangedHeartbeatDoesNotCopy` must stay green as it is: the ready copy goes once, not per cycle |
| `slices/publisher_test.go`, `partial_cycle_test.go`, `publisher_twins_test.go` | stay green; a test that counts source reads in a newly linked cycle would see one more |
| `slices/heartbeat_test.go` (`kitHeartbeatKeys`) | stays: no new top-level key |
| `heartbeat_capabilities_test.go`, `wire/contract_test.go`, `HubContractFixtureTests`, `HeartbeatPayloadTests` | exact capability sets and the shared fixture get the new field |
| `secure/record_test.go` | stays: the new field is omitted when empty |
| `ReplicaStoreHeartbeatTests`, `RelayFeedTests`, `TransportStoreTests` | stay |
| `LinkingViewModelTests`, `LinkingRotationTests`, `RelayLinkingTests`, `RelayLinkingE2ETests`, `AppRootWiringTests` | stay: the `.linked` phase and `finish()` keep their meaning |
| `InboxRootLayoutTests.testSectionOrder` | stays: the strip is part of the header, not a new section |
| `HubSessionLoadProgressTests`, `ReplicaFreshnessTests` | stay |
| `ScreenshotTourTests` | the "Linked" shot stays, new shots are added |

`docs/inventory/` has no contract for this area.

## Promises, tasks, tests

| # | Promise | Task | Test |
|---|---|---|---|
| 1 | The count is sent before the bulk of a first fill, and the link confirmation does not wait for it | T1 publisher | a newly linked cycle: urgent saves, then count, then the rest |
| 2 | Ready only when the zone is filled; survives restart, pause, failed save, broken source | T1 | one test per case, fake clock |
| 3 | Hint reaches each phone with its own link nonce; a second phone gets it at once; lost copy retried | T2 copy, copier, capability | two phones; `device_grant` save triggers a copy; retry times on a fake timer |
| 4 | Hint kept apart from the stamp; ready is final; a foreign nonce is ignored | T3 Kit | reordered copies, equal stamp, stamp refused for skew, old nonce |
| 5 | Percent never goes back, at most 99 before the end; end rules per link type | T4 phone state | table test over the end rules; growing total; zone read again |
| 6 | Restart brings back the screen or the strip with the same percent | T4 | rebuild the session over the same replica |
| 7 | Slow at 30 s, Stopped on failure, both clear by themselves | T4 | test clock, fake network state |
| 8 | Screen, auto-open, prompt first, Open now, re-scan keeps "Linked" | T5 screen | hosted view and linking model tests |
| 9 | Strip in the Inbox, tap reopens, gone at the end or after unlink | T6 strip | hosted Inbox tests |
| 10 | Whole path: empty hub, first phone, fill during the pull, end | T7 | end-to-end over the fake relay; screenshots of the five frames |
| 11 | Notes and the user guide describe it | T8 docs | `go test ./docs/guide` |

T1 → T2 and T3 → T4 → T5, T6 → T7. T3 needs only the wire shape above, so it can run beside T1.

## Decisions

- A screen during the first sync, with a progress bar if possible: conversation.
- The approach and the look, all five frames: conversation, ask #3012 (approved, no comments).

My calls, to check while reading:

- "Stopped" says "No internet connection" only when that is true; other failures get "Couldn't load your data".
- A re-scan of a tower the phone still has keeps today's screen.
- The Inbox row is hidden when policy turns the Inbox off.
- A source that stays broken for 2 minutes does not hold the screen.

## Not in this work

Changes to the Relay, faster loading, progress for ordinary launches, a count over iCloud.
