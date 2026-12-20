import Foundation

/// Decides when one feed's reading place is captured: once the feed is still, and only what its reader can have seen.
@MainActor
final class ChatReadingPlaceKeeper {
    /// How long the feed must be still before its place is read.
    static let quiet: TimeInterval = 0.3
    /// How long a reader stays at the end, after a restore that did not reach its place, for the end to be the place.
    static let stay: TimeInterval = 15

    /// What the feed measures when asked.
    struct Reading: Equatable {
        var item: String
        var hidden: CGFloat
        var newest: String
        var atEnd: Bool
    }

    enum Hold {
        case none
        /// A restore is under way: the feed is not at the reader's place yet.
        case restoring
        /// A restore ended without reaching the place: the old record stays until the reader acts or stays at the end.
        case unfinished
    }

    private let schedule: ChatPlaceSchedule
    private let now: () -> Date
    private let read: () -> Reading?
    private var place: ChatReadingPlace?
    private var lastChange = Date.distantPast
    private var lastKept: ChatReadingPlaceRecord?
    private var isAtEnd = false
    private var cancelCapture: (@MainActor () -> Void)?
    private var cancelStay: (@MainActor () -> Void)?

    init(schedule: @escaping ChatPlaceSchedule, now: @escaping () -> Date, read: @escaping () -> Reading?) {
        self.schedule = schedule
        self.now = now
        self.read = read
    }

    var isInSight = true {
        didSet {
            guard isInSight != oldValue else { return }
            if !isInSight {
                dropCapture()
                place?.store.flush()
            }
            updateStay()
        }
    }

    var hold = Hold.none {
        didSet {
            guard hold != oldValue else { return }
            if hold != .none { dropCapture() }
            updateStay()
        }
    }

    /// Another chat, or none: writes the old one's last capture and starts anew, with no hold. The same chat again
    /// changes nothing.
    func show(_ place: ChatReadingPlace?) {
        if let place, let shown = self.place, place.key == shown.key, place.store === shown.store { return }
        dropCapture()
        self.place?.store.flush()
        self.place = place
        lastKept = nil
        hold = .none
    }

    /// The feed scrolled or was laid out. Called on every scroll step: a timer that is waiting is left alone, and looks
    /// at the time when it fires.
    func changed() {
        lastChange = now()
        captureSoon(after: Self.quiet)
    }

    /// The reader scrolled, sent or jumped to the newest message: from here on the place is theirs again. A restore
    /// under way is not ended here; that is up to the feed.
    func readerActed() {
        if hold == .unfinished { hold = .none }
        changed()
    }

    func atEndChanged(_ atEnd: Bool) {
        isAtEnd = atEnd
        updateStay()
    }

    /// The feed leaves the screen: writes the last capture and reads nothing more, because the frames may already be
    /// another chat's. `show` starts it again.
    func leave() { show(nil) }

    private func captureSoon(after seconds: TimeInterval) {
        guard cancelCapture == nil, place != nil, isInSight, hold == .none else { return }
        cancelCapture = schedule(seconds) { [weak self] in
            self?.cancelCapture = nil
            self?.captureWhenStill()
        }
    }

    private func dropCapture() {
        cancelCapture?()
        cancelCapture = nil
    }

    private func captureWhenStill() {
        let still = now().timeIntervalSince(lastChange)
        // Below 0 the clock was set back, and waiting it out could take hours. The millisecond is `Date`'s rounding.
        if still >= 0, still < Self.quiet - 0.001 {
            captureSoon(after: Self.quiet - still)
        } else {
            capture()
        }
    }

    private func capture() {
        guard let place, let reading = read() else { return }
        // Another feed shows this chat and wrote last. A layout change reaches both; only a reader who moved takes over.
        if let lastKept, let current = place.store.record(for: place.key), current != lastKept,
           lastKept.item == reading.item, abs(lastKept.hidden - reading.hidden) < 1 { return }
        place.store.keep(
            ChatReadingPlaceRecord(item: reading.item, hidden: reading.hidden, newest: reading.newest,
                                   atEnd: reading.atEnd, savedAt: now()),
            for: place.key
        )
        lastKept = place.store.record(for: place.key)
    }

    /// Starts the stay when all its conditions hold, and ends it as soon as one does not.
    private func updateStay() {
        guard isInSight, isAtEnd, hold == .unfinished else {
            cancelStay?()
            cancelStay = nil
            return
        }
        guard cancelStay == nil else { return }
        cancelStay = schedule(Self.stay) { [weak self] in
            self?.cancelStay = nil
            self?.hold = .none
            self?.captureWhenStill()
        }
    }
}
