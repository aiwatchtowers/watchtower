import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import XCTest
@testable import WatchtowerDesktop

/// Usage → This Mac, the tray line and the switch, against
/// docs/design/mockups/mac-load. All numbers are made up.
@MainActor
enum MacLoadShotFixtures {
    static let load = MacLoadState(
        enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34, memUsed: 41 << 30, memTotal: 64 << 30, swapUsed: 2 << 30,
        memPressure: "normal", diskFree: 212_000_000_000, diskTotal: 964_000_000_000)

    /// A day with a night's sleep in the middle, or a year with only its
    /// last days.
    static func charts(_ period: MacLoadPeriod = .day) -> MacLoadCharts {
        let end = Date(timeIntervalSince1970: 1_798_365_600)
        let seconds = period == .year ? 365 * 86_400 : 86_400
        let step = seconds / 180
        let start = end.addingTimeInterval(-Double(seconds))
        let shown = period == .year ? Array(176..<180) : Array(0..<78) + Array(100..<180)
        let points = shown.map { index in
            let wave = sin(Double(index) / 14) + 0.3 * sin(Double(index) * 1.7)
            return MacLoadPoint(
                at: start.addingTimeInterval(Double(index * step)).ISO8601Format(), cpuPercent: 30 + 14 * wave,
                memUsed: Int64((38 + 5 * wave) * 1_073_741_824), swapUsed: Int64((3 + 2 * wave) * 1_073_741_824),
                diskUsedPercent: 77.5 + 0.4 * wave, readPerSecond: Int64(24e6 * (1.4 + wave)),
                writtenPerSecond: Int64(14e6 * (1.4 + cos(Double(index) / 11))))
        }
        let history = MacLoadHistory(enabled: true, start: start.ISO8601Format(), end: end.ISO8601Format(),
                                     stepSeconds: step, points: points)
        guard let data = MacLoadChartData(history, period: period) else { preconditionFailure("the mac load fixture has no chart") }
        return .data(data)
    }

    /// Kept from the last time, while the new read runs.
    static func keptCharts() -> MacLoadCharts {
        guard case .data(var data) = charts() else { return .waiting }
        data.endsNow = false
        return .data(data)
    }

    static func tab(
        _ live: MacLoadLive, _ charts: MacLoadCharts, historyFailed: Bool = false, period: MacLoadPeriod = .day
    ) -> AnyView {
        AnyView(VStack(spacing: 0) {
            UsageTabs(selection: .constant(.thisMac), tabs: UsageView.Tab.listed(macLoad: true))
            MacLoadContent(live: live, charts: charts, historyFailed: historyFailed,
                           installedMemory: load.memTotal, period: .constant(period))
        }.detailBackground())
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

    /// This run's own defaults, never this Mac's, with the bar's switch on:
    /// it ships off. Without them the shot fails.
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

    static var shots: [DesignShot] {
        MacLoadBarShotFixtures.shots + [
            DesignShot(name: "mac-load-tab", size: NSSize(width: 1120, height: 760)) { tab(.answered(load), charts()) },
            DesignShot(name: "mac-load-tab-year", size: NSSize(width: 1120, height: 760)) {
                tab(.answered(load), charts(.year), period: .year)
            },
            DesignShot(name: "mac-load-tab-return", size: NSSize(width: 1120, height: 760)) { tab(.waiting, keptCharts()) },
            DesignShot(name: "mac-load-tab-new", size: NSSize(width: 560, height: 200)) { tab(.answered(load), .empty) },
            DesignShot(name: "mac-load-tab-no-service", size: NSSize(width: 560, height: 200)) { tab(.noAnswer, .waiting) },
            DesignShot(name: "mac-load-tab-waiting", size: NSSize(width: 560, height: 200)) { tab(.waiting, .waiting) },
            DesignShot(name: "mac-load-tab-no-charts", size: NSSize(width: 560, height: 220)) { tab(.answered(load), .waiting) },
            DesignShot(name: "mac-load-tab-history-failed", size: NSSize(width: 560, height: 260)) {
                tab(.answered(load), .waiting, historyFailed: true)
            },
            DesignShot(name: "mac-load-tray", size: NSSize(width: 390, height: 680)) { tray(.answered(load)) },
            DesignShot(name: "mac-load-tray-no-service", size: NSSize(width: 390, height: 680)) { tray(.noAnswer) },
            DesignShot(name: "mac-load-settings", prepare: { try settings() }, size: NSSize(width: 620, height: 560))
        ]
    }
}
