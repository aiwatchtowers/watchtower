import Foundation

/// The app's agent registry (spec 2026-12-13-harness-modules-design "Data to
/// Swift"): the harness rows of `watchtower agents --json`, or of the bundled
/// copy (`AgentRegistryBundled`) until, or instead of, the CLI's answer. It
/// is never empty: it starts from the bundled rows, and an answer without a
/// session row is refused (`AgentRegistryLoader`).
///
/// Writers: only `replace`, on the main actor (the loader, once per load).
/// Readers on any thread see one whole snapshot: the lock guards a single
/// value, swapped at once.
package final class AgentRegistry: @unchecked Sendable {
    /// One whole registry.
    package struct Snapshot: Equatable, Sendable {
        package var rows: [AgentRow]
        /// The configured default agent's id (`default_agent`).
        package var defaultAgent: String
        /// The configured default chat provider's id (`default_provider`).
        package var defaultProvider: String

        package init(rows: [AgentRow], defaultAgent: String, defaultProvider: String = "") {
            self.rows = rows
            self.defaultAgent = defaultAgent
            self.defaultProvider = defaultProvider
        }
    }

    /// Why an answer was not taken.
    package enum DecodeError: Error, Equatable {
        case notJSON
        case newerVersion(Int)
        case noSessionRow
    }

    /// The schema version this build reads.
    package static let version = 1

    package static let shared = AgentRegistry()

    private let lock = NSLock()
    private var current: Snapshot

    package init(_ snapshot: Snapshot = AgentRegistry.bundled) {
        current = snapshot
    }

    package var snapshot: Snapshot {
        lock.lock(); defer { lock.unlock() }
        return current
    }

    package var rows: [AgentRow] { snapshot.rows }

    /// The rows with the workbench session role, in the registry's order.
    package var sessionRows: [AgentRow] { rows.filter { $0.roles.session && $0.session != nil } }

    package func row(_ id: String) -> AgentRow? { rows.first { $0.id == id } }

    /// The session row of `id`; nil for an id no session row has.
    package func sessionRow(_ id: String) -> AgentRow? { sessionRows.first { $0.id == id } }

    /// The default agent: `default_agent` when it is a session row, else the
    /// first session row.
    package var defaultAgent: AgentRow? {
        let snapshot = snapshot
        let sessions = snapshot.rows.filter { $0.roles.session && $0.session != nil }
        return sessions.first { $0.id == snapshot.defaultAgent } ?? sessions.first
    }

    /// The rows with the LLM role (the chat's providers), in the registry's
    /// order.
    package var llmRows: [AgentRow] { rows.filter(\.roles.llm) }

    /// The rows with plan usage, in the registry's order.
    package var planUsageRows: [AgentRow] { rows.filter { $0.planUsage.hasUsage } }

    /// Swaps the whole snapshot at once.
    @MainActor
    package func replace(_ snapshot: Snapshot) {
        lock.lock(); defer { lock.unlock() }
        current = snapshot
    }

    // MARK: - Decoding

    /// The bundled registry, decoded once. The generated file is pinned by
    /// `AgentRegistryLoaderTests.testTheBundledRegistryDecodes`; were it ever
    /// unreadable, the registry is empty and every kind is unknown (never
    /// started, never Claude Code).
    package static let bundled: Snapshot = (try? decode(bundledData, over: nil)) ?? Snapshot(rows: [], defaultAgent: "")

    static let bundledData = Data(AgentRegistryBundled.json.utf8)

    /// Decodes an `agents --json` answer. Each harness row first takes the
    /// keys it lacks from the bundled row of the same id (`over`, nested
    /// objects key by key); a key the answer has wins. A row that does not
    /// decode is dropped. Throws for a document that is not a registry, a
    /// newer schema, or one without a session row.
    package static func decode(_ data: Data, over bundled: Data? = bundledData) throws -> Snapshot {
        guard let top = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              let version = top["v"] as? Int, let harnesses = top["harnesses"] as? [[String: Any]]
        else { throw DecodeError.notJSON }
        guard version <= Self.version else { throw DecodeError.newerVersion(version) }
        let fallback = bundled.flatMap { (try? JSONSerialization.jsonObject(with: $0)) as? [String: Any] }
        var bundledRows: [String: [String: Any]] = [:]
        for row in fallback?["harnesses"] as? [[String: Any]] ?? [] {
            if let id = row["id"] as? String { bundledRows[id] = row }
        }
        let decoder = JSONDecoder()
        let rows: [AgentRow] = harnesses.compactMap { row in
            guard let id = row["id"] as? String, isValidID(id) else { return nil }
            let merged = bundledRows[id].map { merge(row, over: $0) } ?? row
            guard let json = try? JSONSerialization.data(withJSONObject: merged) else { return nil }
            return try? decoder.decode(AgentRow.self, from: json)
        }
        guard rows.contains(where: { $0.roles.session && $0.session != nil }) else { throw DecodeError.noSessionRow }
        let defaultAgent = top["default_agent"] as? String ?? fallback?["default_agent"] as? String ?? ""
        let defaultProvider = top["default_provider"] as? String ?? fallback?["default_provider"] as? String ?? ""
        return Snapshot(rows: rows, defaultAgent: defaultAgent, defaultProvider: defaultProvider)
    }

    /// An id is lowercase letters, digits, `_` and `-` (Go's harness ids): it
    /// is stored in `terminal_sessions.kind` and spelled into SQL lists
    /// (`AgentKind.sqlKinds`), so a row with any other id is dropped.
    static func isValidID(_ id: String) -> Bool {
        !id.isEmpty && id.unicodeScalars.allSatisfy { ("a"..."z").contains($0) || ("0"..."9").contains($0) || $0 == "_" || $0 == "-" }
    }

    /// `row` with the keys it lacks taken from `base`, nested objects merged
    /// the same way.
    static func merge(_ row: [String: Any], over base: [String: Any]) -> [String: Any] {
        var out = base
        for (key, value) in row {
            if let object = value as? [String: Any], let baseObject = base[key] as? [String: Any] {
                out[key] = merge(object, over: baseObject)
            } else {
                out[key] = value
            }
        }
        return out
    }
}
