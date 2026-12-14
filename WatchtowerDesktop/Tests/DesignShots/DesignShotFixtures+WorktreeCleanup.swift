import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Project setup's Worktrees section (#2987) on `acme`: detected rows, one
/// added by an agent and one by the owner, the disk line (idle count, caches
/// of the total); an empty list with a long refusal under the add field; an
/// off row that is not detected now.
@MainActor
enum WorktreeCleanupShotFixtures {
    private static var poolPath: String?

    /// The default state: detected rows plus one added by an agent and one by the owner.
    static let sampleFolders: [WorktreeCacheFolder] = [
        .init(path: ".build", source: "detected", label: "Swift package", marker: "Package.swift", detected: true),
        .init(path: "node_modules", source: "detected", label: "Node", marker: "package.json", detected: true),
        .init(path: "DerivedData", source: "detected", label: "Xcode build", byContent: true, detected: true),
        .init(path: ".derived-mobile", source: "added", addedBy: "agent", session: "Phone tabs",
              addedAt: "2026-12-12T10:00:00Z"),
        .init(path: ".cache", source: "added", addedBy: "owner", addedAt: "2026-12-11T09:00:00Z")
    ]

    static let sampleDisk = WorktreeDisk(
        worktrees: 14, idle: 9, cacheBytes: 33_285_996_544, totalBytes: 50_465_865_728, partial: false)

    /// What `watchtower workbench worktree-cleanup <id> [--disk] --json` answers in the
    /// shots that draw the whole Project setup screen.
    nonisolated static func answer(_ args: [String], workbenchID: Int64) throws -> Data {
        if args.contains("--disk") { return try JSONEncoder().encode(sampleDisk) }
        return try JSONEncoder().encode(WorktreeCleanupSettings(workbenchID: workbenchID, folders: sampleFolders))
    }

    static let shots: [DesignShot] = [
        DesignShot(name: "project-setup-worktrees", prepare: {
            try await section(folders: sampleFolders, mode: .removeMerged)
        }, size: NSSize(width: 760, height: 760)),
        DesignShot(name: "project-setup-worktrees-empty", prepare: {
            try await section(
                folders: [], mode: .cachesOnly,
                refusal: "git could not be asked whether src/generated is ignored: exit status 128: fatal: not a git "
                    + "repository (or any of the parent directories): .git. Nothing was saved.",
                draft: "src/generated")
        }, size: NSSize(width: 760, height: 620)),
        DesignShot(name: "project-setup-worktrees-off", prepare: {
            try await section(
                folders: [
                    .init(path: ".venv", source: "detected", label: "Python", marker: "pyproject.toml", enabled: false, detected: true),
                    .init(path: ".pytest_cache", source: "detected", label: "Python", marker: "pyproject.toml", detected: true),
                    .init(path: "target", source: "detected", label: "Rust or Maven", enabled: false, detected: false)
                ],
                mode: .leave, partial: true)
        }, size: NSSize(width: 760, height: 700))
    ]

    static func cleanUp() {
        if let poolPath { TestDatabase.cleanup(path: poolPath) }
        poolPath = nil
    }

    private static func section(
        folders: [WorktreeCacheFolder],
        mode: WorktreeCleanupMode,
        refusal: String? = nil,
        draft: String = "",
        partial: Bool = false
    ) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        if let poolPath { TestDatabase.cleanup(path: poolPath) }
        poolPath = path
        let pid = try await pool.write { try TestDatabase.insertWorkbench($0, name: "acme-app", folder: "/tmp/acme-app") }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let settings = WorktreeCleanupSettings(
            workbenchID: pid, mode: mode.rawValue, modeIsDefault: mode == .removeMerged, folders: folders)
        let disk = WorktreeDisk(
            worktrees: 14, idle: 9, cacheBytes: 33_285_996_544, totalBytes: 50_465_865_728, partial: partial)
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: ShotRunner(settings: settings, disk: disk)),
                                      defaults: defaults)
        // What the section reads on appearing, loaded first so the shot is not a spinner.
        await vm.loadWorktreeCleanup(projectID: pid)
        vm.worktreeCleanupRefusals[pid] = refusal
        return AnyView(
            VStack(alignment: .leading, spacing: Spacing.large) {
                Text("Worktrees").font(.title3.weight(.semibold))
                Text(ProjectSetupScreen.worktreesSubtitle).font(.caption).foregroundStyle(.secondary)
                ProjectSetupWorktreesSection(vm: vm, projectID: pid, initialDraft: draft)
            }
            .frame(width: ProjectSetupScreen.maxWidth, alignment: .leading)
            .padding(Spacing.page)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .detailBackground()
            .environment(AppState(workbenchDefaults: AppState.isolatedDefaults)))
    }
}

/// The CLI's pinned answers: the settings, and the disk counts for `--disk`.
private struct ShotRunner: CLIRunnerProtocol {
    let settings: WorktreeCleanupSettings
    let disk: WorktreeDisk

    func run(args: [String]) async throws -> Data {
        args.contains("--disk") ? try JSONEncoder().encode(disk) : try JSONEncoder().encode(settings)
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
}
