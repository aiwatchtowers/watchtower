import XCTest
@testable import ChatWire

/// The list row's counts and the oldest waiting approval: an older engine sends none of them.
final class ChatListDecodingTests: XCTestCase {
    private func decode(_ json: String) throws -> ChatList.Conversation {
        try ChatWireCoder.makeDecoder().decode(ChatList.Conversation.self, from: Data(json.utf8))
    }

    func testOlderEngineRowDecodesWithDefaults() throws {
        let row = try decode(#"{"id": 1, "updated_at": 1, "state": "waiting", "pending_tool": "send_slack_message"}"#)
        XCTAssertEqual(row.artifactCount, 0)
        XCTAssertEqual(row.agentsRunning, 0)
        XCTAssertNil(row.pendingAt)
        XCTAssertNil(row.pendingTitle)
    }

    func testNewFieldsDecode() throws {
        let row = try decode(#"""
        {"id": 2, "updated_at": 1, "state": "waiting", "artifact_count": 3, "agents_running": 2,
         "pending_at": 1700000000, "pending_title": "Send Slack message"}
        """#)
        XCTAssertEqual(row.artifactCount, 3)
        XCTAssertEqual(row.agentsRunning, 2)
        XCTAssertEqual(row.pendingAt, Date(timeIntervalSince1970: 1_700_000_000))
        XCTAssertEqual(row.pendingTitle, "Send Slack message")
    }

    func testExplicitNullsDecodeAsDefaults() throws {
        let row = try decode(#"""
        {"id": 4, "updated_at": 1, "artifact_count": null, "agents_running": null, "pending_at": null, "pending_title": null}
        """#)
        XCTAssertEqual(row.artifactCount, 0)
        XCTAssertEqual(row.agentsRunning, 0)
        XCTAssertNil(row.pendingAt)
        XCTAssertNil(row.pendingTitle)
    }

    func testEmptyPendingTitleReadsAsAbsent() throws {
        XCTAssertNil(try decode(#"{"id": 3, "updated_at": 1, "pending_title": ""}"#).pendingTitle)
    }
}
