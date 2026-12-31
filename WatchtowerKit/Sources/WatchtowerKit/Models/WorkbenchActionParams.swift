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
/// `early` asks the tower to answer before the agent runs (#4097): the
/// session record then says `starting`. The phone sends true; nil leaves
/// the key out and the tower answers after the launch.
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
    public var early: Bool? // swiftlint:disable:this discouraged_optional_boolean

    public init(
        workbenchID: Int64,
        mode: Mode,
        planFirst: Bool,
        bringForward: Bool,
        brief: String? = nil,
        uploadIDs: [String]? = nil,
        early: Bool? = nil // swiftlint:disable:this discouraged_optional_boolean
    ) {
        self.workbenchID = workbenchID
        self.mode = mode
        self.planFirst = planFirst
        self.bringForward = bringForward
        self.brief = brief
        self.uploadIDs = uploadIDs
        self.early = early
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case mode, planFirst, bringForward, brief, early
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
    public var tapToRecordMs: Int?
    /// Decoding that record.
    public var decodeMs: Int?
    /// Screen open to the first appearance of the newest bubble.
    public var firstFrameMs: Int?
    /// Screen open to its close, when it closed before the first frame.
    public var abandonedMs: Int?
    public var source: Source
    // The fields below say where the open's time went (board #3119); each is additive and optional, an older hub
    // ignores them, an older phone never sends them.
    /// The app process's age at the tap: a small one is an open right after a launch (a relaunch, or the open
    /// launched the app). iOS may start ("prewarm") the process long before the user opens the app, so read it beside
    /// `launchAgeMs`.
    public var processAgeMs: Int?
    /// Time from this process's first return to the foreground (the launch the user saw) to the tap.
    public var launchAgeMs: Int?
    /// The numbers were measured by an earlier app process than the one that sends them: that process died before
    /// its next request (they waited in the replica). Absent from an older phone and from a same-process send.
    public var carriedOver: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// Requests for this chat the phone did not queue between the screen's open and its first frame (or close),
    /// because one it queued earlier still waited in the outbox (nil: none).
    public var requestsSkipped: Int?
    /// The app's return to the foreground in effect at the tap, when it came at most a minute before: the time from
    /// it to the tap.
    public var sinceActiveMs: Int?
    /// That return's read of every zone ("wake: all zones read"), when it ended before the open was recorded; how
    /// the read stood is `wakeRead`.
    public var wakeMs: Int?
    /// How that return's read of every zone stood when the open was recorded.
    public var wakeRead: WakeRead?
    /// What that return's socket check found (hosted relay only; nil while it ran or with no socket).
    public var wakeSocket: WakeSocket?

    /// The read of every zone on the app's return.
    public enum WakeRead: String, Codable, Hashable, Sendable {
        /// It ended: `wakeMs` says how long it took.
        case done
        /// Still running when the open's first frame came (or the open closed).
        case running
        /// It failed: the reads went no further.
        case failed
        /// None ran: the last sync was recent, only the socket was checked.
        case skippedRecent = "skipped_recent"
        /// It ended without reading every zone: the transport held a read (a CloudKit throttle or no engine, a relay
        /// resync on hold). No `wakeMs`.
        case held
        /// The app left before it ended.
        case left
    }

    /// The socket check of the app's return (live link R6).
    public enum WakeSocket: String, Codable, Hashable, Sendable {
        /// The socket answered the ping and was kept.
        case pong
        /// No pong in time: the socket was retired and a second one dialled.
        case retired
        /// No pong in time, the socket already being replaced: the reconnect loop was told to dial now.
        case replaced
        /// No live socket: the reconnect loop was told to dial now.
        case noSocket = "no_socket"
    }

    public init(
        tapToRecordMs: Int? = nil,
        decodeMs: Int? = nil,
        firstFrameMs: Int? = nil,
        abandonedMs: Int? = nil,
        source: Source,
        processAgeMs: Int? = nil,
        launchAgeMs: Int? = nil,
        carriedOver: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        requestsSkipped: Int? = nil,
        sinceActiveMs: Int? = nil,
        wakeMs: Int? = nil,
        wakeRead: WakeRead? = nil,
        wakeSocket: WakeSocket? = nil
    ) {
        self.tapToRecordMs = tapToRecordMs
        self.decodeMs = decodeMs
        self.firstFrameMs = firstFrameMs
        self.abandonedMs = abandonedMs
        self.source = source
        self.processAgeMs = processAgeMs
        self.launchAgeMs = launchAgeMs
        self.carriedOver = carriedOver
        self.requestsSkipped = requestsSkipped
        self.sinceActiveMs = sinceActiveMs
        self.wakeMs = wakeMs
        self.wakeRead = wakeRead
        self.wakeSocket = wakeSocket
    }

    /// The same numbers, marked as carried over by a later process.
    public func carriedOverByLaterProcess() -> Self {
        var carried = self
        carried.carriedOver = true
        return carried
    }
}

/// `automation_run`, entity: the automation id. Runs a workbench automation
/// now (ask #692); the Mac refuses a recipe that is not on this workbench or
/// cannot run. `confirmed` is true only after the owner pressed Run in the
/// phone's "Run “X” on the Mac?": the Mac runs a `confirm: true` recipe only
/// with it (AUTO-06). `input`: the start form's values (#2683), omitted for a
/// recipe without a form; the sheet is then the confirmation.
public struct AutomationRunParams: ActionParams {
    public static let actionKind = ActionKind.automationRun

    public let workbenchID: Int64
    public let confirmed: Bool
    public let input: [String: JSONValue]?

    public init(workbenchID: Int64, confirmed: Bool, input: [String: JSONValue]? = nil) {
        self.workbenchID = workbenchID
        self.confirmed = confirmed
        self.input = input
    }

    enum CodingKeys: String, CodingKey {
        case workbenchID = "workbenchId"
        case confirmed
        case input
    }
}
