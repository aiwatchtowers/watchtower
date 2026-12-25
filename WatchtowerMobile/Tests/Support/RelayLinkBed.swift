import CryptoKit
import Foundation
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerRelayProto
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The live `AppRoot` over `FakeHostedRelay` (`HostedRelayLinkOps`, `TransportFactory.live(relay:)`,
/// `HubSessionFactory.live`), and a test Mac on its own client that answers and publishes as the hub does.
@MainActor
struct RelayLinkBed {
    let fake: FakeHostedRelay
    let shared: SharedRelaySession
    let sockets: SocketCounter
    let phone: HostedRelayClient
    let mac: HostedRelayClient
    let macKey: Data
    let root: AppRoot
    let linkClock: GateLinkClock
    let defaults: UserDefaults

    private var hubID: String { TestE2E.hubID.uuidString }

    /// The Mac's data zone.
    var dataZone: String { "data/\(mac.deviceID)" }
    /// The phone's mailbox.
    var mailbox: String { "relay/\(mac.deviceID)/\(phone.deviceID)" }

    /// The Mac's relay code: v4, Relay only (a headless host), its relay identity.
    func code(macName: String = "build-box") -> LinkPayload {
        let iat = Int64(linkClock.start.timeIntervalSince1970) - 10
        return LinkPayload(
            v: 4, container: nil, hubID: hubID, macName: macName, ownerUser: nil, nonce: LinkPayload.makeNonce(),
            iat: iat, exp: iat + LinkPayload.lifetime,
            hubSigningKey: WireBytes.base64URL(TestE2E.hubSigningKey.publicKey.rawRepresentation),
            hubAgreementKey: WireBytes.base64URL(TestE2E.hubAgreementKey.publicKey.rawRepresentation),
            transport: .relay, transports: ["relay"], relayDeviceID: mac.deviceID, relayAuthPub: WireBytes.base64URL(macKey)
        )
    }

    /// The phone's keybox with the keys of `epoch` and of `previous`; `revoked` once the Mac removed the phone.
    func grant(epoch: UInt32 = 1, previous: UInt32? = nil, revoked: Bool = false) throws -> CloudRecord {
        let grant = DeviceGrant(
            deviceID: TestE2E.deviceID.uuidString, hubID: hubID, name: "Colleague A's iPhone", scope: .private, linked: !revoked,
            linkedAt: linkClock.start, typingAllowed: false, startSessionsAllowed: true, revoked: revoked ? true : nil
        )
        let keys = TestPhone.keyboxKeys(epoch: epoch, previous: previous)
        return try TestPhone.grantRecord(grant, keys: keys, modifiedAt: Date())
    }

    /// The Mac saves `plain`, sealed by the test hub at `epoch`, as a relay record of `zone`.
    func save(in zone: String, _ plain: CloudRecord, epoch: UInt32 = 1) async throws {
        let capture = InMemoryCloudTransport()
        try await TestE2E.hubTransport(TestE2E.hub(epoch: epoch, firstSeq: TestPhone.nextSeqBlock()), inner: capture).save([plain])
        let batch = try await capture.changes(in: plain.zone, since: nil)
        try await save(in: zone, sealed: [try XCTUnwrap(batch.changed.first)])
    }

    /// The Mac saves `records`, sealed already, in one batch.
    func save(in zone: String, sealed records: [CloudRecord]) async throws {
        var save = Relay_V1_Save()
        save.items = records.map { record in
            var item = Relay_V1_SaveItem()
            item.record.zone = zone
            item.record.name = record.recordName
            item.record.envelope = record.payload
            item.record.clientModifiedAtMs = Int64(record.modifiedAt.timeIntervalSince1970 * 1000)
            return item
        }
        _ = try await mac.save(save)
    }

    /// The record names the Mac reads in `zone`.
    func names(_ zone: String) async throws -> [String] {
        var changes = Relay_V1_Changes()
        changes.zone = zone
        return try await mac.changes(changes).changed.map(\.name)
    }

    /// The Mac's readers sync names the phone: it may read the data zone.
    func nameThePhoneAReader() async throws {
        var readers = Relay_V1_SetHubReaders()
        readers.phoneDeviceIds = [phone.deviceID]
        _ = try await mac.perform(.setHubReaders(readers))
    }
}

/// The seams a relay bed's test sets on the phone's side.
struct RelayLinkBedSeams {
    var http: (any RelayHTTP) -> any RelayHTTP = { $0 }
    var sockets: (any RelaySocketDialer) -> any RelaySocketDialer = { $0 }
    var sleep: @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    var makeNetworkPath: @Sendable () -> any NetworkPathReading = { SystemNetworkPath() }
}

extension XCTestCase {
    /// `paying` false: a free phone that never registered (#2488), as a new iPhone is.
    @MainActor
    func makeRelayLinkBed(paying: Bool = true, seams: RelayLinkBedSeams = RelayLinkBedSeams()) async throws -> RelayLinkBed {
        let relayClock = ManualRelayClock(now: Date())
        let fake = FakeHostedRelay(attest: .off, clock: relayClock)
        let sockets = SocketCounter(inner: seams.sockets(fake.sockets))
        let parts = RelayParts(
            attest: FakeAppAttest(), keychain: InMemoryKeychainBackend(), keychainGroup: nil, http: seams.http(fake.http),
            sockets: sockets, clock: relayClock
        )
        let shared = SharedRelaySession(config: RelayConfig.parse(fake.origin)) { parts }
        let phone = try XCTUnwrap(try shared.session()).client
        if paying {
            _ = try await phone.register()
            try await phone.login()
            let account = try await fake.accountID(ofPhone: phone.deviceID)
            try await fake.setEntitlement(accountID: account, state: "active", for: .seconds(365 * 86_400))
        }

        let macKey = try Curve25519.Signing.PrivateKey(rawRepresentation: Data(repeating: 7, count: 32))
        let mac = HostedRelayClient(
            origin: try RelayOrigin(fake.origin), signer: Ed25519RelaySigner(macKey), kind: .mac,
            attestor: RelayAttestor(attest: FakeAppAttest(), keys: InMemoryAppAttestKeyStore(), clock: relayClock),
            http: fake.http, sockets: fake.sockets, clock: relayClock
        )
        _ = try await mac.register()
        try await mac.login()

        let base = FileManager.default.temporaryDirectory.appendingPathComponent("relay-e2e-\(UUID().uuidString)", isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let paths = HubPaths(
            groupDirectory: base.appendingPathComponent("group", isDirectory: true),
            localDirectory: base.appendingPathComponent("local", isDirectory: true),
            recordingsBase: base.appendingPathComponent("phone-recordings", isDirectory: true)
        )
        for directory in [paths.groupDirectory, paths.localDirectory, paths.recordingsBase] {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        }
        let keyStore = try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity)
        let defaults = try makeDefaults()
        let registry = try HubRegistry(path: paths.registryPath)
        let identity = DeviceIdentity(
            deviceID: try keyStore.deviceID()?.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0"
        )
        let transports = TransportFactory.live(relay: shared)
        let factory = HubSessionFactory.live(
            paths: paths, keys: keyStore, transports: transports, sleep: seams.sleep, makeNetworkPath: seams.makeNetworkPath
        )
        let env = try AppEnvironment.live(
            registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults, relay: shared
        ) { _ in }
        // As the scene does: a session on the relay dials only once active, and the test host's own state says nothing.
        env.setActive(true)
        let linkClock = GateLinkClock()
        addTeardownBlock { linkClock.release() }
        let root = AppRoot(
            env: env, registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults,
            linking: LinkingViewModel(
                access: FakeLinkAccess(log: LinkEventLog()), store: LinkStore(defaults: defaults), identity: identity,
                keys: keyStore, clock: linkClock, relay: HostedRelayLinkOps(relay: shared)
            ),
            startWork: nil,
            farewellDelivery: .live(transports: transports)
        )
        addTeardownBlock { @MainActor in
            for session in env.sessions.values {
                await session.shutDown()
                session.closeDatabases()
            }
        }
        return RelayLinkBed(
            fake: fake, shared: shared, sockets: sockets, phone: phone, mac: mac, macKey: macKey.publicKey.rawRepresentation,
            root: root, linkClock: linkClock, defaults: defaults
        )
    }
}
