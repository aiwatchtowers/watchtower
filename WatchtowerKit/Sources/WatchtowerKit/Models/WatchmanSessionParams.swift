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
    /// Nil keeps the stored one; "" clears it.
    public let instruction: String?
    /// The owner's pick on a project without a setting of its own; nil otherwise.
    public let autoMerge: String?
    /// An edit for a session Watchman has: one taken back meanwhile is refused, never handed over again.
    public let onlyArmed: Bool? // swiftlint:disable:this discouraged_optional_boolean

    enum CodingKeys: String, CodingKey {
        case targetID = "targetId"
        case goal, criteria, revision, instruction, autoMerge, onlyArmed
    }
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
