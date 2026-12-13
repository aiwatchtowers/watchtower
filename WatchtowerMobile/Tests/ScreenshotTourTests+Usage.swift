import SwiftUI
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// U1–U6 (iPhone usage mockup): the usage line on the Inbox, the Usage tile on Apps, the Usage screen, and the screen
/// with the Mac asleep, with a plan signed in by an API key and with plan limits off on the Mac.
extension ScreenshotTourTests {
    /// `SHOTS_ONLY=usage` runs `testTheUsageShots` alone.
    static let onlyUsage = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "usage"

    /// The usage frames alone (`make mobile-shots SHOTS_ONLY=usage`).
    func testTheUsageShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"], Self.onlyUsage else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=usage")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, demo) = try makeDemoRoot()
        try await pollBounded({ Self.isHydrated(root.env) && root.env.usageReplica.snapshot != nil }, "the demo seed hydrated")
        let host = ScreenshotHost(directory: dir, env: root.env, linking: root.linking)
        let rows = try await captureUsage(host: host, demo: demo)
        let written = try FileManager.default.contentsOfDirectory(atPath: path)
            .filter { name in rows.contains { name.hasPrefix($0.number + "-") } && name.hasSuffix(".png") }
        XCTAssertEqual(written.count, 2 * rows.count)
    }

    /// U1–U6. Puts the Mac to sleep and wakes it, and republishes the demo's usage record twice; leaves the demo's
    /// own record and an awake Mac behind.
    func captureUsage(host: ScreenshotHost, demo: DemoHub) async throws -> [ScreenshotHost.IndexRow] {
        let env = host.env
        let usageScreen = Self.app(.apps, path: [AppsRoute.usage])
        // A fresh record first: the demo's own was seeded when the tour began, and a slow run would show it stale.
        let seeded = try XCTUnwrap(env.usageReplica.snapshot?.generatedAt)
        let fresh = DemoSeed.usageJSON(now: max(Date(), seeded.addingTimeInterval(121)))
        try await republishUsage(fresh, demo, env: env) { $0.generatedAt > seeded }
        try await host.capture("U1-inbox-usage-line", Self.app(.inbox)(env))
        try await host.capture("U2-apps-usage-tile", Self.app(.apps)(env))
        try await host.capture("U3-usage-screen", usageScreen(env))
        try await putDemoMacToSleep(demo, env: env)
        try await host.capture("U4-usage-away", usageScreen(env))
        try await wakeDemoMac(demo, env: env)

        var apiKey = DemoSeed.usageJSON(now: Date())
        var plans = try XCTUnwrap(apiKey["plans"] as? [[String: Any]])
        plans[0]["state"] = "unavailable"
        plans[0]["reason"] = "unsupported_auth"
        plans[0]["limits"] = [Any]()
        plans[0]["fetched_at"] = NSNull()
        apiKey["plans"] = plans
        try await republishUsage(apiKey, demo, env: env) { $0.plans.first?.reason == "unsupported_auth" }
        try await host.capture("U5-usage-api-key", usageScreen(env))

        var plansOff = DemoSeed.usageJSON(now: Date())
        plansOff["plans_enabled"] = false
        try await republishUsage(plansOff, demo, env: env) { !$0.plansEnabled }
        try await host.capture("U6-usage-plans-off", usageScreen(env))

        try await republishUsage(DemoSeed.usageJSON(now: Date()), demo, env: env) { $0.plansEnabled && $0.plans.first?.reason.isEmpty == true }
        env.navigation.appsPath = NavigationPath()
        let screen = "Features/Usage/UsageScreen.swift"
        func row(_ number: String, _ view: String, _ source: String, _ reached: String) -> ScreenshotHost.IndexRow {
            ScreenshotHost.IndexRow(number: number, view: view, source: source, reached: reached)
        }
        return [
            row("U1", "InboxTabView", "Features/Usage/UsageInboxLine.swift", "full app, Inbox tab: the usage line under the top blocks"),
            row("U2", "AppsView", "Features/Apps/AppsView.swift", "full app, Apps tab: the Usage tile"),
            row("U3", "UsageScreen", screen, "full app, Apps → Usage: plan cards, AI spend today"),
            row("U4", "UsageScreen", screen, "full app, Mac asleep: the numbers as of the last update"),
            row("U5", "UsageScreen", screen, "full app, a plan signed in with an API key"),
            row("U6", "UsageScreen", screen, "full app, plan limits off on the Mac: spend only")
        ]
    }

    /// The demo hub publishes `json` as its usage record and the phone pulls it until `arrived` holds.
    private func republishUsage(
        _ json: [String: Any], _ demo: DemoHub, env: AppEnvironment, arrived: @escaping (UsageSnapshot) -> Bool
    ) async throws {
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: Date()))
        try await sealing.save([try DemoSeed.usageRecord(json, now: Date())])
        _ = await env.refresh(.pull)
        try await poll({ env.usageReplica.snapshot.map(arrived) ?? false }, "the usage record arrived")
    }
}
