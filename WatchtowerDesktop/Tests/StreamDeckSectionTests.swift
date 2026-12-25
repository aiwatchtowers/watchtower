import Foundation
import Security
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Settings switch for answering from the Stream Deck (spec 2026-12-25
/// Stream Deck answers §7). Every test uses a fake keychain and its own
/// defaults suite.
@MainActor
final class StreamDeckSectionTests: XCTestCase {
    private let folder = URL(fileURLWithPath: "/nonexistent/com.watchtower.deck.sdPlugin")
    private var suite = ""
    private var defaults: UserDefaults!
    private var keychain: FakeStreamDeckKeychain!

    override func setUp() async throws {
        suite = "StreamDeckSectionTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        keychain = FakeStreamDeckKeychain()
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
    }

    private func makeKeys() -> StreamDeckKeyStore {
        StreamDeckKeyStore(defaults: defaults, keychain: keychain) { _ in }
    }

    private func makeSwitch(installed: Bool = true) -> StreamDeckSwitch {
        let path = folder.path
        return StreamDeckSwitch(keys: makeKeys(), pluginFolder: folder) { installed && $0 == path }
    }

    func testHiddenWithoutThePluginUnlessOn() throws {
        XCTAssertFalse(makeSwitch(installed: false).isShown)
        XCTAssertTrue(makeSwitch(installed: true).isShown)
        try makeKeys().turnOn()
        XCTAssertTrue(makeSwitch(installed: false).isShown)
        XCTAssertTrue(makeSwitch(installed: true).isShown)
    }

    func testThePluginFolderIsTheStreamDeckOne() {
        XCTAssertTrue(StreamDeckSwitch.installedPluginFolder.path.hasSuffix(
            "/Library/Application Support/com.elgato.StreamDeck/Plugins/com.watchtower.deck.sdPlugin"))
    }

    func testAFailedKeychainWriteLeavesItOff() throws {
        keychain.onAdd = { throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed) }
        let model = makeSwitch()
        model.set(true)
        XCTAssertFalse(model.isOn)
        let reason = try XCTUnwrap(SecCopyErrorMessageString(errSecInteractionNotAllowed, nil) as String?)
        XCTAssertEqual(model.error, "Could not save the key in the Keychain: \(reason)")
        XCTAssertNil(makeKeys().keyID)
    }

    func testAFailedReadSaysToTurnItOffAndOn() throws {
        let model = makeSwitch()
        model.set(true)
        XCTAssertTrue(model.isOn)
        XCTAssertNil(model.error)
        let first = try XCTUnwrap(makeKeys().keyID)
        XCTAssertEqual(Array(keychain.items.keys), [first])

        keychain.readResult = .failure(.keychain(status: errSecAuthFailed))
        model.refresh()
        XCTAssertTrue(model.isOn)
        XCTAssertEqual(model.error, "Could not read the key from the Keychain. Turn this off and on again.")

        keychain.readResult = nil
        model.set(false)
        XCTAssertFalse(model.isOn)
        XCTAssertNil(model.error)
        XCTAssertEqual(keychain.items, [:])

        model.set(true)
        model.refresh()
        XCTAssertTrue(model.isOn)
        XCTAssertNil(model.error)
        XCTAssertNotEqual(makeKeys().keyID, first)
    }
}
