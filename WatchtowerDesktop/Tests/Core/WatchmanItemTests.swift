import XCTest
import GRDB
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// A call the guard hook stopped (`kind = 'guard'`, 00259): only the owner's
/// stop waits for him; an answered one is a command allowed, refused or sent
/// back, with its own title, never a decision to count or judge.
final class WatchmanItemTests: XCTestCase {
    private let created = AutomationDates.parse("2026-12-25T01:00:00Z") ?? .distantPast

    private func guardItem(
        _ choice: String, outcome: String = "answered", state: String = "done", error: String = "", delivery: String = ""
    ) -> WatchmanItem {
        WatchmanItem(id: 1, sessionID: 5, kind: "guard", state: state, outcome: outcome,
                     question: "unreadable — Bash: make deploy", choice: choice, parkReason: "unreadable",
                     delivery: delivery, errorText: error, createdAt: created)
    }

    /// The titles of the spec's storage table; the owner's stop says what it is about.
    func testGuardTitles() {
        let cases: [(item: WatchmanItem, title: String)] = [
            (guardItem("", outcome: "parked"), "Parked: a command that could not be read"),
            (guardItem("allow"), "Command allowed once"),
            (guardItem("deny"), "Command refused"),
            (guardItem("deny", error: "model unavailable"), "Command not checked"),
            (guardItem("rewrite"), "Command sent back to rewrite")
        ]
        for one in cases {
            XCTAssertEqual(WatchmanJournalCopy.outcome(one.item), one.title)
        }
        XCTAssertEqual(WatchmanJournalCopy.outcome(guardItem("allow", delivery: "held")), "Command allowed once",
                       "how the line travels does not hide what became of the command")
        XCTAssertNil(guardItem("", outcome: "parked").guardTitle)
        XCTAssertNil(guardItem("", outcome: "", state: "queued").guardTitle)
        XCTAssertNil(WatchmanItem(id: 2, kind: "ask", choice: "allow", createdAt: created).guardTitle)
    }

    /// The Mac journal says why a command was refused or not checked, in one line; other titles stand alone.
    func testCommandNoteHasTheReason() {
        func note(_ choice: String, reason: String, error: String = "") -> String {
            var item = guardItem(choice, error: error)
            item.rationale = reason
            return WatchmanJournalCopy.commandNote(item)
        }
        XCTAssertEqual(note("deny", reason: "Deploys are yours.\nMore."), "Command refused: Deploys are yours.")
        XCTAssertEqual(note("deny", reason: ""), "Command refused")
        XCTAssertEqual(note("deny", reason: "", error: "model unavailable"), "Command not checked: model unavailable")
        XCTAssertEqual(note("allow", reason: "Safe here."), "Command allowed once")
        XCTAssertEqual(note("rewrite", reason: "Split it."), "Command sent back to rewrite")
    }

    func testOnlyAParkedGuardItemStartsANight() {
        XCTAssertTrue(guardItem("", outcome: "parked").startsNight)
        XCTAssertFalse(guardItem("deny").startsNight)
        XCTAssertFalse(guardItem("", outcome: "", state: "queued").startsNight)
        XCTAssertTrue(WatchmanItem(id: 2, kind: "ask", createdAt: created).startsNight)
    }

    func testOnlyAParkedGuardItemWaits() {
        XCTAssertTrue(guardItem("", outcome: "parked").waitsForOwner)
        for item in [guardItem("allow"), guardItem("deny"), guardItem("deny", error: "x"), guardItem("rewrite"),
                     guardItem("", outcome: "", state: "queued")] {
            XCTAssertFalse(item.waitsForOwner)
            XCTAssertFalse(item.isJudgeable)
        }
    }

    /// A permission prompt sent back to be rewritten reads as a command, in the model and in every read; the model's
    /// own deny stays a decision.
    func testAPromptSentBackIsACommand() throws {
        func prompt(_ choice: String) -> WatchmanItem {
            WatchmanItem(id: 1, kind: "permission", state: "done", outcome: "answered", choice: choice, createdAt: created)
        }
        XCTAssertEqual(WatchmanJournalCopy.outcome(prompt("rewrite")), "Command sent back to rewrite")
        XCTAssertFalse(prompt("rewrite").isJudgeable)
        XCTAssertFalse(prompt("rewrite").startsNight)
        XCTAssertNil(prompt("deny").guardTitle)
        XCTAssertTrue(prompt("deny").isJudgeable)
        XCTAssertTrue(prompt("deny").startsNight)

        let queue = try TestDatabase.create()
        let now = created
        try queue.write { db in
            let workbench = try TestDatabase.insertWorkbench(db)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            var ids: [Int64] = []
            for (index, row) in [("rewrite", ""), ("rewrite", "it changed"), ("deny", "")].enumerated() {
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, choice, error,
                        question, created_at)
                    VALUES (?, ?, 'permission', 'permission', ?, 'done', 'answered', ?, ?, 'Bash: ls', '2026-12-25T01:00:00Z')
                    """, arguments: [workbench, goal, index + 1, row.0, row.1])
                ids.append(db.lastInsertedRowID)
            }
            let decisions = try WatchmanJournalQueries.decisions(db, target: goal, session: 0, workbench: workbench)
            XCTAssertEqual(decisions.items.map(\.id), [ids[2]])
            XCTAssertEqual([decisions.total, decisions.new], [1, 1])
            let night = try XCTUnwrap(try WatchmanJournalQueries.nights(db, limit: 1).first)
            XCTAssertEqual(night.commands.map(\.id), [ids[0], ids[1]])
            XCTAssertEqual(night.decided.map(\.id), [ids[2]])
            XCTAssertEqual(try ids.map { try WatchmanFeedbackQueries.ok(db, itemID: $0, now: now) }, [false, false, true])
        }
    }

    /// The reads agree: the waiting list has the parked one, the decisions and their counts none, no OK or
    /// Correct… is stored, and the journal lists the answered ones apart from the decisions.
    func testGuardItemsInTheReads() throws {
        let queue = try TestDatabase.create()
        let now = created
        try queue.write { db in
            let workbench = try TestDatabase.insertWorkbench(db)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            let rows = [("answered", "allow", ""), ("answered", "deny", ""), ("answered", "deny", "model unavailable"),
                        ("answered", "rewrite", ""), ("parked", "", "")]
            for (index, row) in rows.enumerated() {
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, choice, error,
                        question, created_at)
                    VALUES (?, ?, 'guard', 'guard', ?, 'done', ?, ?, ?, 'unreadable — Bash: make deploy', '2026-12-25T01:00:00Z')
                    """, arguments: [workbench, goal, index + 1, row.0, row.1, row.2])
                let id = db.lastInsertedRowID
                XCTAssertFalse(try WatchmanFeedbackQueries.ok(db, itemID: id, now: now))
                XCTAssertFalse(try WatchmanFeedbackQueries.correct(db, itemID: id, text: "never", now: now))
            }
            let decisions = try WatchmanJournalQueries.decisions(db, target: goal, session: 0, workbench: workbench)
            XCTAssertEqual([decisions.items.count, decisions.total, decisions.new], [0, 0, 0])
            let waiting = try WatchmanJournalQueries.waiting(db, target: goal, session: 0, workbench: workbench)
            XCTAssertEqual(waiting.map(\.outcome), ["parked"])

            let night = try XCTUnwrap(try WatchmanJournalQueries.nights(db, limit: 1).first)
            XCTAssertEqual(night.waiting.count, 1)
            XCTAssertEqual(night.commands.compactMap(\.guardTitle),
                           ["Command allowed once", "Command refused", "Command not checked", "Command sent back to rewrite"])
            XCTAssertEqual(night.items.count, 5)
            XCTAssertEqual(night.scoped(to: workbench).commands.count, 4)
            XCTAssertTrue(night.scoped(to: workbench + 1).commands.isEmpty)
            let counts = WatchmanNightCounts(night)
            XCTAssertEqual([counts.decided, counts.unsure, counts.waiting], [0, 0, 1])
        }
    }
}
