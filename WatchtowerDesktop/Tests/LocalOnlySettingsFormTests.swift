import DesignKit
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Settings → On This Mac Only as the owner presses it: each control writes its
/// own change, and waiting work goes to the cloud only after Turn Off.
@MainActor
final class LocalOnlySettingsFormTests: XCTestCase {
    private let cli = LocalOnlyCLI()
    private let stage = LocalModelSetupStage()

    override func tearDown() async throws { stage.end() }

    private func status(enabled: Bool = true, sources: [String] = ["slack"], onBattery: Bool = false, extra: String = "") -> String {
        let list = sources.map { "\"\($0)\"" }.joined(separator: ",")
        return """
        {"state":"\(enabled ? "ready" : "off")","text":"\(enabled ? "Ready" : "")","skipped_week":0,"models":["qwen:latest"],
         "enabled":\(enabled),"sources":[\(list)],"model":"qwen:latest","server":"http://localhost:11434","on_battery":\(onBattery),
         "allowed":true\(extra)}
        """
    }

    private let saved = #"{"saved":true,"needs_confirmation":false,"waiting":0}"#
    private let asks = #"{"saved":false,"needs_confirmation":true,"waiting":2}"#

    private func openedModel() async -> LocalOnlySettingsModel {
        let cli = cli
        let model = LocalOnlySettingsModel(makeRunner: { cli }, configPath: { "/c.yaml" })
        await model.opened()
        return model
    }

    private enum Control: Int { case main, slack, email, meetings, battery }

    private func toggle(_ control: Control, _ model: LocalOnlySettingsModel) throws -> InspectableView<ViewType.Toggle> {
        let toggles = try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().findAll(ViewType.Toggle.self)
        XCTAssertEqual(toggles.count, 5)
        XCTAssertEqual(try toggles[1...3].map { try $0.labelView().text().string() }, ["Slack", "Email", "Meetings"])
        return try XCTUnwrap(toggles.dropFirst(control.rawValue).first)
    }

    /// Presses the control and waits for the change to be written and read back.
    private func press(_ control: Control, _ model: LocalOnlySettingsModel) async throws {
        let reads = cli.calls.filter { $0[4] == "status" }.count
        try toggle(control, model).tap()
        await settled(model, reads: reads + 1)
    }

    /// The read back was asked for; its answer arrives within a few turns.
    private func settled(_ model: LocalOnlySettingsModel, reads: Int) async {
        await cli.untilCalled("status", times: reads)
        var turns = 0
        while model.isSaving || model.isTesting {
            turns += 1
            guard turns < 5_000 else { return XCTFail("the change or the test did not end") }
            try? await Task.sleep(for: .milliseconds(1))
        }
    }

    private func dialog(_ model: LocalOnlySettingsModel) throws -> InspectableView<ViewType.ConfirmationDialog> {
        try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find { (try? $0.confirmationDialog()) != nil }.confirmationDialog()
    }

    func testEachTickWritesItsOwnSource() async throws {
        for (control, id) in [(Control.slack, "slack"), (.email, "email"), (.meetings, "meetings")] {
            cli.answer("set", saved)
            cli.answer("status", status(sources: []), status(sources: [id]), status(sources: []))
            let model = await openedModel()
            let before = cli.sets.count
            XCTAssertFalse(try toggle(control, model).isOn(), id)
            try await press(control, model)
            XCTAssertTrue(try toggle(control, model).isOn(), id)
            try await press(control, model)
            XCTAssertFalse(try toggle(control, model).isOn(), id)
            XCTAssertEqual(Array(cli.sets.dropFirst(before)), [["--add-source", id], ["--remove-source", id]])
        }
    }

    func testWithTheSwitchOffTheBatteryCanBeSetAndTheSourcesCannot() async throws {
        cli.answer("set", saved)
        cli.answer("status", status(enabled: false, sources: []), status(enabled: false, sources: [], onBattery: true))
        let model = await openedModel()
        for source in [Control.slack, .email, .meetings] { XCTAssertTrue(try toggle(source, model).isDisabled(), "\(source)") }
        XCTAssertFalse(try toggle(.battery, model).isDisabled())
        try await press(.battery, model)
        XCTAssertTrue(try toggle(.battery, model).isOn())
        XCTAssertFalse(try toggle(.main, model).isOn())
        XCTAssertEqual(cli.sets, [["--on-battery=true"]])
    }

    func testTurnOffIsAskedAndWritesWhatWasAsked() async throws {
        cli.answer("set", asks, saved)
        cli.answer("status", status(), status(), status(enabled: false))
        let model = await openedModel()
        XCTAssertThrowsError(try dialog(model), "nothing is asked yet")
        try await press(.main, model)
        let asked = try dialog(model)
        XCTAssertEqual(try asked.title().string(), "Waiting work will go to Claude or Codex.")
        XCTAssertNoThrow(try asked.actions().find(button: "Cancel"))
        XCTAssertTrue(try toggle(.main, model).isOn(), "nothing was written")

        try asked.actions().find(button: "Turn Off").tap()
        await settled(model, reads: 3)
        XCTAssertEqual(cli.sets, [["--enabled=false"], ["--enabled=false", "--confirm-waiting", "2"]])
        XCTAssertFalse(try toggle(.main, model).isOn())
        XCTAssertThrowsError(try dialog(model))
    }

    func testDismissingTheQuestionWritesNothing() async throws {
        cli.answer("set", asks)
        cli.answer("status", status())
        let model = await openedModel()
        try await press(.slack, model)
        try dialog(model).dismiss()
        XCTAssertThrowsError(try dialog(model))
        XCTAssertEqual(cli.sets, [["--remove-source", "slack"]])
        XCTAssertTrue(try toggle(.slack, model).isOn())
    }

    func testClosingDropsTheQuestionAndTheTypedServer() async throws {
        cli.answer("set", asks)
        cli.answer("status", status())
        let model = await openedModel()
        try await press(.main, model)
        XCTAssertNoThrow(try dialog(model))
        let field = { try LocalOnlySettingsForm(model: model, setup: self.stage.setup).inspect().find(ViewType.TextField.self) }
        try field().setInput("http://192.0.2.1:1")
        XCTAssertEqual(model.serverDraft, "http://192.0.2.1:1")

        model.closed()
        XCTAssertThrowsError(try dialog(model))
        XCTAssertEqual(try field().input(), "http://localhost:11434", "the saved address")
        XCTAssertEqual(cli.sets, [["--enabled=false"]], "closing writes nothing")
    }

    func testTheMainSwitchGoesOn() async throws {
        cli.answer("set", saved)
        cli.answer("status", status(enabled: false, sources: []), status(sources: []))
        let model = await openedModel()
        try await press(.main, model)
        XCTAssertEqual(cli.sets, [["--enabled=true"]])
        XCTAssertTrue(try toggle(.main, model).isOn())
    }

    func testChoosingAModelAndSubmittingAServerWriteThem() async throws {
        cli.answer("set", saved)
        cli.answer("status", status())
        let model = await openedModel()
        try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(ViewType.Picker.self).select(value: "other:latest")
        await settled(model, reads: 2)

        let field = try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(ViewType.TextField.self)
        try field.setInput("http://127.0.0.1:2")
        try field.callOnSubmit()
        await settled(model, reads: 3)
        XCTAssertEqual(cli.sets, [["--model=other:latest"], ["--server=http://127.0.0.1:2"]])
        XCTAssertNil(model.serverDraft)
    }

    func testTheTestButtonRunsATestAndShowsWhyItFailed() async throws {
        cli.answer("status", status())
        cli.answer("test", #"{"ok":false,"text":"Local server isn't running"}"#)
        let model = await openedModel()
        try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(button: "Test").tap()
        await settled(model, reads: 2)
        XCTAssertEqual(cli.modelOrigins, [.owner])
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(text: "Local server isn't running"))
    }

    /// Green only when nothing waits; off is plain unless config.yaml is broken,
    /// which only the CLI's field says.
    func testTheStateLinesTone() async throws {
        let ready = LocalOnlyStatus(state: "ready", text: "Ready")
        var waiting = ready
        waiting.waitingText = "work has been waiting since 14:20"
        var blank = ready
        blank.waitingText = ""
        let off = LocalOnlyStatus(state: "off", text: "", enabled: false)
        let down = LocalOnlyStatus(state: "server_down", text: "")
        XCTAssertEqual([ready, blank, waiting, down, off].map(LocalOnlySettingsForm.statusColor),
                       [Tone.success, Tone.success, Tone.warning, Tone.warning, .secondary])

        let broken = "Watchtower's settings can't be read. Open config.yaml and correct it."
        for (line, extra, tone) in [
            ("Local server isn't running", #","file_broken":false"#, Color.secondary),
            (broken, #","file_broken":true"#, Tone.warning),
            (broken, "", .secondary) // an older CLI: the text decides nothing
        ] {
            cli.answer("status", status(enabled: false, extra: extra)
                .replacingOccurrences(of: #""text":"""#, with: "\"text\":\"\(line)\""))
            let model = await openedModel()
            XCTAssertNoThrow(try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(text: line))
            XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), tone, line + extra)
        }
    }

    // MARK: The Local model row

    private func rowStatus(models: String, model: String = "", text: String = "", extra: String = "") -> String {
        """
        {"state":"off","text":"\(text)","skipped_week":0,"models":\(models),"enabled":false,"sources":[],"model":"\(model)",
         "server":"","on_battery":false,"allowed":true,"model_names":\(LocalModelSetupStage.names)\(extra)}
        """
    }

    private func form(_ model: LocalOnlySettingsModel) throws -> InspectableView<ViewType.ClassifiedView> {
        try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect()
    }

    /// Each state of the row with the window open and closed, and Show opens
    /// the same screen again. The status line below stays the CLI's.
    func testRowStates() async throws {
        let setUp = "Set up a local model to turn this on"
        let rows: [(LocalModelSetupStage.State, String, Bool)] = [
            (.downloading, "Downloading · 43%", true), (.stopped, "Download stopped", false), (.offline, "Download stopped", false),
            (.failed, "Download failed", false), (.cancelFailed, "Download not cancelled", false), (.testing, "Testing…", true),
            (.timedOut, "Test failed", false), (.saveFailed, "Couldn't save this setting.", false)
        ]
        for (state, text, isWorking) in rows {
            let stage = LocalModelSetupStage()
            cli.answer("status", rowStatus(models: "[]", text: setUp))
            let form = LocalOnlySettingsForm(model: await openedModel(), setup: stage.setup)
            await stage.reach(state)
            let step = stage.setup.step
            for isOpen in [true, false] {
                if !isOpen { stage.setup.sheetClosed() }
                XCTAssertNoThrow(try form.inspect().find(text: setUp), "\(state)")
                XCTAssertThrowsError(try form.inspect().find(button: "Set Up Local Model…"), "\(state)")
                let row = try form.inspect().find(button: "Show").find(ViewType.HStack.self, relation: .parent)
                XCTAssertNoThrow(try row.find(text: text), "\(state), open: \(isOpen)")
                XCTAssertNil(try? row.find(text: text).accessibilityValue(), "VoiceOver reads the text itself, \(state)")
                XCTAssertEqual(row.findAll(ViewType.ProgressView.self).count, isWorking ? 1 : 0, "\(state)")
            }
            try form.inspect().find(button: "Show").tap()
            let isOpen = await settles { stage.setup.isOpen }
            XCTAssertTrue(isOpen, "\(state)")
            XCTAssertEqual(stage.setup.step, step, "\(state)")
            stage.end()
        }
    }

    func testSetUpIsAloneUntilThereIsAModel() async throws {
        cli.answer("status", rowStatus(models: "[]"))
        let model = await openedModel()
        let menus = try form(model).findAll(ViewType.Picker.self).map { try $0.labelView().text().string() }
        XCTAssertEqual(menus, [LocalOnlyCopy.whenUnavailable], "no model menu")
        try form(model).find(button: "Set Up Local Model…").tap()
        await opens()

        for (models, chosen) in [(#"["qwen:latest"]"#, ""), ("[]", "gone:latest")] {
            stage.setup.sheetClosed()
            cli.answer("status", rowStatus(models: models, model: chosen))
            let model = await openedModel()
            XCTAssertNoThrow(try form(model).find(ViewType.Picker.self))
            XCTAssertThrowsError(try form(model).find(button: "Set Up Local Model…"))
            try form(model).find(button: "Set Up…").tap()
            await opens()
        }
        XCTAssertEqual(cli.sets, [], "nothing was typed")
    }

    private func opens(line: UInt = #line) async {
        let isOpen = await settles { stage.setup.isOpen }
        XCTAssertTrue(isOpen, "the window opens", line: line)
    }

    /// "Another program answers" sends the owner to the address field: what
    /// is typed there counts, also when Set Up is pressed next.
    func testSetUpSavesTheTypedAddressFirst() async throws {
        for (models, title) in [("[]", "Set Up Local Model…"), (#"["qwen:latest"]"#, "Set Up…")] {
            let before = cli.sets.count
            cli.answer("set", saved)
            cli.answer("status", rowStatus(models: models))
            let model = await openedModel()
            model.serverDraft = "http://127.0.0.1:2"
            cli.hold("set")
            try form(model).find(button: title).tap()
            _ = await settles { cli.sets.count > before }
            XCTAssertFalse(stage.setup.isOpen, "not before the address is saved")
            cli.release("set")
            await opens()
            XCTAssertEqual(Array(cli.sets.dropFirst(before)), [["--server=http://127.0.0.1:2"]])
            stage.setup.sheetClosed()
        }
    }

    func testARefusedAddressOpensNothing() async throws {
        let reason = "The server http://192.0.2.1:1 isn't on this Mac, so it can't be used while data must stay here"
        cli.refuseServer(reason)
        cli.answer("status", rowStatus(models: "[]"))
        let model = await openedModel()
        model.serverDraft = "http://192.0.2.1:1"
        try form(model).find(button: "Set Up Local Model…").tap()
        let isRefused = await settles { model.errorLine == reason && !model.isSaving }
        XCTAssertTrue(isRefused, "the address was tried")
        let isOpen = await settles(turns: 1_000) { stage.setup.isOpen }
        XCTAssertFalse(isOpen)
        XCTAssertNoThrow(try form(model).find(text: reason))
        XCTAssertEqual(try form(model).find(ViewType.TextField.self).input(), "http://192.0.2.1:1")
    }

    /// An emptied field means the default address.
    func testSetUpSavesAnEmptiedAddress() async throws {
        let empty = rowStatus(models: "[]")
        cli.answer("set", saved)
        cli.answer("status", empty.replacingOccurrences(of: #""server":"""#, with: #""server":"http://localhost:11434""#))
        let model = await openedModel()
        model.serverDraft = ""
        cli.answer("status", empty)
        try form(model).find(button: "Set Up Local Model…").tap()
        await opens()
        XCTAssertEqual(cli.sets, [["--server="]])
    }

    /// Show too, but it opens after a refusal as well: what runs must stay in
    /// reach.
    func testShowSavesTheTypedAddressAndAlwaysOpens() async throws {
        await stage.reach(.downloading)
        stage.setup.sheetClosed()
        cli.answer("set", saved)
        cli.answer("status", rowStatus(models: "[]"))
        let model = await openedModel()
        model.serverDraft = "http://127.0.0.1:2"
        cli.hold("set")
        try form(model).find(button: "Show").tap()
        _ = await settles(turns: 1_000) { !cli.sets.isEmpty }
        XCTAssertFalse(stage.setup.isOpen, "not before the address is saved")
        cli.release("set")
        await opens()
        XCTAssertEqual(cli.sets, [["--server=http://127.0.0.1:2"]])

        stage.setup.sheetClosed()
        let reason = "The server http://192.0.2.1:1 isn't on this Mac, so it can't be used while data must stay here"
        cli.refuseServer(reason)
        model.serverDraft = "http://192.0.2.1:1"
        try form(model).find(button: "Show").tap()
        await opens()
        XCTAssertNoThrow(try form(model).find(text: reason))
        XCTAssertEqual(try form(model).find(ViewType.TextField.self).input(), "http://192.0.2.1:1")
    }

    /// A second press during the save would open the window at once, and the
    /// first one again after the owner closed it.
    func testShowWaitsForTheAddressBeingSaved() async throws {
        await stage.reach(.downloading)
        stage.setup.sheetClosed()
        cli.answer("set", saved)
        cli.answer("status", rowStatus(models: "[]"))
        let model = await openedModel()
        XCTAssertFalse(try form(model).find(button: "Show").isDisabled())
        model.serverDraft = "http://127.0.0.1:2"
        cli.hold("set")
        try form(model).find(button: "Show").tap()
        _ = await settles { !cli.sets.isEmpty }
        XCTAssertTrue(try form(model).find(button: "Show").isDisabled())
        cli.release("set")
        await opens()
        XCTAssertFalse(try form(model).find(button: "Show").isDisabled())
    }

    /// Settings closed while the address was being saved: no window later.
    func testShowOpensNothingOnceSettingsIsClosed() async throws {
        await stage.reach(.downloading)
        stage.setup.sheetClosed()
        cli.answer("set", saved)
        cli.answer("status", rowStatus(models: "[]"))
        let model = await openedModel()
        model.serverDraft = "http://127.0.0.1:2"
        cli.hold("set")
        try form(model).find(button: "Show").tap()
        _ = await settles(turns: 1_000) { !cli.sets.isEmpty }
        model.closed()
        cli.release("set")
        let isOpen = await settles(turns: 1_000) { stage.setup.isOpen }
        XCTAssertFalse(isOpen)
    }

    // MARK: The window over Settings

    /// In a window that is never ordered in; SwiftUI presents nothing over it.
    private func hosted(_ view: some View) -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 560, height: 400), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: view)
        window.contentView?.layoutSubtreeIfNeeded()
        return window
    }

    func testTheSheetFollowsTheSetup() async throws {
        cli.answer("status", rowStatus(models: "[]"))
        let isSettingUp = LocalOnlySettingsForm(model: await openedModel(), setup: stage.setup).isSettingUp
        XCTAssertFalse(isSettingUp.wrappedValue)
        await stage.reach(.downloading)
        XCTAssertTrue(isSettingUp.wrappedValue)
        isSettingUp.wrappedValue = false
        XCTAssertFalse(stage.setup.isOpen)
        XCTAssertEqual(stage.setup.step, .downloading, "putting it away cancels nothing")
    }

    func testTheStateIsReadAgainAfterTheSetup() async throws {
        cli.answer("status", rowStatus(models: "[]"))
        let model = await openedModel()
        await stage.reach(.choose)
        let window = hosted(LocalOnlySettingsForm(model: model, setup: stage.setup))
        defer { window.close() }
        let reads = cli.calls.count
        cli.answer("status", rowStatus(models: #"["qwen:latest"]"#))
        stage.setup.cancel()
        let isRead = await settles { cli.calls.count > reads && model.status?.models == ["qwen:latest"] }
        XCTAssertTrue(isRead, "Ollama may have a model now")
        XCTAssertFalse(window.isVisible)
    }

    /// A window that is not ordered in counts as closed.
    func testClosingSettingsClosesTheSetupAndKeepsTheDownload() async throws {
        cli.answer("status", rowStatus(models: "[]"))
        let model = LocalOnlySettingsModel(makeRunner: { [cli] in cli }, configPath: { "/c.yaml" })
        await stage.reach(.downloading)
        XCTAssertTrue(stage.setup.isOpen)
        let window = hosted(LocalOnlySettingsPane(model: model, setup: stage.setup))
        defer { window.close() }
        let isClosed = await settles { !stage.setup.isOpen }
        XCTAssertTrue(isClosed)
        XCTAssertEqual(stage.setup.row, .downloading(percent: 43))
        XCTAssertEqual(stage.puller.stops, 0)
    }

    func testTheOrganizationForbidsSetUp() async throws {
        for (models, title) in [("[]", "Set Up Local Model…"), (#"["qwen:latest"]"#, "Set Up…")] {
            cli.answer("status", rowStatus(models: models).replacingOccurrences(of: #""allowed":true"#, with: #""allowed":false"#))
            let model = await openedModel()
            XCTAssertTrue(try form(model).find(button: title).isDisabled())
        }
    }

    func testMenuNamesAndTags() async throws {
        cli.answer("set", saved)
        cli.answer("status", rowStatus(models: "[\"\(LocalModelSetupStage.muse)\",\"other:latest\"]"))
        let model = await openedModel()
        let picker = try form(model).find(ViewType.Picker.self)
        XCTAssertEqual(picker.findAll(ViewType.Text.self).compactMap { try? $0.string() }.filter { !["Local model", ""].contains($0) },
                       ["Choose a model", "Muse Glimmer 1.5", "other:latest"])
        try picker.select(value: LocalModelSetupStage.muse)
        await settled(model, reads: 2)
        XCTAssertEqual(cli.sets, [["--model=\(LocalModelSetupStage.muse)"]], "the tag is saved, not the name")
        // An older CLI sends no names.
        cli.answer("status", status())
        let old = await openedModel()
        XCTAssertNoThrow(try form(old).find(ViewType.Picker.self).find(text: "qwen:latest"))
    }

    /// The CLI says which of the two it is; the screen only shows it.
    func testNoModelStatusTexts() async throws {
        for (models, text) in [("[]", "Set up a local model to turn this on"), (#"["qwen:latest"]"#, "Choose a local model to turn this on")] {
            cli.answer("status", rowStatus(models: models, text: text))
            let model = await openedModel()
            XCTAssertNoThrow(try form(model).find(text: text))
            XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), .secondary)
        }
    }

    /// What the state line says is not covered by a setup that runs.
    func testTheStateLineStaysWhileSetupRuns() async throws {
        await stage.reach(.downloading)
        let broken = "Watchtower's settings can't be read. Open config.yaml and correct it."
        cli.answer("status", rowStatus(models: "[]", text: broken, extra: #","file_broken":true"#))
        let model = await openedModel()
        XCTAssertNoThrow(try form(model).find(text: broken))
        XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), Tone.warning)
        cli.answer("status", status(extra: #","waiting_text":"work has been waiting since 14:20""#))
        let waiting = await openedModel()
        XCTAssertNoThrow(try form(waiting).find(text: "Ready · work has been waiting since 14:20"))
        XCTAssertNoThrow(try form(waiting).find(text: "Downloading · 43%"))
    }

    func testTheStateLineSaysSinceWhenAndWhy() async throws {
        cli.answer("status", status(extra: #","waiting_text":"work has been waiting since 14:20","work_error":"disk I/O error""#))
        let form = LocalOnlySettingsForm(model: await openedModel(), setup: stage.setup)
        XCTAssertNoThrow(try form.inspect().find(text: "Ready · work has been waiting since 14:20"))
        XCTAssertNoThrow(try form.inspect().find(text: "Waiting work can't be read: disk I/O error"))
    }

    /// The CLI takes it from the work that waits, and it is no "Ready".
    func testTheStateLineNamesAModelThatDidNotLoad() async throws {
        let line = "The local model couldn't be loaded · work has been waiting since 14:20"
        cli.answer("status", status()
            .replacingOccurrences(of: #""state":"ready","text":"Ready""#, with: #""state":"model_not_loaded","text":"\#(line)""#))
        let model = await openedModel()
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(text: line))
        XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), Tone.warning)
    }

    /// The Test button says why it failed; the lock file shows in the state
    /// line too.
    func testTheLoadAndTheLockFileAreNamed() async throws {
        let load = "The local model couldn't be loaded"
        let lock = "Watchtower can't open the local model's lock file · work has been waiting since 14:20"
        cli.answer("status", status()
            .replacingOccurrences(of: #""state":"ready","text":"Ready""#, with: #""state":"lock_file","text":"\#(lock)""#))
        cli.answer("test", #"{"ok":false,"text":"\#(load)"}"#)
        let model = await openedModel()
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(text: lock))
        XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), Tone.warning)
        try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(button: "Test").tap()
        await settled(model, reads: 2)
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model, setup: stage.setup).inspect().find(text: load))
    }
}
