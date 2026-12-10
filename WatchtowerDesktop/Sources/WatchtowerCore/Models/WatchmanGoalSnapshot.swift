import Foundation

/// A session's goal as the hand-over sheet opened on it, read in one
/// snapshot (`WatchmanGoalQueries`): a save names this target and revision,
/// so a write made elsewhere meanwhile is refused, never overwritten.
package struct WatchmanGoalSnapshot: Equatable, Sendable {
    package let sessionID: Int64
    /// nil for a session outside any workbench.
    package let workbenchID: Int64?
    /// The session's target; 0 without one (the hand-over makes it).
    package let sessionTarget: Int64
    /// The target the goal is on: the session's own, or a parent whose goal
    /// the Watchman view of a covered session shows.
    package let goalTarget: Int64
    /// The target's text, or the session's title without a target: the goal
    /// field before the draft.
    package let text: String
    /// nil: no goal yet (`revision` 0, no criteria).
    package let goal: String?
    package let criteria: [String]
    package let revision: Int
    /// The session has an arming row of its own.
    package let ownRow: Bool

    package init(
        sessionID: Int64, workbenchID: Int64? = nil, sessionTarget: Int64 = 0, goalTarget: Int64? = nil,
        text: String = "", goal: String? = nil, criteria: [String] = [], revision: Int = 0, ownRow: Bool = false
    ) {
        self.sessionID = sessionID
        self.workbenchID = workbenchID
        self.sessionTarget = sessionTarget
        self.goalTarget = goalTarget ?? sessionTarget
        self.text = text
        self.goal = goal
        self.criteria = criteria
        self.revision = revision
        self.ownRow = ownRow
    }
}

/// `watchman goal draft --json`.
package struct WatchmanDraftedGoal: Decodable, Equatable, Sendable {
    package let goal: String
    package let criteria: [String]

    package init(goal: String, criteria: [String]) {
        self.goal = goal
        self.criteria = criteria
    }
}

/// The stdin of `watchman arm --session N --hand-over-file -`
/// (`readWatchmanHandOver`, which refuses any other key). A nil instruction
/// keeps the stored one; a nil `autoMerge` leaves the project's setting.
package struct WatchmanHandOver: Encodable, Equatable, Sendable {
    package let targetID: Int64
    package let goal: String
    package let criteria: [String]
    package let instruction: String?
    package let autoMerge: String?
    package let revision: Int

    enum CodingKeys: String, CodingKey {
        case goal, criteria, instruction, revision
        case targetID = "target_id"
        case autoMerge = "auto_merge"
    }
}

/// The stdin of `watchman goal set --target N --file - --revision R`.
package struct WatchmanGoalText: Encodable, Equatable, Sendable {
    package let goal: String
    package let criteria: [String]
}
