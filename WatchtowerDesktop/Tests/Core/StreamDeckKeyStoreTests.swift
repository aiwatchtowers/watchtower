import Foundation
import os
import Security
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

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

    func testTheListIsReadFromAReferenceNeverTheSecret() {
        let query = LoginKeychain().referenceQuery(account: "id")
        XCTAssertEqual(query[kSecClass as String] as? String, kSecClassGenericPassword as String)
        XCTAssertEqual(query[kSecAttrService as String] as? String, "com.watchtower.deck")
        XCTAssertEqual(query[kSecAttrAccount as String] as? String, "id")
        XCTAssertEqual(query[kSecReturnRef as String] as? Bool, true)
        XCTAssertNil(query[kSecReturnData as String])
        XCTAssertEqual(query["u_AuthUI"] as? String, "u_AuthUIF")
        XCTAssertNil(query[kSecUseDataProtectionKeychain as String])
    }

    /// Reading the list of a locked keychain could show macOS's unlock dialog.
    func testALockedKeychainIsRefusedBeforeItsListIsRead() throws {
        for locked in [0, kSecReadPermStatus, kSecReadPermStatus | kSecWritePermStatus] {
            let reader = FakeAccessReader(state: .success(locked))
            XCTAssertThrowsError(try LoginKeychain.isOpenToOthers("item", reader: reader), "\(locked)") { error in
                XCTAssertEqual(error as? StreamDeckKeyError, .keychain(status: errSecInteractionNotAllowed))
            }
            XCTAssertEqual(reader.calls, ["state"], "the list of a locked keychain was read")
        }
        let unreadable = FakeAccessReader(state: .failure(.keychain(status: errSecNoSuchKeychain)))
        XCTAssertThrowsError(try LoginKeychain.isOpenToOthers("item", reader: unreadable)) { error in
            XCTAssertEqual(error as? StreamDeckKeyError, .keychain(status: errSecNoSuchKeychain))
        }
        XCTAssertEqual(unreadable.calls, ["state"])

        let unlocked = FakeAccessReader(state: .success(kSecUnlockStateStatus | kSecReadPermStatus))
        XCTAssertTrue(try LoginKeychain.isOpenToOthers("item", reader: unlocked))
        XCTAssertEqual(unlocked.calls, ["state", "list"])
    }

    func testTheAccessRule() {
        let decrypt = kSecACLAuthorizationDecrypt as String
        let encrypt = kSecACLAuthorizationEncrypt as String
        let any = kSecACLAuthorizationAny as String
        let app = Data("app".utf8)
        let tool = Data("tool".utf8)
        let cases: [(String, [KeychainAccessEntry], Bool)] = [
            ("one program", [.init(authorizations: [decrypt], programs: [app])], false),
            ("no program", [.init(authorizations: [decrypt], programs: [])], false),
            ("two programs", [.init(authorizations: [decrypt], programs: [app, tool])], true),
            ("every program", [.init(authorizations: [decrypt], programs: nil)], true),
            ("every program, encryption only", [.init(authorizations: [encrypt], programs: nil)], false),
            ("two programs, encryption only", [.init(authorizations: [encrypt], programs: [app, tool])], false),
            ("any authorization, two programs", [.init(authorizations: [any], programs: [app, tool])], true),
            ("any authorization, one program", [.init(authorizations: [any], programs: [app])], false),
            // macOS reads an empty list of authorizations as all of them.
            ("no authorization named, every program", [.init(authorizations: [], programs: nil)], true),
            ("no authorization named, one program", [.init(authorizations: [], programs: [app])], false),
            ("a fresh item", [
                .init(authorizations: [encrypt], programs: nil), .init(authorizations: [encrypt, decrypt], programs: [app])
            ], false),
            ("one of two entries is open", [
                .init(authorizations: [decrypt], programs: [app]), .init(authorizations: [decrypt], programs: nil)
            ], true),
            ("two entries, a different program in each", [
                .init(authorizations: [decrypt], programs: [app]), .init(authorizations: [any], programs: [tool])
            ], true),
            // Replacing the key for this would replace it on every press.
            ("two entries, the same program in both", [
                .init(authorizations: [decrypt], programs: [app]), .init(authorizations: [any], programs: [app])
            ], false),
            ("the other program may only encrypt", [
                .init(authorizations: [decrypt], programs: [app]), .init(authorizations: [encrypt], programs: [tool])
            ], false),
            ("no entry", [], false)
        ]
        for (name, entries, open) in cases {
            XCTAssertEqual(KeychainAccessEntry.areOpenToOthers(entries), open, name)
        }
    }

    func testAKeyOpenToOthersIsReplacedAndNotUsed() throws {
        let store = makeStore()
        try store.turnOn()
        let oldID = try XCTUnwrap(store.keyID)
        let oldValue = try XCTUnwrap(keychain.items[oldID])
        keychain.openToOthers(account: oldID)
        let seen = OSAllocatedUnfairLock(initialState: [String?]())
        keychain.onAdd = { [suite] in
            let keyID = UserDefaults(suiteName: suite)?.string(forKey: "streamDeck.keyID")
            seen.withLock { $0.append(keyID) }
        }

        XCTAssertThrowsError(try store.key()) { error in
            XCTAssertEqual(error as? StreamDeckKeyError, .replaced)
        }
        XCTAssertEqual(keychain.readAccounts, [], "the opened key was read")
        // The app may close here: the switch is off then.
        XCTAssertEqual(seen.withLock { $0 }, [nil])
        let newID = try XCTUnwrap(store.keyID)
        XCTAssertNotEqual(newID, oldID)
        XCTAssertEqual(Array(keychain.items.keys), [newID])
        XCTAssertNotEqual(keychain.items[newID], oldValue)
        XCTAssertEqual(log, [])

        XCTAssertEqual(try store.key()?.count, 32)
        XCTAssertEqual(store.keyID, newID)
    }

    /// Another writer saved an id while the list was read: that key was not
    /// judged, so it is left alone.
    func testAKeyThatWasNotJudgedIsNotReplaced() throws {
        let store = makeStore()
        try store.turnOn()
        let judged = try XCTUnwrap(store.keyID)
        keychain.openToOthers(account: judged)
        keychain.onList = { [suite] in
            UserDefaults(suiteName: suite)?.set("another-id", forKey: "streamDeck.keyID")
        }

        XCTAssertThrowsError(try store.key()) { error in
            XCTAssertEqual(error as? StreamDeckKeyError, .replaced)
        }
        XCTAssertEqual(store.keyID, "another-id")
        XCTAssertEqual(Array(keychain.items.keys), [judged])
        XCTAssertEqual(keychain.addCount, 1)
        XCTAssertEqual(keychain.readAccounts, [])
    }

    func testTheReplacementThatCannotBeStoredTurnsTheSwitchOff() throws {
        let store = makeStore()
        try store.turnOn()
        let oldID = try XCTUnwrap(store.keyID)
        let oldText = try XCTUnwrap(keychain.items[oldID].flatMap { String(data: $0, encoding: .utf8) })
        keychain.openToOthers(account: oldID)
        keychain.onAdd = { throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed) }

        XCTAssertThrowsError(try store.key()) { error in
            XCTAssertEqual(error as? StreamDeckKeyError, .replaced)
        }
        XCTAssertNil(store.keyID)
        XCTAssertEqual(keychain.items, [:])
        XCTAssertEqual(log.count, 1)
        XCTAssertTrue(log.first?.contains("\(errSecInteractionNotAllowed)") == true, "\(log)")
        XCTAssertFalse(log.joined().contains(oldText))
        XCTAssertNil(try store.key())
    }

    func testAnOpenedItemThatCannotBeDeletedStaysUnused() throws {
        let store = makeStore()
        try store.turnOn()
        let oldID = try XCTUnwrap(store.keyID)
        keychain.openToOthers(account: oldID)
        keychain.onDelete = { throw StreamDeckKeyError.keychain(status: errSecInvalidOwnerEdit) }

        XCTAssertThrowsError(try store.key()) { error in
            XCTAssertEqual(error as? StreamDeckKeyError, .replaced)
        }
        XCTAssertNotNil(keychain.items[oldID])
        XCTAssertNotEqual(try XCTUnwrap(store.keyID), oldID)
        XCTAssertEqual(try store.key()?.count, 32)
        XCTAssertFalse(keychain.readAccounts.contains(oldID))
        XCTAssertEqual(log.count, 1)
    }

    /// A locked keychain is one such case.
    func testAListThatCannotBeReadRefusesAndKeepsTheKey() throws {
        let store = makeStore()
        try store.turnOn()
        let keyID = try XCTUnwrap(store.keyID)
        for status in [errSecInteractionNotAllowed, errSecACLNotSimple] {
            keychain.listError = .keychain(status: status)
            XCTAssertThrowsError(try store.key()) { error in
                XCTAssertEqual(error as? StreamDeckKeyError, .keychain(status: status))
            }
            XCTAssertEqual(store.keyID, keyID)
        }
        XCTAssertEqual(keychain.readAccounts, [])
        XCTAssertEqual(keychain.addCount, 1)
        keychain.listError = nil
        XCTAssertEqual(try store.key()?.count, 32)
        XCTAssertEqual(store.keyID, keyID)
    }

    func testAKeyOnlyTheAppCanReadIsKept() throws {
        let store = makeStore()
        try store.turnOn()
        let keyID = try XCTUnwrap(store.keyID)
        let key = try XCTUnwrap(try store.key())
        XCTAssertEqual(try store.key(), key)
        XCTAssertEqual(store.keyID, keyID)
        XCTAssertEqual(keychain.addCount, 1)
        XCTAssertEqual(log, [])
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

private final class FakeAccessReader: KeychainAccessReading {
    let itemTypeID = CFStringGetTypeID()
    private let state: Result<SecKeychainStatus, StreamDeckKeyError>
    private(set) var calls: [String] = []

    init(state: Result<SecKeychainStatus, StreamDeckKeyError>) {
        self.state = state
    }

    func keychainState(of _: String) throws -> SecKeychainStatus {
        calls.append("state")
        return try state.get()
    }

    /// An open item.
    func secretEntries(of _: String) throws -> [KeychainAccessEntry] {
        calls.append("list")
        return [KeychainAccessEntry(authorizations: [], programs: nil)]
    }
}
