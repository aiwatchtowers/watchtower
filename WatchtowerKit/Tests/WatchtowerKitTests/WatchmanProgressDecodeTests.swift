import Foundation
import WatchtowerKit
import XCTest

/// What Part 5 of the Watchman plan (#3950) adds to a goal's progress, as the tower's `watchmanProgress` writes it. A
/// tower one version behind sends none of it.
final class WatchmanProgressDecodeTests: XCTestCase {
    private func item(_ fields: String) throws -> WatchmanProgress.Item {
        let record = try WatchmanSession.decode(payload: Data("""
        {"session_id":412,"target_id":318,"armed":true,"progress":{"target_id":318,"met":0,"total":1,"merged":0,"tasks":1,
          "items":[{"target_id":5,"title":"Atomic","stage":"code"\(fields)}],"timeline":[]}}
        """.utf8))
        return try XCTUnwrap(record.progress?.items.first)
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
}
