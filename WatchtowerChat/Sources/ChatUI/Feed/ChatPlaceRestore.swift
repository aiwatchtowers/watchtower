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
    }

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
        /// The feed is open; rows written before the opening may still come.
        case open
        case over
    }

    private let record: ChatReadingPlaceRecord?
    private let openedAt: Date
    private var phase = Phase.opening
    /// Every row there has been, so a missed one is answered once.
    private var seen: Set<String> = []
    /// No new row has come since the opening: one without a time counts as missed.
    private var isFirstChange = true

    /// What the keeper may capture once the feed has landed where the last step sent it.
    private(set) var hold = ChatReadingPlaceKeeper.Hold.restoring
    /// The reader left while the focus was loading: the host lets it go.
    private(set) var abandonsFocus = false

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
        case .open:
            return answerNewRows(input.rows)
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

    /// The feed could not get to the place or the hit: the old record stays.
    mutating func failed() { hold = .unfinished }

    mutating func reader(_ act: ReaderAct) {
        if case .waitingForFocus = phase {
            abandonsFocus = true
            hold = .unfinished
        } else if act == .typed {
            // A letter does not move the text: the place still stands.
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
        guard input.hasEarlier else { return .end }
        hold = .unfinished
        return .loadEarlier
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
    private mutating func answerNewRows(_ rows: [Row]) -> Step {
        let fresh = rows[newerRows(of: rows)...].filter { !seen.contains($0.name) }
        seen.formUnion(rows.map(\.name))
        guard !fresh.isEmpty else { return .stay }
        defer { isFirstChange = false }
        guard fresh.contains(where: { isMissed($0, untimed: isFirstChange) }) else { return .stay }
        return place(in: rows) ?? .stay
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
