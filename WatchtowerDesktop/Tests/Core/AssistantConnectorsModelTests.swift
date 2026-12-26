import Observation
import os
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

    typealias ReadSwitches = @Sendable (String, AssistantConnectorsCopy) async throws -> AssistantConnectorSwitches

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
        let readSwitches: ReadSwitches = { path, copy in
            threads.record()
            return try AssistantConnectorSwitches.read(configPath: path, copy: copy)
        }
        let model = AssistantConnectorsModel(
            dbPath: { nil }, configPath: configPath, makeRunner: makeRunner, readSwitches: readSwitches)
        await model.reload()
        XCTAssertEqual(threads.onMain, [false])
    }

    /// Stands in for `chat connectors`: holds its answer until released, and
    /// says when it was asked. Any other call (`config set`) answers at once.
    final class GatedListRunner: CLIRunnerProtocol, @unchecked Sendable {
        let asked: AsyncStream<Void>
        private let askedContinuation: AsyncStream<Void>.Continuation
        private let lock = NSLock()
        private var release: CheckedContinuation<Void, Never>?
        private let answer: Data

        init(answer: Data = ConfigSetRunner.notListed) {
            self.answer = answer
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
            guard args.starts(with: ["chat", "connectors"]) else { return Data() }
            await withCheckedContinuation { continuation in
                lock.lock()
                release = continuation
                lock.unlock()
                askedContinuation.yield()
            }
            return answer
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

    /// The switches and the list belong to the copy they were read under: a
    /// replace that changes the config key while a reload is in flight
    /// leaves both unknown, and the late list is not shown, until a reload
    /// under the new copy lands.
    func testAReplaceDuringAReloadDropsTheStaleListAndSwitches() async throws {
        try "ai:\n  claude_ai:\n    connectors: true\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        let registry = AgentRegistry()
        let runner = GatedListRunner(answer: Data(Self.listedA.utf8))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath, makeRunner: makeRunner)
        let reload = Task { await model.reload() }
        var asked = runner.asked.makeAsyncIterator()
        _ = await asked.next()
        XCTAssertTrue(model.connectorsOn, "read under the first copy")
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors?.configKey = "ai.other_connectors"
        registry.replace(snapshot)
        XCTAssertFalse(model.switchesKnown, "read under the old config key")
        XCTAssertFalse(model.connectorsOn)
        runner.open()
        await reload.value
        XCTAssertNil(model.file, "a list read under the old copy is not shown")
        XCTAssertEqual(model.servers, [])
        XCTAssertFalse(model.switchesKnown)
        XCTAssertFalse(model.isEnabled("Connector A"))
        XCTAssertFalse(model.isActive("Connector A"))

        let next = Task { await model.reload() }
        _ = await asked.next()
        runner.open()
        await next.value
        XCTAssertTrue(model.switchesKnown)
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
    }

    /// After a replace that changes the server prefix the switches are
    /// unknown and the list hidden until the next reload.
    func testAReplaceLeavesTheSwitchesUnknownUntilTheNextReload() async throws {
        let registry = AgentRegistry()
        let runner = ConfigSetRunner(configPath: configPath, list: .success(Data(Self.listedA.utf8)))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath, makeRunner: makeRunner)
        await model.reload()
        XCTAssertTrue(model.switchesKnown)
        XCTAssertTrue(model.isActive("Connector A"))
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors?.serverPrefix = "other_"
        registry.replace(snapshot)
        XCTAssertFalse(model.switchesKnown)
        XCTAssertFalse(model.connectorsOn)
        XCTAssertFalse(model.isActive("Connector A"))
        XCTAssertNil(model.file)
        await model.reload()
        XCTAssertTrue(model.switchesKnown)
        XCTAssertTrue(model.isActive("Connector A"))
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
    }

    /// A switch saved while a reload's list is still being asked does not
    /// drop that list: only a newer reload supersedes it.
    func testASwitchSavedWhileTheListIsAskedKeepsTheList() async throws {
        try "ai:\n  claude_ai:\n    connectors: true\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        let runner = GatedListRunner(answer: Data(Self.listedA.utf8))
        let model = try Self.makeModel(configPath: configPath, runner: runner)
        let reload = Task { await model.reload() }
        var asked = runner.asked.makeAsyncIterator()
        _ = await asked.next()
        await model.setAllEnabled(false)
        XCTAssertNil(model.writeError)
        XCTAssertFalse(model.connectorsOn, "the saved switch is shown")
        runner.open()
        await reload.value
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"], "the list answered after the save is shown")
        XCTAssertTrue(model.switchesKnown)
        XCTAssertFalse(model.connectorsOn, "the saved switch stays")
    }

    /// Stands in for the CLI: answers `chat connectors` with `listed` at
    /// once and holds each `config set` until released (it suspends, so the
    /// strict one-thread pool still runs the reload meanwhile).
    final class GatedWriteRunner: CLIRunnerProtocol, @unchecked Sendable {
        let asked: AsyncStream<Void>
        private let askedContinuation: AsyncStream<Void>.Continuation
        private let lock = NSLock()
        private var release: CheckedContinuation<Void, Never>?
        private let listed: Data

        init(listed: Data) {
            self.listed = listed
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
            if args.starts(with: ["chat", "connectors"]) { return listed }
            await withCheckedContinuation { continuation in
                lock.lock()
                release = continuation
                lock.unlock()
                askedContinuation.yield()
            }
            return Data()
        }
    }

    /// A switch written under one copy that lands after a replace (and a
    /// reload under the new copy) is not adopted: it would tie the shown
    /// state back to the old copy and hide the new copy's list.
    func testAWriteLandingAfterAReplaceAndAReloadKeepsTheNewCopy() async throws {
        try "ai:\n  claude_ai:\n    connectors: true\n  other_connectors:\n    connectors: true\n"
            .write(toFile: configPath, atomically: true, encoding: .utf8)
        let registry = AgentRegistry()
        let runner = GatedWriteRunner(listed: Data(Self.listedA.utf8))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath, makeRunner: makeRunner)
        await model.reload()
        XCTAssertTrue(model.connectorsOn)
        let write = Task { await model.setAllEnabled(false) }
        var asked = runner.asked.makeAsyncIterator()
        _ = await asked.next()
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors?.configKey = "ai.other_connectors"
        registry.replace(snapshot)
        await model.reload()
        XCTAssertTrue(model.switchesKnown, "read under the new copy")
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
        runner.open()
        await write.value
        XCTAssertTrue(model.switchesKnown, "the old copy's write does not take the new copy's state")
        XCTAssertTrue(model.connectorsOn, "the new copy's saved value stays")
        XCTAssertNotNil(model.file)
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
    }

    /// A write saved under a replaced copy that kept the config key landed on
    /// the keys today's reads use: a reload under the new copy that read the
    /// switches before it landed and returns after is dropped, and the written
    /// switches (tied to the old copy) are not shown either.
    func testAWriteOnTodaysConfigKeyDropsAnOlderSwitchRead() async throws {
        try "ai:\n  claude_ai:\n    connectors: true\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        let registry = AgentRegistry()
        let gate = SwitchReadGate()
        let runner = GatedWriteRunner(listed: Data(Self.listedA.utf8))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath, makeRunner: makeRunner,
                                             readSwitches: gate.readSwitches)
        await model.reload()
        XCTAssertTrue(model.connectorsOn)
        let write = Task { await model.setAllEnabled(false) }
        var written = runner.asked.makeAsyncIterator()
        _ = await written.next()
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors?.serverPrefix = "other_"
        registry.replace(snapshot)
        gate.arm()
        let reload = Task { await model.reload() }
        var held = gate.asked.makeAsyncIterator()
        _ = await held.next()
        // `config set` lands on disk, then answers.
        try "ai:\n  claude_ai:\n    connectors: false\n".write(toFile: configPath, atomically: true, encoding: .utf8)
        runner.open()
        await write.value
        XCTAssertFalse(model.switchesKnown, "the write's switches belong to the old copy")
        gate.open()
        await reload.value
        XCTAssertFalse(model.switchesKnown, "the read taken before the write landed is dropped")
        XCTAssertFalse(model.connectorsOn, "the stale on is never shown")
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"], "the list is not dropped by the write")
        await model.reload()
        XCTAssertTrue(model.switchesKnown)
        XCTAssertFalse(model.connectorsOn, "the next reload shows the written value")
    }

    /// A write saved under a replaced copy with another config key does not
    /// touch today's keys: a reload under the new copy whose switch read is
    /// held across that write still shows what it read.
    func testAWriteOnTheOldConfigKeyKeepsTheNewSwitchRead() async throws {
        try "ai:\n  claude_ai:\n    connectors: true\n  other_connectors:\n    connectors: true\n"
            .write(toFile: configPath, atomically: true, encoding: .utf8)
        let registry = AgentRegistry()
        let gate = SwitchReadGate()
        let runner = GatedWriteRunner(listed: Data(Self.listedA.utf8))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath, makeRunner: makeRunner,
                                             readSwitches: gate.readSwitches)
        await model.reload()
        XCTAssertTrue(model.connectorsOn)
        let write = Task { await model.setAllEnabled(false) }
        var written = runner.asked.makeAsyncIterator()
        _ = await written.next()
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors?.configKey = "ai.other_connectors"
        registry.replace(snapshot)
        gate.arm()
        let reload = Task { await model.reload() }
        var held = gate.asked.makeAsyncIterator()
        _ = await held.next()
        runner.open()
        await write.value
        gate.open()
        await reload.value
        XCTAssertTrue(model.switchesKnown, "the old key's write does not make the new key's read older")
        XCTAssertTrue(model.connectorsOn)
        XCTAssertEqual(model.servers.map(\.name), ["Connector A"])
    }

    /// The Profile settings section reads `model.copy` in its body: a registry
    /// replace must re-render it, so the section appears or goes with no reload.
    func testReadingTheCopyObservesTheRegistry() throws {
        let registry = AgentRegistry()
        let model = AssistantConnectorsModel(copy: { AssistantConnectorsCopy.current(registry) }, dbPath: { nil },
                                             configPath: configPath)
        let changed = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = model.copy
        } onChange: {
            changed.withLock { $0 = true }
        }
        var snapshot = registry.snapshot
        let index = try XCTUnwrap(snapshot.rows.firstIndex { $0.connectors != nil })
        snapshot.rows[index].connectors = nil
        registry.replace(snapshot)
        XCTAssertTrue(changed.withLock { $0 }, "the section re-renders on a registry replace")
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
    /// Holds a switch read once armed, and says when it is held. It
    /// suspends rather than blocks: the strict one-thread pool
    /// (`make test-swift-strict-pool`) has no second thread for the write.
    final class SwitchReadGate: @unchecked Sendable {
        private let lock = NSLock()
        private var armed = 0
        private var release: CheckedContinuation<Void, Never>?
        private var opened = false
        let asked: AsyncStream<Void>
        private let askedContinuation: AsyncStream<Void>.Continuation
        init() { (asked, askedContinuation) = AsyncStream.makeStream() }
        /// The next switch read is held.
        func arm() { lock.lock(); defer { lock.unlock() }; armed += 1 }
        /// Holds the read when armed (read before the write lands, returned after it).
        func pass() async {
            lock.lock()
            guard armed > 0 else { lock.unlock(); return }
            armed -= 1
            opened = false
            lock.unlock()
            await withCheckedContinuation { continuation in
                lock.lock()
                if opened {
                    lock.unlock()
                    continuation.resume()
                    return
                }
                release = continuation
                lock.unlock()
                askedContinuation.yield()
            }
        }
        func open() {
            lock.lock()
            opened = true
            let release = self.release
            self.release = nil
            lock.unlock()
            release?.resume()
        }
        /// Reads config.yaml now; an armed read returns only once opened.
        var readSwitches: ReadSwitches {
            { path, copy in
                let switches = try AssistantConnectorSwitches.read(configPath: path, copy: copy)
                await self.pass()
                return switches
            }
        }
    }

    func testAReloadOlderThanAWriteKeepsTheWrittenSwitches() async throws {
        let gate = SwitchReadGate()
        gate.arm()
        let runner = ConfigSetRunner(configPath: configPath)
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let model = AssistantConnectorsModel(
            dbPath: { nil }, configPath: configPath, makeRunner: makeRunner, readSwitches: gate.readSwitches)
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

    /// The model's own log line names the CLI's exit status, and a new
    /// status is a new error to log; the message on screen stays the CLI's.
    func testTheListFailureLogLineNamesTheExitStatus() async throws {
        final class Lines: @unchecked Sendable {
            let lock = NSLock()
            var all: [String] = []
            func add(_ line: String) { lock.lock(); all.append(line); lock.unlock() }
        }
        let lines = Lines()
        let runner = ConfigSetRunner(
            configPath: configPath, list: .failure(CLIRunnerError.nonZeroExit(code: 1, stderr: "connector file is broken")))
        let makeRunner: @Sendable (Bool) -> (any CLIRunnerProtocol)? = { _ in runner }
        let log: (String) -> Void = { lines.add($0) }
        let model = AssistantConnectorsModel(dbPath: { nil }, configPath: configPath, makeRunner: makeRunner, log: log)
        await model.reload()
        let shown = try XCTUnwrap(model.readError)
        XCTAssertEqual(lines.all.count, 1)
        XCTAssertTrue(lines.all[0].contains("exit code 1"), lines.all[0])
        XCTAssertFalse(shown.contains("exit code"), "the message on screen is unchanged: \(shown)")
        runner.list = .failure(CLIRunnerError.nonZeroExit(code: 2, stderr: "connector file is broken"))
        await model.reload()
        XCTAssertEqual(model.readError, shown)
        XCTAssertEqual(lines.all.count, 2, "\(lines.all)")
        XCTAssertTrue(lines.all.last?.contains("exit code 2") == true, "\(lines.all)")
        await model.reload()
        XCTAssertEqual(lines.all.count, 2, "the same status again is not logged again")
    }

    /// The production runner choice: the list's runner leaves a failure to
    /// the model (no `CLILog` line), `config set`'s logs it as every caller's.
    /// The binary is missing, so no child starts; the launch failure is logged.
    /// The runs pass an explicit environment, so no login shell is probed.
    func testTheDefaultRunnerIsQuietForTheListAndLogsTheWrite() async throws {
        final class Failures: @unchecked Sendable {
            let lock = NSLock()
            var args: [[String]] = []
            func add(_ args: [String]) { lock.lock(); self.args.append(args); lock.unlock() }
        }
        let failures = Failures()
        let base = ProcessCLIRunner(binaryPath: dir.appendingPathComponent("missing-watchtower").path) { args, _, _ in
            failures.add(args)
        }
        let list = try XCTUnwrap(
            AssistantConnectorsModel.defaultRunner(base, logsFailures: false) as? ProcessCLIRunner)
        let listRun = try? await list.run(args: ["chat", "connectors", "--json"], environment: [:])
        XCTAssertNil(listRun)
        XCTAssertEqual(failures.args, [], "the list's failure is not logged by the runner")
        let write = try XCTUnwrap(
            AssistantConnectorsModel.defaultRunner(base, logsFailures: true) as? ProcessCLIRunner)
        let writeRun = try? await write.run(args: ["config", "set", "k", "v"], environment: [:])
        XCTAssertNil(writeRun)
        XCTAssertEqual(failures.args, [["config", "set", "k", "v"]])
        XCTAssertNil(AssistantConnectorsModel.defaultRunner(nil, logsFailures: true), "no CLI: no runner")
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
