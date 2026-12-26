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

    override func setUpWithError() throws {
        transports = []
        hostFeatures = [SessionHostHello.pluginWatchFeature]
        hostGone = false
        hostSilent = false
        hostRuns = []
        held = true
        asked = 0
        meanwhile = nil
        (pool, path) = try TestDatabase.createPool()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt held \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            if let self {
                transport.helloFeatures = hostFeatures
                transport.autoReply = !hostSilent
                transport.listed = hostRuns
                if hostGone { transport.openError = SessionHostError.disconnected }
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

    func testAListThatFailsRefusesTheLaunch() async throws {
        let row = try await row()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        transports[0].failedLists = 1
        let mode = await center.launch(row, fresh: true, prompt: "Ours.")
        XCTAssertNil(mode)
        guard case let .unavailable(reason)? = center.states[row.id] else { return XCTFail("\(String(describing: center.states[row.id]))") }
        XCTAssertTrue(reason.contains("Could not ask the session host"), reason)
        XCTAssertTrue(try launches.isEmpty)
        let prompt = try await stored(row)
        XCTAssertNil(prompt)
    }

    /// The pane closed while the host lists: its run is not attached.
    func testAPaneClosedDuringTheLookAttachesNothing() async throws {
        let row = try await row()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        let control = transports[0]
        control.autoReply = false
        let launch = Task { await self.center.launch(row, fresh: true, prompt: "Ours.") }
        await wait(for: "the host is asked") { !control.sent(.list).isEmpty }
        await center.close(sessionID: row.id)
        control.push(.json(.listed, SessionHostListResponse(sessions: [theirRun(row)])))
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

    // MARK: The host's hello

    /// The control connection is open, its hello not answered yet.
    private func helloUnderWay() async throws -> (FakeSessionHostTransport, Task<Bool, Never>) {
        let before = transports.count
        hostSilent = true
        let connecting = Task { await self.client.ensureRunning() }
        await wait(for: "the hello goes out") { self.transports.count > before && !self.transports[before].sent(.hello).isEmpty }
        hostSilent = false
        return (transports[before], connecting)
    }

    /// Launches `row` while `control`'s hello waits, then answers it.
    private func launch(_ row: TerminalSession, whileHelloWaitsOn control: FakeSessionHostTransport, features: [String]?) async {
        let launch = Task { await self.center.launch(row, fresh: false) }
        await wait(for: "launch-args answers") { self.asked == 1 }
        for _ in 0..<200 { await Task.yield() } // the launch gets to its host check
        control.push(.json(.helloOK, SessionHostHello(version: SessionHostHello.protocolVersion, pid: 99, features: features)))
        _ = await launch.value
    }

    func testALaunchDuringTheFirstConnectWaitsForTheHello() async throws {
        let row = try await row()
        let (control, connecting) = try await helloUnderWay()
        await launch(row, whileHelloWaitsOn: control, features: [SessionHostHello.pluginWatchFeature])
        XCTAssertEqual(center.states[row.id], .running)
        let (hosted, _) = try await connected(row)
        _ = await connecting.value
        hosted.detachFromHost()
    }

    /// The host before the reconnect knew the plugin watch; this one does not.
    func testAnOlderHostAfterAReconnectIsNotTakenForTheLast() async throws {
        let row = try await row()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        XCTAssertEqual(client.connectedFeatures, [SessionHostHello.pluginWatchFeature])
        transports[0].hangUp()
        XCTAssertNil(client.connectedFeatures)
        let (control, connecting) = try await helloUnderWay()
        XCTAssertNil(client.connectedFeatures, "not the last host's")
        await launch(row, whileHelloWaitsOn: control, features: nil)
        _ = await connecting.value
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
        let vm = WorkbenchesViewModel(
            dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()),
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
    }

    /// Another launch of the row since: it owns the row, the undo writes nothing.
    func testTheUndoLeavesANewerLaunch() async throws {
        struct Broken: Error {}
        let row = try await usedRow(), id = row.id, before = try await contents(row)
        var newer: [String?] = []
        meanwhile = {
            _ = try await self.pool.write { try TerminalSessionQueries.touch($0, id: id) }
            newer = try await self.contents(row)
            throw Broken()
        }
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        let after = try await contents(row)
        XCTAssertEqual(after, newer)
        XCTAssertNotEqual(after, before)
    }

    /// A later Start fresh's hooks are that launch's to take.
    func testAnEarlierStartFreshLeavesTheLatersHooks() async throws {
        struct Broken: Error {}
        let row = try await usedRow()
        var undone = 0
        meanwhile = {
            self.center.freshStartHooks[row.id] = .init(
                stillOwns: { true }, reclaim: { true }, undo: { undone += 1 }, launchGen: 99
            )
            throw Broken()
        }
        let vm = try viewModel()
        await vm.startFresh(row, placement: .inPlace)
        XCTAssertEqual(undone, 0)
        XCTAssertEqual(center.freshStartHooks[row.id]?.launchGen, 99)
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
            self.transports[0].hangUp()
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
}
