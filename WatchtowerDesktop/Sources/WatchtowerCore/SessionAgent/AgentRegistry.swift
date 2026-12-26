import ChatWire
import Foundation
import Observation

/// The app's agent registry (spec 2026-12-13-harness-modules-design "Data to
/// Swift"): the harness rows of `watchtower agents --json`, or of the bundled
/// copy (`AgentRegistryBundled`) until, or instead of, the CLI's answer. It
/// is never empty: it starts from the bundled rows, and an answer without a
/// session row is refused (`AgentRegistryLoader`).
///
/// Writers: only `replace`, on the main actor (the loader, once per load).
/// Readers on any thread see one whole snapshot: the lock guards a single
/// value, swapped at once. A view that reads the registry (a picker over
/// `AgentKind.allCases`) observes `version` and re-renders after a replace.
package final class AgentRegistry: Observable, @unchecked Sendable {
    /// One whole registry.
    package struct Snapshot: Equatable, Sendable {
        package var rows: [AgentRow] {
            didSet { index = Index(rows) }
        }
        /// The owner's configured default agent's id (`default_agent`).
        package var defaultAgent: String
        /// The registry's first session agent's id (`primary_agent`), whatever
        /// the owner configured.
        package var primaryAgent: String
        /// The registry's first LLM provider's id (`primary_provider`).
        package var primaryProvider: String
        private var index: Index

        package init(rows: [AgentRow], defaultAgent: String, primaryAgent: String = "", primaryProvider: String = "") {
            self.rows = rows
            self.defaultAgent = defaultAgent
            self.primaryAgent = primaryAgent
            self.primaryProvider = primaryProvider
            index = Index(rows)
        }

        /// The rows with the workbench session role, in the registry's order.
        package var sessionRows: [AgentRow] { index.sessionRows }

        package func row(_ id: String) -> AgentRow? { index.byID[id] }

        /// The session row of `id`; nil for an id no session row has.
        package func sessionRow(_ id: String) -> AgentRow? {
            index.byID[id].flatMap { Index.isSession($0) ? $0 : nil }
        }

        package static func == (lhs: Self, rhs: Self) -> Bool {
            lhs.rows == rhs.rows && lhs.defaultAgent == rhs.defaultAgent
                && lhs.primaryAgent == rhs.primaryAgent && lhs.primaryProvider == rhs.primaryProvider
        }

        /// The rows by id and the session rows, built once per set of rows.
        private struct Index: Sendable {
            var byID: [String: AgentRow] = [:]
            var sessionRows: [AgentRow] = []

            init(_ rows: [AgentRow]) {
                for row in rows where byID[row.id] == nil { byID[row.id] = row }
                sessionRows = rows.filter(Self.isSession)
            }

            static func isSession(_ row: AgentRow) -> Bool { row.roles.session && row.session != nil }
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
    private var replaces = 0
    private let registrar = ObservationRegistrar()

    package init(_ snapshot: Snapshot = AgentRegistry.bundled) {
        current = snapshot
    }

    /// Bumped by every `replace`; what an observing view tracks.
    package var version: Int {
        registrar.access(self, keyPath: \.version)
        lock.lock(); defer { lock.unlock() }
        return replaces
    }

    package var snapshot: Snapshot {
        registrar.access(self, keyPath: \.version)
        lock.lock(); defer { lock.unlock() }
        return current
    }

    package var rows: [AgentRow] { snapshot.rows }

    /// The rows with the workbench session role, in the registry's order.
    package var sessionRows: [AgentRow] { snapshot.sessionRows }

    package func row(_ id: String) -> AgentRow? { snapshot.row(id) }

    /// The stored tool names of class `connector_call` across the rows'
    /// `tool_classes`: how a stored row, which carries no class, is known as
    /// an assistant connector call.
    package var connectorCallToolNames: Set<String> {
        Set(rows.flatMap { row in
            row.toolClasses.filter { $0.value == ConnectorCallProposal.connectorCallClass }.map(\.key)
        })
    }

    /// The session row of `id`; nil for an id no session row has.
    package func sessionRow(_ id: String) -> AgentRow? { snapshot.sessionRow(id) }

    /// The owner's default agent: `default_agent` when it is a session row,
    /// else the first session row.
    package var defaultAgent: AgentRow? {
        let snapshot = snapshot
        return snapshot.sessionRow(snapshot.defaultAgent) ?? snapshot.sessionRows.first
    }

    /// The registry's primary agent, the one every place that named Claude
    /// Code before the registry means: `primary_agent` when it is a session
    /// row, else the first session row. Never the owner's configured default.
    package var primaryAgent: AgentRow? {
        let snapshot = snapshot
        return snapshot.sessionRow(snapshot.primaryAgent) ?? snapshot.sessionRows.first
    }

    /// The registry's primary LLM provider: `primary_provider` when it is an
    /// LLM row, else the first row with the LLM role (as `primaryAgent` reads
    /// only a session row).
    package var primaryProvider: String {
        let snapshot = snapshot
        if let row = snapshot.row(snapshot.primaryProvider), row.roles.llm {
            return row.id
        }
        return snapshot.rows.first { $0.roles.llm }?.id ?? ""
    }

    /// The rows with the LLM role (the chat's providers), in the registry's
    /// order.
    package var llmRows: [AgentRow] { rows.filter(\.roles.llm) }

    /// The rows with plan usage, in the registry's order.
    package var planUsageRows: [AgentRow] { rows.filter { $0.planUsage.hasUsage } }

    /// Posted on `NotificationCenter.default`, on the main thread, with the
    /// registry as its object, after a replace changed the snapshot: what a
    /// non-view reader that derives state from the rows observes (the
    /// managed policy's provider check).
    package static let didReplace = Notification.Name("AgentRegistry.didReplace")

    /// Swaps the whole snapshot at once and tells observers; the snapshot
    /// it already holds changes nothing (every foreground reloads it).
    @MainActor
    package func replace(_ snapshot: Snapshot) {
        let same: Bool = { lock.lock(); defer { lock.unlock() }; return current == snapshot }()
        if same { return }
        registrar.withMutation(of: self, keyPath: \.version) {
            lock.lock(); defer { lock.unlock() }
            current = snapshot
            replaces += 1
        }
        NotificationCenter.default.post(name: Self.didReplace, object: self)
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
    /// objects key by key); a key the answer has wins. `caps.unguarded` is
    /// never taken from the bundled row: an answer that does not say leaves the
    /// agent unguarded. A row that does not decode is dropped. Throws for a
    /// document that is not a registry, a newer schema, or one without a
    /// session row.
    package static func decode(_ data: Data, over bundled: Data? = bundledData) throws -> Snapshot {
        guard let top = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              let version = top["v"] as? Int, let harnesses = top["harnesses"] as? [[String: Any]]
        else { throw DecodeError.notJSON }
        guard version <= Self.version else { throw DecodeError.newerVersion(version) }
        let fallback = bundled.flatMap { (try? JSONSerialization.jsonObject(with: $0)) as? [String: Any] }
        var bundledRows: [String: [String: Any]] = [:]
        for row in fallback?["harnesses"] as? [[String: Any]] ?? [] {
            if let id = row["id"] as? String { bundledRows[id] = withoutUnguarded(row) }
        }
        let decoder = JSONDecoder()
        let rows: [AgentRow] = harnesses.compactMap { row in
            guard let id = row["id"] as? String, isValidID(id) else { return nil }
            let merged = bundledRows[id].map { merge(row, over: $0) } ?? row
            guard let json = try? JSONSerialization.data(withJSONObject: merged) else { return nil }
            return try? decoder.decode(AgentRow.self, from: json)
        }
        guard rows.contains(where: { $0.roles.session && $0.session != nil }) else { throw DecodeError.noSessionRow }
        func text(_ key: String) -> String { top[key] as? String ?? fallback?[key] as? String ?? "" }
        return Snapshot(
            rows: rows, defaultAgent: text("default_agent"),
            primaryAgent: text("primary_agent"), primaryProvider: text("primary_provider")
        )
    }

    /// An id is lowercase letters, digits, `_` and `-` (Go's harness ids): it
    /// is stored in `terminal_sessions.kind` and spelled into SQL lists
    /// (`AgentKind.sqlKinds`), so a row with any other id is dropped.
    static func isValidID(_ id: String) -> Bool {
        !id.isEmpty && id.unicodeScalars.allSatisfy { ("a"..."z").contains($0) || ("0"..."9").contains($0) || $0 == "_" || $0 == "-" }
    }

    private static func withoutUnguarded(_ row: [String: Any]) -> [String: Any] {
        guard var caps = row["caps"] as? [String: Any] else { return row }
        caps["unguarded"] = nil
        var out = row
        out["caps"] = caps
        return out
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
