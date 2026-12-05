import GRDB
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The decisions list's model (board #2640): live through the observation,
/// refiltered on a chip, and rereading on its tick for the agent's writes
/// from another process. No wait here runs on a clock: each ends on the
/// model's state or on a tick the test opens.
@MainActor
final class SessionDecisionsViewModelTests: XCTestCase {
    private var dbPath: String?
    private var ticks: SessionDecisionTicks!

    override func setUp() async throws {
        ticks = SessionDecisionTicks()
    }

    override func tearDown() async throws {
        // A stopped model's reread waits on a tick: let it see the cancel.
        ticks.open()
        if let dbPath { TestDatabase.cleanup(path: dbPath) }
    }

    private func makePool() throws -> (DatabasePool, workbench: Int64, session: Int64) {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        dbPath = path
        let ids = try manager.dbPool.write { db -> (Int64, Int64) in
            let workbench = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            try db.execute(sql: """
                INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
                VALUES (?, 'shell', 'Session 7', '/tmp/acme')
                """, arguments: [workbench])
            return (workbench, db.lastInsertedRowID)
        }
        return (manager.dbPool, ids.0, ids.1)
    }

    private func insert(_ pool: DatabasePool, workbench: Int64, session: Int64, by: String, decision: String) throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO session_decisions (workbench_id, session_id, decided_by, decision)
                VALUES (?, ?, ?, ?)
                """, arguments: [workbench, session, by, decision])
        }
    }

    private func makeModel(_ pool: DatabasePool, scope: SessionDecisionScope) -> SessionDecisionsViewModel {
        let ticks: SessionDecisionTicks = ticks
        return SessionDecisionsViewModel(dbPool: pool, scope: scope) { _ in await ticks.wait() }
    }

    /// Yields the main actor until `condition` holds; a wait that never
    /// ends is a hang the lane watchdog reports, never a deadline.
    private func waitUntil(_ condition: () -> Bool) async {
        while !condition() { await Task.yield() }
    }

    func testObservationPicksUpInsertedRow() async throws {
        let (pool, workbench, session) = try makePool()
        let vm = makeModel(pool, scope: .session(session))
        vm.start()
        await waitUntil { vm.loaded }
        XCTAssertEqual(vm.rows.count, 0)
        XCTAssertEqual(vm.total, 0)

        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Lock file is created 0600")
        await waitUntil { vm.rows.count == 1 }
        XCTAssertEqual(vm.rows.first?.sessionTitle, "Session 7")
        XCTAssertEqual(vm.total, 1)
        XCTAssertEqual(vm.agentCount, 1)
        vm.stop()
    }

    func testFilterChangesRows() async throws {
        let (pool, workbench, session) = try makePool()
        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Cache the list")
        try insert(pool, workbench: workbench, session: session, by: "owner", decision: "Skip the Linux build")
        try insert(pool, workbench: workbench, session: session, by: "watchman", decision: "Retry once")
        let vm = makeModel(pool, scope: .workbench(workbench))
        vm.start()
        await waitUntil { vm.rows.count == 3 }
        XCTAssertEqual(vm.sessions.map(\.title), ["Session 7"])

        vm.filter = .owner
        await waitUntil { vm.rows.count == 1 }
        XCTAssertEqual(vm.rows.map(\.decision), ["Skip the Linux build"])
        XCTAssertEqual(vm.counts, [.owner: 1, .watchman: 1, .agent: 1], "the chips keep every kind's count")

        vm.filter = nil
        await waitUntil { vm.rows.count == 3 }
        vm.stop()
    }

    func testSessionPickNarrowsRowsAndCounts() async throws {
        let (pool, workbench, session) = try makePool()
        let other = try await pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
                VALUES (?, 'shell', 'Session 4', '/tmp/acme')
                """, arguments: [workbench])
            return db.lastInsertedRowID
        }
        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Cache the list")
        try insert(pool, workbench: workbench, session: other, by: "owner", decision: "Skip the Linux build")
        let vm = makeModel(pool, scope: .workbench(workbench))
        vm.start()
        await waitUntil { vm.rows.count == 2 }

        vm.sessionFilter = other
        await waitUntil { vm.rows.count == 1 }
        XCTAssertEqual(vm.rows.map(\.decision), ["Skip the Linux build"])
        XCTAssertEqual(vm.counts, [.owner: 1])
        vm.stop()
    }

    /// The picked session is deleted: the pick goes back to All sessions
    /// and its decisions stay, as "session removed" rows. The pick is seen
    /// to apply (2 rows narrow to 1) before the delete, so the reset is
    /// the delete's.
    func testDeletedPickedSessionResetsThePick() async throws {
        let (pool, workbench, session) = try makePool()
        let other = try await pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
                VALUES (?, 'shell', 'Session 4', '/tmp/acme')
                """, arguments: [workbench])
            return db.lastInsertedRowID
        }
        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Cache the list")
        try insert(pool, workbench: workbench, session: other, by: "owner", decision: "Skip the Linux build")
        let vm = makeModel(pool, scope: .workbench(workbench))
        vm.start()
        await waitUntil { vm.rows.count == 2 }
        vm.sessionFilter = session
        await waitUntil { vm.rows.count == 1 }
        XCTAssertEqual(vm.rows.map(\.decision), ["Cache the list"])

        try await pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [session]) }
        await waitUntil { vm.rows.count == 2 }
        XCTAssertNil(vm.sessionFilter)
        let removed = vm.rows.first { $0.decision == "Cache the list" }
        XCTAssertNotNil(removed)
        XCTAssertNil(removed?.sessionID)
        XCTAssertNil(removed?.sessionTitle)
        XCTAssertEqual(vm.sessions.map(\.id), [other])
        vm.stop()
    }

    /// A session in its delete's Undo window — nothing written yet, its
    /// `delete_requested_at` still NULL — leaves the picker and its rows
    /// read as "session removed"; a pick on it goes back to All sessions.
    /// Undo brings it back from the last read, with no database read.
    func testUndoWindowSessionHiddenWithoutAWrite() async throws {
        let (pool, workbench, session) = try makePool()
        let other = try await pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
                VALUES (?, 'shell', 'Session 4', '/tmp/acme')
                """, arguments: [workbench])
            return db.lastInsertedRowID
        }
        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Cache the list")
        try insert(pool, workbench: workbench, session: other, by: "owner", decision: "Skip the Linux build")
        let vm = makeModel(pool, scope: .workbench(workbench))
        vm.start()
        await waitUntil { vm.rows.count == 2 }
        vm.sessionFilter = session
        await waitUntil { vm.rows.count == 1 }

        vm.hiddenSessions = [session]
        await waitUntil { vm.rows.count == 2 }
        XCTAssertNil(vm.sessionFilter, "a pick on a hidden session goes back to All sessions")
        XCTAssertEqual(vm.sessions.map(\.id), [other])
        let removed = try XCTUnwrap(vm.rows.first { $0.decision == "Cache the list" })
        XCTAssertEqual(removed.sessionID, session)
        XCTAssertNil(removed.sessionTitle, "reads as session removed")
        XCTAssertEqual(vm.rows.first { $0.decision == "Skip the Linux build" }?.sessionTitle, "Session 4")
        let requested = try await pool.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM terminal_sessions WHERE delete_requested_at IS NOT NULL")
        }
        XCTAssertEqual(requested, 0, "nothing was written")

        vm.hiddenSessions = []
        XCTAssertEqual(vm.sessions.map(\.id), [other, session])
        XCTAssertEqual(vm.rows.first { $0.decision == "Cache the list" }?.sessionTitle, "Session 7")
        vm.stop()
    }

    /// Another session or target in the same place: a Discuss chat open
    /// on the old one's decision closes.
    func testNewScopeClosesTheDiscussion() throws {
        let (pool, workbench, session) = try makePool()
        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Cache the list")
        let decision = try XCTUnwrap(try pool.read {
            try SessionDecisionQueries.fetch($0, scope: .session(session), decidedBy: nil, sessionID: nil).first
        })
        let vm = makeModel(pool, scope: .session(session))
        vm.discussing = decision
        vm.show(.session(session))
        XCTAssertEqual(vm.discussing, decision, "the same scope keeps it")
        vm.show(.session(session + 1))
        XCTAssertNil(vm.discussing)
    }

    /// A change of the hidden sessions republishes the last good read but is
    /// no read: the error of a failed reread stays on screen.
    func testHiddenSessionsChangeKeepsTheReadError() async throws {
        let (pool, workbench, session) = try makePool()
        try insert(pool, workbench: workbench, session: session, by: "agent", decision: "Cache the list")
        let vm = makeModel(pool, scope: .workbench(workbench))
        vm.start()
        await waitUntil { vm.rows.count == 1 && self.ticks.waiting }
        try await pool.write { try $0.execute(sql: "DROP TABLE session_decisions") }
        ticks.open()
        await waitUntil { vm.loadError != nil }
        let error = vm.loadError

        vm.hiddenSessions = [session]
        XCTAssertEqual(vm.loadError, error, "republishing is no successful read")
        XCTAssertTrue(vm.loaded)
        XCTAssertNil(vm.rows.first?.sessionTitle, "the last good read is shown under the hidden sessions")
        vm.stop()
    }

    /// A first read that fails leaves the model not loaded, with its error.
    func testFirstReadFailureIsNotLoaded() async throws {
        let (pool, _, session) = try makePool()
        try await pool.write { try $0.execute(sql: "DROP TABLE session_decisions") }
        let vm = makeModel(pool, scope: .session(session))
        vm.start()
        await waitUntil { vm.loadError != nil }
        XCTAssertFalse(vm.loaded)
        XCTAssertEqual(vm.rows, [])
        vm.stop()
    }

    /// Another process's insert (the agent's MCP server) fires no
    /// observation: the tick's reread brings it in.
    func testTickRereadsOtherProcessWrites() async throws {
        let (pool, workbench, session) = try makePool()
        let vm = makeModel(pool, scope: .session(session))
        vm.start()
        await waitUntil { vm.loaded && self.ticks.waiting }
        // A second connection stands in for the other process: its write
        // is not seen by the pool's observation.
        let outside = try DatabaseQueue(path: try XCTUnwrap(dbPath))
        try await outside.write { db in
            try db.execute(sql: """
                INSERT INTO session_decisions (workbench_id, session_id, decided_by, decision)
                VALUES (?, ?, 'agent', 'Keep the old export format')
                """, arguments: [workbench, session])
        }
        ticks.open()
        await waitUntil { vm.rows.count == 1 }
        XCTAssertEqual(vm.rows.first?.decision, "Keep the old export format")
        vm.stop()
    }
}

/// The model's reread ticks, opened by the test one at a time.
@MainActor
final class SessionDecisionTicks {
    private var pending: [CheckedContinuation<Void, Never>] = []
    var waiting: Bool { !pending.isEmpty }

    nonisolated func wait() async {
        await withCheckedContinuation { continuation in
            Task { @MainActor in self.pending.append(continuation) }
        }
    }

    func open() {
        let opened = pending
        pending = []
        opened.forEach { $0.resume() }
    }
}
