import XCTest
import GRDB
import SQLCipher
import WatchtowerTestSupport
@testable import WatchtowerCore

/// A board edit made on the phone reaches the database through the Go hub,
/// which records it as `db.ActorOwner` in `target_status_history` and never
/// calls the Desktop's in-process `onOwnerWrite`. The newest history row's
/// actor (a rollup row: its cause's) keeps the owner's own edit from coming
/// back as a notice.
final class WorkbenchOwnerNoticePolicyTests: XCTestCase {
    typealias Policy = WorkbenchNotificationPolicy

    private var db: DatabaseQueue!

    override func setUp() async throws {
        db = try TestDatabase.create()
    }

    /// A Feature → Task chain (two targets: under the coalescing threshold),
    /// two `activitySnapshot` reads around `change` (given the leaf), and the
    /// titles the policy sends between them.
    private func notices(after change: (Database, Int64) throws -> Void) throws -> [String] {
        try db.write { d in
            let p = try TestDatabase.insertWorkbench(d)
            let parent = try TestDatabase.insertWorkbenchTarget(d, projectID: p, text: "Feature")
            let leaf = try TestDatabase.insertWorkbenchTarget(d, projectID: p, text: "Task", parentID: parent)
            let project = try XCTUnwrap(WorkbenchQueries.fetch(d, id: p))
            let previous = try WorkbenchQueries.activitySnapshot(d, project: project, afterAgentCommentID: 0)
            try change(d, leaf)
            let current = try WorkbenchQueries.activitySnapshot(d, project: project, afterAgentCommentID: 0)
            XCTAssertEqual(try String.fetchOne(d, sql: "SELECT status FROM targets WHERE id = ?", arguments: [parent]), "done",
                           "PROJ-05: the chain rolled up")
            return Policy.decide(previous: previous, current: current).map(\.title)
        }
    }

    func testAPhoneEditWithOwnerActorIsNotAnnounced() throws {
        // The hub's board handler: an unclaimed status write, recorded as the
        // owner; the parent it closed is recorded as `system` right after.
        let sent = try notices { d, leaf in
            try d.execute(sql: "UPDATE targets SET status = 'done' WHERE id = ?", arguments: [leaf])
        }
        XCTAssertEqual(sent, [], "neither the owner's phone edit nor the parent it rolled up is announced")
    }

    func testAnAgentChangeIsStillAnnounced() throws {
        let sent = try notices { d, leaf in
            try d.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'agent' WHERE id = ?", arguments: [leaf])
        }
        XCTAssertEqual(sent, ["Feature done", "Task done"],
                       "the agent's close and the parent it rolled up are announced")
    }

    /// A rollup row takes its cause's actor only within the same statement:
    /// an earlier owner row from another second does not silence it.
    func testARollupLaterThanTheOwnersRowIsAnnounced() throws {
        let sent = try notices { d, leaf in
            try d.execute(sql: "UPDATE targets SET status = 'done' WHERE id = ?", arguments: [leaf])
            try d.execute(sql: "UPDATE target_status_history SET changed_at = '2026-01-01T00:00:00Z' WHERE actor = 'owner'")
        }
        XCTAssertEqual(sent, ["Feature done"])
    }

    /// The cause of a `system` row is looked for in its own workbench only:
    /// an owner write in workbench B in the same second never silences a
    /// standalone system close in workbench A.
    func testAnOwnerWriteInAnotherWorkbenchDoesNotSilenceASystemClose() throws {
        try db.write { d in
            let a = try TestDatabase.insertWorkbench(d)
            let b = try TestDatabase.insertWorkbench(d, name: "beta", folder: "/tmp/beta")
            let x = try TestDatabase.insertWorkbenchTarget(d, projectID: a, text: "Task A")
            let y = try TestDatabase.insertWorkbenchTarget(d, projectID: b, text: "Task B")
            // A's own last owner row is from another second.
            try d.execute(sql: "UPDATE target_status_history SET changed_at = '2026-01-01T00:00:00Z' WHERE target_id = ?",
                          arguments: [x])
            let project = try XCTUnwrap(WorkbenchQueries.fetch(d, id: a))
            let previous = try WorkbenchQueries.activitySnapshot(d, project: project, afterAgentCommentID: 0)
            try d.execute(sql: "UPDATE targets SET status = 'done' WHERE id = ?", arguments: [y])
            try d.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'system' WHERE id = ?", arguments: [x])
            let current = try WorkbenchQueries.activitySnapshot(d, project: project, afterAgentCommentID: 0)
            XCTAssertEqual(Policy.decide(previous: previous, current: current).map(\.title), ["Task A done"])
        }
    }

    /// The snapshot runs every 30 s per workbench. Finding a rollup's cause
    /// must stop at the nearest earlier row, not read the whole history for
    /// each done target: the work grows with the board, not with its square.
    /// Counted in SQLite VM steps, so the machine's load does not matter.
    func testReadingTheActorsGrowsWithTheBoardNotItsSquare() throws {
        func steps(targets count: Int) throws -> Int {
            try TestDatabase.create().write { d in
                let p = try TestDatabase.insertWorkbench(d)
                for i in 0..<count {
                    let id = try TestDatabase.insertWorkbenchTarget(d, projectID: p, text: "Task \(i)")
                    try d.execute(sql: "UPDATE targets SET status = 'in_progress' WHERE id = ?", arguments: [id])
                    try d.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'system' WHERE id = ?", arguments: [id])
                }
                return try actorSteps(d, projectID: p, expecting: count)
            }
        }
        let small = try steps(targets: 100)
        let large = try steps(targets: 400)
        XCTAssertGreaterThan(small, 0)
        XCTAssertLessThan(large, small * 8, "4x the targets: linear is about 4x the steps, quadratic about 16x")
    }

    /// `system` closes with no cause beside them (a Jira sync) in a quiet
    /// workbench must not read a busy workbench's history to look for one.
    func testReadingTheActorsLeavesAnotherWorkbenchHistoryAlone() throws {
        func steps(foreignRows: Int) throws -> Int {
            try TestDatabase.create().write { d in
                let quiet = try TestDatabase.insertWorkbench(d)
                let busy = try TestDatabase.insertWorkbench(d, name: "busy", folder: "/tmp/busy")
                let ids = try (0..<50).map { try TestDatabase.insertWorkbenchTarget(d, projectID: quiet, text: "Task \($0)") }
                let other = try TestDatabase.insertWorkbenchTarget(d, projectID: busy, text: "Busy")
                for i in 0..<foreignRows {
                    try d.execute(sql: "UPDATE targets SET status = ? WHERE id = ?", arguments: [i.isMultiple(of: 2) ? "in_progress" : "todo", other])
                }
                for id in ids {
                    try d.execute(sql: "UPDATE targets SET status = 'done', status_actor = 'system' WHERE id = ?", arguments: [id])
                }
                return try actorSteps(d, projectID: quiet, expecting: ids.count)
            }
        }
        XCTAssertLessThan(try steps(foreignRows: 1000), try steps(foreignRows: 10) * 2)
    }

    /// The SQLite VM steps, in hundreds, that `newestStatusActors` takes.
    private func actorSteps(_ d: Database, projectID: Int64, expecting count: Int) throws -> Int {
        let counter = StepCounter()
        sqlite3_progress_handler(d.sqliteConnection, 100, { context in
            if let context { Unmanaged<StepCounter>.fromOpaque(context).takeUnretainedValue().hundreds += 1 }
            return 0
        }, Unmanaged.passUnretained(counter).toOpaque())
        defer { sqlite3_progress_handler(d.sqliteConnection, 0, nil, nil) }
        XCTAssertEqual(try WorkbenchQueries.newestStatusActors(d, projectID: projectID).count, count)
        return counter.hundreds
    }

    func testOnlyTheNewestRowDecides() {
        XCTAssertFalse(WorkbenchOwnerNoticePolicy.shouldAnnounce(newestActor: "owner"))
        XCTAssertTrue(WorkbenchOwnerNoticePolicy.shouldAnnounce(newestActor: "agent"))
        XCTAssertTrue(WorkbenchOwnerNoticePolicy.shouldAnnounce(newestActor: "system"))
        XCTAssertTrue(WorkbenchOwnerNoticePolicy.shouldAnnounce(newestActor: nil), "no history row: the old rule decides")
        XCTAssertEqual(
            WorkbenchOwnerNoticePolicy.ownerWritten(newestActors: [1: "owner", 2: "agent", 3: "system"]),
            [.target(1)]
        )
    }

    /// `ownerActor` is Go's `db.ActorOwner`, read from the fixture Go's
    /// `TestActorsFixture` writes from its constants.
    func testActorLiteralMatchesGo() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/db/testdata/actors.json")
        let actors = try JSONDecoder().decode([String: String].self, from: Data(contentsOf: url))
        XCTAssertEqual(actors["owner"], WorkbenchOwnerNoticePolicy.ownerActor)
    }
}

private final class StepCounter {
    var hundreds = 0
}
