import Foundation
import GRDB
import os
import WatchtowerE2ETesting
import WatchtowerHostedRelay
@testable import WatchtowerMobile
import WatchtowerRelayProto
@testable import WatchtowerSync
import XCTest

/// The first load of a tower just linked (#3549), as `HubSession.firstLoad` says it. A live session over the in-memory
/// transport with the test pairing's keys of four epochs; records are sealed as the hub seals them, the pull is a
/// stand-in the test holds or fails, a page is a save and `pageBuffered`, the 30 s run on a clock moved by hand and
/// the safety poll ticks by hand. The reset of a relay zone and the Mac's removal run over the relay `Bed`.
@MainActor
final class HubSessionFirstLoadTests: XCTestCase {
    private struct Wired {
        let session: HubSession
        let transport: InMemoryCloudTransport
        let remote: RemoteFetchRecorder
        /// The safety poll's sleeps.
        let poll: TickSleeper
        /// The slow timer's.
        let slow: ManualTestClock
        let path: FakeNetworkPath
        let replicaPath: String
        let keys: InMemoryPhoneKeyStore
    }

    /// The nonce of the link under test.
    private static let link = "nonce"
    private static let noSocket: (any RelaySocketDialer) -> any RelaySocketDialer = { _ in NoSocketDialer() }

    // MARK: - The bed

    /// A booted session whose launch fetch ended (held with `holdLaunch`).
    private func makeWired(
        relay: Bool = true,
        over transport: InMemoryCloudTransport = InMemoryCloudTransport(),
        replicaPath: String? = nil,
        epochs: [UInt32] = [1, 2, 3, 4],
        holdLaunch: Bool = false
    ) async throws -> Wired {
        let (remote, poll, slow, path) = (RemoteFetchRecorder(), TickSleeper(), ManualTestClock(), FakeNetworkPath())
        remote.holding = holdLaunch
        let replicaPath = try replicaPath ?? makeReplicaPath()
        let keys = try TestE2E.phoneStore(epochs: epochs)
        let hubID = TestE2E.hubID.uuidString
        let session = try HubSession(
            transport: transport,
            replicaPath: replicaPath,
            backend: .live,
            hubID: hubID,
            keys: PhoneKeys(store: keys, hubID: hubID),
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            route: relay ? .hostedRelay(macDeviceID: "mac-relay-id") : .cloudKit(.private),
            notifications: NotificationCenter(),
            startsActive: true,
            uploadRetriesAllowed: false,
            remoteReach: { try await remote.reaching($0) },
            sleep: { wait in
                guard wait == HubSession.firstLoadSlowAfter else { return try await poll.sleep(wait) }
                try await slow.sleep(until: slow.now.advanced(by: wait), tolerance: nil)
            },
            makeNetworkPath: { path }
        )
        addTeardownBlock { @MainActor in
            remote.release()
            await session.shutDown()
        }
        let wired = Wired(
            session: session, transport: transport, remote: remote, poll: poll, slow: slow, path: path,
            replicaPath: replicaPath, keys: keys)
        if !holdLaunch { try await idle(wired) }
        return wired
    }

    /// The boot is over, no fetch runs and the safety poll waits.
    private func idle(_ wired: Wired) async throws {
        try await pollBounded({ wired.session.isLooping && wired.poll.waitingCount == 1 }, "the safety poll does not wait")
        await wired.session.waitForFetches()
    }

    /// One safety-poll fetch, from its start to its end.
    private func tick(_ wired: Wired) async throws {
        let before = wired.remote.depths.count
        wired.poll.tick()
        try await pollBounded({ wired.remote.depths.count > before }, "the poll's fetch did not begin")
        try await idle(wired)
    }

    /// The link's mark, and the end of the one fetch it starts.
    private func begin(_ wired: Wired) async throws {
        try wired.session.beginFirstLoad(link: Self.link)
        await wired.session.waitForFetches()
    }

    /// Lets the held fetches go on and holds the ones to come.
    private func releaseHeld(_ wired: Wired) {
        wired.remote.release()
        wired.remote.holding = true
    }

    /// `kind` records with these numbers, sealed under `epoch` and saved into the data zone; not read yet.
    private func save(_ kind: SliceKind, _ numbers: Range<Int>, epoch: UInt32 = 3, in wired: Wired) async throws {
        let first = TestPhone.nextSeqBlock()
        try await wired.transport.save(try numbers.enumerated().map { offset, number in
            let slice = SliceRecord(kind: kind, id: "\(kind.rawValue)-\(number)", modifiedAt: Date(), payload: Data("{}".utf8))
            return try TestE2E.sealedDataRecord(CloudRecordFactory.record(for: slice), epoch: epoch, seq: first + UInt64(offset))
        })
    }

    /// The hub's heartbeat in the data zone.
    private func saveHeartbeat(epoch: UInt32 = 3, firstLoad: String? = "on", inbox: String? = "on", in wired: Wired) async throws {
        let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
        let beat = HeartbeatPayload(
            updatedAt: now, appVersion: "1", hubID: TestE2E.hubID.uuidString, macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "",
            sharing: .none, capabilities: HeartbeatCapabilities(inbox: inbox, firstLoad: firstLoad))
        try await wired.transport.save([
            try TestE2E.sealedDataRecord(
                CloudRecordFactory.record(for: beat, modifiedAt: now), epoch: epoch, seq: TestPhone.nextSeqBlock())
        ])
    }

    /// The hub's heartbeat copy with its word on the first load, in this phone's mailbox; not read yet.
    private func saveHint(
        epoch: UInt32 = 3,
        ready: Bool = false,
        kinds: [SliceKind: Int]?,
        missing: [SliceKind]? = nil,
        sealedAt: UInt32 = 4,
        in wired: Wired
    ) async throws {
        let numbers = kinds.map { Dictionary(uniqueKeysWithValues: $0.map { ($0.key.rawValue, $0.value) }) }
        let hint = FirstLoadHint(
            link: Self.link, epoch: epoch, ready: ready, kinds: numbers, missing: missing?.map(\.rawValue))
        let json = try XCTUnwrap(String(bytes: try JSONEncoder().encode(hint), encoding: .utf8))
        let keys = TestE2E.hub(epoch: sealedAt, firstSeq: TestPhone.nextSeqBlock())
        let named = try await TestPhone.transport().heartbeatCopyWireName()
        let wire = try XCTUnwrap(named)
        let frame = InnerFrame(
            kind: RelayRecordKind.heartbeat.rawValue, id: "heartbeat",
            payload: Data("{\"updated_at\":\(Int(Date().timeIntervalSince1970)),\"first_load\":\(json)}".utf8))
        let envelope = try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToPhone,
            key: try keys.relayKey(.hubToPhone, deviceID: TestE2E.deviceID, epoch: sealedAt),
            hubID: TestE2E.hubID, senderID: TestE2E.hubID, epoch: sealedAt, seq: try keys.nextSeq(),
            context: EnvelopeContext(zone: .relay, wireName: wire), signer: nil)
        try await wired.transport.save([
            CloudRecord(recordName: wire, zone: .relay, kind: WireKind.envelope, modifiedAt: Date(), payload: envelope)
        ])
    }

    /// The transport's page handler for what was just saved.
    private func page(_ wired: Wired, _ zone: CloudZoneID = .data) async {
        await wired.session.pageBuffered(zone)
    }

    private func state(_ wired: Wired) throws -> FirstLoadProgress {
        try XCTUnwrap(wired.session.firstLoad, "no first load pending")
    }

    /// `count` fetches wait on the remote.
    private func held(_ wired: Wired, _ count: Int = 1) async throws {
        try await pollBounded({ wired.remote.heldCount == count }, "not \(count) held fetches")
    }

    /// The slow timer sleeps, `left` before its end.
    private func slowTimerSleeps(_ wired: Wired, left: Duration = HubSession.firstLoadSlowAfter) async throws {
        try await pollBounded({ wired.slow.hasSleeper(within: left) }, "the slow timer does not run")
    }

    /// Runs `body` on each connection the pool can read with: all are taken at once, so none serves twice.
    private func onEveryReader(of store: ReplicaStore, _ body: @escaping @Sendable (Database) -> Void) async throws {
        let pool = try XCTUnwrap(store.reader as? DatabasePool)
        let taken = DispatchGroup()
        for _ in 0..<pool.configuration.maximumReaderCount {
            taken.enter()
            pool.asyncRead { result in
                do {
                    body(try result.get())
                } catch {
                    XCTFail("no reader: \(error)")
                }
                taken.leave()
                taken.wait()
            }
        }
        await withCheckedContinuation { done in taken.notify(queue: .global()) { done.resume() } }
    }

    /// `change` of the mark (or its removal) fails in the replica from now on.
    private func failMark(_ change: String, in session: HubSession) throws {
        let row = change == "DELETE" ? "OLD" : "NEW"
        try session.store.writer.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_mark_\(change.lowercased()) BEFORE \(change) ON replica_meta
                WHEN \(row).key = 'first_load_mark' BEGIN SELECT RAISE(ABORT, 'no space left'); END
                """)
        }
    }

    // MARK: - The numbers

    func testPagesMoveTheNumbers() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        XCTAssertEqual(try state(wired).phase, .loading)
        XCTAssertNil(try state(wired).total, "no word from the Mac yet")
        try await saveHint(kinds: [.workbench: 4, .inboxCard: 6], in: wired)
        await page(wired, .relay)
        XCTAssertEqual(try state(wired).received, 0)
        XCTAssertEqual(try state(wired).total, 10)

        wired.remote.holding = true
        let fetch = Task { await wired.session.refresh(.pull) }
        try await held(wired)
        try await save(.workbench, 0..<4, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).received, 4)
        XCTAssertEqual(try state(wired).percent, 40)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.done, .loading, .loading])

        try await save(.inboxCard, 0..<3, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).received, 7)
        XCTAssertEqual(try state(wired).percent, 70)
        XCTAssertEqual(wired.remote.heldCount, 1, "the pull still runs")
        wired.remote.release()
        _ = await fetch.value
    }

    /// With no count the rows settle by what the pages bring.
    func testARowWithNoCountSettlesWhenAPageBringsItNothing() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await save(.workbench, 0..<1, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.loading, .loading, .loading])
        try await save(.inboxCard, 0..<1, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.done, .loading, .loading])
        try await save(.workbench, 1..<2, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.loading, .done, .loading], "more came: back to loading")
    }

    /// Rows stored before their keys came are counted once they open, with no fetch.
    func testRowsOpenedLaterMoveTheNumbers() async throws {
        let wired = try await makeWired(epochs: [1, 2])
        try await begin(wired)
        try await saveHint(kinds: [.workbench: 4], sealedAt: 2, in: wired)
        try await save(.workbench, 0..<2, in: wired)
        await page(wired, .relay)
        await page(wired)
        XCTAssertEqual(try state(wired).received, 0, "sealed under a key this phone has not got")
        XCTAssertEqual(try state(wired).total, 4)

        let fetches = wired.remote.depths.count
        let hubID = TestE2E.hubID.uuidString
        try wired.keys.saveHubLink(try XCTUnwrap(try TestE2E.phoneStore(epochs: [1, 2, 3]).hubLink(hubID)))
        wired.session.indexStoredRows()

        XCTAssertEqual(try state(wired).received, 2)
        XCTAssertEqual(try state(wired).percent, 50)
        XCTAssertEqual(wired.remote.depths.count, fetches, "no fetch")
    }

    func testAFullOldReplicaStartsAtZero() async throws {
        let wired = try await makeWired()
        try await save(.workbench, 0..<3, epoch: 2, in: wired)
        try await save(.inboxCard, 0..<2, epoch: 2, in: wired)
        try await saveHeartbeat(epoch: 2, in: wired)
        try await tick(wired)

        try await begin(wired)
        try await saveHint(kinds: [.workbench: 3, .inboxCard: 2], in: wired)
        await page(wired, .relay)
        XCTAssertEqual(try state(wired).received, 0)
        XCTAssertEqual(try state(wired).percent, 0)
        try await tick(wired)
        XCTAssertEqual(try state(wired).phase, .loading, "not over: the hint is not ready")
        XCTAssertEqual(try state(wired).percent, 0)

        try await save(.workbench, 0..<1, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).received, 1)
        XCTAssertEqual(try state(wired).percent, 20)
    }

    /// The first hint comes between two reads of one look: the old rows are never counted against its total.
    func testAHintCommittedDuringALookNeverCountsTheOldRows() async throws {
        let wired = try await makeWired()
        try await save(.workbench, 0..<3, epoch: 2, in: wired)
        try await tick(wired)
        try await begin(wired)
        XCTAssertEqual(try state(wired).received, 3, "no hint yet: every row")

        let store = wired.session.store
        let hint = FirstLoadHint(link: Self.link, epoch: 3, ready: false, kinds: ["workbench": 3], missing: nil)
        // After the mark is read: before the next read's snapshot when there is one, else within the same one.
        let steps = OSAllocatedUnfairLock(initialState: (markRead: false, committed: false))
        try await onEveryReader(of: store) { db in
            db.trace { event in
                let sql = event.expandedDescription
                let isDue = steps.withLock { steps in
                    if sql.contains("first_load_mark") { steps.markRead = true }
                    guard steps.markRead, !steps.committed, sql.contains("BEGIN") || sql.contains("first_load_hint")
                    else { return false }
                    steps.committed = true
                    return true
                }
                guard isDue else { return }
                // The feed's own commit, on the writer while this reader waits.
                let written = DispatchSemaphore(value: 0)
                DispatchQueue.global().async {
                    do {
                        try store.noteFirstLoadHint(hint)
                    } catch {
                        XCTFail("the hint was not stored: \(error)")
                    }
                    written.signal()
                }
                written.wait()
            }
        }
        wired.session.refreshFirstLoad()
        XCTAssertTrue(steps.withLock { $0.committed }, "the hint came during the look")
        wired.session.refreshFirstLoad()
        XCTAssertEqual(try state(wired).received, 0)
        XCTAssertEqual(try state(wired).total, 3)
        XCTAssertEqual(try state(wired).percent, 0)
        XCTAssertEqual(try store.firstLoadMark()?.percent, 0)
    }

    /// A section settled by an earlier link's rows is not done once the first hint says which rows count.
    func testTheFirstHintUnsettlesTheOldRows() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await save(.workbench, 0..<1, epoch: 2, in: wired)
        await page(wired)
        try await save(.inboxCard, 0..<1, epoch: 2, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.done, .loading, .loading])
        try await saveHint(kinds: nil, in: wired)
        await page(wired, .relay)
        XCTAssertEqual(try state(wired).received, 0)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.loading, .loading, .loading])
    }

    func testARotationMidLoadKeepsTheNumbers() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHint(kinds: [.workbenchTarget: 2_000], in: wired)
        await page(wired, .relay)
        try await save(.workbenchTarget, 0..<1_240, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).received, 1_240)
        XCTAssertEqual(try state(wired).percent, 62)

        try await saveHint(epoch: 4, kinds: [.workbenchTarget: 2_000], in: wired)
        await page(wired, .relay)
        XCTAssertEqual(try state(wired).received, 1_240, "the rows of the old key still count")
        XCTAssertEqual(try state(wired).percent, 62)

        try await save(.workbenchTarget, 0..<100, epoch: 4, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).received, 1_240, "sealed again, not counted twice")
        XCTAssertEqual(try state(wired).percent, 62)
    }

    func testRestartKeepsThePercentAndTheFlag() async throws {
        let first = try await makeWired()
        try await begin(first)
        try await saveHeartbeat(inbox: InboxCapability.policyOff, in: first)
        try await save(.workbench, 0..<6, in: first)
        try await saveHint(kinds: [.workbench: 10], in: first)
        await page(first, .relay)
        await page(first)
        first.session.openFirstLoadEarly()
        XCTAssertEqual(try state(first).percent, 60)
        // The total grew: the numbers alone would say 30 now.
        try await saveHint(kinds: [.workbench: 20], in: first)
        await page(first, .relay)
        XCTAssertEqual(try state(first).percent, 60)
        await endBeforeReopening(first.session)

        let again = try await makeWired(over: first.transport, replicaPath: first.replicaPath, holdLaunch: true)
        let shown = try state(again)
        XCTAssertEqual(shown.percent, 60)
        XCTAssertTrue(shown.openedEarly)
        XCTAssertEqual(shown.rows.map(\.section), [.workbenches, .calendar], "the policy is known before the fetch")
        XCTAssertNil(again.session.lastSyncAt, "before any fetch")
    }

    /// The relay refuses the cursor mid-load: the zone is read again from its start.
    func testAZoneReadAgainKeepsThePercent() async throws {
        let expiry = ExpiringHTTP()
        let gate = DataPageGate()
        let bed = try await Bed.make(
            self, on: .relay, relayHTTP: { gate.wrap(expiry.wrap($0)) }, relaySockets: Self.noSocket)
        addTeardownBlock { gate.release() }
        let session = try bed.session()
        await session.waitForBoot()
        await session.waitForFetches()
        var limits = bed.fake.limits
        limits.changesPageBytes = 1
        bed.fake.limits = limits
        let zone = "data/\(bed.mac.deviceID)"
        func save(_ ids: Range<Int>) async throws {
            for id in ids {
                let slice = SliceRecord(kind: .workbench, id: "workbench-\(id)", modifiedAt: Date(), payload: Data("{}".utf8))
                let sealed = try TestE2E.sealedDataRecord(CloudRecordFactory.record(for: slice), seq: TestPhone.nextSeqBlock())
                try await bed.macSaveSealed(sealed, zone: zone)
            }
        }
        func hint(ready: Bool) throws {
            try session.store.noteFirstLoadHint(
                FirstLoadHint(link: Self.link, epoch: 1, ready: ready, kinds: ["workbench": 4], missing: nil))
        }

        try session.beginFirstLoad(link: Self.link)
        await session.waitForFetches()
        try hint(ready: false)
        try await bed.publishRelayHeartbeat(updatedAt: Date(), firstLoad: "on")
        try await save(0..<2)
        _ = await session.refresh(.pull)
        XCTAssertEqual(session.firstLoad?.percent, 50)

        try await save(2..<4)
        expiry.expireNextDataPage()
        gate.holdSecondPage()
        let fetch = Task { await session.refresh(.pull) }
        try await pollBounded({ gate.isHolding }, "the zone is not read again from its start")
        XCTAssertTrue(expiry.didExpire)
        XCTAssertGreaterThanOrEqual(try XCTUnwrap(session.firstLoad?.percent), 50)
        gate.release()
        _ = await fetch.value
        XCTAssertGreaterThanOrEqual(try XCTUnwrap(session.firstLoad?.percent), 50)

        try hint(ready: true)
        session.refreshFirstLoad()
        await session.waitForFetches()
        XCTAssertNil(session.firstLoad, "the load ends")
        XCTAssertEqual(try session.store.sliceCounts(sinceEpoch: 0)["workbench"], 4)
    }

    // MARK: - The end

    func testReadyAfterTheLastDataPageFetchesOnceMore() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        let before = wired.remote.fullCount
        wired.remote.holding = true
        let fetch = Task { await wired.session.refresh(.pull) }
        try await held(wired)
        try await save(.workbench, 0..<2, in: wired)
        await page(wired)
        // The mailbox is read last: it says the zone is filled, and the pull has already passed what came meanwhile.
        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await page(wired, .relay)
        XCTAssertEqual(wired.remote.fullCount, before + 1, "a fetch runs: none of our own beside it")

        wired.remote.release()
        wired.remote.holding = true
        _ = await fetch.value
        try await held(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2, "one more fetch")
        XCTAssertNotNil(wired.session.firstLoad, "not over before it")
        try await save(.workbench, 2..<3, in: wired)
        wired.remote.release()
        await wired.session.waitForFetches()

        XCTAssertNil(wired.session.firstLoad)
        XCTAssertNil(try wired.session.store.firstLoadMark())
        XCTAssertEqual(try wired.session.store.sliceCounts(sinceEpoch: 0)["workbench"], 3, "every row")
        XCTAssertEqual(wired.remote.fullCount, before + 2)
    }

    func testReadyOverTheSocketStartsAFetch() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        try await save(.workbench, 0..<2, in: wired)
        try await saveHint(kinds: [.workbench: 3], in: wired)
        try await tick(wired)
        XCTAssertEqual(try state(wired).received, 2)
        let before = wired.remote.fullCount

        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await wired.session.applyBuffered()
        await wired.session.waitForFetches()

        XCTAssertEqual(wired.remote.fullCount, before + 1, "one fetch, and no tick of the poll")
        XCTAssertNil(wired.session.firstLoad, "over: the rows short of the total do not hold it")
    }

    /// The hub's word may come before the mark: the link's own fetch serves both.
    func testReadyWithNoFetchSinceTheLinkStartsOneForBoth() async throws {
        let wired = try await makeWired()
        try await saveHeartbeat(in: wired)
        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await wired.session.applyBuffered()
        let before = wired.remote.fullCount
        try await begin(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 1)
        XCTAssertNil(wired.session.firstLoad)
    }

    func testTheExtraFetchFails() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        try await tick(wired)
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await wired.session.applyBuffered()
        await wired.session.waitForFetches()
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        XCTAssertEqual(wired.remote.fullCount, before + 1)

        wired.session.refreshFirstLoad()
        wired.session.refreshFirstLoad()
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 1, "one fetch of our own for one word of the hub")

        wired.remote.failing = false
        await wired.session.retryFirstLoad()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertEqual(wired.remote.fullCount, before + 2)
    }

    /// A fetch the transport held (a throttle, a resync on hold) read nothing: it is not the one the end waits for.
    func testAHeldReadIsNotTheEnd() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(in: wired)
        wired.remote.reach = .held
        try await begin(wired)
        try await tick(wired)
        XCTAssertEqual(try state(wired).phase, .loading)
        wired.remote.reach = .read
        try await tick(wired)
        XCTAssertNil(wired.session.firstLoad)
    }

    func testOverICloudAnOldReplicaIsNotTheEnd() async throws {
        let wired = try await makeWired(relay: false)
        try await save(.workbench, 0..<3, epoch: 2, in: wired)
        try await saveHeartbeat(epoch: 2, in: wired)
        try await tick(wired)

        wired.remote.holding = true
        try wired.session.beginFirstLoad(link: Self.link)
        XCTAssertEqual(try state(wired).phase, .loading, "old rows and an old heartbeat are no end")
        try await held(wired)
        await wired.session.applyBuffered()
        XCTAssertEqual(try state(wired).phase, .loading, "no fetch since the link has ended")
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertNil(try wired.session.store.firstLoadMark())
    }

    func testRelayRefusalIsNotTheEnd() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        try await saveHint(kinds: [.workbench: 3], in: wired)
        // Ten minutes of the safety poll, all successful: the relay takes no more records from the Mac.
        for _ in 1...10 {
            try await tick(wired)
            XCTAssertNotNil(wired.session.firstLoad)
        }
        wired.session.openFirstLoadEarly()
        XCTAssertTrue(try state(wired).openedEarly)
        XCTAssertEqual(try wired.session.store.firstLoadMark()?.openedEarly, true)
        try await tick(wired)
        XCTAssertTrue(try state(wired).openedEarly, "the load goes on behind the tabs")
    }

    func testFinishEndsAtOnce() async throws {
        let wired = try await makeWired()
        try wired.session.beginFirstLoad(link: Self.link)
        wired.session.finishFirstLoad()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertNil(try wired.session.store.firstLoadMark())
    }

    // MARK: - Which fetch counts

    /// A push fetch may read only the zones the push named, or nothing: on iCloud nothing else would tell.
    func testAPushFetchIsNotTheEnd() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(epoch: 2, in: wired)
        try await tick(wired)
        wired.remote.failing = true
        try await begin(wired)
        wired.remote.failing = false

        wired.remote.holding = true
        let push = Task { await wired.session.handlePush(inForeground: true) }
        try await held(wired)
        releaseHeld(wired)
        _ = await push.value
        XCTAssertEqual(wired.remote.pushCount, 1)
        XCTAssertNil(wired.session.lastFetchError, "the push fetch succeeded")
        XCTAssertEqual(wired.session.firstLoad?.phase, .loading, "a push read no whole zone")

        // The full fetch the push made due again.
        try await held(wired)
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
    }

    /// The transport joins a fetch to a pull already running: that read began before the mark.
    func testAFetchThatJoinsAnOlderReadIsNotTheEnd() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(epoch: 2, in: wired)
        try await tick(wired)
        wired.remote.holding = true
        let older = Task { await wired.session.refresh(.pull) }
        try await held(wired)
        try wired.session.beginFirstLoad(link: Self.link)
        let joined = Task { await wired.session.refresh(.pull) }
        try await held(wired, 2)

        releaseHeld(wired)
        _ = await older.value
        _ = await joined.value
        try await held(wired)
        XCTAssertEqual(wired.session.firstLoad?.phase, .loading, "both read from before the link")
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
    }

    /// The same for the hub's ready word: a read begun before it may have passed what came with it.
    func testAFetchThatJoinsAReadOlderThanReadyIsNotTheEnd() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        wired.remote.holding = true
        let before = wired.remote.fullCount
        let older = Task { await wired.session.refresh(.pull) }
        try await held(wired)
        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await page(wired, .relay)
        let joined = Task { await wired.session.refresh(.pull) }
        try await held(wired, 2)

        releaseHeld(wired)
        _ = await older.value
        _ = await joined.value
        try await held(wired)
        XCTAssertNotNil(wired.session.firstLoad, "both read from before the word")
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertEqual(wired.remote.fullCount, before + 3)
    }

    /// A fetch running at the link reads from before it: only the next one, which the link starts, counts.
    func testAFetchHeldAtTheLinkIsNotTheEnd() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(epoch: 2, in: wired)
        try await tick(wired)
        let before = wired.remote.fullCount
        wired.remote.holding = true
        let older = Task { await wired.session.refresh(.pull) }
        try await held(wired)
        try wired.session.beginFirstLoad(link: Self.link)

        releaseHeld(wired)
        _ = await older.value
        XCTAssertEqual(wired.session.firstLoad?.phase, .loading, "the older fetch ended, the load did not")
        try await held(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2, "one of its own, after the older one")
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertEqual(wired.remote.fullCount, before + 2)
    }

    // MARK: - The link's own fetch

    /// With nothing to load the screen goes with this fetch, not with the safety poll's.
    func testTheLinkStartsOneFetchOnEveryRoute() async throws {
        for relay in [false, true] {
            let wired = try await makeWired(relay: relay)
            // An older hub on the relay: it says nothing of a first load.
            try await saveHeartbeat(firstLoad: nil, in: wired)
            let before = wired.remote.fullCount
            try await begin(wired)
            XCTAssertEqual(wired.remote.fullCount, before + 1, "relay: \(relay)")
            XCTAssertNil(wired.session.firstLoad, "relay: \(relay)")
            XCTAssertTrue(wired.session.isLooping)
            XCTAssertEqual(wired.poll.waitingCount, 1, "the safety poll never fetched")
        }
    }

    func testTheLinksFetchFails() async throws {
        let wired = try await makeWired()
        // A ready word is here too: it asks for no second fetch.
        try await saveHeartbeat(in: wired)
        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await wired.session.applyBuffered()
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await begin(wired)
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        XCTAssertEqual(wired.remote.fullCount, before + 1)

        wired.session.refreshFirstLoad()
        await wired.session.applyBuffered()
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 1, "no loop")

        wired.remote.failing = false
        await wired.session.retryFirstLoad()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertEqual(wired.remote.fullCount, before + 2)
    }

    /// The link's fetch fails with no word from the hub: Stopped, and nothing more by itself.
    func testTheLinksFetchFailsOverICloud() async throws {
        let wired = try await makeWired(relay: false)
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await begin(wired)
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        wired.session.refreshFirstLoad()
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 1)
    }

    func testTheLaunchFetchIsTheLinksOwn() async throws {
        let wired = try await makeWired(relay: false, holdLaunch: true)
        XCTAssertEqual(wired.session.fetchSerial, 0, "the launch fetch has not begun")
        try wired.session.beginFirstLoad(link: Self.link)
        try await held(wired)
        try await saveHeartbeat(in: wired)
        wired.remote.release()
        try await idle(wired)
        XCTAssertEqual(wired.remote.fullCount, 1, "no second fetch")
        XCTAssertNil(wired.session.firstLoad)
    }

    func testALinkDuringTheLaunchFetchGetsAFetchAfterTheBoot() async throws {
        let wired = try await makeWired(relay: false, holdLaunch: true)
        try await held(wired)
        try await saveHeartbeat(in: wired)
        try wired.session.beginFirstLoad(link: Self.link)
        releaseHeld(wired)
        try await held(wired)
        XCTAssertTrue(wired.session.isBootstrapped)
        XCTAssertEqual(wired.session.firstLoad?.phase, .loading, "the launch fetch began before the link")
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertEqual(wired.remote.fullCount, 2)
    }

    /// Linked while away: nothing until the return, whose one fetch is the link's, however recent the last sync.
    func testALinkInTheBackgroundWaitsForTheReturn() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(in: wired)
        let before = wired.remote.fullCount
        wired.session.setActive(false)
        try await begin(wired)
        XCTAssertEqual(wired.remote.fullCount, before, "nothing while away")
        XCTAssertEqual(try state(wired).phase, .loading)

        wired.session.setActive(true)
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 1)
        XCTAssertNil(wired.session.firstLoad)
    }

    /// A return that fetches anyway (nothing was read yet) starts no second fetch for the link.
    func testTheReturnsOwnFetchIsTheLinks() async throws {
        let wired = try await makeWired(relay: false, holdLaunch: true)
        try await held(wired)
        wired.remote.failing = true
        wired.remote.release()
        try await idle(wired)
        wired.remote.failing = false
        XCTAssertNil(wired.session.lastSyncAt)
        try await saveHeartbeat(in: wired)
        wired.session.setActive(false)
        try await begin(wired)
        let before = wired.remote.fullCount
        wired.session.setActive(true)
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 1)
        XCTAssertNil(wired.session.firstLoad)
    }

    // MARK: - Pushes while the load is pending (the safety poll never ticks: each push starts its wait again)

    /// One push fetch, and whatever it starts.
    private func push(_ wired: Wired) async {
        _ = await wired.session.handlePush(inForeground: true)
        await wired.session.waitForFetches()
    }

    func testAPushAfterTheLinksFailedFetchStartsAFullOne() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(in: wired)
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await begin(wired)
        wired.remote.failing = false
        await push(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2, "the link's and one more")
        XCTAssertNil(wired.session.firstLoad)
    }

    func testAPushAfterTheLinksHeldFetchStartsAFullOne() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(in: wired)
        let before = wired.remote.fullCount
        wired.remote.reach = .held
        try await begin(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 1, "a held fetch is not repeated by itself")
        wired.remote.reach = .read
        await push(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2)
        XCTAssertNil(wired.session.firstLoad)
    }

    /// The link's fetch succeeded; the one after the hub's ready word did not.
    func testAPushAfterTheReadyFetchFailedStartsAFullOne() async throws {
        let wired = try await makeWired()
        try await saveHeartbeat(in: wired)
        try await begin(wired)
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await saveHint(ready: true, kinds: [.workbench: 3], in: wired)
        await wired.session.applyBuffered()
        await wired.session.waitForFetches()
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        wired.remote.failing = false
        await push(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2)
        XCTAssertNil(wired.session.firstLoad)
    }

    func testTheFetchAfterAPushFailsToo() async throws {
        let wired = try await makeWired(relay: false)
        try await saveHeartbeat(in: wired)
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await begin(wired)
        wired.remote.failing = false

        wired.remote.holding = true
        let first = Task { await wired.session.handlePush(inForeground: true) }
        try await held(wired)
        releaseHeld(wired)
        _ = await first.value
        try await held(wired)
        XCTAssertEqual(try state(wired).phase, .loading, "the owed fetch runs")
        wired.remote.failing = true
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        XCTAssertEqual(wired.remote.fullCount, before + 2)

        wired.session.refreshFirstLoad()
        await wired.session.applyBuffered()
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 2, "no loop")
        await push(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2, "a failed push starts nothing")
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        wired.remote.failing = false
        wired.remote.reach = .held
        await push(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 2, "nor does a held one")

        wired.remote.reach = .read
        await push(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 3)
        XCTAssertNil(wired.session.firstLoad)
    }

    /// The push waits behind the link's fetch, which reads everything.
    func testAPushDuringTheLinksFetchStartsNoOther() async throws {
        let wired = try await makeWired()
        try await saveHeartbeat(in: wired)
        try await saveHint(kinds: [.workbench: 3], in: wired)
        let before = wired.remote.fullCount
        wired.remote.holding = true
        try wired.session.beginFirstLoad(link: Self.link)
        try await held(wired)
        let push = Task { await wired.session.handlePush(inForeground: true) }
        try await pollBounded({ wired.session.followUpWaiters == 1 }, "the push does not wait")
        wired.remote.release()
        _ = await push.value
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.pushCount, 1)
        XCTAssertEqual(wired.remote.fullCount, before + 1)
        XCTAssertEqual(try state(wired).phase, .loading, "the hub is not ready")
    }

    /// A full fetch that began during the push's serves as the one the push makes due.
    func testAFullFetchBesideThePushIsTheOwedOne() async throws {
        let wired = try await makeWired()
        try await saveHeartbeat(in: wired)
        try await saveHint(kinds: [.workbench: 3], in: wired)
        let before = wired.remote.fullCount
        wired.remote.failing = true
        try await begin(wired)
        wired.remote.failing = false
        wired.remote.holding = true
        let push = Task { await wired.session.handlePush(inForeground: true) }
        try await held(wired)
        let pull = Task { await wired.session.refresh(.pull) }
        try await held(wired, 2)
        wired.remote.release()
        _ = await push.value
        _ = await pull.value
        await wired.session.waitForFetches()
        XCTAssertEqual(wired.remote.fullCount, before + 2)
        XCTAssertEqual(try state(wired).phase, .loading, "the hub is not ready")
    }

    func testAPushAfterTheEndStartsNoFullFetch() async throws {
        let ended = try await makeWired(relay: false)
        try await saveHeartbeat(in: ended)
        try await begin(ended)
        XCTAssertNil(ended.session.firstLoad)
        // Over too, with the list of what is missing still on screen.
        for wired in [ended, try await makeGap()] {
            let before = wired.remote.fullCount
            await push(wired)
            XCTAssertEqual(wired.remote.pushCount, 1)
            XCTAssertEqual(wired.remote.fullCount, before)
        }
    }

    // MARK: - Slow and Stopped

    func testSlowAfter30SecondsAndBack() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await slowTimerSleeps(wired)
        wired.slow.advance(by: .seconds(29))
        XCTAssertTrue(wired.slow.hasSleeper(within: .seconds(1)), "one second left")
        XCTAssertEqual(try state(wired).phase, .loading)
        wired.slow.advance(by: .seconds(1))
        try await pollBounded({ wired.session.firstLoad?.phase == .slow }, "30 s with nothing new are not slow")

        try await save(.workbench, 0..<1, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).phase, .loading, "a page came")

        try await slowTimerSleeps(wired)
        wired.slow.advance(by: .seconds(29))
        // What the transport's handler calls for each attachment within a page.
        wired.session.noteLoadProgress()
        XCTAssertFalse(wired.slow.hasSleeper(within: .seconds(1)), "the attachment ended the old count")
        try await slowTimerSleeps(wired)
        wired.slow.advance(by: .seconds(29))
        XCTAssertTrue(wired.slow.hasSleeper(within: .seconds(1)), "a new count of 30 s")
        XCTAssertEqual(try state(wired).phase, .loading)
        wired.slow.advance(by: .seconds(1))
        try await pollBounded({ wired.session.firstLoad?.phase == .slow }, "the count did not start again")
    }

    func testStoppedAndRetry() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHint(kinds: [.workbench: 4], in: wired)
        try await save(.workbench, 0..<2, in: wired)
        try await tick(wired)
        wired.remote.failing = true
        try await tick(wired)
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))
        XCTAssertFalse(wired.slow.hasSleeper(within: HubSession.firstLoadSlowAfter), "no count while stopped")

        wired.path.set(offline: true)
        try await pollBounded({ wired.session.firstLoad?.phase == .stopped(offline: true) }, "the lost network does not show")

        wired.path.set(offline: false)
        (wired.remote.failing, wired.remote.holding) = (false, true)
        let fetches = wired.remote.depths.count
        let retry = Task { await wired.session.retryFirstLoad() }
        try await held(wired)
        XCTAssertEqual(try state(wired).phase, .loading, "a new fetch takes Stopped away at once")
        XCTAssertEqual(try state(wired).received, 2, "from the same number")
        await wired.session.retryFirstLoad()
        XCTAssertEqual(wired.remote.depths.count, fetches + 1, "a second tap starts no second fetch")
        wired.remote.release()
        await retry.value
        XCTAssertEqual(try state(wired).phase, .loading)
    }

    func testBackgroundStopsTheTimer() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await slowTimerSleeps(wired)
        wired.session.setActive(false)
        XCTAssertFalse(wired.slow.hasSleeper(within: HubSession.firstLoadSlowAfter), "no count while away")
        wired.slow.advance(by: .seconds(300))
        wired.session.refreshFirstLoad()
        XCTAssertEqual(try state(wired).phase, .loading, "five minutes away are not slow")

        wired.session.setActive(true)
        XCTAssertEqual(try state(wired).phase, .loading)
        try await slowTimerSleeps(wired)
        wired.slow.advance(by: .seconds(30))
        try await pollBounded({ wired.session.firstLoad?.phase == .slow }, "the return did not start the count")
    }

    /// The 30 s start again with the retry, also when the load was slow before it stopped.
    func testARetryAfterASlowLoadIsNotSlow() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await slowTimerSleeps(wired)
        wired.slow.advance(by: .seconds(30))
        try await pollBounded({ wired.session.firstLoad?.phase == .slow }, "30 s with nothing new are not slow")
        wired.remote.failing = true
        try await tick(wired)
        XCTAssertEqual(try state(wired).phase, .stopped(offline: false))

        (wired.remote.failing, wired.remote.holding) = (false, true)
        let retry = Task { await wired.session.retryFirstLoad() }
        try await held(wired)
        XCTAssertEqual(try state(wired).phase, .loading)
        try await slowTimerSleeps(wired)
        wired.remote.release()
        await retry.value
        XCTAssertEqual(try state(wired).phase, .loading)
    }

    func testALatePageAfterTheStopStartsNoTimer() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        wired.session.stop()
        XCTAssertNotNil(wired.session.firstLoadTracker)
        wired.session.noteLoadProgress()
        XCTAssertNil(wired.session.firstLoadTracker?.slowTimer)
    }

    // MARK: - The gap

    /// The load ended with the Inbox cards missing.
    private func makeGap() async throws -> Wired {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        try await save(.workbench, 0..<1, in: wired)
        try await saveHint(ready: true, kinds: [.workbench: 1, .inboxCard: 1], missing: [.inboxCard], in: wired)
        try await tick(wired)
        await wired.session.waitForFetches()
        XCTAssertEqual(try state(wired).phase, .gap)
        XCTAssertEqual(try state(wired).rows.map(\.state), [.done, .missing, .empty])
        XCTAssertNotNil(try wired.session.store.firstLoadMark(), "the mark stays")
        return wired
    }

    func testGapWaitsAndClears() async throws {
        let wired = try await makeGap()
        let before = wired.remote.fullCount
        wired.remote.holding = true
        try await saveHint(ready: true, kinds: [.workbench: 1, .inboxCard: 1], in: wired)
        await wired.session.applyBuffered()
        try await held(wired)
        XCTAssertEqual(wired.remote.fullCount, before + 1)
        XCTAssertEqual(try state(wired).phase, .gap, "until the fetch brings the rows")

        try await save(.inboxCard, 0..<1, in: wired)
        wired.remote.release()
        await wired.session.waitForFetches()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertEqual(try wired.session.store.sliceCounts(sinceEpoch: 0)["inbox_card"], 1)
        XCTAssertEqual(wired.remote.fullCount, before + 1)
    }

    /// The key changed under the gap: a ready word of the new one keeps it until its fetch, a not-ready one ends it.
    func testAHigherEpochAndTheGap() async throws {
        let ready = try await makeGap()
        ready.remote.holding = true
        try await saveHint(epoch: 4, ready: true, kinds: [.workbench: 1, .inboxCard: 1], in: ready)
        await ready.session.applyBuffered()
        try await held(ready)
        XCTAssertEqual(try state(ready).phase, .gap, "until the fetch succeeds")
        ready.remote.release()
        await ready.session.waitForFetches()
        XCTAssertNil(ready.session.firstLoad)

        let refill = try await makeGap()
        try await saveHint(epoch: 4, kinds: [.workbench: 1, .inboxCard: 1], in: refill)
        await refill.session.applyBuffered()
        XCTAssertEqual(try state(refill).phase, .loading, "the fill runs again")
    }

    func testAFailedFetchKeepsTheGap() async throws {
        let wired = try await makeGap()
        wired.remote.failing = true
        try await saveHint(ready: true, kinds: [.workbench: 1, .inboxCard: 1], in: wired)
        await wired.session.applyBuffered()
        await wired.session.waitForFetches()
        XCTAssertEqual(try state(wired).phase, .gap)

        wired.remote.failing = false
        try await tick(wired)
        XCTAssertNil(wired.session.firstLoad, "the safety poll's fetch closes it")
    }

    // MARK: - The end of the link

    func testAnUnlinkRemovesTheMark() async throws {
        let bed = try await Bed.make(self, on: .relay, relaySockets: Self.noSocket)
        let linked = try bed.session()
        await linked.waitForBoot()
        try linked.beginFirstLoad(link: Self.link)
        XCTAssertNotNil(linked.firstLoad)
        await bed.root.markRemovedByMac(bed.hubID)
        XCTAssertNil(linked.firstLoad)
        XCTAssertNil(try linked.store.firstLoadMark())

        let wired = try await makeWired()
        try wired.session.beginFirstLoad(link: Self.link)
        await wired.session.freeze()
        try await saveHint(kinds: [.workbench: 1], in: wired)
        await wired.session.feed.peekHeartbeat()
        XCTAssertNotNil(try wired.session.store.firstLoadHint(link: Self.link), "the late hint was read")
        wired.session.refreshFirstLoad()
        XCTAssertNil(wired.session.firstLoad)
        XCTAssertNil(try wired.session.store.firstLoadMark())
    }

    // MARK: - Writes and reads that fail

    func testAMarkThatCannotBeWrittenLeavesNoScreen() async throws {
        let wired = try await makeWired()
        try failMark("INSERT", in: wired.session)
        XCTAssertThrowsError(try wired.session.beginFirstLoad(link: Self.link))
        XCTAssertNil(wired.session.firstLoad)
        try await tick(wired)
        XCTAssertNil(wired.session.firstLoad)
    }

    func testAFailedWriteKeepsThePercentAndTheFlagOnScreen() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        try await saveHint(kinds: [.workbench: 4], in: wired)
        await page(wired, .relay)
        try failMark("INSERT", in: wired.session)
        try await save(.workbench, 0..<2, in: wired)
        await page(wired)
        XCTAssertEqual(try state(wired).percent, 50)
        XCTAssertEqual(try wired.session.store.firstLoadMark()?.percent, 0, "the write failed")

        try await saveHint(kinds: [.workbench: 8], in: wired)
        await page(wired, .relay)
        XCTAssertEqual(try state(wired).percent, 50, "never back")
        wired.session.openFirstLoadEarly()
        XCTAssertTrue(try state(wired).openedEarly)
        try await tick(wired)
        XCTAssertTrue(try state(wired).openedEarly)
    }

    func testAMarkThatCannotBeRemovedNeverBringsTheScreenBack() async throws {
        let wired = try await makeWired(relay: false)
        try await begin(wired)
        try await saveHeartbeat(in: wired)
        try failMark("DELETE", in: wired.session)
        try await tick(wired)
        XCTAssertNil(wired.session.firstLoad, "over, whatever the disk says")
        XCTAssertNotNil(try wired.session.store.firstLoadMark())
        try await tick(wired)
        XCTAssertNil(wired.session.firstLoad)

        try await wired.session.store.writer.write { try $0.execute(sql: "DROP TRIGGER fail_mark_delete") }
        wired.session.refreshFirstLoad()
        XCTAssertNil(try wired.session.store.firstLoadMark(), "the removal is tried again")
    }

    /// The store cannot be read (a locked file): the last state stays on screen.
    func testAFailedReadKeepsTheLastState() async throws {
        let wired = try await makeWired()
        try await begin(wired)
        let shown = try state(wired)
        try await wired.session.store.writer.write { try $0.execute(sql: "ALTER TABLE slice_records RENAME TO slice_records_away") }
        wired.session.refreshFirstLoad()
        XCTAssertEqual(try state(wired), shown)
        try await wired.session.store.writer.write { try $0.execute(sql: "ALTER TABLE slice_records_away RENAME TO slice_records") }
    }
}

/// The network path a test sets.
private final class FakeNetworkPath: NetworkPathReading {
    private struct State {
        var isOffline = false
        var body: (@Sendable () -> Void)?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    var isOffline: Bool { state.withLock { $0.isOffline } }

    func onChange(_ body: @escaping @Sendable () -> Void) {
        state.withLock { $0.body = body }
    }

    func set(offline: Bool) {
        let body = state.withLock { state in
            state.isOffline = offline
            return state.body
        }
        body?()
    }
}

/// Answers one read of a data zone from a cursor with `TOKEN_EXPIRED`, as a relay that dropped old tombstones does.
private final class ExpiringHTTP: @unchecked Sendable {
    private struct State {
        var armed = false
        var expired = false
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    var didExpire: Bool { state.withLock { $0.expired } }

    func expireNextDataPage() {
        state.withLock { $0.armed = true }
    }

    func wrap(_ inner: any RelayHTTP) -> any RelayHTTP { Wrapped(inner: inner, expiry: self) }

    private func refuses(_ body: Data) -> Bool {
        guard let request = try? Relay_V1_Request(serializedBytes: body), case .changes(let changes)? = request.op,
              changes.zone.hasPrefix("data/"), changes.sinceSeq > 0 else { return false }
        return state.withLock { state in
            guard state.armed else { return false }
            (state.armed, state.expired) = (false, true)
            return true
        }
    }

    private struct Wrapped: RelayHTTP {
        let inner: any RelayHTTP
        let expiry: ExpiringHTTP

        func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
            guard expiry.refuses(body) else { return try await inner.post(url, body: body, headers: headers) }
            var response = Relay_V1_Response()
            response.error.code = .tokenExpired
            return (410, try response.serializedData())
        }

        func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
            try await inner.put(url, file: file, headers: headers)
        }

        func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
            try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
        }
    }
}
