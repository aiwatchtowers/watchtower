import XCTest
@testable import WatchtowerCore

final class JiraBoardFilterTests: XCTestCase {

    private func board(_ accountID: Int64, _ id: Int, _ name: String, key: String = "PROJ", selected: Bool = false) -> JiraBoard {
        JiraBoard(
            accountID: accountID, id: id, name: name, projectKey: key, boardType: "scrum",
            isSelected: selected, issueCount: 0, syncedAt: "", rawColumnsJSON: "", rawConfigJSON: "",
            llmProfileJSON: "", workflowSummary: "", userOverridesJSON: "", configHash: "", profileGeneratedAt: ""
        )
    }

    private func names(_ boards: [JiraBoard]) -> [String] { boards.map(\.name) }

    func testMatchesNameAndKeyCaseInsensitive() {
        let boards = [board(1, 1, "ACME Platform", key: "XYZ"), board(1, 2, "Mobile", key: "PLAT"), board(1, 3, "Other", key: "OTH")]
        let out = JiraBoardFilter(query: "plat").apply(boards, pinned: [])
        XCTAssertEqual(names(out), ["ACME Platform", "Mobile"])
    }

    func testTrimsQuery() {
        let boards = [board(1, 1, "ACME Platform"), board(1, 2, "Other", key: "OTH")]
        let out = JiraBoardFilter(query: "  plat ").apply(boards, pinned: [])
        XCTAssertEqual(names(out), ["ACME Platform"])
    }

    func testSelectedOnly() {
        let boards = [board(1, 1, "A"), board(1, 2, "B"), board(1, 3, "C")]
        let out = JiraBoardFilter(selectedOnly: true).apply(boards, pinned: [boards[1].rowID])
        XCTAssertEqual(names(out), ["B"])
    }

    func testSiteFilter() {
        let boards = [board(1, 1, "A"), board(2, 1, "B")]
        let out = JiraBoardFilter(accountID: 2).apply(boards, pinned: [])
        XCTAssertEqual(names(out), ["B"])
    }

    func testSelectedFirstThenName() {
        let boards = [board(1, 1, "beta"), board(1, 2, "Alpha"), board(1, 3, "gamma"), board(1, 4, "Delta")]
        let out = JiraBoardFilter().apply(boards, pinned: [boards[2].rowID, boards[0].rowID])
        XCTAssertEqual(names(out), ["beta", "gamma", "Alpha", "Delta"])
    }

    func testOrderUsesPinnedSnapshotNotLiveSelection() {
        // "C" is ticked after the snapshot was taken (isSelected true, not pinned).
        let boards = [board(1, 1, "A", selected: true), board(1, 2, "B"), board(1, 3, "C", selected: true)]
        let pinned: Set<String> = [boards[0].rowID]
        let filter = JiraBoardFilter(selectedOnly: true)
        XCTAssertEqual(names(filter.apply(boards, pinned: pinned)), ["A"])
        XCTAssertEqual(names(JiraBoardFilter().apply(boards, pinned: pinned)), ["A", "B", "C"])
        // Unticking a pinned board keeps it visible under Selected.
        var unticked = boards
        unticked[0].isSelected = false
        XCTAssertEqual(names(filter.apply(unticked, pinned: pinned)), ["A"])
    }

    func testEmptyQueryReturnsAll() {
        let boards = [board(1, 1, "B"), board(1, 2, "A")]
        XCTAssertEqual(names(JiraBoardFilter(query: "   ").apply(boards, pinned: [])), ["A", "B"])
    }
}
