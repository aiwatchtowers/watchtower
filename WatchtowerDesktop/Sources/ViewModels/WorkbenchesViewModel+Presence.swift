import Foundation
import WatchtowerCore

extension WorkbenchesViewModel {
    /// What the workbench page shows for owner presence (spec
    /// 2026-10-10-owner-asks-v2 Part 2.1), assuming its window is key and
    /// the Workbench tab is on screen — `AppState` checks both. The selected
    /// session is a session pane the layout shows — its terminal or its
    /// Workchat (#711), the two modes alike: of two, the one the
    /// owner focused last (a click into a terminal, a switch), else the
    /// first; a pane SwiftUI keeps alive off screen is not in the layout. An
    /// ask drawer on that session is reported, expanded over the terminal
    /// or beside it; either way it still counts as present (the policy does
    /// not tell them apart). A closed drawer is no drawer. The tuning
    /// session's Workchat in the Analytics pane's panel counts as that
    /// session's screen, as its Workchat pane would. A page screen over the
    /// workspace hides every pane: `.other`. The pane a split's drawer covers
    /// is out of sight too.
    func ownerPresenceScreen() -> OwnerPresenceCenter.Screen {
        guard selectedStandaloneID == nil, let projectID = selectedWorkbench?.id else { return .other }
        // A page screen (Clean Up, Project setup, Decisions) covers the
        // workspace: the layout's panes stay in the tree but out of sight.
        guard !pageCovered(projectID: projectID) else { return .other }
        let panes = uncoveredPanes(projectID: projectID)
        var shown = panes.compactMap(WorkspaceLayout.sessionID(of:))
        if panes.contains(.analytics), let tuning = visibleTuningSessionID(projectID: projectID),
           tuningPanelState(projectID: projectID) == .running(tuning) {
            shown.append(tuning)
        }
        let focused = terminalCenter?.focusOrder.last(where: shown.contains)
        guard let session = focused ?? shown.first else { return .other }
        let drawerOpen = asks.drawerAsk(projectID: projectID)?.sessionID == session
        return OwnerPresenceCenter.Screen(
            keyWindowShows: drawerOpen ? .workbenchSessionWithAskDrawer : .workbenchSession,
            selectedSession: session
        )
    }
}
