import AppKit
import SwiftUI
import ViewInspector
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// A recording's Notes tab: empty notes are a text field, and Generate never
/// replaces the owner's text without a question. The tab is hosted in a
/// window that is never ordered in where typing or the editor's lock is at
/// stake; the buttons are pressed through ViewInspector.
@MainActor
final class RecordingNotesTabTests: XCTestCase {
    /// What the tab asked its host for, in order.
    private final class Log {
        var events: [String] = []
        var saves: [String] { events.filter { $0.hasPrefix("save:") } }
        var runs: Int { events.filter { $0 == "generate" }.count }
    }

    private struct Hosted {
        let window: NSWindow
        let view: NSHostingView<RecordingNotesTab>

        /// The notes editor; the rendered view has no editor.
        @MainActor var editor: NSTextView? { Self.editor(in: view) }

        @MainActor
        private static func editor(in view: NSView) -> NSTextView? {
            if let text = view as? NSTextView, text.enclosingScrollView != nil, text.allowsUndo { return text }
            return view.subviews.lazy.compactMap { editor(in: $0) }.first
        }
    }

    private func tab(
        _ notes: String?,
        log: Log = Log(),
        draft: RecordingNotesDraft? = nil,
        isPrivate: Bool = false,
        isGenerating: Bool = false,
        error: String? = nil
    ) -> RecordingNotesTab {
        RecordingNotesTab(
            notesMD: notes,
            isPrivate: isPrivate,
            onGenerate: { log.events.append("generate") },
            isGenerating: isGenerating,
            generationError: error,
            onSave: { log.events.append("save:\($0)") },
            draft: draft)
    }

    private func host(_ tab: RecordingNotesTab) -> Hosted {
        let view = NSHostingView(rootView: tab)
        view.frame = NSRect(x: 0, y: 0, width: 480, height: 320)
        let window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        settle(view)
        return Hosted(window: window, view: view)
    }

    private func settle(_ view: NSView) {
        view.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        view.layoutSubtreeIfNeeded()
    }

    private func show(_ tab: RecordingNotesTab, in hosted: Hosted) {
        hosted.view.rootView = tab
        settle(hosted.view)
    }

    private func type(_ text: String, in hosted: Hosted) throws {
        let editor = try XCTUnwrap(hosted.editor)
        editor.insertText(text, replacementRange: NSRange(location: editor.string.utf16.count, length: 0))
        settle(hosted.view)
    }

    /// Types a letter and looks whether it stayed. A locked tab has no editor.
    private func takesText(_ hosted: Hosted) throws -> Bool {
        guard let before = hosted.editor?.string else { return false }
        try type("?", in: hosted)
        return hosted.editor?.string != before
    }

    private func press(_ title: String, on tab: RecordingNotesTab) throws {
        try tab.inspect().find(button: title).tap()
    }

    private func question(_ tab: RecordingNotesTab) throws -> InspectableView<ViewType.Alert> {
        try tab.inspect().find(ViewType.VStack.self).alert()
    }

    // MARK: - An empty tab is a text field

    func testEmptyNotesOpenAsAnEditor() throws {
        for notes in [nil, "", " \n"] as [String?] {
            let sut = tab(notes)
            XCTAssertNoThrow(try sut.inspect().find(ViewType.TextEditor.self))
            XCTAssertThrowsError(try sut.inspect().find(button: "Edit"))
            XCTAssertThrowsError(try sut.inspect().find(button: "Done"), "nothing to render yet")
        }
        let written = tab("# Plan")
        XCTAssertThrowsError(try written.inspect().find(ViewType.TextEditor.self), "written notes open rendered")
        XCTAssertNoThrow(try written.inspect().find(button: "Edit"))
    }

    func testAPrivateRecordingWithoutNotesIsAnEditorToo() throws {
        let sut = tab(nil, isPrivate: true)
        XCTAssertNoThrow(try sut.inspect().find(ViewType.TextEditor.self))
        XCTAssertThrowsError(try sut.inspect().find(button: "Generate"))
        let hosted = host(sut)
        defer { hosted.window.close() }
        XCTAssertTrue(try takesText(hosted))
    }

    func testTypingTheFirstLetterStaysInTheEditor() throws {
        let hosted = host(tab(nil))
        defer { hosted.window.close() }
        let editor = try XCTUnwrap(hosted.editor)
        try type("A", in: hosted)
        XCTAssertTrue(hosted.editor === editor)

        // The autosave landed: the row holds the letter now.
        show(tab("A"), in: hosted)
        XCTAssertTrue(hosted.editor === editor)
        try type("n", in: hosted)
        XCTAssertEqual(hosted.editor?.string, "An")
    }

    func testGeneratedNotesSwitchToTheRenderedView() {
        let hosted = host(tab(nil))
        defer { hosted.window.close() }
        XCTAssertNotNil(hosted.editor)
        show(tab(nil, isGenerating: true), in: hosted)
        show(tab("# Notes"), in: hosted)
        XCTAssertNil(hosted.editor)
    }

    // MARK: - Generate asks before it replaces

    func testGenerateWithoutTextStartsAtOnce() throws {
        let log = Log()
        let sut = tab(nil, log: log)
        try press("Generate", on: sut)
        XCTAssertEqual(log.events, ["generate"])
        XCTAssertThrowsError(try question(sut))
    }

    func testGenerateWithTextAsksFirst() throws {
        let log = Log()
        let draft = RecordingNotesDraft(notes: "# Plan")
        let sut = tab("# Plan", log: log, draft: draft)
        XCTAssertThrowsError(try question(sut))
        try press("Re-generate", on: sut)
        XCTAssertEqual(try question(sut).title().string(), "Replace your notes?")
        XCTAssertEqual(log.runs, 0)
    }

    func testCancelStartsNothing() throws {
        let log = Log()
        let draft = RecordingNotesDraft(notes: nil)
        draft.text = "Agree on dates"
        let sut = tab(nil, log: log, draft: draft)
        try press("Generate", on: sut)
        try question(sut).actions().find(button: "Cancel").tap()
        XCTAssertEqual(log.events, [])
        XCTAssertEqual(draft.text, "Agree on dates")
    }

    func testReplaceSavesThePendingEditThenGenerates() throws {
        let log = Log()
        let draft = RecordingNotesDraft(notes: nil)
        draft.text = "draft"
        let sut = tab(nil, log: log, draft: draft)
        try press("Generate", on: sut)
        try question(sut).actions().find(button: "Replace").tap()
        XCTAssertEqual(log.events, ["save:draft", "generate"])
    }

    /// Notes just cleared by hand: no question, but the pending edit goes
    /// first here too, or its save would land over the new notes.
    func testAnEmptiedDraftIsSavedBeforeTheRunToo() throws {
        let log = Log()
        let draft = RecordingNotesDraft(notes: "old")
        draft.text = ""
        try press("Re-generate", on: tab("old", log: log, draft: draft))
        XCTAssertEqual(log.events, ["save:", "generate"])
    }

    /// Dictation leaves its last phrase composing, so the draft lacks it when
    /// the button is pressed: the phrase alone is text to ask about.
    func testGenerateTakesThePhraseStillComposed() throws {
        let log = Log()
        let draft = RecordingNotesDraft(notes: nil)
        let hosted = host(tab(nil, log: log, draft: draft))
        defer { hosted.window.close() }
        try compose("milk", in: hosted)
        try click("Generate", in: hosted)
        XCTAssertEqual(draft.text, "milk")
        XCTAssertTrue(draft.asksReplace)
        XCTAssertEqual(log.runs, 0)
        try question(tab(nil, log: log, draft: draft)).actions().find(button: "Replace").tap()
        XCTAssertEqual(log.events, ["save:milk", "generate"])
        if let sheet = hosted.window.attachedSheet { hosted.window.endSheet(sheet) }
    }

    /// A phrase that is no text to keep: no question, and its save is not
    /// left to land over the new notes.
    func testAComposedBlankIsSavedBeforeTheRun() throws {
        let log = Log()
        let draft = RecordingNotesDraft(notes: nil)
        let hosted = host(tab(nil, log: log, draft: draft))
        defer { hosted.window.close() }
        try compose(" ", in: hosted)
        try click("Generate", in: hosted)
        XCTAssertEqual(log.events, ["save: ", "generate"])
    }

    private func compose(_ phrase: String, in hosted: Hosted) throws {
        let editor = try XCTUnwrap(hosted.editor)
        XCTAssertTrue(hosted.window.makeFirstResponder(editor))
        editor.setMarkedText(phrase, selectedRange: NSRange(location: phrase.utf16.count, length: 0),
                             replacementRange: NSRange(location: NSNotFound, length: 0))
        XCTAssertTrue(editor.hasMarkedText())
    }

    /// Presses the hosted button itself, through accessibility: inside a real
    /// button's action SwiftUI holds a field's changes back, and a
    /// `ViewInspector` tap does not show that.
    private func click(_ label: String, in hosted: Hosted) throws {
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
        settle(hosted.view)
        XCTAssertEqual(try XCTUnwrap(find(hosted.view), label).accessibilityPerformPress?(), true)
        settle(hosted.view)
    }

    func testAFailedRunKeepsTheNotes() throws {
        let log = Log()
        let hosted = host(tab(nil, log: log))
        defer { hosted.window.close() }
        try type("My notes", in: hosted)
        show(tab("My notes", log: log, isGenerating: true), in: hosted)
        show(tab("My notes", log: log, error: "no answer"), in: hosted)
        XCTAssertEqual(hosted.editor?.string, "My notes")
        XCTAssertTrue(try takesText(hosted))
    }

    // MARK: - The lock

    func testTheEditorIsLockedWhileNotesAreGenerated() {
        let hosted = host(tab(nil, isGenerating: true))
        defer { hosted.window.close() }
        XCTAssertFalse(try takesText(hosted))
        show(tab(nil), in: hosted)
        XCTAssertTrue(try takesText(hosted))
    }

    /// The mic follows the focused text view: a locked tab must not leave one
    /// behind, or the owner speaks into a field that drops every word.
    func testTheLockTakesTheDictationTargetAway() throws {
        let draft = Self.editing("draft")
        let hosted = host(tab("draft", draft: draft))
        defer { hosted.window.close() }
        XCTAssertTrue(hosted.window.makeFirstResponder(hosted.editor))
        XCTAssertNotNil(DictationTarget.resolve(hosted.window.firstResponder))

        show(tab("draft", isGenerating: true), in: hosted)
        XCTAssertNil(DictationTarget.resolve(hosted.window.firstResponder), "the focus stayed in a locked editor")
        XCTAssertNil(DictationTarget.resolve(hosted.editor), "a locked editor would still take dictation")

        show(tab("draft"), in: hosted)
        XCTAssertNotNil(DictationTarget.resolve(hosted.editor))
        XCTAssertEqual(hosted.editor?.string, "draft")
    }

    // MARK: - No text is lost

    /// Back before the exit save landed, or after it failed: the tab starts
    /// with the typed text, and Generate asks.
    func testATabStartsFromTextThatIsNotInTheRow() throws {
        for row in [nil, "old"] as [String?] {
            var saves: [String] = []
            let draft = RecordingNotesDraft(notes: row, unsaved: UnsavedNotes(text: "mine", typedOver: row ?? ""))
            XCTAssertEqual(draft.text, "mine")
            XCTAssertTrue(RecordingNotesRules.asksBeforeGenerate(draft: draft.text))
            draft.leave(isLocked: false) { saves.append($0) }
            XCTAssertEqual(saves, ["mine"], "a failed save is tried again")
        }
    }

    private static func editing(_ notes: String) -> RecordingNotesDraft {
        let draft = RecordingNotesDraft(notes: notes)
        draft.isEditing = true
        return draft
    }

    /// The failed text of an earlier tab, undone by hand: the undo is saved,
    /// or the text would be back in the next tab.
    func testUndoingAFailedTextIsSaved() {
        var saves: [String] = []
        let draft = RecordingNotesDraft(notes: nil, unsaved: UnsavedNotes(text: "abc", typedOver: ""))
        draft.text = ""
        draft.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, [""])
    }

    /// The same while the earlier tab's save is on its way: it lands after
    /// the undo and must not bring the text back.
    func testUndoingATextWhoseSaveIsOnItsWayIsSaved() {
        var saves: [String] = []
        let draft = RecordingNotesDraft(notes: "old", unsaved: UnsavedNotes(text: "abc", typedOver: "old"))
        draft.text = "old"
        draft.edited { _ in }
        draft.notesChanged(to: "abc", unsaved: nil)
        XCTAssertEqual(draft.text, "old", "the landed save replaced the undo")
        draft.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, ["old"])
    }

    /// An undo typed after this tab's text gave way to another tab's: it is
    /// the newest edit, though the row holds the same text.
    func testAnUndoTypedOverAnotherTabsTextIsSaved() {
        var saves: [String] = []
        let draft = Self.editing("old")
        draft.text = "mine"
        draft.flush { saves.append($0) }
        draft.text = "old"
        draft.edited { _ in }
        draft.notesChanged(to: "old", unsaved: UnsavedNotes(text: "theirs", typedOver: "old"))
        draft.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, ["mine", "old"])
    }

    /// A failed text and a row that something else wrote since: only the
    /// owner's own edit may write over it.
    func testAFailedTextIsNotSavedOverANewerRow() {
        var saves: [String] = []
        let unsaved = UnsavedNotes(text: "mine", typedOver: "old")
        let untouched = RecordingNotesDraft(notes: "newer", unsaved: unsaved)
        untouched.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(untouched.text, "mine")
        XCTAssertEqual(saves, [])

        let edited = RecordingNotesDraft(notes: "newer", unsaved: unsaved)
        edited.text = "mine, again"
        edited.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, ["mine, again"])
    }

    /// The same in the tab the text was typed in: a reload keeps the text,
    /// leaving does not write it over the newer row.
    func testAReloadNeverReplacesUnsavedText() {
        var saves: [String] = []
        let draft = Self.editing("old")
        draft.text = "mine"
        draft.flush { saves.append($0) }
        draft.notesChanged(to: "from elsewhere", unsaved: UnsavedNotes(text: "mine", typedOver: "old"))
        XCTAssertEqual(draft.text, "mine")
        draft.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, ["mine"])
    }

    func testAFailedTextIsSavedAgainOverTheSameRow() {
        var saves: [String] = []
        let draft = Self.editing("old")
        draft.text = "mine"
        draft.flush { saves.append($0) }
        draft.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, ["mine", "mine"])
    }

    /// Text typed back to what the row last held, while a save of other text
    /// is on its way, is an edit too.
    func testAnEditBackToTheOldTextIsSaved() {
        var saves: [String] = []
        let draft = Self.editing("old")
        draft.text = "old and new"
        draft.flush { saves.append($0) }
        draft.text = "old"
        draft.edited { _ in }
        draft.notesChanged(to: "old and new", unsaved: nil)
        XCTAssertEqual(draft.text, "old")
        draft.leave(isLocked: false) { saves.append($0) }
        XCTAssertEqual(saves, ["old and new", "old"])
    }

    /// Once the run may be writing, leaving the tab hands nothing over: the
    /// text went out before the run, and a second save could land after it.
    func testLeavingDuringARunSavesNothing() {
        var saves: [String] = []
        let draft = Self.editing("old")
        draft.text = "mine"
        draft.flush { saves.append($0) }
        draft.leave(isLocked: true) { saves.append($0) }
        XCTAssertEqual(saves, ["mine"])
    }
}
