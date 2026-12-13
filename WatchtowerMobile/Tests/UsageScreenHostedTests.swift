import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Usage screen live on the demo (iPhone usage spec): the Inbox's usage line is drawn and its route pushes the
/// screen on the Inbox stack, the Apps tile's route pushes it on the Apps stack, and the period shows its own total.
/// A `HostedStack`; no wall-clock wait, only bounded run-loop turns.
@MainActor
final class UsageScreenHostedTests: XCTestCase {
    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        // Off again, so no later test in the run builds SwiftUI's accessibility tree.
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    /// Both demo Macs, the first on screen, once its replica holds the hub's heartbeat and usage record.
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
        try await poll({
            env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil && env.usageReplica.snapshot != nil
        }, "the demo hydrated")
        return root
    }

    /// The usage line sits on the Inbox root, and its route pushes the Usage screen on the Inbox stack.
    func testInboxLinePushesUsageOnTheInboxStack() async throws {
        let root = try await demo()
        let host = HostedStack(InboxTabView(), env: root.env, linking: root.linking)
        defer { host.close() }
        try await pollBounded({ root.env.inbox.fetched }, "the demo's Inbox arrived")
        var ids: [String] = []
        XCTAssertTrue(host.pump {
            ids = HostedStack.accessibilityIdentifiers(in: host.window)
            return ids.contains("usage.inboxLine")
        }, "the usage line is on the Inbox: \(Set(ids))")

        root.env.navigation.inboxPath = NavigationPath([UsageRoute()])
        try assertPushed(ScreenID.usage, host)
    }

    /// The Apps tile's route pushes the Usage screen on the Apps stack.
    func testAppsTilePushesUsageOnTheAppsStack() async throws {
        let root = try await demo()
        let host = HostedStack(AppsView(), env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "the Apps root")
        root.env.navigation.appsPath = NavigationPath([AppsRoute.usage])
        try assertPushed(ScreenID.usage, host)
    }

    /// The segment switches the total: today $3.20, then 7 days $12.80 on the same screen.
    func testThePeriodSwitchesTheTotal() async throws {
        let root = try await demo()
        let host = HostedStack(NavigationStack { UsageScreen() }, env: root.env, linking: root.linking)
        defer { host.close() }
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("$3.20")
        }, "today shows $3.20: \(labels)")
        let control = try XCTUnwrap(Self.views(UISegmentedControl.self, in: host.window).first, "the period segment")
        XCTAssertEqual(control.selectedSegmentIndex, 0)
        control.selectedSegmentIndex = 1
        control.sendActions(for: .valueChanged)
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("$12.80") && !labels.contains("$3.20")
        }, "7 days shows $12.80: \(labels)")
    }

    /// A pull redraws at a fresh `now`: data fresh at the screen's mount shows "as of" once the pull lands past the
    /// stale threshold, with no relay fetch (the clock is the only thing the pull moves).
    func testAPullRedrawsStaleNumbersAsStale() async throws {
        let root = try await demo()
        var now = Date()
        let clock = UsageScreenClock { now }
        let host = HostedStack(NavigationStack { UsageScreen(clock: clock) }, env: root.env, linking: root.linking)
        defer { host.close() }
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("$3.20")
        }, "the screen is drawn: \(labels)")
        XCTAssertFalse(labels.contains { $0.contains("as of") }, "fresh data: \(labels)")

        now = now.addingTimeInterval(UsagePresentation.staleAfter + 5 * 60)
        clock.pull()
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains { $0.contains("as of") }
        }, "after the pull the numbers read stale: \(labels)")
    }

    private static func views<V: UIView>(_ type: V.Type, in root: UIView) -> [V] {
        root.subviews.flatMap { ($0 as? V).map { [$0] } ?? views(type, in: $0) }
    }

    private func assertPushed(_ screen: String, _ host: HostedStack, file: StaticString = #filePath, line: UInt = #line) throws {
        var pushed: [String] = []
        XCTAssertTrue(host.pump {
            guard host.navigationController?.viewControllers.count == 2,
                  let top = host.navigationController?.topViewController?.viewIfLoaded else { return false }
            pushed = HostedStack.accessibilityIdentifiers(in: top)
            return pushed.contains(screen)
        }, "\(screen) was not pushed: \(Set(pushed)); \(host.navigationState)", file: file, line: line)
    }
}
