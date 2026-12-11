# Mobile workchat opens fast — design (2026-12-08, board #2713)

**Problem.** Opening a workbench session on the iPhone shows "Asking your Mac…" for a long time before the chat
appears, every time. The owner finds it uncomfortable to work with.

## Decisions

| # | Decision | Source |
|---|---|---|
| D1 | Measure first: per-hop timings of a chat open, on the hub and on the phone | conversation (2026-12-08, answer "1. Потом 2") |
| D2 | Then the fast tail: the Mac sends a short tail first, the full slice right after | conversation (same answer, "2. Да") |
| D3 | The phone keeps the last chat it received and shows it at once on the next open; FEED-05 is amended for it | conversation (same answer, "3. Да") |
| D4 | The kept copy stays on the phone only (ciphertext at rest, like the replica), never on the relay or iCloud past the 5-minute watch | default of this spec, follows FEED-05's "why locked" |
| D5 | Kept copies: newest 20 chats, each at most 7 days old | default of this spec |
| D6 | Tail size 40 entries | default of this spec (the Desktop's first read is `--tail 60`; 40 fits one phone screen with margin) |

## Today's path (as read from the code, 2026-12-08)

1. Phone: opening the session screen enqueues the relay action `session_chat_request`; the screen shows "Asking your
   Mac…" (`SessionChatRequester`, repeat every 60 s).
2. Hub: the event lane applies it, `SessionChatSource.RequestWatches` opens a 5-minute watch and wakes the chat loop.
3. Hub: `ReadSession` → `sessionfeed.Build` over every conversation of the session (full parse, no cursor).
4. Hub: clip to 300 entries / 600 000 bytes, encode, store in memory, `OnChange` nudges the publisher's fast lane
   (1 s coalescing, 2 s spacing); the sealed record goes to the relay data zone.
5. Phone: the relay notice, the record fetch, `ReplicaStore.apply`, decode (`SessionChat.decode`), `WorkchatView`
   draws up to 300 bubbles.
6. 5 minutes after the last request the hub deletes the record; the replica deletes its row, so the next open starts
   again at step 1.

**What a local bench says (2026-12-08, this Mac).** Step 3 is not the main cost: a full read of the largest
transcripts on disk (36–65 MB, 535–1504 entries) took 0.3–0.9 s; the sessions of the owner's main workbench read in
0.08–0.3 s (≤ 287 entries, ≤ 350 KB of CLI JSON). `BuildTail` costs the same as `Build` (it parses everything, then
cuts). So the wait is in steps 1–2 and 4–5 (relay hops, publisher spacing, a payload of hundreds of KB, decode and
first layout), which nobody measures today — no log line carries a chat open's timings.

## Part 1 — measure (D1)

**Hub.** One `session chat open` log line per watch the request opened (not per run), through the hub's existing
logger, numbers only, no text: `request_age_ms` (hub receipt − the phone's `created_at`), `read_ms`, `entries`,
`payload_bytes`, `stored_to_saved_ms` (payload stored → the publisher's save of that record acknowledged by the
transport). A failed read logs `read_failed` with the error class only.

**Phone.** Per screen open the phone measures `tap_to_record_ms` (first non-nil `chat`), `decode_ms`,
`tap_to_first_frame_ms` (the first `onAppear` of the newest bubble after the record arrived) and `source` (`replica` |
`kept` from Part 3), or `abandoned_ms` when the screen closed first. It logs them with `os.Logger` (category
`SessionChatTiming`, numbers only, `.public`) and keeps the last open's numbers in memory; the next
`session_chat_request` carries them as the additive optional param `last_open` `{tap_to_record_ms, decode_ms,
first_frame_ms, abandoned_ms, source}` (integers and one enum, no text). The hub logs `last_open` in its timing line,
so every number lands in the workspace's `watchtower.log` on the Mac and the owner sends nothing (the phone has no
Report a Problem). An older hub ignores the key (params are a map; the handler reads named keys only); a malformed
`last_open` is dropped, never refused (the request still opens its watch).

**Failure modes.** Hub closed or asleep mid-open: no hub line; the phone logs `tap_to_record_ms` = none after the
existing 60 s `waitingTooLong`. Screen closed before a record: the phone logs `abandoned` with the elapsed time. App
killed mid-open: nothing logged (accepted, no persistence for a timing line). Clock skew between Mac and phone makes
`request_age_ms` approximate; it is clamped at 0 and labelled approximate in the doc.

**Writers.** Log lines only; no shared data.

**Tests.** Go: `TestSessionChatOpenLogsOneLinePerWatch` (two requests in one watch → one line; a new watch after expiry
→ a second line; the line holds no entry text), `TestChatRequestLastOpenLoggedAndMalformedDropped`. Kit:
`SessionChatRequestParams` round-trip with and without `last_open` (golden fixture). Phone: `SessionChatTimingTests` —
fake clock, record arrives, each field set; screen closed first → `abandoned_ms`; the next request carries the numbers
once.

## Part 2 — tail first (D2)

The first run of a **new** watch (no payload stored for that key) stores a payload cut to the newest 40 entries,
nudges, and marks the run due again at once; the next loop pass (the 2 s wake, or the publisher's ack nudge) stores
the full 300-entry payload from the same parsed entries (kept in memory with the run, dropped with it). One parse,
two publishes, only on a cold open. The tail payload is a normal `SessionChat` (same keys; `entries_more` counts what
the tail cut), so the phone needs no change to draw it.

**Failure modes.** The hub stops between the two publishes: the record holds the tail; the next request (≤ 60 s)
opens a new watch → tail then full again. The full payload fails to encode or exceeds the cap: the existing cut
applies; the tail stays until the next run. The watch expires between the two: the record is deleted as today (FEED-05
unchanged). The phone unlinks between them: everything dropped as today.

**Writers and races.** One writer of the record: the `SessionChatSource` run for that key, under `s.mu`; the tail and
the full payload are two stores of the same key, in order. A live session's 3 s run can start before the full store:
it stores a full payload from a newer parse — the newest store wins, which is the full one either way. The publisher
sends what is stored when it runs; if it runs after both stores it sends only the full payload (fine).

**Tests.** `TestSessionChatColdOpenPublishesTailThenFull`, `TestSessionChatWarmWatchSkipsTheTail` (a repeat request
inside a watch → no tail), `TestSessionChatTailThenFullParsesOnce`, `TestSessionChatStopBetweenTailAndFullDropsBoth`.

## Part 3 — the phone keeps the last chat (D3–D5)

**Storage.** A new table `kept_chats` in the replica database of each hub: `record_name` (plain), `envelope` (the
hub's sealed envelope exactly as `slice_records.payload` holds it — ciphertext), `epoch`, `seq`, `kept_at`.
`ReplicaStore.apply` is its only writer: applying a `session_chat` record upserts its envelope into `kept_chats` in the
same transaction; a deletion of that record leaves the kept row alone. The same transaction prunes rows over 20 or
older than 7 days. The hub directory's removal (unlink, hub removed, sign-out) deletes the database file and the kept
rows with it.

**Read.** `SessionChatViewModel.read` takes the replica row; with none, it opens the kept envelope (same opener, same
decode cache keyed by `(record, seq)`). The screen shows a kept chat at once with the existing "as of" caption set to
`kept_at`, sends the request as today, and replaces it when the replica row arrives. The phone's own pending lines and
asks draw on top exactly as today. A kept envelope that no longer opens (keys rotated) is deleted and treated as none.

**FEED-05 amendment** (owner approved in conversation, 2026-12-08): the record on the relay/iCloud is unchanged (5
minutes, on request, linked phone only). Added: the phone keeps the last record it received for each session or
subagent chat, as ciphertext in its replica database, newest 20, at most 7 days, deleted with the hub's data. New
guard `FEED-06 — kept chats stay on the phone`.

**Failure modes.** App killed mid-apply: the transaction rolls back both rows together. Disk full on apply: the apply
fails as today; the kept row is not written (no partial). Hub re-linked with new keys: old kept rows fail to open →
deleted on read, the screen falls back to "Asking your Mac…". The record arrives while the screen shows a kept copy:
the replica row wins, the screen swaps in place (keep the scroll position at the bottom).

**Writers and races.** `kept_chats`: one writer (`ReplicaStore.apply`, serialized by the GRDB writer) and one pruner
(the same transaction). Reader: the view model's `ValueObservation`, which tracks `kept_chats` too, so a swap is
observed. Replica row vs kept row: the replica row always wins on read.

**Tests (Kit).** `KeptChatsTests`: apply keeps the envelope; delete keeps the kept row; prune by count and by age (test
clock); a kept row that fails to open is deleted on read; an unlinked hub's database removal leaves no row. Phone:
`SessionChatWiringTests` gains "kept copy shows at once, the replica row replaces it".

## Guard tests touched

| Guard | Fate |
|---|---|
| `TestFeed05_NoWatchPublishesNothing`, `TestFeed05_ExpiredWatchLeavesWindow`, `TestFeed05_UnlinkedPhoneDropsPayloadsForGood` | stay green unchanged (Part 2 adds a store inside a watch only) |
| `TestFeed05_MatchesKitFixtureKeys`, `TestFeed05_OnlyFeedKindsPublished` | unchanged (tail payload has the same keys and kinds) |
| `TestSessionChatCaps` | unchanged (full payload still the 300 cut) |
| `TestSessionChatCadence`, `TestSessionChatAChangedFeedNudges` | may see one extra store/nudge on a cold open; fixed by asserting tail-then-full explicitly, no relaxation of the read cadence |
| `TestSessionChatNeverWritesTheSidecarOrDB` | unchanged; the tail entries live in memory |
| Kit `WorkbenchMirrorFixtureTests`, phone `SessionChatWiringTests`, `WorkchatWiringTests` | stay; wiring tests extended for the kept copy |

## Promise → task → test

| Promise | Task | Test |
|---|---|---|
| Hub logs one timing line per opened watch, numbers only | T1 | `TestSessionChatOpenLogsOneLinePerWatch` |
| Phone logs tap → record → first frame, and abandoned opens | T2 | `SessionChatTimingTests` |
| Cold open sends 40 first, then the full 300, one parse | T3 | `TestSessionChatColdOpenPublishesTailThenFull`, `TestSessionChatTailThenFullParsesOnce` |
| Warm watch sends no tail | T3 | `TestSessionChatWarmWatchSkipsTheTail` |
| Phone keeps the last chat, 20 / 7 days, ciphertext, gone with the hub | T4 | `KeptChatsTests` |
| Kept chat shows at once and is replaced by the fresh one | T5 | `SessionChatWiringTests` (kept copy case) |
| FEED-05 amended, FEED-06 added, docs and guide updated | T6 | `go test ./docs/guide` |

## Out of scope

Paging older entries on the phone; changing the 5-minute watch or the 300 cap; incremental (`--after`) reads on the
hub; anything on the Desktop.
