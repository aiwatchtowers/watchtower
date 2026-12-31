import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

/// The Desktop half of Go's `markGoalsDueOnParents` (watchman manager spec
/// 5.5, `TestWatchmanGoalsDueOnReparent`): a reparent makes the judge due for
/// the goals over the old and the new parent, in the write that moves the task.
final class WatchmanGoalsDueOnMoveTests: XCTestCase {
    private typealias Move = (Database, _ workbench: Int64, _ task: Int64, _ to: Int64) throws -> Void

    private let writers: [(name: String, move: Move)] = [
        ("moveTarget", { try WorkbenchQueries.moveTarget($0, projectID: $1, targetID: $2, parentID: $3) }),
        ("updateParent", { try TargetQueries.updateParent($0, id: Int($2), parentID: Int($3)) })
    ]

    /// Root (goal) > mid > task on one side, `to` (goal) on the other, and a
    /// goal over neither.
    private struct Tree {
        let workbench, root, mid, task, to, other: Int64

        init(_ db: Database) throws {
            workbench = try TestDatabase.insertWorkbench(db)
            root = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            mid = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, parentID: root)
            task = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench, parentID: mid)
            to = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            other = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            for goal in [root, to, other] { try TestDatabase.insertWatchmanGoal(db, target: goal) }
        }
    }

    private func due(_ db: Database, _ target: Int64) throws -> String? {
        try Row.fetchOne(db, sql: "SELECT judge_due_at FROM watchman_goals WHERE target_id = ?", arguments: [target])?["judge_due_at"]
    }

    private func set(_ db: Database, _ target: Int64, _ column: String, _ value: String?) throws {
        try db.execute(sql: "UPDATE watchman_goals SET \(column) = ? WHERE target_id = ?", arguments: [value, target])
    }

    func testMoveMakesBothSidesDue() throws {
        for writer in writers {
            try TestDatabase.create().write { db in
                let tree = try Tree(db)
                let before = Date()
                try writer.move(db, tree.workbench, tree.task, tree.to)
                let after = Date()
                for goal in [tree.root, tree.to] {
                    let text = try XCTUnwrap(due(db, goal), writer.name)
                    // Go compares the stored times as text: the same format to the second.
                    let format = #"^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$"#
                    XCTAssertNotNil(text.range(of: format, options: .regularExpression), "\(writer.name): \(text)")
                    let at = try XCTUnwrap(ISO8601DateFormatter().date(from: text), writer.name)
                    XCTAssertGreaterThan(at, before.addingTimeInterval(119), "\(writer.name): Go's WatchmanJudgeDelay")
                    XCTAssertLessThanOrEqual(at, after.addingTimeInterval(120), writer.name)
                }
                XCTAssertNil(try due(db, tree.other), "\(writer.name): a goal over neither parent")
            }
        }
    }

    func testMoveKeepsAnEarlierTimeAndSkipsAReachedGoal() throws {
        let early = "2026-12-01T00:00:00Z"
        for writer in writers {
            try TestDatabase.create().write { db in
                let tree = try Tree(db)
                try set(db, tree.root, "judge_due_at", early)
                try set(db, tree.to, "reached_at", early)
                try writer.move(db, tree.workbench, tree.task, tree.to)
                XCTAssertEqual(try due(db, tree.root), early, writer.name)
                XCTAssertNil(try due(db, tree.to), "\(writer.name): reached")

                try set(db, tree.root, "judge_due_at", "2099-01-01T00:00:00Z")
                try writer.move(db, tree.workbench, tree.task, tree.root)
                XCTAssertLessThan(try XCTUnwrap(due(db, tree.root)), "2099", "\(writer.name): a later time moves earlier")
            }
        }
    }

    func testUnchangedParentAndTopLevel() throws {
        for writer in writers {
            try TestDatabase.create().write { db in
                let tree = try Tree(db)
                try writer.move(db, tree.workbench, tree.task, tree.mid)
                XCTAssertNil(try due(db, tree.root), "\(writer.name): an unchanged parent")
            }
        }
        try TestDatabase.create().write { db in
            let tree = try Tree(db)
            try WorkbenchQueries.moveTarget(db, projectID: tree.workbench, targetID: tree.task, parentID: nil)
            XCTAssertNotNil(try due(db, tree.root), "moved out to the top level")
        }
    }

    /// Neither the move nor the due time exists without the other.
    func testFailedTriggerUndoesTheMove() throws {
        for writer in writers {
            let queue = try TestDatabase.create()
            let tree = try queue.write { db in
                let tree = try Tree(db)
                try db.execute(sql: """
                    CREATE TRIGGER fail_goal_due BEFORE UPDATE ON watchman_goals
                    BEGIN SELECT RAISE(ABORT, 'simulated trigger failure'); END
                    """)
                return tree
            }
            XCTAssertThrowsError(try queue.write { try writer.move($0, tree.workbench, tree.task, tree.to) }, writer.name)
            let parent = try queue.read {
                try Int64.fetchOne($0, sql: "SELECT parent_id FROM targets WHERE id = ?", arguments: [tree.task])
            }
            XCTAssertEqual(parent, tree.mid, writer.name)
        }
    }

    /// A database from before the Watchman goals: the move goes through, with nothing to mark.
    func testMoveWithoutTheGoalsTable() throws {
        for writer in writers {
            try TestDatabase.create().write { db in
                let tree = try Tree(db)
                try db.execute(sql: "DROP TABLE watchman_goals")
                XCTAssertNoThrow(try writer.move(db, tree.workbench, tree.task, tree.to), writer.name)
            }
        }
    }
}
