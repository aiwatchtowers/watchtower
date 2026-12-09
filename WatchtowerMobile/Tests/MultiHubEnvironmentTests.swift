import Foundation
import GRDB
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// One phone, several Macs (multi-hub spec §5.3): `AppEnvironment` holds a
/// `HubSession` per hub. The session on screen polls every minute and the
/// others every five (every minute while they have something on its way),
/// the scene phase reaches every session, a push reaches the sessions of
/// its database only, the forwarded per-hub API follows the active hub, the
/// app badge sums the open asks of every hub, and each session sweeps only
/// its own recordings folder.
@MainActor
final class MultiHubEnvironmentTests: XCTestCase {
    /// Every safety-poll wait each session asked for, by hub.
    private var sleeps: [String: [Duration]] = [:]
    private let device = LinkedDevice(
        deviceID: TestPhone.deviceID(),
        name: "Acme iPhone",
        model: "iPhone",
        appVersion: "1.0",
        scope: .private,
        userRecordName: "_owner-acme"
    )

    /// A throwaway base folder for the hubs' files.
    private func makeBase() throws -> URL {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("multi-hub-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        return base
    }

    private func paths(_ base: URL) -> HubPaths {
        HubPaths(
            groupDirectory: base.appendingPathComponent("g"),
            localDirectory: base.appendingPathComponent("l"),
            recordingsBase: base.appendingPathComponent("r")
        )
    }

    /// A cloudKit-kind session on `hubID`'s files over an in-memory
    /// transport, whose safety poll records each wait and then waits for
    /// good (each wait is the one the poll asked for).
    private func makeSession(
        _ hubID: String,
        base: URL,
        transport: InMemoryCloudTransport = InMemoryCloudTransport(),
        route: HubRoute? = nil,
        clock: MutableClock = MutableClock(),
        remote: RemoteFetchRecorder? = nil,
        keys: PhoneKeys?? = nil,
        startsActive: Bool = true
    ) throws -> HubSession {
        let paths = paths(base)
        try paths.prepare(hubID)
        let engine = FakeAudioEngine()
        let recorderClock = FakeClock()
        let remoteFetch: (@Sendable (RemoteFetchDepth) async throws -> Void)? = remote.map { remote in
            { try await remote.fetch($0) }
        }
        let sleep: @Sendable (Duration) async throws -> Void = { [weak self] duration in
            await MainActor.run { self?.sleeps[hubID, default: []].append(duration) }
            try await sleepUntilCancelled()
        }
        let session = try HubSession(
            transport: transport,
            replicaPath: paths.replicaPath(hubID),
            backend: .live,
            hubID: hubID,
            linkedDevice: device,
            // The test hub's keys whatever the hub id: tests seal through the test hub.
            keys: try keys ?? TestHub.keys(hubID),
            defaults: try makeDefaults(),
            recordingsDirectory: paths.recordingsDirectory(hubID),
            hold: RecordingHold(directory: paths.holdDirectory),
            route: route,
            startsActive: startsActive,
            makeRecorder: { uploader in
                PhoneRecorderController(
                    uploader: uploader, engine: engine, notificationCenter: NotificationCenter(),
                    now: { recorderClock.now }, tickInterval: nil
                )
            },
            now: { clock.now },
            remoteFetch: remoteFetch,
            sleep: sleep
        )
        addTeardownBlock { @MainActor in session.stop() }
        return session
    }

    /// An environment over `sessions`, the first one active.
    private func makeEnvironment(
        _ sessions: [HubSession],
        setBadge: @escaping @MainActor (Int) -> Void = { _ in }
    ) throws -> AppEnvironment {
        let env = AppEnvironment(backend: .live, defaults: try makeDefaults(), setBadge: setBadge)
        for session in sessions {
            env.add(session)
        }
        if let first = sessions.first {
            env.activate(first.hubID)
        }
        return env
    }

    private func bootAll(_ env: AppEnvironment) async throws {
        await env.waitForBoot()
        try await poll({ env.sessions.values.allSatisfy(\.isLooping) }, "a session did not start its safety poll")
    }

    private func workbench(_ name: String) throws -> CloudRecord {
        try DemoSeed.record(kind: .workbench, id: 1, json: DemoSeed.JSON.workbench(1, ["name": name]), modifiedAt: Date())
    }

    private func openAsk(_ id: Int64) throws -> CloudRecord {
        try DemoSeed.record(kind: .ownerAsk, id: id, json: DemoSeed.JSON.ask(id, workbench: 1), modifiedAt: Date())
    }

    // MARK: - Cadence

    func testTheActiveSessionPollsEveryMinuteAndTheOthersEveryFiveMinutes() async throws {
        let base = try makeBase()
        let hubA = try makeSession(TestHub.hubA, base: base)
        let hubB = try makeSession(TestHub.hubB, base: base)
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)
        try await poll({ self.sleeps[TestHub.hubA]?.last != nil && self.sleeps[TestHub.hubB]?.last != nil }, "a poll never waited")
        XCTAssertEqual(sleeps[TestHub.hubA], [.seconds(60)])
        XCTAssertEqual(sleeps[TestHub.hubB], [.seconds(300)])
        XCTAssertEqual(hubA.role, .active)
        XCTAssertEqual(hubB.role, .inactive)

        env.activate(TestHub.hubB)

        try await poll({ self.sleeps[TestHub.hubB]?.count == 2 && self.sleeps[TestHub.hubA]?.count == 2 }, "the roles set no new wait")
        XCTAssertEqual(sleeps[TestHub.hubB]?.last, .seconds(60))
        XCTAssertEqual(sleeps[TestHub.hubA]?.last, .seconds(300))
        XCTAssertEqual(env.activeHubID, TestHub.hubB)
    }

    func testAnInactiveSessionWithUnsentActionsPollsEveryMinute() async throws {
        let base = try makeBase()
        let hubA = try makeSession(TestHub.hubA, base: base)
        let hubB = try makeSession(TestHub.hubB, base: base)
        let env = try makeEnvironment([hubB, hubA])
        try await bootAll(env)
        let pending = await hubB.hasPendingWork
        XCTAssertFalse(pending)

        let target = try XCTUnwrap(try demoSnapshot(now: Date()).targets.first { $0.id == 415 })
        try await hubB.boardWriter.setStatus(.done, on: target)
        let queued = await hubB.hasPendingWork
        XCTAssertTrue(queued, "the status change waits for the tower")
        env.activate(TestHub.hubA)

        try await poll({ self.sleeps[TestHub.hubB]?.count == 2 }, "hub-b's poll did not restart")
        XCTAssertEqual(sleeps[TestHub.hubB]?.last, .seconds(60), "unsent work keeps the minute")
        XCTAssertEqual(hubB.role, .inactive)
    }

    // MARK: - Scene phase

    func testBackgroundPausesEverySessionAndTheReturnFetchesOnlyWhatIsDue() async throws {
        let base = try makeBase()
        let clock = MutableClock()
        let hubA = try makeSession(TestHub.hubA, base: base, clock: clock)
        let hubB = try makeSession(TestHub.hubB, base: base, clock: clock)
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)

        env.setActive(false)
        XCTAssertFalse(hubA.isLooping)
        XCTAssertFalse(hubB.isLooping)

        clock.advance(10)
        var cyclesA = hubA.fetchCycles
        var cyclesB = hubB.fetchCycles
        env.setActive(true)
        XCTAssertTrue(hubA.isLooping)
        XCTAssertTrue(hubB.isLooping)
        XCTAssertEqual(hubA.fetchCycles, cyclesA + 1, "the hub on screen fetches on the return")
        XCTAssertEqual(hubB.fetchCycles, cyclesB, "an inactive hub fetched under five minutes ago waits")

        try await poll({ hubA.lastSyncAt == clock.now }, "the return fetch did not land")
        clock.advance(301)
        cyclesA = hubA.fetchCycles
        cyclesB = hubB.fetchCycles
        env.setActive(false)
        env.setActive(true)
        XCTAssertEqual(hubA.fetchCycles, cyclesA + 1)
        XCTAssertEqual(hubB.fetchCycles, cyclesB + 1, "five minutes on, the inactive hub fetches too")
    }

    // MARK: - Pushes

    func testAPushReachesTheSessionsOfItsScopeOnly() async throws {
        let base = try makeBase()
        let remoteA = RemoteFetchRecorder()
        let remoteB = RemoteFetchRecorder()
        let transportB = InMemoryCloudTransport()
        let hubA = try makeSession(TestHub.hubA, base: base, route: .cloudKit(.private), remote: remoteA)
        let hubB = try makeSession(
            TestHub.hubB, base: base, transport: transportB, route: .cloudKit(.shared(ownerName: "_owner-acme")), remote: remoteB
        )
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)

        let shared = await env.handlePush(inForeground: true, scope: .shared)
        XCTAssertEqual(shared, .noData)
        XCTAssertEqual(remoteA.pushCount, 0, "a shared-database push leaves the private hub alone")
        XCTAssertEqual(remoteB.pushCount, 1)

        try await TestHub.hub(over: transportB, TestHub.hubB).save([try workbench("Home")])
        let any = await env.handlePush(inForeground: true, scope: nil)
        XCTAssertEqual(any, .newData, "one hub brought something")
        XCTAssertEqual(remoteA.pushCount, 1, "an unknown scope reaches every hub")
        XCTAssertEqual(remoteB.pushCount, 2)

        remoteA.failing = true
        remoteB.failing = true
        let failed = await env.handlePush(inForeground: true, scope: nil)
        XCTAssertEqual(failed, .failed, "every hub failed")
        remoteB.failing = false
        let mixed = await env.handlePush(inForeground: true, scope: nil)
        XCTAssertEqual(mixed, .noData, "one failure among no news is no news")

        let empty = AppEnvironment(backend: .live, defaults: try makeDefaults()) { _ in }
        let none = await empty.handlePush(inForeground: false, scope: .private)
        XCTAssertEqual(none, .noData)
    }

    /// A push launching the app into the background (#219): the hub of the
    /// push's database serves it with the light launch fetch; a hub of
    /// another database fetches nothing (no full launch fetch, no zone
    /// poll) until the first activation, which fetches it in full.
    func testAPushLaunchDefersTheLaunchFetchOfTheOtherDatabasesHubs() async throws {
        let base = try makeBase()
        let remoteA = RemoteFetchRecorder()
        let remoteB = RemoteFetchRecorder()
        let hubA = try makeSession(TestHub.hubA, base: base, route: .cloudKit(.private), remote: remoteA, startsActive: false)
        let hubB = try makeSession(
            TestHub.hubB, base: base, route: .cloudKit(.shared(ownerName: "_owner-acme")), remote: remoteB, startsActive: false
        )
        let env = try makeEnvironment([hubA, hubB])
        let arrivedAt = Date()

        _ = await env.handlePush(at: arrivedAt, inForeground: false, scope: .shared)
        await env.waitForBoot()

        XCTAssertEqual(remoteB.depths, [.push(since: arrivedAt, pollOnFallback: false)], "the push's hub: one light launch fetch")
        XCTAssertEqual(remoteA.depths, [], "the other database's hub fetches nothing in the background")
        XCTAssertTrue(hubA.isBootstrapped)
        XCTAssertFalse(hubA.isLooping)

        env.setActive(true)
        try await poll({ remoteA.fullCount == 1 && remoteB.fullCount == 1 }, "the first activation did not fetch both hubs in full")
    }

    func testPushCompletionServesEverySessionOnTheMultiHubEnvironment() async throws {
        let base = try makeBase()
        let transportA = InMemoryCloudTransport()
        let remoteA = RemoteFetchRecorder()
        let remoteB = RemoteFetchRecorder()
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transportA, remote: remoteA)
        let hubB = try makeSession(TestHub.hubB, base: base, remote: remoteB)
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)
        try await TestHub.hub(over: transportA, TestHub.hubA).save([try workbench("Acme")])
        let tasks = FakeBackgroundTasks()
        var completions: [FetchOutcome] = []

        PushCompletion.serve(
            env, arrivedAt: Date(), inForeground: false, scope: nil,
            startWork: BackgroundWork.starter(runner: tasks, suspension: DatabaseSuspension { _ in }) { true },
            sleep: { _ in try await sleepUntilCancelled() },
            completion: { completions.append($0) }
        )

        XCTAssertEqual(tasks.begun, ["silent-push-fetch"])
        try await poll({ completions.count == 1 }, "the push never completed")
        XCTAssertEqual(completions, [.newData], "the merged outcome, once")
        XCTAssertEqual(remoteA.pushCount, 1)
        XCTAssertEqual(remoteB.pushCount, 1)
        try await poll({ tasks.ended.count == 1 }, "the push's work never ended")
    }

    // MARK: - Forwarding

    func testActivateSwitchesWhatTheForwardedPropertiesRead() async throws {
        let base = try makeBase()
        let transportA = InMemoryCloudTransport()
        let transportB = InMemoryCloudTransport()
        try await TestHub.hub(over: transportA, TestHub.hubA).save([try workbench("Acme")])
        try await TestHub.hub(over: transportB, TestHub.hubB).save([try workbench("Home")])
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transportA)
        let hubB = try makeSession(TestHub.hubB, base: base, transport: transportB)
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)

        let fetched = await env.refreshAll(.pull)
        XCTAssertTrue(fetched)
        try await poll({ env.workbenchReplica.snapshot.workbenches.map(\.name) == ["Acme"] }, "hub-a's board is not shown")
        XCTAssertTrue(env.store === hubA.store)

        env.activate(TestHub.hubB)

        try await poll({ env.workbenchReplica.snapshot.workbenches.map(\.name) == ["Home"] }, "hub-b's board is not shown")
        XCTAssertTrue(env.askDrafts === hubB.askDrafts)
        XCTAssertTrue(env.store === hubB.store)
        XCTAssertTrue(env.recorder === hubB.recorder, "no capture runs: the active hub's recorder")
        XCTAssertTrue(env.deviceSettings === hubB.deviceSettings)
    }

    func testRefreshAllRefreshesEverySession() async throws {
        let base = try makeBase()
        let clock = MutableClock()
        let remoteB = RemoteFetchRecorder()
        let hubA = try makeSession(TestHub.hubA, base: base, clock: clock)
        let hubB = try makeSession(TestHub.hubB, base: base, clock: clock, remote: remoteB)
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)
        clock.advance(60)

        let fetched = await env.refreshAll(.pull)

        XCTAssertTrue(fetched)
        XCTAssertEqual(hubA.lastSyncAt, clock.now)
        XCTAssertEqual(hubB.lastSyncAt, clock.now)

        remoteB.failing = true
        clock.advance(60)
        let partly = await env.refreshAll(.pull)
        XCTAssertTrue(partly, "one hub fetched")
        XCTAssertEqual(hubA.lastSyncAt, clock.now)
        XCTAssertNotEqual(hubB.lastSyncAt, clock.now)
        XCTAssertNotNil(hubB.lastFetchError, "the hub's row shows why")
        XCTAssertNil(hubA.lastFetchError)

        remoteB.failing = false
        _ = await env.refreshAll(.pull)
        XCTAssertNil(hubB.lastFetchError, "a successful fetch clears it")
    }

    /// Every successful fetch leaves the Mac's heartbeat on the session.
    func testAFetchReadsTheHeartbeat() async throws {
        let base = try makeBase()
        let transport = InMemoryCloudTransport()
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transport)
        let env = try makeEnvironment([hubA])
        try await bootAll(env)
        XCTAssertNil(hubA.heartbeat, "no heartbeat published yet")

        let now = Date()
        let heartbeat = HeartbeatPayload(
            updatedAt: now, appVersion: "1.0", hubID: TestHub.hubA, macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [],
            enabledAt: now, ownerUser: "_owner-acme", sharing: .none
        )
        try await TestHub.hub(over: transport, TestHub.hubA).save([try CloudRecordFactory.record(for: heartbeat, modifiedAt: now)])
        var seenInOnFetched: String?
        hubA.onFetched = { [weak hubA] in seenInOnFetched = hubA?.heartbeat?.macName }
        _ = await env.refreshAll(.pull)

        XCTAssertEqual(hubA.heartbeat?.hubID, TestHub.hubA)
        XCTAssertEqual(seenInOnFetched, "Acme Mac", "read before onFetched")
    }

    /// A frozen session stops for good and sends nothing, but its replica
    /// stays readable.
    func testAFrozenSessionKeepsItsReplicaAndFetchesNothing() async throws {
        let base = try makeBase()
        let transport = InMemoryCloudTransport()
        try await TestHub.hub(over: transport, TestHub.hubA).save([try workbench("Acme")])
        let remote = RemoteFetchRecorder()
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transport, remote: remote)
        let env = try makeEnvironment([hubA])
        try await bootAll(env)
        let fetches = remote.depths.count

        await hubA.freeze()

        XCTAssertFalse(hubA.isLooping)
        XCTAssertFalse(hubA.writesAllowed)
        XCTAssertEqual(hubA.linkedDevice, device, "the link stands")
        let pushed = await env.handlePush(inForeground: true, scope: nil)
        XCTAssertEqual(pushed, .noData)
        XCTAssertEqual(remote.depths.count, fetches, "a frozen session fetches nothing")
        env.setActive(false)
        env.setActive(true)
        XCTAssertFalse(hubA.isLooping, "the return to the foreground does not wake it")
        let rows = try await hubA.store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        XCTAssertEqual(rows, 1, "the replica stays readable")
        do {
            _ = try await hubA.outbox.enqueue(kind: .targetDone, entityRecordName: "workbench_target-415")
            XCTFail("a frozen session sends nothing")
        } catch {
            XCTAssertEqual(error as? ActionOutboxError, .notLinked)
        }
    }

    /// Ruling 6: removing the active session leaves no active hub behind
    /// (the root activates the next one first; with none, onboarding).
    func testRemovingTheActiveSessionLeavesNoDanglingActiveHub() throws {
        let base = try makeBase()
        let hubA = try makeSession(TestHub.hubA, base: base)
        let hubB = try makeSession(TestHub.hubB, base: base)
        let env = try makeEnvironment([hubA, hubB])

        env.remove(TestHub.hubB)
        XCTAssertEqual(env.activeHubID, TestHub.hubA, "an inactive removal leaves the active hub")
        env.remove(TestHub.hubA)

        XCTAssertNil(env.activeHubID)
        XCTAssertNil(env.active)
    }

    // MARK: - The badge

    func testTheBadgeIsTheSumOfOpenAsksAcrossSessions() async throws {
        let base = try makeBase()
        let transportA = InMemoryCloudTransport()
        let transportB = InMemoryCloudTransport()
        try await TestHub.hub(over: transportA, TestHub.hubA).save([try openAsk(11)])
        try await TestHub.hub(over: transportB, TestHub.hubB).save([try openAsk(21), try openAsk(22)])
        var badges: [Int] = []
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transportA)
        let hubB = try makeSession(TestHub.hubB, base: base, transport: transportB)
        let env = try makeEnvironment([hubA, hubB]) { badges.append($0) }
        try await bootAll(env)

        try await poll({ badges.last == 3 }, "the badge is not the sum: \(badges)")
        XCTAssertEqual(env.openAskTotal, 3)

        try await TestHub.hub(over: transportB, TestHub.hubB).delete(recordNames: [SliceKind.ownerAsk.recordName(id: "22")], in: .data)
        _ = await env.refreshAll(.pull)

        try await poll({ badges.last == 2 }, "the answered ask still counts: \(badges)")
        XCTAssertFalse(badges.contains(0), "ruling 7: never written as 0 before any hub has hydrated: \(badges)")
        XCTAssertEqual(zip(badges, badges.dropFirst()).filter { $0 == $1 }.count, 0, "never set to the same total twice: \(badges)")
    }

    /// A failed session the phone can continue counts in the badge while
    /// typing is on and the hub takes writes (#1785 follow-up): the toggle
    /// and a freeze take it out, through the hub session's own state.
    func testAFailedSessionToContinueFollowsTypingAndTheFreeze() async throws {
        let base = try makeBase()
        let transport = InMemoryCloudTransport()
        let grant = DeviceGrant(
            deviceID: device.deviceID, hubID: TestHub.acme, name: device.name, scope: .private, linked: true,
            typingAllowed: true, startSessionsAllowed: true
        )
        try await TestHub.hub(over: transport, TestHub.acme).save([
            try workbench("Acme"), try openAsk(11),
            try DemoSeed.record(kind: .terminalSession, id: 16, json: DemoSeed.JSON.session(16, workbench: 1, [
                "state_kind": "failed", "state_caption": "Error: rate limit", "state_tone": "red"
            ]), modifiedAt: Date()),
            try TestPhone.grantRecord(grant, keys: TestPhone.keyboxKeys(), modifiedAt: Date())
        ])
        var badges: [Int] = []
        let hub = try makeSession(TestHub.acme, base: base, transport: transport)
        let env = try makeEnvironment([hub]) { badges.append($0) }
        try await bootAll(env)
        try await poll({ hub.workbenchReplica.snapshot.session(16) != nil && !hub.workbenchReplica.snapshot.grants.isEmpty },
                       "the session and grant never hydrated")
        XCTAssertEqual(env.openAskTotal, 1, "typing off: the ask only")

        await hub.deviceSettings.setTypingRequested(true)
        XCTAssertTrue(hub.deviceSettings.typingRequested, "the toggle's write failed")
        try await poll({ env.openAskTotal == 2 }, "the toggle on did not count the failed session: \(badges)")
        XCTAssertEqual(hub.workbenchReplica.waitingCount, 2, "the Now tab's badge")

        await hub.deviceSettings.setTypingRequested(false)
        try await poll({ hub.workbenchReplica.waitingCount == 1 }, "the toggle off still counts it")
        await hub.deviceSettings.setTypingRequested(true)
        try await poll({ hub.workbenchReplica.waitingCount == 2 }, "the toggle on again")

        await hub.freeze(as: device)
        try await poll({ hub.workbenchReplica.waitingCount == 1 }, "a frozen hub cannot take Continue, yet it counts")
        XCTAssertEqual(env.openAskTotal, 0, "a frozen hub leaves the app badge")
    }

    /// FEED-06: the kept chats leave with a hub the Mac removed: the freeze empties both kept tables.
    func testTheFreezeDropsTheKeptChats() async throws {
        let base = try makeBase()
        let transport = InMemoryCloudTransport()
        let hub = try makeSession(TestHub.hubA, base: base, transport: transport)
        let env = try makeEnvironment([hub]) { _ in }
        try await bootAll(env)
        let writer = try XCTUnwrap(hub.store.reader as? any DatabaseWriter)
        try await writer.write { db in
            try db.execute(sql: """
                INSERT INTO kept_chats (record_name, wire_name, envelope, epoch, seq, kept_at) VALUES ('session_chat-1', 'w1', X'00', 1, 1, 0);
                INSERT INTO kept_candidates (wire_name, epoch, seq, envelope, modified_at) VALUES ('w2', 1, 1, X'00', 0);
                """)
        }

        await hub.freeze(as: device)

        let counts = try await writer.read { db in
            [try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM kept_chats"), try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM kept_candidates")]
        }
        XCTAssertEqual(counts, [0, 0])
    }

    /// A chat row still waiting to be indexed at the freeze is opened later (a foreground, merged keys) but never
    /// kept again: a frozen hub's index passes keep no chat.
    func testAFrozenHubsIndexPassKeepsNoChat() async throws {
        let base = try makeBase()
        let transport = InMemoryCloudTransport()
        let chat = try DemoSeed.record(
            kind: .sessionChat, id: 7, json: ["session_id": 7, "live": false, "entries": []], modifiedAt: Date())
        try await TestHub.hub(over: transport, TestHub.hubA).save([chat])
        let hub = try makeSession(TestHub.hubA, base: base, transport: transport)
        let env = try makeEnvironment([hub]) { _ in }
        try await bootAll(env)
        let writer = try XCTUnwrap(hub.store.reader as? any DatabaseWriter)
        let count: (String) throws -> Int = { sql in try writer.read { try Int.fetchOne($0, sql: sql) ?? -1 } }
        try await poll({ (try? count("SELECT COUNT(*) FROM kept_chats")) == 1 }, "the chat was never kept")
        // The row waits for its index pass again, as one stored while the phone was locked.
        try await writer.write { try $0.execute(sql: "UPDATE slice_records SET needs_index = 1 WHERE kind = 'session_chat'") }

        await hub.freeze(as: device)
        hub.setActive(false)
        hub.setActive(true)
        hub.indexStoredRows()

        XCTAssertEqual(try count("SELECT COUNT(*) FROM slice_records WHERE needs_index = 1"), 0, "the row was indexed")
        XCTAssertEqual(try count("SELECT COUNT(*) FROM kept_chats"), 0, "and not kept")
    }

    /// A hub the Mac removed (frozen, writes off) cannot answer its asks:
    /// they leave the badge, and the chip's other-Macs count, at the freeze.
    func testAFrozenHubsAsksLeaveTheBadgeAndTheChip() async throws {
        let base = try makeBase()
        let transportA = InMemoryCloudTransport()
        let transportB = InMemoryCloudTransport()
        try await TestHub.hub(over: transportA, TestHub.hubA).save([try openAsk(11)])
        try await TestHub.hub(over: transportB, TestHub.hubB).save([try openAsk(21), try openAsk(22)])
        var badges: [Int] = []
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transportA)
        let hubB = try makeSession(TestHub.hubB, base: base, transport: transportB)
        let env = try makeEnvironment([hubA, hubB]) { badges.append($0) }
        try await bootAll(env)
        try await poll({ badges.last == 3 }, "the badge is not the sum: \(badges)")

        await hubB.freeze(as: device)

        try await poll({ badges.last == 1 }, "the frozen hub's asks still count: \(badges)")
        XCTAssertEqual(env.openAskTotal, 1)
        XCTAssertEqual(hubB.workbenchReplica.waitingCount, 2, "its replica still holds them, readable")
        func row(_ hubID: String, _ order: Int, _ state: HubRow.State) -> HubRow {
            HubRow(
                link: LinkRecord(
                    hubID: hubID, macName: "Mac \(hubID)", scope: .private, ownerName: "_owner-acme", userRecordName: "_owner-acme",
                    nonce: "nonce-\(hubID)", dataShareURL: nil, relayShareURL: nil, deviceID: device.deviceID, linkedAt: nil
                ),
                flavor: nil, sortOrder: order, state: state, grantMissingSince: nil, lastHeartbeatAt: nil, linkedOn: Date()
            )
        }
        let linked = row(TestHub.hubA, 0, .linked)
        let removed = row(TestHub.hubB, 1, .unlinkedByMac)
        let items = HubListModel.items(rows: [linked, removed], sessions: env.sessions, activeHubID: TestHub.hubA, now: Date())
        XCTAssertEqual(items.map(\.openAsks), [1, 2], "each row still shows its own")
        let chip = HubSwitcherChipModel(name: "Mac \(TestHub.hubA)", state: .online, items: items, now: Date())
        XCTAssertNil(chip.otherAsks, "the chip leaves the removed Mac out")
    }

    // MARK: - Keys per hub (mobile E2E, port review I-2)

    /// Each session seals for, and opens with, its own hub's keys only: another hub's keys are refused at build;
    /// hub A's record in hub B's zone is refused by B's replica; each session's action opens with its own hub only.
    func testEachSessionSealsAndOpensWithItsOwnHubsKeysOnly() async throws {
        let base = try makeBase()
        XCTAssertThrowsError(try makeSession(TestHub.hubB, base: base, keys: try TestHub.keys(TestHub.hubA))) { error in
            XCTAssertEqual(error as? HubSessionError, .keysOfAnotherHub)
        }
        let transportA = InMemoryCloudTransport()
        let transportB = InMemoryCloudTransport()
        try await TestHub.hub(over: transportA, TestHub.hubA).save([try workbench("Acme")])
        // Hub A's envelope, written into hub B's zone.
        try await TestHub.hub(over: transportB, TestHub.hubA).save([try workbench("Forged")])
        let hubA = try makeSession(TestHub.hubA, base: base, transport: transportA)
        let hubB = try makeSession(TestHub.hubB, base: base, transport: transportB)
        let env = try makeEnvironment([hubA, hubB])
        try await bootAll(env)
        _ = await env.refreshAll(.pull)

        XCTAssertEqual(hubA.workbenchReplica.snapshot.workbenches.map(\.name), ["Acme"])
        XCTAssertTrue(hubB.workbenchReplica.snapshot.workbenches.isEmpty, "B's replica refuses A's envelope")
        XCTAssertGreaterThanOrEqual(hubB.store.rejectedCount(), 1)

        try await hubA.outbox.enqueue(kind: .targetDone, entityRecordName: "workbench_target-1")
        try await hubB.outbox.enqueue(kind: .targetDone, entityRecordName: "workbench_target-2")
        let openedByA = try await TestHub.hub(over: transportA, TestHub.hubA).changes(in: .relay, since: nil).changed
        let openedByB = try await TestHub.hub(over: transportB, TestHub.hubB).changes(in: .relay, since: nil).changed
        XCTAssertEqual(openedByA.filter { $0.kind == RelayRecordKind.action.rawValue }.count, 1, "A's Mac opens A's action")
        XCTAssertEqual(openedByB.filter { $0.kind == RelayRecordKind.action.rawValue }.count, 1, "B's Mac opens B's action")
        let crossed = try await TestHub.hub(over: transportA, TestHub.hubB).changes(in: .relay, since: nil).changed
        XCTAssertFalse(crossed.contains { $0.kind == RelayRecordKind.action.rawValue }, "B's keys open none of A's")
    }

    // MARK: - Recordings

    /// Review Focus 2: a session's launch sweep reaches its own folder
    /// only; another hub's audio, with its row in that hub's replica, stays.
    func testEachSessionSweepsOnlyItsOwnRecordingsFolder() async throws {
        let base = try makeBase()
        let paths = paths(base)
        try paths.prepare(TestHub.hubA)
        try paths.prepare(TestHub.hubB)
        let otherFile = paths.recordingsDirectory(TestHub.hubB).appendingPathComponent("orphan.m4a")
        try Data(repeating: 0x5A, count: 256).write(to: otherFile)
        let otherUploader = RecordingUploader(
            transport: try TestPhone.transport(),
            store: try TestPhone.replica(path: paths.replicaPath(TestHub.hubB)),
            directory: paths.recordingsDirectory(TestHub.hubB)
        )
        let now = Date()
        let registered = try await otherUploader.register(
            fileURL: otherFile, startedAt: now.addingTimeInterval(-600), endedAt: now.addingTimeInterval(-60), titleHint: "Acme sync"
        )
        XCTAssertNotNil(registered)
        let stray = paths.recordingsDirectory(TestHub.hubA).appendingPathComponent("stray.m4a")
        try Data(repeating: 0x5A, count: 256).write(to: stray)

        let hubA = try makeSession(TestHub.hubA, base: base)
        _ = await hubA.adoption?.value
        await hubA.waitForBoot()

        XCTAssertTrue(hubA.isBootstrapped, "the launch recovery ran")
        XCTAssertTrue(FileManager.default.fileExists(atPath: otherFile.path), "hub-b's recording is not hub-a's to sweep")
        XCTAssertFalse(FileManager.default.fileExists(atPath: stray.path), "a file with no row in hub-a's own folder is swept")
    }
}
