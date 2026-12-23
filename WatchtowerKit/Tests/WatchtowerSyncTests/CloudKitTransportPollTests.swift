import CloudKit
import XCTest
@testable import WatchtowerSync

/// `pull()` polls every zone of its scope straight from the server: the
/// CKSyncEngine fetches only the zones a delivered push named, so without
/// the poll a manual pull reaches nothing.
final class CloudKitTransportPollTests: XCTestCase {
    private let owner = "_acme-owner-record"
    private var shared: CloudDatabaseScope { .shared(ownerName: owner) }
    private var sharedZones: HubZones { .test(shared) }

    private func ckRecord(_ name: String, zone: CloudZoneID, scope: CloudDatabaseScope = .private) -> CKRecord {
        CloudKitTransport.ckRecord(
            from: CloudRecord(recordName: name, zone: zone, kind: "action", modifiedAt: Date(), payload: Data("{}".utf8)),
            in: HubZones.test(scope).zoneID(for: zone),
            systemFields: nil
        )
    }

    private func page(
        _ records: [CKRecord] = [],
        deletions: [CKRecord.ID] = [],
        token: String,
        moreComing: Bool = false
    ) -> Result<PolledZoneChanges, Error> {
        .success(PolledZoneChanges(
            modifications: records, deletions: deletions, changeToken: Data(token.utf8), moreComing: moreComing
        ))
    }

    func testPullPollsEveryZoneOfThePrivateScope() async throws {
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: try .inMemory(), engine: engine)

        try await transport.pull()

        XCTAssertEqual(engine.fetchCount, 1, "the engine still fetches what it knows about")
        XCTAssertEqual(engine.zoneFetches, CloudZoneID.allCases.map {
            FakeSyncEngine.ZoneFetch(zoneID: HubZones.test().zoneID(for: $0), token: nil)
        })
    }

    func testPullPollsTheOwnersSharedZones() async throws {
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine)

        try await transport.pull()

        XCTAssertEqual(engine.zoneFetches.map(\.zoneID), CloudZoneID.allCases.map { sharedZones.zoneID(for: $0) })
        XCTAssertTrue(engine.zoneFetches.allSatisfy { $0.zoneID.ownerName == owner })
    }

    func testTheNextPullResumesFromTheStoredTokens() async throws {
        let store = try TransportStore.inMemory()
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: store, engine: engine)

        try await transport.pull()
        try await transport.pull()

        let second = engine.zoneFetches.suffix(2)
        XCTAssertEqual(second.map(\.token), [Data("\(HubZones.testDataZoneName)-1".utf8), Data("\(HubZones.testRelayZoneName)-1".utf8)])
        XCTAssertEqual(try store.pollToken(zone: .relay), Data("\(HubZones.testRelayZoneName)-2".utf8))
    }

    func testPolledRecordsAreBufferedForConsumers() async throws {
        let store = try TransportStore.inMemory()
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(page([ckRecord("device-1", zone: .relay)], token: "r1", moreComing: true), zoneName: HubZones.testRelayZoneName)
        engine.enqueueZonePage(page([ckRecord("action-2", zone: .relay)], token: "r2"), zoneName: HubZones.testRelayZoneName)
        let transport = await CloudKitTransport.testing(store: store, engine: engine)

        try await transport.pull()

        let batch = try await transport.changes(in: .relay, since: nil)
        XCTAssertEqual(batch.changed.map(\.recordName), ["device-1", "action-2"])
        XCTAssertEqual(engine.zoneFetches.filter { $0.zoneID.zoneName == HubZones.testRelayZoneName }.map(\.token), [nil, Data("r1".utf8)],
                       "a page with more coming is followed at once")
        XCTAssertEqual(try store.pollToken(zone: .relay), Data("r2".utf8))
        XCTAssertNotNil(try store.systemFields(recordName: "device-1", zone: .relay))
    }

    func testPolledDeletionIsBufferedOnlyForAKnownRecord() async throws {
        let store = try TransportStore.inMemory()
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: store, engine: engine)
        _ = await transport.bufferFetched(modifications: [ckRecord("known", zone: .relay)], deletions: [])
        let relay = HubZones.test().zoneID(for: .relay)
        engine.enqueueZonePage(page(deletions: [
            CKRecord.ID(recordName: "known", zoneID: relay),
            CKRecord.ID(recordName: "never-seen", zoneID: relay)
        ], token: "r1"), zoneName: HubZones.testRelayZoneName)

        try await transport.pull()

        let batch = try await transport.changes(in: .relay, since: nil)
        XCTAssertEqual(batch.deletedRecordNames, ["known"])
    }

    func testExpiredPollTokenRestartsTheZoneFromTheBeginning() async throws {
        let store = try TransportStore.inMemory()
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: store, engine: engine)
        try await transport.pull()
        engine.enqueueZonePage(.failure(CKError(.changeTokenExpired)), zoneName: HubZones.testRelayZoneName)

        try await transport.pull()
        XCTAssertNil(try store.pollToken(zone: .relay))
        try await transport.pull()

        XCTAssertEqual(engine.zoneFetches.last, FakeSyncEngine.ZoneFetch(
            zoneID: HubZones.test().zoneID(for: .relay), token: nil
        ))
    }

    func testPrivateScopeMissingZoneOnThePollIsQuiet() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(.failure(CKError(.zoneNotFound)), zoneName: HubZones.testDataZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), engine: engine)

        try await transport.pull()

        XCTAssertEqual(engine.zoneFetches.map(\.zoneID.zoneName), [HubZones.testDataZoneName, HubZones.testRelayZoneName],
                       "a zone the engine has not created yet does not stop the other zone's poll")
    }

    func testSharedScopeMissingZoneOnThePollUnlinks() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(.failure(CKError(.zoneNotFound)), zoneName: HubZones.testDataZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine)
        let collected = Collector<TransportEvent>()
        await transport.setEventHandler { collected.append($0) }

        try await transport.pull()
        try await transport.pull()

        XCTAssertEqual(collected.values, [.unlinked])
        XCTAssertEqual(engine.zoneFetches.count, 1, "nothing is polled once unlinked")
    }

    func testThrottledPollSkipsPullsUntilTheWaitEnds() async throws {
        let clock = TestClock()
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(
            .failure(CKError(.requestRateLimited, userInfo: [CKErrorRetryAfterKey: 30.0])), zoneName: HubZones.testDataZoneName
        )
        let transport = await CloudKitTransport.testing(store: try .inMemory(), engine: engine, clock: clock) { _ in
            await untilCancelled()
        }
        addTeardownBlock { await transport.retryTask?.cancel() }

        try await transport.pull()
        XCTAssertEqual(engine.zoneFetches.count, 1, "the throttle stops the poll at once")
        try await transport.pull()
        XCTAssertEqual(engine.fetchCount, 1, "no fetch while throttled")

        clock.advance(31)
        try await transport.pull()
        XCTAssertEqual(engine.fetchCount, 2)
        XCTAssertEqual(engine.zoneFetches.count, 3)
    }

    func testOtherPollErrorsAreThrown() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(.failure(CKError(.serverRejectedRequest)), zoneName: HubZones.testDataZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), engine: engine)

        do {
            try await transport.pull()
            XCTFail("an unhandled poll error must surface")
        } catch let error as CKError {
            XCTAssertEqual(error.code, .serverRejectedRequest)
        }
    }

    func testAFailedEngineFetchSkipsThePoll() async throws {
        let engine = FakeSyncEngine(fetchErrors: [CKError(.serverRejectedRequest)])
        let transport = await CloudKitTransport.testing(store: try .inMemory(), engine: engine)

        _ = try? await transport.pull()

        XCTAssertTrue(engine.zoneFetches.isEmpty)
    }

    func testAStoppedTransportDoesNotPoll() async throws {
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: try .inMemory(), engine: engine)
        await transport.stop()

        try await transport.pull()

        XCTAssertTrue(engine.zoneFetches.isEmpty)
    }

    func testWipeAndZoneEvictionForgetPollTokens() throws {
        let store = try TransportStore.inMemory()
        try store.setPollToken(Data("d".utf8), zone: .data)
        try store.setPollToken(Data("r".utf8), zone: .relay)

        try store.evictZone(.relay)
        XCTAssertNil(try store.pollToken(zone: .relay))
        XCTAssertEqual(try store.pollToken(zone: .data), Data("d".utf8))

        try store.wipe()
        XCTAssertNil(try store.pollToken(zone: .data))
    }

    // MARK: - #2189: the link flow knows whether a pull read the data zone

    func testAPullThatPollsTheDataZoneToItsEndIsCounted() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(page(token: "d1", moreComing: true), zoneName: HubZones.testDataZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine)

        try await transport.pull()

        let completed = await transport.dataZonePollsCompleted
        XCTAssertEqual(completed, 1, "once, at the last page")
    }

    func testAThrottledPullReturnsWithoutCounting() async throws {
        let engine = FakeSyncEngine(fetchErrors: [CKError(.zoneBusy)])
        // The throttle holds for the test: its retry never fires.
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine) { _ in
            try? await Task.sleep(for: .seconds(3_600))
        }

        try await transport.pull()
        try await transport.pull()

        let completed = await transport.dataZonePollsCompleted
        XCTAssertEqual(completed, 0, "the throttle skipped the poll, and then the pull")
    }

    /// #3119: a pull says whether it read: the throttle its fetch met, and the throttle that skips the next one, are
    /// `.held`; an unthrottled pull is `.read`.
    func testAPullReportsAThrottleAsHeld() async throws {
        let engine = FakeSyncEngine(fetchErrors: [CKError(.zoneBusy)])
        // The throttle holds for the test: its retry never fires.
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine) { _ in
            try? await Task.sleep(for: .seconds(3_600))
        }
        let throttled = try await transport.pullReporting()
        let skipped = try await transport.pullReporting()
        XCTAssertEqual(throttled, .held, "the fetch met the throttle")
        XCTAssertEqual(skipped, .held, "the throttle skipped the pull")

        let clean = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: FakeSyncEngine())
        let read = try await clean.pullReporting()
        XCTAssertEqual(read, .read)
    }

    /// #3119 review round 3: a poll whose zone token expired (reset, then the pass stops) read no zone to its end:
    /// `.held`, and a pull that joined it gets the same verdict. The next pull reads every zone: `.read`.
    func testAnExpiredPollTokenIsHeldForTheJoinedPullToo() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(.failure(CKError(.changeTokenExpired)), zoneName: HubZones.testDataZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine)
        let joined = JoinedPull()
        engine.onNextFetch {
            joined.set(Task { try await transport.pullReporting() })
            for _ in 0..<10_000 where await transport.pullJoins == 0 { await Task.yield() }
        }

        let first = try await transport.pullReporting()
        let second = try await XCTUnwrap(joined.task).value

        XCTAssertEqual(first, .held, "the data zone's poll did not finish")
        XCTAssertEqual(second, .held, "the joined pull has the running pull's verdict")
        let joins = await transport.pullJoins
        XCTAssertEqual(joins, 1)
        let read = try await transport.pullReporting()
        XCTAssertEqual(read, .read, "the token reset, this poll reads every zone")
    }

    func testADataZonePollCutShortIsNotCounted() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(.failure(CKError(.zoneBusy)), zoneName: HubZones.testDataZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine) { _ in
            try? await Task.sleep(for: .seconds(3_600))
        }

        try await transport.pull()

        let completed = await transport.dataZonePollsCompleted
        XCTAssertEqual(completed, 0)
    }

    /// A throttle a direct call (#2189) installs while the engine's fetch runs outlives that fetch's success.
    func testAnEngineFetchKeepsAThrottleSetDuringIt() async throws {
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine) { _ in
            try? await Task.sleep(for: .seconds(3_600))
        }
        let keybox = CKRecord.ID(recordName: "keybox-DEVICE", zoneID: sharedZones.zoneID(for: .data))
        engine.onNextFetch {
            await transport.applyDirectCallFailure(
                CKError(.requestRateLimited, userInfo: [CKErrorRetryAfterKey: 30.0]), recordID: keybox)
        }

        try await transport.pull()

        let throttled = await transport.throttledUntil
        XCTAssertNotNil(throttled, "the engine's success did not clear it")
    }

    /// The data zone polled to its end, then the relay zone's `zoneNotFound` unlinked the phone: the pull returns
    /// normally with the poll counted, so the link flow also checks `isUnlinked` (`HubSession.refreshForLink`).
    func testARelayZoneGoneAfterTheDataZoneCountsTheDataPollAndUnlinks() async throws {
        let engine = FakeSyncEngine()
        engine.enqueueZonePage(.failure(CKError(.zoneNotFound)), zoneName: HubZones.testRelayZoneName)
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine)

        try await transport.pull()

        let completed = await transport.dataZonePollsCompleted
        let unlinked = await transport.isUnlinked
        XCTAssertEqual(completed, 1)
        XCTAssertTrue(unlinked)
    }

    /// The refetch after an expired token keeps a throttle another request set while it ran.
    func testARefetchKeepsAThrottleSetDuringIt() async throws {
        let engine = FakeSyncEngine(fetchErrors: [CKError(.changeTokenExpired)])
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine) { _ in
            try? await Task.sleep(for: .seconds(3_600))
        }
        engine.onNextFetch {
            // The first fetch throws the expired token; the refetch is the next one.
            engine.onNextFetch { _ = await transport.applyThrottle(from: [CKError(.zoneBusy)]) }
        }

        try await transport.pull()

        XCTAssertEqual(engine.fetchCount, 2, "the fetch and its refetch")
        let throttled = await transport.throttledUntil
        XCTAssertNotNil(throttled, "the refetch's success did not clear it")
    }

    func testThePullCountsTheRelayZonePollApart() async throws {
        let engine = FakeSyncEngine()
        let transport = await CloudKitTransport.testing(store: try .inMemory(), scope: shared, engine: engine)
        try await transport.pull()
        let relay = await transport.relayZonePollsCompleted
        XCTAssertEqual(relay, 1)

        engine.enqueueZonePage(.failure(CKError(.serverRejectedRequest)), zoneName: HubZones.testRelayZoneName)
        _ = try? await transport.pull()
        let data = await transport.dataZonePollsCompleted
        let relayAfter = await transport.relayZonePollsCompleted
        XCTAssertEqual(data, 2, "the data zone read again")
        XCTAssertEqual(relayAfter, 1, "the mailbox was not")
    }
}

/// The pull a test starts from inside the engine's fetch, to join the running one.
private final class JoinedPull: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: Task<PullReach, any Error>?

    var task: Task<PullReach, any Error>? { lock.withLock { stored } }

    func set(_ task: Task<PullReach, any Error>) { lock.withLock { stored = task } }
}
