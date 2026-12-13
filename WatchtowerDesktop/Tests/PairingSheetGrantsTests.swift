import SwiftUI
import ViewInspector
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The pairing sheet shows what the phone may do (#2865, spec 2026-12-12
/// §1–§2): a read-only box under the code (a new phone's defaults or a
/// re-linked phone's stored grants), then the phone's grants as live
/// controls once linked, read from Settings → Mobile.
@MainActor
final class PairingSheetGrantsTests: XCTestCase {
    typealias Preview = PairingGrantsPreview
    private var cli: ScriptedHubCLI!
    private var defaults: UserDefaults!
    private let suite = "WatchtowerDesktopTests.pairingSheetGrants"
    private let sas = #"{"event":"sas","device_id":"AAAA0001","name":"Phone A","code":"4827"}"#
    private let linked = #"{"event":"linked","device_id":"AAAA0001"}"#

    /// Its sleep cancels the caller, so a code's countdown stops at once
    /// instead of spinning on the main actor.
    private static let stopCountdown: @Sendable (Duration) async -> Void = { _ in withUnsafeCurrentTask { $0?.cancel() } }

    override func setUp() async throws {
        cli = ScriptedHubCLI()
        UserDefaults.standard.removePersistentDomain(forName: suite)
        defaults = UserDefaults(suiteName: suite)
    }

    override func tearDown() async throws {
        UserDefaults.standard.removePersistentDomain(forName: suite)
    }

    /// Settings → Mobile over the scripted CLI, read once with `phones`, its
    /// pairing sheet open (the sheet's lookup and refresh are the model's own).
    private func settings(_ phones: String...) async throws -> (MobileSettingsModel, MobilePairingModel) {
        cli.status(MobileHubFixture.running)
        cli.phones("[" + phones.joined(separator: ",") + "]")
        let model = MobileSettingsModel(cli: cli, pairStreamer: FakePairStreamer(), defaults: defaults, now: { Date() }, sleep: Self.stopCountdown)
        await model.load()
        model.linkPhone()
        return (model, try XCTUnwrap(model.pairing))
    }

    /// A stored phone with these grants and its `chat_allowed`.
    private func phone(id: String = "AAAA0001", typing: Bool, permissions: Bool, startGranted: Bool, chat: Bool) -> String {
        let base = MobileHubFixture.phone(
            id: id, name: "Phone A", transport: "relay", typing: typing, permissions: permissions,
            startAllowed: startGranted, startGranted: startGranted
        )
        return String(base.dropLast()) + #","chat_allowed":\#(chat)}"#
    }

    private func storedRow(typing: Bool, permissions: Bool, startGranted: Bool, chat: Bool) async throws -> MobileSettingsModel.PhoneRow {
        let (model, _) = try await settings(phone(typing: typing, permissions: permissions, startGranted: startGranted, chat: chat))
        return try XCTUnwrap(model.phoneRow(id: "AAAA0001"))
    }

    private func texts(_ sheet: MobilePairingSheet) throws -> [String] {
        try sheet.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    // MARK: - The code step (read-only)

    func testNewPhonePreview() {
        let preview = Preview.make(deviceID: "X", typingRequested: true, stored: nil)
        XCTAssertEqual(preview, Preview(chat: true, typing: false, startSessions: false, permissions: false,
                                        typingRequested: true, relink: false))
    }

    func testRelinkShowsStoredGrants() async throws {
        let row = try await storedRow(typing: true, permissions: true, startGranted: true, chat: false)
        let preview = Preview.make(deviceID: "AAAA0001", typingRequested: false, stored: row)
        XCTAssertEqual(preview, Preview(chat: false, typing: true, startSessions: true, permissions: true,
                                        typingRequested: false, relink: true))
    }

    func testRelinkStartSessionsOffWithoutTyping() async throws {
        let row = try await storedRow(typing: false, permissions: false, startGranted: true, chat: true)
        XCTAssertTrue(row.startSessionsGranted)
        let preview = Preview.make(deviceID: "AAAA0001", typingRequested: false, stored: row)
        XCTAssertFalse(preview.startSessions, "starting sessions needs typing")
        XCTAssertTrue(preview.relink)
    }

    func testSASBeforePhonesLoadedShowsNewPhoneDefaults() throws {
        // Settings has not read the hub yet: its state is `.loading`.
        let model = MobileSettingsModel(cli: cli, defaults: defaults, now: { Date() }, sleep: Self.stopCountdown)
        let pairing = MobilePairingModel(streamer: nil, phoneLookup: model.phoneRow(id:), sleep: Self.stopCountdown)
        pairing.receive(sas)
        XCTAssertEqual(pairing.grantsPreview, Preview.make(deviceID: "AAAA0001", typingRequested: false, stored: nil))
        let texts = try texts(MobilePairingSheet(model: pairing, settings: model) {})
        for line in [Preview.title, Preview.seesBoardTitle, Preview.footnote, Preview.needsTypingCaption] {
            XCTAssertTrue(texts.contains(line), "\(line) in \(texts)")
        }
    }

    func testSASLineDecodesTypingRequested() async throws {
        let streamer = FakePairStreamer()
        let pairing = MobilePairingModel(streamer: streamer) { _ in withUnsafeCurrentTask { $0?.cancel() } }
        await pairing.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        session.push(#"{"event":"sas","device_id":"AAAA0001","name":"Phone A","code":"4827","typing_requested":true}"#)
        await untilObserved { if case .sas = pairing.step { true } else { false } }
        XCTAssertEqual(pairing.step, .sas(code: "4827", phone: "Phone A", deviceID: "AAAA0001", typingRequested: true))
        XCTAssertEqual(pairing.grantsPreview?.typingRequested, true)
        let texts = try texts(MobilePairingSheet(model: pairing, settings: MobileSettingsModel(cli: nil)) {})
        XCTAssertTrue(texts.contains(Preview.typingRequestedCaption), "\(texts)")
    }

    // MARK: - The linked step (live)

    func testLinkedRowMissingShowsLoading() async throws {
        var refreshes = 0
        let pairing = MobilePairingModel(streamer: nil, phoneLookup: { _ in nil }, onLinked: { refreshes += 1 })
        pairing.receive(sas)
        pairing.receive(linked)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        XCTAssertEqual(pairing.step, .linked(phone: "Phone A", deviceID: "AAAA0001"))
        XCTAssertNil(pairing.linkedPhone, "no grants it has not read")
        XCTAssertNil(pairing.grantsPreview)
        XCTAssertEqual(refreshes, 1, "one refresh per link")
        let sheet = MobilePairingSheet(model: pairing, settings: MobileSettingsModel(cli: nil)) {}
        let texts = try texts(sheet)
        XCTAssertTrue(texts.contains(MobileSettingsModel.loadingText), "\(texts)")
        XCTAssertTrue(texts.contains(MobilePairingModel.grantsTitle("Phone A")), "\(texts)")
        XCTAssertFalse(try sheet.inspect().find(button: MobilePairingModel.doneTitle).isDisabled(), "Done works while loading")
    }

    func testLinkedRowAppearsOnRefresh() async throws {
        let (model, pairing) = try await settings()
        pairing.receive(sas)
        cli.phones(MobileHubFixture.list(phone(typing: false, permissions: false, startGranted: false, chat: true)))
        pairing.receive(linked)
        XCTAssertNil(pairing.linkedPhone, "the list read before the link has no row")
        await pairing.linkedRefresh?.value
        let row = try XCTUnwrap(pairing.linkedPhone)
        XCTAssertEqual(row.id, "AAAA0001")
        let texts = try texts(MobilePairingSheet(model: pairing, settings: model) {})
        XCTAssertFalse(texts.contains(MobileSettingsModel.loadingText), "\(texts)")
        XCTAssertTrue(texts.contains(MobileSettingsModel.typingLabel(row)), "\(texts)")
        XCTAssertTrue(texts.contains(MobileSettingsModel.chatTitle), "\(texts)")
    }

    func testLinkedRowMatchesIdCaseInsensitively() async throws {
        // The sheet reads Settings weakly (Settings owns the sheet), so the test keeps it.
        let (model, pairing) = try await settings(phone(typing: false, permissions: false, startGranted: false, chat: true))
        pairing.receive(#"{"event":"sas","device_id":"aaaa0001","name":"Phone A","code":"4827"}"#)
        XCTAssertEqual(pairing.grantsPreview?.relink, true)
        pairing.receive(#"{"event":"linked","device_id":"aaaa0001"}"#)
        await pairing.linkedRefresh?.value
        XCTAssertEqual(pairing.linkedPhone?.id, "AAAA0001")
        withExtendedLifetime(model) {}
    }

    func testGrantFailureShowsInSheet() async throws {
        let (model, pairing) = try await settings(phone(typing: false, permissions: false, startGranted: false, chat: true))
        pairing.receive(sas)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        let sheet = MobilePairingSheet(model: pairing, settings: model) {}

        // Typing's Allow… is the first one; it asks first, as on the Settings row.
        let allows = try sheet.inspect().findAll(ViewType.Button.self) { try $0.labelView().text().string() == MobileSettingsModel.allowTitle }
        try allows.first?.tap()
        let asked = try XCTUnwrap(model.pendingAllow, "Allow… asks before it writes")
        cli.fail(MobileHubCLI.allowArgs("AAAA0001", MobileSettingsModel.typingGrant, true), stderr: "Error: no such phone")
        await model.confirmAllow(asked)

        let error = MobileSettingsModel.couldNotChange("typing", name: "Phone A", why: "No such phone.")
        XCTAssertEqual(model.notice, error, "the Settings row's error")
        XCTAssertTrue(try texts(sheet).contains(error), "and the sheet's")
    }

    // MARK: - Fix round 1

    func testDismissClearsPendingAllows() async throws {
        let (model, _) = try await settings(phone(typing: false, permissions: false, startGranted: false, chat: true))
        let row = try XCTUnwrap(model.phoneRow(id: "AAAA0001"))
        model.requestAllow(row)
        model.requestStartSessionsAllow(row)
        model.requestPermissionsAllow(row)
        model.pairingDismissed()
        XCTAssertNil(model.pendingAllow, "the tab does not ask after the sheet is gone")
        XCTAssertNil(model.pendingStartSessionsAllow)
        XCTAssertNil(model.pendingPermissionsAllow)
    }

    func testStaleNoticeIsNotShownInTheSheet() async throws {
        cli.status(MobileHubFixture.running)
        cli.phones(MobileHubFixture.list(phone(typing: false, permissions: false, startGranted: false, chat: true)))
        let model = MobileSettingsModel(cli: cli, pairStreamer: FakePairStreamer(), defaults: defaults, now: { Date() }, sleep: Self.stopCountdown)
        await model.load()
        cli.fail(MobileHubCLI.allowArgs("AAAA0001", MobileSettingsModel.typingGrant, true), stderr: "Error: no such phone")
        await model.confirmAllow(try XCTUnwrap(model.phoneRow(id: "AAAA0001")))
        let stale = try XCTUnwrap(model.notice, "a write failed before the sheet opened")

        model.linkPhone()
        let pairing = try XCTUnwrap(model.pairing)
        XCTAssertNil(model.notice, "opening the sheet clears it")
        pairing.receive(sas)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        XCTAssertFalse(try texts(MobilePairingSheet(model: pairing, settings: model) {}).contains(stale))
    }

    func testNoticeShowsWhileTheRowIsLoading() async throws {
        let row = try await storedRow(typing: false, permissions: false, startGranted: false, chat: true)
        let (model, pairing) = try await settings()
        pairing.receive(sas)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        cli.fail(MobileHubCLI.allowArgs("AAAA0001", MobileSettingsModel.typingGrant, true), stderr: "Error: no such phone")
        await model.confirmAllow(row)
        XCTAssertNil(pairing.linkedPhone, "the phone is not in the list")

        let error = try XCTUnwrap(model.notice, "the write failed")
        let texts = try texts(MobilePairingSheet(model: pairing, settings: model) {})
        XCTAssertTrue(texts.contains(MobileSettingsModel.loadingText), "\(texts)")
        XCTAssertTrue(texts.contains(error), "\(texts)")
    }

    func testFailedReadKeepsStoredGrantsInThePreview() async throws {
        let (model, pairing) = try await settings(phone(typing: true, permissions: true, startGranted: true, chat: false))
        model.present(failure: "Error: hub not answering")
        XCTAssertNil(model.phoneRow(id: "AAAA0001"), "the tab shows the error")
        pairing.receive(sas)
        let stored = Preview(chat: false, typing: true, startSessions: true, permissions: true, typingRequested: false, relink: true)
        XCTAssertEqual(pairing.grantsPreview, stored)
        withExtendedLifetime(model) {}
    }

    // MARK: - Fix round 2

    func testFailedReadOnTheLinkedStepShowsLoading() async throws {
        let (model, pairing) = try await settings(phone(typing: true, permissions: false, startGranted: false, chat: true))
        pairing.receive(sas)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        XCTAssertNotNil(pairing.linkedPhone, "the linked phone's row is read")

        model.present(failure: "Error: hub not answering")
        XCTAssertNil(pairing.linkedPhone, "no stale row with live controls")
        let sheet = MobilePairingSheet(model: pairing, settings: model) {}
        let texts = try texts(sheet)
        XCTAssertTrue(texts.contains(MobileSettingsModel.loadingText), "\(texts)")
        XCTAssertTrue(try sheet.inspect().findAll(ViewType.Toggle.self).isEmpty, "no Chat switch")
        XCTAssertFalse(texts.contains(MobileSettingsModel.revokeTitle), "\(texts)")
    }
}
