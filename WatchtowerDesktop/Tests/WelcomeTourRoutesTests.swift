import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// Every module's **Open** in the welcome tour goes through `openNavLink`,
/// which knows an Inbox nav host or a sidebar destination: a catalog entry
/// naming a screen that no longer exists fails here (spec "Contracts").
final class WelcomeTourRoutesTests: XCTestCase {
    private static let dataFolder = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .appendingPathComponent("Sources/WelcomeTourWeb/data")

    func testEveryModuleOpensAKnownScreen() throws {
        let tour = try WelcomeTourData.load(from: Self.dataFolder)
        XCTAssertFalse(tour.modules.isEmpty)
        for module in tour.modules {
            let known = SidebarDestination(rawValue: module.opens) != nil
                || InboxRoute.fromNavHost(module.opens, today: "2026-01-01") != nil
            XCTAssertTrue(known, "\(module.id) opens \(module.opens), which is no screen")
        }
    }
}
