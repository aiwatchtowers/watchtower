import GRDB
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// On This Mac Only (`ai.local_only`): an Agent button's task comes from an
/// automation run and may quote any source. While one is ticked, the press
/// puts the task on the board, open, and starts nothing: the owner reads it
/// and presses Work on It.
@MainActor
final class InboxAgentButtonLocalOnlyTests: XCTestCase {
    private var pool: DatabasePool!
    private var path = ""
    private var folder: URL!
    private var appState: AppState!
    private var projectID: Int64 = 0
    private var targetID: Int64 = 0

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("agent-button-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try await seed()
        appState = AppState.isolated()
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
        appState.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(stdout: Data(#"{"target_id":\#(targetID)}"#.utf8)),
            notifier: RecordingWorkbenchNotifier(), sessionNotifier: RecordingSessionNotifier())
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        vm.goSessionStart = nil
        await vm.reload()
        appState.selectedDestination = .home
    }

    override func tearDown() async throws {
        appState.workbenchesViewModel?.stop()
        TestDatabase.cleanup(path: path)
        try? FileManager.default.removeItem(at: folder)
        try await super.tearDown()
    }

    /// Another workbench first, so the one the card names is not the one shown.
    private func seed() async throws {
        let dir = folder.path
        (projectID, targetID) = try await pool.write { db in
            _ = try TestDatabase.insertWorkbench(db, name: "other", folder: dir + "/other")
            let project = try TestDatabase.insertWorkbench(db, name: "acme", folder: dir)
            // What the fake `workbench target add` answers with.
            return (project, try TestDatabase.insertWorkbenchTarget(db, projectID: project, text: "Fix it"))
        }
    }

    private var card: AutomationOutputCard {
        AutomationOutputCard(
            id: 5, automationID: 1, automationName: "Mail summary", runID: 42, title: "Raw subject", body: "raw words",
            priority: "medium", createdAt: Date(timeIntervalSinceReferenceDate: 800_000_000), link: "",
            actionsJSON: #"[{"label":"Ask","kind":"agent","agent":{"task":"Fix it"}},{"label":"Draft","kind":"chat","chat":"Draft a reply"}]"#,
            workbenchID: projectID)
    }

    /// The commands of a press on each button named, with `config` as the setting.
    private func press(_ labels: [String], config: String) async throws -> [InboxCardCommand] {
        let file = folder.appendingPathComponent("config.yaml").path
        try LocalOnlyConfigFile.write(config, to: file)
        return try await LocalOnlySettings.$testConfigPath.withValue(file) {
            var commands: [InboxCardCommand] = []
            let buttons = InboxCardButtons(card: card, navScreens: [], onCommand: { commands.append($0) },
                                           workbenches: appState.inboxWorkbenches, targets: InboxTargetButtonSource())
            for label in labels { try buttons.inspect().find(button: label).tap() }
            for command in commands { await appState.perform(command) }
            return commands
        }
    }

    private func sessions() throws -> Int {
        try pool.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM terminal_sessions") ?? 0 }
    }

    func testAnAgentButtonOpensItsTaskAndStartsNothingWhileASourceIsTicked() async throws {
        let commands = try await press(["Ask"], config: LocalOnlyConfigFile.on("email"))
        XCTAssertEqual(commands.count, 1)

        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        XCTAssertEqual(try sessions(), 0, "the owner has not read the task yet")
        XCTAssertEqual(appState.selectedDestination, .workbench)
        XCTAssertEqual(vm.selectedWorkbenchID, projectID)
        XCTAssertEqual(vm.layout(projectID: projectID).visiblePanes, [.board])
        XCTAssertEqual(vm.takeBoardFocus(projectID: projectID), targetID, "the new task is the open one")
    }

    func testAnAgentButtonStartsAtOnceWhileNothingIsTicked() async throws {
        _ = try await press(["Ask"], config: "ai:\n  provider: claude\n")
        XCTAssertEqual(try sessions(), 1)
        XCTAssertEqual(appState.selectedDestination, .workbench)
        XCTAssertNil(appState.workbenchesViewModel?.takeBoardFocus(projectID: projectID))
    }

    /// The Agent button's help, which every redraw asks for, says what the
    /// setting was at launch, at the last activation or after the last change on
    /// the screen: drawing it never reads config.yaml.
    func testAnAgentButtonsHelpFollowsTheSettingWithoutReadingTheFile() async throws {
        let state = try XCTUnwrap(appState)
        let file = folder.appendingPathComponent("config.yaml").path
        func help() throws -> String {
            let buttons = InboxCardButtons(card: card, navScreens: [], onCommand: { _ in },
                                           workbenches: state.inboxWorkbenches, targets: InboxTargetButtonSource())
            return try buttons.environment(state).inspect().find(button: "Ask").help().string()
        }
        let starts = "Hands this card to an agent in acme. Task:\nFix it"
        let creates = "Creates a task in acme; you start it. Task:\nFix it"
        try LocalOnlyConfigFile.write(LocalOnlyConfigFile.on("email"), to: file)
        try LocalOnlySettings.$testConfigPath.withValue(file) {
            XCTAssertEqual(try help(), starts, "the file is not read yet")
            state.reloadLocalOnly()
            XCTAssertEqual(try help(), creates)
        }

        // As a change on the screen, which the CLI wrote.
        let off = "ai:\n  local_only:\n    enabled: false\n    sources: []\n"
        let cli = LocalOnlyCLI()
        cli.answer("set", #"{"saved":true,"waiting":0}"#)
        let model = state.makeLocalOnlySettings { cli }
        try LocalOnlyConfigFile.write(off, to: file)
        XCTAssertEqual(try help(), creates, "a redraw does not look at the file")
        await LocalOnlySettings.$testConfigPath.withValue(file) { await model.change(.enabled(false)) }
        XCTAssertEqual(try help(), starts)

        // As an edit made outside while another app was in front.
        let center = NotificationCenter()
        let refresher = state.makeBackgroundAIRefresher(center: center)
        refresher.start()
        defer { refresher.stop() }
        try LocalOnlyConfigFile.write(LocalOnlyConfigFile.on("email"), to: file)
        LocalOnlySettings.$testConfigPath.withValue(file) {
            center.post(name: NSApplication.didBecomeActiveNotification, object: nil)
        }
        XCTAssertEqual(try help(), creates)
    }

    /// Hand to Agent… is the owner's own order, and its text leaves the raw parts out.
    func testHandToAgentStartsAtOnceEitherWay() async throws {
        _ = try await press(["Hand to Agent…"], config: LocalOnlyConfigFile.on("email"))
        XCTAssertEqual(try sessions(), 1)
    }

    /// A Chat button's text goes to the composer, where the owner reads it and
    /// sends it: it stays as the automation wrote it.
    func testAChatButtonKeepsItsText() async throws {
        for config in ["ai:\n  provider: claude\n", LocalOnlyConfigFile.on("email")] {
            let file = folder.appendingPathComponent("config.yaml").path
            try LocalOnlyConfigFile.write(config, to: file)
            try LocalOnlySettings.$testConfigPath.withValue(file) {
                var commands: [InboxCardCommand] = []
                let buttons = InboxCardButtons(card: card, navScreens: [], onCommand: { commands.append($0) },
                                               workbenches: appState.inboxWorkbenches, targets: InboxTargetButtonSource())
                try buttons.inspect().find(button: "Draft").tap()
                XCTAssertEqual(commands, [.chat(InboxCardSubject(card), message: "Draft a reply")])
            }
        }
    }
}
