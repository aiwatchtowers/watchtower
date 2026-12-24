# iPhone First Sync Screen Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** After linking, the iPhone shows what is loading, how much is left, and when it has slowed, stopped or ended with a gap.

**Architecture:** The hub's publisher counts the records of a first fill and knows when the fill is complete. The heartbeat copier sends both as `first_load` in the per-phone mailbox copy that exists today. The phone keeps the hint and a pending mark in `replica_meta`, compares them with its own `slice_records` rows, and draws one screen and one strip from the result.

**Tech Stack:** Go 1.26 (`internal/hub`), Swift 5.10 / SwiftUI / GRDB (`WatchtowerKit`, `WatchtowerMobile`, iOS 17+).

**Spec:** [docs/superpowers/specs/2026-12-24-phone-first-sync-design.md](../specs/2026-12-24-phone-first-sync-design.md) (approved, ask #3019)

## Global Constraints

- No Relay protocol change, no migration on either side.
- Copy is verbatim from the spec's "What the owner sees" table and the mockup `docs/design/mockups/phone-first-sync/index.html`. The tower's name replaces "Acme Mac".
- Percent is at most 99 until the end and never goes back. Slow = 30 s. A broken source holds `ready` 2 min. Copy retries: 5 s, 30 s, 2 min.
- `mailbox_heartbeat_at` and its rules do not change.
- Guard tests keep their assertions as the spec's "Guard tests" table says. A guard that must be weakened: stop and ask the owner.
- Tests never wait on real time: fake timer, `synctest`, `MutableClock`/`ManualTestClock`, injected `sleep`.
- Public repo: neutral samples only (`Acme Mac`, `example.com`).
- Swift files pass `swiftlint lint --strict` in their package; Go passes `make lint-diff`. No Go file outside `internal/hub`, no Desktop file changes.

## Decisions this plan adds to the spec

The spec was amended with items 1, 3 and 5 (its "Amendments from the plan"), so the two documents say the same.

1. **`ready` can arrive after the phone's last data page**, or over the live socket with no fetch running. So on a Relay link with the capability, the end always needs a successful fetch that **began after** the phone first saw `ready`. When only that is open and no fetch runs, the session starts it at once, whatever brought the hint. The same holds when a gap closes: the hint with no `missing` may come before the records of the repaired source.
2. **The hint can arrive before the mark** (the fetch that brings the keys may route the copy before `AppRoot.linked` runs). The hint is stored under its own key whether or not a mark exists; creating the mark drops a hint of another link. A hint still never creates a mark.
3. **The hint also carries `epoch`**, the key epoch the fill is sealed under. The hub reseals every record after a key rotation, so a row counts as received only when its own epoch is at least the epoch of the **first** hint of this link, which the mark keeps. Rows left from an earlier link do not count until the hub's new copy replaces them. A rotation in the middle of a load does not lower the number: the rows loaded since this link stay counted. Rows sealed under the same epoch are the hub's current records, so they count too.
   Shown "received" is the sum over the hint's kinds of `min(rows, expected)`: the zone can hold more rows than the hub counted, and "2,010 of 2,000" is not shown.
4. **A `missing` kind outside the three rows** gives the gap state with "Some data is not loaded yet. Acme Mac will keep trying." and no marked row.
5. **A changed transport or a rotated key starts the fill again:** the first has a new empty zone, the second reseals every record. `ready` is false from that moment, also before the next cycle.
6. **A row whose expected count is 0 or absent** stays loading until the end, then says "Nothing here yet".
7. **Strip and restart reuse the link cover:** both set `LinkingViewModel.phase = .linked`, so there is one place that presents the screen.
8. **Copy for states the mockup has no frame for** (the layout is that of the nearest frame):

| State | Text |
|---|---|
| Stopped with no percent (iCloud, older Mac, no count yet) | "Loading stopped. It will go on from here." with the same titles and buttons |
| Gap outside the three rows | "Some data is not loaded yet. Acme Mac will keep trying." |
| Strip in a gap | "Some data is not loaded yet", no percent |
| Strip with no percent | the label and the moving bar |

9. **A retry of the copy goes only to the phones that missed it.** A phone that is off costs the others nothing.

## Review Focus

- `ready` lands after the last data page, or over the socket: the phone must fetch once more by itself, not open a partial Inbox nor wait at 99% (T4 `testReadyAfterTheLastDataPageFetchesOnceMore`, `testReadyOverTheSocketStartsAFetch`).
- The copy is read before the link is recorded: the percent must still appear (T3 `testAHintBeforeTheMarkIsKept`).
- A re-link of a tower whose old rows are still on the phone: no number above the total, no instant 99% and no end on old data (T4 `testOldRowsNeverExceedTheTotal`, `testAFullOldReplicaStartsAtZero`; T7 `testReLinkWithAFullOldReplica`).
- The hub rotates its keys or changes its transport, and a phone links right after: `ready` must not stay true while records are written again (T1 `TestFirstLoad_KeyRotationStartsTheFillAgain`, `TestFirstLoad_TransportChangeStartsTheFillAgain`).
- A malformed or future `first_load`: the heartbeat stamp must still be taken (T3 `testAMalformedHintKeepsTheStamp`).

## Phases, lanes and gates

| Phase | Tasks | Lanes |
|---|---|---|
| A, hub and Kit | T1, T3, then T2 | T1 and T3 in parallel |
| B, phone | T4, then T5, then T6 | one lane (T5 and T6 share `LinkingViewModel`) |
| C, whole path | T7, T8 | in parallel |

- Umbrella branch: `wt/session-10-3`. Each task has its own worktree and branch from it; the controller merges with `git merge`. No GitHub PR per task.
- Each task runs only the checks it names. Every job of `.github/workflows/*.yml` runs once by its own command, plus `make mobile-test`, before the single PR into `main`. A job that cannot run locally is named in the report.
- Each task's review runs beside `codex-review` on the same range.

## File map

| File | Role |
|---|---|
| `internal/hub/slices/first_load.go` (new) | fill state: count, through, missing, ready; snapshot |
| `internal/hub/slices/publisher.go` | order of a newly linked cycle; feeds the fill state |
| `internal/hub/state/slices.go` | `SliceCounts` |
| `internal/hub/wire/payloads.go` | `FirstLoad`, `HeartbeatStamp.FirstLoad`, capability |
| `internal/hub/heartbeat_copier.go`, `actions/heartbeat_copy.go`, `runtime.go` | extra copies, retries, per-phone payload |
| `WatchtowerKit/…/Replica/FirstLoadStore.swift` (new) | hint, mark, received counts |
| `WatchtowerKit/…/Relay/RelayFeed.swift`, `HeartbeatPayload.swift` | read the hint; capability |
| `WatchtowerMobile/Sources/Features/FirstLoad/FirstLoadProgress.swift` (new) | pure rules: sections, percent, rows, end |
| `WatchtowerMobile/Sources/App/Hubs/HubSession+FirstLoad.swift` (new) | live state of one tower |
| `WatchtowerMobile/Sources/Features/FirstLoad/FirstLoadView.swift`, `FirstLoadStrip.swift` (new) | screen, strip |

---

### Task 1: Publisher counts the first fill and knows when it is ready

**Depends on:** none. **Weight:** hard. **Promises:** 1, 2.

**Files:**
- Create: `internal/hub/slices/first_load.go`, `internal/hub/slices/first_load_test.go`
- Modify: `internal/hub/slices/publisher.go` (`Config`, `Cycle` 882–1027), `internal/hub/state/slices.go`; test beside the state package's slice tests

**Interfaces:**
- Produces:

```go
// slices
type FirstLoad struct {
	Epoch   uint32       // the store's latest epoch when the snapshot was taken
	Kinds   map[Kind]int // nil = no count
	Ready   bool
	Missing []Kind // in publishOrder; nil = none
}
func (p *Publisher) FirstLoad() (FirstLoad, error) // any goroutine; reads slice_state when ready or for the urgent kinds
// Config gains: called under cycleMu when the count is taken, Ready turns true or Missing changes; must not block nor call back.
OnFirstLoad func()

// state: rows of slice_state per kind.
func (s *Store) SliceCounts() (map[string]int, error)
```

**Rules:**
- A newly linked cycle orders its kinds: `UrgentKinds`, `KindHeartbeat`, then the count pass, then the rest in `publishOrder`. The order holds on every newly linked cycle; the count pass runs once per fill.
- The count pass calls `Items` of each source of each remaining kind and keeps only `len`. A failed read leaves the whole kind out, is logged with its class, and adds nothing to `CycleReport` (the publish that follows reports it). `ctx` done stops the pass. No count then.
- Fill state fields live under `p.mu`: `startedAt` (`p.mono()` of the first linked cycle), `counted`, `through map[Kind]bool`, `failed map[Kind]bool`, `missing`, `ready`, `transport`, `epoch`, `refill`. Writer: `Cycle` only.
- After each kind: no error and not in `rep.Failed` → `through`. A skipped record does not count as a failure. An own failure → `failed`. A deferred kind (spacing) keeps what it had.
- At the end of a cycle that was not paused, aborted or stopped (`rep.Aborted`, `rep.Stop`): ready when every kind of `sourceKinds()` is through, or when 2 min have passed and each kind not through is in `failed`; those kinds become `missing`. After ready, `missing` only shrinks.
- `const firstLoadHold = 2 * time.Minute`.
- A cycle with no phone linked, or `transportKind()` different from the fill's, resets the state. A new epoch (seen where `publishKind` calls `trackEpoch`) resets it too, and sets `refill` when the fill was ready before. The 2 min start again. `errEpochMoved` ends a cycle as today; no kind is marked through by it.
- Snapshot: it reads the store's latest epoch first. When that differs from the fill's epoch, `Ready` is false, whatever the fields say: a hint asked for between the rotation and the next cycle is right too.
- Snapshot counts: ready, or a refill after a rotation → `Kinds` from `SliceCounts` limited to `sourceKinds()` (a rotation keeps the rows of `slice_state` and only empties their hashes); counted and not ready → counted kinds, plus urgent kinds and heartbeat from `SliceCounts`; else nil.

- [ ] **Step 1: Write the failing tests** in `first_load_test.go`, on the fakes of `partial_cycle_test.go` and `keep_test.go`, with a fake clock:

| Test | Asserts |
|---|---|
| `TestFirstLoad_OrderOfANewlyLinkedCycle` | saves in order: `device_grant`, `heartbeat`, then the rest; `OnFirstLoad` runs after the heartbeat save and before the first save of the rest; the snapshot there has `Kinds["workbench"] == 3`, `Kinds[KindDeviceGrant] == 1`, `Ready == false` |
| `TestFirstLoad_CountsOncePerFill` | the first newly linked cycle has one failed kind; the second one reads each source once |
| `TestFirstLoad_FailedSourceIsLeftOutOfTheCount` | the kind is absent from `Kinds`, the others are there, `rep.Failed` holds it once |
| `TestFirstLoad_ReadyWhenEveryKindWentThrough` | `Ready`, `Missing == nil`, `Kinds` equals `SliceCounts`; the next cycle does not call `OnFirstLoad` |
| `TestFirstLoad_RefusedRecordDoesNotHold` | one record `ErrRecordTooLarge` → `Ready` after the first cycle |
| `TestFirstLoad_OwnFailureHoldsTwoMinutes` | subtests: source error, `Item.Keep`, save error of one kind. Not ready at 1m59s; at 2m ready with `Missing == []Kind{k}`; after the kind goes through `Missing == nil` and `OnFirstLoad` ran again |
| `TestFirstLoad_CycleWideHoldsWithoutLimit` | subtests: `ErrHubQuota`, pause, moved epoch. Not ready after 10 min; ready after the first clean cycle |
| `TestFirstLoad_RestartStartsNotReady` | a new publisher over the same store: `Ready == false`, `Kinds == nil`; ready after one full cycle |
| `TestFirstLoad_UnlinkedCycleClears` | ready → no phone → `Ready == false`; the next link counts again |
| `TestFirstLoad_TransportChangeStartsTheFillAgain` | ready → another transport kind → not ready until a full cycle on it |
| `TestFirstLoad_KeyRotationStartsTheFillAgain` | ready → rotate: the snapshot before any cycle has the new epoch, `Ready == false`, `Kinds` equal to `SliceCounts`; a cycle with one failed kind stays not ready; a full cycle → ready, `OnFirstLoad` ran |
| `TestFirstLoad_RotationInsideTheFill` | rotate while a kind is sealed: not ready at that cycle's end; ready after the next full one |
| `TestSliceCounts` (state) | rows `digest-1`, `digest-2-x`, `digest_topic-1`, `heartbeat` → `{"digest": 2, "digest_topic": 1, "heartbeat": 1}`, and each equals `len(SliceHashes(kind))`; empty table → empty map |
| `TestAllKindsHaveNoHyphen` (slices) | no kind of `AllKinds` contains `-` |

- [ ] **Step 2: See them fail.** `go test ./internal/hub/slices ./internal/hub/state -run 'FirstLoad|SliceCounts'` → build error on the missing names.
- [ ] **Step 3: Implement** `first_load.go`, the cycle order and `SliceCounts` (`slice_state` has no kind column: the kind is `record_name` up to its first `-`, or the whole name for the bare `heartbeat`, as in `SliceHashes`; group by that in SQL).
- [ ] **Step 4: Run** `go test ./internal/hub/slices ./internal/hub/state ./internal/hub`, once `go test -race ./internal/hub/slices -run FirstLoad`, then `make lint-diff`. All pass. A test that counts source reads in a newly linked cycle may expect one more read; no other expectation changes.
- [ ] **Step 5: Commit** `feat(hub): count the first fill and know when it is complete (#3549)`

### Task 2: The heartbeat copy carries the hint

**Depends on:** Task 1, Task 3 (the shared fixture). **Weight:** hard. **Promise:** 3.

**Files:**
- Modify: `internal/hub/wire/payloads.go`, `internal/hub/slices/heartbeat.go`, `internal/hub/actions/heartbeat_copy.go`, `internal/hub/heartbeat_copier.go`, `internal/hub/runtime.go` (where `HeartbeatFacts` is built, and ~460)
- Test: the existing tests beside each; `internal/hub/wire/contract_test.go`

**Interfaces:**
- Consumes: `(*slices.Publisher).FirstLoad`, `slices.Config.OnFirstLoad`; Task 3's `wire.HeartbeatCapabilities.FirstLoad`, `wire.FirstLoadOn` and fixture `WatchtowerKit/Tests/Fixtures/link/first_load_stamp.json`.
- Produces:

```go
// wire
type FirstLoad struct {
	Link    string         `json:"link"`
	Epoch   uint32         `json:"epoch"`
	Ready   bool           `json:"ready"`
	Kinds   map[string]int `json:"kinds,omitempty"`
	Missing []string       `json:"missing,omitempty"`
}
// HeartbeatStamp gains: FirstLoad *FirstLoad `json:"first_load,omitempty"`

// slices.HeartbeatFacts gains: FirstLoad bool (true → capability "on"); the runtime always sets it.

// actions: hint nil = no first_load; its Link is ignored, each mailbox gets its own b.link.
// only nil = every phone, else these device ids. Skipped = its epoch is not confirmed.
type HeartbeatCopyResult struct {
	Written         int
	Skipped, Failed []string // device ids
	NoHint          bool     // the hint could not be read: every phone got the bare stamp
}
func (p *Processor) CopyHeartbeat(ctx context.Context, at time.Time, hint *wire.FirstLoad, only []string) (HeartbeatCopyResult, error)

// hub
func NewHeartbeatCopier(copyStamp func(ctx context.Context, at time.Time, only []string) (actions.HeartbeatCopyResult, error)) *HeartbeatCopier
func (c *HeartbeatCopier) Refresh() // one more copy with the last saved stamp; nothing when none is saved; never blocks
var heartbeatCopyRetries = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}
```

**Rules:**
- The copier keeps `saved` (newest stamp given to `Notify`) and gets a timer field `after func(time.Duration) (<-chan time.Time, func())`, swapped by tests.
- A copy with failed or skipped phones is retried on the schedule, for those phones only. A copy that failed as a whole (an error and no phone named), or with `NoHint`, is retried for all phones, also when some are named. A phone unlinked during the wait is not in `mailboxes()` and drops out. A new `Notify` or `Refresh` during a wait copies to every phone at once and starts the schedule again. After the third retry it waits for the next notify. Only failures are logged, once per streak, as today.
- `onSavedWith` also calls `refresh` for a saved, changed `KindDeviceGrant`. `pc.OnFirstLoad = copier.Refresh`.
- `copyHeartbeat` takes the snapshot when the copy runs, not when it was asked for. If `FirstLoad()` fails, the stamp goes with no hint, `NoHint` is set and the error is returned, so the copy is retried for every phone.
- With no mailbox link nonce the hint is left out for that phone.

- [ ] **Step 1: Write the failing tests:**

| Test (file) | Asserts |
|---|---|
| `TestFirstLoadStamp_MatchesTheSharedFixture` (`contract_test.go`) | the marshalled stamp equals the fixture; a nil hint gives exactly `{"updated_at":…}` |
| `TestHeartbeatCapabilities_FirstLoad` (`heartbeat_capabilities_test.go`) | `first_load: "on"` with the fact, absent without; the exact capability sets there get the field |
| `TestCopyHeartbeat_HintCarriesEachPhonesLink` (`actions`) | two phones: each opened payload has its own link nonce and the same kinds |
| `TestCopyHeartbeat_CountsASkippedPhone` | unconfirmed epoch → its id in `Skipped`, `Failed` empty |
| `TestCopyHeartbeat_OnlyTheNamedPhones` | two phones, `only` one → one save, in that phone's mailbox |
| `TestHeartbeatCopy_RefreshCarriesTheLastSavedStamp` (copier) | `Notify(t1)`, `Refresh()` → two copies, both `t1` |
| `TestHeartbeatCopy_RefreshWithNothingSavedCopiesNothing` | no copy; the first `Notify` copies |
| `TestHeartbeatCopy_RetriesOnTheSchedule` | subtests failed, skipped: waits 5 s, 30 s, 2 min, then none; a success stops them; a `Notify` during a wait copies at once and the next failure waits 5 s |
| `TestHeartbeatCopy_RetryGoesOnlyToThePhoneThatMissedIt` | A written, B skipped → the retries name B only; a new `Notify` names nobody (all) |
| `TestHeartbeatCopy_NoHintIsRetriedForEveryPhone` | A written with no hint, B skipped, `NoHint` → the retry names nobody (all) |
| `TestHeartbeatCopy_StopDuringARetryWait` | cancel → `Run` returns, no copy, no log line |
| `TestRuntime_FirstFillCopiesTheCountThenReady` (`heartbeat_copy_runtime_test.go`) | empty hub, a phone links: a copy with `kinds` and `ready:false`, then one with `ready:true` |
| `TestRuntime_HeartbeatSaveFailedSendsNoHint` | heartbeat save refused in the first fill → no copy until it is saved, then a copy with the count |
| `TestRuntime_LinkRightAfterARotationIsNotReady` | A and B linked and ready, A unlinked (rotation), C links: C's first hint has the new epoch and `ready:false`; `ready:true` only after every record is saved under the new epoch |
| `TestRuntime_SecondPhoneGetsTheHintAtOnce` | saved `device_grant` → a copy to the second phone with its nonce and `ready:true` |

- [ ] **Step 2: See them fail.** `go test ./internal/hub/... -run 'FirstLoad|CopyHeartbeat|HeartbeatCopy|Runtime_'` → build errors.
- [ ] **Step 3: Implement.** Existing copier and copy tests change only their calls. `LogsOncePerFailureStreak` and `DataSavedCopyFailedKeepsDataTruth` get the fake timer. `UnchangedHeartbeatDoesNotCopy` stays as it is.
- [ ] **Step 4: Run** `go test ./internal/hub/...`, `go test ./cmd/... -run 'Hub|Heartbeat' -timeout 20m`, once `go test -race ./internal/hub -run 'HeartbeatCopy|Runtime_'`, then `make lint-diff`. All pass.
- [ ] **Step 5: Commit** `feat(hub): send the first-load hint with the heartbeat copy (#3549)`

### Task 3: The Kit keeps the hint and the mark

**Depends on:** none. **Weight:** hard. **Promise:** 4.

**Files:**
- Create: `WatchtowerKit/Sources/WatchtowerSync/Replica/FirstLoadStore.swift`, `WatchtowerKit/Tests/WatchtowerSyncTests/FirstLoadStoreTests.swift`, `WatchtowerKit/Tests/Fixtures/link/first_load_stamp.json`
- Modify: `Relay/HeartbeatPayload.swift`, `Relay/RelayFeed.swift` (295, 401–406), `Replica/ReplicaStore.swift` (`HeartbeatStamp`, 1161; meta helpers lose `private` where the extension needs them)
- Modify: `internal/hub/wire/payloads.go` (the capability field only: the shared contract fixture is checked by Go and Swift, so both sides change in one task)
- Test: `HeartbeatPayloadTests`, `HubContractFixtureTests`, `RelayFeedTests`, `hub_contract_cases.json`, `internal/hub/wire/contract_test.go`

**Fixture** (`first_load_stamp.json`): `{"updated_at":"2026-12-24T10:00:00Z","first_load":{"link":"bGluay1ub25jZQ","epoch":3,"ready":true,"kinds":{"inbox_card":240,"workbench":3},"missing":["calendar_event"]}}`. If `wire.Time` prints another fraction format, use the hub's.

**Interfaces:**
- Produces:

```swift
public struct FirstLoadHint: Codable, Equatable, Sendable {
    public let link: String
    public let epoch: UInt32
    public let ready: Bool
    public let kinds: [String: Int]?
    public let missing: [String]?
}
public struct FirstLoadMark: Codable, Equatable, Sendable {
    public let link: String
    public var sinceEpoch: UInt32? // of the first hint of this link; nil = none yet
    public var percent: Int      // highest shown, 0...99
    public var openedEarly: Bool // Open now
}
extension ReplicaStore {
    public func beginFirstLoad(link: String) throws
    public func firstLoadMark() throws -> FirstLoadMark?
    public func raiseFirstLoadPercent(_ percent: Int, link: String) throws
    public func noteFirstLoadOpenedEarly(link: String) throws
    public func endFirstLoad() throws
    public func firstLoadHint(link: String) throws -> FirstLoadHint? // nil for another link
    func noteFirstLoadHint(_ hint: FirstLoadHint) throws
    public func sliceCounts(sinceEpoch: UInt32) throws -> [String: Int] // rows with epoch >= sinceEpoch; 0 = all
}
// HeartbeatCapabilities gains: public let firstLoad: String?  and  public var firstLoadOn: Bool
```

```go
// wire.HeartbeatCapabilities gains: FirstLoad string `json:"first_load,omitempty"`
const FirstLoadOn = "on"
```

**Rules:**
- `replica_meta` keys `first_load_mark` and `first_load_hint`, JSON values. Each method is one write transaction that reads and writes.
- `sinceEpoch` is set once: by the first accepted hint after the mark, or by `beginFirstLoad` from a stored hint of the same link. A later hint never changes it.
- `beginFirstLoad`: the same link keeps the mark as it is; another link replaces it and deletes a hint whose link differs.
- `raise…` and `noteFirstLoadOpenedEarly` do nothing with no mark or another link. `raise…` clamps to 0...99 and never lowers.
- `noteFirstLoadHint`: with a mark, a hint of another link is ignored. For the same link: a lower epoch is ignored; a higher epoch replaces the stored hint whole, `ready` and `kinds` included. With the same epoch: when the stored one is `ready`, a not-ready one is ignored whole. Otherwise the later read wins; a hint without `kinds` keeps the stored `kinds`. An equal value writes nothing. No kind version is bumped.
- The two readers call it apart from `noteMailboxHeartbeat`, each with its own error handling, so neither stops the other.
- `HeartbeatStamp` decodes `first_load` leniently: a malformed one is nil and the stamp stays.

- [ ] **Step 1: Write the failing tests** in `FirstLoadStoreTests` (`…Feed` ones in `RelayFeedTests`):

| Test | Asserts |
|---|---|
| `testTheSharedFixtureDecodes` | link, `epoch == 3`, ready, `kinds["inbox_card"] == 240`, `missing == ["calendar_event"]` |
| `testAMalformedHintKeepsTheStamp` | `"first_load": 7` → `updatedAt` read, hint nil |
| `testAHintBeforeTheMarkIsKept` | note(A), begin(A) → `firstLoadHint(link: A)` set; no mark exists before `begin` |
| `testAForeignHintIsIgnored` | begin(B), note(A) → nil; note(A), begin(B) → nil |
| `testReadyIsFinalForItsLinkAndEpoch` | ready with `missing`, then not-ready without it → the first stays; then ready with no `missing` → `missing` nil |
| `testAHigherEpochReplacesReady` | ready at 3, then not ready at 4 → not ready, epoch 4; then ready at 3 → ignored |
| `testSinceEpochIsTheFirstHints` | begin, hint 3, hint 4 → 3; note(3) before begin → 3; begin with no hint → nil |
| `testACountOnlyInAnEarlierCopyIsKept` | kinds, then a not-ready copy with none → kinds stay |
| `testNothingCreatesAMark` | after `endFirstLoad`: raise, openedEarly and note leave `firstLoadMark()` nil |
| `testPercentNeverGoesBackAndStopsAt99` | raise 62, 40, 100 → 62, 62, 99 |
| `testAReLinkReplacesTheMark` | begin(A), raise 62, begin(B) → percent 0, `openedEarly` false |
| `testTheMarkSurvivesReopening` | a store over the same file reads the same mark and hint |
| `testSliceCountsByKind` | 2 workbench rows at epoch 3 and 1 inbox_card at 2 → since 0: both kinds; since 3: only `workbench: 2` |
| `testFeedTakesAHintWithAnEqualStamp` (peek and route) | stamp unchanged, hint stored |
| `testFeedTakesAHintWithAStampAheadOfTheClock` | stamp refused, hint stored |

- [ ] **Step 2: See them fail.** `make kit-test FILTER='FirstLoadStoreTests|RelayFeedTests|HeartbeatPayloadTests|HubContractFixtureTests'` → compile error.
- [ ] **Step 3: Implement.** Add a case `first_load_on` to `hub_contract_cases.json` (no existing case changes) and its name to the exact lists in `HubContractFixtureTests` and `TestHubContractFixture_RecordingSwitch`; the Go one also asserts `hb.Capabilities.FirstLoad == wire.FirstLoadOn`.
- [ ] **Step 4: Run** the same filter plus `ReplicaStoreHeartbeatTests|TransportStoreTests`, `go test ./internal/hub/wire` (it reads the shared fixture), `make lint-diff`, and `swiftlint lint --strict` in `WatchtowerKit`. All pass.
- [ ] **Step 5: Commit** `feat(kit): keep the first-load hint and mark in the replica (#3549)`

### Task 4: Phone state of a first load

**Depends on:** Task 3. **Weight:** hard. **Promises:** 5, 6, 7.

**Files:**
- Create: `WatchtowerMobile/Sources/Features/FirstLoad/FirstLoadProgress.swift`, `WatchtowerMobile/Sources/App/Hubs/HubSession+FirstLoad.swift`, `WatchtowerMobile/Sources/App/NetworkPath.swift`, `Tests/FirstLoadProgressTests.swift`, `Tests/HubSessionFirstLoadTests.swift`
- Modify: `App/Hubs/HubSession.swift` (init, `performFetch`, `applyBuffered`, `setActive`), `HubSession+LoadProgress.swift`, `HubSession+Wake.swift` (`applyPulledPage`), `App/AppRoot.swift` (`linked`, `markRemovedByMac`)
- `make mobile-gen` after adding files, if `project.yml` lists them

**Interfaces:**
- Consumes: Task 3's store API, `HeartbeatCapabilities.firstLoadOn`.
- Produces:

```swift
enum FirstLoadSection: CaseIterable { case workbenches, inbox, calendar
    var title: String { get }        // "Workbenches and sessions", "Inbox", "Calendar and recordings"
    var kinds: Set<SliceKind> { get }
}
enum FirstLoadRowState: Equatable { case loading, done, empty, missing }
struct FirstLoadRow: Equatable { let section: FirstLoadSection; let state: FirstLoadRowState }
enum FirstLoadPhase: Equatable { case loading, slow, stopped(offline: Bool), gap }
struct FirstLoadProgress: Equatable {   // nil on the session = no first load pending
    var phase: FirstLoadPhase
    var received: Int
    var total: Int?     // nil = no count: moving bar, no numbers
    var percent: Int?   // nil with total nil
    var rows: [FirstLoadRow]
    var openedEarly: Bool
}
enum FirstLoadRules { // pure
    static func received(counts: [String: Int], hint: FirstLoadHint?) -> (received: Int, total: Int?)
    static func percent(received: Int, total: Int?, highest: Int) -> Int?
    static func rows(counts: [String: Int], hint: FirstLoadHint?, settled: Set<FirstLoadSection>, ended: Bool, inboxOff: Bool) -> [FirstLoadRow]
    static func hasEnded(_ input: FirstLoadEndInput) -> Bool
}
// fetchedSinceMark / fetchedSinceReady: a successful fetch that began after that moment, and the last fetch did not fail
struct FirstLoadEndInput { var onRelay, fetchedSinceMark, loadComplete, heartbeatHere, capabilityOn, fetchedSinceReady: Bool; var hint: FirstLoadHint? }
protocol NetworkPathReading: Sendable { var isOffline: Bool { get }; func onChange(_ body: @escaping @Sendable () -> Void) }

// HubSession (main actor)
var firstLoad: FirstLoadProgress? { get }
func beginFirstLoad(link: String) throws
func openFirstLoadEarly()       // sets the flag
func finishFirstLoad()          // Open Inbox: removes the mark
func retryFirstLoad() async     // one fetch
```

**Sections:** workbenches = `workbench, workbench_target, workbench_comment, terminal_session, owner_ask, session_report, session_timeline, session_chat, permission_request, ask_alert, watchman_session, orchestrator_feed, orchestrator_setup`; inbox = `inbox_folder, inbox_card, inbox_brief_day`; calendar = `calendar_event, meeting_transcript, recording_job`.

**Rules:**
- `hasEnded`: `fetchedSinceMark && loadComplete && heartbeatHere`, then: not on Relay → true; no capability → true; else `hint?.ready == true && fetchedSinceReady`. The counts take no part in the end.
- "Ready first seen" is the moment a ready hint with this epoch **and this `missing` list** was first seen; a changed list is a new moment.
- The session numbers its fetches. A fetch running when the mark is made, or when `ready` is first seen, does not count. After a restart, the first successful fetch of the new session counts for both. A hint of a higher epoch clears "ready seen".
- When `fetchedSinceReady` is the only condition open, no fetch runs and the last one did not fail, `refreshFirstLoad()` starts one fetch, once per such moment. If that fetch fails the state is Stopped, and the normal retry or Try again goes on.
- Counts are `sliceCounts(sinceEpoch: mark.sinceEpoch ?? 0)`.
- The state is worked out in one function, `refreshFirstLoad()`, on the main actor. Callers: the end of `applyPulledPage`, `applyBuffered`, `performFetch` (success and failure), `peekMailboxHeartbeat`, `setActive(true)`, the slow timer, the network path, `beginFirstLoad`. Last call wins; each call reads the store again. With no mark it returns after one meta read.
- `settled` (rows with no count) is in memory: after a page that brought new rows, a section with rows that got none is settled; a section that got some is not.
- Slow: the timer uses the session's `sleep`, starts again at each movement (`noteLoadProgress`, new applied rows) and runs only while loading in the foreground.
- Stopped: `lastFetchError != nil` with no fetch running. A new fetch clears it at once.
- End with no `missing` → `endFirstLoad()`, `firstLoad = nil`. End with `missing` → phase `.gap`, the mark stays. A later ready hint with no `missing` starts one more fetch; the state stays `.gap` until that fetch succeeds, then the mark goes. If it fails the state is still `.gap` and the normal retry goes on.
- `AppRoot.linked` calls `session.beginFirstLoad(link: record.nonce)` after `registry.upsert` and before `setLinkedDevice`. A failed write is logged and the link goes on with no screen. `markRemovedByMac` removes the mark; an unlink from the phone deletes the replica with it.
- `NWPathMonitor` starts only while a mark exists.

- [ ] **Step 1: Write the failing tests.** `FirstLoadProgressTests`:

| Test | Asserts |
|---|---|
| `testEndRules` | a table over every row of the spec's end table, plus: no heartbeat, failed fetch, pages left, hint not ready, no hint yet, no fetch since the mark, ready with no fetch since it → false; the same with `fetchedSinceReady` → true |
| `testPercent` | 1240/2000 → 62; 2000/2000 → 99; total grows to 4000 with highest 62 → 62; total nil or 0 → nil |
| `testOldRowsNeverExceedTheTotal` | counts `workbench: 10, usage: 1`, hint `workbench: 3, inbox_card: 7` → received 3 of 10 |
| `testRowsWithACount` / `testRowsWithoutACount` | done at the expected count; expected 0 stays loading; settled is done and goes back to loading |
| `testRowsAtTheEnd` | data → done; none → empty; a kind in `missing` → missing, with or without data |
| `testNoInboxRowUnderThePolicy` | two rows |

`HubSessionFirstLoadTests` (bed of `HubSessionLoadProgressTests`):

| Test | Asserts |
|---|---|
| `testPagesMoveTheNumbers` | two gated pages: `received` grows during the pull |
| `testReadyAfterTheLastDataPageFetchesOnceMore` | records written after the last page and before `ready`: one extra fetch, then the end with all rows |
| `testReadyOverTheSocketStartsAFetch` | no fetch running, rows short of the total, `ready` through `applyBuffered`: exactly one fetch starts with no clock advance, then the end |
| `testTheExtraFetchFails` | `.stopped`, no second automatic start from `refreshFirstLoad`; `retryFirstLoad` → the end |
| `testAFullOldReplicaStartsAtZero` | every expected kind has all its rows at epoch 2, hint at epoch 3: received 0, percent 0, not over with `ready:false`; a page at epoch 3 moves the number |
| `testOverICloudAnOldReplicaIsNotTheEnd` | old rows and an old heartbeat, no fetch since the mark → not over; one successful fetch → over |
| `testRestartKeepsThePercentAndTheFlag` | a new session over the same files: the same percent and `openedEarly`, before any fetch |
| `testAZoneReadAgainKeepsThePercent` | token expired mid-load → percent not lower, load ends |
| `testSlowAfter30SecondsAndBack` | 29 s loading; 30 s slow; a page → loading; an attachment also restarts the count |
| `testStoppedAndRetry` | failed fetch: `.stopped(offline: false)`; path offline → `true`; `retryFirstLoad` → loading, goes on from the same number |
| `testRelayRefusalIsNotTheEnd` | hint not ready, fetches succeed for 10 min → never ends, `openFirstLoadEarly` works |
| `testBackgroundStopsTheTimer` | inactive 5 min → not slow; active → loading |
| `testGapWaitsAndClears` | ready with `missing` → `.gap`; a ready hint with none → still `.gap` and exactly one fetch starts; that fetch brings the repaired kind's rows → nil. With that fetch failed: `.gap`, then nil after the next successful one |
| `testARotationMidLoadKeepsTheNumbers` | 1,240 of 2,000 at epoch 3, then a not-ready hint at epoch 4 with the same counts → still 1,240 and 62%; rows sealed again at 4 are not counted twice |
| `testAnUnlinkRemovesTheMark` | `markRemovedByMac` → nil; a late hint leaves it nil |
| `testLinkedWritesTheMarkBeforeTheDevice` (`AppRootWiringTests`) | the mark has the record's nonce |

- [ ] **Step 2: See them fail.** `make mobile-test MOBILE_FILTER=FirstLoadProgressTests` → compile error.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test` for `FirstLoadProgressTests`, `HubSessionFirstLoadTests`, `HubSessionLoadProgressTests`, `ReplicaFreshnessTests`, `AppRootWiringTests`, `AppRootRelinkTests`, `RelayLinkingE2ETests`, and `swiftlint lint --strict` in `WatchtowerMobile`. All pass.
- [ ] **Step 5: Commit** `feat(ios): track the first load of a linked tower (#3549)`

### Task 5: The screen

**Depends on:** Task 4. **Weight:** hard. **Promises:** 8, 9, 10, 11.

**Files:**
- Create: `WatchtowerMobile/Sources/Features/FirstLoad/FirstLoadView.swift`, `Sources/App/IdleTimer.swift`, `Tests/FirstLoadViewTests.swift`
- Modify: `Features/Onboarding/WelcomeView.swift:25`, `LinkedView.swift` (remove `LinkedView`; `LinkFailureView` and the layout stay), `LinkingViewModel.swift` (259, 978, 1823, `finish`), `App/AppRoot.swift` (launch), `Tests/ScreenshotTourTests.swift:1908` (shot "34" draws `FirstLoadContent`)

**Interfaces:**
- Consumes: `HubSession.firstLoad` and its four functions.
- Produces:

```swift
struct FirstLoadView: View { let macName: String; let hubID: String? }     // wiring
struct FirstLoadContent: View {                                              // drawing only; the shots use it
    let macName: String; let progress: FirstLoadProgress?
    let retry: () -> Void; let openNow: () -> Void; let openInbox: () -> Void
}
@MainActor protocol IdleTimerControlling: AnyObject { var isIdleTimerDisabled: Bool { get set } } // UIApplication conforms
// LinkingViewModel
private(set) var linkedHubID: String?                       // set with each `.linked`
func showFirstLoad(hubID: String, macName: String)          // phase `.linked`, only from `.idle`
```

**Rules:**
- On appear: `host.requestNotificationPermission()` once per link. It is not asked when the screen is reopened from the strip or after a restart. `finish()` keeps its body; a second request shows nothing in iOS.
- `firstLoad` nil on appear (nothing to load): "Linked to …" for 1 s (injected `sleep`), then `finish()`. `firstLoad` turning nil later: `finish()` at once.
- **Open now** = `openFirstLoadEarly()` + `finish()`. **Open Inbox** = `finishFirstLoad()` + `finish()`.
- Launch: when the active tower has a mark with `openedEarly == false` and the phase is `.idle`, `AppRoot` calls `showFirstLoad`. A scan already in progress wins.
- The idle timer is off only while the screen is visible, the scene is active, and the phase is loading or slow. Every other state and `onDisappear` set it back to `false`.
- Numbers use the locale's grouping. The bar has an accessibility value "62%"; with no count, "Loading". Each row's state is in its label, not only in color. Styles are `ProminentActionStyle` and `SecondaryActionStyle`; at accessibility sizes the content scrolls.

- [ ] **Step 1: Write the failing tests** (hosted as in `InboxTabHostedTests`; texts are the spec's):

| Test | Asserts |
|---|---|
| `testLoadingTexts` | "Linked to Acme Mac", "1,240 of 2,000", "62%", three rows, "Keep Watchtower open. This happens only once.", "Open now" |
| `testNoCountShowsNoNumbers` | no "%" and no " of " text; rows are there |
| `testSlowText`, `testStoppedTexts` | the spec's lines; the title for offline and for another failure; "Try again" calls `retry` |
| `testStoppedWithNoPercent` | "Loading stopped. It will go on from here."; no "%" anywhere; both buttons |
| `testGap` | "Almost everything is here", "Calendar and recordings: not loaded yet. Acme Mac will keep trying.", "Open Inbox", no percent; the screen stays |
| `testGapOutsideTheRows` | "Some data is not loaded yet. Acme Mac will keep trying." |
| `testNoInboxRowUnderPolicyOff` | two rows; at the end the Inbox tab is selected |
| `testEndOpensTheInbox` | `firstLoad` → nil: phase `.idle`, tab `.inbox` |
| `testNothingToLoadWaitsOneSecond` | a re-scan of a linked tower: still `.linked` before the sleep ends, then the Inbox |
| `testPromptComesFirstAndOnce` | the prompt is asked on appear with the load at 0; not on `showFirstLoad` |
| `testLaunchBringsTheScreenBack` / `testLaunchAfterOpenNowDoesNot` | by the mark's flag |
| `testUnlinkClosesTheScreen` | mark removed → phase `.idle` |
| `testIdleTimer` | on for loading and slow; off for stopped, gap, inactive scene, disappear |

- [ ] **Step 2: See them fail.** `make mobile-test MOBILE_FILTER=FirstLoadViewTests` → compile error.
- [ ] **Step 3: Implement** from the mockup's frames 1–5.
- [ ] **Step 4: Run** `make mobile-test` for `FirstLoadViewTests`, `LinkingViewModelTests`, `LinkingRotationTests`, `RelayLinkingTests`, `AppRootWiringTests`, and `swiftlint lint --strict`. All pass.
- [ ] **Step 5: Commit** `feat(ios): show the first sync after linking (#3549)`

### Task 6: The strip, and settings that do not blame a new Mac

**Depends on:** Task 5. **Weight:** mechanical. **Promises:** 12, 13.

**Files:**
- Create: `WatchtowerMobile/Sources/Features/FirstLoad/FirstLoadStrip.swift`, `Tests/FirstLoadStripTests.swift`
- Modify: `Features/Inbox/InboxRootLayout.swift` (inside `case .header`, under `TabHeaderRow`), `Features/Settings/NotificationsSettingsView.swift` (21, 121, 145), `Tests/NotificationsSettingsWiringTests.swift`

**Interfaces:**
- Consumes: `HubSession.firstLoad`, `LinkingViewModel.showFirstLoad(hubID:macName:)`.
- Produces: `struct FirstLoadStrip: View { let progress: FirstLoadProgress; let open: () -> Void }`; `NotificationsSettingsScreen.init(… olderHub: Bool = false …)` in place of `hubDataArrived`.

**Rules:**
- The strip shows for the tower on screen (`env.activeSession`) while `firstLoad?.openedEarly == true`. Label and percent are the mockup's frame 6; with no count there is no percent; in a gap the label is "Some data is not loaded yet". The hit area is at least `PhoneMetrics.minTouch`.
- `olderHub = snapshot.heartbeat != nil && snapshot.heartbeat?.capabilities?.firstLoadOn != true`.

- [ ] **Step 1: Write the failing tests:** `testStripAfterOpenNow` (label, "62%"), `testNoStripWithoutOpenNow`, `testStripWithAGap`, `testTapReopensTheScreen` (phase `.linked`, `linkedHubID` is the tower on screen), `testStripGoesAtTheEndAndAfterAnUnlink`, `testTwoTowersEachItsOwnStrip` (a switch changes the percent; a tower with no load has none). In the wiring tests: `testAHubWithFirstLoadIsNeverAskedToUpdate` (heartbeat with the capability, no record: the usual footer, rows disabled; the same after `finishFirstLoad()`); the update-line assertions stay for a heartbeat without the capability.
- [ ] **Step 2: See them fail.** `make mobile-test MOBILE_FILTER=FirstLoadStripTests` → compile error.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `make mobile-test` for `FirstLoadStripTests`, `NotificationsSettingsWiringTests`, `InboxRootLayoutTests`, `InboxTabHostedTests`, and `swiftlint lint --strict`. `testSectionOrder` passes unchanged.
- [ ] **Step 5: Commit** `feat(ios): first-sync strip in the Inbox; no update line for a new Mac (#3549)`

### Task 7: The whole path

**Depends on:** Tasks 2, 5, 6. **Weight:** hard. **Promise:** 14.

**Files:**
- Create: `internal/hub/first_load_runtime_test.go`, `WatchtowerMobile/Tests/FirstLoadE2ETests.swift`, `Tests/ScreenshotTourTests+FirstSync.swift`
- Modify: `Makefile` (`SHOTS_ONLY=first-sync` → `testTheFirstSyncShots`)

- [ ] **Step 1: Go runtime tests**, on the bed of `heartbeat_copy_runtime_test.go`: `TestRuntime_FirstLoad_RestartMidFill` (hub closed after half the kinds; the new one sends no count, then `ready:true`, and the zone holds every record) and `TestRuntime_FirstLoad_RefusedRecordStillEnds`.
- [ ] **Step 2: Phone tests** over `FakeHostedRelay`, with the bed of `RelayLinkingE2ETests`; the Mac client writes in the hub's order (grant, heartbeat, copy with the count, records in batches, copy with `ready`):
  - `testFirstPhoneFillDuringThePull`: numbers appear before the bulk; the Mac writes more while the phone pulls; the Inbox opens only after `ready`, with every record.
  - `testNetworkLossMidFillGoesOn`: Stopped, then the end from the same number.
  - `testReLinkWithAFullOldReplica`: the Mac removes the phone (keys rotate) and it links again with every old row still in its replica; the percent starts at 0, the Inbox opens only after `ready`, and every row has the new epoch.
  - `testMacSilentMidFill`: Slow at 30 s on the test clock, then the end after the Mac goes on.
- [ ] **Step 3: Shots** `testTheFirstSyncShots`: light and dark. The six frames of the mockup, slugs `first-sync-loading`, `-no-count`, `-slow`, `-stopped`, `-gap`, `-strip`; and the variants with no frame: `-stopped-other` ("Couldn't load your data"), `-stopped-no-count`, `-row-empty` ("Nothing here yet"), `-gap-other`, `-strip-gap`. The report links the variants' PNGs for the owner to see before the merge.
- [ ] **Step 4: Run** `go test ./internal/hub -run FirstLoad`, `make mobile-test MOBILE_FILTER=FirstLoadE2ETests`, `make mobile-shots SHOTS_ONLY=first-sync SHOTS_DIR=build/first-sync`, both linters. Open every PNG and compare it with the mockup; each difference is fixed or named in the report. A product bug found here is fixed in this task with its own test.
- [ ] **Step 5: Commit** `test: first sync end to end, with screenshots (#3549)`

### Task 8: Notes and user guide

**Depends on:** Tasks 2, 5, 6. **Weight:** mechanical. **Promise:** 15.

**Files:**
- Modify: `docs/features/go-hub.md` (count, ready table, copies and retries), `relay-client.md` (hint in the mailbox copy, capability), `mobile-companion.md` (mark, end rules, screen, strip, limits over iCloud and with an older Mac), `docs/features/README.md` (the three summaries), the `docs/guide/` page that describes linking an iPhone (find it with `grep -rln iPhone docs/guide`)

- [ ] **Step 1: Write** the notes, and the guide by `docs/guide/WRITING.md`: what the screen shows, Open now, "Taking longer than usual", "Loading stopped", "Almost everything is here". Pages stay under 8 KB.
- [ ] **Step 2: Run** `go test ./docs/guide/ ./internal/kb/ ./internal/chat/ ./internal/learn/ ./internal/connectplay/` → PASS.
- [ ] **Step 3: Commit** `docs: first sync on the iPhone (#3549)`

---

## Finish

- [ ] Whole-branch review beside `codex-review`; fix what is confirmed.
- [ ] Merge `origin/main`, run every CI job once by its own command, `scripts/leak-check.sh`, and `make mobile-test`.
- [ ] One PR `wt/session-10-3` → `main`; merge when the review converged and CI is green. No TestFlight upload.
