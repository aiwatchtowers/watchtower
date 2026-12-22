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

    /// Types a letter and looks whether it stayed. `.disabled` alone leaves
    /// the text view editable, so its flags say nothing.
    private func takesText(_ hosted: Hosted) throws -> Bool {
        let before = try XCTUnwrap(hosted.editor).string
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

    // MARK: - The order of a run

    func testAFailedSaveStartsNoRun() async {
        var runs = 0
        let started = await NotesGeneration.run(lastSave: Task { false }, preparing: { _ in }, generate: { runs += 1 })
        XCTAssertFalse(started)
        XCTAssertEqual(runs, 0)
    }

    func testTheEditorUnlocksWhenTheSaveFails() async {
        var locks: [Bool] = []
        _ = await NotesGeneration.run(lastSave: Task { false }, preparing: { locks.append($0) }, generate: {})
        XCTAssertEqual(locks, [true, false])
    }

    /// No CLI, or AI is not allowed: `generate` returns without a run.
    func testTheEditorUnlocksWhenTheRunIsRefused() async {
        var preparing: Set<Int64> = []
        var locks: [Bool] = []
        _ = await NotesGeneration.run(
            lastSave: nil,
            preparing: { on in
                locks.append(on)
                if on { preparing.insert(1) } else { preparing.remove(1) }
            },
            generate: {})
        XCTAssertEqual(locks, [true, false])
        XCTAssertFalse(RecordingNotesRules.isLocked(1, preparing: preparing, generating: []))
    }

    /// The editor is locked while the save still runs, before the center
    /// knows of a run, and stays locked as the run takes over.
    func testTheEditorLocksFromReplaceOn() async {
        var preparing: Set<Int64> = []
        var generating: Set<Int64> = []
        let (gate, open) = AsyncStream<Void>.makeStream()
        let save = Task { for await _ in gate { return true }; return false }
        let hosted = host(tab("draft", draft: Self.editing("draft")))
        defer { hosted.window.close() }
        XCTAssertTrue(try takesText(hosted))

        let run = Task {
            await NotesGeneration.run(
                lastSave: save,
                preparing: { on in if on { preparing.insert(1) } else { preparing.remove(1) } },
                generate: { generating.insert(1) })
        }
        while preparing.isEmpty { await Task.yield() }
        XCTAssertEqual(generating, [], "the save has not landed")
        XCTAssertTrue(RecordingNotesRules.isLocked(1, preparing: preparing, generating: generating))
        show(tab("draft", isGenerating: RecordingNotesRules.isLocked(1, preparing: preparing, generating: generating)),
             in: hosted)
        XCTAssertFalse(try takesText(hosted))

        open.yield()
        let started = await run.value
        XCTAssertTrue(started)
        XCTAssertEqual(preparing, [])
        XCTAssertTrue(RecordingNotesRules.isLocked(1, preparing: preparing, generating: generating))
    }

    func testSwitchingRecordingsWhileSavingLocksOnlyTheFirst() async {
        var preparing: Set<Int64> = []
        var runs: [Int64] = []
        let (gate, open) = AsyncStream<Void>.makeStream()
        let save = Task { for await _ in gate { return true }; return false }
        func replace(_ id: Int64, after save: Task<Bool, Never>?) -> Task<Bool, Never> {
            Task {
                await NotesGeneration.run(
                    lastSave: save,
                    preparing: { on in if on { preparing.insert(id) } else { preparing.remove(id) } },
                    generate: { runs.append(id) })
            }
        }
        let first = replace(1, after: save)
        while preparing.isEmpty { await Task.yield() }

        let hosted = host(tab(nil, isGenerating: RecordingNotesRules.isLocked(2, preparing: preparing, generating: [])))
        defer { hosted.window.close() }
        XCTAssertTrue(try takesText(hosted), "recording 2 is on screen, only 1 waits")
        XCTAssertTrue(RecordingNotesRules.isLocked(1, preparing: preparing, generating: []))

        // A run of recording 2 meanwhile does not free the first.
        _ = await replace(2, after: nil).value
        XCTAssertEqual(preparing, [1])
        open.yield()
        _ = await first.value
        XCTAssertEqual(runs, [2, 1])
        XCTAssertEqual(preparing, [])
    }

    func testTheEditorIsLockedWhileNotesAreGenerated() {
        let hosted = host(tab(nil, isGenerating: true))
        defer { hosted.window.close() }
        XCTAssertFalse(try takesText(hosted))
        show(tab(nil), in: hosted)
        XCTAssertTrue(try takesText(hosted))
    }

    // MARK: - No text is lost

    private static func editing(_ notes: String) -> RecordingNotesDraft {
        let draft = RecordingNotesDraft(notes: notes)
        draft.isEditing = true
        return draft
    }

    /// A save that failed leaves the draft ahead of the row: a reload keeps
    /// it, and leaving the tab hands it over again.
    func testAReloadNeverReplacesUnsavedText() {
        var saves: [String] = []
        let draft = Self.editing("old")
        draft.text = "mine"
        draft.flush { saves.append($0) }
        draft.notesChanged(to: "from elsewhere")
        XCTAssertEqual(draft.text, "mine")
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
        draft.notesChanged(to: "old and new")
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
