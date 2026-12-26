import Foundation
import WatchtowerSync

/// `watchman_hand_over`, entity: the session. `targetID` and `revision` are the ones the phone read (0 = none): any
/// other by now is refused as stale.
public struct WatchmanHandOverParams: ActionParams {
    public static let actionKind = ActionKind.watchmanHandOver

    public let targetID: Int64
    public let goal: String
    public let criteria: [String]
    public let revision: Int
    /// The owner's pick on a project without a setting of its own; nil otherwise.
    public let autoMerge: String?
    /// Who approves the documents the project has not stored; nil when none is asked (all stored, or an older Mac
    /// that does not ask). A stored one is never sent: a different value would refuse the hand-over.
    public var reviews: WatchmanReviewChoices?
    /// The target whose draft filled the sheet; nil when the goal was typed. The tower notes it on a new goal of that
    /// same target only ("drafted from #N"); an older tower ignores it.
    public var draftedFrom: Int64?
    /// The criteria sent that the draft wrote, with `draftedFrom`: only these carry the draft's mark, not one the
    /// owner typed beside them. An older tower ignores it and marks every new criterion.
    public var draftedCriteria: [String]?

    enum CodingKeys: String, CodingKey {
        case targetID = "targetId"
        case goal, criteria, revision, autoMerge, reviews, draftedFrom, draftedCriteria
    }
}

extension WatchmanHandOverParams {
    /// The hand-over a `watchman_start` did not finish, sent again for the session it started. `targetID`: 0 while the
    /// session has no target.
    public init(kept: WatchmanStartParams, targetID: Int64) {
        self.init(
            targetID: targetID, goal: kept.goal, criteria: kept.criteria, revision: kept.revision, autoMerge: kept.autoMerge,
            reviews: kept.reviews, draftedFrom: kept.draftedFrom, draftedCriteria: kept.draftedCriteria)
    }
}

/// `watchman_goal_edit`, entity: the session: the goal of a session Watchman has, read as a hand-over's. One taken
/// back meanwhile is refused, never handed over again.
public struct WatchmanGoalEditParams: ActionParams {
    public static let actionKind = ActionKind.watchmanGoalEdit

    public let targetID: Int64
    public let goal: String
    public let criteria: [String]
    public let revision: Int
    /// The owner's pick on a project without a setting of its own; nil otherwise.
    public let autoMerge: String?
    /// The target the draft of a legacy session's first goal was written from, as on a hand-over; nil otherwise.
    public var draftedFrom: Int64?
    /// The criteria sent that the draft wrote, as on a hand-over.
    public var draftedCriteria: [String]?

    enum CodingKeys: String, CodingKey {
        case targetID = "targetId"
        case goal, criteria, revision, autoMerge, draftedFrom, draftedCriteria
    }
}

/// `watchman_instruction_edit`, entity: the session. "" clears it. The goal is not sent and not touched.
public struct WatchmanInstructionEditParams: ActionParams {
    public static let actionKind = ActionKind.watchmanInstructionEdit

    public let instruction: String
}

/// `watchman_goal_set`, entity: the target. It arms nothing.
public struct WatchmanGoalSetParams: ActionParams {
    public static let actionKind = ActionKind.watchmanGoalSet

    public let goal: String
    public let criteria: [String]
    public let revision: Int
}

/// `watchman_undo_take_back`, entity: the session. `takenAt` goes back exactly as the Take back's result gave it.
public struct WatchmanUndoTakeBackParams: ActionParams {
    public static let actionKind = ActionKind.watchmanUndoTakeBack

    public let takenAt: String
}

/// `watchman_chat_start`, entity: the session.
public struct WatchmanChatStartParams: ActionParams {
    public static let actionKind = ActionKind.watchmanChatStart

    public let targetID: Int64

    public init(targetID: Int64) {
        self.targetID = targetID
    }

    enum CodingKeys: String, CodingKey {
        case targetID = "targetId"
    }
}

/// `watchman_feedback`, entity: the Watchman item (`WatchmanSession.Decision.itemID`).
public struct WatchmanFeedbackParams: ActionParams {
    public static let actionKind = ActionKind.watchmanFeedback

    public enum Verdict: String, Codable, Sendable {
        case ok, corrected
    }

    public let verdict: Verdict
    /// The correction; "" with OK.
    public let text: String

    public init(verdict: Verdict, text: String = "") {
        self.verdict = verdict
        self.text = text
    }

    /// The action's entity: the tower reads the item id after the hyphen.
    public static func recordName(itemID: Int64) -> String { "watchman_item-\(itemID)" }
}
