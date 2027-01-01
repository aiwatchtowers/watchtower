# Go hub: transports, admission and the transport switch

Part of [go-hub.md](go-hub.md). How the hub talks to the hosted relay and to iCloud, when it is allowed to, and how it moves between the two. Everything that leaves the hub is a sealed `secure.Record`; a transport refuses anything else. Code: `internal/hub/transport`, `internal/hub/switcher`, `internal/hub/admission.go`, `paying.go`, `icloud.go`.

The phone's side of Relay, billing and its account is in [relay-client.md](relay-client.md).

## The seam

`transport.Transport` is `Write`/`Changes`/`Delete` with `Expect` preconditions over zones. A data zone holds the slices, a mailbox per phone holds actions, echoes and controls.

- **`relay`** is the hosted relay's client. It keeps one mailbox per phone.
- **`cloudkit`** is the client of `WatchtowerCloudBridge.app`. All phones share one mailbox, `RelayZone`.
- **`memfake`** stands in for both in tests.

### The vendored relay client

`make relay-go` copies the relay's Go client and generated proto, pinned in `transport/relay/VERSION`. A re-pin overwrites local changes that are not in the relay repository. `diff` the copy against a relay checkout of the old pin first, and put these back: `Conn.Connected` in `client/ws.go`; the non-200-without-an-error rule of `post` in `client/client.go` with its two tests; `Error.RelayNowMs`, filled by `errorOf` and read by `relay/errors.go`; the fake-clock timing tests in `client/client_test.go`.

## Relay operations

- **Over the open socket.** Once `Connect` opened the WebSocket every operation goes over it. HTTPS is used before `Connect`, after `Close`, and for a request the socket refused before writing it (`client.ErrNotSent`) or the relay answered `UNAUTHENTICATED`.
- **An unknown outcome** is a socket lost after the frame went out, or an operation unanswered for 30 s. Reads, and saves or deletes whose every item is conditional, are sent again over HTTPS (a landed item comes back as a conflict on the hub's own record). Anything else returns `transport.ErrUnavailable`, and its caller's retry reads again.
- **Half the deadline.** Such a read or write whose caller has a deadline waits on the socket at most half of what is left (`socketBound`), so the HTTPS resend keeps its turn. A context that ends while its frame is being written closes the whole socket; the live link then reconnects and re-reads its zones.
- **Saves stay under the relay's cap** (`transport/relay/save.go`). The relay refuses a record over 1 MiB and a request body over 1 MiB + 64 KiB as a whole. `Save` packs items in order into requests of at most 960 KiB (`saveRequestBudget`), uploads each request's assets first, and refuses an envelope over 1 MiB alone. A request still refused `RECORD_TOO_LARGE` is halved and sent again.
- **Any other failure fails the whole call.** Earlier requests may already be in the zone, and the next try sends everything again. Limit, shared with CloudKit: the publisher records none of a failed call's items, so an item removed before the retry leaves its record in the zone.
- **Zone subscriptions** (`watchZones`). A zone the relay refuses waits 1 min doubling to 10 min (`maxSubBackoff`). The hub turning vouched clears the waits; a newly admitted phone makes the refused zones due at once (`retryZonesNow`). A refusal by design while unvouched is not logged; any other logs once per streak.

## Vouched admission

The hub registers as `DEVICE_KIND_HUB` with an empty attestation and logs in by Ed25519 only. A phone that holds the subscription vouches for it.

- **Until `get_account_state` lists a phone holding the hub in a slot**, the hub writes only its `pair/<slot>` zones: the publisher and the processor are held (`applyGate`), with no `set_hub_readers`, no data-zone or mailbox operation and no wipe. Status reason `not_vouched`.
- **`HUB_NOT_VOUCHED` on any operation** clears the slots and closes the gate, with no re-register and no retry. Unvouched after a phone had been admitted is `vouch_revoked`: nothing is published and the sidecar is kept, across a restart too. A new vouch and slot admit it again.
- **`SLOT_ADDED`** opens the gate at once and stamps `devices.relay_admitted_at`. It is best effort: a hub whose socket was closed then learns of its slot from a poll.
- **One door for account reads** (`readAccount`/`followAccount`): stamps first, then the gate. While unvouched there is at most one real read per 30 s (`unvouchedPoll`, the relay's limit).
- **Short retry after pairing.** A phone linked or unlinked opens a window in which the link check runs every 2 s, for at most 2 min (`linkSoonEvery`, `linkSoonFor`), until every linked phone holds the hub in a slot. The full check runs only on the first tick and when the slotted set changed. Otherwise it runs every minute (`linkEvery`).

## Who pays

- **Relay only hosts.** With no phone `paying` in `get_account_state` a headless hub is `paused` / `needs_relay` (`PayingWatch`): state kept, no handler run, sessions untouched. It reads again every 5 min and at once on an entitlement or slot refusal. Pairing is never paused. Resume publishes one full diff.
- **A phone's own relay id** comes from its `device` record or slot hello; see [go-hub-linking.md](go-hub-linking.md), "Which row owns a relay id".

## The transport switch

`hub_meta.transport` is `cloudkit` or `relay`. Only a person switches: a paying phone's `transport_switch`, `entitlement_expired`, or the owner's Link of a paying phone that paired over Relay ([go-hub-linking.md](go-hub-linking.md), "A Relay link moves a CloudKit Mac to Relay").

- A switch toward the relay waits at least 5 minutes after the previous one (`AntiFlap`); toward CloudKit it is immediate. A headless host rejects it.
- Every accepted switch rotates the keyring, leaves a notice in the transport being left, and keeps the old keys for 7 days.
- **The other transport is polled** every 30 s at most (`Switcher.PollOther`), so a request to switch back is read. That is why the bridge keeps running while the hub is on the relay.

### A switch to a silent CloudKit is refused

After 3 failed polls of CloudKit in a row (`silentAfter`) a person's request toward it is answered `transport_switch_rejected` / `unavailable` with `retry_after_s` 60. Nothing is recorded, and the next good poll accepts requests again.

- **A failure** is a mailbox read that failed `transport.ErrUnavailable`, a poll that used up its timeout, or a pass held because iCloud cannot be used. Any answered mailbox read starts the count over. A pass that read nothing, a read refused with another error, or one cut off by a stop changes nothing. So a CloudKit that answers only such errors never reads as silent.
- **Not refused**: `entitlement_expired`, a request toward the relay, and a request read on iCloud itself, which proves it answers. The iCloud copy of a request already refused over the relay is dropped as a repeat.
- The count is in memory, so after a restart the first request is accepted.
- Limit: the bridge refuses a whole change page when one record fails with an unlisted error, so every poll of that mailbox fails until the record is gone or the daemon restarts.

## Key rotation

- The keyring rotates every 7 days on the relay (`relayRotationAge`), every 90 days on iCloud (`RotationAge`), and after an unlink or a switch.
- **On the relay** a phone's `epoch_ack.next_kx` is stored as `devices.kx_offer` (only while it is not lapsed). At the rotation the hub draws an ephemeral key per offering phone, seals the derived keys as `epoch_relay_keys`, clears the ephemeral key, and sends a keybox sealed to the offer. A free phone gets a grant and no keys.
- Old keys are erased only for epochs that began on the relay (`hub_epochs.on_relay`).
- A republish after a rotation logs one line, `hub: rotation republish: complete|interrupted|resumed …`, with counts and sizes.
- Limits: [relay-client.md](relay-client.md).

## CloudKit through the bridge

`WatchtowerCloudBridge.app` is a signed `LSUIElement` helper in `Watchtower.app/Contents/Helpers/`. It carries sealed envelopes and metadata only: it holds no hub key and references no sealing or opening type (`CloudBridgeTests.testBridgeNeverOpensEnvelopes`). Code: `WatchtowerDesktop/Sources/CloudBridgeCore`.

- **Lifecycle.** The daemon launches it and restarts it with a backoff of 1 s to 60 s. `findBridge` looks in the outermost `.app` of the daemon's executable first, then in `/Applications` and `~/Applications`. It exits after 10 minutes without the daemon. A release build needs its own provisioning profile (`WATCHTOWER_BRIDGE_PROFILE`, `scripts/check-bridge-signing.sh`).
- **Socket.** `<hub dir>/bridge.sock`, 0600, peer uid checked, Hello first, length-prefixed protobuf frames of at most 4 MiB, pinned by `testdata/frames.json` on both sides. Only the hub's two zones are served. Assets travel as file paths, read from `<hub dir>/assets` and written under `<hub dir>/downloads`. A refused frame is `bad_request` and closes the connection.
- **State.** `BridgeTagMap` in `<hub dir>/cloudkit/bridge.db` maps change tags and server tokens to the seam's tags and cursors, under a `generation` minted with the file. A cursor or tag of another generation is `token_expired`, so a lost file resets cursors instead of accepting old tags.
- **Deletes.** Conditional deletes are checked against one read of the batch and are not atomic; the hub deletes conditionally only write-once records and its own echoes.
- **Batches.** At most 200 records and about 1 MiB per modify request (`CloudKitBridgeCloud.batches`). One refused `limitExceeded` is halved; only a record refused alone is `record_too_large`. A request that fails after earlier ones went through keeps their results and refuses the rest; a failure before anything went through fails the call.
- **Error classes.** An error with no class is `unavailable`. A single record's asset error (`assetFileNotFound`, `assetFileModified`, `assetNotAvailable`) is `bad_request`, because `unavailable` stops the publisher's cycle and one bad record would starve every later kind. The bridge logs the domain and code of both, nothing else.
- **Pushes.** Its own subscription `watchtower-bridge-db-<hub_id>` turns silent pushes into `Event{pull_now}`. The phone's `ask-alert-<hub_id>` is never touched.

### `hub_id` keeps its stored spelling

CloudKit zone names are case-sensitive, and phones compare `hub_id` as text. An adopted hub's id is lowercase, a Go-made one uppercase. So everything that names the hub in text (zones, codes, grants, the heartbeat, switch markers) uses `Keyring.HubIDText()`, never `HubID().String()`. Controls such as `resend_from` are the exception: the phone parses their id as a UUID.

- At start the hub compares `hub_meta.cloudkit_zones_hub_id` (absent means uppercase) with the stored spelling. When they differ it runs the account-change reset once and records the mark: releases up to v0.28.0 published an adopted hub into uppercase zones its phones never read.
- **Those uppercase zones are deleted once** (`retireOldCloudKitZones`, `RetireZones` to the bridge), with their subscription. Both sides refuse the stored spelling itself and any id that differs by more than ASCII case, so the phones' zones are never touched. The deletion is recorded only after the bridge answered; a failure never holds the hub and is retried with a backoff of 10 min to 12 h. A phone linked while the hub ran v0.28.0 lives in those zones and must link again.

## The iCloud account

- **No usable account** holds the CloudKit side (`no_icloud`): its processor reads nothing and, while CloudKit is active, nothing is published and the status is `paused` / `no_icloud`. A hub on the relay goes on. The bridge's `AccountStatus` is read at start, every daemon cycle, every 10 minutes and on a change; an account not read yet holds nothing. The first good read releases it with one full diff and one pass.
- **An account change, or a zone deleted on the server** runs `resetCloudKit` with the processor and the publisher held: `state.WipeSyncState` forgets the published state and the unpublished alerts and bumps `sync_generation`, staged assets go, and the full diff republishes everything. An account change also deletes CloudKit's mailbox token, and closes the old user's link (`link.Center.AccountChanged`). The ledger, the hub id, `enabled_at` and the keys stay.
- On a hub whose active transport is the relay only the mailbox token is reset, because the published state is the relay's.
- **A wipe that fails keeps both held** and is retried at each housekeeping run. Released unwiped, the full diff would match the old hashes and publish nothing into the new zone. A restart in between forgets the retry.
- Limit: the bridge creates zones on the first `zoneNotFound`, so a hub's first CloudKit save also reads as a recreation and costs one extra full publish. It cannot tell which zone was missing either.
- Account reads log once per run of failures.
