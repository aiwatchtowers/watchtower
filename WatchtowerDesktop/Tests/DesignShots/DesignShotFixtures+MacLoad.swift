import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import XCTest
@testable import WatchtowerDesktop

/// Usage → This Mac, the tray line and the switch, against
/// docs/design/mockups/mac-load-look. All numbers are made up.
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
        .data(data(period, shown: period == .year ? Array(176..<180) : withSleep))
    }

    private static let withSleep = Array(0..<78) + Array(100..<180)

    /// A year that was measured to the end.
    static func wholeYear() -> MacLoadCharts { .data(data(.year, shown: Array(0..<180))) }

    /// The tiles' lines.
    static func lastHour() -> MacLoadChartData { data(.hour, shown: Array(0..<180)) }

    /// Memory, swap and the disk end at the numbers of `load`, or the disk at
    /// `diskUsed`. `speed` 1 is tens of MB/s.
    static func data(_ period: MacLoadPeriod, shown: [Int], speed: Double = 1, diskUsed: Double = 78) -> MacLoadChartData {
        let seconds = switch period {
        case .hour: 3600
        case .day: 86_400
        case .week: 7 * 86_400
        case .year: 365 * 86_400
        }
        let step = seconds / 180
        let start = end.addingTimeInterval(-Double(seconds))
        let points = shown.map { index in
            let wave = Self.wave(index)
            let toLast = wave - Self.wave(179)
            let cpu = index == 150 ? 88 : 30 + 14 * wave
            // The disk fills up and ends at the live number.
            let left = Double(179 - index)
            return MacLoadPoint(
                at: start.addingTimeInterval(Double(index * step)).ISO8601Format(), cpuPercent: cpu,
                cpuPeak: period == .year ? min(cpu + 25, 100) : nil,
                memUsed: Int64((41 + 5 * toLast) * 1_073_741_824), swapUsed: Int64((2 + toLast) * 1_073_741_824),
                diskUsedPercent: diskUsed - left / 190 + 0.1 * sin(left / 9), readPerSecond: Int64(24e6 * speed * (1.4 + wave)),
                writtenPerSecond: Int64(14e6 * speed * (1.4 + cos(Double(index) / 11))))
        }
        let history = MacLoadHistory(enabled: true, start: start.ISO8601Format(), end: end.ISO8601Format(),
                                     stepSeconds: step, points: points)
        guard let data = MacLoadChartData(history, period: period) else { preconditionFailure("the mac load fixture has no chart") }
        return data
    }

    private static func wave(_ index: Int) -> Double { sin(Double(index) / 14) + 0.3 * sin(Double(index) * 1.7) }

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

    /// Four digits of free GB, at the least width with two columns.
    private static func largeDisk() -> AnyView {
        var live = load
        live.diskFree = 1_200_000_000_000
        live.diskTotal = 4_000_000_000_000
        return tab(.answered(live), .data(data(.day, shown: withSleep, diskUsed: 70)),
                   lastHour: data(.hour, shown: Array(0..<180), diskUsed: 70), diskTotal: live.diskTotal)
    }

    static func tray(_ live: MacLoadLive) -> AnyView {
        AnyView(TrayPopupContent(
            model: PlansPopupPresentation(screen: PlansShotFixtures.model()), showInMenuBar: .constant(true),
            macLoad: MacLoadModel(live: live, get: { nil }, history: { _ in nil }),
            openPlans: {}, refresh: { _ in }, refreshAll: {}, actions: { Button("Open Watchtower") {} })
            .frame(maxHeight: .infinity, alignment: .top)
            .background(Surface.window))
    }

    private static let suite = "MacLoadShots-\(UUID().uuidString)"

    /// This run's own defaults, never this Mac's, with the bar's switch
    /// written as on: a shot does not follow what this Mac's owner set.
    static func barOnDefaults() throws -> UserDefaults {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defaults.set(true, forKey: MacLoadBarSwitch.key)
        return defaults
    }

    static func cleanUp() {
        UserDefaults().removePersistentDomain(forName: suite)
        MacLoadBarShotFixtures.cleanUp()
    }

    static func settings() throws -> AnyView {
        let path = FileManager.default.temporaryDirectory.appendingPathComponent("no-such-\(UUID().uuidString).yaml").path
        return AnyView(GeneralSettings(config: ConfigService(configPath: path)).defaultAppStorage(try barOnDefaults()))
    }

    static var shots: [DesignShot] { MacLoadBarShotFixtures.shots + tabShots + stateShots + otherShots }

    private static let wide = NSSize(width: 1120, height: 780)
    /// The least width with two columns.
    private static let tight = NSSize(width: 800, height: 780)

    /// The tab with a pointer, `step` steps after the start of the period.
    private static func pointerShot(
        _ name: String,
        _ charts: MacLoadCharts,
        step: Double,
        stepSeconds: Double,
        period: MacLoadPeriod = .day
    ) -> DesignShot {
        DesignShot(name: name, size: wide) {
            tab(.answered(load), charts, lastHour: lastHour(), pointedAt: end.addingTimeInterval((step - 180) * stepSeconds), period: period)
        }
    }

    /// The tab with charts.
    private static var tabShots: [DesignShot] {
        [
            DesignShot(name: "mac-load-tab", size: wide) { tab(.answered(load), charts(), lastHour: lastHour()) },
            pointerShot("mac-load-tab-pointer", charts(), step: 150, stepSeconds: 480),
            pointerShot("mac-load-tab-pointer-early", charts(), step: 1, stepSeconds: 480),
            // The Mac slept: no rule and no value.
            pointerShot("mac-load-tab-pointer-gap", charts(), step: 99.9, stepSeconds: 480),
            // Late in the step of the peak: still that step's value.
            pointerShot("mac-load-tab-pointer-year", wholeYear(), step: 150.9, stepSeconds: 175_200, period: .year),
            DesignShot(name: "mac-load-tab-year", size: wide) {
                tab(.answered(load), charts(.year), lastHour: lastHour(), period: .year)
            },
            DesignShot(name: "mac-load-tab-whole-year", size: tight) {
                tab(.answered(busy), wholeYear(), lastHour: lastHour(), period: .year)
            },
            // The longest header of the CPU card.
            DesignShot(name: "mac-load-tab-week", size: tight) {
                tab(.answered(load), charts(.week), lastHour: lastHour(), period: .week)
            },
            DesignShot(name: "mac-load-tab-large-disk", size: tight) { largeDisk() },
            DesignShot(name: "mac-load-tab-no-disk-size", size: wide) { noDiskSize() },
            // Open again, no answer yet: the charts of before, with their own times.
            DesignShot(name: "mac-load-tab-return", size: wide) { tab(.waiting, keptCharts()) },
            // Only the hour read failed: no lines in the tiles, the charts are there.
            DesignShot(name: "mac-load-tab-hour-failed", size: wide) { tab(.answered(load), charts()) },
            // The period's read failed: the charts of before stay, without the CPU tile's second line.
            DesignShot(name: "mac-load-tab-kept-history-failed", size: wide) {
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
            DesignShot(name: "mac-load-settings", prepare: { try settings() }, size: NSSize(width: 620, height: 560))
        ]
    }
}
