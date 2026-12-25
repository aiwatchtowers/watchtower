import SwiftUI
import ViewInspector
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The pairing sheet's grants (spec 2026-12-24): the owner's switches under
/// the code, then what the hub saved, read from Settings → Mobile.
@MainActor
final class PairingSheetGrantsTests: XCTestCase {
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
        XCTAssertTrue(try texts(MobilePairingSheet(model: pairing) {}).contains(Self.typingAskedCaption))
    }

    private static let typingCaption = "Sends text to sessions on this Mac"
    private static let typingAskedCaption = "The phone asks for it. Sends text to sessions on this Mac"
    private static let startCaption = "Starts a session on a board target"
    private static let changeLater = "You can change this later in Settings → Mobile."

    /// The code step's texts for these captions, in order.
    private func codeStep(typing: String, start: String, footer: String = changeLater) -> [String] {
        [
            "Link \u{201C}Phone A\u{201D}?", "Check that your iPhone shows the same code", "4827",
            "What this phone may do", "It always sees this Mac's board and sessions.",
            "Chat", "Ask the AI from the phone", "Typing into sessions", typing, "Starting sessions", start,
            "Permission prompts", "Approves commands, one at a time", footer, "Refuse", "Link"
        ]
    }

    func testCodeStepCopy() throws {
        let pairing = MobilePairingModel(streamer: nil)
        let sheet = MobilePairingSheet(model: pairing) {}
        pairing.receive(PairLineFixture.sas(#","request":"r1""#))
        XCTAssertEqual(try texts(sheet), codeStep(typing: Self.typingCaption, start: "Needs typing"), "a new phone")

        pairing.receive(PairLineFixture.sas(#","request":"r2","typing_requested":true"#))
        XCTAssertEqual(try texts(sheet), codeStep(typing: Self.typingAskedCaption, start: "Needs typing"), "it asks to type")
        let rows = try sheet.inspect().findAll { (try? $0.accessibilityHint()) != nil }
        let spoken = try rows.map { [try $0.accessibilityLabel().string(), try $0.accessibilityHint().string()] }
        XCTAssertEqual(spoken, [
            ["Chat", "Ask the AI from the phone"], ["Typing into sessions", Self.typingAskedCaption],
            ["Starting sessions", "Needs typing"], ["Permission prompts", "Approves commands, one at a time"]
        ], "each switch for VoiceOver")
        pairing.setGrant(.typing, true, answering: try XCTUnwrap(pairing.question))
        XCTAssertEqual(try texts(sheet), codeStep(typing: Self.typingCaption, start: Self.startCaption), "and may")

        let saved = #"{"chat":true,"typing":true,"start_sessions":true,"permissions":false}"#
        pairing.receive(PairLineFixture.sas(#","request":"r3""#, grants: saved, linkedBefore: true))
        let footer = "Linked before: this is its saved access. " + Self.changeLater
        XCTAssertEqual(try texts(sheet), codeStep(typing: Self.typingCaption, start: Self.startCaption, footer: footer), "linked before")
    }

    /// The switches in order: chat, typing, starting sessions, permission prompts.
    private func switches(_ sheet: MobilePairingSheet) throws -> [InspectableView<ViewType.Toggle>] {
        try sheet.inspect().findAll(ViewType.Toggle.self)
    }

    func testSwitchesShowAndChangeTheChoice() async throws {
        let (pairing, session) = try await asking()
        let sheet = MobilePairingSheet(model: pairing) {}
        XCTAssertEqual(try switches(sheet).map { try $0.isOn() }, [true, false, false, false])
        XCTAssertEqual(try switches(sheet).map { $0.isDisabled() }, [false, false, true, false], "starting sessions needs typing")
        try switches(sheet)[1].tap()
        XCTAssertEqual(try switches(sheet).map { $0.isDisabled() }, [false, false, false, false])
        try switches(sheet)[2].tap()
        try switches(sheet)[3].tap()
        try switches(sheet)[0].tap()
        XCTAssertEqual(try switches(sheet).map { try $0.isOn() }, [false, true, true, true])
        XCTAssertEqual(pairing.choice, PairingGrants(chat: false, typing: true, startSessions: true, permissions: true))
        try switches(sheet)[1].tap()
        XCTAssertEqual(try switches(sheet).map { try $0.isOn() }, [false, false, false, true], "typing off takes it along")

        try sheet.inspect().find(button: "Link").tap()
        XCTAssertEqual(try switches(sheet).map { $0.isDisabled() }, [true, true, true, true], "locked")
        XCTAssertEqual(session.sent.count, 1)
    }

    /// The switches write for the question they were drawn for.
    func testASwitchDrawnBeforeANewerCodeChangesNothing() async throws {
        let (pairing, _) = try await asking()
        let sheet = MobilePairingSheet(model: pairing) {}
        let drawn = try switches(sheet)
        pairing.receive(PairLineFixture.sas(#","request":"r2""#))
        try drawn[1].tap()
        XCTAssertEqual(pairing.choice, PairingGrants(chat: true, typing: false, startSessions: false, permissions: false))
        try switches(sheet)[1].tap()
        XCTAssertEqual(pairing.choice?.typing, true, "drawn again")
    }

    /// A pairing whose stream shows the code, its answers recorded.
    private func asking() async throws -> (MobilePairingModel, FakePairStreamer.Session) {
        let streamer = FakePairStreamer()
        let pairing = MobilePairingModel(streamer: streamer, sleep: Self.stopCountdown)
        await pairing.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        session.push(PairLineFixture.sas(#","request":"r1""#))
        await untilObserved { pairing.question != nil }
        return (pairing, session)
    }

    private func buttons(_ sheet: MobilePairingSheet) throws -> [String] {
        try sheet.inspect().findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
    }

    func testTheLockedStepCanBeClosed() async throws {
        for (answer, primary) in [("Link", "Linking…"), ("Refuse", "Link")] {
            let (pairing, session) = try await asking()
            var closed = 0
            let sheet = MobilePairingSheet(model: pairing) { closed += 1 }
            XCTAssertEqual(try buttons(sheet), ["Refuse", "Link"])
            try sheet.inspect().find(button: answer).tap()
            XCTAssertEqual(session.sent.count, 1, answer)
            XCTAssertEqual(try buttons(sheet), ["Done", primary], answer)
            XCTAssertTrue(try sheet.inspect().find(button: primary).isDisabled(), answer)
            let done = try sheet.inspect().find(button: "Done")
            XCTAssertFalse(done.isDisabled(), answer)
            XCTAssertEqual(closed, 0, answer)
            try done.tap()
            XCTAssertEqual(closed, 1, answer)
        }
    }

    // MARK: - The linked step (the result)

    private static let grantNames = ["Chat", "Typing into sessions", "Starting sessions", "Permission prompts"]

    /// The box while no read after the link is in: no grant is named, Done works.
    private func assertLoading(_ pairing: MobilePairingModel, _ note: String) throws {
        let sheet = MobilePairingSheet(model: pairing) {}
        let shown = try texts(sheet)
        XCTAssertNil(pairing.linkedPhone, note)
        XCTAssertTrue(shown.contains("Loading…"), "\(note): \(shown)")
        for name in Self.grantNames + ["Only viewing the board and sessions"] {
            XCTAssertFalse(shown.contains { $0.contains(name) }, "\(note): \(shown)")
        }
        XCTAssertFalse(try sheet.inspect().find(button: "Done").isDisabled(), "\(note): Done works while loading")
    }

    func testLinkedRowMissingShowsLoading() async throws {
        var refreshes = 0
        let pairing = MobilePairingModel(streamer: nil, phoneLookup: { _, _ in nil }, onLinked: { refreshes += 1 })
        pairing.receive(sas)
        pairing.receive(linked)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        XCTAssertEqual(pairing.step, .linked(phone: "Phone A", deviceID: "AAAA0001"))
        XCTAssertEqual(refreshes, 1, "one refresh per link")
        try assertLoading(pairing, "no row")
    }

    func testFailedReadOnTheLinkedStepShowsLoading() async throws {
        let (model, pairing) = try await settings(phone(typing: true, permissions: false, startGranted: false, chat: true))
        pairing.receive(sas)
        pairing.receive(linked)
        await pairing.linkedRefresh?.value
        XCTAssertNotNil(pairing.linkedPhone, "the linked phone's row is read")

        model.present(failure: "Error: hub not answering")
        try assertLoading(pairing, "no stale row")
        withExtendedLifetime(model) {} // the sheet reads Settings weakly
    }

    func testLinkedStepShowsOnlyStoredGrants() async throws {
        let (model, pairing) = try await settings()
        pairing.receive(sas)
        pairing.setGrant(.typing, true, answering: try XCTUnwrap(pairing.question))
        pairing.markSent(.link)
        pairing.receive(linked)
        try assertLoading(pairing, "not read yet")
        await pairing.linkedRefresh?.value
        try assertLoading(pairing, "the read has no such phone")

        cli.fail(MobileHubCLI.phonesArgs, stderr: "Error: hub not answering")
        await model.load()
        try assertLoading(pairing, "the read failed")

        cli.phones(MobileHubFixture.list(phoneWith(typing: false)))
        await model.load()
        let shown = try texts(MobilePairingSheet(model: pairing) {})
        XCTAssertTrue(shown.contains("Chat"), "\(shown)")
        XCTAssertFalse(shown.contains { $0.contains("Typing into sessions") }, "sent, but not saved: \(shown)")
        withExtendedLifetime(model) {} // the sheet reads Settings weakly
    }

    func testLinkedStepResultCopy() async throws {
        let typingLine = "Typing also needs its own switch on the iPhone."
        let permissionsLine = "Permission prompts also need their own switch on the iPhone."
        let bothLine = "Typing and permission prompts also need their own switch on the iPhone."
        let cases: [(stored: String, allowed: String, line: String?)] = [
            (phone(typing: true, permissions: true, startGranted: true, chat: true),
             "Chat, Typing into sessions, Starting sessions, Permission prompts", bothLine),
            (phone(typing: false, permissions: false, startGranted: false, chat: false), "Only viewing the board and sessions", nil),
            (phone(typing: false, permissions: false, startGranted: true, chat: true), "Chat", nil),
            (phone(typing: true, permissions: false, startGranted: false, chat: false), "Typing into sessions", typingLine),
            (phone(typing: false, permissions: true, startGranted: false, chat: false), "Permission prompts", permissionsLine)
        ]
        for (stored, allowed, line) in cases {
            cli = ScriptedHubCLI()
            let facts = #","work_alerts_off":false,"last_contact_at":"2026-10-12T09:00:00Z","model":"iPhone 18 Pro"}"#
            let (model, pairing) = try await settings(String(stored.dropLast()) + facts)
            pairing.receive(sas)
            pairing.receive(linked)
            await pairing.linkedRefresh?.value
            let row = try XCTUnwrap(pairing.linkedPhone, allowed)
            XCTAssertEqual(MobilePairingResult.allowedText(row), allowed)
            let facing = [try XCTUnwrap(row.workAlertsLine?.text, allowed), try XCTUnwrap(row.inTouchLine?.text, allowed)]
            let sheet = MobilePairingSheet(model: pairing) {}
            XCTAssertEqual(
                try texts(sheet),
                ["Linked Phone A", "It shows this Mac's board and sessions now.", "Allowed", allowed]
                    + [line].compactMap { $0 } + facing + ["Change access in Settings → Mobile.", "Done"]
            )
            XCTAssertEqual(try buttons(sheet), ["Done"], "no Allow… or Revoke")
            XCTAssertTrue(try switches(sheet).isEmpty, "nothing left to choose")
            withExtendedLifetime(model) {}
        }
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
        let texts = try texts(MobilePairingSheet(model: pairing) {})
        XCTAssertFalse(texts.contains(MobileSettingsModel.loadingText), "\(texts)")
        XCTAssertTrue(texts.contains("Chat"), "the granted names: \(texts)")
        withExtendedLifetime(model) {} // the sheet reads Settings weakly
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
        let texts = try texts(MobilePairingSheet(model: pairing) {})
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
        withExtendedLifetime(model) {} // the sheet reads Settings weakly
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

    /// While the step is locked Esc still closes the sheet. ViewInspector does
    /// not read a keyboard shortcut, so this reads the source of Done in
    /// `codeButtons` alone: the waiting step's Done has the same shortcut.
    func testTheLockedStepsDoneTakesEsc() throws {
        let file = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/Views/Settings/MobileLinkSheet.swift")
        let text = try String(contentsOf: file, encoding: .utf8)
        let start = try XCTUnwrap(text.range(of: "private var codeButtons: some View {"))
        let end = try XCTUnwrap(text.range(of: "\n    }\n", range: start.upperBound..<text.endIndex))
        let codeButtons = text[start.upperBound..<end.lowerBound]
        let locked = try XCTUnwrap(codeButtons.range(of: "if model.isLocked {"))
        let unlocked = try XCTUnwrap(codeButtons.range(of: "} else {", range: locked.upperBound..<codeButtons.endIndex))
        let done = codeButtons[locked.upperBound..<unlocked.lowerBound]
        XCTAssertTrue(done.contains("Button(Copy.doneTitle, action: onDone)"), "Done closes the locked step")
        XCTAssertTrue(done.contains(".keyboardShortcut(.cancelAction)"), "Esc is Done on the locked step")
    }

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
}
