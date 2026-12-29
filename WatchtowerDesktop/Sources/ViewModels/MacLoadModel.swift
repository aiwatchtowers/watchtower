import Foundation
import WatchtowerCore
import WatchtowerInterface

/// The Mac's load as the daemon measures it, for the This Mac tab, the tray
/// line and the bottom bar (mac load spec §5, look spec §4). It asks only
/// while one of them is on screen: the numbers every 2 s for the tab and the
/// tray, every 5 s for the bar alone; the charts once a minute for the tab.
///
/// Who writes: the saved switch has one writer, `setSaved`, called by the
/// owner of the setting. The live loop with its answer limit, the charts loop
/// and the read of the hour write what they were answered; `disappear` and
/// `setSaved(on: false)` forget it. The switch wins over the viewers: while it
/// is off they are only counted, and nothing is asked. Forgetting wins over
/// the loops: it cancels them first, and a cancelled loop writes nothing. Its
/// read is not cancelled, though: a loop started later joins a read still on
/// its way (`pendingGet`, `pendingHistory`) and shows that read's answer.
@MainActor
@Observable
final class MacLoadModel {
    enum Viewer {
        case tab, tray, bar
    }

    /// No answer in this time counts as none. The daemon itself gives up on
    /// a reading after 3 s and says so.
    static let answerLimit: Duration = .seconds(4)
    private static let tabEvery: Duration = .seconds(2)
    private static let barEvery: Duration = .seconds(5)
    private static let chartsEvery: Duration = .seconds(60)

    private(set) var live: MacLoadLive {
        didSet { updateBarLine() }
    }
    /// The bottom bar's three numbers; nil while the saved switch is off or
    /// the daemon's last answer says it does not measure, dashes without an
    /// answer. Set only to another value, so a read that changes no whole
    /// number draws no view.
    private(set) var barLine: MacLoadBarLine?
    /// The last hour, for the lines in the tiles, whatever period is picked;
    /// nil when its last read failed, and while the tab has no numbers.
    private(set) var lastHour: MacLoadChartData?
    /// The last ones stay for the next viewer, under their own times until
    /// they are read again; so does the finding that there is no history.
    private(set) var charts: MacLoadCharts
    /// The last read of the picked period's charts failed.
    private(set) var historyFailed = false
    /// As last read: the memory chart keeps its scale through a failed reading.
    private(set) var installedMemory: Int64?
    /// As last read, for the same reason: the disk space chart needs it.
    private(set) var diskTotal: Int64?
    var period = MacLoadPeriod.day {
        didSet {
            guard period != oldValue else { return }
            stopCharts()
            updateCharts()
        }
    }

    @ObservationIgnored private var viewers: [Viewer: Int] = [:]
    /// The saved switch, `mac_load.enabled`; on until told, as its default is.
    @ObservationIgnored private var savedOn = true {
        didSet { updateBarLine() }
    }
    @ObservationIgnored private var liveTask: Task<Void, Never>?
    /// The length of the live loop's sleep; nil while it reads.
    @ObservationIgnored private var liveWait: Duration?
    @ObservationIgnored private var chartsTask: Task<Void, Never>?
    /// The hour read of this minute; nil once it has answered.
    @ObservationIgnored private var hourTask: Task<Void, Never>?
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
        updateBarLine() // `didSet` does not run in here
    }

    func appear(_ viewer: Viewer) {
        viewers[viewer, default: 0] += 1
        guard savedOn else { return }
        // The tab and the tray do not sit out the bar's longer sleep. A read
        // on its way serves them too.
        if liveTask == nil || liveWait.map({ $0 > liveEvery }) == true {
            startLive()
        }
        updateCharts()
    }

    func disappear(_ viewer: Viewer) {
        viewers[viewer, default: 0] -= 1
        if viewers.values.allSatisfy({ $0 <= 0 }) {
            viewers = [:]
            stopLive() // the next viewer never sees old numbers
        }
        updateCharts()
    }

    /// The owner of the setting tells the saved switch: once at the start and
    /// after each change, the same value again is no change. Off keeps
    /// nothing for the next time; on reads at once if somebody looks.
    func setSaved(on: Bool) {
        guard on != savedOn else { return }
        savedOn = on
        if !on {
            stopLive()
            forget()
        } else if !viewers.isEmpty {
            startLive()
        }
    }

    /// Assigns only what changes: a daemon that is off comes here with each
    /// of its answers.
    private func forget() {
        stopCharts()
        if charts != .waiting { charts = .waiting }
        if lastHour != nil { lastHour = nil }
        if installedMemory != nil { installedMemory = nil }
        if diskTotal != nil { diskTotal = nil }
    }

    /// The model does not know the bar's own switch; its view asks only while
    /// that is on.
    private func updateBarLine() {
        let line = MacLoadPresentation.barLine(saved: savedOn, bar: true, live: live)
        if line != barLine { barLine = line }
    }

    // MARK: - Numbers

    /// The shortest pace of those who look.
    private var liveEvery: Duration {
        viewers[.tab, default: 0] > 0 || viewers[.tray, default: 0] > 0 ? Self.tabEvery : Self.barEvery
    }

    private func startLive() {
        liveTask?.cancel()
        liveWait = nil
        liveTask = Task { await readLive() }
    }

    private func stopLive() {
        liveTask?.cancel()
        liveTask = nil
        liveWait = nil
        if live != .waiting { live = .waiting }
    }

    private func readLive() async {
        while !Task.isCancelled {
            let answer = await answerOrLate()
            guard !Task.isCancelled else { return }
            live = answer.map(MacLoadLive.answered) ?? .noAnswer
            if let installed = answer?.memTotal { installedMemory = installed }
            if let size = answer?.diskTotal { diskTotal = size }
            updateCharts()
            guard await pause() else { return }
        }
    }

    /// Sleeps for one turn; false when the loop was stopped. `liveWait` then
    /// belongs to the loop that took its place.
    private func pause() async -> Bool {
        guard !Task.isCancelled else { return false }
        let turn = liveEvery
        liveWait = turn
        do { try await clock.sleep(for: turn) } catch { return false }
        guard !Task.isCancelled else { return false }
        liveWait = nil
        return true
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
            if lastHour != nil { lastHour = nil } // not the last one by the next look
            if case .answered(let state) = live, !state.enabled { forget() }
            return
        }
        if chartsTask == nil {
            chartsTask = Task { await self.readCharts() }
        }
    }

    private func stopCharts() {
        chartsTask?.cancel()
        chartsTask = nil
        hourTask?.cancel()
        hourTask = nil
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
        var soon = false
        while !Task.isCancelled {
            // The quick try leaves out an hour that this minute already has.
            if period != .hour, !soon || hourTask != nil { readHour() }
            let next = await chartsNow()
            guard !Task.isCancelled else { return }
            // One read serves both. A period change cancels this loop, so
            // `next` is the picked period's.
            if period == .hour {
                if case .data(let hour) = next { lastHour = hour } else { lastHour = nil }
            }
            if let next {
                charts = next
                historyFailed = false
            } else {
                chartsFailed()
            }
            // A failed read is tried again soon, but only once: the daemon
            // logs each failure. Where the period and the hour both fail,
            // that is two at first, two at the quick try, then two a minute.
            soon = next == nil && !triedAgain
            triedAgain = next == nil
            do { try await clock.sleep(for: soon ? Self.tabEvery : Self.chartsEvery) } catch { return }
        }
    }

    /// Beside the picked period's read, so neither holds up nor fails the
    /// other. The next tick's read takes the place of one that still waits.
    private func readHour() {
        hourTask?.cancel()
        hourTask = Task {
            guard !Task.isCancelled else { return }
            let answer = await sharedHistory(.hour)
            guard !Task.isCancelled else { return }
            lastHour = answer.flatMap { MacLoadChartData($0, period: .hour) }
            if lastHour != nil { hourTask = nil }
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
