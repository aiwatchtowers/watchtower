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
        /// The pane's CLI; never the real one.
        var runner = FakeCLIRunner()
        var onChanged: () -> Void = {}
        /// Ends only with the pane, unless a test gives its own.
        var waitPause: @MainActor () async -> Void = { try? await Task.sleep(for: .seconds(3600)) }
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
            let service = TranscriptSaveService(runner: runner)
            var pane = RecordingDetailView(transcriptID: id, onDeleted: {}, onChanged: onChanged)
            pane.makeNotesService = { service }
            pane.waitPause = waitPause
            view.rootView = AnyView(pane.environment(appState))
        }

        /// The event's page, with its recordings under the recap.
        func showEvent(_ id: String) {
            view.rootView = AnyView(
                MeetingNotesView(eventID: id)
                    .padding()
                    .environment(appState)
                    .frame(maxHeight: .infinity, alignment: .top)
                    .background(Color(nsColor: .windowBackgroundColor)))
        }

        /// Opens or closes a disclosure row, counted from the top.
        func toggleRow(_ index: Int) throws {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            var left = index
            let row = element {
                guard $0.accessibilityRole?() == .disclosureTriangle else { return false }
                left -= 1
                return left < 0
            }
            XCTAssertEqual(try XCTUnwrap(row).accessibilityPerformPress?(), true)
        }

        /// Writes what is on screen, light and dark, when a run asks for shots.
        func saveShots(_ name: String, height: CGFloat) async throws {
            guard let dir = ProcessInfo.processInfo.environment["DESKTOP_SHOTS_DIR"] else { return }
            let area = NSRect(x: 0, y: 0, width: view.bounds.width, height: height)
            for (suffix, appearance) in [("light", NSAppearance.Name.aqua), ("dark", .darkAqua)] {
                window.appearance = NSAppearance(named: appearance)
                view.layoutSubtreeIfNeeded()
                // Only here, for the picture: a row opens with an animation.
                try await Task.sleep(for: .seconds(1))
                let bitmap = try XCTUnwrap(view.bitmapImageRepForCachingDisplay(in: area))
                view.cacheDisplay(in: area, to: bitmap)
                let png = try XCTUnwrap(bitmap.representation(using: .png, properties: [:]))
                try png.write(to: URL(fileURLWithPath: dir).appendingPathComponent("\(name)-\(suffix).png"))
            }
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

        /// Presses a button by its label, through accessibility: SwiftUI
        /// draws it, so no view stands for it. SwiftUI builds the tree only
        /// for an assistive client, which the app-wide switch stands in for.
        func press(_ label: String) async throws {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            // SwiftUI's elements answer without declaring the protocol.
            func button() -> AnyObject? {
                element { $0.accessibilityRole?() == .button && $0.accessibilityLabel?() == label }
            }
            await until("the button \(label) is shown") { button() != nil }
            XCTAssertEqual(try XCTUnwrap(button()).accessibilityPerformPress?(), true)
        }

        enum ButtonState { case absent, disabled, enabled }

        func button(_ label: String) -> ButtonState {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            guard let button = element(where: {
                $0.accessibilityRole?() == .button && $0.accessibilityLabel?() == label
            }) else { return .absent }
            return button.isAccessibilityEnabled?() == true ? .enabled : .disabled
        }

        /// Whether a text is on screen, read as `press` finds a button.
        func shows(_ text: String) -> Bool {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            // By selector: called on AnyObject, `accessibilityValue` is ambiguous.
            let value = NSSelectorFromString("accessibilityValue")
            return element {
                $0.accessibilityLabel?() == text
                    || ($0.responds(to: value) && $0.perform(value)?.takeUnretainedValue() as? String == text)
            } != nil
        }

        /// The first accessibility element that matches, scroll views included.
        private func element(where matches: (AnyObject) -> Bool) -> AnyObject? {
            func search(_ children: [Any]?) -> AnyObject? {
                for child in (children ?? []).map({ $0 as AnyObject }) {
                    if matches(child) { return child }
                    if let found = search(child.accessibilityChildren?()) { return found }
                }
                return nil
            }
            return search(view.accessibilityChildren())
        }

        private func setAssistiveClient(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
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
        func until(_ name: String, turns: Int = 200_000, _ condition: () async throws -> Bool) async rethrows {
            for _ in 0..<turns {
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

    /// The failed text and newer notes written by something else since:
    /// a look at the tab leaves the row alone and keeps the text.
    func testAFailedTextIsNotWrittenOverNewerNotesByLeavingTheTab() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let center = pane.appState.transcriptNotesCenter
        center.save("Agree on dates", for: 1) { _ in throw DiskFull() }
        await pane.until("the save failed") { center.saveError[1] != nil }
        try await pane.manager.dbPool.write { try MeetingTranscriptQueries.saveNotes($0, id: 1, markdown: "# Newer") }
        pane.show(1)
        try await pane.open(.notes)
        await pane.settle()
        try await pane.open(.transcript)
        await pane.settle()
        // A save would have cleared the error at once.
        XCTAssertNotNil(center.saveError[1])
        XCTAssertEqual(center.unsaved[1]?.text, "Agree on dates")
        XCTAssertEqual(center.notes[1], "# Newer")
    }

    /// The Generate button through the pane's own wiring: the run is for the
    /// recording on screen, and after a failed run the pane reads the row.
    func testGenerateRunsForTheRecordingOnScreenAndReadsTheRowAfterAFailure() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "boom"))
        try await pane.manager.dbPool.write { try MeetingTranscriptQueries.saveNotes($0, id: 2, markdown: "") }
        pane.runner = runner
        let ended = expectation(description: "the run ended")
        pane.onChanged = { ended.fulfill() }
        let center = pane.appState.transcriptNotesCenter
        pane.show(2)
        try await pane.open(.notes)
        await pane.until("the editor is shown") { pane.editor != nil }
        // Written after the pane read the row, as a run that then fails does.
        try await pane.manager.dbPool.write { try MeetingTranscriptQueries.saveNotes($0, id: 2, markdown: "# Written") }
        try await pane.press("Generate")
        await fulfillment(of: [ended], timeout: 5)
        XCTAssertEqual(center.notes[2], "# Written")
        XCTAssertEqual(runner.invocations, [["meeting-prep", "transcript", "notes", "2"]])
        XCTAssertNotNil(center.lastError[2])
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
        let ended = expectation(description: "the run ended")
        center.generate(
            transcriptID: 1, service: service(runner), isAllowed: { true }, readNotes: { nil },
            onFinished: { ended.fulfill() })
        await pane.until("the editor is locked") { pane.editor == nil }
        pane.leaveMeeting()

        pane.show(1)
        try await pane.open(.notes)
        await pane.settle()
        XCTAssertNil(pane.editor, "the new pane is not locked")
        open.yield()
        await fulfillment(of: [ended], timeout: 5)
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
        let ended = expectation(description: "the run ended")
        center.generate(
            transcriptID: 1, service: service(generated()), isAllowed: { true }, readNotes: { nil },
            onFinished: { ended.fulfill() })
        await fulfillment(of: [ended], timeout: 5)
        await pane.until("the tab started over") { pane.editor == nil }
        await pane.settle()
        XCTAssertNil(center.unsaved[1])
        XCTAssertEqual(center.notes[1], "# Generated")
    }

    // MARK: - The recap area

    private func recapAnswer(ok: Bool, error: String = "") -> FakeCLIRunner {
        FakeCLIRunner(stdout: Data(#"{"transcript_id":1,"recap_ok":\#(ok),"recap_error":"\#(error)"}"#.utf8))
    }

    /// `transcript recap` exits 0 when no recap was made: the reason is in
    /// its answer.
    func testAFailedRetryShowsItsReason() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        pane.runner = recapAnswer(ok: false, error: "Local server isn't running")
        pane.show(1)
        try await pane.press("Generate recap")
        await pane.until("the reason is shown", turns: 5_000) { pane.shows("Local server isn't running") }
    }

    private let waitingLine = "Recap is waiting for the local model"
    private let recapJSON = #"{"summary":"Agreed on dates","key_decisions":[],"action_items":[],"open_questions":[]}"#
    private let segmentsJSON = #"[{"idx":0,"start_sec":0,"end_sec":1,"speaker":"Speaker 1","text":"text","deleted":false}]"#

    private func markWaiting(_ pane: Pane, _ tag: String = "meeting.recap") async throws {
        try await pane.manager.dbPool.write {
            try $0.execute(sql: """
                INSERT INTO ai_local_state (kind, tag, item, at) VALUES ('waiting', ?, '1', '2026-12-24T10:00:00Z')
                """, arguments: [tag])
        }
    }

    /// The daemon makes the recap in another process: the line goes away on a
    /// screen that stays open, and with it the reason of an earlier retry.
    func testTheWaitingLineGoesAwayWhenTheDaemonMadeTheRecap() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await markWaiting(pane)
        let (ticks, tick) = AsyncStream<Void>.makeStream()
        pane.waitPause = { for await _ in ticks { break } }
        pane.runner = recapAnswer(ok: false, error: "Waiting for power")
        pane.show(1)
        try await pane.press("Retry recap")
        await pane.until("the reason is shown", turns: 5_000) { pane.shows("Waiting for power") }
        XCTAssertTrue(pane.shows(waitingLine))
        XCTAssertFalse(pane.shows("No recap yet"))

        try await pane.manager.dbPool.write {
            try $0.execute(sql: "DELETE FROM ai_local_state")
            try $0.execute(sql: "UPDATE meeting_transcripts SET summary_json = ? WHERE id = 1", arguments: [recapJSON])
        }
        tick.yield()
        await pane.until("the recap is shown", turns: 5_000) { pane.shows("Agreed on dates") }
        XCTAssertFalse(pane.shows(waitingLine))
        XCTAssertFalse(pane.shows("Waiting for power"))
    }

    /// Start a retry, leave, come back: it still runs, then its reason is there.
    func testARetryOutlivesThePane() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let (gate, open) = AsyncStream<Void>.makeStream()
        let runner = recapAnswer(ok: false, error: "Waiting for power")
        runner.onRun = { _ in for await _ in gate { break } }
        pane.runner = runner
        pane.show(1)
        try await pane.press("Generate recap")
        pane.leaveMeeting()

        pane.show(1)
        await pane.until("the button is back", turns: 5_000) { pane.button("Generate recap") != .absent }
        XCTAssertEqual(pane.button("Generate recap"), .disabled)
        open.yield()
        await pane.until("the reason is shown", turns: 5_000) { pane.shows("Waiting for power") }
        XCTAssertEqual(pane.button("Generate recap"), .enabled)
        XCTAssertEqual(runner.invocations.count, 1)
    }

    /// The successful twin: the pane opened during the run shows the recap.
    func testARecapMadeUnderAnotherPaneReachesTheNewOne() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        let (gate, open) = AsyncStream<Void>.makeStream()
        let runner = recapAnswer(ok: true)
        runner.onRun = { _ in for await _ in gate { break } }
        pane.runner = runner
        pane.show(1)
        try await pane.press("Generate recap")
        pane.leaveMeeting()

        pane.show(1)
        await pane.until("the button is back", turns: 5_000) { pane.button("Generate recap") == .disabled }
        await pane.settle()
        try await pane.manager.dbPool.write {
            try $0.execute(sql: "UPDATE meeting_transcripts SET summary_json = ? WHERE id = 1", arguments: [recapJSON])
        }
        open.yield()
        await pane.until("the recap is shown", turns: 5_000) { pane.shows("Agreed on dates") }
    }

    func testChaptersMadeUnderAnotherPaneReachTheNewOne() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write {
            try $0.execute(sql: "UPDATE meeting_transcripts SET segments_json = ? WHERE id = 1", arguments: [segmentsJSON])
        }
        let (gate, open) = AsyncStream<Void>.makeStream()
        let runner = FakeCLIRunner(stdout: Data(#"{"transcript_id":1,"chapters_json":"{}"}"#.utf8))
        runner.onRun = { _ in for await _ in gate { break } }
        pane.runner = runner
        pane.show(1)
        try await pane.press("Generate chapters")
        pane.leaveMeeting()

        pane.show(1)
        await pane.until("the button is back", turns: 5_000) { pane.button("Generate chapters") == .disabled }
        await pane.settle()
        let chapters = #"{"overall_summary":"Budget agreed","chapters":[{"title":"Budget","start_sec":0,"end_sec":1,"#
            + #""participants":[],"summary":"s","decisions":[],"action_items":[],"open_questions":[]}]}"#
        try await pane.manager.dbPool.write {
            try $0.execute(sql: "UPDATE meeting_transcripts SET chapters_json = ? WHERE id = 1", arguments: [chapters])
        }
        open.yield()
        await pane.until("the chapters are shown", turns: 5_000) { pane.shows("Budget agreed") }
    }

    /// The event has a recap of another source, and this recording's own
    /// waits: the reason of a failed retry stays with the wait, no longer.
    func testTheReasonBesideAnotherSourcesRecapGoesWithTheWait() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt_1")
            try TestDatabase.insertMeetingRecap(db, eventID: "evt_1", sourceText: "pasted")
            try db.execute(sql: "UPDATE meeting_transcripts SET event_id = 'evt_1' WHERE id = 1")
        }
        try await markWaiting(pane)
        try await markWaiting(pane, "meeting.chapters")
        let (ticks, tick) = AsyncStream<Void>.makeStream()
        pane.waitPause = { for await _ in ticks { break } }
        var changes = 0
        pane.onChanged = { changes += 1 }
        pane.runner = recapAnswer(ok: false, error: "Waiting for power")
        pane.show(1)
        try await pane.press("Retry recap")
        await pane.until("the reason is shown", turns: 5_000) { pane.shows("Waiting for power") }
        await pane.settle()

        let before = changes
        try await pane.manager.dbPool.write { try $0.execute(sql: "DELETE FROM ai_local_state WHERE tag = 'meeting.chapters'") }
        tick.yield()
        await pane.until("the pane read the rows") { changes > before }
        await pane.settle()
        XCTAssertTrue(pane.shows(waitingLine))
        XCTAssertTrue(pane.shows("Waiting for power"), "the recap is still missing")

        try await pane.manager.dbPool.write {
            try $0.execute(sql: "DELETE FROM ai_local_state")
            try $0.execute(sql: "UPDATE meeting_transcripts SET summary_json = ? WHERE id = 1", arguments: [recapJSON])
        }
        // A look that the pane's restarted wait misses comes again, as every 15 s in the app.
        await pane.until("the line is gone", turns: 5_000) {
            tick.yield()
            return !pane.shows(waitingLine)
        }
        await pane.settle()
        XCTAssertFalse(pane.shows("Waiting for power"))
    }

    // MARK: - The event's page

    /// A run started on the recording's page ends while the event's is open.
    func testARecapMadeFromAnotherScreenReachesTheEventsPage() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt_1")
            try db.execute(sql: "UPDATE meeting_transcripts SET event_id = 'evt_1' WHERE id = 1")
        }
        pane.showEvent("evt_1")
        await pane.until("the recording is listed", turns: 5_000) { pane.shows("Recordings") }
        try await pane.manager.dbPool.write {
            try TestDatabase.insertMeetingRecap($0, eventID: "evt_1", transcriptID: 1, recapJSON: recapJSON)
        }
        await endARetry(pane)
        await pane.until("the recap is shown", turns: 5_000) { pane.shows("Agreed on dates") }
    }

    /// A result that arrives reads the page again; an action item that is in
    /// the notes already must not be offered a second time.
    func testAnAddedActionItemStaysAddedWhenThePageIsReadAgain() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt_1")
            try TestDatabase.insertMeetingRecap(db, eventID: "evt_1")
            try db.execute(sql: "UPDATE meeting_transcripts SET event_id = 'evt_1' WHERE id = 1")
        }
        pane.showEvent("evt_1")
        try await pane.press("+ to notes")
        await pane.until("the item is marked", turns: 5_000) { pane.shows("Added") }
        await endARetry(pane)
        await pane.settle()
        XCTAssertTrue(pane.shows("Added"))
        XCTAssertEqual(pane.button("+ to notes"), .absent)
    }

    /// Two quick clicks, or a page that is behind: the item is in the notes.
    func testAnActionItemAlreadyInTheNotesIsNotAddedAgain() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt_1")
            try TestDatabase.insertMeetingRecap(db, eventID: "evt_1")
        }
        pane.showEvent("evt_1")
        await pane.until("the item is offered", turns: 5_000) { pane.button("+ to notes") == .enabled }
        try await pane.manager.dbPool.write {
            _ = try MeetingNoteQueries.create($0, eventID: "evt_1", type: .note, text: "ship it", sortOrder: 0)
        }
        try await pane.press("+ to notes")
        await pane.until("the item is marked", turns: 5_000) { pane.shows("Added") }
        let notes = try await pane.manager.dbPool.read { try MeetingNoteQueries.fetchForEvent($0, eventID: "evt_1") }
        XCTAssertEqual(notes.map(\.text), ["ship it"])
    }

    /// The recordings under an event, a private one and an ordinary one. The
    /// text of a recording is read when its row opens.
    func testThePrivateRecordingUnderAnEventOffersNoRecap() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write { db in
            try TestDatabase.insertCalendarEvent(db, id: "evt_1")
            try db.execute(sql: """
                UPDATE meeting_transcripts SET event_id = 'evt_1', private = (id = 2), duration_sec = id * 900,
                    created_at = '2026-12-24T1' || id || ':00:00Z',
                    transcript_text = CASE id WHEN 1 THEN 'The budget is agreed.' ELSE 'Between us only.' END
                """)
        }
        pane.showEvent("evt_1")
        await pane.until("the recordings are listed", turns: 5_000) { pane.shows("Recordings") }
        XCTAssertTrue(pane.shows("Private recording"))
        XCTAssertFalse(pane.shows("Between us only."))

        try pane.toggleRow(0) // the newest first: the private one
        await pane.until("the private text is shown", turns: 5_000) { pane.shows("Between us only.") }
        XCTAssertTrue(pane.shows(PrivateRecordingCopy.notSentToAI))
        XCTAssertEqual(pane.button("Retry recap"), .absent)
        XCTAssertFalse(pane.shows("The budget is agreed."))

        try pane.toggleRow(1)
        await pane.until("the ordinary text is shown", turns: 5_000) { pane.shows("The budget is agreed.") }
        XCTAssertEqual(pane.button("Retry recap"), .enabled)
        try await pane.saveShots("event-recordings", height: 620)
    }

    /// Another screen's retry of recording 1, run to its end.
    private func endARetry(_ pane: Pane) async {
        let center = pane.appState.transcriptRecapCenter
        center.retry(transcriptID: 1, service: service(recapAnswer(ok: true)), hasOwnRecap: false) { false }
        await pane.until("the retry ended") { center.ended[1] == 1 }
    }

    func testAPrivateRecordingShowsNoWaitingLine() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await markWaiting(pane)
        try await pane.manager.dbPool.write { try $0.execute(sql: "UPDATE meeting_transcripts SET private = 1 WHERE id = 1") }
        pane.show(1)
        await pane.until("the recap area is shown", turns: 5_000) { pane.shows("No recap yet") }
        XCTAssertFalse(pane.shows(waitingLine))
    }

    /// The answers of a pressed action that found the local model away.
    func testPressedChaptersAndNotesShowTheReason() async throws {
        let pane = try await Pane()
        defer { pane.close() }
        try await pane.manager.dbPool.write {
            try $0.execute(sql: """
                UPDATE meeting_transcripts SET summary_json = ?, segments_json = ? WHERE id = 1
                """, arguments: [recapJSON, segmentsJSON])
        }
        try await markWaiting(pane, "meeting.chapters")
        let refusal = "2026/12/24 10:00:00 a log line\nLocal server isn't running\n"
        pane.runner = FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: refusal))
        pane.show(1)
        await pane.until("the chapters' line is shown", turns: 5_000) { pane.shows("Chapters are waiting for the local model") }
        XCTAssertFalse(pane.shows(waitingLine))
        XCTAssertTrue(pane.shows("Agreed on dates"))
        try await pane.press("Generate chapters")
        await pane.until("the chapters' reason is shown", turns: 5_000) { pane.shows("Local server isn't running") }

        try await pane.open(.notes)
        try await pane.press("Generate")
        await pane.until("the notes' reason is shown", turns: 5_000) { pane.shows("Local server isn't running") }
    }
}
