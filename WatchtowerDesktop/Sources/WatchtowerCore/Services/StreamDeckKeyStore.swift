import CryptoKit
import Foundation
import Security

/// Why the Stream Deck key could not be stored or read. Carries no key
/// material, so it may be logged.
package enum StreamDeckKeyError: Error, Equatable {
    /// Security.framework refused with this status.
    case keychain(status: OSStatus)
    /// The switch is on, but the Keychain has no item for its key id.
    case missing
    /// The item is there, but it is not the text of a 32-byte key.
    case malformed
    /// Other programs could read the key, so it was not used. A new one took
    /// its place, or the switch went off when the new one could not be stored.
    case replaced
}

/// The Keychain calls `StreamDeckKeyStore` makes.
package protocol StreamDeckKeychain: Sendable {
    func add(_ value: Data, account: String) throws
    /// The item's value, or nil when there is no item. Never shows a dialog.
    func read(account: String) throws -> Data?
    func delete(account: String) throws
    /// Whether a program other than the app can read the item without asking;
    /// false when there is no item. Never shows a dialog and never asks for
    /// the secret.
    func isOpenToOthers(account: String) throws -> Bool
}

/// One entry of an item's access list: what it allows, and to which programs
/// without a dialog.
struct KeychainAccessEntry: Equatable {
    let authorizations: [String]
    /// What macOS keeps to tell each program by; nil means every program.
    let programs: [Data]?

    /// Whether these authorizations let a program read the secret. macOS reads
    /// an empty list as every authorization.
    static func readsSecret(_ authorizations: [String]) -> Bool {
        authorizations.isEmpty || authorizations.contains(kSecACLAuthorizationAny as String)
            || authorizations.contains(kSecACLAuthorizationDecrypt as String)
    }

    /// The app that made the item is the only program on its list. Programs are
    /// counted over all entries, each one once: the same program in two entries
    /// is still one. The count decides, not the app's path, which an update or
    /// a move changes.
    static func areOpenToOthers(_ entries: [Self]) -> Bool {
        var named: Set<Data> = []
        for entry in entries where readsSecret(entry.authorizations) {
            guard let programs = entry.programs else { return true }
            named.formUnion(programs)
        }
        return named.count > 1
    }
}

/// The access list of a login keychain item. Its calls are deprecated with no
/// replacement for that keychain, so they are read through a protocol, as
/// `authenticationUI` is, and the deprecation is stated once, here.
protocol KeychainAccessReading<Item> {
    associatedtype Item
    var itemTypeID: CFTypeID { get }
    /// The state of the keychain `item` is in. Never unlocks it.
    func keychainState(of item: Item) throws -> SecKeychainStatus
    /// The entries that let a program read the secret. Shows no dialog while
    /// the item's keychain is unlocked.
    func secretEntries(of item: Item) throws -> [KeychainAccessEntry]
}

private struct DeprecatedKeychainAccess: KeychainAccessReading {
    @available(macOS, deprecated: 10.10)
    var itemTypeID: CFTypeID { SecKeychainItemGetTypeID() }

    @available(macOS, deprecated: 10.10)
    func keychainState(of item: SecKeychainItem) throws -> SecKeychainStatus {
        var keychain: SecKeychain?
        try check(SecKeychainItemCopyKeychain(item, &keychain))
        // Without this, the call below would answer for the default keychain.
        guard let keychain else { throw StreamDeckKeyError.keychain(status: errSecNoSuchKeychain) }
        var state: SecKeychainStatus = 0
        try check(SecKeychainGetStatus(keychain, &state))
        return state
    }

    @available(macOS, deprecated: 10.10)
    func secretEntries(of item: SecKeychainItem) throws -> [KeychainAccessEntry] {
        var access: SecAccess?
        try check(SecKeychainItemCopyAccess(item, &access))
        guard let access else { throw StreamDeckKeyError.keychain(status: errSecDecode) }
        var list: CFArray?
        try check(SecAccessCopyACLList(access, &list))
        guard let list else { throw StreamDeckKeyError.keychain(status: errSecDecode) }
        var entries: [KeychainAccessEntry] = []
        for element in list as [AnyObject] {
            guard CFGetTypeID(element) == SecACLGetTypeID() else {
                throw StreamDeckKeyError.keychain(status: errSecDecode)
            }
            let entry = unsafeDowncast(element, to: SecACL.self)
            guard let authorizations = SecACLCopyAuthorizations(entry) as? [String] else {
                throw StreamDeckKeyError.keychain(status: errSecDecode)
            }
            // Another entry may have a form with no list of programs to read.
            guard KeychainAccessEntry.readsSecret(authorizations) else { continue }
            var programs: CFArray?
            var description: CFString?
            var prompt = SecKeychainPromptSelector()
            try check(SecACLCopyContents(entry, &programs, &description, &prompt))
            try entries.append(KeychainAccessEntry(
                authorizations: authorizations, programs: programs.map(identities)))
        }
        return entries
    }

    @available(macOS, deprecated: 10.10)
    private func identities(of programs: CFArray) throws -> [Data] {
        try (programs as [AnyObject]).map { program in
            guard CFGetTypeID(program) == SecTrustedApplicationGetTypeID() else {
                throw StreamDeckKeyError.keychain(status: errSecDecode)
            }
            var identity: CFData?
            try check(SecTrustedApplicationCopyData(
                unsafeDowncast(program, to: SecTrustedApplication.self), &identity))
            guard let identity else { throw StreamDeckKeyError.keychain(status: errSecDecode) }
            return identity as Data
        }
    }

    private func check(_ status: OSStatus) throws {
        guard status == errSecSuccess else { throw StreamDeckKeyError.keychain(status: status) }
    }
}

private let keychainAccess: any KeychainAccessReading<SecKeychainItem> = DeprecatedKeychainAccess()

/// `StreamDeckKeychain` over the login keychain, where `/usr/bin/security` can
/// read the item for the plugin behind macOS's own dialog. So it does not use
/// the Kit's `SecItemKeychainBackend`: that one asks for the data protection
/// keychain, which `security` cannot read, and updates items in place, which a
/// newer build of the app may not do (`errSecInvalidOwnerEdit`).
package struct LoginKeychain: StreamDeckKeychain {
    private static let service = "com.watchtower.deck"

    package init() {}

    package func add(_ value: Data, account: String) throws {
        let status = SecItemAdd(addAttributes(value, account: account) as CFDictionary, nil)
        guard status == errSecSuccess else { throw StreamDeckKeyError.keychain(status: status) }
    }

    package func read(account: String) throws -> Data? {
        var result: CFTypeRef?
        let status = SecItemCopyMatching(readQuery(account: account) as CFDictionary, &result)
        switch status {
        case errSecSuccess:
            guard let value = result as? Data else { throw StreamDeckKeyError.keychain(status: errSecDecode) }
            return value
        case errSecItemNotFound:
            return nil
        default:
            throw StreamDeckKeyError.keychain(status: status)
        }
    }

    package func delete(account: String) throws {
        let status = SecItemDelete(item(account: account) as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw StreamDeckKeyError.keychain(status: status)
        }
    }

    package func isOpenToOthers(account: String) throws -> Bool {
        var result: CFTypeRef?
        let status = SecItemCopyMatching(referenceQuery(account: account) as CFDictionary, &result)
        if status == errSecItemNotFound { return false }
        guard status == errSecSuccess else { throw StreamDeckKeyError.keychain(status: status) }
        guard let result, CFGetTypeID(result) == keychainAccess.itemTypeID else {
            throw StreamDeckKeyError.keychain(status: errSecDecode)
        }
        let item = unsafeDowncast(result, to: SecKeychainItem.self)
        return try Self.isOpenToOthers(item, reader: keychainAccess)
    }

    /// Reading the access list of a locked keychain could show macOS's unlock
    /// dialog, so a locked one is refused first.
    static func isOpenToOthers<Reader: KeychainAccessReading>(_ item: Reader.Item, reader: Reader) throws -> Bool {
        guard try reader.keychainState(of: item) & kSecUnlockStateStatus != 0 else {
            throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed)
        }
        return KeychainAccessEntry.areOpenToOthers(try reader.secretEntries(of: item))
    }

    /// No access attribute of any kind: by default macOS trusts only the app
    /// that added the item, and asks the owner about every other program.
    func addAttributes(_ value: Data, account: String) -> [String: Any] {
        var attributes = item(account: account)
        attributes[kSecValueData as String] = value
        return attributes
    }

    /// Fails with a status where macOS would otherwise ask.
    func readQuery(account: String) -> [String: Any] {
        var query = item(account: account)
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        query[authenticationUI.key] = authenticationUI.fail
        return query
    }

    /// Asks for the item itself, never for its secret.
    func referenceQuery(account: String) -> [String: Any] {
        var query = item(account: account)
        query[kSecReturnRef as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        query[authenticationUI.key] = authenticationUI.fail
        return query
    }

    private func item(account: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: Self.service,
            kSecAttrAccount as String: account
        ]
    }
}

/// The key that signs answers pressed on the Stream Deck, and the switch it
/// stands for: a saved key id means on, none means off (spec 2026-12-25 Stream
/// Deck answers §3). A key is never rewritten; a new one is a new item under a
/// new id.
@MainActor
package final class StreamDeckKeyStore {
    /// The plugin reads this key with `defaults read`.
    package static let defaultsKey = "streamDeck.keyID"
    private static let keyBytes = 32

    private let defaults: UserDefaults
    private let keychain: any StreamDeckKeychain
    private let log: (String) -> Void

    package init(defaults: UserDefaults, keychain: any StreamDeckKeychain, log: @escaping (String) -> Void) {
        self.defaults = defaults
        self.keychain = keychain
        self.log = log
    }

    /// Nil when the switch is off. Not a secret.
    package var keyID: String? { defaults.string(forKey: Self.defaultsKey) }

    /// Makes a new key. The id is saved only once the Keychain has the key, so
    /// a failure leaves the switch off. Does nothing when already on.
    package func turnOn() throws {
        guard keyID == nil else { return }
        let id = UUID().uuidString.lowercased()
        let key = SymmetricKey(size: .bits256).withUnsafeBytes { Data($0) }
        try keychain.add(Data(CompanyBundle.base64URL(key).utf8), account: id)
        defaults.set(id, forKey: Self.defaultsKey)
    }

    /// Removes the id first: from then on every message is refused, whatever
    /// happens to the item. An item that stays behind opens nothing.
    package func turnOff() {
        guard let id = keyID else { return }
        defaults.removeObject(forKey: Self.defaultsKey)
        do {
            try keychain.delete(account: id)
        } catch {
            log("Stream Deck: the old key stays in the Keychain, unused: \(error)")
        }
    }

    /// The 32 key bytes, read from the Keychain on each call; nil when off.
    /// Throws when the switch is on and the key cannot be had. A key other
    /// programs can read (the owner pressed Always Allow) is never used: a new
    /// one takes its place, and this throws `replaced`.
    package func key() throws -> Data? {
        guard let id = keyID else { return nil }
        if try keychain.isOpenToOthers(account: id) {
            replace(id)
            throw StreamDeckKeyError.replaced
        }
        guard let value = try keychain.read(account: id) else { throw StreamDeckKeyError.missing }
        guard let text = String(data: value, encoding: .utf8),
              let key = CompanyBundle.decodeBase64URL(text),
              key.count == Self.keyBytes else {
            throw StreamDeckKeyError.malformed
        }
        return key
    }

    /// Off, then on. The switch stays off when the new key cannot be stored.
    /// Does nothing when `openID` is no longer the saved id: the key in its
    /// place was not judged.
    private func replace(_ openID: String) {
        guard keyID == openID else { return }
        turnOff()
        do {
            try turnOn()
        } catch {
            log("Stream Deck: other programs could read the key, and a new one could not be saved, "
                + "so the switch is off: \(error)")
        }
    }
}
