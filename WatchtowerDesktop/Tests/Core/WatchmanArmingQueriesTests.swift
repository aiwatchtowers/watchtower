import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Which sessions Watchman has, as the database says (spec
/// 2026-12-09-watchman-mode §4).
final class WatchmanArmingQueriesTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var project: Int64 = 0
    private static let early = "2026-12-09T01:00:00Z"
    private static let late = "2026-12-09T03:00:00Z"

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        project = try pool.write { try TestDatabase.insertWorkbench($0, folder: "/tmp/acme") }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func session(_ db: Database, target: Int64? = nil, kind: TerminalSession.Kind = .claude) throws -> Int64 {
        let id = try TerminalSessionQueries.create(db, .init(
            projectID: project, kind: kind, title: "one", folderPath: "/tmp/acme",
            agentSessionID: UUID().uuidString.lowercased())).id
        try TestDatabase.setSessionTarget(db, session: id, target: target)
        return id
    }

    private func setDeleting(_ db: Database, _ sessions: [Int64], at time: String?) throws {
        for id in sessions {
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?", arguments: [time, id])
        }
    }

    private func date(_ text: String) -> Date? { AutomationDates.parse(text) }

    func testDirectSessionHasItsTargetsProgress() throws {
        try pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met", "open", "met", "not_met", "open"])
            let id = try session(db, target: target)
            _ = try session(db, target: target)
            try TestDatabase.armWatchman(db, "session", id, at: Self.early)
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db), [
                id: WatchmanArmedState(arming: .direct(since: date(Self.early)), ownRow: true, goal: .init(met: 2, total: 5),
                                       goalTarget: target, workbench: project)
            ], "its neighbour on the same target is not armed")
        }
    }

    /// Handed over itself, then moved to a task under its goal: the nearest
    /// goal still counts, so its Watchman view stays; its neighbour on the
    /// task is not armed.
    func testDirectSessionOnATaskTakesTheNearestGoal() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["met", "open"])
            let id = try session(db, target: task)
            _ = try session(db, target: task)
            try TestDatabase.armWatchman(db, "session", id, at: Self.early)
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db), [
                id: WatchmanArmedState(arming: .direct(since: date(Self.early)), ownRow: true, goal: .init(met: 1, total: 2, tasks: 1),
                                       goalTarget: goal, workbench: project)
            ])
            XCTAssertEqual(try WatchmanArmingQueries.session(db, showing: task), id)
        }
    }

    /// A session on a task of an armed group: the nearest goal counts, the
    /// oldest arming gives the time, every armed target over it is named, and
    /// its own row is still known. The one with its own row shows the view.
    func testSessionUnderAnArmedTargetTakesTheNearestGoal() throws {
        try pool.write { db in
            let top = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: top)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            try TestDatabase.insertWatchmanGoal(db, target: top, verdicts: ["open"])
            try TestDatabase.insertWatchmanGoal(db, target: group, verdicts: ["met", "open"])
            try TestDatabase.armWatchman(db, "target", group, at: Self.late)
            try TestDatabase.armWatchman(db, "target", top, at: Self.early)
            let id = try session(db, target: task)
            let own = try session(db, target: task)
            try TestDatabase.armWatchman(db, "session", own, at: Self.late)
            let states = try WatchmanArmingQueries.armedSessions(db)
            func covered(ownRow: Bool, umbrella: Int64?) -> WatchmanArmedState {
                .init(arming: .viaTarget(since: date(Self.early)), ownRow: ownRow, targets: [top, group],
                      goal: .init(met: 1, total: 2, tasks: 1), goalTarget: group, umbrella: umbrella, workbench: project)
            }
            XCTAssertEqual(states, [id: covered(ownRow: false, umbrella: own), own: covered(ownRow: true, umbrella: nil)])
        }
    }

    /// Go's rule for the goal's tasks: the leaves under it on its workbench. A dismissed target counts for nothing,
    /// neither does what is under it, and a target whose children are all dismissed is a leaf.
    func testTheGoalsTasksAreItsLeaves() throws {
        try pool.write { db in
            func target(_ parent: Int64?, _ status: String = "todo", project other: Int64? = nil) throws -> Int64 {
                try TestDatabase.insertWorkbenchTarget(db, projectID: other ?? project, status: status, parentID: parent)
            }
            let goal = try target(nil)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["met"])
            _ = try target(goal, "done")
            let group = try target(goal)
            _ = try target(group, "done")
            _ = try target(group, "in_progress")
            let emptied = try target(goal)
            _ = try target(emptied, "dismissed")
            // The rollup trigger dismissed the parent with its only child; the owner takes it back.
            try db.execute(sql: "UPDATE targets SET status = 'todo' WHERE id = ?", arguments: [emptied])
            let dismissed = try target(goal, "dismissed")
            _ = try target(dismissed, "done")
            _ = try target(goal, "done", project: TestDatabase.insertWorkbench(db, name: "other", folder: "/tmp/other"))
            let id = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "session", id, at: Self.early)
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db)[id]?.goal, .init(met: 1, total: 1, merged: 2, tasks: 4))
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-09T04:00:00Z' WHERE target_id = ?", arguments: [goal])
            XCTAssertEqual(
                try WatchmanArmingQueries.armedSessions(db)[id]?.goal, .init(met: 1, total: 1, merged: 2, tasks: 4, isReached: true))
        }
    }

    private func child(_ db: Database, of parent: Int64, target: Int64? = nil, kind: TerminalSession.Kind = .claude) throws -> Int64 {
        let id = try session(db, target: target, kind: kind)
        try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, id])
        return id
    }

    /// The deciding row of a sub-session (Go's `coveredCTE`): its own row,
    /// then its own armed target, then the nearest session above held in its
    /// own right, at any depth.
    func testSubSessionTakesTheNearestCover() throws {
        try pool.write { db in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let elsewhere = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.armWatchman(db, "target", group, at: Self.early)
            let main = try session(db)
            try TestDatabase.armWatchman(db, "session", main, at: Self.late)
            // An unarmed target of its own changes nothing.
            let sub = try child(db, of: main, target: elsewhere)
            let deep = try child(db, of: sub)
            let underTarget = try child(db, of: sub, target: group)
            let ofThat = try child(db, of: underTarget)
            let own = try child(db, of: sub)
            try TestDatabase.armWatchman(db, "session", own, at: Self.early)
            let ofOwn = try child(db, of: own)

            let states = try WatchmanArmingQueries.armedSessions(db)
            func through(_ session: Int64, _ targets: [Int64] = [], since: String) -> WatchmanArmedState {
                .init(arming: .viaSession(since: date(since)), through: .init(session: session, targets: targets))
            }
            XCTAssertEqual(states, [
                main: .init(arming: .direct(since: date(Self.late)), ownRow: true),
                sub: through(main, since: Self.late),
                deep: through(main, since: Self.late),
                underTarget: .init(arming: .viaTarget(since: date(Self.early)), targets: [group]),
                ofThat: through(underTarget, [group], since: Self.early),
                own: .init(arming: .direct(since: date(Self.early)), ownRow: true, through: .init(session: main)),
                ofOwn: through(own, since: Self.early)
            ])
        }
    }

    /// The same target as its parent: its goal shows, as through a target.
    func testSubSessionShowsTheGoalOfItsTarget() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["met", "open"])
            let main = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "session", main)
            let sub = try child(db, of: main, target: goal)
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db)[sub]?.goal, .init(met: 1, total: 2))
        }
    }

    /// Nothing covers a sub-session on another workbench, a shell, one under
    /// a parent being deleted or one that finished; a parent that finished
    /// covers still, its armed target alone too.
    func testSubSessionCoverEndsWhereGoEndsIt() throws {
        try pool.write { db in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let main = try session(db)
            try TestDatabase.armWatchman(db, "session", main)
            let other = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme-other")
            let moved = try child(db, of: main)
            try db.execute(sql: "UPDATE terminal_sessions SET project_id = ? WHERE id = ?", arguments: [other, moved])
            let ofMoved = try child(db, of: moved)
            let shell = try child(db, of: main, kind: .shell)
            let finished = try child(db, of: main)
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, finished])
            let ofFinished = try child(db, of: finished)
            var held = Set(try WatchmanArmingQueries.armedSessions(db).keys)
            XCTAssertEqual(held, [main, ofFinished])
            XCTAssertFalse(held.contains(ofMoved) || held.contains(shell))

            try db.execute(sql: "DELETE FROM watchman_arming")
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db), [:])
            // Covered by its target alone and finished: the only live one is its sub-session.
            try TestDatabase.armWatchman(db, "target", group)
            try TestDatabase.setSessionTarget(db, session: finished, target: group)
            held = Set(try WatchmanArmingQueries.armedSessions(db).keys)
            XCTAssertEqual(held, [ofFinished])

            try setDeleting(db, [finished], at: Self.late)
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db), [:])
        }
    }

    /// Two sessions that are each other's parent end the walk.
    func testSubSessionsInALoopEndTheWalk() throws {
        try pool.write { db in
            let one = try session(db)
            let two = try child(db, of: one)
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [two, one])
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db), [:])
            try TestDatabase.armWatchman(db, "session", one)
            XCTAssertEqual(Set(try WatchmanArmingQueries.armedSessions(db).keys), [one, two])
        }
    }

    /// Being deleted and shell sessions are not Watchman's; a session
    /// without a goal is, without progress. A finished one is while its own
    /// row is kept (Go's prune keeps it for an open handover or merge), and
    /// never through a target alone.
    func testOnlyAgentSessionsCountAndAFinishedOneByItsOwnRow() throws {
        try pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met"])
            try TestDatabase.armWatchman(db, "target", target)
            let ids = [try session(db), try session(db, target: target), try session(db), try session(db, kind: .shell)]
            let covered = try session(db, target: target)
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, covered])
            for id in ids { try TestDatabase.armWatchman(db, "session", id) }
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, ids[1]])
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?",
                           arguments: [Self.late, ids[2]])
            let states = try WatchmanArmingQueries.armedSessions(db)
            XCTAssertEqual(Set(states.keys), [ids[0], ids[1]])
            XCTAssertNil(states[ids[0]]?.goal)
            XCTAssertEqual(states[ids[0]]?.isFinished, false)
            XCTAssertEqual(states[ids[1]]?.isFinished, true)
            XCTAssertEqual(states[ids[1]]?.ownRow, true)
        }
    }

    /// Go lets an armed target, at any depth, merge for a session that ended
    /// (`WatchmanItemArmed`): a finished session with its own row names that
    /// target, without a goal. Under the target alone it is not listed.
    func testFinishedSessionWithItsOwnRowNamesTheArmedTarget() throws {
        try pool.write { db in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            try TestDatabase.insertWatchmanGoal(db, target: group, verdicts: ["met"])
            try TestDatabase.insertWatchmanGoal(db, target: task, verdicts: ["open"])
            try TestDatabase.armWatchman(db, "target", group, at: Self.early)
            let direct = try session(db, target: group)
            let nested = try session(db, target: task)
            let coveredOnly = try session(db, target: task)
            for id in [direct, nested] { try TestDatabase.armWatchman(db, "session", id, at: Self.late) }
            for id in [direct, nested, coveredOnly] {
                try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, id])
            }
            let expected = WatchmanArmedState(arming: .viaTarget(since: date(Self.early)), ownRow: true, targets: [group],
                                              isFinished: true)
            let states = try WatchmanArmingQueries.armedSessions(db)
            XCTAssertEqual(states, [direct: expected, nested: expected])
        }
    }

    /// A finished session with its own row names every armed target over it;
    /// without the row it is not listed, and `armedTargets` still names them.
    func testFinishedSessionNamesAParentAndItsChildBothArmed() throws {
        try pool.write { db in
            let parent = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let child = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: parent)
            try TestDatabase.armWatchman(db, "target", child, at: Self.early)
            try TestDatabase.armWatchman(db, "target", parent, at: Self.late)
            let id = try session(db, target: child)
            let live = try session(db, target: child)
            let elsewhere = try session(db)
            try TestDatabase.armWatchman(db, "session", id, at: Self.late)
            for finished in [id, elsewhere] {
                try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, finished])
            }
            let state = try XCTUnwrap(try WatchmanArmingQueries.armedSessions(db)[id])
            XCTAssertEqual(state, WatchmanArmedState(arming: .viaTarget(since: date(Self.early)), ownRow: true,
                                                     targets: [child, parent], isFinished: true))

            func armed() throws -> [Int64: [Int64]] {
                try WatchmanArmingQueries.armedTargets(db, overFinished: [id, live, elsewhere])
            }
            XCTAssertEqual(try armed(), [id: [child, parent]], "not the live one, nor the one under no armed target")
            try db.execute(sql: "DELETE FROM watchman_arming WHERE scope = 'session'")
            XCTAssertNil(try WatchmanArmingQueries.armedSessions(db)[id])
            XCTAssertEqual(try armed(), [id: [child, parent]])
            try db.execute(sql: "DELETE FROM watchman_arming WHERE ref_id = ?", arguments: [child])
            XCTAssertEqual(try armed(), [id: [parent]])
            try db.execute(sql: "DELETE FROM watchman_arming")
            XCTAssertEqual(try armed(), [:])
        }
    }

    /// A session of an agent Watchman cannot take is not held, by its own row
    /// or by an armed target over it, and names no target once finished; the
    /// strip offers it no hand-over. Its neighbour under the target is held.
    @MainActor
    func testUnguardedAgentsSessionIsNeverHeld() throws {
        let saved = AgentRegistry.shared.snapshot
        defer { AgentRegistry.shared.replace(saved) }
        AgentRegistry.shared.replace(.bundled(unguarded: "opencode"))
        let kinds = AgentKind.allCases.map(TerminalSession.Kind.init)
        let unguarded = try XCTUnwrap(kinds.first { !$0.canBeHandedToWatchman })
        XCTAssertEqual(unguarded.agent?.row?.caps.unguarded, true)
        XCTAssertTrue(TerminalSession.Kind.claude.canBeHandedToWatchman)
        XCTAssertFalse(TerminalSession.Kind.shell.canBeHandedToWatchman)
        XCTAssertFalse(TerminalSession.Kind.unsupported("newer").canBeHandedToWatchman)
        try pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.armWatchman(db, "target", target, at: Self.early)
            let direct = try session(db, kind: unguarded)
            try TestDatabase.armWatchman(db, "session", direct, at: Self.late)
            let covered = try session(db, target: target, kind: unguarded)
            let neighbour = try session(db, target: target)
            XCTAssertEqual(Set(try WatchmanArmingQueries.armedSessions(db).keys), [neighbour])

            for id in [covered, neighbour] {
                try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, id])
            }
            XCTAssertEqual(
                try WatchmanArmingQueries.armedTargets(db, overFinished: [covered, neighbour]), [neighbour: [target]])
        }
    }

    /// Every agent as shipped but Antigravity, whose failed hook lets the tool
    /// call run, is held by its own row and by its target's.
    func testEveryShippedAgentsSessionIsHeld() throws {
        let kinds = AgentKind.allCases.map(TerminalSession.Kind.init)
        XCTAssertEqual(kinds.filter { !$0.canBeHandedToWatchman }.map(\.rawValue), ["agy"])
        for kind in kinds where kind.canBeHandedToWatchman {
            try pool.write { db in
                let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
                try TestDatabase.armWatchman(db, "target", target, at: Self.early)
                let direct = try session(db, kind: kind)
                try TestDatabase.armWatchman(db, "session", direct, at: Self.late)
                let covered = try session(db, target: target, kind: kind)
                let held = Set(try WatchmanArmingQueries.armedSessions(db).keys)
                XCTAssertTrue(held.isSuperset(of: [direct, covered]), kind.rawValue)
            }
        }
    }

    /// PROJ-17: a session being deleted is not held, by its own row or by an
    /// armed target over it; its neighbour under that target still is, and
    /// an undone delete gives both back.
    func testDeletingSessionIsNotHeldUntilTheDeleteIsUndone() throws {
        try pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.armWatchman(db, "target", target, at: Self.early)
            let direct = try session(db)
            try TestDatabase.armWatchman(db, "session", direct, at: Self.late)
            let covered = try session(db, target: target)
            let neighbour = try session(db, target: target)
            let held = try WatchmanArmingQueries.armedSessions(db)
            XCTAssertEqual(Set(held.keys), [direct, covered, neighbour])

            try setDeleting(db, [direct], at: Self.late)
            XCTAssertEqual(Set(try WatchmanArmingQueries.armedSessions(db).keys), [covered, neighbour], "held by its own row")
            try setDeleting(db, [covered], at: Self.late)
            XCTAssertEqual(Set(try WatchmanArmingQueries.armedSessions(db).keys), [neighbour], "held by the armed target")

            try setDeleting(db, [direct, covered], at: nil)
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db), held)
        }
    }

    /// PROJ-17: a finished session being deleted names no armed target, so a
    /// target only it names is gone; one that another finished session names
    /// stays. An undone delete gives it back.
    func testDeletingFinishedSessionNamesNoTargetUntilTheDeleteIsUndone() throws {
        try pool.write { db in
            let shared = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let onlyItsOwn = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: shared)
            try TestDatabase.armWatchman(db, "target", shared, at: Self.early)
            try TestDatabase.armWatchman(db, "target", onlyItsOwn, at: Self.late)
            let deleting = try session(db, target: onlyItsOwn)
            let other = try session(db, target: shared)
            for id in [deleting, other] {
                try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, id])
            }
            func armed() throws -> [Int64: [Int64]] {
                try WatchmanArmingQueries.armedTargets(db, overFinished: [deleting, other])
            }
            let named = [deleting: [shared, onlyItsOwn], other: [shared]]
            XCTAssertEqual(try armed(), named)
            try setDeleting(db, [deleting], at: Self.late)
            XCTAssertEqual(try armed(), [other: [shared]])
            try setDeleting(db, [deleting], at: nil)
            XCTAssertEqual(try armed(), named)
        }
    }

    /// The target goes while its session is armed: the session stays armed
    /// and falls back to the look without a goal.
    func testTargetDeletedWhileArmedLeavesAGoallessSession() throws {
        try pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let id = try session(db, target: target)
            try TestDatabase.armWatchman(db, "session", id)
            XCTAssertNotNil(try WatchmanArmingQueries.armedSessions(db)[id]?.goal)
            try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [target])
            let state = try XCTUnwrap(try WatchmanArmingQueries.armedSessions(db)[id])
            XCTAssertTrue(state.isArmed)
            XCTAssertNil(state.goal)
        }
    }

    // MARK: - The umbrella (spec 2026-12-31-watchman-sub-sessions-view-design.md, part 1)

    /// A sub-session on a task of its parent's goal, and one of that one: the parent shows the view, both stay covered.
    func testSubSessionsNameTheirUmbrella() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let main = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "session", main)
            let sub = try child(db, of: main, target: task)
            let deep = try child(db, of: sub, target: task)
            let goalless = try child(db, of: main)
            let states = try WatchmanArmingQueries.armedSessions(db)
            XCTAssertEqual(states.mapValues(\.umbrella), [main: nil, sub: main, deep: main, goalless: nil])
            XCTAssertEqual(states.mapValues(\.goalTarget), [main: goal, sub: goal, deep: goal, goalless: nil])
            XCTAssertEqual(states.filter(\.value.showsWatchmanView).map(\.key), [main])
            XCTAssertEqual(states[sub]?.withoutCounts.umbrella, main, "a move of the view moves the panes")
            XCTAssertEqual(states[sub]?.withoutCounts.goalTarget, goal)
        }
    }

    /// One goal over sessions of two workbenches: each workbench has its own umbrella.
    func testEachWorkbenchHasItsOwnUmbrella() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal)
            try TestDatabase.armWatchman(db, "target", goal)
            let one = try session(db, target: goal)
            let two = try session(db, target: goal)
            let other = try TestDatabase.insertWorkbench(db, name: "other", folder: "/tmp/acme-other")
            let moved = try session(db, target: goal)
            try db.execute(sql: "UPDATE terminal_sessions SET project_id = ? WHERE id = ?", arguments: [other, moved])
            XCTAssertEqual(try WatchmanArmingQueries.armedSessions(db).mapValues(\.umbrella), [one: nil, two: one, moved: nil])
        }
    }

    /// A finished session, one of an agent Watchman cannot take and one being deleted never take the view.
    func testOnlyALiveSessionWatchmanTakesIsAnUmbrella() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal)
            try TestDatabase.armWatchman(db, "target", goal)
            let finished = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "session", finished)
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = ? WHERE id = ?", arguments: [Self.late, finished])
            let deleting = try session(db, target: goal)
            try setDeleting(db, [deleting], at: Self.late)
            _ = try session(db, target: goal, kind: .shell)
            let first = try session(db, target: goal)
            let second = try session(db, target: goal)
            XCTAssertEqual(
                try WatchmanArmingQueries.armedSessions(db).mapValues(\.umbrella), [finished: nil, first: nil, second: first])
        }
    }

    /// A task's session that shows its own modes sends the owner to the session with the view; a nested goal's task to
    /// that goal's own.
    func testSessionShowingATargetIsTheUmbrella() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            let nested = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            for target in [goal, nested] { try TestDatabase.insertWatchmanGoal(db, target: target) }
            let main = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "session", main)
            _ = try child(db, of: main, target: task)
            let inner = try child(db, of: main, target: nested)
            XCTAssertEqual(try WatchmanArmingQueries.session(db, showing: task), main)
            XCTAssertEqual(try WatchmanArmingQueries.session(db, showing: goal), main)
            XCTAssertEqual(try WatchmanArmingQueries.session(db, showing: nested), inner)
            let elsewhere = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            XCTAssertNil(try WatchmanArmingQueries.session(db, showing: elsewhere))
        }
    }

    // MARK: - The fixture shared with Go

    /// `internal/db/testdata/watchman_umbrella_cases.json`, which Go's `watchman_umbrella_test.go` reads too.
    private func sharedCases(_ list: String) throws -> [[String: Any]] {
        let root = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: root.appendingPathComponent("internal/db/testdata/watchman_umbrella_cases.json"))
        let file = try fields(JSONSerialization.jsonObject(with: data), ["about", "umbrella", "waiting"])
        return try nonEmpty(file[list])
    }

    private struct BadFixture: Error { let why: String }

    private func nonEmpty(_ value: Any?) throws -> [[String: Any]] {
        guard let list = value as? [[String: Any]], !list.isEmpty else { throw BadFixture(why: "an empty or unreadable list") }
        return list
    }

    /// `value` as an object with exactly `keys`: a key this test does not read fails it.
    private func fields(_ value: Any?, _ keys: Set<String>) throws -> [String: Any] {
        guard let object = value as? [String: Any] else { throw BadFixture(why: "not an object") }
        guard Set(object.keys) == keys else {
            throw BadFixture(why: "the keys differ: \(Set(object.keys).symmetricDifference(keys).sorted())")
        }
        return object
    }

    /// The object under `key`, nil for a JSON null.
    private func optional(_ value: Any?, _ keys: Set<String>) throws -> [String: Any]? {
        value is NSNull ? nil : try fields(value, keys)
    }

    private func field<T>(_ object: [String: Any], _ key: String, as _: T.Type = T.self) throws -> T {
        guard let value = object[key] as? T else { throw BadFixture(why: "\(key) is not a \(T.self)") }
        return value
    }

    /// A text column that may be NULL.
    private func text(_ object: [String: Any], _ key: String) throws -> String? {
        object[key] is NSNull ? nil : try field(object, key, as: String.self)
    }

    func testUmbrellaCasesSharedWithGo() throws {
        for raw in try sharedCases("umbrella") {
            let item = try fields(raw, ["name", "sessions", "want"])
            let name: String = try field(item, "name")
            let list = try nonEmpty(item["sessions"]).map { raw in
                let session = try fields(raw, ["id", "goal", "target", "parent", "own_row"])
                return try UmbrellaCandidate(
                    sessionID: field(session, "id"), goalTarget: field(session, "goal"), targetID: field(session, "target"),
                    parentID: field(session, "parent"), ownRow: field(session, "own_row"))
            }
            let pairs = try field(item, "want", as: [String: Int64].self).map { key, umbrella in
                (try XCTUnwrap(Int64(key), name), umbrella)
            }
            let want = Dictionary(uniqueKeysWithValues: pairs)
            XCTAssertEqual(WatchmanArmingQueries.umbrellas(list), want, name)
            XCTAssertEqual(WatchmanArmingQueries.umbrellas(list.reversed()), want, "\(name), the other way round")
            for _ in 0..<5 { XCTAssertEqual(WatchmanArmingQueries.umbrellas(list.shuffled()), want, "\(name), shuffled") }
        }
        XCTAssertEqual(WatchmanArmingQueries.umbrellas([]), [:])
    }

    func testWaitingCasesSharedWithGo() throws {
        for raw in try sharedCases("waiting") {
            let item = try fields(raw, ["name", "items", "ask", "permission", "rounds", "want"])
            let name: String = try field(item, "name")
            let want: Bool = try field(item, "want")
            try pool.write { db in
                let waits = try session(db)
                let neighbour = try session(db)
                do { try plantWaiting(db, session: waits, item) } catch { return XCTFail("\(name): \(error)") }
                XCTAssertEqual(
                    try WatchmanArmingQueries.sessionsWaiting(db, sessions: [waits, neighbour]), want ? [waits] : [], name)
                XCTAssertEqual(
                    try WatchmanArmingQueries.sessionsWaiting(db, sessions: [neighbour]), [], "\(name): only the sessions asked for")
            }
        }
    }

    /// Writes one waiting case's rows for `session`, as Go's `plantWaiting` does.
    private func plantWaiting(_ db: Database, session: Int64, _ item: [String: Any]) throws {
        var refs = ["session": session, "target": session]
        if let ask = try optional(item["ask"], ["kind", "status", "answer", "in_author_loop"]) {
            let kind: String = try field(ask, "kind")
            let id = try TestDatabase.insertOwnerAsk(
                db, projectID: project, sessionID: session, kind: kind, docPath: kind == "review" ? "docs/plan.md" : "",
                status: field(ask, "status"), answer: field(ask, "answer"))
            refs["ask"] = id
            if try field(ask, "in_author_loop") {
                try db.execute(
                    sql: "INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'done', ?, 'author')",
                    arguments: [id, Self.early])
            }
        }
        if let prompt = try optional(item["permission"], ["status", "decided_by", "terminal_call_id"]) {
            try db.execute(sql: """
                INSERT INTO permission_requests
                  (terminal_session_id, workbench_id, tool_name, status, created_at, decided_by, terminal_call_id)
                VALUES (?, ?, 'Bash', ?, ?, ?, ?)
                """, arguments: [session, project, field(prompt, "status", as: String.self), Self.early,
                                 text(prompt, "decided_by"), field(prompt, "terminal_call_id", as: String.self)])
            refs["permission"] = db.lastInsertedRowID
        }
        for raw in try field(item, "rounds", as: [Any].self) {
            let round = try fields(raw, ["status"])
            try db.execute(sql: """
                INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status)
                VALUES (?, ?, '/tmp/acme-s', 'b', 't', ?)
                """, arguments: [project, session, field(round, "status", as: String.self)])
            refs["round"] = refs["round"] ?? db.lastInsertedRowID
        }
        for raw in try field(item, "items", as: [Any].self) {
            let row = try fields(raw, [
                "kind", "ref_kind", "state", "outcome", "feedback", "owner_done_at", "owner_merge_since", "error"
            ])
            let refKind: String = try field(row, "ref_kind")
            guard let ref = refs[refKind] else { throw BadFixture(why: "no \(refKind) the item is about") }
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, feedback,
                  owner_done_at, owner_merge_since, error, created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                """, arguments: [
                    project, session, field(row, "kind", as: String.self), refKind, ref, field(row, "state", as: String.self),
                    field(row, "outcome", as: String.self), field(row, "feedback", as: String.self),
                    text(row, "owner_done_at"), text(row, "owner_merge_since"), field(row, "error", as: String.self), Self.early
                ])
        }
    }

    /// An answer that is not JSON is the owner's, so the parked ask is settled; it does not fail the read for the others.
    func testAnAnswerThatIsNotJSONIsTheOwners() throws {
        try pool.write { db in
            func parked(answer: String) throws -> Int64 {
                let id = try session(db)
                let ask = try TestDatabase.insertOwnerAsk(
                    db, projectID: project, sessionID: id, status: "delivered", answer: answer)
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
                    VALUES (?, ?, 'ask', 'ask', ?, 'done', 'parked', ?)
                    """, arguments: [project, id, ask, Self.early])
                return id
            }
            let broken = try ["Parked for the owner: {", #"{"note": "Parked for the owner: "#].map(parked)
            let waits = try parked(answer: #"{"note": "Parked for the owner: the decision is yours"}"#)
            XCTAssertEqual(try WatchmanArmingQueries.sessionsWaiting(db, sessions: Set(broken + [waits])), [waits])
        }
    }

    func testNoSessionsAskedForNoneWaits() throws {
        XCTAssertEqual(try pool.read { try WatchmanArmingQueries.sessionsWaiting($0, sessions: []) }, [])
    }

    /// The panel reads this often, so the items are read by session, never every finished item of the database.
    func testSessionsWaitingReadsItemsBySession() throws {
        let plan = try pool.read { db in
            try Row.fetchAll(db, sql: "EXPLAIN QUERY PLAN \(WatchmanArmingQueries.sessionsWaitingSQL)", arguments: ["[7,8]"])
                .map { row -> String in row["detail"] }
        }
        XCTAssertTrue(plan.contains { $0.hasPrefix("SEARCH watchman_items USING INDEX idx_watchman_items_session (session_id=?") },
                      plan.joined(separator: "\n"))
        for table in ["watchman_items", "w", "a", "p", "r", "sr", "o"] {
            XCTAssertFalse(plan.contains { $0 == "SCAN \(table)" || $0.hasPrefix("SCAN \(table) ") }, plan.joined(separator: "\n"))
        }
    }
}
