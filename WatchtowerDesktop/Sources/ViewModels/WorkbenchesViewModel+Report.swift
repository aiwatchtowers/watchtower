import Foundation
import WatchtowerCore

/// What the Session view shows (`WorkbenchesViewModel.reportPane`).
enum SessionReportPane: Equatable {
    /// No `claude` session to report on: none picked yet, the one picked
    /// was deleted, or a shell.
    case pickSession
    /// The first run has not answered yet.
    case loading(TerminalSession)
    /// The first run failed: nothing to keep, only its error line.
    case failed(TerminalSession, error: String)
    /// A report; `staleError` is the error line of the run after it.
    case report(TerminalSession, SessionReport, staleError: String?)
}

/// The workbench session report (spec 2026-10-03-workbench-session-report
/// Part 7): the session rows' report line and the Session view, read from
/// `SessionReportCenter`.
extension WorkbenchesViewModel {
    typealias SummarySnapshot = SessionReportCenter.Snapshot<[Int64: SessionReportSummary]>
    typealias ReportSnapshot = SessionReportCenter.Snapshot<SessionReport>

    // MARK: - Session rows

    /// A workbench session row's report line, "#314 · 14/15 · PR #147 open";
    /// nil when its workbench's summary has no line for it.
    func reportLine(sessionID: Int64, projectID: Int64) -> String? {
        Self.reportLine(sessionReports?.summaries[projectID], sessionID: sessionID)
    }

    /// The line from `snapshot`: the last good summary, marked stale when the
    /// run after it failed. Nil before any run succeeded, for a session the
    /// summary does not list, or when there is nothing to say.
    static func reportLine(_ snapshot: SummarySnapshot?, sessionID: Int64) -> String? {
        guard let snapshot, let summary = snapshot.value?[sessionID] else { return nil }
        let caption = SessionReportPresentation.rowCaption(summary, stale: snapshot.isStale)
        return caption.isEmpty ? nil : caption
    }

    /// The row's mini progress bar, done / total (spec Part 1); nil when the
    /// summary has no line for the session or nothing is in scope. A stale
    /// summary keeps the last value, like the line.
    func reportProgress(sessionID: Int64, projectID: Int64) -> Double? {
        Self.reportProgress(sessionReports?.summaries[projectID], sessionID: sessionID)
    }

    static func reportProgress(_ snapshot: SummarySnapshot?, sessionID: Int64) -> Double? {
        guard let summary = snapshot?.value?[sessionID], summary.total > 0 else { return nil }
        return min(max(Double(summary.done) / Double(summary.total), 0), 1)
    }

    /// The mini bar's merged share, drawn after the done share (board #986):
    /// tasks not done whose branch is merged into their parent's; 0 when
    /// none is, or the summary has no line for the session.
    func reportMergedProgress(sessionID: Int64, projectID: Int64) -> Double {
        Self.reportMergedProgress(sessionReports?.summaries[projectID], sessionID: sessionID)
    }

    static func reportMergedProgress(_ snapshot: SummarySnapshot?, sessionID: Int64) -> Double {
        guard let summary = snapshot?.value?[sessionID] else { return 0 }
        return SessionReportPresentation.mergedFraction(merged: summary.merged, total: summary.total)
    }

    /// A workbench's session rows came on screen (the panel): their list
    /// reloads and the center runs their report lines once more.
    func sessionRowsAppeared(projectID: Int64) async {
        sessionReports?.refresh(workbench: projectID)
        await loadSessions(projectID: projectID)
    }

    /// The board tree behind the row menu's **Session Target ▸**; a failed
    /// read keeps the last tree.
    func loadSessionTargetRoots(projectID: Int64) async {
        do {
            sessionTargetRoots[projectID] = try await dbPool.read { try WorkbenchQueries.board($0, projectID: projectID) }
        } catch {
            NSLog("WorkbenchesViewModel: could not read the board of workbench %lld for the session target menu: %@",
                  projectID, error.localizedDescription)
        }
    }

    /// **Session Target ▸** (board #1352): binds `session` to `targetID`
    /// (nil = back to counting what it touched) through the CLI, then the
    /// rows and the report lines reload. A refusal lands in `sessionTargetError`.
    func setSessionTarget(_ session: TerminalSession, targetID: Int64?) async {
        guard let cli else {
            sessionTargetError = SessionTargetMenu.failureLine(Self.cliMissingMessage)
            return
        }
        do {
            try await cli.setSessionTarget(sessionID: session.id, targetID: targetID)
            sessionTargetError = nil
        } catch {
            sessionTargetError = SessionTargetMenu.failureLine(Self.sessionTargetStderr(error))
            return
        }
        if let projectID = session.projectID {
            sessionReports?.refresh(workbench: projectID)
            await loadSessions(projectID: projectID)
        }
    }

    private static func sessionTargetStderr(_ error: Error) -> String {
        if case let CLIRunnerError.nonZeroExit(code, stderr) = error {
            let text = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? "watchtower exited with code \(code)" : text
        }
        return error.localizedDescription
    }

    // MARK: - Session view

    /// The agent session a Session view on `sessionID` reports on; nil
    /// when that row is gone or is a shell. A Not fully cleaned row (board
    /// #1716) counts: opening it shows its report.
    func reportSession(_ sessionID: Int64, projectID: Int64) -> TerminalSession? {
        (session(sessionID, projectID: projectID) ?? notFullyCleanedSession(sessionID, projectID: projectID))
            .flatMap { $0.kind.isAgent ? $0 : nil }
    }

    /// What the Session view on `sessionID` shows now.
    func reportPane(sessionID: Int64, projectID: Int64) -> SessionReportPane {
        let session = reportSession(sessionID, projectID: projectID)
        return Self.reportPane(session: session, snapshot: session.flatMap { sessionReports?.reports[$0.id] })
    }

    static func reportPane(session: TerminalSession?, snapshot: ReportSnapshot?) -> SessionReportPane {
        guard let session else { return .pickSession }
        if let report = snapshot?.value { return .report(session, report, staleError: snapshot?.error) }
        if let error = snapshot?.error { return .failed(session, error: error) }
        return .loading(session)
    }

    /// The Session view on `sessionID` is on screen: the center runs that
    /// session's report (and keeps it fresh) while it stays. A pane with no
    /// `claude` session to show runs nothing.
    func reportAppeared(sessionID: Int64, projectID: Int64) {
        guard reportSession(sessionID, projectID: projectID) != nil else { return }
        sessionReports?.show(session: sessionID, workbench: projectID)
    }

    func reportDisappeared(sessionID: Int64) {
        sessionReports?.hide(session: sessionID)
    }

    /// The Session view's session came or went while on screen: a layout
    /// restored before the list loaded gets its row and runs; a deleted
    /// session stops its runs (the pane says "Pick a session").
    func reportSessionChanged(sessionID: Int64, projectID: Int64) {
        if reportSession(sessionID, projectID: projectID) != nil {
            sessionReports?.show(session: sessionID, workbench: projectID)
        } else {
            sessionReports?.hide(session: sessionID)
        }
    }

    /// A target id in the report: the Board goes on screen (beside a
    /// terminal in a split) with that target's card open.
    func showTargetOnBoard(_ targetID: Int64, projectID: Int64) {
        boardFocus[projectID] = targetID
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.showWorkbenchView(.board)
        setLayout(updated, projectID: projectID, asking: .board)
    }

    /// A target the owner just made outside the board: its workbench is
    /// selected, with the Board on screen and that target's card open.
    func showNewTarget(_ targetID: Int64, projectID: Int64) {
        reportOwnerWrites(workbenchID: projectID, targetIDs: [targetID])
        reveal(WorkbenchRoute(projectID: projectID, pane: .board))
        showTargetOnBoard(targetID, projectID: projectID)
    }

    /// A session's analytics (the report's line): the Analytics pane goes
    /// on screen on that session's detail.
    func showSessionAnalytics(_ uuid: String, projectID: Int64) {
        analyticsSession[projectID] = uuid
        analyticsHistory.remove(projectID)
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.showWorkbenchView(.analytics)
        setLayout(updated, projectID: projectID, asking: .analytics)
    }

    /// The Board of `projectID` takes the target it should open, once.
    func takeBoardFocus(projectID: Int64) -> Int64? {
        boardFocus.removeValue(forKey: projectID)
    }

    /// A PR row's GitHub page: the workbench's `origin` repository plus
    /// "/pull/<n>". Nil for a branch with no PR, before the remote is read,
    /// or when the remote is not on GitHub — the row is then not a link.
    func pullRequestURL(_ pr: SessionReport.PullRequest, projectID: Int64) -> URL? {
        guard let number = pr.prNumber, case let repository?? = gitHubRepositories[projectID] else { return nil }
        return GitHubRemote.pullRequestURL(repository: repository, number: number)
    }

    /// Reads the workbench folder's `origin` remote once per workbench.
    func loadGitHubRepository(project: Workbench) async {
        guard gitHubRepositories[project.id] == nil, gitHubRepositoryReads.insert(project.id).inserted else { return }
        defer { gitHubRepositoryReads.remove(project.id) }
        let remote = await readOriginRemote(URL(fileURLWithPath: project.folderPath, isDirectory: true))
        gitHubRepositories[project.id] = .some(remote.flatMap(GitHubRemote.repositoryURL(remote:)))
    }

    /// A merge card's PR page (#2731): the repository of the folder its
    /// item was queued for (its session's, a final item's target's, else the
    /// home folder), never a guess — PR numbers are per repository. The
    /// folder comes with the card from the same journal read, so a requeued
    /// item never pairs its new PR with its old repository. Nil (no Open PR)
    /// while that folder's remote is unread, when the folder is gone (empty),
    /// or off GitHub.
    func pullRequestURL(folder: String?, number: Int) -> URL? {
        guard let folder, case let repository?? = folderGitHubRepositories[folder] else { return nil }
        return GitHubRemote.pullRequestURL(repository: repository, number: Int64(number))
    }

    /// Reads the `origin` of each merge card's folder once, keyed by folder
    /// path, so a read never undoes an earlier one's; a reread with every
    /// remote known reads nothing. A gone folder (empty) is never read.
    func loadMergeRepositories(_ merges: [WatchmanOwnerMerge]) async {
        let folders = Set(merges.map(\.folder).filter { !$0.isEmpty })
        for folder in folders.sorted() {
            guard folderGitHubRepositories[folder] == nil, folderGitHubRepositoryReads.insert(folder).inserted
            else { continue }
            let remote = await readOriginRemote(URL(fileURLWithPath: folder, isDirectory: true))
            folderGitHubRepositoryReads.remove(folder)
            folderGitHubRepositories[folder] = .some(remote.flatMap(GitHubRemote.repositoryURL(remote:)))
        }
    }
}
