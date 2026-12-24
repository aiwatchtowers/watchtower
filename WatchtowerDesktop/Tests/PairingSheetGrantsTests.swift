import SwiftUI
import ViewInspector
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The pairing sheet shows what the phone may do (#2865, spec 2026-12-12
/// §1–§2, spec 2026-12-24): the starting grants under the code, then the phone's grants as live
/// controls once linked, read from Settings → Mobile.
@MainActor
final class PairingSheetGrantsTests: XCTestCase {
    typealias Preview = PairingGrantsPreview
    private var cli: ScriptedHubCLI!
    private var defaults: UserDefaults!
    private let suite = "WatchtowerDesktopTests.pairingSheetGrants"
    private let sas = PairLineFixture.sas()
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

    // MARK: - The code step

    func testTypingOffTurnsStartOff() {
        var grants = PairingGrants(chat: true, typing: true, startSessions: true, permissions: true)
        grants.set(.typing, false)
        let bothOff = PairingGrants(chat: true, typing: false, startSessions: false, permissions: true)
        XCTAssertEqual(grants, bothOff)
        grants.set(.startSessions, true)
        XCTAssertEqual(grants, bothOff, "starting sessions needs typing")
        grants.set(.typing, true)
        XCTAssertFalse(grants.startSessions, "typing does not bring it back")
        grants.set(.startSessions, true)
        XCTAssertTrue(grants.startSessions)
    }

    /// One grant on at a time, so no two keys can be swapped (starting sessions needs typing).
    func testGrantsJSONNamesEachGrant() throws {
        let cases: [([PairingGrants.Kind], Set<String>)] = [
            ([], []), ([.chat], ["chat"]), ([.typing], ["typing"]),
            ([.typing, .startSessions], ["typing", "start_sessions"]), ([.permissions], ["permissions"])
        ]
        for (on, keys) in cases {
            var grants = PairingGrants(chat: false, typing: false, startSessions: false, permissions: false)
            for grant in on { grants.set(grant, true) }
            let decoded = try JSONDecoder().decode([String: Bool].self, from: Data(grants.json.utf8))
            XCTAssertEqual(Set(decoded.keys), ["chat", "typing", "start_sessions", "permissions"])
            XCTAssertEqual(Set(decoded.filter(\.value).keys), keys, "\(on)")
        }
    }

    func testSASLineDecodesTypingRequested() async throws {
        let streamer = FakePairStreamer()
        let pairing = MobilePairingModel(streamer: streamer) { _ in withUnsafeCurrentTask { $0?.cancel() } }
        await pairing.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        session.push(PairLineFixture.sas(#","typing_requested":true"#))
        await untilObserved { if case .sas = pairing.step { true } else { false } }
        XCTAssertEqual(pairing.step, .sas(code: "4827", phone: "Phone A", deviceID: "AAAA0001", typingRequested: true, linkedBefore: false))
        XCTAssertEqual(pairing.grantsPreview?.typingRequested, true)
        let texts = try texts(MobilePairingSheet(model: pairing, settings: MobileSettingsModel(cli: nil)) {})
        XCTAssertTrue(texts.contains(Preview.typingRequestedCaption), "\(texts)")
    }

    // MARK: - The linked step (live)

    func testLinkedRowMissingShowsLoading() async throws {
        var refreshes = 0
        let pairing = MobilePairingModel(streamer: nil, phoneLookup: { _, _ in nil }, onLinked: { refreshes += 1 })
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

    /// Holds each `hub phones` call after its answer is taken, until one `release()`.
    private func holdPhoneReads() -> () -> Void {
        let (stream, continuation) = AsyncStream.makeStream(of: Void.self)
        cli.onRun = { args in
            guard args == MobileHubCLI.phonesArgs else { return }
            for await _ in stream { break }
        }
        return { continuation.yield() }
    }

    private var phoneReads: Int { cli.invocations.count { $0 == MobileHubCLI.phonesArgs } }

    private func phoneWith(typing: Bool) -> String {
        phone(typing: typing, permissions: false, startGranted: false, chat: true)
    }

    func testRelinkShowsLoadingUntilTheReadAfterTheLink() async throws {
        let (model, pairing) = try await settings(phoneWith(typing: false))
        let release = holdPhoneReads()
        cli.phones(MobileHubFixture.list(phoneWith(typing: true)))
        pairing.receive(PairLineFixture.sas(linkedBefore: true))
        pairing.receive(linked)
        XCTAssertNil(pairing.linkedPhone, "the row read before the link has the old grants")
        await waitForCondition { self.phoneReads == 2 }
        XCTAssertNil(pairing.linkedPhone, "the read is not in yet")
        let texts = try texts(MobilePairingSheet(model: pairing, settings: model) {})
        XCTAssertTrue(texts.contains(MobileSettingsModel.loadingText), "\(texts)")

        release()
        await untilObserved { pairing.linkedPhone != nil }
        XCTAssertEqual(pairing.linkedPhone?.typing, true, "the grants after the link")
        withExtendedLifetime(model) {} // the sheet reads Settings weakly
    }

    func testAReadInFlightAtTheLinkDoesNotCount() async throws {
        let (model, pairing) = try await settings(phoneWith(typing: false))
        let release = holdPhoneReads()
        let inFlight = Task { await model.load() }
        await waitForCondition { self.phoneReads == 2 }
        cli.phones(MobileHubFixture.list(phoneWith(typing: true)))
        pairing.receive(PairLineFixture.sas(linkedBefore: true))
        pairing.receive(linked)
        await pairing.linkedRefresh?.value // returns at once: a read is in flight

        release()
        await waitForCondition { self.phoneReads == 3 }
        XCTAssertEqual(model.phoneRow(id: "AAAA0001")?.typing, false, "Settings shows the read in flight")
        XCTAssertNil(pairing.linkedPhone, "that read started before the link")

        release()
        await inFlight.value
        XCTAssertEqual(pairing.linkedPhone?.typing, true, "the queued read")
    }

    func testAFailedReadAfterTheLinkKeepsLoading() async throws {
        let (model, pairing) = try await settings(phoneWith(typing: false))
        cli.fail(MobileHubCLI.phonesArgs, stderr: "Error: hub not answering")
        pairing.receive(PairLineFixture.sas(linkedBefore: true))
        pairing.receive(linked)
        XCTAssertNil(pairing.linkedPhone, "the row read before the link")
        await pairing.linkedRefresh?.value
        XCTAssertNil(pairing.linkedPhone, "the read failed")

        cli.phones(MobileHubFixture.list(phoneWith(typing: true)))
        await model.load()
        XCTAssertEqual(pairing.linkedPhone?.typing, true)
        withExtendedLifetime(model) {} // the sheet reads Settings weakly
    }

    /// The read after the link waits for a poll in flight; the window is then
    /// covered, which cancels the poll, before that read starts or while it runs.
    func testACoveredWindowKeepsTheReadAfterTheLink() async throws {
        for coveredWhileItRuns in [false, true] {
            cli = ScriptedHubCLI()
            let (model, pairing) = try await settings(phoneWith(typing: false))
            let release = holdPhoneReads()
            let poll = Task { await model.windowVisibility(.onScreen) }
            await waitForCondition { self.phoneReads == 2 }
            cli.phones(MobileHubFixture.list(phoneWith(typing: true)))
            pairing.receive(PairLineFixture.sas(linkedBefore: true))
            pairing.receive(linked)
            await pairing.linkedRefresh?.value // returns at once: a read is in flight
            if coveredWhileItRuns {
                release()
                await waitForCondition { self.phoneReads == 3 }
            }
            poll.cancel()
            release()
            await poll.value
            XCTAssertEqual(pairing.linkedPhone?.typing, true, "covered while it runs: \(coveredWhileItRuns)")
            XCTAssertEqual(phoneReads, 3, "one read after the link")
            withExtendedLifetime(model) {}
        }
    }

    func testLinkedRowMatchesIdCaseInsensitively() async throws {
        // The sheet reads Settings weakly (Settings owns the sheet), so the test keeps it.
        let (model, pairing) = try await settings(phone(typing: false, permissions: false, startGranted: false, chat: true))
        pairing.receive(PairLineFixture.sas(id: "aaaa0001"))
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
