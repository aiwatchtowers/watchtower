import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
@testable import WatchtowerDesktop

/// The Mac's load in the bottom bar, against
/// docs/design/mockups/mac-load-look. All numbers are made up.
@MainActor
enum MacLoadBarShotFixtures {
    private static let busy = MacLoadState(
        enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 96, memUsed: 58 << 30, memTotal: 64 << 30, swapUsed: 9 << 30,
        memPressure: "warning", diskFree: 212_000_000_000, diskTotal: 964_000_000_000)

    /// The app's whole bottom bar. The switch is read from an empty suite,
    /// never from this Mac's own defaults.
    static func bar(_ live: MacLoadLive) -> AnyView {
        let app = AppState.isolated()
        app.sharedConfig = ConfigService(configPath: "/no-such-\(UUID().uuidString).yaml")
        app.macLoad = MacLoadModel(live: live, get: { nil }, history: { _ in nil })
        return AnyView(
            StatusBarView()
                .environment(app)
                .defaultAppStorage(UserDefaults(suiteName: "MacLoadBarShots-\(UUID().uuidString)") ?? .standard)
                .background(Surface.window))
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "mac-load-bar", size: NSSize(width: 900, height: 28)) { bar(.answered(MacLoadShotFixtures.load)) },
            DesignShot(name: "mac-load-bar-busy", size: NSSize(width: 900, height: 28)) { bar(.answered(busy)) },
            DesignShot(name: "mac-load-bar-no-service", size: NSSize(width: 900, height: 28)) { bar(.noAnswer) }
        ]
    }
}
