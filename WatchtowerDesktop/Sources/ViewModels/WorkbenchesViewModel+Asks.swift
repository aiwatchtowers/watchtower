import Foundation
import WatchtowerCore

/// Owner asks on the workbench page (spec 2026-10-03 Part 8): the stack,
/// the closed lists, the banner and the notices open an ask here.
extension WorkbenchesViewModel {
    /// Opens `askID` the way a stack row click does: the drawer on it and its
    /// session on screen — shown, never started (a stopped one offers
    /// Resume), so a click never launches an agent. An ask filed outside the
    /// app has no session: its drawer opens at the page's trailing edge.
    /// So does one whose session was deleted since the asks were last read:
    /// they are read again first when they changed (board #542), so a stale
    /// session id never reveals another session or nothing at all.
    /// The drawer opens once the session is on screen (it closes whenever
    /// that session leaves it, `setLayout`). Returns false when the ask is
    /// gone or could not be read. `keepKeyboard` (a switch started from the
    /// keyboard, board #412): the terminal coming on screen does not take
    /// the keyboard. A switch like any other (board #187): its ticket is
    /// taken before the first await, so of two quick clicks the later one
    /// wins whichever read finishes first. `ticket`: one the caller took
    /// already (a notice's `reveal`, for its fallback).
    @discardableResult
    func showAsk(_ askID: Int64, projectID: Int64, keepKeyboard: Bool = false, ticket: Int? = nil) async -> Bool {
        let ticket = ticket ?? beginSwitch(projectID: projectID)
        drawerSwitch[projectID] = ticket
        if selectedWorkbenchID != projectID { drill(into: projectID) }
        await asks.refreshIfChanged(projectID: projectID)
        guard let ask = await asks.lookUp(askID: askID, projectID: projectID) else {
            // No drawer comes: the caller may show the session with this ticket.
            if drawerSwitch[projectID] == ticket { drawerSwitch[projectID] = nil }
            return false
        }
        // A later click took over meanwhile: it opens its own ask.
        guard isLatestSwitch(ticket, projectID: projectID) else { return true }
        if let sessionID = ask.sessionID {
            // A session waiting in the Undo batch is deleted as far as the
            // owner can tell (PROJ-17, spec §4.3): no other session on
            // screen, the deleted row's message.
            if pendingDeletes.ids.contains(sessionID) {
                reportSwitchError("That session no longer exists.", projectID: projectID, ticket: ticket)
                return true
            }
            if keepKeyboard { terminalCenter?.keepKeyboardOnAttach(sessionID) }
            await revealTerminal(projectID: projectID, sessionID: sessionID, ticket: ticket)
            // A failed open already reports itself; no drawer beside nothing.
            // Its terminal or its Workchat, whichever mode it opened in (#711).
            guard isLatestSwitch(ticket, projectID: projectID),
                  layout(projectID: projectID).showsSession(sessionID) else { return true }
        }
        openAskDrawer(ask)
        return true
    }

    /// A stack row's session caption: the session's title; for an
    /// automation's ask "⚙ <automation> · run #N" (spec §13.3); for a
    /// session-less ask "Session deleted" when the app saw its session go
    /// (board #542), else "Outside the app".
    func askSessionTitle(_ ask: OwnerAsk) -> String {
        if let label = asks.automationLabel(ask) { return label }
        guard let id = ask.sessionID else {
            let deleted = asks.sessionDeletedAskIDs[ask.projectID]?.contains(ask.id) == true
            return deleted ? OwnerAskStack.sessionDeletedTitle : OwnerAskStack.outsideTheAppTitle
        }
        return session(id, projectID: ask.projectID)?.title ?? "Session"
    }

    /// A Quick ask's option tapped or Reply sent, on its banner or stack
    /// card (spec 2026-10-10 Part 9.1–9.2): `OwnerAsksViewModel.answerQuick`,
    /// the drawer's answer path. When this call found the ask withdrawn
    /// meanwhile (E29) nothing is written or typed and its card leaves with
    /// the reload; its drawer opens read-only on the "withdrawn" note only
    /// where it changes no page — its workbench selected, its session's
    /// pane on screen, no drawer open, and in a split only behind its
    /// session's browser, which has the other pane's place already — else
    /// the notice alone says so.
    @discardableResult
    func answerQuick(_ ask: OwnerAsk, with answer: OwnerAskAnswer) async -> OwnerAsksViewModel.AnswerResult {
        let result = await asks.answerQuick(ask, with: answer)
        guard result == .notOpen, withdrawnDrawerChangesNoPage(ask) else { return result }
        // Asked again after the read: the page may have changed meanwhile.
        if let closed = await asks.lookUp(askID: ask.id, projectID: ask.projectID), !closed.isOpen,
           withdrawnDrawerChangesNoPage(ask) {
            asks.openDrawer(closed)
        }
        return result
    }

    private func withdrawnDrawerChangesNoPage(_ ask: OwnerAsk) -> Bool {
        guard selectedWorkbenchID == ask.projectID, asks.drawerIsEmpty(projectID: ask.projectID),
              let sessionID = ask.sessionID, layout(projectID: ask.projectID).showsSession(sessionID) else { return false }
        return !drawsDrawerInSplit(projectID: ask.projectID)
            || splitDrawer(projectID: ask.projectID)?.content.sessionID == sessionID
    }

    /// An `ask #N` clicked in a session's terminal (board #500): that ask's
    /// drawer, the way a stack row opens it — only for an ask of the
    /// session's own workbench. False, with nothing opened or reported, for
    /// a number naming no ask of it. A failed read is no "no such ask":
    /// `showAsk` reads again and reports what fails in the asks' load error.
    @discardableResult
    func openTerminalAskLink(_ askID: Int64, workbenchID: Int64) async -> Bool {
        do {
            guard try await asks.linkedAsk(askID: askID, projectID: workbenchID) != nil else { return false }
        } catch {
            NSLog("OwnerAsks: ask #%lld link read failed: %@", askID, error.localizedDescription)
        }
        return await showAsk(askID, projectID: workbenchID)
    }

    /// Opens the drawer by itself (board #364) on the oldest open ask of a
    /// session on the selected workbench's screen, when that session holds
    /// an ask the owner has not closed a drawer on — after each read of the
    /// asks and each measurement of a session pane with room
    /// (`sessionPaneMeasured`, which also covers a session put on screen).
    /// Never over a drawer already open, never expanded and only in a pane
    /// measured with room for it beside the terminal (the terminal stays
    /// visible and keeps the keyboard), and never moves the keyboard. In a
    /// split it takes the other pane's place, so never while that pane has
    /// the keyboard or shows another session's browser (`mayOpenInSplit`).
    func openNewAsk(projectID: Int64) {
        guard selectedWorkbenchID == projectID, asks.drawerIsEmpty(projectID: projectID) else { return }
        var onScreen = Set(layout(projectID: projectID).visiblePanes.compactMap { pane -> Int64? in
            // A terminal or a Workchat (#711).
            WorkspaceLayout.sessionID(of: pane).flatMap { asks.roomySessions.contains($0) ? $0 : nil }
        })
        // The tuning session the Analytics pane's panel shows, which hosts
        // its drawer there (`tuningDrawerAsk`, measured by `tuningPaneMeasured`).
        if let tuning = visibleTuningSessionID(projectID: projectID), asks.roomySessions.contains(tuning) {
            onScreen.insert(tuning)
        }
        if drawsDrawerInSplit(projectID: projectID) {
            onScreen = onScreen.filter { mayOpenInSplit(sessionID: $0, projectID: projectID) }
        }
        guard let ask = asks.stack(projectID: projectID).askToOpen(
            sessionsOnScreen: onScreen, dismissed: asks.dismissedAskIDs[projectID] ?? []
        ) else { return }
        asks.drawerExpanded = false
        asks.openDrawer(ask)
    }

    /// A session pane's view measured its width (on appearing and on every
    /// change of whether a drawer fits beside its terminal).
    func sessionPaneMeasured(_ sessionID: Int64, projectID: Int64, fits: Bool) {
        asks.setRoomBeside(fits, sessionID: sessionID)
        if fits { openNewAsk(projectID: projectID) }
    }

    /// A session pane — its terminal or its Workchat — left the screen: the
    /// session has no room for a drawer, unless its other mode is on screen
    /// and holds the room now (a swap or an expansion, #711). That pane
    /// reports its width only when it changes, so clearing the room here
    /// would stop new asks opening by themselves.
    func sessionPaneLeft(_ pane: WorkspacePane, projectID: Int64) {
        guard let id = WorkspaceLayout.sessionID(of: pane),
              !layout(projectID: projectID).showsOtherMode(of: pane) else { return }
        asks.setRoomBeside(false, sessionID: id)
    }

    /// The agent browser's panel of an agent session, in the drawer beside it; a shell has none.
    func browserPanel(_ sessionID: Int64, projectID: Int64) -> BrowserPanelModel? {
        guard session(sessionID, projectID: projectID)?.kind.isAgent == true else { return nil }
        let panel = browserPanels.model(for: .session(sessionID)) { [weak self] in
            self?.browserOpening(sessionID, projectID: projectID) ?? .no
        }
        panel?.answer = { [weak self] ref, end in
            guard let self else { return "the workbench page was closed" }
            return await answerSignin(ref, end, sessionID: sessionID, projectID: projectID)
        }
        return panel
    }

    /// The owner's click on the chip of a session's browser opens it anywhere. Where it
    /// covers the terminal, that gives up the keyboard, as with Expand. In a split it takes
    /// the place of an ask with no session.
    func openBrowserPanel(_ sessionID: Int64, projectID: Int64) {
        guard let panel = browserPanel(sessionID, projectID: projectID) else { return }
        if !asks.roomySessions.contains(sessionID) { releaseTerminalKeyboard() }
        if let drawer = splitDrawer(projectID: projectID), drawer.content.sessionID != sessionID {
            asks.putDrawerAway(projectID: projectID)
        }
        panel.open()
    }

    /// Shows an ask the owner opened himself: in front of its session's browser too.
    func openAskDrawer(_ ask: OwnerAsk) {
        asks.openDrawer(ask)
        ask.sessionID.flatMap { browserPanel($0, projectID: ask.projectID) }?.showBehind()
    }

    /// Whether an expanded ask drawer covers `sessionID`'s terminal: its own
    /// session's, or every terminal of the page for an ask filed outside the
    /// app. A covered terminal never takes the keyboard (typing into an
    /// agent the owner cannot see, then Return, would submit). In a split the
    /// drawer covers the pane whose place it has, expanded both.
    func isObscured(sessionID: Int64, projectID: Int64) -> Bool {
        // A page screen (Clean Up, Project setup) covers the whole
        // workspace: no terminal behind it takes the keyboard.
        if pageCovered(projectID: projectID) { return true }
        if drawsDrawerInSplit(projectID: projectID) {
            guard let drawer = splitDrawer(projectID: projectID) else { return false }
            let pane = WorkspaceDrawer.host(ofSession: sessionID, in: layout(projectID: projectID), tuning: nil)
            return isExpanded(drawer, projectID: projectID) || drawer.covered == pane
        }
        if let browser = browserPanel(sessionID, projectID: projectID), browser.isOpen, browser.isExpanded { return true }
        return askDrawerCovers(sessionID: sessionID, projectID: projectID)
    }

    /// The same of an ask or a closed list alone, without the session's browser panel.
    func askDrawerCovers(sessionID: Int64, projectID: Int64) -> Bool {
        guard asks.drawerExpanded else { return false }
        // The drawer shows an ask, or a closed list in its place (#1713).
        if let ask = asks.drawerAsk(projectID: projectID) {
            return ask.sessionID == nil || ask.sessionID == sessionID
        }
        guard let list = asks.drawerClosedList(projectID: projectID) else { return false }
        return list.sessionID == nil || list.sessionID == sessionID
    }

    /// The workbench whose stack A / ⌃⌘A would go to: the one on the page,
    /// drilled into, with an ask waiting; nil otherwise (the key is left
    /// alone, Workbench › Show Waiting for You is off).
    var stackKeyboardWorkbench: Int64? {
        guard hasWorkbenchPage, let projectID = selectedWorkbenchID, drilledWorkbenchID == projectID,
              !asks.stack(projectID: projectID).asks.isEmpty else { return nil }
        return projectID
    }

    /// Whether Workbench › Show Waiting for You acts for `shownID`, the
    /// workbench of the key window (`OpenQuicklyCenter.keyWorkbench`).
    func canShowWaitingStack(shownID: Int64?) -> Bool {
        shownID != nil && stackKeyboardWorkbench == shownID
    }

    /// A on the workbench page with no field focused, or ⌃⌘A from
    /// anywhere in its window (board #412, `OwnerAskKeyMap`): the sessions
    /// panel shown and the oldest card of "Waiting for you" given the
    /// keyboard. False — the key left to the window — when no workbench is
    /// drilled into (the panel's level 1 has no stack) or no ask waits.
    func openStackFromKeyboard() -> Bool {
        guard let projectID = stackKeyboardWorkbench else { return false }
        panelVisible = true
        asks.setDrawerKeysActive(false, projectID: projectID)
        asks.requestStackKeyboard(projectID: projectID)
        return true
    }

    /// An ask opened or switched from the keyboard (J / K in the drawer,
    /// Return on a card, board #412): its terminal coming on screen leaves
    /// the keyboard alone, and the drawer then takes the bare keys.
    func showAskFromKeyboard(_ askID: Int64, projectID: Int64) async {
        guard await showAsk(askID, projectID: projectID, keepKeyboard: true) else { return }
        asks.setDrawerKeysActive(true, projectID: projectID)
    }

    /// The drawer's "k of N ›": the next ask of the stack, switching to its
    /// session when another one filed it.
    func showNextAsk(after askID: Int64, projectID: Int64) async {
        guard let next = asks.stack(projectID: projectID).next(after: askID) else { return }
        await showAsk(next.id, projectID: projectID)
    }

    /// An analytics hint's Open Waiting for You: the sessions panel shown
    /// and, when an ask waits, the oldest one opened the way a stack row
    /// click opens it.
    func showWaitingForYou(projectID: Int64) async {
        panelVisible = true
        guard let oldest = asks.stack(projectID: projectID).asks.first else { return }
        await showAsk(oldest.id, projectID: projectID)
    }
}
