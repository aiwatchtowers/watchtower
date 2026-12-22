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
            await until { self.tabs != nil }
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

        /// Lets the main actor run until `condition` holds. No deadline: it
        /// ends on the view's and the database's state.
        func until(_ condition: () async throws -> Bool) async rethrows {
            while try await !condition() {
                view.layoutSubtreeIfNeeded()
                await Task.yield()
            }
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
        await pane.until { pane.editor != nil }
        try pane.type("For the first")
        await pane.until { pane.editor?.string == "For the first" }

        pane.show(2)
        try await pane.until {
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
        await pane.until { pane.editor != nil }
        try pane.type("Agree on dates")
        try await pane.open(.transcript)
        XCTAssertEqual(pane.tab, 2)
        try await pane.until { try await pane.notes(1) == "Agree on dates" }
        await pane.until { pane.editor == nil }

        try await pane.open(.notes)
        // Written notes open rendered: the empty editor is not back.
        for _ in 0..<50 { await Task.yield() }
        XCTAssertNil(pane.editor)
    }

    /// A run started before the pane was opened (the owner left and came
    /// back) ends while the pane shows the empty editor: the pane reads the
    /// new notes, so nobody types over them.
    func testARunThatEndsUnderAnotherPaneBringsItsNotes() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let (gate, open) = AsyncStream<Void>.makeStream()
        let pool = pane.manager.dbPool
        let runner = FakeCLIRunner(stdout: Data(##"{"transcript_id": 1, "notes_md": "# Generated"}"##.utf8))
        runner.onRun = { _ in
            for await _ in gate { break }
            try? await pool.write { try MeetingTranscriptQueries.saveNotes($0, id: 1, markdown: "# Generated") }
        }
        pane.appState.transcriptNotesCenter.generate(
            transcriptID: 1, service: TranscriptSaveService(runner: runner)) {}
        pane.show(1)
        try await pane.open(.notes)
        await pane.until { pane.editor != nil }
        try pane.type("typed during the run")
        guard pane.editor?.string.isEmpty == true else { return XCTFail("the editor is not locked") }
        open.yield()
        await pane.until { pane.editor == nil }
    }
}
