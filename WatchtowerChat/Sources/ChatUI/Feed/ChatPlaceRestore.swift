import Foundation

/// Decides what an opening feed shows: a search hit, the place its reader left, or the end. One value per opening; the
/// feed asks it on opening and at each change of its rows, and tells it what the reader does.
struct ChatPlaceRestore {
    struct Row: Equatable {
        var name: String
        /// The message's id; nil for a row that is no message.
        var id: Int64?
        var writtenAt: Date?
    }

    struct Input {
        /// Oldest first.
        var rows: [Row]
        var hasEarlier: Bool
        /// A search hit to go to.
        var focus: Int64?
        /// When the feed asks: a place loading in pages is gone to only within `jumpWindow` of the opening.
        var now: Date
        /// `ChatFeedFollow.hasOrderedIDs`.
        var hasOrderedIDs = true
        /// The store still holds the record the feed opened with, and the feed's own next capture will not replace it.
        var isRecordKept = true
    }

    /// How long after the opening a place that pages bring may still move the feed.
    static let jumpWindow: TimeInterval = 3
    /// Pages are loaded toward a place until this many messages are loaded, and only a place among the newest so many is
    /// gone to.
    static let loadLimit = 300

    enum Step: Equatable {
        case end
        /// Nothing of the restore's: the feed goes on as without one.
        case stay
        case place(item: String, hidden: CGFloat)
        case focus(Int64)
        /// The place is in an earlier page.
        case loadEarlier
        /// The rows, or the focused one, are not there yet.
        case wait
    }

    enum ReaderAct { case scrolled, sent, typed, jumped }

    private enum Phase {
        case opening
        case waitingForFocus
        /// The place is in an earlier page: pages are loaded until it comes.
        case loading
        /// The 3 s passed first: the pages go on loading for the next opening, and nothing moves in this one.
        case loadingForNextOpening
        /// The feed is open; rows written before the opening may still come.
        case open
        case over
    }

    private var record: ChatReadingPlaceRecord?
    private let openedAt: Date
    private var phase = Phase.opening
    /// Every row there has been, so a missed one is answered once.
    private var seen: Set<String> = []
    /// No new row has come since the opening: one without a time counts as missed.
    private var isFirstChange = true
    /// A page asked for has not answered yet.
    private var isPaging = false
    /// A letter came before the feed had a row, or since it opened: from then on no page is asked for to find the place.
    private var hasTyped = false
    /// The messages loaded when the last page was asked for: the next is asked once that page's rows are there.
    private var messagesAtAsk = 0

    /// What the keeper may capture once the feed has landed where the last step sent it.
    private(set) var hold = ChatReadingPlaceKeeper.Hold.restoring
    /// The reader left while the focus was loading: the host lets it go.
    private(set) var abandonsFocus = false
    var isLoading: Bool {
        switch phase {
        case .loading, .loadingForNextOpening: true
        case .opening, .waitingForFocus, .open, .over: false
        }
    }
    /// A page may still take the feed to its place.
    var isOnItsWay: Bool { if case .loading = phase { true } else { false } }
    /// A search hit is not among the rows yet: its page may still take the feed up.
    var isWaitingForFocus: Bool { if case .waitingForFocus = phase { true } else { false } }

    init(record: ChatReadingPlaceRecord?, openedAt: Date) {
        self.record = record
        self.openedAt = openedAt
    }

    mutating func step(_ input: Input) -> Step {
        if case .opening = phase, input.focus != nil { phase = .waitingForFocus }
        switch phase {
        case .opening:
            guard !input.rows.isEmpty else { return .wait }
            phase = .open
            return open(input)
        case .waitingForFocus:
            return goToFocus(input)
        case .loading:
            return load(input)
        case .loadingForNextOpening:
            return loadForNextOpening(input)
        case .open:
            return answerNewRows(input)
        case .over:
            return .stay
        }
    }

    /// The row the feed was on its way to has gone: decides anew, with the rows there are.
    mutating func rowWent(_ input: Input) -> Step {
        guard case .open = phase else {
            hold = .unfinished
            return .end
        }
        return open(input)
    }

    /// The keeper's record since the opening (#3462): the feed rested somewhere, and that is the place a later page looks
    /// for. A loading keeps the one it looks for; it stops once the record changes (`Input.isRecordKept`).
    mutating func aim(at record: ChatReadingPlaceRecord) {
        guard !isLoading else { return }
        self.record = record
    }

    /// The feed could not get to the place or the hit: the old record stays.
    mutating func failed() { hold = .unfinished }

    /// The reader's finger or gesture took the feed on its way: the opening is over, and the old record stays until
    /// a step of theirs (`reader`).
    mutating func yielded() { stop(.unfinished) }

    /// The page last asked for answered.
    mutating func paged(_ outcome: ChatEarlierOutcome) {
        guard isLoading else { return }
        isPaging = false
        switch outcome {
        case .loaded:
            break
        case .nothing, .failed, .offline, .replaced:
            // The place may still be there: the next opening asks again.
            stop(.unfinished)
        }
    }

    mutating func reader(_ act: ReaderAct) {
        if case .waitingForFocus = phase {
            abandonsFocus = true
            hold = .unfinished
        } else if isLoading {
            // A late page moves nothing; a letter leaves the place unreached, so its record stays.
            hold = act == .typed ? .unfinished : .none
        } else if act == .typed {
            // A letter does not move the text: the place still stands, if it is among the rows.
            hasTyped = true
            return
        } else {
            hold = .none
        }
        phase = .over
    }

    private mutating func open(_ input: Input) -> Step {
        seen = Set(input.rows.map(\.name))
        hold = .none
        guard let record else { return .end }
        if record.atEnd, let newest = input.rows.lastIndex(where: { $0.name == record.newest }),
           !input.rows[(newest + 1)...].contains(where: { isMissed($0, untimed: true) }) {
            return .end
        }
        if let place = place(in: input.rows) { return place }
        return loadBack(input) ?? .end
    }

    /// Asks for the page toward a place that is not among the rows; nil when none may bring it, or none may be asked for.
    private mutating func loadBack(_ input: Input) -> Step? {
        guard !isFarEnough(input) else { return nil }
        // The rows themselves came too late for a jump, or a page would move them under the owner's typing: none is
        // asked for.
        guard isInTime(input), !hasTyped else {
            stop(.unfinished)
            return nil
        }
        phase = .loading
        hold = .unfinished
        return ask(input)
    }

    private mutating func load(_ input: Input) -> Step {
        guard isInTime(input) else {
            phase = .loadingForNextOpening
            return loadForNextOpening(input)
        }
        // A live message may have come with the last page.
        if let place = place(in: newest(of: input.rows)) {
            phase = .open
            seen = Set(input.rows.map(\.name))
            hold = .none
            return place
        }
        return askUnlessFarEnough(input)
    }

    /// The reader reads the end by now. The record stays until its place is found missing.
    private mutating func loadForNextOpening(_ input: Input) -> Step {
        // With the record given up nobody opens at its place any more.
        guard input.isRecordKept, place(in: newest(of: input.rows)) == nil else {
            stop(.unfinished)
            return .stay
        }
        return askUnlessFarEnough(input)
    }

    private mutating func askUnlessFarEnough(_ input: Input) -> Step {
        if isFarEnough(input) {
            // Deleted, on another branch or too far back: the next capture replaces the record.
            stop(.none)
            return .stay
        }
        guard !isPaging, messages(in: input) != messagesAtAsk else { return .wait }
        return ask(input)
    }

    private mutating func ask(_ input: Input) -> Step {
        isPaging = true
        messagesAtAsk = messages(in: input)
        return .loadEarlier
    }

    private mutating func stop(_ hold: ChatReadingPlaceKeeper.Hold) {
        phase = .over
        self.hold = hold
    }

    /// No page can bring the place: none is earlier, enough are loaded, or the loaded ones reach back past it (ids
    /// grow with time, where they have an order).
    private func isFarEnough(_ input: Input) -> Bool {
        let ids = input.rows.compactMap(\.id)
        guard input.hasEarlier, ids.count < Self.loadLimit else { return true }
        guard input.hasOrderedIDs, let item = recordID, let first = ids.first else { return false }
        return first < item
    }

    /// The 3 s are over at their end: the deadline that fires then (`ChatFeedPlace.armDeadline`) finds them over.
    private func isInTime(_ input: Input) -> Bool { input.now.timeIntervalSince(openedAt) < Self.jumpWindow }

    /// The rows from the oldest of the newest `loadLimit` messages on.
    private func newest(of rows: [Row]) -> [Row] {
        let messages = rows.indices.filter { rows[$0].id != nil }
        guard messages.count > Self.loadLimit else { return rows }
        return Array(rows[messages[messages.count - Self.loadLimit]...])
    }

    private func messages(in input: Input) -> Int { input.rows.lazy.filter { $0.id != nil }.count }

    /// The record's message id: its row is named `m<id>` (`ChatFeedLayout.rowID`).
    private var recordID: Int64? {
        guard let item = record?.item, item.hasPrefix("m") else { return nil }
        return Int64(item.dropFirst())
    }

    private mutating func goToFocus(_ input: Input) -> Step {
        guard let focus = input.focus else {
            // The host gave it up.
            phase = .over
            hold = .unfinished
            return .stay
        }
        guard input.rows.contains(where: { $0.id == focus }) else { return .wait }
        phase = .over
        hold = .none
        return .focus(focus)
    }

    /// Rows written before the opening are the ones the reader missed: they go below the place, however late they come.
    private mutating func answerNewRows(_ input: Input) -> Step {
        let rows = input.rows
        let fresh = rows[newerRows(of: rows)...].filter { !seen.contains($0.name) }
        seen.formUnion(rows.map(\.name))
        guard !fresh.isEmpty else { return .stay }
        defer { isFirstChange = false }
        guard fresh.contains(where: { isMissed($0, untimed: isFirstChange) }) else { return .stay }
        guard record != nil else { return .stay }
        // The tower's feed may replace a kept copy with rows that do not reach back to the place: the feed goes on as if
        // it had opened on them.
        return place(in: rows) ?? loadBack(input) ?? .stay
    }

    /// Where the rows newer than the place's newest begin; an earlier page is not one of them.
    private func newerRows(of rows: [Row]) -> Int {
        let last = rows.lastIndex { $0.name == record?.newest } ?? rows.lastIndex { seen.contains($0.name) }
        return last.map { $0 + 1 } ?? 0
    }

    private func isMissed(_ row: Row, untimed: Bool) -> Bool {
        row.writtenAt.map { $0 <= openedAt } ?? untimed
    }

    private func place(in rows: [Row]) -> Step? {
        guard let record, rows.contains(where: { $0.name == record.item }) else { return nil }
        return .place(item: record.item, hidden: record.hidden)
    }
}
