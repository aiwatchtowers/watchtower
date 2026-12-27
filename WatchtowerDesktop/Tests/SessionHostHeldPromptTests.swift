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
    /// What a connection made from now on finds: no host, one that answers
    /// only what the test pushes, or one with these runs.
    private var hostGone = false
    private var hostSilent = false
    /// Connections past this many answer only what the test pushes.
    private var silentAfter: Int?
    private var listsFail = false
    /// The host is gone for every connection past this many.
    private var goneAfter: Int?
    private var hostRuns: [SessionHostSessionInfo] = []
    private var folder: URL!
    private var pool: DatabasePool!
    private var path: String!
    private var client: SessionHostClient!
    private var center: TerminalCenter!
    private var held = true
    private var asked = 0
    /// Runs inside `launch-args`: what happens meanwhile.
    private var meanwhile: (() async throws -> Void)?
    /// Runs inside the CLI's install repair before a launch.
    private var installing: (() async -> Void)?

    override func setUpWithError() throws {
        transports = []
        hostFeatures = [SessionHostHello.pluginWatchFeature]
        hostGone = false
        hostSilent = false
        silentAfter = nil
        listsFail = false
        goneAfter = nil
        hostRuns = []
        held = true
        asked = 0
        meanwhile = nil
        installing = nil
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt held \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            if let self {
                transport.helloFeatures = hostFeatures
                transport.autoReply = !hostSilent && transports.count < silentAfter ?? .max
                transport.listed = hostRuns
                if listsFail { transport.failedLists = .max }
                if hostGone || transports.count >= goneAfter ?? .max { transport.openError = SessionHostError.disconnected }
                transports.append(transport)
            }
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
        answerLaunchArgs()
    }

    private func answerLaunchArgs() {
        center.agentLaunchArgs = { [weak self] _, _, _ in
            self?.asked += 1
            try await self?.meanwhile?()
            return AgentLaunchArgs(binary: "/opt/acme/agent", pathPrepend: "", args: [], neverRan: true, holdPrompt: self?.held == true)
        }
    }

    private func row(of agent: AgentKind? = nil) async throws -> TerminalSession {
        let agent = try XCTUnwrap(agent ?? AgentKind.allCases.first { $0.row?.caps.hookPlugin == true })
        let kind = try XCTUnwrap(TerminalSession.Kind(rawValue: agent.rawValue)), folder = folder.path
        return try await pool.write { db in
            let workbench = try Int64.fetchOne(db, sql: "SELECT id FROM projects WHERE folder_path = ?", arguments: [folder])
                ?? TestDatabase.insertWorkbench(db, folder: folder)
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

    // MARK: The look before the store

    private func theirRun(_ row: TerminalSession) -> SessionHostSessionInfo {
        SessionHostSessionInfo(row: row.id, run: "their-run", pid: 5151, startedAtMs: 1, exited: false, code: nil, launch: 7)
    }

    /// Counts what is stored on a row, over the real store.
    private func countStores(_ stores: @escaping @MainActor () -> Void) {
        let store = HeldPromptStore(pool)
        center.heldPrompts = .init(hold: { id, start, text in
            stores()
            return try await store.hold(id, start, text)
        }, takeBack: store.takeBack)
    }

    /// Another launch's run came up and marked itself before this one looked:
    /// its mark is no news to the store, so the host's list tells.
    func testARunThatMarkedItselfBeforeTheLookKeepsItsPrompt() async throws {
        let row = try await row()
        try await startRun(row, held: "Theirs.")
        hostRuns = [theirRun(row)]
        var stores = 0
        countStores { stores += 1 }
        let mode = await center.launch(row, fresh: true, prompt: "Ours.")
        XCTAssertNil(mode)
        XCTAssertEqual(stores, 0, "ours is never on the row")
        XCTAssertEqual(asked, 0, "the live run's files are left alone")
        XCTAssertTrue(try launches.isEmpty)
        XCTAssertEqual(center.states[row.id], .running, "the live run is attached")
        let hosted = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
        XCTAssertEqual(hosted.key?.run, "their-run")
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Theirs.")
        hosted.detachFromHost()
    }

    private func assertUnanswered(_ row: TerminalSession, _ what: String, line: UInt = #line) throws {
        guard case let .unavailable(reason)? = center.states[row.id] else {
            return XCTFail("\(what): \(String(describing: center.states[row.id]))", line: line)
        }
        XCTAssertTrue(reason.contains("Could not ask the session host"), "\(what): \(reason)", line: line)
        XCTAssertTrue(try launches.isEmpty, what, line: line)
    }

    /// The look at the host fails: nothing starts, and the prompt of a row no
    /// run ever began on waits there, since no one else has it.
    func testALookThatFailsKeepsTheCoveredPromptAndRefusesTheLaunch() async throws {
        let failures: [(String, () -> Void)] = [
            ("the list fails", { self.listsFail = true }), ("the host is gone", { self.hostGone = true })
        ]
        for (name, fail) in failures {
            try tearDownAndSetUp()
            let row = try await row()
            fail()
            let mode = await center.launch(row, fresh: true, prompt: "Ours.")
            XCTAssertNil(mode, name)
            try assertUnanswered(row, name)
            var prompt = try await stored(row)
            XCTAssertEqual(prompt, "Ours.", name)

            listsFail = false
            hostGone = false
            _ = await center.launch(row, fresh: false)
            let (hosted, _) = try await connected(row)
            XCTAssertEqual(try launches.count, 1, "\(name): the next start goes")
            prompt = try await stored(row)
            XCTAssertEqual(prompt, "Ours.", "\(name): with the prompt for the host to type")
            hosted.detachFromHost()
        }
    }

    /// With a mark, or one that cannot be read, the row may run: its prompt
    /// is that run's.
    func testALookThatFailsStoresNothingOnARowThatRanBefore() async throws {
        struct Unread: Error {}
        for readable in [true, false] {
            try tearDownAndSetUp()
            let row = try await row()
            if readable { try await startRun(row) } else { center.runMark = { _ in throw Unread() } }
            listsFail = true
            let mode = await center.launch(row, fresh: true, prompt: "Ours.")
            XCTAssertNil(mode)
            try assertUnanswered(row, "readable: \(readable)")
            XCTAssertEqual(asked, 0)
            let prompt = try await stored(row)
            XCTAssertNil(prompt)
        }
    }

    /// The look failed and a run begins before the store: it keeps its prompt.
    func testARunThatBeginsAfterALookThatFailedKeepsItsPrompt() async throws {
        let row = try await row()
        listsFail = true
        meanwhile = { [weak self] in try await self?.startRun(row, held: "Theirs.") }
        let mode = await center.launch(row, fresh: true, prompt: "Ours.")
        XCTAssertNil(mode)
        XCTAssertEqual(center.states[row.id], .unavailable("This session is already running."))
        XCTAssertTrue(try launches.isEmpty)
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Theirs.")
    }

    /// A session Watchman does not cover holds no prompt: refused all the same.
    func testALookThatFailsRefusesAnUncoveredLaunch() async throws {
        held = false
        listsFail = true
        let row = try await row()
        let mode = await center.launch(row, fresh: true, prompt: "Ours.")
        XCTAssertNil(mode)
        try assertUnanswered(row, "uncovered")
        let prompt = try await stored(row)
        XCTAssertNil(prompt)
    }

    /// The pane closed while the host lists: its run is not attached.
    func testAPaneClosedDuringTheLookAttachesNothing() async throws {
        let row = try await row()
        hostSilent = true
        let launch = Task { await self.center.launch(row, fresh: true, prompt: "Ours.") }
        await wait(for: "the host is asked") { self.transports.last?.sent(.hello).isEmpty == false }
        let question = try XCTUnwrap(transports.last)
        question.push(hello([SessionHostHello.pluginWatchFeature]))
        await wait(for: "the host is asked for its runs") { !question.sent(.list).isEmpty }
        await center.close(sessionID: row.id)
        question.push(.json(.listed, SessionHostListResponse(sessions: [theirRun(row)])))
        let mode = await launch.value
        XCTAssertNil(mode)
        XCTAssertNotEqual(center.states[row.id], .running)
        XCTAssertNil(center.process(for: row.id))
        let prompt = try await stored(row)
        XCTAssertNil(prompt)
    }

    /// Another agent's launch reads no mark and asks the host nothing more.
    func testAnotherAgentsLaunchLooksAtNothing() async throws {
        let other = AgentKind.allCases.first {
            guard let caps = $0.row?.caps else { return false }
            return caps.launchViaCLI && !caps.hookPlugin && !caps.preparesSession
        }
        let row = try await row(of: XCTUnwrap(other))
        held = false
        var marks = 0
        center.runMark = { _ in marks += 1; return "" }
        _ = await center.launch(row, fresh: true, prompt: "Fix the build.")
        let (hosted, _) = try await connected(row)
        XCTAssertEqual(marks, 0)
        XCTAssertTrue(transports.allSatisfy { $0.sent(.list).isEmpty })
        hosted.detachFromHost()
    }

    /// Go trims it away (`openingText`): neither held nor an argument.
    func testABlankPromptIsNone() async throws {
        for covered in [true, false] {
            try tearDownAndSetUp()
            held = covered
            let row = try await row()
            let mode = await center.launch(row, fresh: true, prompt: " \n\t ")
            guard case .newAgent(_, _, prompt: nil)? = mode else { return XCTFail("\(String(describing: mode))") }
            let (hosted, _) = try await connected(row)
            let prompt = try await stored(row)
            XCTAssertNil(prompt)
            hosted.detachFromHost()
        }
    }

    /// Another run of the row came up in this app once the prompt was stored:
    /// `start` leaves it, and the row holds that run's prompt again.
    func testARunThatCameUpAfterTheStoreGetsItsPromptBack() async throws {
        let row = try await row(), id = row.id
        try await pool.write { try $0.execute(sql: "UPDATE terminal_sessions SET held_prompt = 'Theirs.' WHERE id = ?", arguments: [id]) }
        let store = HeldPromptStore(pool), info = theirRun(row)
        var onRow: String?
        center.heldPrompts = .init(hold: { [weak self] id, start, text in
            let before = try await store.hold(id, start, text)
            onRow = try await self?.stored(row)
            self?.center.adopt(row, info: info)
            return before
        }, takeBack: store.takeBack)
        let mode = await center.launch(row, fresh: true, prompt: "Ours.")
        XCTAssertNil(mode)
        XCTAssertEqual(onRow, "Ours.")
        XCTAssertTrue(try launches.isEmpty)
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Theirs.")
        (center.process(for: id) as? HostedTerminalSession)?.detachFromHost()
    }

    // MARK: A slow host

    private func hello(_ features: [String]?) -> SessionHostFrame {
        .json(.helloOK, SessionHostHello(version: SessionHostHello.protocolVersion, pid: 99, features: features))
    }

    private func otherAgentsRow() async throws -> TerminalSession {
        try await row(of: XCTUnwrap(AgentKind.allCases.first {
            guard let caps = $0.row?.caps else { return false }
            return caps.launchViaCLI && !caps.hookPlugin && !caps.preparesSession
        }))
    }

    /// The host answers long after a request's 2 s: the launch still goes,
    /// and another agent's launch does not wait for it.
    func testALaunchWaitsForASlowHostAndHoldsUpNoOther() async throws {
        let row = try await row()
        var waits: [Duration] = []
        client.answerSleep = { limit in
            waits.append(limit)
            // The time is not over before the launch cancels it.
            while !Task.isCancelled { await Task.yield() }
        }
        hostSilent = true
        let slow = Task { await self.center.launch(row, fresh: true, prompt: "Fix the build.") }
        await wait(for: "the host is asked") { self.transports.last?.sent(.hello).isEmpty == false }
        let question = try XCTUnwrap(transports.last)
        hostSilent = false

        let other = try await otherAgentsRow()
        _ = await center.launch(other, fresh: false)
        let (otherPane, _) = try await connected(other)
        XCTAssertEqual(try launches.map(\.row), [other.id], "the other launch is through, this one waits")

        question.push(hello([SessionHostHello.pluginWatchFeature]))
        await wait(for: "its runs are asked for") { !question.sent(.list).isEmpty }
        question.push(.json(.listed, SessionHostListResponse(sessions: [])))
        let mode = await slow.value
        XCTAssertNotNil(mode)
        let (hosted, _) = try await connected(row)
        XCTAssertEqual(try launches.map(\.row), [other.id, row.id])
        XCTAssertEqual(waits.first, .seconds(10))
        XCTAssertGreaterThan(SessionHostClient.launchAnswerTimeout, SessionHostClient.replyTimeout)
        hosted.detachFromHost()
        otherPane.detachFromHost()
    }

    /// No answer in that time either: the launch is refused, not left waiting.
    func testAHostThatNeverAnswersRefusesTheLaunch() async throws {
        let row = try await row()
        client.answerSleep = { _ in }
        hostSilent = true
        let mode = await center.launch(row, fresh: true, prompt: "Fix the build.")
        XCTAssertNil(mode)
        try assertUnanswered(row, "silent")
        let prompt = try await stored(row)
        XCTAssertEqual(prompt, "Fix the build.")
    }

    /// The control connection's hello is not answered yet: the launch asks on
    /// a connection of its own.
    func testALaunchDuringTheFirstConnectAsksForItself() async throws {
        let row = try await row()
        hostSilent = true
        let connecting = Task { await self.client.ensureRunning() }
        await wait(for: "the hello goes out") { self.transports.first?.sent(.hello).isEmpty == false }
        hostSilent = false
        _ = await center.launch(row, fresh: false)
        XCTAssertEqual(center.states[row.id], .running)
        let (hosted, _) = try await connected(row)
        transports[0].push(hello([SessionHostHello.pluginWatchFeature]))
        _ = await connecting.value
        hosted.detachFromHost()
    }

    /// The host before knew the plugin watch; the one that took its place
    /// does not.
    func testAnOlderHostIsNotTakenForTheLast() async throws {
        let row = try await row()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        XCTAssertEqual(client.hostFeatures, [SessionHostHello.pluginWatchFeature])
        hostFeatures = nil
        _ = await center.launch(row, fresh: false)
        XCTAssertEqual(center.states[row.id], .unavailable("Restart Watchtower's terminal host, then start the session."))
        XCTAssertTrue(try launches.isEmpty)
    }

    // MARK: Start fresh

    /// What Start fresh replaces on the row, with the owner's lines.
    private func contents(_ row: TerminalSession) async throws -> [String?] {
        let id = row.id
        return try await pool.read { db in
            let columns = try XCTUnwrap(Row.fetchOne(db, sql: """
                SELECT agent_session_id, agent_transcript_path, agent_turns, held_prompt, hook_plugin_at FROM terminal_sessions WHERE id = ?
                """, arguments: [id]))
            let lines = try String.fetchAll(
                db, sql: "SELECT line || ' ' || delivery FROM watchman_lines WHERE session_id = ? ORDER BY id", arguments: [id]
            )
            return columns.databaseValues.map { String.fromDatabaseValue($0) } + lines
        }
    }

    /// A row with a conversation, both marks, an unsent prompt and the
    /// owner's line in it.
    private func usedRow() async throws -> TerminalSession {
        let row = try await row(), id = row.id
        return try await pool.write { db in
            try db.execute(sql: """
                UPDATE terminal_sessions SET agent_transcript_path = '/tmp/acme/log', agent_turns = '{"since":"2026-12-01T10:00:00.000Z"}',
                    hook_plugin_at = '2026-12-01T10:00:01.000Z', held_prompt = ? WHERE id = ?
                """, arguments: ["Work.\n\nThe owner did it: Sign in.", id])
            try db.execute(sql: """
                INSERT INTO watchman_lines (session_id, line, created_at, delivered_at, delivery)
                VALUES (?, 'The owner did it: Sign in.', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z', 'opened')
                """, arguments: [id])
            return try XCTUnwrap(TerminalSessionQueries.fetch(db, id: id))
        }
    }

    private func viewModel() throws -> WorkbenchesViewModel {
        let runner = FakeCLIRunner()
        runner.onRun = { [weak self] args in
            if args.contains("ensure-install") { await self?.installing?() }
        }
        let vm = WorkbenchesViewModel(
            dbPool: pool, cli: WorkbenchCLI(runner: runner),
            defaults: try XCTUnwrap(UserDefaults(suiteName: "SessionHostHeldPromptTests-\(UUID().uuidString)")), terminalCenter: center
        )
        answerLaunchArgs() // the view model wired its own CLI
        return vm
    }

    /// Whatever refuses its launch, Start fresh leaves the row as it was.
    func testARefusedStartFreshGivesTheRowBack() async throws {
        struct Broken: LocalizedError { var errorDescription: String? { "broken" } }
        let refusals: [(String, @MainActor () async throws -> Void)] = [
            ("the host is older than the plugin watch", {
                self.hostFeatures = nil
                self.transports.forEach { $0.hangUp() }
            }),
            ("the host is gone", {
                self.hostGone = true
                self.transports.forEach { $0.hangUp() }
            }),
            ("launch-args fails", { throw Broken() }),
            ("the folder is gone", { try FileManager.default.removeItem(at: self.folder) })
        ]
        for (name, refusal) in refusals {
            try tearDownAndSetUp()
            let row = try await usedRow(), before = try await contents(row)
            meanwhile = {
                let now = try await self.contents(row)
                XCTAssertNotEqual(now, before, "\(name): Start fresh has replaced it by now")
                try await refusal()
            }
            let vm = try viewModel()
            await vm.startFresh(row, placement: .inPlace)
            XCTAssertEqual(asked, 1, name)
            XCTAssertTrue(try launches.isEmpty, name)
            guard case .unavailable? = center.states[row.id] else { return XCTFail("\(name): \(String(describing: center.states[row.id]))") }
            let after = try await contents(row)
            XCTAssertEqual(after, before, name)
            XCTAssertTrue(center.freshStartHooks.isEmpty, name)
            XCTAssertTrue(center.unsettledFreshStarts.isEmpty, name)
        }
    }

    private func tearDownAndSetUp() throws {
        try? FileManager.default.removeItem(at: folder)
        TestDatabase.cleanup(path: path)
        try setUpWithError()
    }

    func testAPaneClosedDuringStartFreshGivesTheRowBack() async throws {
        let row = try await usedRow(), before = try await contents(row)
        meanwhile = { await self.center.close(sessionID: row.id) }
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        XCTAssertTrue(try launches.isEmpty)
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        XCTAssertTrue(center.unsettledFreshStarts.isEmpty)
    }

    /// Either way to quit gives the row back before the app goes.
    func testAQuitDuringStartFreshGivesTheRowBack() async throws {
        for keepsSessions in [true, false] {
            try tearDownAndSetUp()
            let row = try await usedRow(), before = try await contents(row)
            var atQuit: [String?] = []
            meanwhile = {
                if keepsSessions { await self.center.detachAll() } else { await self.center.closeAll() }
                XCTAssertTrue(self.center.unsettledFreshStarts.isEmpty, "the quit does not wait for launch-args")
                atQuit = try await self.contents(row)
            }
            let vm = try viewModel()
            await vm.startFresh(row, placement: .inPlace)
            XCTAssertEqual(atQuit, before, "keeps sessions: \(keepsSessions)")
            XCTAssertTrue(try launches.isEmpty)
        }
    }

    /// Go reopened the row meanwhile and its run began: that run owns the row,
    /// whether Start fresh's launch then fails or the host refuses it.
    func testTheUndoLeavesANewerLaunch() async throws {
        struct Broken: Error {}
        for fails in [true, false] {
            try tearDownAndSetUp()
            let row = try await usedRow(), id = row.id, before = try await contents(row)
            var newer: [String?] = []
            meanwhile = {
                // Go's reopen and its run's mark (`workbench run-started`).
                try await self.pool.write { db in
                    try db.execute(sql: """
                        UPDATE terminal_sessions SET launch_gen = launch_gen + 1, agent_turns = '{"since":"2026-12-02T10:00:00.000Z"}'
                        WHERE id = ?
                        """, arguments: [id])
                }
                self.hostRuns = [self.theirRun(row)]
                newer = try await self.contents(row)
                if fails { throw Broken() }
            }
            let vm = try viewModel()
            await vm.startFresh(row, placement: .inPlace)
            if !fails {
                let (hosted, transport) = try await connected(row)
                transport.push(rowRunning("their-run"))
                await wait(for: "the newer run is shown") { hosted.key?.run == "their-run" }
                XCTAssertEqual(try launches.count, 1, "it is not stopped for another try")
                hosted.detachFromHost()
            }
            let after = try await contents(row)
            XCTAssertEqual(after, newer)
            XCTAssertNotEqual(after, before)
            XCTAssertTrue(center.unsettledFreshStarts.isEmpty)
        }
    }

    private func rowRunning(_ run: String) -> SessionHostFrame {
        .json(.error, SessionHostErrorMessage(
            message: "launch: session row already running", code: SessionHostErrorMessage.rowRunning, run: run
        ))
    }

    private func settled(_ row: TerminalSession) async {
        await wait(for: "Start fresh is settled") { self.center.unsettledFreshStarts[row.id] == nil }
    }

    /// The host answers the first launch with an error of any other kind.
    func testAStartFreshTheHostCannotLaunchGivesTheRowBack() async throws {
        let row = try await usedRow(), before = try await contents(row)
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (hosted, transport) = try await connected(row)
        transport.push(.json(.error, SessionHostErrorMessage(message: "launch: no more processes")))
        await settled(row)
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        XCTAssertNotEqual(center.states[row.id], .running)
        hosted.detachFromHost()
    }

    /// The host is gone once the pane has the launch: it never goes out.
    func testAStartFreshWhoseLaunchNeverWentOutGivesTheRowBack() async throws {
        let row = try await usedRow(), before = try await contents(row)
        goneAfter = 2 // the stop's list and the launch's features
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        await settled(row)
        XCTAssertTrue(try launches.isEmpty)
        XCTAssertGreaterThan(transports.count, 2, "the pane did try")
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        guard case .exited? = center.states[row.id] else { return XCTFail("\(String(describing: center.states[row.id]))") }
    }

    /// The launch went out and its answer was lost: the run may live, so the
    /// row stays Start fresh's until the host says that it has no such run.
    func testAStartFreshWithoutAnAnswerWaitsForTheHost() async throws {
        let row = try await usedRow(), before = try await contents(row)
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (hosted, transport) = try await connected(row)
        let pending = try await contents(row)
        listsFail = true
        transport.hangUp()
        await wait(for: "the host's list fails") { self.transports.contains { !$0.sent(.list).isEmpty && $0.failedLists < .max } }
        XCTAssertNotNil(center.unsettledFreshStarts[row.id])
        await vm.open(row, placement: .inPlace)
        let meanwhile = try await contents(row)
        XCTAssertEqual(meanwhile, pending, "no undo while the run may live")

        listsFail = false
        transports.forEach { $0.failedLists = 0 }
        await settled(row)
        XCTAssertEqual(try launches.count, 1)
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        hosted.detachFromHost()
    }

    /// The pane's Start, pressed while Start fresh waits for `launch-args`,
    /// neither launches nor takes the row from the undo.
    func testStartPressedWhileStartFreshWaitsWritesNothing() async throws {
        struct Broken: Error {}
        let row = try await usedRow(), before = try await contents(row)
        let vm = try viewModel()
        meanwhile = {
            self.meanwhile = nil
            XCTAssertNil(self.center.states[row.id], "the pane shows the Start button")
            await vm.open(row, placement: .inPlace)
            throw Broken()
        }
        await vm.startFresh(row, placement: .inPlace)
        XCTAssertEqual(asked, 1)
        XCTAssertTrue(try launches.isEmpty, "neither press started anything")
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        XCTAssertTrue(center.unsettledFreshStarts.isEmpty)
    }

    func testASecondStartFreshWhileTheFirstWaitsDoesNothing() async throws {
        struct Broken: Error {}
        let row = try await usedRow(), before = try await contents(row)
        let vm = try viewModel()
        meanwhile = {
            self.meanwhile = { throw Broken() }
            await vm.startFresh(row, placement: .inPlace)
            throw Broken()
        }
        await vm.startFresh(row, placement: .inPlace)
        XCTAssertEqual(asked, 1)
        XCTAssertTrue(try launches.isEmpty, "neither press started anything")
        let after = try await contents(row)
        XCTAssertEqual(after, before)
    }

    /// The first one's run is up but its agent has not started: the second
    /// stops it, waits for its undo, and so replaces the row's real contents.
    func testAStartFreshOverTheLastOnesRunWaitsUntilItIsSettled() async throws {
        let row = try await usedRow(), before = try await contents(row)
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (first, transport) = try await connected(row)
        let key = try XCTUnwrap(first.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 0, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        await wait(for: "the first run is up") { first.launch == 3 }
        XCTAssertNotNil(center.unsettledFreshStarts[row.id], "no mark yet")

        let again = Task { await vm.startFresh(row, placement: .inPlace) }
        await wait(for: "the first run is stopped") { self.transports.contains { !$0.sent(.stop).isEmpty } }
        transport.push(.json(.exit, SessionHostExit(code: 1)))
        await again.value
        let (second, later) = try await connected(row)
        XCTAssertEqual(try launches.count, 2)
        later.push(.json(.error, SessionHostErrorMessage(message: "launch: no more processes")))
        await settled(row)
        let after = try await contents(row)
        XCTAssertEqual(after, before, "what was there before the first")
        second.detachFromHost()
    }

    /// The run marked itself and ended: Start fresh's conversation stays.
    func testAStartFreshWhoseRunMarkedItselfStays() async throws {
        let row = try await usedRow(), id = row.id
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (hosted, transport) = try await connected(row)
        let key = try XCTUnwrap(hosted.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 0, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        try await pool.write { db in
            try db.execute(
                sql: "UPDATE terminal_sessions SET agent_turns = '{\"since\":\"2026-12-03T10:00:00.000Z\"}' WHERE id = ?", arguments: [id]
            )
        }
        let started = try await contents(row)
        transport.push(.json(.exit, SessionHostExit(code: 0)))
        await settled(row)
        let after = try await contents(row)
        XCTAssertEqual(after, started)
    }

    /// The row's earlier runs cannot be stopped: nothing is written, and the
    /// next press is free to go.
    func testAStartFreshThatCannotStopTheEarlierRunIsOver() async throws {
        let row = try await usedRow(), before = try await contents(row)
        hostGone = true
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        XCTAssertEqual(asked, 0)
        XCTAssertTrue(center.unsettledFreshStarts.isEmpty)
    }

    func testAStartFreshThatStartedIsNotUndone() async throws {
        let row = try await usedRow(), before = try await contents(row)
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (hosted, _) = try await connected(row)
        let after = try await contents(row)
        XCTAssertNotEqual(after[0], before[0], "a new conversation")
        XCTAssertNil(after[3], "with no prompt")
        XCTAssertEqual(after.last, "The owner did it: Sign in. ", "its line waits again")
        hosted.detachFromHost()
    }

    /// The host answers `row_running`, and is an older one by the time the
    /// retry asks: nothing is launched there, and the row is given back.
    func testTheStartFreshRetryAsksTheHostAgain() async throws {
        let row = try await usedRow(), before = try await contents(row)
        meanwhile = {
            guard self.asked == 2 else { return }
            self.hostFeatures = nil
        }
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (hosted, transport) = try await connected(row)
        transport.push(.json(.error, SessionHostErrorMessage(
            message: "launch: session row already running", code: SessionHostErrorMessage.rowRunning, run: "wake-run"
        )))
        await wait(for: "the retry ends") { self.center.states[row.id] != .running }
        XCTAssertEqual(asked, 2)
        XCTAssertEqual(try launches.count, 1, "no launch on a host that would not type the prompt")
        let pool: DatabasePool = pool
        await wait(for: "the undo") { (try? pool.read { try HeldPromptQueries.held($0, id: row.id) })?.isEmpty == false }
        let after = try await contents(row)
        XCTAssertEqual(after, before)
        hosted.detachFromHost()
    }

    // MARK: Closed on its way out (#3664)

    /// Where a Start fresh can be when the owner closes the row, deletes it
    /// or quits: every step it waits at, from the press to the host's answer.
    private enum Phase: CaseIterable {
        case stoppingOldRuns, replacingTheRow, beforeLaunch, installCheck, launchArgs, launchUnsent, launchSent
    }

    private enum Ending: CaseIterable { case close, delete, quit, quitKeepingSessions }

    /// Holds the next press of Start fresh at `phase`: `reached` once it is
    /// there, `goOn` lets it go.
    private func hold(
        _ phase: Phase, _ row: TerminalSession, _ vm: WorkbenchesViewModel
    ) async -> (reached: @MainActor () -> Bool, goOn: @MainActor () async -> Void) {
        var released = false
        let release: @MainActor () async -> Void = { released = true }
        let waitForRelease: @MainActor () async -> Void = { while !released { await Task.yield() } }
        switch phase {
        case .stoppingOldRuns:
            hostSilent = true
            return ({ self.transports.last?.sent(.hello).isEmpty == false }, {
                self.hostSilent = false
                for question in self.transports where !question.sent(.hello).isEmpty {
                    question.push(self.hello([SessionHostHello.pluginWatchFeature]))
                    question.push(.json(.listed, SessionHostListResponse(sessions: [])))
                }
            })
        case .replacingTheRow:
            let gate = DispatchSemaphore(value: 0), pool: DatabasePool = pool
            let entered = expectation(description: "the database is busy")
            Task.detached {
                try await pool.write { _ in
                    entered.fulfill()
                    _ = gate.wait(timeout: .now() + 60)
                }
            }
            await fulfillment(of: [entered], timeout: 60)
            return ({ self.center.unsettledFreshStarts[row.id]?.wrote == true }, { gate.signal() })
        case .beforeLaunch:
            var waits = false
            vm.hostReattach = Task {
                while self.center.freshStartHooks[row.id] == nil { await Task.yield() }
                waits = true
                await waitForRelease()
            }
            return ({ waits }, release)
        case .installCheck:
            // Another workbench's install in the folder: the CLI repairs it.
            let settings = folder.appendingPathComponent(".claude/settings.local.json")
            let hook = "wt workbench session-state --workbench 999"
            XCTAssertNoThrow(try FileManager.default.createDirectory(
                at: settings.deletingLastPathComponent(), withIntermediateDirectories: true
            ))
            XCTAssertNoThrow(try Data(#"{"hooks":{"UserPromptSubmit":[{"hooks":[{"command":"\#(hook)"}]}]}}"#.utf8).write(to: settings))
            var waits = false
            installing = {
                waits = true
                await waitForRelease()
            }
            return ({ waits }, release)
        case .launchArgs:
            var waits = false
            meanwhile = {
                waits = true
                await waitForRelease()
            }
            return ({ waits }, release)
        case .launchUnsent:
            silenceThePane()
            return ({ self.paneAsks }, { self.answerThePane() })
        case .launchSent:
            return ({
                guard let hosted = self.center.process(for: row.id) as? HostedTerminalSession, hosted.key != nil,
                      self.transports.contains(where: { !$0.sent(.launch).isEmpty }) else { return false }
                hosted.sleep = { _ in await waitForRelease() }
                return true
            }, release)
        }
    }

    /// After `launch-args` the host answers what the launch asks, then no
    /// more: the pane's own question waits.
    private func silenceThePane() {
        meanwhile = { self.silentAfter = self.transports.count + 1 }
    }

    private var paneAsks: Bool {
        guard let silentAfter, transports.count > silentAfter, let last = transports.last else { return false }
        return !last.sent(.hello).isEmpty
    }

    private func answerThePane() {
        transports.last?.push(hello([SessionHostHello.pluginWatchFeature]))
        silentAfter = nil
    }

    private func end(_ ending: Ending, _ row: TerminalSession, _ vm: WorkbenchesViewModel) async {
        switch ending {
        case .close: await center.close(sessionID: row.id)
        case .delete: await vm.delete(row)
        case .quit: await center.closeAll()
        case .quitKeepingSessions: await center.detachAll()
        }
    }

    private func launchGen(_ row: TerminalSession) async throws -> Int64? {
        try await pool.read { try Int64.fetchOne($0, sql: "SELECT launch_gen FROM terminal_sessions WHERE id = ?", arguments: [row.id]) }
    }

    /// Until its Launch goes out, whatever ends the row's pane or the app ends
    /// the Start fresh: nothing starts, and the row is as it was.
    func testAStartFreshIsCancelledInEveryPhaseBeforeItsLaunch() async throws {
        for otherAgent in [false, true] {
            for phase in Phase.allCases where phase != .launchSent {
                // Another agent's pane asks nothing of the host by itself.
                if otherAgent, phase == .launchUnsent { continue }
                for ending in Ending.allCases {
                    let name = "\(phase), \(ending), another agent: \(otherAgent)"
                    try tearDownAndSetUp()
                    held = !otherAgent
                    let row = otherAgent ? try await otherAgentsRow() : try await usedRow()
                    let before = try await contents(row), gen = try await launchGen(row)
                    let vm = try viewModel()
                    let step = await hold(phase, row, vm)
                    let press = Task { await vm.startFresh(row, placement: .inPlace) }
                    await wait(for: "\(name): the phase", step.reached)
                    let claim = try XCTUnwrap(center.unsettledFreshStarts[row.id], name)
                    let pane = center.process(for: row.id) as? HostedTerminalSession
                    let ended = Task { await self.end(ending, row, vm) }
                    if phase == .replacingTheRow {
                        await wait(for: "\(name): the cancel") { claim.cancelled }
                        await step.goOn()
                        await ended.value
                    } else {
                        await ended.value
                        if ending == .quit || ending == .quitKeepingSessions {
                            let atQuit = try await contents(row)
                            XCTAssertEqual(atQuit, before, "\(name): before the app goes")
                        }
                        await step.goOn()
                    }
                    await press.value
                    await pane?.connecting?.value
                    await (center.process(for: row.id) as? HostedTerminalSession)?.connecting?.value
                    await settled(row)

                    XCTAssertTrue(try launches.isEmpty, name)
                    let after = try await contents(row)
                    XCTAssertEqual(after, before, name)
                    if phase == .stoppingOldRuns || phase == .replacingTheRow {
                        let now = try await launchGen(row)
                        XCTAssertEqual(now, gen, "\(name): the row was not written")
                    }
                    XCTAssertNil(center.process(for: row.id), name)
                    XCTAssertTrue(center.freshStartHooks.isEmpty, name)
                    XCTAssertTrue(center.nextFreshStarts.isEmpty, name)
                    guard ending == .close else { continue }
                    meanwhile = nil
                    installing = nil
                    vm.hostReattach = nil
                    await vm.startFresh(row, placement: .inPlace)
                    let (hosted, _) = try await connected(row)
                    XCTAssertEqual(try launches.count, 1, "\(name): the next press starts it")
                    hosted.detachFromHost()
                }
            }
        }
    }

    /// Once its Launch went out a run may live: the row keeps Start fresh's
    /// conversation, and is free again in bounded time.
    func testAStartFreshClosedAfterItsLaunchKeepsTheRow() async throws {
        for ending in Ending.allCases {
            try tearDownAndSetUp()
            let row = try await usedRow(), before = try await contents(row)
            let vm = try viewModel()
            let step = await hold(.launchSent, row, vm)
            await vm.startFresh(row, placement: .inPlace)
            await wait(for: "\(ending): the launch", step.reached)
            let sent = try await contents(row)
            XCTAssertNotEqual(sent, before)
            await end(ending, row, vm)
            XCTAssertEqual(center.unsettledFreshStarts.isEmpty, ending == .quitKeepingSessions, "\(ending)")
            await step.goOn()
            await settled(row)
            let after = try await contents(row)
            XCTAssertEqual(after, sent, "\(ending)")
            XCTAssertEqual(try launches.count, 1, "\(ending)")
        }
    }

    /// The host has a closed Start fresh's Launch and never answers: a reopen
    /// says that it still ends, then the row is free without an app restart.
    /// A run that comes after all is hung up.
    func testAClosedStartFreshTheHostNeverAnswersFreesTheRow() async throws {
        let row = try await usedRow(), project = try XCTUnwrap(row.projectID)
        let vm = try viewModel()
        var signals: [String] = []
        client.signalGroup = { pid, signal in signals.append("\(pid) \(signal)") }
        let step = await hold(.launchSent, row, vm)
        await vm.startFresh(row, placement: .inPlace)
        await wait(for: "the launch", step.reached)
        let (hosted, transport) = try await connected(row)
        await center.close(sessionID: row.id)
        await vm.open(row, placement: .inPlace)
        XCTAssertEqual(vm.sessionErrors[project], WorkbenchesViewModel.startFreshEndingReason)
        XCTAssertEqual(try launches.count, 1)

        await step.goOn()
        await settled(row)
        await vm.open(row, placement: .inPlace)
        let (second, _) = try await connected(row)
        XCTAssertEqual(try launches.count, 2, "the owner can start it again")
        XCTAssertNil(vm.sessionErrors[project])

        let key = try XCTUnwrap(hosted.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        XCTAssertEqual(signals, ["5150 \(SIGHUP)"])
        second.detachFromHost()
    }

    /// The host refuses the closed launch only after the owner started the row
    /// again: that run is neither attached by the closed pane nor hung up.
    func testALateRefusalOfAReleasedStartFreshLeavesTheNextRunAlone() async throws {
        let row = try await usedRow()
        let vm = try viewModel()
        var signals: [String] = []
        client.signalGroup = { pid, signal in signals.append("\(pid) \(signal)") }
        let step = await hold(.launchSent, row, vm)
        await vm.startFresh(row, placement: .inPlace)
        await wait(for: "the launch", step.reached)
        let (hosted, transport) = try await connected(row)
        await center.close(sessionID: row.id)
        await step.goOn()
        await settled(row)
        await vm.open(row, placement: .inPlace)
        let (second, _) = try await connected(row)
        let next = try XCTUnwrap(second.key)
        XCTAssertNotEqual(next.run, hosted.key?.run)

        transport.push(.json(.error, SessionHostErrorMessage(
            message: "launch: session row \(next.row) already running", code: SessionHostErrorMessage.rowRunning, run: next.run
        )))
        await hosted.connecting?.value
        for attached in transports where !attached.sent(.attach).isEmpty {
            attached.push(.json(.attached, SessionHostSessionInfo(
                row: next.row, run: next.run, pid: 777, startedAtMs: 1, exited: false, code: nil
            )))
        }
        XCTAssertEqual(signals, [])
        XCTAssertTrue(transports.allSatisfy { $0.sent(.attach).isEmpty })
        second.detachFromHost()
    }

    /// Its run is up, unmarked, and does not end when it is stopped.
    func testAClosedStartFreshWhoseRunDoesNotEndFreesTheRow() async throws {
        let row = try await usedRow()
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let (hosted, transport) = try await connected(row)
        let key = try XCTUnwrap(hosted.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 0, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        await wait(for: "the run is up") { hosted.launch == 3 }
        let started = try await contents(row)
        hosted.sleep = { _ in await Task.yield() }
        await center.close(sessionID: row.id)
        await settled(row)
        let after = try await contents(row)
        XCTAssertEqual(after, started)
    }

    /// A second press waits for the first one's run to end: a close cancels it.
    func testAPressThatWaitsForTheLastOneIsCancelledToo() async throws {
        for ending in Ending.allCases {
            try tearDownAndSetUp()
            let row = try await usedRow()
            let vm = try viewModel()
            let step = await hold(.launchSent, row, vm)
            await vm.startFresh(row, placement: .inPlace)
            await wait(for: "\(ending): the launch", step.reached)
            let first = try await contents(row)
            let again = Task { await vm.startFresh(row, placement: .inPlace) }
            await wait(for: "\(ending): the second press") {
                self.center.nextFreshStarts[row.id] != nil && self.center.process(for: row.id) == nil
            }
            await end(ending, row, vm)
            await step.goOn()
            await again.value
            await settled(row)
            let after = try await contents(row)
            XCTAssertEqual(after, first, "\(ending)")
            XCTAssertEqual(try launches.count, 1, "\(ending)")
            XCTAssertTrue(center.nextFreshStarts.isEmpty)
        }
    }

    /// A pane closed while its launch still waits for the host launches
    /// nothing; its stored first prompt waits for the next start.
    func testAnOrdinaryLaunchClosedBeforeItIsSentKeepsItsPrompt() async throws {
        for ending in Ending.allCases {
            try tearDownAndSetUp()
            let row = try await row()
            let vm = try viewModel()
            silenceThePane()
            _ = await center.launch(row, fresh: true, prompt: "Fix the build.")
            await wait(for: "\(ending): the pane asks") { self.paneAsks }
            let pane = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
            await end(ending, row, vm)
            answerThePane()
            await pane.connecting?.value
            XCTAssertTrue(try launches.isEmpty, "\(ending)")
            var prompt = try await stored(row)
            XCTAssertEqual(prompt, "Fix the build.", "\(ending)")

            meanwhile = nil
            _ = await center.launch(row, fresh: false)
            let (hosted, _) = try await connected(row)
            XCTAssertEqual(try launches.count, 1, "\(ending)")
            prompt = try await stored(row)
            XCTAssertEqual(prompt, "Fix the build.", "\(ending): for the host to type")
            hosted.detachFromHost()
        }
    }

    /// Only a launch, and the stop a launch waits for, give a slow host more
    /// than a request's time.
    func testAStopWaitsForASlowHostOnlyBeforeALaunch() async throws {
        let row = try await usedRow()
        var waits: [Duration] = []
        client.answerSleep = { limit in
            waits.append(limit)
            while !Task.isCancelled { await Task.yield() }
        }
        let plain = await center.stopLiveHostRuns(of: row.id, session: row)
        XCTAssertNil(plain)
        XCTAssertEqual(waits, [])
        let patient = await center.stopLiveHostRuns(of: row.id, session: row, patient: true)
        XCTAssertNil(patient)
        await wait(for: "the wait began") { !waits.isEmpty } // the answer may come first
        XCTAssertEqual(waits, [SessionHostClient.launchAnswerTimeout])
    }

    /// A background start is a success only once its Launch went out; one that
    /// does not go out in time is given up and never does.
    func testABackgroundStartIsNoSuccessBeforeItsLaunchIsSent() async throws {
        // Also with no run mark to go by, as for most agents.
        for (answers, marks) in [(true, true), (false, true), (true, false), (false, false)] {
            try tearDownAndSetUp()
            let row = try await usedRow()
            let vm = try viewModel()
            if !marks { center.runMark = nil } // the view model sets it
            silenceThePane()
            var looks = 0
            vm.startConfirmationSleep = { _ in
                looks += 1
                if looks == 1 { await self.wait(for: "the pane asks") { self.paneAsks } }
                guard answers, looks == 20 else { return }
                self.answerThePane()
                await self.wait(for: "the launch") { self.transports.contains { !$0.sent(.launch).isEmpty } }
            }
            var thrown: WorkbenchesViewModel.TargetStartError?
            do {
                _ = try await vm.resume(row, placement: .background)
            } catch let error as WorkbenchesViewModel.TargetStartError {
                thrown = error
            }
            if answers {
                XCTAssertNil(thrown)
                XCTAssertEqual(looks, 20 + (marks ? WorkbenchesViewModel.startConfirmationPolls : 0))
                XCTAssertEqual(try launches.count, 1)
            } else {
                XCTAssertEqual(thrown, .failed(GoSessionStartWait.noReason))
                XCTAssertEqual(looks, WorkbenchesViewModel.startSendPolls)
                let pane = try XCTUnwrap(center.process(for: row.id) as? HostedTerminalSession)
                answerThePane()
                await pane.connecting?.value
                XCTAssertTrue(try launches.isEmpty, "a start reported as failed does not come later")
            }
            (center.process(for: row.id) as? HostedTerminalSession)?.detachFromHost()
        }
    }

    /// The host goes away during a background start with no run mark: before
    /// the Launch went out nothing ran; after it a run may live, so the start
    /// is not called failed. A session closed and opened again is another start.
    func testABackgroundStartWhoseHostOrPaneGoesAway() async throws {
        enum Case: CaseIterable { case goneAtOnce, goneUnsent, goneSent, reopened }
        for what in Case.allCases {
            try tearDownAndSetUp()
            let row = try await usedRow()
            let vm = try viewModel()
            center.runMark = nil // the view model sets it
            silenceThePane()
            if what == .goneAtOnce { meanwhile = { self.goneAfter = self.transports.count + 1 } }
            var looks = 0
            vm.startConfirmationSleep = { _ in
                looks += 1
                guard looks == 1, what != .goneAtOnce else { return await Task.yield() }
                await self.wait(for: "\(what): the pane asks") { self.paneAsks }
                switch what {
                case .goneAtOnce: break
                case .goneUnsent:
                    self.goneAfter = self.transports.count
                    let pane = self.center.process(for: row.id) as? HostedTerminalSession
                    self.transports.last?.hangUp()
                    await pane?.connecting?.value
                case .goneSent:
                    self.answerThePane()
                    await self.wait(for: "the launch") { self.transports.contains { !$0.sent(.launch).isEmpty } }
                    self.transports.last { !$0.sent(.launch).isEmpty }?.hangUp()
                case .reopened:
                    self.silentAfter = nil
                    self.meanwhile = nil
                    await self.center.close(sessionID: row.id)
                    _ = await self.center.launch(row, fresh: false)
                }
            }
            var thrown: WorkbenchesViewModel.TargetStartError?
            do {
                _ = try await vm.resume(row, placement: .background)
            } catch let error as WorkbenchesViewModel.TargetStartError {
                thrown = error
            }
            switch what {
            case .goneAtOnce, .goneUnsent:
                XCTAssertEqual(thrown, .failed(GoSessionStartWait.noReason), "\(what)")
                XCTAssertTrue(try launches.isEmpty, "\(what)")
            case .goneSent: XCTAssertNil(thrown)
            case .reopened: XCTAssertEqual(thrown, .closedElsewhere)
            }
            (center.process(for: row.id) as? HostedTerminalSession)?.detachFromHost()
        }
    }
}
