import Foundation

/// The Boards page's list (Connections → Jira → Boards): the boards and sites
/// last read, the filter, and the pinned snapshot of the selection the list
/// orders and filters by. The pin is taken on the first load, on the fresh
/// read made on appear and on a filter change — never on a later refresh (the
/// DB observation, a finished sync or analysis), so ticking a box never moves
/// or hides a row.
package struct JiraBoardList: Equatable {
    package var boards: [JiraBoard] = []
    package private(set) var sites: [JiraAccount] = []
    package var filter = JiraBoardFilter()
    package private(set) var pinned: Set<String> = []
    private var loaded = false

    package init() {}

    /// A list already loaded and pinned (design shots).
    package init(boards: [JiraBoard], sites: [JiraAccount], filter: JiraBoardFilter) {
        self.filter = filter
        refresh(boards: boards, sites: sites)
    }

    /// The rows to draw.
    package var shown: [JiraBoard] { filter.apply(boards, pinned: pinned) }

    /// New boards and sites from the database. Pins on the first load, and
    /// when `repin` (the read made on appear: a selection changed elsewhere
    /// — the CLI, the daemon — shows up in Selected and the order).
    package mutating func refresh(boards: [JiraBoard], sites: [JiraAccount], repin pin: Bool = false) {
        self.boards = boards
        updateSites(sites)
        if !loaded || pin {
            loaded = true
            repin()
        }
    }

    /// New sites (a database read, or the Connections accounts list when it
    /// re-reads); a filtered site that is gone falls back to All sites.
    package mutating func updateSites(_ sites: [JiraAccount]) {
        self.sites = sites
        filter.dropMissingSite(sites)
    }

    /// Takes the selection snapshot (filter change).
    package mutating func repin() {
        pinned = Set(boards.filter(\.isSelected).map(\.rowID))
    }
}

package extension JiraBoardFilter {
    /// Clears the site filter when its site is no longer listed, so the menu
    /// label (All sites) and the filter agree.
    mutating func dropMissingSite(_ sites: [JiraAccount]) {
        if let accountID, sites.site(id: accountID) == nil {
            self.accountID = nil
        }
    }
}

package extension Array where Element == JiraAccount {
    /// The site with this account id (`JiraBoard.accountID`), if listed.
    func site(id: Int64) -> JiraAccount? {
        first { Int64($0.id) == id }
    }
}
