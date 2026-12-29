import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The goal-reached card and the goal section read who has the session now from the arming rows, and what was left
/// to merge and since when it was handed over from the daemon's note and its key (spec 2026-12-09-watchman-mode §4).
final class WatchmanReachedReportTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var project: Int64 = 0
    private static let handedAt = Date(timeIntervalSince1970: 1_796_895_600) // 2026-12-10T09:40Z
    private static let reachedAt = Date(timeIntervalSince1970: 1_796_895_600 + 6 * 3600 + 25 * 60)

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        project = try pool.write { try TestDatabase.insertWorkbench($0, folder: "/tmp/acme") }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func session(_ db: Database, target: Int64) throws -> Int64 {
        let id = try TerminalSessionQueries.create(db, .init(
            projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
            agentSessionID: UUID().uuidString.lowercased())).id
        try TestDatabase.setSessionTarget(db, session: id, target: target)
        return id
    }

    /// The reached note as Go writes it, under its key; returns the mark the chat reads back.
    private func note(_ db: Database, merge: String, key: String) throws -> (String, WatchmanChatMark?) {
        let text = "**Goal reached:** Ship it\n\nDone when:\n- Tests pass\n\n\(merge)\n\n"
            + "The work is yours again: finish the session, or give me a new goal."
        try db.execute(sql: """
            INSERT OR IGNORE INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
            VALUES (1, 't', 'watchman_goal', '1', '2026-12-10T16:05:00Z', '2026-12-10T16:05:00Z')
            """)
        try db.execute(sql: """
            INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key)
            VALUES (1, 'assistant', ?, '2026-12-10T16:05:00Z', ?)
            """, arguments: [text, key])
        let id = db.lastInsertedRowID
        return (text, try WatchmanGoalQueries.chatMarks(db, conversation: 1)[id])
    }

    private func report(_ text: String, _ mark: WatchmanChatMark?, _ state: WatchmanArmedState) -> WatchmanReachedReport {
        guard case let .goalReached(handedAt) = mark else {
            XCTFail("not a reached mark: \(String(describing: mark))")
            return WatchmanReachedReport(note: text, handedAt: nil, reachedAt: Self.reachedAt, state: state)
        }
        return WatchmanReachedReport(note: text, handedAt: handedAt, reachedAt: Self.reachedAt, state: state)
    }

    /// The goal's own arming is gone at the reach, but the group above is still handed over: the card says so and
    /// offers no Finish session; the note's merge record and the key's start are what the card shows.
    func testReachedUnderAnArmedAncestorStaysHandedOver() throws {
        try pool.write { db in
            let top = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: top)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["met"])
            let id = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "target", top)
            let state = try XCTUnwrap(WatchmanArmingQueries.armedSessions(db)[id])
            let (text, mark) = try note(db, merge: "Left for you: merge the reviewed pull requests #12, #14.",
                                        key: "watchman:reached:2:1:1796895600")
            let report = report(text, mark, state)
            XCTAssertEqual(report.headline, WatchmanArmingCopy.targetsStillArmed([top]))
            XCTAssertFalse(report.offersFinish, "the group still hands it to Watchman")
            XCTAssertEqual(report.merge, "merge the reviewed pull requests #12, #14.", "the daemon's record, not the setting")
            XCTAssertEqual(report.lasted.map(WatchmanSessionCopy.duration), "6 h 25 m")
            XCTAssertEqual(WatchmanSessionCopy.reachedStats(lasted: report.lasted, progress: nil, decisions: 3),
                           "6 h 25 m · 3 decisions")
        }
    }

    /// Still covered through the session above it: the card names that one, and offers no Finish session.
    func testReachedUnderACoveredParentNamesTheSession() {
        let through = WatchmanArmedState(arming: .viaSession(since: nil), through: .init(session: 12))
        let covered = WatchmanReachedReport(note: "", handedAt: nil, reachedAt: Self.reachedAt, state: through)
        XCTAssertEqual(covered.headline,
                       "still handed over through session 12: take it back there, or give it a new goal")
        XCTAssertFalse(covered.offersFinish)
        let own = WatchmanArmedState(arming: .direct(since: nil), ownRow: true, through: .init(session: 12))
        XCTAssertEqual(WatchmanReachedReport(note: "", handedAt: nil, reachedAt: Self.reachedAt, state: own).headline,
                       "the session is still handed over to Watchman: take it back, or give it a new goal")
    }

    func testReachedWithNothingArmedIsTheOwners() throws {
        try pool.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["met"])
            let id = try session(db, target: goal)
            let state = try WatchmanArmingQueries.armedSessions(db)[id] ?? .unarmed
            let (text, mark) = try note(db, merge: "I merged nothing: auto-merge is off. Merge what is still open.",
                                        key: "watchman:reached:2:1")
            let report = report(text, mark, state)
            XCTAssertEqual(report.headline, "the session is yours again")
            XCTAssertTrue(report.offersFinish)
            XCTAssertEqual(report.merge, "I merged nothing: auto-merge is off. Merge what is still open.")
            XCTAssertNil(report.lasted, "an older key carries no start")

            try TestDatabase.armWatchman(db, "session", id)
            let again = self.report(text, mark, try XCTUnwrap(WatchmanArmingQueries.armedSessions(db)[id]))
            XCTAssertEqual(again.headline,
                           "the session is still handed over to Watchman: take it back, or give it a new goal")
            XCTAssertFalse(again.offersFinish, "handed over again since the reach")

            let (settled, settledMark) = try note(db, merge: "Nothing is left to merge.", key: "watchman:reached:3:1:0")
            XCTAssertNil(self.report(settled, settledMark, state).merge)
        }
    }

    /// A session held through a target is taken back on that target's panel: the goal section names every target,
    /// the goal's own included.
    func testGoalSectionSendsATargetsHandOverToItsPanel() throws {
        try pool.write { db in
            let top = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: top)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let id = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "target", goal)
            try TestDatabase.armWatchman(db, "target", top, at: "2026-12-09T01:00:00Z")
            let state = try XCTUnwrap(WatchmanArmingQueries.armedSessions(db)[id])
            XCTAssertEqual(state.targets, [top, goal])
            let help = try XCTUnwrap(WatchmanSessionCopy.handedThroughHelp(state))
            XCTAssertTrue(help.contains("take #\(top) and #\(goal) back on their panels"), help)

            try TestDatabase.armWatchman(db, "session", id)
            let both = try XCTUnwrap(WatchmanSessionCopy.handedThroughHelp(
                try XCTUnwrap(WatchmanArmingQueries.armedSessions(db)[id])))
            XCTAssertTrue(both.contains("and directly"), both)

            let loose = try session(db, target: try TestDatabase.insertWorkbenchTarget(db, projectID: project))
            try TestDatabase.armWatchman(db, "session", loose)
            XCTAssertNil(WatchmanSessionCopy.handedThroughHelp(try XCTUnwrap(WatchmanArmingQueries.armedSessions(db)[loose])),
                         "handed over directly only: Take back is here")
        }
    }
}
