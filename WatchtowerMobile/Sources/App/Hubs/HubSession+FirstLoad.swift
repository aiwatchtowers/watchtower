import Foundation
import WatchtowerSync

/// What the session remembers of the pending first load between two looks at the store. In memory only: after a
/// restart the first successful fetch counts for both moments, and the percent and Open now come from the mark.
struct FirstLoadTracker {
    /// The hub said the zone is filled, for one epoch and one list of missing kinds.
    struct Ready {
        let epoch: UInt32
        let missing: Set<String>
        /// The last fetch begun when it was first seen: only a later one is sure to read everything.
        let serial: Int
        /// Its one fetch of our own was started.
        var askedForFetch = false
    }

    /// The nonce of the link.
    let link: String
    /// The last fetch begun when the mark was first seen: only a later one counts.
    let markSerial: Int
    var ready: Ready?
    /// The transport holds the whole data zone, as it said after the last fetch or apply.
    var loadComplete = false
    /// The last counts and the epoch they were read from.
    var counts: (since: UInt32, kinds: [String: Int])?
    /// Sections that got rows and then none in the last page that brought any.
    var settled: Set<FirstLoadSection> = []
    /// The mark's percent and flag, kept here too for a write that fails.
    var highest = 0
    var openedEarly = false
    /// The hint the load ended with, while it named missing kinds.
    var gap: FirstLoadHint?
    var isSlow = false
    var slowTimer: Task<Void, Never>?
    /// The load ended; a removal of the mark that failed is tried again, and the screen stays away.
    var isFinished = false
}

/// The first load of a tower just linked (#3549): `firstLoad`, for the screen and the strip.
///
/// One function works it out, `refreshFirstLoad`, from the mark, the hint and the counts in the replica and the
/// session's own fetches. It runs on the main actor and reads the store again each time, so the last call wins and
/// needs no order. Its callers: the end of `applyPulledPage`, `applyBuffered`, every fetch (`startFetch`, begun and
/// ended either way) and `peekMailboxHeartbeat`, `indexStoredRows`, `setActive(true)`, the boot's end, the slow timer,
/// the network path and the functions below. With no mark it returns after one read of the replica's meta table.
extension HubSession {
    /// The foreground time with nothing new before the load counts as slow.
    static let firstLoadSlowAfter: Duration = .seconds(30)

    /// The phone was just linked by `link` (the link's nonce): its first load is pending until it ends.
    func beginFirstLoad(link: String) throws {
        if firstLoadTracker?.isFinished == true { dropFirstLoad() }
        try store.beginFirstLoad(link: link)
        refreshFirstLoad()
    }

    /// Open now: the load goes on behind the tabs.
    func openFirstLoadEarly() {
        guard let link = firstLoadTracker?.link, firstLoad != nil else { return }
        firstLoadTracker?.openedEarly = true
        do {
            try store.noteFirstLoadOpenedEarly(link: link)
        } catch {
            // Kept in the tracker: the tabs stay open until a restart.
            Self.logger.error("first load: open early not saved: \(error.localizedDescription, privacy: .public)")
        }
        refreshFirstLoad()
    }

    /// The first load is over: at its end, by the owner (Open Inbox), or with its link. The screen goes at once; a
    /// mark that could not be removed is removed by the next `refreshFirstLoad`, or after a restart by the next end.
    func finishFirstLoad() {
        firstLoadTracker?.isFinished = true
        stopFirstLoadWatch()
        publishFirstLoad(nil)
        do {
            try store.endFirstLoad()
            firstLoadTracker = nil
        } catch {
            Self.logger.error("first load: mark not removed: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Try again: one fetch. Nothing while one runs.
    func retryFirstLoad() async {
        guard runningFetch == nil else { return }
        await refresh(.pull)
    }

    /// Something of the load arrived (a page, an attachment): the 30 s start again. The numbers follow with the apply;
    /// only a load shown as slow is worked out here, so a page of many attachments reads the store once.
    func noteFirstLoadMoved() {
        guard let wasSlow = firstLoadTracker?.isSlow else { return }
        restartFirstLoadSlowCount()
        if wasSlow {
            refreshFirstLoad()
        } else {
            runSlowTimer(firstLoad?.phase == .loading && isActive)
        }
    }

    /// A fetch succeeded. Only one that read every zone to its end counts for a first load: not one the transport
    /// held, nor one of a relay on an App Attest hold, which answers with no error too.
    func noteFirstLoadRead(_ reach: PullReach, serial: Int) {
        if reach == .read, relayUnansweredSince == nil { lastReadFetch = max(lastReadFetch, serial) }
    }

    /// A fetch began: whether the buffer holds the whole zone is known again when it ends.
    func noteFirstLoadFetchBegan() {
        firstLoadTracker?.loadComplete = false
        refreshFirstLoad()
    }

    /// After a fetch or an apply: whether the transport holds the whole data zone now, then the state.
    func settleFirstLoad() async {
        guard firstLoadTracker != nil else { return refreshFirstLoad() }
        // A transport that says nothing of its load (an in-memory stand-in) has no pages left to report.
        let complete = await (transport as? any InitialLoadReporting)?.dataLoadComplete() ?? true
        firstLoadTracker?.loadComplete = complete
        refreshFirstLoad()
    }

    /// Works `firstLoad` out again and publishes it. Starts the one fetch the end may still need.
    func refreshFirstLoad() {
        guard !stopped else { return }
        let mark: FirstLoadMark
        let hint: FirstLoadHint?
        let counts: [String: Int]
        do {
            guard let stored = try store.firstLoadMark() else { return dropFirstLoad() }
            mark = stored
            hint = try store.firstLoadHint(link: mark.link)
            counts = try store.sliceCounts(sinceEpoch: mark.sinceEpoch ?? 0)
        } catch {
            // The last state stays; the next page or fetch reads again.
            Self.logger.error("first load: state not read: \(error.localizedDescription, privacy: .public)")
            return
        }
        if firstLoadTracker?.link != mark.link { trackFirstLoad(mark) }
        guard var tracker = firstLoadTracker else { return }
        if tracker.isFinished { return finishFirstLoad() }

        noteReady(hint, in: &tracker)
        let moved = noteCounts(counts, since: mark.sinceEpoch ?? 0, in: &tracker)
        let end = firstLoadEnd(tracker, hint: hint)
        if FirstLoadRules.hasEnded(end) {
            // The list belongs to a ready hint of the relay; any other end knows of none.
            guard end.onRelay, end.capabilityOn, let hint, hint.missing?.isEmpty == false else { return finishFirstLoad() }
            tracker.gap = hint
        }
        let asks = asksForFetch(end, tracker)
        if asks { tracker.ready?.askedForFetch = true }

        let (received, total) = FirstLoadRules.received(counts: counts, hint: hint)
        let percent = FirstLoadRules.percent(received: received, total: total, highest: max(mark.percent, tracker.highest))
        tracker.highest = max(tracker.highest, percent ?? 0)
        firstLoadTracker = tracker
        if let percent, percent > mark.percent { savePercent(percent, link: mark.link) }

        if moved { restartFirstLoadSlowCount() }
        let phase = firstLoadPhase()
        publishFirstLoad(FirstLoadProgress(
            phase: phase, received: received, total: total, percent: percent,
            rows: FirstLoadRules.rows(
                counts: counts, hint: tracker.gap ?? hint, settled: tracker.settled, ended: tracker.gap != nil,
                inboxOff: heartbeat?.capabilities?.inbox == InboxCapability.policyOff),
            openedEarly: mark.openedEarly || tracker.openedEarly))
        runSlowTimer(phase == .loading && isActive)
        // Last: it comes back here on its own as it begins and ends.
        if asks { _ = startFetch(.link) }
    }

    /// Stops the timer and the network path (the load is over, or the session ends).
    func stopFirstLoadWatch() {
        firstLoadTracker?.slowTimer?.cancel()
        firstLoadTracker?.slowTimer = nil
        networkPath = nil
    }

    // MARK: - The parts

    private func trackFirstLoad(_ mark: FirstLoadMark) {
        firstLoadTracker?.slowTimer?.cancel()
        firstLoadTracker = FirstLoadTracker(link: mark.link, markSerial: fetchSerial)
        if networkPath == nil {
            let path = makeNetworkPath()
            path.onChange { [weak self] in
                Task { @MainActor in self?.refreshFirstLoad() }
            }
            networkPath = path
        }
        // After a restart: the capabilities say which rows there are, before the first fetch reads them again.
        if heartbeat == nil { readHeartbeat() }
    }

    private func dropFirstLoad() {
        guard firstLoadTracker != nil else { return }
        stopFirstLoadWatch()
        firstLoadTracker = nil
        publishFirstLoad(nil)
    }

    private func publishFirstLoad(_ next: FirstLoadProgress?) {
        if firstLoad != next { firstLoad = next }
    }

    /// A ready hint with another epoch or another list of missing kinds is a new moment; a hint not ready (the fill
    /// started again after a key rotation) takes the moment away, and a higher epoch the gap of the earlier fill.
    private func noteReady(_ hint: FirstLoadHint?, in tracker: inout FirstLoadTracker) {
        if let gap = tracker.gap, let hint, hint.epoch > gap.epoch { tracker.gap = nil }
        guard let hint, hint.ready else {
            tracker.ready = nil
            return
        }
        let missing = Set(hint.missing ?? [])
        if let ready = tracker.ready, ready.epoch == hint.epoch, ready.missing == missing { return }
        tracker.ready = FirstLoadTracker.Ready(epoch: hint.epoch, missing: missing, serial: fetchSerial)
    }

    /// Whether new rows came since the last look; they say which sections still get some (the rows with no count).
    private func noteCounts(_ counts: [String: Int], since: UInt32, in tracker: inout FirstLoadTracker) -> Bool {
        defer { tracker.counts = (since, counts) }
        guard let last = tracker.counts, last.since == since else { return false }
        let grown = Set(counts.filter { $0.value > last.kinds[$0.key] ?? 0 }.keys)
        guard !grown.isEmpty else { return false }
        for section in FirstLoadSection.allCases {
            if section.kinds.contains(where: { grown.contains($0.rawValue) }) {
                tracker.settled.remove(section)
            } else if !section.only(counts).isEmpty {
                tracker.settled.insert(section)
            }
        }
        return true
    }

    private func firstLoadEnd(_ tracker: FirstLoadTracker, hint: FirstLoadHint?) -> FirstLoadEndInput {
        let succeeded = lastFetchError == nil
        return FirstLoadEndInput(
            onRelay: route.map { Self.transportKind(of: $0) == .relay } ?? false,
            fetchedSinceMark: succeeded && lastReadFetch > tracker.markSerial,
            loadComplete: tracker.loadComplete, heartbeatHere: heartbeat != nil,
            capabilityOn: heartbeat?.capabilities?.firstLoadOn == true,
            fetchedSinceReady: tracker.ready.map { succeeded && lastReadFetch > $0.serial } ?? false, hint: hint)
    }

    /// Whether the end waits for nothing but a fetch: the hub is ready, and what brought that word (a mailbox page,
    /// the socket) may have come before the last records were read. Once for each such moment; a failed one leaves
    /// the rest to the safety poll and Try again. The same fetch serves the mark, when none ran since the link.
    private func asksForFetch(_ end: FirstLoadEndInput, _ tracker: FirstLoadTracker) -> Bool {
        guard end.onRelay, end.capabilityOn, let ready = tracker.ready, !ready.askedForFetch, !end.fetchedSinceReady,
              lastFetchError == nil, runningFetch == nil, isActive, isBootstrapped else { return false }
        var fetched = end
        (fetched.fetchedSinceMark, fetched.fetchedSinceReady) = (true, true)
        return FirstLoadRules.hasEnded(fetched)
    }

    private func firstLoadPhase() -> FirstLoadPhase {
        if firstLoadTracker?.gap != nil { return .gap }
        if lastFetchError != nil, runningFetch == nil { return .stopped(offline: networkPath?.isOffline == true) }
        return firstLoadTracker?.isSlow == true ? .slow : .loading
    }

    private func savePercent(_ percent: Int, link: String) {
        do {
            try store.raiseFirstLoadPercent(percent, link: link)
        } catch {
            // Kept in the tracker: only a restart shows the older one.
            Self.logger.error("first load: percent not saved: \(error.localizedDescription, privacy: .public)")
        }
    }

    // MARK: - The slow timer

    /// The 30 s start at 0 (something arrived), or stop with the app gone to the background.
    func restartFirstLoadSlowCount() {
        firstLoadTracker?.isSlow = false
        runSlowTimer(false)
    }

    /// Runs the timer or stops it; one already running goes on.
    private func runSlowTimer(_ runs: Bool) {
        guard runs else {
            firstLoadTracker?.slowTimer?.cancel()
            firstLoadTracker?.slowTimer = nil
            return
        }
        guard firstLoadTracker != nil, firstLoadTracker?.slowTimer == nil else { return }
        let sleep = sleep
        firstLoadTracker?.slowTimer = Task { [weak self] in
            do {
                try await sleep(Self.firstLoadSlowAfter)
            } catch {
                return
            }
            // Cancelled on the main actor too, so a timer replaced meanwhile never speaks.
            guard let self, !Task.isCancelled else { return }
            self.firstLoadTracker?.slowTimer = nil
            self.firstLoadTracker?.isSlow = true
            self.refreshFirstLoad()
        }
    }
}
