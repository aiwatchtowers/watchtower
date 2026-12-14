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
        _ = try XCTUnwrap(AssistantConnectorsCopy.current())
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        return AssistantConnectorsModel(dbPath: { dbPath }, configPath: configPath, makeRunner: makeRunner)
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
        await model.reload()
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
        await model.reload()
        runner.list = .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        await model.reload()
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        let error = try XCTUnwrap(model.readError)
        XCTAssertTrue(error.hasPrefix("Couldn't read the claude.ai connector list: "), error)
    }

    /// A cancelled list read (the section left the screen) changes nothing
    /// more: no error, the list as it was. The switches were read first, on
    /// their own, so they are the saved ones.
    func testCancelledListReadKeepsTheList() async throws {
        let runner = ConfigSetRunner(configPath: configPath, list: .success(Data(Self.listedA.utf8)))
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        await model.reload()
        try "ai:\n  claude_ai:\n    connectors: false\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        runner.list = .failure(CancellationError())
        await model.reload()
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        XCTAssertNil(model.readError)
        XCTAssertFalse(model.switches.connectors, "the switches were read before the list")
    }

    /// The CLI is found and run off the main actor, for the list and for a
    /// switch.
    func testTheCLIIsFoundAndRunOffTheMainActor() async throws {
        final class Threads: @unchecked Sendable {
            let lock = NSLock()
            var onMain: [Bool] = []
            func record() { lock.lock(); onMain.append(Thread.isMainThread); lock.unlock() }
        }
        let threads = Threads()
        final class RecordingRunner: CLIRunnerProtocol, @unchecked Sendable {
            let inner: ConfigSetRunner
            let threads: Threads
            init(_ inner: ConfigSetRunner, _ threads: Threads) { self.inner = inner; self.threads = threads }
            func run(args: [String]) async throws -> Data {
                threads.record()
                return try await inner.run(args: args)
            }
        }
        let runner = RecordingRunner(ConfigSetRunner(configPath: configPath), threads)
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in
            threads.record()
            return runner
        }
        let model = AssistantConnectorsModel(dbPath: { nil }, configPath: configPath, makeRunner: makeRunner)
        await model.reload()
        await model.setAllEnabled(false)
        XCTAssertEqual(threads.onMain, [false, false, false, false], "find + list, find + config set")
    }

    /// The section's 5 s loop reads config.yaml (and parses it) off the main
    /// actor.
    func testTheSwitchesAreReadOffTheMainActor() async throws {
        final class Threads: @unchecked Sendable {
            let lock = NSLock()
            var onMain: [Bool] = []
            func record() { lock.lock(); onMain.append(Thread.isMainThread); lock.unlock() }
        }
        let threads = Threads()
        let runner = ConfigSetRunner(configPath: configPath)
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let readSwitches: @Sendable (String, AssistantConnectorsCopy) throws -> AssistantConnectorSwitches = { path, copy in
            threads.record()
            return try AssistantConnectorSwitches.read(configPath: path, copy: copy)
        }
        let model = AssistantConnectorsModel(
            dbPath: { nil }, configPath: configPath, makeRunner: makeRunner, readSwitches: readSwitches)
        await model.reload()
        XCTAssertEqual(threads.onMain, [false])
    }

    /// Stands in for `chat connectors`: holds its answer until released, and
    /// says when it was asked.
    final class GatedListRunner: CLIRunnerProtocol, @unchecked Sendable {
        let asked: AsyncStream<Void>
        private let askedContinuation: AsyncStream<Void>.Continuation
        private let lock = NSLock()
        private var release: CheckedContinuation<Void, Never>?

        init() {
            (asked, askedContinuation) = AsyncStream.makeStream()
        }

        func open() {
            lock.lock()
            let release = self.release
            self.release = nil
            lock.unlock()
            release?.resume()
        }

        func run(args: [String]) async throws -> Data {
            await withCheckedContinuation { continuation in
                lock.lock()
                release = continuation
                lock.unlock()
                askedContinuation.yield()
            }
            return ConfigSetRunner.notListed
        }
    }

    /// The switches are read first and on their own: while the list is still
    /// being asked, the saved values are already shown; before they are
    /// known, nothing shows on.
    func testTheSwitchesAreKnownBeforeTheListAnswers() async throws {
        try "ai:\n  claude_ai:\n    connectors: false\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        let runner = GatedListRunner()
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        XCTAssertFalse(model.switchesKnown)
        XCTAssertFalse(model.connectorsOn, "unknown: the master switch does not show on")
        XCTAssertFalse(model.isEnabled("Connector A"), "unknown: a connector does not show on")
        let reload = Task { await model.reload() }
        var asked = runner.asked.makeAsyncIterator()
        _ = await asked.next()
        XCTAssertTrue(model.switchesKnown, "read before the CLI answers")
        XCTAssertFalse(model.connectorsOn)
        runner.open()
        await reload.value
        XCTAssertTrue(model.switchesKnown)
    }

    /// Switches that can't be read stay unknown (never shown as the
    /// defaults), whatever the list says.
    func testUnreadableSwitchesStayUnknown() async throws {
        try "ai: [".write(toFile: configPath, atomically: true, encoding: .utf8)
        let model = try Self.makeModel(list: .success(Data(Self.listedA.utf8)), configPath: configPath)
        await model.reload()
        XCTAssertFalse(model.switchesKnown)
        XCTAssertFalse(model.connectorsOn)
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        XCTAssertNotNil(model.readError)
    }

    /// The copy is the registry's at each read: a replaced registry changes
    /// the words of the next reload, and one without the harness hides the
    /// section (no copy).
    func testTheCopyFollowsTheRegistry() async throws {
        let registry = AgentRegistry()
        let runner = ConfigSetRunner(configPath: configPath, list: .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "x")))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath, makeRunner: makeRunner)
        await model.reload()
        XCTAssertTrue(try XCTUnwrap(model.readError).hasPrefix("Couldn't read the claude.ai connector list: "))
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors?.listError = "Couldn't read the other list"
        registry.replace(snapshot)
        await model.reload()
        XCTAssertTrue(try XCTUnwrap(model.readError).hasPrefix("Couldn't read the other list: "))
        XCTAssertEqual(model.copy?.listError, "Couldn't read the other list")
        snapshot.rows[index].connectors = nil
        registry.replace(snapshot)
        XCTAssertNil(model.copy, "no harness with the copy: no section")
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

    /// A broken connector file under the section's 5 s refresh: the list is
    /// asked of a runner that does not log through CLILog, and the model logs
    /// the failure once, not once per read. `config set` keeps CLILog's line.
    func testARepeatedListFailureIsLoggedOnce() async throws {
        final class Recorder: @unchecked Sendable {
            let lock = NSLock()
            var logs: [String] = []
            var logsFailures: [Bool] = []
            func log(_ line: String) { lock.lock(); logs.append(line); lock.unlock() }
            func made(_ logs: Bool) { lock.lock(); logsFailures.append(logs); lock.unlock() }
        }
        let recorder = Recorder()
        let runner = ConfigSetRunner(
            configPath: configPath, list: .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "connector file is broken")))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { logs in
            recorder.made(logs)
            return runner
        }
        let log: (String) -> Void = { recorder.log($0) }
        let model = AssistantConnectorsModel(dbPath: { nil }, configPath: configPath, makeRunner: makeRunner, log: log)
        await model.reload()
        await model.reload()
        await model.reload()
        XCTAssertEqual(recorder.logs.count, 1, "\(recorder.logs)")
        XCTAssertTrue(recorder.logs[0].contains("connector file is broken"), recorder.logs[0])
        await model.setAllEnabled(false)
        XCTAssertEqual(recorder.logsFailures, [false, false, false, true], "the list quiet, the write as every caller")
    }

    /// A reload whose switch read started before a switch was saved does not
    /// put the older values back when it resumes.
    func testAReloadOlderThanAWriteKeepsTheWrittenSwitches() async throws {
        /// Holds the first switch read (a blocking call, as the real one is)
        /// until opened, and says when it is held.
        final class Gate: @unchecked Sendable {
            let lock = NSLock()
            var reads = 0
            let release = DispatchSemaphore(value: 0)
            let asked: AsyncStream<Void>
            let askedContinuation: AsyncStream<Void>.Continuation
            init() { (asked, askedContinuation) = AsyncStream.makeStream() }
            /// True for the first read only.
            func isFirst() -> Bool { lock.lock(); defer { lock.unlock() }; reads += 1; return reads == 1 }
            func hold() { askedContinuation.yield(); release.wait() }
            func open() { release.signal() }
        }
        let gate = Gate()
        let runner = ConfigSetRunner(configPath: configPath)
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let readSwitches: @Sendable (String, AssistantConnectorsCopy) throws -> AssistantConnectorSwitches = { path, copy in
            let switches = try AssistantConnectorSwitches.read(configPath: path, copy: copy)
            guard gate.isFirst() else { return switches }
            // Read before the write lands, returned after it.
            gate.hold()
            return switches
        }
        let model = AssistantConnectorsModel(
            dbPath: { nil }, configPath: configPath, makeRunner: makeRunner, readSwitches: readSwitches)
        let reload = Task { await model.reload() }
        var asked = gate.asked.makeAsyncIterator()
        _ = await asked.next()
        await model.setAllEnabled(false)
        XCTAssertFalse(model.connectorsOn)
        gate.open()
        await reload.value
        XCTAssertTrue(model.switchesKnown)
        XCTAssertFalse(model.switches.connectors, "the older read does not undo the write")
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
