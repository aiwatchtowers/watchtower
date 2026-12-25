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

    private func settled(_ model: LocalOnlySettingsModel, reads: Int) async {
        await cli.untilCalled("status", times: reads)
        while model.isSaving { await Task.yield() }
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

    func testTheStateLineSaysSinceWhenAndWhy() async throws {
        cli.answer("status", status(extra: #","waiting_text":"work has been waiting since 14:20","work_error":"disk I/O error""#))
        let form = LocalOnlySettingsForm(model: await openedModel())
        XCTAssertNoThrow(try form.inspect().find(text: "Ready · work has been waiting since 14:20"))
        XCTAssertNoThrow(try form.inspect().find(text: "Waiting work can't be read: disk I/O error"))
    }
}
