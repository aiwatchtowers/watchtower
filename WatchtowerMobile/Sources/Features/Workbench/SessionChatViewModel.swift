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

/// The last finished chat open's numbers, kept in memory until the next
/// `session_chat_request` of any chat carries them to the Mac, once.
@MainActor
final class SessionChatOpenTimings {
    /// Numbers taken for a send, with the generation they were recorded in.
    struct Taken {
        let timing: SessionChatOpenTiming
        fileprivate let generation: Int
    }

    private(set) var last: SessionChatOpenTiming?
    private var generation = 0

    func record(_ timing: SessionChatOpenTiming) {
        generation += 1
        last = timing
    }

    /// The numbers to send now; they are cleared.
    func take() -> Taken? {
        guard let timing = last else { return nil }
        last = nil
        return Taken(timing: timing, generation: generation)
    }

    /// A send that did not go out gives the numbers back, unless a newer open
    /// was recorded since (then these are stale, whether or not it was sent).
    func putBack(_ taken: Taken) {
        if last == nil, generation == taken.generation { last = taken.timing }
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
    /// still waits in the outbox (the Mac was away) is not queued again: the
    /// Mac would otherwise see a backlog of repeats once it is back.
    static func sending(
        through outbox: ActionOutbox,
        store: ReplicaStore,
        ticks: @escaping () -> AsyncStream<Void> = SessionChatRequester.clockTicks
    ) -> SessionChatRequester {
        let timings = SessionChatOpenTimings()
        return SessionChatRequester(ticks: ticks, timings: timings) { route in
            let entity = SliceKind.terminalSession.recordName(id: String(route.sessionID))
            let base = SessionChatRequestParams(sessionID: route.sessionID, subagentID: route.agentID, toolUseID: route.toolUseID)
            let params = try base.wireParams()
            // A queued request older than this would reach the Mac too late
            // to open a watch (it opens none past five minutes), so a fresh
            // one goes out beside it.
            let queued = try store.pendingActions(forEntity: entity).contains {
                $0.state == .pending && $0.action.kind == SessionChatRequestParams.actionKind
                    && Self.sameRoute($0.action.params, params)
                    && Date().timeIntervalSince($0.createdAt) < Self.queuedRequestFreshness
            }
            guard !queued else { return }
            // The last open's numbers ride on this request once; a request that
            // did not go out gives them back.
            let taken = timings.take()
            do {
                let sent = try SessionChatRequestParams(
                    sessionID: route.sessionID, subagentID: route.agentID, toolUseID: route.toolUseID, lastOpen: taken?.timing
                ).wireParams()
                try await outbox.enqueue(kind: SessionChatRequestParams.actionKind, entityRecordName: entity, params: sent)
            } catch {
                if let taken { timings.putBack(taken) }
                throw error
            }
        }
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

/// Times a record's decode on the observation's reader thread.
struct DecodeProbe: Sendable {
    let clock: @Sendable () -> TimeInterval
    let report: @Sendable (Int) -> Void
}

/// One open chat: observes its `session_chat` record and keeps the Mac
/// asked while the screen is up. An undecodable record reads as absent.
@MainActor
@Observable
final class SessionChatViewModel {
    let sessionID: Int64
    let agentID: String?
    let toolUseID: String?
    private(set) var chat: SessionChat?
    /// 60 s went by with no record: the Mac may be asleep.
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
    @ObservationIgnored private var tracked: [String: SentLine] = [:]
    @ObservationIgnored private var expiries: [String: Task<Void, Never>] = [:]
    @ObservationIgnored let decodeCache = ReplicaDecodeCache()
    @ObservationIgnored private let clock: @Sendable () -> TimeInterval
    @ObservationIgnored private let decodeClock: @Sendable () -> TimeInterval
    /// How many times the wait limit was logged for an open still awaiting its record.
    @ObservationIgnored private(set) var waitingTooLongLogs = 0
    /// What the open drew from; the kept chat sets `.kept` (Part 3).
    @ObservationIgnored var timingSource = SessionChatOpenTiming.Source.replica
    @ObservationIgnored private var open = OpenMeasurement()
    @ObservationIgnored private var feedEntriesEmpty = false
    @ObservationIgnored private var newestLocalRow: LocalRow?
    @ObservationIgnored private var shownLocalRows: Set<LocalRow> = []
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "SessionChatViewModel")
    nonisolated private static let timingLogger = Logger(subsystem: "WatchtowerMobile", category: "SessionChatTiming")

    /// One screen open's numbers while it is measured.
    private struct OpenMeasurement {
        var start: TimeInterval?
        var finished = false
        var tapToRecordMs: Int?
        var decodeMs: Int?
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

        /// The feed shows it once an owner entry with its text is dated at or
        /// after the send.
        func isShown(in chat: SessionChat) -> Bool {
            chat.entries.contains {
                $0.kind == .owner
                    && $0.text.trimmingCharacters(in: .whitespacesAndNewlines) == text.trimmingCharacters(in: .whitespacesAndNewlines)
                    && ($0.at ?? .distantPast) >= sentAt
            }
        }
    }

    init(
        sessionID: Int64,
        agentID: String?,
        toolUseID: String? = nil,
        store: ReplicaStore,
        requester: SessionChatRequester,
        sleep: @escaping (TimeInterval) async -> Void = { try? await Task.sleep(for: .seconds($0)) },
        clock: @escaping @Sendable () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
        decodeClock: (@Sendable () -> TimeInterval)? = nil
    ) {
        self.clock = clock
        self.decodeClock = decodeClock ?? clock
        self.sessionID = sessionID
        self.agentID = agentID
        self.toolUseID = toolUseID
        self.store = store
        self.requester = requester
        self.sleep = sleep
    }

    /// "12 earlier messages — open on the Mac" or nil.
    var earlierText: String? { Self.earlierText(chat?.entriesMore ?? 0) }

    static func earlierText(_ more: Int) -> String? {
        guard more > 0 else { return nil }
        return "\(more) earlier \(more == 1 ? "message" : "messages") — open on the tower"
    }

    /// The screen appeared: observe and ask the Mac for the chat.
    func appeared() {
        shown = true
        // One measurement per screen: a return from a pushed subagent is not an open.
        if open.start == nil { open.start = clock() }
        observe()
        requester.start(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID)
        patience?.cancel()
        patience = nil
        waitingTooLong = false
        if chat == nil { startPatience() }
    }

    /// The screen went away: stop asking.
    func disappeared() {
        shown = false
        if open.start != nil, !open.finished {
            finishOpen(firstFrameMs: nil, abandonedMs: elapsedMs())
        }
        requester.stop(sessionID: sessionID, agentID: agentID, toolUseID: toolUseID)
        patience?.cancel()
        patience = nil
    }

    private func startPatience() {
        let limit = Self.waitLimit
        let sleep = sleep
        patience = Task { [weak self] in
            await sleep(limit)
            guard !Task.isCancelled else { return }
            self?.waitingTooLong = self?.chat == nil
            if self?.waitingTooLong == true { self?.logWaitingTooLong() }
        }
    }

    /// The newest bubble was drawn: the open's last number.
    func newestBubbleAppeared() {
        guard open.start != nil, !open.finished, open.tapToRecordMs != nil else { return }
        finishOpen(firstFrameMs: elapsedMs(), abandonedMs: nil)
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

    func recordArrived(_ record: SessionChat) {
        guard open.start != nil, !open.finished, open.tapToRecordMs == nil else { return }
        // The arriving record decides, not the shape the view reported while there was none.
        feedEntriesEmpty = WorkchatAgents.dialog(record.entries).isEmpty
        open.tapToRecordMs = elapsedMs()
        open.decodeMs = open.decoded.withLock { $0 }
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
        requester.timings.record(timing)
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

        /// nil for anything but a text line (a Finish request has no bubble).
        init?(_ row: SessionInputModel.LineRow) {
            guard row.pending.action.kind == .sessionInput else { return nil }
            id = row.id
            text = row.text
            sentAt = row.pending.createdAt
            if case .failed = row.state { failed = true } else { failed = false }
        }

        init(id: String, text: String, sentAt: Date, failed: Bool = false) {
            self.id = id
            self.text = text
            self.sentAt = sentAt
            self.failed = failed
        }
    }

    /// The outbox rows now: a text line that leaves the outbox without
    /// having failed was applied, and keeps a bubble until the feed shows it
    /// or 90 s pass.
    func noteOutgoing(_ rows: [Outgoing]) {
        let current = Set(rows.map(\.id))
        for row in rows {
            tracked[row.id] = row.failed ? nil : SentLine(id: row.id, text: row.text, sentAt: row.sentAt)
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

    private func dropSent(_ id: String) {
        sentLines.removeAll { $0.id == id }
        expiries[id]?.cancel()
        expiries[id] = nil
    }

    private func dropShownSent() {
        guard let chat else { return }
        for line in sentLines where line.isShown(in: chat) { dropSent(line.id) }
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
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion]) { db in
                    try Self.read(recordName: recordName, from: db, store: store, cache: cache, probe: probe)
                }
                .removeDuplicates()
            },
            onWaitingForKeys: { [weak self] in self?.waitingForKeys = true },
            onChange: { [weak self] value in
                self?.chat = value
                if let value {
                    self?.recordArrived(value)
                    self?.waitingTooLong = false
                    self?.patience?.cancel()
                    self?.patience = nil
                    self?.dropShownSent()
                } else if self?.shown == true, self?.patience == nil {
                    // The record went away under an open screen.
                    self?.startPatience()
                }
                self?.waitingForKeys = false
            }
        )
    }

    /// Reads from an already-open database, inside the observation.
    nonisolated static func read(
        recordName: String,
        from db: Database,
        store: ReplicaStore,
        cache: ReplicaDecodeCache = ReplicaDecodeCache(),
        probe: DecodeProbe? = nil
    ) throws -> SessionChat? {
        let versions = try store.kindVersions([SessionChat.sliceKind], from: db)
        return try cache.value(recordName, version: versions[SessionChat.sliceKind] ?? 0) {
            guard let payload = try store.payload(forRecordName: recordName, from: db) else { return nil }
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
