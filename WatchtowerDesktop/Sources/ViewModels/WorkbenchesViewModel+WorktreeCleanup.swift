import Foundation
import WatchtowerCore

/// Project setup's Worktrees section (#2987 spec §4.5): reads and writes go
/// through `watchtower workbench worktree-cleanup`; the screen shows what the
/// CLI last answered.
extension WorkbenchesViewModel {
    static let cliMissing = "The watchtower command-line tool is not available."

    /// Reads the settings, then the disk counts (lazily, after the settings).
    /// Cancelling the caller (the section left) stops both and stores nothing
    /// more.
    func loadWorktreeCleanup(projectID: Int64) async {
        guard let cli else {
            worktreeCleanupErrors[projectID] = Self.cliMissing
            return
        }
        do {
            let state = try await cli.worktreeCleanup(projectID: projectID)
            try Task.checkCancellation()
            worktreeCleanup[projectID] = state
            worktreeCleanupErrors[projectID] = nil
        } catch is CancellationError {
            return
        } catch {
            worktreeCleanupErrors[projectID] = Self.boardColumnsMessage(error)
        }
        guard worktreeCleanup[projectID] != nil else { return }
        worktreeDisk[projectID] = nil
        do {
            let disk = try await cli.worktreeDisk(projectID: projectID)
            try Task.checkCancellation()
            worktreeDisk[projectID] = disk
        } catch {
            // The line stays "—"; the counts are a courtesy, not a setting.
        }
    }

    /// One write. The state becomes the CLI's answer; a refusal (its text kept
    /// for the add field) writes nothing; a failure keeps the stored rows and
    /// shows the error. True when the write was applied.
    @discardableResult
    func setWorktreeCleanup(projectID: Int64, change: WorktreeCleanupChange) async -> Bool {
        guard let cli else {
            worktreeCleanupErrors[projectID] = Self.cliMissing
            return false
        }
        do {
            let state = try await cli.setWorktreeCleanup(projectID: projectID, change: change)
            worktreeCleanup[projectID] = state
            worktreeCleanupErrors[projectID] = nil
            worktreeCleanupRefusals[projectID] = state.refused?.message
            return state.refused == nil
        } catch is CancellationError {
            return false
        } catch {
            worktreeCleanupErrors[projectID] = Self.boardColumnsMessage(error)
            return false
        }
    }
}
