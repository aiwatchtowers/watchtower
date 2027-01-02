# Relay client: following the hub, stores, heartbeat copy and key epochs

What the phone does when its Mac changes transport, how each route keeps its data, how a long load stays visible, and how keys rotate.

Overview: [relay-client.md](relay-client.md). Who decides that a hub moves: [relay-client-subscription.md](relay-client-subscription.md) and [go-hub.md](go-hub.md). "Sim rule N" is a rule of the relay repository's `sim/README.md`.

## The follower

`TransportFollowerPolicy` (`WatchtowerSync/Relay`) is a pure decision table for sim rules 12, 12a, 13 and 15 and the Not delivered listing. The sim twins' `SimPhone` and the app's `TransportFollower` both run it, so the twins pin the production logic.

It hears `transport_switched` and `hub_on_relay` (from `RelayFeed`) and the transport marker (from the hydrator), and acts in a crash-safe order:

1. The outbox stops writing.
2. Unechoed actions are queued again for the new transport (rule 13) or listed as Not delivered.
3. The new route is written to the registry row (`LinkRecord.transport`, `leftTransport`, `switchedBy`, `switchedAt`).
4. The switch's keybox is merged.
5. Only then is the control reported handled, and the session is rebuilt on the new route's store.

### A Relay-made link goes to iCloud only on the owner's Apple ID

A link made through a pairing slot stores no `userRecordName`, only the code's `owner_user` as `ownerName`. Its iCloud route is the private database of whatever Apple ID the phone is on. So before such a link moves to CloudKit, `TransportFollower` reads the phone's iCloud account (`TransportFollowerHost.iCloudAccount`) and decides again:

- **The owner's account** follows. Any move to iCloud clears an earlier `macMoved`, which would park the feed.
- **Another account** is treated as a link with no other route. A switch or marker marks it `macMoved` ("can't be reached over Relay any more. Link this iPhone to it again."); a lost slot starts its term with `relayRefused(.slot)`.
- **An unreadable account** decides nothing. The input is handed again at the next cycle, so a phone that signs back in still follows.
- **A code with no `owner_user`** cannot tell, and follows with no read.
- The account is also read for a newer `transport_switched{cloudkit}` whose keybox did not open: another account is left behind without it, the owner's still waits for a keybox.
- A left-behind move ends an open request toward iCloud only once `TransportRequester` withdrew it (`onRequestLeftBehind`). A withdrawal that fails keeps the request, which ends by the day limit.
- The account is never written into the link: the hello would carry it, and the hub's Relay-link detection needs it empty. `accountChanged` compares such a link with its `ownerName` (`LinkRecord.madeOnAccount`), so a followed link does not wipe every iCloud hub.

### The other mailbox

`SideMailboxReader` reads the mailbox of the transport the phone is not on, only while the hub has both routes. It never writes there.

- **Rule 15:** with `leftTransport` set, the mailbox there is drained once, then `leftTransport` is cleared. A relay account that refuses stops the drain until the next launch.
- **Rule 12:** on the relay, once it has not answered for more than 60 s, the CloudKit `RelayZone` is read every 30 s, for controls only.

## A row refused for good inside a gap

The hub asks once per gap (`resend_from`). A row of that gap that was refused for good, or listed by the 24 h rule, would hold every later action of the phone for ever. So the phone skips it:

- `ActionOutbox.resendFrom` keeps the ask in `replica_meta.resend_floor`, raised only, written before anything moves, so it outlives a kill.
- Every flush runs `closeAskedGap`: when no `queued` or `sent` row is left at the ask's seq, it queues `skip_to` with the lowest such row above it, or the next seq. A live row is never passed. The queue insert and closing the ask are one transaction.
- A final echo at or above the ask closes it with no skip. A locked keychain leaves the ask for a later pass.
- On the hub a `skip_to` writes an `expired` ledger row for each seq it passes (`MarkSkippedIfAbsent`; a row already there keeps its answer). A late copy is answered `expired`, not `applied`. A begun record a skip passed is answered `outcome_unknown`.
- A lost ask or skip is asked again: `hold` writes a new `resend_from` once the last is `ResendAskAgainAfter` (10 min) old, only when it reads another action ahead of the gap, so an idle phone costs nothing.
- `sent_at` keeps the first write's time, so a resend never restarts the 24 h rule's clock.

Accepted costs: a `skip_to` costs O(gap), at the 65,536-row bound about 250 ms of the write lock. Skip rows are pruned after 8 days; a copy read after that is answered `outcome_unknown`, never `applied`. A row written 23 h before a transport switch has about 1 h left after it, then is listed with Retry.

## Stores and the first load on a route

- Each route has its own `TransportStore` file per hub (`cloudkit-transport.sqlite`, `relay-transport.sqlite`; `HubPaths.transportStorePath(_:route:)`) and its own fetched-asset folder: `transport-assets` and `relay-transport-assets`. They must stay apart: a store's sweep deletes every file in its folder that its rows do not name.
- A move resets the replica's two sync tokens (`ReplicaStore.adoptRoute`). The new route's first data pull is read as the hub's whole window: slice rows it did not return are deleted after its last page, not before. The outbox, controls, keys and alert watermark stay.
- The hosted transport persists an unfinished first load (`InitialLoadReporting.dataLoadComplete`, also false before the first pull). CloudKit has no such report and counts as complete.
- While a sweep is pending, the replica applies batches but keeps no data token until a read of a complete load returns rows; that read sweeps. So the sweep sees every returned row, and a full read that returns nothing leaves it pending.
- A failed pull or a restart also leaves the sweep pending. When the phone builds its stack again over a store with a pending sweep, `HubSession.restartPendingLoad` calls `restartDataLoadIfIdle`: a load with pages left goes on at its cursor, a store at cursor 0 lets its first pull be the load, and a finished load starts again from the beginning. Only the data zone restarts.
- A load whose middle page expires restarts from 0 at once. Only a `TOKEN_EXPIRED` inside a resync stalls.

### Applying page by page

A pull reads up to 500 records per page and, after a night away, many pages. To keep the screen moving:

- `HostedRelayTransport` fires `setPageBufferedHandler` after each page whose transaction stored something, and `HubSession.applyPulledPage` hydrates at once while the app is active. Pages stored during an apply cost one more round. It is a no-op on CloudKit.
- Only the replica moves. The relay feed, alerts, `lastSyncAt` and `onFetched` wait for the fetch's end. What the pages took in counts toward the fetch's answer, so a push still answers `.newData`.
- Nothing is applied per page while a resync sweep is pending (`ReplicaStore.sweepsAfterFullPull`): that load saves no token, so each apply would re-read the whole buffer.
- `ReplicaHydrator` compacts the data zone only after a complete load. Mid-pull a later page's download may already have replaced a consumed record's stash file (one name per record) without being buffered.
- One hydrator cycle runs at a time, so the page apply and the fetch's own hydrate never meet. A pull that fails midway keeps the cursor at the last stored page, and a restart resumes there.

## The heartbeat copy in the mailbox

The data zone's `heartbeat` is saved last, so after a long absence it sits at the tail of the pull. The hub therefore also upserts one sealed `heartbeat` record (`updated_at`, optional `first_load`) into each relay phone's mailbox ([go-hub-publishing.md](go-hub-publishing.md), "Heartbeat copy in the mailbox"). Spec: `docs/superpowers/specs/2026-12-09-relay-heartbeat-first-design.md`.

- `SecureTransport` opens it only as hub to phone. A plaintext one or one sealed the other way is dropped and reported. It is found by its wire name before opening, because every sealed relay record carries the outer kind `wt`.
- A copy in an epoch the phone does not hold is dropped. It never parks the feed and never counts toward `epochGone`, so it never requeues actions.
- `RelayFeed.route`, and the mid-pull `RelayFeed.peekHeartbeat` (which moves no token), call `ReplicaStore.noteMailboxHeartbeat`. The newest stamp is kept in the meta row `mailbox_heartbeat_at`, and the `heartbeat` kind version is bumped in the same transaction. The phone never deletes the record.
- A stamp more than 2 min ahead of the phone's clock is refused (`mailboxStampFutureLimit`): such a Mac is seen only through the data zone.
- **First-load hint** (`first_load: {link, epoch, ready, kinds?, missing?}`, sent by a hub with the capability): kept apart from the stamp in `first_load_hint` (`noteFirstLoadHint`). A hint with another link's nonce is ignored while a mark exists, a higher epoch replaces it whole, and within an epoch `ready` is final. A hint never creates a mark. The end rules are in [mobile-companion-phone.md](mobile-companion-phone.md), "First load after linking".

### Two stamps

`ReplicaStore.heartbeat(from:store:)` returns the data-zone heartbeat with:

- **`updatedAt`**, the newer of both stamps: the Mac is alive. Used by the Now chip, the towers list, the board, the chats gate and the day-old notice.
- **`dataUpdatedAt`**, the record's own stamp: how old the data is. Used by the as-of labels, the freshness line, the banner's last-update line and the Mac row's data time.

With no data-zone heartbeat the result is nil: a mailbox stamp invents none. The removal check (`LinkingViewModel.evaluate`), which may freeze a Mac as removed, reads the data zone only. CloudKit has no copy, so a stored stamp only ages there.

### Load progress

- `HubSession.loadProgressAt` moves on every stored page, every new attachment downloaded within a page (`HostedRelayTransport.progressHandler`; only a record past the zone's high-water `recordSeq`, so a failing page that downloads again is no progress), and when the app comes to the foreground. It is cleared when a cycle ends well and untouched by a failed one.
- `ReplicaFreshness` reads `catchingUp` while the Mac is alive, the data is 35 min old or more, and `loadProgressAt` is under 5 min old. Otherwise that case is `stale`.

## Key epochs

- `HubLinkKeys` keeps a superseded epoch's keys for 7 days (`previousEpochGrace`, `EpochKeys.supersededAt`), at most 8 epochs (`maxEpochs`). The notification extension's alert material carries every retained epoch.
- `epoch_ack` goes out on every raise of the newest epoch, to an ordered hub only.
- On `resend_from`, `ActionOutbox` reseals rows of an older epoch (`resealOlderEpochs`) with the same `action_seq`. Rule 13's switch resend and a plain gap resend stay byte for byte.

## Weekly rotation on the relay

Relay links rotate their epoch every 7 days; iCloud links keep 90. Each rotation draws a fresh ephemeral X25519 pair per phone on both sides, so a stolen `dev_kx` plus recorded keyboxes does not open old relay records. Design: `docs/superpowers/plans/2026-11-05-relay-client-phase-5.md`.

- **Keys.** `K_relay[dir, e]` is HKDF over `X25519(hub_eph, dev_eph)` and `X25519(hub_kx, dev_kx)` under `wt/relay/v2/` (Kit `KeyDerivation`, Go `internal/hub/secure`, shared vector `ephemeralRelayKeys`). An all-zero shared secret is refused.
- **Exchange.** The phone offers its next public key in `epoch_ack.next_kx`. The hub draws `hub_eph` per phone at the rotation, seals the derived pair at rest and clears `hub_eph`. The keybox (`relay_kx`, `previous_relay_kx`) is sealed to the offer, not to `dev_kx`. Rotation keyboxes go in the data zone (`keybox-<device>`), switch keyboxes in the mailbox.
- **Phone.** An epoch above the newest held waits at most `keyboxWaitCap` (1 h), then the feed parks, token kept and nothing skipped, until a merge, the foreground or a launch. A record in a gone epoch is dropped. A merge reseals the phone's own undelivered rows of epochs it drops; recordings waiting to upload are resealed before sending.
- **Hub.** Offers are stored only on a relay route and while the phone pays. The old private key is erased for epochs that were on the relay (`hub_epochs.on_relay`). Echoes and controls are sealed in the phone's acked epoch while it is retained.
- **Losing reader status.** A phone that stops paying or reading loses its keys at the next rotation and is told by `hub_on_relay`, the one exception that opens with the static key. Now says when the feed is parked. A left-behind phone shows a banner with a term date; after the term, if Relay still refuses it, the link ends, its history and unsent actions go, and it is linked again. A phone that pays while its Mac moved to iCloud keeps the row until Forget This Tower.
- **Measuring.** The hub logs `hub: rotation republish: …` per republish (records, bytes, seconds). Target: at most 1 GB of hub upload and of phone download, and at most 6 background wakes of a locked phone, per rotation.

### What rotation protects

- It addresses an attacker who recorded relay ciphertext and later extracts one phone's keys: it opens only the epochs the phone still holds. If the thief stays passive, the next rotation with a fresh offer heals the link.
- **There is no fixed bound on what a stolen phone opens, and no user-facing text may state one.** With both sides in touch it is the current and the previous epoch. But an offline phone keeps what it held; a phone away through several rotations opens every epoch of its absence; a Mac that is closed, paused or has nobody paying starts no new epoch; a refused phone keeps its keys until its term ends; a phone that pays and whose Mac moved to iCloud keeps them until Forget This Tower.
- The first epoch after a link, a transport switch or a renewed subscription is static: its keybox goes to `dev_kx`.
- It does not help against an unlocked phone, an active thief who sends their own `next_kx` (only Remove or a re-link ends that), a compromised Mac, or the metadata the relay sees (`K_meta` does not rotate).
- It is not a ratchet: inside an epoch one key seals everything. iCloud links get none of it.

## Limits

- **A finished load is not proof of the whole window.** The hub writes the transport marker before its full diff (`arrive` in `internal/hub/switcher/announce.go`). A phone that follows in that gap can sweep on the marker and a few slices; the rows come back when the diff arrives. Closing it needs a hub signal.
- While a sweep is pending, a stalled load that keeps retrying grows the buffer by up to one zone per retry.
- A page applied after the next page's download replaced its record's stash file reads as unreadable until that next page applies.
- **An undecided switch control is retried only in memory.** The feed's token has moved past it, so a relaunch forgets it; the transport marker then leads the phone.
- A switch moves ordered actions only. An action sent before the hub's grant turned the ordered path on fails after 24 h with a visible message. The 24 h sweep also lists a `watchman_start` answered without a final echo and leaves its record alone: its session may run.
- `hub_on_relay`, and a relay move the phone cannot use, move a Relay-made link to CloudKit whatever the account. A left-behind phone's later lapse can queue a new request toward iCloud for a Mac already there.
- The CloudKit drain keeps the phone's own `device` record and re-fetches the whole CloudKit database once per launch.
- A lost or late ack across two rotations within 7 days, with an echo overwrite between, can delay that overwrite until its epoch retires.
- A link unlinked offline before the hub's first start on a sidecar with migration 00016 reads its empty epoch as iCloud.
- When two lapses overtake each other the term date can only move later.
- A phone whose Mac moved with a marker it cannot open does not know it: it shows no banner and keeps a stale row, left for Forget This Tower. Paying alone may not bring it back.
- An iCloud-only merge does not reseal the outbox. After a phone leaves the relay, a fetched merge reseals only the rows of the epochs it drops.
- A phone away three or more rotations returns with its old outbox: rows of a gone epoch are resealed or refused with `skip_to`, so a stale action may reach the hub and be answered expired.

## Tests

- Follower: the sim twins ([relay-client-testing.md](relay-client-testing.md)), `MacMovedWiringTests`.
- Pages: `HostedRelayTransportTests+Pages`, `ReplicaTests.testHydrateMidLoadAppliesAndCompactsOnceTheLoadEnds`, `FetchCadenceWiringTests`, `PushLaunchSocketTests`.
- Heartbeat copy: `SecureTransportTests.testHeartbeatCopyWireNameMatchesTheHub`, `RelayFeedTests`, `ReplicaStoreHeartbeatTests`, `LinkingViewModelTests.testMailboxStampNeverCountsAsDataAfterLink`, `HubSessionLoadProgressTests`, `ReplicaFreshnessTests`.
