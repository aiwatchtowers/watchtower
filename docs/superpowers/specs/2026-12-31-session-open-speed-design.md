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
- G2. The earlier history of the kept copy and the reader's place survive until the full chat arrives.
- G3. A warm hub read costs the appended bytes, not the file.
- G4. A newly requested feed waits for at most the one read in flight.
- G5. On the relay route the phone reads the answer itself, without waiting for the socket.

## Non-goals

- **No preload of feeds.** A hub that parses feeds nobody opened loads the Mac for a guess, and publishing them would break mobile-companion I-4 ("only while the phone has that Chat open"). G3 with the retention below covers repeat opens.
- **No tail parse on a cold cache.** The first read of a feed after a hub start (or after its cache entry was dropped) still parses the whole feed and cuts the tail from it, as today. A tail parsed from the end of the file would not know the exact `entries_more`, would need a second parser entry with its own state rules, and is paid once per feed per hub run. This is my call, not the owner's; see Decisions.
- No change to the wire payload, the caps (300 entries, 4000 chars, 600 000 bytes), the 5-minute watch, the debounce, or the feed's look. No mockup: the screen uses the rows it has today.
- No change to the `applyBuffered` gate (`fetchesAwaitingRemote`), the outbox, the wake, or CloudKit.
- No measurement work: package D.

## Anti-goals

- A cache that can serve entries of a file that was replaced or cut.
- A second writer of the slice payload, or parallel passes.
- A pull series without a hard bound, or one per tap.

## Approaches

**Hub read.**
- A. *Cache below `ChatFetch`* (chosen): `sessionagent` keeps, per session, the parsed entries and the `sessionfeed.Cursor`, and reads on with the existing cursor path (`BuildContext(after)`, upsert by id). The runner, its `Fetch` seam and its read counts stay.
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

Per session it holds: the entries, the cursor, and per conversation file its identity (`os.FileInfo` for `os.SameFile`), size and mtime as of the read.

A read:
1. Loads the session and its conversations, as `ReadSession` does.
2. Decides **read on** or **read whole**. Read on only when all hold: an entry exists; the list of conversations has the cached ones as its prefix, in order; no conversation is pulled (`Conversation.Pulled`, OpenCode keeps its own cache) or a compressed rollout; every cached file is the same file (`os.SameFile`) and not smaller than at the last read; every file before the cursor's one has the same size and mtime. Anything else is read whole.
3. Read on: `BuildContext(ctx, convs, &cursor, lookup)`; entries are upserted by id in place, new ones appended; a conversation named in `Feed.Replaced` drops its cached entries first. Read whole: `BuildContext(ctx, convs, nil, lookup)`.
4. Late data that changes without new transcript bytes is applied to the whole cached list on every read, as `build` does today: ask answers (`fillAskAnswers`), task results (`fillTaskResultsOf`), subagent markers.
5. Stores the new state and returns a copy of the entries (the caller may cut them).

**Equivalence rule.** For any transcript, a read on returns exactly what a read whole returns. The guard test (T1) writes a fixture transcript line by line and compares after every line.

**Reset.**

| Event | What happens |
|---|---|
| File cut (smaller than at the last read) | read whole |
| File replaced (another inode, or an earlier file's size or mtime changed) | read whole |
| A conversation removed or reordered | read whole |
| Read fails or `ctx` ends midway | the entry is left as it was before the read (state is replaced only after a full success); the error goes to the runner as today |
| Session deleted (`db.ErrTerminalSessionNotFound`) | the entry is dropped |
| Session closed | no special path: its file stops growing; the entry ages out |
| Hub restart | memory only; the first read is whole |
| Unlink (`dropAll`) | every entry dropped (`FeedCache.DropAll`), beside `sessionfeed.DropAll` |

**Retention and memory.** An entry not read for 30 minutes is dropped at the next read of any feed (clock injected). The sum of the entries' text bytes is capped at 64 MiB; past it the least recently read entries go first, and a feed larger than the cap alone is not kept. The watch's end (`Drop`) does not drop the entry: that is what makes the next open warm.

**Writers and races.** One writer per entry: `FeedCache.Read`, under the cache's mutex for the state swap. Two reads of one session can overlap (a read past its 30 s timeout may still run when the next pass starts): each session entry has its own lock held for the whole read, so the second waits, bounded by its `ctx`; a waiter whose `ctx` ends returns the error and changes nothing.

Nothing is written to disk or the database (FEED-01 keeps "built on demand"; its wording gains the in-memory cache, see Owner decisions).

### H2. A new feed is read next (`SessionChatSource.RunDue`)

- The due list puts feeds that have no payload yet first, then the rest; inside each group the order is today's (session, then agent).
- After each read the pass asks for watches opened since it began that have no payload and are not in its list, and reads them next.
- Still one read at a time, the same generation guard, `store` remains the only arbiter.

A new request therefore waits for at most the read in flight. With H1 a warm read is short; a cold one is bounded by `ChatTiming.Timeout`.

**Failure.** The hub stops mid-pass: nothing stored for the cut read, as today. A drop mid-pass (`generation`): the pass stops before the next read, late joiners included (T3).

### H3. Hooks for package D (agreed with session #653)

- `SessionChatSource.ItemsReadAt() time.Time`: the start of the oldest read among the payloads `Items()` returns now; zero when no feed is watched or one was never read.
- `ChatOptions.OnRead func(sessionID int64, readAt time.Time, changed bool)`: called at the end of each successful read, outside the mutex, once per read (after the full payload on a cold open). A failed read does not call it.

### P1. The phone shows the tail at once (`SessionChatViewModel.show`)

`holdsKept` and the kept-copy expiry timer go. A record is shown as soon as it arrives.

When the record is partial and the chat on screen is the kept copy (`keptAt != nil`):
- **Overlap:** the id of the tail's first entry is in the kept copy at index *i*. Shown: kept entries before *i*, then the tail's entries. The tail's versions win for every shared id.
- **Gap** (the id is not in the kept copy: the agent wrote more than a tail since): shown: the tail alone, as a partial record without a kept copy shows today.

In both cases `keptAt` becomes nil (the end is fresh, no "kept" caption), `partial` stays true, and the earlier line still says `Loading earlier messages…`. The join uses the kept copy already in memory; it opens no envelope (`testAWriteOfAnotherKindDoesNotOpenTheKeptEnvelopeAgain` stays).

The full chat replaces the joined view by the existing path; row ids are the same, so the reading-place code keeps the place as it does today for kept → fresh.

The joined history stays until the full chat. There is no timer: a join is honest about its end (fresh) and about its top (still loading).

**Kept row.** `ReplicaStore.keepIfChat` no longer replaces a kept row with a partial record; the full record replaces it. Otherwise the tail overwrites the fuller copy and the next open has nothing to join.

**Writers and races (phone).**

| Data | Writers | Who wins |
|---|---|---|
| Replica record | `ReplicaStore.apply` only | higher (epoch, seq); a tail never follows its own full chat because the hub's `store` refuses a tail over a payload |
| Kept row | `keepIfChat`, `promoteCandidates`; removed by `pruneKeptChats`, `dropKeptChat`, `dropAllKeptChats` | a full record over anything; a partial record over nothing |
| Chat on screen | `show()` only | a record over the kept copy, always; full over joined |

A wipe while a joined view is shown removes the borrowed history: the view falls back to the record alone.

**Failure.** The full chat never comes (hub closed, app killed): the joined view stays for this screen; the next open starts from the kept row (untouched by the tail) and the tail again. The kept copy is read after the tail arrived: no join, the record wins as today.

### P2. Pull series after a chat request (relay route only)

New small type `ChatAnswerChase` (phone, `App/Hubs`), owned by `HubSession`.

- **Start:** when a `session_chat_request` of this hub leaves the outbox as sent.
- **Pulls:** `HostedRelayTransport.pull(only: [.data])` at 0.3 s, 0.8 s, 1.8 s and 3.8 s after the start: four attempts, 3.8 s in all. Then the normal paths.
- **One at a time per hub.** A new request while a series runs (a second tap, another chat) restarts its schedule; it never runs two. A pull already in flight is joined, not doubled (`pullZones`).
- **Stop:** the record for the requested chat arrived (`recordArrived`); the chat was closed; the app left the foreground; the session stopped; the fourth attempt ran.
- **No socket check.** With a live socket the record normally arrives inside the event before the first attempt, so the series costs nothing; with a socket that only looks alive it still helps. This is simpler than tracking the socket's state.

**Is it a fetch?** No. It does not touch `fetchesAwaitingRemote`, so it never closes the `applyBuffered` gate. Its pages apply through `applyPulledPage` (the per-page path, not gated by a running fetch). While a pull is in flight a socket event's inline records are refused (`pullInFlight`) and read by the same pull: nothing is lost. The gate itself stays as it is.

**Writers and races.** The series, a socket event, the reconnect catch-up and the safety poll all end in the same place: a page in the transport store, moved by the zone cursor, applied by the hydrator one cycle at a time. A record is stored once per `record_seq`; a page at or below the cursor is not applied again; the replica keeps the higher (epoch, seq). Whichever path reads first wins, and the others find the cursor already past it.

**CloudKit.** Not there. On CloudKit the hub sends a push and `CKSyncEngine` fetches; there is no `pull(only:)` and no dead-socket gap.

**Relay load.** At most four extra `changes` reads per open, each from the cursor (empty when nothing changed). The relay's per-device bucket is far above that (documented defaults: 50 ops/s, burst 100). A refusal (`rateLimited`, held transport) ends the series; it never retries on its own.

**Failure.** A pull fails or is cancelled: the pages stored so far stay, the series goes on to its next attempt unless stopped. The app is killed: nothing persists; the next open sends a new request.

**Timing field.** The phone's open timing gains `chase_pulls` (attempts made before the record arrived). Field name and place are agreed with package D before code.

## Guard tests that read the touched code

Owner's permission (ask #3509) covers the first two groups. None is split.

**FEED-06, permitted.**

| Test | Pins now | Pins after |
|---|---|---|
| `testAPartialRecordKeepsTheFullerKeptCopyUntilTheFullChat` | a partial record leaves the fuller kept copy on screen (`keptAt` set, first frame from the kept copy) until the full chat | the partial record shows at once, joined: the kept entries above it, the record's version of the shared entry, `keptAt == nil`, the earlier line says loading; the full chat then replaces it and adds the new entry. Same fixtures, same length, stronger end state. Renamed `testAPartialRecordJoinsTheFullerKeptCopyUntilTheFullChat` |
| `testAHeldKeptCopyAgesOutToThePartialRecord` | after the wait the held copy gives way to the partial record alone | there is no hold and no timer: after the same clock advance the joined view is unchanged (same entries, `partial`, `keptAt == nil`). Renamed `testAJoinedKeptCopyDoesNotAgeOut` |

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
| `KeptChatsTests` | no (none uses a partial record); one test is added | — |
| `testAConditionalWriteFlushesQueuedPlainWritesFirst` (R8), `testASwitchReevaluatesTheStaleNoticeWithoutAFetch` | no: the save path and the notice are not touched; `pull(only:)` flushes nothing | — |
| `FetchCadenceWiringTests` (apply skipped during a fetch) | no: the gate is not touched | — |

## Owner decisions asked with this review

Approving the spec approves these; a comment on one changes it.

1. **`testAWipeReleasesTheHeldKeptCopy`** (FEED-06 guard, not in ask #3509). There is no held copy any more. Proposed: same test, the setup shows a joined view instead of a held one, and the wipe must remove the borrowed history (the view shows the record alone). Renamed `testAWipeRemovesTheJoinedKeptHistory`.
2. **FEED-01 wording.** "built on demand … and kept nowhere" becomes "…kept only in the hub's memory (`FeedCache`), never on disk or in the database", with a Changelog entry. Precedent: the OpenCode feed hold.
3. **Scope.** The relay pull series (P2) is in this package: the phone-to-hub and hub-to-phone path has no package of its own (umbrella controller's ruling, an agent's, put to the owner here).
4. **A cold read stays whole** (Non-goals). The brief asked for a tail without a full parse; this design gives it for every read but the first after a hub start or 30 idle minutes.

## Promises → tasks → tests

Weights: H = hard (opus), M = mechanical (sonnet).

| # | Promise | Task | Test |
|---|---|---|---|
| 1 | read on equals read whole | T1 (H) | `TestFeedCacheReadOnEqualsReadWhole` (line by line; grown entry, ask answer, task result, new conversation) |
| 2 | a warm read parses only appended bytes | T1 | `TestFeedCacheWarmReadParsesOnlyTheAppendedBytes` (counting reader; cost does not grow with the file) |
| 3 | cut / replaced / reordered file reads whole | T1 | `TestFeedCacheCutFile…`, `…ReplacedFile…`, `…ReorderedConversations…` |
| 4 | a failed or cancelled read leaves the entry | T1 | `TestFeedCacheFailedReadKeepsTheEntry` |
| 5 | idle drop, byte cap, deleted session, `DropAll` | T2 (M) | `TestFeedCacheIdleDrop` (fake clock), `…ByteCap`, `…DeletedSession`, `…DropAll` |
| 6 | overlapping reads of one session | T2 | `TestFeedCacheSecondReaderWaits` (`synctest`) |
| 7 | hub default `Fetch` uses the cache; unlink drops it | T3 (M) | `TestSessionChatDefaultFetchUsesTheFeedCache`, extended `TestSessionChatTailThenFullParsesOnce` |
| 8 | a new feed is read first and next | T4 (H) | `TestSessionChatANewFeedIsReadFirst`, `TestSessionChatAFeedRequestedMidPassIsReadNext`, `TestSessionChatALateJoinerStopsWithTheDrop` |
| 9 | D's hooks | T5 (M) | `TestSessionChatItemsReadAt`, `TestSessionChatOnRead` |
| 10 | the tail shows at once, joined on overlap | T6 (H) | the two renamed FEED-06 tests, `testAPartialRecordOverAGapShowsTheTailAlone` (new fixture) |
| 11 | no envelope opened by the join; place kept | T6 | existing `testAWriteOfAnotherKind…`, new `testTheJoinedCopyThenTheFullChatKeepThePlace` |
| 12 | a wipe removes the borrowed history | T6 | decision 1's test |
| 13 | a partial record does not replace a kept row | T7 (M) | `KeptChatsTests.testAPartialRecordLeavesTheKeptRow`, `…AFullRecordReplacesIt` |
| 14 | series: schedule, bound, one per hub | T8 (H) | `ChatAnswerChaseTests` with a fake clock: `testFourPullsThenStops`, `testASecondRequestRestartsNotDoubles` |
| 15 | series stops: record, close, background, stop | T8 | `testStopsWhenTheRecordArrives`, `…WhenTheChatCloses`, `…WhenTheAppLeaves`, `…WhenTheSessionStops` |
| 16 | series is not a fetch; a refusal ends it | T8 | `testTheGateStaysOpenDuringTheSeries`, `testARefusedPullEndsTheSeries` |
| 17 | wiring in `HubSession`; relay only | T9 (M) | `ChatAnswerChaseWiringTests`: relay starts it, CloudKit does not |
| 18 | docs and inventory | T10 (M) | `go test ./docs/...` |

T10 updates `docs/features/session-chat-feed.md` (cache, join, the stale debounce numbers near the publish cadence), `go-hub.md` (the pass takes a new feed next), `live-link.md` and `relay-client.md` (the series), `mobile-companion.md` (kept row rule), and `docs/inventory/session-feed.md` (FEED-01, FEED-05, FEED-06 with Changelog entries citing ask #3509 and this spec's ask). No user-guide page changes: nothing the owner clicks or reads changes.

Shared files: `HubSession.swift` (T9) under a `claim`, with notice to sessions #651 and #653; `SessionChatViewModel.swift` (T6) before package D's two one-line inserts.

## Left to the builder

- The exact shape of `FeedCache`'s per-file identity and how task results are re-applied cheaply.
- How `RunDue` learns of late joiners (a second `takeDue`-like call or a channel), inside the rules of H2.
- Where the series learns that the request was sent (the outbox's existing completion point).

## Decisions

- FEED-05 and FEED-06 tests named above may change inside this task, without splitting them into weaker ones — ask #3509.
- Order: spec, owner review, plan, code; no mockup unless the feed's look changes — conversation (session brief).
- Preload only if simple and light on the Mac, otherwise left out and said so — conversation (session brief). Left out.
- No GitHub PR; local merge into `feature/session-speed` after the local CI run — conversation (session brief).
- The phone↔hub transport piece belongs to this package — umbrella controller (session #650, an agent); put to the owner as decision 3.
- A cold read stays a full parse; retention 30 min, cap 64 MiB; series of four pulls in 3.8 s; no socket check in the series — mine, for the owner to overturn in this review.
