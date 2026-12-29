import Foundation

/// An approval card's action (the `approval` part payload, Go `chatengine.approvalPart`, or a feed action of a Mac one
/// version behind). The card fields past `reason` are optional on the wire: a payload from a daemon one version behind
/// decodes with their defaults (D22).
public struct ChatApprovalPayload: Decodable, Hashable, Sendable {
    public let id: Int64
    public let tool: String
    public let title: String
    /// The action's arguments as indented JSON (Go `tools` display text), clipped past 4000 characters.
    public let argsDisplay: String
    /// The hash the owner approves: an approval binds to exactly these arguments.
    public let argsSHA256: String
    /// pending, approved, executing, applied, rejected or failed.
    public let status: String
    public let reason: String?
    /// An External tool (it writes outside Watchtower).
    public let external: Bool
    /// The row's error; "" when none.
    public let error: String
    /// The result keys the card shows (`url`, `label`, `key`, `target_id`, `board_name`, `version`, `warning`, `rule`, `rule_error`, `previous`, and a goal chat session tool's `line`), each
    /// value at most 512 bytes; empty when none.
    public let result: [String: String]
    /// The turn that proposed the action; "" when unknown.
    public let turnID: String
    /// False when `argsDisplay` was clipped (or the daemon did not say): no editor and no Confluence diff.
    public let argsComplete: Bool
    /// When the owner dismissed a session call whose outcome is unknown; "" while not dismissed or from a daemon one
    /// version behind (mobile Inbox spec §12.9).
    public let dismissedAt: String
    /// The tool's neutral class from the harness registry ("connector_call"); nil when the engine sent none (a tool
    /// with no class, or an engine one version behind).
    public let toolClass: String?
    /// The chat surface that proposed the row ("watchman" for the goal chat); "" from a daemon one version behind.
    public let surface: String
    /// An artifact edit still applying 10 minutes after its decision: its writer is gone. False from a daemon one
    /// version behind.
    public let interrupted: Bool
    /// What became of the line an applied `watchman_agent_line` queued ("delivered 12:31"), shown in place of the
    /// status word; "" for every other tool, for a line whose row is gone and from a daemon one version behind.
    public let stateText: String
    /// The kind of `stateText`: "waiting", "done" or "failed" (`ChatAgentAction.LineKind`); "" with no text.
    public let stateKind: String

    public init(
        id: Int64,
        tool: String,
        title: String,
        argsDisplay: String,
        argsSHA256: String,
        status: String,
        reason: String? = nil,
        external: Bool = false,
        error: String = "",
        result: [String: String] = [:],
        turnID: String = "",
        argsComplete: Bool = false,
        dismissedAt: String = "",
        toolClass: String? = nil,
        surface: String = "",
        interrupted: Bool = false,
        stateText: String = "",
        stateKind: String = ""
    ) {
        self.id = id
        self.tool = tool
        self.title = title
        self.argsDisplay = argsDisplay
        self.argsSHA256 = argsSHA256
        self.status = status
        self.reason = reason
        self.external = external
        self.error = error
        self.result = result
        self.turnID = turnID
        self.argsComplete = argsComplete
        self.dismissedAt = dismissedAt
        self.toolClass = toolClass
        self.surface = surface
        self.interrupted = interrupted
        self.stateText = stateText
        self.stateKind = stateKind
    }

    public init(action: ChatFeed.Action) {
        self.init(id: action.id, tool: action.tool, title: action.title, argsDisplay: action.argsDisplay,
                  argsSHA256: action.argsSHA256, status: action.status, reason: action.reason,
                  external: action.external, error: action.error, result: action.result, turnID: action.turnID,
                  argsComplete: action.argsComplete, dismissedAt: action.dismissedAt, toolClass: action.toolClass,
                  surface: action.surface, interrupted: action.interrupted, stateText: action.stateText,
                  stateKind: action.stateKind)
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        tool = try c.decode(String.self, forKey: .tool)
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        argsDisplay = try c.decodeIfPresent(String.self, forKey: .argsDisplay) ?? ""
        argsSHA256 = try c.decodeIfPresent(String.self, forKey: .argsSHA256) ?? ""
        status = try c.decodeIfPresent(String.self, forKey: .status) ?? "pending"
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        external = try c.decodeIfPresent(Bool.self, forKey: .external) ?? false
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        result = try c.decodeIfPresent([String: String].self, forKey: .result) ?? [:]
        turnID = try c.decodeIfPresent(String.self, forKey: .turnID) ?? ""
        argsComplete = try c.decodeIfPresent(Bool.self, forKey: .argsComplete) ?? false
        dismissedAt = try c.decodeIfPresent(String.self, forKey: .dismissedAt) ?? ""
        toolClass = try c.decodeIfPresent(String.self, forKey: .toolClass)
        surface = try c.decodeIfPresent(String.self, forKey: .surface) ?? ""
        interrupted = try c.decodeIfPresent(Bool.self, forKey: .interrupted) ?? false
        stateText = try c.decodeIfPresent(String.self, forKey: .stateText) ?? ""
        stateKind = try c.decodeIfPresent(String.self, forKey: .stateKind) ?? ""
    }

    // convertFromSnakeCase maps "args_sha256" -> "argsSha256", "turn_id" -> "turnId".
    enum CodingKeys: String, CodingKey {
        case id, tool, title, argsDisplay, status, reason, external, error, result, argsComplete, dismissedAt, toolClass
        case surface, interrupted, stateText, stateKind
        case argsSHA256 = "argsSha256"
        case turnID = "turnId"
    }

    /// The arguments as a JSON object; empty when the display text is not one.
    public var args: [String: Any] {
        guard let data = argsDisplay.data(using: .utf8),
              let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return [:] }
        return object
    }

    public var isPending: Bool { status == "pending" }
}
