import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// A CLI double for `agents --json`: one answer, every call and its timeout
/// recorded.
private final class AgentsRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private let answer: Result<Data, Error>
    private var recorded: [(args: [String], timeout: TimeInterval?)] = []

    init(_ answer: Result<Data, Error>) { self.answer = answer }

    var calls: [(args: [String], timeout: TimeInterval?)] { lock.withLock { recorded } }

    func run(args: [String]) async throws -> Data {
        lock.withLock { recorded.append((args, nil)) }
        return try answer.get()
    }

    func run(args: [String], timeout: TimeInterval) async throws -> Data {
        lock.withLock { recorded.append((args, timeout)) }
        return try answer.get()
    }

    func run(args: [String], stdin _: Data) async throws -> Data { try await run(args: args) }
}

private struct Crash: Error {}

/// A CLI double that hangs until the test answers it, as a CLI stuck past
/// its timeout does until the runner kills it.
private final class HangingRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var waiting: [CheckedContinuation<Data, Error>] = []
    private var count = 0

    var calls: Int { lock.withLock { count } }
    var hanging: Int { lock.withLock { waiting.count } }

    func run(args: [String]) async throws -> Data { try await hang() }
    func run(args: [String], timeout _: TimeInterval) async throws -> Data { try await hang() }
    func run(args: [String], stdin _: Data) async throws -> Data { try await hang() }

    private func hang() async throws -> Data {
        try await withCheckedThrowingContinuation { continuation in
            lock.withLock { count += 1; waiting.append(continuation) }
        }
    }

    /// Ends every hanging call with `result`.
    func answer(_ result: Result<Data, Error>) {
        let all = lock.withLock { defer { waiting = [] }; return waiting }
        all.forEach { $0.resume(with: result) }
    }
}

/// The registry loader (spec "Failure modes"): the CLI's answer wins, every
/// failure keeps the bundled rows, logs once and retries on the next load.
@MainActor
final class AgentRegistryLoaderTests: XCTestCase {
    private var logged: [String] = []

    private func loader(
        _ registry: AgentRegistry, runner: (any CLIRunnerProtocol)?, names: ((Set<String>) -> Void)? = nil
    ) -> AgentRegistryLoader {
        AgentRegistryLoader(
            registry: registry, runner: { runner }, setToolNames: { names?($0) }, log: { [weak self] in self?.logged.append($0) }
        )
    }

    /// The bundled registry as the CLI would print it, with `edit` applied.
    private func answer(_ edit: (inout [String: Any]) -> Void = { _ in }) throws -> Data {
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: AgentRegistry.bundledData) as? [String: Any])
        edit(&json)
        return try JSONSerialization.data(withJSONObject: json)
    }

    private func editRow(_ id: String, _ json: inout [String: Any], _ edit: (inout [String: Any]) -> Void) {
        var rows = json["harnesses"] as? [[String: Any]] ?? []
        for index in rows.indices where rows[index]["id"] as? String == id { edit(&rows[index]) }
        json["harnesses"] = rows
    }

    func testBundledRegistryDecodes() {
        XCTAssertEqual(AgentRegistry.bundled.rows.map(\.id), AgentFixtures.rows.map(\.id))
        XCTAssertEqual(AgentRegistry.bundled.defaultAgent, AgentFixtures.defaultAgent)
        XCTAssertEqual(AgentRegistry().sessionRows.map(\.id), AgentFixtures.sessionKinds)
    }

    func testTheCLIAnswerWinsAndIsAskedWithATimeout() async throws {
        let registry = AgentRegistry()
        let runner = AgentsRunner(.success(try answer { self.editRow("codex", &$0) { $0["display_name"] = "Codex Next" } }))
        let outcome = await loader(registry, runner: runner).load()
        XCTAssertEqual(outcome, .cli)
        XCTAssertEqual(registry.row("codex")?.displayName, "Codex Next")
        XCTAssertEqual(runner.calls.map(\.args), [["agents", "--json", "--skip-auth"]])
        XCTAssertEqual(runner.calls.first?.timeout, AgentRegistryLoader.timeout)
        XCTAssertTrue(logged.isEmpty)
    }

    /// Hung login shells and a hung sign-in probe must end inside the CLI
    /// (the row says unknown), not cost every row: Go's lookup limit and its
    /// shared probe budget, plus what the CLI needs to start and to reap the
    /// probe, fit in this timeout.
    func testTheTimeoutLeavesRoomForGosProbeBudget() throws {
        var root = URL(fileURLWithPath: #filePath)
        for _ in 0..<4 { root.deleteLastPathComponent() }
        let source = root.appendingPathComponent("internal/harness/agentsjson/agentsjson.go")
        let text = try String(contentsOf: source, encoding: .utf8)
        let lookups = try XCTUnwrap(text.firstMatch(of: #/const lookupLimit = (\d+) \* time\.Second/#), "lookupLimit moved")
        let probes = try XCTUnwrap(text.firstMatch(of: #/var authBudget = (\d+) \* time\.Second/#), "authBudget moved")
        let worst = try XCTUnwrap(TimeInterval(lookups.1)) + XCTUnwrap(TimeInterval(probes.1))
        XCTAssertGreaterThanOrEqual(AgentRegistryLoader.timeout, worst + 5)
    }

    /// `launch_pending` from the answer; a row without it (an agent this
    /// build does not bundle) can be started.
    func testLaunchPendingDecodesAndIsEmptyWhenAbsent() async throws {
        let registry = AgentRegistry()
        let data = try answer { json in
            self.editRow("codex", &json) { $0["launch_pending"] = "not built yet" }
            var rows = json["harnesses"] as? [[String: Any]] ?? []
            var extra = rows.first { $0["id"] as? String == "claude" } ?? [:]
            extra["id"] = "sample-agent"
            extra.removeValue(forKey: "launch_pending")
            rows.append(extra)
            json["harnesses"] = rows
        }
        let outcome = await loader(registry, runner: AgentsRunner(.success(data))).load()
        XCTAssertEqual(outcome, .cli)
        XCTAssertEqual(registry.row("codex")?.launchPending, "not built yet")
        XCTAssertEqual(registry.row("sample-agent")?.launchPending, "")
        XCTAssertEqual(registry.row("claude")?.launchPending, "")
    }

    func testAnUnknownFieldIsIgnoredAndAMissingOneComesFromTheBundledRow() async throws {
        let registry = AgentRegistry()
        let data = try answer {
            $0["future_top"] = ["x": 1]
            self.editRow("claude", &$0) { row in
                row["future_field"] = "ignored"
                row.removeValue(forKey: "copy")
                row.removeValue(forKey: "launch")
            }
        }
        let outcome = await loader(registry, runner: AgentsRunner(.success(data))).load()
        XCTAssertEqual(outcome, .cli)
        XCTAssertEqual(registry.row("claude"), AgentRegistry.bundled.rows.first { $0.id == "claude" })
    }

    func testEveryFailureKeepsTheBundledRows() async throws {
        let cases: [(String, (any CLIRunnerProtocol)?)] = [
            ("no CLI", nil),
            ("crash", AgentsRunner(.failure(Crash()))),
            ("timeout", AgentsRunner(.failure(CLIRunnerError.nonZeroExit(code: -1, stderr: "timed out")))),
            ("bad JSON", AgentsRunner(.success(Data("not json".utf8)))),
            ("newer v", AgentsRunner(.success(try answer { $0["v"] = 2 }))),
            ("no session row", AgentsRunner(.success(try answer { json in
                json["harnesses"] = (json["harnesses"] as? [[String: Any]] ?? []).filter { $0["session"] == nil }
            })))
        ]
        for (name, runner) in cases {
            let registry = AgentRegistry()
            var names: Set<String>?
            let outcome = await loader(registry, runner: runner) { names = $0 }.load()
            guard case .bundled = outcome else { return XCTFail("\(name): \(outcome)") }
            XCTAssertEqual(registry.rows, AgentRegistry.bundled.rows, name)
            XCTAssertFalse(registry.sessionRows.isEmpty, "\(name): never an empty registry")
            XCTAssertEqual(names, AgentFixtures.connectorCallToolNames, "\(name): the bundled rows' names are handed")
        }
    }

    func testAFailureIsLoggedOnceAndTheNextLoadRetries() async throws {
        let registry = AgentRegistry()
        var answers: [Result<Data, Error>] = [.failure(Crash()), .failure(Crash()),
                                              .success(try answer { self.editRow("codex", &$0) { $0["display_name"] = "Later" } })]
        var runs = 0
        let loader = AgentRegistryLoader(
            registry: registry,
            runner: { runs += 1; return AgentsRunner(answers.removeFirst()) },
            setToolNames: { _ in },
            log: { [weak self] in self?.logged.append($0) }
        )
        let first = await loader.load()
        let second = await loader.load()
        let third = await loader.load()
        XCTAssertNotEqual(first, .cli)
        XCTAssertNotEqual(second, .cli)
        XCTAssertEqual(third, .cli)
        XCTAssertEqual(runs, 3)
        XCTAssertEqual(logged.count, 1, "the failure is logged once")
        XCTAssertEqual(registry.row("codex")?.displayName, "Later")
    }

    // MARK: - Foreground

    private func waitUntilHanging(_ runner: HangingRunner) async {
        while runner.hanging == 0 { await Task.yield() }
    }

    /// A second activation while a load runs starts none: one CLI call.
    func testTwoActivationsWhileOneLoadsCallTheCLIOnce() async throws {
        let runner = HangingRunner()
        let loader = loader(AgentRegistry(), runner: runner)
        let first = loader.foreground()
        XCTAssertNotNil(first)
        XCTAssertNil(loader.foreground(), "the load in flight is marked before its task runs")
        await waitUntilHanging(runner)
        runner.answer(.success(try answer()))
        await first?.value
        XCTAssertEqual(runner.calls, 1)
    }

    /// Every activation reloads, after a CLI answer too: a default changed
    /// in Settings or on the command line arrives.
    func testAnActivationAfterASuccessReloads() async throws {
        let registry = AgentRegistry()
        var answers = [try answer(), try answer { $0["default_agent"] = "codex" }]
        var runs = 0
        let loader = AgentRegistryLoader(
            registry: registry, runner: { runs += 1; return AgentsRunner(.success(answers.removeFirst())) },
            setToolNames: { _ in }, log: { _ in }
        )
        await loader.foreground()?.value
        XCTAssertEqual(registry.snapshot.defaultAgent, AgentFixtures.defaultAgent)
        await loader.foreground()?.value
        XCTAssertEqual(runs, 2)
        XCTAssertEqual(registry.snapshot.defaultAgent, "codex")
    }

    /// A CLI that hangs holds no activation hostage: no second call while
    /// it hangs, the bundled rows stay when its timeout ends it, and the
    /// next activation tries again.
    func testAHungCLIKeepsTheBundledRowsAndTheNextActivationRetries() async throws {
        let registry = AgentRegistry()
        let runner = HangingRunner()
        let loader = loader(registry, runner: runner)
        let hung = loader.foreground()
        await waitUntilHanging(runner)
        XCTAssertNil(loader.foreground())
        runner.answer(.failure(CLIRunnerError.nonZeroExit(code: -1, stderr: "timed out")))
        await hung?.value
        XCTAssertEqual(registry.rows, AgentRegistry.bundled.rows)
        XCTAssertEqual(logged.count, 1)

        let retry = loader.foreground()
        XCTAssertNotNil(retry)
        await waitUntilHanging(runner)
        runner.answer(.success(try answer { self.editRow("codex", &$0) { $0["display_name"] = "Later" } }))
        await retry?.value
        XCTAssertEqual(runner.calls, 2)
        XCTAssertEqual(registry.row("codex")?.displayName, "Later")
    }

    /// The activation observer loads on each post until `stop`, which
    /// removes it.
    func testStopRemovesTheActivationObserver() async throws {
        let center = NotificationCenter()
        let activation = Notification.Name("AgentRegistryLoaderTests.activation")
        let runner = AgentsRunner(.success(try answer()))
        let loader = loader(AgentRegistry(), runner: runner)
        loader.start(center: center, activation: activation)
        await loader.inFlight?.value
        center.post(name: activation, object: nil)
        await loader.inFlight?.value
        XCTAssertEqual(runner.calls.count, 2)
        loader.stop()
        center.post(name: activation, object: nil)
        XCTAssertNil(loader.inFlight)
        XCTAssertEqual(runner.calls.count, 2)
    }

    /// `stop` cancels the load in flight: an answer that arrives after it
    /// replaces nothing and hands no tool names, and a load started after
    /// `stop` is not cleared by the stopped one ending.
    func testALoadThatEndsAfterStopChangesNothing() async throws {
        let registry = AgentRegistry()
        let runner = HangingRunner()
        var handed = 0
        let loader = loader(registry, runner: runner) { _ in handed += 1 }
        let stopped = loader.foreground()
        await waitUntilHanging(runner)
        loader.stop()
        XCTAssertNil(loader.inFlight)
        let next = loader.foreground()
        XCTAssertNotNil(next, "a stopped load holds no later activation")
        while runner.hanging < 2 { await Task.yield() }
        runner.answer(.success(try answer { self.editRow("codex", &$0) { $0["display_name"] = "Late" } }))
        await stopped?.value
        await next?.value
        XCTAssertEqual(runner.calls, 2)
        XCTAssertEqual(registry.row("codex")?.displayName, "Late", "the load after stop applies")
        XCTAssertEqual(handed, 1, "only the live load hands tool names")
        XCTAssertNil(loader.inFlight)
    }

    func testAStoppedLoadNeverReplaces() async throws {
        let registry = AgentRegistry()
        let runner = HangingRunner()
        let loader = loader(registry, runner: runner)
        let stopped = loader.foreground()
        await waitUntilHanging(runner)
        loader.stop()
        runner.answer(.success(try answer { self.editRow("codex", &$0) { $0["display_name"] = "Late" } }))
        await stopped?.value
        XCTAssertEqual(registry.rows, AgentRegistry.bundled.rows)
        XCTAssertEqual(registry.version, 0)
        XCTAssertTrue(logged.isEmpty, "a stopped load is no failure")
    }

    /// A load stopped before it reached the CLI — no CLI on this Mac — ends
    /// as stopped: the stop check comes before the not-found outcome, so
    /// nothing is logged and no tool names are handed.
    func testALoadStoppedBeforeItsCLILookupLogsNothing() async {
        let registry = AgentRegistry()
        var handed: [Set<String>] = []
        var lookups = 0
        let loader = AgentRegistryLoader(
            registry: registry, runner: { lookups += 1; return nil },
            setToolNames: { handed.append($0) }, log: { [weak self] in self?.logged.append($0) }
        )
        let stopped = loader.foreground()
        loader.stop()
        await stopped?.value
        XCTAssertEqual(lookups, 0, "a stopped load looks for no CLI")
        XCTAssertTrue(logged.isEmpty, "a stopped load is no failure")
        XCTAssertTrue(handed.isEmpty, "a stopped load hands nothing")
        XCTAssertEqual(registry.version, 0)
    }

    /// A success re-arms the failure log: a failure after one is logged again.
    func testAFailureAfterASuccessIsLoggedAgain() async throws {
        let registry = AgentRegistry()
        var answers: [Result<Data, Error>] = [.failure(Crash()), .success(try answer()), .failure(Crash()), .failure(Crash())]
        let loader = AgentRegistryLoader(
            registry: registry, runner: { AgentsRunner(answers.removeFirst()) },
            setToolNames: { _ in }, log: { [weak self] in self?.logged.append($0) }
        )
        for _ in 0..<4 { await loader.load() }
        XCTAssertEqual(logged.count, 2)
    }
}
