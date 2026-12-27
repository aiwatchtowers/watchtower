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
    private var installed = true
    private var log: [String] = []

    override func setUp() async throws {
        suite = "StreamDeckSectionTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        keychain = FakeStreamDeckKeychain()
        installed = true
        log = []
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
    }

    private func makeKeys() -> StreamDeckKeyStore {
        StreamDeckKeyStore(defaults: defaults, keychain: keychain) { _ in }
    }

    private func makeSwitch() -> StreamDeckSwitch {
        let path = folder.path
        let record: (String) -> Void = { [self] in log.append($0) }
        return StreamDeckSwitch(keys: makeKeys(), log: record, pluginFolder: folder) { [self] in
            installed && $0 == path
        }
    }

    func testHiddenWithoutThePluginUnlessOn() throws {
        installed = false
        XCTAssertFalse(makeSwitch().isShown)
        installed = true
        XCTAssertTrue(makeSwitch().isShown)
        try makeKeys().turnOn()
        XCTAssertTrue(makeSwitch().isShown)
        installed = false
        XCTAssertTrue(makeSwitch().isShown)
    }

    /// One switch covers answers, approvals, requests and automations, and the label says all four.
    func testTheLabelNamesApprovals() {
        XCTAssertEqual(
            StreamDeckContent.title,
            "Answer asks, approve reviews, allow agents' requests and run automations from the Stream Deck")
    }

    /// The stored setting did not change with the label.
    func testAStoredKeyKeepsTheSwitchOn() throws {
        try makeKeys().turnOn()
        XCTAssertTrue(makeSwitch().isOn)
    }

    func testRefreshSeesThePluginComeAndGo() {
        installed = false
        let model = makeSwitch()
        XCTAssertFalse(model.isShown)
        installed = true
        // Stored, so SwiftUI sees it change: only `refresh()` moves it.
        XCTAssertFalse(model.isShown)
        model.refresh()
        XCTAssertTrue(model.isShown)
        installed = false
        model.refresh()
        XCTAssertFalse(model.isShown)
    }

    func testRefreshSeesTheSwitchChangedElsewhere() throws {
        let model = makeSwitch()
        try makeKeys().turnOn()
        model.refresh()
        XCTAssertTrue(model.isOn)
        makeKeys().turnOff()
        model.refresh()
        XCTAssertFalse(model.isOn)
    }

    func testRefreshClearsTheReadErrorOnceTheKeyReads() {
        let model = makeSwitch()
        model.set(true)
        keychain.readResult = .failure(.keychain(status: errSecAuthFailed))
        model.refresh()
        XCTAssertNotNil(model.error)
        keychain.readResult = nil
        model.refresh()
        XCTAssertNil(model.error)
    }

    /// Opening Settings after Always Allow: the new key is in place, so there
    /// is nothing for the owner to do.
    func testRefreshReplacesAnOpenKeyWithoutAnError() throws {
        let model = makeSwitch()
        model.set(true)
        let opened = try XCTUnwrap(makeKeys().keyID)
        keychain.openToOthers(account: opened)
        model.refresh()
        XCTAssertTrue(model.isOn)
        XCTAssertNil(model.error)
        XCTAssertEqual(log.count, 1, "\(log)")
        let replaced = try XCTUnwrap(makeKeys().keyID)
        XCTAssertNotEqual(replaced, opened)
        XCTAssertEqual(Array(keychain.items.keys), [replaced])
    }

    func testRefreshShowsTheSwitchOffWhenTheNewKeyCannotBeStored() throws {
        let model = makeSwitch()
        model.set(true)
        keychain.openToOthers(account: try XCTUnwrap(makeKeys().keyID))
        keychain.onAdd = { throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed) }
        model.refresh()
        XCTAssertFalse(model.isOn)
        XCTAssertNil(makeKeys().keyID)
    }

    func testTheCaptionSaysWhatAlwaysAllowDoes() {
        XCTAssertTrue(StreamDeckContent.caption.hasSuffix(
            "If you press Always Allow, Watchtower makes a new key and asks again."), StreamDeckContent.caption)
    }

    func testRefreshKeepsAWriteErrorUntilTheNextSwitchAction() {
        keychain.onAdd = { throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed) }
        let model = makeSwitch()
        model.set(true)
        let failed = model.error
        XCTAssertNotNil(failed)
        model.refresh() // coming back to the app
        XCTAssertEqual(model.error, failed)
        keychain.onAdd = nil
        model.set(true)
        XCTAssertNil(model.error)
    }

    func testBothKeychainFailuresAreLoggedWithoutTheKey() throws {
        let model = makeSwitch()
        keychain.onAdd = { throw StreamDeckKeyError.keychain(status: errSecInteractionNotAllowed) }
        model.set(true)
        XCTAssertEqual(log.count, 1)
        XCTAssertTrue(log.last?.contains("\(errSecInteractionNotAllowed)") == true, "\(log)")

        keychain.onAdd = nil
        model.set(true)
        keychain.readResult = .failure(.keychain(status: errSecAuthFailed))
        model.refresh()
        XCTAssertEqual(log.count, 2)
        XCTAssertTrue(log.last?.contains("\(errSecAuthFailed)") == true, "\(log)")
        let key = try XCTUnwrap(keychain.items.values.first.flatMap { String(data: $0, encoding: .utf8) })
        XCTAssertFalse(log.joined().contains(key))
    }

    /// The section draws nothing while hidden, so only the form can look for
    /// the plugin: on appearing and on return to the app.
    func testTheGeneralFormRefreshesTheSwitch() throws {
        let file = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources/Views/Settings/GeneralSettings.swift")
        let code = try String(contentsOf: file, encoding: .utf8)
            .components(separatedBy: "\n")
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .filter { !$0.hasPrefix("//") }
            .joined(separator: " ")
        let form = try XCTUnwrap(code.components(separatedBy: ".formStyle(.grouped)").dropFirst().first)
        XCTAssertTrue(form.contains(".onAppear { StreamDeckSwitch.live.refresh() }"))
        XCTAssertTrue(form.contains(
            ".onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) "
                + "{ _ in StreamDeckSwitch.live.refresh() }"))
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
