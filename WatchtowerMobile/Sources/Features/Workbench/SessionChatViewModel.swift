import Foundation
import GRDB
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// A session's chat: the main feed (the workchat's, `agentID` nil) or one
/// subagent's, pushed from its row.
struct SessionChatRoute: Hashable {
    let sessionID: Int64
    /// nil for the main feed.
    let agentID: String?
    /// The subagent marker's tool_use id (the CLI's selector), nil exactly
    /// when `agentID` is.
    let toolUseID: String?

    init(sessionID: Int64, agentID: String?, toolUseID: String? = nil) {
        self.sessionID = sessionID
        self.agentID = agentID
        self.toolUseID = toolUseID
    }
}

/// The last finished chat open's numbers until the next `session_chat_request`
/// of any chat carries them to the Mac, once. With a store they are kept in the
/// replica too (board #3119), so a process that dies before that request leaves
/// them to the next one, which sends them marked `carried_over`.
///
/// Writers of the kept copy (`replica_meta.last_chat_open`): `record` stores it
/// and `init` forgets one it cannot read, both on one serial queue off the main
/// actor, in call order; the request that carries the numbers forgets the copy
/// inside the transaction that inserts its outbox row, and only while the copy
/// still holds those numbers (`ReplicaStore.forgetLastChatOpen`). A newer
/// `record` always wins: queued before that transaction it is written first
/// (the send awaits `flushed`) and no longer matches; queued after, it lands
/// after the delete. A process that dies after the row's commit leaves no copy,
/// so the numbers never go twice; one that dies before it leaves the copy to
/// the next process. A later process reads the copy at its start and owns it
/// from then on; the earlier one is gone by then.
@MainActor
final class SessionChatOpenTimings {
    /// One return to the foreground and what its wake found so far. An open
    /// takes the one in effect at its tap; a later return makes a new one.
    @MainActor
    final class Activation {
        /// When it came, on the timings' clock.
        let at: TimeInterval
        fileprivate(set) var wakeMs: Int?
        fileprivate(set) var wakeRead = SessionChatOpenTiming.WakeRead.running
        fileprivate(set) var wakeSocket: SessionChatOpenTiming.WakeSocket?

        fileprivate init(at: TimeInterval) { self.at = at }
    }

    /// An open's tap and the context in effect then.
    struct Tap {
        fileprivate let route: SessionChatRoute
        fileprivate let at: TimeInterval
        fileprivate let activation: Activation?
        fileprivate let processAge: TimeInterval?
        fileprivate let launchAge: TimeInterval?
        fileprivate let skippedBefore: Int
    }

    /// Numbers taken for a send, with the generation they were recorded in.
    struct Taken {
        let timing: SessionChatOpenTiming
        /// The kept copy holding them, as stored (nil without a store): the send forgets it with its row.
        let raw: String?
        fileprivate let generation: Int
    }

    /// The replica's copy, as stored: the numbers and the process (and record) that measured them.
    private struct Kept: Codable {
        let process: String
        /// Makes each record's copy unique, so forgetting a sent copy never forgets a newer one with the same
        /// numbers. Absent from a copy an earlier build kept.
        let generation: Int?
        let timing: SessionChatOpenTiming
    }

    /// A wake's numbers count for an open tapped at most this long after the return.
    static let wakeWindow: TimeInterval = 60

    private(set) var last: SessionChatOpenTiming?
    /// The kept copy of `last`, as stored.
    private var lastRaw: String?
    private var generation = 0
    /// Requests not queued, per chat, for this object's life; an open counts the ones after its tap.
    private var skipped: [SessionChatRoute: Int] = [:]
    /// The return to the foreground in effect: nil before the first one and while the app is away.
    private(set) var activation: Activation?
    private let store: ReplicaStore?
    private let process: String
    private let processAge: (() -> TimeInterval)?
    private let launchAge: (() -> TimeInterval?)?
    private let uptime: () -> TimeInterval
    private let writes = DispatchQueue(label: "SessionChatOpenTimings.writes")
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "SessionChatTiming")

    /// `store` keeps unsent numbers across processes (nil: memory only);
    /// `process` names this process; `processAge` and `launchAge` (nil: not
    /// sent) and `uptime` (monotonic) are its clocks. The app passes all of
    /// them (`app(store:)`).
    init(
        store: ReplicaStore? = nil,
        process: String = AppProcess.id,
        processAge: (() -> TimeInterval)? = nil,
        launchAge: (() -> TimeInterval?)? = nil,
        uptime: @escaping () -> TimeInterval = AppProcess.elapsed
    ) {
        self.store = store
        self.process = process
        self.processAge = processAge
        self.launchAge = launchAge
        self.uptime = uptime
        if let (timing, raw) = loadKept() { (last, lastRaw) = (timing, raw) }
    }

    /// The app's: kept in `store`, on this process's clocks (HubSession).
    static func app(store: ReplicaStore) -> SessionChatOpenTimings {
        SessionChatOpenTimings(store: store, processAge: AppProcess.age, launchAge: AppProcess.launchAge)
    }

    /// The app came back to the foreground (HubSession.setActive): the opens tapped from now on take this return.
    @discardableResult
    func noteActivated() -> Activation {
        let activation = Activation(at: uptime())
        self.activation = activation
        return activation
    }

    /// The app left: a read still running then never ends for that return.
    func noteLeft() {
        if let activation, activation.wakeRead == .running { activation.wakeRead = .left }
        activation = nil
    }

    /// That return's read of every zone ended now.
    func noteWakeRead(_ activation: Activation) {
        guard activation.wakeRead == .running else { return }
        activation.wakeMs = Self.ms(uptime() - activation.at)
        activation.wakeRead = .done
    }

    /// That return's read of every zone failed.
    func noteWakeFailed(_ activation: Activation) {
        if activation.wakeRead == .running { activation.wakeRead = .failed }
    }

    /// That return's read ended without reading every zone (a CloudKit throttle, a relay resync on hold): no
    /// `wakeMs`, never a read claimed that did not run.
    func noteWakeHeld(_ activation: Activation) {
        if activation.wakeRead == .running { activation.wakeRead = .held }
    }

    /// That return ran no read: the last sync was recent, only the socket is checked.
    func noteWakeSkipped(_ activation: Activation) {
        if activation.wakeRead == .running { activation.wakeRead = .skippedRecent }
    }

    /// That return's socket check (nil: none ran, it was abandoned, or the transport has no socket).
    func noteWakeSocket(_ verdict: SessionChatOpenTiming.WakeSocket?, for activation: Activation) {
        if let verdict { activation.wakeSocket = verdict }
    }

    /// A request for `route` was not queued because this process's own earlier one still waited in the outbox.
    func noteSkipped(_ route: SessionChatRoute) { skipped[route, default: 0] += 1 }

    /// An open of `route` was tapped now: the context its numbers carry.
    func tapped(_ route: SessionChatRoute) -> Tap {
        Tap(
            route: route, at: uptime(), activation: activation, processAge: processAge?(),
            launchAge: launchAge.flatMap { $0() }, skippedBefore: skipped[route] ?? 0)
    }

    /// Records a finished open with its tap's context (nil: none): the process's age and the time since its launch at
    /// the tap, the requests for its chat skipped since the tap, and the return in effect at the tap when it came
    /// shortly before (how its wake stood now). The kept copy is written off the main actor.
    func record(_ timing: SessionChatOpenTiming, tap: Tap? = nil) {
        var timing = timing
        if let tap {
            timing.processAgeMs = tap.processAge.map(Self.ms)
            timing.launchAgeMs = tap.launchAge.map(Self.ms)
            let skippedSinceTap = (skipped[tap.route] ?? 0) - tap.skippedBefore
            timing.requestsSkipped = skippedSinceTap > 0 ? skippedSinceTap : nil
            if let activation = tap.activation {
                let sinceActive = tap.at - activation.at
                if sinceActive >= 0, sinceActive <= Self.wakeWindow {
                    timing.sinceActiveMs = Self.ms(sinceActive)
                    timing.wakeMs = activation.wakeMs
                    timing.wakeRead = activation.wakeRead
                    timing.wakeSocket = activation.wakeSocket
                }
            }
        }
        generation += 1
        last = timing
        guard store != nil else { return }
        lastRaw = encoded(timing)
        // A copy that cannot be encoded forgets the older one: those numbers are not the latest any more.
        persist(lastRaw)
    }

    /// The numbers to send now; they are cleared in memory, the kept copy
    /// stays until the send's row commits (or a newer open replaces it).
    func take() -> Taken? {
        guard let timing = last else { return nil }
        last = nil
        return Taken(timing: timing, raw: lastRaw, generation: generation)
    }

    /// Waits until the kept-copy writes queued so far are in the replica.
    func flushed() async {
        guard store != nil else { return }
        await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in writes.async { done.resume() } }
    }

    /// A send that did not go out gives the numbers back, unless a newer open
    /// was recorded since (then these are stale, whether or not it was sent).
    /// Memory only: the kept copy was never forgotten.
    func putBack(_ taken: Taken) {
        if last == nil, generation == taken.generation { last = taken.timing }
    }

    private static func ms(_ seconds: TimeInterval) -> Int { Int((max(0, seconds) * 1_000).rounded()) }

    private func encoded(_ timing: SessionChatOpenTiming) -> String? {
        do {
            let data = try RelayCoder.makeEncoder().encode(Kept(process: process, generation: generation, timing: timing))
            return String(bytes: data, encoding: .utf8)
        } catch {
            Self.logger.error("chat open numbers not encoded: \(String(describing: error), privacy: .public)")
            return nil
        }
    }

    /// The kept copy and its numbers (marked carried over when another process kept them).
    private func loadKept() -> (SessionChatOpenTiming, String)? {
        guard let store else { return nil }
        let raw: String
        do {
            guard let stored = try store.lastChatOpen() else { return nil }
            raw = stored
        } catch {
            // The copy stays for a later read; this process starts without it.
            Self.logger.error("kept chat open not read: \(String(describing: error), privacy: .public)")
            return nil
        }
        do {
            let kept = try RelayCoder.makeDecoder().decode(Kept.self, from: Data(raw.utf8))
            return (kept.process == process ? kept.timing : kept.timing.carriedOverByLaterProcess(), raw)
        } catch {
            // Numbers only: a copy that cannot be read is dropped, the next open writes a new one.
            Self.logger.error("kept chat open unreadable, dropped: \(String(describing: error), privacy: .public)")
            persist(nil)
            return nil
        }
    }

    /// Stores `raw` as the kept copy (nil forgets it) on the serial write queue.
    private func persist(_ raw: String?) {
        guard let store else { return }
        writes.async {
            do {
                try store.setLastChatOpen(raw)
            } catch {
                // The numbers still ride in memory; only a process death loses them now.
                Self.logger.error("chat open numbers not kept: \(String(describing: error), privacy: .public)")
            }
        }
    }
}

/// Asks the Mac to publish a session's chat (`session_chat_request`): at
/// once on `start`, then every 60 s until `stop`. The Mac watches a chat for
/// five minutes after each request and publishes it only while watched, so
/// the repeat keeps a screen that stays open fed (FEED-05).
@MainActor
final class SessionChatRequester {
    static let interval: TimeInterval = 60
    /// How long a still-queued request counts as covering the repeat: one
    /// minute short of the Mac's five-minute watch.
    nonisolated static let queuedRequestFreshness: TimeInterval = 240

    /// Where the screens leave their open's numbers for the next request.
    let timings: SessionChatOpenTimings
    /// The pulls after a request's answer (session open speed spec, P2): set by the session on the hosted relay only,
    /// nil on CloudKit and in previews. The screen's model tells it of its chat, this requester of a request sent.
    var chase: ChatAnswerChase?
    /// The transport's pull the series waits on, nil once it ended. A stopped series does not cancel it.
    var chasePull: Task<Void, any Error>?
    /// The series' wait between its attempts, in seconds (tests).
    var chaseSleep: @Sendable (TimeInterval) async -> Void = { try? await Task.sleep(for: .seconds($0)) }
    /// Whether a request that left the outbox now may start a series: the session says no while it is not in the
    /// foreground.
    var mayChase: () -> Bool = { true }
    private var departures: SessionChatDepartures?
    private let send: (SessionChatRoute) async throws -> Void
    private let ticks: () -> AsyncStream<Void>
    private var loop: Task<Void, Never>?
    private var running: SessionChatRoute?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "SessionChatRequester")

    /// `ticks` yields once per repeat; the default waits `interval` between
    /// yields, tests feed their own.
    init(
        ticks: @escaping () -> AsyncStream<Void> = SessionChatRequester.clockTicks,
        timings: SessionChatOpenTimings? = nil,
        send: @escaping (SessionChatRoute) async throws -> Void
    ) {
        self.timings = timings ?? SessionChatOpenTimings()
        self.ticks = ticks
        self.send = send
    }

    /// The app's requester: one idempotent action through the outbox, the
    /// session's own record as its entity. A request for the same chat that
    /// this requester queued and that still waits in the outbox (the Mac was
    /// away) is not queued again: the Mac would otherwise see a backlog of
    /// repeats once it is back.
    ///
    /// Only a request this requester queued counts, told by its action id, not
    /// by a time (board #3119): a row an earlier process left pending may sit
    /// behind a socket that died with it, so a relaunched app asks at once, and
    /// a wall clock stepped either way cannot make an old row look new or this
    /// process's own rows look old. Both rows then reach the Mac, which takes a
    /// repeat inside a watch as an extension of it (`ChatWatchRegistry.Watch`).
    /// The queued row's age is read on `elapsed`, a monotonic clock that keeps
    /// counting while the phone sleeps.
    static func sending(
        through outbox: ActionOutbox,
        store: ReplicaStore,
        timings: SessionChatOpenTimings? = nil,
        elapsed: @escaping () -> TimeInterval = AppProcess.elapsed,
        ticks: @escaping () -> AsyncStream<Void> = SessionChatRequester.clockTicks
    ) -> SessionChatRequester {
        let timings = timings ?? SessionChatOpenTimings()
        let queuedHere = QueuedRequests()
        let departures = SessionChatDepartures(store: store)
        let requester = SessionChatRequester(ticks: ticks, timings: timings) { route in
            let entity = SliceKind.terminalSession.recordName(id: String(route.sessionID))
            let base = SessionChatRequestParams(sessionID: route.sessionID, subagentID: route.agentID, toolUseID: route.toolUseID)
            let params = try base.wireParams()
            // A queued request older than this would reach the Mac too late
            // to open a watch (it opens none past five minutes), so a fresh
            // one goes out beside it.
            queuedHere.forgetOlder(than: elapsed() - Self.queuedRequestFreshness)
            let queued = try store.pendingActions(forEntity: entity).contains {
                $0.state == .pending && $0.action.kind == SessionChatRequestParams.actionKind
                    && Self.sameRoute($0.action.params, params) && queuedHere.contains($0.id)
            }
            guard !queued else {
                timings.noteSkipped(route)
                return
            }
            // The last open's numbers ride on this request once: their kept
            // copy goes in the transaction that inserts the row, a request that
            // did not go out gives them back.
            let taken = timings.take()
            do {
                let sent = try SessionChatRequestParams(
                    sessionID: route.sessionID, subagentID: route.agentID, toolUseID: route.toolUseID, lastOpen: taken?.timing
                ).wireParams()
                await timings.flushed()
                let forget = taken?.raw.map { raw in
                    { @Sendable (db: Database) throws in try ReplicaStore.forgetLastChatOpen(db, ifStill: raw) }
                }
                // Read before the enqueue, which stamps the row's `created_at` before its seal and save: a slow
                // enqueue then ages the row from no later than its stamp, never past the freshness limit.
                let queuedAt = elapsed()
                let id = try await outbox.enqueue(
                    kind: SessionChatRequestParams.actionKind, entityRecordName: entity, params: sent, alongside: forget)
                queuedHere.note(id, at: queuedAt)
                departures.note(id, route)
            } catch {
                if let taken { timings.putBack(taken) }
                throw error
            }
        }
        requester.departures = departures
        departures.sent = { [weak requester] route in requester?.requestSent(route) }
        return requester
    }

    /// The outbox ran a flush pass: a request that waited in it may have left.
    func outboxFlushed() {
        departures?.check()
    }

    /// The session left the foreground: the series ends, and the open timings note it.
    func leftForeground() {
        timings.noteLeft()
        chase?.stop()
    }

    /// The session stops for good: the series ends and is let go, and its pull does not outlive the session.
    func dropChase() {
        chase?.stop()
        chasePull?.cancel()
        chase = nil
    }

    private func requestSent(_ route: SessionChatRoute) {
        guard mayChase() else { return }
        chase?.requestSent(route)
    }

    /// Whether two request params ask for the same chat: `last_open` rides on
    /// one request and is not part of the route.
    nonisolated static func sameRoute(_ lhs: [String: JSONValue], _ rhs: [String: JSONValue]) -> Bool {
        ["session_id", "subagent_id", "tool_use_id"].allSatisfy { lhs[$0] == rhs[$0] }
    }

    nonisolated static func clockTicks() -> AsyncStream<Void> {
        AsyncStream { continuation in
            let task = Task {
                while !Task.isCancelled {
                    try? await Task.sleep(for: .seconds(interval))
                    if Task.isCancelled { break }
                    continuation.yield()
                }
                continuation.finish()
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    /// Starts (or restarts) the requests for one chat.
    func start(sessionID: Int64, agentID: String?, toolUseID: String? = nil) {
        cancel()
        let route = SessionChatRoute(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID)
        running = route
        let send = send
        let stream = ticks()
        loop = Task {
            await Self.request(send, route)
            for await _ in stream {
                if Task.isCancelled { break }
                await Self.request(send, route)
            }
        }
    }

    /// Stops the requests for one chat; a no-op unless it is the one
    /// running, so a screen leaving after its successor started (SwiftUI
    /// does not order the two) cannot stop the successor.
    func stop(sessionID: Int64, agentID: String?, toolUseID: String? = nil) {
        guard running == SessionChatRoute(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID) else { return }
        cancel()
    }

    private func cancel() {
        loop?.cancel()
        loop = nil
        running = nil
    }

    nonisolated private static func request(_ send: (SessionChatRoute) async throws -> Void, _ route: SessionChatRoute) async {
        do {
            try await send(route)
        } catch {
            logger.warning("session chat request failed: \(String(describing: error), privacy: .public)")
        }
    }
}

/// The `session_chat_request` rows of one requester that have not left the
/// outbox yet, oldest first. Apart from `QueuedRequests`: a row goes from here
/// when it leaves the outbox, from there by its age alone.
@MainActor
private final class SessionChatDepartures {
    /// A row left the outbox as sent.
    var sent: (SessionChatRoute) -> Void = { _ in }
    private let store: ReplicaStore
    private var waiting: [(id: String, route: SessionChatRoute)] = []

    init(store: ReplicaStore) {
        self.store = store
    }

    func note(_ id: String, _ route: SessionChatRoute) {
        waiting.append((id, route))
        check()
    }

    /// Forgets each row that is no longer `queued` and reports the ones that left: `sent` or `settled`, or gone from
    /// the outbox, which is answered. `undelivered` never left. A row with no delivery state (the path without
    /// `action_seq`) is not reported: nothing in it tells a request the transport sent from one it only queued. A
    /// store that cannot be read leaves the rows for the next check.
    func check() {
        waiting.removeAll { row in
            let entity = SliceKind.terminalSession.recordName(id: String(row.route.sessionID))
            guard let rows = try? store.pendingActions(forEntity: entity) else { return false }
            guard let stored = rows.first(where: { $0.id == row.id }) else {
                sent(row.route)
                return true
            }
            switch stored.delivery {
            case .queued: return false
            case .sent, .settled: sent(row.route)
            case .undelivered, nil: break
            }
            return true
        }
    }
}

/// The `session_chat_request` rows one requester queued, by action id, with
/// when it queued each on its monotonic clock. Apart from
/// `SessionChatDepartures`: a row covers a repeat by its age, also with no
/// delivery state to follow.
@MainActor
private final class QueuedRequests {
    private var queued: [String: TimeInterval] = [:]

    func note(_ id: String, at time: TimeInterval) { queued[id] = time }

    func contains(_ id: String) -> Bool { queued[id] != nil }

    /// Rows queued before `time` no longer cover a repeat.
    func forgetOlder(than time: TimeInterval) { queued = queued.filter { $0.value > time } }
}

/// Times a record's decode on the observation's reader thread.
struct DecodeProbe: Sendable {
    let clock: @Sendable () -> TimeInterval
    let report: @Sendable (Int) -> Void
}

/// One open chat: observes its `session_chat` record and keeps the Mac
/// asked while the screen is up. An undecodable record reads as absent.
/// Without a record it shows the phone's kept copy of the last one received
/// (`keptAt` set, board #2713 Part 3) until the record arrives and replaces it;
/// a record that is a cold open's partial tail shows at once, under the kept
/// copy's older entries when the two overlap, until the full chat follows.
/// What came from a kept copy goes from the screen when that copy passes
/// `KeptChats.maxAge`.
@MainActor
@Observable
final class SessionChatViewModel {
    let sessionID: Int64
    let agentID: String?
    let toolUseID: String?
    private(set) var chat: SessionChat?
    /// When the hub wrote the shown chat, while it is the kept copy; nil for the record itself.
    private(set) var keptAt: Date?
    /// 60 s went by with no record: the Mac may be asleep. With a kept copy
    /// shown the screen keeps it and adds the hint beside its "as of" line.
    private(set) var waitingTooLong = false
    private(set) var waitingForKeys = false
    /// Lines this phone sent whose outbox row is gone (the Mac applied
    /// them) and that the feed does not show yet.
    private(set) var sentLines: [SentLine] = []

    @ObservationIgnored private let store: ReplicaStore
    @ObservationIgnored private let requester: SessionChatRequester
    @ObservationIgnored private let sleep: (TimeInterval) async -> Void
    @ObservationIgnored private var cancellable: ResilientObservation?
    @ObservationIgnored private var patience: Task<Void, Never>?
    @ObservationIgnored private var shown = false
    /// The replica's record at the observation's last read, as it was read; the outer nil is before the first read.
    @ObservationIgnored private var lastRead: SessionChat??
    @ObservationIgnored private var tracked: [String: SentLine] = [:]
    @ObservationIgnored private var expiries: [String: Task<Void, Never>] = [:]
    @ObservationIgnored let decodeCache = ReplicaDecodeCache()
    @ObservationIgnored private let clock: @Sendable () -> TimeInterval
    @ObservationIgnored private let decodeClock: @Sendable () -> TimeInterval
    /// Writes one tap → shown timing with the hub's own transport (#4099).
    @ObservationIgnored private let recordConfirm: (ActionKind, Int) -> Void
    /// `clock`, unless the timing tests, which script each read of it, give the confirm samples their own.
    @ObservationIgnored private let confirmClock: @Sendable () -> TimeInterval
    /// `noteOutgoing` has seen the outbox once: a row new to it from then on was sent on this screen.
    @ObservationIgnored private var knowsOutbox = false
    /// How many times the wait limit was logged for an open still awaiting its record.
    @ObservationIgnored private(set) var waitingTooLongLogs = 0
    /// What the open's first frame drew from: `.kept` when the kept copy was on screen first (Part 3).
    @ObservationIgnored private(set) var timingSource = SessionChatOpenTiming.Source.replica
    @ObservationIgnored private var open = OpenMeasurement()
    /// The screen waits for the replica's first read and draws no feed yet: a chat that came first is not seen.
    @ObservationIgnored private var awaitsSession = false
    @ObservationIgnored private var feedEntriesEmpty = false
    /// The `keptAt` of the kept copy whose older entries stand above a partial record; nil when none do.
    private var borrowedAt: Date?
    /// The one recheck of what is shown from a kept copy, at its `keptAt + KeptChats.maxAge`, and that `keptAt`.
    @ObservationIgnored private var keptExpiry: Task<Void, Never>?
    @ObservationIgnored private var keptExpiryAt: Date?
    @ObservationIgnored private var newestLocalRow: LocalRow?
    @ObservationIgnored private var shownLocalRows: Set<LocalRow> = []
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "SessionChatViewModel")
    nonisolated private static let timingLogger = Logger(subsystem: "WatchtowerMobile", category: "SessionChatTiming")

    /// One screen open's numbers while it is measured.
    private struct OpenMeasurement {
        var start: TimeInterval?
        /// The tap's context (board #3119), taken with `start`.
        var tap: SessionChatOpenTimings.Tap?
        var finished = false
        /// The open has no confirm sample left to take (#4099): it was taken, or before any content the screen
        /// closed, the app went to the background or the session was found missing. Apart from `finished`: the
        /// sample ends at the content, the open at its first frame.
        var confirmSettled = false
        /// When the record (never the kept copy) arrived.
        var tapToRecordMs: Int?
        /// The record's decode.
        var decodeMs: Int?
        /// When the kept copy's newest bubble was drawn, before the record arrived.
        var keptFrameMs: Int?
        /// The feed is on its way to a reading place: the end on screen is not yet what the chat opens at.
        var awaitsPlace = false
        /// When that end was drawn, for a place that is not reached.
        var endFrameMs: Int?
        /// That end was the kept copy's (#3463): the record may have replaced it by the time the place is given up.
        var endFrameKept = false
        let decoded = OSAllocatedUnfairLock<Int?>(initialState: nil)
    }

    static let waitLimit: TimeInterval = 60
    /// How long a sent line keeps its bubble while the feed catches up.
    static let sentLimit: TimeInterval = 90

    /// One line the phone sent, as its bubble.
    struct SentLine: Identifiable, Equatable {
        let id: String
        let text: String
        let sentAt: Date
        /// The send on the model's clock, until its confirm sample is taken; nil when there is none to take: sent
        /// before this screen or from another one, the feed already had the line when its row was first seen, its
        /// bubble was dropped, or the screen was closed or the app went to the background since.
        var tappedAt: TimeInterval?
        var uploadIDs: [String] = []
        /// `text` stands for the images ("2 images"): the owner typed nothing.
        var imagesOnly = false

        /// The feed shows it once an owner entry with its text is dated at or
        /// after the send. A line with images is there as its text and the
        /// uploads' paths, or the image markers the agent records for them.
        func isShown(in chat: SessionChat) -> Bool {
            chat.entries.contains { entry in
                entry.kind == .owner && (entry.at ?? .distantPast) >= sentAt && matches(entry.text)
            }
        }

        private func matches(_ entry: String) -> Bool {
            guard uploadIDs.isEmpty else {
                let hasMarker = entry.range(of: Self.imageMarker, options: .regularExpression) != nil
                return (hasMarker || uploadIDs.allSatisfy(entry.contains)) && withoutImages(entry) == (imagesOnly ? "" : withoutImages(text))
            }
            return entry.trimmingCharacters(in: .whitespacesAndNewlines) == text.trimmingCharacters(in: .whitespacesAndNewlines)
        }

        /// Claude Code's "[Image #1]" and the feed's "[image]" (the Desktop's `WorkchatOutgoing`).
        private static let imageMarker = #"\[(?:Image #\d+|image)\]"#

        /// `text` without image markers and this line's upload paths (`…/<upload id>.<ext>`, quoted or not), whitespace collapsed.
        private func withoutImages(_ text: String) -> String {
            let paths = uploadIDs.map { #"\S*/"# + NSRegularExpression.escapedPattern(for: $0) + #"\.\w+["']?"# }
            let bare = ([Self.imageMarker] + paths).reduce(text) { $0.replacingOccurrences(of: $1, with: " ", options: .regularExpression) }
            return bare.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        }
    }

    init(
        sessionID: Int64,
        agentID: String?,
        toolUseID: String? = nil,
        store: ReplicaStore,
        requester: SessionChatRequester,
        recordConfirm: @escaping (ActionKind, Int) -> Void,
        sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(for: .seconds($0)) },
        clock: @escaping @Sendable () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
        decodeClock: (@Sendable () -> TimeInterval)? = nil,
        confirmClock: (@Sendable () -> TimeInterval)? = nil
    ) {
        self.recordConfirm = recordConfirm
        self.confirmClock = confirmClock ?? clock
        self.clock = clock
        self.decodeClock = decodeClock ?? clock
        self.sessionID = sessionID
        self.agentID = agentID
        self.toolUseID = toolUseID
        self.store = store
        self.requester = requester
        self.sleep = sleep
    }

    /// "12 earlier messages — open on the tower", "Loading earlier messages…" for a partial tail, or nil.
    var earlierText: String? { Self.earlierText(chat?.entriesMore ?? 0, partial: chat?.partial ?? false) }

    static let loadingEarlierText = "Loading earlier messages…"

    static func earlierText(_ more: Int, partial: Bool = false) -> String? {
        guard more > 0 else { return nil }
        // A cold open's tail: the full chat follows, so the older entries are on their way.
        if partial { return loadingEarlierText }
        return "\(more) earlier \(more == 1 ? "message" : "messages") — open on the tower"
    }

    private var chatRoute: SessionChatRoute {
        SessionChatRoute(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID)
    }

    /// The screen appeared: observe and ask the Mac for the chat.
    func appeared() {
        shown = true
        // One measurement per screen: a return from a pushed subagent is not an open.
        if open.start == nil {
            open.start = clock()
            open.tap = requester.timings.tapped(chatRoute)
        }
        // Before the observation and the request, so that a record that arrives or a request sent from here on counts.
        // A new screen has no record yet, whatever the replica holds. With the record on screen already (a return
        // from a pushed subagent) this is no open.
        if !hasRecord { requester.chase?.screenAppeared(chatRoute) }
        observe()
        requester.start(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID)
        patience?.cancel()
        patience = nil
        waitingTooLong = false
        if !hasRecord { startPatience() }
        if let shownKeptAt { scheduleKeptExpiry(shownKeptAt) }
    }

    /// Entries of a kept copy are on screen: the whole copy, or its older entries above a partial record. What they
    /// say is running was so then.
    var showsKeptEntries: Bool { shownKeptAt != nil }

    /// The `keptAt` of the kept copy whose entries are on screen.
    private var shownKeptAt: Date? { keptAt ?? borrowedAt }

    /// The tower's record arrived: it is on screen, alone or under a kept copy's older entries.
    private var hasRecord: Bool { chat != nil && keptAt == nil }

    /// The screen went away: stop asking.
    func disappeared() {
        shown = false
        dropConfirmTimes()
        restoring(false)
        if open.start != nil, !open.finished {
            // A kept copy drawn before the record still counts as the first frame.
            finishOpen(firstFrameMs: open.keptFrameMs, abandonedMs: elapsedMs())
        }
        requester.stop(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID)
        requester.chase?.screenClosed(chatRoute)
        patience?.cancel()
        patience = nil
        cancelKeptExpiry()
    }

    /// The app went to the background: the clock stops while the device sleeps, so nothing that waits is timed.
    func enteredBackground() {
        dropConfirmTimes()
    }

    /// Whether the screen has a session to show the chat of; nil: the replica was not read yet, and the open waits,
    /// whatever arrives. While it is missing ("Session not found") nothing is confirmed, neither the open nor a line that
    /// waits, also not later; with a session, an open whose chat came before it is confirmed now.
    func noteSession(isMissing: Bool?) { // swiftlint:disable:this discouraged_optional_boolean
        awaitsSession = isMissing == nil
        if isMissing == true { dropConfirmTimes() }
        confirmOpen()
    }

    /// Rechecks what is shown from a kept copy once, when the copy passes `KeptChats.maxAge` (its read then
    /// serves none): it goes from the screen as a copy opened later would not show. Scheduled once per `keptAt`.
    private func scheduleKeptExpiry(_ keptAt: Date) {
        guard shown, keptExpiryAt != keptAt else { return }
        keptExpiry?.cancel()
        keptExpiryAt = keptAt
        // The store's clock decides, as the read that follows does.
        let delay = max(0, store.keptChatRemaining(keptAt: keptAt))
        let sleep = sleep
        keptExpiry = Task { [weak self] in
            await sleep(delay)
            guard !Task.isCancelled, let self else { return }
            keptExpiry = nil
            keptExpiryAt = nil
            recheckKept()
        }
    }

    private func cancelKeptExpiry() {
        keptExpiry?.cancel()
        keptExpiry = nil
        keptExpiryAt = nil
    }

    /// Reads the chat again as the observation would (it fires on writes only, and an expiry writes nothing).
    private func recheckKept() {
        let recordName = SessionChat.recordName(sessionID: sessionID, agentID: agentID)
        let store = store
        let cache = decodeCache
        do {
            let read = try store.reader.read { db in
                try Self.readShown(recordName: recordName, from: db, store: store, cache: cache)
            }
            show(read, recordName: recordName)
        } catch {
            Self.logger.warning("kept chat recheck failed: \(String(describing: error), privacy: .public)")
        }
    }

    private func startPatience() {
        let limit = Self.waitLimit
        let sleep = sleep
        patience = Task { [weak self] in
            await sleep(limit)
            guard !Task.isCancelled else { return }
            guard let self else { return }
            waitingTooLong = !hasRecord
            if waitingTooLong { logWaitingTooLong() }
        }
    }

    /// The newest bubble was drawn. With the record it is the open's last
    /// number; with the kept copy it is the first frame (source `.kept`), and
    /// the open finishes when the record arrives.
    func newestBubbleAppeared() {
        guard open.start != nil, !open.finished else { return }
        guard !open.awaitsPlace else {
            if open.endFrameMs == nil {
                open.endFrameMs = elapsedMs()
                open.endFrameKept = showsKeptEntries
            }
            return
        }
        frameDrawn(at: nil, kept: showsKeptEntries)
    }

    /// The feed is on its way to a reading place, or stopped short of it: then the chat opened at its end, when that
    /// was drawn.
    func restoring(_ isRestoring: Bool) {
        guard open.start != nil, !open.finished, isRestoring != open.awaitsPlace else { return }
        open.awaitsPlace = isRestoring
        if !isRestoring, let endFrameMs = open.endFrameMs { frameDrawn(at: endFrameMs, kept: open.endFrameKept) }
    }

    /// The chat opened at its place, whose newest bubble may never come on screen.
    func placeReached() {
        open.awaitsPlace = false
        newestBubbleAppeared()
    }

    /// `ms`: when the frame was drawn, nil for now. `kept`: whether that frame was the kept copy's, as it stood when
    /// the frame was drawn.
    private func frameDrawn(at ms: Int?, kept: Bool) {
        // The source is what was on screen at the frame: a record that arrived and went away
        // before its bubble was drawn leaves the kept copy's frame.
        if kept, open.keptFrameMs == nil {
            open.keptFrameMs = ms ?? elapsedMs()
            timingSource = .kept
        }
        if open.tapToRecordMs != nil {
            finishOpen(firstFrameMs: open.keptFrameMs ?? ms ?? elapsedMs(), abandonedMs: nil)
        }
    }

    /// One of this phone's own rows in the feed: a queued line or a sent one.
    /// The same line is one of each in turn, so the kind is part of the key.
    enum LocalRow: Hashable {
        case pending(String)
        case sent(String)
    }

    /// The feed's shape as the view lays it out: whether the transcript has
    /// entries yet, and the newest of this phone's own rows (a sent or queued
    /// line). With entries the newest entry's bubble decides the first frame;
    /// without, the newest own row does, once it is on screen.
    func feedChanged(entriesEmpty: Bool, newestLocalRow: LocalRow?) {
        feedEntriesEmpty = entriesEmpty
        self.newestLocalRow = newestLocalRow
        firstFrameFromLocalRow()
    }

    func localRowAppeared(_ row: LocalRow) {
        shownLocalRows.insert(row)
        firstFrameFromLocalRow()
    }

    func localRowDisappeared(_ row: LocalRow) {
        shownLocalRows.remove(row)
    }

    private func firstFrameFromLocalRow() {
        guard feedEntriesEmpty, let newest = newestLocalRow, shownLocalRows.contains(newest) else { return }
        newestBubbleAppeared()
    }

    private func elapsedMs() -> Int {
        Self.milliseconds(from: open.start ?? clock(), to: clock())
    }

    nonisolated static func milliseconds(from start: TimeInterval, to end: TimeInterval) -> Int {
        max(0, Int(((end - start) * 1000).rounded()))
    }

    /// The record arrived (internal, not private, so the timing tests can drive it).
    func recordArrived(_ record: SessionChat) {
        guard open.start != nil, !open.finished, open.tapToRecordMs == nil else { return }
        open.tapToRecordMs = elapsedMs()
        open.decodeMs = open.decoded.withLock { $0 }
        // The kept copy was drawn first: the record completes that open.
        if let keptFrameMs = open.keptFrameMs {
            finishOpen(firstFrameMs: keptFrameMs, abandonedMs: nil)
            return
        }
        // The arriving record decides, not the shape the view reported while there was none.
        feedEntriesEmpty = !record.entries.contains(where: WorkchatAgents.isDialog)
        firstFrameFromLocalRow()
    }

    /// The kept copy is on screen, before the record or after it went away: its own rows may be its first frame.
    private func keptArrived(_ kept: SessionChat) {
        guard open.start != nil, !open.finished, open.keptFrameMs == nil else { return }
        feedEntriesEmpty = !kept.entries.contains(where: WorkchatAgents.isDialog)
        firstFrameFromLocalRow()
    }

    private func finishOpen(firstFrameMs: Int?, abandonedMs: Int?) {
        open.finished = true
        let timing = SessionChatOpenTiming(
            tapToRecordMs: open.tapToRecordMs, decodeMs: open.decodeMs,
            firstFrameMs: firstFrameMs, abandonedMs: abandonedMs, source: timingSource
        )
        Self.timingLogger.info("""
        open tap_to_record_ms=\(Self.field(timing.tapToRecordMs), privacy: .public) \
        decode_ms=\(Self.field(timing.decodeMs), privacy: .public) \
        first_frame_ms=\(Self.field(timing.firstFrameMs), privacy: .public) \
        abandoned_ms=\(Self.field(timing.abandonedMs), privacy: .public) \
        source=\(timing.source.rawValue, privacy: .public)
        """)
        requester.timings.record(timing, tap: open.tap)
    }

    /// No record after the wait limit: the Mac may be asleep. The open stays measured.
    private func logWaitingTooLong() {
        // A record that went away after the first frame restarts the wait; that open is done.
        guard open.start != nil, !open.finished, open.tapToRecordMs == nil else { return }
        waitingTooLongLogs += 1
        Self.timingLogger.info("open tap_to_record_ms=none waited_ms=\(self.elapsedMs(), privacy: .public)")
    }

    nonisolated private static func field(_ value: Int?) -> String {
        value.map(String.init) ?? "none"
    }

    /// A line of the outbox the chat's session is told, as the screen sees it.
    struct Outgoing: Equatable {
        let id: String
        let text: String
        let sentAt: Date
        let failed: Bool
        let uploadIDs: [String]
        let imagesOnly: Bool

        /// nil for anything but a text line (a Finish request has no bubble).
        init?(_ row: SessionInputModel.LineRow) {
            guard row.pending.action.kind == .sessionInput else { return nil }
            id = row.id
            text = row.text
            sentAt = row.pending.createdAt
            uploadIDs = row.uploadIDs
            imagesOnly = !row.uploadIDs.isEmpty && row.pending.action.params["text"] == .string("")
            if case .failed = row.state { failed = true } else { failed = false }
        }

        init(id: String, text: String, sentAt: Date, failed: Bool = false) {
            self.id = id
            self.text = text
            self.sentAt = sentAt
            self.failed = failed
            uploadIDs = []
            imagesOnly = false
        }
    }

    /// The outbox rows now: a text line that leaves the outbox without
    /// having failed was applied, and keeps a bubble until the feed shows it
    /// or 90 s pass. `isRead`: the replica's outbox was read; false while the
    /// screen has no session yet, whose first rows are not sent just now.
    func noteOutgoing(_ rows: [Outgoing], isRead: Bool = true) {
        let current = Set(rows.map(\.id))
        let sentHere = knowsOutbox && shown
        knowsOutbox = knowsOutbox || isRead
        for row in rows {
            guard !row.failed else {
                tracked[row.id] = nil
                dropSent(row.id) // its bubble from before it came back
                continue
            }
            var line = SentLine(
                id: row.id, text: row.text, sentAt: row.sentAt, tappedAt: nil,
                uploadIDs: row.uploadIDs, imagesOnly: row.imagesOnly
            )
            // A row can be back after the replica lost the session for a moment, its bubble already a sent one.
            if let known = tracked[row.id] ?? sentLines.first(where: { $0.id == row.id }) {
                line.tappedAt = known.tappedAt // its first time, also when that was taken (nil)
            } else if sentHere, !(chat.map(line.isShown) ?? false) {
                line.tappedAt = confirmClock() // not for a line the feed had before its row: it was never on its way here
            }
            tracked[row.id] = line
        }
        for (id, line) in tracked where !current.contains(id) {
            tracked[id] = nil
            guard !sentLines.contains(where: { $0.id == id }), !(chat.map(line.isShown) ?? false) else { continue }
            sentLines.append(line)
            let sleep = sleep
            expiries[id] = Task { [weak self] in
                await sleep(Self.sentLimit)
                guard !Task.isCancelled else { return }
                self?.dropSent(id)
            }
        }
    }

    /// The line's bubble goes, and with it the timing of its send, should its row be back in the outbox.
    private func dropSent(_ id: String) {
        tracked[id]?.tappedAt = nil
        sentLines.removeAll { $0.id == id }
        expiries[id]?.cancel()
        expiries[id] = nil
    }

    private func dropShownSent() {
        guard let chat else { return }
        for line in sentLines where line.isShown(in: chat) {
            confirmShown(line)
            dropSent(line.id)
        }
        // The feed can show a line before its row leaves the outbox: it is confirmed now and gets no sent bubble.
        for (id, line) in tracked where line.tappedAt != nil && line.isShown(in: chat) {
            confirmShown(line)
            tracked[id]?.tappedAt = nil
        }
    }

    // MARK: - Confirm samples (#4099)

    private func confirmShown(_ line: SentLine) {
        confirm(.sessionInput, from: line.tappedAt)
    }

    /// The first content of this open is on screen: the kept copy or the tower's record, whichever came first.
    private func confirmOpen() {
        guard chat != nil, !awaitsSession, open.start != nil, !open.confirmSettled else { return }
        open.confirmSettled = true
        confirm(.sessionChatRequest, from: open.start)
    }

    private func confirm(_ kind: ActionKind, from start: TimeInterval?) {
        guard let start, let ms = ConfirmInterval.ms(from: start, to: confirmClock()) else { return }
        recordConfirm(kind, ms)
    }

    /// The screen closed, the app left or the session went missing: what shows from here on, also after a return, is not
    /// timed from a tap made before.
    private func dropConfirmTimes() {
        open.confirmSettled = true
        for id in tracked.keys { tracked[id]?.tappedAt = nil }
        for index in sentLines.indices where sentLines[index].tappedAt != nil { sentLines[index].tappedAt = nil }
    }

    private func observe() {
        guard cancellable == nil else { return }
        let recordName = SessionChat.recordName(sessionID: sessionID, agentID: agentID)
        let store = store
        let cache = decodeCache
        let decoded = open.decoded
        let probe = DecodeProbe(clock: decodeClock) { ms in decoded.withLock { $0 = $0 ?? ms } }
        cancellable = ResilientObservation(
            name: "session chat",
            reader: store.reader,
            observation: {
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion, ReplicaStore.keptChatsRegion]) { db in
                    try Self.readShown(recordName: recordName, from: db, store: store, cache: cache, probe: probe)
                }
                .removeDuplicates()
            },
            onWaitingForKeys: { [weak self] in self?.waitingForKeys = true },
            onChange: { [weak self] read in
                self?.show(read, recordName: recordName)
            }
        )
    }

    /// Tells the pull series of a record that arrived under this screen. The one the replica held at the first read did
    /// not, nor does the same record read again (the observation restarted, or a kept copy aged out). Nor does a partial
    /// tail: the full chat follows it, and its socket event can be lost as well.
    private func noteArrival(_ record: SessionChat?) {
        defer { lastRead = .some(record) }
        guard let lastRead, let record, !record.partial, record != lastRead else { return }
        requester.chase?.recordArrived(chatRoute)
    }

    /// Puts one read on screen: the record, else the kept copy. A record that is a partial tail takes the older
    /// entries of the kept copy on screen above it (`joined`), until the full chat arrives, that copy ages out or
    /// its row is wiped. Without one on screen before it the tail shows alone.
    private func show(_ read: ShownChat, recordName: String) {
        if let stamp = read.unopenable { dropKept(recordName: recordName, stamp) }
        noteArrival(read.keptAt == nil ? read.chat : nil)
        if let record = read.chat, read.keptAt == nil {
            recordArrived(record)
            waitingTooLong = false
            patience?.cancel()
            patience = nil
            // The kept row must still exist (a wipe or a drop takes the borrowed entries too), and the join is with
            // what is on screen, so a second read of the same tail, or the next tail, keeps them.
            if record.partial, read.keptStamp != nil, let shownKeptAt,
               !store.keptChatIsExpired(keptAt: shownKeptAt),
               let joined = chat.flatMap({ Self.joined(kept: $0, tail: record) }) {
                chat = joined
                borrowedAt = shownKeptAt
                scheduleKeptExpiry(shownKeptAt)
            } else {
                chat = record
                borrowedAt = nil
                cancelKeptExpiry()
            }
            keptAt = nil
        } else {
            borrowedAt = nil
            chat = read.chat
            keptAt = read.keptAt
            if let kept = read.chat, let keptAt = read.keptAt {
                keptArrived(kept)
                scheduleKeptExpiry(keptAt)
            } else {
                cancelKeptExpiry()
            }
            // No record (none yet, or it went away under an open screen): its wait runs,
            // whether or not a kept copy is shown.
            if shown, patience == nil { startPatience() }
        }
        confirmOpen()
        dropShownSent()
        waitingForKeys = false
    }

    /// The kept entries older than the tail, then the tail; the rest of the record is the tail's. The tail takes the
    /// place of the kept copy's end: the join is where every kept entry from there on is equal in id, kind and time,
    /// none of which its growth changes, to the tail's entry at the same place; where several places are, the first.
    /// Nil when there is no such place (a gap, the agent having written more than a tail since; or a kept end that
    /// the tail does not repeat entry for entry), when no older entry remains above it, or when the tail or the kept
    /// copy is empty. The tail's first entry found higher up in the kept copy is not proof of the place: an id
    /// repeats across a session's files under an older Codex (`L<offset>`). A kept end that the chat repeats exactly
    /// further on is taken for the join. A time can change between reads (an OpenCode entry may take it from another source; the
    /// separator of a conversation with no entry yet has none until its first), and a subagent's report stays last
    /// behind what it writes later: with such an entry in the kept end the tail shows alone. The tail's version of an
    /// entry wins. An older entry is left out only as a repeat of one that stays (in the tail, or above it), two equal
    /// in id, kind and time counting as one; where it is another entry under the same id, the join is refused rather
    /// than leave a hole.
    nonisolated static func joined(kept: SessionChat, tail: SessionChat) -> SessionChat? {
        func isSame(_ a: SessionChat.Entry, _ b: SessionChat.Entry) -> Bool {
            a.id == b.id && a.kind == b.kind && a.at == b.at
        }
        // Only the last `tail.entries.count` places can hold a kept end no longer than the tail.
        let places = max(0, kept.entries.count - tail.entries.count)..<kept.entries.count
        guard let index = places.first(where: { place in
            kept.entries[place...].elementsEqual(tail.entries.prefix(kept.entries.count - place), by: isSame)
        }) else { return nil }
        var staying = Dictionary(tail.entries.map { ($0.id, $0) }) { first, _ in first }
        var older: [SessionChat.Entry] = []
        for entry in kept.entries[..<index] {
            if let other = staying[entry.id] {
                guard isSame(other, entry) else { return nil }
            } else {
                staying[entry.id] = entry
                older.append(entry)
            }
        }
        guard !older.isEmpty else { return nil }
        return SessionChat(
            sessionID: tail.sessionID, agentID: tail.agentID, live: tail.live, entriesMore: tail.entriesMore,
            partial: tail.partial, entries: older + tail.entries, activity: tail.activity)
    }

    /// Drops a kept copy that no longer opens, outside the observation (its
    /// read is read-only); the observation then reads none.
    private func dropKept(recordName: String, _ stamp: KeptChatStamp) {
        let store = store
        Task.detached(priority: .utility) {
            do {
                try store.dropKeptChat(recordName: recordName, epoch: stamp.epoch, seq: stamp.seq)
            } catch {
                Self.logger.warning("kept chat drop failed: \(String(describing: error), privacy: .public)")
            }
        }
    }

    /// What the screen shows: the record, else its kept copy.
    struct ShownChat: Equatable, Sendable {
        var chat: SessionChat?
        /// Set when `chat` is the kept copy.
        var keptAt: Date?
        /// A kept copy that no longer opens (keys rotated): the screen drops it.
        var unopenable: KeptChatStamp?
        /// Beside a partial record: the kept row's stamp (nil when there is none), so the observation sees the
        /// kept row go and the entries borrowed from it leave the screen.
        var keptStamp: KeptChatStamp?
    }

    /// The decode cache's key of a chat's kept copy, beside the record's own key: one entry per chat, which a
    /// newer kept envelope overwrites.
    nonisolated static func keptCacheKey(recordName: String) -> String {
        "\(recordName)#kept"
    }

    /// The kept entry's version: the envelope's stamp and the chat kind's stamp.
    struct KeptVersion: Hashable {
        let stamp: KeptChatStamp
        let kindVersion: Int64
    }

    /// The record when there is one (the record always wins), else the kept
    /// copy, from an already-open database inside the observation. The kept
    /// envelope is opened on a cache miss only: its entry is versioned by the
    /// chat kind's stamp, as the record's own entry is, so a write of another
    /// kind (a heartbeat, the board) opens nothing, while a `session_chat`
    /// write opens it again, exactly when the record would be: keys dropped
    /// since then read `.unopenable` there and the copy is dropped. A locked
    /// keychain throws, as for the record: nothing is dropped, nothing cached. A record that does not open
    /// (`EnvelopeError`) reads as absent, so the kept copy shows instead of the observation retrying.
    nonisolated static func readShown(
        recordName: String,
        from db: Database,
        store: ReplicaStore,
        cache: ReplicaDecodeCache = ReplicaDecodeCache(),
        probe: DecodeProbe? = nil
    ) throws -> ShownChat {
        let kindVersion = try chatKindVersion(from: db, store: store)
        if let chat = try readRecord(recordName: recordName, kindVersion: kindVersion, from: db, store: store, cache: cache, probe: probe) {
            guard chat.partial else { return ShownChat(chat: chat) }
            return ShownChat(chat: chat, keptStamp: try store.keptChatStamp(recordName: recordName, from: db))
        }
        guard let stamp = try store.keptChatStamp(recordName: recordName, from: db) else { return ShownChat() }
        let version = KeptVersion(stamp: stamp, kindVersion: kindVersion)
        return try cache.value(keptCacheKey(recordName: recordName), version: version) {
            switch try store.keptChat(recordName: recordName, from: db) {
            case .none:
                return ShownChat()
            case let .unopenable(epoch, seq):
                return ShownChat(unopenable: KeptChatStamp(epoch: epoch, seq: seq))
            case let .kept(kept):
                do {
                    return ShownChat(chat: try SessionChat.decode(payload: kept.payload), keptAt: kept.keptAt)
                } catch {
                    logger.warning("undecodable kept \(recordName, privacy: .public) skipped")
                    return ShownChat()
                }
            }
        }
    }

    /// Reads the record from an already-open database, inside the observation.
    nonisolated static func read(
        recordName: String,
        from db: Database,
        store: ReplicaStore,
        cache: ReplicaDecodeCache = ReplicaDecodeCache(),
        probe: DecodeProbe? = nil
    ) throws -> SessionChat? {
        try readRecord(
            recordName: recordName, kindVersion: try chatKindVersion(from: db, store: store),
            from: db, store: store, cache: cache, probe: probe
        )
    }

    nonisolated private static func chatKindVersion(from db: Database, store: ReplicaStore) throws -> Int64 {
        try store.kindVersions([SessionChat.sliceKind], from: db)[SessionChat.sliceKind] ?? 0
    }

    /// The record's decode, cached under the chat kind's stamp.
    nonisolated private static func readRecord(
        recordName: String,
        kindVersion: Int64,
        from db: Database,
        store: ReplicaStore,
        cache: ReplicaDecodeCache,
        probe: DecodeProbe?
    ) throws -> SessionChat? {
        try cache.value(recordName, version: kindVersion) {
            let payload: Data?
            do {
                payload = try store.payload(forRecordName: recordName, from: db)
            } catch is EnvelopeError {
                // A row that does not open (a newer format, a bad envelope; the store logged it) reads as absent, so
                // the kept copy shows. A locked keychain or keys not here yet still throw: that is waiting, not gone.
                return nil
            }
            guard let payload else { return nil }
            do {
                let began = probe?.clock()
                let chat = try SessionChat.decode(payload: payload)
                if let probe, let began { probe.report(milliseconds(from: began, to: probe.clock())) }
                return chat
            } catch {
                logger.warning("undecodable \(recordName, privacy: .public) skipped")
                return nil
            }
        }
    }
}
