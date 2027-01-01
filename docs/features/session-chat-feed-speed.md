# How fast a session chat opens on the iPhone

The hub keeps parsed feeds in memory, sends a short tail before the full chat, and logs where the time of each open went. The phone joins the tail to what it kept and pulls the answer if the socket lost it. The chat itself: [session-chat-feed-phone.md](session-chat-feed-phone.md).

Specs: [session open speed](../superpowers/specs/2026-12-31-session-open-speed-design.md), [fast open](../superpowers/specs/2026-12-08-mobile-workchat-fast-open-design.md). Contracts: FEED-01, FEED-05, FEED-06.

## Feed cache (hub)

`sessionagent.FeedCache` (`internal/sessionagent/feedcache.go`) keeps the parsed entries of a session's main feed, and for each transcript its identity and the offset after its last complete line. It is memory only. What it returns is always what a full read returns.

- A read parses only the new bytes, and the earlier calls those bytes name. Late data (ask answers, task results, subagent markers; `sessionfeed.LateFiller`) is applied to a **copy** on each read.
- It does not use `sessionfeed.Cursor`: a parser started at a cursor does not know the calls before it, so their later results would be lost.
- **Read whole** when nothing is held, a conversation was removed or reordered, an earlier file changed, or the last file was replaced, is shorter, or changed without growing. A file rewritten in place to a greater size is taken for one that grew; no agent writes so.
- **Never held:** a feed with no conversation, a `PulledFeed` (it keeps its own), a compressed rollout, a harness with no parser, a transcript that is missing or not a regular file. A subagent's feed does not go through the cache.
- **Bound:** 8 sessions and 64 MiB, the least recently opened first. The bytes counted are the texts, not the structures around them nor the handback texts the filler keeps.
- It goes with a deleted session, with `DropAll` (no linked phone, or the hub stops) and with a restart. `DropAll` wins over every read that began before it. The end of a watch drops nothing: that makes the next open fast.

**Keep-warm.** A minute after the last round ended (`ChatTiming.Warm`), a goroutine beside the chat loop reads on each held feed. It only moves the cache: no watch, no payload, no hook. It never reads a feed whole; one that needs that is dropped. It skips a feed being read and stops for a request or a due run. A failed read keeps the feed. A request for the very session it reads waits for that one read. A round that does not return is logged, and no new one starts until it does.

## Read order (hub)

Reads are serial, so a new request waits for the one in flight. A pass takes four groups: a held full payload (no read needed), a feed no pass took yet, a feed whose first read failed, the rest. After each turn, new full payloads and new requests go ahead of what is left. There is one read per feed per pass.

## Tail first (hub)

A cold open (a new watch, no stored payload) parses once. If the chat has more than 40 phone entries, the hub stores a 40-entry tail first, marked `partial: true`; the full chat follows from the same read.

- The full one waits until the publisher saved the tail, or until one `Wake` (2 s) passed without that. So the publisher takes the tail first.
- The run keeps the encoded full payload, not the entries. If it does not encode, the tail stays until the next good read.
- A chat of 40 entries or fewer, and a repeat inside a live watch, send no tail.
- A watch that ends, a hub that stops or an unlink in between drops both.

**Hooks.** `SessionChatOptions.OnRead(id, readAt, changed)` runs once per stored full payload. `Item.ReadAt` says when the read behind a payload began; it is in neither the payload nor its hash. Only an unchanged read calls `Publisher.NoteRead`, so a request on a fresh feed ends without a write. Measures: [live-link.md](live-link.md), R7.

## Joining the tail (phone)

`SessionChatViewModel.joined(kept:tail:)` puts the kept entries older than the tail above it. The join holds only when every kept entry from the tail's first one to the end equals the tail's entry at that place in id, kind and time, at least one older entry stands above, and no id comes out twice. Otherwise the tail shows alone. A kept end that the chat repeats exactly further on is taken for the join.

- A joined view has no "as of" line, but still says **Loading earlier messages…**.
- The borrowed entries count as kept: they leave when the kept copy passes 7 days or is dropped, and the full chat replaces them.

## Answer chase (phone, relay only)

`ChatAnswerChase` (`WatchtowerMobile/Sources/App/Hubs/`) pulls the data zone over HTTPS 0.3, 0.8, 1.3, 1.8, 2.3, 2.8, 3.3 and 3.8 s after a chat request left the outbox. A record whose socket event is lost would otherwise wait for the next safety poll. Attempts before 1.8 s are skipped while a live socket carries the zone. Pulls never overlap; an attempt inside one adds one more after it.

- **One series per open** of a screen with no record. The 60 s repeats start none, and a newer chat's request replaces the running one. Only a row of the ordered outbox starts it. The request counts as sent once its row is `sent`, `settled` or gone, so an expired request can use up the series.
- **It stops** on a full record that differs from what the screen read before (`noteArrival`), a closed screen, the app leaving the foreground, a stopped session, a rate or traffic limit, an attestation refusal, or the last attempt. A partial tail does not stop it. Neither does an answer equal to what the phone holds: that runs the whole series.
- **Limits:** a screen that shows only a tail counts as having a record, so a return to it starts no series. A request sent on a dead socket waits the 30 s socket timeout before the HTTPS resend, and the series starts only then.

## Timing lines

All of them carry numbers and enums only, never text.

**Hub.** One `hub slices: session chat open:` line per watch, in `watchtower.log`.

| Field | Meaning |
|---|---|
| `request_age_ms` | Receipt minus the phone's `created_at`, at least 0. Approximate when clocks differ |
| `read_ms`, `entries`, `payload_bytes` | The read and the payload the publisher took |
| `saved` | `ok`, `unchanged`, `none` |
| `stored_to_saved_ms` | From stored to the publisher's confirmed save |
| `first` | `tail` or `full`: the last payload offered before the save |
| `full_bytes` | Only when a tail was cut; 0 = the full one did not encode, or its size was not known when the watch ended |

`read=none` marks a watch that was never read. A failed read logs `read_failed` with the error class.

**Phone.** Each open is measured once (log category `SessionChatTiming`) and rides the next `session_chat_request` as `last_open` (`SessionChatOpenTiming`). The hub logs its fields as `last_open_*` on the same line, or on a `session chat last open:` line when the request opened no new watch.

| Field | Meaning |
|---|---|
| `tap_to_record_ms`, `decode_ms`, `first_frame_ms` | Until the record arrived, its decode, the newest bubble's first appearance (a kept copy's too). A chat opening at a reading place counts when it is there, or when it gives up after 3 s |
| `abandoned_ms` | The screen closed before the measure ended; it can come with a `first_frame_ms` |
| `source` | What the measured frame drew: `replica` or `kept` |
| `process_age_ms`, `launch_age_ms` | Age of the process, and time since its first activation. iOS can start a process long before the owner opens the app |
| `carried_over` | An earlier process measured this and died before it could send it |
| `requests_skipped` | Repeats not queued during this open |
| `since_active_ms` | From the return to the foreground to the tap, when at most 60 s |
| `wake_read`, `wake_ms` | The sync on that return: `done` (with `wake_ms`), `running`, `failed`, `skipped_recent`, `left`, `held` |
| `wake_socket` | `pong`, `retired`, `no_socket`, `replaced` |

- A bad field is dropped alone and logged once per class (`bad_number`, `bad_source`, `bad_flag`, `bad_wake_read`, `bad_wake_socket`). A `last_open` that is no object (`not_object`), or has no field left, is dropped whole. The request is never refused for it.
- **`held` is never reported as done.** A pull that could not read every zone (throttle, expired token, resync on hold, transport stopped) is `held`. On the relay, a pull is read only when every zone's latest run begun for it read that zone. Joined pulls share the verdict.
- An open belongs to the return in effect at its tap (`SessionChatOpenTimings.tapped`). A late verdict lands on its own return only.
- A return before the boot ended takes the launch read's verdict. A return after the launch read, but before the boot ended, gets its own fetch.
- `wake_ms` runs on the monotonic clock and the R7 sample on the wall clock, so they can differ. A span measured backwards is not recorded.

**Numbers that are not sent yet** are kept in `replica_meta` (`last_chat_open`), written in one serial queue. The outbox's insert transaction deletes them only if they are still the ones it sent, so a newer open stays. If the enqueue fails, nothing commits and they stay. On the legacy unordered outbox the send is before the insert, so a failed insert can send the numbers twice.

**Socket lines** on the phone (subsystem `WatchtowerKit`, category `HostedRelay`): the wake's result, each request's op, time and verdict, and one line per event that cost a read, with its reason.

## Tests

- Hub: `internal/sessionagent/feedcache_test.go`, `session_chat_cache_test.go`, `session_chat_order_test.go`, `TestSessionChatColdOpenPublishesTailThenFull`, `TestSessionChatFullWaitsForTheTailsSave`, `TestChatRequestLastOpenHeldWakeRead`.
- Phone: `ChatAnswerChaseTests`, `ChatAnswerChaseWiringTests`, `SessionChatTimingTests`, `SessionChatWiringTests`, `testAHeldReadIsNeverReportedAsDone`, `testAnOpenRecordedDuringTheSendStaysKept`, `testUnsentNumbersSurviveTheProcessMarkedCarriedOver`, `testKeptNumbersGoOnceQueuedAndStayWhenTheEnqueueFails`.
- Kit: `testAPullReportsAThrottleAsHeld`, `testAResyncThatExpiresPartwayIsHeld`, `testAWakeAfterACloseAndANewAttachProbesTheNewSocket`.
