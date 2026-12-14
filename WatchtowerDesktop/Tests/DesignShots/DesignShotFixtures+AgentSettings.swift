import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Project setup (#2731, Agent Settings before it, board #1150) under the title row, on a wide
/// window, with the CLI's pinned answers: the methodology envelope, an
/// instructions state with one suggestion, and the Automations section
/// (#2596) over three folders — `acme-app` (main, Only on This Mac, two
/// recipes still in git), `acme-docs` (In Git) and `notes` (not git).
@MainActor
enum AgentSettingsShotFixtures {
    private static var poolPath: String?
    private static var built: (vm: WorkbenchesViewModel, project: Workbench, automations: FolderAutomationsViewModel)?
    /// The screen reads `AppState` (Edit in Settings).
    private static let appState = AppState(workbenchDefaults: AppState.isolatedDefaults)

    static func cleanUp() {
        if let poolPath { TestDatabase.cleanup(path: poolPath) }
        poolPath = nil
        built = nil
    }

    static func screen() -> AnyView {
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
                ProjectSetupScreen(vm: state.vm, project: state.project, automations: state.automations)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .detailBackground()
            .environment(appState))
        } catch {
            return DesignShotFixtures.failure(error)
        }
    }

    private static func build() throws -> (vm: WorkbenchesViewModel, project: Workbench, automations: FolderAutomationsViewModel) {
        let (pool, path) = try TestDatabase.createPool()
        poolPath = path
        let (project, states) = try pool.write { db in
            let id = try TestDatabase.insertWorkbench(db, name: "acme-app", folder: "/tmp/acme-app")
            var states: [Int64: String] = [:]
            if let home = try Int64.fetchOne(db, sql: "SELECT id FROM workbench_folders WHERE workbench_id = ?", arguments: [id]) {
                states[home] = automationsJSON(home, "local", tracked: true)
            }
            for (position, name, state) in [(1, "acme-docs", "git"), (2, "notes", "not_git")] {
                try db.execute(
                    sql: "INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, ?, ?, 'owner', ?)",
                    arguments: [id, "/tmp/\(name)", position, name]
                )
                states[db.lastInsertedRowID] = automationsJSON(db.lastInsertedRowID, state, tracked: false)
            }
            let project = try XCTUnwrap(try Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
            return (project, states)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let cli = WorkbenchCLI(runner: Runner(automations: states))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: cli, defaults: defaults)
        let automations = FolderAutomationsViewModel(cli: cli)
        vm.selectedWorkbenchID = project.id
        // Loaded the app's way, through the fake CLI, before the shot.
        Task { @MainActor [vm] in
            await vm.loadMethodology(projectID: project.id)
            await vm.loadInstructions(projectID: project.id)
            await vm.loadWorktreeCleanup(projectID: project.id)
            await vm.loadBenchFolders(projectID: project.id)
            if let folders = vm.benchFolders[project.id] {
                await automations.load(workbenchID: project.id, folders: folders)
            }
        }
        let deadline = Date().addingTimeInterval(5)
        while vm.methodology[project.id] == nil || vm.instructions[project.id] == nil || vm.worktreeDisk[project.id] == nil
                || automations.rows.count < 3,
              Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        XCTAssertNotNil(vm.methodology[project.id], "the methodology state loaded")
        XCTAssertNotNil(vm.instructions[project.id], "the instructions state loaded")
        XCTAssertEqual(automations.rows.count, 3, "every folder's automations state loaded")
        vm.openProjectSetup(projectID: project.id)
        return (vm, project, automations)
    }

    nonisolated private static func automationsJSON(_ folderID: Int64, _ state: String, tracked: Bool) -> String {
        let recipes = tracked ? #"".watchtower/automations/deploy.md",".watchtower/automations/triage.md""# : ""
        return #"{"folder_id":\#(folderID),"state":"\#(state)","tracked":[\#(recipes)],"staged_removal":[],"untracked":[]}"#
    }

    nonisolated private static func instructions(_ id: Int64) -> String {
        """
        {"ok":true,"limit":1000,"global":{"session":"Reply in the language of the owner.","procedure":""},\
        "workbench":{"id":\(id),"session":"Run make lint-diff before handing a task back.","procedure":""},\
        "suggestions":[{"id":4,"text":"Check the diff before you commit","field":"procedure","workbench_id":\(id),\
        "session_count":3,"workbench_count":1,"first_seen_at":"2026-10-11T08:00:00Z",\
        "last_seen_at":"2026-10-16T09:30:00Z"}]}
        """
    }

    /// The screen's own loads answer with the same pinned states.
    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        /// `workbench folder automations` per folder id.
        let automations: [Int64: String]

        init(automations: [Int64: String]) { self.automations = automations }

        func run(args: [String]) async throws -> Data {
            if args.starts(with: ["workbench", "folder", "automations"]) {
                let id = args.firstIndex(of: "--folder").flatMap { Int64(args[$0 + 1]) } ?? 0
                return Data((automations[id] ?? "{}").utf8)
            }
            if args.starts(with: ["workbench", "worktree-cleanup"]) {
                let id = args.count > 2 ? Int64(args[2]) ?? 1 : 1
                return try WorktreeCleanupShotFixtures.answer(args, workbenchID: id)
            }
            if args.first == "instructions" {
                let id = args.firstIndex(of: "--workbench").flatMap { $0 + 1 < args.count ? Int64(args[$0 + 1]) : nil } ?? 1
                return Data(AgentSettingsShotFixtures.instructions(id).utf8)
            }
            return Data(WorkbenchMethodologyFixtures.envelope.utf8)
        }

        func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
        func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
    }
}
