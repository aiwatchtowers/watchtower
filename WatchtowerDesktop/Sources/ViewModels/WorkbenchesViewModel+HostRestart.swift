import Foundation
import GRDB
import WatchtowerCore

/// The workbench side of the one-time v1-host restart (`HostRestartStep`,
/// go hub spec §8 p. 4b): the launch's reattach and attachment sweep read
/// the restart list, and a listed row relaunches with resume.
extension WorkbenchesViewModel {
    static let hostRestartDidNotStart = "[Watchtower] This session did not restart after the update."
    static func hostRestartHomeUnchecked(_ agent: AgentKind) -> String {
        "Could not check \(agent.displayName)'s saved sessions: \(agent.displayName)'s home folder is not known."
    }

    // MARK: Reattach and sweep

    /// What the launch's reattach may touch of the host's runs. A row in
    /// the restart list is the restart step's: its exited run (one killed
    /// before an interruption, or its relaunch that ended) is forgotten
    /// here and never adopted, so it is never reported as a natural exit
    /// and no PROJ-18 cleanup runs on it; its run on a v1 host is left for
    /// the step to stop; its run on a v2 host is the relaunched one and is
    /// adopted. An unreadable list leaves every exited run of this
    /// workspace alone (which rows it names is unknown).
    func runsLeftForReattach(_ listed: [SessionHostSessionInfo], host: SessionHostClient) async -> [SessionHostSessionInfo] {
        guard let url = hostRestartListURL, let center = terminalCenter else { return listed }
        let scope = center.sessionHostScope
        let isMine = { (info: SessionHostSessionInfo) in info.scope.isEmpty || info.scope == scope }
        switch HostRestartList.stored(at: url) {
        case .absent:
            return listed
        case .unreadable:
            return listed.filter { !(isMine($0) && $0.exited) }
        case let .list(list):
            let rows = Set(list.rows(in: scope).map(\.rowID))
            var kept: [SessionHostSessionInfo] = []
            for info in listed {
                guard isMine(info), rows.contains(info.row) else {
                    kept.append(info)
                    continue
                }
                if info.exited {
                    await host.forget(row: info.row, run: info.run)
                } else if host.speaksV2 {
                    kept.append(info)
                }
            }
            return kept
        }
    }

    /// This workspace's rows the restart list still holds; nil when the list
    /// cannot be read (the caller then keeps everything).
    func hostRestartWaitingRows() -> Set<Int64>? {
        guard let url = hostRestartListURL, let center = terminalCenter else { return [] }
        switch HostRestartList.stored(at: url) {
        case .absent: return []
        case .unreadable: return nil
        case let .list(list): return Set(list.rows(in: center.sessionHostScope).map(\.rowID))
        }
    }

    // MARK: Relaunch

    /// The rows of these ids that still exist in this workspace, by id.
    func hostRestartRows(_ ids: [Int64]) async throws -> [Int64: TerminalSession] {
        try await dbPool.read { db in
            var found: [Int64: TerminalSession] = [:]
            for id in Set(ids) {
                if let row = try TerminalSessionQueries.fetch(db, id: id) { found[id] = row }
            }
            return found
        }
    }

    /// Relaunches a listed row with resume (Claude `--resume`, Codex
    /// `resume`) in the background. A row with no conversation to resume is
    /// never started anew: it ends in the resume-failure state (Start fresh
    /// offered). A launch that does not run leaves the row stopped with its
    /// reason in the pane (`refuseLaunch`); nothing here is an exit of the
    /// session's own, so no PROJ-18 cleanup follows. When the row could not
    /// even be read, or another open of it is still under way, it is
    /// `notYet`: it stays in the list for a Retry.
    func relaunchAfterHostRestart(rowID: Int64) async -> HostRestartRelaunch {
        guard let center = terminalCenter else { return .notYet(Self.hostRestartDidNotStart) }
        let fetched: TerminalSession?
        do {
            fetched = try await dbPool.read { try TerminalSessionQueries.fetch($0, id: rowID) }
        } catch {
            return .notYet("Could not read the session: \(error.localizedDescription)")
        }
        guard let row = fetched else { return .rowGone }
        if center.liveIDs.contains(row.id) { return .launched }
        let conversation = await hasConversationToResume(row, center: center)
        if let elsewhere = openedMeanwhile(row, center: center) { return elsewhere }
        switch conversation {
        case let .failure(failure):
            center.refuseLaunch(row, reason: failure.reason)
            return .failed(failure.reason)
        case .success(false):
            center.showResumeFailure(row)
            resumeFailed.insert(row.id)
            await loadSessions(projectID: row.projectID)
            return .noConversation
        case .success(true):
            break
        }
        await open(row, placement: .background)
        if let done = openedMeanwhile(row, center: center) { return done }
        if case let .unavailable(reason)? = center.states[row.id] { return .failed(reason) }
        center.refuseLaunch(row, reason: Self.hostRestartDidNotStart)
        return .failed(Self.hostRestartDidNotStart)
    }

    /// The row runs, or an open of the owner's is bringing it up (it then may
    /// still fail): not decided, so it stays in the list. nil when neither.
    private func openedMeanwhile(_ row: TerminalSession, center: TerminalCenter) -> HostRestartRelaunch? {
        if center.liveIDs.contains(row.id) { return .launched }
        return center.isLaunching(row.id) ? .notYet("This session is being opened.") : nil
    }

    /// Whether the row's agent has a conversation to resume: for an agent
    /// whose id the app chooses, `TerminalCenter.hasConversation` (its
    /// transcript, or its valid stored id when it has no transcript to look
    /// up), else the agent's own (Codex's rollout at its stored path, else in
    /// the login shell's home; a transcript at its stored path alone where
    /// that is all there is, `looksUpStoredPathAlone`). A check that could
    /// not look is a failure with its reason, never "no conversation". A shell has nothing to resume and
    /// just opens; a kind this build does not know runs nothing (A7b).
    private func hasConversationToResume(
        _ row: TerminalSession, center: TerminalCenter
    ) async -> Result<Bool, HostRestartCheckFailure> {
        switch row.kind {
        case .shell:
            return .success(true)
        case let .unsupported(raw):
            return .failure(HostRestartCheckFailure(TerminalSession.Kind.unsupportedMessage(raw)))
        case let .agent(agent):
            do {
                if agent.session.caps.appSessionID { return .success(try center.hasConversation(row)) }
                if try center.resumesStoredID(row, home: nil) { return .success(true) }
                if agent.session.looksUpStoredPathAlone { return .success(false) }
                guard let home = await resolveAgentHome(agent) else {
                    return .failure(HostRestartCheckFailure(Self.hostRestartHomeUnchecked(agent)))
                }
                return .success(try center.resumesStoredID(row, home: home))
            } catch {
                return .failure(HostRestartCheckFailure(
                    "Could not check \(agent.displayName)'s saved sessions: \(error.localizedDescription)"))
            }
        }
    }
}

/// A conversation check that could not answer (not "no conversation").
struct HostRestartCheckFailure: Error {
    let reason: String
    init(_ reason: String) { self.reason = reason }
}
