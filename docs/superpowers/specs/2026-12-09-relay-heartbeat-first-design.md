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

## Design

The hub also puts the heartbeat into each relay phone's mailbox zone (`relay/<hub>/<phone>`). The mailbox is small
(actions, echoes, controls — most deleted once read), so the phone reads its tail in the first mailbox page,
concurrently with the start of the data pull. The phone takes from it only one fact — the time of the Mac's last
heartbeat — and never anything else the heartbeat carries.

### Hub (Go)

- `secure.relayKinds` gains `heartbeat`; the Sealer seals it hub → phone (`ToPhone`) like a control.
- After the heartbeat slice is restamped and its data-zone save succeeds, the actions processor seals one record
  per linked relay phone: plain name `heartbeat`, kind `heartbeat`, payload `{"updated_at": <the same stamp>}`
  (a new `wire.HeartbeatStamp`, the one field the phone's `ReplicaStore.HeartbeatStamp` decodes; the same JSON time format as `wire.Heartbeat.UpdatedAt`), and saves it into that phone's
  mailbox as an upsert (one live record per mailbox; the relay keeps the newest version).
- Only on the relay route. A CloudKit hub writes nothing new: its `RelayZone` is shared by every phone, and the
  CloudKit pull has no long paged tail to get ahead of.
- The copy is never the source of truth: a failed copy save is logged once per streak (`hub: heartbeat copy to
  mailbox failed`, device-free) and retried at the next restamp (at least every `HeartbeatInterval`, 15 min).

### Phone (Kit + app)

- `SecureTransport.phoneRelayKinds` gains `heartbeat`, opened only as `.relayToPhone` (sealed under this phone's
  hub → phone key). The phone's own `.relayToHub` records never carry it, so a `heartbeat` sealed phone → hub is
  dropped and reported like any unknown kind.
- `RelayFeed.route` for `.heartbeat` stores the stamp: `ReplicaStore.noteMailboxHeartbeat(updatedAt:)` writes one
  row in replica meta (`mailbox_heartbeat_at`), kept only if it is newer than the stored one. It is not deleted
  from the mailbox (the hub upserts it; deleting would race the next upsert for nothing).
- `ReplicaStore.heartbeatAge` takes the newer of the data-zone heartbeat's `updatedAt` and `mailbox_heartbeat_at`.
  Everything else read from the heartbeat (capabilities, accounts, `stuck_since`, background AI) still comes from
  the data-zone record only.
- Mid-pull read. `HostedRelayTransport` fires `pageBufferedHandler` for mailbox pages too, now with the zone
  (`(CloudZoneID) -> Void`). On a relay-zone page `HubSession` runs a heartbeat-only read: `RelayFeed.peekHeartbeat()`
  reads the buffered relay-zone changes from the feed's token without moving it, opens only records named
  `heartbeat`, and calls `noteMailboxHeartbeat`; then the app re-reads reachability. Echoes, controls and uploads
  are not consumed mid-pull: they still wait for the fetch's end (`pollFresh`), as today.
- The data-zone page path from #2758 is unchanged.

### Writers and races

| Data | Writers | Who wins |
|---|---|---|
| mailbox record `heartbeat` | the hub's actions processor only (the relay's mailbox rule lets the phone write there too, but the phone seals nothing of kind `heartbeat`) | the relay keeps the last upsert |
| `mailbox_heartbeat_at` | `RelayFeed.route` (fetch end) and `RelayFeed.peekHeartbeat` (mid-pull), both on the `RelayFeed` actor, so one at a time | the newer stamp; an older one is a no-op |
| data-zone `heartbeat` row | the hydrator, as today | unchanged |
| the age shown | reader: `heartbeatAge` | the newer of the two stamps |

### Failures

- **Hub closes between the data save and the copies:** the copies stay one restamp behind; the data zone still has
  the truth and the phone takes the newer of the two. Test: `TestHeartbeatCopy_DataSavedCopyFailedKeepsDataTruth`.
- **Copy save fails midway (some phones written):** each phone's copy is its own save; the written ones stand, the
  others are retried at the next restamp. Test: `TestHeartbeatCopy_OnePhoneFailsOthersWritten`.
- **Hub restarts:** the first restamp after start writes the copies again (the processor keeps no state for them).
  Test: `TestHeartbeatCopy_WrittenAfterRestart`.
- **Phone leaves the foreground or the pull fails midway:** a stored `mailbox_heartbeat_at` stays; the feed's token
  did not move, so the next fetch reads the record again (an older stamp is a no-op). Test:
  `RelayFeedTests.testPeekHeartbeatKeepsTheTokenAndANewerStamp`.
- **Phone restarts:** the meta row is on disk; nothing to resume. Covered by the store test below.
- **Route moves to CloudKit:** no new copies; the stored stamp only ages, so it can never make a gone Mac look alive
  longer than its own last heartbeat. Test: `RelayFeedTests.testMailboxStampNeverOutlivesItsOwnAge`.
- **Old phone, new hub:** an old Kit does not list `heartbeat` among relay kinds: `SecureTransport` drops it and
  reports it once per wire name; the feed's token advances (guard `testRelayZoneHeartbeatIsIgnored` shows the drop
  path). One log line per phone, no harm.
- **New phone, old hub:** no copy ever arrives; the phone behaves as after #2758.
- **Forged copy:** opening needs this phone's hub → phone key; the relay holds no key, another phone holds another
  key. A plaintext relay-zone heartbeat never opens. Test: `SecureTransportTests.testHeartbeatOpensOnlyHubToPhone`.

## Guard tests

- `WatchtowerKit/Tests/WatchtowerSyncTests/RelayFeedTests.swift` `testRelayZoneHeartbeatIsIgnored`: a plaintext
  relay heartbeat. Still passes unchanged (it never opens); its comment about the share participant is updated to
  say why a sealed one is now taken. Not relaxed.
- `RelayFeedTests` `testDataZoneHeartbeatSetsAge`, `testDesktopReachableWhileHeartbeatIsUnder35Minutes`,
  `testHeartbeatNeverSeenMeansUnreachable`, `testUndecodable*`: unchanged, still pass (no mailbox stamp in them).
- `ReplicaEnvelopeTests.testHeartbeatAndKeyboxAreIndexedByNameWithoutOpening`: data zone only, unchanged.
- `internal/hub/secure/record_test.go` `TestSealer_RefusesUnknownKinds`: still passes (typos stay refused); a case
  for `heartbeat` via `ToPhone` is added.
- `docs/inventory/` has no entry on the relay heartbeat; nothing there changes.
- `HostedRelayTransportTests+Pages` and `FetchCadenceWiringTests` (#2758) change with the handler's new zone
  argument; their assertions stay (a data page still triggers the apply).

## Tasks

1. Go: `heartbeat` relay kind in `secure`, the processor's per-phone copy after a restamp on the relay route, the
   three hub failure tests; `interop` contract fixture for the sealed copy.
2. Kit: `SecureTransport` kind, `noteMailboxHeartbeat` + `heartbeatAge` newer-of-two, `RelayFeed.route` and
   `peekHeartbeat`, the transport's zone-tagged page handler; the Kit tests above.
3. App: `HubSession` runs `peekHeartbeat` on a relay-zone page (same `isActive` / coalescing guards as the data
   page path), `PushLaunchSocketTests` case: the Mac reads online while the data pull is still held.
4. Docs: `relay-client.md` (a "Heartbeat copy in the mailbox" bullet), `go-hub.md` heartbeat section, guide page on
   the "not sending updates" line if it names the timing.

## Decisions

- Take #2771 now — ask #2313.
- Only the Kit fix first (#2758), no phone logs — ask #2285.
- No relay-server change; the copy goes through the mailbox — this spec (the relay has no read by name or head seq).
