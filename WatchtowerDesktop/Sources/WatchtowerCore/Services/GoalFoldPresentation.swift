import Foundation

/// One goal of Watchman's in the sessions panel (spec 2026-12-31-watchman-sub-sessions-view, part 2): the goal's other
/// sessions, folded under the one that shows its Watchman view. The iPhone's twin is `WatchmanListRow.folded`.
package struct GoalFold: Equatable, Sendable {
    package typealias Row = SessionSwitcherPresentation.Row

    /// The session with the goal's Watchman view; its row stays in the main list, the fold stands under it.
    package let umbrella: Int64
    /// The target whose goal it is: the remembered fold goes by it, so it follows the goal to another umbrella.
    package let goalTarget: Int64
    /// Every other live session of the goal, folded or not.
    package let rows: [Row]
    /// The rows the panel draws: all while open, else the session on screen alone.
    package let shown: [Row]
    /// How many of `rows` wait for the owner.
    package let waiting: Int
    package let expanded: Bool

    package init(umbrella: Int64, goalTarget: Int64, rows: [Row], shown: [Row], waiting: Int, expanded: Bool) {
        self.umbrella = umbrella
        self.goalTarget = goalTarget
        self.rows = rows
        self.shown = shown
        self.waiting = waiting
        self.expanded = expanded
    }

    /// The fold line's id in the panel's list: below `SessionPanelSections.groupHeaderScrollID`, so no session has it.
    package static func lineID(goalTarget: Int64) -> Int64 { -1 - goalTarget }
}

package enum GoalFoldPresentation {
    /// The fold's line: `2 sessions · 1 waiting for you`; nil with nothing to fold.
    package static func line(count: Int, waiting: Int) -> String? {
        guard count > 0 else { return nil }
        return [sessions(count), Self.waiting(waiting)].compactMap(\.self).joined(separator: " ")
    }

    package static func sessions(_ count: Int) -> String { count == 1 ? "1 session" : "\(count) sessions" }

    /// The line's second part, drawn in the waiting tone; nil when nobody waits.
    package static func waiting(_ count: Int) -> String? { count > 0 ? "· \(count) waiting for you" : nil }
}
