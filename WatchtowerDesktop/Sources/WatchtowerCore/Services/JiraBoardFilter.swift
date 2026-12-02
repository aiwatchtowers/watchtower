import Foundation

/// Search, Selected and site filtering of Jira boards, plus their order:
/// selected first, then name. "Selected" is the caller's pinned snapshot of
/// row ids (taken on load, on a filter change and on appear), never the live
/// `isSelected`, so ticking a box does not move or hide the row under the cursor.
package struct JiraBoardFilter: Equatable {
    package var query: String
    package var selectedOnly: Bool
    package var accountID: Int64?

    package init(query: String = "", selectedOnly: Bool = false, accountID: Int64? = nil) {
        self.query = query
        self.selectedOnly = selectedOnly
        self.accountID = accountID
    }

    package func apply(_ boards: [JiraBoard], pinned: Set<String>) -> [JiraBoard] {
        let needle = query.trimmingCharacters(in: .whitespacesAndNewlines)
        return boards
            .filter { board in
                if let accountID, board.accountID != accountID { return false }
                if selectedOnly, !pinned.contains(board.rowID) { return false }
                if needle.isEmpty { return true }
                return board.name.localizedCaseInsensitiveContains(needle)
                    || board.projectKey.localizedCaseInsensitiveContains(needle)
            }
            .sorted { lhs, rhs in
                let lp = pinned.contains(lhs.rowID), rp = pinned.contains(rhs.rowID)
                if lp != rp { return lp }
                let order = lhs.name.localizedCaseInsensitiveCompare(rhs.name)
                if order != .orderedSame { return order == .orderedAscending }
                return lhs.rowID < rhs.rowID
            }
    }
}
