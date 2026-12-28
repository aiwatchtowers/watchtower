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
        var text = absent
        if let used = load?.memUsed, let total = load?.memTotal {
            text = "\(whole(Double(used) / gibibyte)) of \(whole(Double(total) / gibibyte)) GB"
        }
        if let swap = load?.swapUsed, swap > 0 { text += " · swap " + swapSize(Double(swap)) }
        return text
    }

    package static func diskFree(_ load: MacLoadState?) -> String {
        guard let free = load?.diskFree else { return absent }
        return "\(whole(Double(free) / gigabyte)) GB free"
    }

    package static func disk(_ load: MacLoadState?) -> String {
        guard let used = diskUsedPercent(load) else { return diskFree(load) }
        return "\(diskFree(load)) · \(used) used"
    }

    package static func diskUsedPercent(_ load: MacLoadState?) -> String? {
        guard let free = load?.diskFree, let total = load?.diskTotal, total > 0 else { return nil }
        return percent(100 * Double(total - free) / Double(total))
    }

    /// The disk space chart for VoiceOver, by `diskUsedPercent`.
    package static func spokenDisk(_ usedPercent: String?) -> String { usedPercent.map { "used, " + $0 } ?? absent }

    package static func percent(_ value: Double) -> String { "\(whole(value))%" }

    private static func swapSize(_ bytes: Double) -> String {
        let gigabytes = whole(bytes / gibibyte)
        return gigabytes > 0 ? "\(gigabytes) GB" : "\(max(1, whole(bytes / mebibyte))) MB"
    }

    private static func whole(_ value: Double) -> Int { Int(value.rounded()) }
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
        cpu = line(\.cpuPercent)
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
    package var spokenSpeed: String { Self.spoken([("read", read), ("write", written)], unit: "MB/s") }

    private static func spoken(_ lines: [(name: String, points: [MacLoadChartPoint])], unit: String) -> String {
        let values = lines.compactMap { line in line.points.last.map { "\(line.name) \(number($0.value)) \(unit)" } }
        return values.isEmpty ? "no data" : "last " + values.joined(separator: ", ")
    }

    /// A value or a scale mark: at most one decimal.
    package static func number(_ value: Double) -> String {
        value.formatted(.number.precision(.fractionLength(0...1)).grouping(.never).locale(Locale(identifier: "en_US_POSIX")))
    }

    /// Five times across the axis; the last is now while the charts are current.
    package func ticks(timeZone: TimeZone = .current) -> [(date: Date, label: String)] {
        let format = DateFormatter()
        format.locale = Locale(identifier: "en_US_POSIX")
        format.timeZone = timeZone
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
