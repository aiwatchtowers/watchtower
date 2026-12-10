import DesignKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class WatchmanProjectSetupCardTests: XCTestCase {
    /// At its full width the card shows the three segments, not the menu a
    /// narrow pane falls back to.
    func testMergeSegmentsFitTheCard() {
        let card = WatchmanProjectSetupCardContent(
            model: WatchmanProjectSetupModel(
                workbenchID: 1, runner: ScriptedSetupRunner(settings: WatchmanSetupFixtures.settings())
            ) { _ in WatchmanSetupFixtures.rows() }
        )
        let segments = NSHostingView(rootView: card.mergeSegments).fittingSize.width
        XCTAssertGreaterThan(segments, 0)
        XCTAssertLessThanOrEqual(segments, WatchmanProjectSetupCardContent.maxWidth - 2 * Spacing.large)
    }
}
