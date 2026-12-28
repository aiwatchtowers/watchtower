import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Runs the session host got from outside the app (a sub-session an agent
/// started, a session a message woke) go live without a click (#1473).
@MainActor
final class OutsideRunsTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var transports: [FakeSessionHostTransport] = []
    private var center: TerminalCenter!
    private var vm: WorkbenchesViewModel!
    private var projectID: Int64 = 0

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "OutsideRunsTests-\(UUID().uuidString)"))
        transports = []
        center = TerminalCenter {
            XCTFail("adoption launches nothing")
            return FakeTerminalSession()
        }
        let client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            self?.transports.append(transport)
            return transport
        })
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        center.sessionHost = client
        vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults,
                                  terminalCenter: center)
        projectID = try await pool.write {
            try TestDatabase.insertWorkbench($0, name: "acme", folder: FileManager.default.temporaryDirectory.path)
        }
    }

    override func tearDown() async throws {
        vm.stop()
        await center.detachAll()
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    private func session(parent: Int64? = nil) async throws -> TerminalSession {
        let projectID = projectID
        return try await pool.write { db in
            let row = try TerminalSessionQueries.create(db, .init(
                projectID: projectID, kind: .claude, title: "s", folderPath: FileManager.default.temporaryDirectory.path,
                agentSessionID: UUID().uuidString.lowercased()
            ))
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, row.id])
            return try XCTUnwrap(TerminalSessionQueries.fetch(db, id: row.id))
        }
    }

    private func run(
        _ row: TerminalSession,
        attached: Bool?, // swiftlint:disable:this discouraged_optional_boolean
        exited: Bool = false,
        scope: String = ""
    ) -> SessionHostSessionInfo {
        SessionHostSessionInfo(row: row.id, run: "run-\(row.id)", pid: 5150, startedAtMs: 1_760_000_000_000,
                               exited: exited, code: nil, scope: scope, attached: attached)
    }

    func testASubSessionGoesLiveWithoutAClick() async throws {
        let parent = try await session()
        let child = try await session(parent: parent.id)
        await vm.loadSessions(projectID: projectID)
        XCTAssertEqual(vm.sessionState(child).kind, .notStarted)
        let layout = vm.layout(projectID: projectID)
        transports[0].listed = [run(child, attached: false)]

        await vm.adoptOutsideRuns()

        XCTAssertEqual(center.liveIDs, [child.id])
        XCTAssertNotEqual(vm.sessionState(child).kind, .notStarted)
        XCTAssertEqual(vm.layout(projectID: projectID), layout, "nothing is put on screen")
        XCTAssertNil(center.keyboardFocusRequest)
        XCTAssertTrue(transports.allSatisfy { $0.sent(.launch).isEmpty })
        let connections = transports.count
        await vm.adoptOutsideRuns()
        XCTAssertEqual(transports.count, connections, "a second look attaches nothing")
    }

    /// The parent reads Sub-sessions working once its child is adopted.
    func testAnAdoptedChildCountsForItsParent() async throws {
        let parent = try await session()
        let child = try await session(parent: parent.id)
        transports[0].listed = [run(parent, attached: false), run(child, attached: false)]

        await vm.adoptOutsideRuns()

        let live = center.liveIDs
        let rows = try await pool.read { try TerminalSessionQueries.fetchAgentStates($0, liveIDs: live.sorted(), now: Date()) }
        XCTAssertEqual(SessionAgentStatus.liveChildren(rows, liveIDs: live), [parent.id: 1])
    }

    func testAWokenSessionIsAdoptedByTheLoop() async throws {
        let row = try await session()
        transports[0].listed = [run(row, attached: false)]
        vm.followOutsideRuns(every: .milliseconds(5))
        await waitUntil("the loop adopts the run") { self.center.states[row.id] == .running }
    }

    func testRunsThatAreNotOursToTakeAreLeftAlone() async throws {
        let shown = try await session()
        let ended = try await session()
        let foreign = try await session()
        let deleting = try await session()
        let starting = try await session()
        try await pool.write {
            try $0.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z' WHERE id = ?",
                           arguments: [deleting.id])
        }
        vm.startingRows[starting.id] = starting
        transports[0].listed = [
            run(shown, attached: true), run(ended, attached: false, exited: true),
            run(foreign, attached: false, scope: "/other.db"), run(deleting, attached: false), run(starting, attached: false)
        ]

        await vm.adoptOutsideRuns()

        XCTAssertTrue(center.liveIDs.isEmpty)
        XCTAssertEqual(transports.count, 1)
    }

    /// The app is busy with the row: Start fresh stops its runs, or the owner
    /// was left another live run of it to stop.
    func testARowTheAppIsBusyWithIsLeftAlone() async throws {
        let fresh = try await session()
        let other = try await session()
        let deleting = try await session()
        let claim = center.beginFreshStart(fresh.id)
        center.setExtraHostRuns([run(other, attached: false)], row: other.id, session: other)
        vm.closingDeletes.insert(deleting.id)
        transports[0].listed = [fresh, other, deleting].map { run($0, attached: false) }

        await vm.adoptOutsideRuns()
        XCTAssertEqual(transports.count, 1)

        center.settleFreshStart(fresh.id, claim)
        await vm.adoptOutsideRuns()
        XCTAssertEqual(center.states[fresh.id], .running, "free again once Start fresh is settled")
    }

    /// An open of the row is under way and has not launched yet: the run is
    /// that open's to find, and a look adopts it only once the open is over.
    func testARowAnOpenHoldsIsLeftAlone() async throws {
        let row = try await session()
        transports[0].listed = [run(row, attached: false)]
        let turn = center.takeOpen(row.id, ticket: nil)

        await vm.adoptOutsideRuns()
        XCTAssertNil(center.states[row.id])
        XCTAssertEqual(transports.count, 1)

        center.endOpen(row.id, turn)
        await vm.adoptOutsideRuns()
        XCTAssertEqual(center.states[row.id], .running, "free again once the open is over")
    }

    /// Of two live runs the newest is shown and the other kept for the owner;
    /// a row another window shows any run of is not touched.
    func testARowWithTwoRuns() async throws {
        let row = try await session()
        let shared = try await session()
        let older = SessionHostSessionInfo(row: row.id, run: "old", pid: 1, startedAtMs: 1, exited: false, code: nil, attached: false)
        let sharedOld = SessionHostSessionInfo(row: shared.id, run: "old", pid: 2, startedAtMs: 1, exited: false, code: nil, attached: false)
        transports[0].listed = [older, run(row, attached: false), sharedOld, run(shared, attached: true)]

        await vm.adoptOutsideRuns()

        XCTAssertEqual((center.process(for: row.id) as? HostedTerminalSession)?.key?.run, "run-\(row.id)")
        XCTAssertEqual(center.extraHostRuns[row.id], [older])
        XCTAssertNil(center.states[shared.id])
    }

    /// No host answered at launch; one an agent's start brought up later is
    /// found, and the look itself never starts one.
    func testAHostThatCameUpAfterTheLaunchIsFound() async throws {
        let row = try await session()
        var isUp = false
        let late = TerminalCenter { FakeTerminalSession() }
        await late.connectSessionHost {
            SessionHostClient(socketPath: "/tmp/wt-late.sock", cliPath: { nil }, makeTransport: { _ in
                let transport = FakeSessionHostTransport()
                if isUp { transport.listed = [self.run(row, attached: false)] } else { transport.openError = SessionHostError.disconnected }
                return transport
            })
        }
        XCTAssertNil(late.sessionHost)
        vm.stop()
        vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: .standard, terminalCenter: late)

        await vm.adoptOutsideRuns()
        XCTAssertNil(late.states[row.id])
        isUp = true
        await vm.adoptOutsideRuns()

        XCTAssertEqual(late.states[row.id], .running)
        await late.detachAll()
    }

    func testACancelledLookAdoptsNothing() async throws {
        let row = try await session()
        transports[0].listed = [run(row, attached: false)]
        let look = Task { await vm.adoptOutsideRuns() }
        look.cancel()
        await look.value
        XCTAssertNil(center.states[row.id])
    }

    /// A host older than `attached` cannot say whether another window shows
    /// a run: only sub-sessions, which no app starts, are taken.
    func testAnOlderHostGivesOnlySubSessions() async throws {
        let parent = try await session()
        let child = try await session(parent: parent.id)
        transports[0].listed = [run(parent, attached: nil), run(child, attached: nil)]

        await vm.adoptOutsideRuns()

        XCTAssertEqual(center.liveIDs, [child.id])
    }
}
