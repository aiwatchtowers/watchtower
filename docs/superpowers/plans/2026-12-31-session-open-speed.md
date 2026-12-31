# Session Open Speed Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A session chat opened on the phone shows its fresh end in well under a second: the hub reads only appended bytes, takes a new feed next, the phone shows the tail at once and reads the answer itself when the relay socket is down.

**Architecture:** An in-memory `FeedCache` in `internal/sessionagent` sits behind the session-chat source's default fetch and is kept warm by the source's own loop. `RunDue` orders new feeds first and takes late joiners inside a pass. On the phone `SessionChatViewModel.show` joins a partial record with the kept copy on screen, and a small `ChatAnswerChase` owned by `HubSession` pulls the data zone after a chat request on the relay route.

**Tech Stack:** Go 1.26 (`testing/synctest`, no real time in tests), Swift 5.10 / SwiftUI, XCTest.

**Spec:** `docs/superpowers/specs/2026-12-31-session-open-speed-design.md` (approved in ask #3521). Task numbers are the spec's; there is no Task 7.

## Global Constraints

- Tests never wait on wall-clock time: injected clocks, `synctest`, injected `sleep`. Speed is checked by relative scaling (bytes parsed), never a stopwatch.
- An implementer runs only its package: `go test ./internal/<pkg>`, `make lint-diff`; Swift: `make mobile-test MOBILE_FILTER=<Class>` with `OS=26.4` in `MOBILE_DEST`, `make kit-test FILTER=<Class>`, `make lint-swift`. No full suites, no `sleep` or polling in the shell.
- A command that failed is not run again without a change: find the cause first, then re-run only the failing test.
- Guard tests: only the tests this plan names may change, and only as named. If any other test fails, stop and report; do not edit it. In particular `testAConditionalWriteFlushesQueuedPlainWritesFirst`, `testASwitchReevaluatesTheStaleNoticeWithoutAFetch`, `testAKeptCopyOnScreenGoesWhenItAgesOut`, `KeptChatsTests`, `FetchCadenceWiringTests` and the six serial-pass runner tests (spec, "Outside the permission") stay untouched.
- Nothing transcript-derived is written to disk or the database.
- The wire payload, its caps (300 entries, 4000 chars, 600 000 bytes, tail 40), the 5-minute watch, the publisher debounce, the `applyBuffered` gate, the outbox and the socket wake are not changed. No new log or timing field.
- Public repository: no live-install data, ids, names or local paths in any file. Fixtures use neutral samples.
- Values fixed by the spec: cache bound 8 sessions and 64 MiB of entry text; keep-warm every 1 minute; pull series at 0.3, 0.8, 1.3, 1.8, 2.3, 2.8, 3.3, 3.8 s; attempts before 1.8 s are skipped with a live socket.

## Review Focus

1. A transcript line appended while a read-on is in flight (a half-written last line): the cache must not store a cursor past an incomplete line. Test in Task 1.
2. Two conversations of one session where the earlier file grows after the later one exists (a resumed conversation): read whole, not a wrong read-on. Test in Task 1.
3. The phone is unlinked while a cache read is in flight — a keep-warm read or an ordinary read for a watch, with or without an open watch: the cache ends empty and the read in flight does not put an entry back. Tests in Task 2 (cache level) and Task 3 (source level).
4. A partial record whose first entry id appears in the kept copy more than once, or whose tail is empty: the join must not crash or duplicate rows. Test in Task 6.
5. The user opens chat A, then chat B within the series window, then A's record arrives: the series for B goes on. Test in Task 8.

## File Structure

| File | Responsibility |
|---|---|
| `internal/sessionagent/feedcache.go` (new) | `FeedCache`: read, read-on decision, bound, keep-warm |
| `internal/sessionagent/feedcache_test.go` (new) | its tests |
| `internal/hub/slices/sources/session_chat.go` | default fetch through the cache, keep-warm in `Run`, new-feed order, D's hooks |
| `internal/hub/slices/sources/session_chat_cache_test.go` (new) | cache wiring and keep-warm tests |
| `internal/hub/slices/sources/session_chat_order_test.go` (new) | new-feed order tests |
| `WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift` | the join in `show` |
| `WatchtowerMobile/Sources/App/Hubs/ChatAnswerChase.swift` (new) | the pull series |
| `WatchtowerMobile/Sources/App/Hubs/HubSession+Chats.swift`, `HubSession.swift` | owning and feeding the series |
| `WatchtowerMobile/Tests/ChatAnswerChaseTests.swift`, `ChatAnswerChaseWiringTests.swift` (new) | series tests |

## Lanes

- Go lane, in order: Task 5, Task 1, Task 2, Task 3, Task 4.
- Phone lane A: Task 6. Phone lane B: Task 8, then Task 9 (after Task 6 is merged: both touch `SessionChatViewModel.swift`).
- Task 10 last.

---

### Task 5: Hooks for package D

**Weight:** mechanical. **Depends on:** none.

**Files:**
- Modify: `internal/hub/slices/sources/session_chat.go`, `internal/hub/slices/publisher.go` (the one field)
- Test: `internal/hub/slices/sources/session_chat_test.go`, `internal/hub/slices` (the hash case)

**Interfaces:**
- Produces: `slices.Item.ReadAt time.Time` (new field in `internal/hub/slices/publisher.go`, comment: "ReadAt: when the read behind Payload began; zero = read in this Items call. Not part of the payload or its hash."), set by `SessionChatSource.Items`; `SessionChatOptions.OnRead func(id string, readAt time.Time, changed bool)`. `id` is the record id (`chatKey.id()`: `"<session>"` or `"<session>-<agent>"`).
- Deviation from the spec's H3, asked by package D (its consumer) after its own spec review: the read time travels with each item instead of a separate `ItemsReadAt()` method (a method read after `Items()` can name a newer read than the payload it is matched with), and `OnRead` carries the record id, not the session id (one session has several records). The meaning of each value is the spec's. Package D adds the same field in its own Task 1; the line and comment here are the agreed ones, so the merge conflict is trivial.

- [ ] **Step 1: Write the failing tests** `TestSessionChatItemsCarryReadAt` and `TestSessionChatOnRead`:
  - each item `Items()` returns carries `ReadAt` = the start (injected `Now`) of the read whose payload it carries, taken under the same lock as the payload copy; two records read at t1 and t2 → each its own; while a second read of a record is in flight, `Items()` still returns the first payload with the first read's start; an item with `Keep` set has a zero `ReadAt`. A test that fails if the field were part of the published hash: two `Items()` results that differ only in `ReadAt` cause no second save (existing publisher test helper).
  - `OnRead` is called once per successful read with the record's id, that read's start time and `changed` equal to "the stored payload differs from the previous one"; on a cold open with a tail it is called once, after the full payload is stored, not after the tail, with `changed` true; a failing `Fetch` does not call it; it is called without the source's mutex held (the callback calls `s.Items(ctx)` and must not deadlock).
- [ ] **Step 2: Run** `go test ./internal/hub/slices/sources -run 'TestSessionChatItemsCarryReadAt|TestSessionChatOnRead'` — expected: FAIL (undefined).
- [ ] **Step 3: Implement** both. The read start is the `readStart` the run already records.
- [ ] **Step 4: Run** `go test ./internal/hub/slices/...` — expected: PASS.
- [ ] **Step 5: Commit** `feat(hub): session chat read hooks for the open-time measure (#4098)`.

### Task 1: FeedCache — read on, read whole, reset

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `internal/sessionagent/feedcache.go`, `internal/sessionagent/feedcache_test.go`
- Read first: `internal/sessionagent/feed.go` (`ReadSession`), `internal/sessionfeed/feed.go` (`BuildContext`, `Cursor`, `Feed.Replaced`, `fillAskAnswers`, `fillTaskResultsOf`, `subagentMarkers`), spec H1.

**Interfaces:**
- Produces:

```go
// NewFeedCache returns an empty cache. now nil is time.Now.
func NewFeedCache(now func() time.Time) *FeedCache
// Read returns what ReadSession(ctx, d, sessionID, "", e) returns.
func (c *FeedCache) Read(ctx context.Context, d *db.DB, sessionID int64, e harness.Env) ([]sessionfeed.Entry, error)
func (c *FeedCache) DropAll()
func (c *FeedCache) Len() int // sessions held, for tests
```

- `sessionfeed`: the late-data fills (`fillAskAnswers`, `fillTaskResultsOf`, `subagentMarkers`) are unexported, so the cache needs one exported entry point over a whole entry list. This is the only change allowed in that package: additive, no existing function's body or behaviour changes, no existing test file is edited. The spec's "`sessionfeed` is not changed" row means exactly that: `TestBuild_AfterCursorReadsOnlyTail`, `TestBuildTail_MatchesTailPageOfBuild` and `NamesAReplacedConversation` pass untouched. If more than one added function is needed, stop and report.

- [ ] **Step 1: Write the failing tests** in `feedcache_test.go` (fixtures: a `t.TempDir` Claude transcript written by the test; reuse the fixture helpers `feed_test.go` of this package already has):
  - `TestFeedCacheReadOnEqualsReadWhole`: append a fixture transcript one line at a time; after each line `cache.Read` deep-equals `ReadSession(..., "", e)`. The fixture includes: an assistant entry that grows over several lines, an ask answered later, a task whose result comes later, a second conversation added midway.
  - `TestFeedCacheWarmReadParsesOnlyTheAppendedBytes`: count bytes parsed (a counting hook the cache exposes to tests); the second read after appending N bytes parses N bytes, and the same holds when the file is ten times larger.
  - `TestFeedCacheCutFileReadsWhole`, `TestFeedCacheReplacedFileReadsWhole` (same path, new inode), `TestFeedCacheReorderedConversationsReadWhole`, `TestFeedCacheAnEarlierFileThatGrewReadsWhole` (Review Focus 2): each result equals `ReadSession`.
  - `TestFeedCacheFailedReadKeepsTheEntry`: a read with a cancelled `ctx` returns the error; the next read returns the full correct feed and parses only the bytes appended since the last successful read.
  - `TestFeedCacheHalfWrittenLastLine` (Review Focus 1): append half a JSON line, read, append the rest, read; the result equals `ReadSession` and no entry is lost or doubled.
  - `TestFeedCacheStoresNothingForAFeedReadWhole`: a session with a pulled conversation, and one with a compressed rollout: the result equals `ReadSession` and `cache.Len() == 0`.
  - `TestFeedCacheReturnsACopy`: mutating the returned slice does not change the next read.
- [ ] **Step 2: Run** `go test ./internal/sessionagent -run TestFeedCache` — expected: FAIL (undefined).
- [ ] **Step 3: Implement** per spec H1 steps 1–5 and the Reset table. State is swapped only after a full success. One mutex for the map; each session entry has its own lock held for the whole read, and a waiter gives up with `ctx.Err()` when its `ctx` ends.
- [ ] **Step 4: Run** `go test ./internal/sessionagent ./internal/sessionfeed` — expected: PASS.
- [ ] **Step 5: Run** `go test -race ./internal/sessionagent -run TestFeedCache` once — expected: PASS.
- [ ] **Step 6: Commit** `feat(sessionagent): feed cache reads only appended bytes (#4098)`.

### Task 2: FeedCache — bound, keep-warm, overlapping reads

**Weight:** mechanical. **Depends on:** Task 1.

**Files:**
- Modify: `internal/sessionagent/feedcache.go`, `internal/sessionagent/feedcache_test.go`

**Interfaces:**
- Consumes: Task 1's `FeedCache`.
- Produces:

```go
const FeedCacheMaxSessions = 8
const FeedCacheMaxBytes = 64 << 20
// KeepWarm reads on every held session, least recently warmed first, and
// stops before the next one when stop() is true. It never reads whole: an
// entry that would need it is dropped. It returns how many it read.
func (c *FeedCache) KeepWarm(ctx context.Context, d *db.DB, e harness.Env, stop func() bool) int
```

- [ ] **Step 1: Write the failing tests:**
  - `TestFeedCacheSessionBound`: nine sessions read in order → `Len() == 8`, the first one read is the one gone; reading session 1 again before the ninth keeps it and drops session 2.
  - `TestFeedCacheByteCap` (cap lowered through an unexported test field): least recently opened goes first; a feed larger than the cap alone is returned correctly and not held.
  - `TestFeedCacheDeletedSession`: a read that gets `db.ErrTerminalSessionNotFound` drops the entry.
  - `TestFeedCacheDropAll`.
  - `TestFeedCacheDropAllDuringARead` (`synctest`; Review Focus 3): `DropAll` is called while a `Read` is parked inside its parse (a test hook blocks it), and the same for a `KeepWarm` read; the read in flight returns its correct result, `Len() == 0` afterwards, and the next `Read` parses the whole file. The cache counts drops (an epoch) and a read stores its state only if no `DropAll` came since it began.
  - In `TestFeedCacheSessionBound`, also (`synctest`): a `Read` of session 1 is parked in its parse while eight other sessions are read, so session 1's entry is pushed out; when the parked read ends, `Len() == 8` still holds. The bound (sessions and bytes) is applied after every store, the stored entry included, so a read in flight never leaves the cache over it. An entry dropped for a deleted session and stored again by a read that was in flight is dropped by its next read or by the bound.
  - `TestFeedCacheKeepWarmReadsOn`: after appended bytes, `KeepWarm` parses exactly them, and the next `Read` parses zero; `KeepWarm` does not change which session is "least recently opened".
  - `TestFeedCacheKeepWarmFailureKeepsTheEntry`.
  - `TestFeedCacheKeepWarmDropsInsteadOfAWholeRead`: the file is replaced → after `KeepWarm` the entry is gone and zero bytes were parsed.
  - `TestFeedCacheKeepWarmStops`: `stop` true after the first session → returns 1.
  - `TestFeedCacheSecondReaderWaits` (`synctest`): a second `Read` of the same session blocks until the first ends and then parses zero bytes; a second reader whose `ctx` is cancelled returns `context.Canceled` and the entry is unchanged.
- [ ] **Step 2: Run** `go test ./internal/sessionagent -run TestFeedCache` — expected: the new ones FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./internal/sessionagent` — expected: PASS.
- [ ] **Step 5: Commit** `feat(sessionagent): feed cache bound and keep-warm (#4098)`.

### Task 3: The hub reads through the cache and keeps it warm

**Weight:** mechanical. **Depends on:** Task 2, Task 5.

**Files:**
- Modify: `internal/hub/slices/sources/session_chat.go` (`SessionChat` defaults near line 255, `Run`, `dropAll`)
- Create: `internal/hub/slices/sources/session_chat_cache_test.go`
- Modify: `internal/hub/slices/sources/session_chat_test.go` (`TestSessionChatTailThenFullParsesOnce` only, extended as below)

**Interfaces:**
- Consumes: `NewFeedCache`, `Read`, `KeepWarm`, `DropAll`.
- Produces: `ChatTiming.Warm time.Duration` (`StandardChatTiming.Warm = time.Minute`; zero = no keep-warm, so existing tests with their own `ChatTiming` are unaffected).

- [ ] **Step 1: Write the failing tests:**
  - `TestSessionChatDefaultFetchUsesTheFeedCache`: with `Fetch` nil and a real fixture session, two passes over an appended transcript parse each byte once.
  - `TestSessionChatSubagentFeedSkipsTheCache`: a watch with a `toolUseID` reads as today and leaves the cache empty.
  - Extend `TestSessionChatTailThenFullParsesOnce`: keep every assertion; add that behind the default `Fetch` the transcript bytes are parsed once across the tail pass and the full pass.
  - `TestSessionChatKeepWarmPublishesNothing` (injected `Now`, `Warm` one minute): after the watch ends and the clock passes a minute, appended bytes are parsed by the loop, `Items()` returns nothing, `OnChange` and `OnRead` are not called; before a minute passed nothing is parsed.
  - `TestSessionChatARequestStopsTheKeepWarmRound`: three sessions held; a watch opened during the first keep-warm read → the round reads one session, then the new feed is read.
  - `TestSessionChatUnlinkEmptiesTheCache` (Review Focus 3), three cases: `Active` turns false (a) during a keep-warm read with no watch open, (b) during an ordinary read for an open watch, (c) with no read in flight and no watch open while the cache holds a feed whose watch ended → in each the cache is empty afterwards. Case (c) fails if the cache is emptied only under `dropAll`'s existing `held` condition.
  - `TestSessionChatKeepWarmStopsWithTheSource`: `Run`'s `ctx` is cancelled → `Run` returns; a clock advance of several `Warm` periods after that parses nothing; a keep-warm read in flight at the cancel ends with the context and stores nothing.
  - A custom `Fetch` gets no cache and no keep-warm (assert the loop parses nothing).
- [ ] **Step 2: Run** `go test ./internal/hub/slices/sources -run 'TestSessionChat(DefaultFetch|SubagentFeed|KeepWarm|ARequestStops|UnlinkEmpties|TailThenFull)'` — expected: FAIL.
- [ ] **Step 3: Implement.** The default `Fetch` calls `cache.Read` for `toolUseID == ""` and `sessionagent.ReadSession` otherwise. `dropAll` empties the cache on every call, outside the `held` condition that guards `o.DropAll` (the cache outlives its watches, so "no watch open" does not mean "nothing held"); `o.DropAll` keeps its condition. The two paths that change together: every caller of `dropAll` (`Run` when not `Active`, `Items` when not `Active`, hub stop) empties the cache through it, and nothing else does except the cache's own bound and the deleted-session path. In `Run`, after `RunDue` and only when no run is due, call `KeepWarm` when `Now()` is at least `Warm` past the last round; `stop` reports a pending wake or a due run. The existing `Drop` option is unchanged.
- [ ] **Step 4: Run** `go test ./internal/hub/slices/sources` — expected: PASS, including every FEED-05 and serial-pass test untouched.
- [ ] **Step 5: Commit** `feat(hub): session chat reads through the feed cache (#4098)`.

### Task 4: A new feed is read next

**Weight:** hard. **Depends on:** Task 3.

**Files:**
- Modify: `internal/hub/slices/sources/session_chat.go` (`RunDue`, `takeDue`)
- Create: `internal/hub/slices/sources/session_chat_order_test.go`

- [ ] **Step 1: Write the failing tests:**
  - `TestSessionChatANewFeedIsReadFirst`: feeds 7 and 8 have payloads and are due; a watch for 9 opens before the pass → read order 9, 7, 8.
  - `TestSessionChatAFeedRequestedMidPassIsReadNext`: 7 and 8 due; the fetch of 7 opens a watch for 9 → order 7, 9, 8.
  - `TestSessionChatALateJoinerStopsWithTheDrop`: the fetch of 7 opens 9 and calls `dropAll` → one read.
  - `TestSessionChatALateJoinerStopsWithTheContext`: the fetch of 7 opens 9 and cancels `ctx` → one read, nothing stored.
  - `TestSessionChatALateJoinerIsReadOnce`: the joiner is not read again in the same pass and its tail-then-full sequence is the normal one on the next pass.
- [ ] **Step 2: Run** `go test ./internal/hub/slices/sources -run 'TestSessionChatA(NewFeed|FeedRequested|LateJoiner)'` — expected: FAIL.
- [ ] **Step 3: Implement** per spec H2: one read at a time, the same generation guard, `store` the only arbiter.
- [ ] **Step 4: Run** `go test ./internal/hub/slices/sources` — expected: PASS. If `TestSessionChatCadence` or `TestSessionChatKickStormBounded` needs its read count raised, raise it by exactly the late joiners with a comment; if any of the six serial-pass tests fails, stop and report.
- [ ] **Step 5: Commit** `feat(hub): a newly requested chat feed is read next (#4098)`.

### Task 6: The phone shows the tail at once, joined with the kept copy

**Weight:** hard. **Depends on:** none.

**Files:**
- Modify: `WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift` (`show` near line 908, `holdsKept`, `hasRecord`, `recheckKept`)
- Modify: `WatchtowerMobile/Tests/SessionChatWiringTests.swift` (the three tests named below), `WatchtowerMobile/Tests/MobileTestSupport.swift` (one new fixture), `WatchtowerMobile/Tests/ChatReadingPlacePhoneTests.swift` (one new test)

**Interfaces:**
- Produces: `nonisolated static func joined(kept: SessionChat, tail: SessionChat) -> SessionChat?` on `SessionChatViewModel`: nil on a gap or an empty tail; otherwise the tail record with `entries` = kept entries before the first index of the tail's first entry id, then the tail's entries.

- [ ] **Step 1: Change and add the tests:**
  - `testAPartialRecordKeepsTheFullerKeptCopyUntilTheFullChat` → `testAPartialRecordJoinsTheFullerKeptCopyUntilTheFullChat`: same fixtures; after the partial record: `keptAt == nil`, the entries are the kept ones before the overlap followed by the record's, the shared entry carries the record's text, the earlier line says loading; after the full chat: its entries, including the new one.
  - `testAHeldKeptCopyAgesOutToThePartialRecord` → `testAJoinedKeptCopyAgesOutToThePartialRecord`: before the age limit the view is joined; after the clock passes `KeptChats.maxAge` and the sleeper is released, the entries are the partial record's alone and `partial` is true.
  - `testAWipeReleasesTheHeldKeptCopy` → `testAWipeRemovesTheJoinedKeptHistory` (owner decision 1): the setup shows a joined view; after the wipe the view shows the record alone.
  - New `testAPartialRecordOverAGapShowsTheTailAlone` (fixture `sendPartialChatAfterAGap`: a tail whose first id is not in the kept copy).
  - New `testAJoinedViewStaysWithoutTheFullChat`: no full chat is sent; after further unrelated replica writes the joined entries are still shown.
  - New `testAKeptCopyReadAfterTheTailDoesNotJoin`: the record is on screen first; a later kept read changes nothing.
  - New unit tests of `joined(kept:tail:)`: overlap, gap, empty tail, the first id twice in the kept copy (the first index is used, no id appears twice in the result) (Review Focus 4).
  - New `ChatReadingPlacePhoneTests.testTheJoinedCopyThenTheFullChatKeepThePlace`.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER='SessionChatWiringTests|ChatReadingPlacePhoneTests'` — expected: the changed and new tests FAIL.
- [ ] **Step 3: Implement** per spec P1. `holdsKept` and `mayHold` go. The model keeps the borrowed copy's stamp so that the existing age timer and the wipe path can strip the borrowed entries; `scheduleKeptExpiry` for a plain kept copy is unchanged. The join opens no envelope.
- [ ] **Step 4: Run** the same command plus `make lint-swift` — expected: PASS; `testAKeptCopyOnScreenGoesWhenItAgesOut`, `testAWriteOfAnotherKindDoesNotOpenTheKeptEnvelopeAgain` and the other reading-place tests pass unchanged.
- [ ] **Step 5: Commit** `feat(mobile): a session chat shows its fresh tail at once (#4098)`.

### Task 8: ChatAnswerChase

**Weight:** hard. **Depends on:** none.

**Files:**
- Create: `WatchtowerMobile/Sources/App/Hubs/ChatAnswerChase.swift`, `WatchtowerMobile/Tests/ChatAnswerChaseTests.swift`

**Interfaces:**
- Produces:

```swift
@MainActor
final class ChatAnswerChase {
    static let offsets: [TimeInterval] = [0.3, 0.8, 1.3, 1.8, 2.3, 2.8, 3.3, 3.8]
    static let liveSocketSkipBefore: TimeInterval = 1.8
    /// pull throws; isRefusal says whether an error ends the series.
    init(pull: @escaping () async throws -> Void,
         socketLive: @escaping () -> Bool,
         isRefusal: @escaping (Error) -> Bool,
         sleep: @escaping (TimeInterval) async -> Void)
    func screenAppeared(_ route: SessionChatRoute)
    func requestSent(_ route: SessionChatRoute)
    func recordArrived(_ route: SessionChatRoute)
    func screenClosed(_ route: SessionChatRoute)
    func stop()               // app left the foreground, session stopped
    var isRunning: Bool { get }
}
```

- [ ] **Step 1: Write the failing tests** (injected `sleep` that records intervals and is released by the test):
  - `testEightPullsThenStops`: the sleeps sum to the offsets; eight pulls; `isRunning` false after.
  - `testASecondRequestRestartsNotDoubles`: `requestSent(B)` during A's series → never two pulls in flight, the schedule starts again from 0.3 s for B.
  - `testARepeatRequestStartsNothing`: `screenAppeared`, `requestSent`, `recordArrived`, `requestSent` again → no second series.
  - `testAnEarlyAttemptIsSkippedWithALiveSocket`, `testLateAttemptsPullOverALiveSocket`: `socketLive` true throughout → pulls only at 1.8 s and later, five in all.
  - `testStopsWhenTheRecordArrives`, `testStopsWhenTheChatCloses`, `testStopsWhenTheAppLeaves`, `testStopsWhenTheSessionStops`.
  - `testARefusedPullEndsTheSeries`, `testAFailedPullGoesOnToTheNextAttempt`.
  - `testAnotherChatsRecordDoesNotStopTheSeries` (Review Focus 5).
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=ChatAnswerChaseTests` — expected: FAIL (undefined).
- [ ] **Step 3: Implement** per spec P2. One `Task`; a pull is awaited before the next sleep is measured from the series start, so attempts never overlap.
  - Stale: as built, the attempts keep their times, the pull runs beside the loop (never two at once), and an attempt that falls inside a pull in flight is owed one more pull after it.
- [ ] **Step 4: Run** the same command plus `make lint-swift` — expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): pull series after a chat request (#4098)`.

### Task 9: HubSession wiring, relay only

**Weight:** mechanical. **Depends on:** Task 8, Task 6.

**Files:**
- Modify: `WatchtowerMobile/Sources/App/Hubs/HubSession.swift` (near `chatRequests` at line 619, the leave-foreground and stop paths), `HubSession+Chats.swift`, `WatchtowerMobile/Sources/Features/Workbench/SessionChatViewModel.swift` (`SessionChatRequester`: tell the series of appear, sent, record, close)
- Create: `WatchtowerMobile/Tests/ChatAnswerChaseWiringTests.swift`
- Before dispatch: the controller takes the `claim` on `HubSession.swift` and tells sessions #651 and #653 with `send_to_session` (which file, which lines, when it will be merged into the umbrella); the claim is released after the merge.

**Interfaces:**
- Consumes: Task 8's `ChatAnswerChase`; `HostedRelayTransport.pull(only: [.data])`.
- Produces: `SessionChatRequester.chase: ChatAnswerChase?` (nil on CloudKit and in previews).

- [ ] **Step 1: Write the failing tests:**
  - relay transport: a chat request that leaves the outbox as sent starts the series; a request still queued does not.
  - CloudKit transport: `chase == nil`, no pull.
  - `testTheGateStaysOpenDuringTheSeries`: `fetchesAwaitingRemote` is unchanged while a series pull is in flight and a buffered apply still runs.
  - leaving the foreground and stopping the session stop the series.
  - through the real `SessionChatRequester` and `SessionChatViewModel` (not the series alone): `testARecordThroughTheModelStopsTheSeries` (the replica delivers the chat's record → no further pull), `testClosingTheScreenStopsTheSeries` (`disappeared()` → no further pull), `testTheSixtySecondRepeatStartsNoSeries` (after the record arrived the requester's tick sends the repeat request and it leaves the outbox → zero pulls), `testAReopenedScreenStartsANewSeries` (close, open again, request sent → pulls again). Each fails if its one call from the requester or the model into the series is removed.
- [ ] **Step 2: Run** `make mobile-test MOBILE_FILTER=ChatAnswerChaseWiringTests` — expected: FAIL.
- [ ] **Step 3: Implement.** `socketLive` reads the relay connection's existing state for a socket with the data zone subscribed; add a read-only accessor in `WatchtowerKit` only if none exists. `isRefusal` is true for the transport's rate-limit and held-transport errors. The series never touches the outbox, `performFetch` or `applyBuffered`.
- [ ] **Step 4: Run** `make mobile-test MOBILE_FILTER='ChatAnswerChaseWiringTests|FetchCadenceWiringTests|SessionChatWiringTests'`, `make lint-swift`, and `make kit-test FILTER=HostedRelay` if the Kit was touched — expected: PASS.
- [ ] **Step 5: Commit** `feat(mobile): the relay session chases a chat answer (#4098)`.

### Task 10: Docs and inventory

**Weight:** mechanical. **Depends on:** Tasks 1–9.

**Files:**
- Modify: `docs/features/session-chat-feed.md`, `docs/features/go-hub.md`, `docs/features/live-link.md`, `docs/features/relay-client.md`, `docs/features/README.md` (summaries, if a summarised contract changed), `docs/inventory/session-feed.md`

- [ ] **Step 1: Update** as the spec's "Promises → tasks → tests" tail says: the cache and keep-warm (bound, what is never cached), new-feed order, the join on the phone, the pull series, the publisher's real debounce numbers. In the inventory: FEED-01 wording per owner decision 2; FEED-05 and FEED-06 entries with the renamed tests; a Changelog entry for each citing ask #3509 and ask #3521.
- [ ] **Step 2: Run** `go test ./docs/...` — expected: PASS.
- [ ] **Step 3: Commit** `docs: session open speed (#4098)`.

## Review (controller)

- Per task: after the implementer hands back, one Claude reviewer (`review-prosecutor`; for Swift tasks also `style-guardian`) and the `codex-review` agent run in parallel on that task's commit range, with this plan's task text, the spec and `docs/review/review-rules.md`. Findings of both are triaged together; a fix round goes to `implementer` (a local finding on sonnet, a design or contract finding on opus; the same finding failing two reviews in a row goes to opus). The task is `done` on the board only when both come back with nothing open.
- Whole branch, before the gate: the same pair on `origin/feature/session-speed..feature/session-speed-open`. The gate below starts only when this review has converged.

## Gate (controller, once, after the whole-branch review converged)

Read `.github/workflows/*.yml`, run every job's command locally (`make test`, `make test-swift`, `make lint-all`, `make mobile-test`, `go test ./cmd/... -timeout 20m`, `scripts/leak-check.sh`, the rest as found), then `git merge` into `feature/session-speed` and push it. No GitHub PR, never `main`. A job that cannot run locally is named in the finish report.
