import Foundation
import WatchtowerSync

/// `watchman_start`, entity: the target, or none: starts a new session and hands it to Watchman. `revision` is the one
/// the draft answered (0 = the target has no goal): any other by now is refused as stale before the launch.
public struct WatchmanStartParams: ActionParams {
    public static let actionKind = ActionKind.watchmanStart

    public var workbenchID: Int64
    /// The task's text; the tower needs it without a target, unless there are images.
    public var brief: String?
    public var uploadIDs: [String]
    public var goal: String
    public var criteria: [String]
    public var revision: Int
    /// The owner's pick on a project without a setting of its own; nil otherwise.
    public var autoMerge: String?
    /// Who approves the documents the project has not stored; nil when none is asked.
    public var reviews: WatchmanReviewChoices?
    /// The target whose draft filled the form, as in `WatchmanHandOverParams`; nil when the goal was typed.
    public var draftedFrom: Int64?
    /// The criteria sent that the draft wrote, with `draftedFrom`.
    public var draftedCriteria: [String]?

    public init(
        workbenchID: Int64,
        brief: String? = nil,
        uploadIDs: [String] = [],
        goal: String,
        criteria: [String],
        revision: Int,
        autoMerge: String? = nil,
        reviews: WatchmanReviewChoices? = nil,
        draftedFrom: Int64? = nil,
        draftedCriteria: [String]? = nil
    ) {
        self.workbenchID = workbenchID
        self.brief = brief
        self.uploadIDs = uploadIDs
        self.goal = goal
        self.criteria = criteria
        self.revision = revision
        self.autoMerge = autoMerge
        self.reviews = reviews
        self.draftedFrom = draftedFrom
        self.draftedCriteria = draftedCriteria
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case brief
        case uploadIDs = "uploadIds"
        case goal, criteria, revision, autoMerge, reviews, draftedFrom, draftedCriteria
    }
}

/// `watchman_start_draft`, entity: the target, or none: the goal and criteria for the start form. It writes nothing.
public struct WatchmanStartDraftParams: ActionParams {
    public static let actionKind = ActionKind.watchmanStartDraft

    public var workbenchID: Int64
    /// The task's text, without a target; a target's own text is read on the tower.
    public var text: String?
    /// The owner asked for a new goal on a target whose goal is reached.
    public var redraft: Bool

    public init(workbenchID: Int64, text: String? = nil, redraft: Bool = false) {
        self.workbenchID = workbenchID
        self.text = text
        self.redraft = redraft
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case text, redraft
    }
}

/// The applied answer of `watchman_start_draft`. A missing key reads as empty, 0 or false: a reached goal's answer is
/// `{reached, revision}` alone.
public struct WatchmanStartDraft: Codable, Equatable, Sendable {
    public var goal: String
    public var criteria: [String]
    /// The target's goal revision, for `WatchmanStartParams.revision`; 0 without a goal.
    public var revision: Int
    /// The target's own stored goal, not a draft.
    public var stored: Bool
    /// The target's goal is reached: nothing was drafted until the owner asks (`redraft`).
    public var reached: Bool
    /// Only the first part of the text was read.
    public var clipped: Bool

    public init(
        goal: String = "",
        criteria: [String] = [],
        revision: Int = 0,
        stored: Bool = false,
        reached: Bool = false,
        clipped: Bool = false
    ) {
        self.goal = goal
        self.criteria = criteria
        self.revision = revision
        self.stored = stored
        self.reached = reached
        self.clipped = clipped
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        goal = try container.decodeIfPresent(String.self, forKey: .goal) ?? ""
        criteria = try container.decodeIfPresent([String].self, forKey: .criteria) ?? []
        revision = try container.decodeIfPresent(Int.self, forKey: .revision) ?? 0
        stored = try container.decodeIfPresent(Bool.self, forKey: .stored) ?? false
        reached = try container.decodeIfPresent(Bool.self, forKey: .reached) ?? false
        clipped = try container.decodeIfPresent(Bool.self, forKey: .clipped) ?? false
    }

    /// The draft in an applied echo's `result`; nil without one, or when it is not a draft.
    public static func decode(_ result: [String: JSONValue]?) -> Self? {
        guard let result, let data = try? JSONEncoder().encode(result) else { return nil }
        return try? RelayCoder.makeDecoder().decode(Self.self, from: data)
    }
}

/// What a `watchman_start` came to. A failed answer with a session means the session was started: the phone never
/// sends a second start for it.
public enum WatchmanStartOutcome: Equatable, Sendable {
    /// No answer yet, or only that the tower has it.
    case waiting
    /// The session runs; the hand-over is under way.
    case sessionStarted(Int64)
    /// Watchman has the session. `warning` is what the tower added.
    case handedOver(session: Int64, target: Int64, warning: String?)
    /// The session runs without Watchman. `reason` is the tower's sentence; `code` names a conflict (`stale`,
    /// `taken_back`, `merge_unset`, …), nil for any other refusal, which `cause` tells apart (`.notFound`,
    /// `.writeFailed`, …; nil for one this build does not know).
    case handOverRefused(session: Int64, reason: String, code: String?, cause: ActionReason?)
    /// The tower stopped, or never finished answering, after the launch: the hand-over may or may not have happened.
    case restarted(session: Int64)
    /// The same, before the tower named the session: one may run.
    case restartedDuringLaunch
    /// Nothing was started.
    case notStarted

    /// A kept row. One withdrawn after 24 h without a final answer was not started only when the tower never answered.
    public init(_ row: PendingAction) {
        let session = Self.id(row.result?["session_id"])
        switch row.state {
        case .pending:
            self = session.map(Self.sessionStarted) ?? .waiting
        case .failed where Self.isWithdrawn(row):
            self = session.map(Self.restarted) ?? (row.hubAnswered ? .restartedDuringLaunch : .notStarted)
        case .failed where row.reason == .outcomeUnknown:
            self = session.map(Self.restarted) ?? .restartedDuringLaunch
        case .failed:
            self = session.map {
                .handOverRefused(
                    session: $0, reason: row.failureText(fallback: WatchmanText.notDone),
                    code: Self.text(row.result?["code"]), cause: row.reason)
            } ?? .notStarted
        }
    }

    /// The applied echo, which deletes the row. `.waiting` for one that names no session, which no tower sends.
    public init(applied action: ActionRequestPayload) {
        guard let session = Self.id(action.result?["session_id"]) else {
            self = .waiting
            return
        }
        let target = Self.id(action.result?["target_id"]) ?? action.entityID.flatMap(Int64.init) ?? 0
        self = .handedOver(session: session, target: target, warning: Self.text(action.result?["warning"]))
    }

    /// The phone gave the row up; no final answer came. A legacy row says so by its message only.
    private static func isWithdrawn(_ row: PendingAction) -> Bool {
        row.delivery == .undelivered || (row.delivery == nil && row.errorMessage == ActionOutbox.silentPendingMessage)
    }

    private static func id(_ value: JSONValue?) -> Int64? {
        if case let .integer(id)? = value, id > 0 { id } else { nil }
    }

    private static func text(_ value: JSONValue?) -> String? {
        if case let .string(text)? = value, !text.isEmpty { text } else { nil }
    }
}
