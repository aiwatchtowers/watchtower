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

    /// A surface holding its turns (the Mac's Watchman chat while a pick is stored) runs nothing: its stopped empty
    /// reply shows no "Thinking…", yet its question card and row controls are off as while a turn runs.
    func testAHoldLocksTheControlsWithoutThinking() {
        let rows = [message(1, "user"), message(2, "assistant", ChatMessageStatus.partial)]
        var context = ChatFeedContext()
        context.holdsTurns = true
        XCTAssertTrue(context.locksControls)
        let part = ChatFeedRows(messages: rows, context: context).partContext(rows[1])
        XCTAssertFalse(part.isTurnRunning, "no Thinking… on the stopped reply")
        XCTAssertFalse(part.isAnswerable, "no question card answer the engine would refuse")
        context.holdsTurns = false
        XCTAssertFalse(context.locksControls)
        XCTAssertTrue(ChatFeedRows(messages: rows, context: context).partContext(rows[1]).isAnswerable)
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
