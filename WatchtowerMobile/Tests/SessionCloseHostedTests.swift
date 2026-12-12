import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// "Session closed" sits over the whole app (phone session close review round 1): a session opened from Now, a
/// board target or another session pops back to a screen that is not the workbench list, and the toast shows there
/// too. `RootTabView` hosted live over the demo; no wall-clock wait, only bounded run-loop turns.
@MainActor
final class SessionCloseHostedTests: XCTestCase {
    private func demo() async throws -> AppRoot {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let hub = DemoSeed.primary
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            hubID: hub.hubID,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(hub.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return root
    }

    func testClosedToastShowsOverTheTabs() async throws {
        let root = try await demo()
        root.env.navigation.tab = .apps
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking)
        defer { host.close() }
        func toastShown() -> Bool {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Session closed") }
        }
        XCTAssertFalse(host.pump(until: toastShown), "no close yet")
        for echo in DemoSeed.closeEchoes(now: Date()) where echo.entityID == "17" {
            root.env.sessionStarts.receiveApplied(echo)
        }
        XCTAssertTrue(host.pump(until: toastShown), "the toast over the tabs")
    }
}
