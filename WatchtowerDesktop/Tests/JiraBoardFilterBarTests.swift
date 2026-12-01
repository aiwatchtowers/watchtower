import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore

/// The board lists' filter bar (Connections → Jira → Boards and the add-site
/// board choice): the no-match copy, the site menu shown only with more than
/// one site, and the site name on a row only under All sites.
final class JiraBoardFilterBarTests: XCTestCase {

    func testNoMatchCopy() {
        XCTAssertEqual(JiraBoardNoMatchRow.message(for: "zzz"), "No boards match \"zzz\".")
        // The copy names what is matched: the trimmed query.
        XCTAssertEqual(JiraBoardNoMatchRow.message(for: "  zzz "), "No boards match \"zzz\".")
        // Only All / Selected or the site hid every board: no empty quotes.
        XCTAssertEqual(JiraBoardNoMatchRow.message(for: " "), "No boards match these filters.")
    }

    func testSiteMenuHiddenWithOneSite() {
        XCTAssertFalse(JiraBoardFilterBar.showsSiteMenu(siteCount: 0))
        XCTAssertFalse(JiraBoardFilterBar.showsSiteMenu(siteCount: 1))
        XCTAssertTrue(JiraBoardFilterBar.showsSiteMenu(siteCount: 2))
    }

    func testBoardsViewShowsSiteNameOnlyForAllSites() {
        XCTAssertTrue(JiraBoardsSettingsView.showsSiteColumn(filter: JiraBoardFilter(), siteCount: 2))
        XCTAssertFalse(JiraBoardsSettingsView.showsSiteColumn(filter: JiraBoardFilter(accountID: 2), siteCount: 2))
        XCTAssertFalse(JiraBoardsSettingsView.showsSiteColumn(filter: JiraBoardFilter(), siteCount: 1))
    }
}
