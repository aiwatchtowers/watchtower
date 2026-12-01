import GRDB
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

    // MARK: - JiraBoardList (the Boards page's pin moments)

    private func site(_ id: Int) -> JiraAccount {
        JiraAccount(row: ["id": id, "site_name": "site\(id)", "enabled": true])
    }

    func testListRefreshAfterToggleKeepsOrder() {
        // The first load pins A; the owner ticks C; its sync finishes and the
        // page refreshes from the database: C stays where it was.
        var list = JiraBoardList()
        list.refresh(boards: [board(1, 1, "A", selected: true), board(1, 2, "B"), board(1, 3, "C")], sites: [site(1)])
        XCTAssertEqual(names(list.shown), ["A", "B", "C"])
        list.boards[2].isSelected = true // the optimistic toggle
        list.refresh(boards: [board(1, 1, "A", selected: true), board(1, 2, "B"), board(1, 3, "C", selected: true)],
                     sites: [site(1)])
        XCTAssertEqual(names(list.shown), ["A", "B", "C"])
        // Under Selected an unticked pinned board stays too.
        list.filter.selectedOnly = true
        list.refresh(boards: [board(1, 1, "A"), board(1, 2, "B"), board(1, 3, "C", selected: true)], sites: [site(1)])
        XCTAssertEqual(names(list.shown), ["A"])
        // Appear or a filter change re-pins.
        list.repin()
        XCTAssertEqual(names(list.shown), ["C"])
    }

    func testListAppearReadPinsFreshSelection() {
        // Ticked on the page earlier: A. Meanwhile the CLI swapped it for C.
        var list = JiraBoardList()
        list.refresh(boards: [board(1, 1, "A", selected: true), board(1, 2, "B"), board(1, 3, "C")], sites: [site(1)])
        list.filter.selectedOnly = true
        let fresh = [board(1, 1, "A"), board(1, 2, "B"), board(1, 3, "C", selected: true)]
        // A background refresh keeps the old snapshot…
        list.refresh(boards: fresh, sites: [site(1)])
        XCTAssertEqual(names(list.shown), ["A"])
        // …the read made on appear pins from what it read.
        list.refresh(boards: fresh, sites: [site(1)], repin: true)
        XCTAssertEqual(names(list.shown), ["C"])
    }

    func testListSitesFromAccountsDropAMissingSiteFilter() {
        // The Connections accounts list re-read without site 2 (removed by
        // another process): no board observation fired, the filter resets.
        var list = JiraBoardList()
        list.refresh(boards: [board(1, 1, "A"), board(2, 1, "B")], sites: [site(1), site(2)])
        list.filter.accountID = 2
        list.updateSites([site(1)])
        XCTAssertNil(list.filter.accountID)
        XCTAssertEqual(list.sites.map(\.id), [1])
        XCTAssertEqual(names(list.shown), ["A", "B"])
    }

    func testListDropsAMissingSiteFilter() {
        var list = JiraBoardList()
        list.refresh(boards: [board(1, 1, "A"), board(2, 1, "B")], sites: [site(1), site(2)])
        list.filter.accountID = 2
        XCTAssertEqual(names(list.shown), ["B"])
        list.refresh(boards: [board(1, 1, "A"), board(2, 1, "B")], sites: [site(1)])
        XCTAssertNil(list.filter.accountID)
        XCTAssertEqual(names(list.shown), ["A", "B"])
    }

    func testSiteLookup() {
        let sites = [site(1), site(2)]
        XCTAssertEqual(sites.site(id: 2)?.id, 2)
        XCTAssertNil(sites.site(id: 3))
    }

    func testEmptyQueryReturnsAll() {
        let boards = [board(1, 1, "B"), board(1, 2, "A")]
        XCTAssertEqual(names(JiraBoardFilter(query: "   ").apply(boards, pinned: [])), ["A", "B"])
    }
}
