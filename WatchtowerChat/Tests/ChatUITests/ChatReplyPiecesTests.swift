import ChatWire
import XCTest
@testable import ChatUI

/// A reply's parts as the pieces the feed draws: its words (text, error) in bubbles, everything else on the page, in
/// the reply's order and under the parts' own ids.
final class ChatReplyPiecesTests: XCTestCase {
    private func part(_ kind: String, _ payload: ChatJSONValue? = nil) -> ChatPart {
        ChatPart(kind: kind, payload: payload, fallback: ChatPartFallback(text: kind))
    }

    private func approval(_ id: Int64, status: String = "pending") -> ChatPart {
        part(ChatPartKind.approval, .object([
            "id": .integer(id), "tool": .string("create_target"), "status": .string(status),
            "args_display": .string(#"{"text":"x"}"#)
        ]))
    }

    private let text = ChatMessageParts.textPart("Done.", cut: false)

    func testTextIsOneBubble() {
        let pieces = ChatReplyPieces.split([text])
        XCTAssertEqual(pieces.map(\.kind), [.bubble])
        XCTAssertEqual(pieces.map(\.part), [text])
    }

    func testTextCardTextKeepsOrder() {
        let parts = [text, approval(7), ChatMessageParts.textPart("And more.", cut: false)]
        let pieces = ChatReplyPieces.split(parts)
        XCTAssertEqual(pieces.map(\.kind), [.bubble, .page, .bubble])
        XCTAssertEqual(pieces.map(\.id), ["text#0", "a7", "text#1"])
        XCTAssertEqual(pieces.map(\.part), parts)
    }

    func testErrorIsABubble() {
        XCTAssertEqual(ChatReplyPieces.split([part(ChatPartKind.error)]).map(\.kind), [.bubble])
    }

    func testCardsAloneStandOnThePage() {
        let pieces = ChatReplyPieces.split([part(ChatPartKind.question), part(ChatPartKind.artifact)])
        XCTAssertEqual(pieces.map(\.kind), [.page, .page])
    }

    func testUnknownKindStandsOnThePage() {
        XCTAssertEqual(ChatReplyPieces.split([part("from_a_newer_tower")]).map(\.kind), [.page])
    }

    /// A card's unsent edits live in its view: the id must not move when an earlier card folds into the steps.
    func testApprovalKeepsItsIDWhenAnotherFolds() {
        let running = [text, approval(1, status: "applied"), approval(2)]
        let folded = ChatFeedLayout.fold(running, final: true, resolve: { ChatAgentAction(payload: $0) },
                                         keepsCard: { _ in false })
        XCTAssertEqual(folded.settled.map(\.id), [1], "the settled card folds")
        XCTAssertEqual(ChatReplyPieces.split(running).map(\.id).last, "a2")
        XCTAssertEqual(ChatReplyPieces.split(folded.parts).map(\.id).last, "a2")
    }
}
