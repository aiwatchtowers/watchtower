import ChatWire
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// A reply still writing an artifact: the card's size line, the "still writing" note when the live text stopped at
/// the feed's cap, and the viewer never rendering half a page.
final class ArtifactWritingPartsTests: XCTestCase {
    private func message(_ text: String, cut: Bool, status: String = ChatMessageStatus.pending) -> ChatFeed.Message {
        ChatFeed.Message(id: 1, role: "assistant", text: text, textCut: cut, status: status, createdAt: .distantPast)
    }

    private func textPayloads(_ parts: [ChatPart]) -> [ChatTextPayload] {
        parts.filter { $0.kind == ChatPartKind.text }.compactMap { try? $0.decodePayload(ChatTextPayload.self) }
    }

    private let openPage = "Here it is.\n:::artifact key=\"page\" kind=\"html\" title=\"Page\"\n<html><body>half"

    func testACutPendingReplyEndingInAWritingBlockMarksTheCardNotTheText() {
        let parts = ChatMessageParts.parts(for: message(openPage, cut: true))
        XCTAssertEqual(parts.map(\.kind), [ChatPartKind.text, ChatPartKind.artifact])
        XCTAssertTrue(ChatMessageParts.liveTextCut(parts[1]), "the card carries the cut")
        XCTAssertEqual(ChatMessageParts.draft(parts[1])?.isComplete, false)
        XCTAssertEqual(textPayloads(parts).map(\.stillWriting), [false], "no second note under the text")
        XCTAssertEqual(textPayloads(parts).map(\.textCut), [false], "not the final \"cut here\" line while writing")
    }

    func testACutPendingReplyEndingInTextNotesItIsStillWriting() {
        let parts = ChatMessageParts.parts(for: message("A long answer…", cut: true))
        XCTAssertEqual(textPayloads(parts).map(\.stillWriting), [true])
        XCTAssertEqual(textPayloads(parts).map(\.textCut), [false])
    }

    func testACutPendingReplyEndingInAFinishedBlockAddsANoteOfItsOwn() {
        let text = ":::artifact key=\"d\" kind=\"document\" title=\"D\"\nbody\n:::"
        let parts = ChatMessageParts.parts(for: message(text, cut: true))
        XCTAssertEqual(parts.map(\.kind), [ChatPartKind.artifact, ChatPartKind.text])
        XCTAssertFalse(ChatMessageParts.liveTextCut(parts[0]))
        XCTAssertEqual(textPayloads(parts).first, ChatTextPayload(text: "", stillWriting: true))
    }

    func testAnUncutOrFinalReplyHasNoStillWritingNote() {
        let live = ChatMessageParts.parts(for: message(openPage, cut: false))
        XCTAssertFalse(live.contains { ChatMessageParts.liveTextCut($0) })
        XCTAssertFalse(textPayloads(live).contains(where: \.stillWriting))
        let final = ChatMessageParts.parts(for: message("All of it", cut: true, status: ChatMessageStatus.complete))
        XCTAssertEqual(textPayloads(final).map(\.textCut), [true], "a final cut reply keeps its \"cut here\" line")
        XCTAssertFalse(textPayloads(final).contains(where: \.stillWriting))
    }

    func testCardSubtitleSaysTheSizeWhileWriting() {
        let content = String(repeating: "a", count: 34_000)
        let writing = ArtifactDraft(key: "p", kind: "html", title: "P", meta: [:], content: content, isComplete: false)
        XCTAssertEqual(ArtifactPartView.subtitle(draft: writing, storedVersion: nil, liveTextCut: false),
                       "HTML page · 34 KB so far")
        XCTAssertEqual(ArtifactPartView.subtitle(draft: writing, storedVersion: 3, liveTextCut: false),
                       "HTML page · writing v4 · 34 KB")
        XCTAssertEqual(ArtifactPartView.subtitle(draft: writing, storedVersion: nil, liveTextCut: true),
                       "HTML page · 34 KB+ so far")
        var done = writing
        done.isComplete = true
        XCTAssertEqual(ArtifactPartView.subtitle(draft: done, storedVersion: 3, liveTextCut: false), "HTML page · v3")
        XCTAssertEqual(ArtifactPartView.subtitle(draft: done, storedVersion: nil, liveTextCut: false), "HTML page")
    }

    func testTheViewerRendersAPageOnlyOnceItIsWhole() {
        let half = ChatArtifactContent(key: "p", kind: "html", title: "P", content: "<html><body>", isComplete: false)
        let whole = ChatArtifactContent(key: "p", kind: "html", title: "P", content: "<html></html>")
        XCTAssertFalse(ArtifactViewer.rendersPage(half))
        XCTAssertTrue(ArtifactViewer.rendersPage(whole))
    }

    func testAWritingCardOpensOnlyWhereTheViewerFollowsTheDraft() {
        XCTAssertFalse(ChatPartActions().followsLiveArtifacts, "hosts with a snapshot viewer are the default")
        XCTAssertFalse(ArtifactPartView.opensWhile(writing: true, followsLive: false))
        XCTAssertTrue(ArtifactPartView.opensWhile(writing: true, followsLive: true))
        XCTAssertTrue(ArtifactPartView.opensWhile(writing: false, followsLive: false))
    }

    func testStoredContentIsWholeEvenUnderADraftStillBeingWritten() {
        let writing = ArtifactDraft(key: "p", kind: "html", title: "P", meta: [:], content: "<html>", isComplete: false)
        let stored = ChatFeed.Artifact(key: "p", kind: "html", title: "P", version: 3, content: "<html></html>")
        let over = ChatArtifactContent(draft: writing, stored: stored)
        XCTAssertEqual(over.content, "<html></html>")
        XCTAssertTrue(over.isComplete, "a stored version is whole")
        let noContent = ChatArtifactContent(draft: writing, stored: ChatFeed.Artifact(key: "p", kind: "html", title: "P",
                                                                                      version: 3, content: nil))
        XCTAssertEqual(noContent.content, "<html>")
        XCTAssertFalse(noContent.isComplete, "the draft's own text is still half written")
        XCTAssertFalse(ChatArtifactContent(draft: writing, stored: nil).isComplete)
    }

    private func text(_ body: String, cut: Bool) -> ChatPart {
        ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(body), "text_cut": .bool(cut)]),
                 fallback: ChatPartFallback(text: body))
    }

    func testTheStillWritingNoteGoesOnceOnTheLastText() {
        let steps = ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([])]),
                             fallback: ChatPartFallback(text: "steps"))
        for firstCut in [false, true] {
            let message = ChatFeed.Message(id: 1, role: "assistant", text: "", status: ChatMessageStatus.pending,
                                           createdAt: .distantPast,
                                           parts: [text("first", cut: firstCut), steps, text("second", cut: true)])
            let parts = ChatMessageParts.parts(for: message)
            XCTAssertEqual(parts.map(\.kind), [ChatPartKind.text, ChatPartKind.steps, ChatPartKind.text])
            XCTAssertEqual(textPayloads(parts).map(\.stillWriting), [false, true], "first part cut: \(firstCut)")
        }
    }

    func testTheNoteGoesOnTheLastSegmentOfOneCutText() {
        let body = "Intro\n:::artifact key=\"d\" kind=\"document\" title=\"D\"\nbody\n:::\nOutro so far"
        let parts = ChatMessageParts.parts(for: message(body, cut: true))
        XCTAssertEqual(parts.map(\.kind), [ChatPartKind.text, ChatPartKind.artifact, ChatPartKind.text])
        XCTAssertEqual(textPayloads(parts).map(\.stillWriting), [false, true])
    }

    func testTrailingWhitespaceAfterAnOpenBlockStillMarksTheCard() {
        let parts = ChatMessageParts.parts(for: message(openPage + "\n   \n", cut: true))
        XCTAssertEqual(parts.last?.kind, ChatPartKind.artifact)
        XCTAssertTrue(parts.last.map(ChatMessageParts.liveTextCut) ?? false)
        XCTAssertFalse(textPayloads(parts).contains(where: \.stillWriting))
    }
}
