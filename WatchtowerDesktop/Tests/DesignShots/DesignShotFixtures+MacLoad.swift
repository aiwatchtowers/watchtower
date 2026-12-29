import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
@testable import WatchtowerDesktop

/// Usage → This Mac, the tray line and the switch, against
/// docs/design/mockups/mac-load. All numbers are made up.
@MainActor
enum MacLoadShotFixtures {
    static let load = MacLoadState(
        enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34, memUsed: 41 << 30, memTotal: 64 << 30, swapUsed: 2 << 30,
        memPressure: "normal", diskFree: 212_000_000_000, diskTotal: 964_000_000_000)

    /// Under pressure: no meter is green, and the CPU's is red.
    static let busy = MacLoadState(
        enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 97, memUsed: 58 << 30, memTotal: 64 << 30, swapUsed: 9 << 30,
        memPressure: "warning", diskFree: 212_000_000_000, diskTotal: 964_000_000_000)

    /// The answer of a daemon that could read nothing.
    static let unread = MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z")

    private static let end = Date(timeIntervalSince1970: 1_798_365_600)

    /// A day with a night's sleep in the middle, or a year with only its
    /// last days.
    static func charts(_ period: MacLoadPeriod = .day) -> MacLoadCharts {
        .data(data(period, shown: period == .year ? Array(176..<180) : Array(0..<78) + Array(100..<180)))
    }

    /// A year that was measured to the end.
    static func wholeYear() -> MacLoadCharts { .data(data(.year, shown: Array(0..<180))) }

    /// The tiles' lines.
    static func lastHour() -> MacLoadChartData { data(.hour, shown: Array(0..<180)) }

    /// `speed` 1 is tens of MB/s.
    static func data(_ period: MacLoadPeriod, shown: [Int], speed: Double = 1) -> MacLoadChartData {
        let seconds = switch period {
        case .hour: 3600
        case .day: 86_400
        case .week: 7 * 86_400
        case .year: 365 * 86_400
        }
        let step = seconds / 180
        let start = end.addingTimeInterval(-Double(seconds))
        let points = shown.map { index in
            let wave = sin(Double(index) / 14) + 0.3 * sin(Double(index) * 1.7)
            let cpu = index == 150 ? 88 : 30 + 14 * wave
            // The disk fills up and ends at the live number.
            let left = Double(179 - index)
            return MacLoadPoint(
                at: start.addingTimeInterval(Double(index * step)).ISO8601Format(), cpuPercent: cpu,
                cpuPeak: period == .year ? min(cpu + 25, 100) : nil,
                memUsed: Int64((38 + 5 * wave) * 1_073_741_824), swapUsed: Int64((3 + 2 * wave) * 1_073_741_824),
                diskUsedPercent: 78 - left / 190 + 0.1 * sin(left / 9), readPerSecond: Int64(24e6 * speed * (1.4 + wave)),
                writtenPerSecond: Int64(14e6 * speed * (1.4 + cos(Double(index) / 11))))
        }
        let history = MacLoadHistory(enabled: true, start: start.ISO8601Format(), end: end.ISO8601Format(),
                                     stepSeconds: step, points: points)
        guard let data = MacLoadChartData(history, period: period) else { preconditionFailure("the mac load fixture has no chart") }
        return data
    }

    /// Kept from the last time, while the new read runs.
    static func keptCharts() -> MacLoadCharts {
        guard case .data(var data) = charts() else { return .waiting }
        data.endsNow = false
        return .data(data)
    }

    static func tab(
        _ live: MacLoadLive,
        _ charts: MacLoadCharts,
        lastHour: MacLoadChartData? = nil,
        historyFailed: Bool = false,
        diskTotal: Int64? = 964_000_000_000,
        pointedAt: Date? = nil,
        period: MacLoadPeriod = .day
    ) -> AnyView {
        AnyView(VStack(spacing: 0) {
            UsageTabs(selection: .constant(.thisMac), tabs: UsageView.Tab.listed(macLoad: true))
            MacLoadContent(live: live, charts: charts, lastHour: lastHour, historyFailed: historyFailed,
                           installedMemory: load.memTotal, diskTotal: diskTotal, pointedAt: pointedAt, period: .constant(period))
        }.detailBackground())
    }

    /// The disk's size was never read, and the disk is almost idle.
    private static func noDiskSize() -> AnyView {
        var live = load
        live.diskTotal = nil
        return tab(.answered(live), .data(data(.day, shown: Array(0..<180), speed: 0.004)), lastHour: lastHour(), diskTotal: nil)
    }

    static func tray(_ live: MacLoadLive) -> AnyView {
        AnyView(TrayPopupContent(
            model: PlansPopupPresentation(screen: PlansShotFixtures.model()), showInMenuBar: .constant(true),
            macLoad: MacLoadModel(live: live, get: { nil }, history: { _ in nil }),
            openPlans: {}, refresh: { _ in }, refreshAll: {}, actions: { Button("Open Watchtower") {} })
            .frame(maxHeight: .infinity, alignment: .top)
            .background(Surface.window))
    }

    static func settings() -> AnyView {
        let path = FileManager.default.temporaryDirectory.appendingPathComponent("no-such-\(UUID().uuidString).yaml").path
        return AnyView(GeneralSettings(config: ConfigService(configPath: path)))
    }

    static var shots: [DesignShot] { tabShots + stateShots + otherShots }

    /// The tab with charts.
    private static var tabShots: [DesignShot] {
        let size = NSSize(width: 1120, height: 780)
        return [
            DesignShot(name: "mac-load-tab", size: size) { tab(.answered(load), charts(), lastHour: lastHour()) },
            DesignShot(name: "mac-load-tab-pointer", size: size) {
                tab(.answered(load), charts(), lastHour: lastHour(), pointedAt: end.addingTimeInterval(-30 * 480))
            },
            DesignShot(name: "mac-load-tab-pointer-early", size: size) {
                tab(.answered(load), charts(), lastHour: lastHour(), pointedAt: end.addingTimeInterval(-179 * 480))
            },
            DesignShot(name: "mac-load-tab-year", size: size) {
                tab(.answered(load), charts(.year), lastHour: lastHour(), period: .year)
            },
            // The least width with two columns.
            DesignShot(name: "mac-load-tab-whole-year", size: NSSize(width: 800, height: 780)) {
                tab(.answered(busy), wholeYear(), lastHour: lastHour(), period: .year)
            },
            DesignShot(name: "mac-load-tab-no-disk-size", size: size) { noDiskSize() },
            // The first hour read failed: no lines in the tiles.
            DesignShot(name: "mac-load-tab-return", size: size) { tab(.waiting, keptCharts()) },
            // The charts of before stay, with their own times.
            DesignShot(name: "mac-load-tab-kept-history-failed", size: size) {
                tab(.answered(load), keptCharts(), historyFailed: true)
            },
            DesignShot(name: "mac-load-tab-narrow", size: NSSize(width: 560, height: 1520)) {
                tab(.answered(load), charts(), lastHour: lastHour())
            }
        ]
    }

    /// The tab without charts, and with numbers that could not be read.
    private static var stateShots: [DesignShot] {
        let size = NSSize(width: 560, height: 480)
        return [
            DesignShot(name: "mac-load-tab-new", size: size) { tab(.answered(load), .empty) },
            DesignShot(name: "mac-load-tab-no-service", size: size) { tab(.noAnswer, .waiting) },
            DesignShot(name: "mac-load-tab-waiting", size: size) { tab(.waiting, .waiting) },
            DesignShot(name: "mac-load-tab-no-charts", size: size) { tab(.answered(load), .waiting) },
            DesignShot(name: "mac-load-tab-no-numbers", size: size) { tab(.answered(unread), .empty) },
            DesignShot(name: "mac-load-tab-history-failed", size: size) {
                tab(.answered(load), .waiting, historyFailed: true)
            }
        ]
    }

    private static var otherShots: [DesignShot] {
        [
            DesignShot(name: "mac-load-tray", size: NSSize(width: 390, height: 680)) { tray(.answered(load)) },
            DesignShot(name: "mac-load-tray-no-service", size: NSSize(width: 390, height: 680)) { tray(.noAnswer) },
            DesignShot(name: "mac-load-settings", size: NSSize(width: 620, height: 460)) { settings() }
        ]
    }
}
