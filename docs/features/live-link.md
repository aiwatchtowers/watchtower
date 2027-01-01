# Live link

How one tap on the phone (a status, a comment, an answer) reaches the tower and comes back confirmed in one hop over the relay. The phone and the hub each keep one open socket; requests, events and the changed records travel over it. The phone shows the change at tap time and drops its own copy when the real record arrives.

Spec: [2026-11-18-live-link-design.md](../superpowers/specs/2026-11-18-live-link-design.md). Code comments cite the parts by number, "live link R1" to "R7", so the headings keep the numbers. The layers around it: [go-hub.md](go-hub.md) (the hub), [relay-client.md](relay-client.md) (the phone's relay code), [mobile-companion.md](mobile-companion.md) (the phone app).

Each tower has its own set of zones over the phone's one socket. A CloudKit tower has no socket: R1–R4 and R6 do nothing there. R5 works with every transport.

## Records inside the event (R1)

- After a save is durable, the relay sends `ZoneChanged` with the saved records in `records`. A delivered record is always a stored one: the zone is the one copy of the truth and its `seq` is the one order.
- An event holds at most 256 KiB (framed). A bigger save is split by record into several events. One record over the limit goes without its body, and the receiver reads it with `changes`.
- `HelloOk.capabilities` lists `records_inline`. A relay without it sends one record in the old `record` field; everything still works, only slower.
- Both sides build from the same protocol version: `internal/hub/transport/relay/VERSION` and `WatchtowerKit/Sources/WatchtowerRelayProto/VERSION` must name the same relay commit.

## Requests over the socket (R2)

- **Hub** (`relay.Transport.send`): every request goes over the socket once `Connect` opened it. HTTPS is used before that, after `Close`, when the socket refused the request before writing it (`client.ErrNotSent`) and after `UNAUTHENTICATED`.
- **Phone** (`HostedRelaySession.send`): `changes`, `save`, `delete`, `create_upload`, `get_download` and `get_account_state` go over the socket. `register`, `challenge`, `login` and `vouch_hub` always use HTTPS.
- **Lost answer.** When the socket dies after the request was written, the result is unknown. Reads and saves or deletes where every item has a condition are sent again over HTTPS; an item that had landed comes back as a conflict with the sender's own record, which counts as success. Any other request returns unavailable and the caller reads again.
- On the hub a request with no answer for 30 s (`socketOpTimeout`) counts as unknown too.

## Applying the records (R3)

- **Hub:** the event's records are applied as one page when they cover every `seq` after the cursor up to the event's `seq`. The hub's own records count as covered. Anything else is a read: a gap, no records, a resync mark, a zone never read.
- **Phone** (`HostedRelayTransport+Pull.swift`): the same rule, and no pull is running, no resync is owed, and no record is a deletion or has an attachment. An event at the cursor does nothing; one below it is a read.
- A phone session keeps at most 1 MiB of unread records (`inboxRecordBytes`). Above it, events arrive without records and the phone reads. The connection's event buffer is limited by count (256), not by bytes.

## The hub's event lane (R4)

- Mailbox events run on their own goroutine (`eventLane` in `internal/hub/runtime.go`), not behind the backstop pass, link upkeep and housekeeping. It also updates the relay's reachability from each event, in arrival order.
- Locks are per mailbox (`boxLock`) and per control queue (`flushLock`). `Processor.mu` is held only while a page's records are applied.
- A pass publishes the slices it changed (`PublishNow`) before it writes the echoes, and a running publish cycle takes a `PublishNow` between two kinds. Echoes go to the mailbox zone and slices to the data zone, so they are always separate saves.
- The lock order and limits are in [go-hub.md](go-hub.md), "Mailbox events on their own lane".

## The pending overlay on the phone (R5)

`OverlayBook` (`PendingOverlay.swift`, one per `HubSession`, in memory) holds one `PendingOverlay` per tap, keyed by the action id. `BoardWriter` and `AskAnswerer` add overlays, the outbox's echoes update them, and every replica snapshot passes through `reconcile`.

Kinds: creating a target (a top-level one is a card in its lane; a sub-target stays a pending row), status, priority, comment and reply, ask answer, automation run. Other actions show only their chip.

**Who wins.** Two writers decide what the screen shows: the overlay and the replica. The replica wins as soon as it shows the expected result, whichever of the echo and the slice record came first. An echo alone never removes an overlay.

| Case | The overlay goes when |
|---|---|
| Change of an existing thing | The replica has the requested value |
| Applied, but somebody changed it again | After the echo, the written field has another value than at the first check. Only that field counts, and status also compares `last_status_at`. Otherwise 10 min after the echo (`appliedWait`) |
| Create or comment, slice first | A record with the same title and parent (or text and target), newer than the tap, hides it. The echo's id then confirms the match |
| Create or comment, echo first | The replica has the record with the echo's id |
| Refused, or the save failed | At once. The refusal line with Dismiss shows |
| No echo, row still queued | Never by a timer. The row's echo, refusal or 24 h sweep settles it. The caption is "Waiting for your tower" while the heartbeat is stale |
| No echo, no queued row | 10 min after the tap (`expiry`), and at least 30 s (`echoGrace`) after the queued row was first seen gone |

- `echoGrace` exists because the outbox drops an applied row before its echo reaches the book.
- Writes to one field stay in tap order. The newest is shown and only the oldest is judged against the replica, so a tap back and forth does not flicker. An applied echo of a newer write also settles the older ones of the same field.
- Priority has no time stamp. A priority changed away and back on the tower (A→B→A) is not noticed, and the card keeps the phone's value until `appliedWait`.
- After a relaunch the book is empty. A queued status or priority row still marks its card: "Waiting for your tower · Status → Done". The card itself shows the replica's value.
- `AOHOverlayMatcher` (`WatchtowerKit/Sources/WatchtowerKit/Workspace/OverlayMatcher.swift`) owns the two 10-minute limits. For Inbox acts it uses only those: no exception for a queued row and no `echoGrace` ([always-on-hub-phone.md](always-on-hub-phone.md)).

## Wake (R6)

On return to the foreground the screens draw from the replica at once, then the fetch calls `LiveTransport.wake()`.

- The socket is pinged with a 300 ms limit (`wakePingDeadline`). A pong keeps it.
- Without a pong the socket is retired at once. Its waiting requests fail as lost, the zone reads go over HTTPS, and a new socket is dialled in the background. The new dial is registered before the old socket ends, so the relay's close of the old one (1001) is a handover: no `disconnected` state, no backoff.
- A wake during a reconnect backoff dials at once.
- The data zone's read starts first, the others follow without waiting for it.

## The chat answer chase

A chat's answer normally arrives by a socket event, a reconnect or the safety poll. After a chat request is sent the iPhone also pulls the data zone over HTTPS, up to eight times in 3.8 s (`ChatAnswerChase`), once per opening of a chat screen. While the socket is live it skips the attempts before 1.8 s. It is a plain pull, not a fetch, so the pages apply at once. Schedule and stop rules: [session-chat-feed.md](session-chat-feed.md).

## Measurements (R7)

`watchtower hub diagnostics` prints the hub's `latency_samples`: all kinds first, then one row per action kind. Code: `internal/hub/measure`.

| Step | From → to |
|---|---|
| `event_read` | An event arrives → the read it causes starts. The hub's own echoes are not timed |
| `read_applied` | The action is read → applied |
| `nudge_saved` | Applied → the end of the first publish that handled its result, written or not |
| `applied_saved`, `read_saved` | Applied, or read → the same end. Only when that publish wrote something |

- **Which publish closes the wait** (`Recorder.Handled`): same transport, and a kind read after the apply committed. An action that names one record, or that needs a write, waits for that record. After 60 s (`SaveWait`) the wait is dropped with no sample.
- `internal/hub/actions/handlers/measure_rules.go` names the exceptions: `session_input` needs a written save of its session's chat record; `session_chat_request` takes any handling of its record, an unchanged re-read included (`Publisher.NoteRead`).
- **Phone:** `latency_wake` (`wake_ms`, app active → every zone read) and `latency_confirm` (`confirm_ms`, tap → shown, per kind). They stay on the phone; Settings → Diagnostics shows them. For board changes, answers and automation runs `confirm_ms` ends at the applied echo, not at the drawing. With two hubs one return writes two wake rows.

Read the numbers with these limits in mind:

- `session_report_request` can close on the old report.
- A chat write caused by other agent output, or by the clean-up after a failed read, can close a `session_input`. When no phone watches that session, only `read_applied` is measured.
- A second `session_chat_request` for a finished session whose feed is stored expires without a sample.
- A kind with a skipped record gets no stamp for the whole kind in that cycle; a failed delete also removes the stamps of the records saved with it.
- A feed read and save that end before the apply registers its wait are missed.
- The "feed changed" counter is per kind, so another session's change can delay a close.

`make relay-interop RELAY=<relay checkout> RELAY_INTEROP_RUN='^TestMeasure_'` runs the same measurement against a local relay. It shows the hub's own share, without the network.

## Failures

| Case | What happens |
|---|---|
| The socket drops before a save's answer | R2, lost answer |
| An event is lost | The next event or the wake read finds the gap and reads `changes` |
| The event arrives before the save's answer | The records are applied by `seq`; the answer only confirms |
| The hub dies between reading and applying an action | It applies it from the mailbox after the restart, exactly once (the ledger). The overlay waits |
| The app goes to the background during a wake | The fetch stops. The next wake reads from the stored cursor |
| The tower is offline | The overlay waits while its row is queued |

## Limits

- The daily `Hygiene` holds every hub pass while it runs, the event lane too.
- A definite error that arrives together with the 30 s limit is reported as unknown.
- A mailbox's queue lock can wait longer than 30 s, as long as the pass that holds it.
- A socket close that stalls keeps the old socket's waiting requests until it ends. A writer queued after `close()` may still send although its caller got `.lost`.
- **The hub's vendored relay client has three local changes, and `make relay-go` overwrites them.** Put them back after a new pin: `Conn.Connected` (`ws.go`), the refusal of a non-200 answer without a protocol error, and `Error.RelayNowMs` (both `client.go`).
- No direct connection in the local network, no ephemeral frames and no live terminal stream.
