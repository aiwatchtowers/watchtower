import Foundation
import os
import WatchtowerHostedRelay
import WatchtowerSync

/// Whether this phone may use the hosted relay at all: an origin is configured (`RelayConfig`) and the device
/// has App Attest. `.off` routes every hub over CloudKit and builds nothing relay-shaped (relay client Phase 3,
/// dark ship; R18).
enum RelayAvailability: Equatable, Sendable {
    enum Off: Equatable, Sendable {
        /// No origin: every committed build setting, so every Release build.
        case notConfigured
        /// App Attest is not supported on this device: the relay refuses it.
        case unsupportedDevice
    }

    case off(Off)
    case available(RelayOrigin)

    /// The relay's origin; nil while off.
    var origin: RelayOrigin? {
        if case .available(let origin) = self { return origin }
        return nil
    }

    static func evaluate(config: RelayConfig, attestSupported: Bool) -> Self {
        evaluate(config: config) { attestSupported }
    }

    /// Asks `attestSupported` (a DeviceCheck call) only when an origin is configured.
    static func evaluate(config: RelayConfig, attestSupported: () -> Bool) -> Self {
        guard let origin = config.origin else { return .off(.notConfigured) }
        return attestSupported() ? .available(origin) : .off(.unsupportedDevice)
    }
}

/// What the phone's relay objects are made of. The live parts reach DeviceCheck, the Keychain and the network
/// once used, so they are built only for a configured origin (`SharedRelaySession`).
struct RelayParts: Sendable {
    var attest: any AppAttesting
    var keychain: any KeychainBackend
    /// The app's private Keychain group, never the alerts group the NotifyService extension reads.
    var keychainGroup: String?
    var http: any RelayHTTP
    var sockets: any RelaySocketDialer
    var clock: any RelayClock = SystemRelayClock()

    /// DeviceCheck's App Attest, the app's own Keychain group, ephemeral URL sessions.
    static func live(bundle: Bundle = .main) throws -> Self {
        Self(
            attest: DeviceCheckAppAttest(),
            keychain: SecItemKeychainBackend(),
            keychainGroup: try PhoneKeychain.privateGroup(in: bundle.infoDictionary ?? [:]),
            http: URLSessionRelayHTTP(),
            sockets: URLSessionRelaySocketDialer()
        )
    }
}

/// The process's one relay session (R2): every relay transport of the app attaches to it, so the device never
/// opens two sockets. Built on first use and only when the relay is `.available`; until then (and always while
/// `.off`) no relay identity, Keychain item, App Attest call or connection exists.
final class SharedRelaySession: @unchecked Sendable {
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "HostedRelay")

    let availability: RelayAvailability
    /// The parts, kept only when the relay is available.
    private let parts: RelayParts?
    private let lock = NSLock()
    private var built: HostedRelaySession?
    /// The built session's `relay_auth` signer: the device record's relay-id proof (Phase 3b Task 19).
    private var signer: (any RelaySigner)?
    /// The one identity instance the session and every account call use, so their Keychain writes take one lock and
    /// `reset()` retires them all; a new one after `reset()`.
    private var identity: KeychainRelayIdentity?
    /// The last reset's ending of the old session: the next session dials only after it (one socket per device).
    private var ending: Task<Void, Never>?
    /// Whether this phone's relay account was deleted or reset and wiped here (`RelayAccountDeletion.wipedHere`): no
    /// new `relay_auth` key then but on the owner's Buy or Restore (`account(press: true)`), so no saved Relay route,
    /// link op or reader makes a new account unasked (#3349).
    private let deletedHere: @Sendable () -> Bool
    /// The origin a deletion's wipe is owed to (`RelayAccountDeletion.wipeOwedKey`); nil when none. While it is this
    /// relay's, no key is made, not even on a press: the owed wipe would erase it (C2). The wipe itself runs at the
    /// next launch, foreground or Try Again, and the press after it makes the key.
    private let wipeOwedTo: @Sendable () -> String?

    /// `parts` is called only for a configured origin, at most once. Parts that cannot be built (a build
    /// without its Keychain group) leave the relay off, logged: the app still boots on CloudKit.
    init(
        config: RelayConfig,
        deletedHere: @escaping @Sendable () -> Bool = { false },
        wipeOwedTo: @escaping @Sendable () -> String? = { nil },
        parts makeParts: () throws -> RelayParts
    ) {
        self.deletedHere = deletedHere
        self.wipeOwedTo = wipeOwedTo
        guard config.origin != nil else {
            availability = .off(.notConfigured)
            parts = nil
            return
        }
        let parts: RelayParts
        do {
            parts = try makeParts()
        } catch {
            Self.logger.error("relay off: its parts could not be built")
            availability = .off(.notConfigured)
            self.parts = nil
            return
        }
        availability = RelayAvailability.evaluate(config: config) { parts.attest.isSupported }
        if case .available = availability {
            self.parts = parts
        } else {
            self.parts = nil
            Self.logger.notice("relay off: App Attest unsupported")
        }
    }

    /// The relay is off for good in this process.
    static let off = SharedRelaySession()

    private init() {
        availability = .off(.notConfigured)
        parts = nil
        deletedHere = { false }
        wipeOwedTo = { nil }
    }

    /// Whether the session was built.
    var isBuilt: Bool { lock.withLock { built != nil } }

    /// The session, built on first use (the relay identity is created in the Keychain then); nil while the relay
    /// is `.off`. Throws the Keychain's error (a locked device) and builds nothing then.
    func session() throws -> HostedRelaySession? {
        guard case .available(let origin) = availability, let parts else { return nil }
        return try lock.withLock {
            try buildIfNeeded(origin: origin, parts: parts, press: false).session
        }
    }

    /// The built session and its identity, built first; under `lock`.
    private func buildIfNeeded(
        origin: RelayOrigin, parts: RelayParts, press: Bool
    ) throws -> (session: HostedRelaySession, identity: KeychainRelayIdentity) {
        let identity = currentIdentity(parts)
        if let built { return (built, identity) }
        // While a deletion is pending an existing key still serves (the deletion call and its retry log in with it),
        // but none is created: a marker with no key is the sign to finish the wipe. After the wipe only the owner's
        // Buy or Restore creates one (`deletedHere`). While a wipe is owed to this relay none is created at all.
        let owed = wipeOwedTo
        let owesWipe: @Sendable () -> Bool = { owed() == origin.string }
        let blocked = Self.registrationBlocked { try identity.deletionMarker() } || owesWipe() || (!press && deletedHere())
        let signer: any RelaySigner
        if blocked {
            guard let existing = try identity.existingSigner() else { throw RelayRegistrationBlocked() }
            signer = existing
        } else {
            signer = try identity.signer()
        }
        // Every register of this client (a transport's start, an account op) asks again: no register once the
        // identity is retired, while a deletion is pending or while its wipe is owed here.
        let registrationBlocked: @Sendable () -> Bool = {
            identity.isRetired || Self.registrationBlocked { try identity.deletionMarker() } || owesWipe()
        }
        let storedAccountID: @Sendable () throws -> String? = {
            try identity.accountID(origin: origin)?.uuidString.lowercased()
        }
        let client = HostedRelayClient(
            origin: origin,
            signer: signer,
            kind: .phone,
            attestor: RelayAttestor(attest: parts.attest, keys: identity, clock: parts.clock),
            http: parts.http,
            sockets: parts.sockets,
            clock: parts.clock,
            registrationBlocked: registrationBlocked,
            storedAccountID: storedAccountID
        )
        let session = HostedRelaySession(client: client, after: ending)
        built = session
        self.signer = signer
        return (session, identity)
    }

    /// The identity instance of the current session; under `lock`.
    private func currentIdentity(_ parts: RelayParts) -> KeychainRelayIdentity {
        if let identity { return identity }
        let fresh = KeychainRelayIdentity(backend: parts.keychain, group: parts.keychainGroup)
        identity = fresh
        return fresh
    }

    /// The identity, without building the session; nil while `.off`.
    private func keychainIdentity() -> KeychainRelayIdentity? {
        guard case .available = availability, let parts else { return nil }
        return lock.withLock { currentIdentity(parts) }
    }

    /// Whether this phone already holds a `relay_auth` key. Reads the Keychain and creates nothing; false while `.off`.
    func hasIdentity() throws -> Bool {
        guard let identity = keychainIdentity() else { return false }
        if isBuilt { return true }
        return try identity.existingSigner() != nil
    }

    /// The relay account on the session (built first, so the identity is created on first use); nil while `.off`.
    /// `press` is the owner's Buy or Restore: the one use that creates a key after the account was deleted here.
    func account(press: Bool = false) throws -> HostedRelayAccount? {
        guard case .available(let origin) = availability, let parts else { return nil }
        let (session, identity) = try lock.withLock { try buildIfNeeded(origin: origin, parts: parts, press: press) }
        return HostedRelayAccount(session: session, identity: identity)
    }

    // MARK: - Account deletion (#3349)

    /// The relay device id of the key the session signs with: the built session's, else the stored key's; nil with no
    /// key or while `.off`. Builds nothing and creates no key.
    func speaker() -> String? {
        guard case .available = availability, let parts else { return nil }
        return lock.withLock {
            if let built { return built.client.deviceID }
            guard let signer = try? currentIdentity(parts).existingSigner() else { return nil }
            return RelayAuthMessages.deviceID(publicKey: signer.publicKey)
        }
    }

    /// The marker of a pending account deletion (`relay.deletePending`); nil while `.off` or when none is stored.
    /// Throws when the Keychain cannot say (locked, unreadable).
    func deletionMarker() throws -> RelayDeletionMarker? {
        try keychainIdentity()?.deletionMarker()
    }

    /// Stores the marker, or deletes it for nil; nothing while `.off`. Throws when it is not stored.
    func setDeletionMarker(_ marker: RelayDeletionMarker?) throws {
        try keychainIdentity()?.setDeletionMarker(marker)
    }

    /// Whether nothing may register with the relay now: a deletion is pending, its marker cannot be read, or its wipe
    /// is owed here (`owesWipe`). Every path that would make a new account or send for one (the purchase's account id,
    /// the claim sweep, the account ops, `register_push`) asks this first. False while `.off`.
    func registrationBlocked() -> Bool {
        Self.registrationBlocked { try deletionMarker() } || owesWipe()
    }

    /// Whether a deletion's wipe is owed to this relay (`RelayAccountDeletion.wipeOwedKey`); false while `.off`.
    func owesWipe() -> Bool {
        guard case .available(let origin) = availability else { return false }
        return wipeOwedTo() == origin.string
    }

    /// True for a marker and for a read that throws: an unreadable marker is never "no deletion".
    static func registrationBlocked(_ marker: () throws -> RelayDeletionMarker?) -> Bool {
        do {
            return try marker() != nil
        } catch {
            logger.error("relay deletion marker unreadable: registration blocked")
            return true
        }
    }

    /// Ends the built session and retires its identity: a call still in flight on them stores no Keychain item and
    /// opens no socket, and the next use builds a new session over a new identity (a new `relay_auth` key once the
    /// wipe removed the old one). The old session ends in the background; the new one dials only after it ended.
    func reset() {
        lock.withLock { retireBuilt() }
    }

    /// `reset()`, then removes the relay identity (`KeychainRelayIdentity.wipe()`): the attest key id, the account id,
    /// the key, then the marker. Both under one lock, so no session is built over the old key in between. Nothing
    /// while `.off`. Throws the first failure, the marker kept.
    func wipe() throws {
        guard case .available = availability, let parts else { return }
        let wiped = lock.withLock {
            retireBuilt()
            return Result { try currentIdentity(parts).wipe() }
        }
        try wiped.get()
    }

    /// Forgets the built session, its signer and its identity, the identity retired, and starts the session's end;
    /// the next session dials only after it (`ending`). Under `lock`.
    private func retireBuilt() {
        identity?.retire()
        if let session = built {
            let prior = ending
            ending = Task {
                await prior?.value
                await session.end()
            }
        }
        built = nil
        signer = nil
        identity = nil
    }

    /// The device record's relay fields for `hubID` and `deviceID`, signed by this phone's `relay_auth` key (the
    /// session is built first); nil while the relay is `.off`.
    func relayIDProof(hubID: UUID, deviceID: UUID) throws -> RelayIDClaim? {
        guard try session() != nil, let signer = lock.withLock({ signer }) else { return nil }
        let proof = try RelayIDProof.sign(authPub: signer.publicKey, hubID: hubID, deviceID: deviceID, sign: signer.sign)
        return RelayIDClaim(relayDeviceID: proof.relayDeviceID, authPub: proof.authPub, sig: proof.sig)
    }
}

/// The link flow's relay ops on the process's one relay session (`HostedRelayPairing`): nothing is built until the
/// first op, and nothing at all while the relay is off (every op then throws `.unreachable`).
struct HostedRelayLinkOps: RelayLinkOps {
    let relay: SharedRelaySession
    /// The device's current Relay entitlement, read without an App Store sync (`StoreKitRelayStore.holdsCurrentEntitlement`);
    /// false in a build without a product.
    var entitlement: @Sendable () async -> Bool = { false }

    var availability: RelayAvailability { relay.availability }

    /// `entitlement` (bounded by the live provider, `SharedEntitlementRead`).
    func holdsRelayEntitlement() async -> Bool {
        await entitlement()
    }

    func deletionPending() -> Bool {
        relay.registrationBlocked()
    }

    private func pairing() throws -> HostedRelayPairing {
        guard let session = try relay.session() else { throw HostedRelayPairing.Refusal.unreachable }
        return HostedRelayPairing(session: session)
    }

    func phoneDeviceID() throws -> String {
        guard let session = try relay.session() else { throw HostedRelayPairing.Refusal.unreachable }
        return session.client.deviceID
    }

    /// The account read, after this phone's registration (#2488): a phone that never registered (no Settings press,
    /// no hub on Relay yet) would be refused at the read's login. `HostedRelayAccount.accountID()` registers once and
    /// is a no-op once the account id is known, and joins a register in flight (`HostedRelayClient.register`); its
    /// failure is thrown as `RelayRegistrationFailed`.
    func accountState() async throws -> (paying: Bool, macs: [String]) {
        try await register()
        return try await pairing().accountState()
    }

    private func register() async throws {
        // A deletion is pending (or cannot be ruled out): no new account for a link.
        guard !relay.registrationBlocked() else { throw RelayRegistrationFailed(refusal: nil) }
        let built: HostedRelayAccount?
        do {
            built = try relay.account()
        } catch is RelayRegistrationBlocked {
            // The account was deleted here and no key made since (#3349): a known free phone, so the route offers
            // Subscribe; only the owner's Buy or Restore makes a key.
            throw HostedRelayPairing.Refusal.notPaying
        }
        guard let account = built else { throw HostedRelayPairing.Refusal.unreachable }
        do {
            _ = try await account.accountID()
        } catch {
            let refusal: HostedRelayPairing.Refusal? = switch error as? RelaySubmitRefusal {
            case .updateRequired?: .updateRequired
            case let .attestationBackoff(until)?: .attestationBackoff(until: until)
            case .unreachable?: .unreachable
            default: nil
            }
            throw RelayRegistrationFailed(refusal: refusal)
        }
    }

    func open(mac: String) async throws -> (slot: String, expiresAt: Date) {
        try await pairing().open(mac: mac)
    }

    func vouch(hubDeviceID: String, authPub: Data) async throws {
        try await pairing().vouch(hubDeviceID: hubDeviceID, authPub: authPub)
    }

    func promote(slot: String) async throws {
        try await pairing().promote(slot: slot)
    }

    func close(slot: String) async {
        guard let pairing = try? pairing() else { return }
        await pairing.close(slot: slot)
    }

    func removeSlot(mac: String) async throws {
        try await pairing().removeSlot(mac: mac)
    }

    func addSlot(mac: String) async throws {
        try await pairing().addSlot(mac: mac)
    }

    func relayIDProof(hubID: UUID, deviceID: UUID) throws -> RelayIDClaim {
        guard let claim = try relay.relayIDProof(hubID: hubID, deviceID: deviceID) else {
            throw HostedRelayPairing.Refusal.unreachable
        }
        return claim
    }
}
