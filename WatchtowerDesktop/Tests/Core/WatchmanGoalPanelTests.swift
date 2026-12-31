import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// What the session's Watchman view reads of its goal (spec 2026-12-09-watchman-mode §4, §5).
final class WatchmanGoalPanelTests: XCTestCase {
    private var queue: DatabaseQueue!
    private var project: Int64 = 0

    override func setUpWithError() throws {
        queue = try TestDatabase.create()
        project = try queue.write { try TestDatabase.insertWorkbench($0) }
    }

    private func session(_ db: Database, target: Int64?) throws -> Int64 {
        let id = try TerminalSessionQueries.create(db, .init(
            projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
            agentSessionID: UUID().uuidString.lowercased())).id
        try TestDatabase.setSessionTarget(db, session: id, target: target)
        return id
    }

    func testPanelReadsCriteriaWithEvidenceAndHistory() throws {
        try queue.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met", "not_met", "open"])
            let ids = try Int64.fetchAll(db, sql: "SELECT id FROM watchman_criteria ORDER BY pos")
            try db.execute(sql: """
                UPDATE watchman_criteria SET why = 'Seen', evidence = '[{"kind":"commit","ref":"a41c","label":"Cache"}]' WHERE id = ?
                """, arguments: [ids[0]])
            try db.execute(sql: "UPDATE watchman_criteria SET evidence = 'nonsense' WHERE id = ?", arguments: [ids[1]])
            for (at, verdict, by) in [("2026-12-09T01:00:00Z", "open", "owner_edit"), ("2026-12-09T02:00:00Z", "met", "judge")] {
                try db.execute(sql: """
                    INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, why, evidence, by)
                    VALUES (?, ?, ?, ?, 'w', '[]', ?)
                    """, arguments: [target, ids[0], at, verdict, by])
            }
            let mine = try session(db, target: target)
            let second = try session(db, target: target)
            let panel = try XCTUnwrap(WatchmanGoalQueries.panel(db, session: mine))
            XCTAssertEqual(panel.goal, "Ship it")
            XCTAssertEqual(panel.met, 1)
            XCTAssertEqual(panel.criteria.map(\.verdict), [.met, .notMet, .open])
            XCTAssertEqual(panel.criteria[0].evidence, [.init(kind: "commit", ref: "a41c", label: "Cache")])
            XCTAssertNil(panel.criteria[1].evidence, "unreadable is not the same as none")
            XCTAssertEqual(panel.criteria[2].evidence, [])
            XCTAssertEqual(panel.criteria[0].history.map(\.verdict), [.met, .open])
            XCTAssertEqual(panel.criteria[0].history.map(\.byOwner), [false, true])
            XCTAssertEqual(panel.sessions.map(\.id), [mine, second], "two sessions on one target")
        }
    }

    /// The target is gone, or the session is being deleted: nothing to show, no error.
    func testPanelIsNilWithoutItsTargetOrSession() throws {
        try queue.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let mine = try session(db, target: target)
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine), "no goal")
            try TestDatabase.insertWatchmanGoal(db, target: target)
            XCTAssertNotNil(try WatchmanGoalQueries.panel(db, session: mine))
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = '2026-12-09T02:00:00Z' WHERE id = ?",
                           arguments: [mine])
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine))
            try db.execute(sql: "UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ?", arguments: [mine])
            try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [target])
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine))
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: 999))
        }
    }

    /// A parent's goal, reached: its arming is gone, the session still shows it until the owner writes the goal again.
    func testReachedGoalStaysWithItsSessions() throws {
        try queue.write { db in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            let ownGoal = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            try TestDatabase.insertWatchmanGoal(db, target: group, verdicts: ["met"])
            try TestDatabase.insertWatchmanGoal(db, target: ownGoal, verdicts: ["open"])
            let mine = try session(db, target: task)
            let other = try session(db, target: ownGoal)
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine), "not handed over, its own target has no goal")
            XCTAssertEqual(try WatchmanGoalQueries.reachedSessions(db), [])
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-09T15:05:00Z' WHERE target_id = ?", arguments: [group])
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, group)
            XCTAssertEqual(try WatchmanGoalQueries.reachedSessions(db), [mine], "the nearest goal of the other is open")
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: other)?.targetID, ownGoal)
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = NULL")
            XCTAssertEqual(try WatchmanGoalQueries.reachedSessions(db), [])
        }
    }

    /// #2811 (X3): the steps of Go's `TestGoalShownTarget` after the reach, read through the panel — only the
    /// nearest goal's reach shows it, as Go's `watchmangoal.ShownGoalTarget` gives the phone.
    func testShownGoalAfterTheReachMatchesGo() throws {
        try queue.write { db in
            let top = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let mid = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: top)
            let leaf = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: mid)
            try TestDatabase.insertWatchmanGoal(db, target: top, verdicts: ["met"])
            let mine = try session(db, target: leaf)
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine), "neither armed nor reached: the own target")
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T10:00:00Z' WHERE target_id = ?",
                           arguments: [top])
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, top, "a reached nearest goal")
            try TestDatabase.insertWatchmanGoal(db, target: mid, verdicts: ["open"])
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine), "only the nearest goal's reach counts")
            try TestDatabase.armWatchman(db, "target", top)
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, mid, "armed: the nearest goal")
        }
    }

    /// The steps of Go's `TestGoalShownTarget_OwnRowAfterAMove`: a handed-over session that moved to a task under its
    /// goal keeps the goal, in the panel and in Edit; another session on the same task does not show it.
    func testOwnRowKeepsTheGoalAfterAMove() throws {
        try queue.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let mid = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: mid)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let mine = try session(db, target: goal)
            let other = try session(db, target: task)
            try TestDatabase.armWatchman(db, "session", mine)
            try TestDatabase.setSessionTarget(db, session: mine, target: task)

            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, goal, "its own row: the goal above")
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: mine, shown: true)?.goalTarget, goal)
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: other), "not handed over: the own target")
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: other, shown: true)?.goalTarget, task)

            try TestDatabase.insertWatchmanGoal(db, target: mid, verdicts: ["open"])
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, mid, "the nearest goal")
            try db.execute(sql: "DELETE FROM watchman_goals WHERE target_id = ?", arguments: [mid])

            try db.execute(sql: "DELETE FROM watchman_arming")
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: mine), "taken back: the own target")
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T10:00:00Z' WHERE target_id = ?",
                           arguments: [goal])
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, goal, "reached: as before")
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: other)?.targetID, goal, "reached: as before")
        }
    }

    /// The steps of Go's `TestGoalShownTarget_ThroughTheParent`: a sub-session on a task under the goal, covered by its
    /// parent alone, shows the goal above in the panel and in Edit; another session on the same task does not.
    func testSubSessionShowsTheGoalAboveItsTask() throws {
        try queue.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["open"])
            let main = try session(db, target: goal)
            try TestDatabase.armWatchman(db, "session", main)
            let sub = try session(db, target: task)
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [main, sub])
            let other = try session(db, target: task)

            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: sub)?.targetID, goal, "with its parent: the goal above")
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: sub, shown: true)?.goalTarget, goal)
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: other), "not handed over: the own target")
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: other, shown: true)?.goalTarget, task)

            try db.execute(sql: "DELETE FROM watchman_arming")
            XCTAssertNil(try WatchmanGoalQueries.panel(db, session: sub), "the parent taken back: the own target")
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: sub, shown: true)?.goalTarget, task)
        }
    }

    /// #2811 (P3): the arming poll reads the reached sessions in a fixed number of queries, however many sessions
    /// run — the same sessions as the nearest-goal rule picks one by one.
    func testReachedSessionsReadInFixedQueries() throws {
        try queue.write { db in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let ownGoal = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            try TestDatabase.insertWatchmanGoal(db, target: group, verdicts: ["met"])
            try TestDatabase.insertWatchmanGoal(db, target: ownGoal, verdicts: ["open"])
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-09T15:05:00Z' WHERE target_id = ?",
                           arguments: [group])
            var reached: Set<Int64> = []
            for _ in 0..<4 {
                let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
                reached.insert(try session(db, target: task))
            }
            reached.insert(try session(db, target: group))
            _ = try session(db, target: ownGoal)
            _ = try session(db, target: TestDatabase.insertWorkbenchTarget(db, projectID: project))
            let finished = try session(db, target: group)
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-12-09T16:00:00Z' WHERE id = ?",
                           arguments: [finished])

            var statements = 0
            db.trace { _ in statements += 1 }
            defer { db.trace(options: [], nil) }
            XCTAssertEqual(try WatchmanGoalQueries.reachedSessions(db), reached)
            XCTAssertLessThanOrEqual(statements, 2, "no query per session")
        }
    }

    /// Each row that says Watchman had a session, and the near ones that do not, one session a case. In one statement.
    func testHadWatchmanReadsTheRowsThatStay() throws {
        let project = self.project
        try queue.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let open = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            for target in [goal, open] { try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met"]) }
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-09T15:05:00Z' WHERE target_id = ?", arguments: [goal])
            func item(_ kind: String, key: String = "") -> (Int64) throws -> Void {
                { id in
                    try db.execute(sql: """
                        INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, guard_key, created_at)
                        VALUES (?, ?, ?, ?, ?, ?, '2026-12-09T14:00:00Z')
                        """, arguments: [project, id, kind, kind == "guard" ? "guard" : "ask", id, key])
                }
            }
            func start(ok: Bool) -> (Int64) throws -> Void {
                { id in
                    try db.execute(sql: """
                        INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok)
                        VALUES (?, 'drive', ?, '2026-12-09T14:00:00Z', ?)
                        """, arguments: [goal, id, ok])
                }
            }
            let cases: [(name: String, had: Bool, write: (Int64) throws -> Void)] = [
                ("nothing", false, { _ in }),
                ("the hand-over's line", true, { try TestDatabase.insertHandOverLine(db, session: $0, goal: goal) }),
                ("a line of a session not handed over", false,
                 { try TestDatabase.insertHandOverLine(db, session: $0, goal: goal, armed: false) }),
                ("a line about a goal still open", false, { try TestDatabase.insertHandOverLine(db, session: $0, goal: open) }),
                ("an ask it answered", true, item("ask")),
                ("a stopped call it checked", true, item("guard", key: "k")),
                ("a held first prompt", false, item("guard")),
                ("started by it", true, start(ok: true)),
                ("a start that failed", false, start(ok: false))
            ]
            let ids = try cases.map { _ in try session(db, target: goal) }
            for (one, id) in zip(cases, ids) { try one.write(id) }

            var statements = 0
            db.trace { _ in statements += 1 }
            defer { db.trace(options: [], nil) }
            let had = try WatchmanGoalQueries.hadWatchman(db, among: Set(ids))
            for (one, id) in zip(cases, ids) { XCTAssertEqual(had.contains(id), one.had, one.name) }
            XCTAssertEqual(statements, 1, "no query per session")
            XCTAssertEqual(try WatchmanGoalQueries.hadWatchman(db, among: [ids[0], ids[1]]), [ids[1]], "only the asked ones")
            XCTAssertEqual(try WatchmanGoalQueries.hadWatchman(db, among: []), [])
            XCTAssertEqual(statements, 2, "nothing reached: no read")
        }
    }

    /// The evidence is of the reached goal the session shows: what Watchman did for another goal says nothing about it.
    func testHadWatchmanIsScopedToTheReachedGoalShown() throws {
        let project = self.project
        try queue.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: goal)
            let other = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            for target in [goal, other] {
                try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["met"])
                try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-09T15:05:00Z' WHERE target_id = ?",
                               arguments: [target])
            }
            func item(on target: Int64) -> (Int64) throws -> Void {
                { id in
                    try db.execute(sql: """
                        INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, created_at)
                        VALUES (?, ?, ?, 'ask', 'ask', ?, '2026-12-09T14:00:00Z')
                        """, arguments: [project, id, target, id])
                }
            }
            func start(on target: Int64) -> (Int64) throws -> Void {
                { id in
                    try db.execute(sql: """
                        INSERT INTO watchman_starts (target_id, cause, session_id, started_at, ok)
                        VALUES (?, 'drive', ?, '2026-12-09T14:00:00Z', 1)
                        """, arguments: [target, id])
                }
            }
            let cases: [(name: String, had: Bool, write: (Int64) throws -> Void)] = [
                ("a line about another reached goal", false,
                 { try TestDatabase.insertHandOverLine(db, session: $0, goal: other) }),
                ("an item of another goal", false, item(on: other)),
                ("a start for another goal", false, start(on: other)),
                ("an item of a task under the goal", true, item(on: task)),
                ("a start for a task under the goal", true, start(on: task))
            ]
            let ids = try cases.map { _ in try session(db, target: goal) }
            for (one, id) in zip(cases, ids) { try one.write(id) }
            let had = try WatchmanGoalQueries.hadWatchman(db, among: Set(ids))
            for (one, id) in zip(cases, ids) { XCTAssertEqual(had.contains(id), one.had, one.name) }
        }
    }

    /// As Go's `WatchmanMergeRuleOn`: a sub-session held through its parent merges under the parent's goals too.
    func testTreeMergeCapCountsTheCoveringSessionsGoals() throws {
        try queue.write { db in
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let above = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            for target in [goal, above] { try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"]) }
            try TestDatabase.setMergeCap(db, target: above, "off")
            let parent = try session(db, target: above)
            let sub = try session(db, target: goal)
            try db.execute(sql: "UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?", arguments: [parent, sub])
            try TestDatabase.armWatchman(db, "session", parent)
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: sub)?.treeMergeCap, .off)
            try TestDatabase.armWatchman(db, "session", sub)
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: sub)?.treeMergeCap, .project,
                           "held in its own right, the walk stops at it")
        }
    }

    /// Edit opens the goal the view shows: after the reach the arming rows are gone, yet the view keeps the group's
    /// reached goal — the sheet must too, not the session's own target (the panel's rule).
    func testShownSnapshotIsThePanelsGoal() throws {
        try queue.write { db in
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            try TestDatabase.insertWatchmanGoal(db, target: group, verdicts: ["met"])
            try TestDatabase.armWatchman(db, "target", group)
            let mine = try session(db, target: task)
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: mine, shown: true)?.goalTarget, group)
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-09T15:05:00Z' WHERE target_id = ?",
                           arguments: [group])
            try db.execute(sql: "DELETE FROM watchman_arming")
            XCTAssertEqual(try WatchmanGoalQueries.panel(db, session: mine)?.targetID, group)
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: mine, shown: true)?.goalTarget, group,
                           "the reached goal the panel shows")
            XCTAssertEqual(try WatchmanGoalQueries.snapshot(db, session: mine, shown: false)?.goalTarget, task,
                           "a hand-over still writes on its own target")
        }
    }

    func testJudgeFailing() throws {
        try queue.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: target, verdicts: ["open"])
            let mine = try session(db, target: target)
            func failing(_ set: String) throws -> Bool {
                try db.execute(sql: "UPDATE watchman_goals SET \(set)")
                return try XCTUnwrap(WatchmanGoalQueries.panel(db, session: mine)).judgeFailing
            }
            XCTAssertFalse(try failing("judge_failures = 2"))
            XCTAssertTrue(try failing("judge_failures = 3"))
            XCTAssertFalse(try failing("reached_at = '2026-12-09T15:05:00Z'"))
        }
    }

    func testChatMarksAndConversation() throws {
        try queue.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            XCTAssertNil(try WatchmanGoalQueries.conversation(db, target: target))
            for (id, updated) in [(1, "2026-12-09T03:00:00Z"), (2, "2026-12-09T02:00:00Z")] {
                try db.execute(sql: """
                    INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                    VALUES (?, 't', 'watchman_goal', ?, ?, ?)
                    """, arguments: [id, String(target), updated, updated])
            }
            XCTAssertEqual(try WatchmanGoalQueries.conversation(db, target: target), 1, "the last used")
            for (id, key) in [(1, nil), (2, "turn-1"), (3, "watchman:item:7"), (4, "watchman:reached:2:99"), (5, "watchman:x"),
                              (6, "watchman:reached:3:99:1796880900"), (7, "watchman:reached:3:99:0")] {
                try db.execute(sql: """
                    INSERT INTO chat_messages (id, conversation_id, role, text, created_at, client_key)
                    VALUES (?, 1, 'assistant', 'x', '2026-12-09T03:00:00Z', ?)
                    """, arguments: [id, key])
            }
            XCTAssertEqual(try WatchmanGoalQueries.chatMarks(db, conversation: 1),
                           [3: .decision(item: 7), 4: .goalReached(handedAt: nil), 5: .note,
                            6: .goalReached(handedAt: Date(timeIntervalSince1970: 1_796_880_900)), 7: .goalReached(handedAt: nil)],
                           "the hand-over's start rides in the key; an older key has none")
        }
    }

    func testProgressDecodesGosReply() throws {
        let json = Data("""
            {"ok":true,"progress":{"target_id":4,"met":2,"total":5,"merged":4,"tasks":7,"running":1,"rounds_today":3,
            "decisions":9,"corrections":1,"items":[{"target_id":6,"title":"Cache","stage":"review","blocked":true,
            "snoozed_until":"2026-12-11T00:00:00Z","now":"","since_change_ns":3600000000000,"session_id":0,
            "rounds":[{"start":"2026-12-10T08:00:00Z","sent_back":true}]},
            {"target_id":7,"title":"Next","stage":"gate","blocked":false,"now":"Run","since_change_ns":0,"session_id":9,"rounds":null}],
            "timeline":[{"at":"2026-12-10T08:00:00.5Z","kind":"criterion","text":"x: met","ref":"criterion:3"},
            {"at":"2026-12-10T08:00:00Z","kind":"new","text":"y","ref":"later"}]}}
            """.utf8)
        let progress = try XCTUnwrap(JSONDecoder().decode(WatchmanProgressReply.self, from: json).progress)
        XCTAssertEqual(progress.items.map(\.stage), [.review, nil], "an unknown stage is no failure")
        XCTAssertEqual(progress.items[0].sinceChange, 3600)
        XCTAssertEqual(progress.items[0].rounds.map(\.sentBack), [true])
        XCTAssertNotNil(progress.items[0].snoozedUntil)
        XCTAssertEqual(progress.timeline.map(\.ref), [.criterion(3), nil])
        let empty = Data("""
            {"target_id":0,"met":0,"total":0,"merged":0,"tasks":0,"running":0,"rounds_today":0,"decisions":0,"corrections":0,
            "items":null,"timeline":null}
            """.utf8)
        let bare = try JSONDecoder().decode(WatchmanProgress.self, from: empty)
        XCTAssertEqual(bare.items, [])
        XCTAssertEqual(bare.criteria, [], "an older CLI")
        XCTAssertFalse(bare.heldByRewrite, "an older CLI")
        XCTAssertEqual(progress.items[0].serves, [], "absent: none")
        XCTAssertTrue(progress.items[0].changes.isEmpty, "absent: none known")
    }

    /// #2811: what Go emits (`internal/watchmangoal/testdata/progress.json`, `TestProgressJSONGolden`) decodes on the
    /// Mac whole, the criteria a task serves and its changes included.
    func testProgressDecodesGosShape() throws {
        let url = URL(fileURLWithPath: #filePath) // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/watchmangoal/testdata/progress.json")
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: Data(contentsOf: url))
        let task = try XCTUnwrap(progress.items.first)
        XCTAssertEqual(task.serves, [11, 13])
        XCTAssertEqual(task.changes, WatchmanProgress.Changes(
            pr: 42, prState: "open", branch: "feature/cache", additions: 212, deletions: 38,
            commits: ["a41c2f0", "9b0e1d3"]))
        XCTAssertFalse(task.changes.isEmpty)
        XCTAssertEqual(task.rounds.map(\.end), [nil])
        XCTAssertEqual(progress.rootSessionID, 9)
        let line = try XCTUnwrap(task.line)
        XCTAssertEqual([line.messageID, line.sessionID], [51, 9])
        XCTAssertEqual([line.state, line.reason], ["queued", "agent_busy"])
        XCTAssertEqual(line.queuedAt, AutomationDates.parse("2026-12-10T08:00:00Z"))
        XCTAssertNil(progress.items.last?.line, "absent: none")
        XCTAssertNotNil(task.nowSince)
        XCTAssertTrue(task.stalled)
        XCTAssertTrue(task.longCall)
        XCTAssertEqual(task.stalledSince, AutomationDates.parse("2026-12-10T08:00:00Z"))
        XCTAssertEqual(task.restartedAt, AutomationDates.parse("2026-12-10T08:31:00Z"))
        XCTAssertNil(progress.items.last?.stalledSince, "absent: not stalled")
        XCTAssertEqual(progress.rootLine?.messageID, 52)
        XCTAssertEqual([progress.rootLine?.state, progress.rootLine?.reason], ["failed", "not_running"])
        XCTAssertEqual(progress.criteria, [
            WatchmanProgress.Criterion(id: 11, tasks: 3, merged: 3, judgedAfterMerge: true),
            WatchmanProgress.Criterion(id: 13, tasks: 2, merged: 1, waitsFor: [6], uncheckable: true)
        ])
        XCTAssertTrue(progress.heldByRewrite)
        let group = try XCTUnwrap(progress.elsewhere.first)
        XCTAssertEqual([group.targetID, Int64(group.openLeaves)], [40, 5])
        XCTAssertEqual(group.title, "Export pipeline")
        XCTAssertTrue(group.clean)
        let old = Data("""
        {"target_id":7,"met":0,"total":0,"merged":0,"tasks":0,"running":0,"rounds_today":0,"decisions":0,"corrections":0}
        """.utf8)
        XCTAssertEqual(try JSONDecoder().decode(WatchmanProgress.self, from: old).elsewhere, [], "an older CLI")
        XCTAssertNil(try JSONDecoder().decode(WatchmanProgress.self, from: old).rootLine, "an older CLI")
    }
}
