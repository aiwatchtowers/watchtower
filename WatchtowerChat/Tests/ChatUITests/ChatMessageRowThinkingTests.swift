import ChatWire
import XCTest
@testable import ChatUI

/// A running reply the engine writes as `partial` shows "Thinking…" until its first part (phone live feedback T4).
final class ChatMessageRowThinkingTests: XCTestCase {
    private let part = ChatMessageParts.textPart("hi", cut: false)

    func testPartialEmptyRunningShowsThinking() {
        XCTAssertTrue(ChatMessageRow.showsThinking(status: ChatMessageStatus.partial, parts: [], isTurnRunning: true))
    }

    func testStoppedEmptyReplyShowsNothing() {
        XCTAssertFalse(ChatMessageRow.showsThinking(status: ChatMessageStatus.partial, parts: [], isTurnRunning: false))
    }

    func testFirstPartHidesThinking() {
        XCTAssertFalse(ChatMessageRow.showsThinking(status: ChatMessageStatus.partial, parts: [part], isTurnRunning: true))
    }

    func testPendingStillSpins() {
        XCTAssertTrue(ChatMessageRow.showsThinking(status: ChatMessageStatus.pending, parts: [], isTurnRunning: false))
        XCTAssertTrue(ChatMessageRow.showsThinking(status: ChatMessageStatus.pending, parts: [], isTurnRunning: true))
    }

    func testUserMessageNeverThinks() {
        XCTAssertFalse(ChatMessageRow.showsThinking(status: ChatMessageStatus.pending, parts: [], isTurnRunning: true,
                                                    role: "user"))
    }

    private func message(_ id: Int64, _ role: String, _ status: String = ChatMessageStatus.complete) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: role, text: "x", status: status, createdAt: Date(timeIntervalSince1970: Double(id)))
    }

    private func thinkingID(
        _ messages: [ChatFeed.Message],
        running: Bool = true,
        waiting: Bool = false,
        outside: Int64? = nil
    ) -> Int64? {
        ChatFeedRows.thinkingMessageID(messages: messages, isTurnRunning: running, isWaitingForSlot: waiting,
                                       liveOutsideID: outside)
    }

    func testNewestReplyAfterTheLastOwnerMessageIsFlagged() {
        let rows = [message(1, "user"), message(2, "assistant", ChatMessageStatus.partial)]
        XCTAssertEqual(thinkingID(rows), 2)
        XCTAssertEqual(thinkingID(rows, outside: 2), 2)
        XCTAssertNil(thinkingID(rows, running: false))
    }

    func testAStoppedEmptyReplyBeforeANewOwnerMessageIsNotFlagged() {
        let rows = [message(1, "user"), message(2, "assistant", ChatMessageStatus.partial), message(3, "user")]
        XCTAssertNil(thinkingID(rows))
    }

    func testALiveReplyDrawnOutsideTheMessagesFlagsNoRow() {
        let rows = [message(1, "user"), message(2, "assistant", ChatMessageStatus.partial)]
        XCTAssertNil(thinkingID(rows, outside: 3))
    }

    func testWaitingForASlotFlagsNoRow() {
        let rows = [message(1, "user"), message(2, "assistant", ChatMessageStatus.pending)]
        XCTAssertNil(thinkingID(rows, waiting: true))
    }
}
