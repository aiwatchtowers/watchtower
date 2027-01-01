# Relay client: connection and transport

How the phone talks to the hosted relay: one HTTPS client and one WebSocket for the whole app process (`HostedRelaySession`), and one transport per tower, all in `WatchtowerKit/Sources/WatchtowerHostedRelay`. Overview and the other parts: [relay-client.md](relay-client.md). Spec: `docs/superpowers/specs/2026-10-29-relay-client-design.md`; for the socket events and the wake, `docs/superpowers/specs/2026-11-18-live-link-design.md`.

The rules and the numbers are those of the Go client (`internal/hub/transport/relay`). Change both sides or neither.

## HTTPS client

- **Ops.** `register` and `login` carry an attestation. Concurrent callers share one login in flight. An `UNAVAILABLE` answer is retried from 0.5 s, doubling to 8 s, within 30 s in total, and then fails. `UNAUTHENTICATED` triggers one relogin.
- **Session token.** It lives only in the actor's memory. Tokens, keys, envelopes, attestation bytes and signed URLs are never logged, written to disk or put in an error. Logs (`os.Logger`, category `HostedRelay`) carry op names, codes, zone kinds and counts.

## WebSocket

- **Open.** `HostedRelayConnection` dials `GET /v1/ws` with the bearer token, sends `Hello{1, token}` and waits for `HelloOk`. Then it subscribes each zone one by one; a refused zone is dropped and reported. After every connect it emits a record-less `zoneChanged` for each subscribed zone, so each is read.
- **A subscribe that gets no answer** within 10 s, or "try again later" (`UNAVAILABLE`, `RATE_LIMITED`, `TRAFFIC_LIMIT_EXCEEDED`), cuts the connection and keeps the zone. Such cuts in a row redial on a growing backoff, so no zone goes quiet for good.
- **Changing zones while connected** (`setZones`). Only the added zones are subscribed, each once per socket. There is no unsubscribe: a removed zone stays subscribed until the next connect with its events unreported. Added back meanwhile, it gets a record-less `zoneChanged` and no second subscribe. A zone removed while its subscribe is in flight gets no `zoneChanged`; added back by then, exactly one.
- **Keepalive.** A ping every 30 s. No pong within 10 s closes the socket and reconnects.
- **Backoff.** `defaultBackoff`: 500 ms doubling to 60 s, jitter in the upper half. A connection that reaches `HelloOk` resets it.
- The event buffer holds 256 events.

| Event | Reaction |
|---|---|
| HTTP 401 at the upgrade, or close 4001 after `Hello` | One login, one redial at once |
| Close 4001 mid-connection | A login replaces the token, then reconnect |
| Close 1001 | `onGoingAway` once, reconnect after a uniform 1-3 s |
| Close 4000 | `.stopped(.unsupportedVersion)`, no more dials |
| Close 4403 (account deleted) | A login at once; its `ACCOUNT_DELETED` stops the connection for good |
| 4008, 1006, 1011, a failed dial, a dead socket | `defaultBackoff` |

## Wake

On the return to the foreground the phone's fetch first calls `LiveTransport.wake()` (a no-op on CloudKit), which goes through `HostedRelaySession.wake()` to `HostedRelayConnection.wake()`. One wake runs at a time and every hub joins it; each caller's wait is cancellable on its own.

- The live socket is pinged with a 300 ms deadline (`wakePingDeadline`, tuned from `wake_ms`). A pong keeps it. The wake never waits on a dial.
- With no pong the socket is dead at once. Its generation is retired: its waiters fail as lost, new requests are refused before the write, so the reads go over HTTPS. A second socket is dialled in the background (login, upgrade and `Hello` within one 10 s handshake timeout).
- That redial is registered before the old socket ends, so the reconnect loop takes the end as a handover: no `disconnected`, no backoff. If the redial fails the loop dials again at once. A wake during a backoff cuts it and dials now.
- A redial given up at the timeout is cancelled and never upgrades later: the relay would displace the loop's newer socket.
- Request frames on one socket are written in order. A cancelled queued write is skipped without letting the next one overtake the write before it.
- `HubSession.setActive(false)` cancels the return's fetch, its wait on the wake and the pull it waits on. Stored pages stay, so the next pull resumes at each zone's cursor. A pull that joins a cancelled one waits for it to end and reads afresh.

## The shared session

- The relay displaces an older socket of the same device (close 1001). Two hubs, or a hub and a pairing slot, each with a socket would displace each other, so `HostedRelaySession` owns the process's one client and socket and routes events by zone. Transports `attach` and `detach(owner:)`.
- `SharedRelaySession` (`WatchtowerMobile/Sources/App/Hubs/RelayAvailability.swift`) builds it on first use, only when the relay is available.
- Account events (entitlement, version, attestation, deletion, controls) go to the session's own event stream, which the phone's `RelayAccountCenter` reads. The latched ones are level-like; `.reachable(true)` clears them.
- The session keeps at most 1 MiB of unread records per owner (`inboxRecordBytes`, each counted with 32 bytes of overhead). Past that, events reach a busy owner without their records, and it reads the zone.

## App Attest

- `AppAttesting` is the seam: `DeviceCheckAppAttest` in production, `FakeAppAttest` in tests. Every relay `register` and `login` carries App Attest (server rules: the relay repo's `proto/README.md`). Macs do not attest.
- `AppAttestFailure.classify`: `invalidKey` and `invalidInput` (Apple's answer to a key attested a second time) discard the stored key and the call goes on with a new one, once (`discardsKey`); `serverUnavailable` or any `URLError` is `.serverUnavailable`; anything else is `.other("dc_<code>")`, or `.other("unknown")` outside DeviceCheck's domain.
- **A register attests afresh**, with the stored key when it was never attested, else with a new one. Register, login and vouch each hold the attestor's turn, so the writers of the stored key id never overlap and assertions keep their counter order.
- **A launch with a stored account id for this origin registers nothing**, so a working key is not replaced at every start. If the relay no longer knows the phone (`UNAUTHENTICATED` on the login challenge), the login forgets the stored id and registers (`registerUnknown`). After a register succeeded in this process a refused challenge is final until the next launch, so no loop.
- A failed register leaves no id and the next use registers again. An id that cannot be removed registers nothing. A deletion that blocks registering keeps the refusal.
- **A login asserts** with the stored key, or attests afresh when there is none (the lost-key path). A refused assertion allows one fresh attestation per successful login. A transient failure backs off from 1 s, doubling to 5 min.

Outcomes (`HostedRelayAttestError`), also sent as `.attestation(…)`:

- `.notSupported` (refused before any request) and `.updateRequired` (`ATTESTATION_REQUIRED`, or `ATTESTATION_FAILED` after the one fresh attestation) stop the transport until `start()`: no request at all, queued writes stay queued.
- `.retryLater(after:)` sets `loginNotBefore`. Until that deadline every call answers without the network, even if a concurrent read got through. `start()` clears it.

## Zones and the store

- `HostedRelayTransport` serves the phone role for one tower. `.data` is `data/<mac>`, read only: a write throws `.forbidden` and queues nothing. `.relay` is `relay/<mac>/<phone>`, the phone's mailbox. In pairing mode both are `pair/<slot>` ([relay-client-linking.md](relay-client-linking.md)).
- `relay_binding` binds the `TransportStore` to one relay tower before any request. A store bound to a CloudKit scope or another tower throws `TransportStoreError.boundToAnotherRoute`.
- A pull pages each zone from its stored server cursor (`relay_cursors`, 500 records a page, looping on `more`) into the store's change buffer; `changes(in:since:)` serves the buffer, so the consumers keep their own tokens, compaction and asset stash as on CloudKit. A cursor moves only with the page it covers.
- `relay_records` keeps `(zone, name, record_seq)` of every record the server returned. Conditional writes use the seq. On the relay `origin.serverAt` is the writer's `client_modified_at_ms` and `author` is nil.
- The two zones are read concurrently, data first. One pull runs at a time and later callers join it.

## Writes

- Plain `save` and `delete` queue durably in `pending` and flush in enqueue order, unconditionally: on `sendNow()`, on connect and before each pull. The flush is single-flight. A `.permanent` refusal drops that row and goes on, as `CloudKitTransport` does; any other refusal stops the flush and keeps the rest queued.
- `ConditionalTransport` calls flush the plain queue first and send nothing if that flush stopped. They return one outcome per item, by index.
- After a refusal other than a per-item conflict the transport re-reads the zone before it returns. A failed re-read is only logged.
- After a connect the transport reads `get_account_state` (an account that does not pay is reported) and flushes, so a row saved while the socket was down goes out then.

## Resync

- `TOKEN_EXPIRED` resyncs the zone from 0. Its progress (cursor and names seen) is kept page by page in `relay_resync_seen`, so an interrupted resync resumes after a restart.
- Only after the last page does the transport buffer a deletion for each name in `relay_records` the resync did not return. A record this device never saw from the server is never deleted that way.
- Every page of a pull that started at 0 sets `Changes.resync = true`, so the relay skips its tombstone floor on the middle pages. A pull from a stored cursor never sets it.
- If the relay still refuses a flagged middle page (a zone rebuilt mid-resync), the resync is marked stalled and the zone is held for `resyncStallHold` (1 h). `start()` ends the hold at once.

## Socket events

A `zoneChanged` can carry the changed `records` (capability `records_inline`; an older relay's single `record` counts as one). The transport buffers them without a read when they continue the lane's cursor (`inlineRefusal(zone:seq:records:)`, `HostedRelayTransport+Pull.swift`): contiguous by `record_seq`, starting no later than the cursor's next seq and ending at the event's seq. Those at or below the cursor are skipped, and the cursor moves in the same transaction. An event at the cursor does nothing. Everything else reads the zone, so a relay without inline records loses nothing:

| The event | What happens |
|---|---|
| No records (after a connect, a folded buffer, a deletion, a frame or traffic budget) | Read |
| A gap before the first record, a hole, or the last one not at `seq` | Read |
| `seq` below the cursor | Read; a zone the relay rebuilt answers `TOKEN_EXPIRED` and the lane resyncs |
| A record with an attachment, or a tombstone | Read (the read downloads the file) |
| A pull in flight | Joins it. A lane that already read or failed is read again while the other lane still loads |
| The attach ended | Its pulls are cancelled, its owed reads dropped; the next attach reads both zones |
| A resync owed or stalled, or a lane never read | Read |
| The transport stopped or held | Refused as any call is |
| The buffer write fails | Read |

- A push wake (`fetchForPush`) runs its own pull of both zones. It joins a pull in flight, a one-zone pull included, with both zones owed.
- A session booted in the background (a push launch) does not call `start()` and wants no socket: its fetches go over HTTPS. Its first activation (`HubSession.setActive`) starts the transport.

## Ops over the socket

Every op except `register`, `challenge`, `login` and `vouch_hub` goes through `HostedRelaySession.send` (`HostedRelaySession+Ops.swift`): a `Request` frame while the socket is live, HTTPS otherwise. The first three are HTTPS because the socket's `Hello` needs their session; `vouch_hub` has its own attested flow.

- **Refused before the frame was written, or answered `UNAUTHENTICATED`:** the op did not run, so it goes over HTTPS once, whatever it is.
- **Socket lost after the write, or no answer within 30 s:** the op may have run. Only one that is safe to run twice is resent over HTTPS, once: a read (`changes`, `get_account_state`, `get_download`), or a save or delete whose every item carries `expected_seq` or `must_not_exist`. Any other op returns `.unreachable`; a plain queued write waits for the next flush.
- **A resent save that conflicts with its own first write** is answered as saved: the current record must equal the item byte for byte and, for `expected_seq`, sit past the expected seq. A copy at or before the expected seq stays a conflict.
- **`pull(only:overHTTPS: true)`** (the pulls after a chat request) does not wait out a silent socket: it reads `changes` and `get_download` over HTTPS at once, and asks the read it joined over HTTPS too; the first answer is the page (`pullOverHTTPS`). The pull's remaining pages stay on HTTPS, the next pull rides the socket.
- In such a pull an HTTPS refusal (a relay error, an app too old, a failed attestation) fails the pull for every caller that shares it, except a code the pull handles anyway (`TOKEN_EXPIRED`). Any other HTTPS failure leaves the read to the socket.
- Such a read has one HTTPS request at a time: when its socket drops meanwhile, the socket request's fallback waits for the same request. The overtaken socket request keeps its deadline, so a silent socket is still retired; its late answer is dropped.

## Attachments

- A save uploads first (`create_upload`, then a PUT) and then names the `attachment_id`. A pulled attachment is fetched with `get_download` and a GET into the stash before its page is buffered, up to `maxAttachmentBytes` (100 MiB).
- A blob URL must be HTTPS. Plain HTTP is allowed only to loopback, or to the origin's own host when the origin itself is plain HTTP. This is checked before any request.
- `URLSessionRelayHTTP`: `POST /v1/op` follows no redirect. A blob GET or PUT follows one only under the Go `checkRedirect` rule: at most three requests in all, each hop HTTPS or HTTP to loopback. Any non-2xx answer fails, a 3xx not followed included.
- **A gone attachment is skipped:** `NOT_FOUND` from `get_download`, or a blob 404 that a second `get_download` confirms. The record is buffered without a file, and the next page read brings it as it is then. Any other error (another non-2xx, an unsafe URL, a body over the limit, a 404 on an attachment the relay still serves) fails the page and the cursor stays.
- The phone never downloads its own uploads back: `relay_own_attachments` in `TransportStore` records each one, the pull skips them, and `finishRelayResync` deletes orphan rows.

## Error mapping

`HostedRelayTransport+Errors.swift` holds the table; `testErrorMapping` pins it.

| Relay answer | Outcome |
|---|---|
| `SaveConflict` with `current` | `.conflict(current:)` |
| `SaveConflict` without `current` | `.refused(.permanent("gone"))` |
| `DeleteConflict` without `current` | `.deleted` |
| A delete with `.absent` | `.refused(.permanent("unsupported_precondition"))`, before any request |
| `MAILBOX_QUOTA_EXCEEDED` | `.quotaExceeded` |
| `RATE_LIMITED`, `TRAFFIC_LIMIT_EXCEEDED` | `.rateLimited(retryAfter:)` |
| `ENTITLEMENT_INACTIVE` | `.entitlementInactive` |
| No network, a dial failure, `UNAVAILABLE` past 30 s, HTTP 5xx | `.unreachable` |
| App Attest stopped, `UNSUPPORTED_VERSION` | `.unreachable` |
| A response lost after the request was sent | `.unreachable`: the client cannot tell it from no network |
| A cancelled request | `.transient("cancelled")` |
| A malformed answer | `.transient("malformed_answer")` |
| App Attest `.retryLater` | `.transient("attestation_backoff")` |
| `UNAUTHENTICATED` after the one relogin | `.transient("unauthenticated")` |
| An unnamed or future code | `.transient("relay_<n>")` |
| `RECORD_TOO_LARGE`, `ATTACHMENT_TOO_LARGE` | `.permanent("record_too_large")` |
| `FORBIDDEN` | `.permanent("forbidden")` |
| `NOT_FOUND` | `.permanent("not_found")` |
| `HUB_NOT_VOUCHED` | `.permanent("hub_not_vouched")`; the pairing flow handles it before this table |
| `ERROR_CODE_UNSPECIFIED` | `.permanent("unspecified")` |

## Events for the app

`TransportEvent` has no relay cases. Relay-only signals are `HostedRelayEvent` (newest 256 kept): `.control(kind:detail:)`, `.entitlementInactive`, `.forbidden(zone:)`, `.unsupportedVersion`, `.attestation(…)`, `.accountDeleted` and `.reachable(Bool)`. No case carries a token, a key or an envelope. The phone ignores the hub-only controls `SLOT_ADDED` and `PUSH_HEALTH_CHANGED`.

## Limits

- The event buffer is capped by count, not bytes: 256 events of up to 256 KiB each. The session reads it without waiting on its owners, so only a stalled session actor could fill it.
- A stalled resync is silent: one `relay resync stalled partway, held` log line (category `HostedRelay`), no event and no screen.
- Close codes are read from `URLSessionWebSocketTask`'s `closeCode.rawValue`. If an OS release breaks that, only `URLSessionRelaySocketDialer` changes, behind the `RelaySocketDialer` seam.
- A pull after a terminal stop redials the socket each time.

## Tests

`HostedRelayClientTests`, `HostedRelayConnectionTests`, `HostedRelaySessionTests`, `HostedRelayTransportTests` (and its `+` files), `RelayAttestorTests`, `HostedRelayAttestationTests` and `URLSessionRelayHTTPTests` in `WatchtowerKit/Tests/WatchtowerHostedRelayTests`. `RelayAuthVectorTests` checks the signed messages against vectors made by the Go client with fixed seeds. The fake relay and the stand: [relay-client-testing.md](relay-client-testing.md).
