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

    /// `at`: seconds after the opening.
    private func input(_ rows: [Row], hasEarlier: Bool = false, focus: Int64? = nil, at: TimeInterval = 0) -> ChatPlaceRestore.Input {
        ChatPlaceRestore.Input(rows: rows, hasEarlier: hasEarlier, focus: focus, now: openedAt.addingTimeInterval(at))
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

    /// The feed has shown nothing yet, so it may still open at the place; but a place that is not in the first rows
    /// would move them under the owner's typing later.
    func testALetterBeforeTheFirstRowsAllowsOnlyAPlaceAmongThem() {
        var among = restore(record())
        XCTAssertEqual(among.step(input([])), .wait)
        among.reader(.typed)
        XCTAssertEqual(among.step(input(rows(1...5))), place)
        XCTAssertEqual(among.hold, .none)

        var further = restore(record())
        XCTAssertEqual(further.step(input([])), .wait)
        further.reader(.typed)
        XCTAssertEqual(further.step(input(rows(4...5), hasEarlier: true)), .end, "no page is asked for")
        XCTAssertEqual(further.hold, .unfinished, "the record stays")
        XCTAssertEqual(further.step(input(rows(1...5), at: 1)), .stay)
    }

    /// The row the feed was on its way to went after a letter: a page would move what is shown instead.
    func testALetterThenTheRowGoneLoadsNoPage() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(1...5), hasEarlier: true)), place)
        restore.reader(.typed)
        XCTAssertEqual(restore.rowWent(input(rows(4...5), hasEarlier: true)), .end)
        XCTAssertEqual(restore.hold, .unfinished)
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

    // MARK: - A fresh feed without the place

    /// The iPhone's kept copy opened, and the tower's feed replaced it with rows that no longer reach back to message 3.
    private func replaced(
        atEnd: Bool = true,
        at: TimeInterval = 1,
        act: ChatPlaceRestore.ReaderAct? = nil,
        with rows: [Row]? = nil,
        hasEarlier: Bool = true
    ) -> (restore: ChatPlaceRestore, step: Step) {
        var restore = restore(record(atEnd: atEnd))
        _ = restore.step(input(self.rows(1...5), hasEarlier: true))
        act.map { restore.reader($0) }
        let step = restore.step(input(rows ?? self.rows(100...160), hasEarlier: hasEarlier, at: at))
        return (restore, step)
    }

    func testAFreshFeedWithoutThePlaceLoadsBackToIt() {
        for atEnd in [true, false] {
            var (restore, step) = replaced(atEnd: atEnd)
            XCTAssertEqual(step, .loadEarlier)
            XCTAssertEqual(restore.hold, .unfinished, "no capture at the end replaces the record")
            restore.paged(.loaded)
            XCTAssertEqual(restore.step(input(rows(1...160), at: 2)), place)
            XCTAssertEqual(restore.hold, .none)
        }
    }

    /// The 3 s count from the opening, not from the fresh feed (C6).
    func testAFreshFeedAfterThreeSecondsMovesNothingAndKeepsTheRecord() {
        var (restore, step) = replaced(at: 3.1)
        XCTAssertEqual(step, .stay)
        XCTAssertEqual(restore.hold, .unfinished)
        XCTAssertEqual(restore.step(input(rows(1...161), at: 4)), .stay)
    }

    func testAFreshFeedWithoutThePlaceNeverMovesAReaderWhoActed() {
        for act in [ChatPlaceRestore.ReaderAct.scrolled, .sent, .jumped, .typed] {
            let (restore, step) = replaced(act: act)
            XCTAssertEqual(step, .stay, "\(act)")
            XCTAssertEqual(restore.hold, act == .typed ? .unfinished : .none, "\(act)")
        }
    }

    /// Deleted, or on the branch the reader has just left: today's behaviour.
    func testAFreshFeedWhosePagesCannotBringThePlaceIsFollowed() {
        for (why, rows, hasEarlier) in [("nothing earlier", rows(100...160), false), ("300 loaded", rows(100...399), true),
                                        ("reaches back past it", rows(1...2) + rows(100...160), true)] {
            let (restore, step) = replaced(with: rows, hasEarlier: hasEarlier)
            XCTAssertEqual(step, .stay, why)
            XCTAssertEqual(restore.hold, .none, why)
        }
    }

    // MARK: - Earlier pages

    /// The place, message 3, is a page back from the 60 loaded.
    private func loading() -> ChatPlaceRestore {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(100...160), hasEarlier: true)), .loadEarlier)
        return restore
    }

    func testAnUnloadedPlaceIsLoadedOnePageAtATime() {
        var restore = loading()
        XCTAssertEqual(restore.hold, .unfinished)
        XCTAssertEqual(restore.step(input(rows(100...160), hasEarlier: true)), .wait, "the page is on its way")
        XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true)), .wait, "its rows came before its answer")
        restore.paged(.loaded)
        XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true, at: 1)), .loadEarlier)
        restore.paged(.loaded)
        XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true, at: 1)), .wait, "the answer came before its rows")
        XCTAssertEqual(restore.step(input(rows(1...160), at: 2)), place)
        XCTAssertEqual(restore.hold, .none)
        XCTAssertEqual(restore.step(input(rows(1...160) + [row(161, at: 3)])), .stay, "a live row after it")
    }

    func testLoadingStopsAtThreeHundredWithNothingEarlierOrPastTheItem() {
        let stops: [(String, ChatPlaceRestore.Input)] = [
            ("300 loaded", input(rows(4...303), hasEarlier: true, at: 1)),
            ("nothing earlier", input(rows(40...160), at: 1)),
            ("the first id is older than the item", input(rows(1...2) + rows(40...160), hasEarlier: true, at: 1))
        ]
        for (why, stop) in stops {
            var restore = loading()
            restore.paged(.loaded)
            XCTAssertEqual(restore.step(stop), .stay, why)
            XCTAssertEqual(restore.hold, .none, "\(why): the next capture replaces the record")
            XCTAssertEqual(restore.step(input(rows(1...303), hasEarlier: true, at: 2)), .stay, "\(why): no page, no late jump")
        }
        var opening = restore(record())
        XCTAssertEqual(opening.step(input(rows(4...303), hasEarlier: true)), .end, "300 loaded at the opening")
        XCTAssertEqual(opening.hold, .none)
    }

    /// A session chat's ids are hashes: a smaller one loaded does not mean that the place is past.
    func testIdsWithoutOrderDoNotStopTheLoading() {
        var restore = restore(record())
        var input = input([row(2, at: -60), row(5, at: -60)], hasEarlier: true)
        input.hasOrderedIDs = false
        XCTAssertEqual(restore.step(input), .loadEarlier)
        restore.paged(.loaded)
        input.rows.insert(row(1, at: -60), at: 0)
        XCTAssertEqual(restore.step(input), .loadEarlier)
        restore.paged(.loaded)
        input.rows.insert(row(3, at: -60), at: 0)
        XCTAssertEqual(restore.step(input), place)
    }

    func testAPageThatFailsOrIsRefusedOfflineKeepsTheRecord() {
        for outcome in [ChatEarlierOutcome.failed, .offline, .replaced, .nothing] {
            var restore = loading()
            restore.paged(outcome)
            XCTAssertEqual(restore.hold, .unfinished, "\(outcome)")
            XCTAssertEqual(restore.step(input(rows(1...160), at: 1)), .stay, "\(outcome): no late jump")
            XCTAssertEqual(restore.hold, .unfinished, "\(outcome)")
        }
    }

    func testThePlaceIsGoneToWithinThreeSecondsOfTheOpening() {
        var inTime = loading()
        inTime.paged(.loaded)
        XCTAssertEqual(inTime.step(input(rows(1...160), at: 2.9)), place)
        var late = loading()
        late.paged(.loaded)
        XCTAssertEqual(late.step(input(rows(1...160), at: 3.1)), .stay)
        XCTAssertEqual(late.hold, .unfinished)
        var stillPaging = loading()
        stillPaging.paged(.loaded)
        XCTAssertEqual(stillPaging.step(input(rows(40...160), hasEarlier: true, at: 3.1)), .loadEarlier, "for the next opening")
        XCTAssertEqual(stillPaging.hold, .unfinished)
        XCTAssertEqual(stillPaging.step(input(rows(1...160), at: 4)), .stay)
    }

    /// The page asked for in time answered after the 3 s, with the place still further back.
    private func loadingLate() -> ChatPlaceRestore {
        var restore = loading()
        restore.paged(.loaded)
        XCTAssertEqual(restore.step(input(rows(90...160), hasEarlier: true, at: 3.1)), .loadEarlier)
        XCTAssertEqual(restore.hold, .unfinished)
        return restore
    }

    func testAfterThreeSecondsThePagesGoOnUpToThePlace() {
        var restore = loadingLate()
        XCTAssertEqual(restore.step(input(rows(90...160), hasEarlier: true, at: 4)), .wait, "one page at a time")
        restore.paged(.loaded)
        XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true, at: 5)), .loadEarlier)
        restore.paged(.loaded)
        XCTAssertEqual(restore.step(input(rows(2...160), hasEarlier: true, at: 6)), .stay, "the place is loaded: no jump, no page")
        XCTAssertEqual(restore.hold, .unfinished, "the record stays")
        XCTAssertEqual(restore.step(input(rows(1...160) + [row(161, at: -1)], hasEarlier: true, at: 7)), .stay, "nor for a missed row")
    }

    func testAfterThreeSecondsAPlaceThatIsNotThereGivesItsRecordUp() {
        for (why, stop) in [
            ("300 loaded", input(rows(4...303), hasEarlier: true, at: 5)),
            ("nothing earlier", input(rows(40...160), at: 5)),
            ("the first id is older than the item", input(rows(1...2) + rows(40...160), hasEarlier: true, at: 5))
        ] {
            var restore = loadingLate()
            restore.paged(.loaded)
            XCTAssertEqual(restore.step(stop), .stay, why)
            XCTAssertEqual(restore.hold, .none, "\(why): the next capture replaces the record")
            XCTAssertEqual(restore.step(input(rows(1...160), hasEarlier: true, at: 6)), .stay, why)
        }
    }

    func testAfterThreeSecondsTheReaderOrAPageThatFailsEndsTheLoading() {
        for act in [ChatPlaceRestore.ReaderAct.scrolled, .sent, .typed, .jumped] {
            var restore = loadingLate()
            restore.reader(act)
            restore.paged(.loaded)
            XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true, at: 5)), .stay, "\(act)")
            XCTAssertEqual(restore.hold, act == .typed ? .unfinished : .none, "\(act)")
        }
        for outcome in [ChatEarlierOutcome.failed, .offline, .replaced, .nothing] {
            var restore = loadingLate()
            restore.paged(outcome)
            XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true, at: 5)), .stay, "\(outcome)")
            XCTAssertEqual(restore.hold, .unfinished, "\(outcome)")
        }
    }

    func testAfterThreeSecondsNoPageIsAskedForARecordGivenUp() {
        var restore = loadingLate()
        restore.paged(.loaded)
        var givenUp = input(rows(40...160), hasEarlier: true, at: 16)
        givenUp.isRecordKept = false
        XCTAssertEqual(restore.step(givenUp), .stay)
        XCTAssertEqual(restore.step(input(rows(40...160), hasEarlier: true, at: 17)), .stay, "for good")
    }

    /// The clock was set back: the reader reads the end all the same.
    func testAPlaceThatIsLateStaysLate() {
        var restore = loadingLate()
        restore.paged(.loaded)
        XCTAssertEqual(restore.step(input(rows(1...160), at: 1)), .stay)
        XCTAssertEqual(restore.hold, .unfinished)
    }

    func testTheReadersActEndsTheLoading() {
        for act in [ChatPlaceRestore.ReaderAct.scrolled, .sent, .typed, .jumped] {
            var restore = loading()
            restore.reader(act)
            restore.paged(.loaded)
            XCTAssertEqual(restore.step(input(rows(1...160), at: 1)), .stay, "\(act): a late page moves nothing")
            XCTAssertEqual(restore.hold, act == .typed ? .unfinished : .none, "\(act)")
            XCTAssertFalse(restore.abandonsFocus, "\(act)")
        }
    }

    func testAPlaceBeyondTheNewestThreeHundredIsNotGoneTo() {
        var atTheLimit = loading()
        atTheLimit.paged(.loaded)
        XCTAssertEqual(atTheLimit.step(input(rows(3...302), hasEarlier: true, at: 1)), place, "the 300th")
        // A live message came while the last page was on its way.
        var beyond = loading()
        beyond.paged(.loaded)
        XCTAssertEqual(beyond.step(input(rows(3...302) + [row(303, at: 1)], hasEarlier: true, at: 1)), .stay, "the 301st")
        XCTAssertEqual(beyond.hold, .none, "the next capture replaces the record")
        var opening = restore(record())
        XCTAssertEqual(opening.step(input(rows(3...303))), place, "loaded already: nothing is paged for it")
    }

    func testRowsThatComeAfterThreeSecondsAskForNoPage() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input([])), .wait)
        XCTAssertEqual(restore.step(input(rows(100...160), hasEarlier: true, at: 3.1)), .end)
        XCTAssertEqual(restore.hold, .unfinished, "the record stays")
        XCTAssertEqual(restore.step(input(rows(1...160), at: 4)), .stay)
        var loaded = self.restore(record())
        XCTAssertEqual(loaded.step(input(rows(1...5), at: 60)), place, "a loaded place has no limit")
    }

    func testAFocusKeepsTheRestoreFromPaging() {
        var restore = restore(record())
        XCTAssertEqual(restore.step(input(rows(100...160), hasEarlier: true, focus: 50)), .wait, "the model pages for a hit")
    }
}
