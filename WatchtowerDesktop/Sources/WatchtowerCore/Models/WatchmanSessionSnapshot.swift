import Foundation
import GRDB

/// What a session's Watchman view reads from the database in one go (spec
/// 2026-12-09-watchman-mode §4): the goal's panel and the decisions under it.
package struct WatchmanSessionSnapshot: Equatable, Sendable {
    package let panel: WatchmanGoalPanel
    package let decisions: WatchmanDecisions
    /// What under the goal waits for the owner (parked, handed back, a
    /// failed step), newest first: the reached card's "Left for you".
    package let waiting: [WatchmanItem]

    package init(panel: WatchmanGoalPanel, decisions: WatchmanDecisions, waiting: [WatchmanItem] = []) {
        self.panel = panel
        self.decisions = decisions
        self.waiting = waiting
    }

    /// nil: the session has no goal (a phase-2 armed session, a deleted target).
    package static func read(_ db: Database, session: Int64) throws -> Self? {
        guard let panel = try WatchmanGoalQueries.panel(db, session: session) else { return nil }
        return try Self(
            panel: panel,
            decisions: WatchmanJournalQueries.decisions(db, target: panel.targetID, session: session, workbench: panel.workbenchID),
            waiting: WatchmanJournalQueries.waiting(db, target: panel.targetID, session: session, workbench: panel.workbenchID))
    }
}
