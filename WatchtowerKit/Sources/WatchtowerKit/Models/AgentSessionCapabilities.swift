import Foundation

/// What a Workbench session's agent offers (spec
/// 2026-11-05-llm-transport-independence §3.5 "Session capabilities"),
/// decoded from the bundled `agent_capabilities.json`, a copy of the Go
/// session adapters' fixture (`internal/sessionagent/agent_capabilities.json`,
/// pinned to the adapters by `TestSessionAgent_CapsFixtureMatchesAdapters`;
/// the copy is pinned by `AgentSessionCapabilitiesTests`). Consumers ask it
/// instead of the agent kind.
public struct AgentSessionCapabilities: Decodable, Equatable, Sendable {
    /// The hook events that move the session's state.
    public let stateEvents: [String]
    /// How a failed turn is reported: "hook", "pull" or "none".
    public let failureSignal: String
    /// How the owner's Esc is reported: "hook" or "pull".
    public let interruptSignal: String
    public let idleSignal: Bool
    public let permissionWait: Bool
    public let midturnInput: Bool
    public let phoneInput: Bool
    public let elicitation: Bool
    public let registryProbe: Bool
    public let compressedTranscript: Bool
    public let subagentFeed: Bool
    public let analytics: Bool
    public let launchHooks: Bool
    public let backgroundTasks: Bool
    /// The app chooses the agent's session id when it starts a new session
    /// (Claude Code's `--session-id`); otherwise the agent mints its own.
    public let appSessionID: Bool
    /// The transcript records the context parts and the skill listing that
    /// agent analytics' Context and Skills blocks read.
    public let analyticsContext: Bool
    /// The agent keeps Claude Code's per-session files (subagent records,
    /// the scratchpad) that the session's cleanup reads to adopt what the
    /// session's agents made. Go's `Caps.ClaudeSessionFiles`.
    public let claudeSessionFiles: Bool
    /// A direct message may resume a stopped session of this agent (agent
    /// bus). Go's `Caps.Wake`.
    public let wake: Bool
    /// The channel the session host sends a line through past the terminal;
    /// "" = none. Go's `Caps.NativeRoute`.
    public let nativeRoute: String
    /// The agent can stop at a prompt of its own before its first hook (its
    /// first-run setup, a folder trust question). Go's `Caps.StartPrompts`.
    public let startPrompts: Bool

    enum CodingKeys: String, CodingKey {
        case stateEvents = "state_events"
        case failureSignal = "failure_signal"
        case interruptSignal = "interrupt_signal"
        case idleSignal = "idle_signal"
        case permissionWait = "permission_wait"
        case midturnInput = "midturn_input"
        case phoneInput = "phone_input"
        case elicitation
        case registryProbe = "registry_probe"
        case compressedTranscript = "compressed_transcript"
        case subagentFeed = "subagent_feed"
        case analytics
        case launchHooks = "launch_hooks"
        case backgroundTasks = "background_tasks"
        case appSessionID = "app_session_id"
        case analyticsContext = "analytics_context"
        case claudeSessionFiles = "claude_session_files"
        case wake
        case nativeRoute = "native_route"
        case startPrompts = "start_prompts"
    }

    /// A line may go into the session while its agent works: mid-turn input,
    /// and every dialog it can open mid-turn raises a hook state first. Go's
    /// `Caps.TakesLineWhileWorking`.
    public var takesLineWhileWorking: Bool { midturnInput && elicitation }

    /// The phone's one Esc may go to the session. Go's `Caps.TakesInterrupt`.
    public var takesInterrupt: Bool { permissionWait && elicitation }

    /// A failed or interrupted turn is read from the transcript, not a hook.
    /// Go's `SessionCaps.RolloutWatch`.
    public var rolloutWatch: Bool { failureSignal == "pull" || interruptSignal == "pull" }

    /// One entry of Go's agent kind registry (`agentkind`, the fixture's
    /// `kinds`, in its order): every key is required, so a row Go grows
    /// without the Kit fails the decode and the Kit test.
    public struct Kind: Decodable, Equatable, Sendable {
        /// `terminal_sessions.kind`.
        public let kind: String
        /// The workbench comments' `agent_label`.
        public let label: String
        /// The agent's product name.
        public let displayName: String
        /// The `terminal_session` record's `agent` (`TerminalSessionState.Agent`).
        public let wireAgent: String

        enum CodingKeys: String, CodingKey {
            case kind, label
            case displayName = "display_name"
            case wireAgent = "wire_agent"
        }
    }

    /// The fixture: the registry list and the rows by agent kind (`terminal_sessions.kind`).
    public struct Table: Decodable, Sendable {
        public let kinds: [Kind]
        public let agents: [String: AgentSessionCapabilities]
        /// The harness registry's rows (`agents --json` v1); nil in a file older than harness modules.
        public let harnesses: [Harness]?

        public init(kinds: [Kind], agents: [String: AgentSessionCapabilities], harnesses: [Harness]? = nil) {
            self.kinds = kinds; self.agents = agents; self.harnesses = harnesses
        }

        /// Every stored tool name of `class` (`tool_classes`), or nil when the file cannot say: no harness rows, or a
        /// harness with assistant connectors but no `connector_call` name. A reader then fails closed.
        public func toolNames(ofClass toolClass: String) -> Set<String>? {
            guard let harnesses else { return nil }
            var names = Set<String>()
            for row in harnesses {
                for (name, cls) in row.toolClasses ?? [:] where cls == toolClass { names.insert(name) }
            }
            if toolClass == Self.connectorCallClass, names.isEmpty,
               harnesses.contains(where: { $0.caps?.assistantConnectors ?? false }) {
                return nil
            }
            return names
        }

        /// The class of a tool that records one write through the owner's assistant connectors.
        public static let connectorCallClass = "connector_call"
    }

    /// One harness row of the file: only what the Kit reads.
    public struct Harness: Decodable, Equatable, Sendable {
        public let id: String
        /// The `terminal_session` record's `agent`; empty for a harness that runs no sessions.
        public let wireAgent: String?
        public let caps: Caps?
        /// A stored tool name → its neutral class (`connector_call`, …).
        public let toolClasses: [String: String]?

        public struct Caps: Decodable, Equatable, Sendable {
            public let assistantConnectors: Bool
            /// Watchman takes no session of this agent (Go's `harness.Caps.Unguarded`); a row that does not say reads
            /// as one it does not take.
            public let unguarded: Bool
            enum CodingKeys: String, CodingKey {
                case assistantConnectors = "assistant_connectors"
                case unguarded
            }

            public init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                assistantConnectors = try c.decodeIfPresent(Bool.self, forKey: .assistantConnectors) ?? false
                unguarded = try c.decodeIfPresent(Bool.self, forKey: .unguarded) ?? true
            }
        }

        enum CodingKeys: String, CodingKey {
            case id, caps
            case wireAgent = "wire_agent"
            case toolClasses = "tool_classes"
        }
    }

    /// Decodes a fixture's bytes.
    public static func decode(_ data: Data) throws -> Table {
        try JSONDecoder().decode(Table.self, from: data)
    }

    /// The bundled fixture; empty — every agent reads as unknown and offering
    /// nothing — when the resource is missing or does not decode, which a
    /// debug build stops on (the Kit test fails on either).
    private static let bundledTable: Table = {
        do {
            guard let url = Bundle.module.url(forResource: "agent_capabilities", withExtension: "json") else {
                assertionFailure("agent_capabilities.json is not bundled")
                return Table(kinds: [], agents: [:])
            }
            return try decode(Data(contentsOf: url))
        } catch {
            assertionFailure("agent_capabilities.json does not decode: \(error)")
            return Table(kinds: [], agents: [:])
        }
    }()

    /// The bundled rows by agent kind.
    public static var bundled: [String: Self] { bundledTable.agents }

    /// The bundled connector-call tool names (`tool_classes`); nil when the bundled file cannot say (fail closed).
    public static var bundledConnectorCallToolNames: Set<String>? {
        bundledTable.toolNames(ofClass: Table.connectorCallClass)
    }

    /// The bundled registry list, in Go's order.
    public static var bundledKinds: [Kind] { bundledTable.kinds }

    /// Whether the hand-over to Watchman is offered for a record's wire agent, by the registry's `caps.unguarded` as
    /// on the Mac (`TerminalSession.Kind.canBeHandedToWatchman`). An agent this build does not know (a newer Mac's) is
    /// not offered: nothing here says that Watchman can check its tool calls, and the Mac answers the same for a kind
    /// it does not know. The entry comes with the app's update; a session already handed over shows as such.
    public static func canBeHandedToWatchman(wireAgent: String) -> Bool {
        canBeHandedToWatchman(wireAgent: wireAgent, in: bundledTable)
    }

    static func canBeHandedToWatchman(wireAgent: String, in table: Table) -> Bool {
        guard !wireAgent.isEmpty else { return false }
        return table.harnesses?.first { $0.wireAgent == wireAgent }?.caps?.unguarded == false
    }

    /// `kind`'s row (a stored `terminal_sessions.kind`); nil for a kind that
    /// is not an agent.
    public static func of(_ kind: String) -> Self? { bundled[kind] }

    /// The registry entry of a record's wire agent; nil for an agent this
    /// build does not know (a newer Mac's).
    public static func kind(wireAgent: String) -> Kind? { bundledKinds.first { $0.wireAgent == wireAgent } }
}
