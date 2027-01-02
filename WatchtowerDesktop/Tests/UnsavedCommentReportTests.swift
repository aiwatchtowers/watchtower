import AppKit
import ChatUI
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The review screen's comment fields tell `OwnerAsksViewModel` while they hold text nobody saved: an answer given
/// away from the Mac closes the drawer, and that text would go with it. Every view is hosted in a window that is
/// never ordered in, and typed into through its own `NSTextView`.
@MainActor
final class UnsavedCommentReportTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var asks: OwnerAsksViewModel!
    private var projectID: Int64 = 0
    private var askID: Int64 = 0
    private var otherAskID: Int64 = 0
    private var chats: EmbeddedChatCenter!
    private var gate: EmbeddedStreamGate!
    private var windows: [NSWindow] = []

    private let snapshot = "# Title\nIntro text\n## Behaviour\nMuting lasts twenty-four hours\n"
    private let words = "Say why a day"

    override func setUp() async throws {
        ProviderCatalogFixture.seedShared()
        PopoverWindows.install()
        (pool, path) = try TestDatabase.createPool()
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "UnsavedCommentReportTests-\(UUID().uuidString)"))
        let snapshot = snapshot
        (projectID, askID, otherAskID) = try await pool.write { d in
            let project = try TestDatabase.insertWorkbench(d, folder: NSTemporaryDirectory())
            let ids = try (0..<2).map { _ in
                let id = try TestDatabase.insertOwnerAsk(d, projectID: project, kind: "review", docPath: "spec.md")
                try d.execute(sql: "UPDATE owner_asks SET doc_snapshot = ? WHERE id = ?", arguments: [snapshot, id])
                return id
            }
            return (project, ids[0], ids[1])
        }
        try insertReview()
        gate = EmbeddedStreamGate(limit: 1)
        let pool = try XCTUnwrap(pool)
        let service = ScriptedAIService()
        chats = EmbeddedChatCenter(gate: gate) { spec, gate in
            guard case .database(let conversationID) = spec.persistence else { preconditionFailure("database chat") }
            return EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                      aiService: service, gate: gate)
        }
        asks = OwnerAsksViewModel(
            dbPool: pool, terminalCenter: nil, lineDelivery: SessionLineDelivery(terminalCenter: nil), defaults: defaults
        )
        await asks.load(projectID: projectID)
    }

    override func tearDown() async throws {
        PopoverWindows.uninstall()
        windows.forEach { $0.close() }
        windows = []
        (asks, chats, gate, pool) = (nil, nil, nil, nil)
        if let path { try? FileManager.default.removeItem(atPath: path) }
    }

    // MARK: - The seven fields

    /// One field of the review screen: its real view, how the owner gets to the text view, and what ends the text.
    private struct Field {
        let name: String
        let view: (UnsavedCommentReportTests, SpecReviewModel) throws -> AnyView
        /// Opens the field: the buttons before it, or a passage selected in the document.
        var opens: Opening = .buttons([])
        /// Saves the text (the button's title); nil: the text goes with its keystrokes.
        var saves: String?
        /// A mark the item needs before the field is offered.
        var mark: String?
        /// Its text outlives the view (the screen's model or the drawer keeps it).
        var outlivesView = false
    }

    private enum Opening {
        case buttons([String])
        /// Unfolds the section if there is one, selects a passage and presses Comment.
        case passage(unfolds: Bool)
    }

    private static let fields: [Field] = [
        Field(name: "document margin", view: { test, model in
            AnyView(OwnerAskReviewBody(asks: test.asks, ask: model.ask, editable: true))
        }, opens: .passage(unfolds: false), saves: "Comment", outlivesView: true),
        Field(name: "chapter margin", view: { test, model in
            AnyView(ChapterHost(asks: test.asks, model: model))
        }, opens: .passage(unfolds: true), saves: "Comment"),
        Field(name: "dispute", view: { _, model in
            AnyView(SpecReviewDisputeCard(model: model, entry: try XCTUnwrap(model.disputes.first)))
        }, saves: "Reviewer is right"),
        Field(name: "confirmed fix", view: { _, model in
            AnyView(SpecReviewFixRow(model: model, entry: try XCTUnwrap(model.fixes.first)))
        }, opens: .buttons(["Reopen"]), saves: "Reopen"),
        Field(name: "picked side", view: { _, model in
            AnyView(SpecReviewMarkComment(model: model, key: "bs:2"))
        }, opens: .buttons(["Add Comment"]), saves: "Save", mark: "bs:2"),
        Field(name: "finding", view: { _, model in
            AnyView(SpecReviewMarkControls(model: model, key: "da:1"))
        }, opens: .buttons(["Comment"]), saves: "Save"),
        Field(name: "discussion", view: { _, model in
            AnyView(DiscussionHost(model: model, key: SpecReviewThreadKey.documentKey))
        }, opens: .buttons(["Discuss"]), outlivesView: true)
    ]

    func testEachOfTheSevenFieldsReportsAndStops() async throws {
        XCTAssertEqual(Self.fields.count, 7)
        for field in Self.fields {
            // Saved, or cleared where nothing is saved.
            var (screen, editor) = try await open(field)
            try await assertTyping(in: editor, field.name)
            // The drawer's composer counts at once: its button is drawn a turn later.
            await turns(screen)
            if let saves = field.saves {
                try press(saves, in: try XCTUnwrap(editor.window))
            } else {
                type("", into: editor)
            }
            let saved = await settles { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(saved, "\(field.name): saved or cleared")
            screen.close()

            // The view goes away with the text in it.
            (screen, editor) = try await open(field)
            type(words, into: editor)
            let typed = await settles { asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(typed, "\(field.name): typed again")
            screen.show(EmptyView())
            if field.outlivesView {
                let gone = await settles(turns: 200) { !asks.hasUnsavedComment(askID: askID) }
                XCTAssertFalse(gone, "\(field.name): the text is still kept")
                screen.model?.setThreadDraft(SpecReviewThreadKey.documentKey, "")
                asks.closeDrawer(projectID: projectID)
                XCTAssertFalse(asks.hasUnsavedComment(askID: askID), field.name)
            } else {
                let gone = await settles { !asks.hasUnsavedComment(askID: askID) }
                XCTAssertTrue(gone, "\(field.name): the view is gone")
            }
            screen.close()
        }
    }

    /// **Cancel** closes an editor, and its view may keep the words: they are not unsaved text any more.
    func testACancelledEditorIsNotUnsaved() async throws {
        for field in Self.fields where ["document margin", "chapter margin", "confirmed fix", "picked side", "finding"].contains(field.name) {
            let (screen, editor) = try await open(field)
            type(words, into: editor)
            let typed = await settles { asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(typed, field.name)
            try press("Cancel", in: try XCTUnwrap(editor.window))
            let cancelled = await settles { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(cancelled, field.name)
            screen.close()
        }
    }

    /// **Edit** opens the field with the saved comment in it: unsaved only once the text differs.
    func testASavedCommentOpenedAgainCountsOnceItIsChanged() async throws {
        let model = try await makeModel()
        await model.mark("bs:2", .comment, body: "keep")
        await model.mark("da:1", .comment, body: "keep")
        let views = [AnyView(SpecReviewMarkComment(model: model, key: "bs:2")), AnyView(SpecReviewMarkControls(model: model, key: "da:1"))]
        for view in views {
            let screen = host(view, model: model)
            try press("Edit", in: screen.window)
            let editor = try await textField(in: screen.window)
            XCTAssertEqual(editor.string, "keep")
            let early = await settles(turns: 200) { asks.hasUnsavedComment(askID: askID) }
            XCTAssertFalse(early, "the saved words")
            type("keep it", into: editor)
            let changed = await settles { asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(changed)
            type("keep ", into: editor)
            let back = await settles { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(back, "the saved words again")
            screen.close()
        }
    }

    /// A click outside closes the margin composer without **Cancel**: the words come back with the next selection.
    func testAMarginCommentClosedByAClickOutsideStillCounts() async throws {
        for field in Self.fields where ["document margin", "chapter margin"].contains(field.name) {
            let (screen, editor) = try await open(field)
            type(words, into: editor)
            let typed = await settles { asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(typed, field.name)
            await turns(screen)
            PopoverWindows.clickOutside()
            await turns(screen)
            XCTAssertNil(PopoverWindows.last, "\(field.name): closed")
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "\(field.name): closed with the words in it")

            let again = try await openComposer(on: "Muting", in: screen, field.name)
            let restored = await settles { again.string == words }
            XCTAssertTrue(restored, "\(field.name): the words are back")
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), field.name)
            screen.close()
            asks.closeDrawer(projectID: projectID)
        }
    }

    /// Paging the drawer to another ask (through its first load, which shows nothing) leaves the words with the ask
    /// they were written on.
    func testAMarginCommentStaysWithItsAsk() async throws {
        let margin = try XCTUnwrap(Self.fields.first { $0.name == "document margin" })
        let other = try XCTUnwrap(asks.openAsks[projectID]?.first { $0.id == otherAskID })
        for throughLoading in [false, true] {
            asks.openDrawer(askID: askID, projectID: projectID)
            let (screen, editor) = try await open(margin)
            let ask = try XCTUnwrap(screen.model?.ask)
            type(words, into: editor)
            let typed = await settles { asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(typed)
            PopoverWindows.clickOutside()
            await turns(screen)

            if throughLoading { screen.show(Color.clear) }
            screen.show(OwnerAskReviewBody(asks: asks, ask: other, editable: true))
            let rendered = await settles { asks.reviewDocuments.rendered[otherAskID] != nil }
            XCTAssertTrue(rendered)
            await turns(screen)
            XCTAssertFalse(asks.hasUnsavedComment(askID: otherAskID), "the other ask has no words")
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "hidden, and still unsaved")
            let otherEditor = try await openComposer(on: "Intro text", in: screen, "the other ask")
            XCTAssertEqual(otherEditor.string, "")
            type("Other words", into: otherEditor)
            let both = await settles { asks.hasUnsavedComment(askID: otherAskID) }
            XCTAssertTrue(both)
            PopoverWindows.clickOutside()

            screen.show(OwnerAskReviewBody(asks: asks, ask: ask, editable: true))
            await turns(screen)
            let again = try await openComposer(on: "Muting", in: screen, "back")
            let restored = await settles { again.string == words }
            XCTAssertTrue(restored)

            asks.closeDrawer(projectID: projectID)
            XCTAssertFalse(asks.hasUnsavedComment(askID: askID), "the drawer closed")
            XCTAssertFalse(asks.hasUnsavedComment(askID: otherAskID), "the drawer closed")
            screen.close()
        }
    }

    // MARK: - While the mark is written

    /// **Save** closes the editor at once, and the write may wait for the database: until it returns, the comment is
    /// in no mark an answer reads.
    func testASavedCommentCountsUntilItsMarkIsWritten() async throws {
        for field in markFields {
            let (screen, editor) = try await open(field)
            type(words, into: editor)
            let writer = HeldWriter(pool)
            defer { writer.release() }
            try await saveWhileHeld(field, editor, in: screen)
            XCTAssertNotEqual(screen.model?.marks[try key(of: field)]?.body, words, "\(field.name): not written yet")

            writer.release()
            let ended = await settles { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(ended, "\(field.name): written")
            XCTAssertEqual(screen.model?.marks[try key(of: field)]?.body, words, field.name)
            let stored = try await storedBody(key(of: field))
            XCTAssertEqual(stored, words, field.name)
            screen.close()
        }
    }

    /// The screen goes away while the write waits: the comment still counts until the write returns, and no longer.
    func testAScreenClosedDuringTheWriteCountsUntilItEnds() async throws {
        for field in savedFields {
            let (screen, editor) = try await open(field)
            type(words, into: editor)
            let writer = HeldWriter(pool)
            defer { writer.release() }
            try await saveWhileHeld(field, editor, in: screen)
            screen.close()
            let early = await settles(turns: 200) { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertFalse(early, "\(field.name): the write still waits")

            writer.release()
            let ended = await settles { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(ended, field.name)
            let stored = try await storedBody(key(of: field))
            XCTAssertEqual(stored, words, field.name)
        }
    }

    /// The item's editor opened again while its write runs has the words being written, not the stored mark, and keeps
    /// them however the write ends.
    func testAnEditorOpenedAgainDuringTheWriteHasTheWords() async throws {
        for (field, fails) in savedFields.flatMap({ [($0, false), ($0, true)] }) {
            let name = "\(field.name), \(fails ? "fails" : "stored")"
            let (screen, editor) = try await open(field)
            type(words, into: editor)
            if fails { try await refuseMarks() }
            let writer = HeldWriter(pool)
            defer { writer.release() }
            try await saveWhileHeld(field, editor, in: screen)
            screen.show(EmptyView())
            await turns(screen)
            screen.show(try field.view(self, try XCTUnwrap(screen.model)))
            if case .buttons(let titles) = field.opens, let last = titles.last {
                await turns(screen)
                try press(last, in: screen.window)
            }
            // The dispute card's own field shows them and waits, disabled.
            let again: NSTextView? = await find(in: screen.window) { !$0.isFieldEditor && $0.string == self.words }
            XCTAssertNotNil(again, name)

            writer.release()
            let ended = await settles { !asks.markWrites.isWriting(askID: askID) }
            XCTAssertTrue(ended, name)
            await turns(screen)
            XCTAssertEqual(asks.hasUnsavedComment(askID: askID), fails, name)
            if fails {
                try await allowMarks()
                screen.model?.discardFailedComment(try key(of: field))
            }
            let stored = try await storedBody(key(of: field))
            XCTAssertEqual(stored, fails ? field.mark.map { _ in "" } : words, name)
            screen.close()
        }
    }

    /// The drawer itself lists a failed comment above its buttons, also where no card of the item could show it: a
    /// finding from a discussion once the result is gone, a dispute marked **Author is right**.
    func testTheDrawerListsAFailedCommentInEveryState() async throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "UnsavedCommentReportTests-drawer-\(UUID().uuidString)"))
        let bench = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        defer { bench.asks.stop() }
        asks = bench.asks
        let id = askID
        try await pool.write { d in
            try d.execute(sql: "UPDATE owner_asks SET doc_type = 'spec' WHERE id = ?", arguments: [id])
            try d.execute(sql: """
                INSERT INTO spec_review_thread_findings (ask_id, item_key, thread, finding, created_at)
                VALUES (?, 'th:1', 'ch:0', '{"key":"th:1","headline":"Name the zone","chapter":"ch:0"}', '2026-12-25T10:00:00Z')
                """, arguments: [id])
        }
        await asks.load(projectID: projectID)
        let states: [(String, String, String?)] = [
            ("th:1", "failed", "UPDATE spec_reviews SET status = 'failed', loop = '', result = '', ledger = '' WHERE ask_id = ?"),
            ("bs:2", "marked", nil)
        ]
        for (key, name, change) in states.reversed() {
            let model = try await makeModel()
            if key == "bs:2" { _ = await model.pick(key, reviewerRight: false).value }
            try await refuseMarks()
            _ = await model.saveComment(key, body: words).value
            try await allowMarks()
            if let change { try await pool.write { d in try d.execute(sql: change, arguments: [id]) } }
            let screen = host(OwnerAskDrawer(vm: bench, ask: model.ask), model: model)
            let field: NSTextView? = await find(in: screen.window) { $0.isEditable && $0.string == self.words }
            XCTAssertNotNil(field, name)
            model.discardFailedComment(key)
            screen.close()
        }
    }

    /// The ask closed (withdrawn, or answered from the phone) under the drawer, or the owner opened it again closed: the
    /// words are still there to copy, nothing offers to save them, and one button takes them off the list.
    func testAClosedAskListsTheWordsWithoutSave() async throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "UnsavedCommentReportTests-closed-\(UUID().uuidString)"))
        let bench = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        defer { bench.asks.stop() }
        asks = bench.asks
        let (id, project) = (askID, projectID)
        try await pool.write { d in
            try d.execute(sql: "UPDATE owner_asks SET doc_type = 'spec' WHERE id = ?", arguments: [id])
        }
        await asks.load(projectID: projectID)
        let model = try await makeModel()
        try await refuseMarks()
        _ = await model.saveComment("da:1", body: words).value
        guard case .invalid = await model.approve() else { return XCTFail("sent") }
        let under = host(OwnerAskDrawer(vm: bench, ask: model.ask), model: model)
        let field: NSTextView? = await find(in: under.window) { $0.isEditable && $0.string == self.words }
        XCTAssertNotNil(field, "open")

        let closed = try await pool.write { d in
            try d.execute(sql: "UPDATE owner_asks SET status = 'withdrawn' WHERE id = ?", arguments: [id])
            return try OwnerAskQueries.ask(d, id: id, projectID: project)
        }
        let drawer = OwnerAskDrawer(vm: bench, ask: try XCTUnwrap(closed))
        under.show(drawer)
        for (screen, name) in [(under, "under the drawer"), (host(drawer, model: model), "opened again")] {
            await turns(screen)
            let editable = first(in: screen.hosting) { (view: NSTextView) in view.isEditable && view.string == words }
            XCTAssertNil(editable, name)
            let shown = labels(in: screen.window)
            XCTAssertTrue(shown.contains(words), "\(name): \(shown)")
            XCTAssertFalse(shown.contains("Save"), name)
        }
        let list = try SpecReviewUnsentComments(writes: asks.markWrites, askID: askID).inspect()
        for text in ["Local db", words, "This ask is closed, so these comments were not sent. Copy them if you need them."] {
            XCTAssertNoThrow(try list.find(text: text), text)
        }
        // The buttons' bar says "Save it again" only where something can be saved.
        func bar(_ ask: OwnerAsk) throws -> InspectableView<ViewType.ClassifiedView> {
            try OwnerAskAnswerBar(asks: asks, ask: ask, showsVerdicts: true, statusLine: "").inspect()
        }
        XCTAssertNoThrow(try bar(model.ask).find(text: OwnerAsksViewModel.commentNotSavedMessage))
        XCTAssertThrowsError(try bar(drawer.ask).find(text: OwnerAsksViewModel.commentNotSavedMessage))
        try press("Remove", in: under.window)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        await turns(under)
        XCTAssertFalse(labels(in: under.window).contains(words))
    }

    /// The write fails while the owner is on another page: the words are in the drawer's list, and the item's card
    /// shows the stored mark. **Cancel** in the list drops them; a save that works stores them.
    func testAFailedWriteListsTheWords() async throws {
        for (field, stores) in savedFields.flatMap({ [($0, false), ($0, true)] }) {
            let name = "\(field.name), \(stores ? "saved again" : "cancelled")"
            let (screen, editor) = try await open(field)
            let model = try XCTUnwrap(screen.model)
            type(words, into: editor)
            try await refuseMarks()
            let writer = HeldWriter(pool)
            defer { writer.release() }
            try await saveWhileHeld(field, editor, in: screen)
            screen.show(EmptyView())
            await turns()
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "\(name): another page")

            writer.release()
            let failed = await settles { model.lastError?.hasPrefix("Could not save the mark") == true }
            XCTAssertTrue(failed, name)
            await turns()
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "\(name): not stored")
            try await allowMarks()
            screen.show(try field.view(self, model))
            await turns(screen)
            let onCard = first(in: screen.hosting) { (view: NSTextView) in view.isEditable && view.string == words }
            XCTAssertNil(onCard, "\(name): the card shows the stored mark")
            screen.show(SpecReviewFailedComments(model: model))
            let again = try await textField(in: screen.window)
            XCTAssertEqual(again.string, words, name)
            try press(stores ? "Save" : "Cancel", in: screen.window)
            let ended = await settles { !asks.hasUnsavedComment(askID: askID) }
            XCTAssertTrue(ended, name)
            XCTAssertNil(model.lastError, name)
            let stored = try await storedBody(key(of: field))
            XCTAssertEqual(stored, stores ? words : field.mark.map { _ in "" }, name)
            let first = first(in: screen.hosting) { (view: NSTextView) in view.isEditable }
            XCTAssertNil(first, "\(name): the list is gone")
            screen.close()
        }
    }

    private func refuseMarks() async throws {
        try await pool.write { d in
            for event in ["INSERT", "UPDATE"] {
                try d.execute(sql: """
                    CREATE TRIGGER refuse_mark_\(event) BEFORE \(event) ON spec_review_marks
                    BEGIN SELECT RAISE(ABORT, 'refused'); END
                    """)
            }
        }
    }

    private func allowMarks() async throws {
        try await pool.write { d in
            for event in ["INSERT", "UPDATE"] { try d.execute(sql: "DROP TRIGGER refuse_mark_\(event)") }
        }
    }

    /// The four fields whose **Save** writes a mark.
    private var savedFields: [Field] { Self.fields.filter { ["picked side", "finding", "dispute", "confirmed fix"].contains($0.name) } }

    /// The two editors that close before their mark is written.
    private var markFields: [Field] { Self.fields.filter { $0.name == "picked side" || $0.name == "finding" } }

    private func key(of field: Field) throws -> String {
        try XCTUnwrap(["picked side": "bs:2", "finding": "da:1", "dispute": "bs:2", "confirmed fix": "ag:1"][field.name])
    }

    /// Saves while the writer is held: the comment keeps counting with no gap, whether the editor closes at once
    /// (`markFields`) or stays until the write returns.
    private func saveWhileHeld(_ field: Field, _ editor: NSTextView, in screen: Screen) async throws {
        let typed = await settles { asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(typed, "\(field.name): typed")
        try press(try XCTUnwrap(field.saves), in: screen.window)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "\(field.name): just pressed")
        guard markFields.contains(where: { $0.name == field.name }) else { return }
        var gaps = 0
        let closed = await settles {
            screen.hosting.layoutSubtreeIfNeeded()
            if !asks.hasUnsavedComment(askID: askID) { gaps += 1 }
            return first(in: screen.hosting) { (view: NSTextView) in view.isEditable } == nil
        }
        XCTAssertTrue(closed, "\(field.name): the editor closes at once")
        let early = await settles(turns: 200) { !asks.hasUnsavedComment(askID: askID) }
        XCTAssertFalse(early, "\(field.name): the write waits")
        XCTAssertEqual(gaps, 0, "\(field.name): no gap at the handover")
    }

    private func storedBody(_ key: String) async throws -> String? {
        let id = askID
        return try await pool.read { d in
            try String.fetchOne(d, sql: "SELECT body FROM spec_review_marks WHERE ask_id = ? AND item_key = ?", arguments: [id, key])
        }
    }

    /// Holds the pool's writer until `release()`; a second release does nothing more.
    private final class HeldWriter {
        private let gate = DispatchSemaphore(value: 0)

        init(_ pool: DatabasePool) {
            pool.asyncWriteWithoutTransaction { [gate] _ in gate.wait() }
        }

        func release() { gate.signal() }
    }

    // MARK: - Discussions

    /// **Hide** and another page take the composer away, and its words stay in the screen's model.
    func testAHiddenDiscussionTextStillCounts() async throws {
        weak var released: SpecReviewModel?
        do {
            let model = try await makeModel()
            released = model
            try await hideAndClearADiscussion(of: model)
            model.setThreadDraft(SpecReviewThreadKey.documentKey, words)
            XCTAssertTrue(asks.hasUnsavedComment(askID: askID))
        }
        // The drawer let its model go: nothing can send those words.
        let isReleased = await settles { released == nil }
        XCTAssertTrue(isReleased, "tracking keeps no screen alive")
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
    }

    private func hideAndClearADiscussion(of model: SpecReviewModel) async throws {
        let key = SpecReviewThreadKey.documentKey
        let screen = host(DiscussionHost(model: model, key: key), model: model)
        defer { screen.close() }
        try press("Discuss", in: screen.window)
        type(words, into: try await textField(in: screen.window))
        try press("Hide", in: screen.window)
        let folded = await settles { first(in: screen.hosting) { (view: NSTextView) in view.isEditable } == nil }
        XCTAssertTrue(folded, "the composer is gone")
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "hidden")
        screen.show(Text("Another page"))
        await turns()
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "on another page")

        // Shown again it has the words; clearing them there ends it.
        screen.show(DiscussionHost(model: model, key: key))
        try press("Discuss", in: screen.window)
        let editor = try await textField(in: screen.window)
        let restored = await settles { editor.string == words }
        XCTAssertTrue(restored)
        type(" \n", into: editor)
        let blank = await settles { !asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(blank)
    }

    /// **Stop** on a message that still waits for its turn puts it back into the composer: unsent again.
    func testAMessageStopPutsBackCounts() async throws {
        let key = SpecReviewThreadKey.documentKey
        XCTAssertTrue(gate.tryAcquire(UUID()), "another chat holds the only slot")
        let model = try await makeModel()
        let threads = try XCTUnwrap(model.threads)
        threads.open(key)
        let ready = await settles { model.threadEngine(key) != nil && model.threadStates[key]?.preparing == nil }
        XCTAssertTrue(ready)
        model.setThreadDraft(key, words)
        XCTAssertTrue(threads.send(key, words))
        model.setThreadDraft(key, "")
        let queued = await settles { model.threadEngine(key)?.isQueued == true }
        XCTAssertTrue(queued)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "it waits for a slot, not sent yet")
        threads.stop(key)
        XCTAssertEqual(model.threadDrafts[key], words)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID))
    }

    /// Words that came back to a hidden discussion, or still wait behind its reply, are in its chat, not in the field.
    func testADiscussionsWordsInItsChatCount() async throws {
        let key = SpecReviewThreadKey.documentKey
        XCTAssertTrue(gate.tryAcquire(UUID()), "another chat holds the only slot")
        let model = try await makeModel()
        let threads = try XCTUnwrap(model.threads)
        threads.open(key)
        let ready = await settles { model.threadEngine(key) != nil && model.threadStates[key]?.preparing == nil }
        XCTAssertTrue(ready)
        let chat = try XCTUnwrap(model.threadEngine(key))
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        chat.draft = words
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "a failed reply gave them back")
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), model.threadTitle(key))
        chat.draft = " \n"
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID), "blank")

        XCTAssertTrue(threads.send(key, "one"))
        XCTAssertTrue(chat.isQueued)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "it waits for a slot")
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), model.threadTitle(key))
        XCTAssertTrue(threads.send(key, "two"))
        XCTAssertEqual(chat.waiting.count, 1)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "it waits behind the first")
        chat.stop()
    }

    /// The drawer closed with a hidden discussion and opened again: its screen never opened that discussion, but the
    /// words in its chat still hold the answer back. Asking makes no chat.
    func testAHiddenDiscussionsWordsCountForTheNextDrawer() async throws {
        let key = SpecReviewThreadKey.documentKey
        let chat = try await chatOfAClosedDrawer(key)
        let model = try await makeModel()
        XCTAssertNil(model.threadStates[key])
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        chat.draft = words
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID))
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), model.threadTitle(key))
        XCTAssertNil(model.threadStates[key])
        XCTAssertEqual(chats.count, 1)
    }

    private func chatOfAClosedDrawer(_ key: String) async throws -> EmbeddedChatEngine {
        let closed = try await makeModel()
        closed.openThread(key)
        let ready = await settles { closed.threadEngine(key) != nil && closed.threadStates[key]?.preparing == nil }
        XCTAssertTrue(ready)
        closed.hideThread(key)
        return try XCTUnwrap(closed.threadEngine(key))
    }

    /// The owner has no field to clear the words of a dropped item in: they hold nothing back.
    func testWordsOfADroppedItemDoNotCount() async throws {
        let model = try await makeModel()
        model.setThreadDraft("bs:9", words)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        XCTAssertNil(asks.unsentDiscussionTitle(askID: askID))
        model.setThreadDraft("bs:2", words)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "an item of the author loop")
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), model.threadTitle("bs:2"))
    }

    /// Two windows show one discussion: typing in one changes the other's field, and the field typed in keeps its
    /// cursor.
    func testASecondWindowsFieldFollowsTheTyping() async throws {
        let key = SpecReviewThreadKey.documentKey
        let threads = SpecReviewThreadCenter(
            dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner(stdout: Data("1".utf8))),
            delivery: SessionLineDelivery(terminalCenter: nil), pollInterval: .seconds(3600))
        defer { threads.stop() }
        var fields: [NSTextView] = []
        var screens: [Screen] = []
        defer { screens.forEach { $0.close() } }
        for _ in 0..<2 {
            let model = try await makeModel(threads: threads)
            let screen = host(DiscussionHost(model: model, key: key), model: model)
            screens.append(screen)
            try press("Discuss", in: screen.window)
            fields.append(try await textField(in: screen.window))
        }
        type(words, into: fields[0])
        let followed = await settles { fields[1].string == words }
        XCTAssertTrue(followed)
        fields[0].setSelectedRange(NSRange(location: 3, length: 0))
        fields[0].insertText("!", replacementRange: fields[0].selectedRange())
        let again = await settles { fields[1].string == "Say! why a day" }
        XCTAssertTrue(again)
        XCTAssertEqual(fields[0].string, "Say! why a day")
        XCTAssertEqual(fields[0].selectedRange(), NSRange(location: 4, length: 0))
        type("", into: fields[1])
        let cleared = await settles { fields[0].string.isEmpty }
        XCTAssertTrue(cleared, "sent or erased there")
    }

    /// The Mac says which hidden discussion stopped an answer, by the discussion's own title.
    func testAnUnsentDiscussionIsNamed() async throws {
        let model = try await makeModel()
        XCTAssertNil(asks.unsentDiscussionTitle(askID: askID))
        model.setThreadDraft("da:1", words)
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), "Local db")
        model.setThreadDraft("ag:1", words)
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), "Mute lasts a day", "the key that sorts first")
        XCTAssertNil(asks.unsentDiscussionTitle(askID: otherAskID))

        let field = UUID()
        asks.reportUnsavedComment(askID: otherAskID, field: field, holdsText: true)
        XCTAssertNotNil(asks.unsentDiscussionTitle(askID: askID), "another ask's field")
        asks.reportUnsavedComment(askID: askID, field: field, holdsText: true)
        XCTAssertNil(asks.unsentDiscussionTitle(askID: askID), "a comment field holds text too")
        asks.reportUnsavedComment(askID: askID, field: field, holdsText: false)

        model.setThreadDraft("ag:1", "")
        XCTAssertEqual(asks.unsentDiscussionTitle(askID: askID), "Local db")
        model.setThreadDraft("da:1", " \n")
        XCTAssertNil(asks.unsentDiscussionTitle(askID: askID), "blank")
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
    }

    // MARK: - The report

    func testTwoFieldsOfOneAskReportSeparately() async throws {
        let model = try await makeModel()
        let texts = Texts(first: words, second: words)
        let screen = host(TwoFields(texts: texts, askID: askID, asks: asks), model: model)
        let both = await settles { asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(both)
        texts.first = ""
        await turns(screen)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID), "the second field still holds text")
        texts.second = ""
        let none = await settles { !asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(none)
    }

    func testAFieldThatMovesToAnotherAskReportsTheNewOne() async throws {
        let model = try await makeModel()
        let screen = host(OneField(text: words, askID: askID, asks: asks), model: model)
        let first = await settles { asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(first)
        screen.show(OneField(text: words, askID: otherAskID, asks: asks))
        let moved = await settles { asks.hasUnsavedComment(askID: otherAskID) }
        XCTAssertTrue(moved)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID), "the ask it left")
        screen.show(EmptyView())
        let gone = await settles { !asks.hasUnsavedComment(askID: otherAskID) }
        XCTAssertTrue(gone)
    }

    func testAnotherAsksTextDoesNotCount() async throws {
        let model = try await makeModel()
        asks.reportUnsavedComment(askID: otherAskID, field: UUID(), holdsText: true)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID))
        XCTAssertTrue(asks.hasUnsavedComment(askID: otherAskID))
        model.setThreadDraft("da:1", words)
        XCTAssertTrue(asks.hasUnsavedComment(askID: askID))
        let bystander = otherAskID + 1
        XCTAssertFalse(asks.hasUnsavedComment(askID: bystander))
    }

    // MARK: - Fixture

    /// A finished loop: `ag:1` fixed, `bs:2` disputed; `da:1` a finding the loop never carried.
    private func insertReview() throws {
        let result = """
        {"summary":"s","chapters":[{"key":"ch:0","heading":"Title","start":0,"end":19},
        {"key":"ch:1","heading":"Behaviour","start":19,"end":\(snapshot.utf8.count)}],
        "agreements":[{"key":"ag:1","text":"Mute lasts a day","status":"as_agreed","chapter":"ch:1"}],
        "decided_alone":[{"key":"da:1","text":"Local db","chapter":"ch:0"}]}
        """
        let ledger = """
        [{"key":"ag:1","kind":"agreement","text":"Mute lasts a day","note":"","round":1,
          "reply":{"key":"ag:1","reply":"fixed","note":"now a day"},"verdict":"resolved","verdict_note":"ok","settled":2},
         {"key":"bs:2","kind":"blind_spot","text":"No undo","note":"","round":1,
          "reply":{"key":"bs:2","reply":"disagree","note":"out of scope"},"verdict":"disputed","verdict_note":"still needed","settled":2}]
        """
        let id = askID
        try pool.write { d in
            try d.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, result, queued_at, loop, round, ledger, loop_end)
                VALUES (?, 'done', ?, '2026-12-25T10:00:00Z', 'owner', 3, ?, 'settled')
                """, arguments: [id, result, ledger])
        }
    }

    /// A drawer's model on the ask, with the app's embedded chats.
    private func makeModel(threads: SpecReviewThreadCenter? = nil) async throws -> SpecReviewModel {
        let ask = try XCTUnwrap(asks.openAsks[projectID]?.first { $0.id == askID })
        let runner = FakeCLIRunner(stdout: Data("data".utf8))
        let model = SpecReviewModel(ask: ask, dbPool: pool, cli: WorkbenchCLI(runner: runner), asks: asks, chats: chats,
                                    chatWrites: .fake(pool), threadCenter: threads) { _ in try await parkUntilTaskCancelled() }
        model.configuredProvider = { .claude }
        await model.load()
        return model
    }

    /// A chapter's text with its place in the full render, as the chapter page passes it.
    private struct ChapterHost: View {
        let asks: OwnerAsksViewModel
        let model: SpecReviewModel

        var body: some View {
            if let chapter = model.chapters.last {
                SpecReviewChapterDocument(
                    asks: asks, ask: model.ask, chapter: chapter,
                    range: asks.reviewDocuments.chapterRanges(model.row?.result?.chapters ?? [], askID: model.ask.id)?[chapter.key]
                )
            }
        }
    }

    private struct DiscussionHost: View {
        let model: SpecReviewModel
        let key: String

        var body: some View {
            SpecReviewPartDiscussHeader(key: key, placeholder: "Ask", help: "Ask") { Text("The document") }
                .environment(\.specReviewThreads, model.threads)
        }
    }

    @Observable
    @MainActor
    final class Texts {
        var first: String
        var second: String

        init(first: String, second: String) {
            self.first = first
            self.second = second
        }
    }

    private struct TwoFields: View {
        let texts: Texts
        let askID: Int64
        let asks: OwnerAsksViewModel

        var body: some View {
            VStack {
                Text(texts.first).reportsUnsavedComment(texts.first, askID: askID, to: asks)
                Text(texts.second).reportsUnsavedComment(texts.second, askID: askID, to: asks)
            }
        }
    }

    private struct OneField: View {
        let text: String
        let askID: Int64
        let asks: OwnerAsksViewModel

        var body: some View {
            Text(text).reportsUnsavedComment(text, askID: askID, to: asks)
        }
    }

    // MARK: - Harness

    /// A hosted view and the model its drawer would hold.
    @MainActor
    private final class Screen {
        let window: NSWindow
        let hosting: NSHostingView<AnyView>
        private(set) var model: SpecReviewModel?

        init(window: NSWindow, hosting: NSHostingView<AnyView>, model: SpecReviewModel) {
            self.window = window
            self.hosting = hosting
            self.model = model
        }

        func show(_ view: some View) {
            hosting.rootView = AnyView(view)
            hosting.layoutSubtreeIfNeeded()
        }

        func close() {
            PopoverWindows.closeAll()
            show(EmptyView())
            window.contentView = nil
            window.close()
            model = nil
        }
    }

    private func host(_ view: some View, model: SpecReviewModel) -> Screen {
        let hosting = NSHostingView(rootView: AnyView(view))
        hosting.frame = NSRect(x: 0, y: 0, width: 640, height: 600)
        let window = UnorderedWindow(contentRect: hosting.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = hosting
        windows.append(window)
        hosting.layoutSubtreeIfNeeded()
        return Screen(window: window, hosting: hosting, model: model)
    }

    /// The field's view on a new screen, its text field open and empty.
    private func open(_ field: Field) async throws -> (Screen, NSTextView) {
        let id = askID
        try await pool.write { d in try d.execute(sql: "DELETE FROM spec_review_marks WHERE ask_id = ?", arguments: [id]) }
        let model = try await makeModel()
        if let mark = field.mark { await model.mark(mark, .comment) }
        let screen = host(try field.view(self, model), model: model)
        XCTAssertFalse(asks.hasUnsavedComment(askID: askID), "\(field.name): nothing typed yet")
        switch field.opens {
        case .buttons(let titles):
            for title in titles { try press(title, in: screen.window) }
            return (screen, try await textField(in: screen.window))
        case .passage(let unfolds):
            let rendered = await settles { asks.reviewDocuments.rendered[askID] != nil }
            XCTAssertTrue(rendered, field.name)
            if unfolds { try press(try XCTUnwrap(sectionTitle(model)), in: screen.window) }
            return (screen, try await openComposer(on: "twenty-four hours", in: screen, field.name))
        }
    }

    /// Selects `passage` in the shown document and presses **Comment** beside it.
    private func openComposer(on passage: String, in screen: Screen, _ name: String) async throws -> NSTextView {
        let document: NSTextView? = await find(in: screen.window) { !$0.string.isEmpty && !$0.isEditable }
        let text = try XCTUnwrap(document, name)
        text.setSelectedRange((text.string as NSString).range(of: passage))
        await turns(screen)
        try press("Comment", in: screen.window)
        let shown = await settles { screen.hosting.layoutSubtreeIfNeeded(); return PopoverWindows.last != nil }
        XCTAssertTrue(shown, "\(name): the composer's popover")
        return try await textField(in: try XCTUnwrap(PopoverWindows.last))
    }

    private func sectionTitle(_ model: SpecReviewModel) -> String? {
        guard let chapter = model.chapters.last,
              let range = asks.reviewDocuments.chapterRanges(model.row?.result?.chapters ?? [], askID: askID)?[chapter.key] else { return nil }
        return SpecReviewChapterText.folded(
            wordCount: asks.reviewDocuments.chapterContent(askID: askID, chapter: chapter, range: range).words
        )
    }

    private func assertTyping(in editor: NSTextView, _ name: String) async throws {
        type(words, into: editor)
        let typed = await settles { asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(typed, "\(name): typed")
        type("  \n ", into: editor)
        let blank = await settles { !asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(blank, "\(name): only spaces")
        type(words, into: editor)
        let again = await settles { asks.hasUnsavedComment(askID: askID) }
        XCTAssertTrue(again, "\(name): words again")
    }

    /// Replaces the field's text, as typing over a selection does.
    private func type(_ text: String, into editor: NSTextView) {
        XCTAssertEqual(editor.window?.makeFirstResponder(editor), true)
        editor.insertText(text, replacementRange: NSRange(location: 0, length: editor.string.utf16.count))
    }

    /// A few main-actor turns with the view laid out between them.
    private func turns(_ screen: Screen? = nil) async {
        for _ in 0..<50 {
            screen?.hosting.layoutSubtreeIfNeeded()
            await Task.yield()
        }
    }

    private func textField(in window: NSWindow) async throws -> NSTextView {
        let field: NSTextView? = await find(in: window) { $0.isEditable && !$0.isFieldEditor }
        return try XCTUnwrap(field, "the text field")
    }

    private func find<V: NSView>(in window: NSWindow, where matches: (V) -> Bool) async -> V? {
        var found: V?
        _ = await settles {
            window.contentView?.layoutSubtreeIfNeeded()
            found = window.contentView.flatMap { first(in: $0, where: matches) }
            return found != nil
        }
        return found
    }

    private func first<V: NSView>(in view: NSView, where matches: (V) -> Bool) -> V? {
        if let found = view as? V, matches(found) { return found }
        for child in view.subviews {
            if let found = first(in: child, where: matches) { return found }
        }
        return nil
    }

    /// Every label and text of the window, through accessibility.
    private func labels(in window: NSWindow) -> [String] {
        func collect(_ element: AnyObject) -> [String] {
            let value: Any? = (element as? any NSAccessibilityProtocol)?.accessibilityValue()
            return [element.accessibilityLabel?(), value as? String].compactMap(\.self)
                + (element.accessibilityChildren?() ?? []).flatMap { collect($0 as AnyObject) }
        }
        window.contentView?.layoutSubtreeIfNeeded()
        assistiveClient(true)
        defer { assistiveClient(false) }
        return window.contentView.map(collect) ?? []
    }

    private func assistiveClient(_ isOn: Bool) {
        (NSApplication.shared as AnyObject).accessibilitySetValue?(
            isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
    }

    /// Presses the hosted button itself, through accessibility (as `ComposedTextSubmitTests`); the first of that
    /// title.
    private func press(_ label: String, in window: NSWindow) throws {
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == label { return element }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        assistiveClient(true)
        defer { assistiveClient(false) }
        let content = try XCTUnwrap(window.contentView)
        content.layoutSubtreeIfNeeded()
        let button = try XCTUnwrap(find(content), "the button \(label)")
        XCTAssertEqual(button.accessibilityPerformPress?(), true, label)
        content.layoutSubtreeIfNeeded()
    }
}

/// Never on screen, and says it is: SwiftUI presents no popover from a window that is not visible.
private final class UnorderedWindow: NSWindow {
    override var isVisible: Bool { true }
}

/// AppKit shows no popover over a window that is not on screen. While installed, a shown popover's real content goes
/// into a window of its own instead, never ordered in.
@MainActor
private enum PopoverWindows {
    private static var shown: [(popover: NSPopover, window: NSWindow)] = []
    private static var original: IMP?
    private static let selector = #selector(NSPopover.show(relativeTo:of:preferredEdge:))

    static var last: NSWindow? { shown.last?.window }

    static func install() {
        guard original == nil, let method = class_getInstanceMethod(NSPopover.self, selector) else { return }
        let show: @convention(block) (NSPopover, NSRect, NSView, NSRectEdge) -> Void = { popover, _, _, _ in
            MainActor.assumeIsolated { host(popover) }
        }
        original = method_setImplementation(method, imp_implementationWithBlock(show))
    }

    static func uninstall() {
        closeAll()
        guard let original, let method = class_getInstanceMethod(NSPopover.self, selector) else { return }
        method_setImplementation(method, original)
        self.original = nil
    }

    /// What AppKit does for a click outside a transient popover: it closes, and its delegate (SwiftUI) hears of it.
    static func clickOutside() {
        guard let entry = shown.popLast() else { return }
        entry.window.contentView = nil
        entry.window.close()
        entry.popover.delegate?.popoverDidClose?(Notification(name: NSPopover.didCloseNotification, object: entry.popover))
    }

    static func closeAll() {
        for entry in shown {
            entry.window.contentView = nil
            entry.window.close()
        }
        shown = []
    }

    private static func host(_ popover: NSPopover) {
        guard !shown.contains(where: { $0.popover === popover }), let content = popover.contentViewController?.view else { return }
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 300), styleMask: [.titled], backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = content
        shown.append((popover, window))
    }
}
