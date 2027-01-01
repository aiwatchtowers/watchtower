# Opening a session on the phone: fast after long agent work

Board: target #4098 (package B of umbrella #4084). Branch `feature/session-speed-open`, merged into `feature/session-speed`.

## Intent

The owner taps a session on the iPhone after the agent worked for a long time. Today the fresh end of the chat often comes after more than a second, and sometimes after many seconds; some opens are abandoned.

**Done:** by the hub's `session chat open` lines on the live install, the time from the tap to the first fresh feed entry is under 0.7 s at the median and under 3 s at p90. The parent session measures it; package D (#4099) owns the measurement.

## Where the time goes (read from the code)

1. **The hub parses the whole feed on every read.** `sessionagent.ReadSession` calls `sessionfeed.BuildContext(ctx, convs, nil, lookup)`: no cursor, every transcript from byte 0, every 3 s per watched feed, and on every open. The 40-entry tail is cut after that full parse (`SessionChatSource.run`).
2. **Feeds are read one after the other** (`RunDue`). A request that arrives while a pass reads other feeds waits for the whole pass to end.
3. **The phone covers the fresh tail with the kept copy.** `SessionChatViewModel.show` keeps the kept copy on screen when a partial record has fewer dialog entries (`holdsKept`). The fresh end then shows only with the full chat, or after the hold ages out.
4. **Nothing reads the answer when the relay socket is down.** The request leaves over HTTPS at once (no socket needed). The record the hub saves then reaches the phone only by: a live socket event; a data-zone pull that happens to start after the hub's save; the catch-up after a reconnect (dial, hello, one subscribe per zone, then a pull); or the 60 s safety poll. No code starts a pull because a chat request was sent. `changes` has no long poll (`relay.proto`).

Not a cause: the publisher's debounce (150 ms trailing, `internal/hub/slices/publisher.go`) and the 5-minute watch. They stay.

## Goals

- G1. The phone shows a fresh tail the moment its record arrives.
- G2. The earlier history of the kept copy and the reader's place survive until the full chat arrives, when the tail overlaps the kept copy. When it does not (the agent wrote more than a tail since the copy was kept), the fresh end wins: the history comes back with the full chat (owner decision 5).
- G3. A hub read of a feed opened before in this hub run costs the appended bytes, not the file, however long ago it was opened (H1 with H4).
- G4. A newly requested feed is read next: it waits for the one read in flight, not for the pass. This is "next", not "at once": the brief's "out of the queue" is narrowed to it (owner decision 6).
- G5. On the relay route the phone reads the answer itself, without waiting for the socket.

## Non-goals

- **No preload of feeds nobody opened.** A hub that parses feeds on a guess loads the Mac, and publishing them would break mobile-companion I-4 ("only while the phone has that Chat open"). What is kept warm is only what the owner opened (H4), and nothing of it is published.
- **No tail parse on a cold cache.** The first read of a feed in a hub run (after a hub start, or after the feed fell out of the cache's bound) still parses the whole feed and cuts the tail from it, as today. So the first open of each session after a hub restart is as slow on the hub as it is now; every later one is warm, after any pause (H4). A tail parsed from the end of the file would not know the exact `entries_more`, would need a second parser entry with its own state rules, and is paid once per feed per hub run. This is my call (owner decision 4).
- No change to the wire payload, the caps (300 entries, 4000 chars, 600 000 bytes), the 5-minute watch, the debounce, or the feed's look. No mockup: the screen uses the rows it has today.
- No change to the `applyBuffered` gate (`fetchesAwaitingRemote`), the outbox, the wake, or CloudKit.
- No measurement work and no new timing field: package D.

## Anti-goals

- A cache that can serve entries of a file that was replaced or cut.
- A second writer of the slice payload, or parallel passes.
- A pull series without a hard bound, or one per tap.

## Approaches

**Hub read.**
- A. *Cache below `ChatFetch`* (chosen): `sessionagent` keeps, per session, the parsed entries and a read offset per transcript file, and parses only what was appended. The runner, its `Fetch` seam and its read counts stay.
- B. Cache inside `SessionChatSource`. It would know the cursor, but every "one read" test and the `Fetch` signature change. Rejected.
- C. Tail parse from the end of the file. Rejected, see Non-goals.

**A new feed out of the queue.**
- A. *The serial pass takes a new feed next* (chosen): still one read at a time, one writer.
- B. A second goroutine for new feeds. Two writers of the runs, two reads of one file; six runner tests outside the owner's permission pin the serial pass. Rejected.

**Phone, kept copy against a tail.**
- A. *Join* (chosen): the tail shows at once; the kept entries older than the tail stay above it when the two overlap.
- B. Show the tail alone, always. Simple, but the history the reader was looking at vanishes for a moment and the place is lost. Rejected (G2).
- C. Keep the hold, shorten its timer. Still hides the fresh end. Rejected (G1).

**Phone, the answer without a socket.**
- A. *A bounded pull series after the request* (chosen).
- B. Raise the socket earlier. The return to the foreground already wakes and dials it (`HubSession` activation, `wakeNoting`); what is slow is the dial itself (token, upgrade, hello, a subscribe per zone), which this package cannot shorten. Nothing to add.
- C. Long poll on the relay. A server and proto change. Out of this package.

## Design

### H1. Feed cache on the hub (`internal/sessionagent`)

New type `FeedCache` (file `feedcache.go`). `Read(ctx, d, sessionID, e)` returns what `ReadSession(ctx, d, sessionID, "", e)` returns. The hub's default `ChatFetch` uses it for a main feed; a subagent's feed (`toolUseID != ""`) is read as today.

Per session it holds: the parsed entries, and per conversation file its `os.FileInfo` before the last read and the offset after its last complete line. It holds no `sessionfeed.Cursor`: a parser started at a cursor does not know the calls before it.

A read:
1. Loads the session and its conversations, as `ReadSession` does.
2. Decides **read on** or **read whole**. Read on only when all hold: an entry exists; the list of conversations has the cached ones as its prefix, in order; every earlier cached file is the same file with the same mode, size and mtime; the last one is the same file, not shorter than the offset, and has grown if it changed at all. Anything else is read whole. A feed with a pulled conversation (OpenCode), a compressed rollout, a harness without a parser or a transcript that cannot be probed is never held.
3. Read on: parses the appended bytes, with the earlier calls they name put in front of them for the parser; new entries are appended, a grown agent message (Claude) grows in place. A new conversation is read from its start. Read whole: a feed the cache can hold is parsed conversation by conversation (`FeedCache.readWhole` → `add`, with the parser `parserOf` picks); `BuildContext` runs only through `readFeed`, for a feed this read does not hold.
4. Late data that changes without new transcript bytes is applied to a copy of the whole list on every read (`sessionfeed.LateFiller`): ask answers, task results, subagent markers.
5. Stores the new state and returns a copy of the entries (the caller may cut them).

**Equivalence rule.** For any transcript, a read on returns exactly what a read whole returns. The guard test (T1) writes a fixture transcript line by line and compares after every line.

**Reset.**

| Event | What happens |
|---|---|
| File cut (smaller than at the last read) | read whole |
| File replaced (another inode, an earlier file's size or mtime changed, or the last file changed without growing) | read whole |
| A conversation removed or reordered | read whole |
| Read fails or `ctx` ends midway | the entry is left as it was before the read (state is replaced only after a full success); the error goes to the runner as today |
| Session deleted (`db.ErrTerminalSessionNotFound`) | the entry is dropped |
| Session closed | no special path: its file stops growing; the entry leaves by the bound |
| Hub restart | memory only; the first read is whole |
| Unlink (`dropAll`) | every entry dropped (`FeedCache.DropAll`), beside `sessionfeed.DropAll` |

**Retention and memory.** There is no idle timer: a feed opened once stays until the bound pushes it out. The bound is the 8 most recently opened sessions and 64 MiB of entry text in all; past either, the least recently opened goes first, and a feed larger than the byte cap alone is not kept. "Opened" is a read for a watch, not a keep-warm read (H4). The watch's end (`Drop`) does not drop the entry: that is what makes the next open warm.

**Writers and races.** One writer per entry: `FeedCache.Read`, under the cache's mutex for the state swap. Two reads of one session can overlap (a read past its 30 s timeout may still run when the next pass starts): each session entry has its own lock held for the whole read, so the second waits, bounded by its `ctx`; a waiter whose `ctx` ends returns the error and changes nothing.

Nothing is written to disk or the database (FEED-01 keeps "built on demand"; its wording gains the in-memory cache, see Owner decisions).

### H2. A new feed is read next (`SessionChatSource.RunDue`)

- The due list has four groups: held full payloads (stored with no read), feeds no pass took yet, feeds whose first read failed, the rest; inside each group the order is session, then agent.
- After each turn the storable held full payloads and the feeds requested mid-pass go ahead of what is left of the queue; one read per feed per pass (storing a held full payload is not a read).
- Still one read at a time, the same generation guard, `store` remains the only arbiter.

A new request therefore waits for the read in flight and no more. That read is short when warm. It is long only when it is itself a cold read of another feed (the first open of that session in this hub run, at worst `ChatTiming.Timeout`): two first-opens of large sessions within seconds of each other, which the design accepts. No number is promised for it; the parent's measurement shows whether it matters.

**Failure.** The hub stops mid-pass (`ctx` ends): nothing is stored for the cut read and no late joiner is read (T4). A drop mid-pass (`generation`): the pass stops before the next read, late joiners included (T4).

### H4. Opened feeds are kept warm

A minute after the last round ended, the session-chat loop starts a round beside itself (`FeedCache.KeepWarm`, clock injected) that reads each held feed on. Nothing is published and no watch is opened: only the cache moves. A held feed costs its path resolution, a `stat` of each earlier transcript and an open of the last one, plus the appended bytes. At most 8 sessions (the cache's bound), one after the other, never beside another read of the same session (a feed being read is skipped).

**Keep-warm never parses a whole feed.**

- A feed that cannot be read on is not in the cache at all: one with a pulled conversation (OpenCode) or a compressed rollout is read as today on every read, `FeedCache.Read` stores nothing for it, so there is nothing to keep warm and the module's own `Drop` works as today.
- A keep-warm read that finds it would have to read whole (file cut, replaced, conversation list changed) drops the entry instead and reads nothing. The next open of that session is cold.

**A request does not wait for the round.** The round checks before each session whether a chat request or a due read is waiting, and stops there if so; the rest waits for the next minute. The loop does not wait for the round either. One wait remains: a request for the session the round is reading at that moment waits for that one read, a read-on by the rule above.

This is the "preload only if simple" of the brief, cut down to what the owner already opened: an open after hours of agent work then reads at most a minute of new bytes.

**Failure.** A keep-warm read fails: the entry stays as it was (H1's rule) and the next minute tries again; a failed keep-warm read is not logged (by design: up to 8 feeds a minute would repeat one line); if it fails again on the next open of that session, the watch read logs it (`session chat of session %d failed`). The hub restarts: the cache is empty and nothing is kept warm until a feed is opened. The loop stops with the source.

**Writers.** `KeepWarm` and `Read` are the same writer path under the same per-session lock; whichever runs second reads on from the first one's offset.

### H3. Hooks for package D (agreed with session #653)

- `hubslices.Item.ReadAt`: when the read behind an item's payload began; zero means read in this `Items` call. It is not part of the payload or its hash.
- `SessionChatOptions.OnRead func(id string, readAt time.Time, changed bool)`: called for each read whose payload was stored, outside the mutex, once per read (after the full payload on a cold open), after `OnChange`. A failed read does not call it.

### P1. The phone shows the tail at once (`SessionChatViewModel.show`)

`holdsKept` goes. A record is shown as soon as it arrives. The kept copy's age timer (`scheduleKeptExpiry`, the recheck at `KeptChats.maxAge`) stays as it is for a kept copy on screen (`testAKeptCopyOnScreenGoesWhenItAgesOut` is not touched).

When the record is partial and the chat on screen is the kept copy (`keptAt != nil`):
- **Overlap:** there is an index *i* in the kept copy from which every kept entry to its end equals the tail's entry at the same offset in id, kind and time, with an older entry above *i*. Shown: the kept entries before *i*, then the tail's entries. An id that would stand twice over two different entries refuses the join.
- **Gap** (no such index): shown: the tail alone, as a partial record without a kept copy shows today.

In both cases `keptAt` becomes nil (the end is fresh, no "kept" caption), `partial` stays true, and the earlier line still says `Loading earlier messages…`. The join uses the kept copy already in memory; it opens no envelope (`testAWriteOfAnotherKindDoesNotOpenTheKeptEnvelopeAgain` stays).

A joined view is a new state built from today's rows: entries from the kept copy stand above the fresh tail without the "as of" caption, under the loading line. Their late data (an ask's answer, a task's result) may be older than the tail until the full chat replaces them; the loading line is what says the top is not final. No new control or text is drawn (owner decision 7).

The model remembers the stamp of the copy it borrowed from. The existing age timer runs on that stamp: when the copy passes `KeptChats.maxAge` the borrowed entries go and the record alone stays, as a kept copy on screen goes today.

The full chat replaces the joined view by the existing path; row ids are the same, so the reading-place code keeps the place as it does today for kept → fresh.

The joined history stays until the full chat, the age limit above, or a wipe.

**Kept row: unchanged.** `ReplicaStore.keepIfChat` keeps the last record received, a tail included, as FEED-06 says. The full chat normally follows within the same open and replaces it. Only when it never comes is the kept row a tail, and the next open then joins less or shows the tail alone. That is a failure case, and not worth a change to the FEED-06 rule.

**Writers and races (phone).**

| Data | Writers | Who wins |
|---|---|---|
| Replica record | `ReplicaStore.apply` only | higher (epoch, seq); a tail never follows its own full chat because the hub's `store` refuses a tail over a payload |
| Kept row | `keepIfChat`, `promoteCandidates`; removed by `pruneKeptChats`, `dropKeptChat`, `dropAllKeptChats` | unchanged: the last record received |
| Chat on screen | `show()` only | a record over the kept copy, always; full over joined |

A wipe while a joined view is shown removes the borrowed history: the view falls back to the record alone.

**Failure.** The full chat never comes (hub closed mid-read, app killed): the joined view stays for this screen, until the age limit; the next open starts from the kept row (now the tail) and the next tail. The kept copy is read after the tail arrived: no join, the record wins as today.

### P2. Pull series after a chat request (relay route only)

New small type `ChatAnswerChase` (phone, `App/Hubs`), owned by `HubSession`.

- **Start:** when a `session_chat_request` of a chat screen that appeared without a record leaves the outbox as sent (its row `sent`, `settled` or gone, seen at the end of a flush pass). The requester repeats its request every 60 s while the screen is open; the first one took the chat out of the waiting set, so the repeats start no second series. So: one series per open of a chat screen.
- **Pulls:** `HostedRelayTransport.pull(only: [.data], overHTTPS: true)` every 0.5 s from 0.3 s to 3.8 s after the start: eight pulls at most, the last attempt scheduled at 3.8 s (a pull owed to an attempt that fell inside another may start later), no gap between attempts longer than 0.5 s. Then the normal paths.
- **Skipped with a live socket, at first.** An attempt before 1.8 s is skipped (and still counted) while the connection has a socket with the data zone subscribed: the record then comes inside the event, and a pull in flight would only turn that inline delivery into a read. From 1.8 s on the series reads whatever the socket's state: a record that did not come by then over a "live" socket means the socket only looks alive (a link cut mid-work is noticed by the ping only after tens of seconds), or the hub is slow, and five reads cost little.
- **One at a time per hub.** A second tap or another chat opened while a series runs restarts its schedule for the newest chat; it never runs two. Attempts keep their times and never pull twice at once: one that falls inside a pull in flight adds one more pull after it.
- **Stop:** a full (not partial) record arrived that differs from what the screen read just before (`noteArrival` → `recordArrived`); the chat was closed; the app left the foreground; the session stopped; a refusal; the eighth attempt ran.

**Is it a fetch?** No. It does not touch `fetchesAwaitingRemote`, so it never closes the `applyBuffered` gate. Its pages apply through `applyPulledPage` (the per-page path, not gated by a running fetch). While a pull is in flight a socket event's inline records are refused (`pullInFlight`) and read by the same pull: nothing is lost. The gate itself stays as it is.

**Writers and races.** The series, a socket event, the reconnect catch-up and the safety poll all end in the same place: a page in the transport store, moved by the zone cursor, applied by the hydrator one cycle at a time. A record is stored once per `record_seq`; a page at or below the cursor is not applied again; the replica keeps the higher (epoch, seq). Whichever path reads first wins, and the others find the cursor already past it.

**CloudKit.** Not there. On CloudKit the hub sends a push and `CKSyncEngine` fetches; there is no `pull(only:)` and no dead-socket gap.

**Relay load.** At most eight extra pulls per open of a chat screen, no second series for the 60 s repeats; one pull sends several `changes` requests when the relay pages. Each reads from the cursor (empty when nothing changed). While a socket is live the attempts before 1.8 s are skipped; the later ones still pull. The relay's per-device bucket is far above that (documented defaults: 50 ops/s, burst 100). A refusal (`rateLimited`, held transport) ends the series; it never retries on its own.

**Failure.** A pull fails for another reason (network) or is cancelled: the pages stored so far stay, the series goes on to its next attempt unless stopped. The app is killed: nothing persists; the next open sends a new request.

No timing field is added here; how an open's answer arrived is package D's to record.

## Implementation notes

The text above is corrected to the code where the two differed. The rest of what was found while building:

- **Byte bound.** It counts the entries' text. The structures around it and the subagents' handback texts that the late filler keeps are not counted.
- **`DropAll`** runs when no phone is linked or the hub stops, not when a session closes.
- **Keep-warm** also drops a feed that only a whole read could tell about, and a failed read sends its feed to the back of the order. A round is bounded by `ChatTiming.Timeout`; one that does not return is logged and no new round starts until it does.
- **Pass order.** A later batch of joiners goes before the unread ones of an earlier batch. A queued read whose watch ended or was replaced is dropped; a watch that expired and reopened after its feed had its turn waits for the next pass, one replaced while still queued is read next; a watch ending between the queue check and its read is read once for nothing. A held full payload can be stored inside the pass that read its tail, under the same release rule (the tail's save acknowledged, or one `Wake` since it was stored).
- **Join.** A kept end that the chat repeats exactly further on is taken for the join; an entry whose time changed, or a subagent's report that stays last behind later writes, makes the tail show alone.
- **Series.** Each read of the screen is compared by content with the one just before it (a tail or no record included), and the first read is never an arrival. So an answer equal to what was read just before runs the whole series, while the same full chat read again after a tail or after no record stops it; a partial tail does not stop it. An expired request counts as sent and can use the series up. A screen that shows only a partial tail counts as having a record, so a return to it starts no series.
- **Waits left.** The request's save on a socket already dead at send time waits the socket timeout before its HTTPS resend. A page the socket delivered may still wait for a login the HTTPS branch shares. A socket read that its HTTPS answer overtook keeps its 30 s deadline, is not resent over HTTPS and is not retried on a late `UNAVAILABLE`.
- **Not built.** A signal of its own for an answer equal to what the phone holds.

## Guard tests that read the touched code

Owner's permission (ask #3509) covers the first two groups. None is split.

**FEED-06, permitted.**

| Test | Pins now | Pins after |
|---|---|---|
| `testAPartialRecordKeepsTheFullerKeptCopyUntilTheFullChat` | a partial record leaves the fuller kept copy on screen (`keptAt` set, first frame from the kept copy) until the full chat | the partial record shows at once, joined: the kept entries above it, the record's version of the shared entry, `keptAt == nil`, the earlier line says loading; the full chat then replaces it and adds the new entry. Same fixtures, same length, stronger end state. Renamed `testAPartialRecordJoinsTheFullerKeptCopyUntilTheFullChat` |
| `testAHeldKeptCopyAgesOutToThePartialRecord` | past `KeptChats.maxAge` the held copy gives way to the partial record alone | before the age limit the view is joined (kept entries above the record's, `keptAt == nil`); past it the borrowed entries go and the partial record alone stays: the same end state as today. Renamed `testAJoinedKeptCopyAgesOutToThePartialRecord` |

**FEED-05, permitted.**

| Test | Pins now | Pins after |
|---|---|---|
| `TestFeed05_*` (five) | watch window, caps, fixture keys, unlink drop | unchanged; expected green (they use an injected `Fetch`) |
| `TestSessionChatTailThenFullParsesOnce` | a cold open reads the feed once for tail and full | unchanged, plus: the `FeedCache` behind a real `Fetch` parses each transcript byte once across two passes |
| `TestSessionChatCadence`, `TestSessionChatKickStormBounded` | read cadence and the bound on a kick storm | unchanged; a late joiner is one more read inside the pass, counted by the same bound. If an assertion on the pass's read count must grow, it grows by exactly the late joiners, with a comment |

**Outside the permission.**

| Test | Fails? | What happens |
|---|---|---|
| `testAWipeReleasesTheHeldKeptCopy` (FEED-06 guard) | yes: its setup asserts a held copy | **owner decision 1** |
| `TestSessionChatColdOpenPublishesTailThenFull` (`entries_more == 310`) | no: a cold read still parses whole | — |
| `TestSessionChatPassStopsWhenDroppedMidPass`, `…KickDuringReadRunsOnceMore`, `…KickGapCountsFromEachReadStart`, `…EveryCountsFromThePass`, `…KickFloorEndingInAPassReadsAtOnce`, `…KickFloorEndingWithThePassReadsAtOnce` | not expected: each opens its two watches together, so no late joiner and the same order | if one fails, the implementer stops and I ask the owner; no edit |
| `session_chat_drop_test.go` (readers drop with the payload) | no: `Drop` stays; the cache is not hung on it | — |
| `TestBuild_AfterCursorReadsOnlyTail`, `TestBuildTail_MatchesTailPageOfBuild`, `NamesAReplacedConversation` | no: `sessionfeed` is not changed | — |
| `testAWriteOfAnotherKindDoesNotOpenTheKeptEnvelopeAgain` | no: the join opens nothing | — |
| `testAPartialRecordWithoutAFullerCopySaysLoading`, `testEarlierLineOfAPartialChat` | no | — |
| `ChatReadingPlacePhoneTests` (`testTheKeptCopyThenTheFreshOneKeepThePlace`, `testAPlaceBeforeAWorkchatsTailWaitsForTheWholeChatUnlessTheReaderTypes`, `testNoEndIsKeptOverAnEntryThatMayGrow`) | not expected: they publish records without a fuller kept copy, or full after kept | if one fails, stop and ask |
| `KeptChatsTests` (`testANewerRecordReplacesTheKeptOne` and the rest) | no: the kept row's rule is not changed | — |
| `testAKeptCopyOnScreenGoesWhenItAgesOut` (FEED-06 guard) | no: the age timer for a kept copy on screen is not changed | — |
| `testAConditionalWriteFlushesQueuedPlainWritesFirst` (R8), `testASwitchReevaluatesTheStaleNoticeWithoutAFetch` | no: the save path and the notice are not touched; `pull(only:)` flushes nothing | — |
| `FetchCadenceWiringTests` (apply skipped during a fetch) | no: the gate is not touched | — |

## Owner decisions asked with this review

Approving the spec approves these; a comment on one changes it.

1. **`testAWipeReleasesTheHeldKeptCopy`** (FEED-06 guard, not in ask #3509). There is no held copy any more. Proposed: same test, the setup shows a joined view instead of a held one, and the wipe must remove the borrowed history (the view shows the record alone). Renamed `testAWipeRemovesTheJoinedKeptHistory`.
2. **FEED-01 wording.** "built on demand … and kept nowhere" becomes "…kept only in the hub's memory (`FeedCache`), never on disk or in the database", with a Changelog entry. Precedent: the OpenCode feed hold.
3. **Scope.** The relay pull series (P2) is in this package: the phone-to-hub and hub-to-phone path has no package of its own (umbrella controller's ruling, an agent's, put to the owner here).
4. **A cold read stays whole** (Non-goals). The brief asked for a tail without a full parse. This design gives a cheap read for every open but the first one of each session after a hub restart (or after the session fell out of the 8-session, 64 MiB bound); that first one is as slow on the hub as today.
5. **A gap shows the tail alone** (P1). After long agent work the tail often does not overlap the kept copy. Then the fresh end shows at once and the kept history is off the screen until the full chat. The other way, kept history, a "loading" row in the middle, then the tail, is a new look and needs a mockup first.
6. **"Next", not "out of the queue"** (H2). A new feed waits for the one read in flight. Reading it beside that read needs a second reader and changes six runner guard tests outside ask #3509.
7. **A joined view carries no "as of" caption** (P1), though its top comes from the kept copy.
8. **The hub keeps opened feeds in memory and warm** (H1, H4). Up to 8 sessions and 64 MiB of parsed feeds stay in the hub's memory for as long as it runs, with no idle limit, and once a minute the hub looks at each (one `stat` per file, plus the appended bytes). This is standing background work on the Mac, not only while a chat is open. It is the brief's "preload only if simple", cut down to feeds the owner opened. Without it an open after a long pause reads everything appended since the last one.
9. **The series' numbers** (P2): eight pulls, 0.5 s apart, the last scheduled at 3.8 s; the first three are skipped while the socket is live.

## Promises → tasks → tests

Weights: H = hard (opus), M = mechanical (sonnet).

| # | Promise | Task | Test |
|---|---|---|---|
| 1 | read on equals read whole | T1 (H) | `TestFeedCacheReadOnEqualsReadWhole` (line by line; grown entry, ask answer, task result, new conversation) |
| 2 | a warm read parses only appended bytes | T1 | `TestFeedCacheWarmReadParsesOnlyTheAppendedBytes` (counting reader; cost does not grow with the file) |
| 3 | cut / replaced / reordered file reads whole | T1 | `TestFeedCacheCutFile…`, `…ReplacedFile…`, `…ReorderedConversations…` |
| 4 | a failed or cancelled read leaves the entry | T1 | `TestFeedCacheFailedReadKeepsTheEntry` |
| 5 | bound of 8 sessions and 64 MiB, least recently opened first; deleted session; `DropAll` | T2 (M) | `TestFeedCacheSessionBound`, `…ByteCap`, `…DeletedSession`, `…DropAll` |
| 5a | keep-warm: once a minute, reads on, publishes nothing, does not count as an open, a failed read keeps the entry, stops with the source | T2, T3 | `TestFeedCacheKeepWarmReadsOn`, `…KeepWarmFailureKeepsTheEntry`, `TestSessionChatKeepWarmPublishesNothing` (fake clock) |
| 5b | a feed read whole is not cached; keep-warm drops an entry instead of a whole read; a request stops the keep-warm round | T1, T2, T3 | `TestFeedCacheStoresNothingForAFeedReadWhole` (pulled conversation, compressed rollout), `TestFeedCacheKeepWarmDropsInsteadOfAWholeRead`, `TestSessionChatARequestStopsTheKeepWarmRound` |
| 6 | overlapping reads of one session | T2 | `TestFeedCacheSecondReaderWaits` (`synctest`) |
| 7 | hub default `Fetch` uses the cache; a subagent's feed is read as today; unlink drops it | T3 (M) | `TestSessionChatDefaultFetchUsesTheFeedCache`, `TestSessionChatSubagentFeedSkipsTheCache`, extended `TestSessionChatTailThenFullParsesOnce` |
| 8 | a new feed is read first and next; a drop or a stopped hub mid-pass reads no late joiner | T4 (H) | `TestSessionChatANewFeedIsReadFirst`, `TestSessionChatAFeedRequestedMidPassIsReadNext`, `TestSessionChatALateJoinerStopsWithTheDrop`, `TestSessionChatALateJoinerStopsWithTheContext` |
| 9 | D's hooks | T5 (M) | `TestSessionChatItemsCarryReadAt`, `TestSessionChatOnRead` |
| 10 | the tail shows at once, joined on overlap; borrowed entries go at the age limit | T6 (H) | the two renamed FEED-06 tests, `testAPartialRecordOverAGapShowsTheTailAlone` (new fixture) |
| 10a | the full chat never comes: the joined view stays; a kept copy read after the tail does not join | T6 | `testAJoinedViewStaysWithoutTheFullChat`, `testAKeptCopyReadAfterTheTailDoesNotJoin` |
| 11 | no envelope opened by the join; place kept | T6 | existing `testAWriteOfAnotherKind…`, new `testTheJoinedCopyThenTheFullChatKeepThePlace` |
| 12 | a wipe removes the borrowed history | T6 | decision 1's test |
| 14 | series: schedule, bound, one per hub, none for a repeat request, skipped with a live socket before 1.8 s and not after | T8 (H) | `ChatAnswerChaseTests` with a fake clock: `testEightPullsThenStops`, `testASecondRequestRestartsNotDoubles`, `testARepeatRequestStartsNothing`, `testAnEarlyAttemptIsSkippedWithALiveSocket`, `testLateAttemptsPullOverALiveSocket` |
| 15 | series stops: record, close, background, stop | T8 | `testStopsWhenTheRecordArrives`, `…WhenTheChatCloses`, `…WhenTheAppLeaves`, `…WhenTheSessionStops` |
| 16 | series is not a fetch; a refusal ends it; another failure does not | T8, T9 | `testTheGateStaysOpenDuringTheSeries` (`ChatAnswerChaseWiringTests`, T9), `testARefusedPullEndsTheSeries`, `testAFailedPullGoesOnToTheNextAttempt` |
| 17 | wiring in `HubSession`; relay only | T9 (M) | `ChatAnswerChaseWiringTests`: relay starts it, CloudKit does not |
| 18 | docs and inventory | T10 (M) | `go test ./docs/...` |

T10 updates `docs/features/session-chat-feed.md` (cache, join, the stale debounce numbers near the publish cadence), `go-hub.md` (the pass takes a new feed next), `live-link.md` and `relay-client.md` (the series), and `docs/inventory/session-feed.md` (FEED-01, FEED-05, FEED-06 with Changelog entries citing ask #3509 and this spec's ask). No user-guide page changes: nothing the owner clicks or reads changes.

There is no T7 (the kept row is not changed). Shared files: `HubSession.swift` (T9) under a `claim`, with notice to sessions #651 and #653; `SessionChatViewModel.swift` (T6) before package D's two one-line inserts.

## Left to the builder

- The exact shape of `FeedCache`'s per-file identity and how task results are re-applied cheaply.
- How `RunDue` learns of late joiners (a second `takeDue`-like call or a channel), inside the rules of H2.
- Where the series learns that the request was sent (the outbox's existing completion point), and the accessor that tells it the data zone is subscribed on a live socket.
- Which timer of the session-chat loop drives `KeepWarm`.

## Decisions

- FEED-05 and FEED-06 tests named above may change inside this task, without splitting them into weaker ones — ask #3509.
- Order: spec, owner review, plan, code; no mockup unless the feed's look changes — conversation (session brief).
- Preload only if simple and light on the Mac, otherwise left out and said so — conversation (session brief). Preload of feeds nobody opened is left out; feeds the owner opened are kept warm (H4), which is mine and is owner decision 8.
- No GitHub PR; local merge into `feature/session-speed` after the local CI run — conversation (session brief).
- The phone↔hub transport piece belongs to this package — umbrella controller (session #650, an agent); put to the owner as decision 3.
- Mine, for the owner to overturn in this review (owner decisions 4 to 9): a cold read stays a full parse; the cache keeps 8 sessions and 64 MiB and is kept warm once a minute; a gap shows the tail alone; a new feed is read next, not beside; a joined view has no "as of" caption and its borrowed entries go at the kept copy's age limit; the series is eight pulls in 3.8 s, skipped with a live socket, one per open.
- The kept row's rule (FEED-06) and the kept copy's age timer are not changed — mine.
