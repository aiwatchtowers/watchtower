# Relay heartbeat first — the phone sees "Mac alive" before the data-zone tail (board #2771)

## Problem

After #2758 the phone applies every stored data-zone page at once. The heartbeat still comes last: the hub upserts
the record `heartbeat` in its data zone (`data/<hub>`), so its newest version always sits at the tail of the zone's
log. After a night away the phone pages through the whole tail (500 records a page, attachments downloaded one by
one) before it reads that version, and until then the screen says the Mac "is not sending updates" although the Mac
wrote all night.

The relay gives no way around this from the phone alone: `Changes` reads forward from a seq, there is no read by
record name and no head seq the phone could start near (`relay.proto`: `Subscribe` has no reply with a seq, the
client's after-connect `zoneChanged` carries seq 0). A relay change is out of scope (a separate private repo).

## What the owner sees

Today, after a night away (Mac running), for the whole data-zone tail:
`Updated yesterday 18:02 · Acme Mac is not sending updates` (red), the Mac chip offline.

After this change, within the first mailbox page (seconds):

- the Mac chip on Now, the Macs list, Settings' Mac row, the board and the chats gate read the Mac as online;
- the freshness line changes, while the phone is actually loading, until the data-zone heartbeat itself arrives;
  then the line goes away as today:

```
today, whole tail:   [!↻ red]  Updated yesterday 18:02 · Acme Mac is not sending updates
after, while loading: [↻ gray] Updated yesterday 18:02 · loading from Acme Mac
```

  Same place and font as today's line; tone `PhoneTone.secondary` instead of red, glyph
  `arrow.triangle.2.circlepath` instead of the shared `exclamationmark.arrow.circlepath` (the warning glyph stays
  with the three warning states). The owner confirms text, tone and glyph in this review (Decisions).

The line keeps saying how old the screen's data is — the stale data never looks fresh — but it stops blaming the Mac.
A Mac really gone still shows `is not sending updates`: the copy only ever carries the Mac's own last stamp. A load
that is stuck or keeps failing turns back to the red line (see `catchingUp` below).

## Design

The hub also puts the heartbeat's time into each relay phone's mailbox zone (`relay/<hub>/<phone>`). The mailbox is
small (actions, echoes, controls — most deleted once read), so the phone reads its tail in the first mailbox page,
concurrently with the start of the data pull. The phone takes from it only one fact — the time of the Mac's last
heartbeat — and never anything else the heartbeat carries.

### Hub (Go)

- `secure.relayKinds` gains `heartbeat`; the Sealer seals it hub → phone (`ToPhone`) like a control.
- **Trigger.** The data zone is written by the slices publisher, not by the actions processor. The heartbeat
  source (`internal/hub/slices/heartbeat.go`) gets `Stamped() time.Time` — the `UpdatedAt` of its current payload,
  under its own mutex. The runtime composes the publisher's `OnSaved` (today the session chat's `Saved` only): it
  still calls the chat, and for `kind == heartbeat && !unchanged` it also calls `HeartbeatCopier.Notify()`.
  `Notify` is a non-blocking send on a channel of capacity 1 (a pending notify absorbs the next), so the
  publisher's cycle never waits (`OnSaved` runs under `cycleMu`).
- **Copy.** `HeartbeatCopier` runs one goroutine on the hub's context. On a notify it reads `Stamped()`, and for
  every linked relay phone the actions processor serves (`Processor.mailboxes`, the same list controls use) seals
  one record — plain name `heartbeat`, kind `heartbeat`, payload `{"updated_at": <stamp>}` (a new
  `wire.HeartbeatStamp`; same JSON time format as `wire.Heartbeat.UpdatedAt`) — under the phone's current epoch
  and saves it into that phone's mailbox as an upsert (one live record per mailbox; the relay keeps the newest
  version). Each phone is its own save.
- Only on the relay route; see Decisions for CloudKit.
- The copy is never the source of truth: a failed copy save is logged once per streak (`hub: heartbeat copy to
  mailbox failed`, device-free) and retried at the next restamp (at least every `HeartbeatInterval`, 15 min).

### Phone — Kit

- `SecureTransport.phoneRelayKinds` gains `heartbeat`, opened only as `.relayToPhone` (sealed under this phone's
  hub → phone key). A `heartbeat` sealed phone → hub is dropped and reported like any unknown kind.
- **Recognising the copy before opening.** Every sealed relay record carries the outer kind `wt`; the real kind is
  inside the cipher. The copy is recognised by its wire name instead: the hub names it as any relay record
  (`secure.wireName`: plain `heartbeat` → kind `heartbeat`, id `""`), so the phone computes the same name once per
  link, `KeyDerivation.recordName(metaKey: PhoneKeyProvider.metaKey(), zone: .relay, kind: "heartbeat", id: "")`,
  and compares `record.recordName` with it. No meta key (keys locked) → nothing is recognised: the record goes the
  normal path at the fetch end. Test: `SecureTransportTests.testHeartbeatCopyWireNameMatchesTheHub` (an `interop`
  fixture sealed by the Go hub).
- **Key epochs.** A copy is replaceable — the next restamp rewrites it — so it never holds the mailbox up:
  - in an epoch above the phone's newest (`epochKeysPending`): `relayChanges` drops that one record (reported
    once per wire name) instead of throwing, so the feed neither waits nor parks for it;
  - in an epoch the phone will never hold (`epochGone`): dropped and reported, and not counted toward `epochGone`,
    so it never triggers `requeueUnechoedAfterDrop` (the resend of every unechoed action);
  - both rules key on the copy's wire name above, never on the outer kind.
- `RelayFeed.route` for `.heartbeat` stores the stamp: `ReplicaStore.noteMailboxHeartbeat(updatedAt:)` writes one
  replica meta row (`mailbox_heartbeat_at`), kept only if newer than the stored one, and in the same transaction
  bumps the `heartbeat` row of `slice_kind_versions` (`bumpKindVersions`), so every screen observing that kind
  re-reads. The record is not deleted from the mailbox (the hub upserts it; deleting would race the next upsert).
- **One merged read.** `ReplicaStore.heartbeat(from:)` (new) decodes the data-zone heartbeat as today and returns
  it with `updatedAt` = the newer of the record's own `updatedAt` and `mailbox_heartbeat_at`, and the record's own
  stamp kept in a new non-wire field `dataUpdatedAt`. Every field other than `updatedAt` (capabilities, accounts,
  `stuck_since`, background AI, `lastPublishAt`) is the data-zone record's. No data-zone heartbeat yet (first
  link) → nil, as today: a mailbox stamp alone does not invent a heartbeat.
- `heartbeatAge` keeps its narrow read (`HeartbeatStamp`, `updated_at` only, so a field a future Mac drops never
  turns the Mac offline) and takes the newer of that stamp and `mailbox_heartbeat_at`. Guard
  `testLivenessNeedsOnlyUpdatedAt` still passes unchanged.
- **Mid-pull read.** `HostedRelayTransport` fires `pageBufferedHandler` for mailbox pages too, now with the zone
  (`(CloudZoneID) -> Void`). `RelayFeed.peekHeartbeat()` reads the buffered relay-zone changes from the feed's
  token without moving it, opens only the record whose wire name is the copy's (above), and calls
  `noteMailboxHeartbeat`. Errors:
  a locked keychain (`keysUnavailable`) or any other error ends the peek quietly — no wait mark, no park, the
  token untouched; the fetch end routes the record as today. Echoes, controls and uploads are not consumed
  mid-pull: they still wait for the fetch's end (`pollFresh`).
- The data-zone page path from #2758 is unchanged.

### Phone — app

- Five heartbeat reads (`HubSession.readHeartbeat`, `HubSession+RecordingHandover`, `SettingsViewModel`,
  `WorkbenchReplicaModel`, `PhoneRecordingsModel`) call `store.heartbeat(from:)` instead of
  `SettingsSnapshot.decode(HeartbeatPayload.self, …)`. So the Mac chip (`MacStatus.of`, `NowModel`,
  `MacStatusRow`), the Macs list (`HubListModel`, `HubRegistry.noteHeartbeat` via `session.heartbeat`), the board,
  the chats gate and the freshness line all see the merged `updatedAt`.
- **The removal check stays on the data zone.** `AppRoot.checkLink` feeds `LinkingViewModel.evaluate(…heartbeat:)`,
  which takes a heartbeat newer than the link (`updatedAt > linkedAt`) as proof the data after linking has arrived,
  and with a missing grant may freeze the Mac as removed and wipe its saved chats. A mailbox stamp proves nothing
  about the data zone, so that read keeps the data-only decode, and the check reads `dataUpdatedAt` wherever it
  gets a merged payload. Test: `LinkingViewModelTests.testMailboxStampNeverCountsAsDataAfterLink` — a relinked
  phone with an old replica, a fresh mailbox stamp, no grant yet, two checks 30 s apart: the Mac is not frozen.
- `HubSession`, on a relay-zone page, runs `peekHeartbeat` (same `isActive` and coalescing guards as the data-page
  path), then `readHeartbeat()`. The models re-read on their own through the `heartbeat` kind version.
- `HubSession` gains `loadProgressAt: Date?` (observed) — when the current load last moved:
  - set to now when the app comes to the foreground (scene active) and when a fetch cycle starts while it is nil —
    a fresh grace for the first page; a load cut by the background or one failed cycle last evening never carries
    its old time into the morning;
  - set to now on every buffered page (data or mailbox; the same `pageBufferedHandler` the apply uses) and on every
    attachment downloaded within a page: `HostedRelayTransport` gains `progressHandler: (() -> Void)?`, called by
    `incoming(_:zone:)` after each download (a page holds up to 500 records and fetches their attachments one by
    one before it is buffered, so a page alone can take minutes on a slow network). Only new ground counts: the
    transport keeps a per-zone high-water `recordSeq` of the attachments it reported, and calls the handler only
    for a record past it. A page that fails on one attachment every cycle (a 404 on a live record fails the whole
    page, the cursor stays and nothing downloaded is reused) re-downloads the same records, reports nothing, and
    the cap fires as for any stuck load. The high-water mark is cleared with the zone's token (a resync reads the
    zone from the start again, and that is real progress);
  - cleared when a cycle ends successfully.
  A cycle that fails, or a new cycle starting while it is set, does not touch it: a streak of failing cycles that
  deliver no page counts from its last real progress and hits the cap.
- `ReplicaFreshness` gains a state `catchingUp`: the merged `updatedAt` is fresh (Mac online), `dataUpdatedAt` is
  `heartbeatStaleAfter` old or more, **and** the load is moving — `loadProgressAt` set and under `catchUpLimit`
  (5 min) old. The cap counts from the last page, not from the start, so a long tail or a slow network that keeps
  delivering pages stays `catchingUp` for as long as it takes; 5 min with neither a page nor an attachment is far past
  a healthy page (seconds) or one large attachment. Text `Updated <published> · loading from <Mac>`, tone and glyph as in
  "What the owner sees". With no load, or a load with no page and no attachment for 5 min (a held resync, a hung cycle, failing
  cycles), the state is `stale` — the red line, as today. Order: offline > stale > catchingUp > stuck. `stuck` is
  only judged while `dataUpdatedAt` is fresh, so yesterday's `stuck_since` can never show `is not sending some
  updates` in place
  of `catchingUp`.

### Writers and races

| Data | Writers | Who wins |
|---|---|---|
| mailbox record `heartbeat` | `HeartbeatCopier` only (the relay's mailbox rule lets the phone write there too, but the phone seals nothing of kind `heartbeat`) | the relay keeps the last upsert |
| `mailbox_heartbeat_at` | `RelayFeed.route` (fetch end) and `RelayFeed.peekHeartbeat` (mid-pull), both on the `RelayFeed` actor, so one at a time | the newer stamp; an older one is a no-op |
| `slice_kind_versions.heartbeat` | the hydrator (data-zone heartbeat applied) and `noteMailboxHeartbeat` | each bump is an increment in its own write transaction; both only mean "re-read" |
| data-zone `heartbeat` row | the hydrator, as today | unchanged |
| `HubSession.loadProgressAt` | the scene-phase handler (foreground), the fetch cycle (start, success) and the page handler — all on the main actor, so one at a time | the last write; every write but "clear on success" is "now", so order only matters against the clear, and a page after a clear starts a new load anyway |
| the time shown | reader: `ReplicaStore.heartbeat(from:)` | the newer of the two stamps |
| `HeartbeatSource` payload/stamp | the publisher's cycle; `Stamped()` read by the copier under the source's mutex | the copier reads the latest stamp at its turn; a stamp it misses is copied at the next notify |

### Failures

- **Hub closes between the data save and the copies:** the copies stay one restamp behind; the data zone still has
  the truth and the phone takes the newer of the two. Test: `TestHeartbeatCopy_DataSavedCopyFailedKeepsDataTruth`.
- **Copy save fails midway (some phones written):** each phone's copy is its own save; the written ones stand, the
  others are retried at the next restamp. Test: `TestHeartbeatCopy_OnePhoneFailsOthersWritten`.
- **Hub restarts:** the first heartbeat save after start notifies the copier (the copier keeps no state). Test:
  `TestHeartbeatCopy_WrittenAfterRestart`.
- **Copier slow while the publisher saves again:** `Notify` never blocks; two notifies make one copy of the latest
  stamp. Test: `TestHeartbeatCopy_NotifyNeverBlocksThePublisher`.
- **Phone leaves the foreground or the pull fails midway:** a stored `mailbox_heartbeat_at` stays; the feed's token
  did not move, so the next fetch reads the record again (an older stamp is a no-op). Test:
  `RelayFeedTests.testPeekHeartbeatKeepsTheTokenAndANewerStamp`.
- **Keychain locked during a peek:** the peek ends with no mark and no park; the token stays. Test:
  `RelayFeedTests.testPeekHeartbeatOnLockedKeysChangesNothing`.
- **Copy in a pending epoch:** dropped, the mailbox goes on, the feed does not park. Test:
  `SecureTransportTests.testHeartbeatInPendingEpochIsDroppedNotWaited`.
- **Copy in a gone epoch:** dropped, no resend of unechoed actions. Test:
  `RelayFeedTests.testGoneEpochHeartbeatDoesNotRequeueActions`.
- **Phone restarts:** the meta row is on disk; nothing to resume. Covered by
  `ReplicaStoreHeartbeatTests.testMergedHeartbeatTakesTheNewerStamp`.
- **Route moves to CloudKit:** no new copies; the stored stamp only ages, so it can never make a gone Mac look alive
  longer than its own last heartbeat. Test: `RelayFeedTests.testMailboxStampNeverOutlivesItsOwnAge`.
- **Old phone, new hub:** an old Kit does not list `heartbeat` among relay kinds: `SecureTransport` drops it and
  reports it once per wire name; the feed's token advances (guard `testRelayZoneHeartbeatIsIgnored` shows the drop
  path). One log line per phone, no harm.
- **New phone, old hub:** no copy ever arrives; the phone behaves as after #2758.
- **Forged copy:** opening needs this phone's hub → phone key; the relay holds no key, another phone holds another
  key. A plaintext relay-zone heartbeat never opens. Test: `SecureTransportTests.testHeartbeatOpensOnlyHubToPhone`.

### Screen tests

- `ReplicaFreshnessTests`: `testCatchingUpWhenMacFreshButDataOld` (text, tone, glyph), `testStaleWinsOverCatchingUp`,
  `testOldStuckSinceNeverShownWhileCatchingUp`, `testNoLoadRunningIsStaleNotCatchingUp`,
  `testNoPageForTheCapIsStale`, `testSlowLoadThatKeepsDeliveringPagesStaysCatchingUp`.
- `HubSessionTests` (fake transport, test clock): `testLoadProgressMovesOnEveryPage`, `testLoadProgressMovesOnEveryAttachmentWithinAPage` (a page of
  attachments, each download 2 min on the test clock: `catchingUp` throughout),
  `testRefetchedAttachmentsAfterAFailedPageAreNotProgress` (page of 3, the 3rd fails every cycle, cycles every
  2 min: `stale` after 5 min), `testResyncResetsTheProgressMark`,
  `testFailedCyclesWithoutPagesHitTheCap`, `testBackgroundedMidLoadThenForegroundAfterANightRestartsTheGrace` (a cycle cut by the
  background at 18:00, foreground at 08:00: `catchingUp`, not `stale`), `testLoadProgressClearsOnSuccess`.
- `PushLaunchSocketTests` (app, fake relay bed): with the data pull held after its first page and a copy in the
  mailbox, `ReplicaFreshness` reads `catchingUp` (not `stale`) and `MacStatus.of` reads online — asserted on the
  values the Now chip and the line are built from, not on `isDesktopReachable`.

## Guard tests

- `WatchtowerKit/Tests/WatchtowerSyncTests/RelayFeedTests.swift` `testRelayZoneHeartbeatIsIgnored`: a plaintext
  relay heartbeat. Still passes unchanged (it never opens); its comment about the share participant is updated to
  say why a sealed one is now taken. Not relaxed.
- `RelayFeedTests` `testDataZoneHeartbeatSetsAge`, `testDesktopReachableWhileHeartbeatIsUnder35Minutes`,
  `testHeartbeatNeverSeenMeansUnreachable`, `testUndecodable*`: unchanged, still pass (no mailbox stamp in them).
- `RelayFeedTests` epoch tests (pending wait, park, `epochGone` requeue): unchanged and still pass — they use
  action/control records, whose handling does not change.
- `RelayFeedTests.testLivenessNeedsOnlyUpdatedAt`: unchanged and still passes — `heartbeatAge` keeps its narrow
  `updated_at`-only read.
- `LinkingViewModelTests` removal-check cases: unchanged and still pass — the check keeps the data-only heartbeat.
- `ReplicaEnvelopeTests.testHeartbeatAndKeyboxAreIndexedByNameWithoutOpening`: data zone only, unchanged.
- `ReplicaFreshnessTests` (existing stale/stuck/offline cases): unchanged and still pass — with no mailbox stamp
  the merged `updatedAt` equals `dataUpdatedAt`, so `catchingUp` never fires.
- `internal/hub/secure/record_test.go` `TestSealer_RefusesUnknownKinds`: still passes (typos stay refused); a case
  for `heartbeat` via `ToPhone` is added.
- Publisher tests on `OnSaved`: unchanged; the composition lives in the runtime.
- `docs/inventory/` has no entry on the relay heartbeat or the freshness line; nothing there changes.
- `HostedRelayTransportTests+Pages` and `FetchCadenceWiringTests` (#2758) change with the handler's new zone
  argument; their assertions stay (a data page still triggers the apply).

## Tasks

1. Go: `heartbeat` relay kind in `secure`, `wire.HeartbeatStamp`, `HeartbeatSource.Stamped`, `HeartbeatCopier` and
   the runtime's `OnSaved` composition, the four hub failure tests; `interop` contract fixture for the sealed copy.
2. Kit: `SecureTransport` kind and epoch rules, `noteMailboxHeartbeat` with the kind-version bump,
   `ReplicaStore.heartbeat(from:)` with `dataUpdatedAt`, `heartbeatAge` on it, `RelayFeed.route` and
   `peekHeartbeat`, the copy's wire name (checked against the Go hub's `interop` fixture), the transport's
   zone-tagged page handler and attachment `progressHandler`; the Kit tests above.
3. App: the five reads switch to `store.heartbeat(from:)`, the removal check stays data-only;
   `HubSession.loadProgressAt`; `ReplicaFreshness.catchingUp` with its cap, tone and glyph; `HubSession` runs
   `peekHeartbeat` + `readHeartbeat` on a relay-zone page; `ReplicaFreshnessTests`, the `LinkingViewModelTests` case
   and the `PushLaunchSocketTests` case.
4. Docs: `mobile-companion.md` (the freshness line's states gain `catchingUp`), `relay-client.md` (a "Heartbeat
   copy in the mailbox" bullet), `go-hub.md` heartbeat section, the guide page on the freshness line
   (`loading from <Mac>`).

## Decisions

- Take #2771 now — ask #2313.
- Only the Kit fix first (#2758), no phone logs — ask #2285.
- No relay-server change; the copy goes through the mailbox — this spec (the relay has no read by name or head
  seq). Cost: the fix works only once both the Mac and the phone are updated; they ship in the same release.
- Relay route only, no copy on CloudKit — this spec: CloudKit's `RelayZone` is one zone shared by every phone, so a
  per-phone copy has no place there, and the long overnight tail this fixes is the relay pull's (seq log, paged,
  attachments one by one). If CloudKit phones show the same lag, that is a new target.
- While the Mac is alive, the data is old and the load keeps delivering pages (no page for 5 min → red again), the line says `loading from <Mac>` in
  the secondary tone with the `arrow.triangle.2.circlepath` glyph — proposed in this spec, the owner confirms text,
  tone and glyph in this review.
