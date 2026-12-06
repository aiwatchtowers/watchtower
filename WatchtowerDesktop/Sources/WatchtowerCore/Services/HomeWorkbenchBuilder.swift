import Foundation

/// Which live sessions Home's Workbench block counts and where a session's
/// click goes (`HomeWorkbenchSummary` builds the block). Pure.
package enum HomeWorkbenchBuilder {
    /// The session states Home shows: a session in one gives its workbench a line.
    package static let shownKinds: Set<SessionSwitcherPresentation.State.Kind> = [
        .needsApproval, .failed, .readyToCheck, .background, .specReview, .working
    ]

    /// A session row's click: the session in its last mode (Terminal or
    /// Workchat) — a session ready to check with its Branch review beside
    /// it; nil for a session outside a workbench.
    package static func link(for status: SessionAgentStatus) -> HomeLink? {
        let pane: WorkbenchPane = status.state.kind == .readyToCheck ? .review : .terminal
        return status.workbenchID.map {
            .workbench(WorkbenchRoute(projectID: $0, pane: pane, subjectID: status.sessionID))
        }
    }
}
