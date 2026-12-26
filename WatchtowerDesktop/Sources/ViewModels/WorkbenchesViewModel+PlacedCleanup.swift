import Foundation
import WatchtowerCore

/// The automatic end of a placed session (spec
/// 2026-10-14-session-worktrees-design.md §9, PROJ-18 amended): once the
/// agent of a finished row with a `worktree_branch` exits, #535's cleanup
/// runs through `SessionCleanupCenter` for exactly two items — the row's own
/// worktree and its `wt/` branch — and the removed worktree's local MCP entry
/// is forgotten. The agent cannot do it itself: its cwd is inside the
/// worktree, which keeps it.
///
/// It removes files without asking, so it never acts on anything else and
/// steps aside whenever another cleanup or a delete owns the row, or the row
/// is live again. Go keeps an item for every PROJ-18 catch and records why
/// (`cleanup_result`, the report's Cleanup line); a kept worktree waits for a
/// later cleanup. Nothing here is shown on the page: failures are logged.
extension WorkbenchesViewModel {
    /// The exit hook's part: starts the cleanup of session `id` in a run
    /// this view model owns (`placedCleanupRuns`), unless one runs already.
    /// Which rows qualify is decided inside the run, from a fresh read.
    func startPlacedCleanup(sessionID id: Int64) {
        guard sessionCleanup != nil, placedCleanupRuns[id] == nil else { return }
        placedCleanupRuns[id] = Task {
            await self.cleanUpPlacedWorktree(sessionID: id)
            self.placedCleanupRuns[id] = nil
        }
    }

    private func cleanUpPlacedWorktree(sessionID id: Int64) async {
        do {
            guard let row = try await dbPool.read({ try TerminalSessionQueries.fetch($0, id: id) }) else { return }
            await cleanUpPlacedWorktree(row)
        } catch {
            NSLog("WorkbenchesViewModel: reading session %lld for its worktree cleanup failed: %@",
                  id, error.localizedDescription)
        }
    }

    /// Cleans up finished placed session `row` after its agent exited: plans
    /// as for a closed terminal (`closingSession`), applies only the plan's
    /// pending removals among the row's own worktree and branch, and
    /// forgets that worktree's MCP entry once it was removed. Nothing for a
    /// row without `worktreeBranch` or a workbench, one not finished, one
    /// live again, or one another cleanup, the Clean Up screen or a delete
    /// owns — checked again right before the apply, with no suspension
    /// between that check and the apply's start. While another cleanup apply
    /// of the workbench runs (one per workbench, spec 2026-10-26 §3.2) it
    /// waits for that apply to end and then tries once more, planning
    /// afresh.
    func cleanUpPlacedWorktree(_ row: TerminalSession) async {
        guard await cleanUpPlacedWorktreeOnce(row) == .blockedByApply, let workbenchID = row.projectID else { return }
        placedCleanupWaitsForApply(row.id)
        guard await awaitCleanupApplies(projectID: workbenchID, except: row.id) else {
            NSLog("WorkbenchesViewModel: session %lld's worktree cleanup waits for a later cleanup: "
                + "another cleanup of its workbench still runs", row.id)
            return
        }
        if await cleanUpPlacedWorktreeOnce(row) == .blockedByApply {
            NSLog("WorkbenchesViewModel: session %lld's worktree cleanup waits for a later cleanup: "
                + "another cleanup of its workbench started first", row.id)
        }
    }

    enum PlacedCleanupOutcome { case ended, blockedByApply }

    private func cleanUpPlacedWorktreeOnce(_ row: TerminalSession) async -> PlacedCleanupOutcome {
        guard let branch = row.worktreeBranch, let workbenchID = row.projectID, let center = sessionCleanup else {
            return .ended
        }
        let scope = SessionCleanupScope.session(row.id)
        guard await isStillFinished(row.id), mayCleanUpPlaced(row, center: center, phase: .idle) else { return .ended }
        guard !cleanupApplyRuns(projectID: workbenchID) else { return .blockedByApply }
        // Nil: the plan was ignored or another run took
        // the scope over — its phase is not this run's to touch. Automatic
        // (#2987 §3.1): under caches_only or leave Go keeps the worktree
        // and branch, so placedCleanupItems finds nothing to remove.
        guard let serial = await center.planCleanup(
            sessionID: row.id, workbenchID: workbenchID, closingSession: true, automatic: true
        )
        else { return .ended }
        let planned = center.cleanupPhase(for: scope)
        guard case let .ready(plan) = planned else {
            if case let .failed(message) = planned {
                NSLog("WorkbenchesViewModel: planning session %lld's worktree cleanup failed: %@", row.id, message)
                if center.latestRun(for: scope) == serial { center.forgetCleanup(scope) }
            }
            return .ended
        }
        let items = Self.placedCleanupItems(in: plan, folderPath: row.folderPath, branch: branch)
        let finished = !items.isEmpty ? await isStillFinished(row.id) : false
        // No await from here to the apply's start: every guard holds then.
        guard center.latestRun(for: scope) == serial else { return .ended }
        guard finished, mayCleanUpPlaced(row, center: center, phase: planned) else {
            center.forgetCleanup(scope)
            return .ended
        }
        // Another apply of the workbench started while this one planned:
        // the center would refuse this apply, so wait for that one instead.
        guard !cleanupApplyRuns(projectID: workbenchID) else {
            center.forgetCleanup(scope)
            return .blockedByApply
        }
        // The row is busy only once the workbench's slot is this apply's: a
        // wait behind a background cleanup (board #1716) leaves it free, so
        // a delete then still works — and the guards are checked again
        // there, so a row deleted or reopened meanwhile is left alone.
        var began = false
        // The apply re-reads the mode (automatic), so a switch since the plan wins.
        let ok = await center.applyCleanup(
            sessionID: row.id, workbenchID: workbenchID, items: items.map(\.key), automatic: true
        ) {
            guard mayCleanUpPlaced(row, center: center, phase: .applying) else { return false }
            cleaningUpSessions.insert(row.id)
            began = true
            return true
        }
        guard began else { return .ended }
        // Nobody else marks a row busy while it is (the Clean Up screen's
        // apply refuses a busy row), so this flag is this run's.
        cleaningUpSessions.remove(row.id)
        let applied = center.cleanupPhase(for: scope)
        if !ok {
            NSLog("WorkbenchesViewModel: session %lld's worktree cleanup failed: %@",
                  row.id, center.failureText(for: scope) ?? "unknown error")
        }
        if case let .done(result) = applied, let tree = items.first(where: { $0.kind == .worktree }),
           result.items.contains(where: { $0.key == tree.key && $0.done }) {
            await forgetPlacedWorktree(String(tree.key.dropFirst(Self.worktreeKeyPrefix.count)), workbenchID: workbenchID)
        }
        if center.cleanupPhase(for: scope) == applied { center.forgetCleanup(scope) }
        await loadCleanupRecord(sessionID: row.id)
        return .ended
    }

    /// Waits for the cleanup applies of workbench `projectID` this view
    /// model runs — the Clean Up screen's, another row's automatic cleanup
    /// while it applies (`except` is this row's own) — to end; a deleted
    /// session's background cleanup is waited for by the apply itself (the
    /// workbench's slot, board #1716). True
    /// once none runs; false when one still runs that no task here owns.
    private func awaitCleanupApplies(projectID: Int64, except id: Int64) async -> Bool {
        while cleanupApplyRuns(projectID: projectID) {
            var runs: [Task<Void, Never>] = []
            if let screen = sweepRuns[projectID] { runs.append(Task { _ = await screen.value }) }
            // Only another row's run that applies now (its row is busy): one
            // waiting like this one is never waited for, so two never wait
            // on each other.
            runs += placedCleanupRuns.filter { $0.key != id && cleaningUpSessions.contains($0.key) }.map(\.value)
            guard !runs.isEmpty else { return false }
            for run in runs { await run.value }
        }
        return true
    }

    private static let worktreeKeyPrefix = "worktree:"

    /// The plan's pending removals among the session's own two items: the
    /// worktree whose root is exactly the worktree top of `folderPath`
    /// (`SessionStartPlacement.worktreeTop`; none outside one — never an
    /// enclosing worktree) and `branch:<branch>`.
    private static func placedCleanupItems(
        in plan: SessionCleanupPlan, folderPath: String, branch: String
    ) -> [SessionCleanupItem] {
        guard let top = SessionStartPlacement.worktreeTop(ofCwd: folderPath) else { return [] }
        let own = plan.items.first { $0.kind == .worktree && $0.key == worktreeKeyPrefix + top }
        let ownBranch = plan.items.first { $0.kind == .branch && $0.key == "branch:\(branch)" }
        return [own, ownBranch].compactMap { $0 }.filter(\.isPendingRemoval)
    }

    /// Whether row `id` is finished, read fresh. A failed read is logged and
    /// counts as not finished.
    private func isStillFinished(_ id: Int64) async -> Bool {
        do {
            return try await dbPool.read { try TerminalSessionQueries.isFinished($0, id: id) }
        } catch {
            NSLog("WorkbenchesViewModel: reading whether session %lld finished failed: %@", id, error.localizedDescription)
            return false
        }
    }

    /// Whether nothing else holds `row` now: its terminal is not live, its
    /// workbench is not being deleted, no other cleanup, Clean Up screen or delete
    /// owns it, and its scope is in `phase` (what this run left there).
    /// Synchronous, so a caller can act on the answer before anything
    /// else runs.
    private func mayCleanUpPlaced(_ row: TerminalSession, center: SessionCleanupCenter, phase: SessionCleanupPhase) -> Bool {
        let id = row.id
        return terminalCenter?.liveIDs.contains(id) != true && deletingWorkbenchID != row.projectID
            && !cleaningUpSessions.contains(id) && !closedForCleanup.contains(id) && !cleanupScreenShows(sessionID: id)
            && !closingDeletes.contains(id) && !pendingDeletes.ids.contains(id)
            && center.cleanupPhase(for: .session(id)) == phase
    }

    /// Drops the removed worktree at `root` from the workbench's local MCP
    /// registrations. Best effort: a failure is logged, never shown.
    private func forgetPlacedWorktree(_ root: String, workbenchID: Int64) async {
        guard let cli else { return }
        do {
            let result = try await cli.worktreeForget(projectID: workbenchID, path: root)
            if !result.error.isEmpty {
                NSLog("WorkbenchesViewModel: forgetting worktree %@ failed: %@", root, result.error)
            }
        } catch {
            NSLog("WorkbenchesViewModel: forgetting worktree %@ failed: %@", root, error.localizedDescription)
        }
    }
}
