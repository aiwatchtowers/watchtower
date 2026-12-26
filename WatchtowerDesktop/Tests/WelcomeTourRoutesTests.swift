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
            guard let opens = module.opens else { continue } // no screen of its own, no Open
            let known = SidebarDestination(rawValue: opens) != nil
                || InboxRoute.fromNavHost(opens, today: "2026-01-01") != nil
            XCTAssertTrue(known, "\(module.id) opens \(opens), which is no screen")
        }
        // The spec's routes for modules without a screen of their own.
        let opens = Dictionary(uniqueKeysWithValues: tour.modules.map { ($0.id, $0.opens) })
        XCTAssertEqual(opens["people-memory"], "memory")
        XCTAssertEqual(opens["reactions"], "inbox")
        XCTAssertEqual(opens["connections"], "connections")
        XCTAssertEqual(opens["knowledge"], "chat")
    }
}
