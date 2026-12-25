import AppKit
import DesignKit
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The search over recordings in the Meetings tab, on `RecordingSearchModel`.
@MainActor
final class RecordingSearchViewTests: XCTestCase {
    private typealias SearchButton = InspectableView<ViewType.Button>

    private let reads = ViewReads()
    private var window: NSWindow?

    override func tearDown() async throws {
        window?.close()
        window = nil
    }

    // MARK: Opening and closing

    func testMagnifierOpensAndClosesTheSearch() async throws {
        let appState = try await connectedApp()
        let search = try XCTUnwrap(appState.recordingSearch)
        let tab = CalendarEventsView().environment(appState)
        XCTAssertThrowsError(try tab.inspect().find(RecordingSearchView.self))

        try button("Search recordings", in: tab).tap()
        XCTAssertTrue(search.isOpen)
        XCTAssertNoThrow(try tab.inspect().find(RecordingSearchView.self))
        XCTAssertNoThrow(try tab.inspect().find(SearchField.self))

        search.text = "launch"
        try button("Search recordings", in: tab).tap()
        XCTAssertFalse(search.isOpen)
        XCTAssertEqual(search.text, "")
        XCTAssertThrowsError(try tab.inspect().find(RecordingSearchView.self))
        await search.settle()
    }

    /// The no-calendar layout shows the same view with the search closed.
    func testAClosedSearchHasNoFieldRow() async throws {
        reads.add(1, "One")
        let model = makeModel()
        await model.refresh()
        let view = RecordingSearchView(model: model, onOpenEvent: nil).environment(AppState.isolated())
        XCTAssertThrowsError(try view.inspect().find(SearchField.self))
        XCTAssertThrowsError(try view.inspect().find(button: "Filter"))
        XCTAssertNoThrow(try view.inspect().find(text: "One"))
    }

    func testEscClosesThePopoverFirstThenTheSearch() async {
        let model = await openModel()
        var isFilterShown = true
        RecordingSearchView.escape(isFilterShown: &isFilterShown, model: model)
        XCTAssertFalse(isFilterShown)
        XCTAssertTrue(model.isOpen)

        RecordingSearchView.escape(isFilterShown: &isFilterShown, model: model)
        XCTAssertFalse(model.isOpen)
        await model.settle()
    }

    /// Esc is pressed in the search field, which takes the keyboard on opening.
    func testEscInTheFieldClosesTheSearch() async throws {
        let model = await openModel()
        let host = host(RecordingSearchView(model: model, onOpenEvent: nil).environment(AppState.isolated()))
        // The field asks for the keyboard one main-queue turn after it is added.
        await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } }
        let field = try XCTUnwrap(Self.views(PlainTextField.self, in: host).first)
        XCTAssertEqual(field.placeholderString, "Word, person or title")
        let editor = try XCTUnwrap(field.currentEditor(), "the field has the keyboard")
        editor.doCommand(by: #selector(NSResponder.cancelOperation(_:)))
        XCTAssertFalse(model.isOpen)
        await model.settle()
    }

    /// The keyboard was in the recording's screen, which is gone now.
    func testClosingTheRecordingGivesTheKeyboardBackToTheField() async throws {
        reads.add(1, "One")
        let model = await openModel()
        let view = searchView(model)
        let host = host(view)
        await until("the field has the keyboard", in: host) { self.field(in: host)?.currentEditor() != nil }

        for isDelete in [false, true] {
            model.openRecordingID = 1
            let pane = try view.inspect().find(RecordingDetailView.self).actualView()
            window?.makeFirstResponder(nil)
            XCTAssertNil(field(in: host)?.currentEditor())
            if isDelete { pane.onDeleted() } else { pane.onClose?() }
            await until("the field has it again", in: host) { self.field(in: host)?.currentEditor() != nil }
        }
        // SwiftUI routes Esc by the focus of its last update, so a press may need one more.
        await until("Esc closes the search", in: host, turns: 5000) {
            self.field(in: host)?.currentEditor()?.doCommand(by: #selector(NSResponder.cancelOperation(_:)))
            return !model.isOpen
        }
        await model.settle()
    }

    /// A delete ends later than its press: the owner may be typing in the chat by then.
    func testADeleteLeavesTheKeyboardInAnotherTextInput() async throws {
        reads.add(1, "One")
        let model = await openModel()
        model.openRecordingID = 1
        let view = searchView(model)
        let host = host(HStack {
            view
            TextEditor(text: .constant("A message")).frame(width: 60)
        })
        let composer = try XCTUnwrap(Self.views(NSTextView.self, in: host).first { $0.string == "A message" })
        await until("the field has the keyboard", in: host) { self.field(in: host)?.currentEditor() != nil }
        window?.makeFirstResponder(composer)

        let pane = try view.inspect().find(RecordingDetailView.self).actualView()
        pane.onDeleted()
        await until("the pane is closed", in: host) { !self.isRecordingPaneShown(in: host) }
        await turnOfTheMainQueue()
        XCTAssertTrue(window?.firstResponder === composer)
        await model.settle()
    }

    /// The text of the closing pane goes away with it, so it does not count.
    func testOnlyATextOutsideThePaneHoldsTheKeyboard() throws {
        let keyboard = PaneKeyboard()
        let host = host(HStack(spacing: 0) {
            TextEditor(text: .constant("Outside")).frame(width: 300)
            TextEditor(text: .constant("Inside")).frame(width: 300).background(PaneKeyboardProbe(keyboard: keyboard))
        })
        let window = try XCTUnwrap(window)
        XCTAssertFalse(keyboard.isInATextOutsideThePane(in: window), "no text has it")
        for (text, isOutside) in [("Outside", true), ("Inside", false)] {
            window.makeFirstResponder(Self.views(NSTextView.self, in: host).first { $0.string == text })
            XCTAssertEqual(keyboard.isInATextOutsideThePane(in: window), isOutside, text)
        }
        // The hosting view takes the keyboard for buttons, which is no typing.
        window.makeFirstResponder(host)
        XCTAssertFalse(keyboard.isInATextOutsideThePane(in: window))
    }

    func testTabSwitchKeepsTheSearch() async throws {
        let appState = try await connectedApp()
        let search = try XCTUnwrap(appState.recordingSearch)
        try button("Search recordings", in: CalendarEventsView().environment(appState)).tap()
        search.text = "launch"
        search.filters.when = .days7
        await search.settle()

        let second = CalendarEventsView().environment(appState)
        XCTAssertEqual(try second.inspect().find(RecordingSearchView.self).actualView().model.text, "launch")
        XCTAssertNoThrow(try button("Remove filter: Last 7 days", in: second))
    }

    // MARK: Refresh

    func testRefreshOnAppearShowsARecordingSavedMeanwhile() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { try TestDatabase.insertMeetingTranscript($0, id: 1, title: "One") }
        let model = RecordingSearchModel(readers: .live(pool))
        model.open()
        await model.settle()
        XCTAssertEqual(ids(model), [1])

        try await pool.write { try TestDatabase.insertMeetingTranscript($0, id: 2, title: "Two") }
        _ = host(RecordingSearchView(model: model, onOpenEvent: nil).environment(AppState.isolated()))
        await untilObserved { self.ids(model).contains(2) }
        await model.settle()
    }

    func testTheRefreshOnAppearLeavesTheErrorOnScreen() async {
        reads.fail("list")
        let model = await openModel()
        reads.hold("list")
        _ = host(RecordingSearchView(model: model, onOpenEvent: nil).environment(AppState.isolated()))
        await reads.untilHeld("list")
        XCTAssertEqual(model.state, .failed)
        reads.release("list")
        await model.settle()
    }

    func testClearingTheTextKeepsTheSearchAndTheFilters() async throws {
        let model = await openModel()
        model.text = "launch"
        model.filters.when = .days7
        try button("Clear the text", in: searchView(model)).tap()
        XCTAssertEqual(model.text, "")
        XCTAssertEqual(model.filters.when, .days7)
        XCTAssertTrue(model.isOpen)
        XCTAssertThrowsError(try button("Clear the text", in: searchView(model)))
        await model.settle()
    }

    // MARK: Rows

    func testAPressOnARowOpensItAndMarksIt() async throws {
        reads.add(1, "Launch review", notes: "launch banner")
        let model = await openModel()
        model.text = "launch"
        await model.settle()
        let view = searchView(model)
        XCTAssertThrowsError(try view.inspect().find(RecordingDetailView.self))

        let row = try view.inspect().find(MeetingRecordingRow.self)
        XCTAssertNoThrow(try row.find(text: "Notes: launch banner"))
        try row.find(ViewType.Button.self, relation: .parent).tap()
        XCTAssertEqual(model.openRecordingID, 1)
        XCTAssertEqual(try view.inspect().find(RecordingDetailView.self).actualView().transcriptID, 1)
        XCTAssertTrue(try view.inspect().find(MeetingRecordingRow.self).actualView().isSelected)
    }

    /// A match may end inside a Character: a joiner is not part of the word.
    func testHighlightCoversTheWholeWordWithAJoiner() throws {
        let text = "the launch\u{200D} moves"
        let match = try XCTUnwrap(RecordingSearch.matches(in: text, words: ["launch"]).first)
        XCTAssertEqual(String(text.unicodeScalars[match]), "launch")

        let pieces = RecordingHighlight.pieces(of: text, matches: [match])
        XCTAssertEqual(pieces.map(\.text), ["the ", "launch\u{200D}", " moves"])
        XCTAssertEqual(pieces.map(\.isMatch), [false, true, false])

        let marked = RecordingHighlight.text(text, matches: [match])
        XCTAssertEqual(String(marked.characters), text)
        let yellow = marked.runs.filter { $0.backgroundColor != nil }.map { String(marked[$0.range].characters) }
        XCTAssertEqual(yellow, ["launch\u{200D}"])
        XCTAssertNoThrow(try probe.render(Text(marked), XCTUnwrap(NSAppearance(named: .aqua))))
    }

    func testHighlightAtBothEndsAndWithoutAMatch() {
        let text = "launch at launch"
        let matches = RecordingSearch.matches(in: text, words: ["launch"])
        XCTAssertEqual(RecordingHighlight.pieces(of: text, matches: matches).map(\.text), ["launch", " at ", "launch"])
        XCTAssertEqual(RecordingHighlight.pieces(of: text, matches: []).map(\.text), [text])
        XCTAssertTrue(RecordingHighlight.pieces(of: "", matches: []).isEmpty)
    }

    // MARK: Filters

    func testChipRemovesOnlyItsFilter() async throws {
        let model = await openModel()
        model.filters.when = .days30
        model.filters.person = "Anna Smith"
        model.filters.only = [.withNotes, .withRecap]
        let view = searchView(model)

        try button("Remove filter: Anna Smith", in: view).tap()
        XCTAssertNil(model.filters.person)
        XCTAssertEqual(model.filters.when, .days30)
        XCTAssertEqual(model.filters.only, [.withNotes, .withRecap])

        try button("Remove filter: With notes", in: view).tap()
        XCTAssertEqual(model.filters.only, [.withRecap])
        XCTAssertEqual(model.filters.when, .days30)
        await model.settle()
    }

    func testFilterWindowSetsEveryPart() async throws {
        reads.people = ["Anna Smith", "Bob Lee"]
        reads.add(1, "One")
        let model = await openModel()
        await model.loadPeople()
        let popover = RecordingFilterPopover(model: model)

        try popover.inspect().find(button: "30 days").tap()
        try popover.inspect().find(button: "Anna Smith").tap()
        try popover.inspect().find(button: "No meeting").tap()
        XCTAssertEqual(model.filters, RecordingSearchFilters(when: .days30, person: "Anna Smith", only: [.noMeeting]))

        try popover.inspect().find(button: "Any time").tap()
        try popover.inspect().find(button: "Anna Smith").tap()
        try popover.inspect().find(button: "No meeting").tap()
        XCTAssertTrue(model.filters.isEmpty)

        try popover.inspect().find(button: "Pick a day…").tap()
        guard case .day = model.filters.when else { return XCTFail("no day") }
        XCTAssertNoThrow(try popover.inspect().find(ViewType.DatePicker.self))
        await model.settle()
    }

    func testPeopleSuggestions() {
        let names = ["Anna Smith", "Bob Lee", "Joanna Ray"]
        XCTAssertEqual(RecordingFilterPopover.suggestions(names, typed: " ann ", chosen: nil), ["Anna Smith", "Joanna Ray"])
        XCTAssertEqual(RecordingFilterPopover.suggestions(names, typed: "", chosen: "Bob Lee"), ["Anna Smith", "Joanna Ray"])
        XCTAssertEqual(RecordingFilterPopover.suggestions(names, typed: "zzz", chosen: nil), [])
    }

    func testFailedPeopleReadShowsTryAgainOnlyInThePersonPart() async throws {
        reads.add(1, "One", notes: "x")
        reads.people = ["Anna Smith"]
        reads.fail("people")
        let model = await openModel()
        await model.loadPeople()
        let popover = RecordingFilterPopover(model: model)
        XCTAssertNoThrow(try popover.inspect().find(text: "Couldn't load people"))
        XCTAssertEqual(try popover.inspect().findAll(ViewType.Button.self) { button in
            try button.labelView().text().string() == "Try again"
        }.count, 1)

        try popover.inspect().find(button: "7 days").tap()
        try popover.inspect().find(button: "With notes").tap()
        XCTAssertEqual(model.filters, RecordingSearchFilters(when: .days7, only: [.withNotes]))
        await model.settle()
        XCTAssertNotEqual(model.state, .failed)

        reads.recover()
        try popover.inspect().find(button: "Try again").tap()
        await untilObserved { model.people == .names(["Anna Smith"]) }
        XCTAssertEqual(reads.count("people"), 2)
        XCTAssertThrowsError(try popover.inspect().find(button: "Try again"))
    }

    // MARK: States

    func testFailedSearchOffersTryAgain() async throws {
        reads.add(1, "One")
        reads.fail("list")
        let model = await openModel()
        let view = searchView(model)
        XCTAssertNoThrow(try view.inspect().find(text: "Couldn't search recordings"))
        XCTAssertThrowsError(try view.inspect().find(text: "No recordings match"))

        reads.recover()
        try view.inspect().find(button: "Try again").tap()
        await untilObserved { model.state == .rows }
        XCTAssertNoThrow(try view.inspect().find(text: "One"))
        XCTAssertThrowsError(try view.inspect().find(button: "Try again"))
    }

    /// The last rows stay under the error.
    func testAFailedRefreshKeepsTheRowsAndOffersTryAgain() async throws {
        reads.add(1, "One")
        let model = await openModel()
        reads.fail("list")
        await model.refresh(quietly: true)
        let view = searchView(model)
        XCTAssertNoThrow(try view.inspect().find(text: "Couldn't search recordings"))
        XCTAssertNoThrow(try view.inspect().find(text: "One"))

        reads.recover()
        try view.inspect().find(button: "Try again").tap()
        await untilObserved { model.state == .rows }
    }

    func testLoadingAndNothingFound() async throws {
        let model = makeModel()
        XCTAssertNoThrow(try searchView(model).inspect().find(text: "Loading recordings…"))
        await model.refresh()
        XCTAssertNoThrow(try searchView(model).inspect().find(text: "No recordings yet"))

        reads.add(1, "One")
        model.open()
        model.text = "pricing"
        await model.settle()
        XCTAssertNoThrow(try searchView(model).inspect().find(text: "No recordings match"))
        XCTAssertNoThrow(try searchView(model).inspect().find(button: "Ask AI"))
    }

    // MARK: Event links

    /// A link that comes while the tab is on screen: one mounted tab, so its
    /// first appearance cannot take the id.
    func testAnEventLinkClosesTheSearchAndSelectsTheEvent() async throws {
        let appState = try await connectedApp()
        let search = try XCTUnwrap(appState.recordingSearch)
        search.open()
        search.text = "launch"
        await search.settle()
        let tab = host(CalendarEventsView().environment(appState))
        XCTAssertFalse(isRecordingPaneShown(in: tab))

        appState.pendingCalendarEventID = "evt-acme"
        await until("the event's pane is open", in: tab) { self.isRecordingPaneShown(in: tab) }
        XCTAssertFalse(search.isOpen)
        XCTAssertNil(appState.pendingCalendarEventID)
        await search.settle()
    }

    func testOpenEventInARecordingClosesTheSearch() async throws {
        let (appState, search) = try await appWithAnOpenRecording()
        let tab = host(CalendarEventsView().environment(appState))
        try await withAccessibility {
            try await pressEventLink(in: tab)
            await until("the search is closed", in: tab) { !search.isOpen }
        }
        XCTAssertNil(search.openRecordingID)
        XCTAssertNil(appState.pendingCalendarEventID)
        await search.settle()
    }

    /// The recording's screen read its event once. Since then a sync removed the
    /// event, or it cannot be read: nothing closes, and the tab says why.
    func testOpenEventThatIsGoneKeepsTheSearchAndTheRecording() async throws {
        let (appState, search) = try await appWithAnOpenRecording()
        let pool = try XCTUnwrap(appState.databaseManager).dbPool
        search.text = "launch"
        await search.settle()
        let tab = host(CalendarEventsView().environment(appState))
        func assertKept(_ message: String, line: UInt = #line) async {
            await until("the message", in: tab, turns: 5000) { Self.element(message, in: tab) != nil }
            XCTAssertTrue(search.isOpen, line: line)
            XCTAssertEqual(search.text, "launch", line: line)
            XCTAssertEqual(search.openRecordingID, 1, line: line)
        }
        try await withAccessibility {
            await untilLinkIsShown(in: tab)
            try await pool.write { try $0.execute(sql: "ALTER TABLE calendar_events RENAME TO moved_events") }
            try await pressEventLink(in: tab)
            await assertKept("Couldn't open the event.")

            try await pool.write { try $0.execute(sql: "ALTER TABLE moved_events RENAME TO calendar_events") }
            try await pool.write { try $0.execute(sql: "DELETE FROM calendar_events") }
            try await pressEventLink(in: tab)
            await assertKept("This event is no longer in your calendar.")
        }
        await search.settle()
    }

    /// The owner went on while the event was read: the answer changes nothing.
    func testAnEventReadThatEndsLateChangesNothing() async throws {
        let (appState, search) = try await appWithAnOpenRecording()
        let read = HeldEventRead()
        let tab = host(CalendarEventsView(readEventLink: read.read).environment(appState))
        try await withAccessibility {
            try await pressEventLink(in: tab)
            await read.untilHeld()
            search.closeRecording()
            read.release()
            await until("the read has ended", in: tab) { read.hasEnded }
            await turnOfTheMainQueue()
            XCTAssertTrue(search.isOpen)

            // The tab is left while the event is read.
            search.openRecordingID = 1
            try await pressEventLink(in: tab)
            await read.untilHeld()
            window?.contentView = NSView()
            read.release()
            await until("the read has ended") { read.hasEnded }
            await turnOfTheMainQueue()
        }
        XCTAssertTrue(search.isOpen)
        XCTAssertEqual(search.openRecordingID, 1)
        await search.settle()
    }

    private func appWithAnOpenRecording() async throws -> (AppState, RecordingSearchModel) {
        let appState = try await connectedApp()
        let search = try XCTUnwrap(appState.recordingSearch)
        search.open()
        await search.settle()
        search.openRecordingID = 1
        return (appState, search)
    }

    private static let eventLinkTitle = "Linked to: Acme roadmap sync"

    private func untilLinkIsShown(in tab: NSView) async {
        await until("the event's link is shown", in: tab, turns: 5000) {
            Self.element(Self.eventLinkTitle, in: tab) != nil
        }
    }

    private func pressEventLink(in tab: NSView) async throws {
        await untilLinkIsShown(in: tab)
        let link = try XCTUnwrap(Self.element(Self.eventLinkTitle, in: tab))
        XCTAssertEqual(link.accessibilityPerformPress?(), true)
    }

    private func turnOfTheMainQueue() async {
        await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } }
    }

    /// Only an id is known and its event is gone, or cannot be read: the tab
    /// says so and leaves the search as it is.
    func testAnEventThatCannotBeOpenedShowsWhy() async throws {
        let appState = try await connectedApp()
        let pool = try XCTUnwrap(appState.databaseManager).dbPool
        let search = try XCTUnwrap(appState.recordingSearch)
        search.open()
        await search.settle()
        let tab = host(CalendarEventsView().environment(appState))
        let gone = "This event is no longer in your calendar."
        let failed = "Couldn't open the event."

        try await withAccessibility {
            appState.pendingCalendarEventID = "evt-gone"
            await until("the missing event is named", in: tab, turns: 5000) { Self.element(gone, in: tab) != nil }
            XCTAssertTrue(search.isOpen)
            XCTAssertNil(appState.pendingCalendarEventID)

            try await pool.write { try $0.execute(sql: "ALTER TABLE calendar_events RENAME TO moved_events") }
            appState.pendingCalendarEventID = "evt-acme"
            await until("the failed read is named", in: tab, turns: 5000) { Self.element(failed, in: tab) != nil }
            XCTAssertTrue(search.isOpen)

            try await pool.write { try $0.execute(sql: "ALTER TABLE moved_events RENAME TO calendar_events") }
            appState.pendingCalendarEventID = "evt-acme"
            await until("the event is open", in: tab) { !search.isOpen }
            await until("the message is gone", in: tab, turns: 5000) { Self.element(failed, in: tab) == nil }
        }
        await search.settle()
    }

    // MARK: Writes

    func testAnEditRefreshesTheRowsAndThePeople() async throws {
        reads.people = ["Speaker 2"]
        reads.add(1, "One")
        let model = await openModel()
        await model.loadPeople()
        model.openRecordingID = 1
        let pane = try searchView(model).inspect().find(RecordingDetailView.self).actualView()

        // The same recording: a new one would read the people by itself.
        reads.people = ["Anna Smith"]
        reads.remove(1)
        reads.add(1, "New name")
        pane.onChanged()
        await until("the new name is read") { model.sections.first?.rows.first?.item.title == "New name" }
        await until("the people are read") { model.people == .names(["Anna Smith"]) }
        XCTAssertEqual(model.openRecordingID, 1)
        await model.settle()
    }

    func testADeleteClosesItsPaneAndRefreshesTheRows() async throws {
        reads.add(1, "One")
        reads.add(2, "Two")
        let model = await openModel()
        model.openRecordingID = 1
        let pane = try searchView(model).inspect().find(RecordingDetailView.self).actualView()

        reads.remove(1)
        pane.onDeleted()
        XCTAssertNil(model.openRecordingID)
        await until("the delete is read") { self.ids(model) == [2] }
        await model.settle()
    }

    func testASavedTranscriptRefreshesTheRows() async throws {
        reads.add(1, "One")
        let model = await openModel()
        let appState = AppState.isolated()
        reads.hold("pause")
        let view = host(searchView(model, in: appState))
        await reads.untilHeld("pause")

        reads.add(2, "Two")
        appState.meetingRecorderCenter.transcriptSaved()
        await until("the new recording is shown", in: view) { self.ids(model) == [2, 1] }
        await model.settle()
        reads.endPause()
    }

    /// Other processes write recordings too: the rows are read again after each pause.
    func testTheRowsAreReadAgainAfterEachPause() async throws {
        reads.add(1, "One")
        let model = await openModel()
        reads.hold("pause")
        let view = host(searchView(model, in: AppState.isolated()))
        await reads.untilHeld("pause")

        for id in Int64(2)...3 {
            reads.add(id, "New")
            reads.hold("pause")
            reads.release("pause")
            await until("the rows are read again", in: view) { self.ids(model).contains(id) }
            await reads.untilHeld("pause")
        }
        reads.endPause()
        await model.settle()
    }

    /// The write ends after the search closed and the schedule was read.
    func testAWriteThatEndsAfterTheSearchClosedReachesTheSchedule() async throws {
        let appState = try await connectedApp()
        let pool = try XCTUnwrap(appState.databaseManager).dbPool
        try await pool.write { try TestDatabase.insertMeetingTranscript($0, id: 2, title: "Banner note") }
        let search = try XCTUnwrap(appState.recordingSearch)
        search.open()
        await search.settle()
        search.openRecordingID = 2
        let view = CalendarEventsView().environment(appState)
        let pane = try view.inspect().find(RecordingDetailView.self).actualView()
        let tab = host(view)

        try await withAccessibility {
            search.close()
            await until("the schedule is back", in: tab, turns: 5000) {
                self.field(in: tab) == nil && Self.element("Banner note", in: tab) != nil
            }

            try await pool.write { try $0.execute(sql: "UPDATE meeting_transcripts SET title = 'New name' WHERE id = 2") }
            pane.onChanged()
            await until("the new name is shown", in: tab, turns: 5000) { Self.element("New name", in: tab) != nil }

            try await pool.write { try $0.execute(sql: "DELETE FROM meeting_transcripts WHERE id = 2") }
            pane.onDeleted()
            await until("the row is gone", in: tab, turns: 5000) { Self.element("New name", in: tab) == nil }
        }
        await search.settle()
    }

    // MARK: Long names

    func testLongNamesAreCutInTheFilterWindow() async throws {
        let long = String(repeating: "Anna Smith ", count: 12)
        XCTAssertGreaterThan(width(ToggleChip(title: long, state: .off) {}), 400)
        XCTAssertLessThanOrEqual(
            width(ToggleChip(title: long, state: .off, maxTitleWidth: 120) {}), 120 + 2 * Spacing.regular)

        reads.people = [long, "Bob Lee"]
        reads.add(1, "One")
        let model = await openModel()
        await model.loadPeople()
        let popover = RecordingFilterPopover(model: model)
        // The window's 330 points without its side padding.
        let room = 330 - 2 * Spacing.medium
        XCTAssertLessThanOrEqual(width(try personChip(long, in: popover)), room, "a suggestion")
        model.filters.person = long
        XCTAssertLessThanOrEqual(width(try personChip(long, in: popover)), room, "the chosen person")
        await model.settle()
    }

    private func personChip(_ name: String, in popover: RecordingFilterPopover) throws -> ToggleChip {
        let chips = try popover.inspect().findAll(ToggleChip.self)
        return try XCTUnwrap(chips.first { (try? $0.find(text: name)) != nil }).actualView()
    }

    private func width(_ chip: ToggleChip) -> CGFloat { NSHostingView(rootView: chip).fittingSize.width }

    // MARK: Ask AI

    func testAskAIPrefillsAndSendsNothing() async throws {
        let (appState, chat) = try await chatApp()
        chat.composer.draft = "My draft"
        reads.add(1, "Launch review", notes: "secret notes")
        let model = await openModel()
        model.text = "launch"
        model.filters.person = "Anna Smith"
        await model.settle()

        let view = RecordingSearchView(model: model, onOpenEvent: nil).environment(appState)
        try button("Ask AI", in: view).tap()
        XCTAssertTrue(appState.isHelpChatShown)
        XCTAssertEqual(chat.composer.draft, "My draft\nFind in my meeting recordings: launch. Person: Anna Smith.")
        XCTAssertNil(chat.conversationID, "a send creates the chat")
        await chat.conversation.stop()
    }

    /// Nothing typed and nothing chosen: the chat opens and the draft is untouched.
    func testAskAIWithNothingToAskOnlyOpensTheChat() async throws {
        let (appState, chat) = try await chatApp()
        chat.composer.draft = "My draft"
        reads.add(1, "One")
        let model = await openModel()
        let view = RecordingSearchView(model: model, onOpenEvent: nil).environment(appState)
        for _ in 1...2 {
            try button("Ask AI", in: view).tap()
            XCTAssertTrue(appState.isHelpChatShown)
            XCTAssertEqual(chat.composer.draft, "My draft")
        }
        await chat.conversation.stop()
    }

    func testAskAIIsHiddenWithThePrivateFilter() async throws {
        let model = await openModel()
        model.text = "pricing"
        await model.settle()
        let view = searchView(model)
        XCTAssertEqual(try askAIButtons(in: view), 2, "in the options row and under nothing found")

        model.filters.only = [.isPrivate]
        await model.settle()
        XCTAssertNoThrow(try view.inspect().find(text: "No recordings match"))
        XCTAssertEqual(try askAIButtons(in: view), 0)
    }

    // MARK: Helpers

    private let probe = ViewRenderProbe(size: NSSize(width: 1000, height: 600))

    private func makeModel() -> RecordingSearchModel { RecordingSearchModel(readers: reads.readers) }

    /// An open search that has read the archive.
    private func openModel() async -> RecordingSearchModel {
        let model = makeModel()
        model.open()
        await model.settle()
        return model
    }

    private func searchView(_ model: RecordingSearchModel) -> some View {
        RecordingSearchView(model: model, onOpenEvent: nil).environment(AppState.isolated())
    }

    /// Its pause between two refreshes is the "pause" of `reads`.
    private func searchView(_ model: RecordingSearchModel, in appState: AppState) -> some View {
        RecordingSearchView(model: model, onOpenEvent: nil, pause: reads.pause).environment(appState)
    }

    private func field(in host: NSView) -> PlainTextField? { Self.views(PlainTextField.self, in: host).first }

    private func ids(_ model: RecordingSearchModel) -> [Int64] {
        model.sections.flatMap { $0.rows.map(\.id) }
    }

    private func button(_ label: String, in view: some View) throws -> SearchButton {
        try view.inspect().find(ViewType.Button.self) { try $0.accessibilityLabel().string() == label }
    }

    private func askAIButtons(in view: some View) throws -> Int {
        try view.inspect().findAll(ViewType.Button.self) { button in
            !button.findAll(ViewType.Text.self) { try $0.string().hasPrefix("Ask AI") }.isEmpty
        }.count
    }

    /// The tab with a connected calendar, one event and one recording.
    private func connectedApp() async throws -> AppState {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let start = Date().addingTimeInterval(3600)
        let iso = ISO8601DateFormatter()
        try await manager.dbPool.write { db in
            try TestDatabase.insertCalendarAccount(db)
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-acme", title: "Acme roadmap sync",
                startTime: iso.string(from: start), endTime: iso.string(from: start.addingTimeInterval(1800)))
            try TestDatabase.insertMeetingTranscript(db, id: 1, eventID: "evt-acme", title: "Acme launch review")
        }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        appState.initCalendar(dbPool: manager.dbPool)
        addTeardownBlock { @MainActor in appState.calendarViewModel?.stopObserving() }
        appState.initCalendarAccounts(dbPool: manager.dbPool)
        await appState.calendarAccountsViewModel?.refreshAsync()
        return appState
    }

    /// An app whose chat may not start the daemon.
    private func chatApp() async throws -> (AppState, ChatViewModel) {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        let client = appState.ensureChatClient(manager)
        await client.holdForStop(true)
        addTeardownBlock { await client.close() }
        appState.ensureChatViewModels()
        return (appState, try XCTUnwrap(appState.chatViewModel))
    }

    /// The Recap, Notes, Transcript and Chat tabs of a recording are on screen.
    private func isRecordingPaneShown(in host: NSView) -> Bool {
        Self.views(NSSegmentedControl.self, in: host).contains { $0.segmentCount == 4 }
    }

    /// Lets the main actor run until `condition` holds. It counts turns, not time.
    private func until(
        _ name: String, in host: NSView? = nil, turns: Int = 200_000, _ condition: () -> Bool
    ) async {
        for _ in 0..<turns {
            if condition() { return }
            host?.layoutSubtreeIfNeeded()
            await Task.yield()
        }
        XCTFail("never happened: \(name)")
    }

    /// SwiftUI builds its accessibility tree only for an assistive client, which
    /// the app-wide switch stands in for.
    private func withAccessibility(_ body: () async throws -> Void) async rethrows {
        func set(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
        }
        set(true)
        defer { set(false) }
        try await body()
    }

    /// The first element whose label or value holds `text`.
    private static func element(_ text: String, in root: AnyObject) -> AnyObject? {
        let label: String? = root.accessibilityLabel?()
        // Two protocols declare `accessibilityValue()`, so it is called by name.
        let read = #selector(NSAccessibilityProtocol.accessibilityValue)
        let value = root.responds(to: read) ? root.perform(read)?.takeUnretainedValue() as? String : nil
        if [label, value].contains(where: { $0?.contains(text) == true }) { return root }
        for child in root.accessibilityChildren?() ?? [] {
            if let found = element(text, in: child as AnyObject) { return found }
        }
        return nil
    }

    /// Mounts `view` in a window that is never shown.
    private func host(_ view: some View) -> NSView {
        let host = NSHostingView(rootView: view)
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 600), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        self.window = window
        host.layoutSubtreeIfNeeded()
        return host
    }

    private static func views<V: NSView>(_ type: V.Type, in view: NSView) -> [V] {
        (view as? V).map { [$0] } ?? view.subviews.flatMap { views(type, in: $0) }
    }
}

/// Reads of an event that wait until the test lets them end.
private final class HeldEventRead: @unchecked Sendable {
    private let lock = NSLock()
    private let signal = StateSignal()
    private var held: CheckedContinuation<Void, Never>?
    private var ended = false

    var hasEnded: Bool { lock.withLock { ended } }

    @Sendable func read(_ pool: DatabasePool, _ id: String) async throws -> CalendarQueries.EventLink? {
        await withCheckedContinuation { continuation in
            lock.withLock {
                ended = false
                held = continuation
            }
            signal.changed()
        }
        defer { lock.withLock { ended = true } }
        return try await pool.read { try CalendarQueries.fetchEventLink($0, id: id) }
    }

    func untilHeld() async { await signal.until { self.lock.withLock { self.held != nil } } }

    func release() {
        let waiting = lock.withLock {
            defer { held = nil }
            return held
        }
        waiting?.resume()
    }
}

/// An archive in memory whose reads can fail or wait.
private final class ViewReads: @unchecked Sendable {
    private struct Failure: Error {}

    private let lock = NSLock()
    private let signal = StateSignal()
    private var items: [RecordingListItem] = []
    private var notes: [Int64: String] = [:]
    private var names: [String] = []
    private var log: [String] = []
    private var failing: Set<String> = []
    private var toHold: Set<String> = []
    private var held: [String: CheckedContinuation<Void, Never>] = [:]

    /// In every recording.
    var people: [String] {
        get { lock.withLock { names } }
        set { lock.withLock { names = newValue } }
    }

    var readers: RecordingSearchReaders {
        RecordingSearchReaders(
            list: { try await self.read("list") { self.items } },
            fields: {
                try await self.read("fields") {
                    self.items.map { RecordingFields(id: $0.id, notes: self.notes[$0.id], attendees: []) }
                }
            },
            transcriptMatches: { _ in try await self.read("matches") { [] } },
            people: {
                try await self.read("people") {
                    self.items.map { RecordingPeople(id: $0.id, speakers: self.names, attendees: []) }
                }
            },
            transcript: { _ in nil })
    }

    private func read<Value>(_ name: String, _ value: () -> Value) async throws -> Value {
        let (answer, fails, holds) = lock.withLock {
            log.append(name)
            return (value(), failing.contains(name), toHold.remove(name) != nil)
        }
        if holds {
            await withCheckedContinuation { continuation in
                lock.withLock { held[name] = continuation }
                signal.changed()
            }
        }
        if fails { throw Failure() }
        return answer
    }

    func fail(_ name: String) { lock.withLock { _ = failing.insert(name) } }
    func recover() { lock.withLock { failing = [] } }
    func hold(_ name: String) { lock.withLock { _ = toHold.insert(name) } }
    func untilHeld(_ name: String) async {
        await signal.until { self.lock.withLock { self.held[name] != nil } }
    }
    func release(_ name: String) { lock.withLock { held.removeValue(forKey: name) }?.resume() }
    func count(_ name: String) -> Int { lock.withLock { log.filter { $0 == name }.count } }

    /// The wait between two refreshes. `endPause` makes it throw, which ends the loop.
    @Sendable func pause() async throws { try await read("pause") {} }
    func endPause() {
        fail("pause")
        lock.withLock { _ = toHold.remove("pause") }
        release("pause")
    }

    func remove(_ id: Int64) { lock.withLock { items.removeAll { $0.id == id } } }

    func add(_ id: Int64, _ title: String, notes text: String? = nil) {
        let item = RecordingListItem(
            id: id, eventID: nil, eventTitle: nil, title: title, durationSec: 60, langStats: "{}",
            createdAt: ISO8601DateFormatter().string(from: Date()), hasRecap: false, hasNotes: text != nil,
            snippet: "", isPrivate: false)
        lock.withLock {
            items.insert(item, at: 0)
            notes[id] = text
        }
    }
}
