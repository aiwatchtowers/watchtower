import Foundation
import Observation
import WatchtowerCore

/// The Analytics pane's History screen (#3124, spec §6), run through
/// `watchtower agents history --by day|week|month --json [--workbench N]
/// [--agent A]`: at once on `show`, again on a picker change, then every
/// 60 s while the screen is shown and the Workbench tab is on screen. One
/// screen at a time; an answer for pickers the screen has since left is
/// dropped. A CLI without the `history` verb gives `.needsUpdate`, and the
/// 60 s tick then runs nothing (`show` and `retry` still do).
///
/// Same run discipline as `AgentAnalyticsCenter`: at most one run in flight
/// plus one queued rerun; a failed reload of the same pickers keeps the last
/// history with its error line (`staleError`), while a failed run for other
/// pickers fails outright, so another filter's totals never stand under the
/// new pickers. Owned by `AgentAnalyticsCenter` (`history`); `stop()`
/// cancels the run, which terminates its child.
@MainActor
@Observable
final class AgentAnalyticsHistoryCenter {
    nonisolated static let interval: Duration = .seconds(60)

    /// Every workbench (D19: the screen opens on it) or one.
    enum Scope: Hashable {
        case all
        case workbench(Int64)
    }

    /// The bucket size; the raw value is the CLI's `--by`.
    enum Bucket: String, CaseIterable {
        case day, week, month
    }

    struct Query: Hashable {
        var scope: Scope
        var by: Bucket
        var agent: AgentAnalyticsCenter.Agent
    }

    enum State: Equatable {
        case loading
        case loaded(AgentHistory)
        /// The CLI is older than `agents history`.
        case needsUpdate
        /// The first run failed: its error line.
        case failed(String)
    }

    private(set) var state: State = .loading
    /// The error line of a failed reload of the pickers the shown history
    /// answers.
    private(set) var staleError: String?

    /// Whether the Workbench tab is what the owner sees; the 60 s tick runs
    /// only then (`show` and `retry` are not gated).
    @ObservationIgnored var isTabOnScreen: () -> Bool = { false }

    @ObservationIgnored private let runner: any CLIRunnerProtocol
    @ObservationIgnored private let interval: Duration
    /// The wait between ticks. A seam for tests.
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void
    /// What the shown screen asks for; nil while hidden.
    @ObservationIgnored private var shown: Query?
    /// The pickers the loaded history answers.
    @ObservationIgnored private var loadedQuery: Query?
    @ObservationIgnored private var inFlight: (token: Int, task: Task<Void, Never>)?
    @ObservationIgnored private var runsStarted = 0
    @ObservationIgnored private var queued = false
    @ObservationIgnored private(set) var loop: Task<Void, Never>?
    /// A decode error is logged once per streak of failures.
    @ObservationIgnored private var failing = false

    init(
        runner: any CLIRunnerProtocol,
        interval: Duration = AgentAnalyticsHistoryCenter.interval,
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.runner = runner
        self.interval = interval
        self.sleep = sleep
    }

    /// Whether the 60 s loop is running (a test seam).
    var isPolling: Bool { loop != nil }

    /// The run in flight, to await its end (a test seam).
    var inFlightTask: Task<Void, Never>? { inFlight?.task }

    /// The screen is shown with these pickers: the history runs now (when
    /// newly shown or a picker changed), then every 60 s until `hide`. A
    /// screen opened anew starts from `.loading`, never the last one's
    /// numbers.
    func show(scope: Scope, by: Bucket, agent: AgentAnalyticsCenter.Agent) {
        let query = Query(scope: scope, by: by, agent: agent)
        if shown == nil {
            state = .loading
            staleError = nil
            loadedQuery = nil
        }
        let changed = shown != query
        shown = query
        if changed { request() }
        guard loop == nil else { return }
        loop = Task { [weak self, interval, sleep] in
            while !Task.isCancelled {
                await sleep(interval)
                guard !Task.isCancelled, let self else { return }
                self.tick()
            }
        }
    }

    /// The screen left: no more runs, the loop stops.
    func hide() {
        shown = nil
        queued = false
        loop?.cancel()
        loop = nil
    }

    /// Retry on the error line: the history runs once more.
    func retry() {
        request()
    }

    /// Stops the loop and cancels the run in flight — the app quits.
    func stop() {
        hide()
        inFlight?.task.cancel()
        inFlight = nil
    }

    // MARK: - Runs

    private func tick() {
        guard isTabOnScreen(), state != .needsUpdate else { return }
        request()
    }

    private func request() {
        guard shown != nil else { return }
        guard inFlight == nil else {
            queued = true
            return
        }
        runsStarted += 1
        let token = runsStarted
        let task = Task { [weak self] in
            await self?.run()
            self?.finished(token: token)
        }
        inFlight = (token, task)
    }

    private func finished(token: Int) {
        guard inFlight?.token == token else { return }
        inFlight = nil
        if queued {
            queued = false
            request()
        }
    }

    private func run() async {
        guard let query = shown else { return }
        let args = Self.args(query)
        do {
            let data = try await runner.run(args: args)
            let history: AgentHistory
            do {
                history = try JSONDecoder().decode(AgentHistory.self, from: data)
                failing = false
            } catch {
                if !failing {
                    failing = true
                    print("[AgentAnalytics] \(CLILog.label(args)) decode error: \(error.localizedDescription)")
                }
                throw error
            }
            // A run `stop()` cancelled applies nothing; an answer for
            // pickers the screen has since left is dropped (the rerun
            // queued by that change brings the new one).
            guard !Task.isCancelled, shown == query else { return }
            if state != .loaded(history) { state = .loaded(history) }
            loadedQuery = query
            staleError = nil
        } catch {
            guard !Task.isCancelled, !(error is CancellationError), shown == query else { return }
            if Self.refusesHistoryVerb(error) {
                state = .needsUpdate
                return
            }
            let line = SessionReportCenter.errorLine(error)
            if case .loaded = state, loadedQuery == query {
                staleError = line
            } else {
                state = .failed(line)
                staleError = nil
                loadedQuery = nil
            }
        }
    }

    /// `agents history --by B --json`, then `--workbench N` for one
    /// workbench and `--agent A` for one agent.
    private static func args(_ query: Query) -> [String] {
        var args = ["agents", "history", "--by", query.by.rawValue, "--json"]
        if case let .workbench(id) = query.scope { args += ["--workbench", String(id)] }
        if let flag = query.agent.flag { args += ["--agent", flag] }
        return args
    }

    /// A CLI older than History fails with cobra's `unknown command
    /// "history" for "watchtower agents"`, or — where `agents` takes
    /// arguments, so `history` is read as one — with `unknown flag: --by`.
    static func refusesHistoryVerb(_ error: Error) -> Bool {
        guard case let CLIRunnerError.nonZeroExit(_, stderr) = error else { return false }
        return stderr.contains("unknown command \"history\"") || stderr.contains("unknown flag: --by")
    }
}
