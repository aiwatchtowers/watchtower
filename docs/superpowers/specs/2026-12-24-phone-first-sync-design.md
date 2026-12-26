# iPhone: a screen for the first sync after linking (board #3549)

Mockup (approved): [docs/design/mockups/phone-first-sync/](../../design/mockups/phone-first-sync/README.md)

## Problem

After the first link the phone says "Linked", the owner taps Continue and gets a spinner, "Getting your Inbox
from …". Nothing says how much is left, whether it still moves, or whether it stopped.

## What the owner sees

The six frames of the mockup (the gap frame was added during the spec review). The new screen takes the place of "Linked" + Continue.

| State | Screen |
|---|---|
| Loading | "Linked to Acme Mac", bar, "1,240 of 2,000", "62%", three rows (Workbenches and sessions / Inbox / Calendar and recordings), "Keep Watchtower open. This happens only once.", **Open now** |
| Total not known | the same rows and a moving bar, with no number and no percent |
| Slow | after 30 s with no new data: "Taking longer than usual. Check that Acme Mac is awake."; goes away when data moves |
| Stopped | "Loading stopped at 62%. It will go on from here.", **Try again**, **Open now**. The title is "No internet connection" only when iOS reports no network; for any other failure it is "Couldn't load your data" |
| Ended with a gap | a source on the Mac is broken: title "Linked to Acme Mac", "Almost everything is here", no bar and no percent; an orange mark on its row, "Calendar and recordings: not loaded yet. Acme Mac will keep trying.", and the screen waits for **Open Inbox** |
| After Open now, or whenever the screen is not up | the Inbox with a thin strip (label, percent) under the tower chip while the active tower's load is pending; a tap reopens the screen; gone when loading ends |

- When loading ends the Inbox opens by itself, except after a gap.
- The notification prompt comes when the screen appears, before the owner starts to watch the bar.
- Shown after every link: the first one, a link after an unlink, and a new link of a tower the phone still has. When
  there is nothing to load (a re-scan of a tower already linked) it shows "Linked to Acme Mac" for a second and opens
  the Inbox. The old screen with Continue is removed.
- The iPhone does not lock by itself while the screen is open and loading. Auto-lock is back when the screen closes,
  loading stops, or the app leaves the foreground.
- When the organization's policy turns the Inbox off, there is no Inbox row. The same tab opens at the end and shows
  its own policy text, as today.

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
{"updated_at": "…", "first_load": {"link": "<link nonce>", "epoch": 3, "ready": false, "kinds": {"workbench": 3, "inbox_card": 240}, "missing": []}}
```

- `link`: the nonce of this phone's link, so a copy left from an earlier link is ignored.
- `epoch`: the key epoch the fill is sealed under (see Amendments from the plan).
- `kinds`: records per kind to expect, without `device_grant` (a phone stores only its own keybox, not the other
  phones'). The total is their sum. Absent while the hub has no count.
- `ready`: the zone is filled.
- `missing`: kinds that `ready` did not wait for (below). Absent when there are none.

**Count.** In a `newlyLinked` cycle, after `UrgentKinds` are published (the link confirmation must not wait), the
publisher publishes the heartbeat, reads the sources of the remaining kinds once and counts the items, then publishes
as today. The urgent kinds (without `device_grant`) and the heartbeat are counted from `slice_state`, so the pass builds neither a keybox
payload nor a new heartbeat. `Items` is already read by each
60 s full diff, so one more read is safe. A source whose read fails is left out of the count. Once ready, `kinds`
comes from `slice_state` instead.

**Ready.** In memory, false at start; a cycle that sees no phone linked, a key rotation or a changed transport clears it. It is set when, with a phone
linked, every kind has gone through since the fill began. What holds it, and for how long:

| Outcome of a kind | Holds `ready` |
|---|---|
| Published. Single records skipped or refused for good (too large, bad id) do not matter: the hub skips them today and goes on | no |
| Source read failed, a record could not be built (`Item.Keep`), or the save failed for this kind only | up to 2 minutes from the start of the fill, then the kind goes into `missing` |
| The whole relay refuses (`cycleWide`: quota, entitlement, unreachable), or a pause or key rotation cut the cycle | until a cycle gets through |

A kind leaves `missing` when it goes through later.

**When it is sent.** With every heartbeat copy, plus an extra copy when: the count is taken, `ready` turns true, `missing` changes, or a
`device_grant` is saved (a second phone was linked). The extra copies carry the stamp of the last
**saved** heartbeat, which the copier keeps: a stamp that was built but not saved is never copied, as today. With no
saved heartbeat yet (its save failed) nothing is sent; the count goes with the first saved one. A failed copy is now retried after 5 s, 30 s and 2 min; after that it waits for the next restamp (at most
15 min).

**Capability.** The heartbeat's `capabilities` gets `first_load: "on"`, so the phone can tell a hub whose hint is
late from an older hub that never sends one.

### Phone

**Pending mark.** `AppRoot.linked` writes a mark with the link nonce into the tower's replica (`replica_meta`) at
every new link. It holds also: the hint, the highest percent shown, and whether Open now
was tapped. The mark is what brings the screen or the strip back after a restart.

**Received** is the row count of `slice_records` by kind, of rows sealed at or after the epoch of this link's first hint. Rows are applied page by page during a first load, and they
survive a restart, so the bar goes on from the same place.

**Percent** is received / total, at most 99 until the load ends, and never goes back: when the total grows, the
percent waits. The two numbers beside it are always the real ones.

**Rows.** Kinds are grouped into the three sections on the phone; kinds outside them count only in the total.

- With a count: a row is done when its received count reaches the hint's.
- Without a count: a row is done when it has data and a later page with data brought none for it. If more comes, it
  goes back to loading. The tick then means "arrived so far".
- At the end a row is done when it has data, except when one of its kinds is in `missing`. A row with no data and
  not in `missing` gets no tick and says "Nothing here yet". The rows end only on the "Almost everything is here"
  screen (a normal end closes the screen at once), so that is where it shows. Over iCloud or with an older hub, which
  send no `missing`, the phone cannot name a broken source: the Inbox opens by itself.

**The end.** The last fetch succeeded, `dataLoadComplete()` is true, the data is applied, and:

| Link | Also needed |
|---|---|
| Relay, `first_load` capability on | a hint with this link's nonce and `ready: true`, and a successful fetch that began after it was first seen |
| Relay, older hub (heartbeat here, no capability) | nothing more |
| iCloud | the heartbeat is in the replica (no copy exists there, so the capability is ignored) |

With no heartbeat in the replica yet, the load is never over. With an older hub or over iCloud the end can come early for the
first phone, because nothing says the hub is still writing; the rest arrives in the open Inbox, as today. Over iCloud
this is common, not rare: the heartbeat now goes out before the bulk, so the first phone's screen often closes while the
hub is still sending.

When the end comes with `missing`, the screen stays with the gap. After Open now the strip says "Some data is not
loaded yet"; a tap opens the screen. The mark is removed, and the strip with it, when `missing` becomes empty and one more fetch has brought the data, or when the
owner taps **Open Inbox**.

**Screens that take the heartbeat as "the data is here".** The heartbeat now comes before the bulk, so each reader of
"heartbeat present" was checked:

| Reader | Verdict |
|---|---|
| Settings → Notifications (`hubDataArrived`): a missing settings record with a heartbeat reads as an old Mac, "Update Watchtower on your Mac" | changes. The line shows only when the heartbeat has no `first_load` capability: a hub that has it always knows the settings record, so a missing one is late or in `missing`, not old. Until the record comes, the usual footer and disabled rows. No state to keep, so it also holds after Open Inbox, a restart and over iCloud |
| Chats, Inbox tab and its badge, Inbox tuning | stay: they read capabilities from the heartbeat itself, and the grant is published before it |
| Link check (`AppRoot.checkLink`): no grant and a heartbeat newer than the link means the phone was removed | stays: `UrgentKinds` still go first, so the grant is before the heartbeat, as today |

**Slow** counts 30 s from the last movement: a page, an attachment (`loadProgressAt`) or a new applied row.
**Stopped** is a failed last fetch with none running. Try again starts a fetch; the normal background retry also
clears it. iOS network state comes from `NWPathMonitor` behind a protocol, only for the title.

## Failures

| What happens | Result | Test in |
|---|---|---|
| Mac sleeps or the hub closes mid-fill | the count stops, Slow after 30 s; the hub goes on after wake | T4, T7 |
| Hub restarts mid-fill | `ready` is false again; the first full diff publishes the rest and sets it. That hub sends no count until ready, and the phone keeps the one it has | T1, T7 |
| Hub restarts while a source is still broken | its copies are ignored until it is ready again, so the gap stays | T3, T5 |
| One source or one record's build is broken | `ready` after 2 minutes, the kind in `missing`, the gap on screen | T1, T5 |
| Notification settings are late or their source is broken after Open now | the usual footer, rows disabled; no request to update a new Mac | T6 |
| One record is refused for good | skipped, the load ends | T1, T7 |
| The whole relay refuses (quota, lapsed entitlement) | not ready until it accepts again: Slow or Stopped, Open now works | T1, T4 |
| Copy lost, or skipped because the phone's key epoch is not confirmed | retries, then the next restamp. Until then a moving bar, or 99% | T2 |
| Phone loses network, or a fetch fails | Stopped; goes on from the same place | T4, T7 |
| App killed or restarted mid-load | screen, or strip after Open now, with the same percent | T4 |
| iPhone locked by hand, app in the background | iOS may stop the load; it goes on when the app is opened | T4 |
| Relay token expired, zone read again from the start | applied rows stay, the percent does not drop | T4 |
| Link ended from either side mid-load | the mark goes with the replica or is cleared; screen and strip close | T4, T6 |
| Second tower linked while the first loads | each tower has its own mark; the screen is for the newly linked one, the strip for the tower on screen | T6 |

## Writers and races

| Data | Writers | Who wins |
|---|---|---|
| Hub's count and `ready` | the publisher's cycle only, under its cycle lock | the last cycle; the copier reads a snapshot |
| The mailbox copy | the copier only, one copy at a time | the newest; pending requests merge into one |
| Phone's hint | mid-load peek and the fetch-end route, both on the feed's actor | `ready: true` is final for this link and epoch; a hint of a higher epoch replaces it. After it, a not-ready copy of the same epoch (an older one, or a restarted hub's) is ignored whole, so it cannot empty `missing`; between two ready copies the later read wins |
| The pending mark | link (creates), Open now (flag), the end, Open Inbox or an unlink (removes) | removal: a late hint or flag never creates a mark |
| `mailbox_heartbeat_at` | unchanged | unchanged: the hint is stored separately, so an equal or refused stamp does not lose it |

## Amendments from the plan

Found while planning, after the approval of this spec (ask #3019); the plan's review covers them:

- **`epoch` in the hint.** An unlink of any phone rotates the keys and the hub writes every record again. Without the
  epoch, a phone linked right after could get a false `ready`, and rows left from an earlier link would count as loaded.
- **One more fetch after `ready`**, and after a gap closes: the hint can reach the phone before the last records.

## Decisions made while building

- The strip shows for the active Mac whenever its first load is pending and no linking flow or first-load screen is up, not only after Open now.
- A Relay link that finishes later (the app was closed or the network was lost) also shows the screen, with the notification prompt. At the moment of linking the screen is for the Mac just linked. The strip is drawn for the active Mac only, and after a restart the screen returns for the active Mac, unless Open now was tapped.
- A tap on a work alert closes the screen as Open now does, and the alert's own screen opens.
- Closing the screen opens the Inbox before the notification permission is asked for.
- The phone starts one full fetch itself right after linking, and again after a restart.
- In the stopped phase the strip keeps the label "Getting your data"; with no count it has no bar then.
- A hub restarted after the link and before `ready` loses the count and the "first link" memory: no count until `ready`, and the heartbeat does not go ahead of the rest, but the load still ends.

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
| `NotificationsSettingsWiringTests` | the update-line assertions stay for a hub without the capability; its input is renamed from "data arrived" to "older hub" (compile) |
| `HubSessionLoadProgressTests`, `ReplicaFreshnessTests` | stay |
| `ScreenshotTourTests` | the "Linked" shot is replaced by the new ones |

`docs/inventory/` has no contract for this area.

## Promises, tasks, tests

| # | Promise | Task | Test |
|---|---|---|---|
| 1 | The count is sent before the bulk of a first fill, and the link confirmation does not wait for it | T1 publisher | a newly linked cycle: urgent saves, then the heartbeat, count, the rest; the copy carries the saved stamp; none when the heartbeat's save failed |
| 2 | Ready follows the table of outcomes; `missing` names what it did not wait for | T1 | one test per row of the table, plus restart; fake clock |
| 3 | Hint reaches each phone with its own link nonce; a second phone gets it at once; lost copy retried | T2 copy, copier, capability | two phones; `device_grant` save triggers a copy; retry times on a fake timer |
| 4 | Hint kept apart from the stamp; ready is final; a foreign nonce is ignored | T3 Kit | reordered copies, a not-ready copy after ready with `missing`, equal stamp, stamp refused for skew, old nonce |
| 5 | Percent never goes back, at most 99 before the end; end rules per link type; row ticks with and without a count | T4 phone state | table test over the end rules; a section with no data at the end; growing total; zone read again; a row that goes back to loading |
| 6 | Restart brings back the screen or the strip with the same percent | T4 | rebuild the session over the same replica |
| 7 | Slow at 30 s, Stopped on failure, both clear by themselves | T4 | test clock, fake network state |
| 8 | Screen, auto-open, prompt first, Open now, re-scan with nothing to load | T5 screen | hosted view and linking model tests |
| 9 | No Inbox row under the policy; the tab opens with its policy text | T5 | hosted view with `inbox: policy_off` |
| 10 | The gap: no tick, no auto-open, Open Inbox | T5 | hosted view with `missing` |
| 11 | No auto-lock while loading, restored on close, stop and background | T5 | fake idle timer |
| 12 | Strip in the Inbox, tap reopens, gone at the end or after unlink; right tower with two loads | T6 strip | hosted Inbox tests, two towers |
| 13 | Notification settings never ask to update a hub that has `first_load` | T6 | heartbeat with the capability and no record: usual footer, also after Open Inbox; without the capability: the update line |
| 14 | Whole path: empty hub, first phone, fill during the pull, end | T7 | end-to-end over the fake relay; screenshots of the six frames |
| 15 | Notes and the user guide describe it | T8 docs | `go test ./docs/guide` |

Order: T1 → T2; T3 → T4 → T5 and T6; T2, T5 and T6 → T7 → T8. T3 needs only the wire shape above, so it can run beside T1.

## Decisions

- A screen during the first sync, with a progress bar if possible: conversation.
- The Mac tells the phone how much to expect; no Relay change: conversation.
- A percent, two numbers and three section rows: ask #3012.
- No percent known: a moving bar and the same rows with ticks: ask #3012.
- After 30 s without data, the "Taking longer than usual" line: ask #3012.
- Stopped, with Try again, going on from the same place: ask #3012.
- Open now at any time, then a strip in the Inbox that reopens the screen: ask #3012.
- The Inbox opens by itself at 100%: ask #3012.
- The notification prompt comes before loading: ask #3012.
- Shown after a link and a re-link, not on ordinary launches: ask #3012.

My calls, not in the mockup, to check while reading:

- "Stopped" says "No internet connection" only when that is true; other failures get "Couldn't load your data".
- A source broken for 2 minutes ends the load with a visible gap instead of holding it.
- With an older version on the Mac, or over iCloud, the phone cannot name a broken source: the Inbox opens by itself.
- A re-scan of a tower already linked shows "Linked to Acme Mac" for a second and opens the Inbox.
- With an older version on the Mac, or over iCloud, the screen can close before everything has arrived.
- The Inbox row is hidden when policy turns the Inbox off.
- The iPhone does not lock by itself while the screen loads.

## Not in this work

Changes to the Relay, faster loading, progress for ordinary launches, a count over iCloud.
