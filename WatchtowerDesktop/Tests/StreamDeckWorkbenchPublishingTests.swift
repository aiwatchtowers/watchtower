import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// When the app publishes the open workbench for the Stream Deck.
@MainActor
final class StreamDeckWorkbenchPublishingTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var suite = ""
    private var defaults: UserDefaults!
    private var appState: AppState?

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "StreamDeckWorkbenchPublishingTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    override func tearDown() async throws {
        appState?.workbenchNotificationCenter?.stop()
        appState?.sessionAgentStateCenter?.stop()
        await appState?.stopSidebarCounts()?.value
        appState = nil
        // Only what `setUp` made: it can throw part way.
        defaults?.removePersistentDomain(forName: suite)
        if let path { TestDatabase.cleanup(path: path) }
    }

    private var publisher: StreamDeckWorkbenchPublisher {
        StreamDeckWorkbenchPublisher(defaults: defaults) { Date(timeIntervalSince1970: 1_700_000_000) }
    }

    private var storedWorkbench: String? {
        defaults.string(forKey: StreamDeckWorkbenchPublisher.workbenchKey)
    }

    private func makeVM(cli: (any CLIRunnerProtocol)? = nil) -> WorkbenchesViewModel {
        WorkbenchesViewModel(dbPool: pool, cli: cli.map { WorkbenchCLI(runner: $0) }, defaults: defaults)
    }

    private func insertWorkbench(_ name: String) async throws -> Int64 {
        try await pool.write { try TestDatabase.insertWorkbench($0, name: name, folder: "/tmp/\(name)") }
    }

    private func initWorkbenches(_ state: AppState) {
        appState = state
        state.initWorkbenches(
            dbPool: pool, cliRunner: nil, notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier()
        )
    }

    func testChoosingPublishesOnceAndTheSameValueNothing() async throws {
        let first = try await insertWorkbench("acme")
        let second = try await insertWorkbench("acme-two")
        let vm = makeVM()
        await vm.reload()
        var opened: [Int64] = []
        vm.workbenchOpened = { opened.append($0) }

        vm.selectedWorkbenchID = first
        vm.selectedWorkbenchID = first
        XCTAssertEqual(opened, [first])

        vm.selectedWorkbenchID = second
        XCTAssertEqual(opened, [first, second])
    }

    func testNilAndADeletedWorkbenchKeepTheValue() async throws {
        let id = try await insertWorkbench("acme")
        let envelope = Data("""
        {"id":\(id),"deleted":true,"removal_ok":true,"removal_error":"","files_ok":true,"files_error":"","kept_worktrees":[]}
        """.utf8)
        let vm = makeVM(cli: FakeCLIRunner(stdout: envelope))
        await vm.reload()
        vm.workbenchOpened = publisher.opened
        vm.selectedWorkbenchID = id
        let stored = "\(id):1700000000000"
        XCTAssertEqual(storedWorkbench, stored)

        vm.selectedWorkbenchID = nil
        XCTAssertEqual(storedWorkbench, stored, "closing keeps the last workbench")

        vm.selectedWorkbenchID = id
        let deleted = await vm.deleteWorkbench(id)
        XCTAssertTrue(deleted)
        XCTAssertNil(vm.selectedWorkbenchID)
        XCTAssertEqual(storedWorkbench, stored, "the deck finds the workbench missing by itself")
    }

    func testAViewModelWithoutTheClosureWritesNothing() async throws {
        let keys = [
            StreamDeckWorkbenchPublisher.workbenchKey,
            StreamDeckWorkbenchPublisher.databaseKey,
            StreamDeckWorkbenchPublisher.automationReplyKey
        ]
        func standard() -> [String?] { keys.map { UserDefaults.standard.string(forKey: $0) } }
        let before = standard()
        let id = try await insertWorkbench("acme")
        initWorkbenches(AppState(onboardingDefaults: defaults, workbenchDefaults: defaults))
        let vm = try XCTUnwrap(appState?.workbenchesViewModel)

        XCTAssertNil(vm.workbenchOpened)
        vm.selectedWorkbenchID = id

        XCTAssertEqual(standard(), before)
        XCTAssertNil(storedWorkbench)
    }

    func testTheAppHandsThePublisherToTheViewModel() async throws {
        let id = try await insertWorkbench("acme")
        let state = AppState(onboardingDefaults: defaults, workbenchDefaults: defaults)
        state.streamDeckWorkbench = publisher
        initWorkbenches(state)

        try XCTUnwrap(state.workbenchesViewModel).selectedWorkbenchID = id

        XCTAssertEqual(storedWorkbench, "\(id):1700000000000")
    }

    func testOpeningADatabasePublishesItsPathAndForgetsAnotherDatabasesWorkbench() async throws {
        let manager = try DatabaseManager(path: path)
        let state = AppState.isolated()
        appState = state
        state.streamDeckWorkbench = publisher
        publisher.opened(workbench: 12)
        // With the Slack accounts there already, the wiring stops before the
        // account view models, whose first reads run the installed CLI.
        state.initSlackAccounts(dbPool: manager.dbPool) { nil }

        await state.wireOnboardingDatabase(manager)

        XCTAssertNil(state.linearAccountsViewModel, "no view model that could start the CLI")
        XCTAssertNil(storedWorkbench, "an id of another database is removed")
        XCTAssertEqual(defaults.string(forKey: StreamDeckWorkbenchPublisher.databaseKey), manager.dbPool.path)
    }

    /// The one line that turns the feature on. A duplicate instance returns
    /// before it, so a second copy never publishes; no test runs the app's
    /// `init`, so only the text can show it.
    func testOnlyTheSurvivingInstancePublishes() throws {
        let desktop = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let app = try String(
            contentsOf: desktop.appendingPathComponent("Sources/App/WatchtowerApp.swift"), encoding: .utf8)
        let statement = "AppState.shared.streamDeckWorkbench = StreamDeckWorkbenchPublisher(defaults: .standard)"
        // A commented-out line does not count.
        let lines = app.components(separatedBy: "\n").map { $0.trimmingCharacters(in: .whitespaces) }
        let isSet = { (line: String) in !line.hasPrefix("//") && line.contains(statement) }
        XCTAssertEqual(lines.count(where: isSet), 1, "set once")
        let set = try XCTUnwrap(lines.firstIndex(where: isSet))
        let exit = try XCTUnwrap(lines.firstIndex { line in
            !line.hasPrefix("//") && line.contains("deadline: .now() + Self.duplicateGraceWindow) { exit(0) }")
        })
        let duplicateReturn = try XCTUnwrap(lines[exit...].firstIndex(of: "return"))
        XCTAssertGreaterThan(set, duplicateReturn)
    }
}
