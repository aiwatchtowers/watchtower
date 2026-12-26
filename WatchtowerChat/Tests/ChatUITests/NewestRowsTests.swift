import XCTest
@testable import ChatUI

private extension NewestRows {
    func count(of ids: [String], isNear: (String) -> Bool) -> Int { count(of: ids) { isNear($0) ? 0 : 1.5 } }
}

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

    func testRowsThatCameOneByOneStayWhileOnScreen() {
        let rows = NewestRows()
        for last in 5...40 { _ = rows.count(of: ids(1...last)) { _ in true } }
        XCTAssertEqual(rows.count(of: ids(1...40)) { _ in true }, 36)
    }

    func testARowBeingReadStaysHoweverFarTheNewestOneIs() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        _ = rows.count(of: ids(1...6)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...6)) { $0 == "m5" ? 0 : 3 }, 2)
        XCTAssertEqual(rows.count(of: ids(1...6)) { $0 == "m5" ? NewestRows.kept + 0.1 : 3 }, 0)
    }

    func testAReplyBeingReadStaysWhenTheRowBeforeItIsOffScreen() {
        let rows = NewestRows()
        for last in 5...7 { _ = rows.count(of: ids(1...last)) { _ in true } }
        let away: [String: CGFloat] = ["m5": NewestRows.kept + 0.1, "m6": 0, "m7": 3]
        XCTAssertEqual(rows.count(of: ids(1...7)) { away[$0] }, 3)
    }

    func testTheNewestRowReplacedIsNotAnotherChat() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        _ = rows.count(of: ids(1...6)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...5) + ["m7"]) { _ in true }, 2, "m5 stays outside")
        _ = rows.count(of: ids(1...5) + ["m7"]) { _ in 3 }
        XCTAssertEqual(rows.count(of: ids(1...5) + ["m8"]) { _ in nil }, 0, "far, and still the same chat")
    }

    /// The oldest row outside goes away with an update: the next one is on screen and stays.
    func testTheRowsAfterOneThatWentStayOutside() {
        let rows = NewestRows()
        for last in 5...7 { _ = rows.count(of: ids(1...last)) { _ in true } }
        XCTAssertEqual(rows.count(of: ids(1...4) + ["m6", "m7", "m8"]) { _ in true }, 3)
    }

    /// Another branch of the chat takes the place of the newest row: its rows are a page at once too.
    func testALongCatchUpInPlaceOfTheNewestRowLeavesOneOutside() {
        let rows = NewestRows()
        for last in 5...6 { _ = rows.count(of: ids(1...last)) { _ in true } }
        XCTAssertEqual(rows.count(of: ids(1...5) + ids(10...10 + NewestRows.most)) { _ in true }, 1)
    }

    func testALongCatchUpAndAnotherChatStartAgain() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in true }
        XCTAssertEqual(rows.count(of: ids(1...5 + NewestRows.most)) { _ in true }, 1)
        XCTAssertEqual(rows.count(of: ["x1", "x2"]) { _ in true }, 1)
    }

    func testFarFromTheReaderNoRowStandsOutside() {
        let rows = NewestRows()
        XCTAssertEqual(rows.count(of: ids(1...5)) { _ in nil }, 1)
        XCTAssertEqual(rows.count(of: ids(1...5)) { _ in 2.1 }, 0)
        XCTAssertEqual(rows.count(of: ids(1...6)) { _ in nil }, 0, "not laid out: still far")
        XCTAssertEqual(rows.count(of: ids(1...6)) { _ in 0.5 }, 0, "near, but not in view yet")
        XCTAssertEqual(rows.count(of: ids(1...6)) { _ in 0 }, 1)
    }

    func testAnotherChatStartsWithItsNewestRowOutside() {
        let rows = NewestRows()
        _ = rows.count(of: ids(1...5)) { _ in nil }
        _ = rows.count(of: ids(1...5)) { _ in 2.1 }
        XCTAssertEqual(rows.count(of: ["x1", "x2"]) { _ in nil }, 1)
        XCTAssertEqual(rows.count(of: []) { _ in nil }, 0)
    }
}
