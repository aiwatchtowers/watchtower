import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

/// Project and standalone terminal sessions (spec
/// 2026-09-30-project-workspace-sessions §§2–5). Every result is keyed by
/// the session's own project, never the current selection: an action that
/// finishes after the owner selected another project changes only its own
/// project's list and layout (house rule).
extension WorkbenchesViewModel {
    static let titleRefreshInterval: Duration = .seconds(120)
    /// A resume that fails exits almost at once; a later non-zero exit is
    /// the owner's own session ending.
    static let resumeFailureWindow: TimeInterval = 3
    /// How many "no owner message yet" answers in a row the title poll takes
    /// before it stops asking about a session the owner is not in.
    static let maxNotYetTitledPolls = 5

    /// Where an opened or new session goes in its project's layout.
    enum Placement: Equatable {
        /// A panel click: `WorkspaceLayout.show`.
        case show
        /// Without hiding this pane (the Terminal toggle, Work on it):
        /// `WorkspaceLayout.reveal(_:keeping:)`.
        case keeping(WorkspacePane)
        /// Into this pane's slot (a pane's own picker); a slot gone from
        /// the layout meanwhile falls back to `.show`.
        case replacing(WorkspacePane)
        /// The layout stays as it is: a button inside the session's own pane
        /// (Resume, Restart, Start fresh) must not undo an expansion.
        case inPlace
        /// ⌘↵ in the go-to palette, beside this pane:
        /// `WorkspaceLayout.openBeside(_:keeping:)`.
        case beside(WorkspacePane)
        /// Off screen (a start from the phone, mobile POC spec §6.5): the
        /// process starts with no switch ticket (an owner's switch under way
        /// stays the latest), no focus, no layout change and no title
        /// refresh of the session left. Only a row found deleted on reopen
        /// still leaves the layout, as on every path.
        case background
    }

    /// Which session `startForTarget` opens.
    enum TargetStartMode: Equatable {
        /// Work on it's rule: the target's most recently active session,
        /// else a new one.
        case openExisting
        /// Always a new session.
        case new
    }

    enum TargetStartError: Error, Equatable {
        /// The target is not on any workbench board.
        case notOnBoard
        /// A start for this target (here or a Work on it) is still running.
        /// The guard is shared: an owner's Work on it on the same target
        /// while a phone start is in flight is refused (silently, as a
        /// double click is), and the owner can click again.
        case inProgress
        /// A read or write failed; the message says which.
        case failed(String)
        /// The launch found no binary for the session's agent (`launch-args`
        /// exit 3): nothing started.
        case agentNotFound(AgentKind)
        /// The session runs an agent kind this version does not know (a
        /// newer Mac or CLI wrote it): it is never started (A7b; Go's
        /// session_start refuses it `not_supported`).
        case unsupportedAgent(String)
        /// The session was deleted and its background cleanup is queued or
        /// runs (board #1716): it does not resume. Callers drop it
        /// silently, as `inProgress`; the phone is told why.
        case cleaningUp
        /// The iPhone is closing this session (the hub marked its row and
        /// has not decided): it does not resume.
        case closingElsewhere
        /// The row is gone: the iPhone closed it; or the session was closed
        /// while its start was being confirmed (`confirmStart`).
        case closedElsewhere
    }

    /// The selected project's sessions, most recently active first (the
    /// panel shows `orderedSessions(projectID:)` instead).
    var sessions: [TerminalSession] {
        selectedWorkbenchID.flatMap { terminalSessions[$0] } ?? []
    }

    /// The selected project's layout; setting it persists it. With no
    /// selection it reads `.default` and ignores writes.
    var layout: WorkspaceLayout {
        get { selectedWorkbenchID.map { layout(projectID: $0) } ?? .default }
        set {
            guard let selectedWorkbenchID else { return }
            beginSwitch(projectID: selectedWorkbenchID)
            setLayout(newValue, projectID: selectedWorkbenchID)
        }
    }

    /// The workbench's layout with the sessions Watchman has in their
    /// Watchman view (spec 2026-12-09-watchman-mode §4). While the arming is
    /// not read yet it is as it was saved.
    func layout(projectID: Int64) -> WorkspaceLayout {
        withWatchman(
            layouts[projectID] ?? WorkspaceLayout.decode(defaults.data(forKey: WorkspaceLayout.key(workbenchID: projectID)))
        )
    }

    /// Files took another pane's slot: that pane is kept for when its last
    /// file closes (#2731 §4.1); Files out of both slots, it is dropped.
    /// Slots, not what is visible: expanding or collapsing a pane replaces
    /// nothing.
    private func noteFilesReplacing(old: WorkspaceLayout, new: WorkspaceLayout, projectID: Int64) {
        let before = old.slots, after = new.slots
        guard after.contains(.files) else {
            filesReplacedPanes[projectID] = nil
            return
        }
        guard !before.contains(.files),
              let replaced = before.first(where: { !after.contains($0) }) else { return }
        filesReplacedPanes[projectID] = replaced
    }

    /// The arming moved: each layout saves the Watchman views its reconcile gives. Converted only on read, a
    /// session's Watchman view fell back to its terminal once the goal was reached — and after a restart — though
    /// the report stays in that view (spec D12).
    func keepWatchmanPanes() {
        for projectID in Set(layouts.keys).union(terminalSessions.keys) {
            let stored = layouts[projectID]
                ?? WorkspaceLayout.decode(defaults.data(forKey: WorkspaceLayout.key(workbenchID: projectID)))
            // The layout keeps what the Watchman view replaced (`handedPanes`): Take back puts it back.
            let shown = layout(projectID: projectID)
            if (shown.primary, shown.secondary, shown.expanded, shown.handedPanes)
                != (stored.primary, stored.secondary, stored.expanded, stored.handedPanes) {
                setLayout(shown, projectID: projectID)
            }
        }
    }

    private func withWatchman(_ layout: WorkspaceLayout) -> WorkspaceLayout {
        guard let held = watchman?.heldSessions else { return layout }
        var layout = layout
        layout.reconcile(watchmanSessions: held, reached: watchman?.reachedSessions ?? [])
        return layout
    }

    func setLayout(_ layout: WorkspaceLayout, projectID: Int64) {
        let layout = withWatchman(layout)
        noteFilesReplacing(old: self.layout(projectID: projectID), new: layout, projectID: projectID)
        layouts[projectID] = layout
        // The ask drawer sits beside its session's terminal: once that
        // session leaves the screen, the drawer (and the stack's highlight)
        // goes with it. The draft stays, and the drawer comes back with the
        // session once its pane measures itself (board #364,
        // `sessionPaneMeasured`).
        // Either mode of the session keeps it (#711).
        if let sessionID = asks.drawerAsk(projectID: projectID)?.sessionID,
           !layout.showsSession(sessionID) {
            asks.hideDrawer(projectID: projectID)
        }
        // So does a session's closed list (#1713); the session-less lists
        // sit over the whole workspace and stay.
        if let sessionID = asks.drawerClosedList(projectID: projectID)?.sessionID,
           !layout.showsSession(sessionID) {
            asks.hideDrawer(projectID: projectID)
        }
        // A session came on screen: its panel section is kept (#480).
        refreshStickySection()
        do {
            defaults.set(try JSONEncoder().encode(layout), forKey: WorkspaceLayout.key(workbenchID: projectID))
        } catch {
            NSLog("WorkbenchesViewModel: could not save the layout of workbench %lld: %@", projectID, error.localizedDescription)
        }
    }

    /// Per project; the standalone sessions' error is `standaloneSessionError`.
    var sessionErrors: [Int64: String] {
        var merged: [Int64: String] = [:]
        for key in Set(sessionActionErrors.keys).union(sessionLoadErrors.keys) {
            if let projectID = key, let message = sessionError(projectID: projectID) { merged[projectID] = message }
        }
        return merged
    }

    var standaloneSessionError: String? { sessionError(projectID: nil) }

    private func sessionError(projectID: Int64?) -> String? {
        let parts = [sessionActionErrors[projectID], sessionLoadErrors[projectID]].compactMap(\.self)
        return parts.isEmpty ? nil : parts.joined(separator: " ")
    }

    /// nil = the standalone sessions. false = the load failed and its error
    /// is in `sessionLoadErrors`; the cached list is then stale.
    /// A read older than one already applied is dropped (the list is newer
    /// already), so on `true` the list reflects at least the caller's read.
    /// Only the latest read started prunes the layout: an older one may
    /// predate a session created since and must not drop it.
    @discardableResult
    func loadSessions(projectID: Int64?) async -> Bool {
        guard let projectID else { return await loadStandaloneSessions() }
        let load = workbenchLoads[projectID, default: SessionLoads()].started + 1
        workbenchLoads[projectID, default: SessionLoads()].started = load
        do {
            let read = try await readWorkbenchSessions(projectID)
            // Filtered once read: a delete made while the read ran is hidden too.
            let rows = withoutPendingDeletes(read)
            let loads = workbenchLoads[projectID, default: SessionLoads()]
            guard load > loads.applied else { return true }
            workbenchLoads[projectID]?.applied = load
            terminalSessions[projectID] = rows
            sessionLoadErrors[projectID] = nil
            // A row gone from the list (deleted from another window, or a
            // layout restored from an older run) leaves the layout too. A
            // deleted row still being cleaned up or marked Not fully cleaned
            // (board #1716) is out of the list but not gone: its pane stays.
            if load == loads.started {
                for id in layout(projectID: projectID).referencedSessionIDs
                where !rows.contains(where: { $0.id == id }) && !keepsPaneWhileCleaning(id, projectID: projectID) {
                    forgetInLayout(id, projectID: projectID)
                }
            }
            // The row menu's Session Target ▸ follows the board with the list.
            await loadSessionTargetRoots(projectID: projectID)
            // The place line's target branch and lanes follow it too (#987).
            await loadSessionWork(projectID: projectID)
            return true
        } catch {
            guard load > workbenchLoads[projectID, default: SessionLoads()].applied else { return true }
            sessionLoadErrors[projectID] = "Could not load terminal sessions: \(error.localizedDescription)"
            return false
        }
    }

    /// Only the latest read is applied, success or failure: an older one
    /// finishing last must not undo a newer list, unselect a terminal
    /// created in between, or show an error over a fresh list.
    private func loadStandaloneSessions() async -> Bool {
        standaloneLoads += 1
        let load = standaloneLoads
        do {
            let read = try await dbPool.read { try TerminalSessionQueries.fetchStandalone($0) }
            guard load == standaloneLoads else { return true }
            let rows = withoutPendingDeletes(read)
            standaloneSessions = rows
            if let id = selectedStandaloneID, !rows.contains(where: { $0.id == id }) {
                selectedStandaloneID = nil
            }
            sessionLoadErrors[nil] = nil
            return true
        } catch {
            guard load == standaloneLoads else { return true }
            sessionLoadErrors[nil] = "Could not load terminal sessions: \(error.localizedDescription)"
            return false
        }
    }

    func activeSessionID(projectID: Int64) -> Int64? {
        terminalCenter?.activeSession(projectID: projectID)?.id
    }

    // MARK: - Creating

    /// Level 2's "New session" (and ⌘T): a fresh agent session of the
    /// workbench on screen — `agent`, else the default agent — put on screen
    /// like a panel click. The panel may be hidden or at level 1
    /// (`drilledWorkbenchID` is nil or this one). `folder`: where it starts
    /// (spec 2026-11-18 §6.4) — nil is ⌘T's context (`shortcutFolder`).
    func newSessionOnPage(
        agent: AgentKind? = nil,
        worktree: WorktreeChoice = .auto,
        folder: NewSessionFolder.Context? = nil
    ) async {
        guard let projectID = selectedWorkbenchID else { return }
        await newSession(projectID: projectID, agent: agent, worktree: worktree, folder: folder)
    }

    /// A pane picker's "New … session": starts one in that pane.
    func newSession(
        inPane slot: WorkspacePane,
        projectID: Int64,
        agent: AgentKind? = nil,
        worktree: WorktreeChoice = .auto,
        folder: NewSessionFolder.Context? = nil
    ) async {
        await newSession(projectID: projectID, placement: .replacing(slot), agent: agent, worktree: worktree, folder: folder)
    }

    /// A new agent session of the workbench: `agent`, or the default agent
    /// (Settings → Workbench → Default agent, D1) when nil. `worktree`:
    /// where it starts (`placementForNewSession`); `folder`: in which bench
    /// folder (nil: ⌘T's context, `shortcutFolder`).
    func newSession(
        projectID: Int64,
        placement: Placement = .show,
        agent: AgentKind? = nil,
        worktree: WorktreeChoice = .auto,
        folder: NewSessionFolder.Context? = nil
    ) async {
        let ticket = beginSwitch(projectID: projectID)
        let agent = agent ?? currentDefaultAgent()
        guard let project = await project(id: projectID) else { return }
        await startNewSession(
            project: project, title: TerminalSessionNaming.provisional(now: now()), placement: placement, ticket: ticket,
            agent: agent, worktree: worktree,
            folder: startFolder(folder ?? shortcutFolder(projectID: projectID), bench: benchFolders[projectID])
        )
    }

    /// ⇧⌘T: a plain terminal in the workbench on screen (`newShell`).
    func newShellOnPage() async {
        guard let projectID = selectedWorkbenchID else { return }
        await newShell(projectID: projectID)
    }

    /// A pane picker's "New Terminal": starts one in that pane.
    func newShell(inPane slot: WorkspacePane, projectID: Int64, folder: NewSessionFolder.Context? = nil) async {
        await newShell(projectID: projectID, placement: .replacing(slot), folder: folder)
    }

    /// A plain terminal of the workbench (spec 2026-11-27 workbench shell
    /// session): a `shell` row with the workbench's id, never an agent, so
    /// no policy check, no placement, no prompt. `folder` nil (the top entry,
    /// ⇧⌘T): the root of ⌘T's context folder, never the context session's
    /// worktree; an `in <folder>` entry: that folder's root (`NewShellPlace`).
    /// The row records the bench folder it starts in.
    /// The start notice becomes this start's: a folder that left the bench
    /// says so, anything else clears the notice shown when it began — unless
    /// a later start of the workbench began meanwhile (`setStartNotice`).
    func newShell(projectID: Int64, placement: Placement = .show, folder: NewSessionFolder.Context? = nil) async {
        let ticket = beginSwitch(projectID: projectID)
        guard let project = await project(id: projectID) else { return }
        let place = NewShellPlace.resolve(
            context: folder ?? shortcutFolder(projectID: projectID), workbenchPath: project.folderPath,
            bench: benchFolders[projectID]
        )
        let row = await createAndStart(
            .init(projectID: projectID, kind: .shell,
                  title: TerminalSessionNaming.shell(shellPath: terminalCenter?.shell(), folder: place.folderPath),
                  folderPath: place.folderPath, agentSessionID: nil, workbenchFolderID: place.workbenchFolderID),
            prompt: nil,
            placement: placement,
            ticket: ticket
        )
        // A failed insert leaves no notice beside its error.
        setStartNotice(row == nil ? nil : place.notice, projectID: projectID, start: ticket)
        // Its start folder is its place (board #1189): read it now, for code navigation and ⌘-click.
        if row != nil { sessionPlaces.cwdsMayHaveChanged() }
    }

    /// A terminal outside any project, in `folder`, put on screen (a
    /// standalone terminal replaces the project page). A shell is named
    /// mechanically and never gets an AI title. Codex is never offered here:
    /// its launch arguments come from a workbench (`launch-args`).
    func newStandalone(kind: TerminalSession.Kind, folder: URL) async {
        let title = kind.isAgent ? TerminalSessionNaming.provisional(now: now())
            : TerminalSessionNaming.shell(shellPath: terminalCenter?.shell(), folder: folder.path)
        let row = await createAndStart(
            .init(projectID: nil, kind: kind, title: title, folderPath: folder.path,
                  agentSessionID: kind.agent.flatMap(Self.newSessionID)),
            prompt: nil,
            ticket: beginSwitch(projectID: nil)
        )
        if let row { showStandalone(row.id) }
    }

    /// Creates an agent session row and starts it fresh: Claude Code with a
    /// new session id (`--session-id`), Codex with none (it mints its own),
    /// in the main folder or its own worktree (`worktree`, spec
    /// 2026-10-14-session-worktrees §4).
    @discardableResult
    func startNewSession(
        project: Workbench,
        title: String,
        prompt: String? = nil,
        placement: Placement = .show,
        ticket: Int? = nil,
        agent: AgentKind,
        worktree: WorktreeChoice = .auto,
        folder: StartFolder
    ) async -> TerminalSession? {
        await createAndStart(
            .init(projectID: project.id, kind: TerminalSession.Kind(agent), title: title,
                  folderPath: project.folderPath, agentSessionID: Self.newSessionID(for: agent)),
            prompt: prompt,
            placement: placement,
            ticket: ticket ?? beginSwitch(projectID: project.id),
            placing: (project, worktree, nil, folder)
        )
    }

    /// The Analytics pane's tuning session (spec 2026-11-28 §2.3): a new
    /// "Tuning" session of the default agent, off screen, always in the
    /// workbench's main folder — never its own worktree, so its edits and
    /// the coach's repository cards see one copy. Throws the start's
    /// failure (`TargetStartError.failed` carries the reported text).
    func startTuningSession(project: Workbench, brief: String) async throws -> TerminalSession {
        let agent = currentDefaultAgent()
        return try await createAndActivate(
            .init(projectID: project.id, kind: TerminalSession.Kind(agent), title: TuningChatTexts.title,
                  folderPath: project.folderPath, agentSessionID: Self.newSessionID(for: agent)),
            prompt: brief, placement: .background, ticket: nil, checkLaunch: true,
            placing: (project, .folder, nil, .home)
        )
    }

    /// "Work on it" (spec §4): the target's most recently active session
    /// (resumed), else a new one named after the target
    /// and started with the fixed work-on prompt (the group prompt for a
    /// target with sub-targets). A split keeps the board it
    /// was started from (the session goes beside it); a single pane switches
    /// to the session. `projectID` is the target's own project, which keys a
    /// read error (the selection may change during the read).
    ///
    /// `targetText` nil = the target's stored text.
    ///
    /// Once the session started, a task still `todo` moves to `in_progress`
    /// as the owner's write (board #499, `markInProgressOnWorkOn`): the
    /// brainstorm and the spec are work on it too.
    ///
    /// `agent` nil is the default agent (D1): the target's latest session of
    /// any agent is reopened, else a default-agent one starts. The menu's
    /// "Work on It with …" passes its agent: only a session of that agent is
    /// reopened, else one of it starts.
    func workOn(
        targetID: Int64,
        targetText: String?,
        projectID: Int64? = nil,
        placement: Placement = .keeping(.board),
        agent: AgentKind? = nil,
        worktree: WorktreeChoice = .auto
    ) async {
        _ = await tryWorkOn(targetID: targetID, targetText: targetText, projectID: projectID, placement: placement,
                            agent: agent, worktree: worktree)
    }

    /// `workOn` for a caller that says itself why no agent runs; nil: one does.
    /// Another start of the target under way is a reason too: it may fail
    /// yet, and once it runs, `onWorkStarted` says so.
    func tryWorkOn(
        targetID: Int64,
        targetText: String?,
        projectID: Int64? = nil,
        placement: Placement = .keeping(.board),
        agent: AgentKind? = nil,
        worktree: WorktreeChoice = .auto
    ) async -> String? {
        let row: TerminalSession
        do {
            row = try await startTarget(
                targetID, title: targetText, prompt: nil, mode: .openExisting, placement: placement,
                askedIn: projectID ?? selectedWorkbenchID, checkLaunch: true, agent: agent, worktree: worktree
            )
        } catch {
            return error.localizedDescription // on the page already (or logged, if superseded)
        }
        guard terminalCenter?.states[row.id] == .running else { return "Session #\(row.id) is not running." }
        await markInProgressOnWorkOn(targetID, session: row)
        return nil
    }

    /// Work on It's status write (board #499), made only after the session
    /// started: `startTarget` returned its row — the target was read, the row
    /// created or reopened and activated — and its process is `.running` in
    /// `TerminalCenter`. A failed read, a target not on a board, a failed
    /// create or open, a refused launch (`.unavailable`) and a process whose
    /// exit was already reported write nothing. A shell that exits a moment
    /// later (`claude` missing, a refused resume) is still `.running` here —
    /// its exit arrives asynchronously — so it does move the target (v1).
    /// The write (Go's `targets.work_on`) re-reads
    /// the status in its own transaction: only a `todo` task moves, never a
    /// group or a status the agent or the owner set meanwhile. The target and
    /// the parents the rollup moved are reported as the owner's writes (no
    /// notice), and the Board reloads at once (`boardReloads`). A failed write
    /// leaves the session running and says so on the page.
    /// Status writes Go made in the owner's name on a workbench's targets
    /// (Work on it, the Watchman journal's Undo): each target is reported as
    /// the owner's write (no notice, though the rollup's parents carry
    /// `actor=system` history rows), and that workbench's Board reloads at once.
    func reportOwnerWrites(workbenchID: Int64, targetIDs: [Int64]) {
        for id in targetIDs { onOwnerWrite?(workbenchID, .target(id)) }
        boardReloads[workbenchID, default: 0] += 1
    }

    private func markInProgressOnWorkOn(_ targetID: Int64, session row: TerminalSession) async {
        guard terminalCenter?.states[row.id] == .running, let projectID = row.projectID else { return }
        do {
            guard let tower else { throw TowerWriteError(TowerText.daemonDown) }
            let result: WorkOnResult = try await tower.perform(.targetsWorkOn) {
                ScreenIDRequest(requestID: $0, id: targetID)
            }
            guard result.moved else { return }
            reportOwnerWrites(workbenchID: projectID, targetIDs: [targetID] + result.rolledUp.sorted())
        } catch {
            NSLog("WorkbenchesViewModel: Work on It could not set target %lld in progress: %@",
                  targetID, error.localizedDescription)
            setSessionError(
                "Could not set target #\(targetID) in progress: \(error.localizedDescription)", projectID: projectID
            )
        }
    }

    /// A start on a board target from outside the board's own buttons (the
    /// phone, mobile POC spec §6.5): Work on it's read, reuse rule and launch
    /// path, with the session named after the target's stored text. A new
    /// session runs the default agent (D6: the phone has no agent picker).
    /// `prompt` replaces the work-on prompt, and `planFirst` follows either
    /// with `TerminalLaunch.planFirstSuffix`; both apply only to a new
    /// session (a reopened one resumes its conversation). Under every
    /// placement a launch that did not run (no terminal center, or one
    /// `TerminalCenter` refused) throws, so the caller never reports a
    /// session that is not running. With `.background` a failure is only
    /// logged, never put on the owner's page; otherwise a switch error shows
    /// there as for Work on it (a refused launch shows in the pane).
    @discardableResult
    func startForTarget(
        targetID: Int64,
        prompt: String?,
        mode: TargetStartMode,
        placement: Placement,
        planFirst: Bool = false,
        worktree: WorktreeChoice = .auto
    ) async throws -> TerminalSession {
        try await startTarget(
            targetID, title: nil, prompt: prompt, mode: mode, placement: placement,
            askedIn: selectedWorkbenchID, planFirst: planFirst, checkLaunch: true, worktree: worktree
        )
    }

    /// A `session()` step's session (automations spec §13.1): a new session
    /// of the step's workbench named `r.title`, running `r.agent` with
    /// `r.prompt` as its first message and the run marker on every launch
    /// (`automation_run_id`), placed as New Session places one. It starts
    /// `.background` (ruling R-P5-7): it appears in SESSIONS without taking
    /// the page from the owner. Throws when the workbench is gone, the row
    /// could not be written, or the launch did not run (`launchCheck`).
    func startAutomationSession(_ r: PendingSessionRequest) async throws -> TerminalSession {
        // No ticket: a failure is the caller's, never put on the owner's page.
        try await startInWorkbench(r.projectID, prompt: r.prompt, placement: .background, ticket: nil) { project in
            .init(projectID: project.id, kind: TerminalSession.Kind(r.agent), title: r.title,
                  folderPath: project.folderPath, agentSessionID: Self.newSessionID(for: r.agent),
                  automationRunID: r.runID)
        }
    }

    /// A new default-agent session of workbench `projectID` with no target,
    /// started in the background with `prompt` as its first instruction (the
    /// morning journal's Correct… for an item with no target, Watchman spec
    /// D26). The launch is checked: one that did not run throws, so the
    /// caller can offer Retry.
    func startInBackground(projectID: Int64, title: String, prompt: String) async throws -> TerminalSession {
        let agent = currentDefaultAgent()
        return try await startInWorkbench(projectID, prompt: prompt, placement: .background, ticket: nil) { project in
            .init(projectID: project.id, kind: TerminalSession.Kind(agent), title: title,
                  folderPath: project.folderPath, agentSessionID: Self.newSessionID(for: agent))
        }
    }

    /// A new session of workbench `projectID` with no target, in the folder
    /// or its own worktree (`.auto`): the row `makeRow` builds from the
    /// workbench read here, started with `prompt`. Every failure — no
    /// terminal, the workbench gone or unreadable, a launch that did not
    /// run — throws and is reported for `ticket` (nil: logged only).
    private func startInWorkbench(
        _ projectID: Int64,
        prompt: String,
        placement: Placement,
        ticket: Int?,
        makeRow: (Workbench) -> TerminalSessionQueries.NewSession
    ) async throws -> TerminalSession {
        let backgroundStart = ticket == nil ? beginBackgroundStart() : nil
        func fail(_ message: String) -> TargetStartError {
            reportStartError(message, projectID: projectID, ticket: ticket)
            return .failed(message)
        }
        if terminalCenter == nil { throw fail("No terminal is available to start the session in.") }
        let fetched: Workbench?
        do {
            fetched = try await dbPool.read { try WorkbenchQueries.fetch($0, id: projectID) }
        } catch {
            throw fail("Could not read the workbench: \(error.localizedDescription)")
        }
        guard let project = fetched else { throw fail("Workbench #\(projectID) is gone.") }
        return try await createAndActivate(
            makeRow(project), prompt: prompt, placement: placement, ticket: ticket, checkLaunch: true,
            placing: (project, .auto, nil, .home), backgroundStart: backgroundStart
        )
    }

    /// `title` nil = the target's stored text. `askedIn` keys the read's
    /// switch ticket and errors (the target's workbench is known only after
    /// the read; the page's is the one it almost always is). `checkLaunch`:
    /// a launch that did not run throws (`startForTarget`); Work on it leaves
    /// that to the pane. `agent`: see `workOn`. `worktree`: where a new
    /// session starts; a reopened one runs where its row lives.
    private func startTarget(
        _ targetID: Int64,
        title: String?,
        prompt: String?,
        mode: TargetStartMode,
        placement: Placement,
        askedIn: Int64?,
        planFirst: Bool = false,
        checkLaunch: Bool = false,
        agent: AgentKind? = nil,
        worktree: WorktreeChoice = .auto
    ) async throws -> TerminalSession {
        guard workingOnTarget.insert(targetID).inserted else { throw TargetStartError.inProgress }
        defer { workingOnTarget.remove(targetID) }
        if checkLaunch, terminalCenter == nil {
            let message = "No terminal is available to start the session in."
            reportStartError(message, projectID: askedIn, ticket: nil)
            throw TargetStartError.failed(message)
        }
        var ticket = placement == .background ? nil : beginSwitch(projectID: askedIn)
        let backgroundStart = ticket == nil ? beginBackgroundStart() : nil
        let found: TargetSessions?
        do {
            found = try await readTargetSessions(targetID)
        } catch {
            let message = "Could not read the target: \(error.localizedDescription)"
            reportStartError(message, projectID: askedIn, ticket: ticket)
            throw TargetStartError.failed(message)
        }
        guard let found else {
            reportStartError("Target #\(targetID) is not on a workbench board.", projectID: askedIn, ticket: ticket)
            throw TargetStartError.notOnBoard
        }
        if let asked = ticket, found.project.id != askedIn {
            ticket = beginSwitch(projectID: found.project.id)
            if let ticket { carryNoticeSnapshot(from: asked, to: ticket) }
        }
        let candidates = agent.map { picked in found.rows.filter { $0.kind.agent == picked } } ?? found.rows
        if mode == .openExisting, let existing = TerminalSessionPolicy.sessionForTarget(targetID, in: candidates) {
            do {
                return try await reopen(existing, placement: placement, ticket: ticket, checkLaunch: checkLaunch)
            } catch let error as TargetStartError {
                // Unlike `open`, no caller reports these: the page says why the row did not open.
                switch error {
                case .cleaningUp, .closingElsewhere:
                    reportStartError(error.localizedDescription, projectID: existing.projectID, ticket: ticket)
                case .closedElsewhere where existing.projectID != nil:
                    reportStartError(error.localizedDescription, projectID: existing.projectID, ticket: ticket)
                default:
                    break
                }
                throw error
            }
        }
        let agent = agent ?? currentDefaultAgent()
        let text = (title ?? found.target.text).trimmingCharacters(in: .whitespacesAndNewlines)
        // A blank brief is no brief: the work-on prompt goes instead.
        let given = prompt?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let brief = given.isEmpty
            ? await workOnPrompt(targetID: targetID, isGroup: found.isGroup, projectID: found.project.id, agent: agent)
            : given
        return try await createAndActivate(
            .init(projectID: found.project.id, kind: TerminalSession.Kind(agent),
                  title: text.isEmpty ? "Target #\(targetID)" : text,
                  targetID: targetID, folderPath: found.project.folderPath,
                  agentSessionID: Self.newSessionID(for: agent)),
            prompt: planFirst ? "\(brief) \(TerminalLaunch.planFirstSuffix)" : brief,
            placement: placement,
            ticket: ticket,
            checkLaunch: checkLaunch,
            placing: (found.project, worktree, text, startFolder(.workOnIt(target: found.target), bench: found.folders)),
            backgroundStart: backgroundStart
        )
    }

    /// The work-on prompt for `agent`'s new session (board #476). A group
    /// whose workbench status was never read this run (a phone start, a
    /// click before the page's read) reads it first, so an old skill does
    /// not get the group prompt; still unknown, the group prompt goes, as
    /// the shipped skill knows it. A skill without the group rules gets the
    /// target prompt — logged, and named in the install tooltip.
    private func workOnPrompt(targetID: Int64, isGroup: Bool, projectID: Int64, agent: AgentKind) async -> String {
        if isGroup, installStatus[projectID] == nil {
            await refreshInstallStatus(projectID: projectID)
            if installStatus[projectID] == nil {
                NSLog("WorkbenchesViewModel: install status of workbench %lld unknown; target #%lld gets the group prompt",
                      projectID, targetID)
            }
        }
        let knows = skillKnowsGroupPrompt(projectID: projectID, agent: agent)
        if isGroup, !knows {
            NSLog("WorkbenchesViewModel: the %@ skill of workbench %lld has no group rules; group #%lld starts as a target",
                  agent.rawValue, projectID, targetID)
        }
        return TerminalLaunch.workOnPrompt(
            targetID: targetID, isGroup: isGroup, skillKnowsGroups: knows
        )
    }

    /// A target's own workbench, the target, whether it has sub-targets on
    /// that workbench, the sessions of that workbench working on it, and the
    /// bench's folders (where a new session for it starts).
    struct TargetSessions {
        let project: Workbench
        let target: Target
        let isGroup: Bool
        let rows: [TerminalSession]
        let folders: BenchFolders
    }

    /// nil when the target is not on a workbench board. A session waiting in
    /// the Undo batch is never among the rows: "open existing" must not
    /// resume a session the owner just deleted (PROJ-17).
    private func readTargetSessions(_ targetID: Int64) async throws -> TargetSessions? {
        let hidden = pendingDeletes.ids
        return try await dbPool.read { db in
            guard let target = try TargetQueries.fetchByID(db, id: Int(targetID)),
                  let projectID = target.workbenchID,
                  let project = try WorkbenchQueries.fetch(db, id: projectID) else { return nil }
            let rows = try TerminalSessionQueries.fetchForTarget(db, targetID: targetID)
            let isGroup = try TargetQueries.hasChildren(db, id: targetID, workbenchID: projectID)
            let folders = try WorkbenchFolderQueries.benchFolders(db, workbenchID: projectID)
            return TargetSessions(
                project: project, target: target, isGroup: isGroup,
                rows: rows.filter { $0.projectID == projectID && !hidden.contains($0.id) }, folders: folders
            )
        }
    }

    /// "Open terminal": resumes the project's most recently active session,
    /// or starts a new one when it has none.
    func openMostRecentSession(project: Workbench, placement: Placement = .show) async {
        guard openingSession.insert(project.id).inserted else { return }
        defer { openingSession.remove(project.id) }
        let ticket = beginSwitch(projectID: project.id)
        // A failed load says nothing about the project's sessions: starting a
        // new one would duplicate the session the owner meant to resume.
        guard await loadSessions(projectID: project.id) else { return }
        if let row = terminalSessions[project.id]?.first {
            await open(row, placement: placement, ticket: ticket)
        } else {
            await startNewSession(
                project: project, title: TerminalSessionNaming.provisional(now: now()), placement: placement, ticket: ticket,
                agent: currentDefaultAgent(),
                folder: startFolder(shortcutFolder(projectID: project.id), bench: benchFolders[project.id])
            )
        }
    }

    // MARK: - Opening and ending

    /// Selects a session: marks it active, starts it
    /// (a `claude` row resumes) unless it is running, focuses it and shows it.
    /// `ticket` is the switch's `beginSwitch` when the caller took it before
    /// an await of its own; otherwise it is taken here.
    func open(_ session: TerminalSession, placement: Placement = .show, ticket: Int? = nil) async {
        // A failure is reported already (`reopen`), but for the phone's close:
        // its refusals say why through the switch's own ticket.
        let ticket = placement == .background ? nil : ticket ?? beginSwitch(projectID: session.projectID)
        do {
            _ = try await reopen(session, placement: placement, ticket: ticket, checkLaunch: placement == .background)
        } catch let error as TargetStartError {
            switch error {
            case .closingElsewhere, .closedElsewhere:
                // A standalone terminal keeps the page's own missing-row text.
                if error == .closedElsewhere, session.projectID == nil { break }
                reportStartError(error.localizedDescription, projectID: session.projectID, ticket: ticket)
            default:
                break
            }
        } catch {}
    }

    /// `open` that throws why the row did not resume (`TargetStartError`:
    /// `.cleaningUp` for a deleted row whose cleanup is queued or runs).
    @discardableResult
    func resume(_ session: TerminalSession, placement: Placement = .show, ticket: Int? = nil) async throws -> TerminalSession {
        let ticket = placement == .background ? nil : ticket ?? beginSwitch(projectID: session.projectID)
        return try await reopen(session, placement: placement, ticket: ticket, checkLaunch: placement == .background)
    }

    /// `open` past its ticket; nil only for `.background`. Throws
    /// `TargetStartError.failed` once the failure is reported, and with
    /// `checkLaunch` also when the launch did not run (`launchCheck`).
    private func reopen(
        _ session: TerminalSession, placement: Placement, ticket: Int?, checkLaunch: Bool
    ) async throws -> TerminalSession {
        // Every resume of an existing row comes here (a click, ⌘N, Work on
        // It, the phone's open_existing): a deleted row whose background
        // cleanup is queued or runs is refused (board #1716). A Clean Up…
        // apply does not stop a resume.
        try refuseResumeWhileCleaningUp(session.id)
        // A kind this build has no adapter for is refused before anything
        // runs (A7b): never a shell, never Claude Code in its place. Its pane
        // opens on the not-supported line. A run the session host holds for
        // it (adopted once the reattach ends) is opened as it is.
        if session.kind.isUnsupported {
            await hostReattach?.value
            if refusedAsUnsupported(session) {
                placeInLayout(session, fresh: false, placement: placement, ticket: ticket)
                throw TargetStartError.unsupportedAgent(session.kind.rawValue)
            }
        }
        // An agent the organization's policy forbids (#608) is not resumed;
        // a terminal still running shows as it is.
        if let refusal = agentPolicyRefusal(session) {
            throw TargetStartError.failed(
                await failed(session, "Could not open the session", PolicyRefusal(text: refusal), ticket: ticket,
                             background: ticket == nil)
            )
        }
        // A Not fully cleaned row is an ordinary finished session again: its
        // delete request is cleared in a write of its own — only once the
        // refusals above passed, so a refused resume leaves it deleted.
        try await clearDeleteRequestForResume(session)
        // A new row whose start is still placing it launches from that start,
        // in its own place, never from here in the folder.
        if preparingSessions.contains(session.id) {
            placeInLayout(session, fresh: false, placement: placement, ticket: ticket)
            if checkLaunch { throw TargetStartError.inProgress }
            return session
        }
        if let ticket { clearSwitchError(projectID: session.projectID, ticket: ticket) }
        let opened: (row: TerminalSession, launchGen: Int64?)?
        // The phone may have marked the row after the Resume's first read: a
        // mark that is none of this Desktop's own cleanup's refuses the open
        // here (a row in the Undo window has none of its own).
        let owned = ownsDeletingRow(session.id)
        // A pane this Desktop holds live — a Start fresh retry waiting on the
        // winner's stop included — is only focused (`activate` adopts it as
        // shown): no launch, so no new generation that would refuse the
        // retry's reclaim (#2965). Decided before the write.
        let focusOnly = terminalCenter?.states[session.id] == .running
        do {
            opened = try await dbPool.write { db in
                guard let current = try TerminalSessionQueries.fetch(db, id: session.id) else {
                    throw TerminalSessionQueryError.notFound(session.id)
                }
                if !owned, try TerminalSessionQueries.deleteRequestMark(db, id: session.id).mark != nil { return nil }
                let launchGen = try TerminalSessionQueries.touch(db, id: session.id, launch: !focusOnly)
                return (try TerminalSessionQueries.fetch(db, id: session.id) ?? current, launchGen)
            }
        } catch TerminalSessionQueryError.notFound {
            // Deleted elsewhere after the checks above (a phone's close
            // among them): reported on the page, and the caller told why.
            _ = await failed(session, "Could not open the session", TerminalSessionQueryError.notFound(session.id),
                             ticket: ticket, background: ticket == nil)
            throw TargetStartError.closedElsewhere
        } catch {
            throw TargetStartError.failed(
                await failed(session, "Could not open the session", error, ticket: ticket, background: ticket == nil)
            )
        }
        guard let (row, launchGen) = opened else { throw TargetStartError.closingElsewhere }
        resumeFailed.remove(row.id)
        let refusal = await activate(row, fresh: false, prompt: nil, placement: placement, ticket: ticket, launchGen: launchGen)
        if checkLaunch {
            // The row may still read as it was before: nothing launched.
            if let refusal { throw TargetStartError.failed(refusal) }
            try await launchCheck(row)
        }
        return row
    }

    /// "Start fresh" after a failed resume: a new agent session under the
    /// same row and title — a new Claude session id, or no id at all for an
    /// agent that mints its own (`resetAgentSession`). A shell has no agent
    /// session: it just opens.
    func startFresh(_ session: TerminalSession, placement: Placement = .show) async {
        guard !cleaningUpSessions.contains(session.id), !preparingSessions.contains(session.id) else { return }
        // A deleted row (board #1716) — queued, in a Resume or Delete Anyway,
        // or Not fully cleaned — never starts fresh: Resume is its way back.
        guard canResume(session.id), notFullyCleaned[session.id] == nil else { return }
        let ticket = beginSwitch(projectID: session.projectID)
        guard let agent = session.kind.agent else {
            await open(session, placement: placement, ticket: ticket)
            return
        }
        if let refusal = agentPolicyRefusal(session, evenIfLive: true) {
            await failed(session, "Could not start the session", PolicyRefusal(text: refusal), ticket: ticket)
            return
        }
        clearSwitchError(projectID: session.projectID, ticket: ticket)
        // An earlier session host that does not answer (#3134) stops
        // nothing, the shown run included: asked before the close.
        if case let .unreachable(reason)? = await terminalCenter?.legacyHostRuns(rows: [session.id]) {
            reportSwitchError("Could not stop this session's earlier run in the session host, so nothing was started: \(reason)",
                              projectID: session.projectID, ticket: ticket)
            return
        }
        // A running process would keep its old id: `start` skips a running row.
        await terminalCenter?.close(sessionID: session.id)
        // A live run the host still holds for the row would run beside the
        // fresh one (#1086): it is stopped, or nothing starts.
        if let reason = await terminalCenter?.stopLiveHostRuns(of: session.id, session: session) {
            reportSwitchError("Could not stop this session's earlier run in the session host, so nothing was started: \(reason)",
                              projectID: session.projectID, ticket: ticket)
            return
        }
        let uuid = Self.newSessionID(for: agent)
        let row: TerminalSession?
        let replaced: TerminalSession?
        let replacedTurns: String?
        let launchGen: Int64?
        do {
            (row, replaced, replacedTurns, launchGen) = try await dbPool.write { db in
                guard let current = try TerminalSessionQueries.fetch(db, id: session.id) else {
                    throw TerminalSessionQueryError.notFound(session.id)
                }
                // A marked row never starts fresh (the guard above); one the
                // phone marked since the list read it is refused here, in the
                // write that would reset it (codex P2-5), as reopen does.
                if try TerminalSessionQueries.deleteRequestMark(db, id: session.id).mark != nil { return (nil, nil, nil, nil) }
                // The run mark Start fresh clears, for its undo (#2965).
                let turns = try TerminalSessionQueries.agentTurns(db, id: session.id)
                if let uuid {
                    try TerminalSessionQueries.replaceAgentSessionID(db, id: session.id, uuid: uuid)
                } else {
                    try TerminalSessionQueries.resetAgentSession(db, id: session.id)
                }
                // A launch like any other (#2965): `last_active_at` now, and the
                // launch generation its undo holds; any launch since bumps it.
                let touched = try TerminalSessionQueries.touch(db, id: session.id)
                return (try TerminalSessionQueries.fetch(db, id: session.id) ?? current, current, turns, touched)
            }
        } catch {
            await failed(session, "Could not start the session fresh", error, ticket: ticket)
            return
        }
        guard let row else {
            reportSwitchError(TargetStartError.closingElsewhere.errorDescription ?? "", projectID: session.projectID, ticket: ticket)
            return
        }
        resumeFailed.remove(row.id)
        // Another run won the row (a wake, #2965): the launch stops it,
        // takes the row back and goes once more; refused again, the
        // replaced conversation returns.
        if let replaced, let launchGen {
            terminalCenter?.freshStartHooks[row.id] = Self.freshStartHooks(
                dbPool, replaced: replaced, replacedTurns: replacedTurns, fresh: uuid, launchGen: launchGen
            )
        }
        await activate(row, fresh: true, prompt: nil, placement: placement, ticket: ticket)
        terminalCenter?.freshStartHooks[row.id] = nil
    }

    /// Start fresh's row hooks (#2965) for row `replaced` (as read before
    /// Start fresh wrote `fresh`, nil for Codex; `replacedTurns` is its
    /// `agent_turns` then): `reclaim` writes `fresh` back over the replaced
    /// id a winning run's hook stored, `undo` puts the replaced conversation
    /// back over `fresh`, its run mark included, only while the row was not
    /// launched since by anyone else: `launch_gen` still the token, which is
    /// `launchGen` (Start fresh's own launch) or, once `reclaim` relaunched
    /// this rollback's own retry, the generation that relaunch returned.
    ///
    /// `stillOwns` says whether the row still holds the token: only then is
    /// the run the host refused for older than Start fresh, and the retry
    /// may stop it.
    ///
    /// Writers of `launch_gen` and of the conversation id while the undo
    /// is pending, and who wins:
    /// - the Desktop's open and another Start fresh (`touch`, in the
    ///   transaction that reads the id they launch) and Go's reopen
    ///   (`UPDATE … launch_gen + 1 … RETURNING agent_session_id`): each
    ///   bumps the generation, so a later undo is refused; an undo that
    ///   committed first is the id that launch reads. An open of a row
    ///   whose pane this Desktop holds live (the retry's own pane among
    ///   them) only focuses it and keeps the generation. A newer launch
    ///   that the host refused Start fresh for is never stopped: the retry
    ///   checks `stillOwns` first and ends with no undo. The stop then
    ///   targets only the run the refusal named, never a run started since.
    ///   Residual, narrowed but not closed: a launch that bumps the
    ///   generation between the check and the stop finds the named run
    ///   still live, so the host gives it no run of its own; the named run
    ///   is still stopped, the reclaim refuses, and the retry ends with no
    ///   undo and no run. A wake's reopen
    ///   matches only the id its Admit judged (not marked deleting): a wake
    ///   that finds Start fresh's id instead stops with no bump, so the
    ///   undo still holds its token.
    /// - `reclaim` (this retry's relaunch after the winner stopped): writes
    ///   only while `launch_gen` is still the token, bumps it and hands the
    ///   new one to the undo, which still owns the row. A launch by anyone
    ///   else between Start fresh and the reclaim refuses it: the retry ends
    ///   with no undo, and the newer launch keeps the row.
    /// - the agent's SessionStart hooks (`SwitchTerminalAgentSessionID`,
    ///   `SetTerminalAgentSessionID`): store an id without a launch; the
    ///   undo's `agent_session_id IS fresh` refuses after another id.
    /// - the undo itself: once, since afterwards the id is no longer fresh.
    /// An app crash with the undo pending loses the token (it lives in
    /// memory): no undo, the row stays on the fresh id. A session host
    /// crash ends the retry's run; the undo is then decided as for a run
    /// that never started, under the same generation guard.
    static func freshStartHooks(
        _ dbPool: DatabasePool, replaced: TerminalSession, replacedTurns: String?, fresh: String?, launchGen: Int64
    ) -> TerminalCenter.FreshStartHooks {
        let token = FreshStartToken(launchGen)
        return .init(
            stillOwns: {
                do {
                    let held = token.launchGen
                    // A row marked deleting is not owned either: its reclaim
                    // would be refused, so its run is not stopped for it.
                    let gen = try await dbPool.read { db in
                        try Int64.fetchOne(db, sql: """
                            SELECT launch_gen FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL
                            """, arguments: [replaced.id])
                    }
                    return gen == held
                } catch {
                    // Unproven, not lost: the retry says so and never stops a run on it.
                    NSLog("WorkbenchesViewModel: could not read session %lld's launch generation for Start fresh: %@",
                          replaced.id, error.localizedDescription)
                    throw error
                }
            },
            reclaim: {
                do {
                    let held = token.launchGen
                    let gen = try await dbPool.write { db in
                        try TerminalSessionQueries.reclaimFreshConversation(
                            db, id: replaced.id, fresh: fresh, winner: replaced.agentSessionID, launchGen: held
                        )
                    }
                    guard let gen else { return false }
                    token.launchGen = gen
                    return true
                } catch {
                    NSLog("WorkbenchesViewModel: could not take session %lld back for Start fresh: %@",
                          replaced.id, error.localizedDescription)
                    throw error
                }
            },
            undo: {
                do {
                    let gen = token.launchGen
                    try await dbPool.write { db in
                        try TerminalSessionQueries.restoreConversation(
                            db, id: replaced.id, replaced: fresh, launchGen: gen,
                            sessionID: replaced.agentSessionID, transcriptPath: replaced.transcriptPath,
                            agentTurns: replacedTurns
                        )
                    }
                } catch {
                    // Once only: the pane says that it was not given back.
                    NSLog("WorkbenchesViewModel: could not restore session %lld's conversation: %@",
                          replaced.id, error.localizedDescription)
                    throw error
                }
            }
        )
    }

    /// The launch generation Start fresh's pending undo holds; `reclaim`
    /// moves it to its own retry's relaunch.
    @MainActor
    private final class FreshStartToken {
        var launchGen: Int64
        init(_ launchGen: Int64) { self.launchGen = launchGen }
    }

    /// An empty name is refused (the title stays as it was).
    func rename(_ session: TerminalSession, to title: String) async {
        setSessionError(nil, projectID: session.projectID)
        do {
            try await dbPool.write { try TerminalSessionQueries.rename($0, id: session.id, title: title) }
        } catch TerminalSessionQueryError.emptyTitle {
            return
        } catch {
            // `failed` also drops a session deleted elsewhere from the list and pane.
            await failed(session, "Could not rename the session", error)
            return
        }
        await loadSessions(projectID: session.projectID)
    }

    // MARK: - Titles

    /// Starts the 2-minute AI-title poll over live sessions (spec §5). Once,
    /// from `AppState.initWorkbenches`; calling it again restarts it.
    func startTitleRefresh() {
        titleTask?.cancel()
        titleTask = Task { [weak self] in
            // Ends once the VM is gone: `self` is re-checked around each wait.
            while !Task.isCancelled {
                guard let sleep = self?.titleSleep else { return }
                await sleep(Self.titleRefreshInterval)
                guard let self, !Task.isCancelled else { return }
                await refreshTitles()
            }
        }
    }

    func stopTitleRefresh() {
        titleTask?.cancel()
        titleTask = nil
    }

    /// A setup re-run replaces this view model (`AppState.initWorkbenches`):
    /// its loops and watchers end now instead of whenever the object is
    /// released — the title poll, the asks poll, every page's git poll,
    /// refs watchers and app-activation observer, and the code viewer's
    /// FSEvents streams. One-shot work (an Undo window's delete, a
    /// cleanup, a host reattach) still finishes: it does what the owner
    /// asked for.
    func stop() {
        isStopped = true
        stopTitleRefresh()
        asks.stop()
        for id in gitWatching { stopGitWatching(projectID: id) }
        codeFiles.stopWatchingFolders()
    }

    /// Asks for an AI title for every live session that still needs one.
    func refreshTitles() async {
        guard let center = terminalCenter else { return }
        for id in center.liveIDs.sorted() {
            await refreshTitle(sessionID: id)
        }
    }

    /// One title attempt for `sessionID` if `TerminalSessionPolicy.needsTitle`
    /// says so. Only a failed call counts as an attempt (a refusal while
    /// background AI is paused is not one): `written: false`
    /// (no owner message yet) cost no AI call and must not use the budget up
    /// before the owner has typed; `maxNotYetTitledPolls` of those in a row
    /// pause the poll for that session until the owner switches back to it. A session with no transcript yet cannot
    /// have one, so it spawns no CLI at all (`TerminalCenter.mayHaveOwnerText`). Failures are logged, never shown.
    func refreshTitle(sessionID: Int64) async {
        guard let titleService else { return }
        let row: TerminalSession?
        let reportedState: Bool
        do {
            (row, reportedState) = try await dbPool.read {
                (try TerminalSessionQueries.fetch($0, id: sessionID), try TerminalSessionQueries.hasReportedState($0, id: sessionID))
            }
        } catch {
            NSLog("WorkbenchesViewModel: could not read session %lld for its title: %@", sessionID, error.localizedDescription)
            return
        }
        guard let row, TerminalSessionPolicy.needsTitle(row, attempts: titleAttempts[sessionID, default: 0]),
              notYetTitledStreak[sessionID, default: 0] < Self.maxNotYetTitledPolls,
              row.agentSessionID != nil, terminalCenter?.mayHaveOwnerText(row, reportedState: reportedState) ?? true else { return }
        do {
            if try await titleService(row).written {
                notYetTitledStreak[sessionID] = nil
                await loadSessions(projectID: row.projectID)
            } else {
                notYetTitledStreak[sessionID, default: 0] += 1
            }
        } catch {
            guard Self.countsAsTitleAttempt(error) else { return }
            titleAttempts[sessionID, default: 0] += 1
            NSLog("WorkbenchesViewModel: title for session %lld failed: %@", sessionID, error.localizedDescription)
        }
    }

    /// Whether a failed title call uses the attempt budget up. A refusal
    /// while background AI is paused (a background run's session) ran no
    /// model: it does not, so the title is still asked for once allowed.
    nonisolated static func countsAsTitleAttempt(_ error: Error) -> Bool {
        !((error as? CLIRunnerError)?.isBackgroundAIPaused ?? false)
    }

    // MARK: - Process exits

    /// The center's exit hook: a relaunch of a stored id (a resume, or a
    /// `--session-id` when no transcript was found) that exits non-zero within
    /// `resumeFailureWindow` of launch is a failed resume. 127 is not: Claude
    /// Code was not found, and Start fresh would fail the same way. Nor is a
    /// run that ended without the record of its start: no agent ran. An exit Watchtower
    /// did not cause (`closedByApp` false) also starts the automatic cleanup of
    /// a finished placed session (`startPlacedCleanup`), which decides itself whether the row
    /// qualifies.
    func sessionExited(_ id: Int64, code: Int32?, closedByApp: Bool = false) {
        // A row marked deleted whose run outlived the last launch (board
        // #1716) is cleaned up now, never by the placed cleanup.
        if !deletedRowExited(id), !closedByApp { startPlacedCleanup(sessionID: id) }
        // The run ended: what the owner pasted into its Workchat goes with it
        // (#604 S9), off the main thread.
        if let store = attachmentStore {
            Task.detached(priority: .utility) { store.remove(sessionID: id) }
        }
        guard let started = resumeStarts.removeValue(forKey: id) else { return }
        if let code, code != 0, code != 127, terminalCenter?.endedUnmarked(id) != true,
           now().timeIntervalSince(started) < Self.resumeFailureWindow {
            resumeFailed.insert(id)
        }
    }

    /// Scopes the terminal center's hosted runs to this workspace (its
    /// database path, `SessionHostPaths.scope`), then reattaches once the
    /// session host connection (`TerminalCenter.startSessionHost`) is done;
    /// with none begun it ends at once. `activate` waits for it
    /// (`hostReattach`), not for the stops of stray runs. Its end, whatever
    /// the reattach did, marks the center's liveness settled.
    func startHostReattach() {
        terminalCenter?.sessionHostScope = SessionHostPaths.scope(databasePath: dbPool.path)
        terminalCenter?.sessionHostDatabase = dbPool.path
        let connection = terminalCenter?.sessionHostConnection
        hostReattach = Task { [weak self, weak center = terminalCenter] in
            await connection?.value
            await self?.reattachHostedSessions()
            center?.markHostRunsSettled()
        }
    }

    /// The launch sweep of pasted Workchat files (#711, #604 S9: every
    /// session not running loses its folder), once the launch's reattach is
    /// done (`hostReattach`): only then does `liveIDs` hold every run that
    /// survived the restart, and those keep theirs.
    func sweepAttachmentsAfterReattach() async {
        await hostReattach?.value
        guard let store = attachmentStore, let center = terminalCenter,
              let waiting = hostRestartWaitingRows() else { return }
        // A row the v1-host restart will resume keeps its files too.
        let live = center.liveIDs.union(waiting)
        await Task.detached(priority: .utility) { store.sweep(keepingSessions: live) }.value
    }

    /// Adopts the runs the session host still holds (board #496): asks the
    /// host for its list, reads the rows it names, and lets the terminal
    /// center adopt, stop or report each (`TerminalCenter.reattach`). Without
    /// a connected host it does nothing. A list or row read that fails is
    /// logged and changes nothing — no run is stopped over a failed read;
    /// the rows read as stopped.
    func reattachHostedSessions() async {
        guard let center = terminalCenter, let host = center.sessionHost else { return }
        let listed: [SessionHostSessionInfo]
        do {
            listed = await runsLeftForReattach(try await host.list(), host: host)
        } catch {
            NSLog("WorkbenchesViewModel: could not list the session host's sessions: %@", String(describing: error))
            return
        }
        guard !listed.isEmpty else { return }
        let ids = Set(listed.map(\.row))
        let rows: [Int64: TerminalSession]
        do {
            rows = try await dbPool.read { db in
                var found: [Int64: TerminalSession] = [:]
                for id in ids {
                    if let row = try TerminalSessionQueries.fetch(db, id: id) { found[id] = row }
                }
                return found
            }
        } catch {
            NSLog("WorkbenchesViewModel: could not read the hosted sessions' rows: %@", error.localizedDescription)
            return
        }
        await center.reattach(listed, rows: rows)
    }

    // MARK: - Private

    /// A new session's id for `agent`: one the app chooses
    /// (`AgentSessionCaps.appSessionID`, Claude Code's `--session-id`), or nil
    /// for an agent that mints its own (its first SessionStart stores it).
    private static func newSessionID(for agent: AgentKind) -> String? {
        agent.session.caps.appSessionID ? agent.session.newSessionID() : nil
    }

    func project(id: Int64) async -> Workbench? {
        if let known = summaries.first(where: { $0.id == id })?.project { return known }
        do {
            let fetched = try await dbPool.read { try WorkbenchQueries.fetch($0, id: id) }
            if let fetched { return fetched }
            setSessionError("Workbench \(id) no longer exists.", projectID: id)
        } catch {
            setSessionError("Could not read the workbench: \(error.localizedDescription)", projectID: id)
        }
        return nil
    }

    /// A new agent row's workbench, the owner's worktree choice, the
    /// target's text (the worktree's name), for `placementForNewSession`,
    /// and the bench folder it starts in (Go's start only, `startInGo`).
    typealias SessionPlacing = (project: Workbench, choice: WorktreeChoice, targetText: String?, folder: StartFolder)

    /// Why a new session of `agent` is refused before anything is written,
    /// nil when it may start. An agent no registry row has (an unknown
    /// `workbench.default_agent`) is refused by name before the policy reads
    /// it: never run as another (spec P1); then one whose launch is not built
    /// yet, with its reason; then an agent the organization's policy forbids
    /// (#608). `createAndActivate` checks every start with it;
    /// the hand-off sheet asks it before it closes.
    func newSessionRefusal(agent: AgentKind) -> String? {
        guard agent.isKnown else { return AgentChoicePresentation.unknownDefaultAgentRefusal(agent) }
        if let refusal = agent.launchRefusal { return refusal }
        return ConnectionTest.policyRefusal(provider: agent.rawValue, policy: managedPolicy())
    }

    /// The created row, or nil when it could not be written (the error is
    /// reported already).
    @discardableResult
    private func createAndStart(
        _ new: TerminalSessionQueries.NewSession,
        prompt: String?,
        placement: Placement = .show,
        ticket: Int,
        placing: SessionPlacing? = nil
    ) async -> TerminalSession? {
        try? await createAndActivate(
            new, prompt: prompt, placement: placement, ticket: ticket, checkLaunch: false, placing: placing
        )
    }

    /// `createAndStart` that throws `TargetStartError.failed` once the
    /// failure is reported, and with `checkLaunch` also when the launch did
    /// not run (`launchCheck`). `ticket` is nil only for `.background`;
    /// `backgroundStart` is then the start's own ticket when its caller took
    /// one at its entry point (`beginBackgroundStart`).
    /// `placing` (a workbench agent row): the row is inserted in the
    /// workbench folder and put on screen at once ("Starting…"), then moved
    /// where `placementForNewSession` decides, in the workbench's placement
    /// turn — making a worktree takes seconds, the owner sees the session
    /// meanwhile. A row placed in a new worktree runs the workbench's setup
    /// command before its agent's first start — when that launch does not
    /// run, `startNotice` gives the command to run by hand.
    /// With `goSessionStart` set, a workbench agent row (`placing`) is
    /// started by Go instead (`startInGo`).
    private func createAndActivate(
        _ new: TerminalSessionQueries.NewSession,
        prompt: String?,
        placement: Placement,
        ticket: Int?,
        checkLaunch: Bool,
        placing: SessionPlacing? = nil,
        backgroundStart: Int? = nil
    ) async throws -> TerminalSession {
        if let ticket { clearSwitchError(projectID: new.projectID, ticket: ticket) }
        // Every new agent session passes here (New Session, Work on It, the
        // phone, drift Fix, an automation's session()): an agent the
        // organization's policy forbids (#608) is never started — nor counts
        // as a start, so the start in flight stays the latest (#1190).
        // `case .agent`, not `kind.agent`: that one hides an unknown agent.
        if case let .agent(agent) = new.kind, let refusal = newSessionRefusal(agent: agent) {
            reportStartError(refusal, projectID: new.projectID, ticket: ticket)
            throw TargetStartError.failed(refusal)
        }
        let start = beginStart(projectID: new.projectID, ticket: ticket ?? backgroundStart)
        if let placing, let wait = goSessionStart {
            return try await startInGo(
                new, prompt: prompt, placement: placement, ticket: ticket, start: start, checkLaunch: checkLaunch,
                placing: placing, wait: wait
            )
        }
        // A failed insert leaves none of the notice shown when it began beside its error.
        if placing != nil, let projectID = new.projectID { setStartNotice(nil, projectID: projectID, start: start) }
        var row = try await insertSession(new, ticket: ticket)
        let id = row.id
        defer {
            startingRows[id] = nil
            preparingSessions.remove(id)
        }
        var setup: String?
        // Go's starts of this workbench in other processes take the same
        // placement lock: held from the place decision until the run is listed.
        var lock: PlacementLock?
        defer { lock?.release() }
        if let placing {
            startingRows[id] = row
            preparingSessions.insert(id)
            placeInLayout(row, fresh: true, placement: placement, ticket: ticket)
            await loadSessions(projectID: row.projectID)
            lock = await PlacementLock.acquire(
                path: GoSessionStartContract.lockPath(databasePath: dbPool.path, workbenchID: placing.project.id),
                waitingUpTo: Self.placementLockWait
            )
            if lock == nil {
                NSLog("WorkbenchesViewModel: workbench %lld's placement lock was not taken; session %lld is placed without it",
                      placing.project.id, id)
            }
            row = try await place(row, placing: placing, ticket: ticket, start: start)
            let command = placing.project.worktreeSetup.trimmingCharacters(in: .whitespacesAndNewlines)
            if row.worktreeBranch != nil, !command.isEmpty { setup = placing.project.worktreeSetup }
            // Deleted while its place was decided: it never launches.
            if await wasDeleted(id) { throw TargetStartError.failed(Self.deletedBeforeStart(id)) }
        }
        await activate(row, fresh: true, prompt: prompt, placement: placement, ticket: ticket, setup: setup)
        if lock != nil {
            await waitUntilListed(row.id)
            lock?.release()
            lock = nil
        }
        if let setup, let projectID = row.projectID, launchFailure(row) != nil {
            // The setup runs only on a placed row's first launch; a resume never runs it.
            let line = "The worktree setup command did not run — run it in the terminal: "
                + setup.trimmingCharacters(in: .whitespacesAndNewlines)
            setStartNotice(line, projectID: projectID, start: start, appending: true)
        }
        if checkLaunch { try await launchCheck(row) }
        return row
    }

    /// The new folder row moved where `placementForNewSession` decides, in
    /// the workbench's placement turn; the row as it is when the folder is
    /// the place. A row that could not be moved into its new worktree is
    /// deleted (it never ran) and the failure reported and thrown; the
    /// worktree stays on disk.
    private func place(
        _ row: TerminalSession, placing: SessionPlacing, ticket: Int?, start: Int
    ) async throws -> TerminalSession {
        let projectID = placing.project.id
        // Only agent rows are placed; a worktree is always made for its agent.
        guard let agent = row.kind.agent else { return row }
        return try await inPlacementTurn(projectID) {
            let place = await placementForNewSession(
                project: placing.project, choice: placing.choice, targetID: row.targetID, targetText: placing.targetText,
                agent: agent, rowID: row.id
            )
            guard let branch = place.worktreeBranch else {
                setStartNotice(place.notice, projectID: projectID, start: start)
                return row
            }
            let placed: TerminalSession
            do {
                placed = try await dbPool.write {
                    try TerminalSessionQueries.place(
                        $0, id: row.id, folderPath: place.folderPath, worktreeBranch: branch, worktreeBase: place.worktreeBase
                    )
                }
            } catch {
                setStartNotice(nil, projectID: projectID, start: start)
                // The owner deleted it meanwhile: nothing to report.
                if await wasDeleted(row.id) { throw TargetStartError.failed(Self.deletedBeforeStart(row.id)) }
                do {
                    try await dbPool.write { try TerminalSessionQueries.delete($0, id: row.id) }
                } catch {
                    NSLog("WorkbenchesViewModel: the unplaced session %lld could not be deleted: %@",
                          row.id, error.localizedDescription)
                }
                forgetInLayout(row.id, projectID: projectID)
                let message = "Could not move the session into its worktree: \(error.localizedDescription)"
                    + " — the worktree \(place.folderPath) on \(branch) was kept."
                reportStartError(message, projectID: projectID, ticket: ticket)
                await loadSessions(projectID: projectID)
                throw TargetStartError.failed(message)
            }
            setStartNotice(place.notice, projectID: projectID, start: start)
            startingRows[placed.id] = placed
            return placed
        }
    }

    /// How long the Swift path waits for the workbench's placement lock (Go's
    /// `placementLockWait`); past it the start goes on without the lock.
    static let placementLockWait: Duration = .seconds(60)

    /// Holds the Swift path's placement lock until the session host lists
    /// the row's run (a Go start deciding meanwhile then sees it), for at most
    /// a few seconds: a launch that did not run is never listed.
    private func waitUntilListed(_ id: Int64) async {
        guard terminalCenter?.states[id] == .running, let host = terminalCenter?.sessionHost else { return }
        for _ in 0..<30 {
            if let listed = try? await host.list(), listed.contains(where: { $0.row == id }) { return }
            try? await Task.sleep(for: .milliseconds(100))
        }
    }

    // MARK: New sessions through Go (Go hub 3 Task 8)

    /// A new workbench agent session started by Go: `workbench session
    /// start` writes the row and answers at once, the row goes on screen as
    /// Starting… (instant start, #942) while Go's detached finish places it
    /// — the folder or its own worktree, as `placing.choice` and the live runs say,
    /// under the workbench's placement lock (`GoSessionStartContract`), so
    /// several starts each show their row at once — and launches it in the
    /// session host; the pane then attaches to that run (the reattach path:
    /// nothing launches from Swift). The copy is the Swift path's: a refusal
    /// before any row is reported for `ticket`, a row Go could not move into
    /// its worktree is reported, deleted and dropped from the layout, any
    /// other failure Go recorded shows in its pane and the row stays. A row
    /// deleted while Starting… (PROJ-17) never shows: a run Go launched for
    /// it meanwhile is stopped. Go's line about the place lands on
    /// `startNotice` unless a later start of the workbench began since
    /// (`start`, `setStartNotice`).
    private func startInGo(
        _ new: TerminalSessionQueries.NewSession,
        prompt: String?,
        placement: Placement,
        ticket: Int?,
        start: Int,
        checkLaunch: Bool,
        placing: SessionPlacing,
        wait: GoSessionStartWait
    ) async throws -> TerminalSession {
        // A refusal or failure before the row is on screen withdraws the start
        // (`withdrawStart`): it never says anything, so it is not the latest.
        func fail(_ message: String) -> TargetStartError {
            withdrawStart(start, projectID: new.projectID)
            reportStartError(message, projectID: new.projectID, ticket: ticket)
            return .failed(message)
        }
        guard let projectID = new.projectID, let agent = new.kind.agent else {
            throw fail("Only a workbench agent session starts this way.")
        }
        guard let cli else { throw fail("No CLI is available to start the session.") }
        let request = SessionStartRequest(
            workbenchID: projectID, targetID: new.targetID, agent: agent, place: placing.choice, title: new.title,
            brief: prompt, automationRunID: new.automationRunID, folderID: placing.folder.id
        )
        let id: Int64
        do {
            id = try await callSessionStart(request, cli: cli, wait: wait, ticket: ticket).sessionID
        } catch {
            withdrawStart(start, projectID: projectID)
            throw error
        }
        let fetched: TerminalSession?
        do {
            fetched = try await dbPool.read { try TerminalSessionQueries.fetch($0, id: id) }
        } catch {
            throw fail("Could not read session #\(id): \(error.localizedDescription)")
        }
        guard var row = fetched else {
            withdrawStart(start, projectID: projectID)
            throw TargetStartError.failed(Self.deletedBeforeStart(id))
        }
        startingRows[id] = row
        preparingSessions.insert(id)
        defer {
            startingRows[id] = nil
            preparingSessions.remove(id)
        }
        placeInLayout(row, fresh: true, placement: placement, ticket: ticket)
        await loadSessions(projectID: projectID)
        await hostReattach?.value
        let outcome = await awaitGoLaunch(id, wait: wait)
        if case let .deleted(run) = outcome {
            await stopDeletedStart(id, run: run)
            throw TargetStartError.failed(Self.deletedBeforeStart(id))
        }
        let state = try? await dbPool.read { db in
            (try TerminalSessionQueries.fetch(db, id: id), try TerminalSessionQueries.goStartRow(db, id: id))
        }
        if let placed = state?.0 { row = placed } // Go moved it into its worktree meanwhile, when it did
        let notice = state?.1?.notice
        if case let .failed(reason) = outcome, reason.hasPrefix(GoSessionStartContract.moveFailedPrefix) {
            throw await failedMove(row, message: notice ?? reason, ticket: ticket, start: start)
        }
        setStartNotice(placing.folder.notice, notice, projectID: projectID, start: start)
        noteHookSentence(of: notice, row: id, agent: agent, projectID: projectID)
        let isLatest = ticket.map { isLatestSwitch($0, projectID: projectID) } ?? false
        let previous = terminalCenter?.focusOrder.last
        if ticket != nil { notYetTitledStreak[id] = nil }
        try await showGoOutcome(outcome, row: row, agent: agent, focus: isLatest)
        placeInLayout(row, fresh: true, placement: placement, ticket: ticket)
        await loadSessions(projectID: projectID)
        if isLatest, let previous, previous != id { await refreshTitle(sessionID: previous) }
        if checkLaunch { try await goLaunchCheck(row, outcome: outcome, agent: agent, wait: wait) }
        return row
    }

    /// `workbench session start`; a refusal is reported for `ticket` and
    /// thrown — a missing agent as `agentNotFound` with the Swift launch's line.
    private func callSessionStart(
        _ request: SessionStartRequest, cli: WorkbenchCLI, wait: GoSessionStartWait, ticket: Int?
    ) async throws -> SessionStartResult {
        do {
            return try await cli.sessionStart(request, timeout: wait.cliTimeout)
        } catch let WorkbenchCLIError.agentNotFound(missing) {
            let line = WorkbenchCLIError.agentNotFound(missing).localizedDescription
            reportStartError(line, projectID: request.workbenchID, ticket: ticket)
            throw TargetStartError.agentNotFound(missing)
        } catch let WorkbenchCLIError.startRefused(_, sentence) {
            // Go's sentence alone (`Install Watchtower in hub first`).
            reportStartError(sentence, projectID: request.workbenchID, ticket: ticket)
            throw TargetStartError.failed(sentence)
        } catch {
            let message = "Could not start the session: \(Self.cliReason(error))"
            reportStartError(message, projectID: request.workbenchID, ticket: ticket)
            throw TargetStartError.failed(message)
        }
    }

    /// The pane of a Go start: attached to Go's run (or, with the host gone
    /// meanwhile, adopted by the reattach once it is back), or Go's failure
    /// line. A row deleted just as it attached is stopped and thrown.
    private func showGoOutcome(_ outcome: GoLaunchOutcome, row: TerminalSession, agent: AgentKind, focus: Bool) async throws {
        switch outcome {
        case let .launched(info):
            if let center = terminalCenter, center.sessionHost != nil {
                center.adopt(row, info: info)
            } else {
                await reattachHostedSessions()
            }
            if await wasDeleted(row.id) {
                await stopDeletedStart(row.id, run: info)
                throw TargetStartError.failed(Self.deletedBeforeStart(row.id))
            }
            if focus { terminalCenter?.focus(row.id) }
        case let .failed(reason):
            terminalCenter?.refuseLaunch(row, reason: Self.goStartPaneLine(reason, agent: agent))
        case .deleted:
            break
        }
    }

    /// Where Go's start of row `id` stands: its run in the session host (this
    /// workspace's scope; the newest when the host holds several), the
    /// failure Go recorded on the row, or the row deleted — gone, or in the
    /// Undo batch, then with the run Go launched for it meanwhile. Asked
    /// every `wait.poll` until `wait.deadline` of wall-clock time; past that
    /// it failed. With no session host yet it keeps asking the row and waits
    /// for one. A list or row read that fails is asked again on the next poll.
    private func awaitGoLaunch(_ id: Int64, wait: GoSessionStartWait) async -> GoLaunchOutcome {
        let clock = ContinuousClock()
        let deadline = clock.now.advanced(by: wait.deadline)
        repeat {
            let pendingDelete = pendingDeletes.ids.contains(id)
            if let host = terminalCenter?.sessionHost, let listed = try? await host.list() {
                let scope = terminalCenter?.sessionHostScope ?? ""
                if let info = listed.filter({ $0.row == id && ($0.scope.isEmpty || $0.scope == scope) })
                    .max(by: { $0.startedAtMs < $1.startedAtMs }) {
                    return pendingDelete ? .deleted(run: info) : .launched(info)
                }
            }
            do {
                guard let state = try await dbPool.read({ try TerminalSessionQueries.goStartRow($0, id: id) }) else {
                    return .deleted(run: nil)
                }
                if let failure = state.failure { return pendingDelete ? .deleted(run: nil) : .failed(failure) }
            } catch {
                NSLog("WorkbenchesViewModel: session %lld's start could not be read: %@", id, error.localizedDescription)
            }
            await wait.sleep(wait.poll)
        } while clock.now < deadline
        return pendingDeletes.ids.contains(id) ? .deleted(run: nil) : .failed(GoSessionStartWait.timedOutReason)
    }

    /// A row deleted while it was Starting…: the run Go launched for it is
    /// stopped (the host's Stop, no worktree cleanup) and the pane closed.
    /// With no run seen it is stopped anyway (idempotent): Go may have
    /// launched it after the last host read (Go's finish also stops a run
    /// whose row is gone right after its launch).
    private func stopDeletedStart(_ id: Int64, run: SessionHostSessionInfo?) async {
        await terminalCenter?.close(sessionID: id)
        guard run?.exited != true, let cli else { return }
        do {
            try await cli.sessionStop(sessionID: id)
        } catch {
            NSLog("WorkbenchesViewModel: the run of deleted session %lld could not be stopped: %@",
                  id, error.localizedDescription)
        }
    }

    /// A row Go could not move into the worktree it made: as on the Swift
    /// path, the failure (naming the kept worktree) is reported, the
    /// never-run row deleted and dropped from the layout.
    private func failedMove(_ row: TerminalSession, message: String, ticket: Int?, start: Int) async -> TargetStartError {
        if let projectID = row.projectID {
            setStartNotice(nil, projectID: projectID, start: start)
            forgetInLayout(row.id, projectID: projectID)
        }
        do {
            try await dbPool.write { try TerminalSessionQueries.delete($0, id: row.id) }
        } catch {
            NSLog("WorkbenchesViewModel: the unplaced session %lld could not be deleted: %@", row.id, error.localizedDescription)
        }
        reportStartError(message, projectID: row.projectID, ticket: ticket)
        await loadSessions(projectID: row.projectID)
        return .failed(message)
    }

    /// The pane line of a start Go could not finish: a missing agent as the
    /// Swift launch shows it (`TerminalLaunch.exitMessage`), else Go's reason
    /// after the app's prefix, as the host-down line is.
    static func goStartPaneLine(_ reason: String, agent: AgentKind) -> String {
        if reason == GoSessionStartContract.agentNotFoundReason(agent.rawValue) {
            return TerminalLaunch.exitMessage(code: 127, agent: agent)
        }
        let reason = reason.trimmingCharacters(in: .whitespacesAndNewlines)
        return "[Watchtower] " + (reason.isEmpty ? GoSessionStartWait.noReason : reason)
    }

    /// The CLI's own sentence for a refused start (its stderr), else the
    /// error's description.
    private static func cliReason(_ error: Error) -> String {
        if case let .nonZeroExit(_, stderr)? = error as? CLIRunnerError {
            let text = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            if !text.isEmpty { return text }
        }
        return error.localizedDescription
    }

    /// Whether the owner deleted the new row while its start placed it: it
    /// waits in the Undo batch, or the batch already committed. A failed
    /// read is not a delete.
    private func wasDeleted(_ id: Int64) async -> Bool {
        if pendingDeletes.ids.contains(id) { return true }
        let exists = try? await dbPool.read { try TerminalSessionQueries.fetch($0, id: id) != nil }
        return exists == false
    }

    private static func deletedBeforeStart(_ id: Int64) -> String { "Session #\(id) was deleted before it started." }

    /// Writes the new row; a failure is reported and thrown.
    private func insertSession(_ new: TerminalSessionQueries.NewSession, ticket: Int?) async throws -> TerminalSession {
        do {
            return try await dbPool.write { try TerminalSessionQueries.create($0, new) }
        } catch {
            let message = "Could not create a terminal session: \(error.localizedDescription)"
            reportStartError(message, projectID: new.projectID, ticket: ticket)
            throw TargetStartError.failed(message)
        }
    }

    /// An owner's switch reports on the page (`reportSwitchError`); a
    /// background start (no ticket) only logs — its caller gets the error,
    /// and the owner's page is not its to change.
    private func reportStartError(_ message: String, projectID: Int64?, ticket: Int?) {
        guard let ticket else {
            NSLog("WorkbenchesViewModel: background session start failed: %@", message)
            return
        }
        reportSwitchError(message, projectID: projectID, ticket: ticket)
    }

    /// Starts (unless running) and focuses `row`, refreshes its list, places
    /// it in its own project's layout, then titles the session the owner
    /// switched away from. A switch superseded by a later one (`beginSwitch`)
    /// only starts its session: the later switch decides what is focused
    /// and on screen. A background start (`ticket` nil, `.background`) is
    /// never the latest switch: it only starts its session and refreshes the
    /// list. `setup`: the worktree setup command, for a placed row's first
    /// launch only. `launchGen`: the generation a relaunch's own `touch` gave
    /// the row (`rowToLaunch`); a fresh start needs none. Returns why nothing
    /// was launched when the session host could not say whether the
    /// row still runs (#1086) or the agent's saved session could not be
    /// checked or reset (`rowToLaunch`), else nil.
    @discardableResult
    private func activate(
        _ row: TerminalSession,
        fresh: Bool,
        prompt: String?,
        placement: Placement,
        ticket: Int?,
        setup: String? = nil,
        launchGen: Int64? = nil
    ) async -> String? {
        // A row the host still runs is adopted at launch, never relaunched
        // beside it; a launch also waits for the host to take it.
        await hostReattach?.value
        let isLatest = ticket.map { isLatestSwitch($0, projectID: row.projectID) } ?? false
        let previous = terminalCenter?.focusOrder.last
        if ticket != nil { notYetTitledStreak[row.id] = nil } // the owner is back in it: ask again
        let gate: TerminalCenter.LiveHostRun = fresh ? .none : await liveHostRunGate(row, ticket: ticket)
        let launches = gate == .none
        var notPrepared: String?
        let restorable = (!launches || refusedAsUnsupported(row)) ? false : (fresh ? true : await restoreWorktree(row))
        if restorable, let center = terminalCenter,
           let plan = await rowToLaunch(
               row, fresh: fresh, launchGen: launchGen, center: center, ticket: ticket, refusal: &notPrepared
           ) {
            let row = plan.row
            await ensureInstallBeforeLaunch(row)
            let mode = await center.launch(
                row, fresh: fresh, prompt: prompt, resume: plan.resume, setup: setup
            )
            // Keyed by the mode, whatever the agent (spec 2026-10-12 §7).
            switch mode {
            case .resumeAgent?:
                resumeStarts[row.id] = now()
            case .newAgent(_, sessionID: _?, _)? where !fresh:
                // A relaunch of the stored id: a missed transcript makes it a
                // `--session-id` of an id Claude Code already used, which it
                // refuses at once — only Start fresh (a new id) gets out.
                resumeStarts[row.id] = now()
            case nil:
                break
            default:
                resumeStarts[row.id] = nil
            }
            let notice = [center.launchNotice[row.id], mode == nil ? nil : plan.startedFresh].compactMap { $0 }.joined(separator: " ")
            if mode != nil, !plan.ownedElsewhere, let agent = row.kind.agent, agent.session.looksUpStoredPathAlone {
                // nil takes the sentence of the row's launch before this one away.
                let said = HookNotice.sentences(in: notice, agent: agent.displayName).joined(separator: " ")
                await center.recordHookNotice?(row.id, agent, said.isEmpty ? nil : said)
            }
            showLaunchNotice(notice.isEmpty ? nil : notice, of: row)
            // Asked again: a later switch may have begun during the awaits.
            if let ticket, isLatestSwitch(ticket, projectID: row.projectID) { center.focus(row.id) }
        }
        placeInLayout(row, fresh: fresh, placement: placement, ticket: ticket)
        await loadSessions(projectID: row.projectID)
        if isLatest, let previous, previous != row.id { await refreshTitle(sessionID: previous) }
        switch gate {
        case let .unknown(message), let .elsewhere(message): return message
        case .none, .shown: return notPrepared
        }
    }

    /// Whether a relaunch of `row` may go ahead (#1086): `.none` when it
    /// may. Not when the session host still holds a live run of the row —
    /// the pane lost it and read it as ended — which is adopted instead
    /// (and focused when its switch is still the latest after the host's
    /// answer), nor when the host could not say (`.unknown` with the
    /// message, reported; nothing starts beside an agent that may still run),
    /// nor when an earlier session host holds a live run of the row
    /// (`.elsewhere` with the refusal, reported; #3134, owner ask #2687:
    /// refused, not adopted).
    private func liveHostRunGate(_ row: TerminalSession, ticket: Int?) async -> TerminalCenter.LiveHostRun {
        guard let center = terminalCenter else { return .none }
        switch await center.adoptLiveHostRun(row) {
        case .none:
            return .none
        case .shown:
            if let ticket, isLatestSwitch(ticket, projectID: row.projectID) { center.focus(row.id) }
            return .shown
        case let .unknown(reason):
            let message = "Could not ask the session host whether this session still runs, so nothing was started: \(reason)"
            reportStartError(message, projectID: row.projectID, ticket: ticket)
            return .unknown(message)
        case let .elsewhere(socket):
            let message = Self.earlierHostRefusal(socket: socket)
            reportStartError(message, projectID: row.projectID, ticket: ticket)
            return .elsewhere(message)
        }
    }

    /// The refusal of a relaunch whose row still runs in an earlier session
    /// host (#3134); the Go twin is `sessionstart.LegacyRunError`.
    static func earlierHostRefusal(socket: String) -> String {
        "This session still runs in an earlier session host (\(socket)); stop it there or Start fresh."
    }

    /// Places `row` in its own project's layout when its switch is still
    /// the latest; a fresh row opens in its terminal either way. Safe to
    /// repeat: a start places its row at once and again after the launch.
    private func placeInLayout(_ row: TerminalSession, fresh: Bool, placement: Placement, ticket: Int?) {
        guard let projectID = row.projectID else { return }
        let isLatest = ticket.map { isLatestSwitch($0, projectID: projectID) } ?? false
        var updated = layout(projectID: projectID)
        // A new session opens in its terminal (#711): a fresh agent may
        // stop at a trust or login prompt the Workchat cannot show.
        if fresh { updated.setMode(false, sessionID: row.id) }
        if isLatest { updated = placing(row.id, placement, in: updated) }
        // A session put on screen closes the page screen over it: no
        // session is on screen while one is open (spec 2026-10-26 §3.1).
        if isLatest, placement != .background { closePageScreen(projectID: projectID) }
        if isLatest || updated != layout(projectID: projectID) { setLayout(updated, projectID: projectID) }
    }

    /// Whether `row` is of a kind this build does not know and was refused:
    /// shown `.unavailable` with the not-supported line, before any worktree
    /// restore, git status, ledger read or launch — nothing per-kind runs
    /// for it (A7b). A run the session host already holds for it (adopted
    /// at launch, `.running`) is not refused: it stays as it is. `reopen`
    /// asks first; `activate` again, for every launch path.
    private func refusedAsUnsupported(_ row: TerminalSession) -> Bool {
        guard let message = row.kind.unsupportedMessage else { return false }
        guard let center = terminalCenter else { return true }
        if center.states[row.id] == .running { return false }
        center.refuseLaunch(row, reason: message)
        return true
    }

    /// A resume of a placed row whose worktree directory is gone (cleaned
    /// up, or deleted by hand) re-adds it from its branch at the same path,
    /// so the agent's transcript resolves by cwd (spec 2026-10-14 §7). False
    /// — the row `.unavailable`, nothing launches — when the branch is gone
    /// too or the worktree could not be restored; never a start in the main
    /// folder. A setup command never runs here. An existing directory
    /// launches on the row's branch or one its own agent used there
    /// (`isStillHeld`).
    private func restoreWorktree(_ row: TerminalSession) async -> Bool {
        guard let branch = row.worktreeBranch, let projectID = row.projectID, let center = terminalCenter else { return true }
        if center.states[row.id] == .running { return true }
        guard let top = SessionStartPlacement.worktreeTop(ofCwd: row.folderPath) else { return true } // the launch reports the folder
        let exists = Self.isDirectory(row.folderPath)
        guard let cli else {
            let what = exists ? "at \(top) could not be checked" : "\(top) could not be restored"
            center.refuseLaunch(row, reason: "The worktree \(what): no CLI is available.")
            return false
        }
        if exists { return await isStillHeld(row, projectID: projectID, branch: branch, top: top) }
        // A worktree is restored only for the agent its session runs: the
        // CLI's "no --agent" would install every agent's integration.
        guard let agent = row.kind.agent else {
            center.refuseLaunch(row, reason: row.kind.unsupportedMessage
                ?? "The worktree \(top) could not be restored: the session runs no agent.")
            return false
        }
        do {
            let result = try await cli.worktreeEnsure(projectID: projectID, path: top, branch: branch, agent: agent)
            if result.created { return true }
            // An existing directory is a no-op (`created` false, nothing refused).
            if result.refused.isEmpty && result.error.isEmpty && Self.isDirectory(row.folderPath) {
                return await isStillHeld(row, projectID: projectID, branch: branch, top: top)
            }
            if result.refused == "unknown_branch" {
                center.refuseLaunch(
                    row, reason: "The worktree and its branch \(branch) were cleaned up — start a new session."
                )
            } else {
                let why = [result.refusedDetail, result.error, result.refused].first { !$0.isEmpty }
                    ?? "the directory is still missing."
                center.refuseLaunch(row, reason: "The worktree \(top) could not be restored: \(why)")
            }
        } catch {
            center.refuseLaunch(row, reason: "The worktree \(top) could not be restored: \(error.localizedDescription)")
        }
        return false
    }

    /// Whether the worktree at the row's folder is still the row's own. On
    /// `branch` it is. On another branch or a detached HEAD it is only when
    /// the session's own agent worked there on it: a `terminal_session_worktrees`
    /// pair (this row's id, the realpath(3)-resolved top, the branch now — ''
    /// for a detached HEAD) the state hooks recorded (spec 2026-10-14 §7).
    /// Anything else — a branch the session never used, a status that could
    /// not be read, a folder that is not a worktree of the workbench, an
    /// unreadable ledger — leaves the row `.unavailable` and false: never a
    /// launch in somebody else's worktree. Called with `cli` and a terminal
    /// center present (`restoreWorktree`).
    private func isStillHeld(_ row: TerminalSession, projectID: Int64, branch: String, top: String) async -> Bool {
        guard let cli, let center = terminalCenter else { return false }
        let status: WorkbenchGitStatus
        do {
            status = try await cli.gitStatus(
                projectID: projectID, folder: row.folderPath,
                folderID: nonHomeFolderID(row.workbenchFolderID, projectID: projectID)
            )
        } catch {
            center.refuseLaunch(row, reason: "The worktree at \(top) could not be checked: \(error.localizedDescription)")
            return false
        }
        guard status.git, status.statusOK, status.folderScope == .worktree else {
            let why = [status.statusError, status.note].first { !$0.isEmpty } ?? "it is not a worktree of the workbench."
            center.refuseLaunch(row, reason: "The worktree at \(top) could not be checked: \(why)")
            return false
        }
        if !status.detached, status.branch == branch { return true }
        // A non-detached status without a branch name is never matched
        // against the ledger's '' (detached) pairs.
        if status.detached || !status.branch.isEmpty {
            let roots = Array(Set([top, CodeRootPolicy.symlinkResolvedPath(URL(fileURLWithPath: top))]))
            let ledgerBranch = status.detached ? "" : status.branch
            let rowID = row.id
            do {
                let worked = try await dbPool.read {
                    try TerminalSessionQueries.hasWorktree($0, sessionID: rowID, roots: roots, branch: ledgerBranch)
                }
                if worked { return true }
            } catch {
                center.refuseLaunch(
                    row, reason: "The worktree at \(top) could not be checked: the session's worktree record "
                        + "could not be read (\(error.localizedDescription))."
                )
                return false
            }
        }
        let now = status.detached ? "a detached HEAD" : (status.branch.isEmpty ? "an unnamed branch" : status.branch)
        center.refuseLaunch(
            row, reason: "The worktree at \(top) is now on \(now), not \(branch) — start a new session."
        )
        return false
    }

    private static func isDirectory(_ path: String) -> Bool {
        var isDirectory: ObjCBool = false
        return FileManager.default.fileExists(atPath: path, isDirectory: &isDirectory) && isDirectory.boolValue
    }

    /// The row `activate` launches and, for the row of an agent that mints
    /// its own session id (`AgentSessionCaps.appSessionID` false), whether it
    /// resumes (decided here once; the center does not look for the
    /// transcript again). Such a relaunch whose stored id has no
    /// transcript forgets the id and transcript path BEFORE the launch (spec
    /// 2026-10-12 §5, §7), so the new session's SessionStart stores its own
    /// id. It forgets only the conversation it looked for, in the launch it
    /// belongs to (`launchGen`): when another launch (the hub's) or its hook
    /// took the row during the awaits before this, the row is read again and
    /// its conversation resumed. nil — nothing launches, the failure reported —
    /// when the agent's transcript folder could not be listed (the id stays) or the reset did
    /// not go in; `refusal` is the line reported. An agent whose stored path
    /// is all there is to look at (`looksUpStoredPathAlone`) needs no home,
    /// and `startedFresh` says why its relaunch resumes nothing (Go's
    /// `conversationToResume`).
    private func rowToLaunch(
        _ row: TerminalSession, fresh: Bool, launchGen: Int64?, center: TerminalCenter, ticket: Int?, refusal: inout String?
    ) async -> LaunchPlan? {
        guard let agent = row.kind.agent, !agent.session.caps.appSessionID else { return LaunchPlan(row: row, resume: nil) }
        let storedPathAlone = agent.session.looksUpStoredPathAlone
        let startedFresh = fresh || !storedPathAlone ? nil : HookNotice.startedFresh(
            row.agentSessionID == nil ? .noConversation : .conversationGone, agent: agent.displayName
        )
        guard !fresh, row.agentSessionID != nil || row.transcriptPath != nil else {
            return LaunchPlan(row: row, resume: false, startedFresh: startedFresh)
        }
        // The stored rollout path needs no home. Past it, never reset an id
        // on a lookup in a home that is not the login shell's: an
        // unresolved environment is "unknown", not "no rollout".
        var agentHome: URL?
        do {
            if try center.resumesStoredID(row, home: nil) { return LaunchPlan(row: row, resume: true) }
            if !storedPathAlone {
                guard let home = await resolveAgentHome(agent) else { throw CodexHomeUnresolved() }
                agentHome = home
                if try center.resumesStoredID(row, home: home) { return LaunchPlan(row: row, resume: true) }
            }
        } catch {
            refusal = await failed(row, "Could not check \(agent.displayName)'s saved sessions", error, ticket: ticket, background: ticket == nil)
            return nil
        }
        do {
            let (forgotten, current) = try await dbPool.write { db in
                let forgotten = try TerminalSessionQueries.forgetConversation(
                    db, id: row.id, checked: row.agentSessionID, launchGen: launchGen
                )
                return (forgotten, try TerminalSessionQueries.fetch(db, id: row.id) ?? row)
            }
            guard forgotten else {
                NSLog("WorkbenchesViewModel: %@ session %lld was launched elsewhere meanwhile: its conversation %@ stays",
                      agent.displayName, row.id, current.agentSessionID ?? "none")
                return LaunchPlan(row: current, resume: current.agentSessionID != nil, ownedElsewhere: true)
            }
            NSLog("WorkbenchesViewModel: %@ session %lld starts anew: no transcript for id %@ (stored path %@) under %@",
                  agent.displayName, row.id, row.agentSessionID ?? "none", row.transcriptPath ?? "none", agentHome?.path ?? "no home")
            return LaunchPlan(row: current, resume: false, startedFresh: startedFresh)
        } catch {
            refusal = await failed(row, "Could not reset the \(agent.displayName) session", error, ticket: ticket, background: ticket == nil)
            return nil
        }
    }

    /// `layout` with session `id` placed the way `placement` says, in the
    /// mode it was last shown in: its terminal or its Workchat (#711).
    private func placing(_ id: Int64, _ placement: Placement, in layout: WorkspaceLayout) -> WorkspaceLayout {
        var updated = layout
        let pane = updated.pane(forSession: id)
        switch placement {
        case .show: updated.show(pane)
        case let .keeping(kept): updated.reveal(pane, keeping: kept)
        case let .replacing(slot):
            if !updated.replace(slot, with: pane) { updated.show(pane) }
        case .inPlace:
            break
        case let .beside(kept): updated.openBeside(pane, keeping: kept)
        case .background:
            break
        }
        return updated
    }

    /// `background`: logged, never on the page (`reportStartError`).
    /// Returns the message it reported.
    @discardableResult
    private func failed(
        _ session: TerminalSession, _ what: String, _ error: Error, ticket: Int? = nil, background: Bool = false
    ) async -> String {
        let message = "\(what): \(error.localizedDescription)"
        if background {
            reportStartError(message, projectID: session.projectID, ticket: nil)
        } else if let ticket {
            reportSwitchError(message, projectID: session.projectID, ticket: ticket)
        } else {
            setSessionError(message, projectID: session.projectID)
        }
        if case .notFound(_)? = error as? TerminalSessionQueryError, let projectID = session.projectID {
            forgetInLayout(session.id, projectID: projectID)
        }
        await loadSessions(projectID: session.projectID)
        return message
    }

    /// The policy refusal of starting `session`'s agent (#608); nil for a
    /// shell, an allowed agent, or (unless `evenIfLive`) a running terminal.
    private func agentPolicyRefusal(_ session: TerminalSession, evenIfLive: Bool = false) -> String? {
        guard let agent = session.kind.agent, evenIfLive || terminalCenter?.liveIDs.contains(session.id) != true else {
            return nil
        }
        return ConnectionTest.policyRefusal(provider: agent.rawValue, policy: managedPolicy())
    }

    func forgetInLayout(_ sessionID: Int64, projectID: Int64) {
        var updated = layout(projectID: projectID)
        updated.forgetSession(sessionID, fallback: .board)
        if updated != layout(projectID: projectID) { setLayout(updated, projectID: projectID) }
    }

    func forgetProcessState(_ sessionID: Int64) {
        resumeStarts[sessionID] = nil
        resumeFailed.remove(sessionID)
        launchNoticeLines[sessionID] = nil
        // A deleted session's overview run never outlives it.
        reviewModels.removeValue(forKey: sessionID)?.shutDown()
        feedStores[sessionID] = nil
        feedStoreOrder.removeAll { $0 == sessionID }
        feedStorePanes[sessionID] = nil
        if workchatModels.removeValue(forKey: sessionID) != nil {
            lineDelivery.dropHeld(sessionID: sessionID) { if case .workchat = $0 { true } else { false } }
        }
    }

    func setSessionError(_ message: String?, projectID: Int64?) {
        sessionActionErrors[projectID] = message
    }
}

/// The organization's refusal of an agent, as an error for `failed`.
struct PolicyRefusal: LocalizedError {
    let text: String
    var errorDescription: String? { text }
}
