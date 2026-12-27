import Foundation

/// The coding agent a workbench terminal session runs (board #399): a
/// `terminal_sessions.kind` value that is not a plain shell, one of the
/// agent registry's session rows (`AgentRegistry`). Mirrors Go's harness
/// ids; Swift names no agent, every value comes from the registry.
package struct AgentKind: RawRepresentable, Hashable, Sendable {
    package let rawValue: String

    /// The kind of a session row of the registry; nil for any other value.
    package init?(rawValue: String) {
        guard AgentRegistry.shared.sessionRow(rawValue) != nil else { return nil }
        self.rawValue = rawValue
    }

    /// The kind of a registry id, unchecked: an id no session row has is an
    /// unknown agent (`isKnown` false), shown as such and never started.
    package init(registryID: String) {
        rawValue = registryID
    }

    /// Every session row's kind, in the registry's order.
    package static var allCases: [Self] {
        AgentRegistry.shared.sessionRows.map { Self(registryID: $0.id) }
    }

    /// "A, B and C": how a sentence names several agents.
    package static func nameList(_ names: [String]) -> String {
        guard let last = names.last, names.count > 1 else { return names.first ?? "" }
        return names.dropLast().joined(separator: ", ") + " and " + last
    }

    /// The kinds a start may pick, in the registry's order: what every choice
    /// list offers (Go's `agentkind.LaunchableNames`).
    package static var launchable: [Self] { allCases.filter { $0.launchRefusal == nil } }

    /// The owner's configured default agent (`default_agent`, Go's
    /// `harness.Resolve("", cfg)` once `agents --json` answers). Use it only
    /// where the owner's choice is meant; a place that means "the agent the
    /// app is built around" reads `primary`.
    package static var defaultAgent: Self {
        Self(registryID: AgentRegistry.shared.defaultAgent?.id ?? "")
    }

    /// The registry's primary agent (`primary_agent`, the first session
    /// agent Go registers): Claude Code today, whatever the owner configured.
    /// Every place that named Claude Code before the registry reads this.
    package static var primary: Self {
        Self(registryID: AgentRegistry.shared.primaryAgent?.id ?? "")
    }

    /// The kind's session row; nil for an unknown agent.
    package var row: AgentRow? { AgentRegistry.shared.sessionRow(rawValue) }

    /// Whether a session row has this id.
    package var isKnown: Bool { row != nil }

    /// Why a session of a known agent is refused, word for word Go's
    /// `agentkind.NotLaunchableError`: its terminal launch is not built yet
    /// (`launch_pending`). Nil when it can start, and for an unknown agent,
    /// which has its own refusal.
    package var launchRefusal: String? {
        guard let row, !row.launchPending.isEmpty else { return nil }
        return "\(row.displayName) sessions are not available yet in this version: \(row.launchPending)"
    }

    /// The agent's product name, as the UI shows it; "unknown agent <id>"
    /// for an id no session row has.
    package var displayName: String { row?.displayName ?? Self.unknownLabel(rawValue) }

    /// The label of an id no session row has (spec P1).
    package static func unknownLabel(_ id: String) -> String { "unknown agent \(id)" }

    /// The refusal of a stored kind `raw` that is no agent kind of this
    /// version, word for word Go's `agentkind.Unsupported` (the phone reads
    /// either hub's): `agent kind "x" is not supported by this version
    /// (a or b)`, the session rows' ids.
    package static func unsupportedRefusal(_ raw: String) -> String {
        let names = allCases.map(\.rawValue)
        let choices = names.count <= 1 ? names.joined()
            : names.dropLast().joined(separator: ", ") + " or " + (names.last ?? "")
        return "agent kind \"\(raw)\" is not supported by this version (\(choices))"
    }

    /// Every agent kind as an SQL list, `('a','b')`, so no query spells the
    /// list by hand.
    package static var sqlKinds: String {
        sqlList(allCases)
    }

    /// The kinds Watchman takes no session of, as an SQL list; `()`, which
    /// SQLite reads as no value, when there is none.
    package static var sqlUnguardedKinds: String {
        sqlList(allCases.filter { $0.row?.caps.unguarded == true })
    }

    /// The kinds that mint their own session id
    /// (`AgentSessionCaps.appSessionID` false), as an SQL list; `()` when
    /// there is none.
    package static var sqlOwnSessionIDKinds: String {
        sqlList(allCases.filter { !$0.session.caps.appSessionID })
    }

    private static func sqlList(_ kinds: [Self]) -> String {
        "(" + kinds.map { "'\($0.rawValue)'" }.joined(separator: ",") + ")"
    }
}
