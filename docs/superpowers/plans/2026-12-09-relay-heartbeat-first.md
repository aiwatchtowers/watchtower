# Relay heartbeat first Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The phone reads "Mac alive" from a heartbeat copy in its relay mailbox within seconds, and the freshness
line says `loading from <Mac>` instead of blaming the Mac while the data-zone tail still loads.

**Architecture:** The Go hub, after every heartbeat restamp, upserts a sealed `{"updated_at"}` copy into each relay
phone's mailbox. The Kit recognises the copy by its wire name, stores its stamp as a replica meta row and merges it
into one heartbeat read (`ReplicaStore.heartbeat(from:)`); the app's screens use that read, the removal check stays
data-only, and a new `ReplicaFreshness.catchingUp` state is bounded by real load progress (`loadProgressAt`).

**Tech Stack:** Go 1.26 (`internal/hub`), Swift 5.10 mode (WatchtowerKit, WatchtowerMobile), GRDB, XCTest.

**Spec:** `docs/superpowers/specs/2026-12-09-relay-heartbeat-first-design.md` (approved, ask #2322)

## Global Constraints

- The copy rides the relay route only; no CloudKit copy, no relay-server change.
- The copy's plain name is `heartbeat`, kind `heartbeat`, payload `{"updated_at": <stamp>}` in
  `wire.Heartbeat.UpdatedAt`'s JSON time format; sealed hub → phone (`ToPhone`) under the phone's current epoch;
  saved as an upsert (`transport.Expect{Mode: transport.ExpectNone}`).
- The phone takes only `updated_at` from the copy; every other heartbeat field comes from the data zone.
- A mailbox stamp alone never invents a heartbeat (no data-zone heartbeat → nil).
- The removal check (`AppRoot.checkLink` → `LinkingViewModel.evaluate`) reads the data-zone stamp only.
- `catchUpLimit` = 5 min, counted from `loadProgressAt` (last new page or new attachment), not from load start.
- catchingUp copy: `Updated <published> · loading from <Mac>`, tone `PhoneTone.secondary`, glyph
  `arrow.triangle.2.circlepath`; the three warning states keep `PhoneTone.red` and `exclamationmark.arrow.circlepath`.
- State order: offline > stale > catchingUp > stuck; `stuck` is judged only while `dataUpdatedAt` is fresh.
- Failed copy log line: `hub: heartbeat copy to mailbox failed` (no device id), once per failure streak.
- Tests never wait on wall-clock time: test clocks and fakes only.
- Guard tests named in the spec's "Guard tests" section stay unchanged (only the comment of
  `testRelayZoneHeartbeatIsIgnored` is updated).
- Every Swift task runs `make lint-swift` (`make lint-diff` checks Go only).

## Review Focus

1. **Two phones, one fails every time:** the other phone's copy still lands at each restamp
   (`TestHeartbeatCopy_OnePhoneFailsOthersWritten`, `actions`), and the copier logs once per failure streak, whether
   the streak is a whole-call error or `failed > 0` with no error (`TestHeartbeatCopy_LogsOncePerFailureStreak`,
   copier) — both in Task 1.
2. **Mac really gone while the phone is in the foreground loading:** the mailbox stamp only ages, so after
   `heartbeatStaleAfter` the line is red `is not sending updates`, never `loading` — Task 5
   `testMailboxStampNeverMakesAGoneMacLookAlive` in `ReplicaFreshnessTests`.
3. **Copy arrives before the first data-zone heartbeat (fresh link):** no Mac chip, no line, no removal decision —
   Task 3 `testMailboxStampAloneIsNoHeartbeat`.
4. **Heartbeat without `lastPublishAt` while catching up:** the line must show the data-zone stamp, never the fresh
   mailbox stamp, so old data never reads as fresh — Task 5
   `testCatchingUpWithoutLastPublishShowsTheDataStamp`.
5. **Two hubs on one phone:** each `HubSession` has its own store, so a copy from hub A never stamps hub B — Task 5
   `testMailboxStampIsPerHub` (two sessions, a copy for A, B's line unchanged).

---

### Task 1: Go hub — the heartbeat copy

**Depends on:** none

**Files:**
- Modify: `internal/hub/secure/record.go:142` (`relayKinds`), `internal/hub/secure/record_test.go` (refuse test
  case, `sealGoVectors` case), `internal/hub/secure/testdata/go-sealed.json` (regenerated)
- Modify: `internal/hub/wire/payloads.go` (`HeartbeatStamp`)
- Modify: `internal/hub/slices/heartbeat.go` (`Stamped`)
- Create: `internal/hub/actions/heartbeat_copy.go`, `internal/hub/actions/heartbeat_copy_test.go`
- Create: `internal/hub/heartbeat_copier.go`, `internal/hub/heartbeat_copier_test.go`
- Modify: `internal/hub/runtime.go:443-445` (`OnSaved` composition), `internal/hub/runtime.go:480` (copier start
  under `h.wg`)
- Test: `internal/hub/heartbeat_copy_runtime_test.go` (runtime wiring, built like `cloudkit_event_test.go` with
  `o.newTransport` set to a fake)

**Interfaces:**
- Produces: `wire.HeartbeatStamp{UpdatedAt wire.Time \`json:"updated_at"\`}`;
  `slices.HeartbeatStamper interface{ Stamped() time.Time }` implemented by the source `HeartbeatSource` returns;
  `func (p *Processor) CopyHeartbeat(ctx context.Context, at time.Time) (written, failed int, err error)`;
  `type HeartbeatCopier struct`, `func NewHeartbeatCopier(stamp func() time.Time, copy func(context.Context, time.Time) (int, int, error)) *HeartbeatCopier`,
  `func (c *HeartbeatCopier) Notify()`, `func (c *HeartbeatCopier) Run(ctx context.Context)`;
  fixture case `heartbeatCopy` in `go-sealed.json` (class relayToPhone, zone `RelayZone`, id `heartbeat`).

- [ ] **Step 1: Failing tests**
  - `secure`: `TestSealer_RefusesUnknownKinds` gains a passing case — `ToPhone(…, kind "heartbeat")` seals.
  - `actions/heartbeat_copy_test.go` (fake transport, two relay phones):
    `TestCopyHeartbeat_SealsOneUpsertPerRelayMailbox` (two saves, each `ExpectNone`, opened payload
    `{"updated_at": at}`, wire name `sealer.WireName(secure.ZoneRelay, "heartbeat")`),
    `TestCopyHeartbeat_SkipsCloudKitAndShared` (CloudKit transport → 0 saves),
    `TestHeartbeatCopy_OnePhoneFailsOthersWritten` (save to phone B fails → written 1, failed 1, A's record stored).
  - `heartbeat_copier_test.go` (fake `stamp`/`copy`, `synctest`):
    `TestHeartbeatCopy_NotifyNeverBlocksThePublisher` (100 `Notify` with `copy` blocked return at once; after
    unblocking, at most 2 copies, the last with the latest stamp),
    `TestHeartbeatCopy_DataSavedCopyFailedKeepsDataTruth` (copy returns an error → the next notify copies again),
    `TestHeartbeatCopy_WrittenAfterRestart` (a new copier's first notify copies),
    `TestHeartbeatCopy_LogsOncePerFailureStreak` (three notifies returning an error → one log line; three returning
    `failed=1, err=nil` → one line; a clean copy then a failure → a second line),
    `TestHeartbeatCopy_StopWaitsForTheCopyInFlight` (cancel while `copy` runs → `Run` returns only after it).
  - `heartbeat_copy_runtime_test.go`: `TestRuntime_HeartbeatRestampCopiesToRelayMailbox` (a running hub with one
    linked relay phone; a heartbeat save puts a `heartbeat` copy in that phone's mailbox and the chat's `Saved` still
    gets the call), `TestRuntime_UnchangedHeartbeatDoesNotCopy`,
    `TestRuntime_CopyFollowsTheSwitchToRelay` (desktop hub started on CloudKit, switched to relay without a restart:
    the next restamp copies to the relay mailbox), `TestRuntime_NoCopyWhileCloudKitIsActive` (desktop hub with relay
    configured but CloudKit active: a restamp saves nothing to the relay mailbox).
- [ ] **Step 2:** `go test ./internal/hub/secure ./internal/hub/actions ./internal/hub -run 'Heartbeat|RefusesUnknown'` → FAIL (undefined).
- [ ] **Step 3: Implement**
  - Add `"heartbeat"` to `relayKinds`.
  - `HeartbeatStamp` beside `Heartbeat`.
  - `Stamped()` on `heartbeatSource`: the `UpdatedAt` of the last built payload under `h.mu` (zero before the first).
  - `CopyHeartbeat`: `p.mailboxes()`, skip `b.shared` and CloudKit transport; per mailbox `p.phoneSealer(b)`,
    `WireName(secure.ZoneRelay, "heartbeat")`, `ToPhone(b.zone, b.id, name, "heartbeat", "heartbeat", payload)`, one
    `p.cfg.Transport.Save` per phone with `ExpectNone`; per-phone errors count as `failed`, never stop the loop.
  - `HeartbeatCopier`: channel of capacity 1; `Notify` is a `select { case ch <- struct{}{}: default: }`; `Run`
    loops until ctx is done, calls `copy(ctx, stamp())` (skips a zero stamp), logs the spec's line once per streak.
  - Runtime: build the copier whenever the hub has a heartbeat source, whatever the transport. Its `copy` resolves the
    relay processor on every call — `h.sw.Processor(transport.KindRelay)` on a desktop hub (the switcher), `h.proc`
    when `h.tr.Kind() == transport.KindRelay` otherwise — and returns `0, 0, nil` when there is none, so a hub that
    moves from CloudKit to relay copies from the next restamp. The copier calls it only while `h.onRelay()` is true
    (`internal/hub/chat_wiring.go:79`, the switcher's active transport), so a hub that moved to CloudKit stops
    copying: the switcher keeps a relay processor while relay is configured, and the copy must not ride the inactive
    side. `pc.OnSaved` becomes a closure that calls the chat's
    `Saved` (if any) and, for `kind == slices.KindHeartbeat && !unchanged`, `copier.Notify()`. Start `copier.Run`
    with `h.wg.Add(1)` beside the publisher, so a stop waits for a copy in flight.
  - `sealGoVectors`: add the `heartbeatCopy` case sealed with `ToPhone("RelayZone", dev, wire, "heartbeat",
    "heartbeat", <HeartbeatStamp JSON>)`; regenerate with `go test ./internal/hub/secure -run TestWriteGoSealed -update` and check `git diff --stat`
    shows `go-sealed.json` changed.
- [ ] **Step 4:** the Step 2 command → PASS; then `go test ./internal/hub/... ` and `make lint-diff` clean.
- [ ] **Step 5: Commit** `hub: copy the heartbeat stamp into each relay phone's mailbox (#2771)`.

### Task 2: Kit — SecureTransport opens the copy

**Depends on:** Task 1 (the `heartbeatCopy` fixture case)

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Secure/SecureTransport.swift` (`phoneRelayKinds`, `relayChanges`,
  the pending/gone handling around lines 303-435)
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Relay/RelayRecordKind` (if `heartbeat` must be opened hub → phone
  only, the direction check lives with `phoneRelayKinds`)
- Test: `WatchtowerKit/Tests/WatchtowerSyncTests/SecureTransportTests.swift`,
  `WatchtowerKit/Tests/WatchtowerSyncTests/GoSealedEnvelopeTests.swift`

**Interfaces:**
- Produces: `SecureTransport.heartbeatCopyWireName() throws -> String?` (nil when the meta key is unavailable;
  `wireName(plain: "heartbeat", zone: .relay)` otherwise, cached per link);
  `relayChanges` returns the copy as an ordinary changed record of kind `heartbeat`.

- [ ] **Step 1: Failing tests** — `testHeartbeatCopyWireNameMatchesTheHub` (the fixture's `heartbeatCopy` wire name
  equals `heartbeatCopyWireName()` under the fixture keys, and opens to kind `heartbeat`, payload `updated_at`);
  `testHeartbeatOpensOnlyHubToPhone` (a copy sealed phone → hub is dropped and reported; a plaintext relay-zone
  `heartbeat` never opens); `testHeartbeatInPendingEpochIsDroppedNotWaited` (copy in epoch newest+1 plus an action
  after it: `relayChanges` returns the action, no `epochKeysPending` thrown); `testGoneEpochHeartbeatIsNotCountedAsGone`
  (copy in a gone epoch → `epochGone == 0`); `testHygieneScanSkipsAPendingEpochCopy` (a copy in epoch newest+1 →
  `relayHygieneScan` reports `pending == 0`).
- [ ] **Step 2:** `make kit-test FILTER='SecureTransportTests|GoSealedEnvelopeTests'` → FAIL.
- [ ] **Step 3: Implement** — add `heartbeat` to `phoneRelayKinds` for `.relayToPhone` only; in `relayChanges`,
  before counting `epochGone` or throwing `epochKeysPending`, compare `record.recordName` with
  `heartbeatCopyWireName()` and drop that record (one log line per wire name) instead; `relayHygieneScan` (line 366)
  skips the same record before counting it `pending` or `unopenable`.
- [ ] **Step 4:** Step 2 command → PASS; `make kit-test FILTER='SecureTransport|RelayFeed'`; `make lint-swift`.
- [ ] **Step 5: Commit** `kit: open the hub's heartbeat copy, never let it hold the mailbox (#2771)`.

### Task 3: Kit — the merged heartbeat read and the feed

**Depends on:** Task 2

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Replica/ReplicaStore.swift` (`heartbeatAge` at ~978,
  `HeartbeatStamp` at ~1100; new `heartbeat(from:)`, `noteMailboxHeartbeat`)
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Relay/HeartbeatPayload.swift` (non-wire `dataUpdatedAt`)
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Relay/RelayFeed.swift` (`route` `.heartbeat` at ~380, new
  `peekHeartbeat`)
- Test: `WatchtowerKit/Tests/WatchtowerSyncTests/RelayFeedTests.swift`, a new
  `WatchtowerKit/Tests/WatchtowerSyncTests/ReplicaStoreHeartbeatTests.swift`

**Interfaces:**
- Consumes: Task 2's `heartbeatCopyWireName()`.
- Produces: `ReplicaStore.noteMailboxHeartbeat(updatedAt: Date) throws` (meta key `mailbox_heartbeat_at`, newer
  wins, bumps `heartbeat` in `slice_kind_versions` in the same transaction);
  `static func ReplicaStore.heartbeat(from db: Database, store: ReplicaStore) throws -> HeartbeatPayload?` (merged
  `updatedAt`, `dataUpdatedAt` = the record's own); `HeartbeatPayload.dataUpdatedAt: Date` (excluded from
  `CodingKeys`, defaults to `updatedAt` on decode); `RelayFeed.peekHeartbeat() async`.

- [ ] **Step 1: Failing tests** — `testMergedHeartbeatTakesTheNewerStamp`, `testMailboxStampAloneIsNoHeartbeat`,
  `testOlderMailboxStampIsANoOp`, `testNoteMailboxHeartbeatBumpsTheKindVersion`,
  `testHeartbeatAgeTakesTheNewerStamp` (ReplicaStoreHeartbeatTests); in RelayFeedTests
  `testSealedRelayHeartbeatStoresTheStamp`, `testPeekHeartbeatKeepsTheTokenAndANewerStamp`,
  `testPeekHeartbeatOnLockedKeysChangesNothing`, `testGoneEpochHeartbeatDoesNotRequeueActions`,
  `testMailboxStampNeverOutlivesItsOwnAge` (stamp 40 min old, no new copy → `isDesktopReachable` false).
- [ ] **Step 2:** `make kit-test FILTER='ReplicaStoreHeartbeatTests|RelayFeedTests'` → FAIL.
- [ ] **Step 3: Implement** — per the spec's "Phone — Kit" bullets. `heartbeatAge` keeps decoding only
  `HeartbeatStamp` and takes `max(stamp, mailbox_heartbeat_at)`. `peekHeartbeat` reads the buffered relay changes
  from the feed's token without moving it, opens only the record named `heartbeatCopyWireName()`, and on any error
  returns quietly. Update the comment in `testRelayZoneHeartbeatIsIgnored` only. No relink clearing: unlinking a hub
  deletes its directory with the replica (`HubPaths.removeHubFiles`), so a new link starts without the row, and a
  row left by a cut-off session only ages (`testMailboxStampNeverOutlivesItsOwnAge`).
- [ ] **Step 4:** Step 2 command → PASS; then `make kit-test FILTER='RelayFeed|ReplicaEnvelope|Replica'`;
  `make lint-swift`.
- [ ] **Step 5: Commit** `kit: merge the mailbox heartbeat stamp into one heartbeat read (#2771)`.

### Task 4: Kit — zone-tagged pages and attachment progress

**Depends on:** none

**Files:**
- Modify: `WatchtowerKit/Sources/WatchtowerSync/Sync/LiveTransport.swift:18,28` (handler signature, new
  `setProgressHandler`)
- Modify: `WatchtowerKit/Sources/WatchtowerHostedRelay/Transport/HostedRelayTransport.swift:80,284`
- Modify: `WatchtowerKit/Sources/WatchtowerHostedRelay/Transport/HostedRelayTransport+Pull.swift` (line 196 fires
  for every zone; `incoming(_:zone:)` at 248 reports progress)
- Modify: `WatchtowerKit/Sources/WatchtowerSync/CloudKitTransport/TransportStore.swift:1172-1195` (resync generation)
- Test: `WatchtowerKit/Tests/WatchtowerHostedRelayTests/HostedRelayTransportTests+Pages.swift`

**Interfaces:**
- Produces: `setPageBufferedHandler(_ handler: (@Sendable (CloudZoneID) -> Void)?) async`;
  `setProgressHandler(_ handler: (@Sendable () -> Void)?) async` (CloudKit transports: no-op);
  `HostedRelayTransport.progressMarks: [CloudZoneID: (generation: UInt64, seq: UInt64)]`;
  `TransportStore.relayResyncGeneration(_ zone: CloudZoneID) -> UInt64` (in memory, behind the store's lock, bumped
  once by every `startRelayResync` after its write commits; starts at 0 in a new process, as the marks do).

- [ ] **Step 1: Failing tests** — `testMailboxPageFiresTheHandlerWithItsZone`; `testEachNewAttachmentReportsProgress`
  (page of 3 attachments → 3 calls before the page handler); `testRefetchedAttachmentsAfterAFailedPageAreNotProgress`
  (3rd download 404s on a live record; second pull of the same page → 0 new calls); `testResyncResetsTheProgressMark`
  (after `readFromStart(.data)`, the same seqs report again); `testDataLoadRestartResetsTheProgressMark` (same after
  `restartDataLoadIfIdle()`); `testTokenExpiredMidPullResetsTheMark` (`TOKEN_EXPIRED` on the second page of a pull →
  the restarted pass reports the low seqs again within that same pull); `testResyncFailingTwiceOnOneAttachmentIsNotProgress`
  (a resync whose 3rd download 404s twice: the first pass reports 2, the second pass 0, and the line goes red after
  the cap). Existing page tests adapt to the zone argument, their
  assertions unchanged.
- [ ] **Step 2:** `make kit-test FILTER='HostedRelayTransportTests'` → FAIL.
- [ ] **Step 3: Implement** — `incoming` calls `progressHandler` after a download only when
  `record.recordSeq` is above the zone's mark, then raises the mark. The mark resets once per resync start, not per
  pull: `incoming` reads `store.relayResyncGeneration(zone)` and, when it differs from the mark's `generation`, starts
  the mark over at that generation with seq 0. Every resync start (`readFromStart`, `TOKEN_EXPIRED` inside the
  pull loop at lines 153-172, the stall restart at 129, the `nonisolated` `restartDataLoadIfIdle`) goes through
  `startRelayResync`, so all of them bump it, and a resync still pending after a failed page keeps its generation and
  its mark.
- [ ] **Step 4:** Step 2 command → PASS; `make kit-test FILTER='HostedRelay|LiveTransport'`; `make lint-swift`.
- [ ] **Step 5: Commit** `kit: tag relay pages with their zone and report attachment progress (#2771)`.

### Task 5: App — screens read the merged stamp, `catchingUp`

**Depends on:** Task 3, Task 4

**Files:**
- Modify: `WatchtowerMobile/Sources/App/Hubs/HubSession.swift` (`readHeartbeat` at 1258, handlers at ~940,
  `setActive` at ~1273, fetch cycle start/success), `HubSession+Wake.swift` (`applyPulledPage`),
  `HubSession+RecordingHandover.swift:160`
- Modify: `WatchtowerMobile/Sources/Features/Settings/SettingsViewModel.swift:77`,
  `Features/Workbench/WorkbenchReplicaModel.swift:62`, `Features/Recording/PhoneRecordingsModel.swift:132`
- Modify: `WatchtowerMobile/Sources/App/AppRoot.swift:566` (stays data-only; comment why)
- Modify: `WatchtowerMobile/Sources/Features/Workbench/ReplicaFreshness.swift`
- Test: `WatchtowerMobile/Tests/ReplicaFreshnessTests.swift`, `LinkingViewModelTests.swift`,
  `FetchCadenceWiringTests.swift`, `PushLaunchSocketTests.swift`, `ScreenshotTourTests.swift`, a new
  `HubSessionLoadProgressTests.swift`

**Interfaces:**
- Consumes: `ReplicaStore.heartbeat(from:store:)`, `HeartbeatPayload.dataUpdatedAt`, `RelayFeed.peekHeartbeat()`,
  the zone-tagged page handler and `setProgressHandler`.
- Produces: `HubSession.loadProgressAt: Date?` (observed); `ReplicaFreshness.State.catchingUp`;
  `ReplicaFreshness.init?(heartbeat:linked:relayUnansweredSince:loadProgressAt:showsOffline:now:calendar:locale:)`;
  `static let catchUpLimit: TimeInterval = 5 * 60`.

- [ ] **Step 1: Failing tests**
  - ReplicaFreshnessTests: `testCatchingUpWhenMacFreshButDataOld` (text
    `Updated <clock> · loading from <Mac>`, tone `.secondary`, glyph `arrow.triangle.2.circlepath`),
    `testStaleWinsOverCatchingUp`, `testOldStuckSinceNeverShownWhileCatchingUp`,
    `testNoLoadRunningIsStaleNotCatchingUp`, `testNoPageForTheCapIsStale`,
    `testSlowLoadThatKeepsDeliveringPagesStaysCatchingUp`, `testMailboxStampNeverMakesAGoneMacLookAlive`,
    `testCatchingUpWithoutLastPublishShowsTheDataStamp` (no `lastPublishAt`, data stamp yesterday 18:02, mailbox
    stamp now → text `Updated yesterday 18:02 · loading from <Mac>`).
  - HubSessionLoadProgressTests (fake transport, test clock): `testLoadProgressMovesOnEveryPage`,
    `testLoadProgressMovesOnEveryAttachmentWithinAPage` (downloads 2 min apart → `catchingUp` throughout),
    `testFailedCyclesWithoutPagesHitTheCap`, `testBackgroundedMidLoadThenForegroundAfterANightRestartsTheGrace` (cycle cut at 18:00,
    foreground at 08:00 → `catchingUp`), `testLoadProgressClearsOnSuccess`, `testMailboxStampIsPerHub`,
    `testMailboxPageDuringADataApplyStillReadsTheCopy` (a relay page arrives while `applyPulledPage` runs → the copy
    is read once the apply ends).
  - ScreenshotTourTests: a `catchingUp` shot in `testTheRelayPhase5Shots` (Mac fresh through the mailbox stamp, data
    40 min old, a load in progress).
  - LinkingViewModelTests: `testMailboxStampNeverCountsAsDataAfterLink`.
  - PushLaunchSocketTests: data pull held after its first page, copy in the mailbox → `ReplicaFreshness` is
    `catchingUp` and `MacStatus.of` is online.
- [ ] **Step 2:** `make mobile-test MOBILE_FILTER='ReplicaFreshnessTests|HubSessionLoadProgressTests|LinkingViewModelTests|PushLaunchSocketTests|FetchCadenceWiringTests'` → FAIL (run in the background with a 20-min cap).
- [ ] **Step 3: Implement** — the five reads call `ReplicaStore.heartbeat(from:store:)`; AppRoot keeps
  `SettingsSnapshot.decode` (data-only) with a comment naming the spec; `loadProgressAt` writes per the spec's
  bullets (foreground, cycle start while nil, every page, every progress call, cleared on success); on a `.relay`
  page `HubSession` runs `feed.peekHeartbeat()` then `readHeartbeat()` under `isActive` with its own coalescing pair
  (`heartbeatPeekRunning` / `heartbeatPeekOwed`, the shape of `pageApplyRunning` / `pageApplyOwed`), never under the
  data apply's flags; `ReplicaFreshness` adds `catchingUp` in the spec's order and takes
  `published = heartbeat.lastPublishAt ?? heartbeat.dataUpdatedAt` (never the merged `updatedAt`); the view passes
  `env.activeSession.loadProgressAt`.
- [ ] **Step 4:** Step 2 command → PASS; then the whole `make mobile-test` once (background, capped); `make lint-swift`.
- [ ] **Step 5: Commit** `iphone: show the Mac alive from the mailbox stamp, loading line while catching up (#2771)`.

### Task 6: Docs

**Depends on:** Tasks 1–5

**Files:** `docs/features/mobile-companion.md` (freshness states gain `catchingUp`), `docs/features/relay-client.md`
("Heartbeat copy in the mailbox" bullet), `docs/features/go-hub.md` (heartbeat section: the copier),
`docs/features/README.md` summaries if a summarised contract changed, `docs/guide/troubleshooting/iphone-not-syncing.md`
(the `loading from <Mac>` line).

- [ ] **Step 1:** write the edits (English; guide per `docs/guide/WRITING.md`).
- [ ] **Step 2:** `go test ./docs/guide` → PASS (8 KB page cap).
- [ ] **Step 3: Commit** `docs: heartbeat copy and the loading line (#2771)`.

## Lanes

Tasks 1 and 4 start in parallel (separate worktrees); Task 2 after 1, Task 3 after 2, Task 5 after 3 and 4, Task 6
last. The controller runs the full gate once after Task 6, then the PR into main.
