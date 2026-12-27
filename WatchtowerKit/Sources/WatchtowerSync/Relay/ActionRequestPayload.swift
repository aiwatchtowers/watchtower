import Foundation

/// Commands mobile can enqueue; the desktop applies them through its
/// existing Queries. Closed set — rawValues are wire format, never rename.
public enum ActionKind: String, Codable, CaseIterable {
    case targetDone = "target_done"
    case targetSnooze = "target_snooze"
    case inboxResolve = "inbox_resolve"
    case inboxDismiss = "inbox_dismiss"
    case inboxSnooze = "inbox_snooze"
    case taskCreate = "task_create"
    case trackRead = "track_read"
    case situationDone = "situation_done"
    case situationDismiss = "situation_dismiss"
    case situationSnooze = "situation_snooze"
    case situationKeepOpen = "situation_keep_open"
    case dayPlanItemDone = "day_plan_item_done"
    case dayPlanItemSkip = "day_plan_item_skip"
    case digestRead = "digest_read"
    case streamDigestRead = "stream_digest_read"
    /// Link check (mobile POC spec §5.2): params `{nonce}`, hub-only,
    /// idempotent; `applied` carries `result = {nonce, hub_id}`.
    case probe
    // Workbench Remote (spec §5.2). The typed params live in WatchtowerKit
    // (`ActionParams`); `entity_id` per kind is in the spec table.
    /// Entity: ask id. Idempotent (guarded `WHERE status='open'`).
    case askAnswer = "ask_answer"
    /// Entity: target id. Idempotent.
    case boardTargetStatus = "board_target_status"
    /// Entity: target id. Idempotent.
    case boardTargetPriority = "board_target_priority"
    /// Entity: target id. Not idempotent.
    case boardCommentAdd = "board_comment_add"
    /// Entity: root comment id. Not idempotent.
    case boardCommentReply = "board_comment_reply"
    /// No entity. Not idempotent.
    case boardTargetCreate = "board_target_create"
    /// Entity: target id. Not idempotent.
    case sessionStart = "session_start"
    /// Entity: session id. Not idempotent.
    case sessionInput = "session_input"
    /// Entity: the original `session_input` action id. Idempotent.
    case sessionInputCancel = "session_input_cancel"
    /// Entity: session id. Not idempotent.
    case sessionFinishRequest = "session_finish_request"
    /// Entity: session id. Idempotent.
    case sessionStop = "session_stop"
    /// Entity: session id. Idempotent.
    case sessionReportRequest = "session_report_request"
    /// Entity: session id; params carry the request id. Allow once or deny; needs the permissions grant.
    case permissionAnswer = "permission_answer"
    /// Entity: session id. Sends Esc to a Working session; needs the typing grant.
    case sessionInterrupt = "session_interrupt"
    /// Entity: session id; params `session_id`, optional `subagent_id`. Idempotent: asks the Mac to watch the chat.
    case sessionChatRequest = "session_chat_request"
    /// Entity: automation id; params `workbench_id`. Not idempotent: runs a workbench automation now, under the
    /// start-sessions grant (ask #692).
    case automationRun = "automation_run"
    /// Entity: session id. Not idempotent: the hub runs the session cleanup and deletes the row, or keeps it and says
    /// why in `result` (`outcome`, `summary`, `kept`); a replay after a hub restart answers `outcome_unknown`. Needs
    /// the typing grant, as `session_stop` does.
    case sessionClose = "session_close"
    // AI chat on the phone (iPhone chat spec §4.5). The typed params live in WatchtowerKit (`Chat*Params`).
    /// No entity; params `client_key`, optional `project_id`, `routing`. Idempotent per `client_key`.
    case chatNew = "chat_new"
    /// No entity; params `conversation_id`, `mode`, `text`, `attachment_ids`, optional `message_id`, `routing`.
    /// Not idempotent: starts a turn.
    case chatTurn = "chat_turn"
    /// No entity; params `conversation_id`, `turn_id`. Stops the turn.
    case chatCancel = "chat_cancel"
    /// No entity; params `conversation_id`, `purpose` (`open` | `prefetch`). Idempotent: asks the hub to publish the feed.
    case chatFeedRequest = "chat_feed_request"
    /// No entity; params `conversation_id`, `before_message_id`. Idempotent: publishes one `chat_page`.
    case chatPage = "chat_page"
    /// No entity; params `query`. Idempotent: publishes a `chat_search` result.
    case chatSearch = "chat_search"
    /// No entity; params `conversation_id`, `message_id`. Idempotent: marks the conversation read.
    case chatRead = "chat_read"
    /// No entity; params `message_id`. Idempotent: selects a branch.
    case chatBranchSelect = "chat_branch_select"
    /// No entity; params `conversation_id`, `op`, optional `title`. Pin, unpin, rename or delete.
    case chatManage = "chat_manage"
    /// No entity; params `action_id`, `decision`, `args_sha256`; needs the permissions grant too.
    case chatActionAnswer = "chat_action_answer"
    /// No entity; params `query`, `kinds`. Idempotent: the `@` picker's hits come back in the applied echo's
    /// result (`hits`).
    case chatEntitySearch = "chat_entity_search"
    /// No entity; no params. Idempotent: the `/` picker's skills come back in the applied echo's result (`skills`).
    case chatSkillsList = "chat_skills_list"
    /// The phone Inbox (mobile Inbox spec §6). No entity; params are the generated `inbox.act` request
    /// (`request_id`, `target`, `verb`, `params`). Idempotent or not by verb (`inbox_act_idempotency` in the hub
    /// contract fixture); approve, approve_all, retry and dismiss of an approval, `make_task` and a target press
    /// need the permissions grant, a Reply press and `reply_propose` need typing.
    case inboxAct = "inbox_act"
    /// No entity; params `command` (a Watchman tower command the hub lists) and `params` (its generated request).
    /// `watchman.settings_set` and `watchman.merged` need the permissions grant; the applied echo has no result.
    case watchmanAct = "watchman_act"
    /// No entity; params `command` (a notification settings tower command the hub lists:
    /// `notifications.set_route`, `notifications.set_category`, `notifications.set_settings`) and `params` (its
    /// generated request). Every listed command needs the permissions grant and sets only the phone's routes and the
    /// global rules; the applied echo has no result, the `notification_settings` slice follows.
    case notificationsAct = "notifications_act"
    // The Inbox Tune chat and, but for `tune_start`, the Watchman chat over the relay: each turn runs on the Mac
    // as the Mac's own Tune panel runs it. Every kind needs the `chat` grant; the typed params live in the phone app.
    /// No entity; params `folder_id`, `new`, `client_key`. The newest Tune chat, or a new one in that folder; a
    /// repeated `client_key` answers the first id.
    case tuneStart = "tune_start"
    /// No entity; params `conversation_id`, `text`, `client_key`, optional `attachment_ids`, `mode` (`send` |
    /// `edit` | `regenerate`, a Watchman goal chat's) and `message_id` (the edited message or the regenerated reply).
    /// Not idempotent: starts a turn; a resend with the same `client_key` is answered with the first turn (`already`).
    case tuneTurn = "tune_turn"
    /// No entity; params `conversation_id`, `turn_id`. Stops a reply this phone started (a Mac reply is stopped there).
    case tuneCancel = "tune_cancel"
    /// No entity; params `conversation_id`, `purpose` (`open` | `prefetch`). Idempotent: publishes the `tune_feed`.
    case tuneFeedRequest = "tune_feed_request"
    /// No entity; params `conversation_id`, `message_id`. Idempotent: a Watchman goal chat shows that message's branch.
    case tuneBranchSelect = "tune_branch_select"
    // Watchman mode: a session handed to Watchman from the phone. `revision` and `target_id` are the ones the sheet was
    // filled from (`watchman_session`); a conflict names its cause in `result.code`.
    /// Entity: the session; params `target_id` (0 = none), `goal`, `criteria`, `revision`, optional `auto_merge`. Not
    /// idempotent. Needs the `permissions` grant.
    case watchmanHandOver = "watchman_hand_over"
    /// Entity: the session; no params. Idempotent, needs no grant. `result.taken_at` names this Take back in its undo;
    /// without it there is nothing to undo.
    case watchmanTakeBack = "watchman_take_back"
    /// Entity: the session; params `taken_at`, the Take back's own as it came. Puts back what that Take back removed a
    /// moment ago; a newer one is `stale`. Needs the `permissions` grant.
    case watchmanUndoTakeBack = "watchman_undo_take_back"
    /// Entity: the target; params `goal`, `criteria`, `revision`. Not idempotent. Needs the `typing` grant.
    case watchmanGoalSet = "watchman_goal_set"
    /// Entity: the session; params `target_id`, `goal`, `criteria`, `revision`, optional `auto_merge`. The goal of a
    /// session Watchman has; one taken back is `taken_back`, never handed over again. Its own kind, so a tower that does
    /// not know it refuses it instead of reading a hand-over. Not idempotent. Needs the `permissions` grant.
    case watchmanGoalEdit = "watchman_goal_edit"
    /// Entity: the session; params `instruction` ("" = none). Writes the session's instruction and nothing of its goal;
    /// a session without its own hand-over is `taken_back`. Needs the `permissions` grant.
    case watchmanInstructionEdit = "watchman_instruction_edit"
    /// Entity: the session; no params. Writes nothing, needs no grant. The echo's result is the draft: `target_id` (what
    /// it was drafted for, 0 = the session alone), `goal`, `criteria`. May come late (`held` first).
    case watchmanGoalDraft = "watchman_goal_draft"
    /// Entity: the session; params `target_id` (as the slice gave it). The target's Watchman chat in
    /// `result.conversation_id`; its turns, Stop and feed are the `tune_*` kinds. Needs the `chat` grant.
    case watchmanChatStart = "watchman_chat_start"
    /// Entity: the Watchman item a decision line tells of (`WatchmanSession.Decision.itemID`); params `verdict` ("ok" or
    /// "corrected") and `text` (the correction). The first judgement wins, the Mac's or the phone's: the same one again
    /// is applied, another is `judged`, an item that is no twin decision `not_judgeable`. Needs the `permissions` grant.
    case watchmanFeedback = "watchman_feedback"
    /// Entity: the target, or none; params: the workbench, the task's text and images, and the goal. Starts a new
    /// session and hands it to Watchman. A late kind: `held` with `result.session_id` once the session runs, then
    /// `applied`; a `failed` with a `session_id` means the session runs. Needs the start grants (as
    /// `sessionStart`) and `permissions`.
    case watchmanStart = "watchman_start"
    /// Entity: the target, or none; params: the workbench and the task's text. Writes nothing. The echo's result is the
    /// goal and criteria for `watchmanStart`'s form, stored or drafted. May come late (`held` first).
    case watchmanStartDraft = "watchman_start_draft"
    /// No entity; params: `period` (`hour`, `day`, `week` or `year`). Asks the hub to publish the Mac's load and that
    /// period's chart for 2 minutes from `created_at`: repeat it every minute while the screen shows them. Needs no
    /// grant. `failed` with `not_supported` while the owner's switch is off.
    case macLoadRequest = "mac_load_request"
}

/// Wire status of one action record (spec §5.2). Only the Mac moves a record
/// out of `pending`.
public enum ActionStatus: String, Codable, CaseIterable {
    case pending
    /// The hub dequeued the record and started work (written before any work
    /// for the kinds whose rows show a "Tower picked it up" or "Starting" stage).
    case received
    /// The hub holds the request (for example, waiting for the owner).
    case held
    case applied
    case failed
    case expired
    case cancelled

    /// A status this build does not know decodes as `pending`, so an echo
    /// from a newer Mac never fails the whole record.
    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: raw) ?? .pending
    }
}

public struct ActionRequestPayload: Codable, Equatable {
    public let id: String
    public let kind: ActionKind
    public let entityID: String?
    public let params: [String: JSONValue]
    public let createdAt: Date
    public var status: ActionStatus
    public var errorMessage: String?
    /// The linked phone that created the request (spec §5.2 rule 4). nil
    /// encodes to an absent key, like every optional below.
    public let deviceID: String?
    /// The hub the phone addressed (multi-hub spec §3.5); nil encodes to an
    /// absent key and is not checked.
    public let hubID: String?
    /// Closed code the Mac writes on a failure, hold or expiry. A code this
    /// build does not know decodes as nil (the echo still decodes).
    public var reason: ActionReason?
    /// Object the Mac writes on `applied` (for `probe`: `{nonce, hub_id}`).
    /// Its keys are verbatim: the coder's key strategy never rewrites
    /// dictionary keys.
    public var result: [String: JSONValue]?
    /// The phone's order number for this action (relay client Phase 1), sealed inside the payload. nil is the
    /// legacy unordered path and encodes to an absent key, so a legacy record's bytes are unchanged.
    public var actionSeq: UInt64?

    /// The legacy record name; an ordered action is named by `orderedRecordName(deviceID:actionSeq:)`.
    public var recordName: String { "action-\(id)" }

    /// The plain name of an ordered action, `a-<DEVICE_ID>-<action_seq>`, with the canonical uppercase
    /// `uuidString` — the name the Go hub reads and echoes under.
    public static func orderedRecordName(deviceID: UUID, actionSeq: UInt64) -> String {
        "a-\(deviceID.uuidString)-\(actionSeq)"
    }

    // Explicit CodingKeys are required because:
    // - convertToSnakeCase encodes "entityID" as "entity_id" correctly.
    // - convertFromSnakeCase maps "entity_id" -> "entityId" (lowercase d),
    //   not "entityID", so the CodingKey stringValue must be "entityId" to match.
    enum CodingKeys: String, CodingKey {
        case id
        case kind
        case entityID = "entityId"
        case params
        case createdAt
        case status
        case errorMessage
        case deviceID = "deviceId"
        case hubID = "hubId"
        case reason
        case result
        case actionSeq
    }

    public init(
        id: String,
        kind: ActionKind,
        entityID: String?,
        params: [String: JSONValue] = [:],
        createdAt: Date,
        deviceID: String? = nil,
        hubID: String? = nil
    ) {
        self.id = id
        self.kind = kind
        self.entityID = entityID
        self.params = params
        self.createdAt = createdAt
        self.status = .pending
        self.errorMessage = nil
        self.deviceID = deviceID
        self.hubID = hubID
        self.reason = nil
        self.result = nil
        self.actionSeq = nil
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        id = try container.decode(String.self, forKey: .id)
        kind = try container.decode(ActionKind.self, forKey: .kind)
        entityID = try container.decodeIfPresent(String.self, forKey: .entityID)
        params = try container.decode([String: JSONValue].self, forKey: .params)
        createdAt = try container.decode(Date.self, forKey: .createdAt)
        status = try container.decode(ActionStatus.self, forKey: .status)
        errorMessage = try container.decodeIfPresent(String.self, forKey: .errorMessage)
        deviceID = try container.decodeIfPresent(String.self, forKey: .deviceID)
        hubID = try container.decodeIfPresent(String.self, forKey: .hubID)
        reason = try container.decodeIfPresent(String.self, forKey: .reason).flatMap(ActionReason.init(rawValue:))
        result = try container.decodeIfPresent([String: JSONValue].self, forKey: .result)
        actionSeq = try container.decodeIfPresent(UInt64.self, forKey: .actionSeq)
    }
}
