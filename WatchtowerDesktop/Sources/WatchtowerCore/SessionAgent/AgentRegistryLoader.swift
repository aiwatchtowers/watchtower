import ChatWire
import Foundation
import os
import WatchtowerInterface

/// Loads the agent registry from `watchtower agents --json` (spec
/// 2026-12-13-harness-modules-design, "Failure modes"). The app starts on the
/// bundled rows (`AgentRegistry.bundled`), so nothing waits on the CLI: a
/// Claude Code start reads its recipe from whatever snapshot is current.
///
/// A missing CLI, a crash, a timeout, output that is not a registry or a
/// newer `v` keeps the bundled rows; the first such failure is logged, and
/// the next app foreground tries again. A CLI answer replaces the snapshot at
/// once on the main actor (`AgentRegistry.replace`); its rows take only the
/// keys they lack from the bundled row of the same id.
///
/// Every load, CLI or bundled, hands the connector-call tool names
/// (`tool_classes` → `connector_call`) to the Inbox rows and the chat cards;
/// none are handed when no row maps one (fail closed, as the phone's
/// `ConnectorToolNamesBootstrap`).
@MainActor
package final class AgentRegistryLoader {
    /// How a load ended.
    package enum Outcome: Equatable, Sendable {
        case cli
        /// The bundled rows stay; the reason is the log line's.
        case bundled(String)
    }

    /// `agents --json` reads no database and no network: far below this.
    package static let timeout: TimeInterval = 10
    static let args = ["agents", "--json"]

    private let registry: AgentRegistry
    private let runner: @MainActor () -> (any CLIRunnerProtocol)?
    private let setToolNames: @MainActor (Set<String>) -> Void
    private let log: @MainActor (String) -> Void
    private var loading = false
    private var loadedFromCLI = false
    private var loggedFailure = false
    private var observer: (any NSObjectProtocol)?

    package init(
        registry: AgentRegistry = .shared,
        runner: @escaping @MainActor () -> (any CLIRunnerProtocol)?,
        setToolNames: @escaping @MainActor (Set<String>) -> Void = AgentRegistryLoader.setConnectorCallToolNames,
        log: (@MainActor (String) -> Void)? = nil
    ) {
        self.registry = registry
        self.runner = runner
        self.setToolNames = setToolNames
        self.log = log ?? { Self.logger.error("\($0, privacy: .public)") }
    }

    private static let logger = Logger(subsystem: "com.watchtower.desktop", category: "AgentRegistry")

    /// The production setter: both packages that classify an approval
    /// without a `tool_class`.
    package static func setConnectorCallToolNames(_ names: Set<String>) {
        InboxListEntry.setConnectorCallToolNames(names)
        ConnectorCallProposal.setConnectorCallToolNames(names)
    }

    /// Loads now, then again on each `activation` until a load reads the CLI.
    package func start(center: NotificationCenter, activation: Notification.Name) {
        guard observer == nil else { return }
        observer = center.addObserver(forName: activation, object: nil, queue: .main) { [weak self] _ in
            MainActor.assumeIsolated { self?.foreground() }
        }
        foreground()
    }

    private func foreground() {
        guard !loadedFromCLI, !loading else { return }
        Task { await load() }
    }

    /// One load; returns how it ended.
    @discardableResult
    package func load() async -> Outcome {
        loading = true
        defer { loading = false }
        let outcome = await read()
        handToolNames()
        if case let .bundled(reason) = outcome, !loggedFailure {
            loggedFailure = true
            log("agent registry: `watchtower agents --json` failed (\(reason)); using the bundled registry")
        }
        return outcome
    }

    private func read() async -> Outcome {
        guard let cli = runner() else { return .bundled("CLI not found") }
        let data: Data
        do {
            data = try await cli.run(args: Self.args, timeout: Self.timeout)
        } catch {
            return .bundled("\(error)")
        }
        do {
            registry.replace(try AgentRegistry.decode(data))
        } catch {
            return .bundled("\(error)")
        }
        loadedFromCLI = true
        return .cli
    }

    private func handToolNames() {
        let names = Set(registry.rows.flatMap { row in
            row.toolClasses.filter { $0.value == ConnectorCallProposal.connectorCallClass }.map(\.key)
        })
        if !names.isEmpty { setToolNames(names) }
    }
}
