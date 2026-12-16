import CryptoKit
import Foundation
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerRelayProto
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A phone with one workspace for the AOH Task 31 glue tests: `TestHub.hubA` is the tower (primary), `TestHub.hubB`
/// its always-on host, both live sessions whose replicas hold heartbeats naming each other (`aoh_link`), and a
/// fake relay zone whose lease the test sets (sealed under a test key the environment's ring holds).
@MainActor
final class AOHWorkspaceFixture {
    static let tower = TestHub.hubA
    static let host = TestHub.hubB
    static let towerHost = "host-tower"
    static let piHost = "host-pi"
    static let link = "ws-link-1"

    let env: AppEnvironment
    let zone = FakePeerZone()
    var now = Date(timeIntervalSince1970: 1_800_000_000)
    let transports: [String: InMemoryCloudTransport]

    /// The vectors' workspace key (Kit `AOHTest.vectorKey`).
    static let key: AOHWorkspaceKey = {
        let id = UUID(uuid: (0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF))
        guard let key = AOHWorkspaceKey(id: id, epoch: 3, secret: Data((0 ..< 32).map { UInt8($0) })) else {
            preconditionFailure("a 32-byte non-zero secret")
        }
        return key
    }()

    init(_ test: XCTestCase, defaults: UserDefaults) throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("aoh-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: true)
        test.addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let paths = HubPaths(
            groupDirectory: base.appendingPathComponent("g"),
            localDirectory: base.appendingPathComponent("l"),
            recordingsBase: base.appendingPathComponent("r")
        )
        var transports: [String: InMemoryCloudTransport] = [:]
        env = AppEnvironment(backend: .live, defaults: defaults) { _ in }
        for hubID in [Self.tower, Self.host] {
            let transport = InMemoryCloudTransport()
            transports[hubID] = transport
            let session = try Self.session(hubID, transport: transport, paths: paths, defaults: defaults)
            test.addTeardownBlock { @MainActor in session.stop() }
            env.add(session)
        }
        self.transports = transports
        env.activate(Self.tower)
        let zone = zone
        env.aohZoneFetch = AOHPeerZoneFetch { try await zone.changes($0) }
        env.aohKeyRing = { AOHWorkspaceKeyRing([Self.key]) }
        env.aohNow = { [weak self] in self?.now ?? Date() }
        env.aohRecheckPause = {}
    }

    private static func session(
        _ hubID: String, transport: InMemoryCloudTransport, paths: HubPaths, defaults: UserDefaults
    ) throws -> HubSession {
        try paths.prepare(hubID)
        let engine = FakeAudioEngine()
        let recorderClock = FakeClock()
        return try HubSession(
            transport: transport,
            replicaPath: paths.replicaPath(hubID),
            backend: .live,
            hubID: hubID,
            linkedDevice: LinkedDevice(
                deviceID: TestPhone.deviceID(), name: "Acme iPhone", model: "iPhone", appVersion: "1.0",
                scope: .private, userRecordName: "_owner-acme"
            ),
            keys: try TestHub.keys(hubID),
            defaults: defaults,
            recordingsDirectory: paths.recordingsDirectory(hubID),
            hold: RecordingHold(directory: paths.holdDirectory),
            makeRecorder: { uploader in
                PhoneRecorderController(
                    uploader: uploader, engine: engine, notificationCenter: NotificationCenter(),
                    now: { recorderClock.now }, tickInterval: nil
                )
            },
            sleep: { _ in try await sleepUntilCancelled() }
        )
    }

    var tower: HubSession { env.sessions[Self.tower]! } // swiftlint:disable:this force_unwrapping
    var host: HubSession { env.sessions[Self.host]! } // swiftlint:disable:this force_unwrapping

    /// Both hubs publish a heartbeat; `linked: false` drops the tower's link (a removal on the tower's side).
    func publishHeartbeats(towerLinked: Bool = true, hostLinked: Bool = true) async throws {
        let towerLink = HeartbeatAOHLink(workspaceLinkID: Self.link, role: .primary, hostID: Self.towerHost, peerHostID: Self.piHost)
        let hostLink = HeartbeatAOHLink(workspaceLinkID: Self.link, role: .aoh, hostID: Self.piHost, peerHostID: Self.towerHost)
        try await publish(Self.tower, macName: "Acme Mac", link: towerLinked ? towerLink : nil)
        try await publish(Self.host, macName: "Pi at home", link: hostLinked ? hostLink : nil)
        await env.waitForBoot()
        for session in [tower, host] { _ = await session.refresh(.pull) }
    }

    private func publish(_ hubID: String, macName: String, link: HeartbeatAOHLink?) async throws {
        let at = Date()
        let heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: hubID, macName: macName, flavor: .default,
            lastPublishAt: at, lastRelayAt: at, relayBacklog: 0, accounts: [], enabledAt: at,
            ownerUser: "_owner-acme", sharing: .none, aohLink: link
        )
        // swiftlint:disable:next force_unwrapping
        try await TestHub.hub(over: transports[hubID]!, hubID).save([try CloudRecordFactory.record(for: heartbeat, modifiedAt: at)])
    }

    /// The zone's lease: held by `holder` (a link host id), or free with `lastWriter`.
    func lease(holder: String?, lastWriter: String?) {
        var json = #"{"epoch":4,"format":1"#
        if let holder { json += #","holder":"\#(holder)""# }
        if let lastWriter { json += #","last_writer":"\#(lastWriter)""# }
        json += "}"
        zone.put(AOHLeaseRecord.recordName, Self.seal(Data(json.utf8), name: AOHLeaseRecord.recordName), savedAt: now)
    }

    /// The host's `removed/<host>` record.
    func removeHost() {
        let name = AOHPeerZoneReader.removedPrefix + Self.piHost
        zone.put(name, Self.seal(Data("{}".utf8), name: name), savedAt: now)
    }

    /// Go `secure.SealPeer` (Kit `AOHTest.seal`): the phone never seals a peer record outside tests.
    static func seal(_ plain: Data, name: String) -> Data {
        let nonce = Data(repeating: 0x5a, count: 24)
        var header = Data("WTP".utf8) + [1]
        header += withUnsafeBytes(of: key.epoch.bigEndian) { Data($0) }
        header += withUnsafeBytes(of: key.id.uuid) { Data($0) }
        header += nonce
        let recordKey = HKDF<SHA256>.deriveKey(
            inputKeyMaterial: key.secret, salt: nonce, info: Data("wt/peer/record/v1".utf8), outputByteCount: 32
        )
        let name = Data(name.utf8)
        let aad = header + Data("wt/peer/name/v1".utf8) + [UInt8(name.count >> 8), UInt8(name.count & 0xff)] + name
        // swiftlint:disable:next force_try
        let box = try! ChaChaPoly.seal(plain, using: recordKey, nonce: ChaChaPoly.Nonce(data: Data(count: 12)), authenticating: aad)
        return header + box.ciphertext + box.tag
    }
}

/// The relay's `peer/<link>` zone as the phone's `changes` reads it: every call answers the whole zone (a resync
/// page), a deleted zone answers NOT_FOUND, a cut relay answers unreachable.
final class FakePeerZone: @unchecked Sendable {
    enum State { case live, gone, unreachable }

    private let lock = NSLock()
    private var records: [String: (Data, Date)] = [:]
    /// Names deleted since the zone began, answered as tombstones so the phone's cache drops them.
    private var dropped: Set<String> = []
    private var state = State.live
    private var seq: UInt64 = 0

    func put(_ name: String, _ sealed: Data, savedAt: Date) {
        lock.withLock { records[name] = (sealed, savedAt); dropped.remove(name); seq += 1 }
    }

    func set(_ state: State) { lock.withLock { self.state = state } }

    /// The record gone from the zone (a delete, or the relay's 30-day retention).
    func drop(_ name: String) {
        lock.withLock {
            records[name] = nil
            dropped.insert(name)
            seq += 1
        }
    }

    func changes(_ request: Relay_V1_Changes) throws -> Relay_V1_ChangesResult {
        try lock.withLock {
            switch state {
            case .gone: throw HostedRelayError.server(code: .notFound, retryAfter: nil)
            case .unreachable: throw HostedRelayError.unreachable
            case .live: break
            }
            var result = Relay_V1_ChangesResult()
            result.changed = records.map { name, value in
                var record = Relay_V1_Record()
                record.name = name
                record.envelope = value.0
                record.serverSavedAtMs = Int64(value.1.timeIntervalSince1970 * 1000)
                return record
            }
            result.deleted = Array(dropped)
            result.newSeq = seq
            return result
        }
    }
}
