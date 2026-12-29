import Foundation
import WatchtowerCore

/// Connect runs over the app's browser host and the installed CLI. The host
/// has one place for "a run's browser ended", so this one object holds it for
/// every connect session and passes each end to its own run.
@MainActor
final class AgentBrowserConnectRuns: ConnectBrowserRuns {
    static let shared = AgentBrowserConnectRuns()

    /// Runs one CLI command: argv, the variables added to the app's
    /// environment, the budget in seconds.
    typealias Capture = @Sendable ([String], [String: String], TimeInterval) async throws -> CLICapturedResult

    private let host: @MainActor () -> BrowserHost?
    private let capture: Capture
    private var handlers: [Int64: @MainActor () -> Void] = [:]

    /// `host` and `capture` are for tests. With no host the grant is refused
    /// (the browser socket is not served) and the run goes on in words.
    init(
        host: @escaping @MainActor () -> BrowserHost? = { AgentBrowserHome.host },
        capture: @escaping Capture = AgentBrowserConnectRuns.cli
    ) {
        self.host = host
        self.capture = capture
    }

    func register(run: Int64, token: String, agent: String) {
        guard let host = host() else { return }
        host.onConnectRunEnded = { [weak self] in self?.ended($0) }
        host.registerConnectRun(run, token: token, agent: agent)
    }

    func retire(run: Int64) { host()?.retireConnectRun(run) }

    func end(run: Int64) {
        handlers[run] = nil
        host()?.endConnectRun(run)
    }

    func seal(run: Int64) { host()?.sealConnectRun(run) }
    func unseal(run: Int64) { host()?.unsealConnectRun(run) }

    func onEnded(run: Int64, _ handler: @escaping @MainActor () -> Void) {
        handlers[run] = handler
    }

    /// Once per run: the handler leaves before it runs.
    private func ended(_ run: Int64) {
        handlers.removeValue(forKey: run)?()
    }

    nonisolated func grant(run: Int64, token: String, service: String) async throws -> ConnectGrantOutcome {
        try ConnectBrowserCLI.grantOutcome(await capture(
            ConnectBrowserCLI.grantArgs(service: service),
            ConnectBrowserCLI.grantEnvironment(run: run, token: token),
            ConnectBrowserCLI.seconds(ConnectBrowserCLI.grantBudget)))
    }

    nonisolated func hosts(service: String) async throws -> ConnectStartInfo {
        try ConnectBrowserCLI.startInfo(await capture(
            ConnectBrowserCLI.hostsArgs(service: service), [:],
            ConnectBrowserCLI.seconds(ConnectBrowserCLI.hostsBudget)))
    }

    /// The installed CLI. A cancelled call ends its process.
    nonisolated private static let cli: Capture = { args, extra, timeout in
        guard let runner = ProcessCLIRunner.makeDefault() else { throw CLIRunnerError.binaryNotFound }
        let environment = await Constants.resolvedEnvironmentAsync().merging(extra) { _, new in new }
        return try await runner.capture(args: args, environment: environment, timeout: timeout)
    }
}
