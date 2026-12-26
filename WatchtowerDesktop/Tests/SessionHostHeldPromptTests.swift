import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// A covered hook-plugin session's launch through `TerminalCenter` and a fake
/// session host: the first prompt goes to its row, never into the launch.
@MainActor
final class SessionHostHeldPromptTests: XCTestCase {
    private var transports: [FakeSessionHostTransport] = []
    private var hostFeatures: [String]?
    private var folder: URL!
    private var pool: DatabasePool!
    private var path: String!
    private var client: SessionHostClient!
    private var center: TerminalCenter!
    private var held = true
    private var asked = 0
    /// Runs inside `launch-args`: what happens meanwhile.
    private var meanwhile: (() async throws -> Void)?

    override func setUpWithError() throws {
        transports = []
        hostFeatures = [SessionHostHello.pluginWatchFeature]
        held = true
        asked = 0
        meanwhile = nil
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt held \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            transport.helloFeatures = self?.hostFeatures
            self?.transports.append(transport)
            return transport
        })
        relaunchApp()
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    /// A new center over the same database: an app start.
    private func relaunchApp() {
        center = TerminalCenter(signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in }))
        center.shell = { "/bin/zsh" }
        center.sessionHost = client
        center.sessionHostDatabase = "/tmp/acme/watchtower.db"
        let pool: DatabasePool = pool
        center.runMark = { id in try pool.read { try TerminalSessionQueries.runMark($0, id: id) } }
        center.heldPrompts = .init(pool)
        center.agentLaunchArgs = { [weak self] _, _, _ in
            self?.asked += 1
            try await self?.meanwhile?()
            return AgentLaunchArgs(binary: "/opt/acme/agent", pathPrepend: "", args: [], neverRan: true, holdPrompt: self?.held == true)
        }
    }

    private func row() async throws -> TerminalSession {
        let agent = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.hookPlugin == true })
        let kind = try XCTUnwrap(TerminalSession.Kind(rawValue: agent.rawValue)), folder = folder.path
        return try await pool.write { db in
            let workbench = try TestDatabase.insertWorkbench(db, folder: folder)
            return try TerminalSessionQueries.create(db, .init(
                projectID: workbench, kind: kind, title: "s", folderPath: folder, agentSessionID: agent.session.newSessionID()
            ))
        }
    }

    private func stored(_ row: TerminalSession) async throws -> String? {
        try await pool.read { try HeldPromptQueries.held($0, id: row.id) }
    }

    private func startRun(_ row: TerminalSession, held: String? = nil) async throws {
        let id = row.id
        try await pool.write { db in
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_turns = '{"since":"2026-12-01T10:00:00.000Z"}', held_prompt = ? WHERE id = ?
                """, arguments: [held, id])
        }
    }

    private var launches: [SessionHostLaunchRequest] {
        get throws { try transports.flatMap { $0.sent(.launch) }.map { try $0.decoded(SessionHostLaunchRequest.self) } }
    }

    private func connected(_ row: TerminalSession) async throws -> (HostedTerminalSession, FakeSessionHostTransport) {
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        return (hosted, try XCTUnwrap(transports.last { !$0.sent(.launch).isEmpty }, "no launch was sent"))
    }

    /// Fails with `what` when `condition` does not hold within a minute.
    private func wait(for what: String, _ condition: @escaping @MainActor () -> Bool) async {
        let met = expectation(description: what)
        let poll = Task {
            while !condition() {
                if Task.isCancelled { return }
                await Task.yield()
            }
            met.fulfill()
        }
        await fulfillment(of: [met], timeout: 60)
        poll.cancel()
    }

    private func says(_ launch: SessionHostLaunchRequest, _ text: String) -> Bool {
        (launch.env + launch.args).contains { $0.contains(text) }
    }

    func testTheCoveredPromptIsHeldAndTheHostWatches() async throws {
        let row = try await row()
        _ = await center.launch(row, fresh: true, prompt: "Fix the build.")
        let (hosted, transport) = try await connected(row)
        let launch = try XCTUnwrap(launches.first)
        XCTAssertFalse(says(launch, "Fix the build."))
        XCTAssertEqual(launch.watch, SessionHostWatchSpec(agent: row.kind.rawValue, database: "/tmp/acme/watchtower.db"))
        var prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.")

        let key = try XCTUnwrap(hosted.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        await wait(for: "the pane takes the host's Launched") { hosted.launch == 3 }
        XCTAssertNil(hosted.takeBackPrompt, "the host has the run: the prompt is its to type")
        XCTAssertTrue(center.hostWatchedIDs.isEmpty, "a plugin watch is not a rollout watch")
        prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.")
        hosted.detachFromHost()
    }

    func testAnUncoveredPromptIsAnArgumentOnAnyHost() async throws {
        held = false
        hostFeatures = nil
        let row = try await row()
        _ = await center.launch(row, fresh: true, prompt: "Fix the build.")
        let (hosted, _) = try await connected(row)
        XCTAssertTrue(says(try XCTUnwrap(launches.first), "Fix the build."))
        XCTAssertNotNil(try launches.first?.watch, "each of its launches asks for the watch")
        let prompt = try await stored(row)
        XCTAssertNil(prompt)
        hosted.detachFromHost()
    }

    /// An older host starts nothing; the prompt waits for the start after its
    /// restart, also over an app restart, and that start sends no other.
    func testAnOlderHostRefusesAndTheNextStartSendsTheHeldPrompt() async throws {
        hostFeatures = nil
        let row = try await row()
        let mode = await center.launch(row, fresh: true, prompt: "Fix the build.")
        XCTAssertNil(mode)
        XCTAssertEqual(center.states[row.id], .unavailable("Restart Watchtower's terminal host, then start the session."))
        XCTAssertTrue(try launches.isEmpty)
        var prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.")

        relaunchApp()
        client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            transport.helloFeatures = [SessionHostHello.pluginWatchFeature]
            self?.transports.append(transport)
            return transport
        })
        center.sessionHost = client
        _ = await center.launch(row, fresh: false)
        let (hosted, _) = try await connected(row)
        XCTAssertEqual(try launches.count, 1)
        prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.")
        hosted.detachFromHost()
    }

    func testADoubleClickLaunchesAndStoresOnce() async throws {
        let row = try await row()
        async let first = center.launch(row, fresh: true, prompt: "Fix the build.")
        async let second = center.launch(row, fresh: true, prompt: "Fix the build.")
        let modes = await [first, second].compactMap { $0 }
        XCTAssertEqual(modes.count, 1)
        XCTAssertEqual(asked, 1)
        let (hosted, _) = try await connected(row)
        XCTAssertEqual(try launches.count, 1)
        hosted.detachFromHost()
    }

    /// A Go launch's run began after this one looked: its prompt is kept.
    func testARunThatBeganMeanwhileRefusesTheLaunch() async throws {
        let row = try await row()
        meanwhile = { [weak self] in try await self?.startRun(row, held: "Theirs.") }
        let mode = await center.launch(row, fresh: true, prompt: "Ours.")
        XCTAssertNil(mode)
        XCTAssertEqual(center.states[row.id], .unavailable("This session is already running."))
        XCTAssertTrue(try launches.isEmpty)
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Theirs.")
    }

    /// The other launch won in the host: the row holds its prompt again, and
    /// the pane attaches its run.
    func testARowThatAlreadyRunsGetsItsPromptBack() async throws {
        let row = try await row(), id = row.id
        try await pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET held_prompt = 'Theirs.' WHERE id = ?", arguments: [id]) }
        _ = await center.launch(row, fresh: true, prompt: "Ours.")
        let (hosted, transport) = try await connected(row)
        var prompt = try await stored(row)
        XCTAssertEqual(prompt, "Ours.")
        let back = expectation(description: "taken back")
        let takeBack = try XCTUnwrap(hosted.takeBackPrompt)
        hosted.takeBackPrompt = {
            await takeBack()
            back.fulfill()
        }
        transport.push(.json(.error, SessionHostErrorMessage(
            message: "launch: session row already running", code: SessionHostErrorMessage.rowRunning, run: "their-run"
        )))
        await fulfillment(of: [back], timeout: 60)
        prompt = try await stored(row)
        XCTAssertEqual(prompt, "Theirs.")
        XCTAssertNil(hosted.takeBackPrompt)
        hosted.detachFromHost()
    }

    /// The host dies before it answers: the prompt stays for the next start.
    func testAHostThatDiesKeepsThePrompt() async throws {
        let row = try await row()
        _ = await center.launch(row, fresh: true, prompt: "Fix the build.")
        let (hosted, transport) = try await connected(row)
        transport.push(.json(.error, SessionHostErrorMessage(message: "launch: no more processes")))
        await wait(for: "the refused launch no longer reads as running") { self.center.states[row.id] != .running }
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.")
        hosted.detachFromHost()
    }

    /// A store that fails, and a pane closed while the prompt is stored,
    /// start nothing.
    func testAStoreThatFailsStartsNothing() async throws {
        struct Full: LocalizedError { var errorDescription: String? { "disk is full" } }
        center.heldPrompts = .init(hold: { _, _, _ in throw Full() }, takeBack: { _, _ in })
        let row = try await row()
        _ = await center.launch(row, fresh: true, prompt: "Fix the build.")
        XCTAssertEqual(
            center.states[row.id], .unavailable("The first prompt could not be stored, so the session was not started: disk is full")
        )
        XCTAssertTrue(try launches.isEmpty)

        relaunchApp()
        let store = HeldPromptStore(pool)
        center.heldPrompts = .init(hold: { [weak self] id, start, text in
            let before = try await store.hold(id, start, text)
            await self?.center.close(sessionID: id)
            return before
        }, takeBack: store.takeBack)
        let closed = await center.launch(row, fresh: true, prompt: "Fix the build.")
        XCTAssertNil(closed)
        XCTAssertTrue(try launches.isEmpty)
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.", "the next start sends it")
    }
}
