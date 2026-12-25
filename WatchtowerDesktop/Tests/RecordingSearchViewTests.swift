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

    func testAnEventLinkClosesTheSearchAndSelectsTheEvent() async throws {
        let appState = try await connectedApp()
        let search = try XCTUnwrap(appState.recordingSearch)
        let listOnly = try render(appState)

        // From Home, while the search is open.
        search.open()
        search.text = "launch"
        appState.pendingCalendarEventID = "evt-acme"
        let fromHome = try render(appState)
        XCTAssertFalse(search.isOpen)
        XCTAssertNil(appState.pendingCalendarEventID)
        XCTAssertGreaterThan(try changedPixels(listOnly, fromHome), 20, "the event's pane is open")

        // From Open event in a recording.
        search.open()
        search.openRecordingID = 1
        await search.settle()
        let tab = CalendarEventsView().environment(appState)
        let recording = try tab.inspect().find(RecordingDetailView.self).actualView()
        XCTAssertEqual(recording.transcriptID, 1)
        let onOpenEvent = try XCTUnwrap(recording.onOpenEvent)
        onOpenEvent(try event(appState))
        let fromRecording = try render(appState)
        XCTAssertFalse(search.isOpen)
        XCTAssertNil(search.openRecordingID)
        XCTAssertNil(appState.pendingCalendarEventID)
        XCTAssertGreaterThan(try changedPixels(listOnly, fromRecording), 20, "the event's pane is open")
        await search.settle()
    }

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

    private func event(_ appState: AppState) throws -> CalendarQueries.EventLink {
        let pool = try XCTUnwrap(appState.databaseManager).dbPool
        return try XCTUnwrap(pool.read { try CalendarQueries.fetchEventLink($0, id: "evt-acme") })
    }

    private func render(_ appState: AppState) throws -> NSBitmapImageRep {
        try probe.render(CalendarEventsView().environment(appState), XCTUnwrap(NSAppearance(named: .aqua)))
    }

    /// Pixels that differ on the right, where the detail pane opens.
    private func changedPixels(_ one: NSBitmapImageRep, _ other: NSBitmapImageRep) throws -> Int {
        var changed = 0
        for x in stride(from: 700, to: 1000, by: 10) {
            for y in stride(from: 0, to: 600, by: 10) where try probe.pixel(one, x: x, y: y) != probe.pixel(other, x: x, y: y) {
                changed += 1
            }
        }
        return changed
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
                try await self.read("people") { self.items.map { RecordingPeople(id: $0.id, names: self.names) } }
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
