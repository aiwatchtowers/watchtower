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
    private(set) var charts: MacLoadCharts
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

    // MARK: - Numbers

    private func readLive() async {
        while !Task.isCancelled {
            let answer = await answerOrLate()
            guard !Task.isCancelled else { return }
            live = answer.map(MacLoadLive.answered) ?? .noAnswer
            updateCharts()
            do { try await clock.sleep(for: Self.liveEvery) } catch { return }
        }
    }

    /// The daemon's answer. One that takes longer than `answerLimit` shows as
    /// none meanwhile; it is still waited for, so reads never pile up.
    private func answerOrLate() async -> MacLoadState? {
        let late = Task {
            do { try await clock.sleep(for: Self.answerLimit) } catch { return }
            guard !Task.isCancelled else { return }
            live = .noAnswer
            updateCharts()
        }
        return await withTaskCancellationHandler {
            let answer = await get()
            late.cancel()
            return answer
        } onCancel: {
            late.cancel()
        }
    }

    // MARK: - Charts

    /// The charts are read while the tab is on screen and the daemon
    /// measures. When it is back after a silence they are read anew.
    private func updateCharts() {
        guard viewers[.tab, default: 0] > 0, live.trayState != nil else {
            stopCharts()
            return
        }
        if chartsTask == nil {
            chartsTask = Task { await self.readCharts() }
        }
    }

    private func stopCharts() {
        chartsTask?.cancel()
        chartsTask = nil
    }

    private func readCharts() async {
        while !Task.isCancelled {
            // Without an answer the last charts stay.
            if let next = await chartsNow(), !Task.isCancelled { charts = next }
            do { try await clock.sleep(for: Self.chartsEvery) } catch { return }
        }
    }

    /// An empty period is not an empty history: only an empty year is, since
    /// a year covers every sample kept.
    private func chartsNow() async -> MacLoadCharts? {
        let period = period
        guard let answer = await history(period), let data = MacLoadChartData(answer, period: period) else { return nil }
        guard data.isEmpty else { return .data(data) }
        if period == .year { return .empty }
        guard let answer = await history(.year), let year = MacLoadChartData(answer, period: .year) else { return nil }
        return year.isEmpty ? .empty : .data(data)
    }
}
