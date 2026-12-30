import XCTest
@testable import WatchtowerDesktop

/// The Notifications rail item (plan Task 11, deviation 1): last in the
/// tools group, after MCP Server, and never hidden by a feature.
final class SidebarDestinationNotificationsTests: XCTestCase {
    func testNotificationsIsLastInToolItems() {
        XCTAssertEqual(SidebarDestination.toolItems, [.connections, .usage, .mcpServer, .notifications])
        XCTAssertEqual(SidebarDestination.notifications.title, "Notifications")
        XCTAssertEqual(SidebarDestination.notifications.icon, "bell")
    }

    func testNotificationsDestinationHasNoFeatureGate() {
        XCTAssertNil(SidebarDestination.notifications.requiredFeatures)
        XCTAssertNil(SidebarDestination.notifications.requiredSources)
        let everything = Set(["secretary-inbox", "slack-digests", "stream-digests", "ideas", "memory", "people-cards"])
        XCTAssertTrue(SidebarDestination.notifications.isVisible(disabledFeatures: everything, connected: .none, modules: .none))
    }
}
