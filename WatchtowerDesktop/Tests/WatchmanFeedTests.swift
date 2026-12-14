import ChatWire
import Foundation
@testable import WatchtowerDesktop
import WatchtowerCore
import XCTest

/// What the goal chat's feed shows of Watchman's own rows: the row that starts a check-in is not drawn, its reply is.
final class WatchmanFeedTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_796_895_600)

    func testCheckinKeyIsItsOwnMark() {
        XCTAssertEqual(WatchmanChatMark(clientKey: "watchman:checkin:42:2026-12-14T10:00:00Z"), .checkin)
        XCTAssertEqual(WatchmanChatMark(clientKey: "watchman:item:7"), .decision(item: 7))
        XCTAssertEqual(WatchmanChatMark(clientKey: "watchman:something"), .note)
    }

    func testCheckinTriggerHidden() {
        let messages = [
            ChatFeed.Message(id: 1, role: "user", text: "Ship it", createdAt: now),
            ChatFeed.Message(id: 2, role: "user", text: "Плановая проверка", createdAt: now),
            ChatFeed.Message(id: 3, role: "assistant", text: "Two tasks left.", createdAt: now)
        ]
        let shown = WatchmanFeed.messages(messages, marks: [2: .checkin], reached: nil)
        XCTAssertEqual(shown.map(\.id), [1, 3], "the trigger is not drawn, the report and the owner's words are")
        XCTAssertEqual(shown.map(\.role), ["user", "assistant"])
    }

    /// Only the trigger the daemon writes as the owner's turn is hidden: an assistant row under the same prefix shows.
    func testCheckinMarkOnAReplyStays() {
        let reply = ChatFeed.Message(id: 4, role: "assistant", text: "Report", createdAt: now)
        XCTAssertEqual(WatchmanFeed.messages([reply], marks: [4: .checkin], reached: nil).map(\.id), [4])
    }
}
