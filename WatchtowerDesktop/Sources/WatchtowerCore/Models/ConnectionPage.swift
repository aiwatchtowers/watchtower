import Foundation

/// A page of a service's detail in the Connections tab (connections screens
/// spec §1): Jira's Accounts, Boards, People and Sync; Slack's Workspaces
/// and Reaction commands. The selection lives in memory only
/// (`AppState.connectionPages`); a relaunch opens the first page.
package enum ConnectionPage: String, Hashable, CaseIterable {
    case accounts, boards, people, sync, workspaces, reactionCommands

    /// The picker's segment, and the drill-in's way back.
    package var title: String {
        switch self {
        case .accounts: "Accounts"
        case .boards: "Boards"
        case .people: "People"
        case .sync: "Sync"
        case .workspaces: "Workspaces"
        case .reactionCommands: "Reaction commands"
        }
    }

    /// The page to show: the stored one while the service has it, else the
    /// first (Jira's Boards asked before a site connected shows Accounts);
    /// nil for a service with no pages.
    package static func resolved(_ stored: Self?, in pages: [Self]) -> Self? {
        if let stored, pages.contains(stored) { return stored }
        return pages.first
    }
}
