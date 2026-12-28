import SwiftUI
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// U1–U6 (iPhone usage mockup): the usage line on the Inbox, the Usage tile on Apps, the Usage screen, and the screen
/// with the Mac asleep, with a plan signed in by an API key and with plan limits off on the Mac. U7–U13 (mac load mockup,
/// phone.png): "This Mac" live, not answering, before the first numbers, on a screen the policy leaves without usage, with an old
/// chart, and at an accessibility text size.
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

    /// U1–U13. Puts the Mac to sleep and wakes it, and republishes the demo's usage record twice; leaves the demo's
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
        try await captureMacLoad(host: host, demo: demo, usageScreen: usageScreen)
        env.navigation.appsPath = NavigationPath()
        let screen = "Features/Usage/UsageScreen.swift"
        let section = "Features/Usage/MacLoadSection.swift"
        func row(_ number: String, _ view: String, _ source: String, _ reached: String) -> ScreenshotHost.IndexRow {
            ScreenshotHost.IndexRow(number: number, view: view, source: source, reached: reached)
        }
        return [
            row("U1", "InboxTabView", "Features/Usage/UsageInboxLine.swift", "full app, Inbox tab: the usage line under the top blocks"),
            row("U2", "AppsView", "Features/Apps/AppsView.swift", "full app, Apps tab: the Usage tile"),
            row("U3", "UsageScreen", screen, "full app, Apps → Usage: plan cards, AI spend today"),
            row("U4", "UsageScreen", screen, "full app, Mac asleep: the numbers as of the last update"),
            row("U5", "UsageScreen", screen, "full app, a plan signed in with an API key"),
            row("U6", "UsageScreen", screen, "full app, plan limits off on the Mac: spend only"),
            row("U7", "MacLoadSection", section, "the section alone: numbers just taken"),
            row("U8", "MacLoadSection", section, "the section alone: nothing new for 30 s, numbers 14 minutes old"),
            row("U9", "MacLoadSection", section, "the section alone: no record yet"),
            row("U10", "UsageScreen", screen, "full app, the Inbox off by policy: the section under the empty text"),
            row("U11", "MacLoadSection", section, "the section alone: live numbers over a chart of an earlier look"),
            row("U12", "MacLoadSection", section, "the section alone at the largest text size: the tiles and the legends stacked"),
            row("U13", "MacLoadSection", section, "U12 scrolled to its end")
        ]
    }

    /// U7–U13. The section alone runs on a watch of its own whose clock the test moves; the last frame puts the policy on
    /// the demo Mac and takes it off again.
    private func captureMacLoad(
        host: ScreenshotHost, demo: DemoHub, usageScreen: (AppEnvironment) -> some View
    ) async throws {
        let now = Date()
        func section(_ snapshot: MacLoadSnapshot?, silent: Bool = false) async throws -> some View {
            let clock = ManualTestClock()
            let watch = MacLoadWatch(patience: .seconds(30), foreground: true, clock: clock) { _ in true }
            if let snapshot { watch.receive(snapshot) }
            if silent {
                watch.appear(UUID())
                try await poll({ clock.hasSleeper(within: .seconds(30)) }, "the silence is counted")
                clock.advance(by: .seconds(30))
                try await poll({ watch.notAnswering }, "the Mac is not answering")
            }
            return NavigationStack {
                List { MacLoadSection(watch: watch, now: now) }
                    .listStyle(.insetGrouped)
                    .navigationTitle("Usage")
                    .navigationBarTitleDisplayMode(.inline)
            }
        }
        try await host.capture("U7-usage-this-mac", section(DemoSeed.macLoadSnapshot(now: now)))
        let old = DemoSeed.macLoadSnapshot(now: now.addingTimeInterval(-14 * 60))
        try await host.capture("U8-usage-this-mac-not-answering", section(old, silent: true))
        try await host.capture("U9-usage-this-mac-waiting", section(nil))

        var kept = DemoSeed.macLoadSnapshot(now: now)
        kept.charts = DemoSeed.macLoadSnapshot(now: now.addingTimeInterval(-3 * 86_400)).charts
        try await host.capture("U11-usage-this-mac-old-chart", section(kept))
        try await host.capture(
            "U12-usage-this-mac-large-text",
            section(DemoSeed.macLoadSnapshot(now: now)).dynamicTypeSize(.accessibility5), endName: "U13-usage-this-mac-large-text-end")

        let beat = try XCTUnwrap(DemoSeed.records(now: Date()).first { $0.recordName == HeartbeatPayload.recordName })
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: beat.payload) as? [String: Any])
        var capabilities = try XCTUnwrap(json["capabilities"] as? [String: Any])
        capabilities["inbox"] = InboxCapability.policyOff
        json["capabilities"] = capabilities
        let blocked = CloudRecord(
            recordName: beat.recordName, zone: beat.zone, kind: beat.kind, modifiedAt: beat.modifiedAt,
            payload: try JSONSerialization.data(withJSONObject: json))
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: Date()))
        try await sealing.save([blocked])
        _ = await host.env.refresh(.pull)
        try await poll({ host.env.usageContext(now: Date()).policyOff }, "the policy arrived")
        try await host.capture("U10-usage-this-mac-policy", usageScreen(host.env))
        try await wakeDemoMac(demo, env: host.env)
        try await poll({ !host.env.usageContext(now: Date()).policyOff }, "the policy went")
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
