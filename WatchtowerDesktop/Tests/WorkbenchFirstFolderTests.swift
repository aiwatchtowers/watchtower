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
        _ vm: WorkbenchesViewModel, modules: ModuleStateStore? = nil, openPanel: @escaping () -> Void = {}
    ) -> some View {
        WorkbenchesView.emptyState(vm: vm, modules: modules, openPanel: openPanel)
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

    /// The list's folder button: off beside the explanation, back to it from
    /// a terminal that covers it, the panel only once there is a workbench.
    func testTheFolderButtonOfTheListNeverOpensTheFirstPanel() async throws {
        let terminal = try await pool.write {
            try TerminalSessionQueries.create($0, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: "/tmp")).id
        }
        let vm = makeVM()
        await vm.reload()
        var opened = 0
        func button() throws -> InspectableView<ViewType.Button> {
            try WorkbenchListHeader(vm: vm) { opened += 1 }.inspect().find(ViewType.Button.self)
        }
        XCTAssertTrue(vm.pageShowsError)
        XCTAssertTrue(try button().isDisabled())

        vm.selectedStandaloneID = terminal
        XCTAssertNotNil(vm.selectedStandalone)
        XCTAssertFalse(vm.pageShowsError, "the list says why, the page is a terminal")
        try button().tap()
        XCTAssertEqual(opened, 0)
        XCTAssertNil(vm.selectedStandaloneID, "the explanation is on screen again")

        _ = try await pool.write { try TestDatabase.insertWorkbench($0) }
        await vm.reload()
        XCTAssertFalse(vm.pageShowsError)
        try button().tap()
        XCTAssertEqual(opened, 1)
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

    /// The panel opened and gave no folder: the tab stays as it was, nothing ran.
    func testCancelReturnsToTheExplanation() async throws {
        let runner = FakeCLIRunner()
        let vm = makeVM(runner)
        await vm.reload()
        var opened = 0
        try tab(vm) { opened += 1 }.inspect().find(button: "Choose Folder…").tap()
        XCTAssertEqual(opened, 1)
        XCTAssertNoThrow(try tab(vm).inspect().find(text: Copy.title))
        XCTAssertNoThrow(try tab(vm).inspect().find(button: "Choose Folder…"))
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

    /// A later read that failed says so until the next good one; a create's
    /// own reason survives the reads.
    func testOnlyTheReadsOwnReasonGoesWithTheNextGoodRead() async throws {
        let vm = makeVM()
        await vm.reload()
        try await pool.write { try $0.execute(sql: "ALTER TABLE projects RENAME TO projects_hidden") }
        await vm.reload()
        XCTAssertNotNil(vm.errorMessage)
        try await pool.write { try $0.execute(sql: "ALTER TABLE projects_hidden RENAME TO projects") }
        await vm.reload()
        XCTAssertNil(vm.errorMessage)

        vm.errorMessage = "Could not create the workbench: no such folder"
        await vm.reload()
        XCTAssertEqual(vm.errorMessage, "Could not create the workbench: no such folder")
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

        let host = NSHostingView(rootView: AnyView(tab(vm)))
        host.frame = NSRect(x: 0, y: 0, width: 600, height: 500)
        // Never ordered in.
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        XCTAssertTrue(vm.explainsForWatchman)
        let dropped = expectation(description: "the line is dropped")
        withObservationTracking { _ = vm.explainsForWatchman } onChange: { dropped.fulfill() }
        host.rootView = AnyView(EmptyView())
        host.layoutSubtreeIfNeeded()
        await fulfillment(of: [dropped], timeout: 5)
        XCTAssertThrowsError(try tab(vm).inspect().find(text: Copy.watchmanLine))
    }
}
