import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The project's Watchman tab (#2731 §4.2) under the title row: Session |
/// Board | Watchman lit, two of acme-web's three sessions handed, merge
/// into umbrella. The feed lands with Task 12; the placeholder stands in.
@MainActor
enum ConsoleShotFixtures {
    private static var poolPath: String?
    private static var built: (vm: WorkbenchesViewModel, project: Workbench, center: WatchmanCenter)?
    private static let appState = AppState(workbenchDefaults: AppState.isolatedDefaults)

    static func cleanUp() {
        if let poolPath { TestDatabase.cleanup(path: poolPath) }
        poolPath = nil
        built = nil
    }

    static func tab() -> AnyView {
        do {
            let state = try built ?? build()
            built = state
            return AnyView(VStack(spacing: 0) {
                HStack(spacing: Spacing.regular) {
                    Text(state.project.name).font(.headline)
                    WorkbenchHeaderControls(vm: state.vm, project: state.project, onDelete: {}, onCleanUpOldWorktrees: {})
                }
                .padding(.horizontal, Spacing.medium)
                .padding(.vertical, Spacing.regular)
                .overlay(alignment: .bottom) {
                    Rectangle().fill(Stroke.hairlineColor).frame(height: Stroke.hairline)
                }
                WorkbenchCoveredWorkspace(vm: state.vm, project: state.project)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .detailBackground()
            .environment(appState))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func build() throws -> (vm: WorkbenchesViewModel, project: Workbench, center: WatchmanCenter) {
        let (pool, path) = try TestDatabase.createPool()
        poolPath = path
        let (project, ids) = try pool.write { db -> (Workbench, [Int64]) in
            let id = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
            let ids = try ["Billing export", "Invoice PDF layout", "Search index"].map { title in
                try TerminalSessionQueries.create(db, .init(projectID: id, kind: .shell, title: title,
                                                            folderPath: "/tmp/acme-web")).id
            }
            let project = try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
            return (project, ids)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        let handed = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, goal: .init(met: 2, total: 3))
        let center = WatchmanCenter(runner: ScriptedSetupRunner(settings: WatchmanSetupFixtures.settings(workbench: project.id)),
                                    armings: [ids[1]: handed, ids[2]: handed])
        center.readProjectRows = { _ in WatchmanSetupFixtures.rows(autoMerge: "umbrella") }
        vm.watchman = center
        vm.selectedWorkbenchID = project.id
        let setup = center.setup(workbench: project.id)
        Task { @MainActor [vm] in
            _ = await vm.loadSessions(projectID: project.id)
            await setup.load()
        }
        let deadline = Date().addingTimeInterval(5)
        while vm.terminalSessions[project.id] == nil || setup.mergeChoice == nil, Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        XCTAssertNotNil(vm.terminalSessions[project.id], "the sessions loaded")
        XCTAssertNotNil(setup.mergeChoice, "the setup loaded")
        var layout = WorkspaceLayout.default
        layout.showWorkbenchView(.console)
        vm.setLayout(layout, projectID: project.id)
        return (vm, project, center)
    }
}
