import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The `usage` slice on the phone (iPhone usage spec): the replica model's record, an undecodable one counted, the
/// policy and the active hub.
@MainActor
final class UsageReplicaModelTests: XCTestCase {
    /// A store hydrated from a demo hub that published `records`.
    private func store(with records: [CloudRecord]) async throws -> ReplicaStore {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        if !records.isEmpty {
            try await TestPhone.hub(over: transport, .demo).save(records)
        }
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        return store
    }

    func testTheDemoRecordDecodes() async throws {
        let now = Date()
        let store = try await store(with: DemoSeed.usageRecords(now: now))
        let model = UsageReplicaModel()
        model.start(store: store)
        try await poll({ model.snapshot != nil }, "the usage record decoded")
        let usage = try XCTUnwrap(model.snapshot)
        XCTAssertEqual(usage.plans.map(\.title), ["Claude", "Codex"])
        XCTAssertEqual(usage.spend?.periods.map(\.costUsd), [3.2, 12.8, 51.2])
        XCTAssertEqual(model.skippedRecords, 0)
        XCTAssertNotNil(UsagePresentation.inboxLine(usage, UsageContext(now: now)), "a fresh record draws the line")
    }

    /// F8: no record — no snapshot, so no Inbox line, and the tile says the Mac has no numbers yet.
    func testNoRecordHidesLine() async throws {
        let store = try await store(with: [])
        let read = try await store.reader.read { db in try UsageReplicaSnapshot.read(from: db, store: store) }
        XCTAssertNil(read.usage)
        XCTAssertEqual(read.skippedRecords, 0)
        XCTAssertNil(UsagePresentation.inboxLine(read.usage, UsageContext(now: Date())))
        XCTAssertEqual(UsagePresentation.tileSubtitle(read.usage, UsageContext(now: Date())).text, "Not on this Mac yet")
    }

    /// F12: a record that does not decode is no snapshot, and counted.
    func testUndecodableRecordCounted() async throws {
        let now = Date()
        let store = try await store(with: [try DemoSeed.usageRecord([:], now: now)])
        let model = UsageReplicaModel()
        model.start(store: store)
        try await poll({ model.skippedRecords == 1 }, "the undecodable record counted")
        XCTAssertNil(model.snapshot)
        XCTAssertNil(UsagePresentation.inboxLine(model.snapshot, UsageContext(now: now)))
    }

    /// F14: the organization's policy turns the Inbox off on the Mac — the tile says so, and the line is gone even
    /// with numbers on the phone.
    func testPolicyOffSaysPolicy() async throws {
        let (env, demo) = try await demoEnv()
        // The second demo Mac has no usage record; it now publishes a heartbeat under the policy.
        env.activate(DemoSeed.secondary.hubID)
        try await publish([heartbeat(DemoSeed.secondary, inbox: InboxCapability.policyOff)], to: DemoSeed.secondary, demo, env: env)
        try await poll({ env.workbenchReplica.snapshot.heartbeat?.capabilities?.inbox == InboxCapability.policyOff }, "the policy heartbeat")
        let context = env.usageContext(now: Date())
        XCTAssertTrue(context.policyOff)
        XCTAssertNil(env.usageReplica.snapshot)
        let tile = try XCTUnwrap(apps(env).tiles.first { $0.route == .usage })
        XCTAssertEqual(tile.subtitle, "Off by your organization's policy")

        try await publish(try DemoSeed.usageRecords(now: Date()), to: DemoSeed.secondary, demo, env: env)
        try await poll({ env.usageReplica.snapshot != nil }, "the second Mac's usage record")
        XCTAssertNil(UsagePresentation.inboxLine(env.usageReplica.snapshot, env.usageContext(now: Date())), "no line under the policy")
    }

    /// F13: each Mac's numbers stay its own; switching the active Mac switches the snapshot the screens read.
    func testFollowsActiveHub() async throws {
        let (env, demo) = try await demoEnv()
        try await poll({ env.usageReplica.snapshot != nil }, "the first Mac's usage record")
        XCTAssertEqual(todayCost(env), 3.2)

        var json = DemoSeed.usageJSON(now: Date())
        var spend = try XCTUnwrap(json["spend"] as? [String: Any])
        var periods = try XCTUnwrap(spend["periods"] as? [[String: Any]])
        periods[0]["cost_usd"] = 9.9
        spend["periods"] = periods
        json["spend"] = spend
        try await publish([try DemoSeed.usageRecord(json, now: Date())], to: DemoSeed.secondary, demo, env: env)

        env.activate(DemoSeed.secondary.hubID)
        try await poll({ self.todayCost(env) == 9.9 }, "the second Mac's numbers")
        env.activate(DemoSeed.primary.hubID)
        XCTAssertEqual(todayCost(env), 3.2, "the first Mac's numbers, unchanged")
    }

    /// F10: the tower is away once its heartbeat is past the away threshold: the context says so, the line reads
    /// "as of" in the stale tone, and that tone is grey. With a fresh heartbeat the tower is not away.
    func testTowerAwayFollowsTheHeartbeat() async throws {
        let (env, demo) = try await demoEnv()
        try await poll({ env.usageReplica.snapshot != nil }, "the first Mac's usage record")
        // One `now` throughout: the plan data stays fresh, only the heartbeat's age changes.
        let now = Date()
        let fresh = env.usageContext(now: now)
        XCTAssertFalse(fresh.towerAway, "a fresh heartbeat")
        let freshLine = try XCTUnwrap(UsagePresentation.inboxLine(env.usageReplica.snapshot, fresh))
        XCTAssertNotEqual(freshLine.tone, .stale)
        XCTAssertFalse(freshLine.text.contains("as of"), freshLine.text)

        // The Mac's last heartbeat is past `MacStatus.isOnline`'s threshold; the usage record is untouched.
        let usage = env.usageReplica.snapshot
        try await publish(
            [heartbeat(DemoSeed.primary, inbox: "on", updatedAt: now.addingTimeInterval(-2_400))],
            to: DemoSeed.primary, demo, env: env
        )
        try await poll({ !env.macReachability(now: now).isOnline }, "the old heartbeat arrived")
        XCTAssertEqual(env.usageReplica.snapshot, usage, "the plan data did not change")
        let away = env.usageContext(now: now)
        XCTAssertTrue(away.towerAway)
        let line = try XCTUnwrap(UsagePresentation.inboxLine(env.usageReplica.snapshot, away))
        XCTAssertEqual(line.tone, .stale)
        XCTAssertTrue(line.text.contains("as of"), line.text)
        XCTAssertEqual(PhoneTone.usage(.stale), .gray)
    }

    // MARK: - Helpers

    private func todayCost(_ env: AppEnvironment) -> Double? {
        env.usageReplica.snapshot?.spend?.periods.first { $0.period == "today" }?.costUsd
    }

    private func apps(_ env: AppEnvironment) -> AppsModel {
        AppsModel(
            events: [], transcripts: [], seen: RecordingsSeen(baseline: Date(), opened: []), linkedCount: 2,
            now: Date(), calendar: .current, usage: env.usageReplica.snapshot, usageContext: env.usageContext(now: Date())
        )
    }

    private struct DemoHubs {
        let transports: [String: InMemoryCloudTransport]
        let defaults: UserDefaults
    }

    /// Both demo Macs, the first active, once its replica holds the hub's heartbeat.
    private func demoEnv() async throws -> (AppEnvironment, DemoHubs) {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        var transports: [String: InMemoryCloudTransport] = [:]
        for hub in DemoSeed.hubs {
            let transport = InMemoryCloudTransport()
            transports[hub.hubID] = transport
            let session = try HubSession(
                transport: transport, replicaPath: try makeReplicaPath(), backend: .inMemoryDemo, hubID: hub.hubID,
                defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()
            )
            addTeardownBlock { @MainActor in session.stop() }
            env.add(session)
        }
        env.activate(DemoSeed.primary.hubID)
        _ = try AppRoot.demo(env, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return (env, DemoHubs(transports: transports, defaults: defaults))
    }

    /// `hub` publishes `records` in its own name; the active session pulls.
    private func publish(_ records: [CloudRecord], to hub: DemoSeed.Hub, _ demo: DemoHubs, env: AppEnvironment) async throws {
        let transport = try XCTUnwrap(demo.transports[hub.hubID])
        let sealing = DemoSeed.hubTransport(inner: transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: Date(), hubID: hub.hubID))
        try await sealing.save(records)
        _ = await env.session(hub.hubID)?.refresh(.pull)
    }

    /// `hub`'s heartbeat with the Inbox capability `inbox`, beating at `updatedAt` (now by default).
    private func heartbeat(_ hub: DemoSeed.Hub, inbox: String, updatedAt: Date = Date()) throws -> CloudRecord {
        let now = Date()
        let beat = HeartbeatPayload(
            updatedAt: updatedAt, appVersion: "demo", hubID: hub.hubID, macName: hub.macName, flavor: hub.flavor,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now.addingTimeInterval(-86_400),
            ownerUser: "", sharing: .none, hubKind: hub.kind, capabilities: HeartbeatCapabilities(inbox: inbox, inboxReason: "policy")
        )
        return try CloudRecordFactory.record(for: beat, modifiedAt: now)
    }
}
