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
        XCTAssertEqual(runner.calls.map(\.args), [["agents", "--json"]])
        XCTAssertEqual(runner.calls.first?.timeout, AgentRegistryLoader.timeout)
        XCTAssertTrue(logged.isEmpty)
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
}
