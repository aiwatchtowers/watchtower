import Foundation
import WatchtowerCore

/// The drawer of a page with two panes on screen takes the place of the pane
/// that is not its host (spec 2026-12-27-ask-replaces-side-pane). Every
/// drawer host reads `splitDrawer` or `drawsDrawerInSplit`, so one drawer is
/// drawn once.
extension WorkbenchesViewModel {
    /// Two panes are on screen: the split draws the drawer, the hosts inside
    /// the panes stand aside.
    func drawsDrawerInSplit(projectID: Int64) -> Bool {
        layout(projectID: projectID).visiblePanes.count == 2
    }

    /// The drawer over one pane of a split; nil without a split or a drawer.
    func splitDrawer(projectID: Int64) -> WorkspaceDrawer? {
        let layout = layout(projectID: projectID)
        guard layout.visiblePanes.count == 2 else { return nil }
        let browsers = layout.visiblePanes.compactMap(WorkspaceLayout.sessionID(of:))
            .filter { browserPanel($0, projectID: projectID)?.isOpen == true }
        return .placed(in: layout, asks: openAsks(projectID: projectID), browsers: Set(browsers),
                       tuning: visibleTuningSessionID(projectID: projectID))
    }

    private func openAsks(projectID: Int64) -> WorkspaceDrawer.Content? {
        if let ask = asks.drawerAsk(projectID: projectID) { return .asks(sessionID: ask.sessionID) }
        return asks.drawerClosedList(projectID: projectID).map { .asks(sessionID: $0.sessionID) }
    }

    /// The pane whose drawer is open: a split's, or the one inside the only
    /// pane on screen. nil without one, and for an ask with no session.
    func drawerHost(projectID: Int64) -> WorkspacePane? {
        let layout = layout(projectID: projectID)
        if layout.visiblePanes.count == 2 { return splitDrawer(projectID: projectID)?.host }
        if let id = openAsks(projectID: projectID)?.sessionID,
           let host = WorkspaceDrawer.host(ofSession: id, in: layout, tuning: visibleTuningSessionID(projectID: projectID)) {
            return host
        }
        return layout.visiblePanes.first { pane in
            WorkspaceLayout.sessionID(of: pane).flatMap { browserPanel($0, projectID: projectID) }?.isOpen == true
        }
    }

    /// The browser panel `drawer` shows, alone or in the tabs with an ask.
    /// Branch review and Analytics host asks only.
    func browser(of drawer: WorkspaceDrawer, projectID: Int64) -> BrowserPanelModel? {
        drawer.host.flatMap(WorkspaceLayout.sessionID(of:)).flatMap { browserPanel($0, projectID: projectID) }
    }

    func isExpanded(_ drawer: WorkspaceDrawer, projectID: Int64) -> Bool {
        OwnerAskDrawerExpansion(asks: asks, browser: browser(of: drawer, projectID: projectID), hasAsk: drawer.content.hasAsk).isExpanded
    }

    /// The pane under the split's drawer.
    func coveredPane(projectID: Int64) -> WorkspacePane? {
        splitDrawer(projectID: projectID)?.covered
    }

    /// The panes the owner sees: those on screen without the covered one.
    func uncoveredPanes(projectID: Int64) -> [WorkspacePane] {
        let covered = coveredPane(projectID: projectID)
        return layout(projectID: projectID).visiblePanes.filter { $0 != covered }
    }

    /// One thing a drawer shows.
    enum OpenDrawer: Hashable {
        case ask(Int64)
        case closedList(OwnerAsksViewModel.ClosedListKey)
        case browser(session: Int64)
    }

    /// The drawers open now on the sessions of the layout, and the asks'.
    func openDrawers(projectID: Int64) -> Set<OpenDrawer> {
        openBrowsers(projectID: projectID).union([openAsksDrawer(projectID: projectID)].compactMap(\.self))
    }

    /// The browsers of `openDrawers` alone.
    func openBrowsers(projectID: Int64) -> Set<OpenDrawer> {
        Set(layout(projectID: projectID).shownSessionIDs
            .filter { browserPanel($0, projectID: projectID)?.isOpen == true }
            .map { .browser(session: $0) })
    }

    private func openAsksDrawer(projectID: Int64) -> OpenDrawer? {
        asks.drawerAsk(projectID: projectID).map { .ask($0.id) }
            ?? asks.drawerClosedList(projectID: projectID).map { .closedList($0) }
    }

    /// The owner asked for `pane`: a drawer over it closes, the drafts stay.
    /// The keyboard goes to what he asked for, not back to what a click in
    /// the drawer took it from. `closing`: the drawers open when an action that
    /// waited began — one that came meanwhile stays; nil: it did not wait.
    /// The browser of `pane`'s own session, back once the ask over it is gone,
    /// comes beside it, not expanded over it.
    func uncover(_ pane: WorkspacePane, projectID: Int64, closing: Set<OpenDrawer>? = nil) {
        var hasClosed = false
        while let drawer = splitDrawer(projectID: projectID) {
            guard drawer.covered == pane else {
                if hasClosed, drawer.host == pane { browser(of: drawer, projectID: projectID)?.setExpanded(false) }
                return
            }
            let shown: OpenDrawer? = switch drawer.content {
            case .asks: openAsksDrawer(projectID: projectID)
            case let .browser(id): .browser(session: id)
            }
            guard let shown, closing?.contains(shown) ?? true else { return }
            switch shown {
            case let .browser(id): browserPanel(id, projectID: projectID)?.close()
            case .ask, .closedList: asks.putDrawerAway(projectID: projectID)
            }
            hasClosed = true
            asks.keyboardLoan(projectID: projectID).end()
        }
    }

    /// Whether session `id`'s drawer may open by itself in a split: never in
    /// place of another drawer, nor over the pane that has the keyboard.
    func mayOpenInSplit(sessionID id: Int64, projectID: Int64) -> Bool {
        if let shown = splitDrawer(projectID: projectID) { return shown.content.sessionID == id }
        guard let placed = WorkspaceDrawer.placed(
            in: layout(projectID: projectID), asks: .asks(sessionID: id), browsers: [],
            tuning: visibleTuningSessionID(projectID: projectID)
        ) else { return true }
        return !paneHoldsKeyboard(placed.covered, projectID)
    }

    /// Whether the keyboard goes back to what a click in the drawer took it
    /// from: once the drawer is gone. A lender under another drawer by then
    /// loses it: its loan ends here.
    func drawerHandsBackKeyboard(projectID: Int64) -> Bool {
        guard asks.drawerIsEmpty(projectID: projectID) else { return false }
        let loan = asks.keyboardLoan(projectID: projectID)
        if let covered = coveredPane(projectID: projectID), let lender = loan.lender,
           paneKeyboard.contains(lender, in: covered, projectID: projectID) {
            loan.end()
        }
        return true
    }
}
