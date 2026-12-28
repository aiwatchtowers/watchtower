import GRDB
import UIKit
import WatchtowerE2ETesting
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Smoke tests for the app's WIRING, not the replica logic (the Kit's own
/// suites cover that): `AppEnvironment` picks the transport, its session
/// boots and hydrates exactly the demo seed.
///
/// Coupling note (spec §10): `AppEnvironment.demoSingle()` here opens the app's own
/// on-disk replica. The TEST_HOST app boots nothing while it hosts the tests
/// (`WatchtowerMobileApp.Boot.hostingTests`), but a replica a previous
/// `make mobile-run` left behind would skew the exact counts: uninstall the
/// simulator app before `make mobile-test` (the recipe does).
@MainActor
final class ReplicaWiringTests: XCTestCase {
    /// DemoSeed's record tally per kind.
    private let seededCounts: [SliceKind: Int] = [
        .heartbeat: 1,
        .deviceGrant: 1,
        .workbench: 3,
        .terminalSession: 13,
        .ownerAsk: 6,
        .workbenchTarget: 18,
        .watchmanSession: 3,
        .workbenchComment: 3,
        .sessionReport: 3,
        .sessionTimeline: 5,
        .sessionChat: 2,
        .calendarEvent: 6,
        .meetingTranscript: 1,
        .chatList: 1,
        .inboxFolder: 6,
        .inboxCard: 12,
        .macLoad: 5,
        .usage: 1,
        .notificationSettings: 1,
        // The past brief days the demo hub keeps for the phone (`DemoSeed.Inbox.briefDays`), from the seed itself.
        .inboxBriefDay: DemoSeed.Inbox.briefDays(now: Date()).count
    ]

    /// A booted demo environment also has the job of the demo phone
    /// recording (`DemoSeed.loadRecordingDemo`), which needs the ledger.
    private var bootCounts: [SliceKind: Int] {
        seededCounts.merging([.recordingJob: 1]) { _, new in new }
    }

    private func count(_ kind: SliceKind, in store: ReplicaStore) async throws -> Int {
        try await store.reader.read { db in
            try Int.fetchOne(
                db,
                sql: "SELECT COUNT(*) FROM slice_records WHERE kind = ?",
                arguments: [kind.rawValue]
            ) ?? 0
        }
    }

    /// Ends the session on teardown, its databases closed: `stop()` alone
    /// leaves its boot writing the replica, and the app's own demo replica
    /// is the next test's too (it would fail with "database is locked").
    private func managed(_ session: HubSession) -> HubSession {
        addTeardownBlock { @MainActor in await self.endBeforeReopening(session) }
        return session
    }

    /// The app's environment over `session`, ended on teardown.
    private func managed(_ env: AppEnvironment) -> AppEnvironment {
        for session in env.sessions.values {
            _ = managed(session)
        }
        return env
    }

    /// An isolated demo session on `path`; `sleeper` steps its fetch
    /// loop by hand (nil: real sleeps).
    private func demoEnvironment(at path: String, sleeper: TickSleeper? = nil) throws -> HubSession {
        let sleep: @Sendable (Duration) async throws -> Void = { interval in
            if let sleeper {
                try await sleeper.sleep(interval)
            } else {
                try await Task.sleep(for: interval)
            }
        }
        return managed(try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: path,
            backend: .inMemoryDemo,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            sleep: sleep
        ))
    }

    // MARK: - Boot and demo seed

    func testAppEnvironmentBootsAndHydratesExactlyTheDemoSeed() async throws {
        let env = try managed(AppEnvironment.demoSingle(recordingsDirectory: try makeRecordingsDirectory()))
        try await poll { env.lastSyncAt != nil }

        for (kind, expected) in bootCounts {
            let rows = try await count(kind, in: env.store)
            XCTAssertEqual(rows, expected, "unexpected \(kind.rawValue) count after boot")
        }
        let total = try await env.store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        XCTAssertEqual(total, bootCounts.values.reduce(0, +), "a stale replica? uninstall the simulator app first")
    }

    /// The seed in isolation, on a fresh store: same tally, no shared path.
    func testDemoSeedHydratesTheTallyOnAFreshStore() async throws {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport, .demo)
        try await DemoSeed.load(into: hub, now: Date())
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        for (kind, expected) in seededCounts {
            let rows = try await count(kind, in: store)
            XCTAssertEqual(rows, expected, "unexpected \(kind.rawValue) count")
        }
    }

    /// The second Mac's records, counted apart: its own small tally, none of
    /// the primary's calendar or session details, under its own heartbeat.
    func testSecondaryDemoSeedHydratesItsOwnTally() async throws {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        let now = Date()
        try await DemoSeed.load(into: TestPhone.hub(over: transport, .demo), hub: DemoSeed.secondary, now: now)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let expected: [SliceKind: Int] = [
            .heartbeat: 1, .deviceGrant: 1, .workbench: 1, .terminalSession: 1, .ownerAsk: 1, .workbenchTarget: 3
        ]
        let total = try await store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        XCTAssertEqual(total, expected.values.reduce(0, +), "nothing but the secondary's own records")
        for (kind, count) in expected {
            let rows = try await self.count(kind, in: store)
            XCTAssertEqual(rows, count, "unexpected \(kind.rawValue) count")
        }
        let snapshot = try await store.reader.read { db in
            try SettingsSnapshot.read(from: db, store: store, deviceID: DemoSeed.device.deviceID)
        }
        XCTAssertEqual(MacStatus(heartbeat: snapshot.heartbeat, now: now), .online(macName: "Home Mac"))
        XCTAssertEqual(snapshot.heartbeat?.hubID, DemoSeed.secondary.hubID)
        XCTAssertEqual(snapshot.grant?.hubID, DemoSeed.secondary.hubID)
    }

    /// The demo as the app builds it: two Macs, the primary on screen, a
    /// registry row each, distinct content per Mac, and a badge that is
    /// the sum of both Macs' open asks.
    func testTheDemoRootHasTwoMacsWithDistinctContent() async throws {
        let env = try managed(AppEnvironment.demo(recordingsDirectory: try makeRecordingsDirectory()))
        let root = try AppRoot.demo(env, defaults: try makeDefaults())
        XCTAssertEqual(root.linking.links.map(\.hubID), [DemoSeed.primary.hubID, DemoSeed.secondary.hubID])
        XCTAssertEqual(root.linking.links.map(\.link.macName), ["Acme Mac", "Home Mac"])
        XCTAssertEqual(env.activeHubID, DemoSeed.primary.hubID)
        XCTAssertFalse(root.showsOnboarding)
        XCTAssertEqual(env.session(DemoSeed.secondary.hubID)?.hubName, "Home Mac")

        try await poll({
            env.sessions.values.allSatisfy { !$0.workbenchReplica.snapshot.workbenches.isEmpty }
        }, "both towers hydrated")
        XCTAssertEqual(env.workbenchReplica.snapshot.workbenches.map(\.name).sorted(), ["Acme", "Acme Website", "Notes"])
        let home = try XCTUnwrap(env.session(DemoSeed.secondary.hubID))
        XCTAssertEqual(home.workbenchReplica.snapshot.workbenches.map(\.name), ["Home Lab"])
        XCTAssertEqual(home.workbenchReplica.waitingCount, 1)
        XCTAssertEqual(env.openAskTotal, env.workbenchReplica.waitingCount + 1)

        env.activate(DemoSeed.secondary.hubID)
        XCTAssertEqual(env.workbenchReplica.snapshot.workbenches.map(\.name), ["Home Lab"], "a switch shows the other Mac")
    }

    /// The demo has no link to end: Settings → Macs offers no Unlink or
    /// Forget there, and does in a live build.
    func testTheDemoOffersNoMacRemoval() {
        XCTAssertFalse(MacsView.offersRemoval(backend: .inMemoryDemo))
        XCTAssertTrue(MacsView.offersRemoval(backend: .live))
    }

    /// The demo heartbeat is fresh and the demo grant belongs to the demo
    /// device, so Settings demos an online Mac and a linked phone.
    func testDemoSeedIsOnlineAndGrantsTheDemoDevice() async throws {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport, .demo)
        let now = Date()
        try await DemoSeed.load(into: hub, now: now)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let snapshot = try await store.reader.read { db in
            try SettingsSnapshot.read(from: db, store: store, deviceID: DemoSeed.device.deviceID)
        }
        XCTAssertEqual(MacStatus(heartbeat: snapshot.heartbeat, now: now), .online(macName: DemoSeed.macName))
        let grant = try XCTUnwrap(snapshot.grant)
        XCTAssertTrue(grant.linked)
        XCTAssertEqual(grant.hubID, snapshot.heartbeat?.hubID)
    }

    /// A relaunch builds a new in-memory transport whose cursor restarts;
    /// the persisted replica must still pick up the fresh seed. The replica
    /// starts with an old heartbeat behind a stored token, as a first
    /// launch two hours ago would have left it.
    func testRelaunchedDemoShowsAFreshHeartbeatAndTheSeedTally() async throws {
        let path = try makeReplicaPath()
        let staleNow = Date().addingTimeInterval(-7_200)
        do {
            let stale = InMemoryCloudTransport()
            let staleHub = TestPhone.hub(over: stale, .demo)
            try await DemoSeed.load(into: staleHub, now: staleNow)
            _ = try await ReplicaHydrator(transport: stale, store: try TestPhone.replica(path: path, .demo)).hydrateOnce()
        }

        // Near midnight the stale seed's civil brief days span one date more
        // than the fresh seed's; the replica keeps both (past days stay
        // visible, ask #1923), so the expected count is their union.
        let briefDays = Set(DemoSeed.Inbox.briefDays(now: staleNow).keys)
            .union(DemoSeed.Inbox.briefDays(now: Date()).keys).count
        let expectedCounts = bootCounts.merging([.inboxBriefDay: briefDays]) { _, new in new }
        for launch in 1...2 {
            let env = try demoEnvironment(at: path)
            try await poll { env.lastSyncAt != nil }
            env.stop()

            let store = env.store
            let snapshot = try await store.reader.read { db in
                try SettingsSnapshot.read(from: db, store: store, deviceID: DemoSeed.device.deviceID)
            }
            XCTAssertEqual(
                MacStatus(heartbeat: snapshot.heartbeat, now: Date()),
                .online(macName: DemoSeed.macName),
                "launch \(launch) must show the fresh heartbeat"
            )
            for (kind, expected) in expectedCounts {
                let rows = try await count(kind, in: store)
                XCTAssertEqual(rows, expected, "launch \(launch): unexpected \(kind.rawValue) count")
            }
            // A real relaunch ends the old process first. `lastSyncAt` comes
            // before the boot's last writes, so the next launch waits for them.
            await endBeforeReopening(env)
        }
    }

    // MARK: - Fetch loop

    /// "Last sync" follows every successful safety-poll fetch, not only the
    /// first. The sleeper is stepped by hand.
    func testALoopTickAdvancesLastSync() async throws {
        let sleeper = TickSleeper()
        let env = try demoEnvironment(at: try makeReplicaPath(), sleeper: sleeper)
        try await poll { env.isLooping && sleeper.waitingCount == 1 }
        let first = try XCTUnwrap(env.lastSyncAt)

        sleeper.tick()
        try await poll({ (env.lastSyncAt ?? first) > first }, "a loop fetch did not advance lastSyncAt")
    }

    /// A-T11 N5: the scene phase is read at launch too (`initial: true`),
    /// so a launch straight into the background (a silent push) pauses the
    /// environment before its boot ends: the boot never starts the loop,
    /// and the first activation does.
    func testABackgroundLaunchStartsNoLoopUntilTheAppIsActive() async throws {
        XCTAssertFalse(RootTabView.isActive(in: .background))
        XCTAssertTrue(RootTabView.isActive(in: .active))
        XCTAssertFalse(RootTabView.isActive(in: .inactive), "inactive (Control Center, the app switcher) pauses too")

        let env = try demoEnvironment(at: try makeReplicaPath())
        env.setActive(false)
        try await poll({ env.isBootstrapped }, "the boot did not finish")
        XCTAssertFalse(env.isLooping, "a background launch must not start the fetch loop")
        env.setActive(true)
        XCTAssertTrue(env.isLooping)
    }

    // MARK: - Transport choice

    /// The test host has no iCloud
    /// entitlement, so `AppEnvironment.demoSingle()` runs the demo transport and is
    /// linked to the demo device.
    func testHostWithoutICloudProbesFalseAndBootsDemo() async throws {
        XCTAssertFalse(
            CloudKitTransport.entitlementPresent(),
            "a simulator host without iCloud must probe false, or the demo path is dead"
        )
        let env = try managed(AppEnvironment.demoSingle(recordingsDirectory: try makeRecordingsDirectory()))
        XCTAssertEqual(env.backend, .inMemoryDemo)
        XCTAssertEqual(env.linkedDevice, DemoSeed.device)
    }

    /// A real-transport install starts EMPTY and unlinked: DemoSeed never
    /// runs on the `.live` backend. Forced through the designated init with
    /// an in-memory stand-in on an isolated path.
    func testCloudKitKindSeedsNothingAndStartsUnlinked() async throws {
        let env = try managed(HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .live,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory()
        ))
        XCTAssertNil(env.linkedDevice)
        XCTAssertNil(env.demoChats)
        XCTAssertTrue(env.chats.prefetches, "a live session keeps its chats' offline copies; only the demo turns that off")

        try await poll { env.lastSyncAt != nil }
        let rows = try await env.store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0
        }
        XCTAssertEqual(rows, 0, "the cloudKit kind must start empty")
    }

    // MARK: - E2E (mobile E2E Task 17)

    /// A live-kind environment with the test pairing's keys over `transport`: its fetch loop parked on `sleeper`,
    /// its unlock signal posted on `notifications`.
    private func liveEnvironment(
        transport: InMemoryCloudTransport,
        keys: PhoneKeys,
        notifications: NotificationCenter,
        sleeper: TickSleeper
    ) throws -> HubSession {
        managed(try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .live,
            hubID: TestE2E.hubID.uuidString,
            keys: keys,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            notifications: notifications,
            // Labelled: a trailing closure would bind to `makeRecorder`.
            sleep: { try await sleeper.sleep($0) } // swiftlint:disable:this trailing_closure
        ))
    }

    private func slice(_ kind: SliceKind, id: String, at date: Date) -> CloudRecord {
        CloudRecordFactory.record(for: SliceRecord(kind: kind, id: id, modifiedAt: date, payload: Data("{}".utf8)))
    }

    /// Rows whose kind the replica knows: indexed (opened), or a fixed-name row.
    private func indexedCount(_ kind: SliceKind, in store: ReplicaStore) throws -> Int {
        try store.reader.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records WHERE kind = ?", arguments: [kind.rawValue]) ?? 0
        }
    }

    private func rowCount(in store: ReplicaStore) throws -> Int {
        try store.reader.read { db in try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM slice_records") ?? 0 }
    }

    /// Every read goes through the envelope opener: a plaintext record put straight into the transport (a pre-E2E
    /// Mac, a forger with zone access) is refused at apply and never shows; the hub's sealed record does.
    func testTheLiveEnvironmentReadsOnlyThroughTheEnvelopeOpener() async throws {
        let transport = InMemoryCloudTransport()
        let env = try liveEnvironment(
            transport: transport, keys: try TestPhone.keys(), notifications: NotificationCenter(), sleeper: TickSleeper()
        )
        try await poll { env.isBootstrapped }
        let now = Date()
        try await transport.save([slice(.workbench, id: "1", at: now)])
        try await TestPhone.hub(over: transport).save([slice(.workbench, id: "2", at: now)])

        let fetched = await env.refresh(.pull)

        XCTAssertTrue(fetched)
        XCTAssertEqual(try rowCount(in: env.store), 1, "only the sealed record is stored")
        XCTAssertEqual(try indexedCount(.workbench, in: env.store), 1)
        XCTAssertGreaterThanOrEqual(env.store.rejectedCount(), 1, "the plaintext record is refused and counted")
        let names = try await env.store.reader.read { db in try String.fetchAll(db, sql: "SELECT plain_name FROM slice_records") }
        XCTAssertEqual(names, [SliceKind.workbench.recordName(id: "2")])
    }

    /// Review Focus 1: a push hydrates while the keychain is locked. The batch is stored (ciphertext, signature
    /// checked with the public key) but cannot be opened; the unlock signal indexes it at once, without waiting
    /// for the next fetch.
    func testUnlockIndexesRowsHydratedWhileLocked() async throws {
        let transport = InMemoryCloudTransport()
        let keys = try TestPhone.keys()
        let keychain = try XCTUnwrap(keys.store as? InMemoryPhoneKeyStore)
        let notifications = NotificationCenter()
        let sleeper = TickSleeper()
        let env = try liveEnvironment(transport: transport, keys: keys, notifications: notifications, sleeper: sleeper)
        try await poll { env.isLooping && sleeper.waitingCount == 1 }

        keychain.isLocked = true
        try await TestPhone.hub(over: transport).save([slice(.workbench, id: "1", at: Date())])
        let fetched = await env.refresh(.pull)
        XCTAssertTrue(fetched, "a locked keychain still stores the batch")
        XCTAssertEqual(try rowCount(in: env.store), 1, "the ciphertext is stored")
        XCTAssertEqual(try indexedCount(.workbench, in: env.store), 0, "and cannot be opened while locked")

        keychain.isLocked = false
        notifications.post(name: UIApplication.protectedDataDidBecomeAvailableNotification, object: nil)

        try await poll({ (try? self.indexedCount(.workbench, in: env.store)) == 1 }, "the unlock did not index the row")
        XCTAssertEqual(sleeper.waitingCount, 1, "no fetch cycle ran: the unlock alone indexed it")
    }

    /// Review Focus 1, the foreground half: the app coming back to the foreground indexes what a locked
    /// background hydrate stored (the unlock signal may have passed while the app was suspended).
    func testForegroundIndexesRowsHydratedWhileLocked() async throws {
        let transport = InMemoryCloudTransport()
        let keys = try TestPhone.keys()
        let keychain = try XCTUnwrap(keys.store as? InMemoryPhoneKeyStore)
        let sleeper = TickSleeper()
        let env = try liveEnvironment(transport: transport, keys: keys, notifications: NotificationCenter(), sleeper: sleeper)
        try await poll { env.isLooping && sleeper.waitingCount == 1 }
        env.setActive(false)

        keychain.isLocked = true
        try await TestPhone.hub(over: transport).save([slice(.workbench, id: "1", at: Date())])
        _ = await env.refresh(.pull)
        XCTAssertEqual(try indexedCount(.workbench, in: env.store), 0)

        keychain.isLocked = false
        env.setActive(true)
        XCTAssertEqual(try indexedCount(.workbench, in: env.store), 1, "the foreground indexes before the first fetch")
    }

    /// A keybox (a rotation's new epoch, a removal) indexed at unlock reaches the link flow like one indexed by
    /// a fetch.
    func testAKeyboxIndexedAtUnlockFiresTheKeyboxSignal() async throws {
        let transport = InMemoryCloudTransport()
        let keys = try TestPhone.keys()
        let keychain = try XCTUnwrap(keys.store as? InMemoryPhoneKeyStore)
        let notifications = NotificationCenter()
        let sleeper = TickSleeper()
        let env = try liveEnvironment(transport: transport, keys: keys, notifications: notifications, sleeper: sleeper)
        try await poll { env.isLooping && sleeper.waitingCount == 1 }
        var signals = 0
        env.onKeyboxChanged = { signals += 1 }

        keychain.isLocked = true
        let grant = DeviceGrant(
            deviceID: TestE2E.deviceID.uuidString, hubID: TestE2E.hubID.uuidString, name: "Colleague A's iPhone",
            scope: .private, linked: true, typingAllowed: false, startSessionsAllowed: true
        )
        try await TestPhone.hub(over: transport).save([try TestPhone.grantRecord(grant, modifiedAt: Date())])
        _ = await env.refresh(.pull)
        XCTAssertEqual(signals, 0, "a keybox that cannot be read while locked signals nothing yet")

        keychain.isLocked = false
        notifications.post(name: UIApplication.protectedDataDidBecomeAvailableNotification, object: nil)
        try await poll({ signals == 1 }, "the keybox indexed at unlock did not signal")
    }

    /// The hub restaged an asset under a new key while the record was on its way: the record that arrives
    /// carries the old key, so the file does not open. That is a wait for the next version, not poison: nothing
    /// is counted corrupt, and the hub's next version (key and file together) reads.
    func testAnAssetRestagedUnderANewKeyMidSendReadsWithTheNextVersion() async throws {
        let store = try makePoolStore()
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport)
        let dir = try makeRecordingsDirectory()
        let body = Data("segments".utf8)
        let first = try TestPhone.sealAsset(body, to: dir.appendingPathComponent("first.bin"))
        let restaged = dir.appendingPathComponent("restaged.bin")
        let second = try TestPhone.sealAsset(body, to: restaged)
        let name = SliceKind.meetingTranscript.recordName(id: "9")
        func record(_ descriptor: AssetDescriptor) -> CloudRecord {
            CloudRecord(
                recordName: name, zone: .data, kind: SliceKind.meetingTranscript.rawValue, modifiedAt: Date(),
                payload: Data("{}".utf8), assetFileURL: restaged, asset: descriptor)
        }
        let hydrator = ReplicaHydrator(transport: transport, store: store)
        func asset() async throws -> SliceAsset? {
            try await store.reader.read { db in try store.sliceAsset(forRecordName: name, from: db) }
        }

        try await hub.save([record(first)])
        _ = try await hydrator.hydrateOnce()
        guard case .unreadable = try await asset() else { return XCTFail("a file sealed under another key must not open") }
        XCTAssertEqual(store.corruptCount(), 0, "not poison")

        try await hub.save([record(second)])
        _ = try await hydrator.hydrateOnce()
        let readable = try await asset()
        XCTAssertEqual(readable, .data(body), "the next version reads")
    }

    // MARK: - Demo pairing

    /// The demo hub's seqs come from a ceiling persisted in the defaults, never from the clock: a clock that
    /// went backwards between two launches still seals above the last launch, so the replica takes the seed.
    func testTheDemoHubSeqCeilingPersistsAcrossLaunches() throws {
        let defaults = try makeDefaults()
        let first = DemoSeed.hubSeq(defaults: defaults, now: Date())
        let firstValues = try (0..<3).map { _ in try first.next() }
        let relaunch = DemoSeed.hubSeq(defaults: defaults, now: Date().addingTimeInterval(-86_400))
        XCTAssertGreaterThan(try relaunch.next(), try XCTUnwrap(firstValues.last))
    }

    // MARK: - Test host

    /// The app hosting XCTest starts nothing of its own: no replica, demo
    /// seed, recorder recovery, fetch loop or push registration beside the
    /// tests' environments. A normal launch still boots.
    func testTheTestHostBootsNoLiveEnvironment() throws {
        XCTAssertTrue(
            WatchtowerMobileApp.Boot.isHostingTests(ProcessInfo.processInfo.environment),
            "this process hosts XCTest"
        )
        XCTAssertNil(AppDelegate.root, "the test host booted a live AppRoot")
        XCTAssertFalse(WatchtowerMobileApp.Boot.isHostingTests([:]), "a process without the XCTest key is not a test host")
        var built = 0
        guard case .hostingTests = WatchtowerMobileApp.Boot.make(
            processEnvironment: ["XCTestConfigurationFilePath": "/tmp/acme.xctestconfiguration"],
            makeRoot: {
                built += 1
                let defaults = try self.makeDefaults()
                let session = try self.demoEnvironment(at: try self.makeReplicaPath())
                return try AppRoot.demo(AppEnvironment.single(session, defaults: defaults), defaults: defaults)
            }
        ) else {
            return XCTFail("a test host must not build an environment")
        }
        XCTAssertEqual(built, 0, "a test host must not build an environment")

        // A normal launch (no XCTest key) builds and registers one.
        let path = try makeReplicaPath()
        guard case let .ready(root) = WatchtowerMobileApp.Boot.make(
            processEnvironment: [:],
            makeRoot: {
                let defaults = try self.makeDefaults()
                return try AppRoot.demo(AppEnvironment.single(try self.demoEnvironment(at: path), defaults: defaults), defaults: defaults)
            }
        ) else {
            return XCTFail("a normal launch must boot")
        }
        XCTAssertTrue(AppDelegate.root === root, "the push path reaches the booted root")
        XCTAssertFalse(root.showsOnboarding, "the demo is linked and never onboards")
        AppDelegate.root = nil
    }

    /// A replica that cannot open is a throw (the app shows BootFailureView),
    /// never a crash. `/dev/null/sub/…` is unopenable: its parent is a device.
    func testInitThrowsWhenReplicaPathIsUnopenable() throws {
        XCTAssertThrowsError(
            try HubSession(
                transport: InMemoryCloudTransport(),
                replicaPath: "/dev/null/sub/replica.sqlite",
                defaults: try makeDefaults(),
                recordingsDirectory: try makeRecordingsDirectory()
            )
        )
    }
}
