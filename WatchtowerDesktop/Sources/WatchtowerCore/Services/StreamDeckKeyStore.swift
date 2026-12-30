import CryptoKit
import Foundation
import Observation
import Security

/// Why there is no Stream Deck key, or why its old item stays. Carries no key
/// material, so it may be logged.
package enum StreamDeckKeyError: Error, Equatable {
    /// The delete of the old Keychain item failed with this status.
    case keychain(status: OSStatus)
    /// The switch is on, but this launch has no key yet.
    case missing
}

/// The Keychain call `StreamDeckKeyStore` makes: earlier versions kept the key
/// in an item, and it goes.
package protocol StreamDeckKeychain: Sendable {
    func delete(account: String) throws
}

/// `StreamDeckKeychain` over the login keychain, where the old items are.
package struct LoginKeychain: StreamDeckKeychain {
    package init() {}

    package func delete(account: String) throws {
        let status = SecItemDelete(deleteQuery(account: account) as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw StreamDeckKeyError.keychain(status: status)
        }
    }

    /// Fails with a status where macOS would otherwise ask.
    func deleteQuery(account: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: "com.watchtower.deck",
            kSecAttrAccount as String: account,
            authenticationUI.key: authenticationUI.fail
        ]
    }
}

/// The last program that asked for the key and did not get it.
package struct StreamDeckKeyRefusal: Equatable, Sendable {
    package let reason: StreamDeckPeerRefusal
    package let at: Date
}

/// The key that signs presses on the Stream Deck, and the switch it stands
/// for: a saved key id means on, none means off (spec 2026-12-29 Stream Deck
/// key without a dialog §4). The key is only in memory: each launch and each
/// turn-on makes a new one, and the plugin gets it from the listener.
@MainActor
@Observable
package final class StreamDeckKeyStore {
    /// The plugin reads this key with `defaults read`.
    package static let defaultsKey = "streamDeck.keyID"

    /// The app's one store: the receiver and Settings both use it.
    package static let live: StreamDeckKeyStore = {
        let log: @Sendable (String) -> Void = { NSLog("%@", $0) }
        return StreamDeckKeyStore(
            defaults: .standard,
            keychain: LoginKeychain(),
            listener: StreamDeckKeySocket(
                path: StreamDeckKeySocket.defaultPath, check: { StreamDeckPeerCheck.live($0) }, log: log),
            log: log)
    }()

    /// The switch is on, but the plugin cannot ask for the key.
    package private(set) var listenerFailed = false
    /// Stays until the app restarts, whatever works later: it is the sign that
    /// some program asked for the key.
    package private(set) var lastRefusal: StreamDeckKeyRefusal?

    @ObservationIgnored private var secret: Data?
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let keychain: any StreamDeckKeychain
    @ObservationIgnored private let listener: any StreamDeckKeyListening
    @ObservationIgnored private let log: (String) -> Void
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let makeKey: () -> Data

    package init(
        defaults: UserDefaults,
        keychain: any StreamDeckKeychain,
        listener: any StreamDeckKeyListening,
        log: @escaping (String) -> Void,
        now: @escaping () -> Date = Date.init,
        makeKey: @escaping () -> Data = StreamDeckKeyStore.randomKey
    ) {
        self.defaults = defaults
        self.keychain = keychain
        self.listener = listener
        self.log = log
        self.now = now
        self.makeKey = makeKey
    }

    /// 32 random bytes.
    package nonisolated static func randomKey() -> Data {
        SymmetricKey(size: .bits256).withUnsafeBytes { Data($0) }
    }

    /// Nil when the switch is off. Not a secret.
    package var keyID: String? { defaults.string(forKey: Self.defaultsKey) }

    /// At launch: a new key under the saved id. Does nothing when off.
    package func start() {
        guard let id = keyID else { return }
        deleteOldItem(id)
        listen(id)
    }

    /// Saves a new id and makes a new key. Does nothing when already on.
    package func turnOn() {
        guard keyID == nil else { return }
        let id = UUID().uuidString.lowercased()
        defaults.set(id, forKey: Self.defaultsKey)
        listen(id)
    }

    /// Removes the id first: from then on every message is refused.
    package func turnOff() {
        let id = keyID
        defaults.removeObject(forKey: Self.defaultsKey)
        dropKey()
        listener.stop()
        listenerFailed = false
        if let id { deleteOldItem(id) }
    }

    /// The 32 key bytes; nil when off. Throws `missing` when the switch is on
    /// and this launch has made no key.
    package func key() throws(StreamDeckKeyError) -> Data? {
        guard keyID != nil else { return nil }
        guard let secret else { throw .missing }
        return secret
    }

    package func noteRefusal(_ reason: StreamDeckPeerRefusal) {
        lastRefusal = StreamDeckKeyRefusal(reason: reason, at: now())
    }

    /// A new key, handed to the listener. When that cannot start, the id and
    /// the key stay and Settings says so.
    private func listen(_ id: String) {
        dropKey()
        let key = makeKey()
        secret = key
        let line = "{\"id\":\"\(id)\",\"key\":\"\(CompanyBundle.base64URL(key))\"}\n"
        do {
            try listener.start(answer: Data(line.utf8)) { [weak self] reason in
                // The main queue, not a `Task`: it keeps the order of the refusals.
                DispatchQueue.main.async {
                    MainActor.assumeIsolated { self?.noteRefusal(reason) }
                }
            }
            listenerFailed = false
        } catch {
            listenerFailed = true
            log("Stream Deck: could not start listening for the plugin: \(error)")
        }
    }

    /// Zeroes only the stored bytes. The answer line and the key's base64 text in it are not zeroed: they live
    /// until the listener's closure ends.
    private func dropKey() {
        if let count = secret?.count { secret?.resetBytes(in: 0..<count) }
        secret = nil
    }

    /// Nothing reads the item any more, so one that stays does no harm.
    private func deleteOldItem(_ id: String) {
        do {
            try keychain.delete(account: id)
        } catch {
            log("Stream Deck: the old key stays in the Keychain, unused: \(error)")
        }
    }
}
