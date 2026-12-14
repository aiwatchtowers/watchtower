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

    /// The registry's default agent: the one a new session, Work on It and
    /// a phone start run unless the owner picked another.
    package static var defaultAgent: Self {
        Self(registryID: AgentRegistry.shared.defaultAgent?.id ?? "")
    }

    /// The kind's session row; nil for an unknown agent.
    package var row: AgentRow? { AgentRegistry.shared.sessionRow(rawValue) }

    /// Whether a session row has this id.
    package var isKnown: Bool { row != nil }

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
        "(" + allCases.map { "'\($0.rawValue)'" }.joined(separator: ",") + ")"
    }
}
