import QuartzCore
import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// The phone's tab bar (three tabs spec §1, §5): Inbox (Now merged in), Workbench, Chats and the Apps button, in
/// that order; Settings is an Apps tile.
@MainActor
final class RootTabTests: XCTestCase {
    func testFourTabsInOrder() {
        XCTAssertEqual(RootTabView.Tab.allCases.map(\.title), ["Inbox", "Workbench", "Chats", "Apps"])
        XCTAssertEqual(
            RootTabView.Tab.allCases.map(\.systemImage), ["tray", "hammer", "bubble.left.and.bubble.right", "square.grid.2x2"]
        )
    }

    /// A cold launch opens the Inbox (nothing persists the tab).
    func testLaunchOpensTheInbox() {
        XCTAssertEqual(AppNavigation().tab, .inbox)
    }

    /// Switch to Relay… (iPhone chat mockup 1e) opens Settings → Towers → this hub on the Apps stack.
    func testSwitchToRelayOpensThisHubInSettings() {
        let navigation = AppNavigation()
        navigation.tab = .chats
        navigation.showTowerSettings(hubID: "hub-a", detail: true)
        XCTAssertEqual(navigation.tab, .apps)
        var expected = NavigationPath()
        expected.append(AppsRoute.settings)
        expected.append(AppsRoute.macs)
        expected.append(MacDetailRoute(hubID: "hub-a"))
        XCTAssertEqual(navigation.appsPath, expected)
        XCTAssertEqual(navigation.appsPath.count, 3)

        navigation.showTowerSettings(hubID: "hub-a", detail: false)
        XCTAssertEqual(navigation.appsPath.count, 2, "without a detail screen for the hub, the list of towers")
    }

    func testAChatOpensOnTheChatsTabFromItsRoot() {
        let navigation = AppNavigation()
        navigation.chatsPath = [ChatRoute(id: 3)]
        navigation.show(conversation: 9, messageID: 41)
        XCTAssertEqual(navigation.tab, .chats)
        XCTAssertEqual(navigation.chatsPath, [ChatRoute(id: 9, messageID: 41)])
        navigation.resetStacks()
        XCTAssertEqual(navigation.chatsPath, [])
    }

    func testSettingsIsAnAppsTile() {
        XCTAssertEqual(AppsRoute.allCases, [.calendar, .recordings, .macs, .settings, .usage])
        XCTAssertFalse(RootTabView.Tab.allCases.map(\.rawValue).contains("more"), "More is gone")
    }

    /// §5: the open-ask badge is orange on every tab bar item layout, not
    /// only through `UITabBarItem.appearance()`.
    func testTheBadgeIsOrangeOnEveryTabBarLayout() {
        RootTabView.configureTabBarAppearance()
        let appearance = UITabBar.appearance().standardAppearance
        for layout in [appearance.stackedLayoutAppearance, appearance.inlineLayoutAppearance, appearance.compactInlineLayoutAppearance] {
            XCTAssertEqual(layout.normal.badgeBackgroundColor, .systemOrange)
            XCTAssertEqual(layout.selected.badgeBackgroundColor, .systemOrange)
        }
        XCTAssertEqual(UITabBar.appearance().scrollEdgeAppearance?.stackedLayoutAppearance.normal.badgeBackgroundColor, .systemOrange)
    }

    /// What a pushed screen shows: the route, and the chat and the build its state is from.
    struct Seen: Equatable {
        let route: Int64
        let builtFor: Int64
        let build: UUID
    }

    /// A screen whose state, like `ChatConversationView`'s model, is made from the route it is first built for.
    private struct Probe: View {
        let route: ChatRoute
        let seen: (Seen) -> Void
        @State private var builtFor: Int64
        @State private var build = UUID()

        init(route: ChatRoute, seen: @escaping (Seen) -> Void) {
            self.route = route
            self.seen = seen
            _builtFor = State(initialValue: route.id)
        }

        var body: some View {
            Text("\(builtFor)")
                .onAppear { seen(Seen(route: route.id, builtFor: builtFor, build: build)) }
                .onChange(of: route) { seen(Seen(route: route.id, builtFor: builtFor, build: build)) }
        }
    }

    /// The Chats stack's destination as `ChatsTabView` builds it.
    private struct ProbeStack: View {
        @Bindable var navigation: AppNavigation
        let seen: (Seen) -> Void
        var body: some View {
            NavigationStack(path: $navigation.chatsPath) {
                Color.clear.navigationDestination(for: ChatRoute.self) { route in
                    ChatsTabView.chatScreen(route) { Probe(route: $0, seen: seen) }
                }
            }
        }
    }

    /// #3457: a chat push replaces the open chat's route with another's at the same depth: that chat's screen shows,
    /// never the last one's state. A push for the same chat with a search hit keeps the screen (and its place).
    func testAPushForAnotherChatShowsThatChat() {
        let navigation = AppNavigation()
        navigation.tab = .chats
        var last: Seen?
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        window.rootViewController = UIHostingController(rootView: ProbeStack(navigation: navigation) { last = $0 })
        window.makeKeyAndVisible()
        defer { window.isHidden = true; window.rootViewController = nil }
        func pump(until: () -> Bool) {
            for _ in 0..<40 where !until() {
                CATransaction.flush()
                RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.05))
            }
        }
        navigation.chatsPath = [ChatRoute(id: 3)]
        pump { last?.route == 3 }
        XCTAssertEqual(last?.builtFor, 3)
        navigation.show(conversation: 9, messageID: 41)
        pump { last?.route == 9 }
        XCTAssertEqual(last?.route, 9)
        XCTAssertEqual(last?.builtFor, 9, "chat 9's screen, not chat 3's")
        let nine = last?.build
        navigation.show(conversation: 9, messageID: 50)
        pump { last?.build != nine }
        XCTAssertEqual(last?.route, 9)
        XCTAssertEqual(last?.build, nine, "the same chat's screen stays")
    }
}
