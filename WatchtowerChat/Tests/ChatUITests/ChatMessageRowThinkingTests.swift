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
}
