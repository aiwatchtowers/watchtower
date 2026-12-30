import Foundation

/// A Needs approval card's decision row (mobile Inbox spec §4.3, mockup §3).
/// Approve pins the SHA-256 of the arguments drawn, so a proposal changed
/// meanwhile is refused `args_changed` and redrawn. On the phone Approve,
/// Retry and Dismiss need the `permissions` grant ("Approve on the Mac"
/// without it), and Edit… and Open Draft stay on the Mac.
public struct InboxApprovalModel: Equatable, Sendable {
    /// What an Inbox target button's proposal draws in place of the decision
    /// row (the Mac's `AgentActionCardView.targetRow`): stuck, or failed on a
    /// row that is not itself failed, offers Try again; creating shows
    /// progress only; anything else keeps the decision row.
    public enum TargetRow: Equatable, Sendable {
        case stuck, inFlight, decision
    }

    public let cardID: String
    /// What an `approval` act names: the proposal's own card `a<id>` (the
    /// tower decides only `a<id>`, `inboxfeed` `KindAction`). A recipe's
    /// artifact carrying the proposal (`o<id>`) names it by the id Go picked
    /// (`Approval.actionID`), never by a row of its document. nil when an
    /// older tower sent none: nothing can be decided here, so no decision is
    /// offered (`canApprove`, `canReject`, `canRetry` are false).
    public let target: String?
    public let approval: Approval?
    public let canApprove: Bool
    /// Why Approve is not offered on the phone: "Approve on the Mac" without
    /// the grant, "Open Draft — on your Mac" for a save_automation.
    public let approveNote: String?
    public let canReject: Bool
    /// Retry of a failed row; never on a superseded one (the CLI refuses it), nor on a no-retry tool's.
    public let canRetry: Bool
    public let canEdit: Bool
    /// "Edit on your Mac" on the phone for a proposal the Mac's Edit… changes.
    public let editNote: String?
    public let targetRow: TargetRow

    public init(card: Card, platform: Platform, grants: Grants, now: Date = Date()) {
        cardID = card.id
        target = Self.target(of: card)
        approval = card.approval
        let status = card.approval?.status ?? ""
        let pending = status == "pending"
        let failed = status == "failed"
        let mayDecide = platform == .mac || grants.permissions
        let draftOnMac = platform == .phone && card.approval?.tool == "save_automation"
        let decidable = target != nil
        canApprove = pending && mayDecide && !draftOnMac && decidable
        if !pending || platform == .mac {
            approveNote = nil
        } else if draftOnMac {
            approveNote = TowerText.openDraftOnYourMac
        } else {
            approveNote = grants.permissions ? nil : TowerText.approveOnTheMac
        }
        // A failed row that waits on a Retry closes with Reject too (board #1237, Go `Registry.Reject`); Reject
        // needs no grant.
        let tool = card.approval?.tool ?? ""
        let sessionApplied = card.approval.map(Self.isSessionApplied) ?? false
        let failureRejectable = failed && !Self.noRetryTools.contains(tool) && !sessionApplied
        canReject = (pending || failureRejectable) && decidable
        canRetry = failed && mayDecide && card.approval?.superseded != true && decidable
            && !Self.noRetryTools.contains(card.approval?.tool ?? "")
        let editable = card.approval?.editOnMac == true && pending
        canEdit = editable && platform == .mac
        editNote = editable && platform == .phone ? TowerText.editOnYourMac : nil
        targetRow = Self.targetRow(card.approval, status: status, now: now)
    }

    /// Go `Tool.NoRetry` (`internal/tools/testdata/no_retry_tools.json`; ChatWire's `ChatAgentAction.noRetryTools`):
    /// a failed row of these tools offers no Retry and the tower refuses one; it offers Dismiss with "Ask Tune to
    /// propose it again." (propose_inbox_route, FOLDER-02). builtin_tool_call (a chat's built-in call, #2595) is
    /// never re-run either: the chat that held it is gone.
    /// The Watchman chat's five (`internal/watchmangoal`) are proposed again in that chat; the goal chat's session
    /// writes (`internal/orchestrator`) are asked again in that chat. The project console's ten tools are retired (#3058,
    /// Go `tools.RetiredTools`): nothing can call them, and they stay here so an old failed row shows Dismiss, not a
    /// Retry the tower refuses.
    public static let noRetryTools: Set<String> = [
        "add_hard_limit", "answer_ask", "artifact_edit", "builtin_tool_call", "close_session", "hand_over",
        "message_session", "move_target", "propose_inbox_route", "restart_session", "set_board_columns", "set_goal", "set_instructions",
        "set_project_goal", "set_watchman_setting", "start_project_session", "stop_session", "take_back", "undo",
        "watchman_agent_line", "watchman_channel_post", "watchman_criterion_tasks", "watchman_decision_record", "watchman_goal_set",
        "watchman_instruction_set"
    ]

    /// Go `Tool.AppliedBySession` (`internal/tools/testdata/session_applied_tools.json`; ChatWire's
    /// `ChatAgentAction.sessionAppliedTools`): a failed call is its session's or Dismiss's, never Reject's.
    public static let sessionAppliedTools: Set<String> = [InboxListEntry.connectorCallFloor, "builtin_tool_call"]

    /// The approval is session-applied: its tool is in `sessionAppliedTools` (Go's list, the stored names) or it is a
    /// connector call by class or registry name (`InboxListEntry.isConnectorCall`), whatever the tool is named.
    static func isSessionApplied(_ approval: Approval) -> Bool {
        sessionAppliedTools.contains(approval.tool) || InboxListEntry.isConnectorCall(approval)
    }

    /// `target` of `card`: a native card's own id, else `a<Approval.actionID>`.
    public static func target(of card: Card) -> String? {
        guard card.cardKind != .approvalNative else { return card.id }
        return card.approval?.actionID.flatMap { $0 > 0 ? "a\($0)" : nil }
    }

    /// Approve, pinned to the arguments drawn; nil without a `target`.
    public func approve(requestID: String) -> ActRequest? {
        request(.approve, requestID: requestID)
    }

    /// An approval verb, pinned to the arguments drawn; nil when no proposal
    /// is named (`target`), since the tower would refuse it. `always`: an
    /// approve with the built-in call card's Allow always rule (#2595).
    public func request(_ verb: ApprovalVerb, requestID: String, always: Bool = false) -> ActRequest? {
        target.map { target in
            ActRequest(
                requestID: requestID,
                target: target,
                verb: .approval,
                params: ActParams(approvalVerb: verb, argsSHA256: approval?.argsSHA256, always: always ? true : nil)
            )
        }
    }

    /// A creating target past `target_until` reads as stuck by the client's
    /// clock (no write wakes a watch then).
    static func targetRow(_ approval: Approval?, status: String, now: Date) -> TargetRow {
        switch approval?.target ?? "" {
        case "stuck":
            return .stuck
        case "failed":
            return status == "failed" ? .decision : .stuck
        case "creating":
            let until = InboxTime.parse(approval?.targetUntil ?? "")
            return until.map { now >= $0 } == true ? .stuck : .inFlight
        default:
            return .decision
        }
    }
}
