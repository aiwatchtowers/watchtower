import Foundation
import WatchtowerCore

/// The bench folder a new session starts in (spec 2026-11-18 §6.4): the id
/// `workbench session start --folder` gets — nil for home, which sends no
/// flag, so a one-folder bench's argv stays today's — and the start notice
/// when the folder asked for left the bench.
struct StartFolder: Equatable {
    var id: Int64?
    var notice: String?

    static let home = Self()

    /// The start notice lines in order, nil when there is none.
    static func joined(_ lines: String?...) -> String? {
        let present = lines.compactMap { $0 }.filter { !$0.isEmpty }
        return present.isEmpty ? nil : present.joined(separator: " ")
    }
}

/// Which folder each start entry point uses (`NewSessionFolder`), the New
/// Session (+) menu's folders, and the worktree reason per folder.
extension WorkbenchesViewModel {
    /// `context`'s folder on `bench`: home (nil) while the bench's folders
    /// are unread or it has no folder row; a folder that left the bench
    /// starts in home with the notice saying so.
    func startFolder(_ context: NewSessionFolder.Context, bench: BenchFolders?) -> StartFolder {
        guard let bench, let home = bench.homeID else { return .home }
        let wanted = NewSessionFolder.folderID(for: context, homeFolderID: home)
        let resolved = NewSessionFolder.resolve(wanted, folders: bench)
        return StartFolder(id: resolved.folderID == home ? nil : resolved.folderID, notice: resolved.notice)
    }

    /// ⌘T's context (and the plain New Session click's): a session whose
    /// pane is on screen (the focused one first), else the FILES root a file
    /// was opened from or the root the owner last opened, else home. A live
    /// session off screen is not the context: with only Files showing, the
    /// owner's root wins.
    func shortcutFolder(projectID: Int64) -> NewSessionFolder.Context {
        let session = contextSession(projectID: projectID)
        let opened = selectedFolderRoot[projectID].flatMap { benchFolders[projectID]?.folder($0) }
            .flatMap { $0.isRemoved ? nil : folderRoot($0) }
        // A file's root holds while the page's session it was chosen under does.
        let fileRoot = selectedFilesRoot[projectID].flatMap { $0.sessionID == pageSessionID(projectID: projectID) ? $0.root : nil }
        return .shortcut(currentSession: session, selectedRoot: fileRoot ?? opened)
    }

    /// The page's context session (⌘T's and ⇧⌘T's): the focused session
    /// whose pane is on screen, else the first one on screen; nil with none.
    /// A pane under a split's drawer is not on screen.
    /// Read from the page's current session list. Focus is the terminal
    /// center's focus order, which every session reports to, shells included
    /// (`activeSessionID` keeps live agents only, so a focused shell would
    /// never be the context).
    func contextSession(projectID: Int64) -> TerminalSession? {
        let visible = uncoveredPanes(projectID: projectID).compactMap(WorkspaceLayout.sessionID(ofAny:))
        let focused = terminalCenter?.focusOrder.last(where: visible.contains)
        return (focused ?? visible.first).flatMap { id in terminalSessions[projectID]?.first { $0.id == id } }
    }

    /// The New Session (+) menu's folders for the page's context.
    func newSessionMenu(projectID: Int64) -> SessionNestingPresentation.NewSessionMenu? {
        guard let bench = benchFolders[projectID], let home = bench.homeID else { return nil }
        let context = NewSessionFolder.folderID(for: shortcutFolder(projectID: projectID), homeFolderID: home)
        return SessionNestingPresentation.newSessionMenu(folders: bench, contextFolderID: context)
    }

    // MARK: - Sub-sessions on the strip (§6.5)

    /// The session that started `sessionID` as its sub-session, when the
    /// page lists it (nil for a top-level session or a parent gone).
    func parentSession(of sessionID: Int64, projectID: Int64) -> TerminalSession? {
        let rows = terminalSessions[projectID] ?? []
        guard let parent = rows.first(where: { $0.id == sessionID })?.parentSessionID else { return nil }
        return rows.first { $0.id == parent }
    }

    /// The session that shows the Watchman view of `sessionID`'s goal, by the reading the panes and the panel's fold
    /// go by. nil before the first one, for that session itself, and while the page does not list it.
    func umbrellaSession(of sessionID: Int64, projectID: Int64) -> TerminalSession? {
        watchman?.armings?[sessionID]?.umbrella.flatMap { session($0, projectID: projectID) }
    }

    /// A click on the line that names `umbrella`: its Watchman view, as a panel click opens it. The list is read first,
    /// so one deleted or finished meanwhile reports "That session no longer exists." and no agent is resumed; when the
    /// goal moved meanwhile, the session that shows it now opens.
    func openUmbrella(_ umbrella: Int64, of sessionID: Int64, projectID: Int64) async {
        let ticket = beginSwitch(projectID: projectID)
        guard await loadSessions(projectID: projectID), selectedWorkbenchID == projectID,
              isLatestSwitch(ticket, projectID: projectID) else { return }
        let id = watchman?.armings?[sessionID]?.umbrella ?? umbrella
        do {
            if try await dbPool.read({ try TerminalSessionQueries.isFinished($0, id: id) }) {
                reportSwitchError("That session no longer exists.", projectID: projectID, ticket: ticket)
                return
            }
        } catch {
            reportSwitchError("Could not open the session: \(error.localizedDescription)", projectID: projectID, ticket: ticket)
            return
        }
        guard selectedWorkbenchID == projectID, isLatestSwitch(ticket, projectID: projectID) else { return }
        await showSession(id: id, ticket: ticket)
    }

    /// The session's folder name on a bench of several folders; nil on a
    /// one-folder bench (its strip looks as it did).
    func sessionFolderName(sessionID: Int64, projectID: Int64) -> String? {
        guard let session = terminalSessions[projectID]?.first(where: { $0.id == sessionID }) else { return nil }
        return SessionNestingPresentation.folderLabel(folderID: session.workbenchFolderID, folders: benchFolders[projectID])
    }

    /// The folder chip's name (spec 2026-12-09 workbench-header-compact §2):
    /// the session's bench folder on a bench of several, else the
    /// workbench folder's own name — every strip names one.
    func stripFolderName(sessionID: Int64, project: Workbench) -> String {
        if let name = sessionFolderName(sessionID: sessionID, projectID: project.id) { return name }
        return SessionNestingPresentation.homeFolderName(folderPath: project.folderPath, fallback: project.name)
    }

    /// The root-owning strip's folder chip names the folder its branch menu
    /// acts on: a FILES-selected root in another bench folder (#2003,
    /// `activeCodeRoot`) is named, not the session's own folder, so the chip
    /// never reads "A" while its menu switches "B".
    func folderChipName(sessionID: Int64, project: Workbench, actingOn root: CodeRoot) -> String {
        let own = terminalSessions[project.id]?.first { $0.id == sessionID }?.workbenchFolderID
        if root.folderID != own,
           let name = SessionNestingPresentation.folderLabel(folderID: root.folderID, folders: benchFolders[project.id]) {
            return name
        }
        return stripFolderName(sessionID: sessionID, project: project)
    }

    /// `📁 hub › ⑂ export-api › ⎇ wt/export-api ●` for the session's strip.
    func stripTrail(sessionID: Int64, project: Workbench, folder: String) -> String {
        switch sessionPlaces.currentPlace(sessionID: sessionID) {
        case let .worktree(name, _, status):
            return SessionNestingPresentation.stripTrail(
                folder: folder, worktree: name, branch: status.branch.isEmpty ? nil : status.branch, dirty: status.dirty
            )
        case .unknown, .main, .removed:
            let status = sessionFolderRoot(sessionID: sessionID, project: project).flatMap { gitStatus[$0] }
            return SessionNestingPresentation.stripTrail(
                folder: folder, worktree: nil, branch: status.flatMap { $0.branch.isEmpty ? nil : $0.branch },
                dirty: status?.dirty ?? false
            )
        }
    }

    // MARK: - An agent message in the prompt (§6.6)

    /// The prompt notice offers Dismiss: the session host is known to lack
    /// `PromptState`, so nothing else clears the flag before the run ends.
    var promptNoticeOffersDismiss: Bool {
        SessionNestingPresentation.offersDismiss(
            hostHasPromptState: !(terminalCenter?.sessionHost?.lacksPromptState ?? false)
        )
    }

    /// Dismiss: every message flagged in the session's prompt is marked
    /// cleared through `workbench message dismiss --id` (the Desktop never
    /// writes `session_messages`), then the states are read again. A failure
    /// keeps the flag and says so on the page.
    func dismissPromptMessages(sessionID: Int64, projectID: Int64) async {
        guard let cli else { return }
        do {
            let ids = try await dbPool.read { try SessionMessageQueries.waitingInPromptIDs($0, sessionID: sessionID) }
            for id in ids {
                let ack = try await cli.messageDismiss(id: id)
                if !ack.ok { throw WorkbenchCLIError.refused(ack.error.isEmpty ? ack.errorCode : ack.error) }
            }
        } catch {
            setSessionError("Could not dismiss the agent message: \(error.localizedDescription)", projectID: projectID)
        }
        agentStates?.refresh()
    }

    /// Why "In Its Own Worktree" is disabled for a start in `folderID` (nil
    /// or home: the workbench's own status), from that folder's last git
    /// status (no new read); nil when one can be made or none was read yet.
    func worktreeUnavailableReason(projectID: Int64, folderID: Int64?) -> String? {
        guard let folderID = nonHomeFolderID(folderID, projectID: projectID),
              let folder = benchFolders[projectID]?.folder(folderID) else {
            return worktreeUnavailableReason(projectID: projectID)
        }
        return gitStatus[folderRoot(folder)].flatMap(SessionStartPlacement.unavailableReason)
    }
}
