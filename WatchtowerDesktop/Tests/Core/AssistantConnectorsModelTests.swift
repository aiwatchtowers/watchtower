import XCTest
import WatchtowerCore
import WatchtowerTestSupport

/// Settings → assistant connector switches (#737): written through
/// `watchtower config set`, then the main chat's idle sessions retire; the
/// list comes from `watchtower chat connectors --json`.
@MainActor
final class AssistantConnectorsModelTests: XCTestCase {
    /// Stands in for the CLI: answers `chat connectors` with `list`; records
    /// every other call and, unless told to fail, applies `config set` to the
    /// config file as Go would.
    final class ConfigSetRunner: CLIRunnerProtocol, @unchecked Sendable {
        let configPath: String
        var list: Result<Data, Error>
        var listCalls: [[String]] = []
        var calls: [[String]] = []
        var failure: Error?

        init(configPath: String, list: Result<Data, Error> = .success(ConfigSetRunner.notListed)) {
            self.configPath = configPath
            self.list = list
        }

        static let notListed = Data(#"{"agent":"a","listed":false,"available":false,"servers":[]}"#.utf8)

        func run(args: [String]) async throws -> Data {
            if args.starts(with: ["chat", "connectors"]) {
                listCalls.append(args)
                return try list.get()
            }
            calls.append(args)
            if let failure { throw failure }
            let copy = try XCTUnwrap(AssistantConnectorsCopy.current())
            var switches = try AssistantConnectorSwitches.read(configPath: configPath, copy: copy)
            switch args[2] {
            case "ai.claude_ai.connectors": switches.connectors = args[3] == "true"
            default: switches.disabled = args[3].split(separator: ",").map(String.init)
            }
            let list = switches.disabled.map { "      - \($0)\n" }.joined()
            try "ai:\n  claude_ai:\n    connectors: \(switches.connectors)\n    disabled_connectors:\n\(list)"
                .write(toFile: configPath, atomically: true, encoding: .utf8)
            return Data()
        }
    }

    private var dir: URL!
    private var configPath: String { dir.appendingPathComponent("config.yaml").path }

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: dir)
    }

    static func makeModel(
        dbPath: String? = nil,
        configPath: String,
        runner: CLIRunnerProtocol
    ) throws -> AssistantConnectorsModel {
        AssistantConnectorsModel(copy: try XCTUnwrap(AssistantConnectorsCopy.current()), dbPath: { dbPath },
                                 configPath: configPath, cliRunner: runner)
    }

    static func makeModel(list: Result<Data, Error>, configPath: String) throws -> AssistantConnectorsModel {
        try makeModel(configPath: configPath, runner: ConfigSetRunner(configPath: configPath, list: list))
    }

    static let listedA = #"{"agent":"a","listed":true,"updated_at":"2026-10-17T09:30:00Z","available":true,"#
        + #""servers":[{"name":"Connector A","status":"connected"}]}"#

    /// The list is asked of the CLI for the open database; without one the
    /// CLI's own workspace default answers.
    func testListIsAskedForTheDatabase() async throws {
        let listed = Data(Self.listedA.utf8)
        let runner = ConfigSetRunner(configPath: configPath, list: .success(listed))
        let model = try Self.makeModel(dbPath: "/tmp/ws/watchtower.db", configPath: configPath, runner: runner)
        await await model.reload()
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        XCTAssertNil(model.readError)
        let bare = try Self.makeModel(configPath: configPath, runner: runner)
        await bare.reload()
        XCTAssertEqual(runner.listCalls, [
            ["chat", "connectors", "--json", "--db-path", "/tmp/ws/watchtower.db"],
            ["chat", "connectors", "--json"]
        ])
        XCTAssertEqual(runner.calls, [])
    }

    /// A failed ask keeps what was shown and reports it under the row's words.
    func testFailedListKeepsWhatWasShown() async throws {
        let listed = Data(Self.listedA.utf8)
        let runner = ConfigSetRunner(configPath: configPath, list: .success(listed))
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        await await model.reload()
        runner.list = .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        await await model.reload()
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        let error = try XCTUnwrap(model.readError)
        XCTAssertTrue(error.hasPrefix("Couldn't read the claude.ai connector list: "), error)
    }

    func testToggleWritesSortedCSVAndRetires() async throws {
        // "Zeta" is switched off but no longer listed: it stays off.
        try "ai:\n  claude_ai:\n    disabled_connectors:\n      - Zeta\n"
            .write(toFile: configPath, atomically: true, encoding: .utf8)
        let runner = ConfigSetRunner(configPath: configPath)
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        var retired = 0
        model.onSwitched = { retired += 1 }
        await model.reload()
        XCTAssertFalse(model.isEnabled("Zeta"))
        XCTAssertTrue(model.isEnabled("Connector B"))

        await model.setEnabled(name: "Connector B", false)
        await model.setEnabled(name: "Connector A", false)
        XCTAssertEqual(runner.calls, [
            ["config", "set", "ai.claude_ai.disabled_connectors", "Connector B,Zeta"],
            ["config", "set", "ai.claude_ai.disabled_connectors", "Connector A,Connector B,Zeta"]
        ])
        XCTAssertFalse(model.isEnabled("Connector B"))
        XCTAssertEqual(retired, 2)

        await model.setEnabled(name: "Connector B", true)
        XCTAssertEqual(runner.calls.last, ["config", "set", "ai.claude_ai.disabled_connectors", "Connector A,Zeta"])
        XCTAssertTrue(model.isEnabled("Connector B"))

        await model.setAllEnabled(false)
        XCTAssertEqual(runner.calls.last, ["config", "set", "ai.claude_ai.connectors", "false"])
        XCTAssertFalse(model.switches.connectors)
        XCTAssertEqual(retired, 4)
        XCTAssertNil(model.writeError)

        // Everything back on: an empty list is written as "" (none disabled).
        await model.setEnabled(name: "Connector A", true)
        await model.setEnabled(name: "Zeta", true)
        XCTAssertEqual(runner.calls.last, ["config", "set", "ai.claude_ai.disabled_connectors", ""])
    }

    /// Two switches flipped at once: the second write starts from the first's
    /// result, so neither is lost.
    func testConcurrentTogglesAreSerialized() async throws {
        let runner = ConfigSetRunner(configPath: configPath)
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        async let first: Void = model.setEnabled(name: "Connector A", false)
        async let second: Void = model.setEnabled(name: "Connector B", false)
        _ = await (first, second)
        XCTAssertEqual(Set(model.switches.disabled), ["Connector A", "Connector B"])
        XCTAssertEqual(runner.calls.count, 2)
    }

    func testFailedWriteKeepsStateAndReports() async throws {
        let runner = ConfigSetRunner(configPath: configPath)
        runner.failure = CLIRunnerError.nonZeroExit(code: 1, stderr: "config is locked")
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        var retired = 0
        model.onSwitched = { retired += 1 }
        await model.reload()

        await model.setEnabled(name: "Connector A", false)
        XCTAssertTrue(model.isEnabled("Connector A"), "a failed write keeps the old state")
        XCTAssertTrue(try XCTUnwrap(model.writeError).contains("config is locked"))

        await model.setAllEnabled(false)
        XCTAssertTrue(model.switches.connectors)
        XCTAssertEqual(retired, 0, "nothing changed, so no session retires")
        XCTAssertFalse(model.isWriting)

        // Settings closed and opened again: the refusal is still shown.
        await model.reload()
        XCTAssertNotNil(model.writeError)

        runner.failure = nil
        await model.setAllEnabled(false)
        XCTAssertNil(model.writeError, "a later success clears the error")
        XCTAssertEqual(retired, 1)
    }

    /// A list that can't be read stays reported when a switch is saved: the
    /// section never falls back to "no connectors listed yet".
    func testSavedSwitchKeepsAReadError() async throws {
        let model = try Self.makeModel(list: .success(Data("not json".utf8)), configPath: configPath)
        await model.reload()
        XCTAssertNotNil(model.readError)
        await model.setAllEnabled(false)
        XCTAssertNil(model.writeError)
        XCTAssertNotNil(model.readError)
    }

    /// `config set` splits on commas: such a name is refused, visibly, and nothing runs.
    func testNameWithACommaIsRefused() async throws {
        let runner = ConfigSetRunner(configPath: configPath)
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        await model.setEnabled(name: "Mail, Calendar", false)
        XCTAssertEqual(runner.calls, [])
        XCTAssertNotNil(model.writeError)
    }
}
