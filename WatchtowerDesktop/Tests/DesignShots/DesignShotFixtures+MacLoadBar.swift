import DesignKit
import GRDB
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// The Mac's load in the bottom bar, against
/// docs/design/mockups/mac-load-look. All numbers are made up.
@MainActor
enum MacLoadBarShotFixtures {
    private static let busy = MacLoadState(
        enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 96, memUsed: 58 << 30, memTotal: 64 << 30, swapUsed: 9 << 30,
        memPressure: "warning", diskFree: 212_000_000_000, diskTotal: 964_000_000_000)

    private static var poolPaths: [String] = []

    static func cleanUp() {
        poolPaths.forEach { TestDatabase.cleanup(path: $0) }
        poolPaths = []
    }

    private static func app(_ live: MacLoadLive) -> AppState {
        let app = AppState.isolated()
        app.sharedConfig = ConfigService(configPath: "/no-such-\(UUID().uuidString).yaml")
        app.macLoad = MacLoadModel(live: live, get: { nil }, history: { _ in nil })
        return app
    }

    /// The app's whole bottom bar.
    private static func bar(_ app: AppState) throws -> AnyView {
        AnyView(
            StatusBarView()
                .environment(app)
                .defaultAppStorage(try MacLoadShotFixtures.barOnDefaults())
                .background(Surface.window))
    }

    private static func shot(_ name: String, _ live: MacLoadLive) -> DesignShot {
        DesignShot(name: name, prepare: { try bar(app(live)) }, size: NSSize(width: 900, height: 28))
    }

    /// The bar between its real neighbours: a sync, plan limits and stats.
    private static func full(_ name: String, width: CGFloat) -> DesignShot {
        DesignShot(name: name, prepare: {
            let (pool, path) = try TestDatabase.createPool()
            poolPaths.append(path)
            try await pool.write { try seed($0) }
            let app = app(.answered(MacLoadShotFixtures.load))
            app.databaseManager = DatabaseManager(pool: pool)
            app.initPlanUsage(dbPool: pool, cliRunner: nil, notifier: nil)
            app.planUsageCenter?.stop()
            await app.planUsageCenter?.reload()
            return try bar(app)
        }, size: NSSize(width: width, height: 28))
    }

    nonisolated private static func seed(_ db: Database) throws {
        let now = Date()
        try TestDatabase.insertWorkspace(db, syncedAt: now.addingTimeInterval(-125).ISO8601Format())
        for index in 0..<48 { try TestDatabase.insertChannel(db, id: "channel-\(index)", name: "acme-\(index)") }
        for index in 0..<126 { try TestDatabase.insertUser(db, id: "user-\(index)", name: "user-\(index)") }
        for index in 0..<1_300 {
            try TestDatabase.insertMessage(db, channelID: "channel-0", ts: "\(1_700_000_000 + index).000100", userID: "user-0")
        }
        let projection = #""projection":{"state":"safe","hit_at":null,"rate_per_hour":0}"#
        let limits = """
            [{"key":"session","label":"5-hour","group":"session","percent":42,"resets_at":"2099-01-01T00:00:00Z","severity":"normal",\(projection)},
            {"key":"weekly_all","label":"Weekly","group":"weekly","percent":59,"resets_at":"2099-01-01T00:00:00Z","severity":"normal",\(projection)}]
            """
        try db.execute(sql: """
            INSERT INTO plan_usage_status (provider, state, plan, fetched_at, limits_json, updated_at) VALUES ('claude', 'ok', 'max', ?, ?, ?)
            """, arguments: [now.ISO8601Format(), limits, now.ISO8601Format()])
    }

    static var shots: [DesignShot] {
        [
            shot("mac-load-bar", .answered(MacLoadShotFixtures.load)),
            shot("mac-load-bar-busy", .answered(busy)),
            shot("mac-load-bar-no-service", .noAnswer),
            full("mac-load-bar-full", width: 1120),
            full("mac-load-bar-full-narrow", width: 800) // the window's least width: the load gives way
        ]
    }
}
