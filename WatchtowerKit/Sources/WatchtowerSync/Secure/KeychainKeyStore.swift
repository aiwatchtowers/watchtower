import CryptoKit
import Foundation

/// The phone's keys. Secrets are `whenUnlocked`; only the public hub signing key, the device id and the alert material
/// (no data key, no meta key) are `afterFirstUnlock`. Every item but `alert.<hub_id>` goes to `privateGroup` explicitly (F20).
/// No fallback to UserDefaults or files for any key.
public final class KeychainPhoneKeyStore: PhoneKeyStore, @unchecked Sendable {
    private let backend: any KeychainBackend
    private let privateGroup: String?
    private let alertGroup: String?
    private let now: @Sendable () -> Date
    /// Recursive: `updateHubLink`'s closure may read the identity (`merging` needs it) on the same thread.
    private let lock = NSRecursiveLock()
    /// true while an `updateHubLink` closure runs (read and written under `lock`): a write then throws
    /// `.reentrantWrite`, so the outer write can never silently undo it (an unlink undone).
    private var updatingHubLink = false

    /// `now` dates the epoch retention of `saveHubLink`.
    public init(
        backend: any KeychainBackend,
        privateGroup: String?,
        alertGroup: String?,
        now: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.backend = backend
        self.privateGroup = privateGroup
        self.alertGroup = alertGroup
        self.now = now
    }

    private func put(_ data: Data, _ account: String, _ access: KeyAccess, useAlertGroup: Bool = false) throws {
        try backend.write(data, account: account, access: access, group: useAlertGroup ? alertGroup : privateGroup, dataProtection: true)
    }

    private func putIfChanged(_ data: Data, _ account: String, _ access: KeyAccess, useAlertGroup: Bool = false) throws {
        guard try backend.read(account: account, group: useAlertGroup ? alertGroup : privateGroup) != data else { return }
        try put(data, account, access, useAlertGroup: useAlertGroup)
    }

    /// A JSON item is compared by value, not by bytes: `JSONEncoder` does not fix the order of an object's keys, so
    /// two encodings of one value can differ and a byte compare would rewrite an unchanged item. An item that does
    /// not decode is rewritten.
    private func putIfChanged<Value: Codable & Equatable>(
        _ value: Value, _ account: String, _ access: KeyAccess, useAlertGroup: Bool = false
    ) throws {
        if let stored = try backend.read(account: account, group: useAlertGroup ? alertGroup : privateGroup),
           (try? JSONDecoder().decode(Value.self, from: stored)) == value { return }
        try put(try JSONEncoder().encode(value), account, access, useAlertGroup: useAlertGroup)
    }

    public func identity() throws -> DeviceIdentityKeys {
        try lock.withLock {
            let sigData = try backend.read(account: "identity.sig", group: privateGroup)
            let kxData = try backend.read(account: "identity.kx", group: privateGroup)
            let keys: DeviceIdentityKeys
            switch (sigData, kxData) {
            case let (sig?, kx?):
                keys = try Self.parseIdentity(sig, kx)
            case (nil, nil):
                keys = try createIdentity()
            default:
                // One half present: recreating would silently replace the device identity.
                throw KeyStoreError.corrupt("device identity is half present")
            }
            let idData = Data(keys.deviceID.uuidString.utf8)
            if try backend.read(account: "deviceid", group: privateGroup) != idData {
                try put(idData, "deviceid", .afterFirstUnlock)
            }
            return keys
        }
    }

    public func existingIdentity() throws -> DeviceIdentityKeys? {
        try lock.withLock {
            let sigData = try backend.read(account: "identity.sig", group: privateGroup)
            let kxData = try backend.read(account: "identity.kx", group: privateGroup)
            switch (sigData, kxData) {
            case let (sig?, kx?): return try Self.parseIdentity(sig, kx)
            case (nil, nil): return nil
            default: throw KeyStoreError.corrupt("device identity is half present")
            }
        }
    }

    /// Add-only creation. Losing the race on `identity.sig` (another creator) loads what that creator stored;
    /// losing it on `identity.kx` means two creators interleaved and is corrupt.
    private func createIdentity() throws -> DeviceIdentityKeys {
        let fresh = DeviceIdentityKeys(signing: Curve25519.Signing.PrivateKey(), agreement: Curve25519.KeyAgreement.PrivateKey())
        guard try backend.add(
            fresh.signing.rawRepresentation, account: "identity.sig", access: .whenUnlocked, group: privateGroup, dataProtection: true)
        else {
            guard let sig = try backend.read(account: "identity.sig", group: privateGroup),
                  let kx = try backend.read(account: "identity.kx", group: privateGroup) else {
                throw KeyStoreError.corrupt("device identity is half present")
            }
            return try Self.parseIdentity(sig, kx)
        }
        guard try backend.add(
            fresh.agreement.rawRepresentation, account: "identity.kx", access: .whenUnlocked, group: privateGroup, dataProtection: true)
        else { throw KeyStoreError.corrupt("device identity was created concurrently") }
        return fresh
    }

    private static func parseIdentity(_ sig: Data, _ kx: Data) throws -> DeviceIdentityKeys {
        do {
            return DeviceIdentityKeys(
                signing: try Curve25519.Signing.PrivateKey(rawRepresentation: sig),
                agreement: try Curve25519.KeyAgreement.PrivateKey(rawRepresentation: kx))
        } catch {
            throw KeyStoreError.corrupt("device identity keys do not parse")
        }
    }

    public func hubLink(_ hubID: String) throws -> HubLinkKeys? {
        guard let data = try backend.read(account: "hub.\(hubID)", group: privateGroup) else { return nil }
        do { return try JSONDecoder().decode(HubLinkKeys.self, from: data) } catch {
            throw KeyStoreError.corrupt("hub link does not decode")
        }
    }

    public func saveHubLink(_ keys: HubLinkKeys) throws {
        try lock.withLock {
            guard !updatingHubLink else { throw KeyStoreError.reentrantWrite }
            _ = try writeHubLink(keys)
        }
    }

    public func updateHubLink(_ hubID: String, _ change: (HubLinkKeys) throws -> HubLinkKeys) throws -> HubLinkKeys? {
        try lock.withLock {
            guard !updatingHubLink else { throw KeyStoreError.reentrantWrite }
            guard let current = try hubLink(hubID) else { return nil }
            updatingHubLink = true
            defer { updatingHubLink = false }
            let changed = try change(current)
            guard changed.hubID == hubID else { throw KeyStoreError.corrupt("a hub link update changed its hub id") }
            return try writeHubLink(changed)
        }
    }

    /// Checks every key, keeps `retained(now:)` and writes each of the three copies that differs from what the
    /// Keychain holds, so a retry after a failure between writes repairs the copies left behind (an unchanged
    /// link writes nothing). Returns what the secret item holds. Callers hold `lock`.
    private func writeHubLink(_ keys: HubLinkKeys) throws -> HubLinkKeys {
        let ephemerals = [keys.currentKX, keys.offeredKX].compactMap { $0 }
        var sizes: [Data] = [keys.hubSigningKey, keys.hubAgreementKey] + (keys.metaKey.map { [$0] } ?? [])
        for epoch in keys.epochs {
            sizes += [epoch.dataKey, epoch.alertKey]
            if let pair = epoch.relayKeys { sizes += [pair.p2h, pair.h2p, pair.hubPub, pair.devicePub] }
            if let cleared = epoch.relayKeysCleared { sizes += [cleared.hubPub, cleared.devicePub].compactMap { $0 } }
        }
        for ephemeral in ephemerals { sizes += [ephemeral.publicKey, ephemeral.privateKey] }
        guard sizes.allSatisfy({ $0.count == 32 }) else { throw KeyStoreError.corrupt("a hub link key is not 32 bytes") }
        for ephemeral in ephemerals { _ = try ephemeral.agreementKey() }
        // The NSE's alert material carries the same epochs, so it opens an alert sealed in any kept one. Built field
        // by field: no data key, no relay keys, no ephemeral key ever reaches the afterFirstUnlock copy.
        let trimmed = keys.retained(now: now())
        let alert = AlertMaterial(
            epochs: trimmed.epochs.map { EpochKeys(epoch: $0.epoch, dataKey: Data(), alertKey: $0.alertKey) },
            hubSigningKey: keys.hubSigningKey)
        try putIfChanged(trimmed, "hub.\(keys.hubID)", .whenUnlocked)
        try putIfChanged(keys.hubSigningKey, "hubpub.\(keys.hubID)", .afterFirstUnlock)
        try putIfChanged(alert, "alert.\(keys.hubID)", .afterFirstUnlock, useAlertGroup: true)
        return trimmed
    }

    public func removeHubLink(_ hubID: String) throws {
        try lock.withLock {
            guard !updatingHubLink else { throw KeyStoreError.reentrantWrite }
            try backend.delete(account: "hub.\(hubID)", group: privateGroup)
            try backend.delete(account: "hubpub.\(hubID)", group: privateGroup)
            try backend.delete(account: "alert.\(hubID)", group: alertGroup)
            // A build before the alerts group wrote the alert material to the private group: no K_alert stays behind.
            if alertGroup != privateGroup { try backend.delete(account: "alert.\(hubID)", group: privateGroup) }
        }
    }

    public func hubSigningKey(_ hubID: String) throws -> Curve25519.Signing.PublicKey? {
        guard let data = try backend.read(account: "hubpub.\(hubID)", group: privateGroup) else { return nil }
        do { return try Curve25519.Signing.PublicKey(rawRepresentation: data) } catch {
            throw KeyStoreError.corrupt("hub signing key does not parse")
        }
    }

    public func alertMaterial(_ hubID: String) throws -> AlertMaterial? {
        try Self.alertMaterial(hubID, backend: backend, alertGroup: alertGroup)
    }

    /// The notification extension's read (F21): the alert group only, no store, so nothing else is in reach. Same
    /// contract as the instance method: nil when absent, `.locked`/`.corrupt` otherwise.
    public static func alertMaterial(_ hubID: String, backend: any KeychainBackend, alertGroup: String?) throws -> AlertMaterial? {
        guard let data = try backend.read(account: "alert.\(hubID)", group: alertGroup) else { return nil }
        do { return try JSONDecoder().decode(AlertMaterial.self, from: data) } catch {
            throw KeyStoreError.corrupt("alert material does not decode")
        }
    }

    /// The extension's read for one push. A CloudKit ref names its hub by the zone, spelled exactly as the link
    /// stored it, and differently cased zones are different zones: it gets the exact read only. The relay's inline
    /// push lost the link's spelling to the envelope's UUID bytes: it gets ``alertMaterial(anySpellingOf:backend:alertGroup:)``.
    public static func alertMaterial(
        for source: AlertSource, backend: any KeychainBackend, alertGroup: String?
    ) throws -> (hubID: String, material: AlertMaterial)? {
        switch source {
        case .fetchRecord(let ref):
            return try alertMaterial(ref.hubID, backend: backend, alertGroup: alertGroup).map { (ref.hubID, $0) }
        case .inline(let hubID, _):
            return try alertMaterial(anySpellingOf: hubID, backend: backend, alertGroup: alertGroup)
        }
    }

    /// The extension's read for an alert whose hub id came from the envelope's UUID bytes (the relay's inline
    /// push), which spell it in upper case, while the link stored the hub's own text id, which may be lower case.
    /// Tries the id as given, then lower, then upper case (a mixed-case link id is not tried), and answers the
    /// spelling that matched: tap routing and the Notification Center sweep compare it with the link's id exactly.
    /// An undecodable item under one spelling does not hide a good one under the next; `.locked` and `.corrupt`
    /// are thrown only when no spelling decodes.
    public static func alertMaterial(
        anySpellingOf hubID: String, backend: any KeychainBackend, alertGroup: String?
    ) throws -> (hubID: String, material: AlertMaterial)? {
        var tried: Set<String> = []
        var corrupt: KeyStoreError?
        for spelling in [hubID, hubID.lowercased(), hubID.uppercased()] where tried.insert(spelling).inserted {
            do {
                if let material = try alertMaterial(spelling, backend: backend, alertGroup: alertGroup) {
                    return (spelling, material)
                }
            } catch let error as KeyStoreError {
                guard case .corrupt = error else { throw error }
                corrupt = corrupt ?? error
            }
        }
        if let corrupt { throw corrupt }
        return nil
    }

    public func deviceID() throws -> UUID? {
        guard let data = try backend.read(account: "deviceid", group: privateGroup) else { return nil }
        guard let text = String(data: data, encoding: .utf8), let id = UUID(uuidString: text) else {
            throw KeyStoreError.corrupt("device id does not parse")
        }
        return id
    }
}

/// The Mac hub's identity: `afterFirstUnlock` (D2, the hub answers while the screen is locked), data protection keychain.
public final class KeychainHubKeyStore: HubKeyStore, @unchecked Sendable {
    private let backend: any KeychainBackend
    private let lock = NSLock()

    public init(backend: any KeychainBackend) {
        self.backend = backend
    }

    public func hubIdentity(hubID: String) throws -> (keys: HubIdentityKeys, created: Bool) {
        try lock.withLock {
            if let existing = try load(hubID) { return (existing, false) }
            let fresh = HubIdentityKeys(
                signing: Curve25519.Signing.PrivateKey(), agreement: Curve25519.KeyAgreement.PrivateKey(),
                wrapKey: SymmetricKey(size: .bits256))
            let items = [
                ("hubid.\(hubID).sig", fresh.signing.rawRepresentation),
                ("hubid.\(hubID).kx", fresh.agreement.rawRepresentation),
                ("hubid.\(hubID).wrap", fresh.wrapKey.withUnsafeBytes { Data($0) })
            ]
            for (index, item) in items.enumerated() {
                let added = try backend.add(item.1, account: item.0, access: .afterFirstUnlock, group: nil, dataProtection: true)
                guard added else {
                    // Another creator got there. Losing the first item means its identity is (becoming) the stored one;
                    // losing a later one means two creators interleaved, which is never mixed silently.
                    if index == 0, let existing = try load(hubID) { return (existing, false) }
                    throw KeyStoreError.corrupt("hub identity was created concurrently")
                }
            }
            return (fresh, true)
        }
    }

    public func existingHubIdentity(hubID: String) throws -> HubIdentityKeys? {
        try lock.withLock { try load(hubID) }
    }

    /// nil when no item exists; all three must parse, otherwise `.corrupt`.
    private func load(_ hubID: String) throws -> HubIdentityKeys? {
        let sig = try backend.read(account: "hubid.\(hubID).sig", group: nil)
        let kx = try backend.read(account: "hubid.\(hubID).kx", group: nil)
        let wrap = try backend.read(account: "hubid.\(hubID).wrap", group: nil)
        switch (sig, kx, wrap) {
        case (nil, nil, nil): return nil
        case let (sig?, kx?, wrap?):
            guard wrap.count == 32 else { throw KeyStoreError.corrupt("hub wrap key is not 32 bytes") }
            do {
                return HubIdentityKeys(
                    signing: try Curve25519.Signing.PrivateKey(rawRepresentation: sig),
                    agreement: try Curve25519.KeyAgreement.PrivateKey(rawRepresentation: kx),
                    wrapKey: SymmetricKey(data: wrap))
            } catch {
                throw KeyStoreError.corrupt("hub identity keys do not parse")
            }
        default:
            // A partial identity is never replaced silently: the wrap key guards the sealed epoch keys.
            throw KeyStoreError.corrupt("hub identity is partially present")
        }
    }

    public func deleteHubIdentity(hubID: String) throws {
        try lock.withLock {
            for suffix in ["sig", "kx", "wrap"] { try backend.delete(account: "hubid.\(hubID).\(suffix)", group: nil) }
        }
    }
}
