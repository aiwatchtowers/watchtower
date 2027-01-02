# Mobile Kit: transport, replica, outbox

The shared Swift package `WatchtowerKit/`: `WatchtowerSync` (wire types, sealing, transports, replica, outbox, relay feed) and `WatchtowerKit` (typed payload mirrors and text rules). Part of [mobile-companion.md](mobile-companion.md). Sealing: [mobile-companion-encryption.md](mobile-companion-encryption.md). The hosted relay transport (`WatchtowerHostedRelay`), switches and resends: [relay-client.md](relay-client.md).

## Wire rules

- **`RelayCoder` is the one coder**: snake_case keys, Unix-second dates, sorted keys; a nil optional is an absent key.
- **Decoding is tolerant.** An unknown `ActionStatus` or `RecordingUploadStatus` reads as `pending`, an unknown `ActionReason` as nil, and enum-like slice fields are `OpenWireValue` (the raw string is kept, `isKnown == false`). An unknown record kind is logged once and ignored. So a record from a newer tower never fails as a whole. Keep this when you add a field.
- **Kinds**: `SliceKind` (hub to phone), `RelayRecordKind` (phone requests and mailbox records), `ActionKind` with one typed `ActionParams` struct per kind (`wireParams()`). `JSONValue` has `.bool`, `.array` and `.object` for params only; a database row never produces them.
- **The heartbeat counts only from the data zone.** A share participant can write to the relay zone, so a copy there gives at most its stamp (`ReplicaStore.noteMailboxHeartbeat`).
- **Clipping.** `<field>_clipped` and `<list>_more` are absent unless the hub cut something, so the mirrors keep them optional.
- **Mirrors** are in `WatchtowerKit/Sources/WatchtowerKit/Models`. `session_report` is the CLI's own JSON: dates stay Go's UTC strings and every key may be absent. Calendar and transcript times stay stored ISO 8601 strings; `CalendarEvent.localStart(in:)` puts an all-day event, stored as UTC midnight, on its local day. A transcript's body is the record's `segments.json` asset.
- **`OwnerAskAnswer`** encodes byte for byte like Core's and Go's (`internal/asks/testdata/answers`). A missing question or item id resolves to its 1-based position in all three.
- **`verdict_optional`** is sent only when true, for an open review whose stored payload has questions and whose `doc_type` is not spec or plan (`asks.VerdictOptional`). The phone then offers **Send answer** instead of **Approve**. It can be true while the payload is clipped, so the phone does not assume that the questions are there.
- **Fixtures**: `WatchtowerKit/Tests/Fixtures/` holds the frozen payloads. The Kit's tests and the hub's read the same files, so a changed encoder fails on one side.

## Link payloads

- **`LinkPayload`** is the QR: `watchtower://link?d=<unpadded base64url JSON>`, sorted keys, single-use 32-byte nonce, `exp = iat + 600`. The Kit issues v3 (`currentVersion`) and reads up to v4 (`newestReadable`). The version is checked first: a newer code says to update the iPhone, an older one to update the tower. A code for another container is refused. Expiry and nonce are the hub's and the link flow's checks, not the codec's.
- **v4** makes `container` and `owner_user` optional and adds `transport`, `transports`, `relay_device_id` and `relay_auth_pub`. The relay device id must be the base32 SHA-256 of the auth key (else `badRelayIdentity`).
- **`DeviceHello`** may carry `relay_device_id` (coding key `relayDeviceId` under `RelayCoder`), and its `device` part the proof `relay_auth_pub` and `relay_id_sig`. The hub marks a link as one over Relay only when the proof holds for the named id.
- **`Keybox`** is `{grant, keys?}` sealed to one phone. `device_grant` readers get its `grant` part.
- **`DeviceGrant`** facts: `link_refused` (an unknown value is still a refusal), `typing_allowed` (default false), `start_sessions_allowed` (the phone's own switch as the hub stored it), `start_sessions_granted` (the hub's permission; `mayStartSessions` falls back to the switch for a hub that does not send it), `awaiting_confirmation`, `revoked`.
- **A grant that does not open never reads as "not allowed".** `grantProblem` (`.unreadable`, `.newerFormat`) gives Start, typing, the permission card, Chats and Settings their own line. A read refused by a locked keychain raises no problem and is never cached.

## CloudKit transport

`CloudKitTransport` adapts `CKSyncEngine` and carries sealed records only. `import CloudKit` stays inside `CloudKitTransport/` (`SeamBoundaryTests`). `InMemoryCloudTransport` is the test and demo double.

**Buffer.** Engine events land in `TransportStore` (GRDB): an event buffer whose local sequence numbers are the consumers' change tokens, a pending-send queue, archived system fields and the engine state.

- **A fetched batch is never skipped.** A batch or poll page is stored in one transaction. When an engine batch fails to buffer, the engine state is not saved until a later zone poll has read every zone again, or until the engine restarts from the last good token. A poll page that fails keeps its zone's token. A batch may arrive twice: consumers take replays.
- Events of a stopped or replaced engine are dropped, so a late state update saves no token.
- **Scope.** `private` is a phone on the Mac's Apple ID, `shared(ownerName:)` another one. A store opened under another scope wipes itself first. Only the hub role creates or deletes zones.
- **Retention.** Consumers compact the events behind their saved token (`CompactingTransport.compactEvents`); data-zone compaction also deletes the stash files, so copy an asset before you compact past it.
- **Closing.** `TransportStore.close()` is final: every later call throws.

**Zone poll.** `CKSyncEngine.fetchChanges()` fetches only zones that a push has marked, so without a push it sends no request at all. So every `pull()` also polls each zone with its own token (`poll_tokens`) through `SyncEngineDriving.fetchZoneChanges`. The push fetch (`fetchForPush`) skips the poll; the 60 s safety poll, pull to refresh and the return to the foreground keep it. An expired poll token restarts that zone; no poll runs after a failed engine fetch or while stopped, unlinked or throttled.

**Errors.**

| Error | What happens |
|---|---|
| `.limitExceeded` | halve the batch |
| A record refused alone, or its asset file gone | drop it from the queue and report it |
| `.requestRateLimited`, `.zoneBusy` | wait out `Retry-After` |
| `.quotaExceeded` | pause sends until `resume()` |
| Expired change token | fetch once more from the start |
| Zone gone, phone role | `TransportEvent.unlinked`, final for that transport; the phone never recreates a zone |
| Zone gone, hub role | register it again so that pending rows recreate it |
| Account sign-out or switch | wipe the store and restart the engine |

**Records.** A record is a `WatchtowerEnvelope` with the envelope in `encryptedValues["payload"]`; a signal is a payload-free `WatchtowerSignal`. Other types are ignored on fetch. Deleting a record the server never saw counts as success. `CloudRecord.origin.author` is the fetched record's creator; the hub's device gate reads it, and it is never sent.

**Assets.** An asset is always a sealed file (`ChunkedAssetCipher`; the key is inside the envelope). Fetched files are copied into a stash named by the SHA-256 of zone and record name, so a server-supplied name never becomes a path. A file over `TransportStore.maximumStashBytes` is not copied. Limit: once CloudKit purges its own copy, the hub reports such an upload as missing instead of too large; only a phone that bypasses its uploader's cap can send one.

**Direct save.** `saveDirectly`, through `TransportFactory.sendDirectly`, writes one record outside the engine as a compare-and-swap with one retry over the copy that refused it. The unlink farewell uses it: a late farewell must not overwrite the `device` record of a new link to the same tower.

## Conditional writes

`ConditionalTransport` extends the seam with `save` and `delete` under a `WriteExpectation` (`.none`, `.absent`, `.seq(recordSeq)`) and one outcome per item: saved, deleted, `conflict(current:)` or `refused(TransportRefusal)`.

- On CloudKit they go outside the engine, for relay-zone records only. `record_seq` is a local number for one stored system-fields archive, because CloudKit's change tags are opaque strings.
- **Refusals**: network, service and account trouble is `.unreachable`; throttling `.rateLimited`; then `.quotaExceeded`; a missing zone, no permission, bad arguments or a single record too large is `.permanent`; the rest `.transient`. `.entitlementInactive` comes from the relay only.
- **CloudKit has no conditional delete.** The phone checks the stored version, then deletes unconditionally, so a hub write in between is lost. That is why the phone deletes only final echoes, read controls and its own unanswered action.

## Replica

`ReplicaStore` is the phone's mirror of the data zone. It holds **ciphertext**: each row is the hub's envelope, opened on read.

- **`apply`** takes one batch in one transaction, refuses a token older than the stored one, checks each hub signature with the public key (so it works while the phone is locked) and refuses another hub's or older versions. **`indexPending()`** opens the new rows once the epoch keys can be read. A corrupt row is skipped and counted, never failing a batch.
- **Other tables**: `data_seen` and `relay_seen` (rollback guards), `replica_meta` (tokens, sequence ceiling, flags), `pending_actions` (the outbox overlay), `phone_recordings`, `slice_assets` (sealed bytes up to 20 MiB), `kept_chats` (see [session-chat-feed.md](session-chat-feed.md)).
- **Change stamps.** `slice_kind_versions` has one stamp per kind, which the UI's observations track (`kindVersionsRegion`). `indexPending` stamps the kinds it opens; `apply` stamps only deletions and rows in a newer format. `keyRefusalCount` counts rows that a list read skipped because keys were not readable.
- Tables are made with `CREATE TABLE IF NOT EXISTS`; the replica is not the Go goose database. `resetSyncTokens()` is for the demo only.
- **`ReplicaHydrator`** pulls one cycle at a time; a second caller waits for the running one.

## Outbox

`ActionOutbox` seals an action when it is enqueued and keeps only the sealed envelope. Within one epoch every retry sends the same bytes. Without a device id it refuses (`notLinked`); a locked keychain throws before anything is sent.

**Ordered path.** It runs when the hub's grant carried `ordered_actions` at least once (the flag in `replica_meta` is never turned off again) and the transport is conditional. Otherwise, as in the demo, an action takes the legacy path: one save, echoes, and failure after 24 h with no echo.

- **Rows.** `action_seq` is drawn inside the insert's own transaction and never reserved in blocks: a hole reads as a gap to the hub. `delivery` goes `queued`, `sent`, `settled`, or `undelivered` with a reason (`refused`, `no_answer`). The record name is `a-<DEVICE_ID>-<action_seq>`, a control's `c-<uuid>`.
- **One chain.** Flushes, `resend_from`, Retry and the 24 h withdrawal run one after another. An enqueue asks for a flush and does not wait for it.
- **A flush** writes controls first, then actions in order, each under its expected version, and stops at the first refusal that is not permanent. A permanent refusal lists the action as Not delivered and goes on. On a conflict the hub's final echo settles the row, and anything else is overwritten once. A flush drops nothing.
- **Echoes.** Any echo means sent. `held` with no reason is only a gap. `applied` removes the row; `failed`, `expired` and `cancelled` settle it with the reason.
- **`resend_from(n)`** (`resendFrom`) puts sent rows from `n` back in the queue. A row of the current epoch keeps its bytes. A row of an older epoch is sealed again under the current one, with the same `action_seq` and record name; one that does not open becomes Not delivered (`resealOlderEpochs`). Without a device id or a hub id it throws before anything moves (`notLinked`, `noHubID`), because the hub asks only once per gap.
- **`skip_to`.** If the first row still held is later than `n`, a `skip_to` goes first. The phone never skips on its own.
- **24 h with no answer.** The row's own record is deleted under the version it wrote, and the action becomes Not delivered (`no_answer`).
- **Limits.** A copy of an older epoch at a row's name heals only through the 24 h rule, so it can stall that hub's order for a day. A withdrawn number that the hub never asks for again keeps later rows held; that needs an envelope the hub cannot open at all.
- **Dismiss** refuses a row still queued or sent (`ReplicaStore.dismissAction`). **Retry** enqueues a new action with the same content at the end, then dismisses the old row. Screens: **Waiting to send** and **Not delivered** (`OutboxBacklog`, `NotDeliveredModel`; guide: [iphone-not-delivered.md](../guide/features/iphone-not-delivered.md)).
- **`sendNow`** is the one send outside the outbox, for an action that is worth something only now (`mac_load_request`): no row, no number, never retried, never listed as Not delivered.

**`RelayFeed`** is the only consumer of the phone's mailbox. It sends `action` echoes to the outbox, `recording_upload` echoes to the uploader and `control` records to their handlers; a control naming another phone or hub is dropped. The token is saved at the end of a batch, so a throw replays the batch, and routing is idempotent. Handled controls are remembered for 15 days. After the token is stored, read controls and final echoes are deleted, best effort. The tower reads as online while its heartbeat, or the mailbox copy's stamp, is under 35 min old (`heartbeatStaleAfter`).

## Tests

- Wire: `RelayPayloadTests`, `ActionStatusTests`, `SliceKindTests`, `KitFixtureTests`, `LinkPayloadTests`, `HubContractFixtureTests` (with Go's `TestHubContractFixture`), `WorkbenchMirrorFixtureTests`, `CalendarMirrorFixtureTests`, `GoSealedEnvelopeTests`.
- Transport: the `CloudKitTransport…Tests` classes, `CloudKitConditionalTests`, `InMemoryConditionalTransportTests`, `TransportStoreTests`, `TransportAssetTests`, `SeamBoundaryTests`.
- Replica and outbox: `ReplicaTests`, `ReplicaResetTests`, `ReplicaSliceAssetTests`, `ReplicaHydratorTests`, `ReplicaOutboxTests`, `ActionOutboxTests`, `ActionOutboxOrderedTests`, `ActionOutboxSendNowTests`, `RelayFeedTests`, `OrderedSimTwinTests`; on the phone `NotDeliveredModelTests`, `OrderedActionsWiringTests`.
- `make kit-test FILTER=<TestClass>`.
