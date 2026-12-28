import Foundation
import GRDB
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// One Mac's load on the phone (mac load spec §5): the last published numbers and the requests that keep them coming.
/// The hub publishes for 2 minutes after a request, so while the section is on screen and the app in front ("a look")
/// this asks at once, on a change of the period and every minute. A request that does not go out is gone
/// (`ActionOutbox.sendNow`): the next minute asks again. One per hub session, so two Macs' numbers never mix.
@MainActor
@Observable
final class MacLoadWatch {
    static let interval = Duration.seconds(60)

    /// The charts' period.
    var period = MacLoadPeriod.day {
        didSet { if period != oldValue { restartRequests() } }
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
    @ObservationIgnored private var requests: Task<Void, Never>?
    @ObservationIgnored private var silence: Task<Void, Never>?
    @ObservationIgnored private var observation: ResilientObservation?
    @ObservationIgnored private let patience: Duration
    @ObservationIgnored private let clock: any Clock<Duration>
    @ObservationIgnored private let send: @MainActor (MacLoadPeriod) async -> Void
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "MacLoadWatch")

    init(
        patience: Duration,
        foreground: Bool,
        clock: any Clock<Duration> = ContinuousClock(),
        send: @escaping @MainActor (MacLoadPeriod) async -> Void
    ) {
        self.patience = patience
        self.foreground = foreground
        self.clock = clock
        self.send = send
    }

    /// How long a route may stay silent before the Mac is "not answering": the hub publishes every 5 s over the relay
    /// and every 30 s over iCloud.
    static func patience(route: HubRoute?) -> Duration {
        if case .hostedRelay = route { return .seconds(30) }
        return .seconds(90)
    }

    /// One request, sent now or not at all.
    static func request(_ period: MacLoadPeriod, through outbox: ActionOutbox) async {
        do {
            let params = try MacLoadRequestParams(period: period).wireParams()
            try await outbox.sendNow(kind: MacLoadRequestParams.actionKind, params: params)
        } catch {
            logger.info("mac load request not sent: \(String(describing: type(of: error)), privacy: .public)")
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
        restartRequests()
        restartSilence()
    }

    private func restartRequests() {
        requests?.cancel()
        requests = nil
        guard isLooking else { return }
        let clock = clock
        requests = Task { [weak self] in
            while !Task.isCancelled {
                guard self?.ask() != nil else { return }
                do { try await clock.sleep(for: Self.interval) } catch { return }
            }
        }
    }

    /// Starts one request and does not wait for it: a slow send must not shift the next minute's.
    private func ask() {
        let period = period
        guard sending.insert(period).inserted else { return }
        Task {
            await send(period)
            sending.remove(period)
        }
    }

    /// Counts the silence from now: from the look's first request, or from the last thing that came.
    private func restartSilence() {
        silence?.cancel()
        silence = nil
        if notAnswering { notAnswering = false }
        guard isLooking else { return }
        let (clock, patience) = (clock, patience)
        silence = Task { [weak self] in
            do { try await clock.sleep(for: patience) } catch { return }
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
        if answered { restartSilence() }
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
