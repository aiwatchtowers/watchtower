import Foundation
import WatchtowerCore

/// The Workbench tab's left panel (spec 2026-09-30-project-workspace-sessions
/// §3): level 1 lists projects and standalone terminals, level 2 one
/// project's Board, Files and sessions. The views only call these.
extension WorkbenchesViewModel {
    /// Level 2's project, when it is still listed.
    var drilledWorkbench: Workbench? {
        summaries.first { $0.id == drilledWorkbenchID }?.project
    }

    /// A session list in the panel's order: stable while the owner switches
    /// sessions — opening one never moves it — and changed only by a drag.
    /// `projectID` nil = the standalone terminals.
    func orderedSessions(projectID: Int64?) -> [TerminalSession] {
        let rows = projectID.map { terminalSessions[$0] ?? [] } ?? standaloneSessions
        return TerminalSessionOrder.apply(rows, saved: sessionOrder(projectID: projectID))
    }

    /// Cached once dragged: UserDefaults is not observed, the cache is what
    /// re-renders the list after a drag.
    func sessionOrder(projectID: Int64?) -> [Int64] {
        if let cached = sessionOrders[projectID] { return cached }
        let key = TerminalSessionOrder.key(workbenchID: projectID)
        guard let raw = defaults.array(forKey: key) else { return [] }
        let ids = raw.compactMap { ($0 as? NSNumber)?.int64Value }
        if ids.count != raw.count {
            NSLog("WorkbenchesViewModel: ignored %d unreadable entries in %@", raw.count - ids.count, key)
        }
        return ids
    }

    var selectedStandalone: TerminalSession? {
        standaloneSessions.first { $0.id == selectedStandaloneID }
    }

    /// The sessions' agent statuses, for `SessionSwitcherPresentation.rows`;
    /// a session waiting in the Undo batch has none (PROJ-17).
    var sessionStatuses: [Int64: SessionAgentStatus] {
        let statuses = agentStates?.displayStatuses ?? [:]
        let hidden = pendingDeletes.ids
        return hidden.isEmpty ? statuses : statuses.filter { !hidden.contains($0.key) }
    }

    /// The sessions' states were read at least once (`SessionAgentStateCenter.hasRead`); with no center, nothing
    /// will be read.
    var sessionStatesRead: Bool { agentStates?.hasRead ?? true }

    /// A session's dot: not started unless live, then what its workbench
    /// hooks report (board #312).
    func sessionState(_ session: TerminalSession) -> SessionSwitcherPresentation.State {
        SessionSwitcherPresentation.state(
            of: session.id, liveIDs: terminalCenter?.liveIDs ?? [], statuses: sessionStatuses
        )
    }

    /// What the strip's status chip opens (spec 2026-12-09
    /// workbench-header-compact §3): the session's open asks (the drawer's
    /// list, oldest first) and its sub-sessions in the panel's order, a
    /// session in the Undo batch left out.
    func statusPopoverContent(session: TerminalSession, projectID: Int64) -> SessionStatusPopoverPresentation.Content {
        let asks = (asks.openAsks[projectID] ?? [])
            .filter { $0.sessionID == session.id }
            .map { SessionStatusPopoverPresentation.Ask(id: $0.id, title: $0.title) }
        let hidden = pendingDeletes.ids
        let children = panelOrderedSessions(projectID: projectID)
            .filter { $0.parentSessionID == session.id && !hidden.contains($0.id) }
            .map { SessionStatusPopoverPresentation.Child(id: $0.id, title: $0.title, state: sessionState($0)) }
        let failedAt = SessionFeedEntry.parseDate(agentStates?.rows.first { $0.id == session.id }?.agentFailedAt)
        return SessionStatusPopoverPresentation.content(state: sessionState(session), asks: asks, children: children,
                                                        failedAt: failedAt)
    }

    /// The status popover's Go to on a sub-session: the list is read again
    /// first, so a child deleted while the popover stood open reports "That
    /// session no longer exists." instead of opening a stale row (spec §3).
    /// A failed read opens nothing; its error is in `sessionLoadErrors`,
    /// which the sessions' error line (`sessionErrors`) already shows.
    /// The ticket is taken before the read, so a pick made meanwhile, or a
    /// move to another page, wins over this Go to.
    func goToChildSession(id: Int64, projectID: Int64) async {
        let ticket = beginSwitch(projectID: projectID)
        guard await loadSessions(projectID: projectID),
              selectedWorkbenchID == projectID,
              isLatestSwitch(ticket, projectID: projectID) else { return }
        await showSession(id: id, ticket: ticket)
    }

    /// The session's running background agents for the status popover: one
    /// fresh read through a store of its own, never registered, so no pane's
    /// store, poll or order is touched, and a pane store's snapshot — kept
    /// after a failed read, or by a pane gone back to the terminal — is never
    /// shown as current. A failed read lists none (the count line still
    /// shows). The store's own open trace is closed at once: this read is no
    /// Workchat open.
    func backgroundAgents(sessionID: Int64) async -> [SessionStatusPopoverPresentation.Agent] {
        let store = SessionFeedStore(sessionID: sessionID, runner: cli?.runner)
        store.openTrace?.abandon()
        await store.refresh()
        return SessionStatusPopoverPresentation.agents(store.liveError == nil ? store.live : nil)
    }

    /// Actions use the hooks' permission hold as well as a visible Codex dialog.
    func sessionControlState(_ session: TerminalSession) -> SessionSwitcherPresentation.State {
        let statuses = pendingDeletes.ids.contains(session.id) ? [:] : agentStates?.statuses ?? [:]
        return SessionSwitcherPresentation.state(of: session.id, liveIDs: terminalCenter?.liveIDs ?? [], statuses: statuses)
    }

    /// Whether a live session's agent sits at its prompt after a turn of
    /// this run (`SessionAgentStatus.isAtPrompt`).
    func isSessionAtPrompt(_ session: TerminalSession) -> Bool {
        guard terminalCenter?.liveIDs.contains(session.id) == true else { return false }
        return !pendingDeletes.ids.contains(session.id) && agentStates?.statuses[session.id]?.isAtPrompt == true
    }

    /// A session pane's row; nil once the row is gone (the next load drops
    /// it from the layout).
    func session(_ id: Int64, projectID: Int64) -> TerminalSession? {
        terminalSessions[projectID]?.first { $0.id == id }
    }

    /// Session `id` has a Workchat, report and branch of its own: its strip
    /// offers Terminal/Workchat, Report and Review, ⌃` may swap its modes,
    /// and the Session view, Branch review and Workchat may open on it —
    /// every session but a shell (spec 2026-11-27 rule 6). A row not (yet)
    /// in the page's list counts as one on purpose: a fresh agent start
    /// keeps its mode buttons in the turn before `loadSessions` lists it.
    func offersSessionViews(_ id: Int64, projectID: Int64) -> Bool {
        session(id, projectID: projectID)?.kind.showsSessionModes != false
    }

    /// Session `id` can be handed to Watchman: only a kind the CLI does not
    /// refuse (not a shell, not an unguarded agent), and only a listed row.
    func offersWatchman(_ id: Int64, projectID: Int64) -> Bool {
        session(id, projectID: projectID)?.kind.canBeHandedToWatchman == true
    }

    /// What level 2 highlights: the session on screen — the expanded pane,
    /// else the pane the last panel click filled (the secondary of a split),
    /// else the other one. nil when no session is visible (the panel lists
    /// only sessions).
    var panelSelection: WorkspacePane? {
        drilledWorkbenchID.flatMap(visibleSession(projectID:))
    }

    /// The page's session (board #251): the one on screen the way
    /// `panelSelection` picks it, else the workbench's active one. nil
    /// without a workbench page or when it has neither.
    var headerSession: TerminalSession? {
        guard let projectID = selectedWorkbenchID else { return nil }
        if case let .session(id)? = visibleSession(projectID: projectID), let row = session(id, projectID: projectID) {
            return row
        }
        return activeSessionID(projectID: projectID).flatMap { session($0, projectID: projectID) }
    }

    /// The session on screen as `.session(id)`, in its terminal or its
    /// Workchat (#711).
    func visibleSession(projectID: Int64) -> WorkspacePane? {
        visibleSessionPane(projectID: projectID).flatMap(WorkspaceLayout.sessionID(of:)).map { .session($0) }
    }

    /// The pane — a terminal or a Workchat — `visibleSession` picks: never
    /// the one under a split's drawer.
    func visibleSessionPane(projectID: Int64) -> WorkspacePane? {
        let layout = layout(projectID: projectID)
        let covered = coveredPane(projectID: projectID)
        let candidates = layout.expanded.map { [$0] } ?? [layout.secondary, layout.primary].compactMap(\.self)
        return candidates.first { $0 != covered && WorkspaceLayout.sessionID(of: $0) != nil }
    }

    /// A workbench page is on screen: ⌘1…⌘9 and ⌘T act on it.
    var hasWorkbenchPage: Bool {
        selectedWorkbench != nil
    }

    /// The workbench whose switchers the title row carries: only while the
    /// panel is hidden over its page (board #251, variant H).
    var headerSwitcherWorkbench: Workbench? {
        panelVisible ? nil : selectedWorkbench
    }

    /// A level-1 project click: selects it, which drills into it (the
    /// `selectedWorkbenchID` observer). Nothing starts.
    func drill(into projectID: Int64) {
        selectedWorkbenchID = projectID
    }

    /// A workbench picked in the switcher (board #250): drilled into, and
    /// its most recent session opened — the live one focused last, else the
    /// latest active (a `claude` row resumes). No sessions: its page alone,
    /// nothing starts. The workbench already on screen is left as it is;
    /// a panel at level 1 drills into it.
    func switchTo(workbenchID id: Int64) async {
        guard selectedWorkbenchID != id else {
            drill(into: id)
            return
        }
        drill(into: id)
        let ticket = beginSwitch(projectID: id)
        guard await loadSessions(projectID: id), selectedWorkbenchID == id else { return }
        // Coming back to a workbench whose page screen is open is not a
        // pick: the screen stays, over the workspace as it was (spec
        // 2026-10-26 §3.1).
        guard !pageCovered(projectID: id) else { return }
        let rows = terminalSessions[id] ?? []
        let active = activeSessionID(projectID: id)
        if let row = rows.first(where: { $0.id == active }) ?? rows.first { await open(row, ticket: ticket) }
    }

    /// The switcher's "All Workbenches" — and the back button, ⌘[ and the
    /// swipe (board #743): back to level 1, the panel shown if hidden; the
    /// page stays on screen.
    func showAllWorkbenches() {
        drilledWorkbenchID = nil
        panelVisible = true
    }

    /// Whether the workbench list is off screen — the panel at level 2, or
    /// hidden — so the way back to it (board #743) has somewhere to go.
    var canShowAllWorkbenches: Bool {
        drilledWorkbenchID != nil || !panelVisible
    }

    /// The workbench's sessions whose agent works now — a turn running, or
    /// background agents after it — as the sessions panel shows them
    /// (`sessionStatuses`: live sessions, none in the Undo batch). A live
    /// session waiting at its prompt does not count.
    func workingSessionCount(workbenchID: Int64) -> Int {
        sessionStatuses.values.filter { status in
            status.workbenchID == workbenchID && ReviewChangesModel.agentWorkingKinds.contains(status.state.kind)
        }.count
    }

    /// A phone start with "Bring the window forward" (mobile POC spec §6.5):
    /// the workbench drilled into and the session the hub started put on
    /// screen as Work on it puts one, the board kept (`.keeping(.board)`).
    /// The hub launched it: nothing is started here. A session not listed
    /// after a fresh read changes nothing.
    func showPhoneStartedSession(_ sessionID: Int64, projectID: Int64) async {
        let ticket = beginSwitch(projectID: projectID)
        drill(into: projectID)
        guard await loadSessions(projectID: projectID), isLatestSwitch(ticket, projectID: projectID),
              terminalSessions[projectID]?.contains(where: { $0.id == sessionID }) == true else { return }
        var updated = layout(projectID: projectID)
        Self.revealTerminal(sessionID, keeping: .board, in: &updated)
        setLayout(updated, projectID: projectID, asking: .session(sessionID),
                  closing: drawersAtSwitch[projectID])
    }

    /// A level-2 click on a session — or a pick in the collapsed header's
    /// switcher, or ⌘N — in the workbench on screen: it is opened (one not
    /// running starts) and put on screen like any panel click.
    func showSession(id: Int64, ticket: Int? = nil) async {
        guard let projectID = selectedWorkbenchID else { return }
        let ticket = ticket ?? beginSwitch(projectID: projectID)
        // The list may not be loaded yet (the panel loads it on appear).
        // A failed load already reports itself; the row is not "gone".
        if terminalSessions[projectID]?.contains(where: { $0.id == id }) != true {
            // The owner may have moved to another page during the read.
            guard await loadSessions(projectID: projectID), selectedWorkbenchID == projectID else { return }
        }
        guard let session = terminalSessions[projectID]?.first(where: { $0.id == id }) else {
            reportSwitchError("That session no longer exists.", projectID: projectID, ticket: ticket)
            return
        }
        await open(session, ticket: ticket)
    }

    /// A session row's click in the panel: the session opens like any
    /// panel click, and the keyboard goes into its terminal (ask #195,
    /// #1150) by an explicit request — a host already showing it (the row
    /// on screen, a split's other pane) attaches nothing and so moves no
    /// focus by itself. Only for the latest switch and a terminal on
    /// screen (a Workchat pane needs nothing); a covered terminal's host
    /// drops the request like any other.
    func openSessionRow(id: Int64, since: Int? = nil) async {
        guard let projectID = selectedWorkbenchID else { return }
        let ticket = beginSwitch(projectID: projectID)
        await showSession(id: id, ticket: ticket)
        guard isLatestSwitch(ticket, projectID: projectID), selectedWorkbenchID == projectID,
              layout(projectID: projectID).visiblePanes.contains(.session(id)),
              terminalCenter?.liveIDs.contains(id) == true else { return }
        terminalCenter?.requestKeyboardFocus(id, since: since)
    }

    // MARK: - Main area (single / split / expand)

    /// The page's Split toggle. A split's second pane is Board when the
    /// first is a session, else the active live session, else Analytics
    /// beside the Board and the Board beside anything else. Nothing
    /// starts.
    func toggleSplit(projectID: Int64) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        if updated.isSplit {
            // The host of the drawer that is open stays, with the drawer beside
            // it; also an expanded one, the only pane on screen.
            updated.unsplit(keeping: drawerHost(projectID: projectID))
        } else if [.terminal, .watchman].contains(WorkspaceView(updated.primary)) {
            updated.split(with: .board)
        } else if let id = activeSessionID(projectID: projectID) {
            updated.split(with: .session(id))
        } else {
            // Never an empty Files pane (#2731): Files is there while a file is open.
            updated.split(with: updated.primary == .board ? .analytics : .board)
        }
        setLayout(updated, projectID: projectID, asking: updated.secondary)
    }

    /// The pane of a view with no session of its own.
    private static func workbenchPane(_ view: WorkspaceView) -> WorkspacePane {
        switch view {
        case .files: .files
        case .analytics: .analytics
        default: .board
        }
    }

    /// The page header's Terminal / Session / Board / Files buttons. Session,
    /// Board and Files never hide a terminal (`WorkspaceLayout.showWorkbenchView`).
    /// Terminal keeps the view on screen beside it in a split: a session
    /// already in a slot (or the live one) comes back as is; otherwise the
    /// most recent open session is resumed, or a new one starts.
    func showView(_ view: WorkspaceView, project: Workbench) async {
        var updated = layout(projectID: project.id)
        guard !uncoveredPanes(projectID: project.id).contains(where: view.matches) else { return }
        // On screen under a drawer: the drawer closes, nothing moves.
        if let covered = coveredPane(projectID: project.id), view.matches(covered) {
            beginSwitch(projectID: project.id)
            uncover(covered, projectID: project.id)
            return
        }
        switch view {
        case .board, .files, .analytics:
            updated.showWorkbenchView(Self.workbenchPane(view))
        case .chat where !updated.isSplit:
            // The twin switch's Workchat half: the session's Workchat in
            // place of the pane on screen, its mode recorded (#711).
            guard let id = sessionViewTarget(projectID: project.id) else { return }
            updated.setMode(true, sessionID: id)
            updated.show(.sessionChat(id))
        case .report, .changes, .chat, .watchman:
            guard let id = sessionViewTarget(projectID: project.id) else { return }
            let pane: WorkspacePane = switch view {
            case .report: .sessionReport(id)
            case .chat, .watchman: updated.offered(.sessionChat(id))
            default: .changes(id)
            }
            Self.placeBesideItsSession(pane, sessionID: id, in: &updated)
        case .terminal where !updated.isSplit && updated.primary.isWorkchat:
            // The twin switch's Terminal half over a Workchat: its own
            // session's terminal, in place (#711).
            guard let id = WorkspaceLayout.sessionID(of: updated.primary) else { return }
            updated.toggleMode(sessionID: id)
        case .terminal:
            let id = updated.sessionIDs.first ?? updated.shownSessionIDs.first ?? activeSessionID(projectID: project.id)
            // A Workchat on screen stays beside its session's terminal.
            let kept = id.flatMap { id in updated.visiblePanes.first { $0 == .sessionChat(id) } }
                ?? updated.visiblePanes.first ?? updated.primary
            // `openMostRecentSession` takes its own ticket — past its
            // in-flight guard, so a repeated click never supersedes the
            // open it is waiting for. It opens the session in its recorded mode.
            guard let id else {
                await openMostRecentSession(project: project, placement: .keeping(kept))
                return
            }
            Self.revealTerminal(id, keeping: kept, in: &updated)
        }
        beginSwitch(projectID: project.id)
        setLayout(updated, projectID: project.id, asking: updated.visiblePanes.first(where: view.matches))
    }

    /// Session `id`'s terminal on screen beside `kept`, and Terminal its
    /// mode from now on — unless its Workchat stays beside it.
    private static func revealTerminal(_ id: Int64, keeping kept: WorkspacePane, in layout: inout WorkspaceLayout) {
        if kept != .sessionChat(id) { layout.setMode(false, sessionID: id) }
        layout.reveal(.session(id), keeping: kept)
    }

    /// The session the Session and Changes views open on: the one on screen,
    /// else the active one, else the first agent listed — a shell skipped
    /// at every step, as it has no Workchat, report or branch of its own
    /// (spec 2026-11-27 rule 6). The shown step uses `offersSessionViews`,
    /// whose fail-open keeps a fresh start not listed yet; the active
    /// session is a live agent by definition
    /// (`TerminalSessionPolicy.activeSession`), so it needs no check; the
    /// last step walks listed rows only, where that fail-open has nothing to
    /// cover, so it is the spec's "first agent in the panel" (`isAgent`) and
    /// passes over a kind this build does not know. nil = none, nothing to
    /// report on or review (`showView(.report / .changes)` then changes
    /// nothing).
    func sessionViewTarget(projectID: Int64) -> Int64? {
        layout(projectID: projectID).shownSessionIDs.first { offersSessionViews($0, projectID: projectID) }
            ?? activeSessionID(projectID: projectID)
            ?? orderedSessions(projectID: projectID).first { $0.kind.isAgent }?.id
    }

    /// A session row's Review Changes (board #328): its workbench on screen,
    /// the session's Changes pane beside its terminal, the way the header's
    /// Changes button puts it.
    func showChanges(sessionID: Int64, projectID: Int64) {
        if selectedWorkbenchID != projectID { selectedWorkbenchID = projectID }
        showBesideItsSession(.changes(sessionID), sessionID: sessionID, projectID: projectID)
    }

    /// A session strip's Report or Changes (spec 2026-10-20, call 8): that
    /// session's `pane` beside its own terminal, the way the header's
    /// toggle puts the shown session's.
    func showBesideItsSession(_ pane: WorkspacePane, sessionID: Int64, projectID: Int64) {
        beginSwitch(projectID: projectID)
        closePageScreen(projectID: projectID)
        var updated = layout(projectID: projectID)
        Self.placeBesideItsSession(pane, sessionID: sessionID, in: &updated)
        setLayout(updated, projectID: projectID, asking: pane)
    }

    /// A session strip's Terminal or Workchat over that session's report or
    /// Changes: the slot shows the session instead, in that mode — recorded
    /// as the mode it opens in — resumed if not running. The open places the
    /// session by its recorded mode, so the mode is written first; an open
    /// that does not put the session on screen (it was deleted, its row
    /// could not be read) gives the previous mode back, so only an open that
    /// succeeded keeps it.
    func showSession(_ id: Int64, workchat: Bool, inPane slot: WorkspacePane, projectID: Int64) async {
        beginSwitch(projectID: projectID)
        if let pane = coveredMode(sessionID: id, projectID: projectID), pane.isWorkchat == workchat {
            showCoveredMode(pane, sessionID: id, projectID: projectID)
            return
        }
        var updated = layout(projectID: projectID)
        let previous = updated.pane(forSession: id).isWorkchat
        updated.setMode(workchat, sessionID: id)
        setLayout(updated, projectID: projectID)
        await showInPane(slot, item: .session(id), projectID: projectID)
        var after = layout(projectID: projectID)
        guard !after.showsSession(id), after.pane(forSession: id).isWorkchat == workchat else { return }
        after.setMode(previous, sessionID: id)
        setLayout(after, projectID: projectID)
    }

    /// A session row's Open in Workchat (#711): its workbench on screen and
    /// the session opened like a panel click, in its Workchat — the mode it
    /// opens in from now on.
    func showWorkchat(sessionID: Int64, projectID: Int64) async {
        await showSession(sessionID, workchat: true, projectID: projectID)
    }

    /// A session row's Open in Terminal (#711): `showWorkchat`'s pair.
    func showTerminal(sessionID: Int64, projectID: Int64) async {
        await showSession(sessionID, workchat: false, projectID: projectID)
    }

    /// The Workchat's Show in Terminal (#711): the session's terminal on
    /// screen, recorded as its mode. A Workchat in a slot swaps to it in
    /// place; a terminal already on screen stays; otherwise the session
    /// opens like a panel click.
    func showTerminalFromWorkchat(sessionID id: Int64, projectID: Int64) async {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        guard !updated.visiblePanes.contains(.session(id)) else {
            uncover(.session(id), projectID: projectID)
            return
        }
        guard updated.primary == .sessionChat(id) || updated.secondary == .sessionChat(id) else {
            await showTerminal(sessionID: id, projectID: projectID)
            return
        }
        updated.toggleMode(sessionID: id)
        setLayout(updated, projectID: projectID, asking: .session(id))
    }

    private func showSession(_ id: Int64, workchat: Bool, projectID: Int64) async {
        if selectedWorkbenchID != projectID { selectedWorkbenchID = projectID }
        var updated = layout(projectID: projectID)
        updated.setMode(workchat, sessionID: id)
        setLayout(updated, projectID: projectID)
        await showSession(id: id)
    }

    /// The session ⌃` acts on: the one on screen, when the toggle would
    /// change what is on screen (not with both its modes side by side); nil
    /// for a shell, which has no Workchat. Beside a shell the focused pane
    /// decides (spec 2026-11-27 rule 6): a focused shell toggles nothing, a
    /// focused agent toggles itself; any other split keeps #711's pick.
    func workchatToggleSession(projectID: Int64) -> Int64? {
        guard let id = workchatToggleCandidate(projectID: projectID),
              layout(projectID: projectID).togglesVisibly(sessionID: id)
                || coveredMode(sessionID: id, projectID: projectID) != nil else { return nil }
        return id
    }

    /// The session ⌃` picks, whether or not the toggle would change anything.
    private func workchatToggleCandidate(projectID: Int64) -> Int64? {
        let layout = layout(projectID: projectID)
        let shown = uncoveredPanes(projectID: projectID).compactMap(WorkspaceLayout.sessionID(of:))
        let focused = terminalCenter?.focusOrder.last(where: shown.contains)
        if let focused, !offersSessionViews(focused, projectID: projectID) { return nil }
        guard let id = visibleSessionPane(projectID: projectID).flatMap(WorkspaceLayout.sessionID(of:)) else { return nil }
        return offersSessionViews(id, projectID: projectID) ? id : focused
    }

    /// The pane ⌃` swaps out — the toggle session's terminal or Workchat
    /// on screen — which titles the View menu's item (Show Terminal over a
    /// Workchat, Show Workchat over a terminal); nil when ⌃` changes
    /// nothing.
    func workchatTogglePane(projectID: Int64) -> WorkspacePane? {
        guard let id = workchatToggleSession(projectID: projectID) else { return nil }
        return uncoveredPanes(projectID: projectID).first { WorkspaceLayout.sessionID(of: $0) == id }
    }

    /// Why ⌃` is off, when Watchman's having the session it picks is the
    /// reason, and what to take back; empty while ⌃` works or is off for
    /// another reason (a focused shell).
    func workchatToggleHelp(projectID: Int64) -> String {
        guard let id = workchatToggleCandidate(projectID: projectID),
              layout(projectID: projectID).isWithWatchman(id) else { return "" }
        return WatchmanArmingCopy.takeBackFirst(watchman?.armedState(sessionID: id) ?? .unarmed)
    }

    /// The keyboard went into session `id`'s Workchat (its composer or its
    /// feed): the owner focuses that session, the way a click on its
    /// terminal does (`TerminalCenter.focus`). ⌃` and the context session
    /// (⌘T, ⇧⌘T) then follow it, not a shell focused before (spec
    /// 2026-11-27 rules 3 and 6).
    func workchatFocused(sessionID id: Int64) {
        terminalCenter?.focus(id)
    }

    /// ⌃` and the View menu's Show Terminal / Show Workchat (#711): the
    /// session on screen swaps its terminal and its Workchat in place.
    /// No session on screen, or both its modes side by side: nothing changes.
    func toggleWorkchat(projectID: Int64) {
        guard let id = workchatToggleSession(projectID: projectID) else { return }
        toggleMode(sessionID: id, projectID: projectID)
    }

    /// ⌃` and a session strip's Terminal | Workchat (spec 2026-10-20, call
    /// 8): the slot holding session `id` shows its other mode, in place —
    /// the other pane of a split stays — and that mode is recorded. The
    /// other mode under a split's drawer shows instead (`showCoveredMode`).
    func toggleMode(sessionID id: Int64, projectID: Int64) {
        beginSwitch(projectID: projectID)
        if let pane = coveredMode(sessionID: id, projectID: projectID) {
            showCoveredMode(pane, sessionID: id, projectID: projectID)
            return
        }
        var updated = layout(projectID: projectID)
        updated.toggleMode(sessionID: id)
        setLayout(updated, projectID: projectID)
    }

    /// The terminal or Workchat of session `id` under a split's drawer.
    private func coveredMode(sessionID id: Int64, projectID: Int64) -> WorkspacePane? {
        coveredPane(projectID: projectID).flatMap { WorkspaceLayout.sessionID(of: $0) == id ? $0 : nil }
    }

    /// The owner asked for the mode of session `id` that a drawer covers
    /// (`pane`): the drawer closes, no pane moves, and that mode is recorded.
    private func showCoveredMode(_ pane: WorkspacePane, sessionID id: Int64, projectID: Int64) {
        var updated = layout(projectID: projectID)
        updated.setMode(pane.isWorkchat, sessionID: id)
        setLayout(updated, projectID: projectID, asking: pane)
    }

    /// The session's Changes pane model, made once per session; nil without
    /// the watchtower CLI (the review runs through `workbench review …`).
    func reviewModel(sessionID: Int64, projectID: Int64) -> ReviewChangesModel? {
        if let model = reviewModels[sessionID] { return model }
        guard let cli else { return nil }
        let model = ReviewChangesModel(
            projectID: projectID, sessionID: sessionID, cli: cli, db: dbPool, lineDelivery: lineDelivery
        ) { [weak self] in
            guard let self else { return false }
            return ReviewChangesModel.agentWorks(
                sessionID: sessionID, liveIDs: self.terminalCenter?.liveIDs ?? [], statuses: self.agentStates?.statuses ?? [:]
            )
        }
        reviewModels[sessionID] = model
        return model
    }

    /// The session's Workchat composer, made once per session; nil without
    /// the app's `SessionControl` (a test VM).
    func workchat(sessionID: Int64) -> WorkchatModel? {
        if let model = workchatModels[sessionID] { return model }
        guard let sessionControl else { return nil }
        let model = WorkchatModel(
            sessionID: sessionID, control: sessionControl, lineDelivery: lineDelivery, attachmentStore: attachmentStore,
            kind: { [weak self] in
                self?.terminalSessions.values.lazy.flatMap { $0 }.first { $0.id == sessionID }?.kind
            },
            promptPreview: { [weak self] in self?.terminalCenter?.promptPreview(sessionID: $0) }
        )
        workchatModels[sessionID] = model
        return model
    }

    /// Has the session's open Workchat read its permission request again after
    /// a press on the Stream Deck; makes no Workchat.
    func refreshOpenPermissionCard(sessionID: Int64) async {
        await workchatModels[sessionID]?.refreshPermission()
    }

    /// The session's Workchat feed store, made once per session and kept
    /// (`feedStores`); called once per pane open, so a kept store handed to
    /// a pane starts that open's trace (a reopen when it holds entries).
    /// Without the watchtower CLI the store is `runnerMissing`.
    func feedStore(sessionID: Int64) -> SessionFeedStore {
        touchFeedStore(sessionID)
        if let store = feedStores[sessionID] {
            store.beginOpenTrace(reopen: !store.entries.isEmpty)
            return store
        }
        let store = SessionFeedStore(sessionID: sessionID, runner: cli?.runner)
        feedStores[sessionID] = store
        trimFeedStores()
        return store
    }

    /// A Workchat pane came on screen: its store is the most recently shown
    /// and is not dropped while the pane stays.
    func feedPaneAppeared(sessionID: Int64) {
        feedStorePanes[sessionID, default: 0] += 1
        touchFeedStore(sessionID)
    }

    /// A Workchat pane left the screen: its store may be dropped again.
    func feedPaneDisappeared(sessionID: Int64) {
        let open = (feedStorePanes[sessionID] ?? 0) - 1
        feedStorePanes[sessionID] = open > 0 ? open : nil
        trimFeedStores()
    }

    private func touchFeedStore(_ sessionID: Int64) {
        feedStoreOrder.removeAll { $0 == sessionID }
        feedStoreOrder.append(sessionID)
    }

    /// Drops the least recently shown stores over `keptFeedStores`, never one
    /// whose pane is open.
    private func trimFeedStores() {
        var over = feedStores.count - Self.keptFeedStores
        guard over > 0 else { return }
        for id in feedStoreOrder where over > 0 && feedStores[id] != nil && feedStorePanes[id] == nil {
            feedStores[id] = nil
            over -= 1
        }
        feedStoreOrder.removeAll { feedStores[$0] == nil }
    }

    /// The workbench's Find Repeats model, made once; nil without the watchtower CLI.
    func reviewLessonsModel(projectID: Int64) -> ReviewLessonsModel? {
        if let model = reviewLessonModels[projectID] { return model }
        guard let cli else { return nil }
        let model = ReviewLessonsModel(projectID: projectID, cli: cli, db: dbPool)
        reviewLessonModels[projectID] = model
        return model
    }

    /// A session's report, Changes or Workchat beside its own session's
    /// terminal or Workchat (board #357, #711): a split showing that session
    /// keeps its pane and swaps the other one — whichever slot holds it, so
    /// the second session of a split gets its report beside its own
    /// terminal (spec 2026-10-20, call 8); otherwise the page becomes the
    /// session — its Workchat on screen stays, else its terminal — and
    /// `pane` side by side, so a panel click re-points the report instead
    /// of replacing it. Nothing starts.
    private static func placeBesideItsSession(_ pane: WorkspacePane, sessionID id: Int64, in layout: inout WorkspaceLayout) {
        let own = layout.visiblePanes.first { $0 != pane && WorkspaceLayout.sessionID(of: $0) == id }
        if layout.isSplit, let own {
            layout.reveal(pane, keeping: own)
        } else {
            layout.primary = own ?? layout.offered(.session(id))
            layout.split(with: pane)
        }
    }

    /// A FILES tree click (POC): the file opens in a tab (a preview tab on a
    /// single click, a kept one on a double click) and the Files pane goes
    /// on screen the way the Board does — beside a terminal in a
    /// split, else in place.
    func openFile(_ relPath: String, root: CodeRoot, preview: Bool) async {
        // An edit still unsent in the preview tab keeps it before a preview
        // open could replace it.
        let closing = openDrawers(projectID: root.workbenchID)
        await codeFiles.pullPending(root)
        codeFiles.open(relPath, root: root, preview: preview)
        showFilesPane(projectID: root.workbenchID, closing: closing)
    }

    /// A path clicked in a session's Workchat (spec 2026-11-24-workchat-polish §2): the file in a preview tab of the
    /// session's root. In a split the Files pane goes beside `pane`, the Workchat it was clicked in — so the page's
    /// session is that one, and a split with another session (or that session's report) never takes the chat's
    /// place. A single pane opens Files the way a FILES click does. Either way the Files pane works in `root`, not
    /// a FILES root chosen before. `pane` is the pane hosting the chat (the Workchat's own, or Branch review's for
    /// its Author chat); one no longer on screen opens nothing. `stillValid` is the click's own lookup, which may
    /// suspend: it runs before the unsent edits are pulled, so an edit typed into the preview tab meanwhile is
    /// pulled too and never lost to the preview open (final review F1). After the pull only synchronous checks run
    /// — `stillCurrent` (the index unchanged since the lookup), the pane still on screen, not cancelled — and the
    /// open follows with no suspension between. Returns whether the file opened.
    @discardableResult
    func openSessionFile(
        _ relPath: String,
        root: CodeRoot,
        pane: WorkspacePane,
        stillValid: @MainActor () async -> Bool = { true },
        stillCurrent: @MainActor () -> Bool = { true }
    ) async -> Bool {
        let projectID = root.workbenchID
        guard layout(projectID: projectID).visiblePanes.contains(pane) else { return false }
        let closing = openDrawers(projectID: projectID)
        guard await stillValid(), !Task.isCancelled else { return false }
        await codeFiles.pullPending(root)
        // The click's chat left, its pane is off screen or its lookup went stale during the pull: nothing opens,
        // and another session's layout is never changed (review round 3).
        var updated = layout(projectID: projectID)
        guard !Task.isCancelled, stillCurrent(), updated.visiblePanes.contains(pane) else { return false }
        codeFiles.open(relPath, root: root, preview: true)
        if updated.isSplit {
            beginSwitch(projectID: projectID)
            updated.openBeside(.files, keeping: pane)
            setLayout(updated, projectID: projectID, asking: .files, closing: closing)
        } else {
            showFilesPane(projectID: projectID, closing: closing)
        }
        if let project = summaries.first(where: { $0.id == projectID })?.project {
            selectFilesRoot(root, project: project)
        }
        return true
    }

    /// Open Quickly's ↩ and ⌥↩ (spec §8.1): the file in a preview tab, the
    /// cursor on the target's line (if any) and the keyboard in the editor
    /// once it shows. ↩ puts the Files pane on
    /// screen like a FILES click; ⌥↩ (`beside`) puts it beside the pane on
    /// screen, splitting a single pane (`WorkspaceLayout.openBeside`) — the
    /// Files pane alone stays alone (a workbench has one Files pane).
    /// The key Branch review pane takes the pick instead (board #960).
    func openFile(at target: OpenQuicklyTarget, root: CodeRoot, beside: Bool) async {
        let location = CodeNavLocation(path: target.path, line: target.line ?? 0, col: target.col ?? 1)
        if let destination = keyDestination(for: root), destination.show(location, root: root) { return }
        let closing = openDrawers(projectID: root.workbenchID)
        await codeFiles.pullPending(root)
        codeFiles.open(target.path, root: root, preview: true)
        codeFiles.requestReveal(target.path, line: target.line, col: target.col, root: root)
        guard beside else {
            showFilesPane(projectID: root.workbenchID, closing: closing)
            return
        }
        var updated = layout(projectID: root.workbenchID)
        let kept = uncoveredPanes(projectID: root.workbenchID).first { $0 != .files }
            ?? updated.visiblePanes.first { $0 != .files } ?? updated.primary
        updated.openBeside(.files, keeping: kept)
        setLayout(updated, projectID: root.workbenchID, asking: .files, closing: closing)
    }

    /// A ⌘-clicked `path:line` in a workbench session's terminal (spec
    /// §9.5): the file in Files at the line, beside the terminal (⌥↩'s
    /// placement). A workbench no longer listed opens nothing.
    /// It opens in the root of the session it was clicked in (its worktree
    /// when proven, else the main folder) — the root the page shows once
    /// that session is on screen.
    func openTerminalLink(_ location: TerminalPathLinks.Location, workbenchID: Int64, sessionID: Int64) async {
        guard let project = summaries.first(where: { $0.id == workbenchID })?.project else { return }
        let target = OpenQuicklyTarget(path: location.path, line: location.line, col: location.col)
        await openFile(at: target, root: codeRoot(sessionID: sessionID, project: project), beside: true)
    }

    /// The folder a session's ⌘-clicked `path:line` resolves in: the root
    /// `openTerminalLink` opens it in, so a file only the session's worktree
    /// has is a link (board #565). nil for a workbench no longer listed.
    func terminalLinkFolder(workbenchID: Int64, sessionID: Int64) -> String? {
        guard let project = summaries.first(where: { $0.id == workbenchID })?.project else { return nil }
        return codeRoot(sessionID: sessionID, project: project).folder.path
    }

    /// Go to definition and back/forward (spec §8.2): `location` in the Files
    /// pane, the cursor on its line and column. A jump (`keepingTab`) opens
    /// a kept tab — keeping a preview tab it lands on; back/forward
    /// activate the tab as it is, reopening a closed file as a kept tab.
    /// The key Branch review pane takes it instead (board #960).
    func showLocation(_ location: CodeNavLocation, root: CodeRoot, keepingTab: Bool) {
        if let destination = keyDestination(for: root), destination.show(location, root: root) { return }
        if keepingTab || !codeFiles.tabs(for: root).contains(location.path) {
            codeFiles.open(location.path, root: root, preview: false)
        } else {
            codeFiles.activate(location.path, root: root)
        }
        codeFiles.requestReveal(location.path, line: location.line, col: location.col, root: root)
        showFilesPane(projectID: root.workbenchID)
    }

    /// A Branch review pane came on screen: while it is key, jumps in its
    /// root land in it (board #960).
    func registerDestination(_ destination: CodeLocationDestination, workbenchID: Int64) {
        var list = codeDestinations[workbenchID, default: []].filter { $0.destination != nil && $0.destination !== destination }
        list.append(WeakCodeLocationDestination(destination: destination))
        codeDestinations[workbenchID] = list
    }

    func unregisterDestination(_ destination: CodeLocationDestination, workbenchID: Int64) {
        let list = codeDestinations[workbenchID, default: []].filter { $0.destination != nil && $0.destination !== destination }
        codeDestinations[workbenchID] = list.isEmpty ? nil : list
    }

    /// The registered pane that is key and shows `root`; nil = the Files
    /// pane takes the jump (Review Focus 4).
    func keyDestination(for root: CodeRoot) -> CodeLocationDestination? {
        codeDestinations[root.workbenchID]?.lazy.compactMap(\.destination).first { $0.isKeyDestination && $0.root == root }
    }

    /// The Files pane on screen, the way the header's Files button puts it.
    func showFilesPane(projectID: Int64, closing: Set<OpenDrawer>? = nil) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.showWorkbenchView(.files)
        setLayout(updated, projectID: projectID, asking: .files, closing: closing)
    }

    /// A header view button turned off: closes that pane of a split.
    func hideView(_ view: WorkspaceView, projectID: Int64) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.hide(view)
        setLayout(updated, projectID: projectID)
    }

    /// The title row's Session tab turned on (spec 2026-10-20 call 7): the
    /// session view target in the mode it was last shown in — its Workchat
    /// or its terminal — the way today's Workchat / Terminal buttons put it
    /// (`showView`). In a split a Workchat takes the second pane and the
    /// first stays, as the terminal does (`revealTerminal`). Terminal's path
    /// brings back the first terminal in a slot; when that is a shell and
    /// there is an agent, the agent's terminal comes instead (spec
    /// 2026-11-27 rule 6). With no terminal in a slot and the agent not on
    /// screen, the agent's row opens (resumed in its recorded mode):
    /// Terminal's path would open the most recent row, which can be a shell.
    /// With no session, or no agent, Terminal's path.
    func showSessionTab(project: Workbench) async {
        // Its session is on screen under a drawer: the drawer closes.
        if let covered = coveredPane(projectID: project.id), WorkspaceLayout.sessionID(ofAny: covered) != nil {
            beginSwitch(projectID: project.id)
            uncover(covered, projectID: project.id)
            return
        }
        var updated = layout(projectID: project.id)
        let target = sessionViewTarget(projectID: project.id)
        guard let id = target, updated.pane(forSession: id).isWorkchat else {
            await showSessionTabTerminal(target, project: project)
            return
        }
        guard updated.isSplit else {
            await showView(.chat, project: project)
            return
        }
        updated.reveal(.sessionChat(id), keeping: updated.visiblePanes.first ?? updated.primary)
        beginSwitch(projectID: project.id)
        setLayout(updated, projectID: project.id, asking: .sessionChat(id))
    }

    /// The Session tab's terminal-mode half: `target` is nil or a session
    /// whose terminal comes back (spec 2026-11-27 rule 6).
    private func showSessionTabTerminal(_ target: Int64?, project: Workbench) async {
        var updated = layout(projectID: project.id)
        let kept = updated.visiblePanes.first ?? updated.primary
        if let id = target, let slot = updated.sessionIDs.first, !offersSessionViews(slot, projectID: project.id) {
            Self.revealTerminal(id, keeping: kept, in: &updated)
            beginSwitch(projectID: project.id)
            setLayout(updated, projectID: project.id, asking: .session(id))
            return
        }
        if let id = target, updated.sessionIDs.isEmpty, !updated.shownSessionIDs.contains(id),
           let row = orderedSessions(projectID: project.id).first(where: { $0.id == id }) {
            await open(row, placement: .keeping(kept))
            return
        }
        await showView(.terminal, project: project)
    }

    /// The Session tab turned off: a split's session pane closes, the other
    /// pane stays alone (`WorkspaceLayout.hideSessionViews`).
    func hideSessionViews(projectID: Int64) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.hideSessionViews()
        setLayout(updated, projectID: projectID)
    }

    /// A pane's own picker: `slot` shows `item` instead. A session is opened
    /// there (resumed if not running).
    func showInPane(_ slot: WorkspacePane, item: WorkspacePane, projectID: Int64) async {
        let ticket = beginSwitch(projectID: projectID)
        guard case let .session(id) = item else {
            var updated = layout(projectID: projectID)
            updated.replace(slot, with: item)
            setLayout(updated, projectID: projectID, asking: item)
            return
        }
        if session(id, projectID: projectID) == nil {
            guard await loadSessions(projectID: projectID) else { return }
        }
        guard let row = session(id, projectID: projectID) else {
            reportSwitchError("That session no longer exists.", projectID: projectID, ticket: ticket)
            return
        }
        await open(row, placement: .replacing(slot), ticket: ticket)
    }

    func toggleExpand(_ pane: WorkspacePane, projectID: Int64) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.toggleExpand(pane)
        setLayout(updated, projectID: projectID)
    }

    func closePane(_ pane: WorkspacePane, projectID: Int64) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        updated.remove(pane)
        setLayout(updated, projectID: projectID)
    }

    /// The divider's position, saved when a drag ends.
    func setDividerFraction(_ fraction: Double, projectID: Int64) {
        var updated = layout(projectID: projectID)
        updated.setDividerFraction(fraction)
        setLayout(updated, projectID: projectID)
    }

    /// A standalone terminal's row click: like `openSessionRow`, the
    /// keyboard goes into it by an explicit request weighed from the click
    /// (`since`) — also when it is on screen already.
    func openStandaloneRow(_ session: TerminalSession, since: Int? = nil) async {
        await selectStandalone(session)
        guard selectedStandaloneID == session.id, terminalCenter?.liveIDs.contains(session.id) == true else { return }
        terminalCenter?.requestKeyboardFocus(session.id, since: since)
    }

    /// A standalone terminal takes the whole page, single pane (spec §3).
    func selectStandalone(_ session: TerminalSession) async {
        showStandalone(session.id)
        await open(session)
    }

    /// Puts a standalone terminal on screen instead of any project.
    func showStandalone(_ id: Int64) {
        selectedWorkbenchID = nil
        selectedStandaloneID = id
    }
}

/// One close of the file tab that refused to save (#2731 §4.1): the code
/// root it was refused in, its reasons, the buffer each was refused for (a
/// tab closed and opened again is a new buffer, never this refusal's), the
/// FILES root it pinned to keep its root on screen, and an identity, so the
/// dialog that shows it discards or dismisses exactly it.
struct FileCloseRefusals: Equatable {
    let id = UUID()
    let root: CodeRoot
    var refusals: [CodeFilesCenter.Refusal]
    let buffers: [String: String]
    var pin: FilesRootSelection?
}

extension WorkbenchesViewModel {
    /// The file tab's ✕ (#2731 §4.1): every open file closes, each saved
    /// first; one whose save is refused stays open and on screen, its
    /// reasons kept per root in `fileCloseRefusals` for the header's dialog.
    /// Showing Files may hand the page to another root (a lone Files pane
    /// follows the live session's), so the refused root is pinned the page's
    /// until the refusal goes — unless the owner moved the page to another
    /// root while the close ran: then the refusal waits in its root.
    /// The last one closed, Files gives its place back (`settleFilesPane`).
    func closeOpenFiles(project: Workbench) async {
        let root = activeCodeRoot(project: project)
        let refused = await codeFiles.close(codeFiles.tabs(for: root).paths, root: root)
        // Pins are released last: Files settles against the root they hold,
        // and a new refusal in this root carries the old one's pin over.
        var byRoot = fileCloseRefusals[project.id] ?? [:]
        let replaced = byRoot.removeValue(forKey: root)
        let gone = byRoot.values.filter { liveRefusals($0, projectID: project.id) == nil }
        gone.forEach { byRoot[$0.root] = nil }
        defer { gone.forEach { releasePin(of: $0, projectID: project.id) } }
        guard !refused.isEmpty else {
            fileCloseRefusals[project.id] = byRoot.isEmpty ? nil : byRoot
            settleFilesPane(project: project)
            if let replaced { releasePin(of: replaced, projectID: project.id) }
            return
        }
        var pending = FileCloseRefusals(
            root: root, refusals: refused,
            buffers: Dictionary(refused.map { ($0.path, codeFiles.existingBuffer(root, $0.path)?.id ?? "") }) { first, _ in first },
            pin: replaced?.pin
        )
        if activeCodeRoot(project: project) == root {
            await showView(.files, project: project)
            let before = selectedFilesRoot[project.id]
            selectFilesRoot(root, project: project)
            if selectedFilesRoot[project.id] != before { pending.pin = selectedFilesRoot[project.id] }
        }
        byRoot[root] = pending
        fileCloseRefusals[project.id] = byRoot
    }

    /// The refusal the header shows: the page's root's, so the dialog never
    /// sits over another root's files; another root's waits and shows again
    /// on return.
    /// One found no longer live (its tabs closed elsewhere) goes with its
    /// pin — deferred, as this runs while the header's body reads it.
    func pendingFileCloseRefusals(project: Workbench) -> FileCloseRefusals? {
        guard let stored = fileCloseRefusals[project.id]?[activeCodeRoot(project: project)] else { return nil }
        guard let live = liveRefusals(stored, projectID: project.id) else {
            Task { @MainActor in
                if self.liveRefusals(stored, projectID: project.id) == nil {
                    self.removeFileCloseRefusals(stored, projectID: project.id)
                }
            }
            return nil
        }
        return live
    }

    /// The dialog's Close and Discard Edits for the refusal it showed: its
    /// tabs still live close unsaved in its root. A refusal replaced
    /// meanwhile by a newer close is left alone — the newer one has its own
    /// dialog.
    /// Files then settles against that root, and only then its pin goes.
    func discardFileCloseRefusals(_ shown: FileCloseRefusals, project: Workbench) {
        guard let live = liveRefusals(shown, projectID: project.id),
              fileCloseRefusals[project.id]?[shown.root]?.id == shown.id else {
            removeFileCloseRefusals(shown, projectID: project.id)
            return
        }
        codeFiles.discardAndClose(live.refusals.map(\.path), root: shown.root)
        settleFilesPane(project: project)
        removeFileCloseRefusals(shown, projectID: project.id)
    }

    /// The dialog's Cancel (or dismissal) for the refusal it showed.
    func dismissFileCloseRefusals(_ shown: FileCloseRefusals, project: Workbench) {
        removeFileCloseRefusals(shown, projectID: project.id)
    }

    @discardableResult
    private func removeFileCloseRefusals(_ shown: FileCloseRefusals, projectID: Int64) -> Bool {
        guard let stored = fileCloseRefusals[projectID]?[shown.root], stored.id == shown.id else { return false }
        releasePin(of: stored, projectID: projectID)
        fileCloseRefusals[projectID]?[shown.root] = nil
        if fileCloseRefusals[projectID]?.isEmpty == true { fileCloseRefusals[projectID] = nil }
        return true
    }

    /// The FILES root a refusal pinned goes with it, unless the owner chose
    /// another root since.
    private func releasePin(of pending: FileCloseRefusals, projectID: Int64) {
        if let pin = pending.pin, selectedFilesRoot[projectID] == pin { selectedFilesRoot[projectID] = nil }
    }

    /// A refusal while it is live: its root not removed and still on the
    /// bench, only the tabs still open on the buffer it was refused for;
    /// nil once none is.
    private func liveRefusals(_ pending: FileCloseRefusals, projectID: Int64) -> FileCloseRefusals? {
        guard !codeFiles.removedRoots.contains(pending.root), isLiveFolderRoot(pending.root, projectID: projectID) else {
            return nil
        }
        let open = codeFiles.tabs(for: pending.root).paths
        var live = pending
        live.refusals.removeAll {
            !open.contains($0.path) || codeFiles.existingBuffer(pending.root, $0.path)?.id != pending.buffers[$0.path]
        }
        return live.refusals.isEmpty ? nil : live
    }

    /// Files leaves the page with its last open file (#2731 §4.1): a split
    /// keeps the other pane, a lone Files pane gives its place back to the
    /// pane it replaced (`filesReplacedPanes`; a session's only while the
    /// session is there), else to the session the Session tab would show,
    /// the Board without one.
    func settleFilesPane(project: Workbench) {
        guard codeFiles.tabs(for: activeCodeRoot(project: project)).paths.isEmpty else { return }
        var updated = layout(projectID: project.id)
        guard updated.primary == .files || updated.secondary == .files else { return }
        let fallback = replacedPane(projectID: project.id)
            ?? sessionViewTarget(projectID: project.id).map { updated.pane(forSession: $0) } ?? .board
        updated.closeFiles(fallback: fallback)
        setLayout(updated, projectID: project.id)
    }

    private func replacedPane(projectID: Int64) -> WorkspacePane? {
        guard let pane = filesReplacedPanes[projectID] else { return nil }
        guard let sessionID = WorkspaceLayout.sessionID(ofAny: pane) else { return pane }
        return orderedSessions(projectID: projectID).contains { $0.id == sessionID } ? pane : nil
    }
}
