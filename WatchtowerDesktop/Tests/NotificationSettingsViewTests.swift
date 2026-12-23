import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop

@MainActor
final class NotificationSettingsViewTests: XCTestCase {

    /// Settings → Features → Notifications is one row now: the line and
    /// **Open**, which opens the Notifications rail item. The old switches
    /// are gone (the rules live in the shared store).
    func testOldPageIsOneRowOpeningTheRailItem() throws {
        var opened = 0
        let view = NotificationSettings { opened += 1 }
        let inspected = try view.inspect()

        XCTAssertNoThrow(try inspected.find(text: "Notifications moved to the sidebar"))
        try inspected.find(button: "Open").tap()
        XCTAssertEqual(opened, 1)

        for label in ["Pause notifications", "Decision notifications", "Briefing notifications",
                      "Workbench notifications", "Claude plan limits", "Notify about unknown voices",
                      "Meeting reminders", "Send Test Notification"] {
            XCTAssertThrowsError(try inspected.find(text: label), label)
        }
        XCTAssertEqual(try inspected.findAll(ViewType.Toggle.self).count, 0)
    }
}
