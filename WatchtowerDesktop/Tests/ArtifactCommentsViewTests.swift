import GRDB
import WatchtowerChatText
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The panel swaps the commentable text out while it cannot take a comment: what the owner typed has to outlive it.
@MainActor
final class ArtifactCommentsViewTests: XCTestCase {
    private var queue: DatabaseQueue!
    private var conversationID: Int64 = 0
    private var messages: [Int64] = []

    override func setUp() async throws {
        queue = try TestDatabase.create()
        (conversationID, messages) = try await queue.write { db in
            let conversation = try TestDatabase.insertChatConversation(db)
            let first = try TestDatabase.insertChatMessage(db, conversationID: conversation, role: "assistant", text: "")
            var ids = [first]
            for _ in 0..<2 {
                ids.append(try TestDatabase.insertChatMessage(db, conversationID: conversation, role: "assistant", text: "",
                                                              parentID: first))
            }
            for (message, content) in zip(ids[1...], ["Answer A.", "Answer B."]) {
                let draft = ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: content, isComplete: true)
                _ = try ChatArtifactQueries.saveVersion(db, conversationID: conversation, messageID: message, draft: draft,
                                                        edited: false)
            }
            try ChatTreeQueries.setActiveLeaf(db, conversationID: conversation, messageID: ids[1])
            return (conversation, ids)
        }
    }

    /// The commentable text as the panel builds it each time it comes back.
    private func makeView(_ panel: ArtifactPanelModel) throws -> ArtifactCommentsView {
        ArtifactCommentsView(comments: panel.comments, rendered: try XCTUnwrap(panel.comments.rendered), canSend: true,
                             showsList: .constant(true)) {}
    }

    func testTheTypedCommentReturnsWhenThePanelTakesCommentsAgain() async throws {
        let writer = DatabaseArtifactWriter(db: queue)
        let panel = ArtifactPanelModel(db: queue, writer: writer, conversationID: conversationID, key: "plan")
        await panel.comments.add(body: "One", selection: NSRange(location: 0, length: 6))
        try makeView(panel).composerText.wrappedValue = "typed"

        // Another answer is shown while a comment write is held.
        let (held, release) = AsyncStream<Void>.makeStream()
        writer.beforeWrite = { for await _ in held {} }
        panel.comments.delete(try XCTUnwrap(panel.comments.comments.first?.id))
        try await queue.write { [conversationID, messages] in
            try ChatTreeQueries.setActiveLeaf($0, conversationID: conversationID, messageID: messages[2])
        }
        panel.reload()
        XCTAssertFalse(panel.canComment)
        release.finish()
        await panel.comments.writesSettled()
        XCTAssertTrue(panel.canComment)
        XCTAssertEqual(try makeView(panel).composerText.wrappedValue, "typed")
        XCTAssertEqual(panel.comments.comments, [], "the text alone is no comment")

        // The owner's edit opened and closed.
        panel.beginEdit()
        XCTAssertFalse(panel.canComment)
        panel.cancelEdit()
        XCTAssertTrue(panel.canComment)
        XCTAssertEqual(try makeView(panel).composerText.wrappedValue, "typed")

        let other = ArtifactPanelModel(db: queue, writer: writer, conversationID: conversationID, key: "other")
        XCTAssertEqual(other.comments.draft, "", "the text stays with its artifact")
    }

    /// A version rewritten in place (a second edit in the same answer) is other text: the selection made on the old one
    /// goes (a new content id), the typed comment stays.
    func testAVersionRewrittenInPlaceIsAnotherText() async throws {
        let panel = ArtifactPanelModel(db: queue, writer: DatabaseArtifactWriter(db: queue), conversationID: conversationID, key: "plan")
        try makeView(panel).composerText.wrappedValue = "typed"
        let before = try makeView(panel).commentable.contentID
        panel.reload()
        XCTAssertEqual(try makeView(panel).commentable.contentID, before, "read again, not changed")

        let version = panel.comments.artifact?.version
        try await queue.write { try $0.execute(sql: "UPDATE chat_artifacts SET content = 'Other text.' WHERE content = 'Answer A.'") }
        panel.reload()
        let after = try makeView(panel)
        XCTAssertEqual(panel.comments.artifact?.version, version)
        XCTAssertTrue(after.commentable.text.string.contains("Other text."))
        XCTAssertNotEqual(after.commentable.contentID, before)
        XCTAssertEqual(after.composerText.wrappedValue, "typed")
    }

    /// Built again while its comment is being stored, the composer does not offer Comment for the same text.
    func testARebuiltComposerDoesNotOfferCommentWhileOneIsBeingStored() async throws {
        let writer = DatabaseArtifactWriter(db: queue)
        let panel = ArtifactPanelModel(db: queue, writer: writer, conversationID: conversationID, key: "plan")
        let model = panel.comments
        await model.add(body: "One", selection: NSRange(location: 0, length: 6))
        let (held, release) = AsyncStream<Void>.makeStream()
        writer.beforeWrite = { for await _ in held {} }
        model.delete(try XCTUnwrap(model.comments.first?.id))
        try makeView(panel).composerText.wrappedValue = "typed"
        XCTAssertTrue(try makeView(panel).commentable.canSave)

        let adding = Task { await model.add(body: "typed", selection: NSRange(location: 0, length: 6)) }
        // No wall clock: the first text this process lays out can hold the main thread for seconds.
        for _ in 0..<1000 where !model.isAdding { await Task.yield() }
        XCTAssertTrue(model.isAdding)
        panel.beginEdit()
        panel.cancelEdit()
        let rebuilt = try makeView(panel).commentable
        XCTAssertEqual(rebuilt.composerText, "typed")
        XCTAssertFalse(rebuilt.canSave)

        release.finish()
        let added = await adding.value
        XCTAssertTrue(added)
        model.draft = "next"
        XCTAssertTrue(try makeView(panel).commentable.canSave)
    }
}
