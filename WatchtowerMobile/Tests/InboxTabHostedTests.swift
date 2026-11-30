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
        Self.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        // Off again, so no later test in the run builds SwiftUI's accessibility tree.
        Self.setAccessibilityAutomation(false)
        super.tearDown()
    }

    /// SwiftUI builds its accessibility elements only while an assistive client is on: the automation switch of
    /// the simulator's accessibility library (`_AXSSetAutomationEnabled`), the one UI tests turn on. Without it the
    /// hosted tree exposes no labels.
    private static func setAccessibilityAutomation(_ on: Bool) {
        guard let library = dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW),
              let symbol = dlsym(library, "_AXSSetAutomationEnabled") else {
            XCTFail("libAccessibility's automation switch is not on this simulator")
            return
        }
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(symbol, to: SetEnabled.self)(on ? 1 : 0)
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

    /// Every route Now's stack pushed (`NowStackScreen`) and the Not delivered list push their own screen (its
    /// `screenID` on the pushed root) on the live Inbox stack and pop back to its root. The root's Waiting for you
    /// counts what the Inbox tab's badge counts.
    func testInboxStackCarriesNowsDestinations() async throws {
        let root = try await demo(DemoSeed.primary)
        let host = HostedStack(InboxTabView(), env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "the Inbox root")
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = Self.accessibilityLabels(in: host.window)
            return labels.contains { $0.contains(InboxPhoneText.needsApproval) }
        }, "the demo Inbox shows Needs approval under Waiting for you: \(labels)")
        let env = root.env
        let badge = RootTabView.Tab.inbox.badge(
            waitingCount: env.workbenchReplica.waitingCount, inboxWaiting: env.inbox.badge(capability: InboxCapability.on)
        )
        XCTAssertGreaterThan(env.inbox.badge(capability: InboxCapability.on), 0, "the demo Inbox waits on the owner")
        XCTAssertTrue(
            labels.contains(SectionHeader.spokenLabel(InboxRootScreen.waitingTitle, count: badge)),
            "Waiting for you counts the tab badge, \(badge): \(labels)"
        )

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
        for (route, screen) in routes {
            var path = NavigationPath()
            path.append(route)
            root.env.navigation.inboxPath = path
            // A value with no destination still pushes a screen (SwiftUI's "Warning" placeholder), and a wrong
            // destination pushes the wrong one: the pushed root's identifier names the screen drawn.
            var pushed: [String] = []
            XCTAssertTrue(host.pump {
                guard host.navigationController?.viewControllers.count == 2,
                      let top = host.navigationController?.topViewController?.viewIfLoaded else { return false }
                pushed = Self.accessibilityIdentifiers(in: top)
                return pushed.contains(screen)
            }, "\(route) did not push \(screen): \(Set(pushed)); \(host.navigationState); labels "
                + "\(host.navigationController?.topViewController?.viewIfLoaded.map(Self.accessibilityLabels) ?? [])")
            root.env.navigation.inboxPath = NavigationPath()
            XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "\(route) popped")
        }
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
            labels = Self.accessibilityLabels(in: host.window)
            return labels.contains { $0.hasPrefix("Waiting for you") }
        }, "Waiting for you shows without the Inbox: \(labels)")
        XCTAssertTrue(labels.contains { $0.hasPrefix("Update Watchtower on") }, "the older hub's message: \(labels)")
        XCTAssertFalse(labels.contains { $0.contains(InboxPhoneText.needsApproval) }, "\(labels)")
    }

    /// Every accessibility label under `root`: its views and the elements each exposes, depth first.
    private static func accessibilityLabels(in root: UIView) -> [String] {
        accessibilityStrings(in: root) { $0.accessibilityLabel }
    }

    /// Every accessibility identifier under `root`.
    private static func accessibilityIdentifiers(in root: UIView) -> [String] {
        // SwiftUI's elements answer the identification selector without declaring the protocol.
        let selector = #selector(getter: UIAccessibilityIdentification.accessibilityIdentifier)
        return accessibilityStrings(in: root) { element in
            element.responds(to: selector) ? element.perform(selector)?.takeUnretainedValue() as? String : nil
        }
    }

    private static func accessibilityStrings(in root: UIView, _ read: (NSObject) -> String?) -> [String] {
        var labels: [String] = []
        var seen = Set<ObjectIdentifier>()
        // Every visited element stays alive until the walk ends: SwiftUI makes its accessibility elements on demand
        // and frees them once the array that handed them out is gone, so a later element can reuse a freed one's
        // address — an `ObjectIdentifier` seen before — and its whole subtree would be skipped.
        var visited: [NSObject] = []
        func walk(_ element: NSObject) {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return }
            visited.append(element)
            if let label = read(element), !label.isEmpty {
                labels.append(label)
            }
            if let elements = element.accessibilityElements {
                elements.compactMap { $0 as? NSObject }.forEach(walk)
            } else {
                let count = element.accessibilityElementCount()
                if count != NSNotFound, count > 0 {
                    (0..<count).compactMap { element.accessibilityElement(at: $0) as? NSObject }.forEach(walk)
                }
            }
            if let view = element as? UIView {
                view.subviews.forEach(walk)
            }
        }
        walk(root)
        withExtendedLifetime(visited) {}
        return labels
    }
}
