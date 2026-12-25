import Foundation
import os
import Security
import XCTest
@testable import WatchtowerCore

/// The Stream Deck key's life: made, read back and turned off. Every test uses
/// a fake keychain; none touches the owner's.
@MainActor
final class StreamDeckKeyStoreTests: XCTestCase {
    private var suite = ""
    private var defaults: UserDefaults!
    private var keychain: FakeStreamDeckKeychain!
    private var log: [String] = []

    override func setUp() async throws {
        suite = "StreamDeckKeyStoreTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        keychain = FakeStreamDeckKeychain()
        log = []
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
    }

    private func makeStore() -> StreamDeckKeyStore {
        StreamDeckKeyStore(defaults: defaults, keychain: keychain) { [self] in log.append($0) }
    }

    func testTheItemGoesToTheLoginKeychainWithNoWiderAccess() {
        let value = Data("value".utf8)
        let attributes = LoginKeychain().addAttributes(value, account: "id")
        XCTAssertEqual(attributes[kSecClass as String] as? String, kSecClassGenericPassword as String)
        XCTAssertEqual(attributes[kSecAttrService as String] as? String, "com.watchtower.deck")
        XCTAssertEqual(attributes[kSecAttrAccount as String] as? String, "id")
        XCTAssertEqual(attributes[kSecValueData as String] as? Data, value)
        for wider in [
            kSecUseDataProtectionKeychain, kSecAttrAccess, kSecAttrAccessControl, kSecAttrSynchronizable
        ] {
            XCTAssertNil(attributes[wider as String], "\(wider)")
        }
    }

    func testTheReadNeverShowsADialog() {
        let query = LoginKeychain().readQuery(account: "id")
        XCTAssertEqual(query[kSecClass as String] as? String, kSecClassGenericPassword as String)
        XCTAssertEqual(query[kSecAttrService as String] as? String, "com.watchtower.deck")
        XCTAssertEqual(query[kSecAttrAccount as String] as? String, "id")
        XCTAssertEqual(query[kSecReturnData as String] as? Bool, true)
        // kSecUseAuthenticationUI and its Fail value, by their raw strings:
        // the constants are deprecated and would warn here.
        XCTAssertEqual(query["u_AuthUI"] as? String, "u_AuthUIF")
        XCTAssertNil(query[kSecUseDataProtectionKeychain as String])
    }

    func testTheKeyIDIsSavedOnlyAfterTheAdd() throws {
        let store = makeStore()
        let seen = OSAllocatedUnfairLock(initialState: [String?]())
        keychain.onAdd = { [suite] in
            let keyID = UserDefaults(suiteName: suite)?.string(forKey: "streamDeck.keyID")
            seen.withLock { $0.append(keyID) }
            throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed)
        }
        XCTAssertThrowsError(try store.turnOn()) { error in
            XCTAssertEqual(error as? StreamDeckKeyError, .keychain(status: errSecInteractionNotAllowed))
        }
        XCTAssertEqual(seen.withLock { $0 }, [nil])
        XCTAssertNil(store.keyID)
        XCTAssertNil(try store.key())

        keychain.onAdd = nil
        try store.turnOn()
        let keyID = try XCTUnwrap(store.keyID)
        XCTAssertEqual(defaults.string(forKey: "streamDeck.keyID"), keyID)
        XCTAssertNotNil(UUID(uuidString: keyID))
        // The item holds the key as unpadded base64url text of 32 bytes.
        let text = try XCTUnwrap(keychain.items[keyID].flatMap { String(data: $0, encoding: .utf8) })
        XCTAssertEqual(text.utf8.count, 43)
        XCTAssertNil(text.range(of: "[^A-Za-z0-9_-]", options: .regularExpression))
        XCTAssertEqual(try store.key()?.count, 32)
    }

    func testTurningOffRefusesEvenWhenTheDeleteFails() throws {
        let store = makeStore()
        try store.turnOn()
        let seen = OSAllocatedUnfairLock(initialState: [String?]())
        keychain.onDelete = { [suite] in
            let keyID = UserDefaults(suiteName: suite)?.string(forKey: "streamDeck.keyID")
            seen.withLock { $0.append(keyID) }
            throw StreamDeckKeyError.keychain(status: errSecInvalidOwnerEdit)
        }
        store.turnOff()
        XCTAssertEqual(seen.withLock { $0 }, [nil])
        XCTAssertNil(store.keyID)
        XCTAssertNil(try store.key())
        XCTAssertEqual(log.count, 1)
        XCTAssertTrue(log.first?.contains("\(errSecInvalidOwnerEdit)") == true, "\(log)")

        // Off already: nothing more to delete or log.
        store.turnOff()
        XCTAssertEqual(seen.withLock { $0.count }, 1)
        XCTAssertEqual(log.count, 1)
    }

    func testOffAndOnMakesANewKeyAndANewID() throws {
        let store = makeStore()
        try store.turnOn()
        let firstID = try XCTUnwrap(store.keyID)
        let firstKey = try XCTUnwrap(try store.key())
        store.turnOff()
        XCTAssertNil(keychain.items[firstID])
        try store.turnOn()
        XCTAssertNotEqual(try XCTUnwrap(store.keyID), firstID)
        XCTAssertNotEqual(try XCTUnwrap(try store.key()), firstKey)
        XCTAssertEqual(log, [])
    }

    func testTurningOnTwiceKeepsOneKey() throws {
        let store = makeStore()
        try store.turnOn()
        let keyID = try XCTUnwrap(store.keyID)
        let key = try XCTUnwrap(try store.key())
        try store.turnOn()
        XCTAssertEqual(keychain.addCount, 1)
        XCTAssertEqual(store.keyID, keyID)

        let second = makeStore()
        XCTAssertEqual(second.keyID, keyID)
        XCTAssertEqual(try second.key(), key)
    }

    func testAFailedOrMissingReadIsReported() throws {
        let store = makeStore()
        try store.turnOn()
        let cases: [(Result<Data?, StreamDeckKeyError>, StreamDeckKeyError)] = [
            (.failure(.keychain(status: errSecAuthFailed)), .keychain(status: errSecAuthFailed)),
            (.success(nil), .missing),
            (.success(Data()), .malformed),
            (.success(Data("not a key".utf8)), .malformed),
            (.success(Data([0xFF, 0xFE])), .malformed),
            // 31 bytes, then the 32 raw bytes instead of their text.
            (.success(Data(CompanyBundle.base64URL(Data(0..<31)).utf8)), .malformed),
            (.success(Data(0..<32)), .malformed)
        ]
        for (read, expected) in cases {
            keychain.readResult = read
            XCTAssertThrowsError(try store.key(), "\(expected)") { error in
                XCTAssertEqual(error as? StreamDeckKeyError, expected)
            }
        }
        // Nothing is cached: a read that works again gives the key.
        keychain.readResult = nil
        XCTAssertEqual(try store.key()?.count, 32)
    }
}

/// An in-memory keychain with seams for its failures.
private final class FakeStreamDeckKeychain: StreamDeckKeychain {
    private struct State {
        var items: [String: Data] = [:]
        var addCount = 0
        var onAdd: (@Sendable () throws -> Void)?
        var onDelete: (@Sendable () throws -> Void)?
        var readResult: Result<Data?, StreamDeckKeyError>?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    var items: [String: Data] { state.withLock { $0.items } }
    var addCount: Int { state.withLock { $0.addCount } }
    /// Runs first in `add` / `delete`; a throw fails the call.
    var onAdd: (@Sendable () throws -> Void)? {
        get { state.withLock { $0.onAdd } }
        set { state.withLock { $0.onAdd = newValue } }
    }
    var onDelete: (@Sendable () throws -> Void)? {
        get { state.withLock { $0.onDelete } }
        set { state.withLock { $0.onDelete = newValue } }
    }
    /// Replaces what `read` finds.
    var readResult: Result<Data?, StreamDeckKeyError>? {
        get { state.withLock { $0.readResult } }
        set { state.withLock { $0.readResult = newValue } }
    }

    func add(_ value: Data, account: String) throws {
        state.withLock { $0.addCount += 1 }
        try onAdd?()
        state.withLock { $0.items[account] = value }
    }

    func read(account: String) throws -> Data? {
        if let readResult { return try readResult.get() }
        return state.withLock { $0.items[account] }
    }

    func delete(account: String) throws {
        try onDelete?()
        state.withLock { $0.items[account] = nil }
    }
}
