/// Whether the Meetings tab has a calendar to show, from the Google status and
/// the CalDAV and ICS accounts. `AppState` keeps the last value, because
/// `next` needs it and the tab may be left meanwhile.
enum CalendarPresence: Equatable {
    /// No source is known to be connected, and one was never read.
    case checking
    /// The same, and the latest read of a source failed.
    case checkFailed
    case none
    case connected

    /// nil = never read. `readFailed` = the latest read of either source failed.
    /// The state never goes back to `checking`: a failed read keeps what the
    /// source last said. A source that is connected needs no word of the other.
    /// Only the first calendar waits for its sign-in to end, so the line that
    /// started it keeps its progress and Cancel.
    static func next(
        after previous: Self,
        google: Bool?, // swiftlint:disable:this discouraged_optional_boolean
        other: Bool?, // swiftlint:disable:this discouraged_optional_boolean
        readFailed: Bool,
        signInRunning: Bool
    ) -> Self {
        if google == true || other == true {
            return previous == .none && signInRunning ? .none : .connected
        }
        guard google != nil, other != nil else { return readFailed ? .checkFailed : .checking }
        return .none
    }

    /// What happens to a link to an event (Home's next meeting).
    enum LinkAction { case wait, open, drop }

    func linkAction(signInRunning: Bool) -> LinkAction {
        switch self {
        case .connected: .open
        case .none: signInRunning ? .wait : .drop
        case .checking, .checkFailed: .wait
        }
    }
}

/// Numbers the reads of one thing: the one that ends after a newer one is dropped.
struct ReadOrder {
    private var started = 0
    private var ended = 0

    mutating func begin() -> Int {
        started += 1
        return started
    }

    /// False = a newer read has answered already.
    mutating func end(_ number: Int) -> Bool {
        guard number > ended else { return false }
        ended = number
        return true
    }
}
