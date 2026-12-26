import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore
import WatchtowerChatText

@MainActor
final class ArtifactCommentsModelTests: XCTestCase {
    private var queue: DatabaseQueue!
    private var conversationID: Int64 = 0
    private var messages: [Int64] = []

    private let v1 = """
    # Plan

    ## Risks

    Keep the retry budget small so a flaky service cannot stall the sync.

    ## Dates

    Ship on Friday.
    """

    override func setUp() async throws {
        queue = try TestDatabase.create()
        (conversationID, messages) = try await queue.write { db in
            let conversation = try TestDatabase.insertChatConversation(db)
            var ids: [Int64] = []
            for _ in 0..<4 {
                ids.append(try TestDatabase.insertChatMessage(db, conversationID: conversation, role: "assistant", text: ""))
            }
            return (conversation, ids)
        }
    }

    /// Stores a version of the "plan" artifact produced by `messages[index]`.
    private func store(_ content: String, message index: Int, kind: String = "document") throws {
        let draft = ArtifactDraft(key: "plan", kind: kind, title: "Plan", meta: [:], content: content, isComplete: true)
        _ = try queue.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: conversationID, messageID: messages[index],
                                                draft: draft, edited: false)
        }
    }

    private func makePanel(writer: DatabaseArtifactWriter? = nil) -> ArtifactPanelModel {
        ArtifactPanelModel(db: queue, writer: writer ?? DatabaseArtifactWriter(db: queue), conversationID: conversationID, key: "plan")
    }

    private func range(_ needle: String, in model: ArtifactCommentsModel) throws -> NSRange {
        let text = try XCTUnwrap(model.rendered?.text)
        let found = (text as NSString).range(of: needle)
        XCTAssertNotEqual(found.location, NSNotFound, "\(needle) not in the rendered text")
        return found
    }

    private func row(_ id: Int64) throws -> ArtifactComment? {
        try queue.read {
            try ArtifactComment.fetchOne($0, sql: "SELECT * FROM chat_artifact_comments WHERE id = ?", arguments: [id])
        }
    }

    /// Every comment row with every column, as stored: showing a comment never changes one.
    private func rows() throws -> [Row] {
        try queue.read { try Row.fetchAll($0, sql: "SELECT * FROM chat_artifact_comments ORDER BY id") }
    }

    func testCommentAnchorsOnTheLatestVersionsRenderedText() async throws {
        try store(v1, message: 0)
        let model = makePanel().comments
        let added = await model.add(body: "Why so small?", selection: try range("retry budget small", in: model))
        XCTAssertTrue(added)
        let comment = try XCTUnwrap(model.comments.first)
        XCTAssertEqual(comment.anchorQuote, "retry budget small")
        XCTAssertEqual(comment.anchorHeading, "Risks")
        XCTAssertEqual(comment.artifactVersion, 1)
        XCTAssertEqual(comment.status, .open)
        XCTAssertEqual(model.ranges[comment.id], try range("retry budget small", in: model))
    }

    func testEmptySelectionOrBodyWritesNothing() async throws {
        try store(v1, message: 0)
        let model = makePanel().comments
        let emptySelection = await model.add(body: "x", selection: NSRange(location: 3, length: 0))
        XCTAssertFalse(emptySelection)
        let emptyBody = await model.add(body: "   ", selection: try range("retry", in: model))
        XCTAssertFalse(emptyBody)
        XCTAssertTrue(model.comments.isEmpty)
        let count = try await queue.read { try Int.fetchOne($0, sql: "SELECT COUNT(*) FROM chat_artifact_comments") }
        XCTAssertEqual(count, 0)
    }

    func testANewVersionThatKeepsThePassageShowsTheCommentOnIt() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Why so small?", selection: try range("retry budget small", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        let before = try rows()

        try store("Intro added by the assistant.\n\n" + v1.replacingOccurrences(of: "Ship on Friday.", with: "Ship on Thursday."),
                  message: 1)
        panel.turnFinished()
        await panel.comments.writesSettled()

        XCTAssertEqual(panel.comments.artifact?.version, 2)
        XCTAssertEqual(panel.comments.unsent.map(\.id), [id])
        XCTAssertEqual(panel.comments.ranges[id], try range("retry budget small", in: panel.comments))
        XCTAssertEqual(try rows(), before, "the comment keeps the version it was made on")
    }

    func testANewVersionWithoutThePassageMakesOnlyThatCommentOutdated() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Why so small?", selection: try range("retry budget small", in: panel.comments))
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let (risk, date) = (panel.comments.comments[0].id, panel.comments.comments[1].id)
        let before = try rows()

        try store(v1.replacingOccurrences(of: "Keep the retry budget small so a flaky service cannot stall the sync.",
                                          with: "Retries are unbounded."), message: 1)
        panel.turnFinished()
        await panel.comments.writesSettled()

        XCTAssertNil(panel.comments.ranges[risk])
        XCTAssertEqual(panel.comments.ranges[date], try range("Ship on Friday", in: panel.comments))
        XCTAssertEqual(panel.comments.outdated.map(\.id), [risk])
        XCTAssertEqual(panel.comments.unsent.map(\.id), [date])
        XCTAssertEqual(panel.comments.outgoing()?.ids, [date], "an outdated comment is not in the batch")
        XCTAssertEqual(try rows(), before)
    }

    func testSentCommentsGoOutdatedAndResolvedOnesOnlyLoseTheirHighlight() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Why so small?", selection: try range("retry budget small", in: panel.comments))
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let (sent, resolved) = (panel.comments.comments[0].id, panel.comments.comments[1].id)
        try await queue.write { db in
            try ArtifactCommentQueries.markSent(db, ids: [sent, resolved], at: Date())
            try ArtifactCommentQueries.resolve(db, id: resolved)
        }
        let before = try rows()

        try store("# Plan\n\nAll rewritten.", message: 1)
        panel.turnFinished()
        await panel.comments.writesSettled()

        XCTAssertEqual(panel.comments.outdated.map(\.id), [sent])
        XCTAssertEqual(panel.comments.sent, [])
        XCTAssertEqual(panel.comments.resolved.map(\.id), [resolved])
        XCTAssertTrue(panel.comments.ranges.isEmpty)
        XCTAssertEqual(try rows(), before)
    }

    func testTheOwnersEditIsANewVersionAndJudgesCommentsLikeAnyOther() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        panel.beginEdit()
        panel.editText = panel.editText.replacingOccurrences(of: "Ship on Friday.", with: "Ship on Thursday.")
        await panel.saveEdit()
        await panel.comments.writesSettled()
        XCTAssertEqual(panel.comments.outdated.map(\.id), [id])
        XCTAssertEqual(try row(id)?.status, .open)
    }

    func testAnOutdatedCommentIsNeverReattachedWhenItsTextComesBack() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        try store("# Plan\n\nRewritten.", message: 1)
        panel.turnFinished()
        await panel.comments.writesSettled()
        XCTAssertEqual(panel.comments.outdated.map(\.id), [id])
        try store(v1 + "\n\nMore.", message: 2)
        try store(v1, message: 3)
        panel.turnFinished()
        await panel.comments.writesSettled()
        XCTAssertEqual(panel.comments.artifact?.version, 4)
        XCTAssertEqual(panel.comments.outdated.map(\.id), [id])
        XCTAssertNil(panel.comments.ranges[id])
    }

    /// A row an older build stored as outdated stays so, though its text is on the shown version.
    func testAStoredOutdatedRowStaysOutdated() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        try await queue.write { try $0.execute(sql: "UPDATE chat_artifact_comments SET status = 'outdated'") }
        panel.reload()
        XCTAssertEqual(panel.comments.outdated.map(\.id), [id])
        XCTAssertEqual(panel.comments.unsent, [])
        XCTAssertNil(panel.comments.ranges[id])
        XCTAssertNil(panel.comments.outgoing())
        XCTAssertTrue(panel.comments.offersResolve(try XCTUnwrap(panel.comments.outdated.first)))
    }

    // MARK: - Two answers of one question

    private func show(_ leaf: Int64) throws {
        try queue.write { try ChatTreeQueries.setActiveLeaf($0, conversationID: conversationID, messageID: leaf) }
    }

    /// messages[0] → v1; under it messages[1] (answer A) and messages[2] (answer B); A is shown.
    private func makeTwoAnswers() async throws {
        try await queue.write { [messages] in
            try $0.execute(sql: "UPDATE chat_messages SET parent_id = ? WHERE id IN (?, ?)",
                           arguments: [messages[0], messages[1], messages[2]])
        }
        try store(v1, message: 0)
        try show(messages[1])
    }

    func testCommentIsJudgedPerBranch() async throws {
        try await makeTwoAnswers()
        let panel = makePanel()
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        try store("Intro.\n\n" + v1, message: 1)
        try store("# Plan\n\nRewritten.", message: 2)
        let before = try rows()

        panel.reload()
        XCTAssertEqual(panel.comments.unsent.map(\.id), [id], "live on A")
        XCTAssertEqual(panel.comments.ranges[id], try range("Ship on Friday", in: panel.comments))

        try show(messages[2])
        panel.reload()
        XCTAssertEqual(panel.comments.artifact?.version, 3)
        XCTAssertEqual(panel.comments.outdated.map(\.id), [id], "outdated on B")
        XCTAssertEqual(panel.comments.unsent, [])
        XCTAssertNil(panel.comments.ranges[id])
        XCTAssertNil(panel.comments.outgoing())

        try show(messages[1])
        panel.reload()
        await panel.comments.writesSettled()
        XCTAssertEqual(panel.comments.unsent.map(\.id), [id], "live again on A")
        XCTAssertEqual(panel.comments.ranges[id], try range("Ship on Friday", in: panel.comments))
        XCTAssertEqual(panel.comments.outgoing()?.ids, [id])
        XCTAssertEqual(try rows(), before, "a look at another answer changes no row")
    }

    func testACommentOnTheOtherAnswersVersionIsHidden() async throws {
        try await makeTwoAnswers()
        try store(v1 + "\n\nMore.", message: 2)
        try show(messages[2])
        let panel = makePanel()
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        XCTAssertEqual(try row(id)?.artifactVersion, 2)

        try show(messages[1])
        panel.reload()
        XCTAssertEqual(panel.comments.comments, [], "though v1 has the same passage")
        XCTAssertTrue(panel.comments.ranges.isEmpty)
        XCTAssertNil(panel.comments.outgoing())

        try show(messages[2])
        panel.reload()
        XCTAssertEqual(panel.comments.unsent.map(\.id), [id])
    }

    /// The stored status decides what an outdated comment offers: Delete before it was sent, Resolve after.
    func testAnOutdatedCommentOffersDeleteOrResolve() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        let model = panel.comments
        await model.add(body: "Draft", selection: try range("Ship on Friday", in: model))
        await model.add(body: "Sent", selection: try range("retry budget small", in: model))
        let (draft, sent) = (model.comments[0].id, model.comments[1].id)
        _ = try await queue.write { try ArtifactCommentQueries.markSent($0, ids: [sent], at: Date()) }
        try store("# Plan\n\nRewritten.", message: 1)
        panel.reload()

        XCTAssertEqual(model.outdated.map(\.id), [draft, sent])
        XCTAssertEqual(model.outdated.map { model.offersDelete($0) }, [true, false])
        XCTAssertEqual(model.outdated.map { model.offersResolve($0) }, [false, true])
        XCTAssertEqual(model.outdated.map { model.content(of: $0).statusNote },
                       Array(repeating: "Outdated — the quoted text changed", count: 2))
        XCTAssertNil(model.outgoing())

        model.delete(draft)
        XCTAssertFalse(model.offersDelete(try XCTUnwrap(model.outdated.first)), "its delete is under way")
        model.resolve(sent)
        await model.writesSettled()
        XCTAssertEqual(model.comments.map(\.id), [sent])
        XCTAssertEqual(model.resolved.map(\.id), [sent])
        XCTAssertEqual(model.resolved.map { model.content(of: $0).statusNote }, ["Resolved"])
    }

    /// A comment write under way when the branch changes: the list is the shown branch's once it landed.
    func testABranchChangeDuringACommentWriteShowsTheNewBranch() async throws {
        try await makeTwoAnswers()
        try store("Intro.\n\n" + v1, message: 1)
        try store("# Plan\n\nRewritten.", message: 2)
        let panel = makePanel()
        await panel.comments.add(body: "One", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        panel.comments.delete(id)
        try show(messages[2])
        panel.reload()
        await panel.comments.writesSettled()
        XCTAssertEqual(panel.comments.artifact?.version, 3)
        XCTAssertEqual(panel.comments.comments, [])
        XCTAssertNil(panel.comments.errorMessage)
    }

    /// While an earlier comment write is held, the list still stands on the old answer: nothing is added from it.
    func testNoCommentIsAddedFromTheOldAnswerWhileAWriteIsHeld() async throws {
        try await makeTwoAnswers()
        try store("Intro.\n\n" + v1, message: 1)
        try store("Other.\n\n" + v1, message: 2)
        let writer = DatabaseArtifactWriter(db: queue)
        let panel = makePanel(writer: writer)
        let model = panel.comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        let id = try XCTUnwrap(model.comments.first?.id)

        let (held, release) = AsyncStream<Void>.makeStream()
        writer.beforeWrite = { for await _ in held {} }
        model.delete(id)
        panel.reload()
        XCTAssertTrue(panel.canComment, "the same version is shown: a write under way does not close the comments")
        try show(messages[2])
        panel.reload()
        XCTAssertEqual(panel.displayed?.content, "Other.\n\n" + v1)
        XCTAssertFalse(panel.canComment, "the comments' text is the other answer's")
        let selection = try range("retry budget small", in: model)
        let started = expectation(description: "add asked for")
        let adding = Task {
            started.fulfill()
            return await model.add(body: "Two", selection: selection)
        }
        await fulfillment(of: [started], timeout: 5)
        release.finish()
        let added = await adding.value
        XCTAssertFalse(added, "the field keeps its text")
        XCTAssertNotNil(model.errorMessage)
        await model.writesSettled()
        XCTAssertEqual(try rows().count, 0)

        XCTAssertTrue(panel.canComment)
        let again = await model.add(body: "Two", selection: try range("retry budget small", in: model))
        XCTAssertTrue(again)
        XCTAssertEqual(model.comments.map(\.artifactVersion), [3])
    }

    /// A reload (a batch was sent) while a sync waits reads the answer asked for last, not the one still loaded.
    func testAReloadWhileASyncWaitsKeepsTheRequestedAnswer() async throws {
        try await makeTwoAnswers()
        try store("Intro.\n\n" + v1, message: 1)
        try store("Other.\n\n" + v1, message: 2)
        let writer = DatabaseArtifactWriter(db: queue)
        let panel = makePanel(writer: writer)
        let model = panel.comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        let anchor = CommentAnchor(quote: "Ship on Friday", prefix: "", suffix: "", heading: "")
        let other = try await queue.write { [conversationID] in
            try ArtifactCommentQueries.add($0, conversationID: conversationID, key: "plan", version: 3, anchor: anchor, body: "B's")
        }
        let (held, release) = AsyncStream<Void>.makeStream()
        writer.beforeWrite = { for await _ in held {} }
        model.delete(try XCTUnwrap(model.comments.first?.id))
        try show(messages[2])
        panel.reload()
        model.reload()
        XCTAssertFalse(model.isCurrent, "the list still stands on the other answer")
        XCTAssertFalse(panel.canComment)
        release.finish()
        await model.writesSettled()
        XCTAssertEqual(model.artifact?.version, 3)
        XCTAssertEqual(model.comments.map(\.id), [other])
        XCTAssertEqual(model.ranges[other], try range("Ship on Friday", in: model))
        XCTAssertEqual(model.rendered?.text.hasPrefix("Other."), true)
        XCTAssertTrue(panel.canComment)
    }

    // MARK: - The comment being typed

    func testTheDraftIsClearedOnlyOnceItsCommentIsStored() async throws {
        try store(v1, message: 0)
        let writer = DatabaseArtifactWriter(db: queue)
        let model = makePanel(writer: writer).comments
        model.draft = "Thursday?"
        let refused = await model.add(body: "Thursday?", selection: NSRange(location: 0, length: 0))
        XCTAssertFalse(refused)
        XCTAssertEqual(model.draft, "Thursday?", "no passage")

        try await queue.write { try $0.execute(sql: "ALTER TABLE chat_artifact_comments RENAME TO parked") }
        let failed = await model.add(body: "Thursday?", selection: try range("Ship on Friday", in: model))
        XCTAssertFalse(failed)
        XCTAssertEqual(model.draft, "Thursday?", "the write failed")
        try await queue.write { try $0.execute(sql: "ALTER TABLE parked RENAME TO chat_artifact_comments") }

        let stored = await model.add(body: "Thursday?", selection: try range("Ship on Friday", in: model))
        XCTAssertTrue(stored)
        XCTAssertEqual(model.draft, "")
        XCTAssertEqual(makePanel().comments.draft, "", "another panel has its own")
    }

    /// The owner typed the next comment while this one was being stored.
    func testTextTypedWhileACommentIsStoredIsKept() async throws {
        try store(v1, message: 0)
        let writer = DatabaseArtifactWriter(db: queue)
        let model = makePanel(writer: writer).comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        let (held, release) = AsyncStream<Void>.makeStream()
        writer.beforeWrite = { for await _ in held {} }
        model.delete(try XCTUnwrap(model.comments.first?.id))
        model.draft = "Two"
        let selection = try range("Ship on Friday", in: model)
        let started = expectation(description: "add asked for")
        let adding = Task {
            started.fulfill()
            return await model.add(body: "Two", selection: selection)
        }
        await fulfillment(of: [started], timeout: 5)
        model.draft = "Three"
        release.finish()
        let added = await adding.value
        XCTAssertTrue(added)
        XCTAssertEqual(model.comments.map(\.body), ["Two"])
        XCTAssertEqual(model.draft, "Three")
    }

    /// One add at a time: the panel's text view can be rebuilt with the draft still there while the first one waits.
    func testASecondAddWhileOneIsPendingStoresNothing() async throws {
        try store(v1, message: 0)
        let writer = DatabaseArtifactWriter(db: queue)
        let panel = makePanel(writer: writer)
        let model = panel.comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        let release = try holdTheNextWrite(writer, model)
        model.draft = "Two"
        let selection = try range("Ship on Friday", in: model)
        let first = await startAdd(model, "Two", selection)
        XCTAssertTrue(model.isAdding)
        panel.beginEdit()
        panel.cancelEdit()
        XCTAssertTrue(panel.canComment)

        let second = await startAdd(model, "Two", selection)
        XCTAssertEqual(model.draft, "Two")
        XCTAssertNil(model.errorMessage, "a second press is no error")
        release.finish()
        let results = (await first.value, await second.value)
        XCTAssertTrue(results.0)
        XCTAssertFalse(results.1)
        XCTAssertEqual(try rows().map { $0["body"] as String }, ["Two"])
        XCTAssertEqual(model.draft, "")
        XCTAssertNil(model.errorMessage)
        XCTAssertFalse(model.isAdding)
    }

    func testAddingIsFreeAgainAfterEveryOutcome() async throws {
        try store(v1, message: 0)
        let writer = DatabaseArtifactWriter(db: queue)
        let model = makePanel(writer: writer).comments
        let selection = try range("Ship on Friday", in: model)

        let refused = await model.add(body: "One", selection: NSRange(location: 0, length: 0))
        XCTAssertFalse(refused)
        XCTAssertFalse(model.isAdding, "refused")

        try await queue.write { try $0.execute(sql: "ALTER TABLE chat_artifact_comments RENAME TO parked") }
        let failed = await model.add(body: "One", selection: selection)
        XCTAssertFalse(failed)
        XCTAssertFalse(model.isAdding, "the write threw")
        try await queue.write { try $0.execute(sql: "ALTER TABLE parked RENAME TO chat_artifact_comments") }

        for body in ["One", "Two"] {
            let added = await model.add(body: body, selection: selection)
            XCTAssertTrue(added, body)
            XCTAssertFalse(model.isAdding, "stored")
        }
        XCTAssertEqual(try rows().count, 2)
    }

    /// Discarded and typed again, the same words are the next comment, not the one being stored.
    func testTheSameWordsTypedAgainAreKept() async throws {
        try store(v1, message: 0)
        let writer = DatabaseArtifactWriter(db: queue)
        let model = makePanel(writer: writer).comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        let release = try holdTheNextWrite(writer, model)
        model.draft = "Why?"
        let adding = await startAdd(model, "Why?", try range("Ship on Friday", in: model))
        model.draft = "Why?"
        model.draft = ""
        model.draft = "Why?"
        release.finish()
        let added = await adding.value
        XCTAssertTrue(added)
        XCTAssertEqual(model.draft, "Why?")

        let next = await model.add(body: "Why?", selection: try range("retry budget small", in: model))
        XCTAssertTrue(next)
        XCTAssertEqual(model.draft, "")
        XCTAssertEqual(try rows().map { $0["anchor_quote"] as String }, ["Ship on Friday", "retry budget small"])
    }

    /// A field that writes its text back unchanged is not new typing.
    func testTheSameTextWrittenBackIsStillTheSubmittedDraft() async throws {
        try store(v1, message: 0)
        let writer = DatabaseArtifactWriter(db: queue)
        let model = makePanel(writer: writer).comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        let release = try holdTheNextWrite(writer, model)
        model.draft = "Why?"
        let adding = await startAdd(model, "Why?", try range("Ship on Friday", in: model))
        model.draft = "Why?"
        release.finish()
        _ = await adding.value
        XCTAssertEqual(model.draft, "")
    }

    /// Deletes the only comment and holds that write, so whatever is asked for next waits behind it until `finish()`.
    private func holdTheNextWrite(
        _ writer: DatabaseArtifactWriter, _ model: ArtifactCommentsModel
    ) throws -> AsyncStream<Void>.Continuation {
        let (held, release) = AsyncStream<Void>.makeStream()
        writer.beforeWrite = { for await _ in held {} }
        model.delete(try XCTUnwrap(model.comments.first?.id))
        return release
    }

    /// Asks for an add and returns once it started: it now waits behind the held write.
    private func startAdd(_ model: ArtifactCommentsModel, _ body: String, _ selection: NSRange) async -> Task<Bool, Never> {
        let started = expectation(description: "add asked for")
        let adding = Task {
            started.fulfill()
            return await model.add(body: body, selection: selection)
        }
        await fulfillment(of: [started], timeout: 5)
        return adding
    }

    // MARK: - Rendered versions

    /// Only the shown version and those the last pass read stay rendered.
    func testAnOldRenderGoesWithTheCommentThatNeededIt() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        let model = panel.comments
        await model.add(body: "One", selection: try range("Ship on Friday", in: model))
        for index in 1...2 {
            try store(v1 + "\n\nMore \(index).", message: index)
            panel.reload()
        }
        let ids = panel.versions.map(\.id)
        XCTAssertEqual(Set(model.texts.keys), Set(ids), "the comment is followed through all of them")
        model.delete(try XCTUnwrap(model.comments.first?.id))
        await model.writesSettled()
        XCTAssertEqual(Array(model.texts.keys), [try XCTUnwrap(ids.last)])
        XCTAssertEqual(ids.count, 3)
    }

    /// A key that changed from a table to a document: each version is read as its own kind.
    func testACommentOnATableIsFoundAfterTheKeyBecameADocument() async throws {
        let raw = "name,owner\nretry,small"
        try store(raw, message: 0, kind: "table")
        let anchor = CommentAnchor.make(text: raw, range: try XCTUnwrap(raw.range(of: "retry,small")), headings: [])
        let id = try await queue.write { [conversationID] in
            try ArtifactCommentQueries.add($0, conversationID: conversationID, key: "plan", version: 1, anchor: anchor, body: "b")
        }
        try store("The row is retry,small today.", message: 1)
        let model = makePanel().comments
        XCTAssertEqual(model.outdated, [])
        XCTAssertEqual(model.unsent.map(\.id), [id])
        XCTAssertEqual(model.ranges[id], try range("retry,small", in: model))
    }

    /// A hidden answer's comment and a stored-outdated one need no version's text: only the shown one is rendered.
    func testCommentsWithoutAPlaceToFindRenderNoOldVersion() async throws {
        try await makeTwoAnswers()
        try store("A.\n\n" + v1, message: 1)
        let panel = makePanel()
        await panel.comments.add(body: "hidden later", selection: try range("Ship on Friday", in: panel.comments))
        try store("B.\n\n" + v1, message: 2)
        try await queue.write { [messages, conversationID] in
            let leaf = try TestDatabase.insertChatMessage($0, conversationID: conversationID, role: "assistant", text: "",
                                                          parentID: messages[2])
            let draft = ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: "Last.", isComplete: true)
            _ = try ChatArtifactQueries.saveVersion($0, conversationID: conversationID, messageID: leaf, draft: draft, edited: false)
            try ChatTreeQueries.setActiveLeaf($0, conversationID: conversationID, messageID: leaf)
            let anchor = CommentAnchor(quote: "Ship on Friday", prefix: "", suffix: "", heading: "")
            _ = try ArtifactCommentQueries.add($0, conversationID: conversationID, key: "plan", version: 1, anchor: anchor, body: "old")
            try $0.execute(sql: "UPDATE chat_artifact_comments SET status = 'outdated' WHERE artifact_version = 1")
        }
        let model = makePanel().comments
        XCTAssertEqual(model.outdated.map(\.body), ["old"])
        XCTAssertEqual(model.comments.count, 1, "the other answer's comment is hidden")
        XCTAssertEqual(model.texts.count, 1, "only the version on screen")
    }

    /// A version re-persisted in place (same row, new text) is judged on its new text, not a cached one.
    func testAVersionRewrittenInPlaceIsReadAgain() async throws {
        try store(v1, message: 0)
        let panel = makePanel()
        await panel.comments.add(body: "Thursday?", selection: try range("Ship on Friday", in: panel.comments))
        let id = try XCTUnwrap(panel.comments.comments.first?.id)
        try store("# Plan\n\nRewritten.", message: 0)
        panel.reload()
        XCTAssertEqual(panel.comments.artifact?.version, 1)
        XCTAssertEqual(panel.comments.outdated.map(\.id), [id])
    }

    func testUnsentAreInTextOrderAndTheOutgoingMessageCarriesExactlyThem() async throws {
        try store(v1, message: 0)
        let model = makePanel().comments
        await model.add(body: "Thursday?", selection: try range("Ship on Friday", in: model))
        await model.add(body: "Why so small?", selection: try range("retry budget small", in: model))
        await model.add(body: "Already sent", selection: try range("flaky service", in: model))
        let alreadySent = try XCTUnwrap(model.comments.last?.id)
        _ = try await queue.write { try ArtifactCommentQueries.markSent($0, ids: [alreadySent], at: Date()) }
        model.reload()
        await model.writesSettled()

        XCTAssertEqual(model.unsent.map(\.body), ["Why so small?", "Thursday?"])
        XCTAssertEqual(model.sent.map(\.id), [alreadySent])
        let outgoing = try XCTUnwrap(model.outgoing())
        XCTAssertEqual(outgoing.ids, model.unsent.map(\.id))
        XCTAssertEqual(outgoing.text,
                       ArtifactCommentMessage.compose(title: "Plan", key: "plan", version: 1, comments: model.unsent))
    }

    func testNothingUnsentHasNoOutgoingMessage() async throws {
        try store(v1, message: 0)
        XCTAssertNil(makePanel().comments.outgoing())
    }

    func testDeleteAndResolveFollowTheStatusRules() async throws {
        try store(v1, message: 0)
        let model = makePanel().comments
        await model.add(body: "Draft", selection: try range("Ship on Friday", in: model))
        await model.add(body: "Sent", selection: try range("retry budget small", in: model))
        let (draft, sent) = (model.comments[0].id, model.comments[1].id)
        _ = try await queue.write { try ArtifactCommentQueries.markSent($0, ids: [sent], at: Date()) }
        model.reload()
        await model.writesSettled()
        model.delete(draft)
        model.resolve(sent)
        await model.writesSettled()
        XCTAssertEqual(model.comments.map(\.id), [sent])
        XCTAssertEqual(model.resolved.map(\.id), [sent])
        XCTAssertNil(model.ranges[draft])
    }

    /// A table anchors on its cells as the panel shows them (#181: the
    /// panel reads and comments on one rendering); a draft message on its
    /// raw text.
    func testNonDocumentKindsAnchorOnTheTextThePanelShows() async throws {
        try store("a,b\nretry,small", message: 0, kind: "table")
        let model = makePanel().comments
        XCTAssertEqual(model.rendered?.text, "a\nb\nretry\nsmall\n\n")
        let added = await model.add(body: "Rename", selection: try range("retry", in: model))
        XCTAssertTrue(added)
    }

    func testCommentingNeedsTheLatestStoredVersionOnScreen() async throws {
        try store(v1, message: 0)
        try store(v1 + "\n\nMore.", message: 1)
        let panel = makePanel()
        XCTAssertTrue(panel.canComment)
        panel.selectedVersion = 1
        XCTAssertFalse(panel.canComment, "an older version is read-only for comments")
        panel.selectedVersion = 2
        XCTAssertTrue(panel.canComment)
        panel.selectedVersion = nil
        panel.applyStreaming([ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: "partial",
                                            isComplete: false)])
        XCTAssertFalse(panel.canComment, "a version being written is not commentable")
        panel.turnFinished()
        await panel.comments.writesSettled()
        panel.beginEdit()
        XCTAssertFalse(panel.canComment, "editing and commenting are exclusive")
    }
}
