import Foundation
import GRDB
import Observation
import OSLog
import WatchtowerCore

/// The reads of the search in recordings; a test replaces them.
struct RecordingSearchReaders: Sendable {
    var list: @Sendable () async throws -> [RecordingListItem]
    var fields: @Sendable () async throws -> [RecordingFields]
    /// The recordings whose transcript has a word that begins with this one.
    var transcriptMatches: @Sendable (String) async throws -> Set<Int64>
    var people: @Sendable () async throws -> [RecordingPeople]
    var transcript: @Sendable (Int64) async throws -> String?

    static func live(_ pool: DatabasePool) -> Self {
        Self(
            list: { try await pool.read { try MeetingTranscriptQueries.fetchRecordingList($0, limit: nil) } },
            fields: { try await pool.read { try RecordingSearchQueries.fetchFields($0) } },
            transcriptMatches: { word in
                try await pool.read { try RecordingSearchQueries.transcriptMatches($0, word: word) }
            },
            people: { try await pool.read { try RecordingSearchQueries.fetchPeople($0) } },
            transcript: { id in try await pool.read { try RecordingSearchQueries.fetchTranscript($0, id: id) } })
    }
}

/// The search in recordings of the Meetings tab, and the list of recordings
/// shown when no calendar is connected. Owned by `AppState`, so it outlives a
/// tab switch. It only reads, and the reads and the matching run off the main
/// actor.
///
/// Every kind of read has a number that a newer read raises. A read whose number
/// is old when it ends is dropped, its error too: that is how a cancelled read
/// never shows as a failure.
@MainActor
@Observable
final class RecordingSearchModel {
    enum State: Equatable { case loading, rows, nothingFound, failed }
    enum People: Equatable { case notRead, loading, names([String]), failed }

    struct Row: Identifiable, Equatable {
        let item: RecordingListItem
        let titleMatches: [Range<String.Index>]
        /// The first match outside the title.
        var place: RecordingPlace?
        var id: Int64 { item.id }
    }

    /// One day; its id is the start of that day.
    struct Section: Identifiable, Equatable {
        let id: Date
        let label: String
        let rows: [Row]
    }

    private(set) var isOpen = false
    var text = "" {
        didSet {
            guard text != oldValue else { return }
            dropTranscriptPlaces()
            startSearch()
        }
    }
    var filters = RecordingSearchFilters() {
        didSet { if filters != oldValue { startSearch() } }
    }
    private(set) var state: State = .loading
    /// The last result. It stays while a newer one is read, and after a failure.
    private(set) var sections: [Section] = []
    private(set) var people: People = .notRead
    /// nil until the list was read: the no-calendar layout waits for it. A read
    /// that fails takes "no recordings" back.
    private(set) var hasRecordings: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The line over the list without a calendar waits for the list, or its failure.
    var showsNotice: Bool { hasRecordings != nil || state == .failed }
    var openRecordingID: Int64?
    /// Counts the finished writes of a recording's screen. One can finish after
    /// the search closed, so the schedule watches this and reads again.
    private(set) var writeTick = 0
    /// Counts the times the keyboard is to go back to the search field.
    private(set) var fieldFocusTick = 0
    /// The last tick leaves the keyboard to a text the owner types in.
    private(set) var fieldYieldsKeyboard = false
    /// The field takes the keyboard when it appears.
    private(set) var fieldTakesKeyboard = true

    @ObservationIgnored private let readers: RecordingSearchReaders
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let calendar: Calendar

    @ObservationIgnored private var searchNumber = 0
    @ObservationIgnored private var searchTask: Task<Void, Never>?
    /// The recordings of the last good read; typing searches in them.
    @ObservationIgnored private var archive: RecordingArchive?
    /// A refresh was asked for and no list has come since: the next search reads
    /// it, also when typing cancelled the refresh or the refresh failed.
    @ObservationIgnored private var needsArchive = true

    @ObservationIgnored private var peopleNumber = 0
    @ObservationIgnored private var peopleTask: Task<Void, Never>?
    @ObservationIgnored private var speakersByID: [Int64: Set<String>]?
    /// From the read that ended last, of the list or of the people: the filter
    /// follows every refresh, and finds each name it has just offered.
    @ObservationIgnored private var guestsByID: [Int64: [String]] = [:]
    /// The people were changed and not read since.
    @ObservationIgnored private var needsPeople = false
    /// The people read under way answers such a change; if it fails, the next
    /// refresh reads again. Other failed reads wait for the Filter window.
    @ObservationIgnored private var peopleReadIsOwed = false

    @ObservationIgnored private var placeNumber = 0
    @ObservationIgnored private var placeTask: Task<Void, Never>?
    /// The rows on screen, each with the number of its newest place read.
    @ObservationIgnored private var onScreen: [Int64: Int] = [:]
    /// The words of the last result, and its rows whose place is in the transcript.
    @ObservationIgnored private var foundWords: [String] = []
    @ObservationIgnored private var transcriptRows: Set<Int64> = []

    private static let log = Logger(subsystem: Constants.bundleID, category: "recording-search")

    init(readers: RecordingSearchReaders, now: @escaping () -> Date = Date.init, calendar: Calendar = .current) {
        self.readers = readers
        self.now = now
        self.calendar = calendar
    }

    /// Shows the search and reads the recordings again. An open recording stays.
    ///
    /// `takesKeyboard` false: it opened by itself, so the keyboard stays where it is.
    func open(takesKeyboard: Bool = true) {
        fieldTakesKeyboard = takesKeyboard
        isOpen = true
        if sections.isEmpty { state = .loading }
        needsArchive = true
        startSearch()
    }

    /// Hides the search and forgets what was typed, chosen and opened.
    func close() {
        isOpen = false
        text = ""
        filters = RecordingSearchFilters()
        openRecordingID = nil
    }

    /// The owner closed or deleted the open recording. The keyboard goes back to
    /// the field, or Esc would reach nothing. A delete ends later than its press,
    /// so then the field takes the keyboard only from a place where no one types.
    func closeRecording(afterDelete: Bool = false) {
        openRecordingID = nil
        fieldYieldsKeyboard = afterDelete
        fieldFocusTick += 1
    }

    /// A recording's screen changed or deleted its recording.
    func recordingWritten() { writeTick += 1 }

    /// Reads the recordings again. `peopleChanged`: a speaker may have been
    /// renamed, so the people are read again too, if they ever were.
    /// After a failure with no rows to keep, it shows that it is loading;
    /// `quietly` (nobody pressed Try again) leaves the error until rows come.
    func refresh(peopleChanged: Bool = false, quietly: Bool = false) async {
        if !quietly, state == .failed, sections.isEmpty { state = .loading }
        needsArchive = true
        // Only names already read, or being read now, can be out of date.
        let hasNames = speakersByID != nil || people == .loading
        needsPeople = needsPeople || (peopleChanged && hasNames)
        startSearch()
        await settle()
    }

    /// Waits for the reads under way. They are the model's own, so a caller that
    /// is cancelled does not stop them.
    func settle() async {
        await searchTask?.value
        await peopleTask?.value
        await placeTask?.value
    }

    // MARK: - Search

    private func startSearch() {
        searchNumber += 1
        let number = searchNumber
        searchTask?.cancel()
        searchTask = Task { await search(number) }
    }

    private func search(_ number: Int) async {
        guard number == searchNumber else { return }
        do {
            let current: RecordingArchive
            if let archive, !needsArchive {
                current = archive
            } else {
                current = try await RecordingArchive.read(readers)
                guard number == searchNumber else { return }
                archiveDidLoad(current)
            }
            let query = RecordingQuery(text: text, filters: filters, now: now(), calendar: calendar)
            let result = try await current.search(
                query, speakers: speakersByID, guests: guestsByID, readers: readers)
            guard number == searchNumber else { return }
            show(result)
        } catch {
            guard number == searchNumber else { return }
            Self.log.error("search failed: \(error.localizedDescription)")
            state = .failed
            forgetNoRecordings()
        }
    }

    /// "No recordings" may be old: says nothing of them until they are read again.
    func rereadIfEmpty() {
        guard hasRecordings == false else { return }
        forgetNoRecordings()
        if sections.isEmpty { state = .loading }
        startSearch()
    }

    private func forgetNoRecordings() {
        guard hasRecordings == false else { return }
        hasRecordings = nil
        needsArchive = true
    }

    private func archiveDidLoad(_ loaded: RecordingArchive) {
        archive = loaded
        guestsByID = loaded.guestsByID
        needsArchive = false
        hasRecordings = !loaded.items.isEmpty
        let ids = Set(loaded.items.map(\.id))
        if let openRecordingID, !ids.contains(openRecordingID) { self.openRecordingID = nil }

        let hasNew = speakersByID.map { !ids.isSubset(of: $0.keys) } ?? false
        if people != .notRead, needsPeople || hasNew { startPeopleRead() }
    }

    private func show(_ result: RecordingArchive.Result) {
        foundWords = result.words
        transcriptRows = result.transcriptRows
        // The places on screen stay until the new ones are read. Those of an
        // older text are gone already.
        let kept = sections.flatMap(\.rows).reduce(into: [Int64: RecordingPlace]()) { kept, row in
            guard let place = row.place, place.source == .transcript else { return }
            if onScreen[row.id] != nil, transcriptRows.contains(row.id) { kept[row.id] = place }
        }
        sections = kept.isEmpty ? result.sections : result.sections.map { section in
            section.settingPlaces { kept[$0.id] ?? $0.place }
        }
        state = sections.isEmpty ? .nothingFound : .rows
        readPlacesOnScreen()
    }

    // MARK: - People

    /// Reads who is in the recordings, each time the Filter window opens.
    func loadPeople() async {
        startPeopleRead()
        await peopleTask?.value
    }

    private func startPeopleRead() {
        peopleNumber += 1
        let number = peopleNumber
        peopleReadIsOwed = peopleReadIsOwed || needsPeople
        needsPeople = false
        if case .names = people {} else { people = .loading }
        peopleTask?.cancel()
        peopleTask = Task { await readPeople(number) }
    }

    private func readPeople(_ number: Int) async {
        guard number == peopleNumber else { return }
        do {
            let read = try await RecordingPeopleIndex.read(readers)
            guard number == peopleNumber else { return }
            peopleReadIsOwed = false
            speakersByID = read.speakersByID
            guestsByID = read.guestsByID
            people = .names(read.names)
        } catch {
            guard number == peopleNumber else { return }
            Self.log.error("people read failed: \(error.localizedDescription)")
            // A new recording needs no flag: its id is still missing in `speakersByID`.
            // A failed first read owes nothing: the next one brings every name.
            needsPeople = speakersByID != nil && (needsPeople || peopleReadIsOwed)
            if speakersByID == nil { peopleReadIsOwed = false }
            people = .failed
            return
        }
        guard filters.person != nil else { return }
        startSearch()
        await searchTask?.value
    }

    // MARK: - Transcript places

    /// The row came on screen: reads where its transcript matched, if that is
    /// what the row shows.
    func rowAppeared(_ id: Int64) async {
        onScreen[id] = 0
        await readPlace(id)
    }

    func rowDisappeared(_ id: Int64) {
        onScreen[id] = nil
    }

    private func readPlacesOnScreen() {
        // Reads for the last result are old now, also for a row that needs none.
        onScreen = onScreen.mapValues { _ in 0 }
        placeTask?.cancel()
        let ids = transcriptRows.intersection(onScreen.keys)
        placeTask = Task {
            for id in ids where !Task.isCancelled { await readPlace(id) }
        }
    }

    private func readPlace(_ id: Int64) async {
        guard onScreen[id] != nil, transcriptRows.contains(id) else { return }
        placeNumber += 1
        let number = placeNumber
        onScreen[id] = number
        var place: RecordingPlace?
        do {
            place = try await RecordingArchive.transcriptPlace(of: id, words: foundWords, readers: readers)
        } catch {
            guard !Task.isCancelled else { return }
            // The row shows without its place; the next result reads it again.
            Self.log.error("place read failed: \(error.localizedDescription)")
        }
        guard onScreen[id] == number else { return }
        guard let index = sections.firstIndex(where: { $0.rows.contains { $0.id == id } }) else { return }
        let changed = sections[index].settingPlaces { $0.id == id ? place : $0.place }
        if sections[index] != changed { sections[index] = changed }
    }

    /// The text changed: its places are old at once, and so are the reads of them.
    private func dropTranscriptPlaces() {
        placeTask?.cancel()
        transcriptRows = []
        onScreen = onScreen.mapValues { _ in 0 }
        sections = sections.map { section in
            section.settingPlaces { $0.place?.source == .transcript ? nil : $0.place }
        }
    }
}

private extension RecordingSearchModel.Section {
    func settingPlaces(_ place: (RecordingSearchModel.Row) -> RecordingPlace?) -> Self {
        Self(id: id, label: label, rows: rows.map { row in
            var row = row
            row.place = place(row)
            return row
        })
    }
}

// MARK: - Off the main actor

private struct RecordingQuery: Sendable {
    let text: String
    let filters: RecordingSearchFilters
    let now: Date
    let calendar: Calendar
}

/// All recordings with the words of their fields, read once per refresh.
private struct RecordingArchive: Sendable {
    private struct Entry: Sendable {
        let notes: String?
        let attendees: [String]
        let haystack: RecordingHaystack
    }

    struct Result: Sendable {
        let words: [String]
        let sections: [RecordingSearchModel.Section]
        /// Rows found in the transcript and in no field but the title.
        let transcriptRows: Set<Int64>
    }

    /// Newest first.
    let items: [RecordingListItem]
    private let entries: [Int64: Entry]

    static func read(_ readers: RecordingSearchReaders) async throws -> Self {
        async let list = readers.list()
        async let allFields = readers.fields()
        let items = try await list
        let fields = Dictionary(try await allFields.map { ($0.id, $0) }) { $1 }
        let entries = items.map { item in
            let attendees = fields[item.id]?.attendees ?? []
            let notes = fields[item.id]?.notes
            let haystack = RecordingHaystack(
                title: item.title, eventTitle: item.eventTitle, notes: notes, people: attendees)
            return (item.id, Entry(notes: notes, attendees: attendees, haystack: haystack))
        }
        return Self(items: items, entries: Dictionary(entries) { $1 })
    }

    var guestsByID: [Int64: [String]] { entries.mapValues(\.attendees) }

    /// `speakers` is nil until the people were read.
    func search(
        _ query: RecordingQuery,
        speakers: [Int64: Set<String>]?,
        guests: [Int64: [String]],
        readers: RecordingSearchReaders
    ) async throws -> Result {
        let words = RecordingSearch.words(query.text)
        var transcriptIDs: [String: Set<Int64>] = [:]
        for word in words where transcriptIDs[word] == nil {
            transcriptIDs[word] = try await readers.transcriptMatches(word)
        }

        var rows: [RecordingSearchModel.Row] = []
        var transcriptRows: Set<Int64> = []
        for item in items {
            try Task.checkCancellation()
            guard let entry = entries[item.id] else { continue }
            let people = speakers.map { (guests[item.id] ?? []) + ($0[item.id] ?? []) }
            guard query.filters.allows(item, people: people, now: query.now, calendar: query.calendar),
                  RecordingSearch.isMatch(
                    id: item.id, haystack: entry.haystack, words: words, transcriptIDs: transcriptIDs)
            else { continue }
            let place = Self.fieldPlace(of: item, entry: entry, words: words)
            if place == nil, transcriptIDs.values.contains(where: { $0.contains(item.id) }) {
                transcriptRows.insert(item.id)
            }
            rows.append(RecordingSearchModel.Row(
                item: item, titleMatches: RecordingSearch.matches(in: item.title, words: words), place: place))
        }
        return Result(words: words, sections: Self.sections(of: rows, query: query), transcriptRows: transcriptRows)
    }

    static func transcriptPlace(
        of id: Int64, words: [String], readers: RecordingSearchReaders
    ) async throws -> RecordingPlace? {
        guard let transcript = try await readers.transcript(id) else { return nil }
        return place(.transcript, in: transcript, words: words)
    }

    /// The first match in the event title, the people or the notes. An event named
    /// as the recording is skipped: the row shows that text as its title.
    private static func fieldPlace(of item: RecordingListItem, entry: Entry, words: [String]) -> RecordingPlace? {
        place(.event, in: item.eventTitle == item.title ? nil : item.eventTitle, words: words)
            ?? place(.people, in: entry.attendees.joined(separator: ", "), words: words)
            ?? place(.notes, in: entry.notes, words: words)
    }

    private static func place(_ source: RecordingPlace.Source, in text: String?, words: [String]) -> RecordingPlace? {
        guard !words.isEmpty, let text else { return nil }
        return RecordingSearch.place(in: text, words: words).map { RecordingPlace(source: source, excerpt: $0) }
    }

    /// By day, newest first. A recording whose date cannot be read goes under the
    /// oldest day, as in the schedule.
    private static func sections(
        of rows: [RecordingSearchModel.Row], query: RecordingQuery
    ) -> [RecordingSearchModel.Section] {
        var byDay: [Date: [RecordingSearchModel.Row]] = [:]
        var undated: [RecordingSearchModel.Row] = []
        for row in rows {
            guard let created = row.item.createdDate else {
                undated.append(row)
                continue
            }
            byDay[query.calendar.startOfDay(for: created), default: []].append(row)
        }
        if !undated.isEmpty {
            byDay[byDay.keys.min() ?? query.calendar.startOfDay(for: query.now), default: []] += undated
        }
        let formatter = MeetingListBuilder.dayFormatter(calendar: query.calendar, locale: .current)
        return byDay.sorted { $0.key > $1.key }.map { day, rows in
            RecordingSearchModel.Section(
                id: day,
                label: MeetingListBuilder.label(for: day, calendar: query.calendar, formatter: formatter),
                rows: rows)
        }
    }
}

/// Who is in each recording, and every name once, sorted.
private struct RecordingPeopleIndex: Sendable {
    let speakersByID: [Int64: Set<String>]
    let guestsByID: [Int64: [String]]
    let names: [String]

    static func read(_ readers: RecordingSearchReaders) async throws -> Self {
        let people = try await readers.people()
        let names = Set(people.flatMap(\.names)).sorted { $0.localizedStandardCompare($1) == .orderedAscending }
        return Self(
            speakersByID: Dictionary(people.map { ($0.id, $0.speakers) }) { $1 },
            guestsByID: Dictionary(people.map { ($0.id, $0.attendees) }) { $1 }, names: names)
    }
}
