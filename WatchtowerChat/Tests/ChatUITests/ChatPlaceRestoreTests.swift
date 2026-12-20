import XCTest
@testable import ChatUI

@MainActor
final class ChatPlaceRestoreTests: XCTestCase {
    private typealias Row = ChatPlaceRestore.Row
    private typealias Step = ChatPlaceRestore.Step

    private let openedAt = Date(timeIntervalSince1970: 1_000)
    private let place = Step.place(item: "m3", hidden: 40)

    /// Rows written a minute before the opening.
    private func rows(_ ids: ClosedRange<Int64>) -> [Row] { ids.map { row($0, at: -60) } }

    /// A row written `seconds` after the opening; nil: its time is not known.
    private func row(_ id: Int64, at seconds: TimeInterval?) -> Row {
        Row(name: "m\(id)", id: id, writtenAt: seconds.map(openedAt.addingTimeInterval))
    }

    private func input(_ rows: [Row], hasEarlier: Bool = false, focus: Int64? = nil) -> ChatPlaceRestore.Input {
        ChatPlaceRestore.Input(rows: rows, hasEarlier: hasEarlier, focus: focus)
    }

    /// The reader left with 40 points of message 3 above the view, and message 5 the newest.
    private func record(atEnd: Bool = false) -> ChatReadingPlaceRecord {
        ChatReadingPlaceRecord(item: "m3", hidden: 40, newest: "m5", atEnd: atEnd, savedAt: .distantPast)
    }

    private func restore(_ record: ChatReadingPlaceRecord?) -> ChatPlaceRestore {
        ChatPlaceRestore(record: record, openedAt: openedAt)
    }

    // MARK: - The opening

    func testAChatWithNoRecordOpensAtTheEnd() {
        var restore = restore(nil)
        XCTAssertEqual(restore.step(input(rows(1...5))), .end)
        XCTAssertEqual(restore.hold, .none)
        XCTAssertEqual(restore.step(input(rows(1...6))), .stay, "no place to go back to")
    }

    func testAnUnchangedChatLeftAtTheEndOpensAtTheEnd() {
        var restore = restore(record(atEnd: true))
        XCTAssertEqual(restore.step(input(rows(1...5))), .end)
    }

    func testAChatLeftAtTheEndOpensAtThePlaceWhenSomethingCameMeanwhile() {
        var restore = restore(record(atEnd: true))
        XCTAssertEqual(restore.step(input(rows(1...7))), place)
        var live = self.restore(record(atEnd: true))
        XCTAssertEqual(live.step(input(rows(1...5) + [row(6, at: 1)])), .end, "written after the opening")
    }

    func testALoadedPlaceIsShown() {
        var restore = restore(record())
        XCTAssertEqual(restore.hold, .restoring, "nothing is captured before the first step")
        XCTAssertEqual(restore.step(input(rows(1...5))), place)
        XCTAssertEqual(restore.hold, .none)
    }

    func testAPlaceThatIsGoneOpensAtTheEnd() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(4...5))), .end)
        XCTAssertEqual(restore.hold, .none, "the next capture replaces the record")
    }

    func testAPlaceThatIsNotLoadedIsAskedForAndKept() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(4...5), hasEarlier: true)), .loadEarlier)
        XCTAssertEqual(restore.hold, .unfinished)
    }

    func testAnEmptyFeedWaitsForItsRows() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input([])), .wait)
        XCTAssertEqual(restore.hold, .restoring)
        XCTAssertEqual(restore.step(input(rows(1...5))), place)
    }

    // MARK: - Missed rows

    func testAMissedRowThatComesLateGoesBelowThePlace() {
        for atEnd in [true, false] {
            var restore = restore(record(atEnd: atEnd))
            _ = restore.step(input(rows(1...5)))
            XCTAssertEqual(restore.step(input(rows(1...5))), .stay, "the same rows")
            XCTAssertEqual(restore.step(input(rows(1...5) + [row(6, at: 1)])), .stay, "a live row")
            XCTAssertEqual(restore.step(input(rows(1...5) + [row(7, at: -1), row(6, at: 1)])), place, "a missed one before it")
            XCTAssertEqual(restore.step(input(rows(1...5) + [row(7, at: -1), row(6, at: 1)])), .stay, "once")
        }
    }

    func testAnEarlierPageIsNotMissed() {
        var restore = restore(record())
        _ = restore.step(input(rows(3...5)))
        XCTAssertEqual(restore.step(input(rows(1...5))), .stay)
    }

    func testARowWithNoTimeIsMissedInTheFirstChangeOnly() {
        var restore = restore(record(atEnd: true))
        _ = restore.step(input(rows(1...5)))
        XCTAssertEqual(restore.step(input(rows(1...5) + [row(6, at: nil)])), place)
        XCTAssertEqual(restore.step(input(rows(1...5) + [row(6, at: nil), row(7, at: nil)])), .stay)
    }

    func testTheReadersFirstActEndsIt() {
        for act in [ChatPlaceRestore.ReaderAct.scrolled, .sent, .jumped] {
            var restore = restore(record(atEnd: true))
            _ = restore.step(input(rows(1...5)))
            restore.reader(act)
            XCTAssertEqual(restore.step(input(rows(1...7))), .stay, "\(act)")
            XCTAssertEqual(restore.hold, .none, "\(act)")
            XCTAssertFalse(restore.abandonsFocus, "\(act)")
        }
    }

    /// A letter leaves the text where it is, so the reader still reads at the place.
    func testTypingDoesNotEndIt() {
        var restore = restore(record(atEnd: true))
        _ = restore.step(input(rows(1...5)))
        restore.reader(.typed)
        XCTAssertEqual(restore.step(input(rows(1...7))), place)
    }

    // MARK: - A search hit

    func testAFocusWinsOnce() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(1...5), focus: 2)), .focus(2))
        XCTAssertEqual(restore.hold, .none)
        XCTAssertEqual(restore.step(input(rows(1...7))), .stay, "the place does not come back for it")
        XCTAssertFalse(restore.abandonsFocus)
    }

    func testAFocusWaitsForItsRow() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(4...5), hasEarlier: true, focus: 2)), .wait)
        XCTAssertEqual(restore.hold, .restoring)
        XCTAssertEqual(restore.step(input(rows(1...5), focus: 2)), .focus(2))
    }

    func testAFocusTheReaderLeftIsGivenUp() {
        for act in [ChatPlaceRestore.ReaderAct.scrolled, .sent, .typed, .jumped] {
            var restore = restore(record())
            _ = restore.step(input(rows(4...5), focus: 2))
            restore.reader(act)
            XCTAssertTrue(restore.abandonsFocus, "\(act)")
            XCTAssertEqual(restore.hold, .unfinished, "\(act)")
            XCTAssertEqual(restore.step(input(rows(1...7), focus: 2)), .stay, "\(act): a late page moves nothing")
        }
    }

    func testAFocusTheHostGaveUpLeavesTheFeedThere() {
        var restore = restore(record())
        _ = restore.step(input(rows(4...5), focus: 2))
        XCTAssertEqual(restore.step(input(rows(1...5))), .stay)
        XCTAssertEqual(restore.hold, .unfinished)
        XCTAssertFalse(restore.abandonsFocus, "the host knows")
        restore.reader(.scrolled)
        XCTAssertEqual(restore.hold, .none, "the place is the reader's again")
    }
}
