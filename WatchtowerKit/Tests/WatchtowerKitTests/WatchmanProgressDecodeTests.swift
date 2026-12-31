import Foundation
import WatchtowerKit
import XCTest

/// What Part 5 of the Watchman plan (#3950) adds to a goal's progress, as the tower's `watchmanProgress` writes it. A
/// tower one version behind sends none of it.
final class WatchmanProgressDecodeTests: XCTestCase {
    private func progress(item: String = "", _ fields: String = "") throws -> WatchmanProgress {
        let record = try WatchmanSession.decode(payload: Data("""
        {"session_id":412,"target_id":318,"armed":true,"progress":{"target_id":318,"met":0,"total":1,"merged":0,"tasks":1,
          "items":[{"target_id":5,"title":"Atomic","stage":"code"\(item)}],"timeline":[]\(fields)}}
        """.utf8))
        return try XCTUnwrap(record.progress)
    }

    private func item(_ fields: String) throws -> WatchmanProgress.Item {
        try XCTUnwrap(progress(item: fields).items.first)
    }

    func testTasksElsewhere() throws {
        let some = try progress(#","elsewhere":[{"target_id":40,"title":"Export pipeline","open_leaves":5,"clean":true}]"#)
        XCTAssertEqual(some.elsewhere, [WatchmanProgress.Elsewhere(targetID: 40, title: "Export pipeline", openLeaves: 5, clean: true)])
        XCTAssertEqual(try progress().elsewhere, [], "an older tower")
    }

    func testLineOfATask() throws {
        let held = try item(#","line":{"message_id":51,"session_id":9,"state":"queued","reason":"agent_busy","queued_at":1765000000}"#)
        XCTAssertEqual(held.line, WatchmanProgress.Line(messageID: 51, sessionID: 9, state: "queued", reason: "agent_busy",
                                                        queuedAt: Date(timeIntervalSince1970: 1_765_000_000)))
        XCTAssertEqual(try item(#","line":{"message_id":51,"session_id":9,"state":"delivering","queued_at":1765000000}"#).line?.reason, "")
        XCTAssertNil(try item("").line, "an older tower, or no such line")
    }

    func testLongCallAndStall() throws {
        let long = try item(#","now":"Bash","now_since":1765000000,"stalled":true,"long_call":true"#)
        XCTAssertEqual(long.nowSince, Date(timeIntervalSince1970: 1_765_000_000))
        XCTAssertTrue(long.stalled)
        XCTAssertTrue(long.longCall)
        let old = try item("")
        XCTAssertNil(old.nowSince, "an older tower, or no open call")
        XCTAssertFalse(old.stalled)
        XCTAssertFalse(old.longCall)
    }

    func testStallTimes() throws {
        let stalled = try item(#","stalled":true,"stalled_since":1765000000,"restarted_at":1765000060"#)
        XCTAssertEqual(stalled.stalledSince, Date(timeIntervalSince1970: 1_765_000_000))
        XCTAssertEqual(stalled.restartedAt, Date(timeIntervalSince1970: 1_765_000_060))
        let old = try item(#","stalled":true"#)
        XCTAssertTrue(old.stalled)
        XCTAssertNil(old.stalledSince, "an older tower")
        XCTAssertNil(old.restartedAt, "an older tower, or never restarted")
    }

    func testTheNumberInTheWholePlan() throws {
        XCTAssertEqual(try item(#","number":61"#).number, 61)
        XCTAssertNil(try item("").number, "an older tower")
        func waits(_ fields: String) throws -> [Int]? {
            try JSONDecoder().decode(
                WatchmanProgress.Criterion.self, from: Data(#"{"id":11,"tasks":2,"merged":1,"waitsFor":[6]\#(fields)}"#.utf8)).waitsForNumbers
        }
        XCTAssertEqual(try waits(#","waitsForNumbers":[61]"#), [61])
        XCTAssertEqual(try waits(#","waitsForNumbers":[]"#), [])
        XCTAssertNil(try waits(""), "an older tower")
    }

    func testLineOfTheGoalsOwnSession() throws {
        let failed = try progress(#","root_line":{"message_id":52,"session_id":412,"state":"failed","reason":"not_running","queued_at":1765000000}"#)
        XCTAssertEqual(failed.rootLine, WatchmanProgress.Line(messageID: 52, sessionID: 412, state: "failed", reason: "not_running",
                                                              queuedAt: Date(timeIntervalSince1970: 1_765_000_000)))
        XCTAssertNil(try progress().rootLine, "an older tower, or no such line")
    }

    func testCriteriaAndTheirTasks() throws {
        func progress(_ fields: String) throws -> WatchmanProgress {
            let record = try WatchmanSession.decode(payload: Data("""
            {"session_id":412,"target_id":318,"armed":true,"progress":{"target_id":318,"met":0,"total":2,"merged":2,"tasks":2,
              "items":[],"timeline":[]\(fields)}}
            """.utf8))
            return try XCTUnwrap(record.progress)
        }
        let full = try progress(#"""
        ,"criteria":[{"id":11,"tasks":2,"merged":1,"waits_for":[6],"waits_for_numbers":[61]},
          {"id":13,"tasks":1,"merged":1,"waits_for":[],"uncheckable":true,"judged_after_merge":true}],"held_by_rewrite":true
        """#)
        XCTAssertEqual(full.criteria, [
            WatchmanProgress.Criterion(id: 11, tasks: 2, merged: 1, waitsFor: [6], waitsForNumbers: [61]),
            WatchmanProgress.Criterion(id: 13, tasks: 1, merged: 1, uncheckable: true, judgedAfterMerge: true)
        ])
        XCTAssertTrue(full.heldByRewrite)
        let old = try progress("")
        XCTAssertEqual(old.criteria, [], "an older tower")
        XCTAssertFalse(old.heldByRewrite)
    }
}
