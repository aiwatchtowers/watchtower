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
