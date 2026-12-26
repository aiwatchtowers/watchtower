import GRDB
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The two **Agent browser** switches (#3215, spec §11): the CLI writes, the screen
/// shows what the database has.
@MainActor
final class ProjectSetupBrowserSectionTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var workbench: Int64 = 0

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        workbench = try pool.write { try TestDatabase.insertWorkbench($0) }
    }

    override func tearDown() { TestDatabase.cleanup(path: path) }

    private struct Refused: LocalizedError {
        var errorDescription: String? { "database is locked" }
    }

    func testChatCaptionTellsWhoseSwitchCounts() {
        XCTAssertEqual(
            ChatBrowserSettingsSection.caption,
            "Chats can open sites you allow, in a Browser panel beside the chat. Workbench sessions follow their workbench's switch instead."
        )
    }

    /// A CLI that writes what it is told to, as `watchtower browser` does.
    private func writingRunner() throws -> FakeCLIRunner {
        let runner = FakeCLIRunner()
        let pool = try XCTUnwrap(pool)
        runner.onRun = { args in
            let isOn = args[1] == "enable"
            try? await pool.write { db in
                if args.contains("--chats") {
                    try db.execute(sql: "INSERT INTO agent_browser_settings (id, chats) VALUES (1, ?) "
                        + "ON CONFLICT (id) DO UPDATE SET chats = excluded.chats", arguments: [isOn])
                } else {
                    try db.execute(sql: "UPDATE projects SET agent_browser = ? WHERE id = ?", arguments: [isOn, args[3]])
                }
            }
        }
        return runner
    }

    func testToggleWritesThroughCLIAndRereadsOnError() async throws {
        let runner = try writingRunner()
        var checks = 0
        let model = BrowserSwitchModel(scope: .workbench(workbench), pool: pool, runner: runner) { checks += 1 }
        XCTAssertNil(model.isOn, "nothing is claimed before it is read")
        await model.load()
        XCTAssertEqual(model.isOn, true, "on by default")
        XCTAssertEqual(checks, 0)

        await model.set(false)
        XCTAssertEqual(runner.invocations, [["browser", "disable", "--workbench", "\(workbench)", "--json"]])
        XCTAssertEqual(model.isOn, false)
        XCTAssertNil(model.error)
        XCTAssertEqual(checks, 1, "the open browsers close now, not at the next tick")

        // It failed before it wrote: the switch shows what is stored.
        runner.onRun = nil
        runner.shouldThrow = Refused()
        await model.set(true)
        XCTAssertEqual(model.isOn, false)
        XCTAssertEqual(model.error, "The switch was not saved: database is locked")
        XCTAssertFalse(model.isWriting)
        // The owner comes back to the screen: he still reads that it was not saved.
        await model.load()
        XCTAssertEqual(model.error, "The switch was not saved: database is locked")

        // It failed after it wrote (killed half-way): the same, and what is stored is the new value.
        runner.onRun = try writingRunner().onRun
        await model.set(true)
        XCTAssertEqual(model.isOn, true)
        XCTAssertNotNil(model.error)
        XCTAssertEqual(checks, 3)
        await model.load()
        XCTAssertNil(model.error, "it has the value he asked for")

        runner.shouldThrow = nil
        await model.set(false)
        XCTAssertEqual(model.isOn, false)
        XCTAssertNil(model.error)
    }

    func testChatsSwitch() async throws {
        let runner = try writingRunner()
        let model = BrowserSwitchModel(scope: .chats, pool: pool, runner: runner) {}
        await model.load()
        XCTAssertEqual(model.isOn, true, "no row yet: on")
        await model.set(false)
        XCTAssertEqual(runner.invocations, [["browser", "disable", "--chats", "--json"]])
        XCTAssertEqual(model.isOn, false)
        let workbenches = try await pool.read { try Bool.fetchOne($0, sql: "SELECT agent_browser FROM projects") }
        XCTAssertEqual(workbenches, true)
    }

    /// Another writer (the CLI in a terminal, another window) had the last word.
    func testReadsAnothersWriteAgain() async throws {
        let model = BrowserSwitchModel(scope: .workbench(workbench), pool: pool, runner: FakeCLIRunner()) {}
        await model.load()
        try await pool.write { try $0.execute(sql: "UPDATE projects SET agent_browser = 0") }
        await model.load()
        XCTAssertEqual(model.isOn, false)
    }

    func testWithoutTheCLIOrTheWorkbench() async throws {
        let missing = BrowserSwitchModel(scope: .workbench(workbench), pool: pool, runner: nil) {}
        await missing.load()
        await missing.set(false)
        XCTAssertEqual(missing.isOn, true)
        XCTAssertEqual(missing.error, WorkbenchesViewModel.cliMissingMessage)

        let gone = BrowserSwitchModel(scope: .workbench(workbench + 1), pool: pool, runner: FakeCLIRunner()) {}
        await gone.load()
        XCTAssertNil(gone.isOn)
        XCTAssertEqual(gone.error, "The switch could not be read: the workbench is not there any more")
    }

    /// The CLI refuses an agent's shell; the app's own call is the owner's, also when
    /// an agent's shell started the app.
    func testCallCarriesNoAgentMarker() async throws {
        let dir = NSTemporaryDirectory() + "wb" + UUID().uuidString.prefix(8)
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        TestTempDirectories.register(dir)
        let binary = dir + "/cli"
        try "#!/bin/sh\necho \"$@\" > '\(dir)/args'\nenv > '\(dir)/env'\n".write(toFile: binary, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: binary)
        let saved = Constants.agentEnvMarkers.map { ($0, ProcessInfo.processInfo.environment[$0]) }
        Constants.agentEnvMarkers.forEach { setenv($0, "1", 1) }
        defer { saved.forEach { name, value in if let value { setenv(name, value, 1) } else { unsetenv(name) } } }

        let model = BrowserSwitchModel(scope: .chats, pool: pool, runner: ProcessCLIRunner(binaryPath: binary)) {}
        await model.set(false)
        XCTAssertNil(model.error)
        XCTAssertEqual(try String(contentsOfFile: dir + "/args", encoding: .utf8), "browser disable --chats --json\n")
        let names = try String(contentsOfFile: dir + "/env", encoding: .utf8).split(separator: "\n").map { $0.prefix { $0 != "=" } }
        for marker in Constants.agentEnvMarkers { XCTAssertFalse(names.contains { $0 == marker }, marker) }
    }

    func testSectionDrawsTheSwitchAndItsError() async throws {
        let runner = try writingRunner()
        let model = BrowserSwitchModel(scope: .workbench(workbench), pool: pool, runner: runner) {}
        XCTAssertThrowsError(try ProjectSetupBrowserSection(model: model).inspect().find(ViewType.Toggle.self), "not read yet")
        await model.load()
        let section = ProjectSetupBrowserSection(model: model)
        XCTAssertNoThrow(try section.inspect().find(text: "Agent browser"))
        XCTAssertTrue(try section.inspect().find(ViewType.Toggle.self).isOn())
        runner.shouldThrow = Refused()
        runner.onRun = nil
        try section.inspect().find(ViewType.Toggle.self).tap()
        await eventually("the press ended") { model.error != nil && !model.isWriting }
        XCTAssertTrue(try section.inspect().find(ViewType.Toggle.self).isOn(), "nothing was written")
        XCTAssertNoThrow(try section.inspect().find(text: "The switch was not saved: database is locked"))
    }

    /// The screen's model is kept: a write under way outlives the screen.
    func testWorkbenchKeepsItsSwitch() {
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: UserDefaults())
        let first = vm.browserSwitch(projectID: 1)
        XCTAssertTrue(vm.browserSwitch(projectID: 1) === first)
        XCTAssertFalse(first === vm.browserSwitch(projectID: 2))
    }
}
