import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Project setup (#2731 §4.3): the page screen behind the ⋯ menu's Project
/// Setup… that replaced Agent Settings — Workflow, Board, Worktrees, Watchman.
@MainActor
final class ProjectSetupScreenTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private let appState = AppState(workbenchDefaults: AppState.isolatedDefaults)

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "ProjectSetupScreenTests-\(UUID().uuidString)"))
    }

    override func tearDown() {
        if let path { TestDatabase.cleanup(path: path) }
        super.tearDown()
    }

    /// A workbench whose methodology and instructions are loaded.
    private func loaded() async throws -> (WorkbenchesViewModel, Workbench) {
        let project = try await pool.write { db in
            let id = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
            return try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: Runner()), defaults: defaults)
        await vm.loadMethodology(projectID: project.id)
        await vm.loadInstructions(projectID: project.id)
        XCTAssertNotNil(vm.methodology[project.id])
        XCTAssertNotNil(vm.instructions[project.id])
        return (vm, project)
    }

    private func screen(_ vm: WorkbenchesViewModel, _ project: Workbench) -> some View {
        ProjectSetupScreen(vm: vm, project: project).environment(appState)
    }

    func testTheFourSectionsInOrder() async throws {
        XCTAssertEqual(ProjectSetupSection.allCases, [.workflow, .board, .worktrees, .watchman])
        XCTAssertEqual(ProjectSetupSection.allCases.map(\.title), ["Workflow", "Board", "Worktrees", "Watchman"])
        let (vm, project) = try await loaded()
        let sut = try screen(vm, project).inspect()
        XCTAssertNoThrow(try sut.find(text: "Workflow"))
        XCTAssertNoThrow(try sut.find(text: "Board"))
        XCTAssertNoThrow(try sut.find(ProjectSetupBoardSection.self))
        XCTAssertNoThrow(try sut.find(ProjectSetupWorktreesSection.self))
        XCTAssertNoThrow(try sut.find(WatchmanProjectSettingsSection.self), "#2730's section, as is")
        for section in ProjectSetupSection.allCases {
            XCTAssertNoThrow(try sut.find(viewWithId: section), "\(section)'s scroll anchor")
        }
    }

    /// The first-run "Three things for <name>" card left with the console
    /// (#3058): the hand-over asks who merges, the goal is in the Watchman
    /// section. With a wired center and the project's rows read, the screen
    /// draws the Watchman controls and never the card, with or without the
    /// project's own merge choice.
    func testWatchmanSectionWithoutTheFirstRunCard() async throws {
        let (vm, project) = try await loaded()
        let center = WatchmanCenter(runner: FakeCLIRunner())
        let rowsPool: DatabasePool = pool
        center.readProjectRows = { workbench in
            try await rowsPool.read { try WatchmanProjectSettingsQueries.rows($0, workbenchID: workbench) }
        }
        appState.watchmanCenter = center
        for (stored, shown) in [(nil, nil), ("off", WatchmanMergeChoice.off)] as [(String?, WatchmanMergeChoice?)] {
            if let stored {
                try await pool.write { db in
                    try db.execute(
                        sql: """
                            INSERT INTO watchman_project_settings(workbench_id, key, value, updated_at)
                            VALUES (?, 'auto_merge', ?, '2026-12-15T09:00:00.000000000Z')
                            """,
                        arguments: [project.id, stored])
                }
            }
            let model = center.setup(workbench: project.id)
            await model.load()
            XCTAssertEqual(model.rows?.name, "acme-web", "the rows are read")
            XCTAssertEqual(model.rows?.autoMerge, stored)

            let label = "choice \(stored ?? "unset")"
            let sut = try screen(vm, project).inspect()
            XCTAssertNoThrow(try sut.find(WatchmanProjectSettingsContent.self), label)
            XCTAssertEqual(try sut.find(WatchmanMergeMenu.self).actualView().choice, shown, label)
            XCTAssertNoThrow(try sut.find(text: WatchmanSetupCopy.whoMerges), label)
            XCTAssertNoThrow(try sut.find(text: WatchmanSetupCopy.whoApproves), label)
            XCTAssertThrowsError(try sut.find(text: "Three things for acme-web"), label)
            XCTAssertThrowsError(try sut.find(text: "Who merges finished work?"), label)
        }
    }

    /// A column row's drag payload is tagged: a Board card's bare id is no
    /// column, and the Kanban's card drop (`Int.init`) reads no card in it.
    func testAColumnDragIsNeverACardDrag() {
        XCTAssertEqual(BoardColumnDrag.columnID(BoardColumnDrag.payload(7)), 7)
        XCTAssertNil(BoardColumnDrag.columnID("7"), "a card's payload")
        XCTAssertNil(Int(BoardColumnDrag.payload(7)), "the card drop's parse")
    }

    /// A Board row's line (#2731 §4.3): the status of a defined column,
    /// "hidden", the description.
    func testABoardRowNamesItsStatusAndDescription() throws {
        let columns = WorkbenchBoardKanban.editorColumns(WorkbenchBoardColumns(columns: [
            WorkbenchBoardColumnDef(id: 3, status: "in_progress", title: "Code", description: "Writing it", position: 0)
        ], hidden: ["blocked"]))
        let code = try XCTUnwrap(columns.first { $0.columnID == 3 })
        let blocked = try XCTUnwrap(columns.first { $0.status == "blocked" })
        let todo = try XCTUnwrap(columns.first { $0.status == "todo" })
        XCTAssertEqual(WorkbenchBoardColumnHeader.setupCaption(code, hidden: false), "In Progress · Writing it")
        XCTAssertEqual(WorkbenchBoardColumnHeader.setupCaption(blocked, hidden: true), "hidden")
        XCTAssertEqual(WorkbenchBoardColumnHeader.setupCaption(todo, hidden: false), "")
    }

    /// Workflow is the whole of Agent Settings: the methodology, the
    /// owner's instructions with the preview, the automations and the
    /// `workflow.md` row.
    func testWorkflowHoldsEveryPartOfAgentSettings() async throws {
        let (vm, project) = try await loaded()
        let sut = try screen(vm, project).inspect()
        XCTAssertNoThrow(try sut.find(text: "Agent"))
        for key in WorkbenchMethodologyKey.allCases {
            XCTAssertNoThrow(try sut.find(text: key.title))
        }
        XCTAssertNoThrow(try sut.find(text: "Your instructions — this workbench"))
        XCTAssertNoThrow(try sut.find(text: "Session instructions"))
        XCTAssertNoThrow(try sut.find(text: "Target procedure"))
        XCTAssertNoThrow(try sut.find(button: "Preview what the agent gets…"))
        XCTAssertNoThrow(try sut.find(AgentSettingsAutomationsSection.self))
        XCTAssertNoThrow(try sut.find(text: ".watchtower/workflow.md (team, committed)"))
    }

    /// `section:` asks the screen to scroll there, once; the plain open asks nothing.
    func testSectionScrollsToItsOwnSection() async throws {
        let (vm, project) = try await loaded()
        let p = project.id
        vm.openProjectSetup(projectID: p)
        XCTAssertEqual(vm.pageScreen(projectID: p), .projectSetup)
        XCTAssertNil(vm.takeProjectSetupSection(projectID: p))

        vm.openProjectSetup(projectID: p, section: .board)
        XCTAssertEqual(vm.takeProjectSetupSection(projectID: p), .board)
        XCTAssertNil(vm.takeProjectSetupSection(projectID: p), "once")
        vm.openProjectSetup(projectID: p, section: .watchman)
        XCTAssertEqual(vm.takeProjectSetupSection(projectID: p), .watchman)
    }

    /// Unsaved instruction text is kept as Agent Settings kept it: leaving
    /// the screen (its ✕ Close) and coming back shows it again.
    func testUnsavedTextSurvivesLeaving() async throws {
        let (vm, project) = try await loaded()
        let p = project.id
        vm.openProjectSetup(projectID: p)
        vm.agentSettingsDrafts[p, default: [:]][.session] = "Use make"
        vm.closePageScreen(projectID: p)
        XCTAssertNil(vm.pageScreen(projectID: p))
        vm.openProjectSetup(projectID: p)
        XCTAssertEqual(vm.agentSettingsDrafts[p]?[.session], "Use make")
    }

    /// The screen's strip: its title and ✕ Close, which shows the
    /// workspace again (the project console it led back to is gone, #3058).
    func testTheStripClosesTheScreen() async throws {
        let (vm, project) = try await loaded()
        vm.openProjectSetup(projectID: project.id)
        let before = vm.layout(projectID: project.id)
        let sut = try screen(vm, project).inspect()
        XCTAssertNoThrow(try sut.find(text: "Project setup"))
        try sut.find(button: "Close").tap()
        XCTAssertNil(vm.pageScreen(projectID: project.id))
        XCTAssertEqual(vm.layout(projectID: project.id), before, "the workspace as it was")
    }

    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        private let worktrees = WorktreeShotAnswers()

        func run(args: [String]) async throws -> Data {
            if args.starts(with: ["workbench", "worktree-cleanup"]) { return try await worktrees.answer(args) }
            if args.first == "instructions" {
                return Data("""
                    {"ok":true,"limit":1000,"global":{"session":"","procedure":""},\
                    "workbench":{"id":1,"session":"","procedure":""},"suggestions":[]}
                    """.utf8)
            }
            return Data(WorkbenchMethodologyFixtures.envelope.utf8)
        }

        func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
        func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
    }
}
