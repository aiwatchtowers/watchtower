import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Headers (three tabs spec §4): a tab root has no navigation title and no navigation bar — its header row is its
/// first row — and a screen pushed on a tab's stack keeps its bar with an inline title. Each root hosted live in a
/// `HostedStack` over the demo; no wall-clock wait, only bounded run-loop turns, and only UIKit's navigation
/// controller is read (present from the first layout, no accessibility tree needed).
@MainActor
final class TabRootTests: XCTestCase {
    /// The demo Mac on screen, once its replica holds the hub's heartbeat.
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

    /// Each of the four roots: its stack's bar is hidden and its root sets no title.
    func testRootsHaveNoTitleAndNoBar() async throws {
        let root = try await demo()
        let roots: [(String, AnyView)] = [
            ("Inbox", AnyView(InboxTabView())),
            ("Workbench", AnyView(WorkbenchListView())),
            ("Chats", AnyView(ChatsTabView())),
            ("Apps", AnyView(AppsView()))
        ]
        for (name, view) in roots {
            let host = HostedStack(view, env: root.env, linking: root.linking)
            defer { host.close() }
            XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "\(name): the root on its stack")
            XCTAssertTrue(
                host.pump { host.navigationController?.isNavigationBarHidden == true }, "\(name): the root hides its navigation bar"
            )
            XCTAssertEqual(host.navigationController?.topViewController?.navigationItem.title ?? "", "", "\(name): no root title")
        }
    }

    /// A screen pushed on a tab's stack (Apps → Settings) shows its bar again, with an inline title.
    func testAPushedScreenKeepsAnInlineBar() async throws {
        let root = try await demo()
        let host = HostedStack(AppsView(), env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 1 }, "the Apps root")
        root.env.navigation.appsPath = NavigationPath([AppsRoute.settings])
        XCTAssertTrue(host.pump { host.navigationController?.viewControllers.count == 2 }, "Settings pushed")
        XCTAssertTrue(host.pump { host.navigationController?.isNavigationBarHidden == false }, "a pushed screen keeps its bar")
        XCTAssertEqual(host.navigationController?.topViewController?.navigationItem.largeTitleDisplayMode, .never, "an inline title")
        XCTAssertEqual(host.navigationController?.topViewController?.navigationItem.title, "Settings", "the pushed screen's title")
    }
}
