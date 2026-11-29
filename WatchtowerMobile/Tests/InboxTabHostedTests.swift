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
        Self.enableAccessibility()
    }

    /// SwiftUI builds its accessibility elements only while an assistive client is on: the automation switch of
    /// the simulator's accessibility library (`_AXSSetAutomationEnabled`), the one UI tests turn on. Without it the
    /// hosted tree exposes no labels.
    private static func enableAccessibility() {
        guard let library = dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW),
              let symbol = dlsym(library, "_AXSSetAutomationEnabled") else {
            XCTFail("libAccessibility's automation switch is not on this simulator")
            return
        }
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(symbol, to: SetEnabled.self)(1)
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

    /// Every route Now's stack pushed (`NowStackScreen`) and the Not delivered list push one screen on the live Inbox
    /// stack and pop back to its root.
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
        XCTAssertTrue(labels.contains { $0.hasPrefix("Waiting for you") }, "\(labels)")

        let routes: [any Hashable] = [
            InboxRoute.notDelivered,
            "demo-evt-roadmap",
            CalendarRoute.recap(7),
            CalendarRoute.recordings,
            AskRoute(id: 101),
            SessionRoute(id: 10),
            SessionChatRoute(sessionID: 10, agentID: nil),
            BoardTargetRoute(id: 400)
        ]
        for route in routes {
            var path = NavigationPath()
            path.append(route)
            root.env.navigation.inboxPath = path
            // A value with no destination still pushes a screen: SwiftUI's placeholder, whose only label is its
            // "Warning" symbol. The pushed screen's own labels prove its view is there.
            var pushed: [String] = []
            XCTAssertTrue(host.pump {
                guard host.navigationController?.viewControllers.count == 2,
                      let top = host.navigationController?.topViewController?.viewIfLoaded else { return false }
                pushed = Self.accessibilityLabels(in: top)
                return pushed.contains { $0 != Self.missingDestinationLabel }
            }, "\(route) pushed no screen of its own: \(pushed)")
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

    /// The one label of SwiftUI's placeholder for a value no `navigationDestination` takes.
    private static let missingDestinationLabel = "Warning"

    /// Every accessibility label under `root`: its views and the elements each exposes, depth first.
    private static func accessibilityLabels(in root: UIView) -> [String] {
        var labels: [String] = []
        var seen = Set<ObjectIdentifier>()
        func walk(_ element: NSObject) {
            guard seen.insert(ObjectIdentifier(element)).inserted else { return }
            if let label = element.accessibilityLabel, !label.isEmpty {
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
        return labels
    }
}
