import AppKit
import DesignKit
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Settings → On This Mac Only → When the local model is unavailable: ticked
/// data may leave this Mac only after the owner allowed it, and the screen says
/// so for as long as it may.
@MainActor
final class LocalOnlyUnavailableTests: XCTestCase {
    private typealias Copy = LocalOnlyCopy
    private let cli = LocalOnlyCLI()
    private let stage = LocalModelSetupStage()

    override func tearDown() async throws { stage.end() }

    private let saved = #"{"saved":true,"needs_confirmation":false,"waiting":0}"#
    private static let orange = "Ticked data can leave this Mac: raw text from Slack and Email goes to Claude or Codex "
        + "when the local model has been missing for 30 minutes."
    private static let otherProvider = "Sending needs Claude or Codex as your AI provider."

    /// What the CLI's `status` says, with sending possible.
    private struct Status {
        var choice = "wait"
        var enabled = true
        var sources = ["slack", "email"]
        var state = "ready"
        var allowed = true
        var cloudAllowed = true
        var capable = true
        var host = false
        var sentWeek = "0"

        var json: String {
            let list = sources.map { "\"\($0)\"" }.joined(separator: ",")
            return """
            {"state":"\(state)","text":"Ready","skipped_week":0,"models":["qwen:latest"],"enabled":\(enabled),"sources":[\(list)],
             "model":"qwen:latest","server":"http://localhost:11434","on_battery":false,"allowed":\(allowed),"when_unavailable":"\(choice)",
             "cloud_allowed":\(cloudAllowed),"cloud_capable":\(capable),"host_waits":\(host),"cloud_from":"","sending":false,
             "sent_week":\(sentWeek)}
            """
        }
    }

    private func opened(_ status: Status) async -> LocalOnlySettingsModel {
        cli.answer("status", status.json)
        let cli = cli
        let model = LocalOnlySettingsModel(makeRunner: { cli }, configPath: { "/c.yaml" })
        await model.opened()
        return model
    }

    private func form(_ model: LocalOnlySettingsModel) throws -> InspectableView<ViewType.ClassifiedView> {
        try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect()
    }

    private func menu(_ model: LocalOnlySettingsModel) throws -> InspectableView<ViewType.Picker> {
        try form(model).find(ViewType.Picker.self) { try $0.labelView().text().string() == Copy.whenUnavailable }
    }

    private func choice(_ model: LocalOnlySettingsModel) throws -> LocalOnlyUnavailable {
        try menu(model).selectedValue(LocalOnlyUnavailable.self)
    }

    private func shows(_ text: String, _ model: LocalOnlySettingsModel) throws -> Bool {
        (try? form(model).find(text: text)) != nil
    }

    private func sheet(_ model: LocalOnlySettingsModel) throws -> LocalSendingQuestionSheet {
        LocalSendingQuestionSheet(model: model, question: try XCTUnwrap(model.sendingQuestion, "nothing is asked"))
    }

    /// Chooses **Send to Claude or Codex** in the menu.
    private func ask(_ model: LocalOnlySettingsModel, line: UInt = #line) async throws {
        try menu(model).select(value: LocalOnlyUnavailable.cloud)
        let isAsked = await settles(turns: 1_000) { model.sendingQuestion != nil }
        XCTAssertTrue(isAsked, "the question comes", line: line)
    }

    private func isSaved(_ model: LocalOnlySettingsModel, sets: Int, line: UInt = #line) async {
        let isDone = await settles { cli.sets.count == sets && !model.isSaving }
        XCTAssertTrue(isDone, "saved and read back", line: line)
    }

    // MARK: The question

    func testAllowSendingAsksFirst() async throws {
        let model = await opened(Status())
        XCTAssertEqual(try choice(model), .wait)
        try await ask(model)
        XCTAssertEqual(cli.sets, [], "nothing before the answer")
        XCTAssertEqual(try choice(model), .wait, "the menu shows what is saved")
        let shown = try sheet(model).inspect().findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertEqual(shown.filter { !$0.isEmpty }, [
            "Let ticked data leave this Mac?",
            "When the local server or model has been missing for 30 minutes, Watchtower will send raw text from Slack and Email "
                + "to Claude or Codex. Work that is already waiting goes too.",
            "What was sent can't be taken back.", "Allow Sending", "Keep Waiting"
        ])

        cli.answer("set", saved)
        cli.answer("status", Status(choice: "cloud").json)
        try sheet(model).inspect().find(button: "Allow Sending").tap()
        await isSaved(model, sets: 1)
        XCTAssertEqual(cli.sets, [["--when-unavailable=cloud"]])
        XCTAssertNil(model.sendingQuestion)
        XCTAssertEqual(try choice(model), .cloud)
        XCTAssertTrue(try shows(Self.orange, model))
    }

    /// The button, Return, Escape, and Settings closed under the question.
    func testKeepWaitingSavesNothing() async throws {
        let answers: [(String, (LocalOnlySettingsModel) throws -> Void)] = [
            ("Keep Waiting", { try self.sheet($0).inspect().find(button: "Keep Waiting").tap() }),
            ("Return", { try self.press("\r", keyCode: 36, on: try self.sheet($0)) }),
            ("Escape", { try self.press("\u{1b}", keyCode: 53, on: try self.sheet($0)) }),
            ("Settings closed", { $0.closed() })
        ]
        for (name, answer) in answers {
            let model = await opened(Status())
            try await ask(model)
            let reads = cli.calls.count
            try answer(model)
            let isGone = await settles(turns: 1_000) { model.sendingQuestion == nil }
            XCTAssertTrue(isGone, name)
            _ = await settles(turns: 1_000) { cli.calls.count > reads }
            XCTAssertEqual(cli.sets, [], name)
            XCTAssertEqual(try choice(model), .wait, name)
        }
    }

    /// In a window that is never ordered in.
    private func press(_ key: String, keyCode: UInt16, on view: some View) throws {
        let host = NSHostingView(rootView: view)
        host.frame = NSRect(origin: .zero, size: host.fittingSize)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        let event = try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window.windowNumber, context: nil,
            characters: key, charactersIgnoringModifiers: key, isARepeat: false, keyCode: keyCode
        ))
        XCTAssertTrue(window.performKeyEquivalent(with: event), "nothing takes the key")
    }

    /// What the question says is what would leave now, and it goes when nothing can.
    func testTheQuestionFollowsTheState() async throws {
        let model = await opened(Status())
        try await ask(model)
        cli.answer("status", Status(sources: ["meetings"]).json)
        await model.refresh()
        XCTAssertEqual(model.sendingQuestion?.text.contains("raw text from Meetings to Claude"), true)

        cli.answer("status", Status(capable: false).json)
        await model.refresh()
        XCTAssertNil(model.sendingQuestion)
        await model.allowSending()
        XCTAssertEqual(cli.sets, [], "an answer that comes too late")
    }

    func testAllowSendingWaitsForAnotherSave() async throws {
        let model = await opened(Status())
        try await ask(model)
        cli.answer("set", saved)
        cli.hold("set")
        let other = Task { await model.change(.onBattery(true)) }
        _ = await settles { model.isSaving }
        XCTAssertTrue(try sheet(model).inspect().find(button: "Allow Sending").isDisabled())
        XCTAssertFalse(try sheet(model).inspect().find(button: "Keep Waiting").isDisabled())
        cli.release("set")
        await other.value
        XCTAssertFalse(try sheet(model).inspect().find(button: "Allow Sending").isDisabled())
    }

    func testWaitSavesAtOnce() async throws {
        let model = await opened(Status(choice: "cloud"))
        XCTAssertEqual(try choice(model), .cloud)
        // An address still being typed holds up nothing that stops the sending.
        model.serverDraft = "http://127.0.0.1:2"
        cli.answer("set", saved)
        cli.answer("status", Status().json)
        try menu(model).select(value: LocalOnlyUnavailable.wait)
        await isSaved(model, sets: 1)
        XCTAssertNil(model.sendingQuestion)
        XCTAssertEqual(cli.sets, [["--when-unavailable=wait"]])
        XCTAssertEqual(try choice(model), .wait)
        XCTAssertFalse(try shows(Self.orange, model))
    }

    func testRefusedChoiceStaysOnWait() async throws {
        let model = await opened(Status())
        try await ask(model)
        cli.fail("set", stderr: "Error: Managed by your organization\n")
        try sheet(model).inspect().find(button: "Allow Sending").tap()
        await isSaved(model, sets: 1)
        XCTAssertEqual(try choice(model), .wait)
        XCTAssertFalse(try shows(Self.orange, model))
        XCTAssertTrue(try shows("Managed by your organization", model))
    }

    // MARK: Locks

    func testMenuLocks() async throws {
        let free = await opened(Status(choice: "cloud"))
        XCTAssertFalse(try menu(free).isDisabled())
        XCTAssertNil(free.status?.sendingLock)

        // The choice is kept and shown, but means nothing now.
        for status in [Status(choice: "cloud", enabled: false), Status(choice: "cloud", sources: [], state: "no_source")] {
            let model = await opened(status)
            XCTAssertTrue(try menu(model).isDisabled())
            XCTAssertEqual(try choice(model), .cloud)
            XCTAssertNil(model.status?.sendingLine)
            XCTAssertNil(model.status?.sendingLock)
        }
        // The managed key, or a policy that forbids Claude and Codex.
        let forbidden = await opened(Status(choice: "cloud", cloudAllowed: false))
        XCTAssertTrue(try menu(forbidden).isDisabled())
        XCTAssertEqual(try choice(forbidden), .wait)
        XCTAssertTrue(try shows("Managed by your organization", forbidden))
        XCTAssertNil(forbidden.status?.sendingLine)
        XCTAssertFalse(try form(forbidden).find(button: "Test").isDisabled(), "only this row is locked")

        await forbidden.choose(.cloud)
        XCTAssertNil(forbidden.sendingQuestion)
        XCTAssertEqual(cli.sets, [])
    }

    /// An always-on host always waits; no text says so yet.
    func testAnAlwaysOnHostIsLockedOnWait() async throws {
        let model = await opened(Status(choice: "cloud", capable: false, host: true))
        XCTAssertTrue(try menu(model).isDisabled())
        XCTAssertEqual(try choice(model), .wait)
        XCTAssertNil(model.status?.sendingLine)
        XCTAssertNil(model.status?.sendingLock)
    }

    /// An older CLI sends none of the fields, a newer one may send a word
    /// this app does not know.
    func testWhatIsNotKnownWaits() async throws {
        let model = await opened(Status(choice: "sometimes"))
        XCTAssertEqual(try choice(model), .wait)
        cli.answer("status", """
        {"state":"ready","text":"Ready","skipped_week":0,"models":[],"enabled":true,"sources":["slack"],"model":"m","server":"",
         "on_battery":false,"allowed":true}
        """)
        await model.refresh()
        XCTAssertEqual(model.status?.text, "Ready")
        XCTAssertTrue(try menu(model).isDisabled())
        XCTAssertEqual(try choice(model), .wait)
        XCTAssertNil(model.status?.sendingLock)
    }

    /// Damaged settings are repaired by any change, unless local AI is forbidden.
    func testDamagedSettings() async throws {
        let model = await opened(Status(state: "settings_unread"))
        try await ask(model)
        cli.answer("set", saved)
        await model.allowSending()
        XCTAssertEqual(cli.sets, [["--enabled=true", "--when-unavailable=cloud"]])
        let forbidden = await opened(Status(state: "settings_unread", allowed: false))
        XCTAssertTrue(try menu(forbidden).isDisabled())
    }

    // MARK: Another provider

    func testAnotherProvider() async throws {
        let model = await opened(Status(choice: "cloud", capable: false))
        XCTAssertTrue(try menu(model).isDisabled())
        XCTAssertEqual(try choice(model), .wait)
        XCTAssertTrue(try shows(Self.otherProvider, model))
        XCTAssertFalse(try shows(Self.orange, model))
        await model.choose(.cloud)
        await model.allowSending()
        XCTAssertNil(model.sendingQuestion)
        XCTAssertEqual(cli.sets, [])

        let both = await opened(Status(choice: "cloud", cloudAllowed: false, capable: false))
        XCTAssertTrue(try shows("Managed by your organization", both))
        XCTAssertFalse(try shows(Self.otherProvider, both), "only the organization's line")
        XCTAssertFalse(try shows(Self.orange, both))
    }

    /// The provider form is saved around the section, which reads again at once.
    func testASavedProviderIsReadAgain() async throws {
        let file = FileManager.default.temporaryDirectory.appendingPathComponent("unavailable-\(UUID().uuidString).yaml")
        try "ai:\n  provider: ollama\n".write(to: file, atomically: true, encoding: .utf8)
        defer { try? FileManager.default.removeItem(at: file) }
        let state = AppState.isolated()
        state.sharedConfig = ConfigService(configPath: file.path)
        let model = await opened(Status(choice: "cloud", capable: false))
        state.localOnlySettings = model
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 560, height: 500), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let host = NSHostingView(rootView: LocalOnlySettingsSection().environment(state))
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        _ = await settles(turns: 1_000) { false } // its first reads end
        XCTAssertNil(model.status?.sendingLine)

        cli.answer("status", Status(choice: "cloud").json)
        state.sharedConfig.aiProvider = "claude"
        _ = await settles(turns: 1_000) { model.status?.sendingLine != nil }
        XCTAssertNil(model.status?.sendingLine, "not before it is saved")
        try state.sharedConfig.save()
        let isRead = await settles {
            host.layoutSubtreeIfNeeded()
            return model.status?.sendingLine == Self.orange
        }
        XCTAssertTrue(isRead)
        XCTAssertEqual(try choice(model), .cloud)
        XCTAssertFalse(try menu(model).isDisabled())
        XCTAssertNil(model.sendingQuestion, "the choice acts again without a question")
        XCTAssertEqual(cli.sets, [])
        XCTAssertFalse(state.sharedConfig.hasUnsavedEdits)
        XCTAssertFalse(window.isVisible)
    }

    /// The provider is saved while a change is read back: that answer may be
    /// older than the save.
    func testAReadAskedForDuringASaveIsMade() async throws {
        let model = await opened(Status(choice: "cloud", capable: false))
        cli.answer("set", saved)
        cli.answer("status", Status(choice: "cloud", capable: false).json, Status(choice: "cloud").json)
        cli.hold("status")
        let change = Task { await model.change(.onBattery(true)) }
        await cli.untilCalled("status", times: 2)
        await model.refresh()
        cli.release("status")
        await change.value
        XCTAssertEqual(model.status?.sendingLine, Self.orange)
    }

    // MARK: Lines

    func testOrangeLineNamesTheTickedSources() async throws {
        for (sources, names) in [(["email"], "Email"), (["slack", "email"], "Slack and Email"),
                                 (["slack", "email", "meetings"], "Slack, Email and Meetings")] {
            let model = await opened(Status(choice: "cloud", sources: sources))
            let line = "Ticked data can leave this Mac: raw text from \(names) goes to Claude or Codex "
                + "when the local model has been missing for 30 minutes."
            XCTAssertEqual(model.status?.sendingLine, line)
            XCTAssertTrue(try shows(line, model))
        }
        let waits = await opened(Status())
        XCTAssertNil(waits.status?.sendingLine)
    }

    /// Sending may go on while the state can't be read, so the line stays
    /// beside the error until a state is read again.
    func testTheOrangeLineOutlivesAFailedRead() async throws {
        let model = await opened(Status(choice: "cloud"))
        cli.fail("status", stderr: "Error: the file is busy")
        for _ in 1...2 {
            await model.refresh()
            XCTAssertNil(model.status)
            XCTAssertTrue(try shows(Self.orange, model))
            XCTAssertTrue(try shows("the file is busy", model))
        }
        cli.answer("status", Status().json)
        await model.refresh()
        XCTAssertFalse(try shows(Self.orange, model), "a read state decides again")

        cli.fail("status", stderr: "Error: the file is busy")
        await model.refresh()
        XCTAssertTrue(try shows("the file is busy", model))
        XCTAssertFalse(try shows(Self.orange, model), "the last state had no line")
    }

    /// Beside the error the line never says less than what was last saved.
    func testTheOrangeLineCountsWhatWasSavedBeforeAFailedRead() async throws {
        let three = Self.orange.replacingOccurrences(of: "Slack and Email", with: "Slack, Email and Meetings")
        typealias Act = (LocalOnlySettingsModel) async throws -> Void
        let allow: Act = {
            try await self.ask($0)
            await $0.allowSending()
        }
        let tick: Act = { await $0.change(.source("meetings", true)) }
        let damaged = Status(choice: "cloud", state: "settings_unread")
        let cases: [(name: String, from: Status, act: Act, line: String?)] = [
            ("sending allowed", Status(), allow, Self.orange),
            ("another source", Status(choice: "cloud"), tick, three),
            ("another source in damaged settings", damaged, tick, three),
            ("another source while work waits", Status(), tick, nil),
            ("the switch", Status(choice: "cloud", enabled: false), { await $0.change(.enabled(true)) }, Self.orange),
            ("Wait", Status(choice: "cloud"), { await $0.choose(.wait) }, Self.orange),
            ("a refused save", Status(), allow, nil)
        ]
        for (name, from, act, line) in cases {
            let model = await opened(from)
            let sets = cli.sets.count
            if name == "a refused save" { cli.fail("set", stderr: "Error: not saved") } else { cli.answer("set", saved) }
            cli.fail("status", stderr: "Error: the file is busy")
            try await act(model)
            XCTAssertEqual(cli.sets.count, sets + 1, name)
            XCTAssertNil(model.status, name)
            XCTAssertEqual(model.keptSendingLine, line, name)
            if let line { XCTAssertTrue(try shows(line, model), name) }
        }
    }

    /// A read that fails while the change is being saved takes the state away,
    /// not what was known when the owner allowed the sending.
    func testAReadThatFailsDuringTheSaveLosesNoLine() async throws {
        let model = await opened(Status())
        try await ask(model)
        cli.answer("set", saved)
        cli.fail("status", stderr: "Error: the file is busy")
        cli.hold("status")
        cli.hold("set")
        let read = Task { await model.refresh() }
        await cli.untilCalled("status", times: 2)
        let save = Task { await model.allowSending() }
        await cli.untilCalled("set")
        cli.release("status")
        await read.value
        XCTAssertNil(model.status)
        cli.release("set")
        await save.value
        XCTAssertEqual(model.keptSendingLine, Self.orange)
    }

    func testSentLine() async throws {
        for (week, line) in [("0", nil), ("1", "1 item sent to Claude or Codex this week"),
                             ("14", "14 items sent to Claude or Codex this week"), ("null", nil)] as [(String, String?)] {
            for enabled in [true, false] {
                let model = await opened(Status(enabled: enabled, sentWeek: week))
                XCTAssertEqual(model.status?.sentLine, line, "\(week), the switch \(enabled)")
                XCTAssertEqual((try? form(model).find(button: "Show")) != nil, line != nil)
                if let line { XCTAssertTrue(try shows(line, model)) }
            }
        }
    }

    func testShowOpensTheListAndClosingSettingsClosesIt() async throws {
        let model = await opened(Status(sentWeek: "2"))
        try form(model).find(button: "Show").tap()
        let list = try XCTUnwrap(model.sentList)
        cli.answer("sent", #"{"items":[]}"#)
        await list.load()
        XCTAssertEqual(cli.calls.last, ["--config", "/c.yaml", "ai", "local", "sent", "--json"])
        XCTAssertEqual(list.items, [])
        model.closed()
        XCTAssertNil(model.sentList)
    }
}
