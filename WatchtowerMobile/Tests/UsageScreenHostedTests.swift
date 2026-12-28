import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Usage screen live on the demo (iPhone usage spec): the Inbox's usage line is drawn and its route pushes the
/// screen on the Inbox stack, the Apps tile's route pushes it on the Apps stack, and the period shows its own total.
/// A `HostedStack`; the waits are `pollBounded`'s: run-loop turns first, real sleeps only if those run out.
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

    /// The spend stands under "This Mac", below the first screenful, and a List builds only the rows near the screen.
    private static func showWholeList(_ host: HostedStack) {
        host.window.frame.size.height = 3_000
    }

    /// The spend's segment, not the one of "This Mac".
    private static func spendPeriod(in window: UIWindow) -> UISegmentedControl? {
        views(UISegmentedControl.self, in: window).first { $0.titleForSegment(at: 0) == UsageScreen.periods[0].title }
    }

    /// The segment switches the total: today $3.20, then 7 days $12.80 on the same screen.
    func testThePeriodSwitchesTheTotal() async throws {
        let root = try await demo()
        let host = HostedStack(NavigationStack { UsageScreen() }, env: root.env, linking: root.linking)
        defer { host.close() }
        Self.showWholeList(host)
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("$3.20")
        }, "today shows $3.20: \(labels)")
        let control = try XCTUnwrap(Self.spendPeriod(in: host.window), "the period segment")
        XCTAssertEqual(control.selectedSegmentIndex, 0)
        control.selectedSegmentIndex = 1
        control.sendActions(for: .valueChanged)
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("$12.80") && !labels.contains("$3.20")
        }, "7 days shows $12.80: \(labels)")
    }

    /// The owner's pull redraws at a fresh `now` and fetches nothing: data fresh at mount stays fresh while only the
    /// clock moves, then reads "as of" once the List's refresh control runs `.refreshable`; the relay is never asked.
    func testAPullRedrawsStaleNumbersAsStale() async throws {
        let remote = RemoteFetchRecorder()
        let defaults = try makeDefaults()
        let fetch: @Sendable (RemoteFetchDepth) async throws -> Void = { try await remote.fetch($0) }
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory(),
            remoteFetch: fetch
        )
        addTeardownBlock { @MainActor in session.stop() }
        let env = AppEnvironment.single(session, defaults: defaults)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await pollBounded({ env.usageReplica.snapshot != nil && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")

        let start = Date()
        var now = start
        let clock = UsageScreenClock { now }
        let host = HostedStack(NavigationStack { UsageScreen(clock: clock) }, env: env, linking: root.linking)
        defer { host.close() }
        Self.showWholeList(host)
        var labels: [String] = []
        var controls: [UIRefreshControl] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            controls = Self.refreshControls(in: host.window)
            return labels.contains("$3.20") && !controls.isEmpty
        }, "the screen is drawn with a refresh control: \(labels)")
        XCTAssertEqual(controls.count, 1, "one pull-to-refresh on the screen")
        XCTAssertFalse(labels.contains { $0.contains("as of") }, "fresh data: \(labels)")

        // Only the clock moves: nothing redraws by itself.
        now = now.addingTimeInterval(UsagePresentation.staleAfter + 5 * 60)
        XCTAssertFalse(host.pump {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("as of") }
        }, "no redraw without a pull")
        let fetches = remote.depths.count

        // The owner's pull: the control's action runs the screen's `.refreshable`.
        let control = try XCTUnwrap(controls.first)
        control.beginRefreshing()
        control.sendActions(for: .valueChanged)
        // `.refreshable` runs its action in a task on the main actor: give it turns of the concurrency runtime.
        try await pollBounded({ clock.pulls == 1 }, "the pull ran the screen's action")
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains { $0.contains("as of") }
        }, "after the pull the numbers read stale: \(labels)")
        // The refresh is over (anything it awaited has run), and the relay was never asked.
        try await pollBounded({ host.pump { !control.isRefreshing } }, "the refresh ended", maxYields: 50)
        XCTAssertEqual(clock.pulls, 1, "one pull, one action")
        XCTAssertEqual(remote.depths.count, fetches, "a pull on Usage fetches nothing from the relay")

        // No floor: the clock set back to the start reads fresh again on the next redraw, which here is the period
        // segment's (not a pull): the pull left no time behind.
        now = start
        let segment = try XCTUnwrap(Self.spendPeriod(in: host.window), "the period segment")
        segment.selectedSegmentIndex = 1
        segment.sendActions(for: .valueChanged)
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("$12.80") && !labels.contains { $0.contains("as of") }
        }, "the clock set back reads fresh: \(labels)")
        XCTAssertEqual(clock.pulls, 1, "no second pull")
    }

    /// Every refresh control on a scroll view under `view`.
    private static func refreshControls(in view: UIView) -> [UIRefreshControl] {
        let own = (view as? UIScrollView)?.refreshControl.map { [$0] } ?? []
        return own + view.subviews.flatMap { refreshControls(in: $0) }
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
