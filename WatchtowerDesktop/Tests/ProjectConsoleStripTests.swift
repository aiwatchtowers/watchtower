import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Watchman tab's strip (#2731 §4.2): how many of the project's
/// sessions are handed to the Watchman and who merges, as in force.
@MainActor
final class ProjectConsoleStripTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "ProjectConsoleStripTests-\(UUID().uuidString)"))
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    func testTheSummaryLine() {
        XCTAssertEqual(ProjectConsoleStrip.summary(handed: 0, merge: nil), "No sessions handed")
        XCTAssertEqual(ProjectConsoleStrip.summary(handed: 1, merge: nil), "1 session handed")
        XCTAssertEqual(ProjectConsoleStrip.summary(handed: 3, merge: .umbrella), "3 sessions handed · merge into umbrella")
        XCTAssertEqual(ProjectConsoleStrip.summary(handed: 2, merge: .umbrella), "2 sessions handed · merge into umbrella")
        XCTAssertEqual(ProjectConsoleStrip.summary(handed: 1, merge: .off), "1 session handed · you merge")
        XCTAssertEqual(ProjectConsoleStrip.summary(handed: 1, merge: .all), "1 session handed · merge into main")
    }

    /// The strip reads the project's sessions and the Watchman's arming and
    /// setup; a change of either is on the next body.
    func testTheStripFollowsTheSessionsAndTheMergeSetting() async throws {
        let (project, ids) = try await pool.write { db -> (Workbench, [Int64]) in
            let p = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
            let ids = try (1...4).map { n in
                try TerminalSessionQueries.create(db, .init(projectID: p, kind: .shell, title: "s\(n)",
                                                            folderPath: "/tmp/acme-web")).id
            }
            let project = try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
            return (project, ids)
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        let state = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, goal: .init(met: 0, total: 1))
        let center = WatchmanCenter(runner: ScriptedSetupRunner(settings: WatchmanSetupFixtures.settings(autoMerge: "all")),
                                    armings: Dictionary(uniqueKeysWithValues: ids.prefix(3).map { ($0, state) }))
        let rows = RowsBox()
        center.readProjectRows = { _ in rows.value }
        vm.watchman = center
        let text = { try ProjectConsoleStrip(vm: vm, project: project).inspect().find(ProjectConsoleSummary.self).text().string() }

        XCTAssertEqual(try text(), "No sessions handed", "no sessions read yet")
        _ = await vm.loadSessions(projectID: project.id)
        vm.terminalSessions[project.id] = vm.terminalSessions[project.id]?.filter { $0.id == ids[0] || $0.id == ids[3] }
        XCTAssertEqual(try text(), "1 session handed")

        await center.setup(workbench: project.id).load()
        XCTAssertEqual(try text(), "1 session handed · merge into main", "the default in force")
        _ = await vm.loadSessions(projectID: project.id)
        XCTAssertEqual(try text(), "3 sessions handed · merge into main")

        rows.value = WatchmanSetupFixtures.rows(autoMerge: "umbrella")
        await center.setup(workbench: project.id).load()
        XCTAssertEqual(try text(), "3 sessions handed · merge into umbrella")
        rows.value = WatchmanSetupFixtures.rows(autoMerge: "off")
        await center.setup(workbench: project.id).load()
        XCTAssertEqual(try text(), "3 sessions handed · you merge")
        withExtendedLifetime(center) {}
    }

    /// The gear and the ⋯ menu's Project Setup… open the screen.
    func testTheGearAndTheMenuOpenProjectSetup() async throws {
        let project = try await pool.write { db in
            let p = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
            return try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [p]))
        }
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        try ProjectConsoleStrip(vm: vm, project: project).inspect().find(button: "Project setup").tap()
        XCTAssertEqual(vm.pageScreen(projectID: project.id), .projectSetup)
        vm.closePageScreen(projectID: project.id)
        try ProjectConsoleStrip(vm: vm, project: project).inspect().find(button: "Project Setup…").tap()
        XCTAssertEqual(vm.pageScreen(projectID: project.id), .projectSetup)
    }

    private final class RowsBox: @unchecked Sendable {
        var value: WatchmanProjectRows? = WatchmanSetupFixtures.rows()
    }
}
