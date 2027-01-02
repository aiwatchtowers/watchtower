import CryptoKit
import Foundation

/// One agent action — a write-tool proposal the assistant made — as both devices' approval card reads it (ask #1409).
/// Go owns every status transition (`watchtower actions …` on the Mac, the hub's `chat_action_answer` on the phone);
/// the card only reads. The Mac builds it from the whole `agent_actions` row (`WatchtowerCore`'s `init(row:)`,
/// mirroring `internal/db/agent_actions.go`); the phone, and a Mac card whose row is not loaded yet, from the
/// `approval` part payload (`init(payload:)`).
public struct ChatAgentAction: Identifiable, Equatable, Sendable {
    public let id: Int64
    public let tool: String
    /// The tool's neutral class from the harness registry ("connector_call"), as the payload carried it; nil on a
    /// row-built action and from an engine that sent none (`ConnectorCallProposal.isConnectorCall` then reads the
    /// tool name).
    public let toolClass: String?
    public let external: Bool
    /// Two different texts, told apart by `argsStored`: on a row-built action (the Mac's `agent_actions` row) the
    /// stored `args_json` bytes, which the approve digest is over; on a payload-built one the payload's
    /// `args_display` — indented, clipped past 4000 characters — which is for display only and is never hashed.
    public let argsJSON: String
    /// True when `argsJSON` holds the stored bytes (a row); false when it holds display text (a payload).
    public let argsStored: Bool
    /// The digest the payload carries (Go `tools.ArgsSHA256` over the stored bytes). "" on a row-built action:
    /// `approveDigest` hashes the stored `argsJSON` instead, so no row fetch hashes up to 4 MiB.
    public let argsSHA256: String
    /// False: `args_display` was clipped (or the daemon did not say); editors and the Confluence diff are off.
    public let argsComplete: Bool
    public let reason: String
    public let surface: String
    public let conversationID: Int64
    public let contextType: String
    public let contextID: String
    public let turnID: String
    public let status: String
    public let trustAtCreate: String
    public let resultJSON: String
    public let error: String
    public let createdAt: String
    public let decidedAt: String
    public let appliedAt: String
    /// When the owner dismissed a session call whose outcome is unknown
    /// (`ConnectorCallProposal.awaitsDismissal`); "" = not dismissed.
    public let dismissedAt: String
    /// The server's word (`ChatApprovalPayload.interrupted`): an artifact edit left unfinished too long. Only the feed
    /// carries it, never a row; `isInterrupted` is what a card reads.
    public let interrupted: Bool
    /// What became of a line to an agent; "" for every other action. It is no column of the row: the server sends it
    /// (`ChatApprovalPayload.stateText`), or the Mac's goal chat reads the line's own row (`AgentLineState`).
    /// `lineState` and `lineKind` are what a card reads.
    public let stateText: String
    public let stateKind: String

    /// What a line's card draws: its icon and tone. Raw values: Go `chatengine.lineRow.kind`.
    public enum LineKind: String, Sendable { case waiting, done, failed }

    public init(
        id: Int64,
        tool: String,
        toolClass: String? = nil,
        external: Bool = false,
        argsJSON: String = "",
        argsStored: Bool = true,
        argsSHA256: String = "",
        argsComplete: Bool = true,
        reason: String = "",
        surface: String = "",
        conversationID: Int64 = 0,
        contextType: String = "",
        contextID: String = "",
        turnID: String = "",
        status: String = "pending",
        trustAtCreate: String = "ask",
        resultJSON: String = "",
        error: String = "",
        createdAt: String = "",
        decidedAt: String = "",
        appliedAt: String = "",
        dismissedAt: String = "",
        interrupted: Bool = false,
        stateText: String = "",
        stateKind: String = ""
    ) {
        self.id = id
        self.tool = tool
        self.toolClass = toolClass
        self.external = external
        self.argsJSON = argsJSON
        self.argsStored = argsStored
        self.argsSHA256 = argsSHA256
        self.argsComplete = argsComplete
        self.reason = reason
        self.surface = surface
        self.conversationID = conversationID
        self.contextType = contextType
        self.contextID = contextID
        self.turnID = turnID
        self.status = status
        self.trustAtCreate = trustAtCreate
        self.resultJSON = resultJSON
        self.error = error
        self.createdAt = createdAt
        self.decidedAt = decidedAt
        self.appliedAt = appliedAt
        self.dismissedAt = dismissedAt
        self.interrupted = interrupted
        self.stateText = stateText
        self.stateKind = stateKind
    }

    /// The phone, and a Mac card whose row is not loaded yet: what the payload carries. The row columns it does not
    /// carry (surface, context, trust, times) stay at their defaults; the result keeps only the card's keys.
    public init(payload: ChatApprovalPayload) {
        self.init(
            id: payload.id,
            tool: payload.tool,
            toolClass: payload.toolClass,
            external: payload.external,
            argsJSON: payload.argsDisplay,
            argsStored: false,
            argsSHA256: payload.argsSHA256,
            argsComplete: payload.argsComplete,
            reason: payload.reason ?? "",
            surface: payload.surface,
            turnID: payload.turnID,
            status: payload.status,
            resultJSON: Self.json(payload.result),
            error: payload.error,
            dismissedAt: payload.dismissedAt,
            interrupted: payload.interrupted,
            stateText: payload.stateText,
            stateKind: payload.stateKind
        )
    }

    /// A row this device read itself, with what only the feed knows about it (`interrupted`). The rest stays the row's:
    /// a line's state too, once the device read one (`withLine`), since the payload's is as old as the last feed event.
    public func withServerFlags(of payload: ChatApprovalPayload) -> Self {
        let own = !stateText.isEmpty
        return with(interrupted: payload.interrupted, stateText: own ? stateText : payload.stateText,
                    stateKind: own ? stateKind : payload.stateKind)
    }

    /// The same line to an agent with what became of it, for a device that reads the line's row itself.
    public func withLine(text: String, kind: LineKind) -> Self {
        with(interrupted: interrupted, stateText: text, stateKind: kind.rawValue)
    }

    private func with(interrupted: Bool, stateText: String, stateKind: String) -> Self {
        guard interrupted != self.interrupted || stateText != self.stateText || stateKind != self.stateKind else { return self }
        return Self(
            id: id, tool: tool, toolClass: toolClass, external: external, argsJSON: argsJSON, argsStored: argsStored,
            argsSHA256: argsSHA256, argsComplete: argsComplete, reason: reason, surface: surface,
            conversationID: conversationID, contextType: contextType, contextID: contextID, turnID: turnID, status: status,
            trustAtCreate: trustAtCreate, resultJSON: resultJSON, error: error, createdAt: createdAt, decidedAt: decidedAt,
            appliedAt: appliedAt, dismissedAt: dismissedAt, interrupted: interrupted, stateText: stateText,
            stateKind: stateKind
        )
    }

    /// What a card of a line to an agent shows in place of "Done": the line was queued, and this is what became of it.
    /// Nil for every other tool and status, and when nothing is known of the line.
    public var lineState: String? {
        tool == Self.agentLineTool && status == "applied" && !stateText.isEmpty ? stateText : nil
    }

    /// The kind of `lineState`; nil without one.
    public var lineKind: LineKind? { lineState == nil ? nil : LineKind(rawValue: stateKind) }

    /// The goal chat's line to an agent (Go `chatengine.agentLineTool`).
    public static let agentLineTool = "watchman_agent_line"

    /// The digest an approve pins (AGENT-07): the payload's `argsSHA256` when it carries one, else the hash of the
    /// stored `argsJSON` of a row-built action. Nil for a payload without a digest: its `argsJSON` is display text,
    /// so there is nothing the owner can be shown to have seen, and the card offers no Approve.
    public var approveDigest: String? {
        if !argsSHA256.isEmpty { return argsSHA256 }
        return argsStored ? Self.digest(of: argsJSON) : nil
    }

    /// Hex sha256 of a stored args text's UTF-8 bytes — Go `tools.ArgsSHA256`.
    public static func digest(of argsJSON: String) -> String {
        SHA256.hash(data: Data(argsJSON.utf8)).map { String(format: "%02x", $0) }.joined()
    }

    /// The args reached this device clipped and cannot be read: a state of its own ("too long to show in full
    /// here"), not an unreadable proposal. Args marked incomplete that still parse (a daemon one version behind
    /// does not say) are read as usual.
    public var argsClipped: Bool {
        guard !argsComplete, let data = argsJSON.data(using: .utf8) else { return false }
        return (try? JSONSerialization.jsonObject(with: data)) == nil
    }

    public var isPending: Bool { status == "pending" }
    public var isTerminal: Bool { status == "applied" || status == "rejected" }
    /// `Registry.Apply`'s claim: the tool is running right now, in some other
    /// process. Nothing on the card may act on the row while it holds.
    public var isExecuting: Bool { status == "executing" && !interrupted }
    /// Nobody finishes it and its end is not known: it may have changed the artifact or not. A row that ended since is
    /// not interrupted, whatever an older page said.
    public var isInterrupted: Bool { interrupted && (status == "approved" || status == "executing") }
    /// `Registry.Apply` accepts `approved` as well as `failed`, so an approve
    /// whose CLI process died before the claim is retriable, not a dead end —
    /// except a session-applied call, which Apply refuses outright (only the
    /// chat session that proposed it runs it). A failed row of a no-retry tool (`noRetryTools`) is never re-run,
    /// nor a dismissed failed row: it is settled (Go `TransitionAgentAction` never moves one), e.g. a chat proposal a
    /// workbench merge closed (`db.SettleAgentActionsTx`).
    public var canRetry: Bool {
        guard !isSessionApplied, !isInterrupted else { return false }
        return status == "approved"
            || (status == "failed" && dismissedAt.isEmpty && !Self.noRetryTools.contains(tool))
    }

    /// A failed row that waits on the owner's Retry — not dismissed, not a no-retry tool's, not a session call's — is
    /// also closed by Reject (board #1237, Go `Registry.Reject`: failed → rejected, its error kept), so a failure the
    /// owner will not retry leaves the Inbox.
    public var canRejectFailure: Bool {
        status == "failed" && dismissedAt.isEmpty && !Self.noRetryTools.contains(tool) && !isSessionApplied
    }

    /// Go `Tool.NoRetry` (`internal/tools/testdata/no_retry_tools.json`): a failed row is never run again, a fresh
    /// proposal is (propose_inbox_route, FOLDER-02: its pinned folder-menu revision is stale once it failed).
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

    /// The Watchman chat's tools (Go `tools.SurfaceWatchman`): a goal, an instruction, an agent's line, a channel post, a decision or a
    /// criterion's tasks is approved word for word, so Approve shows only where the whole text does.
    public static let watchmanTools: Set<String> = [
        "watchman_agent_line", "watchman_channel_post", "watchman_criterion_tasks", "watchman_decision_record", "watchman_goal_set",
        "watchman_instruction_set"
    ]

    /// The tools approved word for word: a card that cannot show the whole text offers no Approve. Watchman's, and an
    /// edit of the owner's artifact.
    public static let wholeTextTools: Set<String> = watchmanTools.union(["artifact_edit"])

    /// The tools whose card must show every line it approves (`wholeTextTools`, plus the personal-target tools of
    /// the full chats and `watchtower mcp --targets`): no Approve when the args did not reach this device whole, and no
    /// line cap. Unlike `wholeTextTools` they keep the Inbox row's Approve and the bulk approves; read only by the
    /// card's `wholeTextCut` and `bodyLineLimit`.
    public static let approvedAsShownTools: Set<String> = wholeTextTools.union(personalTargetTools)

    /// The personal-target tools of the full chats and `watchtower mcp --targets` (Go `inboxfeed.personalTargetLines`).
    public static let personalTargetTools: Set<String> = [
        "create_personal_targets", "update_personal_target", "delete_personal_target"
    ]

    /// Go `tools.SurfaceWatchman`: the row's surface when the Watchman goal chat proposed it.
    public static let watchmanSurface = "watchman"

    /// A failed row of a no-retry tool the owner has not dismissed: nothing runs it again, so its card offers Dismiss
    /// (`Registry.DismissFailed`), which takes it off the Inbox badge, beside `askAgainNote`.
    public var awaitsNoRetryDismissal: Bool {
        status == "failed" && dismissedAt.isEmpty && Self.noRetryTools.contains(tool)
    }

    /// A failed artifact edit, dismissed or not: Go settles a refused one in the same write (`db.SettleAgentAction`
    /// stamps `dismissed_at`), so it waits on nobody (`awaitsNoRetryDismissal` is false) and yet its card says
    /// `askAgainNote`.
    public var editWasRefused: Bool { status == "failed" && tool == "artifact_edit" }

    /// Beside Dismiss on a failed no-retry row: the chat that does it again (Go `inboxfeed.noRetryReason`). The row's
    /// surface decides (a goal chat's `message_session` is Watchman's, the console's is not); a payload from an older
    /// tower carries none, and then the three `watchman_*` tools name Watchman. An artifact edit always names its chat.
    public var askAgainNote: String {
        if tool == "artifact_edit" { return Self.askArtifactAgainNote }
        return (surface.isEmpty ? Self.watchmanTools.contains(tool) : surface == Self.watchmanSurface)
            ? Self.askWatchmanAgainNote : Self.askAgainNote
    }
    public static let askAgainNote = "Ask Tune to propose it again."
    public static let askWatchmanAgainNote = "Ask Watchman to do it again."
    public static let askArtifactAgainNote = "Ask the chat to edit the artifact again."

    /// Go `Tool.AppliedBySession`: approve stops at `approved`, `actions
    /// apply` is refused, and once failed it waits on nobody — except an
    /// unknown outcome, which waits for the owner's Dismiss
    /// (`ConnectorCallProposal.awaitsDismissal`, `AgentActionQueries`).
    public var isSessionApplied: Bool {
        Self.sessionAppliedTools.contains(tool) || ConnectorCallProposal.isConnectorCall(self)
    }

    /// Go's `Tool.AppliedBySession` tools (`internal/tools/testdata/session_applied_tools.json`): a claude.ai
    /// connector call and a chat's built-in call (`builtin_tool_call`, #2595) — only the chat whose CLI request waits runs them, so they are out of Approve all
    /// and an approved one waiting for its session offers no Retry. A built-in card still offers its own
    /// digest-pinned Approve (`AgentActionCard.pendingApproval` is `.plain` for it; only a connector call is
    /// `.session`).
    public static let sessionAppliedTools: Set<String> = [ConnectorCallProposal.tool, builtinToolCallTool]

    /// Go's `tools.BuiltinToolCallTool`.
    public static let builtinToolCallTool = "builtin_tool_call"

    /// Decodes `argsJSON` — which for `edit_confluence_page` holds the whole
    /// new page storage (up to 4 MiB) — on every access: never call it from a
    /// view's `body` path without a memo. `argsDecodes` counts the decodes
    /// (the test seam proving a render does not re-decode).
    public var args: [String: Any] {
        Self.argsDecodes.increment()
        return Self.object(argsJSON)
    }

    public static let argsDecodes = DecodeCounter()
    public var result: [String: Any] { Self.object(resultJSON) }

    public func argString(_ key: String) -> String? { Self.stringValue(args[key]) }
    public func resultString(_ key: String) -> String? { Self.stringValue(result[key]) }

    private static func object(_ json: String) -> [String: Any] {
        guard let data = json.data(using: .utf8),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return [:] }
        return obj
    }

    /// The payload's result as stored JSON text; "" when empty.
    private static func json(_ result: [String: String]) -> String {
        guard !result.isEmpty, let data = try? JSONSerialization.data(withJSONObject: result, options: [.sortedKeys])
        else { return "" }
        return String(data: data, encoding: .utf8) ?? ""
    }

    /// A decoded args/result value as display text (numbers and string
    /// arrays included), for a caller holding an already-decoded `args`.
    public static func stringValue(_ value: Any?) -> String? {
        switch value {
        case let s as String: return s
        case let n as NSNumber: return n.stringValue
        case let a as [Any]: return a.compactMap { stringValue($0) }.joined(separator: ", ")
        default: return nil
        }
    }
}
