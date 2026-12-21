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
}
