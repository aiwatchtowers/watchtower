import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// Design pass O1: Welcome shows the app icon and three lines on what the
/// phone does.
final class WelcomeTests: XCTestCase {
    func testTheAppIconImageShipsInTheAssetCatalog() {
        XCTAssertNotNil(UIImage(named: "AppIconImage"), "the drawable copy of the app icon")
    }

    func testWelcomeNamesThreeThingsThePhoneDoes() {
        XCTAssertEqual(WelcomeFeature.all.map(\.symbol), ["questionmark.bubble", "terminal", "calendar"])
        XCTAssertEqual(
            WelcomeFeature.all.map(\.text),
            ["Answer your agents' asks", "Follow and start sessions", "Record and recap meetings"]
        )
    }

    /// "The tower doesn't show up": each number stands centred in a column of a fixed width, so at the largest text
    /// it must not reach the item's text (#3573).
    @MainActor
    func testTheChecklistNumberStaysOffTheTextAtTheLargestSize() {
        for number in 1...max(PairingText.macChecklist.count, PairingText.serverChecklist.count) {
            let mark = UIHostingController(rootView: MacChecklistNumber(number: number).dynamicTypeSize(.accessibility5))
            let width = mark.sizeThatFits(in: CGSize(width: 1_000, height: 1_000)).width
            XCTAssertGreaterThan(width, 0)
            XCTAssertLessThan((width - PhoneMetrics.stepColumn) / 2, Spacing.medium, "\(number): \(width) pt wide")
        }
    }
}
