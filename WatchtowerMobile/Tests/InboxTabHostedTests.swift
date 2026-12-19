import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The live Inbox tab with Now merged in (three tabs spec §2): every screen Now's stack pushed is pushed on the Inbox
/// stack, and an Inbox the hub does not publish leaves Now's parts on screen. A `HostedStack` over `InboxTabView()`
/// on the demo; no wall-clock wait, only bounded run-loop turns.
@MainActor
final class InboxTabHostedTests: XCTestCase {
    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        // Off again, so no later test in the run builds SwiftUI's accessibility tree.
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    /// Both demo Macs, `active` on screen, once its replica holds the hub's heartbeat.
    private func demo(_ active: DemoSeed.Hub) async throws -> AppRoot {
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
        env.activate(active.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return root
    }

    /// One board move on `session`'s ordered outbox, listed as Not delivered: the demo hub answers no action, so the
    /// row stays queued or sent until it is listed, and nothing takes it off the list during the test. The screenshot
    /// tour seeds the same way in `DemoSeed+Outbox.swift` (`loadOutboxDemo`): keep the two in step.
    private func listOneUndelivered(_ session: HubSession) async throws {
        try await session.outbox.enableOrderedActions()
        _ = try await session.outbox.enqueue(
            kind: .boardTargetStatus, entityRecordName: SliceKind.workbenchTarget.recordName(id: "416"),
            params: try BoardTargetStatusParams(workbenchID: DemoSeed.acmeID, status: .done, fromStatus: .todo).wireParams())
        let listed = try await session.outbox.listUnechoedAsUndelivered(reason: .noAnswer)
        guard listed == 1 else {
            XCTFail("the move is listed: \(listed)")
            throw CancellationError()
        }
        try await pollBounded({ !OutboxItem.rows(session.workbenchReplica.snapshot.pending, .undelivered).isEmpty }, "Not delivered lists it")
    }

    /// Every route Now's stack pushed (`NowStackScreen`) and the Not delivered list push their own screen (the
    /// drawn view's `ScreenID`) on the live Inbox stack and pop back to its root.
    func testInboxStackCarriesNowsDestinations() async throws {
        let root = try await demo(DemoSeed.primary)
        let host = HostedStack(InboxTabView(), env: root.env, linking: root.linking)
        defer { host.close() }
        // The hub's first Inbox publish lands off the main thread: wait for it by yielding, not by `pump`'s turns
        // (a slow runner still showed "Getting your Inbox…" after them).
        try await pollBounded({ root.env.inbox.fetched }, "the demo's Inbox arrived")
        XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "the Inbox root")
        // Ask #2053: Now's Waiting for you counts Now's own things; the Inbox's list below keeps its own groups and
        // the header row carries its "All ▾" filter (the root hides the navigation bar).
        let env = root.env
        let nowCount = env.workbenchReplica.waitingCount
        XCTAssertGreaterThan(nowCount, 0, "the demo has asks waiting")
        let filter = InboxPhoneText.filterMenuLabel(InboxText.filterAll)
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(SectionHeader.spokenLabel(InboxRootScreen.waitingTitle, count: nowCount))
                && labels.contains { $0.contains(filter) }
        }, "Now's Waiting for you counts \(nowCount) and the header shows \(filter): \(labels)")

        // Not delivered pops itself when its list is empty (Now shows its row only then), and the demo lists nothing:
        // pushed empty, its dismiss lands a turn later as an animated pop that cut into the next route's push (#3178).
        // One move the demo hub never echoes, listed as Not delivered, keeps the screen up as the app would.
        try await listOneUndelivered(env.activeSession)

        let routes: [(route: any Hashable, screen: String)] = [
            (InboxRoute.notDelivered, "screen.notDelivered"),
            ("demo-evt-roadmap", "screen.event"),
            (CalendarRoute.recap(7), "screen.recap"),
            (CalendarRoute.recordings, "screen.recordings"),
            (AskRoute(id: 101), "screen.ask"),
            (SessionRoute(id: 10), "screen.session"),
            (SessionChatRoute(sessionID: 10, agentID: nil), "screen.sessionChat"),
            (BoardTargetRoute(id: 400), "screen.boardTarget")
        ]
        host.close()
        // Each route on a fresh stack: a push set right after a pop can meet UIKit's deferred pop, which starts at the
        // next display-driven layout (after `pump`'s turns, which never wait), and SwiftUI's willShow(root) then
        // writes the path back to empty — the push is dropped and the stack stays mid-transition.
        for (route, screen) in routes {
            root.env.navigation.inboxPath = NavigationPath()
            let stack = HostedStack(InboxTabView(), env: root.env, linking: root.linking)
            defer { stack.close() }
            XCTAssertTrue(
                stack.pump { stack.navigationController?.viewControllers.count == 1 }, "\(route): the Inbox root")
            var path = NavigationPath()
            path.append(route)
            root.env.navigation.inboxPath = path
            // A value with no destination still pushes a screen (SwiftUI's "Warning" placeholder), and a wrong
            // destination pushes the wrong one: the pushed root's identifier names the screen drawn.
            var pushed: [String] = []
            XCTAssertTrue(stack.pump {
                guard stack.navigationController?.viewControllers.count == 2,
                      let top = stack.navigationController?.topViewController?.viewIfLoaded else { return false }
                pushed = HostedStack.accessibilityIdentifiers(in: top)
                return pushed.contains(screen)
            }, "\(route) did not push \(screen): \(Set(pushed)); \(stack.navigationState); labels "
                + "\(stack.navigationController?.topViewController?.viewIfLoaded.map(HostedStack.accessibilityLabels) ?? [])")
            root.env.navigation.inboxPath = NavigationPath()
            XCTAssertTrue(
                stack.pump { stack.navigationController?.viewControllers.count == 1 },
                "\(route) popped: \(stack.navigationState)")
        }
        // Otherwise Not delivered dismisses itself (its list is empty) and the old "depth 1, transition true" flake returns.
        XCTAssertFalse(OutboxItem.rows(env.workbenchReplica.snapshot.pending, .undelivered).isEmpty,
                       "the seeded move is still listed as Not delivered after the route loop")
    }

    /// The second demo Mac is an older hub with no Inbox: the state message replaces only the Inbox's part, Waiting
    /// for you stays, and Needs approval is gone with the feed.
    func testNowSectionsShowWithoutTheInbox() async throws {
        let root = try await demo(DemoSeed.secondary)
        XCTAssertNil(root.env.workbenchReplica.snapshot.heartbeat?.capabilities?.inbox, "an older hub announces no Inbox")
        let host = HostedStack(InboxTabView(), env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { host.navigationController != nil })
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains { $0.hasPrefix("Waiting for you") }
        }, "Waiting for you shows without the Inbox: \(labels)")
        XCTAssertTrue(labels.contains { $0.hasPrefix("Update Watchtower on") }, "the older hub's message: \(labels)")
        XCTAssertFalse(labels.contains { $0.contains(InboxPhoneText.needsApproval) }, "\(labels)")
    }
}
