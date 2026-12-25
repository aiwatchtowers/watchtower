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
}

/// The Keychain calls `StreamDeckKeyStore` makes.
package protocol StreamDeckKeychain: Sendable {
    func add(_ value: Data, account: String) throws
    /// The item's value, or nil when there is no item. Never shows a dialog.
    func read(account: String) throws -> Data?
    func delete(account: String) throws
}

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
    /// Throws when the switch is on and the key cannot be had.
    package func key() throws -> Data? {
        guard let id = keyID else { return nil }
        guard let value = try keychain.read(account: id) else { throw StreamDeckKeyError.missing }
        guard let text = String(data: value, encoding: .utf8),
              let key = CompanyBundle.decodeBase64URL(text),
              key.count == Self.keyBytes else {
            throw StreamDeckKeyError.malformed
        }
        return key
    }
}
