import Foundation
import GRDB
import WatchtowerCore

/// Runs the session host got from outside this app while it is open: a
/// sub-session an agent started (`start_session`), a session a message woke.
/// Until the app attaches to one, its row reads Not started and its hook
/// states are not trusted, so they are adopted as they appear, without a
/// click. Nothing is launched, focused or placed in the layout.
extension WorkbenchesViewModel {
    static let outsideRunsInterval: Duration = .seconds(2)

    /// Looks for such runs from the end of the launch's reattach until `stop`.
    func followOutsideRuns(every interval: Duration = WorkbenchesViewModel.outsideRunsInterval) {
        outsideRunsLoop?.cancel()
        outsideRunsLoop = Task { [weak self, hostReattach] in
            await hostReattach?.value
            while !Task.isCancelled {
                await self?.adoptOutsideRuns()
                try? await Task.sleep(for: interval)
                if self == nil { return }
            }
        }
    }

    /// One look. A list or row read that fails changes nothing; the next
    /// look asks again.
    func adoptOutsideRuns() async {
        guard let center = terminalCenter, let host = center.sessionHost, host.speaksV2,
              let listed = try? await host.list() else { return }
        let candidates = listed.filter { info in
            !info.exited && info.scope == center.sessionHostScope && info.attached != true
                && isFreeForOutsideRun(info.row)
        }
        // The v1-host restart relaunches the rows of its list itself.
        guard !candidates.isEmpty, let restarting = hostRestartWaitingRows() else { return }
        let ids = Set(candidates.map(\.row)).subtracting(restarting)
        guard !ids.isEmpty,
              let rows = try? await dbPool.read({ try TerminalSessionQueries.fetchNotDeleting($0, ids: ids) }) else { return }
        // A host older than `attached` cannot say whether another window
        // shows the run: then only a sub-session is taken, which no app starts.
        let unknown = Set(candidates.filter { $0.attached == nil }.map(\.row))
        var adopted: Set<Int64> = []
        for row in rows where !unknown.contains(row.id) || row.parentSessionID != nil {
            guard !Task.isCancelled, isFreeForOutsideRun(row.id) else { continue }
            let found = await center.adoptLiveHostRun(row) { [weak self] in
                !Task.isCancelled && self?.isFreeForOutsideRun(row.id) == true
            }
            if found == .shown, let projectID = row.projectID { adopted.insert(projectID) }
        }
        for projectID in adopted where terminalSessions[projectID] != nil { await loadSessions(projectID: projectID) }
    }

    /// Not running here, not being started by this app (its start attaches
    /// by itself) and not being deleted.
    private func isFreeForOutsideRun(_ id: Int64) -> Bool {
        terminalCenter?.states[id] != .running && startingRows[id] == nil
            && !pendingDeletes.ids.contains(id) && !closingDeletes.contains(id)
    }
}
