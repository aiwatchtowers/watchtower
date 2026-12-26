import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Prepare sheet's Create while a forget runs (Task 15b review, Minor 4).
@MainActor
final class PrepareMoveSheetContentTests: XCTestCase {
    private func sheet(replacing: Bool, createDisabled: Bool) -> PrepareMoveSheetContent {
        PrepareMoveSheetContent(state: .intro(replacing: replacing), createDisabled: createDisabled,
                                onCancel: {}, onCreate: {}, onCopy: {}, onDone: {})
    }

    func testCreateIsDisabledWhileAForgetRuns() throws {
        for (replacing, title) in [(false, "Create Recovery Phrase"), (true, "Replace Recovery Phrase")] {
            XCTAssertTrue(try sheet(replacing: replacing, createDisabled: true).inspect().find(button: title).isDisabled())
            XCTAssertFalse(try sheet(replacing: replacing, createDisabled: false).inspect().find(button: title).isDisabled())
        }
    }
}
