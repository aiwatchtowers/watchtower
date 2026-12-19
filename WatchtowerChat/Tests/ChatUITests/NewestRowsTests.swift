import XCTest
@testable import ChatUI

@MainActor
final class NewestRowsTests: XCTestCase {
    private func ids(_ range: ClosedRange<Int>) -> [String] { range.map { "m\($0)" } }

    func testAFeedOpensWithOnlyItsNewestRowOutside() {
        XCTAssertEqual(NewestRows().count(of: ids(1...400)) { _ in true }, 1)
        XCTAssertEqual(NewestRows().count(of: []) { _ in true }, 0)
    }

    func testRowsOnScreenStayOutsideAndGoOnceOffScreen() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...6)) { _ in true }, 2)
        XCTAssertEqual(rows.count(of: ids(1...7)) { $0 != "m5" }, 2, "m5 went off screen")
    }

    func testARowBetweenRowsOnScreenStays() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        _ = rows.count(of: ids(1...6)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...7)) { $0 == "m5" }, 3, "the rows outside are the newest ones, with no gap")
    }

    func testTheChoiceHoldsUntilANewRowArrives() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        _ = rows.count(of: ids(1...6)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...6)) { _ in false }, 2, "a growing reply moves no row")
        XCTAssertEqual(rows.count(of: ids(-40...6)) { _ in false }, 2, "nor does a page of older rows")
    }

    func testALongCatchUpAndAnotherChatStartAgain() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...5 + NewestRows.most)) { _ in true }, 1)
        XCTAssertEqual(rows.count(of: ["x1", "x2"]) { _ in true }, 1)
    }
}
