import ChatWire
import XCTest
@testable import ChatUI

/// The `remember_mark` part's line. The main chat's part carries `{rule}` only; an Inbox Tune chat's carries the
/// outcome its turn recorded (`{rule, outcome}`, Go `chatengine.recordedRememberMark`), and a refused one says why
/// with the part's fallback sentence. The phone has no Undo.
final class RememberMarkPartTests: XCTestCase {
    private func part(_ payload: [String: ChatJSONValue], fallback: String) -> ChatPart {
        ChatPart(kind: ChatPartKind.rememberMark, payload: .object(payload), fallback: ChatPartFallback(text: fallback))
    }

    private func line(_ part: ChatPart) throws -> String {
        let payload = try XCTUnwrap(try part.decodePayload(ChatRememberPayload.self))
        return RememberMarkPartView.line(payload, fallback: part.fallback.text)
    }

    func testAbsentOutcomeIsTheMainChatsMark() throws {
        let main = part(["rule": .string("keep replies short")], fallback: "Remembered for all chats: keep replies short")
        XCTAssertEqual(try line(main), "Remembering for all chats: keep replies short")
        XCTAssertNil(try XCTUnwrap(try main.decodePayload(ChatRememberPayload.self)).outcome)
        let added = part(
            ["rule": .string("keep replies short"), "outcome": .string("added")],
            fallback: "Remembered for all chats: keep replies short"
        )
        XCTAssertEqual(try line(added), "Remembering for all chats: keep replies short", "added reads as the main chat")
        XCTAssertFalse(RememberMarkPartView.isRefusal(nil))
        XCTAssertFalse(RememberMarkPartView.isRefusal(""), "an empty outcome is an absent one")
        XCTAssertFalse(RememberMarkPartView.isRefusal("added"))
        let empty = part(["rule": .string("keep replies short"), "outcome": .string("")], fallback: "")
        XCTAssertEqual(try line(empty), "Remembering for all chats: keep replies short")
    }

    func testRefusedOutcomeShowsItsSentence() throws {
        let full = part(
            ["rule": .string("keep replies short"), "outcome": .string("too_long")],
            fallback: "Instructions are full — 4000 characters"
        )
        XCTAssertEqual(try line(full), "Instructions are full — 4000 characters")
        XCTAssertTrue(RememberMarkPartView.isRefusal("too_long"))
        let present = part(
            ["rule": .string("keep replies short"), "outcome": .string("already_present")],
            fallback: "Already in your instructions"
        )
        XCTAssertEqual(try line(present), "Already in your instructions")
        // An outcome from a newer Mac without a sentence still never reads as remembered.
        let bare = part(["rule": .string("x"), "outcome": .string("a_newer_outcome")], fallback: "")
        XCTAssertEqual(try line(bare), "Couldn't remember this")
        XCTAssertTrue(
            ChatPartRegistry.viewType(for: full, context: ChatPartContext(message: ChatUIFixtures.message(1)))
                == RememberMarkPartView.self
        )
    }
}
