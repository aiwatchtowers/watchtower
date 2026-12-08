import XCTest
import GRDB
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Margin comments made in a chapter's text (spec 2026-12-08 §1, D4): the
/// ask's one draft, anchored on the whole rendered snapshot, so **Read the
/// spec** shows them and the answer sends each once.
@MainActor
final class SpecReviewChapterCommentTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var defaults: UserDefaults!
    private var askID: Int64 = 0
    private var projectID: Int64 = 0
    private var asks: OwnerAsksViewModel!

    private let snapshot = "# Title\nIntro text\n## Behaviour\nMuting lasts twenty-four hours.\n## Limits\nNo more than ten mutes.\n"

    override func setUpWithError() throws {
        ProviderCatalogFixture.seedShared()
        (pool, path) = try TestDatabase.createPool()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "SpecReviewChapterCommentTests-\(UUID().uuidString)"))
        let snapshot = snapshot
        (projectID, askID) = try pool.write { d in
            let p = try TestDatabase.insertWorkbench(d, folder: NSTemporaryDirectory())
            let id = try TestDatabase.insertOwnerAsk(d, projectID: p, kind: "review", docPath: "spec.md")
            try d.execute(sql: "UPDATE owner_asks SET doc_snapshot = ? WHERE id = ?", arguments: [snapshot, id])
            return (p, id)
        }
        let bytes = Array(snapshot.utf8)
        let behaviour = try XCTUnwrap(snapshot.range(of: "## Behaviour")).lowerBound.utf16Offset(in: snapshot)
        let limits = try XCTUnwrap(snapshot.range(of: "## Limits")).lowerBound.utf16Offset(in: snapshot)
        let result = """
            {"summary":"s","chapters":[{"key":"ch:0","heading":"Intro","start":0,"end":\(behaviour)},
            {"key":"ch:1","heading":"Behaviour","start":\(behaviour),"end":\(limits)},
            {"key":"ch:2","heading":"Limits","start":\(limits),"end":\(bytes.count)}]}
            """
        let id = askID
        try pool.write { d in
            try d.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, result, queued_at) VALUES (?, 'done', ?, '2026-12-08T10:00:00Z')
                """, arguments: [id, result])
        }
    }

    override func tearDownWithError() throws {
        pool = nil
        if let path { try? FileManager.default.removeItem(atPath: path) }
    }

    private func makeModel() async throws -> SpecReviewModel {
        let asks = OwnerAsksViewModel(
            dbPool: pool, terminalCenter: nil, lineDelivery: SessionLineDelivery(terminalCenter: nil), defaults: defaults
        )
        self.asks = asks
        await asks.load(projectID: projectID)
        let ask = try XCTUnwrap(asks.openAsks[projectID]?.first { $0.id == askID })
        let model = SpecReviewModel(ask: ask, dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), asks: asks,
                                    chatWrites: .fake(pool)) { _ in await Task.yield() }
        await model.load()
        return model
    }

    /// The full render and each chapter's range of it, as the chapter pane
    /// takes them.
    private func rendered(_ model: SpecReviewModel) async throws -> (RenderedDocument, [String: NSRange]) {
        await asks.reviewDocuments.renderSnapshot(model.ask)
        let full = try XCTUnwrap(asks.reviewDocuments.rendered[askID])
        let chapters = try XCTUnwrap(model.row?.result?.chapters)
        let ranges = try XCTUnwrap(asks.reviewDocuments.chapterRanges(chapters, askID: askID))
        return (full, ranges)
    }

    private func storedAnswer() async throws -> OwnerAskAnswer {
        let id = askID
        let raw = try await pool.read { d in
            try String.fetchOne(d, sql: "SELECT answer FROM owner_asks WHERE id = ?", arguments: [id]) ?? ""
        }
        return try OwnerAskAnswer.decode(raw)
    }

    /// A comment saved in a chapter is the ask's draft comment, at its place
    /// in the whole snapshot, so **Read the spec** shows it there.
    func testChapterCommentLandsInAskDraft() async throws {
        let model = try await makeModel()
        let (full, ranges) = try await rendered(model)
        let behaviour = try XCTUnwrap(ranges["ch:1"])
        let slice = SpecReviewChapterText.slice(full, behaviour)
        let local = (slice.text as NSString).range(of: "twenty-four hours")
        XCTAssertTrue(SpecReviewChapterDocument.addComment(
            "Why a day?", selection: local, chapter: behaviour, full: full, askID: askID, asks: asks
        ))
        let comments = asks.drafts.askDraft(for: askID).comments
        XCTAssertEqual(comments.map(\.body), ["Why a day?"])
        let place = try XCTUnwrap(OwnerAskReviewText.range(of: try XCTUnwrap(comments.first).anchor, in: full))
        XCTAssertEqual(place, NSRange(location: behaviour.location + local.location, length: local.length))
        XCTAssertEqual(asks.reviewDocuments.range(of: try XCTUnwrap(comments.first).anchor, askID: askID), place,
                       "Read the spec places it at the same passage")
        XCTAssertFalse(SpecReviewChapterDocument.addComment(
            "empty", selection: NSRange(location: 0, length: 0), chapter: behaviour, full: full, askID: askID, asks: asks
        ), "an empty selection is no comment")
        XCTAssertEqual(asks.drafts.askDraft(for: askID).comments.count, 1)
    }

    func testChapterCommentIsInTheAnswer() async throws {
        let model = try await makeModel()
        let (full, ranges) = try await rendered(model)
        let limits = try XCTUnwrap(ranges["ch:2"])
        let local = (SpecReviewChapterText.slice(full, limits).text as NSString).range(of: "ten mutes")
        XCTAssertTrue(SpecReviewChapterDocument.addComment(
            "Say why ten", selection: local, chapter: limits, full: full, askID: askID, asks: asks
        ))
        // The Answer step lists it, from the same draft.
        XCTAssertEqual(model.marginComments.map(\.body), ["Say why ten"])
        let result = try XCTUnwrap(model.row?.result)
        let wrapUp = try SpecReviewWrapUpView(model: model, result: result).inspect()
        XCTAssertNoThrow(try wrapUp.find(text: "Say why ten"))
        XCTAssertNoThrow(try wrapUp.find(text: SpecReviewMarginCommentList.title))
        XCTAssertNoThrow(try wrapUp.find(text: "The reviewer raised no findings."), "no findings, and still the comment")
        let sent = await model.send()
        guard case .delivered = sent else { return XCTFail("sent: \(sent)") }
        let answer = try await storedAnswer()
        XCTAssertEqual(answer.comments.filter { $0.body == "Say why ten" }.count, 1)
        XCTAssertEqual(answer.comments.first { $0.body == "Say why ten" }?.quote, "ten mutes")
    }

    /// A comment made under Read the spec across two chapters shows in both
    /// and is sent once.
    func testCrossChapterCommentSentOnce() async throws {
        let model = try await makeModel()
        let (full, ranges) = try await rendered(model)
        let behaviour = try XCTUnwrap(ranges["ch:1"])
        let limits = try XCTUnwrap(ranges["ch:2"])
        let start = (full.text as NSString).range(of: "four hours").location
        let end = NSMaxRange((full.text as NSString).range(of: "No more"))
        let span = NSRange(location: start, length: end - start)
        let anchor = try XCTUnwrap(OwnerAskReviewText.anchor(selection: span, in: full))
        asks.editDraft(askID) { $0.comments.append(OwnerAskCommentDraft(anchor: anchor, body: "Split these")) }
        let place = try XCTUnwrap(asks.reviewDocuments.range(of: anchor, askID: askID))
        XCTAssertNotNil(SpecReviewChapterText.highlight(place, chapter: behaviour), "shown in Behaviour")
        XCTAssertNotNil(SpecReviewChapterText.highlight(place, chapter: limits), "and in Limits")
        XCTAssertNil(SpecReviewChapterText.highlight(place, chapter: try XCTUnwrap(ranges["ch:0"])))
        let sent = await model.send()
        guard case .delivered = sent else { return XCTFail("sent: \(sent)") }
        let answer = try await storedAnswer()
        XCTAssertEqual(answer.comments.filter { $0.body == "Split these" }.count, 1)
    }

    func testClosedAskChapterIsReadOnly() async throws {
        let model = try await makeModel()
        XCTAssertTrue(SpecReviewChapterDocument.isEditable(model.ask))
        let sent = await model.approve()
        guard case .delivered = sent else { return XCTFail("approved: \(sent)") }
        let id = askID
        let row = try await pool.read { d in
            try OwnerAsk.fetchOne(d, sql: "SELECT * FROM owner_asks WHERE id = ?", arguments: [id])
        }
        let answered = try XCTUnwrap(row)
        XCTAssertNotNil(answered.answer)
        XCTAssertFalse(SpecReviewChapterDocument.isEditable(answered))
    }

    /// The chapters' ranges are taken once per rendered ask, and none
    /// before the render.
    func testChapterRangesWaitForTheRender() async throws {
        let model = try await makeModel()
        let chapters = try XCTUnwrap(model.row?.result?.chapters)
        XCTAssertNil(asks.reviewDocuments.chapterRanges(chapters, askID: askID), "not rendered yet")
        let (_, ranges) = try await rendered(model)
        XCTAssertEqual(Set(ranges.keys), ["ch:0", "ch:1", "ch:2"])
    }

    /// The pane's content is taken once per ask, chapter and range: the
    /// word count before the render, the pane after it. An unplaced
    /// chapter's own excerpt is rendered only when asked, off the main actor.
    func testChapterContentBeforeAndAfterTheRender() async throws {
        let model = try await makeModel()
        let behaviour = try XCTUnwrap(model.chapters.first { $0.key == "ch:1" })
        XCTAssertGreaterThan(behaviour.end, behaviour.start, "the reviewer's byte range is on the chapter")
        let documents = asks.reviewDocuments
        let before = documents.chapterContent(askID: askID, chapter: behaviour, range: nil)
        XCTAssertEqual(before.words, 4, "the heading line is not counted")
        XCTAssertNil(before.pane, "not rendered yet")
        let (_, ranges) = try await rendered(model)
        let placed = documents.chapterContent(askID: askID, chapter: behaviour, range: ranges["ch:1"])
        guard case let .text(slice, _) = placed.pane else { return XCTFail("Behaviour has text: \(String(describing: placed.pane))") }
        XCTAssertEqual(slice.text.trimmingCharacters(in: .whitespacesAndNewlines), "Muting lasts twenty-four hours.")
        let unplaced = documents.chapterContent(askID: askID, chapter: behaviour, range: nil)
        XCTAssertEqual(unplaced.pane, .unplaced)
        XCTAssertNil(documents.excerptRender(askID: askID, chapter: behaviour), "not rendered while folded")
        await documents.renderExcerpt(askID: askID, chapter: behaviour)
        XCTAssertEqual(documents.excerptRender(askID: askID, chapter: behaviour)?.text.trimmingCharacters(in: .whitespacesAndNewlines),
                       "Muting lasts twenty-four hours.", "its own excerpt, heading dropped")
    }

    /// Excerpt renders held open until released, so a test orders them.
    /// The release is sticky: a render arriving after `releaseAll` passes
    /// straight through, so no render is ever left waiting. Each entry is
    /// an event a test awaits (`untilStarted`), never a count it polls.
    @MainActor
    private final class RenderGate {
        private var started = 0
        private var released = false
        private var held: [CheckedContinuation<Void, Never>] = []
        private var entryWaiters: [(count: Int, waiter: CheckedContinuation<Void, Never>)] = []

        func render(_ markdown: String) async -> RenderedDocument {
            started += 1
            let reached = entryWaiters.filter { $0.count <= started }
            entryWaiters.removeAll { $0.count <= started }
            reached.forEach { $0.waiter.resume() }
            if !released { await withCheckedContinuation { held.append($0) } }
            return DocumentRendering.render(markdown)
        }

        /// Returns once `count` renders have entered the gate.
        func untilStarted(_ count: Int) async {
            guard started < count else { return }
            await withCheckedContinuation { entryWaiters.append((count, $0)) }
        }

        func releaseAll() {
            released = true
            let waiting = held
            held = []
            waiting.forEach { $0.resume() }
        }
    }

    /// More review asks with the same snapshot, loaded.
    private func moreAsks(_ count: Int) async throws -> [OwnerAsk] {
        let snapshot = snapshot
        let projectID = projectID
        let ids = try await pool.write { d in
            try (0..<count).map { index in
                let id = try TestDatabase.insertOwnerAsk(d, projectID: projectID, kind: "review", docPath: "other-\(index).md")
                try d.execute(sql: "UPDATE owner_asks SET doc_snapshot = ? WHERE id = ?", arguments: [snapshot, id])
                return id
            }
        }
        await asks.load(projectID: projectID)
        return try ids.map { id in try XCTUnwrap(asks.openAsks[projectID]?.first { $0.id == id }) }
    }

    /// Two asks with the same chapter (key and offsets): the second's render
    /// starts while the first's is still held, and each gets its document.
    func testExcerptRendersInFlightAreScopedToTheirAsk() async throws {
        let model = try await makeModel()
        let behaviour = try XCTUnwrap(model.chapters.first { $0.key == "ch:1" })
        let others = try await moreAsks(1)
        let other = try XCTUnwrap(others.first)
        let documents = asks.reviewDocuments
        await documents.renderSnapshot(model.ask)
        await documents.renderSnapshot(other)
        let gate = RenderGate()
        documents.renderMarkdown = { await gate.render($0) }
        let askID = askID
        let first = Task { await documents.renderExcerpt(askID: askID, chapter: behaviour) }
        await gate.untilStarted(1)
        let second = Task { await documents.renderExcerpt(askID: other.id, chapter: behaviour) }
        await gate.untilStarted(2)
        gate.releaseAll()
        await first.value
        await second.value
        XCTAssertNotNil(documents.excerptRender(askID: askID, chapter: behaviour))
        XCTAssertNotNil(documents.excerptRender(askID: other.id, chapter: behaviour), "not skipped as the other ask's flight")
    }

    /// An ask evicted while its excerpt renders keeps nothing; one never
    /// resident neither.
    func testExcerptRenderOfAnEvictedAskIsDropped() async throws {
        let model = try await makeModel()
        let behaviour = try XCTUnwrap(model.chapters.first { $0.key == "ch:1" })
        let documents = asks.reviewDocuments
        await documents.renderSnapshot(model.ask)
        let gate = RenderGate()
        documents.renderMarkdown = { await gate.render($0) }
        let askID = askID
        let held = Task { await documents.renderExcerpt(askID: askID, chapter: behaviour) }
        await gate.untilStarted(1)
        for ask in try await moreAsks(OwnerAskReviewDocuments.limit) { await documents.renderSnapshot(ask) }
        XCTAssertNil(documents.rendered[askID], "evicted while its excerpt renders")
        gate.releaseAll()
        await held.value
        XCTAssertNil(documents.excerptRender(askID: askID, chapter: behaviour))

        // Ungated: only the outcome matters, not whether a render started.
        documents.renderMarkdown = { DocumentRendering.render($0) }
        await documents.renderExcerpt(askID: 999_999, chapter: behaviour)
        XCTAssertNil(documents.excerptRender(askID: 999_999, chapter: behaviour), "an ask not resident keeps nothing")
    }

    /// A comment on the chapter's title stays with the chapter: its card
    /// sits at the top of the shown text, nothing is tinted (the heading is
    /// not repeated in the pane).
    func testCommentOnTheHeadingStaysInItsChapter() async throws {
        let model = try await makeModel()
        let (full, ranges) = try await rendered(model)
        let behaviour = try XCTUnwrap(ranges["ch:1"])
        let title = (full.text as NSString).range(of: "Behaviour")
        let anchor = try XCTUnwrap(OwnerAskReviewText.anchor(selection: title, in: full))
        let place = try XCTUnwrap(OwnerAskReviewText.range(of: anchor, in: full))
        guard case let .text(_, shown) = SpecReviewChapterText.paneState(expanded: true, full: full, range: behaviour, key: "ch:1") else {
            return XCTFail("Behaviour has text")
        }
        let margin = try XCTUnwrap(SpecReviewChapterText.marginPlace(place, chapter: behaviour, shown: shown), "kept in its chapter")
        XCTAssertNil(margin.highlight)
        XCTAssertEqual(margin.track.location, 0)
        // One running from the title into the text is tinted on its text part.
        let span = NSRange(location: title.location, length: NSMaxRange((full.text as NSString).range(of: "Muting")) - title.location)
        let both = try XCTUnwrap(SpecReviewChapterText.marginPlace(span, chapter: behaviour, shown: shown))
        XCTAssertEqual(both.highlight, NSRange(location: 0, length: "Muting".utf16.count))
        XCTAssertNil(SpecReviewChapterText.marginPlace(place, chapter: try XCTUnwrap(ranges["ch:2"]), shown: try XCTUnwrap(ranges["ch:2"])))
    }

    /// A finished loop's Answer step (`SpecReviewLoopView`, routed from
    /// `.wrapup`) lists the margin comments too.
    func testLoopAnswerStepListsTheComments() async throws {
        let id = askID
        try await pool.write { d in
            try d.execute(sql: "UPDATE spec_reviews SET loop = 'owner', round = 2, ledger = '[]', loop_end = 'settled' WHERE ask_id = ?",
                          arguments: [id])
        }
        let model = try await makeModel()
        XCTAssertTrue(model.isLoop)
        XCTAssertEqual(model.phase, .wrapup)
        let (full, ranges) = try await rendered(model)
        let limits = try XCTUnwrap(ranges["ch:2"])
        let local = (SpecReviewChapterText.slice(full, limits).text as NSString).range(of: "ten mutes")
        XCTAssertTrue(SpecReviewChapterDocument.addComment("Loop note", selection: local, chapter: limits, full: full,
                                                           askID: askID, asks: asks))
        let screen = try SpecReviewView(model: model) {}.inspect()
        XCTAssertNoThrow(try screen.find(SpecReviewLoopView.self).find(text: "Loop note"))
        XCTAssertNoThrow(try screen.find(text: SpecReviewMarginCommentList.title))
        let sent = await model.send()
        guard case .delivered = sent else { return XCTFail("sent: \(sent)") }
        let answer = try await storedAnswer()
        XCTAssertEqual(answer.comments.filter { $0.body == "Loop note" }.count, 1)
    }

    /// "Select text to comment" shows before the render; hidden once the
    /// chapter is known empty or unplaced, or the ask takes no comments.
    func testHintShowsBeforeTheRender() {
        typealias Doc = SpecReviewChapterDocument
        XCTAssertTrue(Doc.showsHint(editable: true, words: 5, pane: nil))
        XCTAssertTrue(Doc.showsHint(editable: true, words: 5, pane: .loading))
        XCTAssertFalse(Doc.showsHint(editable: true, words: 5, pane: .unplaced))
        XCTAssertFalse(Doc.showsHint(editable: true, words: 5, pane: .empty))
        XCTAssertFalse(Doc.showsHint(editable: true, words: 0, pane: nil))
        XCTAssertFalse(Doc.showsHint(editable: false, words: 5, pane: nil))
    }
}
