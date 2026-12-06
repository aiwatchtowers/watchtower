import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The sessions panel's row pieces shared with the Inbox list (#2427): the
/// ask row, the session row and the fold.
@MainActor
final class PanelRowsTests: XCTestCase {
    /// The Inbox's rule: actions on the selected row.
    private func askRow(isSelected: Bool, showsActions: Bool, context: String = "acme-api · 12 min")
        -> some View {
        PanelAskRow(
            symbol: "checkmark.circle", symbolTint: .orange, symbolLabel: "Approval",
            title: "Create target", meta: "agent · 12 min",
            linePrefix: Text(verbatim: "#145"), nextStep: "Approve or reject", nextStepTint: .orange,
            context: context, isSelected: isSelected, showsActions: showsActions
        ) {} actions: {
            Button("Approve") {}
        }
    }

    private func askRow(isSelected: Bool, context: String = "acme-api · 12 min") -> some View {
        askRow(isSelected: isSelected, showsActions: isSelected, context: context)
    }

    func testAskRowDrawsItsTextsAsTheStackDoes() throws {
        let row = try askRow(isSelected: false).inspect()
        XCTAssertNoThrow(try row.find(text: "Create target"))
        XCTAssertNoThrow(try row.find(text: "agent · 12 min"))
        XCTAssertNoThrow(try row.find(text: "#145 Approve or reject · acme-api · 12 min"))
        XCTAssertEqual(try row.find(ViewType.Image.self).accessibilityLabel().string(), "Approval")
    }

    func testAskRowWithNoContextEndsAtTheNextStep() throws {
        let row = try askRow(isSelected: false, context: "").inspect()
        XCTAssertNoThrow(try row.find(text: "#145 Approve or reject"))
    }

    func testAskRowHidesItsActionsOnAnUnselectedInboxRow() throws {
        XCTAssertThrowsError(try askRow(isSelected: false).inspect().find(button: "Approve"))
        XCTAssertNoThrow(try askRow(isSelected: true).inspect().find(button: "Approve"))
    }

    /// The Workbench shows a Quick ask's buttons on every row.
    func testAskRowShowsItsActionsWhenTheCallerSaysSo() throws {
        XCTAssertNoThrow(try askRow(isSelected: false, showsActions: true).inspect().find(button: "Approve"))
        XCTAssertThrowsError(try askRow(isSelected: true, showsActions: false).inspect().find(button: "Approve"))
    }

    func testAskRowOpensOnClick() throws {
        var opened = false
        let row = PanelAskRow(
            symbol: "bubble.left", symbolTint: .blue, title: "Colleague A", meta: "", nextStep: "Reply",
            nextStepTint: .blue, context: "", isSelected: false, showsActions: false
        ) {
            opened = true
        } actions: {
            EmptyView()
        }
        try row.inspect().find(ViewType.Button.self).tap()
        XCTAssertTrue(opened)
    }

    func testSessionRowDrawsTitleStatusDetailAndTrailing() throws {
        let row = try PanelSessionRow(
            dot: .filled(.blue), title: "Morning brief", status: "Daily brief", statusSymbol: "sun.max",
            statusTint: .blue, detail: "3 meetings · 2 urgent", isSelected: true
        ) {
            Button("▸ 30 days") {}
        }.inspect()
        XCTAssertNoThrow(try row.find(text: "Morning brief"))
        XCTAssertNoThrow(try row.find(text: "Daily brief"))
        XCTAssertNoThrow(try row.find(text: "3 meetings · 2 urgent"))
        XCTAssertNoThrow(try row.find(button: "▸ 30 days"))
    }

    /// A row with no details keeps its trailing slot beside the title.
    func testSessionRowWithNoDetailsKeepsItsTrailingSlot() throws {
        let row = try PanelSessionRow(
            dot: .hollow, title: "Idea finder", status: nil, statusSymbol: nil, statusTint: .secondary,
            detail: nil, isSelected: false
        ) {
            Text("3")
        }.inspect()
        XCTAssertNoThrow(try row.find(text: "Idea finder"))
        XCTAssertNoThrow(try row.find(text: "3"))
        XCTAssertThrowsError(try row.find(PanelSessionDetails.self))
    }

    func testFoldButtonDrawsTitleAndCountAndToggles() throws {
        var toggled = false
        let fold = PanelFoldButton(title: "Earlier", count: 9, isFolded: true) { toggled = true }
        XCTAssertNoThrow(try fold.inspect().find(text: "Earlier"))
        try fold.inspect().find(button: "▸ 9").tap()
        XCTAssertTrue(toggled)
    }

    func testFoldLabelNamesItsUnitAndOpensDownWhenUnfolded() {
        XCTAssertEqual(PanelFoldButton.label(count: 3, unit: "more threads", isFolded: true), "▸ 3 more threads")
        XCTAssertEqual(PanelFoldButton.label(count: 9, unit: nil, isFolded: false), "▾ 9")
    }

    /// The Workbench's "▸ N closed" comes from the fold unchanged.
    func testFoldDrawsTheClosedAsksEntryLabel() throws {
        XCTAssertEqual(
            PanelFoldButton.label(count: 81, unit: ClosedAskListCopy.entryUnit, isFolded: true),
            ClosedAskListCopy.entryLabel(81)
        )
        let fold = PanelFoldButton(title: "", count: 81, unit: ClosedAskListCopy.entryUnit, isFolded: true) {}
        XCTAssertNoThrow(try fold.inspect().find(button: "▸ 81 closed"))
    }
}
