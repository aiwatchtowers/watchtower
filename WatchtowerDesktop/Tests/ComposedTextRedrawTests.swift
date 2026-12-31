import AppKit
import ChatUI
import GRDB
import SwiftUI
import WatchtowerChatText
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// Text macOS is still composing (dictation, an input method) in the editors
/// whose binding does not hold it: a redraw from elsewhere keeps the phrase, a
/// text from outside replaces it, a submit takes it along. Quick Capture's own are in `QuickCaptureViewModelTests`.
@MainActor
final class ComposedTextRedrawTests: XCTestCase {
    private final class Box {
        var text = "Note "
    }

    private typealias Editor = @MainActor (Binding<String>) -> AnyView

    private static let comment: Editor = { AnyView(CommentTextEditor(text: $0)) }
    private static let target: Editor = { text in
        AnyView(ComposerTextInput(text: text, onCreate: {}, onBrainstorm: {}))
    }

    func testARedrawKeepsAPhraseComposedInAComment() throws { try checkARedrawKeepsThePhrase(Self.comment) }
    func testARedrawKeepsAPhraseComposedInANewTarget() throws { try checkARedrawKeepsThePhrase(Self.target) }
    func testTextFromOutsideReplacesAPhraseComposedInAComment() throws { try checkOutsideTextWins(Self.comment) }
    func testTextFromOutsideReplacesAPhraseComposedInANewTarget() throws { try checkOutsideTextWins(Self.target) }

    /// One field serves the next ask or target: equal texts (two empty notes) do not carry the phrase over.
    func testAPhraseDoesNotMoveToAnotherDraft() throws {
        final class Drafts {
            var texts = ["a": "", "b": ""]
            var shown = "a"
        }
        let drafts = Drafts()
        let (window, draw) = host(Box()) { _ in
            let key = drafts.shown
            return AnyView(CommentTextEditor(
                text: Binding(get: { drafts.texts[key] ?? "" }, set: { drafts.texts[key] = $0 }), draftKey: key
            ))
        }
        defer { window.close() }
        let view = try composing("milk", in: window)
        draw()
        XCTAssertTrue(view.hasMarkedText(), "the same draft redrawn")
        drafts.shown = "b"
        draw()
        XCTAssertFalse(view.hasMarkedText())
        XCTAssertTrue(window.firstResponder === view, "the field keeps the keyboard")
        view.unmarkText()
        XCTAssertEqual(view.string, "")
        XCTAssertEqual(drafts.texts, ["a": "", "b": ""])
    }

    /// Cancel clears the draft and closes the field in one update: the
    /// phrase, and the draft with it, do not come back.
    func testAFieldClosedWithItsDraftClearedDoesNotBringItBack() throws {
        let box = Box()
        box.text = "Note"
        var isOpen = true
        let (window, draw) = host(box) { text in
            isOpen ? AnyView(CommentTextEditor(text: text)) : AnyView(Text("Closed"))
        }
        defer { window.close() }
        let view = try composing(" milk", in: window) { $0.string == "Note" }
        box.text = ""
        isOpen = false
        draw()
        XCTAssertNil(view.window)
        XCTAssertEqual(box.text, "")
    }

    /// The field measures itself on the turn after it is made, which must not
    /// end a phrase begun by then without the binding hearing of it.
    /// `async` matters: only then is the measuring still to come when the phrase begins.
    func testMeasuringANewFieldKeepsAPhraseComposedInIt() async throws {
        let box = Box()
        let (window, _) = host(box, Self.comment)
        defer { window.close() }
        let view = try composing("milk", in: window)
        await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
        XCTAssertTrue(view.hasMarkedText())
        ComposedText.commit()
        XCTAssertEqual(box.text, "Note milk")
    }

    func testReplyTakesThePhraseStillComposed() throws {
        var sent: [String] = []
        let thread = CommentThreadContent(id: 1, quote: "", statusNote: nil, entries: [])
        func onReply(_ text: String) -> Bool {
            sent.append(text)
            return true
        }
        let (window, _) = host(Box()) { _ in
            AnyView(CommentThreadView(thread: thread, onReply: onReply))
        }
        defer { window.close() }
        let view = try composing("Note ", in: window)
        view.insertText("Note ", replacementRange: NSRange(location: NSNotFound, length: 0))
        _ = try composing("milk", in: window)
        try press("Reply", in: window)
        XCTAssertEqual(sent, ["Note milk"])
        XCTAssertEqual(view.string, "")
        XCTAssertFalse(view.hasMarkedText())
    }

    /// Every press of the Inbox setup that reads its words takes the phrase.
    func testTheInboxSetupTakesThePhraseStillComposed() async throws {
        let whole = "less of milk"
        for button in ["Set Up Inbox", "Just show what waits for me", "Save My Guesses"] {
            let sample = try await InboxSetupSample.on(button == "Save My Guesses" ? .failed : .words)
            sample.model.words = "less of"
            if button == "Save My Guesses" {
                // An edit keeps the failure, and with it the button.
                XCTAssertTrue(sample.model.canSaveGuesses)
            }
            let (window, _) = host(Box(), height: 700) { _ in AnyView(InboxSetupView(model: sample.model, place: .first)) }
            defer { window.close() }
            _ = try composing(" milk", in: window)
            XCTAssertEqual(sample.model.words, "less of", "the model does not have the phrase yet")
            try press(button, in: window)
            XCTAssertEqual(sample.model.words, whole, button)
            switch button {
            case "Set Up Inbox": await untilObserved { sample.model.screen == .check }
                XCTAssertEqual(sample.draft.words, [whole])
            case "Save My Guesses":
                XCTAssertEqual(sample.model.screen, .check)
                XCTAssertNil(sample.model.wordsChangedLine, "the list is of the whole words")
            default: await untilObserved { sample.model.state == "skipped" }
                XCTAssertEqual(sample.tower.saves.map(\.words), [whole])
            }
        }
    }

    /// In Tune ‹ and ✕ take it too; ‹ goes back to a list made of other words.
    func testLeavingTheSetupInTuneTakesThePhraseStillComposed() async throws {
        for (label, isBack) in [("Back", true), ("Close", false)] {
            let sample = try await InboxSetupSample.on(.check)
            sample.model.editWords()
            sample.model.words = "less of"
            var closes = 0
            let (window, _) = host(Box(), height: 700) { _ in
                AnyView(InboxTuneSetupPane(model: sample.model, onBack: {}, onClose: { closes += 1 }, onSaved: {}))
            }
            defer { window.close() }
            _ = try composing(" milk", in: window)
            try press(label, in: window)
            XCTAssertEqual(sample.model.words, "less of milk", label)
            XCTAssertEqual(sample.model.screen, isBack ? .check : .words)
            XCTAssertEqual(closes, isBack ? 0 : 1)
            if isBack { XCTAssertNotNil(sample.model.wordsChangedLine) }
        }
    }

    /// Another tab, or Open in the approvals line, takes the field away.
    func testLeavingTheInboxSetupKeepsThePhraseStillComposed() async throws {
        let sample = try await InboxSetupSample.on(.words)
        sample.model.words = "less of"
        var isOpen = true
        let (window, draw) = host(Box(), height: 700) { _ in
            isOpen ? AnyView(InboxSetupView(model: sample.model, place: .first)) : AnyView(Text("Another tab"))
        }
        defer { window.close() }
        _ = try composing(" milk", in: window)
        isOpen = false
        draw()
        XCTAssertEqual(sample.model.words, "less of milk")
    }

    /// ⌘Return is the sheet's own shortcut (Brainstorm): the editor never sees
    /// the key, and the target is created with the phrase.
    func testCommandReturnCreatesATargetWithThePhraseStillComposed() async throws {
        try await checkTheSheetTakesThePhrase(.brainstorm) { window in
            let event = try XCTUnwrap(NSEvent.keyEvent(
                with: .keyDown, location: .zero, modifierFlags: .command, timestamp: 0, windowNumber: window.windowNumber,
                context: nil, characters: "\r", charactersIgnoringModifiers: "\r", isARepeat: false, keyCode: 36
            ))
            XCTAssertTrue(window.performKeyEquivalent(with: event))
        }
    }

    /// The sheet's buttons take the phrase too, each by its own way.
    func testCreateButtonTakesThePhraseStillComposed() async throws {
        try await checkTheSheetTakesThePhrase(.create) { try self.press("Create", in: $0) }
    }

    func testBrainstormButtonTakesThePhraseStillComposed() async throws {
        try await checkTheSheetTakesThePhrase(.brainstorm) { try self.press("Brainstorm", in: $0) }
    }

    /// A phrase composed in the New Target sheet is in the target that
    /// `submit` makes, and the sheet reports the button that made it.
    private func checkTheSheetTakesThePhrase(
        _ action: TargetCreationLanding.Action, _ submit: (NSWindow) throws -> Void
    ) async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        let created = expectation(description: "created")
        var pressed: [TargetCreationLanding.Action] = []
        let (window, _) = host(Box()) { _ in
            AnyView(CreateTargetSheet(prefill: nil, origin: .subTarget) { _, action in
                pressed.append(action)
                created.fulfill()
            }.environment(appState))
        }
        defer { window.close() }
        let view = try composing("Note ", in: window)
        view.insertText("Note ", replacementRange: NSRange(location: NSNotFound, length: 0))
        _ = try composing("milk", in: window)
        try submit(window)
        await fulfillment(of: [created], timeout: 10)
        let titles = try await manager.dbPool.read { try String.fetchAll($0, sql: "SELECT text FROM targets") }
        XCTAssertEqual(titles, ["Note milk"])
        XCTAssertEqual(pressed, [action])
        // Create starts nothing in the target's chat; Brainstorm does.
        XCTAssertEqual(appState.targetBriefCenter.briefs.isEmpty, action == .create)
    }

    /// Brainstorm beside a target's Intent: the phrase is saved with the
    /// Intent and sent with it.
    func testPageBrainstormTakesThePhraseStillComposedInTheIntent() async throws {
        let page = try await intentPage()
        defer { page.close() }
        let (window, target) = (page.window, page.target)
        let view = try composing(" milk", in: window) { $0.string == "Note" }

        try press("Brainstorm", in: window)
        let center = page.appState.targetBriefCenter
        await untilObserved { !center.briefs.isEmpty }

        XCTAssertFalse(view.hasMarkedText())
        XCTAssertEqual(center.briefs.first?.request.text, "Prepare the client demo\n\nNote milk")
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Note milk")
        XCTAssertNil(page.appState.targetPageBrainstorm.error(for: target.id))
    }

    /// macOS switching to dark by itself restyles the page: the phrase stays.
    func testAThemeChangeKeepsThePhraseComposedInTheIntent() async throws {
        let page = try await intentPage()
        defer { page.close() }
        let content = try XCTUnwrap(page.window.contentView)
        page.window.appearance = NSAppearance(named: .aqua)
        XCTAssertTrue(turn(content) { page.theme.shown == .light })
        let view = try composing(" milk", in: page.window) { $0.string == "Note" }
        settle(content)

        page.window.appearance = NSAppearance(named: .darkAqua)
        XCTAssertTrue(turn(content) { page.theme.shown == .dark })
        settle(content)
        XCTAssertEqual(view.string, "Note milk")
        XCTAssertTrue(view.hasMarkedText())
    }

    func testLeavingTheIntentSavesIt() async throws {
        let page = try await intentPage()
        defer { page.close() }
        let view = try composing(" milk", in: page.window) { $0.string == "Note" }
        view.insertText(" milk", replacementRange: NSRange(location: NSNotFound, length: 0))
        settle(try XCTUnwrap(page.window.contentView))
        XCTAssertTrue(page.window.makeFirstResponder(nil))
        await writesRun(page)
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Note milk")
    }

    /// The page goes while its Intent has the keyboard: the words typed are
    /// saved, never the empty text of a page that is gone.
    func testAPageClosedFromTheIntentSavesIt() async throws {
        let page = try await intentPage()
        defer { page.close() }
        try await typeAndLeave(page) { $0.rootView = AnyView(Text("Another page")) }
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Note milk")
        XCTAssertNil(page.viewModel.errorMessage)
    }

    /// Another tab takes the field away with the keyboard still in it.
    func testSwitchingTheTabFromTheIntentSavesIt() async throws {
        let page = try await intentPage()
        defer { page.close() }
        try await typeAndLeave(page) { _ in try self.press("Links", in: page.window) }
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Note milk")
    }

    /// The caret in the Intent is not typing: an Intent changed elsewhere
    /// meanwhile (an agent, an approved proposal) is never written over.
    func testClosingAPageNobodyTypedInKeepsANewerIntent() async throws {
        try await checkANewerIntentStays { _, content in
            content.rootView = AnyView(Text("Another page"))
            self.settle(content)
        }
    }

    func testSwitchingTheTabOfAPageNobodyTypedInKeepsANewerIntent() async throws {
        try await checkANewerIntentStays { page, _ in try self.press("Links", in: page.window) }
    }

    func testLeavingAnIntentNobodyTypedInKeepsANewerOne() async throws {
        try await checkANewerIntentStays { page, _ in XCTAssertTrue(page.window.makeFirstResponder(nil)) }
    }

    /// Brainstorm sends the newer Intent too, not the text the field still shows.
    func testBrainstormOnAPageNobodyTypedInTakesTheNewerIntent() async throws {
        var center: TargetBriefCenter?
        try await checkANewerIntentStays { page, _ in
            center = page.appState.targetBriefCenter
            try self.press("Brainstorm", in: page.window)
            await untilObserved { !page.appState.targetBriefCenter.briefs.isEmpty }
        }
        XCTAssertEqual(center?.briefs.first?.request.text, "Prepare the client demo\n\nNewer")
    }

    /// Another process changed the row, and the open page has not heard.
    func testBrainstormReadsAnIntentThePageHasNotHeardOf() async throws {
        let page = try await intentPage()
        defer { page.close() }
        try await page.manager.dbPool.write { [id = page.target.id] in
            try $0.execute(sql: "UPDATE targets SET intent = 'Newer' WHERE id = ?", arguments: [id])
        }
        let sent = try await textSentByBrainstorm(on: page)
        XCTAssertEqual(sent, "Prepare the client demo\n\nNewer")
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Newer")
    }

    /// The words kept from a failed save are the owner's: a page opened
    /// again shows them, and Brainstorm sends and saves them.
    func testBrainstormSendsTheWordsAFailedSaveKept() async throws {
        let page = try await intentPage(kept: "Kept words")
        defer { page.close() }
        let sent = try await textSentByBrainstorm(on: page)
        XCTAssertEqual(sent, "Prepare the client demo\n\nKept words")
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Kept words")
    }

    private func textSentByBrainstorm(on page: IntentPage) async throws -> String? {
        try press("Brainstorm", in: page.window)
        await untilObserved { !page.appState.targetBriefCenter.briefs.isEmpty }
        return page.appState.targetBriefCenter.briefs.first?.request.text
    }

    private func checkANewerIntentStays(_ leave: (IntentPage, NSHostingView<AnyView>) async throws -> Void) async throws {
        let page = try await intentPage()
        defer { page.close() }
        let content = try XCTUnwrap(page.window.contentView as? NSHostingView<AnyView>)
        let view = try composing("x", in: page.window) { $0.string == "Note" }
        view.setMarkedText("", selectedRange: NSRange(location: 0, length: 0), replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertEqual(view.string, "Note")
        let changed = try await page.manager.dbPool.write { [id = page.target.id] db -> Target? in
            try db.execute(sql: "UPDATE targets SET intent = 'Newer' WHERE id = ?", arguments: [id])
            return try TargetQueries.fetchByID(db, id: id)
        }
        content.rootView = page.draw(try XCTUnwrap(changed))
        settle(content)
        XCTAssertTrue(page.window.firstResponder === view, "the same page, the caret still in it")
        try await leave(page, content)
        await writesRun(page)
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Newer")
    }

    /// A deleted target's page goes the same way, and has nothing to save to.
    func testADeletedTargetsPageSavesNoIntent() async throws {
        let page = try await intentPage()
        defer { page.close() }
        try await typeAndLeave(page) { content in
            _ = try await page.manager.dbPool.write { [id = page.target.id] in
                try $0.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [id])
            }
            let deleted = await page.viewModel.deleteTarget(page.target)
            XCTAssertTrue(deleted)
            content.rootView = AnyView(Text("Another page"))
        }
        XCTAssertNil(page.viewModel.errorMessage)
    }

    /// The words still being dictated as the page goes are saved with the rest.
    func testAPageClosedWhileComposingSavesThePhrase() async throws {
        let page = try await intentPage()
        defer { page.close() }
        try await typeAndLeave(page, composing: true) { $0.rootView = AnyView(Text("Another page")) }
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Note milk")
    }

    func testSwitchingTheTabWhileComposingSavesThePhrase() async throws {
        let page = try await intentPage()
        defer { page.close() }
        try await typeAndLeave(page, composing: true) { _ in try self.press("Links", in: page.window) }
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Note milk")
    }

    /// The page can go while its delete still runs: the save then waits behind it.
    func testAPageLeftWhileItsTargetIsBeingDeletedReportsNothing() async throws {
        let message = try await messageAfterLeavingDuringADelete(filesOK: true)
        XCTAssertNil(message)
    }

    /// The save dropped behind the delete does not take the delete's own warning with it.
    func testTheSaveBehindADeleteKeepsItsFilesWarning() async throws {
        let message = try await messageAfterLeavingDuringADelete(filesOK: false)
        XCTAssertEqual(message, "Deleted the target, but could not remove its stored files: disk busy")
    }

    private func messageAfterLeavingDuringADelete(filesOK: Bool) async throws -> String? {
        let reply = #"{"id":1,"files_ok":\#(filesOK),"files_error":"\#(filesOK ? "" : "disk busy")"}"#
        let runner = FakeCLIRunner(stdout: Data(reply.utf8))
        let page = try await intentPage(runner: runner)
        defer { page.close() }
        let left = AsyncStream<Void>.makeStream()
        runner.onRun = { [pool = page.manager.dbPool, id = page.target.id] _ in
            for await _ in left.stream { break }
            _ = try? await pool.write { try $0.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [id]) }
        }
        let delete = Task { await page.viewModel.deleteTarget(page.target) }
        await runner.untilInvocations(1)
        try await typeAndLeave(page) { content in
            content.rootView = AnyView(Text("Another page"))
            self.settle(content)
            left.continuation.yield()
        }
        let deleted = await delete.value
        XCTAssertTrue(deleted)
        await writesRun(page)
        return page.viewModel.errorMessage
    }

    /// Two saves wait for the database at once. Both land, so what the
    /// field holds is saved: an Intent changed after that is a newer one.
    func testTwoSavesInARowLeaveNothingUnsaved() async throws {
        let page = try await intentPage()
        defer { page.close() }
        let content = try XCTUnwrap(page.window.contentView as? NSHostingView<AnyView>)
        let view = try composing(" milk", in: page.window) { $0.string == "Note" }
        let release = DispatchSemaphore(value: 0)
        let pool = page.manager.dbPool
        let held = expectation(description: "the writer is held")
        let busy = Task.detached {
            try pool.writeWithoutTransaction { _ in
                held.fulfill()
                release.wait()
            }
        }
        await fulfillment(of: [held], timeout: 10)
        for words in [" milk", " and eggs"] {
            XCTAssertTrue(page.window.makeFirstResponder(view))
            view.insertText(words, replacementRange: NSRange(location: NSNotFound, length: 0))
            settle(content)
            XCTAssertTrue(page.window.makeFirstResponder(nil))
            await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
        }
        release.signal()
        try await busy.value
        await writesRun(page)
        let saved = try await page.storedIntent()
        XCTAssertEqual(saved, "Note milk and eggs")
        let changed = try await pool.write { [id = page.target.id] db -> Target? in
            try db.execute(sql: "UPDATE targets SET intent = 'Newer' WHERE id = ?", arguments: [id])
            return try TargetQueries.fetchByID(db, id: id)
        }
        content.rootView = page.draw(try XCTUnwrap(changed))
        settle(content)
        content.rootView = AnyView(Text("Another page"))
        settle(content)
        await writesRun(page)
        let intent = try await page.storedIntent()
        XCTAssertEqual(intent, "Newer")
    }

    /// Types " milk" into the Intent and runs `leave`, which takes the field
    /// off the window. Returns once the writes this started have run.
    private func typeAndLeave(
        _ page: IntentPage, composing isComposing: Bool = false, _ leave: (NSHostingView<AnyView>) async throws -> Void
    ) async throws {
        let content = try XCTUnwrap(page.window.contentView as? NSHostingView<AnyView>)
        let view = try composing(" milk", in: page.window) { $0.string == "Note" }
        if !isComposing { view.insertText(" milk", replacementRange: NSRange(location: NSNotFound, length: 0)) }
        settle(content)
        try await leave(content)
        XCTAssertTrue(turn(content) { view.window == nil })
        await writesRun(page)
    }

    /// The end of editing runs on the next turn and starts its write in a task.
    private func writesRun(_ page: IntentPage) async {
        await withCheckedContinuation { done in DispatchQueue.main.async { done.resume() } }
        await Task { @MainActor in }.value
        while page.viewModel.isWriting { await Task.yield() }
        // The write's own caller, already queued on the main actor, still has to hear how it went.
        for _ in 0..<20 { await Task.yield() }
    }

    /// A target's page with the Intent "Note".
    private struct IntentPage {
        let window: NSWindow
        let target: Target
        let viewModel: TargetsViewModel
        let appState: AppState
        let manager: DatabaseManager
        let path: String
        let theme: Theme
        /// The page as its host draws it for the target's current row.
        let draw: @MainActor (Target) -> AnyView

        @MainActor
        func close() {
            window.close()
            TestDatabase.cleanup(path: path)
        }

        func storedIntent() async throws -> String? {
            try await manager.dbPool.read { [id = target.id] in try TargetQueries.fetchByID($0, id: id)?.intent }
        }
    }

    /// The colour scheme the page was last drawn with.
    private final class Theme {
        var shown: ColorScheme?
    }

    private struct ThemeProbe: View {
        let theme: Theme
        @Environment(\.colorScheme) private var scheme
        var body: some View {
            theme.shown = scheme
            return Color.clear
        }
    }

    /// `kept`: the words an earlier Brainstorm press on it could not save.
    private func intentPage(runner: FakeCLIRunner = FakeCLIRunner(), kept: String? = nil) async throws -> IntentPage {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        let appState = AppState.isolated()
        appState.databaseManager = manager
        // A stored next step: a page whose target has none asks the
        // `watchtower` CLI for one when it appears, and a test runs no CLI.
        let nextStep = #"{"title":"Ask which report","rationale":"","urgency":"normal","urgency_detail":"","actions":[]}"#
        let stored = try await manager.dbPool.write { db -> Target? in
            let id = try TargetQueries.create(db, text: "Prepare the client demo", intent: "Note",
                                              periodStart: "2026-08-03", periodEnd: "2026-08-03")
            try db.execute(sql: "UPDATE targets SET next_step = ? WHERE id = ?", arguments: [nextStep, id])
            return try TargetQueries.fetchByID(db, id: id)
        }
        let target = try XCTUnwrap(stored)
        if let kept {
            let started = await appState.targetPageBrainstorm.start(
                target: target, typedIntent: kept, center: appState.targetBriefCenter
            ) { _ in "database is locked" }
            XCTAssertFalse(started)
        }
        let viewModel = TargetsViewModel(dbManager: manager, cliRunner: runner, tower: manager.fakeTower)
        let theme = Theme()
        let draw: @MainActor (Target) -> AnyView = { target in
            AnyView(TargetDetailView(target: target, viewModel: viewModel).environment(appState)
                .background(ThemeProbe(theme: theme)))
        }
        let (window, _) = host(Box(), height: 1400) { _ in draw(target) }
        return IntentPage(window: window, target: target, viewModel: viewModel, appState: appState, manager: manager,
                          path: path, theme: theme, draw: draw)
    }

    /// The phrase replaces the answer with a blank: the card was complete only
    /// until the phrase was in it.
    func testAPhraseThatEmptiesAnAnswerIsNotSent() throws {
        let card = ChatQuestionCard(questions: [ChatQuestion(id: "q", question: "Which?", options: [ChatQuestionOption(label: "A")])])
        var sent: [String] = []
        let (window, draw) = host(Box()) { _ in
            AnyView(QuestionPartView(card: card, answerText: nil) { sent.append($0) }
                .environment(\.chatUIStyle, DesignKitChatStyle()))
        }
        defer { window.close() }
        let view = try composing("Neither", in: window)
        view.unmarkText()
        draw()
        view.setMarkedText(" ", selectedRange: NSRange(location: 1, length: 0), replacementRange: NSRange(location: 0, length: 7))
        try press("Send answers", in: window)
        XCTAssertEqual(view.string, " ")
        XCTAssertFalse(view.hasMarkedText())
        XCTAssertEqual(sent, [])
    }

    /// Presses a button by its label through accessibility: SwiftUI builds
    /// that tree only for an assistive client, which the app-wide switch
    /// stands in for.
    private func press(_ label: String, in window: NSWindow) throws {
        func assistiveClient(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
        }
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == label { return element }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        assistiveClient(true)
        defer { assistiveClient(false) }
        let content = try XCTUnwrap(window.contentView)
        settle(content)
        XCTAssertEqual(try XCTUnwrap(find(content), label).accessibilityPerformPress?(), true)
        settle(content)
    }

    private func checkARedrawKeepsThePhrase(_ editor: @escaping Editor) throws {
        let box = Box()
        let (window, draw) = host(box, editor)
        defer { window.close() }
        let view = try composing("milk", in: window)
        XCTAssertEqual(box.text, "Note ", "the binding does not hold composed text")

        draw()
        draw()
        XCTAssertEqual(view.string, "Note milk")
        XCTAssertTrue(view.hasMarkedText())

        view.insertText("milk.", replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertEqual(box.text, "Note milk.")
        // The next phrase begins before the redraw of that commit.
        _ = try composing(" Bread", in: window)
        draw()
        XCTAssertEqual(view.string, "Note milk. Bread")
        XCTAssertTrue(view.hasMarkedText())
    }

    /// Both what the field held before the last edit and an empty text win.
    private func checkOutsideTextWins(_ editor: @escaping Editor) throws {
        let box = Box()
        let (window, draw) = host(box, editor)
        defer { window.close() }
        for outside in ["", "Another draft"] {
            let view = try composing("milk", in: window)
            draw()
            XCTAssertTrue(view.hasMarkedText())
            box.text = outside
            draw()
            XCTAssertEqual(view.string, outside)
            XCTAssertFalse(view.hasMarkedText())
            XCTAssertEqual(box.text, outside, "the old phrase does not come back through the delegate")
        }
    }

    /// The editor in a window that is never put on screen, and a redraw that brings no new text of its own.
    private func host(_ box: Box, height: CGFloat = 400, _ editor: @escaping Editor) -> (NSWindow, () -> Void) {
        let root = { editor(Binding(get: { box.text }, set: { box.text = $0 })) }
        let host = NSHostingView(rootView: root())
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 520, height: height), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = host
        settle(host)
        return (window, { host.rootView = root(); self.settle(host) })
    }

    /// `field` picks the text view on a page that has several.
    private func composing(
        _ phrase: String,
        in window: NSWindow,
        field: @escaping (NSTextView) -> Bool = { _ in true }
    ) throws -> NSTextView {
        func find(_ view: NSView) -> NSTextView? {
            if let text = view as? NSTextView, field(text) { return text }
            return view.subviews.lazy.compactMap(find).first
        }
        let view = try XCTUnwrap(window.contentView.flatMap(find))
        XCTAssertTrue(window.makeFirstResponder(view))
        view.setSelectedRange(NSRange(location: view.string.utf16.count, length: 0))
        view.setMarkedText(phrase, selectedRange: NSRange(location: phrase.utf16.count, length: 0),
                           replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertTrue(view.hasMarkedText())
        return view
    }

    /// Lets the window's main loop go on until `met`; false when it never is.
    private func turn(_ view: NSView, until met: () -> Bool) -> Bool {
        let deadline = Date(timeIntervalSinceNow: 10)
        while !met(), Date() < deadline {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date(timeIntervalSinceNow: 0.01))
        }
        return met()
    }

    /// Runs what is already due; waits for no real time.
    private func settle(_ view: NSView) {
        for _ in 0..<5 {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(mode: .default, before: Date())
        }
    }
}
