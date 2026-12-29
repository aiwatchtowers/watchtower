import ChatUI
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

    /// The trigger is known from its own key, so it never shows before the notes are read or when that read fails.
    func testCheckinTriggerHiddenWithoutItsMark() {
        let messages = [
            ChatFeed.Message(id: 1, role: "user", text: "Плановая проверка", createdAt: Date()),
            ChatFeed.Message(id: 2, role: "assistant", text: "Report", createdAt: Date())
        ]
        let shown = WatchmanFeed.messages(messages, marks: [:], reached: nil, checkinTriggers: [1])
        XCTAssertEqual(shown.map(\.id), [2])
    }

    /// A note this build has no row for is a plain system row: no Regenerate, no buttons. The rest is as before.
    func testPlainNoteIsASystemRow() throws {
        let messages = (1...7).map {
            ChatFeed.Message(id: $0, role: "assistant", text: "note \($0)", createdAt: now)
        }
        let keys: [Int64: String] = [
            1: "watchman:handover:1796895600000000000", 2: "watchman:item:7", 3: "watchman:reached:1:2:3",
            4: "watchman:reached:2:3:4", 5: "watchman:checkin:42:2026-12-14T10:00:00Z", 6: "watchman:item:x"
        ]
        let marks = try keys.mapValues { try XCTUnwrap(WatchmanChatMark(clientKey: $0)) }
        let shown = WatchmanFeed.messages(messages, marks: marks, reached: 4)
        let system = ChatMessageRow.systemRole
        XCTAssertEqual(shown.map(\.role), [system, system, "assistant", system, "assistant", system, "assistant"])
        XCTAssertEqual(shown.map(\.text), messages.map(\.text))
    }

    /// The row shows the note's bold, and a title in it can never become a link.
    func testPlainNoteTextIsStyledWithoutLinks() {
        let text = WatchmanFeed.noteText("**Handed over** · [Billing](https://example.com) · 2 criteria")
        XCTAssertEqual(String(text.characters), "Handed over · Billing · 2 criteria")
        XCTAssertTrue(text.runs.contains { $0.inlinePresentationIntent == .stronglyEmphasized })
        XCTAssertFalse(text.runs.contains { $0.link != nil })
    }

    /// Only Watchman's plain note is Markdown; the engine's own system rows keep their raw text.
    func testOnlyAPlainNoteIsDrawnAsMarkdown() {
        let raw = "**Stopped** `a_b` \\* [log](https://example.com)"
        let note = WatchmanFeed.systemText(raw, mark: .note)
        XCTAssertEqual(note, WatchmanFeed.noteText(raw))
        XCTAssertTrue(note.runs.contains { $0.inlinePresentationIntent == .stronglyEmphasized })
        XCTAssertEqual(WatchmanFeed.systemText(raw, mark: nil), AttributedString(raw))
    }

    func testCheckinTriggerFromItsRow() {
        let row = { (role: String, key: String?) in
            ChatMessageRecord(id: 1, conversationID: 1, role: role, text: "", createdAt: 0, clientKey: key)
        }
        XCTAssertTrue(WatchmanChatMark.isCheckinTrigger(row("user", "watchman:checkin:4:2026-12-14T10:00:00Z")))
        XCTAssertFalse(WatchmanChatMark.isCheckinTrigger(row("assistant", "watchman:checkin:4:2026-12-14T10:00:00Z")))
        XCTAssertFalse(WatchmanChatMark.isCheckinTrigger(row("user", "watchman:item:7")))
        XCTAssertFalse(WatchmanChatMark.isCheckinTrigger(row("user", nil)))
    }

    /// The CLI's refusal of a stale check-in Retry is handled as a stale Retry: dropped, the chat read again.
    func testCheckinStaleIsAStaleRetry() {
        let error = ChatSessionError(turnID: nil, code: .internalError, message: "stale", retryable: false,
                                     reason: "checkin_stale")
        XCTAssertTrue(EmbeddedChatErrorClassifier.isStaleRetry(error))
    }
}
