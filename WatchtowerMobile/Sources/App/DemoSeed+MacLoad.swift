import Foundation
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// The demo Mac's load (mac load mockup): the numbers now and a chart for every period, with a stretch in each when the
/// Mac was asleep.
extension DemoSeed {
    static func macLoadRecords(now: Date) throws -> [CloudRecord] {
        func record(_ id: String, _ value: some Encodable) throws -> CloudRecord {
            CloudRecordFactory.record(
                for: SliceRecord(kind: .macLoad, id: id, modifiedAt: now, payload: try JSONEncoder().encode(value)))
        }
        return [try record("now", macLoadState(now: now))]
            + (try MacLoadPeriod.allCases.map { try record("history-\($0.rawValue)", macLoadHistory($0, now: now)) })
    }

    /// What a phone reads from `macLoadRecords(now:)`.
    static func macLoadSnapshot(now: Date) -> MacLoadSnapshot {
        var snapshot = MacLoadSnapshot(now: macLoadState(now: now))
        for period in MacLoadPeriod.allCases {
            snapshot.charts[period] = MacLoadChart(macLoadHistory(period, now: now), period: period)
        }
        return snapshot
    }

    private static func macLoadState(now: Date) -> MacLoadState {
        MacLoadState(
            enabled: true, at: now.formatted(.iso8601), cpuPercent: 34, memUsed: 41 << 30, memTotal: 64 << 30,
            swapUsed: 2 << 30, memPressure: "normal", diskFree: 212_000_000_000, diskTotal: 964_000_000_000)
    }

    private static func macLoadHistory(_ period: MacLoadPeriod, now: Date) -> MacLoadHistory {
        let (count, step): (Int, Int) = switch period {
        case .hour: (60, 60)
        case .day: (96, 900)
        case .week: (84, 7_200)
        case .year: (73, 432_000)
        }
        let start = now.addingTimeInterval(-Double(count * step))
        let points = (0..<count).compactMap { index -> MacLoadPoint? in
            let part = Double(index) / Double(count)
            guard !(0.43..<0.55).contains(part) else { return nil } // asleep
            // A slow wave with a small tremble, the same at every launch.
            let wave = (sin(part * 4 * .pi) + 1) / 2 + 0.12 * sin(Double(index) * 2.4)
            return MacLoadPoint(
                at: start.addingTimeInterval(Double(index * step)).formatted(.iso8601),
                cpuPercent: max(2, 12 + 38 * wave), memUsed: Int64((34 + 10 * wave) * Double(1 << 30)),
                swapUsed: Int64(max(0, 1 + 4 * wave) * Double(1 << 30)), diskUsedPercent: 77.5 + 0.5 * wave,
                readPerSecond: Int64(max(0, 28 * wave) * 1e6), writtenPerSecond: Int64(max(0, 18 * wave) * 1e6))
        }
        return MacLoadHistory(
            enabled: true, start: start.formatted(.iso8601), end: now.formatted(.iso8601), stepSeconds: step, points: points)
    }
}
