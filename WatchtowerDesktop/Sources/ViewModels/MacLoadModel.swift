import Foundation
import WatchtowerCore
import WatchtowerInterface

/// The Mac's load as the daemon measures it, for the This Mac tab and the
/// tray line (mac load spec §5). It asks only while one of them is on screen:
/// the numbers every 2 s for both, the charts once a minute for the tab.
@MainActor
@Observable
final class MacLoadModel {
    enum Viewer {
        case tab, tray
    }

    /// No answer in this time counts as none. The daemon itself gives up on
    /// a reading after 3 s and says so.
    static let answerLimit: Duration = .seconds(4)
    private static let liveEvery: Duration = .seconds(2)
    private static let chartsEvery: Duration = .seconds(60)

    private(set) var live: MacLoadLive
    /// The last ones stay for the next viewer, under their own times until
    /// they are read again; so does the finding that there is no history.
    private(set) var charts: MacLoadCharts
    /// The last read of the picked period's charts failed.
    private(set) var historyFailed = false
    /// As last read: the memory chart keeps its scale through a failed reading.
    private(set) var installedMemory: Int64?
    var period = MacLoadPeriod.day {
        didSet {
            guard period != oldValue else { return }
            stopCharts()
            updateCharts()
        }
    }

    @ObservationIgnored private var viewers: [Viewer: Int] = [:]
    @ObservationIgnored private var liveTask: Task<Void, Never>?
    @ObservationIgnored private var chartsTask: Task<Void, Never>?
    /// The reads on their way. The tower client does not cancel one, so the
    /// next viewer waits for it instead of adding another.
    @ObservationIgnored private var pendingGet: Task<MacLoadState?, Never>?
    @ObservationIgnored private var pendingHistory: [MacLoadPeriod: Task<MacLoadHistory?, Never>] = [:]
    @ObservationIgnored private let clock: any Clock<Duration>
    @ObservationIgnored private let get: @MainActor () async -> MacLoadState?
    @ObservationIgnored private let history: @MainActor (MacLoadPeriod) async -> MacLoadHistory?

    /// `get` and `history` answer nil when the daemon does not.
    init(
        live: MacLoadLive = .waiting,
        charts: MacLoadCharts = .waiting,
        clock: any Clock<Duration> = ContinuousClock(),
        get: @escaping @MainActor () async -> MacLoadState?,
        history: @escaping @MainActor (MacLoadPeriod) async -> MacLoadHistory?
    ) {
        self.live = live
        self.charts = charts
        self.clock = clock
        self.get = get
        self.history = history
    }

    func appear(_ viewer: Viewer) {
        viewers[viewer, default: 0] += 1
        if liveTask == nil {
            liveTask = Task { await self.readLive() }
        }
        updateCharts()
    }

    func disappear(_ viewer: Viewer) {
        viewers[viewer, default: 0] -= 1
        if viewers.values.allSatisfy({ $0 <= 0 }) {
            viewers = [:]
            liveTask?.cancel()
            liveTask = nil
            live = .waiting // the next viewer never sees old numbers
        }
        updateCharts()
    }

    /// The feature was switched off: nothing is kept for the next time.
    func drop() {
        stopCharts()
        charts = .waiting
        installedMemory = nil
    }

    // MARK: - Numbers

    private func readLive() async {
        while !Task.isCancelled {
            let answer = await answerOrLate()
            guard !Task.isCancelled else { return }
            live = answer.map(MacLoadLive.answered) ?? .noAnswer
            if let installed = answer?.memTotal { installedMemory = installed }
            updateCharts()
            do { try await clock.sleep(for: Self.liveEvery) } catch { return }
        }
    }

    /// The daemon's answer. One that takes longer than `answerLimit` shows as
    /// none meanwhile; it is still waited for.
    private func answerOrLate() async -> MacLoadState? {
        let late = Task {
            do { try await clock.sleep(for: Self.answerLimit) } catch { return }
            guard !Task.isCancelled else { return }
            live = .noAnswer
            updateCharts()
        }
        return await withTaskCancellationHandler {
            let answer = await sharedGet()
            late.cancel()
            return answer
        } onCancel: {
            late.cancel()
        }
    }

    private func sharedGet() async -> MacLoadState? {
        if let pendingGet { return await pendingGet.value }
        let read = Task {
            let answer = await get()
            pendingGet = nil
            return answer
        }
        pendingGet = read
        return await read.value
    }

    private func sharedHistory(_ period: MacLoadPeriod) async -> MacLoadHistory? {
        if let pending = pendingHistory[period] { return await pending.value }
        let read = Task {
            let answer = await history(period)
            pendingHistory[period] = nil
            return answer
        }
        pendingHistory[period] = read
        return await read.value
    }

    // MARK: - Charts

    /// The charts are read while the tab is on screen and the daemon
    /// measures. A daemon that is off drops them.
    private func updateCharts() {
        guard viewers[.tab, default: 0] > 0, live.trayState != nil else {
            stopCharts()
            if case .answered(let state) = live, !state.enabled { drop() }
            return
        }
        if chartsTask == nil {
            chartsTask = Task { await self.readCharts() }
        }
    }

    private func stopCharts() {
        chartsTask?.cancel()
        chartsTask = nil
        if historyFailed { historyFailed = false }
        endChartsAtTheirOwnTime()
    }

    private func chartsFailed() {
        historyFailed = true
        // What an earlier read found is not known any more.
        if charts == .empty { charts = .waiting }
        endChartsAtTheirOwnTime()
    }

    private func endChartsAtTheirOwnTime() {
        guard case .data(var data) = charts, data.endsNow else { return }
        data.endsNow = false
        charts = .data(data)
    }

    private func readCharts() async {
        var triedAgain = false
        while !Task.isCancelled {
            let next = await chartsNow()
            guard !Task.isCancelled else { return }
            if let next {
                charts = next
                historyFailed = false
            } else {
                chartsFailed()
            }
            // A failed read is tried again soon, but only once: the daemon
            // logs each failure.
            let soon = next == nil && !triedAgain
            triedAgain = next == nil
            do { try await clock.sleep(for: soon ? Self.liveEvery : Self.chartsEvery) } catch { return }
        }
    }

    /// An empty period is not an empty history: only an empty year is, since
    /// a year covers every sample kept.
    private func chartsNow() async -> MacLoadCharts? {
        let period = period
        guard let answer = await sharedHistory(period), let data = MacLoadChartData(answer, period: period) else { return nil }
        guard data.isEmpty else { return .data(data) }
        if period == .year { return .empty }
        guard !Task.isCancelled else { return nil } // nobody waits for the year
        guard let answer = await sharedHistory(.year), let year = MacLoadChartData(answer, period: .year) else { return nil }
        return year.isEmpty ? .empty : .data(data)
    }
}
