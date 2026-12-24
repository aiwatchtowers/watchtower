import CryptoKit
import Foundation
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerRelayProto
import WatchtowerE2ETesting
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A phone with one workspace for the AOH Task 31 glue tests: `TestHub.hubA` is the tower (primary), `TestHub.hubB`
/// its always-on host, both live sessions whose replicas hold heartbeats naming each other (`aoh_link`), and a
/// fake relay zone whose lease the test sets, sealed under a test key that reaches the phone as production's does:
/// the tower's keybox `kb/<phone>/3` in the zone, opened by the environment's `AOHWorkspaceKeys` (no ring injected).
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
    /// The phone's paired keys (its identity, both hubs' links): what `AOHWorkspaceKeys` opens keyboxes with.
    let phoneKeys: InMemoryPhoneKeyStore
    /// The Keychain under the workspace ring: a relaunch builds another `AOHWorkspaceKeys` over it (`relaunchKeys`).
    let ringBackend = InMemoryKeychainBackend()
    private let paths: HubPaths
    private let defaults: UserDefaults

    /// The tower's RelayAuth key: it signs the host's `removed/` record (`removeHost`).
    static let relayAuth = Curve25519.Signing.PrivateKey()

    /// The vectors' workspace key (Kit `AOHTest.vectorKey`).
    static let key: AOHWorkspaceKey = {
        let id = UUID(uuid: (0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF))
        guard let key = AOHWorkspaceKey(id: id, epoch: 3, secret: Data((0 ..< 32).map { UInt8($0) })) else {
            preconditionFailure("a 32-byte non-zero secret")
        }
        return key
    }()

    /// `keybox: false` leaves the zone without this phone's keybox (the key has not reached it).
    init(_ test: XCTestCase, defaults: UserDefaults, keybox: Bool = true) throws {
        phoneKeys = try TestE2E.phoneStore()
        for hubID in [Self.tower, Self.host] { try TestHub.link(hubID, into: phoneKeys) }
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("aoh-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: true)
        // Runs last: every session is closed by then (`closeAtTeardown`).
        test.addTeardownBlock {
            XCTAssertEqual(Self.openFiles(under: base), [], "the fixture's files are closed")
            try? FileManager.default.removeItem(at: base)
        }
        let paths = HubPaths(
            groupDirectory: base.appendingPathComponent("g"),
            localDirectory: base.appendingPathComponent("l"),
            recordingsBase: base.appendingPathComponent("r")
        )
        self.paths = paths
        self.defaults = defaults
        var transports: [String: InMemoryCloudTransport] = [:]
        env = AppEnvironment(backend: .live, defaults: defaults) { _ in }
        for hubID in [Self.tower, Self.host] {
            let transport = InMemoryCloudTransport()
            transports[hubID] = transport
            let session = try Self.session(hubID, transport: transport, paths: paths, defaults: defaults)
            Self.closeAtTeardown(session, test)
            env.add(session)
        }
        self.transports = transports
        env.activate(Self.tower)
        let zone = zone
        env.aohZoneFetch = AOHPeerZoneFetch { try await zone.changes($0) }
        env.aohKeys = AOHWorkspaceKeys(keys: phoneKeys, store: AOHWorkspaceKeyRingStore(backend: ringBackend, group: nil))
        env.aohRelayAuthKey = { $0 == Self.tower ? Self.relayAuth.publicKey : nil }
        if keybox { putKeybox() }
        env.aohNow = { [weak self] in self?.now ?? Date() }
        env.aohRecheckPause = {}
    }

    /// Closes the session's databases, not only its loop: a press still waiting for a tower that never answers, or a
    /// test's `aohRecheckPause`, keeps the session alive past its test. Left open, about 13 files a session pile up
    /// until SQLite opens none (error 14) in some later test (#3557).
    private static func closeAtTeardown(_ session: HubSession, _ test: XCTestCase) {
        test.addTeardownBlock { @MainActor in
            await session.shutDown()
            session.closeDatabases()
        }
    }

    /// The files under `directory` this process holds open.
    nonisolated private static func openFiles(under directory: URL) -> [String] {
        (0 ..< getdtablesize()).compactMap { descriptor in
            var path = [CChar](repeating: 0, count: Int(MAXPATHLEN))
            guard fcntl(descriptor, F_GETPATH, &path) != -1 else { return nil }
            let name = String(cString: path)
            return name.contains(directory.lastPathComponent) ? name : nil
        }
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

    /// Another hub paired with the phone, outside the workspace (a third Mac): its live session, added to `env`.
    func addSession(_ hubID: String, test: XCTestCase) throws -> HubSession {
        let session = try Self.session(hubID, transport: InMemoryCloudTransport(), paths: paths, defaults: defaults)
        Self.closeAtTeardown(session, test)
        env.add(session)
        return session
    }

    var tower: HubSession { env.sessions[Self.tower]! } // swiftlint:disable:this force_unwrapping
    var host: HubSession { env.sessions[Self.host]! } // swiftlint:disable:this force_unwrapping

    /// What a current hub announces (shared press key spec §2): it dedupes Inbox presses by `press_id`.
    static let pressIDs = HeartbeatCapabilities(pressIDs: "on")

    /// The pair both heartbeats name.
    static let pair = AOHWorkspacePair(
        workspaceLinkID: link, primaryHubID: tower, aohHubID: host, primaryHostID: towerHost, aohHostID: piHost
    )

    /// An earlier launch paired the workspace (`AOHWorkspaceMemory`): call before `init` on the same defaults, so the
    /// pair is known before either heartbeat is read.
    static func remember(in defaults: UserDefaults) {
        AOHWorkspaceMemory(defaults: defaults).remember(pair)
    }

    /// Both hubs publish a heartbeat; `linked: false` drops the tower's link (a removal on the tower's side);
    /// `towerCapabilities` / `hostCapabilities` are what each says it serves (by default `press_ids` on). Returns once
    /// both sessions' replicas show them (`WorkbenchReplicaModel`, which the resend's `press_ids` gate reads).
    func publishHeartbeats(
        towerLinked: Bool = true,
        hostLinked: Bool = true,
        towerCapabilities: HeartbeatCapabilities? = AOHWorkspaceFixture.pressIDs,
        hostCapabilities: HeartbeatCapabilities? = AOHWorkspaceFixture.pressIDs
    ) async throws {
        try await publishHeartbeat(Self.tower, linked: towerLinked, capabilities: towerCapabilities)
        try await publishHeartbeat(Self.host, linked: hostLinked, capabilities: hostCapabilities)
    }

    /// One hub publishes its heartbeat (the other's may not have reached the phone yet).
    func publishHeartbeat(
        _ hubID: String, linked: Bool = true, capabilities: HeartbeatCapabilities? = AOHWorkspaceFixture.pressIDs
    ) async throws {
        let isTower = hubID == Self.tower
        let link = isTower
            ? HeartbeatAOHLink(workspaceLinkID: Self.link, role: .primary, hostID: Self.towerHost, peerHostID: Self.piHost)
            : HeartbeatAOHLink(workspaceLinkID: Self.link, role: .aoh, hostID: Self.piHost, peerHostID: Self.towerHost)
        try await publish(hubID, macName: isTower ? "Acme Mac" : "Pi at home", link: linked ? link : nil, capabilities: capabilities)
        await env.waitForBoot()
        let session = isTower ? tower : host
        _ = await session.refresh(.pull)
        let seen = await awaitBounded {
            let beat = session.workbenchReplica.snapshot.heartbeat
            return beat?.capabilities == capabilities && beat?.aohLink == (linked ? link : nil)
        }
        if !seen { throw HeartbeatNotSeen() }
    }

    struct HeartbeatNotSeen: Error {}

    private func publish(
        _ hubID: String, macName: String, link: HeartbeatAOHLink?, capabilities: HeartbeatCapabilities?
    ) async throws {
        let at = Date()
        let heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: hubID, macName: macName, flavor: .default,
            lastPublishAt: at, lastRelayAt: at, relayBacklog: 0, accounts: [], enabledAt: at,
            ownerUser: "_owner-acme", sharing: .none, capabilities: capabilities, aohLink: link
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

    /// The host's `removed/<host>` record, signed by `signer` (the tower's RelayAuth key, as Go `link.SealRemoval`).
    func removeHost(signer: Curve25519.Signing.PrivateKey = AOHWorkspaceFixture.relayAuth) {
        let name = AOHPeerZoneReader.removedPrefix + Self.piHost
        zone.put(name, Self.seal(Self.removal(signer: signer), name: name), savedAt: now)
    }

    /// Go `link.Removal`'s plaintext: `{workspace_link_id, aoh, at, sig}`.
    static func removal(signer: Curve25519.Signing.PrivateKey) -> Data {
        let at = "2027-01-02T03:04:05Z"
        // swiftlint:disable:next force_unwrapping
        let signed = AOHRemovalVerifier.signedBytes(workspaceLinkID: link, aoh: piHost, at: at)!
        // swiftlint:disable:next force_try
        let sig = try! signer.signature(for: signed).base64EncodedString()
        return Data(#"{"workspace_link_id":"\#(link)","aoh":"\#(piHost)","at":"\#(at)","sig":"\#(sig)"}"#.utf8)
    }

    /// This phone's keybox of `key` from `writer` (Go `peer.SealKeybox`): the zone record `kb/<phone>/<epoch>`.
    func putKeybox(
        key: AOHWorkspaceKey = AOHWorkspaceFixture.key, writer: String = AOHWorkspaceFixture.tower, tamper: Bool = false
    ) {
        let name = AOHKeyboxReader.name(member: TestE2E.deviceIdentity.deviceID, epoch: key.epoch)
        var sealed = Self.keybox(key, name: name, writer: writer)
        if tamper { sealed[sealed.count - 1] ^= 0x01 }
        zone.put(name, sealed, savedAt: now)
    }

    static func keybox(_ key: AOHWorkspaceKey, name: String, writer: String) -> Data {
        let hub = TestHub.HubKeys(writer)
        let hubID = KeyDerivation.deviceID(signingPublicKey: hub.signing.publicKey)
        let secret = key.secret.withUnsafeBytes { Data($0) }.base64EncodedString()
        let payload = Data(#"{"id":"\#(key.id.uuidString.lowercased())","epoch":\#(key.epoch),"secret":"\#(secret)"}"#.utf8)
        // swiftlint:disable:next force_try
        return try! SealedBox.seal(
            InnerFrame(kind: "peer_keybox", id: name, payload: payload), envelopeClass: .keybox,
            to: TestE2E.deviceIdentity.agreement.publicKey,
            info: SealedBox.keyboxInfo(hubID: hubID, deviceID: TestE2E.deviceIdentity.deviceID),
            hubID: hubID, senderID: hubID, epoch: key.epoch, seq: 1, context: .peer(wireName: name), signer: hub.signing
        )
    }

    /// The app relaunched: a fresh `AOHWorkspaceKeys` over the same Keychain (and `store: nil` for none).
    func relaunchKeys(keychain: Bool = true) {
        env.aohKeys = AOHWorkspaceKeys(
            keys: phoneKeys, store: keychain ? AOHWorkspaceKeyRingStore(backend: ringBackend, group: nil) : nil
        )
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
