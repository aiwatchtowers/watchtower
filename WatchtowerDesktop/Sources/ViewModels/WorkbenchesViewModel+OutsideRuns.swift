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

    /// One look. A list or row read that fails is logged once per streak and
    /// changes nothing; the next look asks again.
    func adoptOutsideRuns() async {
        // The launch's client too: a host that did not answer then may be up
        // by now. A list connects again, and never starts a host.
        guard let center = terminalCenter, let host = center.sessionHost ?? center.sessionHostClient else { return }
        do {
            let listed = try await host.list()
            guard host.speaksV2, !Task.isCancelled else { return }
            center.sessionHost = host
            let live = listed.filter { !$0.exited && $0.scope == center.sessionHostScope }
            try await adoptOutsideRuns(Dictionary(grouping: live, by: \.row), center: center)
            outsideRunsFailing = false
        } catch {
            if !outsideRunsFailing, !Task.isCancelled {
                NSLog("WorkbenchesViewModel: could not look for runs started outside the app: %@", error.localizedDescription)
            }
            outsideRunsFailing = true
        }
    }

    private func adoptOutsideRuns(_ live: [Int64: [SessionHostSessionInfo]], center: TerminalCenter) async throws {
        // A row any window shows a run of is that window's.
        let candidates = live.filter { id, runs in isFreeForOutsideRun(id) && !runs.contains { $0.attached == true } }
        // The v1-host restart relaunches the rows of its list itself.
        guard !candidates.isEmpty, let restarting = hostRestartWaitingRows() else { return }
        let ids = Set(candidates.keys).subtracting(restarting)
        guard !ids.isEmpty else { return }
        let rows = try await dbPool.read { try TerminalSessionQueries.fetchNotDeleting($0, ids: ids) }
        var changed: Set<Int64> = []
        for row in rows {
            // From here to `adopt` nothing awaits: what was just checked holds.
            guard !Task.isCancelled, isFreeForOutsideRun(row.id),
                  let runs = candidates[row.id]?.sorted(by: { $0.startedAtMs > $1.startedAtMs }), let newest = runs.first else { continue }
            // A host older than `attached` cannot say whether another window
            // shows the run: then only a sub-session is taken, which no app starts.
            guard row.parentSessionID != nil || runs.allSatisfy({ $0.attached == false }) else { continue }
            center.adopt(row, info: newest)
            center.setExtraHostRuns(Array(runs.dropFirst()), row: row.id)
            if let projectID = row.projectID { changed.insert(projectID) }
        }
        for projectID in changed where terminalSessions[projectID] != nil { await loadSessions(projectID: projectID) }
    }

    /// Nothing of this app holds or changes the row: no run shown, launch,
    /// start, Start fresh or delete under way, and no other live run kept
    /// (or being stopped) for the owner (`extraHostRuns`, #1086).
    private func isFreeForOutsideRun(_ id: Int64) -> Bool {
        guard let center = terminalCenter else { return false }
        return center.states[id] != .running && center.pendingLaunches[id] == nil
            && center.unsettledFreshStarts[id] == nil && center.extraHostRuns[id] == nil
            && startingRows[id] == nil && !deletingSessionIDs.contains(id) && !closingDeletes.contains(id)
    }
}
