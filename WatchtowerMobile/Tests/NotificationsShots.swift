import SwiftUI
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Settings → Notifications in its four states, for the by-eye comparison with
/// `docs/design/mockups/notifications/iphone-notifications.png`: normal, the Mac out of reach, no `permissions` grant,
/// and limited to agent alerts by the organization. Synthetic data only.
extension ScreenshotTourTests {
    func testTheNotificationsShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"],
              ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "notifications" else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=notifications")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, demo) = try makeDemoRoot()
        let env = root.env
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        env.notificationSettings.startReading()
        try await poll({ env.notificationSettings.model.record != nil }, "the settings record read")
        let host = ScreenshotHost(directory: dir, env: env, linking: root.linking)
        let main = { NavigationStack { NotificationsSettingsView() } }
        let meetings = { NavigationStack { NotificationsCategoryView(category: "meetings") } }

        // The demo Mac has not given this phone the permissions grant.
        try await host.capture("notifications-no-grant", main())

        try await publish(demo, env: env, [grantRecord(permissions: true)])
        try await poll({ env.notificationSettingsInputs(now: Date()).canEdit }, "the grant arrived")
        try await host.capture("notifications-normal", main())
        try await host.capture("notifications-meetings", meetings())

        try await publish(demo, env: env, try DemoSeed.notificationSettingsRecords(now: Date(), limitedToAgents: true))
        try await poll({ env.notificationSettings.model.phoneLimitedToAgents }, "the limited record arrived")
        try await host.capture("notifications-limited", main())
        try await host.capture("notifications-limited-meetings", meetings())

        try await putDemoMacToSleep(demo, env: env)
        try await host.capture("notifications-offline", main())
    }

    private func publish(_ demo: DemoHub, env: AppEnvironment, _ records: [CloudRecord]) async throws {
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: Date()))
        try await sealing.save(records)
        _ = await env.refresh(.pull)
    }

    private func grantRecord(permissions: Bool) throws -> CloudRecord {
        let device = DemoSeed.device
        let now = Date()
        let grant = DeviceGrant(
            deviceID: device.deviceID, hubID: DemoSeed.primary.hubID, name: device.name, scope: device.scope, linked: true,
            linkedAt: now.addingTimeInterval(-3_600), typingAllowed: true, startSessionsAllowed: true,
            permissionsAllowed: permissions, decidedAt: now)
        return try DemoSeed.keyboxRecord(for: grant, modifiedAt: now)
    }
}
