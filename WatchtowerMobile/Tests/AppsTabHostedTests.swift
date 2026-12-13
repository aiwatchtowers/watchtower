import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The live Apps tab (three tabs spec §3): every screen its tiles and their screens push draws its own screen on the
/// Apps stack. A `HostedStack` over `AppsView()` on the demo; no wall-clock wait, only bounded run-loop turns.
@MainActor
final class AppsTabHostedTests: XCTestCase {
    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        // Off again, so no later test in the run builds SwiftUI's accessibility tree.
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    /// Both demo Macs, the first on screen, once its replica holds the hub's heartbeat.
    private func demo() async throws -> AppRoot {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        for hub in DemoSeed.hubs {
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
        }
        env.activate(DemoSeed.primary.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return root
    }

    /// Each tile's route, a hub's screen under Towers and the Recordings list's recap push their own screen (the
    /// drawn view's `ScreenID`) on the live Apps stack and pop back to its root.
    func testAppsStackCarriesItsDestinations() async throws {
        let root = try await demo()
        let host = HostedStack(AppsView(), env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "the Apps root")

        let routes: [(route: any Hashable, screen: String)] = [
            (AppsRoute.calendar, ScreenID.agenda),
            (AppsRoute.recordings, ScreenID.recordings),
            (AppsRoute.macs, ScreenID.macs),
            (AppsRoute.settings, ScreenID.settings),
            (AppsRoute.usage, ScreenID.usage),
            (MacDetailRoute(hubID: DemoSeed.primary.hubID), ScreenID.macDetail),
            (CalendarRoute.recap(7), ScreenID.recap)
        ]
        for (route, screen) in routes {
            var path = NavigationPath()
            path.append(route)
            root.env.navigation.appsPath = path
            var pushed: [String] = []
            XCTAssertTrue(host.pump {
                guard host.navigationController?.viewControllers.count == 2,
                      let top = host.navigationController?.topViewController?.viewIfLoaded else { return false }
                pushed = HostedStack.accessibilityIdentifiers(in: top)
                return pushed.contains(screen)
            }, "\(route) did not push \(screen): \(Set(pushed)); \(host.navigationState)")
            root.env.navigation.appsPath = NavigationPath()
            XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "\(route) popped")
        }
    }
}
