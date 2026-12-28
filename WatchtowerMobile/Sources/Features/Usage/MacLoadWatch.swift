import Foundation
import GRDB
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// One Mac's load on the phone (mac load spec §5): the last published numbers and the requests that keep them coming.
/// The hub publishes for 2 minutes after a request, so while the section is on screen and the app in front ("a look")
/// this asks at once, on a change of the period and every minute. A few seconds away (scrolled past and back) do not end
/// a look. A request that does not go out is gone (`ActionOutbox.sendNow`): the next one follows after `retry`. One per
/// hub session, so two Macs' numbers never mix.
@MainActor
@Observable
final class MacLoadWatch {
    static let interval = Duration.seconds(60)
    /// After a request that was not taken: the network is often not up yet as the app comes to the front.
    static let retry = Duration.seconds(5)
    /// The section may be away this long within one look.
    static let absence = Duration.seconds(5)

    /// The charts' period.
    var period = MacLoadPeriod.day {
        didSet { if period != oldValue { askNow() } }
    }
    private(set) var snapshot = MacLoadSnapshot()
    /// Nothing new came for `patience` in this look.
    private(set) var notAnswering = false
    /// Somebody looks: the section is on screen and the app is in front.
    @ObservationIgnored private(set) var isLooking = false

    @ObservationIgnored private var viewers: Set<UUID> = []
    @ObservationIgnored private var foreground: Bool
    /// The periods whose request is on its way: one that hangs is not joined by more.
    @ObservationIgnored private var sending: Set<MacLoadPeriod> = []
    /// By `elapsed`: when the last look ended, when its next request is due, and since when nothing came.
    @ObservationIgnored private var leftAt: Duration?
    @ObservationIgnored private var nextRequest = Duration.zero
    @ObservationIgnored private var silentSince = Duration.zero
    @ObservationIgnored private var requests: Task<Void, Never>?
    @ObservationIgnored private var silence: Task<Void, Never>?
    @ObservationIgnored private var observation: ResilientObservation?
    @ObservationIgnored private let patience: Duration
    @ObservationIgnored private let clock: any Clock<Duration>
    /// The time on `clock` since this watch was made.
    @ObservationIgnored private let elapsed: () -> Duration
    @ObservationIgnored private let send: @MainActor (MacLoadPeriod) async -> Bool
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "MacLoadWatch")

    init<C: Clock>(
        patience: Duration,
        foreground: Bool,
        clock: C = ContinuousClock(),
        send: @escaping @MainActor (MacLoadPeriod) async -> Bool
    ) where C.Duration == Duration {
        self.patience = patience
        self.foreground = foreground
        self.clock = clock
        let made = clock.now
        elapsed = { made.duration(to: clock.now) }
        self.send = send
    }

    /// How long a route may stay silent before the Mac is "not answering": the hub publishes every 5 s over the relay
    /// and every 30 s over iCloud.
    static func patience(route: HubRoute?) -> Duration {
        if case .hostedRelay = route { return .seconds(30) }
        return .seconds(90)
    }

    /// One request, sent now or not at all. Returns whether the transport took it.
    static func request(_ period: MacLoadPeriod, through outbox: ActionOutbox) async -> Bool {
        do {
            let params = try MacLoadRequestParams(period: period).wireParams()
            let taken = try await outbox.sendNow(kind: MacLoadRequestParams.actionKind, params: params)
            if !taken { logger.info("mac load request not taken") }
            return taken
        } catch {
            logger.info("mac load request not sent: \(String(describing: type(of: error)), privacy: .public)")
            return false
        }
    }

    // MARK: - Looking

    func appear(_ viewer: UUID) {
        viewers.insert(viewer)
        lookChanged()
    }

    func disappear(_ viewer: UUID) {
        viewers.remove(viewer)
        lookChanged()
    }

    /// The app came to the front or left it.
    func setForeground(_ foreground: Bool) {
        self.foreground = foreground
        lookChanged()
    }

    private func lookChanged() {
        let looks = foreground && !viewers.isEmpty
        guard looks != isLooking else { return }
        isLooking = looks
        let now = elapsed()
        if !looks {
            leftAt = now
        } else if leftAt.map({ now - $0 > Self.absence }) ?? true {
            nextRequest = now
            silentSince = now
        }
        restartRequests()
        restartSilence()
    }

    /// Another period: its chart is asked for at once, and the minute counts from there.
    private func askNow() {
        nextRequest = elapsed()
        restartRequests()
    }

    /// Asks when the next request is due, at once if it was due while nobody looked, and every minute from there.
    private func restartRequests() {
        requests?.cancel()
        requests = nil
        guard isLooking else { return }
        let clock = clock
        requests = Task { [weak self] in
            while let wait = self?.untilNextRequest() {
                do { try await clock.sleep(for: wait) } catch { return }
                guard !Task.isCancelled else { return }
                self?.ask()
            }
        }
    }

    private func untilNextRequest() -> Duration { max(.zero, nextRequest - elapsed()) }

    /// Starts one request and does not wait for it: a slow send must not shift the next minute's.
    private func ask() {
        nextRequest = elapsed() + Self.interval
        let period = period
        guard sending.insert(period).inserted else { return }
        Task {
            let taken = await send(period)
            sending.remove(period)
            if !taken { askSoon(period) }
        }
    }

    /// The request for `period` was not taken. Another period picked meanwhile has a request of its own.
    private func askSoon(_ period: MacLoadPeriod) {
        guard period == self.period else { return }
        nextRequest = min(nextRequest, elapsed() + Self.retry)
        restartRequests()
    }

    /// Counts the silence since the look's first request, or since the last thing that came.
    private func restartSilence() {
        silence?.cancel()
        silence = nil
        let left = silentSince + patience - elapsed()
        let silent = isLooking && left <= .zero
        if notAnswering != silent { notAnswering = silent }
        guard isLooking, !silent else { return }
        let clock = clock
        silence = Task { [weak self] in
            do { try await clock.sleep(for: left) } catch { return }
            guard !Task.isCancelled else { return }
            self?.notAnswering = true
        }
    }

    // MARK: - The replica

    func start(store: ReplicaStore) {
        guard observation == nil else { return }
        let cache = ReplicaDecodeCache()
        observation = ResilientObservation(
            name: "mac_load",
            reader: store.reader,
            observation: {
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion]) { db in
                    let versions = try store.kindVersions([.macLoad], from: db)
                    return try cache.value(SliceKind.macLoad.rawValue, version: versions[.macLoad] ?? 0) {
                        try MacLoadSnapshot.read(from: db, store: store)
                    }
                }
                .removeDuplicates()
            },
            onChange: { [weak self] value in self?.receive(value) }
        )
    }

    /// Any changed record is an answer, whatever its time: a Mac that restarted may publish an earlier one. Records
    /// that went are none.
    func receive(_ value: MacLoadSnapshot) {
        guard value != snapshot else { return }
        if value.skippedRecords > snapshot.skippedRecords {
            Self.logger.warning("\(value.skippedRecords) undecodable mac_load records skipped")
        }
        let answered = value.now != nil || !value.charts.isEmpty
        snapshot = value
        guard answered else { return }
        silentSince = elapsed()
        restartSilence()
    }
}

extension HubSession {
    static func makeMacLoad(_ outbox: ActionOutbox, route: HubRoute?, foreground: Bool) -> MacLoadWatch {
        MacLoadWatch(patience: MacLoadWatch.patience(route: route), foreground: foreground) { period in
            await MacLoadWatch.request(period, through: outbox)
        }
    }

    /// This Mac publishes its load: the switch is on there.
    var offersMacLoad: Bool {
        workbenchReplica.snapshot.heartbeat?.capabilities?.macLoadOn == true
    }
}
