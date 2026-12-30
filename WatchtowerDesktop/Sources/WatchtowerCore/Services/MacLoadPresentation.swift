import Foundation
import WatchtowerInterface

/// The periods of the load's charts, by their `mac_load.history` names.
package enum MacLoadPeriod: String, CaseIterable, Sendable {
    case hour, day, week, year

    package var title: String { rawValue.capitalized }
}

/// What the daemon last said about the load.
package enum MacLoadLive: Equatable, Sendable {
    /// Not answered yet.
    case waiting
    /// Its last answer. A number that could not be read is absent.
    case answered(MacLoadState)
    /// It is not running, does not answer in time or refuses.
    case noAnswer

    /// The numbers while the daemon measures. The tray line is there only then.
    package var trayState: MacLoadState? {
        if case .answered(let state) = self, state.enabled { state } else { nil }
    }

    /// The sentence under the numbers.
    package func note(charts: MacLoadCharts) -> String? {
        if self == .noAnswer { return MacLoadPresentation.noService }
        return charts == .empty ? MacLoadPresentation.historyStarts : nil
    }
}

/// The charts of the This Mac tab.
package enum MacLoadCharts: Equatable, Sendable {
    /// Not read yet.
    case waiting
    /// Nothing has been collected at all.
    case empty
    case data(MacLoadChartData)
}

/// The texts of the Mac's load (mac load spec §5). An absent number is a
/// dash, never 0.
package enum MacLoadPresentation {
    package static let tabTitle = "This Mac"
    package static let historyStarts = "History starts now. The first chart appears in a few minutes."
    package static let historyFailed = "The history could not be read."
    package static let noService = "No live numbers: Watchtower's background service is not running."
    package static let absent = "–"

    static let gibibyte = Double(1 << 30)
    private static let mebibyte = Double(1 << 20)
    private static let gigabyte = 1e9

    package static func trayCPU(_ load: MacLoadState?) -> String { "CPU " + cpu(load) }
    package static func trayMemory(_ load: MacLoadState?) -> String { "RAM " + memory(load) }

    package static func cpu(_ load: MacLoadState?) -> String {
        load?.cpuPercent.map(percent) ?? absent
    }

    package static func memory(_ load: MacLoadState?) -> String {
        [memoryUsed(load), swap(load?.swapUsed)].compactMap { $0 }.joined(separator: " · ")
    }

    /// Without the swap: the tile and the tray column have that in a line of its own.
    package static func memoryUsed(_ load: MacLoadState?) -> String {
        guard let used = load?.memUsed, let total = load?.memTotal else { return absent }
        return "\(whole(Double(used) / gibibyte)) \(ofMemory(total))"
    }

    /// Nil when no swap is in use.
    static func swap(_ bytes: Int64?) -> String? {
        guard let bytes, bytes > 0 else { return nil }
        return "swap " + swapSize(Double(bytes))
    }

    package static func diskFree(_ load: MacLoadState?) -> String {
        guard let free = load?.diskFree else { return absent }
        return diskSize(free) + " free"
    }

    package static func disk(_ load: MacLoadState?) -> String {
        guard let used = diskUsedPercent(load) else { return diskFree(load) }
        return "\(diskFree(load)) · \(used) used"
    }

    package static func diskUsedPercent(_ load: MacLoadState?) -> String? {
        diskShare(load).map(percent)
    }

    /// The disk space chart for VoiceOver, by `diskUsedPercent`.
    package static func spokenDisk(_ usedPercent: String?) -> String { usedPercent.map(diskUsedHeader) ?? absent }

    package static func percent(_ value: Double) -> String { "\(whole(value))%" }

    private static func swapSize(_ bytes: Double) -> String {
        let gigabytes = whole(bytes / gibibyte)
        return gigabytes > 0 ? "\(gigabytes) GB" : "\(max(1, whole(bytes / mebibyte))) MB"
    }

    private static func ofMemory(_ total: Int64) -> String { "of \(whole(Double(total) / gibibyte)) GB" }
    private static func diskSize(_ bytes: Int64) -> String { "\(whole(Double(bytes) / gigabyte)) GB" }

    /// Used of installed memory, in percent.
    private static func memoryShare(_ load: MacLoadState?) -> Double? {
        guard let used = load?.memUsed, let total = load?.memTotal, total > 0 else { return nil }
        return 100 * Double(used) / Double(total)
    }

    private static func diskShare(_ load: MacLoadState?) -> Double? {
        guard let free = load?.diskFree, let total = load?.diskTotal, total > 0 else { return nil }
        return 100 * Double(total - free) / Double(total)
    }

    private static func whole(_ value: Double) -> Int { Int(value.rounded()) }
}

/// How loaded a part of the Mac is: the colour of its meter.
package enum MacLoadLevel: Equatable, Sendable {
    case normal, warning, critical
}

/// A small meter. Made of whole percents, so a reading that shows the same
/// number is the same meter.
package struct MacLoadMeter: Equatable, Sendable {
    package static let empty = Self(percent: nil, level: .normal)

    /// Nil for a number that could not be read.
    package let percent: Int?
    package let level: MacLoadLevel

    /// The filled part, 0 to 1.
    package var fill: Double { percent.map { min(max(Double($0) / 100, 0), 1) } ?? 0 }
}

// MARK: - Levels, tiles and card headers

extension MacLoadPresentation {
    /// CPU and the used share of the disk: the Stream Deck's rule.
    package static func level(percent: Int?) -> MacLoadLevel {
        switch percent ?? 0 {
        case 90...: .critical
        case 70...: .warning
        default: .normal
        }
    }

    /// Memory: its `mem_pressure`, never its share.
    package static func level(pressure: String?) -> MacLoadLevel {
        switch pressure {
        case "critical": .critical
        case "warning": .warning
        default: .normal
        }
    }

    package static func cpuMeter(_ load: MacLoadState?) -> MacLoadMeter { meter(load?.cpuPercent) }
    package static func diskMeter(_ load: MacLoadState?) -> MacLoadMeter { meter(diskShare(load)) }

    package static func memoryMeter(_ load: MacLoadState?) -> MacLoadMeter {
        guard let share = memoryShare(load) else { return .empty }
        return MacLoadMeter(percent: whole(share), level: level(pressure: load?.memPressure))
    }

    private static func meter(_ value: Double?) -> MacLoadMeter {
        let percent = value.map(whole)
        return MacLoadMeter(percent: percent, level: level(percent: percent))
    }

    /// The memory tile's second line.
    package static func memoryNote(_ load: MacLoadState?) -> String? {
        let parts = [swap(load?.swapUsed), load?.memPressure.map { "pressure " + $0 }].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// The disk tile's second line.
    package static func diskNote(_ load: MacLoadState?) -> String? {
        guard let used = diskUsedPercent(load), let total = load?.diskTotal else { return nil }
        return "\(used) used of \(diskSize(total))"
    }

    /// The memory card's header; nil when the installed memory was never read.
    package static func memoryInstalled(_ installed: Int64?) -> String? { installed.map(ofMemory) }

    /// The disk space card's header while it draws free space.
    package static func diskFreeHeader(_ load: MacLoadState?) -> String {
        load?.diskFree.map { "free, " + diskSize($0) } ?? "free"
    }

    /// The disk space card's header while it draws the used share, by `diskUsedPercent`.
    package static func diskUsedHeader(_ usedPercent: String?) -> String { usedPercent.map { "used, " + $0 } ?? "used" }

    /// What a card is about, or the change it shows, over its period.
    package static func overTheLast(_ period: MacLoadPeriod, _ what: String) -> String { "\(what) over the last \(period.rawValue)" }

    /// The disk space card for VoiceOver while it draws free space: the
    /// header and the change, as far as they are known.
    package static func spokenFreeSpace(header: String?, change: String?) -> String { spoken([header, change]) }

    /// The CPU tile's second line, by the charts of the picked period: absent
    /// without them, while the tab shows no periods and after a failed read.
    package static func cpuNote(showsPeriods: Bool, historyFailed: Bool, charts: MacLoadChartData?) -> String? {
        showsPeriods && !historyFailed ? charts?.cpuSummary : nil
    }

    fileprivate static func spoken(_ parts: [String?]) -> String {
        let known = parts.compactMap { $0 }
        return known.isEmpty ? absent : known.joined(separator: ", ")
    }

    /// The change of a free space in GB; nil under 1 GB, or under 1.5 quanta
    /// of the history, which is rounded to 0.1% of the disk.
    fileprivate static func diskChange(_ gigabytes: Double, total: Int64) -> String? {
        let quantum = Double(total) / gigabyte * 0.001
        // The tolerance keeps a change of exactly the threshold that computes a hair under it.
        guard abs(gigabytes) >= max(1, 1.5 * quantum) - 1e-6 else { return nil }
        return "\(gigabytes < 0 ? "−" : "+")\(whole(abs(gigabytes))) GB"
    }

    /// Free gigabytes at a used share of a disk of `total` bytes.
    fileprivate static func freeGigabytes(usedPercent: Double, total: Int64) -> Double {
        Double(total) / gigabyte * (1 - usedPercent / 100)
    }

    /// Whole GB, as the card's header: the history's rounding would show in a decimal.
    fileprivate static func freeText(gigabytes: Double) -> String { "\(whole(gigabytes)) GB free" }
}

// MARK: - The bottom bar and the tray popup

/// The load in the window's bottom bar. Equal for two readings with the same
/// whole percents and levels, so the bar is not drawn again for them.
package struct MacLoadBarLine: Equatable, Sendable {
    package struct Item: Equatable, Sendable {
        package let caption: String
        package let meter: MacLoadMeter

        package var text: String { meter.percent.map { MacLoadPresentation.percent(Double($0)) } ?? MacLoadPresentation.absent }
    }

    package let cpu: Item
    package let memory: Item
    package let disk: Item

    fileprivate init(_ load: MacLoadState?) {
        cpu = Item(caption: "CPU", meter: MacLoadPresentation.cpuMeter(load))
        memory = Item(caption: "RAM", meter: MacLoadPresentation.memoryMeter(load))
        disk = Item(caption: "SSD", meter: MacLoadPresentation.diskMeter(load))
    }

    package var items: [Item] { [cpu, memory, disk] }

    /// For VoiceOver, which reads the group as one button.
    package var spoken: String {
        let used = disk.meter.percent == nil ? "" : " used"
        return "This Mac's load: CPU \(cpu.text), memory \(memory.text), disk \(disk.text)\(used)"
    }
}

/// One column of the tray popup's load.
package struct MacLoadTrayColumn: Equatable, Sendable {
    package let caption: String
    package let value: String
    /// A small second line: the swap in use.
    package let detail: String?
    package let meter: MacLoadMeter
    /// The whole column in one text, for VoiceOver and the help.
    package let spoken: String
}

extension MacLoadPresentation {
    /// What the bottom bar shows; nil hides it. `saved` is the load's saved
    /// switch, `bar` the bar's own. Without an answer the bar keeps its place
    /// with dashes; only the daemon's word that it is off hides it.
    package static func barLine(saved: Bool, bar: Bool, live: MacLoadLive) -> MacLoadBarLine? {
        guard saved, bar else { return nil }
        if case .answered(let state) = live, !state.enabled { return nil }
        return MacLoadBarLine(live.trayState)
    }

    package static func trayColumns(_ load: MacLoadState?) -> [MacLoadTrayColumn] {
        [
            MacLoadTrayColumn(caption: "CPU", value: cpu(load), detail: nil, meter: cpuMeter(load), spoken: trayCPU(load)),
            MacLoadTrayColumn(caption: "RAM", value: memoryUsed(load), detail: swap(load?.swapUsed), meter: memoryMeter(load),
                              spoken: trayMemory(load)),
            MacLoadTrayColumn(caption: "SSD", value: diskFree(load), detail: nil, meter: diskMeter(load), spoken: "SSD " + diskFree(load))
        ]
    }
}

/// One point of a chart line. A line breaks between two segments: a time
/// without samples is a gap, not a zero.
package struct MacLoadChartPoint: Equatable, Sendable {
    package let at: Date
    package let value: Double
    package let segment: Int
}

/// One `mac_load.history` answer as the charts draw it: percent, memory in
/// GB, disk speed in MB/s, each on the axis of the whole period.
package struct MacLoadChartData: Equatable, Sendable {
    package let period: MacLoadPeriod
    package let start: Date
    package let end: Date
    package let cpu: [MacLoadChartPoint]
    package let memory: [MacLoadChartPoint]
    package let swap: [MacLoadChartPoint]
    package let diskUsed: [MacLoadChartPoint]
    package let read: [MacLoadChartPoint]
    package let written: [MacLoadChartPoint]
    /// The busiest time: the highest point, over a year the busiest minute.
    package let cpuPeak: MacLoadChartPoint?
    /// Seconds from one point to the next. A point stands at the start of its step.
    package let step: TimeInterval
    package let isEmpty: Bool
    /// False once the charts wait for a new read: their end is a time by then.
    package var endsNow = true

    /// Nil for an answer without a chart: the daemon does not measure yet.
    package init?(_ history: MacLoadHistory, period: MacLoadPeriod) {
        guard let points = history.points, let step = history.stepSeconds, step > 0,
              let start = history.start.flatMap(Self.date), let end = history.end.flatMap(Self.date), start < end
        else { return nil }
        let dated = points.compactMap { point in Self.date(point.at).map { (at: $0, point: point) } }
        func line(_ value: (MacLoadPoint) -> Double?) -> [MacLoadChartPoint] {
            var line: [MacLoadChartPoint] = []
            for (at, point) in dated {
                guard let value = value(point) else { continue }
                var segment = 0
                if let last = line.last {
                    // More than one step from the last value: a step is missing.
                    segment = at.timeIntervalSince(last.at) > 1.5 * Double(step) ? last.segment + 1 : last.segment
                }
                line.append(MacLoadChartPoint(at: at, value: value, segment: segment))
            }
            return line
        }
        self.period = period
        self.start = start
        self.end = end
        self.step = TimeInterval(step)
        cpu = line(\.cpuPercent)
        cpuPeak = (period == .year ? line(\.cpuPeak) : cpu).max { $0.value < $1.value }
        memory = line { $0.memUsed.map { Double($0) / MacLoadPresentation.gibibyte } }
        swap = line { $0.swapUsed.map { Double($0) / MacLoadPresentation.gibibyte } }
        diskUsed = line(\.diskUsedPercent)
        read = line { $0.readPerSecond.map { Double($0) / 1e6 } }
        written = line { $0.writtenPerSecond.map { Double($0) / 1e6 } }
        isEmpty = dated.isEmpty
    }

    package var cpuAverage: Double? {
        cpu.isEmpty ? nil : cpu.map(\.value).reduce(0, +) / Double(cpu.count)
    }

    /// The top of the memory chart in GB: the installed memory, or a round
    /// number when that is unknown or swap is above it.
    package func memoryTop(installed: Int64?) -> Double {
        let highest = (memory + swap).map(\.value).max() ?? 0
        if let installed {
            let total = Double(installed) / MacLoadPresentation.gibibyte
            if highest <= total { return total }
        }
        return Self.roundTop(highest)
    }

    /// The top of the disk speed chart in MB/s.
    package var speedTop: Double {
        Self.roundTop((read + written).map(\.value).max() ?? 0)
    }

    /// The two-line charts for VoiceOver: each line's name and last value.
    package var spokenMemory: String { Self.spoken([("used", memory), ("swap", swap)], unit: "GB") }
    package var spokenSpeed: String {
        let speed = speed
        return Self.spoken([("read", speed.read), ("write", speed.written)], unit: speed.unit)
    }

    private static func spoken(_ lines: [(name: String, points: [MacLoadChartPoint])], unit: String) -> String {
        let values = lines.compactMap { line in line.points.last.map { "\(line.name) \(number($0.value)) \(unit)" } }
        return values.isEmpty ? MacLoadPresentation.absent : "last " + values.joined(separator: ", ")
    }

    /// The three marks of a chart's scale. The texts are whole, never
    /// shortened: a large disk has four digits of free GB.
    package static func marks(_ scale: ClosedRange<Double>, unit: String) -> [(value: Double, label: String)] {
        [scale.lowerBound, (scale.lowerBound + scale.upperBound) / 2, scale.upperBound].map { ($0, number($0) + unit) }
    }

    /// A value or a scale mark: at most one decimal.
    package static func number(_ value: Double) -> String {
        value.formatted(.number.precision(.fractionLength(0...1)).grouping(.never).locale(Locale(identifier: "en_US_POSIX")))
    }

    /// Five times across the axis; the last is now while the charts are current.
    package func ticks(timeZone: TimeZone = .current) -> [(date: Date, label: String)] {
        let format = Self.timeFormat(timeZone)
        format.dateFormat = switch period {
        case .hour, .day: "HH:mm"
        case .week: "EEE"
        case .year: "MMM"
        }
        let quarter = end.timeIntervalSince(start) / 4
        return (0..<4).map { index in
            let date = start.addingTimeInterval(quarter * Double(index))
            return (date, format.string(from: date))
        } + [(end, endsNow ? "now" : format.string(from: end))]
    }

    private static func timeFormat(_ timeZone: TimeZone) -> DateFormatter {
        let format = DateFormatter()
        format.locale = Locale(identifier: "en_US_POSIX")
        format.timeZone = timeZone
        return format
    }

    /// For the time of one point: more exact than the marks under the chart.
    private func pointFormat(_ timeZone: TimeZone) -> DateFormatter {
        let format = Self.timeFormat(timeZone)
        format.dateFormat = switch period {
        case .hour, .day: "HH:mm"
        case .week: "EEE HH:mm"
        case .year: "d MMM"
        }
        return format
    }

    /// The first of 1, 2, 5, 10, 20, 50, … that is not below `value`.
    private static func roundTop(_ value: Double) -> Double {
        var top = 1.0
        while true {
            for factor in [1.0, 2, 5] where value <= top * factor { return top * factor }
            top *= 10
        }
    }

    private static func date(_ text: String) -> Date? { try? Date(text, strategy: .iso8601) }
}

// MARK: - Numbers of the period

extension MacLoadChartData {
    package var cpuAverageText: String? { cpuAverage.map { "average " + MacLoadPresentation.percent($0) } }

    /// The peak for the CPU card, with its time except over a year: a year's
    /// step is about two days, and its start may not be the peak's day.
    package func cpuPeakText(timeZone: TimeZone = .current) -> String? {
        guard let cpuPeak, let peak = cpuPeakShare else { return nil }
        let word: String
        switch period {
        case .hour, .day: word = "at"
        case .week: word = "on"
        case .year: return peak
        }
        return "\(peak) \(word) \(pointFormat(timeZone).string(from: cpuPeak.at))"
    }

    /// The CPU card for VoiceOver: its header.
    package func spokenCPU(timeZone: TimeZone = .current) -> String {
        MacLoadPresentation.spoken([cpuAverageText, cpuPeakText(timeZone: timeZone)])
    }

    /// The CPU tile's second line; nil without points.
    package var cpuSummary: String? {
        let parts = [cpuAverageText, cpuPeakShare].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    private var cpuPeakShare: String? { cpuPeak.map { "peak " + MacLoadPresentation.percent($0.value) } }

    /// The free space over the period. Nil when the disk's size was never read
    /// or there are no points: the card then draws `diskUsed` on 0–100.
    package func freeSpace(diskTotal: Int64?) -> MacLoadFreeSpace? {
        guard let diskTotal, diskTotal > 0 else { return nil }
        let points = diskUsed.map { point in
            MacLoadChartPoint(at: point.at, value: MacLoadPresentation.freeGigabytes(usedPercent: point.value, total: diskTotal),
                              segment: point.segment)
        }
        let values = points.map(\.value)
        guard let first = values.first, let last = values.last, let lowest = values.min(), let highest = values.max() else { return nil }
        let change = MacLoadPresentation.diskChange(last - first, total: diskTotal)
        return MacLoadFreeSpace(points: points, scale: Self.fittedScale(lowest, highest), change: change)
    }

    /// Whole steps around the values, an even number of them: the mark in the
    /// middle is a whole number too, and the scale always has a height. A step
    /// is added on the side the values are closer to.
    private static func fittedScale(_ lowest: Double, _ highest: Double) -> ClosedRange<Double> {
        let step = roundTop((highest - lowest) / 4)
        var low = max(0, (lowest / step).rounded(.down) * step)
        var high = max(low, (highest / step).rounded(.up) * step)
        while high == low || (high - low).truncatingRemainder(dividingBy: 2 * step) != 0 {
            if low > 0, lowest - low <= high - highest { low -= step } else { high += step }
        }
        return low...high
    }

    /// The disk speed in the unit that suits the period's highest point.
    package var speed: MacLoadSpeed {
        let highest = (read + written).map(\.value).max() ?? 1
        guard highest < 1 else { return MacLoadSpeed(unit: "MB/s", read: read, written: written, top: speedTop) }
        func kilobytes(_ points: [MacLoadChartPoint]) -> [MacLoadChartPoint] {
            points.map { MacLoadChartPoint(at: $0.at, value: $0.value * 1000, segment: $0.segment) }
        }
        return MacLoadSpeed(unit: "KB/s", read: kilobytes(read), written: kilobytes(written), top: Self.roundTop(highest * 1000))
    }
}

/// The disk space card's line in free GB, on a scale that fits it.
package struct MacLoadFreeSpace: Equatable, Sendable {
    package let points: [MacLoadChartPoint]
    package let scale: ClosedRange<Double>
    /// Over the period, such as `−9 GB`; nil when it is too small to tell.
    package let change: String?
}

/// The disk speed card's lines, both in one unit.
package struct MacLoadSpeed: Equatable, Sendable {
    package let unit: String
    package let read: [MacLoadChartPoint]
    package let written: [MacLoadChartPoint]
    package let top: Double
}

// MARK: - Sparklines

/// A tile's small line, from the last hour's data.
package struct MacLoadSparkline: Equatable, Sendable {
    package let points: [MacLoadChartPoint]
    package let scale: ClosedRange<Double>
}

/// Each is nil without points.
extension MacLoadChartData {
    package var cpuSparkline: MacLoadSparkline? { Self.sparkline(cpu, scale: 0...100) }

    package func memorySparkline(installed: Int64?) -> MacLoadSparkline? {
        let highest = memory.map(\.value).max() ?? 0
        let total = Double(installed ?? 0) / MacLoadPresentation.gibibyte
        return Self.sparkline(memory, scale: 0...(total > 0 && total >= highest ? total : Self.roundTop(highest)))
    }

    /// Free space, as the tile says; in percent while the disk's size is not known.
    package func diskSparkline(diskTotal: Int64?) -> MacLoadSparkline? {
        if let free = freeSpace(diskTotal: diskTotal) { return Self.sparkline(free.points, scale: free.scale) }
        let free = diskUsed.map { MacLoadChartPoint(at: $0.at, value: 100 - $0.value, segment: $0.segment) }
        return Self.sparkline(free, scale: 0...100)
    }

    private static func sparkline(_ points: [MacLoadChartPoint], scale: ClosedRange<Double>) -> MacLoadSparkline? {
        points.isEmpty ? nil : MacLoadSparkline(points: points, scale: scale)
    }
}

// MARK: - Under the pointer

package enum MacLoadCard: Sendable {
    case cpu, memory, disk, speed
}

/// What a card shows at the point under the pointer.
package struct MacLoadPointerValue: Equatable, Sendable {
    /// The point's own time: the rule stands there.
    package let at: Date
    package let time: String
    package let text: String

    package var label: String { "\(time) · \(text)" }
}

/// A card's points as the pointer finds them. Made once per data: a move of
/// the pointer only looks a point up.
package struct MacLoadPointer {
    fileprivate struct Line {
        let points: [MacLoadChartPoint]
        /// Nil for a value that is not named, such as no swap in use.
        let text: (Double) -> String?
    }

    private let lines: [Line]
    /// The times of all lines' points, oldest first.
    private let times: [Date]
    private let step: TimeInterval
    private let format: DateFormatter

    fileprivate init(lines: [Line], step: TimeInterval, format: DateFormatter) {
        self.lines = lines
        times = lines.flatMap(\.points).map(\.at).sorted()
        self.step = step
        self.format = format
    }

    /// The point whose step `date` is in. Nil where the chart has nothing: in
    /// a sleep gap, before the first point and after the last one's step.
    package func point(at date: Date) -> Date? {
        guard let start = times.last(where: { $0 <= date }), date < start.addingTimeInterval(step) else { return nil }
        return start
    }

    /// The time to keep after the pointer moved: the old one while it is on
    /// the same point, or still on none. Nil when the pointer has left.
    package func kept(_ old: Date?, movedTo new: Date?) -> Date? {
        guard let old, let new else { return new }
        return point(at: old) == point(at: new) ? old : new
    }

    /// What the card shows for that point.
    package func value(at date: Date) -> MacLoadPointerValue? {
        guard let at = point(at: date) else { return nil }
        let texts = lines.compactMap { line in line.points.first { $0.at == at }.flatMap { line.text($0.value) } }
        guard !texts.isEmpty else { return nil }
        return MacLoadPointerValue(at: at, time: format.string(from: at), text: texts.joined(separator: ", "))
    }
}

extension MacLoadChartData {
    package func pointer(_ card: MacLoadCard, diskTotal: Int64?, timeZone: TimeZone = .current) -> MacLoadPointer {
        MacLoadPointer(lines: pointerLines(card, diskTotal: diskTotal), step: step, format: pointFormat(timeZone))
    }

    private func pointerLines(_ card: MacLoadCard, diskTotal: Int64?) -> [MacLoadPointer.Line] {
        switch card {
        case .cpu:
            return [MacLoadPointer.Line(points: cpu, text: MacLoadPresentation.percent)]
        case .memory:
            return [
                MacLoadPointer.Line(points: memory) { "used \(Self.number($0)) GB" },
                MacLoadPointer.Line(points: swap) { MacLoadPresentation.swap(Int64($0 * MacLoadPresentation.gibibyte)) }
            ]
        case .disk:
            if let free = freeSpace(diskTotal: diskTotal) {
                return [MacLoadPointer.Line(points: free.points, text: MacLoadPresentation.freeText)]
            }
            return [MacLoadPointer.Line(points: diskUsed) { MacLoadPresentation.percent($0) + " used" }]
        case .speed:
            let speed = speed
            return [
                MacLoadPointer.Line(points: speed.read) { "read \(Self.number($0)) \(speed.unit)" },
                MacLoadPointer.Line(points: speed.written) { "write \(Self.number($0)) \(speed.unit)" }
            ]
        }
    }
}
