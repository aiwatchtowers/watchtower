import Foundation

/// A session's or a target's goal as the hand-over sheet opened on it, read in one
/// snapshot (`WatchmanGoalQueries`): a save names this target and revision,
/// so a write made elsewhere meanwhile is refused, never overwritten.
package struct WatchmanGoalSnapshot: Equatable, Sendable {
    /// The session or the target the sheet hands over.
    package let scope: WatchmanArmScope
    /// nil outside any workbench.
    package let workbenchID: Int64?
    /// The session's target, 0 without one (the hand-over makes it); on a
    /// target's sheet the target itself.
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
    /// The scope has an arming row of its own.
    package let ownRow: Bool
    /// The workbench's name, for the sheet's title; nil outside one.
    package let workbenchName: String?

    package init(
        scope: WatchmanArmScope,
        workbenchID: Int64? = nil,
        sessionTarget: Int64 = 0,
        goalTarget: Int64? = nil,
        text: String = "",
        goal: String? = nil,
        criteria: [String] = [],
        revision: Int = 0,
        ownRow: Bool = false,
        workbenchName: String? = nil
    ) {
        self.scope = scope
        self.workbenchID = workbenchID
        self.sessionTarget = sessionTarget
        self.goalTarget = goalTarget ?? sessionTarget
        self.text = text
        self.goal = goal
        self.criteria = criteria
        self.revision = revision
        self.ownRow = ownRow
        self.workbenchName = workbenchName
    }

    /// This snapshot once `goal set` stored `text` on it.
    package func saved(_ text: WatchmanGoalText) -> Self {
        Self(scope: scope, workbenchID: workbenchID, sessionTarget: sessionTarget, goalTarget: goalTarget, text: self.text,
             goal: text.goal, criteria: text.criteria, revision: revision + 1, ownRow: ownRow,
             workbenchName: workbenchName)
    }
}

/// What the tray does with a running session.
package enum WatchmanTrayStanding: Equatable, Sendable {
    /// Its target has a goal and its project chose who merges (or it is in no
    /// project). `mergesMain`: Watchman merges into main there.
    case ready(mergesMain: Bool)
    case noGoal
    case mergingUnset
    /// It has a goal and a merge choice, but who approves is not chosen.
    case reviewsUnset
    /// Not ready, and Watchman already has it, itself or under its target.
    case held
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
/// keeps the stored one; a nil `autoMerge` leaves the project's setting, and
/// `reviews` (by document: `design`, `spec`, `plan`) gives the approvers the
/// project has not stored yet; with `onlyArmed` a session without an arming
/// of its own is refused.
package struct WatchmanHandOver: Encodable, Equatable, Sendable {
    package let targetID: Int64
    package let goal: String
    package let criteria: [String]
    package let instruction: String?
    package let autoMerge: String?
    package let reviews: [String: String]?
    package let revision: Int
    package let onlyArmed: Bool? // swiftlint:disable:this discouraged_optional_boolean

    enum CodingKeys: String, CodingKey {
        case goal, criteria, instruction, revision, reviews
        case onlyArmed = "only_armed"
        case targetID = "target_id"
        case autoMerge = "auto_merge"
    }
}

/// The stdin of `watchman goal set --target N --file - --revision R`.
package struct WatchmanGoalText: Encodable, Equatable, Sendable {
    package let goal: String
    package let criteria: [String]
}
