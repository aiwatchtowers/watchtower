import WatchtowerCore

/// Registries a test swaps into `AgentRegistry.shared` (XCTest only: the
/// swap is process-wide, and XCTest runs one test at a time). The caller
/// keeps `AgentRegistry.shared.snapshot` and puts it back in tearDown.
extension AgentRegistry.Snapshot {
    /// The bundled registry as `agents --json` answers it for an owner whose
    /// configured default agent is `defaultAgent`.
    package static func bundled(defaultAgent: String) -> Self {
        var snapshot = AgentRegistry.bundled
        snapshot.defaultAgent = defaultAgent
        return snapshot
    }

    /// The bundled registry with `id` marked as an agent whose tool calls
    /// nothing checks (`caps.unguarded`): no shipped agent is one, and the
    /// refusals are kept for the next.
    package static func bundled(unguarded id: String) -> Self {
        var snapshot = AgentRegistry.bundled
        for index in snapshot.rows.indices where snapshot.rows[index].id == id {
            snapshot.rows[index].caps.unguarded = true
        }
        return snapshot
    }

    /// The bundled registry with one more session agent, `id`, a copy of
    /// `like`'s row under its own id and name; `launchPending` is the reason
    /// its sessions cannot be started yet, "" for one that can.
    package static func bundled(
        adding id: String, displayName: String, like: String = "codex", launchPending: String = ""
    ) -> Self {
        var snapshot = AgentRegistry.bundled
        guard var row = snapshot.rows.first(where: { $0.id == like }) else { return snapshot }
        row.id = id
        row.displayName = displayName
        row.tag = displayName
        row.launchPending = launchPending
        snapshot.rows.append(row)
        return snapshot
    }
}
