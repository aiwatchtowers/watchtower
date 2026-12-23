import AppKit
import GRDB
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

@MainActor
final class RecordingDetailViewTests: XCTestCase {
    func test_tabEnumHasFourCasesInOrder() {
        XCTAssertEqual(
            RecordingDetailTab.allCases.map(\.rawValue),
            ["recap", "notes", "transcript", "chat"])
    }

    func test_tabTitles() {
        XCTAssertEqual(RecordingDetailTab.recap.title, "Recap")
        XCTAssertEqual(RecordingDetailTab.notes.title, "Notes")
        XCTAssertEqual(RecordingDetailTab.transcript.title, "Transcript")
        XCTAssertEqual(RecordingDetailTab.chat.title, "Chat")
    }

    // MARK: - Notes in the pane (hosted, never ordered in)

    /// The pane over a database with recordings 1 and 2, both without notes.
    @MainActor
    private final class Pane {
        let appState = AppState.isolated()
        let manager: DatabaseManager
        private let path: String
        private let window: NSWindow
        private let view: NSHostingView<AnyView>

        init() async throws {
            (manager, path) = try TestDatabase.createDatabaseManager()
            try await manager.dbPool.write { db in
                try TestDatabase.insertMeetingTranscript(db, id: 1, title: "First")
                try TestDatabase.insertMeetingTranscript(db, id: 2, title: "Second")
            }
            appState.databaseManager = manager
            view = NSHostingView(rootView: AnyView(EmptyView()))
            view.frame = NSRect(x: 0, y: 0, width: 640, height: 480)
            window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = view
        }

        func show(_ id: Int64) {
            view.rootView = AnyView(RecordingDetailView(transcriptID: id, onDeleted: {}, onChanged: {}).environment(appState))
        }

        func close() {
            window.close()
            TestDatabase.cleanup(path: path)
        }

        var editor: NSTextView? { find(NSTextView.self) { $0.enclosingScrollView != nil && $0.allowsUndo } }
        private var tabs: NSSegmentedControl? { find(NSSegmentedControl.self) { $0.segmentCount == 4 } }
        var tab: Int? { tabs?.selectedSegment }

        /// Clicks a tab of the segmented picker.
        func open(_ tab: RecordingDetailTab) async throws {
            await until("the tabs are shown") { self.tabs != nil }
            let tabs = try XCTUnwrap(tabs)
            tabs.selectedSegment = try XCTUnwrap(RecordingDetailTab.allCases.firstIndex(of: tab))
            tabs.sendAction(tabs.action, to: tabs.target)
        }

        func type(_ text: String) throws {
            let editor = try XCTUnwrap(editor)
            editor.insertText(text, replacementRange: NSRange(location: editor.string.utf16.count, length: 0))
        }

        func notes(_ id: Int64) async throws -> String? {
            try await manager.dbPool.read { try MeetingTranscriptQueries.fetch($0, id: id)?.notesMD }
        }

        /// Lets the main actor run until `condition` holds, for a bounded
        /// number of turns: it counts turns, not time.
        func until(_ name: String, _ condition: () async throws -> Bool) async rethrows {
            for _ in 0..<200_000 {
                if try await condition() { return }
                view.layoutSubtreeIfNeeded()
                await Task.yield()
            }
            XCTFail("never happened: \(name)")
        }

        /// A few turns for a change that must not come.
        func settle() async {
            for _ in 0..<50 {
                view.layoutSubtreeIfNeeded()
                await Task.yield()
            }
        }

        /// Another meeting is selected: the pane is gone with its state.
        func leaveMeeting() {
            view.rootView = AnyView(EmptyView())
            view.layoutSubtreeIfNeeded()
        }

        private func find<V: NSView>(_ type: V.Type, where matches: (V) -> Bool) -> V? {
            func search(_ view: NSView) -> V? {
                if let found = view as? V, matches(found) { return found }
                for subview in view.subviews {
                    if let found = search(subview) { return found }
                }
                return nil
            }
            return search(view)
        }
    }

    /// One pane shows a meeting's recordings in turn: text typed for the
    /// first is saved to the first when the pane moves on.
    func testNotesTypedBeforeASwitchAreSavedToTheirOwnRecording() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        pane.show(1)
        try await pane.open(.notes)
        await pane.until("the editor is shown") { pane.editor != nil }
        try pane.type("For the first")
        await pane.until("the text is typed") { pane.editor?.string == "For the first" }

        pane.show(2)
        try await pane.until("a save landed") {
            let first = try await pane.notes(1), second = try await pane.notes(2)
            return first != nil || second != nil
        }
        let first = try await pane.notes(1), second = try await pane.notes(2)
        XCTAssertEqual(first, "For the first")
        XCTAssertNil(second)
    }

    /// Leaving the Notes tab and coming back shows what was typed, not the
    /// row as it was first read.
    func testNotesTypedBeforeLeavingTheTabAreThereOnReturn() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        pane.show(1)
        try await pane.open(.notes)
        await pane.until("the editor is shown") { pane.editor != nil }
        try pane.type("Agree on dates")
        try await pane.open(.transcript)
        XCTAssertEqual(pane.tab, 2)
        try await pane.until("the save landed") { try await pane.notes(1) == "Agree on dates" }
        await pane.until("the tab is left") { pane.editor == nil }

        try await pane.open(.notes)
        // Written notes open rendered: the empty editor is not back.
        await pane.settle()
        XCTAssertNil(pane.editor)
    }

    /// The write of a failed save.
    private struct DiskFull: Error {}

    private func service(_ runner: FakeCLIRunner) -> TranscriptSaveService { TranscriptSaveService(runner: runner) }

    private func generated() -> FakeCLIRunner {
        FakeCLIRunner(stdout: Data(##"{"transcript_id": 1, "notes_md": "# Generated"}"##.utf8))
    }

    /// The owner leaves the Notes tab and comes back before the save lands:
    /// the new tab starts with the typed text, not the row's. Selecting
    /// another meeting then does not stop the save.
    func testANewTabStartsWithTextStillOnItsWayToTheRow() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        pane.show(1)
        try await pane.open(.notes)
        await pane.until("the editor is shown") { pane.editor != nil }
        // The pane's save waits behind this one.
        let (gate, open) = AsyncStream<Void>.makeStream()
        let center = pane.appState.transcriptNotesCenter
        center.save("", for: 2) { _ in for await _ in gate { break } }
        try pane.type("Agree on dates")
        await pane.until("the text is typed") { pane.editor?.string == "Agree on dates" }
        try await pane.open(.transcript)
        await pane.until("the tab is left") { pane.editor == nil }
        await pane.settle()
        try await pane.open(.notes)
        await pane.settle()
        // Written text opens rendered.
        XCTAssertNil(pane.editor, "the empty editor hides the text")

        pane.leaveMeeting()
        let before = try await pane.notes(1)
        XCTAssertNil(before, "the save landed too early for this test")
        open.yield()
        try await pane.until("the save landed with the pane gone") { try await pane.notes(1) == "Agree on dates" }
    }

    /// The save failed and the pane is gone: the next pane has the text, and
    /// says why it is not saved.
    func testANewPaneStartsWithTextThatFailedToSave() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let center = pane.appState.transcriptNotesCenter
        center.save("Agree on dates", for: 1) { _ in throw DiskFull() }
        await pane.until("the save failed") { center.saveError[1] != nil }
        pane.show(1)
        try await pane.open(.notes)
        await pane.settle()
        // Written text opens rendered; leaving the tab tries the save again.
        XCTAssertNil(pane.editor, "the empty editor hides the text")
        try await pane.open(.transcript)
        try await pane.until("the text is saved again") { try await pane.notes(1) == "Agree on dates" }
        XCTAssertNil(center.saveError[1])
    }

    /// The lock survives the pane: a pane opened during a run has no editor,
    /// and it starts over from the run's notes.
    func testARunThatEndsUnderAnotherPaneBringsItsNotes() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let (gate, open) = AsyncStream<Void>.makeStream()
        let center = pane.appState.transcriptNotesCenter
        pane.show(1)
        try await pane.open(.notes)
        await pane.until("the editor is shown") { pane.editor != nil }
        let runner = generated()
        runner.onRun = { _ in for await _ in gate { break } }
        center.generate(transcriptID: 1, service: service(runner)) {}
        await pane.until("the editor is locked") { pane.editor == nil }
        pane.leaveMeeting()

        pane.show(1)
        try await pane.open(.notes)
        await pane.settle()
        XCTAssertNil(pane.editor, "the new pane is not locked")
        open.yield()
        await pane.until("the run ended") { center.generating.isEmpty }
        await pane.settle()
        XCTAssertNil(pane.editor, "the empty editor is back, over the new notes")
        XCTAssertEqual(center.notes[1], "# Generated")
    }

    /// Text still in the tab when a run's notes replace it must not be
    /// flushed over them.
    func testATabReplacedByARunDoesNotSaveOverIt() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let center = pane.appState.transcriptNotesCenter
        pane.show(1)
        try await pane.open(.notes)
        await pane.until("the editor is shown") { pane.editor != nil }
        try pane.type("late")
        await pane.until("the text is typed") { pane.editor?.string == "late" }
        center.generate(transcriptID: 1, service: service(generated())) {}
        await pane.until("the run ended") { center.generating.isEmpty }
        await pane.until("the tab started over") { pane.editor == nil }
        await pane.settle()
        XCTAssertNil(center.unsaved[1])
        XCTAssertEqual(center.notes[1], "# Generated")
    }
}
