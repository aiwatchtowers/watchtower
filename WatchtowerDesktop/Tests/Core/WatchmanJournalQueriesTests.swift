import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The journal's reads over `watchman_items` / `watchman_gaps` (spec §10):
/// nights from noon to noon, Waiting for you, Checks nobody ran, gaps and cost.
final class WatchmanJournalQueriesTests: XCTestCase {
    /// The tests' local zone: UTC+1, so noon local is 11:00Z.
    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 3600) ?? .gmt
        return calendar
    }()

    private func date(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }

    @discardableResult
    private func item(
        _ db: Database,
        workbench: Int64,
        created: String,
        kind: String = "ask",
        state: String = "done",
        outcome: String = "answered",
        unsure: Int = 1,
        feedback: String = "",
        checkDone: String? = nil,
        cost: Double = 0,
        question: String = "Q",
        parkReason: String = "",
        error: String = "",
        session: Int64? = nil,
        target: Int64? = nil,
        rationale: String = ""
    ) throws -> Int64 {
        let ref = try Int64.fetchOne(db, sql: "SELECT COALESCE(MAX(ref_id), 0) + 1 FROM watchman_items") ?? 1
        try db.execute(sql: """
            INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, unsure, feedback,
                check_done_at, cost_usd, question, park_reason, error, created_at,
                session_id, target_id, rationale)
            VALUES (?, ?, 'ask', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            """, arguments: [workbench, kind, ref, state, outcome, unsure, feedback, checkDone, cost, question,
                             parkReason, error, created, session, target, rationale])
        return db.lastInsertedRowID
    }

    private func nights(_ queue: DatabaseQueue, limit: Int = 10) throws -> [WatchmanNight] {
        let calendar = calendar
        return try queue.read { try WatchmanJournalQueries.nights($0, limit: limit, calendar: calendar) }
    }

    private func session(_ db: Database, workbench: Int64, target: Int64? = nil) throws -> Int64 {
        let id = try TerminalSessionQueries.create(db, .init(
            projectID: workbench, kind: .claude, title: "one", folderPath: "/tmp/acme",
            agentSessionID: UUID().uuidString.lowercased())).id
        try TestDatabase.setSessionTarget(db, session: id, target: target)
        return id
    }

    /// The ◈ menu's Journal: one session's nights only, and the limit counts its nights, not those of the others.
    func testNightsFilterBySession() throws {
        let queue = try TestDatabase.create()
        let (mine, other) = try queue.write { db -> (Int64, Int64) in
            let wb = try TestDatabase.insertWorkbench(db)
            let (mine, other) = try (session(db, workbench: wb), session(db, workbench: wb))
            try item(db, workbench: wb, created: "2026-11-14T01:00:00Z", question: "mine, older", session: mine)
            try item(db, workbench: wb, created: "2026-11-15T01:00:00Z", question: "other's night", session: other)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", question: "mine", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:10:00Z", question: "other", session: other)
            try item(db, workbench: wb, created: "2026-11-16T01:20:00Z", question: "nobody's")
            return (mine, other)
        }
        let calendar = calendar
        try queue.read { db in
            let nights = try WatchmanJournalQueries.nights(db, limit: 2, session: mine, calendar: calendar)
            XCTAssertEqual(nights.map { $0.decided.map(\.question) }, [["mine"], ["mine, older"]])
            XCTAssertEqual(try WatchmanJournalQueries.nights(db, limit: 9, session: other, calendar: calendar).count, 2)
            XCTAssertEqual(try WatchmanJournalQueries.nights(db, limit: 9, session: 999, calendar: calendar).count, 0)
            XCTAssertEqual(try WatchmanJournalQueries.nights(db, limit: 9, calendar: calendar).first?.decided.count, 3)
        }
    }

    /// The side panel's decisions: the goal's subtree, by target or else by session; the owner's merges are none.
    func testDecisionsOfAGoal() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: wb)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: wb, parentID: goal)
            let other = try TestDatabase.insertWorkbenchTarget(db, projectID: wb)
            let mine = try session(db, workbench: wb, target: goal)
            let child = try session(db, workbench: wb, target: task)
            let stranger = try session(db, workbench: wb, target: other)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", feedback: "ok", question: "ok'd", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:01:00Z", question: "child", session: child, target: task)
            try item(db, workbench: wb, created: "2026-11-16T01:02:00Z", kind: "merge", outcome: "merged",
                     question: "merged", session: mine, rationale: "checks passed")
            for rationale in WatchmanJournalQueries.ownerMergeRationales {
                try item(db, workbench: wb, created: "2026-11-16T01:03:00Z", kind: "merge", outcome: "merged",
                         question: "owner's merge", session: mine, rationale: rationale)
            }
            try item(db, workbench: wb, created: "2026-11-16T01:04:00Z", question: "elsewhere", session: stranger)
            try item(db, workbench: wb, created: "2026-11-16T01:05:00Z", question: "moved", session: mine, target: other)
            try item(db, workbench: wb, created: "2026-11-16T01:06:00Z", outcome: "parked", question: "waits", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:07:00Z", outcome: "owner_first", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:08:00Z", state: "queued", outcome: "", session: mine)
            let read = try WatchmanJournalQueries.decisions(db, target: goal, session: mine, workbench: wb)
            XCTAssertEqual(read.items.map(\.question), ["merged", "child", "ok'd"])
            XCTAssertEqual([read.total, read.new], [3, 1], "a merge takes no OK, so it is never new")
            XCTAssertEqual(try WatchmanJournalQueries.items(db, ids: [read.items[0].id]).map(\.question), ["merged"])
        }
    }

    /// Left for you on the reached card: the goal's items that wait for the owner — parked or handed with no
    /// feedback, a failed step — by Go's `WatchmanWaitingClause`; a settled one, Mark done or another goal's is none.
    func testWaitingOfAGoal() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: wb)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: wb, parentID: goal)
            let other = try TestDatabase.insertWorkbenchTarget(db, projectID: wb)
            let mine = try session(db, workbench: wb, target: goal)
            try TestDatabase.insertWatchmanGoal(db, target: goal, verdicts: ["met"])
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", outcome: "parked", question: "parked",
                     session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:01:00Z", outcome: "handed", question: "handed",
                     target: task)
            try item(db, workbench: wb, created: "2026-11-16T01:02:00Z", kind: "handover", question: "failed step",
                     error: "starting the next session: host busy", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:03:00Z", outcome: "parked", feedback: "ok",
                     question: "judged", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:04:00Z", question: "answered", session: mine)
            try item(db, workbench: wb, created: "2026-11-16T01:05:00Z", outcome: "parked", question: "elsewhere",
                     target: other)
            let done = try item(db, workbench: wb, created: "2026-11-16T01:06:00Z", outcome: "parked",
                                question: "marked done", session: mine)
            XCTAssertTrue(try WatchmanFeedbackQueries.ownerDone(db, itemID: done))
            XCTAssertEqual(try WatchmanJournalQueries.waiting(db, target: goal, session: mine, workbench: wb)
                .map(\.question), ["failed step", "handed", "parked"])
            let snapshot = try XCTUnwrap(WatchmanSessionSnapshot.read(db, session: mine))
            XCTAssertEqual(snapshot.waiting.map(\.question), ["failed step", "handed", "parked"],
                           "the session's view reads them with its goal")
            // Opened from Left for you, each says why it waits — the failed start's error, never "Answered".
            XCTAssertEqual(snapshot.waiting.map(WatchmanSessionCopy.outcome), [
                "The next session did not start: starting the next session: host busy",
                WatchmanJournalCopy.waitingReason(snapshot.waiting[1]),
                WatchmanJournalCopy.waitingReason(snapshot.waiting[2])
            ])
        }
    }

    /// The owner's merges are named by Go's constants.
    func testOwnerMergeRationalesMatchGo() throws {
        let cmdDir = WatchmanStartMarkersTests.goGolden.deletingLastPathComponent().deletingLastPathComponent()
        let go = try String(contentsOf: cmdDir.appendingPathComponent("watchman_autofinish.go"), encoding: .utf8)
        for rationale in WatchmanJournalQueries.ownerMergeRationales { XCTAssertTrue(go.contains("= \"\(rationale)\""), rationale) }
    }

    /// 11:59 local belongs to the night before; 12:00 local starts a new one.
    func testNightBoundaryAtNoon() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db, name: "acme-api")
            try item(db, workbench: wb, created: "2026-11-16T10:59:00Z", question: "before noon") // 11:59 local
            try item(db, workbench: wb, created: "2026-11-16T11:00:00Z", question: "at noon") // 12:00 local
            try item(db, workbench: wb, created: "2026-11-15T23:30:00Z", question: "after midnight") // 00:30 local
        }
        let nights = try nights(queue)
        XCTAssertEqual(nights.map(\.date), [date("2026-11-16T11:00:00Z"), date("2026-11-15T11:00:00Z")])
        XCTAssertEqual(nights[0].decided.map(\.question), ["at noon"])
        XCTAssertEqual(nights[1].decided.map(\.question), ["after midnight", "before noon"])
        XCTAssertEqual(nights[0].decided.first?.workbenchName, "acme-api")
        // The limit counts nights, newest first.
        XCTAssertEqual(try self.nights(queue, limit: 1).map(\.date), [date("2026-11-16T11:00:00Z")])
    }

    /// Waiting for you: parked and handed items the owner has not acknowledged.
    func testWaitingHoldsParkedAndHanded() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", outcome: "parked", question: "parked",
                     parkReason: "the PR was closed")
            try item(db, workbench: wb, created: "2026-11-16T01:10:00Z", outcome: "handed", question: "handed")
            try item(db, workbench: wb, created: "2026-11-16T01:20:00Z", outcome: "parked", feedback: "ok",
                     question: "parked, seen")
            try item(db, workbench: wb, created: "2026-11-16T01:30:00Z", outcome: "answered", question: "answered")
            try item(db, workbench: wb, created: "2026-11-16T01:40:00Z", state: "deciding", outcome: "",
                     question: "deciding")
        }
        let night = try XCTUnwrap(nights(queue).first)
        XCTAssertEqual(night.waiting.map(\.question), ["parked", "handed"])
        XCTAssertEqual(night.waiting.first?.parkReason, "the PR was closed")
        XCTAssertEqual(night.decided.map(\.question), ["parked, seen", "answered"])
        XCTAssertEqual(night.pending.map(\.question), ["deciding"])
    }

    /// The busy line: the rule of Go's `db.CountDecidingWatchmanItems`, a
    /// deciding item whose lease still runs, its last second included. An
    /// expired one is nobody's work: Watchman stopped in the middle of it.
    func testLiveDecidingLeavesOutAnExpiredLease() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            for (question, state, lease) in [
                ("runs", "deciding", "2026-11-16T01:50:00Z"), ("last second", "deciding", "2026-11-16T01:45:00Z"),
                ("expired", "deciding", "2026-11-16T01:44:59Z"), ("no lease", "deciding", nil),
                ("queued", "queued", "2026-11-16T01:50:00Z")
            ] {
                let id = try item(db, workbench: wb, created: "2026-11-16T01:40:00Z", state: state, outcome: "",
                                  question: question)
                try db.execute(sql: "UPDATE watchman_items SET lease_until = ? WHERE id = ?", arguments: [lease, id])
            }
        }
        let now = date("2026-11-16T01:45:00Z")
        let live = try queue.read { try WatchmanJournalQueries.liveDeciding($0, now: now) }
        XCTAssertEqual(live.map(\.question), ["runs", "last second"])
    }

    /// What the row of a stopped command needs to be answered in the journal (#1397).
    func testWaitingReadsAStoppedCommand() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            let live = try session(db, workbench: wb)
            let ended = try session(db, workbench: wb)
            try db.execute(sql: "UPDATE terminal_sessions SET finished_at = '2026-11-16T02:00:00Z' WHERE id = ?", arguments: [ended])
            let stop = try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", kind: "guard", outcome: "parked", session: live)
            try db.execute(sql: "UPDATE watchman_items SET guard_key = 'k', guard_text = 'gh pr merge 48', merge_pr = '{}' WHERE id = ?",
                           arguments: [stop])
            try item(db, workbench: wb, created: "2026-11-16T01:10:00Z", kind: "guard", outcome: "parked", session: ended)
        }
        let waiting = try XCTUnwrap(nights(queue).first).waiting
        XCTAssertEqual(waiting.map(\.hasGuardKey), [true, false])
        XCTAssertEqual(waiting.map(\.guardText), ["gh pr merge 48", ""])
        XCTAssertEqual(waiting.map(\.mergePR), ["{}", ""])
        XCTAssertEqual(waiting.map(\.sessionEnded), [false, true])
    }

    /// A check is listed until someone runs it; it never counts as decided.
    func testChecksListUntilDone() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T02:00:00Z", kind: "check", question: "tray check")
            try item(db, workbench: wb, created: "2026-11-16T02:10:00Z", kind: "check",
                     checkDone: "2026-11-16T09:00:00Z", question: "ran")
        }
        let night = try XCTUnwrap(nights(queue).first)
        XCTAssertEqual(night.checks.map(\.question), ["tray check"])
        XCTAssertTrue(night.decided.isEmpty)
        try queue.write { db in
            try db.execute(sql: "UPDATE watchman_items SET check_done_at = '2026-11-16T09:30:00Z'")
        }
        XCTAssertEqual(try nights(queue).first?.checks, [])
    }

    /// Each night carries the gaps it overlaps and the cost of its own items.
    func testGapsAndCostPerNight() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", cost: 1.25)
            try item(db, workbench: wb, created: "2026-11-16T03:00:00Z", outcome: "parked", cost: 0.75)
            try item(db, workbench: wb, created: "2026-11-15T01:00:00Z", cost: 2)
            try db.execute(sql: """
                INSERT INTO watchman_gaps (started_at, ended_at) VALUES
                    ('2026-11-16T01:10:00Z', '2026-11-16T02:00:00Z'),
                    ('2026-11-14T01:00:00Z', '2026-11-14T02:00:00Z')
                """)
        }
        let nights = try nights(queue)
        XCTAssertEqual(nights.map(\.costUSD), [2, 2])
        XCTAssertEqual(nights[0].gaps, [date("2026-11-16T01:10:00Z")...date("2026-11-16T02:00:00Z")])
        XCTAssertEqual(nights[1].gaps, [])
    }

    /// Home's row is last night's or tonight's, only when it did something.
    func testHomeNightIsLastNightOnly() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z")
            try item(db, workbench: wb, created: "2026-11-16T02:00:00Z", outcome: "parked")
        }
        let calendar = calendar
        func home(_ now: String) throws -> WatchmanNightCounts? {
            try queue.read { try WatchmanJournalQueries.homeNight($0, now: self.date(now), calendar: calendar) }
        }
        let start = date("2026-11-15T11:00:00Z")
        XCTAssertEqual(try home("2026-11-16T07:00:00Z"), WatchmanNightCounts(start: start, decided: 1, unsure: 1, waiting: 1))
        XCTAssertNotNil(try home("2026-11-16T15:00:00Z"), "the afternoon after still shows last night")
        XCTAssertNil(try home("2026-11-17T15:00:00Z"), "two nights later: gone")
    }

    func testPrecedentTitlesAreFirstLines() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try db.execute(sql: """
                INSERT INTO watchman_precedents (id, workbench_id, source, source_key, category, situation, decided_at)
                VALUES (7, ?, 'ask', 'a7', 'design', 'Sidebar width per workbench\nmore', '2026-11-01T00:00:00Z')
                """, arguments: [wb])
        }
        let titles = try queue.read { try WatchmanJournalQueries.precedentTitles($0, ids: [7, 8]) }
        XCTAssertEqual(titles, [7: "Sidebar width per workbench"])
    }

    /// Noon stays noon on DST days in Europe/Berlin: the spring-forward
    /// night is 23 h, the fall-back night 25 h, and each night ends where
    /// the next starts.
    func testNightBoundaryOnDSTDays() throws {
        var berlin = Calendar(identifier: .gregorian)
        berlin.timeZone = try XCTUnwrap(TimeZone(identifier: "Europe/Berlin"))
        // 2026-03-29 02:00 CET → 03:00 CEST.
        let springStart = date("2026-03-28T11:00:00Z") // 12:00 CET
        let springEnd = date("2026-03-29T10:00:00Z") // 12:00 CEST
        XCTAssertEqual(WatchmanNight.start(of: date("2026-03-29T09:59:00Z"), calendar: berlin), springStart)
        XCTAssertEqual(WatchmanNight.start(of: springEnd, calendar: berlin), springEnd)
        XCTAssertEqual(WatchmanNight.end(of: springStart, calendar: berlin), springEnd)
        XCTAssertEqual(springEnd.timeIntervalSince(springStart), 23 * 3600)
        // 2026-10-25 03:00 CEST → 02:00 CET.
        let fallStart = date("2026-10-24T10:00:00Z") // 12:00 CEST
        let fallEnd = date("2026-10-25T11:00:00Z") // 12:00 CET
        XCTAssertEqual(WatchmanNight.start(of: date("2026-10-25T10:59:00Z"), calendar: berlin), fallStart)
        XCTAssertEqual(WatchmanNight.start(of: fallEnd, calendar: berlin), fallEnd)
        XCTAssertEqual(WatchmanNight.end(of: fallStart, calendar: berlin), fallEnd)
        XCTAssertEqual(fallEnd.timeIntervalSince(fallStart), 25 * 3600)
    }

    /// An empty tonight (only a queued item) does not hide last night.
    func testHomeNightSkipsAnEmptyTonight() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z") // last night
            try item(db, workbench: wb, created: "2026-11-16T13:00:00Z", state: "queued", outcome: "") // tonight
        }
        let calendar = calendar
        let counts = try queue.read {
            try WatchmanJournalQueries.homeNight($0, now: self.date("2026-11-16T15:00:00Z"), calendar: calendar)
        }
        XCTAssertEqual(counts, WatchmanNightCounts(start: date("2026-11-15T11:00:00Z"), decided: 1, unsure: 1, waiting: 0))
    }

    /// The owner answered first: not a decision, not counted, listed apart.
    func testOwnerFirstIsNotDecided() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", question: "decided")
            try item(db, workbench: wb, created: "2026-11-16T01:30:00Z", outcome: "owner_first", question: "owner")
            try item(db, workbench: wb, created: "2026-11-16T01:40:00Z", outcome: "superseded", question: "withdrawn")
        }
        let night = try XCTUnwrap(nights(queue).first)
        XCTAssertEqual(night.decided.map(\.question), ["decided"])
        XCTAssertEqual(night.ownerFirst.map(\.question), ["owner", "withdrawn"], "a superseded item is not a decision either")
        XCTAssertEqual(WatchmanNightCounts(night).decided, 1)
    }

    /// The bounded read still finds sparse nights in order and honours the limit.
    func testNightsReadOnlyTheNightsAsked() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            for day in ["2026-11-01", "2026-11-05", "2026-11-05", "2026-11-09", "2026-11-12"] {
                try item(db, workbench: wb, created: "\(day)T02:00:00Z")
            }
        }
        let starts = try nights(queue, limit: 3).map(\.date)
        XCTAssertEqual(starts, [date("2026-11-11T11:00:00Z"), date("2026-11-08T11:00:00Z"), date("2026-11-04T11:00:00Z")])
        XCTAssertEqual(try nights(queue, limit: 3)[2].decided.count, 2)
    }

    /// A malformed `precedent_ids` reads as no precedents, the row still shows.
    func testMalformedPrecedentsReadAsNone() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            let id = try item(db, workbench: wb, created: "2026-11-16T01:00:00Z")
            try db.execute(sql: "UPDATE watchman_items SET precedent_ids = 'not json' WHERE id = ?", arguments: [id])
        }
        let night = try XCTUnwrap(nights(queue).first)
        XCTAssertEqual(night.decided.first?.precedentIDs, [])
    }

    /// A night after tonight (an item stamped before the clock went back)
    /// is not Home's night; last night still is.
    func testHomeNightIgnoresAFutureNight() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z") // last night
            try item(db, workbench: wb, created: "2026-11-18T01:00:00Z", outcome: "parked") // a future night
        }
        let calendar = calendar
        let counts = try queue.read {
            try WatchmanJournalQueries.homeNight($0, now: self.date("2026-11-16T15:00:00Z"), calendar: calendar)
        }
        XCTAssertEqual(counts, WatchmanNightCounts(start: date("2026-11-15T11:00:00Z"), decided: 1, unsure: 1, waiting: 0))
    }

    /// A handover whose next session did not start waits for the owner, its
    /// error as the reason; one whose start is still owed is a decision.
    func testFailedHandoverStartWaits() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", kind: "handover", question: "failed",
                     error: "starting the next session: host busy")
            try item(db, workbench: wb, created: "2026-11-16T01:10:00Z", kind: "handover", question: "owed",
                     error: "next session not started yet")
        }
        let night = try XCTUnwrap(nights(queue).first)
        XCTAssertEqual(night.waiting.map(\.question), ["failed"])
        XCTAssertEqual(night.decided.map(\.question), ["owed"])
        XCTAssertEqual(night.waiting.first.map(WatchmanJournalCopy.waitingReason), "starting the next session: host busy")
        let failed = try XCTUnwrap(night.waiting.first)
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: failed.id) })
        XCTAssertEqual(try nights(queue).first?.waiting.count, 0, "Mark done takes it out of Waiting for you")
    }

    /// A stall item (tuning spec §4b, Go's stall watch) waits for the owner
    /// with its session's title, counts in Home's waiting (as Go's
    /// `WatchmanJournalSummaryTx`), and leaves both on Mark done.
    func testStallWaitsUntilMarkDone() throws {
        let queue = try TestDatabase.create()
        let stall = try queue.write { db -> Int64 in
            let wb = try TestDatabase.insertWorkbench(db, name: "acme-api")
            try db.execute(sql: """
                INSERT INTO terminal_sessions (id, project_id, kind, agent_session_id, title, folder_path)
                VALUES (41, ?, 'claude', 'uuid-41', 'Ship task 3 of the billing plan', '/tmp/acme')
                """, arguments: [wb])
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z")
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
                    question, park_reason, created_at, decided_at)
                VALUES (?, 41, 'stall', 'session', 41, 'done', 'parked', '',
                        'The agent stopped and did not go on after 3 pings', '2026-11-16T01:14:00Z',
                        '2026-11-16T01:14:00Z')
                """, arguments: [wb])
            return db.lastInsertedRowID
        }
        let night = try XCTUnwrap(nights(queue).first)
        XCTAssertEqual(night.waiting.map(\.id), [stall])
        XCTAssertFalse(night.decided.contains { $0.id == stall }, "a stall is not a decision")
        let waiting = try XCTUnwrap(night.waiting.first)
        XCTAssertTrue(waiting.isStall)
        XCTAssertEqual(waiting.sessionTitle, "Ship task 3 of the billing plan")
        XCTAssertEqual(WatchmanJournalCopy.stallTitle(waiting), "#41 Ship task 3 of the billing plan")
        XCTAssertTrue(waiting.sessionExists)
        let calendar = calendar
        let now = date("2026-11-16T07:00:00Z")
        func home() throws -> WatchmanNightCounts? {
            try queue.read { try WatchmanJournalQueries.homeNight($0, now: now, calendar: calendar) }
        }
        XCTAssertEqual(try home()?.waiting, 1, "Home's waiting count holds the stall")
        XCTAssertTrue(try queue.write { try WatchmanFeedbackQueries.ownerDone($0, itemID: stall) })
        XCTAssertEqual(try nights(queue).first?.waiting.count, 0, "Mark done takes it out of Waiting for you")
        XCTAssertEqual(try home()?.waiting, 0)
    }

    /// A stall whose session row was deleted reads as gone, with no title.
    func testStallWithSessionGone() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db, name: "acme-api")
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
                    question, park_reason, created_at)
                VALUES (?, 41, 'stall', 'session', 41, 'done', 'parked', '',
                        'The agent stopped and did not go on after 3 pings', '2026-11-16T01:14:00Z')
                """, arguments: [wb])
        }
        let waiting = try XCTUnwrap(nights(queue).first?.waiting.first)
        XCTAssertFalse(waiting.sessionExists)
        XCTAssertEqual(waiting.sessionTitle, "")
        XCTAssertEqual(WatchmanJournalCopy.stallTitle(waiting), "Session 41")
    }

    /// A stall whose session is being deleted (PROJ-17: `delete_requested_at`
    /// set) reads as gone too: the item stays, with no title and no session.
    func testStallWithSessionBeingDeleted() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db, name: "acme-api")
            try db.execute(sql: """
                INSERT INTO terminal_sessions (id, project_id, kind, agent_session_id, title, folder_path,
                    delete_requested_at)
                VALUES (41, ?, 'claude', 'uuid-41', 'Ship task 3 of the billing plan', '/tmp/acme',
                        '2026-11-16T02:00:00Z')
                """, arguments: [wb])
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome,
                    question, park_reason, created_at)
                VALUES (?, 41, 'stall', 'session', 41, 'done', 'parked', '',
                        'The agent stopped and did not go on after 3 pings', '2026-11-16T01:14:00Z')
                """, arguments: [wb])
        }
        let waiting = try XCTUnwrap(nights(queue).first?.waiting.first, "the item stays")
        XCTAssertFalse(waiting.sessionExists)
        XCTAssertEqual(waiting.sessionTitle, "")
        XCTAssertEqual(WatchmanJournalCopy.stallTitle(waiting), "Session 41")
    }

    /// The observation covers the tables the Desktop writes that the
    /// journal reads: an ask answered here, a session renamed or deleted.
    func testObservedTables() {
        XCTAssertEqual(Set(WatchmanJournalQueries.observedTables),
                       ["watchman_items", "watchman_gaps", "owner_asks", "terminal_sessions", "targets", "target_status_history",
                        "watchman_relevance"])
    }

    /// Go's `ofOwnerChat`: the owner's decisions said in the Watchman chat, of the goal or of a task under it, in the
    /// list and in its count; a session's own decision, another goal's and another workbench's are none.
    func testDecisionsSaidInTheChat() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let wb = try TestDatabase.insertWorkbench(db)
            let elsewhere = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: wb)
            let task = try TestDatabase.insertWorkbenchTarget(db, projectID: wb, parentID: goal)
            let other = try TestDatabase.insertWorkbenchTarget(db, projectID: wb)
            let dropped = try TestDatabase.insertWorkbenchTarget(db, projectID: wb, status: "dismissed", parentID: goal)
            let underDropped = try TestDatabase.insertWorkbenchTarget(db, projectID: wb, parentID: dropped)
            let foreign = try TestDatabase.insertWorkbenchTarget(db, projectID: elsewhere, parentID: goal)
            let underForeign = try TestDatabase.insertWorkbenchTarget(db, projectID: wb, parentID: foreign)
            let mine = try session(db, workbench: wb, target: goal)
            try item(db, workbench: wb, created: "2026-11-16T01:00:00Z", question: "watchman's", session: mine)
            let chat = "Said in the Watchman chat"
            func decide(
                _ text: String,
                _ at: String,
                workbench: Int64,
                target: Int64,
                session: Int64? = nil,
                by: String = "owner",
                why: String = chat
            ) throws {
                try db.execute(sql: """
                    INSERT INTO session_decisions (workbench_id, session_id, target_id, decided_by, decision, why,
                        owner_quote, created_at) VALUES (?, ?, ?, ?, ?, ?, 'my words', ?)
                    """, arguments: [workbench, session, target, by, text, why, at])
            }
            try decide("first", "2026-11-16T01:01:00Z", workbench: wb, target: goal)
            try decide("on a task", "2026-11-16T01:02:00Z", workbench: wb, target: task)
            try decide("another goal", "2026-11-16T01:03:00Z", workbench: wb, target: other)
            try decide("another workbench", "2026-11-16T01:04:00Z", workbench: elsewhere, target: goal)
            try decide("in a session", "2026-11-16T01:05:00Z", workbench: wb, target: goal, session: mine)
            try decide("its session is gone", "2026-11-16T01:06:00Z", workbench: wb, target: goal, why: "a reason")
            try decide("an agent's", "2026-11-16T01:07:00Z", workbench: wb, target: goal, by: "agent")
            try decide("dismissed", "2026-11-16T01:08:00Z", workbench: wb, target: dropped)
            try decide("under a dismissed one", "2026-11-16T01:09:00Z", workbench: wb, target: underDropped)
            try decide("another workbench's target", "2026-11-16T01:10:00Z", workbench: wb, target: foreign)
            try decide("under that one", "2026-11-16T01:11:00Z", workbench: wb, target: underForeign)
            let read = try WatchmanJournalQueries.decisions(db, target: goal, session: mine, workbench: wb)
            XCTAssertEqual(read.owner.map(\.decision), ["on a task", "first"], "Go counts the same targets")
            XCTAssertEqual(read.owner.first?.ownerQuote, "my words")
            XCTAssertEqual(read.items.map(\.question), ["watchman's"])
            XCTAssertEqual([read.total, read.new], [3, 1], "yours are in the total, never new to you")
            XCTAssertEqual(try WatchmanJournalQueries.decisions(db, target: goal, session: mine, workbench: nil).owner,
                           [], "a goal on no workbench")
        }
    }

    /// The words Go writes for a decision said in the chat are the ones the query looks for.
    func testOwnerChatWordsAreGos() throws {
        let file = "internal/db/session_decisions.go"
        var folder = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
        while folder.path != "/", !FileManager.default.fileExists(atPath: folder.appendingPathComponent(file).path) {
            folder.deleteLastPathComponent()
        }
        let source = try String(contentsOf: folder.appendingPathComponent(file), encoding: .utf8)
        let words = try XCTUnwrap(source.firstMatch(of: #/const OwnerChatDecisionWhy = "([^"]*)"/#)?.1)
        XCTAssertEqual(SessionDecisionQueries.ownerChatWhy, String(words))
    }
}
