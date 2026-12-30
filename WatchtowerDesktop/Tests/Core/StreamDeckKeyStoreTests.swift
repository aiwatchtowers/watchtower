import Foundation
import os
import Security
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Stream Deck key's life: made in memory, handed to the listener and
/// dropped. Every test uses a fake keychain and a fake listener.
@MainActor
final class StreamDeckKeyStoreTests: XCTestCase {
    private let fixedKey = Data(0..<32)
    private let fixedKeyText = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
    private var suite = ""
    private var defaults: UserDefaults!
    private var keychain: FakeStreamDeckKeychain!
    private var listener: FakeStreamDeckKeyListener!
    private var now = Date(timeIntervalSince1970: 1_700_000_000)
    private var log: [String] = []

    override func setUp() async throws {
        suite = "StreamDeckKeyStoreTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        keychain = FakeStreamDeckKeychain()
        listener = FakeStreamDeckKeyListener()
        log = []
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
    }

    private func makeStore(makeKey: @escaping () -> Data = StreamDeckKeyStore.randomKey) -> StreamDeckKeyStore {
        StreamDeckKeyStore(
            defaults: defaults, keychain: keychain, listener: listener, log: { [self] in log.append($0) },
            now: { [self] in now }, makeKey: makeKey)
    }

    /// As after an earlier launch with the switch on.
    private func saveID(_ id: String = "saved-id") {
        defaults.set(id, forKey: "streamDeck.keyID")
    }

    /// The store hands a refusal over on the main queue; what was put there
    /// before this call has run when it returns.
    private func mainQueueTurn() async {
        await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } }
    }

    // MARK: - The key and its id

    func testANewStoreHasAnotherKey() throws {
        let first = makeStore()
        first.turnOn()
        let second = makeStore()
        second.start()
        XCTAssertEqual(second.keyID, first.keyID)
        let keys = [try XCTUnwrap(try first.key()), try XCTUnwrap(try second.key())]
        XCTAssertEqual(keys.map(\.count), [32, 32])
        XCTAssertNotEqual(keys[0], keys[1])
    }

    func testTheKeyIsNeverInDefaults() throws {
        let store = makeStore { [fixedKey] in fixedKey }
        store.turnOn()
        let saved = try XCTUnwrap(defaults.persistentDomain(forName: suite))
        XCTAssertEqual(Array(saved.keys), ["streamDeck.keyID"])
        XCTAssertEqual(saved["streamDeck.keyID"] as? String, store.keyID)
        XCTAssertFalse("\(saved)".contains(fixedKeyText))
    }

    func testTheListenerGetsTheLineOfTheIdAndTheKey() throws {
        let store = makeStore { [fixedKey] in fixedKey }
        store.turnOn()
        let id = try XCTUnwrap(store.keyID)
        XCTAssertEqual(id, UUID(uuidString: id)?.uuidString.lowercased())
        XCTAssertEqual(
            listener.answers.map { String(data: $0, encoding: .utf8) },
            ["{\"id\":\"\(id)\",\"key\":\"\(fixedKeyText)\"}\n"])
        XCTAssertEqual(try store.key(), fixedKey)
    }

    func testTurnOffStopsTheListenerAndDropsTheKey() throws {
        let store = makeStore()
        store.turnOn()
        store.turnOff()
        XCTAssertNil(try store.key())
        XCTAssertNil(store.keyID)
        XCTAssertEqual(listener.stops, 1)

        // Not only the id is gone: no key is left behind it.
        saveID()
        XCTAssertThrowsError(try store.key()) { XCTAssertEqual($0 as? StreamDeckKeyError, .missing) }
    }

    func testTurningOffRefusesEvenWhenTheDeleteFails() throws {
        let store = makeStore()
        store.turnOn()
        let id = try XCTUnwrap(store.keyID)
        let seen = OSAllocatedUnfairLock(initialState: [String?]())
        keychain.onDelete = { [suite] in
            let keyID = UserDefaults(suiteName: suite)?.string(forKey: "streamDeck.keyID")
            seen.withLock { $0.append(keyID) }
            throw StreamDeckKeyError.keychain(status: errSecInvalidOwnerEdit)
        }
        store.turnOff()
        XCTAssertEqual(seen.withLock { $0 }, [nil], "the id goes before the item")
        XCTAssertEqual(keychain.deleted, [id])
        XCTAssertNil(store.keyID)
        XCTAssertNil(try store.key())
        XCTAssertEqual(log.count, 1)
        XCTAssertTrue(log.first?.contains("\(errSecInvalidOwnerEdit)") == true, "\(log)")

        // Off already: nothing more to delete or log.
        store.turnOff()
        XCTAssertEqual(keychain.deleted, [id])
        XCTAssertEqual(log.count, 1)
    }

    func testOffAndOnMakesANewKeyAndANewID() throws {
        let store = makeStore()
        store.turnOn()
        let firstID = try XCTUnwrap(store.keyID)
        let firstKey = try XCTUnwrap(try store.key())
        store.turnOff()
        store.turnOn()
        XCTAssertNotEqual(try XCTUnwrap(store.keyID), firstID)
        XCTAssertNotEqual(try XCTUnwrap(try store.key()), firstKey)
        XCTAssertEqual(try listener.lines().last?.id, store.keyID)
        XCTAssertEqual(log, [])
    }

    func testTurningOnTwiceKeepsOneKey() throws {
        let store = makeStore()
        store.turnOn()
        let keyID = try XCTUnwrap(store.keyID)
        let key = try XCTUnwrap(try store.key())
        store.turnOn()
        XCTAssertEqual(store.keyID, keyID)
        XCTAssertEqual(try store.key(), key)
        XCTAssertEqual(listener.answers.count, 1)
    }

    func testStartDoesNothingWhenOff() throws {
        let store = makeStore()
        store.start()
        XCTAssertEqual(keychain.deleted, [])
        XCTAssertEqual(listener.answers, [])
        XCTAssertNil(try store.key())
    }

    func testOnWithNoStartThrowsMissing() {
        saveID()
        XCTAssertThrowsError(try makeStore().key()) { XCTAssertEqual($0 as? StreamDeckKeyError, .missing) }
    }

    // MARK: - The old Keychain item

    func testTheDeleteOfTheOldItemNeverShowsADialog() {
        let query = LoginKeychain().deleteQuery(account: "id")
        XCTAssertEqual(query[kSecClass as String] as? String, kSecClassGenericPassword as String)
        XCTAssertEqual(query[kSecAttrService as String] as? String, "com.watchtower.deck")
        XCTAssertEqual(query[kSecAttrAccount as String] as? String, "id")
        // kSecUseAuthenticationUI and its Fail value, by their raw strings:
        // the constants are deprecated and would warn here.
        XCTAssertEqual(query["u_AuthUI"] as? String, "u_AuthUIF")
        XCTAssertEqual(query.count, 4)
    }

    func testTheOldItemIsDeletedAtLaunchAndTheIdIsKept() throws {
        saveID()
        let store = makeStore()
        store.start()
        XCTAssertEqual(keychain.deleted, ["saved-id"])
        XCTAssertEqual(store.keyID, "saved-id")
        XCTAssertEqual(try listener.lines().map(\.id), ["saved-id"])
        XCTAssertEqual(log, [])
    }

    func testAFailedDeleteKeepsTheSwitchOnAndGivesAKey() throws {
        for status in [errSecInteractionNotAllowed, errSecInvalidOwnerEdit] {
            saveID()
            log = []
            let started = listener.answers.count
            keychain.onDelete = { throw StreamDeckKeyError.keychain(status: status) }
            let store = makeStore()
            store.start()
            XCTAssertEqual(store.keyID, "saved-id")
            XCTAssertEqual(try store.key()?.count, 32)
            XCTAssertEqual(listener.answers.count, started + 1)
            XCTAssertFalse(store.listenerFailed)
            XCTAssertEqual(log.count, 1)
            XCTAssertTrue(log.first?.contains("\(status)") == true, "\(log)")
            XCTAssertFalse(log.joined().contains(try XCTUnwrap(listener.lines().last).key))
        }
    }

    // MARK: - The listener

    func testAListenerThatCannotStartIsReported() throws {
        listener.startError = UnixSocket.Failure.pathTooLong
        let store = makeStore { [fixedKey] in fixedKey }
        store.turnOn()
        XCTAssertTrue(store.listenerFailed)
        XCTAssertNotNil(store.keyID)
        XCTAssertEqual(try store.key(), fixedKey)
        XCTAssertEqual(log.count, 1)
        XCTAssertFalse(log.joined().contains(fixedKeyText))
        store.turnOff()
        XCTAssertFalse(store.listenerFailed)

        store.turnOn()
        XCTAssertTrue(store.listenerFailed)
        listener.startError = nil
        store.start()
        XCTAssertFalse(store.listenerFailed)
    }

    func testARefusalIsKeptWithItsTime() {
        let store = makeStore()
        XCTAssertNil(store.lastRefusal)
        store.noteRefusal(.notPlugin)
        XCTAssertEqual(store.lastRefusal, StreamDeckKeyRefusal(reason: .notPlugin, at: now))
    }

    func testALaterRefusalReplacesIt() {
        let store = makeStore()
        store.noteRefusal(.notPlugin)
        now += 60
        store.noteRefusal(.notStreamDeck)
        XCTAssertEqual(store.lastRefusal, StreamDeckKeyRefusal(reason: .notStreamDeck, at: now))
    }

    func testAKeyGivenAfterwardsDoesNotRemoveIt() throws {
        let store = makeStore()
        store.turnOn()
        store.noteRefusal(.unreadable)
        let refusal = store.lastRefusal
        store.start()
        XCTAssertEqual(try store.key()?.count, 32)
        XCTAssertEqual(store.lastRefusal, refusal)
        store.turnOff()
        store.turnOn()
        XCTAssertNotNil(refusal)
        XCTAssertEqual(store.lastRefusal, refusal)
    }

    func testARefusalFromTheListenersQueueReachesTheStore() async throws {
        let store = makeStore()
        store.turnOn()
        let listener = try XCTUnwrap(listener)
        await Task.detached { listener.refuse(.notNode) }.value
        await mainQueueTurn()
        XCTAssertEqual(store.lastRefusal, StreamDeckKeyRefusal(reason: .notNode, at: now))
    }

    func testRefusalsKeepTheirOrder() async throws {
        let store = makeStore()
        store.turnOn()
        let listener = try XCTUnwrap(listener)
        await Task.detached {
            for reason in [StreamDeckPeerRefusal.notNode, .unreadable, .notStreamDeck, .notPlugin] {
                listener.refuse(reason)
            }
        }.value
        await mainQueueTurn()
        XCTAssertEqual(store.lastRefusal?.reason, .notPlugin)
    }

    /// The listener can tell one refusal just after it was stopped.
    func testARefusalAfterTurnOffIsKeptAndTurnsNothingOn() async throws {
        let store = makeStore()
        store.turnOn()
        store.turnOff()
        let listener = try XCTUnwrap(listener)
        await Task.detached { listener.refuse(.notNode) }.value
        await mainQueueTurn()
        XCTAssertEqual(store.lastRefusal?.reason, .notNode)
        XCTAssertNil(store.keyID)
        XCTAssertNil(try store.key())
    }
}
