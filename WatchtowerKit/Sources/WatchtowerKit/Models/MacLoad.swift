import Foundation
import GRDB
import WatchtowerInterface
import WatchtowerSync

/// The periods of the load's charts, by their `mac_load.history` names.
public enum MacLoadPeriod: String, Codable, CaseIterable, Sendable {
    case hour, day, week, year

    public var title: String { rawValue.capitalized }
}

/// `mac_load_request`, no entity: the hub publishes the load and this period's chart for 2 minutes. Sent again every
/// minute while the section is on screen.
public struct MacLoadRequestParams: ActionParams {
    public static let actionKind = ActionKind.macLoadRequest

    public let period: MacLoadPeriod

    public init(period: MacLoadPeriod) {
        self.period = period
    }
}

/// What the hub last published of its Mac's load (mac load spec §5): `mac_load-now`, the `mac_load.get` result, and a
/// `mac_load-history-<period>` per period asked for so far, the `mac_load.history` result. The records stay when nobody
/// looks; `takenAt` says how old they are.
public struct MacLoadSnapshot: Equatable, Sendable {
    /// A chart is published once a minute and `now` every few seconds, so a chart this much older is still of one look.
    static let chartLag: TimeInterval = 180

    public var now: MacLoadState?
    public var charts: [MacLoadPeriod: MacLoadChart] = [:]
    /// Records that did not open or decode in this read.
    public var skippedRecords = 0

    public init(now: MacLoadState? = nil) {
        self.now = now
    }

    /// Reads from an ALREADY-OPEN database, so it runs inside a ValueObservation fetch. A record that does not open or
    /// decode is counted; keys that cannot be read now (`KeyStoreError.locked`) throw, so the screen keeps what it has.
    public static func read(from db: Database, store: ReplicaStore) throws -> Self {
        var snapshot = Self()
        func record<T: Decodable>(_ id: String, _ type: T.Type) throws -> T? {
            do {
                let name = SliceKind.macLoad.recordName(id: id)
                return try store.payload(forRecordName: name, from: db).map { try JSONDecoder().decode(type, from: $0) }
            } catch where error is DecodingError || error is EnvelopeError {
                snapshot.skippedRecords += 1
                return nil
            }
        }
        snapshot.now = try record("now", MacLoadState.self)
        for period in MacLoadPeriod.allCases {
            snapshot.charts[period] = try record("history-\(period.rawValue)", MacLoadHistory.self)
                .flatMap { MacLoadChart($0, period: period) }
        }
        return snapshot
    }

    /// When the numbers on screen with `period`'s chart were taken: the time of `now`, or the chart's own when it was
    /// kept from an earlier look. Nil without a record.
    public func takenAt(_ period: MacLoadPeriod) -> Date? {
        let end = charts[period]?.end
        guard let at = now?.at.flatMap(MacLoadChart.date) else { return end }
        guard let end, at.timeIntervalSince(end) > Self.chartLag else { return at }
        return end
    }

    /// Nothing has been collected yet, as far as this phone knows: `period`'s chart is there and no chart has a point.
    public func historyStarts(_ period: MacLoadPeriod) -> Bool {
        charts[period] != nil && charts.values.allSatisfy(\.isEmpty)
    }
}

/// The section's texts. An absent number is a dash, never 0.
public enum MacLoadPresentation {
    public static let title = "This Mac"
    public static let waiting = "Waiting for your Mac…"
    public static let notAnswering = "Your Mac is not answering."
    public static let historyStarts = "History starts now. The first chart appears in a few minutes."
    public static let absent = "–"

    static let gibibyte = Double(1 << 30)

    public static func cpu(_ load: MacLoadState?) -> String {
        load?.cpuPercent.map(percent) ?? absent
    }

    public static func memory(_ load: MacLoadState?) -> String {
        guard let used = load?.memUsed, let total = load?.memTotal else { return absent }
        return "\(whole(Double(used) / gibibyte))/\(whole(Double(total) / gibibyte)) GB"
    }

    /// The free space.
    public static func disk(_ load: MacLoadState?) -> String {
        guard let free = load?.diskFree else { return absent }
        return "\(whole(Double(free) / 1e9)) GB"
    }

    /// Beside the title of the disk space chart.
    public static func diskNote(_ load: MacLoadState?) -> String {
        guard let free = load?.diskFree, let total = load?.diskTotal, total > 0 else { return "used" }
        return "used, " + percent(100 * Double(total - free) / Double(total))
    }

    public static func percent(_ value: Double) -> String { "\(whole(value))%" }

    /// The line under the section: when the numbers were taken, by the wall clock. A phone clock behind the Mac's reads
    /// as just now.
    public static func status(takenAt: Date?, now: Date, notAnswering: Bool) -> String {
        guard let takenAt else { return waiting }
        let seconds = Int(max(0, now.timeIntervalSince(takenAt)))
        let age = switch seconds {
        case ..<60: "just now"
        case ..<3_600: "\(seconds / 60) min ago"
        case ..<86_400: "\(seconds / 3_600) h ago"
        default: "\(seconds / 86_400) d ago"
        }
        return "Updated \(age)" + (notAnswering ? ". \(Self.notAnswering)" : "")
    }

    private static func whole(_ value: Double) -> Int { Int(value.rounded()) }
}

/// One point of a chart line. A line breaks between two segments: a time without samples is a gap, not a zero.
public struct MacLoadChartPoint: Equatable, Sendable {
    public let at: Date
    public let value: Double
    public let segment: Int
}

/// One history record as the charts draw it: percent, memory in GB, disk speed in MB/s, on the axis of the whole period.
public struct MacLoadChart: Equatable, Sendable {
    public let period: MacLoadPeriod
    public let start: Date
    public let end: Date
    public let cpu: [MacLoadChartPoint]
    public let memory: [MacLoadChartPoint]
    public let swap: [MacLoadChartPoint]
    public let diskUsed: [MacLoadChartPoint]
    public let read: [MacLoadChartPoint]
    public let written: [MacLoadChartPoint]
    public let isEmpty: Bool

    /// Nil for an answer without a chart.
    public init?(_ history: MacLoadHistory, period: MacLoadPeriod) {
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

    public var cpuAverage: Double? {
        cpu.isEmpty ? nil : cpu.map(\.value).reduce(0, +) / Double(cpu.count)
    }

    /// The top of the memory chart in GB: the installed memory, or a round number when that is unknown or swap is above it.
    public func memoryTop(installed: Int64?) -> Double {
        let highest = (memory + swap).map(\.value).max() ?? 0
        if let installed {
            let total = Double(installed) / MacLoadPresentation.gibibyte
            if highest <= total { return total }
        }
        return Self.roundTop(highest)
    }

    /// The top of the disk speed chart in MB/s.
    public var speedTop: Double {
        Self.roundTop((read + written).map(\.value).max() ?? 0)
    }

    /// Five times across the axis; the last is now.
    public func ticks(timeZone: TimeZone = .current) -> [(date: Date, label: String)] {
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
        } + [(end, "now")]
    }

    /// The first of 1, 2, 5, 10, 20, 50, … that is not below `value`.
    private static func roundTop(_ value: Double) -> Double {
        var top = 1.0
        while true {
            for factor in [1.0, 2, 5] where value <= top * factor { return top * factor }
            top *= 10
        }
    }

    static func date(_ text: String) -> Date? { try? Date(text, strategy: .iso8601) }
}
