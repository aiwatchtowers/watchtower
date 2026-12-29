import Foundation
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Settings switch for answering from the Stream Deck (spec 2026-12-25
/// Stream Deck answers §7). Every test uses a fake keychain, a fake
/// listener and its own defaults suite.
@MainActor
final class StreamDeckSectionTests: XCTestCase {
    private let folder = URL(fileURLWithPath: "/nonexistent/com.watchtower.deck.sdPlugin")
    private var suite = ""
    private var defaults: UserDefaults!
    private var listener: FakeStreamDeckKeyListener!
    private var installed = true
    /// The installed `manifest.json`; nil when there is none.
    private var manifest: String?

    override func setUp() async throws {
        suite = "StreamDeckSectionTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        listener = FakeStreamDeckKeyListener()
        installed = true
        manifest = nil
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
    }

    private static let refusedAt = Date(timeIntervalSince1970: 1_700_000_000)
    private static let couldNotStart = "Could not start. Turn this off and on."
    private static let oldPlugin = "The Stream Deck plugin is old. Build and install it again."
    private static let refusal = "Watchtower did not give the key to a program at "
        + refusedAt.formatted(date: .abbreviated, time: .shortened)
        + ": it is not the Stream Deck plugin Watchtower knows. "
        + "If the deck does not work, update Watchtower and the plugin."

    private func makeKeys() -> StreamDeckKeyStore {
        StreamDeckKeyStore(
            defaults: defaults, keychain: FakeStreamDeckKeychain(), listener: listener, log: { _ in },
            now: { Self.refusedAt })
    }

    private func makeSwitch(_ keys: StreamDeckKeyStore? = nil) -> StreamDeckSwitch {
        let path = folder.path
        return StreamDeckSwitch(
            keys: keys ?? makeKeys(), pluginFolder: folder,
            fileExists: { [self] in installed && $0 == path },
            readFile: { [self] in $0 == path + "/manifest.json" ? manifest.map { Data($0.utf8) } : nil })
    }

    func testHiddenWithoutThePluginUnlessOn() {
        installed = false
        XCTAssertFalse(makeSwitch().isShown)
        installed = true
        XCTAssertTrue(makeSwitch().isShown)
        makeKeys().turnOn()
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
    func testAStoredKeyKeepsTheSwitchOn() {
        makeKeys().turnOn()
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

    func testRefreshSeesTheSwitchChangedElsewhere() {
        let model = makeSwitch()
        makeKeys().turnOn()
        model.refresh()
        XCTAssertTrue(model.isOn)
        makeKeys().turnOff()
        model.refresh()
        XCTAssertFalse(model.isOn)
    }

    func testTheSwitchTurnsTheStoreOnAndOff() {
        let keys = makeKeys()
        let model = makeSwitch(keys)
        model.set(true)
        XCTAssertTrue(model.isOn)
        XCTAssertNotNil(keys.keyID)
        XCTAssertNil(model.error)
        model.set(false)
        XCTAssertFalse(model.isOn)
        XCTAssertNil(keys.keyID)
    }

    func testTheCaption() {
        XCTAssertEqual(
            StreamDeckContent.caption, "Works while Watchtower is running and the Mac is unlocked.")
    }

    // MARK: - The error lines

    func testAListenerThatCannotStartShowsCouldNotStart() {
        listener.startError = CocoaError(.fileWriteUnknown)
        let model = makeSwitch()
        model.set(true)
        XCTAssertTrue(model.isOn)
        XCTAssertEqual(model.error, Self.couldNotStart)
        listener.startError = nil
        model.set(false)
        XCTAssertNil(model.error)
        model.set(true)
        XCTAssertNil(model.error)
    }

    /// The text follows the store with no `refresh()`, and SwiftUI is told.
    func testARefusalShowsTheLineWithItsDateAndTime() {
        let keys = makeKeys()
        let model = makeSwitch(keys)
        let told = expectation(description: "SwiftUI is told")
        withObservationTracking { XCTAssertNil(model.error) } onChange: { told.fulfill() }
        keys.noteRefusal(.notNode)
        wait(for: [told], timeout: 0)
        XCTAssertEqual(model.error, Self.refusal)
        model.refresh()
        XCTAssertEqual(model.error, Self.refusal)
    }

    func testCouldNotStartAndARefusalBothShow() {
        let keys = makeKeys()
        let model = makeSwitch(keys)
        listener.startError = CocoaError(.fileWriteUnknown)
        model.set(true)
        keys.noteRefusal(.notPlugin)
        XCTAssertEqual(model.error, Self.couldNotStart + "\n" + Self.refusal)
    }

    func testAnOldPluginShowsBuildAndInstallItAgain() {
        let cases: [(manifest: String?, isOld: Bool)] = [
            (#"{"Name":"Watchtower Deck","Version":"0.5.0.0"}"#, true),
            (#"{"Version":"0.5.12.3"}"#, true),
            (#"{"Version":"0.5.9.9"}"#, true),
            (#"{"Version":"0.5"}"#, true),
            (#"{"Version":"0.6.0.0"}"#, false),
            (#"{"Version":"0.6.0"}"#, false),
            (#"{"Version":"0.6"}"#, false),
            (#"{"Version":"0.6.0.1"}"#, false),
            (#"{"Version":"0.10.0.0"}"#, false),
            (#"{"Version":"1.0.0.0"}"#, false),
            (#"{"Name":"Watchtower Deck"}"#, false),
            (#"{"Version":"next"}"#, false),
            ("not JSON", false),
            (nil, false)
        ]
        for (text, isOld) in cases {
            manifest = text
            XCTAssertEqual(makeSwitch().error, isOld ? Self.oldPlugin : nil, text ?? "no manifest")
        }
    }

    func testRefreshSeesThePluginUpdated() {
        manifest = #"{"Version":"0.5.0.0"}"#
        let model = makeSwitch()
        manifest = #"{"Version":"0.6.0.0"}"#
        XCTAssertEqual(model.error, Self.oldPlugin)
        model.refresh()
        XCTAssertNil(model.error)
    }

    func testAnOldPluginAndARefusalBothShow() {
        manifest = #"{"Version":"0.5.0.0"}"#
        let keys = makeKeys()
        keys.noteRefusal(.notNode)
        XCTAssertEqual(makeSwitch(keys).error, Self.oldPlugin + "\n" + Self.refusal)
    }

    func testThePluginInTheRepoIsNotOld() throws {
        let file = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
            .deletingLastPathComponent()
            .appendingPathComponent("streamdeck/com.watchtower.deck.sdPlugin/manifest.json")
        let data = try Data(contentsOf: file)
        let fields = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        // Without a version of numbers the check below would pass on nothing.
        let version = try XCTUnwrap(fields["Version"] as? String)
        XCTAssertEqual(version.split(separator: ".").compactMap { Int($0) }.count, 4, version)
        manifest = String(bytes: data, encoding: .utf8)
        XCTAssertFalse(makeSwitch().pluginIsOld)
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
}
