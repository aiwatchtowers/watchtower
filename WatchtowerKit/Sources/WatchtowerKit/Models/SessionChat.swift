import Foundation
import WatchtowerSync

/// The `session_chat` slice, record name `session_chat-<session id>` for the
/// main feed and `session_chat-<session id>-<agent id>` for a subagent: the
/// dialog of a workbench session (owner, agent text, ask answers, Watchtower
/// lines), newest 300 entries, oldest first. Written only while a phone
/// watches it.
public struct SessionChat: SliceMirror, Equatable {
    public static let sliceKind = SliceKind.sessionChat

    public struct Entry: Hashable, Sendable, Decodable, Identifiable {
        /// rawValues are wire format; a kind added by a newer Mac decodes as
        /// an unknown value.
        public struct Kind: OpenWireValue {
            public let rawValue: String
            public init(rawValue: String) { self.rawValue = rawValue }

            public static let owner = Self(rawValue: "owner")
            public static let agent = Self(rawValue: "agent")
            public static let askAnswer = Self(rawValue: "ask_answer")
            public static let watchtower = Self(rawValue: "watchtower")
            public static let brief = Self(rawValue: "brief")
            public static let subagent = Self(rawValue: "subagent")
            public static let separator = Self(rawValue: "separator")
            public static let knownValues: [Self] = [
                .owner, .agent, .askAnswer, .watchtower, .brief, .subagent, .separator
            ]
        }

        public struct Subagent: Hashable, Sendable, Decodable {
            public let agentID: String
            /// The CLI's `--subagent` selector; `agentID` only names the record.
            public let toolUseID: String
            public let type: String
            /// Cap 200.
            public let description: String
            public let status: String

            public init(agentID: String, toolUseID: String = "", type: String, description: String, status: String) {
                self.agentID = agentID
                self.toolUseID = toolUseID
                self.type = type
                self.description = description
                self.status = status
            }

            // convertFromSnakeCase maps "agent_id" -> "agentId".
            enum CodingKeys: String, CodingKey {
                case agentID = "agentId"
                case toolUseID = "toolUseId"
                case type, description, status
            }

            public init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                agentID = try c.decode(String.self, forKey: .agentID)
                toolUseID = try c.decodeIfPresent(String.self, forKey: .toolUseID) ?? ""
                type = try c.decode(String.self, forKey: .type)
                description = try c.decode(String.self, forKey: .description)
                status = try c.decode(String.self, forKey: .status)
            }
        }

        public let id: String
        public let kind: Kind
        public let at: Date?
        /// Cap 4000.
        public let text: String
        public let textClipped: Bool
        /// The ask an `ask_answer` entry belongs to.
        public let askID: Int64?
        /// Cap 200.
        public let title: String?
        public let via: String?
        public let subagent: Subagent?

        public init(
            id: String,
            kind: Kind,
            at: Date? = nil,
            text: String,
            textClipped: Bool = false,
            askID: Int64? = nil,
            title: String? = nil,
            via: String? = nil,
            subagent: Subagent? = nil
        ) {
            self.id = id
            self.kind = kind
            self.at = at
            self.text = text
            self.textClipped = textClipped
            self.askID = askID
            self.title = title
            self.via = via
            self.subagent = subagent
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            kind = try c.decode(Kind.self, forKey: .kind)
            at = try c.decodeIfPresent(Date.self, forKey: .at)
            text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
            textClipped = try c.decodeIfPresent(Bool.self, forKey: .textClipped) ?? false
            askID = try c.decodeIfPresent(Int64.self, forKey: .askID)
            title = try c.decodeIfPresent(String.self, forKey: .title)
            via = try c.decodeIfPresent(String.self, forKey: .via)
            subagent = try c.decodeIfPresent(Subagent.self, forKey: .subagent)
        }

        enum CodingKeys: String, CodingKey {
            case id, kind, at, text, textClipped
            case askID = "askId"
            case title, via, subagent
        }
    }

    /// The agent's live line (FEED-05 amended, ask #2453): whether a turn runs, when it started, the tool running
    /// now and the last one. Only in a live main chat's full payload; absent (nil) in the tail, a subagent's chat,
    /// a session that is not live, a failed read and an older Mac's payloads, which means "unknown".
    public struct Activity: Hashable, Sendable, Decodable {
        /// One tool call of the live line. `summary` cap 200.
        public struct Action: Hashable, Sendable, Decodable {
            public let tool: String
            public let summary: String
            public let startedAt: Date?
            /// nil while the call runs.
            public let completedAt: Date?

            public init(tool: String, summary: String, startedAt: Date? = nil, completedAt: Date? = nil) {
                self.tool = tool
                self.summary = summary
                self.startedAt = startedAt
                self.completedAt = completedAt
            }

            public init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                tool = try c.decodeIfPresent(String.self, forKey: .tool) ?? ""
                summary = try c.decodeIfPresent(String.self, forKey: .summary) ?? ""
                startedAt = try c.decodeIfPresent(Date.self, forKey: .startedAt)
                completedAt = try c.decodeIfPresent(Date.self, forKey: .completedAt)
            }

            enum CodingKeys: String, CodingKey {
                case tool, summary, startedAt, completedAt
            }
        }

        public let turnActive: Bool
        /// When the current (or last) turn started.
        public let turnAt: Date?
        /// The tool running now; nil between tools and between turns.
        public let current: Action?
        /// The last completed tool, kept past the turn's end.
        public let latest: Action?

        public init(turnActive: Bool, turnAt: Date? = nil, current: Action? = nil, latest: Action? = nil) {
            self.turnActive = turnActive
            self.turnAt = turnAt
            self.current = current
            self.latest = latest
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            turnActive = try c.decodeIfPresent(Bool.self, forKey: .turnActive) ?? false
            turnAt = try c.decodeIfPresent(Date.self, forKey: .turnAt)
            current = try c.decodeIfPresent(Action.self, forKey: .current)
            latest = try c.decodeIfPresent(Action.self, forKey: .latest)
        }

        enum CodingKeys: String, CodingKey {
            case turnActive, turnAt, current, latest
        }
    }

    public let sessionID: Int64
    /// nil for the main feed.
    public let agentID: String?
    /// The session is still running; the Mac refreshes a live chat every 3 s and sends a change at once.
    public let live: Bool
    /// Older entries cut by the 300-entry and byte caps.
    public let entriesMore: Int
    /// A cold open's 40-entry tail: the full chat of the same read follows (`partial` in the payload; absent, so
    /// false, on the full chat and in an older Mac's payloads).
    public let partial: Bool
    /// Oldest first.
    public let entries: [Entry]
    public let activity: Activity?

    public init(
        sessionID: Int64,
        agentID: String? = nil,
        live: Bool,
        entriesMore: Int = 0,
        partial: Bool = false,
        entries: [Entry],
        activity: Activity? = nil
    ) {
        self.sessionID = sessionID
        self.agentID = agentID
        self.live = live
        self.entriesMore = entriesMore
        self.partial = partial
        self.entries = entries
        self.activity = activity
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        sessionID = try c.decode(Int64.self, forKey: .sessionID)
        agentID = try c.decodeIfPresent(String.self, forKey: .agentID)
        live = try c.decodeIfPresent(Bool.self, forKey: .live) ?? false
        entriesMore = try c.decodeIfPresent(Int.self, forKey: .entriesMore) ?? 0
        partial = try c.decodeIfPresent(Bool.self, forKey: .partial) ?? false
        entries = try c.decodeIfPresent([Entry].self, forKey: .entries) ?? []
        activity = try c.decodeIfPresent(Activity.self, forKey: .activity)
    }

    // convertFromSnakeCase maps "session_id" -> "sessionId" (lowercase d).
    enum CodingKeys: String, CodingKey {
        case sessionID = "sessionId"
        case agentID = "agentId"
        case live, entriesMore, partial, entries, activity
    }

    /// `session_chat-<session id>` or `session_chat-<session id>-<agent id>`.
    public static func recordName(sessionID: Int64, agentID: String?) -> String {
        let id = agentID.map { "\(sessionID)-\($0)" } ?? "\(sessionID)"
        return SliceKind.sessionChat.recordName(id: id)
    }
}
