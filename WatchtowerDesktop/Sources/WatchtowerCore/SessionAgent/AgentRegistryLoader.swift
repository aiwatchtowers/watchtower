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
/// newer `v` keeps the snapshot it had; the first such failure since the
/// last CLI answer is logged. `stop` cancels the load in flight.
/// Every app foreground loads again, after a CLI answer too, so a default
/// agent changed in Settings or on the command line arrives; one load runs
/// at a time. A CLI answer replaces the snapshot at once on the main actor
/// (`AgentRegistry.replace`); its rows take only the keys they lack from the
/// bundled row of the same id (`caps.unguarded` excepted: without it the
/// agent reads as unguarded).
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
        /// `stop` came first: nothing replaced, nothing logged.
        case stopped
    }

    /// `agents --json --skip-auth` reads no database and no network, and is
    /// normally far below this. Go kills each login shell its binary lookups
    /// run (at most 30 s in all, `agentsjson.lookupLimit`, which also says
    /// what OpenCode's version calls add) and ends the
    /// sign-in probes an older CLI's answer still makes after one shared 10 s
    /// (`authBudget`); this stays above both, so a hung one never costs the
    /// other rows.
    package static let timeout: TimeInterval = 45
    /// The sign-in states are left out: nothing here reads them, and asking
    /// may start an agent's own server on every activation.
    static let args = ["agents", "--json", "--skip-auth"]

    private let registry: AgentRegistry
    private let runner: @MainActor () -> (any CLIRunnerProtocol)?
    private let setToolNames: @MainActor (Set<String>) -> Void
    private let log: @MainActor (String) -> Void
    /// The load an activation started, until it ends; set before its task
    /// runs, so a second activation meanwhile starts none.
    package private(set) var inFlight: Task<Void, Never>?
    /// Logged since the last CLI answer; a success re-arms it.
    private var loggedFailure = false
    /// Bumped by `stop`: a load begun before it changes nothing.
    private var generation = 0
    private var observer: Observer?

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

    /// Loads now, then again on each `activation`, until `stop`.
    package func start(center: NotificationCenter, activation: Notification.Name) {
        guard observer == nil else { return }
        observer = Observer(center: center, token: center.addObserver(forName: activation, object: nil, queue: .main) { [weak self] _ in
            MainActor.assumeIsolated { _ = self?.foreground() }
        })
        foreground()
    }

    /// Stops loading on activations (the observer goes with the loader too)
    /// and cancels the load in flight: one that still ends replaces nothing.
    package func stop() {
        observer = nil
        inFlight?.cancel()
        inFlight = nil
        generation += 1
    }

    /// One activation: starts a load unless one runs; returns its task, nil
    /// when one already ran.
    @discardableResult
    package func foreground() -> Task<Void, Never>? {
        guard inFlight == nil else { return nil }
        let started = generation
        let task = Task { [weak self] in
            guard let self else { return }
            await load(since: started)
            if generation == started { inFlight = nil }
        }
        inFlight = task
        return task
    }

    /// One load; returns how it ended.
    @discardableResult
    package func load() async -> Outcome { await load(since: generation) }

    /// One load begun at generation `started`: a `stop` since then, or a
    /// cancel, ends it as `.stopped` before any other outcome.
    private func load(since started: Int) async -> Outcome {
        let outcome = await read(started)
        switch outcome {
        case .stopped:
            return outcome
        case .cli:
            loggedFailure = false
        case let .bundled(reason):
            if !loggedFailure {
                loggedFailure = true
                log("agent registry: `watchtower agents --json` failed (\(reason)); using the bundled registry")
            }
        }
        handToolNames()
        return outcome
    }

    private func read(_ started: Int) async -> Outcome {
        if generation != started || Task.isCancelled { return .stopped }
        guard let cli = runner() else { return .bundled("CLI not found") }
        let data: Data
        let failure: Error?
        do {
            data = try await cli.run(args: Self.args, timeout: Self.timeout)
            failure = nil
        } catch {
            data = Data()
            failure = error
        }
        if generation != started || Task.isCancelled { return .stopped }
        if let failure { return .bundled("\(failure)") }
        do {
            registry.replace(try AgentRegistry.decode(data))
        } catch {
            return .bundled("\(error)")
        }
        return .cli
    }

    private func handToolNames() {
        let names = registry.connectorCallToolNames
        if !names.isEmpty { setToolNames(names) }
    }

    /// An activation observer that removes itself when dropped (`stop`, or
    /// the loader's deinit).
    private final class Observer {
        private let center: NotificationCenter
        private let token: any NSObjectProtocol

        init(center: NotificationCenter, token: any NSObjectProtocol) {
            self.center = center
            self.token = token
        }

        deinit { center.removeObserver(token) }
    }
}
