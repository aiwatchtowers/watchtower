import WatchtowerInterface
import XCTest

/// When "What else happened" is open, for both apps.
final class ShortBriefRestTests: XCTestCase {
    private let closed = ShortBrief(lines: [], waiting: 0, sentence: .nothingUrgent, restOpen: false)
    private let open = ShortBrief(lines: [], waiting: 0, sentence: .unknown(""), restOpen: true)
    /// Neither a line nor a sentence, and `restOpen` false.
    private let empty = ShortBrief(lines: [], waiting: 0, sentence: .unknown(""), restOpen: false)

    func testItStartsAsGoSays() {
        XCTAssertFalse(ShortBriefRest().isOpen(closed))
        XCTAssertTrue(ShortBriefRest().isOpen(open))
    }

    func testANewFeedNeverClosesWhatIsBeingRead() {
        var rest = ShortBriefRest()
        rest.follow(open)
        rest.follow(closed)
        XCTAssertTrue(rest.isOpen(closed))
        rest.toggle(closed)
        XCTAssertFalse(rest.isOpen(closed))
    }

    func testAChangeToOpenOpensItAfterTheOwnerClosedIt() {
        var rest = ShortBriefRest()
        rest.follow(closed)
        rest.toggle(closed)
        rest.toggle(closed)
        XCTAssertFalse(rest.isOpen(closed))
        rest.follow(open)
        XCTAssertTrue(rest.isOpen(open))
    }

    func testOpenedAndClosedUnseenIsShownClosed() {
        var rest = ShortBriefRest()
        rest.takeIn(open)
        XCTAssertTrue(rest.isOpen(open), "shown now, it would be open")
        rest.takeIn(closed)
        rest.follow(closed)
        XCTAssertFalse(rest.isOpen(closed), "nobody was reading it")
    }

    func testAnUnseenChangeToOpenOpensItAfterTheOwnersClose() {
        var rest = ShortBriefRest()
        rest.takeIn(open)
        rest.follow(open)
        rest.toggle(open)
        rest.takeIn(open)
        XCTAssertFalse(rest.isOpen(open), "the same answer again")
        rest.takeIn(closed)
        rest.takeIn(open)
        XCTAssertTrue(rest.isOpen(open))
    }

    /// On screen the feed is taken in first, then followed.
    func testWhatIsShownStaysOpen() {
        var rest = ShortBriefRest()
        rest.takeIn(open)
        rest.follow(open)
        rest.takeIn(closed)
        XCTAssertTrue(rest.isOpen(closed))
        rest.follow(closed)
        XCTAssertTrue(rest.isOpen(closed))
    }

    func testTheOwnersCloseHoldsOverTheSameFeed() {
        var rest = ShortBriefRest()
        rest.toggle(open)
        XCTAssertFalse(rest.isOpen(open), "pressed before any feed was followed")
        rest.follow(open)
        XCTAssertFalse(rest.isOpen(open))
    }

    func testNoLineAndNoSentenceShowsTheRest() {
        XCTAssertTrue(ShortBriefRest.isEmptied(empty, drawnLines: 0))
        XCTAssertFalse(ShortBriefRest.isEmptied(empty, drawnLines: 1))
        XCTAssertFalse(ShortBriefRest.isEmptied(closed, drawnLines: 0), "it has a sentence")
        XCTAssertFalse(ShortBriefRest.isEmptied(open, drawnLines: 0), "Go opens it itself")

        var rest = ShortBriefRest()
        XCTAssertTrue(rest.isOpen(empty, emptied: true))
        rest.toggle(empty, emptied: true)
        XCTAssertFalse(rest.isOpen(empty, emptied: true))
        XCTAssertFalse(rest.isOpen(closed), "the fold itself stayed closed")
        rest.emptiedChanged()
        XCTAssertTrue(rest.isOpen(empty, emptied: true), "emptied anew: shown again")
    }

    func testALinkToTheFullBriefOpensItBeforeTheFeedToo() {
        var rest = ShortBriefRest()
        rest.open()
        XCTAssertTrue(rest.isOpen(closed))
        rest.follow(closed)
        XCTAssertTrue(rest.isOpen(closed))
        rest.toggle(empty, emptied: true)
        rest.open()
        XCTAssertTrue(rest.isOpen(empty, emptied: true))
        rest.toggle(closed)
        XCTAssertFalse(rest.isOpen(closed), "the owner's press still closes it")
    }
}
