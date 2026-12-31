import ChatWire
import WatchtowerE2ETesting
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A linked hub in memory for a test of a real chat screen: the test answers what the phone sends and publishes what
/// the Mac would.
@MainActor
struct LinkedChatHub {
    let env: AppEnvironment
    let session: HubSession
    let transport: InMemoryCloudTransport

    /// The hub writes `records` and the phone pulls them.
    func publish(_ records: [CloudRecord]) async throws {
        try await transport.save(try records.map { try TestE2E.sealedDataRecord($0, seq: TestPhone.nextSeqBlock()) })
        await session.refresh(.pull)
    }

    /// The waiting `watchman_chat_start`; nil: none was sent.
    func chatStart() -> ActionRequestPayload? {
        (try? session.store.pendingActions())?.first { $0.action.kind == .watchmanChatStart }?.action
    }

    /// The hub answers `start` with the goal chat's id.
    func answer(_ start: ActionRequestPayload, chat: Int64) async throws {
        var echo = start
        echo.status = .applied
        echo.result = ["conversation_id": .integer(chat)]
        _ = try await session.outbox.applyEcho(echo)
    }
}

extension XCTestCase {
    /// A linked hub that is online and lets this phone use chat, in an environment that shows it.
    @MainActor
    func linkedChatHub() async throws -> LinkedChatHub {
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())
        let transport = InMemoryCloudTransport()
        let deviceID = TestE2E.deviceID.uuidString
        let session = try HubSession(
            transport: transport, replicaPath: try makeReplicaPath(), backend: .live, hubID: TestE2E.hubID.uuidString,
            linkedDevice: LinkedDevice(
                deviceID: deviceID, name: "Acme iPhone", model: "iPhone", appVersion: "1.0", scope: .private,
                userRecordName: "_owner-acme"),
            keys: try TestPhone.keys(), defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory())
        closeAtTeardown(session)
        env.add(session)
        env.activate(session.hubID)
        await session.waitForBoot()
        let hub = LinkedChatHub(env: env, session: session, transport: transport)
        let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
        let beat = HeartbeatPayload(
            updatedAt: now, appVersion: "1", hubID: session.hubID, macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "",
            sharing: .none, capabilities: HeartbeatCapabilities(chat: "on"))
        let grant = DeviceGrant(
            deviceID: deviceID, hubID: session.hubID, name: "Acme iPhone", scope: .private, linked: true, linkedAt: now,
            typingAllowed: true, startSessionsAllowed: true, chatAllowed: true, decidedAt: now)
        try await hub.publish([
            CloudRecordFactory.record(for: beat, modifiedAt: now), CloudRecordFactory.record(for: grant, modifiedAt: now)
        ])
        try await pollBounded({
            env.workbenchReplica.snapshot.heartbeat != nil && env.workbenchReplica.snapshot.grant(for: deviceID) != nil
        }, "the hub's heartbeat and grant read")
        return hub
    }
}
