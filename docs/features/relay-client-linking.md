# Relay client: keys, linking, slots and the upgrade

How the phone gets its relay identity, links a Mac over Relay, decides the route of a scanned code, moves an iCloud link to Relay, and keeps its slots.

Overview: [relay-client.md](relay-client.md). The hub's side: [go-hub.md](go-hub.md). Mailbox and data lanes: [relay-client-transport.md](relay-client-transport.md).

## Identity and Keychain items

`KeychainRelayIdentity` is the app's `AppAttestKeyStore` and owns four items:

- **`relay.auth`**: the Ed25519 private key, raw 32 bytes. `signer()` creates it on first use with `add`, never `write`, so two creators never clobber and a lost race reads the winner's. `existingSigner()` never creates. A locked device throws `KeyStoreError.locked` and creates nothing. A stored key that does not parse is `.corrupt` and is kept.
- **`relay.attestkey`**: the App Attest key id. A read error returns nil and leads into the lost-key path; it never touches `relay.auth`.
- **`relay.account`**: `<uuid> <origin>` in one item, so the id and the relay that gave it never part. An id of another origin (staging, then production: the Keychain outlives the update) or a bare UUID reads as none. The phone registers again (the same key gives the same account) and the record is replaced only after the answer. Its writer is `keepAccountID` only, and the first record for an origin wins.
- **`relay.deletePending`**: the account deletion's marker, [relay-client-deletion.md](relay-client-deletion.md). A locked or corrupt item throws, never "no marker". The Kit only stores its origin; the app must drop a marker of another origin, or a deletion on staging would delete the production account.

All are `KeyAccess.afterFirstUnlock`, data-protection keychain, never synchronizable, in the app's private access group and never in the alerts group the notification extension reads. The phone's `relay_device_id` is lower-case unpadded base32 of SHA-256 of the `relay_auth` public key (52 characters, `RelayIDs`). Only op names and codes are logged.

**`wipe()`** removes them in the order `relay.attestkey`, `relay.account`, `relay.auth`, `relay.deletePending`, so a wipe killed half way leaves the marker and is repeated. Another instance that writes after the wipe would store a new item, so the caller first ends its relay session and calls `retire()` on the instance; later writes then throw `RelayIdentityRetired`.

## Pairing mode

- `HostedRelayTransportMode` is `.hub` or `.pairing(slot:)`. In pairing mode both lanes map to the zone `pair/<slot>`: the hello is the relay lane and the keybox the data lane, as on CloudKit, so `SecureTransport`, the keybox read and `waitForGrant` need no special case.
- After promote the same store serves hub mode. `relay_zone_names` records each lane's zone, so a lane whose zone changed resyncs from 0.
- `HostedRelayPairing` wraps the account operations: `accountState()`, `open(mac:)` (slot pre-check first), `promote(slot:)`, `close(slot:)`, `removeSlot(mac:)`, `vouch(hubDeviceID:authPub:)`. Its refusals are `Refusal` and `VouchRefusal`.
- `vouch` takes a new nonce and a new assertion at every attempt (assertions are serialized with login on the one App Attest counter). `ATTESTATION_FAILED` retries once, then takes the lost-key path, then once more.

### Confirm, vouch, promote

1. Keys are saved, then `PromotedLink` (`LinkStore`) is written as `.confirmed`.
2. `vouch`, then `.promoteSent`, then `promote` (a `HUB_NOT_VOUCHED` vouches again once), then `.promoted`, then linked.

- A definite refusal after `.confirmed` moves it to `.needsOwner(reason)` with the keys kept; only the owner's Cancel deletes them. A full phone registry is `.needsOwner(.tooManyMacs)`.
- `PromotedLinkResumer` resumes confirmed links at every launch and foreground; they never hold the link screen. A `.promoteSent` link whose answer was lost asks the account state before it promotes again.
- **An entry this build cannot read** (a newer build's case after a downgrade) is skipped, kept as stored through every write, and logged once. Only the owner's own removal of that hub deletes it (`LinkStore.removeUnreadablePromoted`), so a later build cannot bring a removed Mac back. There is no age rule and no screen for it.
- `LinkStore` is the only writer of `link.promoted`, driven by `LinkingViewModel` and `PromotedLinkResumer`.

## The link route rule

`LinkRoutePolicy.decide` (and `route`, which adds the slots and iCloud reads) is pure over the code, `RelayAvailability` and three closures, each asked only where needed: the paying check, the device's entitlement, and whether iCloud is usable.

### The hub is on iCloud

The code offers Relay (`offersRelay`) when its relay identity is coherent, its `transports` lists `relay`, and it carries `relay_switch: true` (`LinkPayload.relaySwitch`: only a Mac that moves itself to Relay after a slot pairing sends it; see "A Relay link moves a CloudKit Mac to Relay" in [go-hub-linking.md](go-hub-linking.md)). Then, in order:

1. Neither route offered: `.refuse(.refused)`.
2. No Relay offer, or the relay not `.available`: `.cloudKit`.
3. Paying: `.relay(mac:authPub:)`. If every slot holds another Mac and iCloud is usable: `.cloudKit`. Without iCloud the slots screen is the only way on.
4. Not paying: `.cloudKit`.
5. `.updateRequired`: `.refuse(.updateApp)`.
6. Any other failure: a refusal with its reason, but only when the device holds a current entitlement; else `.cloudKit`. An unknown answer is never read as "not paying" for a phone that pays.

### The hub is on the relay

- Available and paying: `.relay(mac:authPub:)`.
- No definite answer: a refusal with its reason (`LinkFailure.relayUnreachable`, `.relayNotVerified`, `.relayFailed`), so a paying phone is never sent to iCloud.
- The phone cannot use the relay: `.macOnRelay` when the hub also offers CloudKit, `.needsRelay` for a relay-only hub. It is not linked over iCloud only to receive `hub_on_relay`.
- `NOT_FOUND` at `open_pairing`: `.macNotOnRelay`.
- On the iCloud path too, the completion fetch after the keys checks the newest transport marker and `hub_on_relay`. A link that never saw a heartbeat after its `linkedAt` ends with a `LinkNotice`; one that was alive follows the follower.

### The entitlement read

- `StoreKitRelayStore.holdsCurrentEntitlement` uses verified `Transaction.currentEntitlement(for:)` only, never `AppStore.sync()`, so a scan never asks for an Apple ID.
- A transaction counts while not revoked and before its expiry, or past it in billing grace.
- One read is shared by every scan (`SharedEntitlementRead`): a caller waits at most 5 s and then counts as not entitled; a read older than 60 s is abandoned when the next caller joins. So a hung StoreKit read neither piles up waiters nor makes the phone "not entitled" for the session.

### Registration before the account read

- `HostedRelayLinkOps.accountState` first registers the phone through `HostedRelayAccount.accountID()`: a no-op once the id is stored, else `HostedRelayClient.registerIfNeeded()`. Without it a phone that never registered is refused at login and a free phone sees "Couldn't reach Relay".
- `register()` is single-flight, so App Attest attests once. An account id that is no UUID is never reused.
- It registers only where the account is read, so a plain iCloud code asks the relay nothing. A transport's `start()` registers only while the client has no account id, so a known id never reports the relay reachable.
- A failed registration is `RelayRegistrationFailed` and reaches the route as `LinkRoutePolicy.AccountFailure.notRegistered`. On a hub on iCloud it is a read without an answer; on a hub on Relay it is the refusal with its reason.

### Why there was no answer

- `RelayNoAnswer(error)` sorts a failed relay call, and its texts live only there: `.unreachable`, `.attestation`, `.updateRequired`, `.failed`. Only `.unreachable` says "Couldn't reach Relay".
- The reason changes the words only, never the route or what a button does.
- `RelayAccountCenter` keeps two, `readNoAnswer` and `pressNoAnswer`, because the read that ends a press does not explain the press.
- Limit: the first fetch of a pairing slot (`readBaseline`) says "Couldn't reach Relay" for any failure.

### Subscribe on the refusal

- `.needsRelay` and `.macOnRelay` keep the scanned code (`LinkFailure.keepsCode`) and lead with **Subscribe** (`LinkingViewModel.offersSubscribe`) when the app has the account center. A `.macOnRelay` that ends an iCloud link after the keys keeps no code and offers only Scan again.
- The retry does not hang on the sheet. `LinkingViewModel.followSubscription` follows the center, and once it newly turns paying (`RelayCenterAnswer.paysNewly`) `subscriptionMoved` closes the sheet and opens the kept code again. A `.done` or `.paying` that was already there opens nothing.
- A purchase that lands while a scan reads the account is caught when the refusal shows (`retryIfPayingSinceTheScan`), at most once per code.
- A code past its lifetime ends on `.expired`. Cancelled, pending, refused or not confirmed: no retry, the refusal and Subscribe stay.

## Relay ids and their proofs

- The Kit reads `LinkPayload` v3 and v4 (`newestReadable`) and issues v3. A v4 code's `relay_device_id` must equal the hash of its `relay_auth_pub` (`badRelayIdentity` otherwise).
- **The proof** (`RelayIDProof.message`) is a `relay_auth` signature over `"watchtower/v1/relay-id"`, 0x00, hub id, device id and relay id.
- **An iCloud-linked phone** names its relay id in its own `device` record (`DevicePayload`: `relayDeviceID`, `relayAuthPub`, `relayIDSig`), only while `LinkRecord.relayUpgrade` is set and the relay is available. Every other device record is byte for byte an iCloud link's.
- **A slot hello** proves its id too (`RelayLinkOps.relayIDProof`). The hub marks the link as one over Relay, and moves an iCloud Mac to Relay for it, only when `link.slotRelayIDProof` holds. An older phone's hello without a proof still links; its id is kept as an unproven claim, and the Mac never moves for it.
- **Who wins:** a proven id (record or slot hello) takes the id off any other row that holds it, because only the key's holder can sign. An unproven hello never takes an id another row holds.
- The hub stores a record's id only when `link.VerifyRelayIDProof` holds, then clears the phone's admission stamp and re-syncs `set_hub_readers` and the account state at once.
- A relay-only link needs no iCloud account: `CloudKitLinkAccess` joins and leaves nothing for a relay route.
- Both sides are pinned by `device_hello` and `device_payload` in `hub_contract_cases.json`.

## Upgrading an iCloud link to Relay

`HubSession.upgradeToRelay()`, pressed in the Connection section, runs `RelayUpgrader` (`RelayUpgrade.swift`). Its state is `LinkRecord.relayUpgrade`; one a build cannot read counts as absent. Each step is persisted before the next with a compare-and-set, so a rejection or a switch meanwhile wins.

1. **Checks**, writing nothing: the relay available, the hub's relay identity coherent, `ordered_actions`, paying. A failed account read is a no-op.
2. **`namingRelayID`**: the device record with the proof, flushed on iCloud.
3. **`vouching`**: `vouch_hub`.
4. **`addingSlot`**: `add_slot` (`HUB_NOT_VOUCHED` vouches again once). A Mac already in the slots skips steps 3 and 4.
5. **`awaitingReader`**: one `data/<mac>` pull on the relay per pass (`FORBIDDEN` means not a reader yet), at most 24 h from `add_slot` (`RelayUpgrade.readerWaitLimit`).
6. **`requested`**: `transport_switch{relay}` through the ordered outbox, with the same control id in the relay mailbox. That relay copy is owed on the record (`relayCopyOwed`) until the relay holds it.
7. **`switched`**: the follower's move to the relay, or the answer, ends it.

### Answers and refusals

- `too_soon` keeps `retry_after_s` as `.tooSoon(retryAt:)`. `not_paying` and `not supported yet` end it. A first `unavailable` asks once more; a second ends it. A reason this build does not know reads as `unavailable`.
- Other refusals: `.noRelayIdentity`, `.relayOff`, `.vouch`, `.replacementLimit`, `.readerNotConfirmed`. Every text is in `RelayUpgradeRefusal.message(macName:now:)`.
- The slot is kept after any refusal and freed only by an unlink: the farewell, then `remove_slot`, a failure kept in `pending_slot_removals`.

### When passes run

- At launch, on the foreground and after a fetch (at most every 30 s while active).
- A fetch that fails or hangs resumes nothing, so `HubSession.pendingSwitch` also runs `resumeOnTimer()` every 30 s while the app is active and an upgrade is at `requested` or a `TransportRequester` request is open. The answer on the relay is then read whatever iCloud does.
- A tick starts nothing while a pass is in flight, and starts no new call once the app left the foreground. It stops at the first tick with nothing pending.

### The route move

- The row takes the relay route at once. The session is rebuilt only after its running fetch ends (`AppRoot.performRouteMove`), because an old fetch must never write into a closed replica.
- A fetch that hangs on iCloud gets 10 s (`SessionCadence.routeMoveFetchGrace`), then the old transport is stopped and the move still waits for the fetch to end. `CloudKitTransport.untilStopped` returns whether or not the direct database call ends; a late result is dropped.
- A row that cannot be read counts as another route, so that wait is bounded too; still unreadable after the cut, the hub stays unopened.
- A session cut off this way is always rebuilt, even when its row went back meanwhile.

### Coming back after a lapse while the hub is on iCloud

The relay's data zone can hold a keybox of this phone without usable keys: sealed to the ephemeral offer the phone erased when it followed to iCloud. It may hold the upgrade at `awaitingReader` only while the hub really runs on the relay.

- The stored marker cannot tell, because iCloud's zone keeps the marker of the hub's earlier move. So the reader wait also opens the marker in the relay's data zone (`HubSession.openRelayMarker`, `runsOnRelay(relayMarker:)`). One toward iCloud in a later epoch releases the step.
- `hubOnRelayAt`, a `hub_on_relay` read by the session, and a relay marker that is absent, older or does not open still hold it. So does a zone not read to its end, or a keybox of this phone there in an epoch above the marker's.
- A held pass logs `relay upgrade: the keybox there has no keys for this phone and the hub reads as on the relay; waiting`. The app shows nothing until the 24 h limit.
- A phone that comes back more than 7 days after the switch opens neither marker, so nothing says the hub is on the relay, and the step asks.

## Slots

- A phone holds at most three Macs (`HostedRelayLimits.maxMacSlots`). A fourth shows the slots screen (`RelaySlotsModel`, `RelaySlotsView`) with **Remove**, which runs that Mac's whole unlink: the farewell, then `remove_slot`, retried at launch (`pending_slot_removals`, `pending_farewells`).
- The card's "Towers on this subscription" row (`.manageTowers`, `LinkingViewModel.manageAccountSlots`) opens the same list at any count, so a dead Mac's slot can be freed. A removal there continues no link. The row is plain text with 0 slots taken, in the demo, and while a link, an unlink or an account deletion is under way.
- A Mac not on this iPhone asks first: it may still be in use. A Mac linked here is unlinked even when it runs over iCloud now, because the slot outlives a switch. A Mac whose upgrade has not ended has its name from `addingSlot` on (`LinkRecord.names(relayMac:)`).
- A failed read shows its reason and **Try Again**, never an empty list.
- A Remove carries the row's kind it was confirmed for (`stillConfirmed`): a link that took the slot while the alert was open is not unlinked. An answer that arrives after the screen closed changes nothing on it; the relay is the truth.
- `ACCOUNT_DELETED` on the list's read runs the deletion's wipe, unless it answers after one.

## Limits

- On a new device before **Restore Purchases**, a paying phone whose paying check gets no answer links over iCloud. It moves later through Connection, **Relay**.
- A link refused for good after the owner's confirmation waits as a row in Towers until the owner cancels it, and the Mac keeps a linked device that never reads until it is removed there.
- A slow readers sync keeps "Waiting for <Mac>" longer. Until the first data-zone read succeeds, `FORBIDDEN` is "not a reader yet", retried with no time limit.
- An upgrade whose answer is lost waits at `.requested` with no time limit.
- `relayUse` is `.no` for a hub without the Mac's relay id: a move to the relay is refused.
- A re-delivered `device` record does not apply its proof again. Only a new record from the same identity can move a relay id.
- **A closed hub misses a relay farewell.** The relay refuses its mailbox read once the slot is gone, and the phone waits only 3 s. The Mac keeps the row until the owner removes it. A later proven record or slot hello of the same phone takes the relay id off that row.
- `cancelPromoted` killed in the farewell's pause leaves the promoted link, and the next launch resumes the link the owner cancelled. `retrySlotRemovals` on activation can free the slot before the pause ends.
- A relay-only link without iCloud has no fallback until a re-link.
- Linking over Relay may dial twice in a row, never in parallel.
- The route-move tests use fake engines. They do not show that a real hung `CKSyncEngine` fetch ends on `cancelOperations`; one that ignores it holds the move until the app restarts. So does a conditional CloudKit save that hangs (`HubSession.shutDown()` waits for `outboxWork`).

## Tests

- Route and refusal: `RelayNoAnswerTests`, `RelayLinkSubscribeTests`, `RelayLinkingE2ETests`, Kit `HostedRelayAccountTests`.
- Upgrade: `RelayUpgradeCopyTests`, `RelayUpgradeWiringTests`.
- Contract: Go `TestHubContractFixture`, `TestDevicePayloadCases`, `TestHelloFixtureRelayIDRule`; Kit `HubContractFixtureTests`, `RelayIDProofTests`.
