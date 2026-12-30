import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// P21 of the quiet start: while there is no workbench the tab explains what
/// one is, and only its Choose Folder… opens the macOS panel.
@MainActor
final class WorkbenchFirstFolderTests: XCTestCase {
    private typealias Copy = FirstWorkbenchView
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "WorkbenchFirstFolderTests-\(UUID().uuidString)"))
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func makeVM(_ runner: any CLIRunnerProtocol = FakeCLIRunner()) -> WorkbenchesViewModel {
        WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: runner), defaults: defaults)
    }

    private func tab(
        _ vm: WorkbenchesViewModel, modules: ModuleStateStore? = nil, chooseFolder: @escaping () -> Void = {}
    ) -> some View {
        WorkbenchesView.emptyState(vm: vm, modules: modules, chooseFolder: chooseFolder)
    }

    private func modules(on pool: DatabasePool) async throws -> ModuleStateStore {
        let inputs = ReadinessInputs(now: Date())
        let store = ModuleStateStore(
            manager: FeatureManagerService(runner: FakeCLIRunner()),
            environment: ModuleStateStore.Environment(
                featuresRead: { true }, sourcesRead: { true }, inputs: { inputs }, policy: { .none },
                turnOn: { _ in nil }, restart: {}, open: { _, _ in }))
        store.start(pool: pool)
        await store.outputsChanged(try await pool.read { try ModuleStateQueries.withOutput($0) })
        return store
    }

    // MARK: - Where a press leads

    func testNoWorkbenchEveryEntryExplains() async throws {
        for listWasRead in [true, false] {
            for entry in WorkbenchesViewModel.WorkbenchEntry.allCases {
                let vm = makeVM()
                if listWasRead { await vm.reload() }
                XCTAssertEqual(
                    vm.addWorkbench(from: entry), entry == .chooseFolderButton ? .openPanel : .explain,
                    "\(entry), list read: \(listWasRead)")
            }
        }
    }

    func testWithAWorkbenchThePanelOpensAsToday() async throws {
        _ = try await pool.write { try TestDatabase.insertWorkbench($0) }
        let vm = makeVM()
        await vm.reload()
        for entry in WorkbenchesViewModel.WorkbenchEntry.allCases {
            XCTAssertEqual(vm.addWorkbench(from: entry), .openPanel, "\(entry)")
        }
        XCTAssertFalse(vm.explainsFirstWorkbench)
        XCTAssertThrowsError(try tab(vm).inspect().find(text: Copy.title))
        XCTAssertNoThrow(try tab(vm).inspect().find(
            text: "Pick a folder to start a workbench. Claude Code sets it up from there."))
    }

    /// A terminal without a workbench covers the explanation; the folder
    /// button brings it back.
    func testTheFolderButtonBringsTheExplanationBackFromATerminal() async throws {
        let vm = makeVM()
        await vm.reload()
        vm.selectedStandaloneID = 7
        XCTAssertEqual(vm.addWorkbench(from: .openFolder), .explain)
        XCTAssertNil(vm.selectedStandaloneID)
    }

    // MARK: - The explanation

    func testTheExplanationHasTheWordsOfScreen5AndOneWayToThePanel() async throws {
        let vm = makeVM()
        await vm.reload()
        var opened = 0
        let view = tab(vm) { opened += 1 }
        XCTAssertNoThrow(try view.inspect().find(text: Copy.title))
        XCTAssertNoThrow(try view.inspect().find(text: Copy.text))
        XCTAssertThrowsError(try view.inspect().find(text: Copy.watchmanLine))
        try view.inspect().find(button: "Choose Folder…").tap()
        XCTAssertEqual(opened, 1)
    }

    /// Cancel writes nothing, so the tab stays as it was and nothing ran.
    func testCancelReturnsToTheExplanation() async throws {
        let runner = FakeCLIRunner()
        let vm = makeVM(runner)
        await vm.reload()
        XCTAssertEqual(vm.addWorkbench(from: .chooseFolderButton), .openPanel)
        XCTAssertTrue(vm.explainsFirstWorkbench)
        XCTAssertNil(vm.errorMessage)
        XCTAssertTrue(runner.invocations.isEmpty, "\(runner.invocations)")
    }

    /// Nothing is said before the list was read: an owner with workbenches
    /// never sees the explanation flash.
    func testAnUnreadListExplainsNothing() async throws {
        let vm = makeVM()
        XCTAssertFalse(vm.explainsFirstWorkbench)
        XCTAssertThrowsError(try tab(vm).inspect().find(text: Copy.title))
    }

    func testAFailedReadSaysWhyAndTryAgainReadsAgain() async throws {
        try await pool.write { try $0.execute(sql: "ALTER TABLE projects RENAME TO projects_hidden") }
        let vm = makeVM()
        await vm.reload()
        XCTAssertFalse(vm.explainsFirstWorkbench)
        let reason = try XCTUnwrap(vm.errorMessage)
        XCTAssertNoThrow(try tab(vm).inspect().find(text: reason))
        XCTAssertThrowsError(try tab(vm).inspect().find(text: Copy.title))

        try await pool.write { try $0.execute(sql: "ALTER TABLE projects_hidden RENAME TO projects") }
        try tab(vm).inspect().find(button: "Try Again").tap()
        await untilObserved { vm.explainsFirstWorkbench }
        XCTAssertNil(vm.errorMessage, "the reason goes with the failure")
    }

    func testFailedCreationStaysOnTheExplanationWithTheReason() async throws {
        let vm = makeVM(FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "no such folder")))
        await vm.reload()
        let outcome = await vm.openFolder(URL(fileURLWithPath: "/tmp/gamma"), home: "/Users/owner")
        XCTAssertEqual(outcome, .created)
        XCTAssertTrue(vm.explainsFirstWorkbench)
        let reason = try XCTUnwrap(vm.errorMessage)
        XCTAssertTrue(reason.contains("no such folder"), reason)
        XCTAssertNoThrow(try tab(vm).inspect().find(text: reason))
        XCTAssertNoThrow(try tab(vm).inspect().find(button: "Choose Folder…"))
    }

    // MARK: - Remove

    func testRemoveIsOfferedOnlyBeforeTheFirstWorkbench() async throws {
        let vm = makeVM()
        await vm.reload()
        let store = try await modules(on: pool)
        XCTAssertEqual(store.presence(.workbench), .notSetUp)
        XCTAssertNoThrow(try tab(vm, modules: store).inspect().find(button: "Remove"))
        XCTAssertThrowsError(try tab(vm).inspect().find(button: "Remove"), "nothing is known about the module")

        // The last workbench deleted: the same explanation, a used module.
        let id = try await pool.write { try TestDatabase.insertWorkbench($0) }
        await store.outputsChanged([.workbench])
        await vm.reload()
        XCTAssertFalse(vm.explainsFirstWorkbench)
        try await pool.write { try $0.execute(sql: "DELETE FROM projects WHERE id = ?", arguments: [id]) }
        await vm.reload()
        XCTAssertEqual(store.presence(.workbench), .setUp)
        XCTAssertNoThrow(try tab(vm, modules: store).inspect().find(text: Copy.title))
        XCTAssertThrowsError(try tab(vm, modules: store).inspect().find(button: "Remove"))
    }

    /// A removed Workbench, reached through Watchman, comes back with its
    /// first folder.
    func testFirstFolderMarksTheModuleSetUp() async throws {
        let store = try await modules(on: pool)
        _ = await store.remove(.workbench, withDependents: false)
        XCTAssertEqual(store.presence(.workbench), .removed)
        let vm = makeVM()
        await vm.reload()
        XCTAssertNoThrow(try tab(vm, modules: store).inspect().find(button: "Choose Folder…"))
        XCTAssertThrowsError(try tab(vm, modules: store).inspect().find(button: "Remove"))

        _ = try await pool.write { try TestDatabase.insertWorkbench($0) }
        await store.outputsChanged(try await pool.read { try ModuleStateQueries.withOutput($0) })
        XCTAssertEqual(store.presence(.workbench), .setUp)
    }

    // MARK: - Watchman

    func testWatchmansTryAddsItsLineAndLeavingDropsIt() async throws {
        let app = AppState.isolated()
        app.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        addTeardownBlock { @MainActor in
            app.workbenchesViewModel?.stop()
            app.workbenchNotificationCenter?.stop()
        }
        let vm = try XCTUnwrap(app.workbenchesViewModel)
        await vm.reload()

        app.selectedDestination = .home
        vm.selectedStandaloneID = 7
        app.openModuleStep(.explain, of: ModuleTable.row(.workbench))
        XCTAssertNil(vm.selectedStandaloneID, "Try shows the explanation, not the terminal over it")
        XCTAssertThrowsError(try tab(vm).inspect().find(text: Copy.watchmanLine))

        app.selectedDestination = .home
        vm.selectedStandaloneID = 7
        await app.turnOnWatchman()
        XCTAssertEqual(app.selectedDestination, .workbench)
        XCTAssertNil(vm.selectedStandaloneID)
        XCTAssertNoThrow(try tab(vm).inspect().find(text: Copy.watchmanLine))

        vm.tabDisappeared()
        XCTAssertThrowsError(try tab(vm).inspect().find(text: Copy.watchmanLine))
    }
}
