import Foundation
import WatchtowerSync

/// The typed `params` of one workbench action kind (mobile POC spec §5.2).
/// The phone builds them and hands `wireParams()` to `ActionOutbox`; the
/// keys are snake_case, as the hub reads them. A nil optional is an absent
/// key. The Mac re-validates every value.
public protocol ActionParams: Codable, Hashable, Sendable {
    static var actionKind: ActionKind { get }
}

extension ActionParams {
    /// The request's `params` object.
    public func wireParams() throws -> [String: JSONValue] {
        try JSONDecoder().decode([String: JSONValue].self, from: try RelayCoder.makeEncoder().encode(self))
    }

    /// Reads the params back from a request (an echo, a queued action).
    public init(wireParams: [String: JSONValue]) throws {
        self = try RelayCoder.makeDecoder().decode(Self.self, from: try JSONEncoder().encode(wireParams))
    }
}

/// `ask_answer`, entity: the ask id.
public struct AskAnswerParams: ActionParams {
    public static let actionKind = ActionKind.askAnswer

    public let workbenchID: Int64
    public let answer: OwnerAskAnswer

    public init(workbenchID: Int64, answer: OwnerAskAnswer) {
        self.workbenchID = workbenchID
        self.answer = answer
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case answer
    }
}

/// `board_target_status`, entity: the target id. `fromStatus` is the status
/// the phone showed (stale-view guard).
public struct BoardTargetStatusParams: ActionParams {
    public static let actionKind = ActionKind.boardTargetStatus

    public let workbenchID: Int64
    /// One of `WorkbenchTargetStatus.editable`.
    public let status: WorkbenchTargetStatus
    public let fromStatus: WorkbenchTargetStatus

    public init(workbenchID: Int64, status: WorkbenchTargetStatus, fromStatus: WorkbenchTargetStatus) {
        self.workbenchID = workbenchID
        self.status = status
        self.fromStatus = fromStatus
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case status, fromStatus
    }
}

/// `board_target_priority`, entity: the target id. `fromPriority` is the
/// priority the phone showed (stale-view guard).
public struct BoardTargetPriorityParams: ActionParams {
    public static let actionKind = ActionKind.boardTargetPriority

    public let workbenchID: Int64
    public let priority: WorkbenchTargetPriority
    public let fromPriority: WorkbenchTargetPriority

    public init(workbenchID: Int64, priority: WorkbenchTargetPriority, fromPriority: WorkbenchTargetPriority) {
        self.workbenchID = workbenchID
        self.priority = priority
        self.fromPriority = fromPriority
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case priority, fromPriority
    }
}

/// `board_comment_add`, entity: the target id. `body` at most 4000.
public struct BoardCommentAddParams: ActionParams {
    public static let actionKind = ActionKind.boardCommentAdd

    public let workbenchID: Int64
    public let body: String

    public init(workbenchID: Int64, body: String) {
        self.workbenchID = workbenchID
        self.body = body
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case body
    }
}

/// `board_comment_reply`, entity: the root comment id. `body` at most 4000.
public struct BoardCommentReplyParams: ActionParams {
    public static let actionKind = ActionKind.boardCommentReply

    public let workbenchID: Int64
    public let body: String

    public init(workbenchID: Int64, body: String) {
        self.workbenchID = workbenchID
        self.body = body
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case body
    }
}

/// `board_target_create`, no entity. `text` at most 200, `intent` at most
/// 4000; `parentID` nil for a top-level target. `uploadIDs` names up to four
/// `workbench_upload` images for the target; nil (no images) leaves the key out.
public struct BoardTargetCreateParams: ActionParams {
    public static let actionKind = ActionKind.boardTargetCreate

    public let workbenchID: Int64
    public let parentID: Int64?
    public let text: String
    public let intent: String
    public let priority: WorkbenchTargetPriority
    public let uploadIDs: [String]?

    public init(
        workbenchID: Int64,
        parentID: Int64? = nil,
        text: String,
        intent: String,
        priority: WorkbenchTargetPriority,
        uploadIDs: [String]? = nil
    ) {
        self.workbenchID = workbenchID
        self.parentID = parentID
        self.text = text
        self.intent = intent
        self.priority = priority
        self.uploadIDs = uploadIDs
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case parentID = "parentId"
        case text, intent, priority
        case uploadIDs = "uploadIds"
    }
}

/// `session_start`, entity: the target id. `brief` replaces the Mac's
/// "Work on it" brief, honoured only from a device allowed to type.
/// `uploadIDs` names up to four `workbench_upload` images for the first
/// prompt, under the same rule; nil (no images) leaves the key out.
public struct SessionStartParams: ActionParams {
    public static let actionKind = ActionKind.sessionStart

    /// rawValues are wire format.
    public struct Mode: OpenWireValue {
        public let rawValue: String
        public init(rawValue: String) { self.rawValue = rawValue }

        /// Always a new session.
        public static let new = Self(rawValue: "new")
        /// Reuse the target's session when it has one, as Work on it does.
        public static let openExisting = Self(rawValue: "open_existing")
        public static let knownValues: [Self] = [.new, .openExisting]
    }

    public let workbenchID: Int64
    public let mode: Mode
    public let planFirst: Bool
    /// Bring the workbench window forward on the Mac.
    public let bringForward: Bool
    public let brief: String?
    public let uploadIDs: [String]?

    public init(
        workbenchID: Int64, mode: Mode, planFirst: Bool, bringForward: Bool, brief: String? = nil, uploadIDs: [String]? = nil
    ) {
        self.workbenchID = workbenchID
        self.mode = mode
        self.planFirst = planFirst
        self.bringForward = bringForward
        self.brief = brief
        self.uploadIDs = uploadIDs
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case mode, planFirst, bringForward, brief
        case uploadIDs = "uploadIds"
    }
}

/// `session_input`, entity: the session id. `text` at most 4000 with the images' paths (PROJ-16); it may be empty
/// when `uploadIDs` names the line's images (`workbench_upload`). No images: the key is left out.
public struct SessionInputParams: ActionParams {
    public static let actionKind = ActionKind.sessionInput

    public let text: String
    public let uploadIDs: [String]?

    public init(text: String, uploadIDs: [String]? = nil) {
        self.text = text
        self.uploadIDs = uploadIDs
    }

    enum CodingKeys: String, CodingKey {
        case text
        case uploadIDs = "uploadIds"
    }
}

/// `session_input_cancel`, entity: the original `session_input` action id.
public struct SessionInputCancelParams: ActionParams {
    public static let actionKind = ActionKind.sessionInputCancel
    public init() {}
}

/// `session_finish_request`, entity: the session id. The Mac sends its fixed
/// wrap-up line.
public struct SessionFinishRequestParams: ActionParams {
    public static let actionKind = ActionKind.sessionFinishRequest
    public init() {}
}

/// `session_stop`, entity: the session id.
public struct SessionStopParams: ActionParams {
    public static let actionKind = ActionKind.sessionStop
    public init() {}
}

/// `session_close`, entity: the session id. The hub cleans the session up and deletes it; the outcome is in the
/// applied echo's result (`SessionCloseResult`). `stop` is true when the confirmation the owner tapped said the
/// agent would be stopped: without it the hub refuses a session whose agent started since, stopping nothing.
public struct SessionCloseParams: ActionParams {
    public static let actionKind = ActionKind.sessionClose

    public let stop: Bool

    public init(stop: Bool) {
        self.stop = stop
    }
}

/// `session_report_request`, entity: the session id.
public struct SessionReportRequestParams: ActionParams {
    public static let actionKind = ActionKind.sessionReportRequest
    public init() {}
}

/// `permission_answer`, entity: the session id. Allow is for this one call.
public struct PermissionAnswerParams: ActionParams {
    public static let actionKind = ActionKind.permissionAnswer

    /// rawValues are wire format.
    public enum Behavior: String, Codable, Hashable, Sendable {
        case allow
        case deny
    }

    public let requestID: Int64
    public let behavior: Behavior

    public init(requestID: Int64, behavior: Behavior) {
        self.requestID = requestID
        self.behavior = behavior
    }

    enum CodingKeys: String, CodingKey {
        case requestID = "requestId"
        case behavior
    }
}

/// `session_interrupt`, entity: the session id. The Mac sends Esc while the session is Working.
public struct SessionInterruptParams: ActionParams {
    public static let actionKind = ActionKind.sessionInterrupt
    public init() {}
}

/// `session_chat_request`, entity: the session id. Idempotent: asks the Mac
/// to watch the session's chat (or one subagent's) for the next five minutes;
/// the phone repeats it while the screen is open.
public struct SessionChatRequestParams: ActionParams {
    public static let actionKind = ActionKind.sessionChatRequest

    public let sessionID: Int64
    /// nil for the main feed.
    public let subagentID: String?
    /// The subagent marker's tool_use id (the CLI's `--subagent` selector);
    /// sent with `subagentID` or not at all.
    public let toolUseID: String?
    /// The numbers of the phone's last finished chat open, sent once so the
    /// Mac's log holds them (additive; an older hub ignores the key).
    public let lastOpen: SessionChatOpenTiming?

    public init(sessionID: Int64, subagentID: String? = nil, toolUseID: String? = nil, lastOpen: SessionChatOpenTiming? = nil) {
        self.sessionID = sessionID
        self.subagentID = subagentID
        self.toolUseID = toolUseID
        self.lastOpen = lastOpen
    }

    enum CodingKeys: String, CodingKey {
        case sessionID = "sessionId"
        case subagentID = "subagentId"
        case toolUseID = "toolUseId"
        case lastOpen
    }
}

/// How one chat screen open went on the phone, in whole milliseconds (spec
/// 2026-12-08 Part 1): integers and one enum, no text. A nil number did not
/// happen (no record yet, the screen stayed open).
public struct SessionChatOpenTiming: Codable, Hashable, Sendable {
    /// Where the chat the screen drew came from.
    public enum Source: String, Codable, Hashable, Sendable {
        case replica
        case kept
    }

    /// Screen open to the first record (`chat` non-nil).
    public let tapToRecordMs: Int?
    /// Decoding that record.
    public let decodeMs: Int?
    /// Screen open to the first appearance of the newest bubble.
    public let firstFrameMs: Int?
    /// Screen open to its close, when it closed before the first frame.
    public let abandonedMs: Int?
    public let source: Source

    public init(
        tapToRecordMs: Int? = nil,
        decodeMs: Int? = nil,
        firstFrameMs: Int? = nil,
        abandonedMs: Int? = nil,
        source: Source
    ) {
        self.tapToRecordMs = tapToRecordMs
        self.decodeMs = decodeMs
        self.firstFrameMs = firstFrameMs
        self.abandonedMs = abandonedMs
        self.source = source
    }
}

/// `automation_run`, entity: the automation id. Runs a workbench automation
/// now (ask #692); the Mac refuses a recipe that is not on this workbench or
/// cannot run. `confirmed` is true only after the owner pressed Run in the
/// phone's "Run “X” on the Mac?": the Mac runs a `confirm: true` recipe only
/// with it (AUTO-06).
public struct AutomationRunParams: ActionParams {
    public static let actionKind = ActionKind.automationRun

    public let workbenchID: Int64
    public let confirmed: Bool

    public init(workbenchID: Int64, confirmed: Bool) {
        self.workbenchID = workbenchID
        self.confirmed = confirmed
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case confirmed
    }
}
