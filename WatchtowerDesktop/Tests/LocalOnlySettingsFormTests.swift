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
        let toggles = try LocalOnlySettingsForm(model: model).inspect().findAll(ViewType.Toggle.self)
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
        try LocalOnlySettingsForm(model: model).inspect().find { (try? $0.confirmationDialog()) != nil }.confirmationDialog()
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
        let field = { try LocalOnlySettingsForm(model: model).inspect().find(ViewType.TextField.self) }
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
        try LocalOnlySettingsForm(model: model).inspect().find(ViewType.Picker.self).select(value: "other:latest")
        await settled(model, reads: 2)

        let field = try LocalOnlySettingsForm(model: model).inspect().find(ViewType.TextField.self)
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
        try LocalOnlySettingsForm(model: model).inspect().find(button: "Test").tap()
        await settled(model, reads: 2)
        XCTAssertEqual(cli.modelOrigins, [.owner])
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model).inspect().find(text: "Local server isn't running"))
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
            XCTAssertNoThrow(try LocalOnlySettingsForm(model: model).inspect().find(text: line))
            XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), tone, line + extra)
        }
    }

    func testTheStateLineSaysSinceWhenAndWhy() async throws {
        cli.answer("status", status(extra: #","waiting_text":"work has been waiting since 14:20","work_error":"disk I/O error""#))
        let form = LocalOnlySettingsForm(model: await openedModel())
        XCTAssertNoThrow(try form.inspect().find(text: "Ready · work has been waiting since 14:20"))
        XCTAssertNoThrow(try form.inspect().find(text: "Waiting work can't be read: disk I/O error"))
    }

    /// The CLI takes it from the work that waits, and it is no "Ready".
    func testTheStateLineNamesAModelThatDidNotLoad() async throws {
        let line = "The local model couldn't be loaded · work has been waiting since 14:20"
        cli.answer("status", status()
            .replacingOccurrences(of: #""state":"ready","text":"Ready""#, with: #""state":"model_not_loaded","text":"\#(line)""#))
        let model = await openedModel()
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model).inspect().find(text: line))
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
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model).inspect().find(text: lock))
        XCTAssertEqual(LocalOnlySettingsForm.statusColor(try XCTUnwrap(model.status)), Tone.warning)
        try LocalOnlySettingsForm(model: model).inspect().find(button: "Test").tap()
        await settled(model, reads: 2)
        XCTAssertNoThrow(try LocalOnlySettingsForm(model: model).inspect().find(text: load))
    }
}
