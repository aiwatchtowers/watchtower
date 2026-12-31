#if os(macOS)
import AppKit
import XCTest
@testable import ChatUI

/// `BottomUpPlace` over a plain scroll view: what a hosted feed does not bring about on demand (#3251).
@MainActor
final class BottomUpPlaceTests: XCTestCase {
    private final class Document: NSView {
        override var isFlipped: Bool { true }
    }

    private final class Content: NSView {
        var onLayout: (() -> Void)?
        override func layout() {
            super.layout()
            onLayout?()
            onLayout = nil
        }
    }

    private let id = UUID()
    private let id2 = UUID()
    private var window: NSWindow?
    /// The place holds its scroll view weakly.
    private var scrollView: NSScrollView?

    override func tearDown() {
        window?.close()
        window = nil
        scrollView = nil
        super.tearDown()
    }

    /// A reader 480 pt from the newest end, with one item on screen.
    private func open() -> (BottomUpPlace, Content) {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 100, height: 100), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        self.window = window
        let content = Content(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        window.contentView = content
        let scroll = NSScrollView(frame: content.bounds)
        scroll.documentView = Document(frame: NSRect(x: 0, y: 0, width: 100, height: 3_000))
        content.addSubview(scroll)
        let place = BottomUpPlace()
        place.scroll = scroll
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 480))
        place.itemAppeared(id, frame: frame(500))
        return (place, content)
    }

    private func frame(_ y: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: 50) }

    /// Runs the main queue for `seconds`, and at least through what is on it now and what that puts there.
    private func turn(_ seconds: TimeInterval = 0.02) {
        let end = Date().addingTimeInterval(seconds)
        var rounds = 0
        func next() { DispatchQueue.main.async { rounds += 1; if rounds < 3 { next() } } }
        next()
        while rounds < 3 || Date() < end { RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005)) }
    }

    /// Like `turn`, and until the work `place` has due has run: a process that stalls comes back with the time over and
    /// that work still to run. Work that is not done `graceTurns` later had a longer delay than the test allows for.
    private func turn(
        _ seconds: TimeInterval,
        andWorkOf place: BottomUpPlace,
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        turn(seconds)
        var turns = 0
        while place.hasWorkDue, turns < Self.graceTurns {
            RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005))
            turns += 1
        }
        if place.hasWorkDue { XCTFail("the place still has work due \(turns) turns after \(seconds) s", file: file, line: line) }
        turn()
    }

    /// In turns, not seconds: a stalled process takes fewer. A turn waits 5 ms at most, so this is half a second at most
    /// on a machine that is not stalled.
    private static let graceTurns = 100

    /// An animated jump goes on for some turns: growth in that time does not hold the feed back.
    func testGrowthDuringAnAnimatedJumpDoesNotMoveTheFeed() {
        let (place, _) = open()
        place.willJump(toEnd: true, lasting: 1.5)
        turn()
        place.itemMoved(id, to: frame(520))
        turn()
        XCTAssertEqual(place.offset, 480)
        turn(1.7, andWorkOf: place)
        place.itemMoved(id, to: frame(560))
        turn()
        XCTAssertEqual(place.offset, 520, "the jump is over")
    }

    /// Runs `work` whenever the feed gets to `offset`.
    private func when(_ place: BottomUpPlace, isAt offset: CGFloat, _ work: @escaping @MainActor () -> Void) throws {
        let clip = try XCTUnwrap(place.scroll?.contentView)
        let observer = NotificationCenter.default.addObserver(
            forName: NSView.boundsDidChangeNotification, object: clip, queue: nil
        ) { _ in
            MainActor.assumeIsolated { if clip.bounds.origin.y == offset { work() } }
        }
        addTeardownBlock { NotificationCenter.default.removeObserver(observer) }
    }

    /// Reports the item at `y` once the feed is laid out from its newest end.
    private func layOutFromTheEnd(_ place: BottomUpPlace, itemAt y: CGFloat) throws {
        try when(place, isAt: 0) { place.itemMoved(self.id, to: self.frame(y)) }
    }

    /// An item before the content's start cannot be reached. One that comes while a jump goes on waits for its end.
    func testAnItemBeforeTheStartIsPutRightOnceTheJumpIsOver() throws {
        let (place, _) = open()
        try layOutFromTheEnd(place, itemAt: 620)
        place.willJump(toEnd: true, lasting: 1.5)
        place.itemAppeared(UUID(), frame: frame(-120))
        turn()
        XCTAssertEqual(place.offset, 480, "still jumping")
        turn(1.7, andWorkOf: place)
        XCTAssertEqual(place.offset, 600)
    }

    /// In the same turn the item on screen grew: both moves count once.
    func testAnItemBeforeTheStartIsPutRightAfterTheOpenPass() throws {
        let (place, _) = open()
        try layOutFromTheEnd(place, itemAt: 640)
        place.itemAppeared(UUID(), frame: frame(-120))
        place.itemMoved(id, to: frame(520))
        turn()
        XCTAssertEqual(place.offset, 620)
        XCTAssertEqual(place.shifted, 140)
    }

    /// A row already laid out may be moved before the start too.
    func testAnItemMovedBeforeTheStartIsPutRight() throws {
        let (place, _) = open()
        let newer = UUID()
        place.itemAppeared(newer, frame: frame(10))
        try layOutFromTheEnd(place, itemAt: 620)
        place.itemMoved(newer, to: frame(-120))
        turn()
        XCTAssertEqual(place.offset, 600)
    }

    /// Only a card without a name is on screen, and it is built anew: the message next to it is held.
    func testACardOnScreenBuiltAnewIsHeldByTheMessageNextToIt() throws {
        let (place, _) = open()
        place.itemAppeared(UUID(), frame: frame(400), name: "message")
        try when(place, isAt: 0) {
            place.itemDisappeared(self.id)
            place.itemAppeared(self.id2, frame: self.frame(520), name: "message")
        }
        place.itemAppeared(UUID(), frame: frame(-120))
        turn()
        XCTAssertEqual(place.offset, 600)
    }

    /// The rows before the start found their room and the text being read did not move: the reader stays.
    func testAReaderWhoseTextDidNotMoveStays() throws {
        for builtAnew in [false, true] {
            let (place, _) = open()
            let newer = UUID()
            if builtAnew {
                try when(place, isAt: 2_900) { place.itemDisappeared(self.id) }
                try when(place, isAt: 400) { place.itemAppeared(self.id, frame: self.frame(500)) }
            }
            try when(place, isAt: 0) { place.itemMoved(newer, to: self.frame(0)) }
            place.itemAppeared(newer, frame: frame(-120))
            turn()
            XCTAssertEqual(place.offset, 480, "built anew: \(builtAnew)")
        }
    }

    /// A jump that ended at the newest end stays there, whatever was on screen on the way.
    func testAJumpToTheEndStaysAtTheEnd() throws {
        let (place, _) = open()
        place.landing = 5
        place.willJump(toEnd: true)
        place.scroll?.contentView.scroll(to: .zero)
        turn()
        // SwiftUI is still landing the jump.
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 300))
        place.scroll?.contentView.scroll(to: .zero)
        let newest = UUID()
        place.itemAppeared(newest, frame: frame(-120), name: "newest")
        place.itemAppeared(id2, frame: frame(20), name: "older")
        try when(place, isAt: 0) {
            place.itemMoved(newest, to: self.frame(0))
            place.itemMoved(self.id2, to: self.frame(140))
        }
        turn()
        XCTAssertEqual(place.offset, 0)
    }

    /// Text still laid out from the far end has its old place until a later step of the walk lays it out anew.
    func testTextThatMovesLaterOnTheWalkIsHeld() throws {
        let (place, _) = open()
        try when(place, isAt: 300) { place.itemMoved(self.id, to: self.frame(620)) }
        place.itemAppeared(UUID(), frame: frame(-120))
        turn()
        XCTAssertEqual(place.offset, 600)
    }

    /// A jump to a message that ran out of room on the way holds that message, not the newest end.
    func testAJumpToAMessageHoldsIt() throws {
        let (place, _) = open()
        place.willJump(toEnd: false)
        place.scroll?.contentView.scroll(to: .zero)
        let newest = UUID()
        place.itemMoved(id, to: frame(20))
        place.itemAppeared(newest, frame: frame(-120), name: "newest")
        try when(place, isAt: 0) {
            place.itemMoved(newest, to: self.frame(0))
            place.itemMoved(self.id, to: self.frame(140))
        }
        turn()
        XCTAssertEqual(place.offset, 120)
    }

    /// A feed brought to its newest end by rows that went rests there like one scrolled to it.
    func testAFeedThatShrankToItsEndStaysThere() throws {
        let (place, _) = open()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 60))
        place.itemMoved(id, to: frame(80))
        turn()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 70))
        place.itemMoved(id, to: frame(5))
        XCTAssertEqual(place.offset, 0)
        turn(0.6, andWorkOf: place)
        let newest = UUID()
        place.itemAppeared(newest, frame: frame(-120), name: "newest")
        try when(place, isAt: 0) {
            place.itemMoved(newest, to: self.frame(0))
            place.itemMoved(self.id, to: self.frame(125))
        }
        turn()
        XCTAssertEqual(place.offset, 0)
    }

    /// At the newest end rows before the start are put right there, unless the reader has just run out of room.
    func testOnlyAReaderWhoRanOutOfRoomIsHeldAtTheNewestEnd() throws {
        for rested in [false, true] {
            let (place, _) = open()
            place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 60))
            place.scroll?.contentView.scroll(to: .zero)
            if rested { turn(0.3, andWorkOf: place) }
            let newest = UUID()
            place.itemAppeared(id2, frame: frame(20), name: "older")
            try when(place, isAt: 0) {
                place.itemMoved(newest, to: self.frame(0))
                place.itemMoved(self.id2, to: self.frame(140))
            }
            place.itemAppeared(newest, frame: frame(-120), name: "newest")
            turn()
            XCTAssertEqual(place.offset, rested ? 0 : 120, "rested: \(rested)")
        }
    }

    /// A feed that left its window is not laid out: it keeps its place, and is put right when it is back.
    func testAFeedOutsideItsWindowIsPutRightWhenItIsBack() throws {
        let (place, content) = open()
        let scroll = try XCTUnwrap(place.scroll)
        try layOutFromTheEnd(place, itemAt: 620)
        let probe = BottomUpScrollFinder.Probe()
        probe.place = place
        scroll.documentView?.addSubview(probe)
        place.itemAppeared(UUID(), frame: frame(-120))
        scroll.removeFromSuperview()
        turn()
        XCTAssertEqual(place.offset, 480)
        content.addSubview(scroll)
        turn()
        XCTAssertEqual(place.offset, 600)
    }

    /// Without a display nothing runs the animation of a jump: the feed is where it was when its time is over.
    func testAnAnimatedJumpThatNeverMovedIsAskedForAgain() {
        for (moved, toEnd, expected) in [(false, true, 1), (true, true, 0), (false, false, 0)] {
            let (place, _) = open()
            var asked = 0
            place.willJump(toEnd: toEnd, lasting: 0.05) { asked += 1 }
            XCTAssertEqual(asked, 0, "its time is not over")
            if moved { place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 300)) }
            turn(0.15, andWorkOf: place)
            XCTAssertEqual(asked, expected, "moved \(moved), to the end \(toEnd)")
            XCTAssertEqual(place.offset, moved ? 300 : 480)
            window?.close()
        }
    }

    /// The reader who took the feed back where the jump began is not led to the end: the jump did move.
    func testAnAnimatedJumpTakenBackIsNotAskedForAgain() {
        let (place, _) = open()
        var asked = 0
        place.willJump(toEnd: true, lasting: 0.05) { asked += 1 }
        for y in [300.0, 480] { place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: y)) }
        turn(0.15, andWorkOf: place)
        XCTAssertEqual(asked, 0)
        XCTAssertEqual(place.offset, 480)
    }

    /// A second jump is not cut short by the first one's end.
    func testALaterJumpOutlastsTheFirst() {
        let (place, _) = open()
        place.willJump(toEnd: true)
        place.willJump(toEnd: true, lasting: 5)
        turn()
        place.itemMoved(id, to: frame(600))
        turn()
        XCTAssertEqual(place.offset, 480)
    }

    /// The layout that ends a pass may bring the next change with it.
    func testGrowthInTheLayoutThatEndsAPassMovesTheFeedToo() {
        let (place, content) = open()
        place.itemMoved(id, to: frame(600))
        XCTAssertEqual(place.offset, 580)
        content.onLayout = { [id, frame] in place.itemMoved(id, to: frame(650)) }
        content.needsLayout = true
        turn()
        XCTAssertEqual(place.offset, 630)
        XCTAssertEqual(place.shifted, 150)
    }

    /// A jump that comes out of the layout that ends a pass is not taken back.
    func testAJumpInTheLayoutThatEndsAPassStands() throws {
        let (place, content) = open()
        place.itemMoved(id, to: frame(600))
        var jumped = false
        // The layout one point away from the place.
        try when(place, isAt: 581) {
            content.onLayout = {
                jumped = true
                place.willJump(toEnd: true, lasting: 5)
                place.scroll?.contentView.scroll(to: .zero)
            }
            content.needsLayout = true
        }
        turn()
        XCTAssertTrue(jumped)
        XCTAssertEqual(place.offset, 0)
        place.itemMoved(id, to: frame(700))
        turn()
        XCTAssertEqual(place.offset, 0, "still jumping")
    }

    /// The lazy stack moves the offset for a row put into it, with no item's frame changed.
    func testAMoveByTheLazyStackForRowsThatChangePlacesIsPutRight() {
        let (place, _) = open()
        place.rowsWillChangePlaces()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 566))
        XCTAssertEqual(place.offset, 480)
        turn()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 566))
        XCTAssertEqual(place.offset, 566, "the next scroll is the reader's")
    }

    /// SwiftUI laid its rows out for the offset that was put right: it has to see the real one.
    func testAMoveThatIsPutRightIsShownToTheLayout() throws {
        let (place, content) = open()
        var laidOutAt: CGFloat?
        try when(place, isAt: 481) {
            content.onLayout = { laidOutAt = place.offset }
            content.needsLayout = true
        }
        place.rowsWillChangePlaces()
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 566))
        turn()
        XCTAssertEqual(laidOutAt, 481)
        XCTAssertEqual(place.offset, 480)
        XCTAssertEqual(place.shifted, 0)
    }

    /// Rows of 100 pt, "row0" the newest, above a footer, and a view of 300 pt that starts `offset` from the end.
    private func openRows(_ count: Int, footer: CGFloat = 0, offset: CGFloat) -> BottomUpPlace {
        let scroll = NSScrollView(frame: NSRect(x: 0, y: 0, width: 100, height: 300))
        scroll.documentView = Document(frame: NSRect(x: 0, y: 0, width: 100, height: 3_000))
        scrollView = scroll
        let place = BottomUpPlace()
        place.scroll = scroll
        scroll.contentView.scroll(to: NSPoint(x: 0, y: offset))
        if footer > 0 { place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 0, width: 100, height: footer)) }
        for index in 0..<count {
            let frame = CGRect(x: 0, y: footer + CGFloat(index) * 100, width: 100, height: 100)
            place.itemAppeared(UUID(), frame: frame, name: "row\(index)")
        }
        return place
    }

    func testTheTopmostRowAndItsHiddenPart() throws {
        // The view's top is 360 pt from the end, inside the row from 300 to 400.
        let place = openRows(6, offset: 60)
        let topmost = try XCTUnwrap(place.topmost(among: ["row0", "row1", "row2", "row3", "row4", "row5"], newest: "row0"))
        XCTAssertEqual(topmost.name, "row3")
        XCTAssertEqual(topmost.hidden, 40)
    }

    /// Negative: the row's top is that far below the view's top.
    func testATopInTheGapAboveARowIsToldAndShownAgain() throws {
        let place = openRows(3, offset: 8)
        let topmost = try XCTUnwrap(place.topmost(among: ["row0", "row1", "row2"], newest: "row0"))
        XCTAssertEqual(topmost.name, "row2")
        XCTAssertEqual(topmost.hidden, -8)
        for offset in [CGFloat(0), 40] {
            let again = openRows(3, offset: offset)
            XCTAssertTrue(again.show("row2", hidden: topmost.hidden))
            XCTAssertEqual(again.offset, 8)
        }
    }

    func testTheGapHasALimit() throws {
        let place = openRows(3, offset: 250)
        XCTAssertEqual(try XCTUnwrap(place.topmost(among: ["row0", "row1", "row2"], newest: "row0")).hidden, -100)
    }

    /// macOS 26 keeps hidden rows of the previous conversation that still report frames.
    func testARowOfThePreviousChatIsNotTheTopmost() throws {
        let place = openRows(3, offset: 0)
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 250, width: 100, height: 100), name: "previous")
        let topmost = try XCTUnwrap(place.topmost(among: ["row0", "row1", "row2"], newest: "row0"))
        XCTAssertEqual(topmost.name, "row2")
        XCTAssertEqual(topmost.hidden, 0)
        XCTAssertNil(place.topmost(among: [], newest: "row0"))
    }

    func testAFooterItemThatFillsTheViewGivesTheEndOfTheNewestRow() throws {
        // The view's top is 430 pt from the end, 70 pt below the newest row.
        let place = openRows(3, footer: 500, offset: 130)
        let topmost = try XCTUnwrap(place.topmost(among: ["row0", "row1", "row2"], newest: "row0"))
        XCTAssertEqual(topmost.name, "row0")
        XCTAssertEqual(topmost.hidden, BottomUpPlace.wholeRow, "all of it, whatever height it gets")
    }

    /// Far from the reader the newest row is in the lazy stack, which does not lay it out.
    func testAFooterThatFillsTheViewNeedsNoRowLaidOut() throws {
        let place = openRows(0, offset: 900)
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 0, width: 100, height: 950), isBelowRows: true)
        let card = UUID()
        place.itemAppeared(card, frame: CGRect(x: 0, y: 950, width: 100, height: 1_000), isBelowRows: true)
        let topmost = try XCTUnwrap(place.topmost(among: ["row0"], newest: "row0"))
        XCTAssertEqual(topmost.name, "row0")
        XCTAssertEqual(topmost.hidden, BottomUpPlace.wholeRow)
        XCTAssertNil(place.topmost(among: [], newest: "row0"), "not a row of this chat")
        // The view's top is above the footer now, where the stack has no row yet.
        place.itemDisappeared(card)
        XCTAssertNil(place.topmost(among: ["row0"], newest: "row0"))
    }

    /// The view's top is 1 200 pt from the end, between two cards; the newest row is not laid out.
    func testATopBetweenTwoFooterItemsIsInTheFooter() throws {
        let below = CGRect(x: 0, y: 0, width: 100, height: 1_190), above = CGRect(x: 0, y: 1_210, width: 100, height: 500)
        for frames in [[below, above], [below], [above]] {
            let place = openRows(0, offset: 900)
            for frame in frames { place.itemAppeared(UUID(), frame: frame, isBelowRows: true) }
            let topmost = try XCTUnwrap(place.topmost(among: ["row0"], newest: "row0"), "\(frames)")
            XCTAssertEqual(topmost.name, "row0")
            XCTAssertEqual(topmost.hidden, BottomUpPlace.wholeRow)
        }
    }

    /// macOS 26 keeps frames of items that went.
    func testAFooterItemFarFromTheViewsTopSaysNothing() {
        for y in [CGFloat(0), 1_400] {
            let place = openRows(0, offset: 900)
            place.itemAppeared(UUID(), frame: CGRect(x: 0, y: y, width: 100, height: 1_000), isBelowRows: true)
            XCTAssertNil(place.topmost(among: ["row0"], newest: "row0"), "\(y)")
        }
    }

    func testTheEndIsKnownWithTheAnswerInTheFooterOnScreen() {
        let place = openRows(0, offset: 0)
        place.awaitReturn(to: "row0")
        XCTAssertTrue(place.endIsGuessed, "nothing is laid out")
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 0, width: 100, height: 1_000), name: "live", isBelowRows: true)
        XCTAssertFalse(place.endIsGuessed)
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 200, width: 100, height: 100), name: "row9")
        XCTAssertTrue(place.endIsGuessed, "a row of the lazy stack")
    }

    // MARK: - How a landing ends

    func testALandingIsReportedOnceItHasSettled() {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        XCTAssertEqual(ends, [], "it is only asked for")
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(place.offset, 840)
    }

    func testAViewWithNoHeightLandsOnceItHasOne() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        scroll.setFrameSize(NSSize(width: 100, height: 0))
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        turn()
        XCTAssertEqual(ends, [], "it waits")
        scroll.setFrameSize(NSSize(width: 100, height: 100))
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(place.offset, 840)
    }

    /// A pass the jump dropped ends with nothing of its own: what waits for the feed to settle waits for the landing.
    func testWorkForASettledFeedWaitsForTheLandingOverAPassItDropped() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        scroll.setFrameSize(NSSize(width: 100, height: 0))
        place.rowsWillChangePlaces()
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        var settledAt: [CGFloat?] = []
        place.whenSettled { settledAt.append(place.offset) }
        turn()
        XCTAssertEqual(settledAt, [], "still landing")
        scroll.setFrameSize(NSSize(width: 100, height: 100))
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(settledAt, [840])
    }

    func testARowThatIsNowhereFailsTheLanding() {
        let (place, _) = open()
        var ends: [BottomUpPlace.Landing] = []
        place.show("gone", hidden: 10) { ends.append($0) }
        turn()
        XCTAssertEqual(ends, [.failed])
    }

    func testAnotherJumpInterruptsTheLanding() {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        place.willJump(toEnd: true)
        XCTAssertEqual(ends, [.interrupted])
        turn()
        XCTAssertEqual(ends, [.interrupted], "once")
    }

    /// A trackpad gesture on the Mac is the reader's, as the iPhone's finger: a step of it ends a jump to a place.
    func testAGestureStepEndsAJumpToAPlace() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        scroll.setFrameSize(NSSize(width: 100, height: 0))
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        turn()
        XCTAssertEqual(ends, [], "it waits for a height")
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        XCTAssertTrue(place.isScrolledByReader)
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 300))
        XCTAssertEqual(ends, [.yielded])
        scroll.setFrameSize(NSSize(width: 100, height: 100))
        turn()
        XCTAssertEqual(ends, [.yielded], "once")
        XCTAssertEqual(place.offset, 300, "where the reader took it")
    }

    /// A gesture still under way when the place would land: the landing would fight it, so it ends there.
    func testAGestureUnderWayEndsTheLandingOfAPlace() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        XCTAssertEqual(place.offset, 480, "nothing moved it before it gave way")
        turn()
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(place.offset, 480, "nor while it gave way")
        // Over, the gesture leaves the next one alone.
        NotificationCenter.default.post(name: NSScrollView.didEndLiveScrollNotification, object: scroll)
        place.show("row", hidden: 10) { ends.append($0) }
        turn()
        XCTAssertEqual(ends, [.yielded, .landed])
        XCTAssertEqual(place.offset, 840)
    }

    /// The caller's scroll to a row under a gesture: the check of it finds the reader's gesture, not the row.
    func testAGestureUnderWayEndsAJumpToARow() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        turn()
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(place.offset, 480, "nothing moved it")
    }

    /// Momentum under way when the caller scrolls to a row (a search hit): that scroll is not the reader's, and the
    /// row it brought lands.
    func testTheCallersScrollToARowUnderAGestureIsNotTheReaders() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        var readerSteps = 0
        place.onReaderScroll = { readerSteps += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        // SwiftUI's `scrollTo` in the same update.
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 860))
        XCTAssertEqual(ends, [])
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(place.offset, 860)
        XCTAssertEqual(readerSteps, 0, "the caller's step is no step of the reader's")
        // A step of the gesture after it is.
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 800))
        XCTAssertEqual(readerSteps, 1)
    }

    /// The reader's step comes in the caller's scroll to a row, before the row's check: AppKit's live scroll notice
    /// right after it says it is theirs. It ends the jump and is their scrolling.
    func testAReadersStepInTheCallersScrollToARowIsTheReaders() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        var readerSteps = 0
        place.onReaderScroll = { readerSteps += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 860))
        XCTAssertEqual(readerSteps, 0, "the caller's")
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 820))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(readerSteps, 1, "the reader's")
        turn()
        XCTAssertEqual(ends, [.yielded], "once")
        XCTAssertEqual(place.offset, 820, "where the reader took it")
    }

    /// SwiftUI may land the caller's scroll to a row in the layout the row's check forces, after the jump's own turn:
    /// that move is no step of the reader's either, under a gesture too. The run loop may lay the window out before the
    /// check, which is the caller's scroll as well, so it is tried a few times.
    func testTheCallersScrollInTheLayoutOfTheRowCheckIsNotTheReaders() throws {
        for _ in 0..<10 {
            let (place, content) = open()
            place.itemAppeared(id2, frame: frame(900), name: "row")
            let scroll = try XCTUnwrap(place.scroll)
            var readerSteps = 0
            place.onReaderScroll = { readerSteps += 1 }
            NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
            var ends: [BottomUpPlace.Landing] = []
            place.willJump(to: "row") { ends.append($0) }
            content.onLayout = { scroll.contentView.scroll(to: NSPoint(x: 0, y: 860)) }
            content.needsLayout = true
            turn()
            XCTAssertEqual(ends, [.landed])
            XCTAssertEqual(place.offset, 860)
            XCTAssertEqual(readerSteps, 0)
        }
    }

    /// The gesture ends between `show` and its landing: `show` brought nothing and had the caller bring nothing, so the
    /// landing yields all the same, where the gesture left the feed.
    func testAGestureThatEndsBeforeTheLandingStillEndsIt() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        var ends: [BottomUpPlace.Landing] = []
        // Not laid out: without the gesture the caller would be asked to bring it.
        XCTAssertTrue(place.show("row", hidden: 10) { ends.append($0) }, "nothing for the caller to bring")
        NotificationCenter.default.post(name: NSScrollView.didEndLiveScrollNotification, object: scroll)
        place.itemAppeared(id2, frame: frame(900), name: "row")
        turn()
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(place.offset, 480)
    }

    /// The gesture starts after `show`, while the row comes: its frame moves nothing.
    func testARowLaidOutUnderAGestureMovesNothing() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var ends: [BottomUpPlace.Landing] = []
        XCTAssertFalse(place.show("row", hidden: 10) { ends.append($0) }, "the caller brings it")
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.itemAppeared(id2, frame: frame(900), name: "row")
        XCTAssertEqual(place.offset, 480, "it came under the gesture")
        turn()
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(place.offset, 480)
    }

    /// The gesture starts between the landing's two passes: the second yields.
    func testAGestureBetweenTheTwoPassesOfALandingEndsIt() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        var wasUnderWay = false
        // After the first pass, which was put on the queue first.
        DispatchQueue.main.asyncAfter(deadline: .now()) {
            wasUnderWay = ends.isEmpty
            NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        }
        turn()
        XCTAssertTrue(wasUnderWay, "the gesture came before the second pass")
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(place.offset, 840, "where the first pass put it")
    }

    /// A gesture begun before another chat opened is over for it: the opening does not give way to it, and its momentum
    /// does not move the feed. A gesture begun after it is the reader's.
    func testANewOpeningEndsAGestureBegunBeforeIt() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var readerSteps = 0
        place.onReaderScroll = { readerSteps += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.newOpening()
        XCTAssertFalse(place.isScrolledByReader)
        place.itemAppeared(id2, frame: frame(900), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.show("row", hidden: 10) { ends.append($0) }
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(place.offset, 840)
        // Momentum left from before.
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 870))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 840, "it stands where the opening put it")
        XCTAssertFalse(place.isScrolledByReader, "a step of it brings the gesture back for none")
        XCTAssertEqual(readerSteps, 0)
        // The reader's own gesture.
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 800))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 800)
        XCTAssertEqual(readerSteps, 1)
    }

    /// What is left of a gesture from before the opening is held off for `liveLasts` from the opening, however steadily
    /// it goes on: an input that tells no start of its own (a new touch in the old momentum) is the reader's after that.
    func testALeftoverGestureIsHeldOffFiveSecondsFromTheOpeningAtMost() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var now: TimeInterval = 100
        place.clock = { now }
        var readerSteps = 0
        place.onReaderScroll = { readerSteps += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.newOpening()
        for second in 1...4 {
            now = 100 + TimeInterval(second)
            scroll.contentView.scroll(to: NSPoint(x: 0, y: 470))
            NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
            XCTAssertEqual(place.offset, 480, "second \(second): put back")
            turn()
        }
        now = 105.5
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 470))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 470, "past 5 s from the opening the steps move the feed")
        XCTAssertEqual(readerSteps, 1, "and are the reader's")
    }

    /// A leftover step that is put back changed nothing, and reports nothing. One that no notice came for, and so stays,
    /// is reported in the next turn, as a change.
    func testAPutBackStepReportsNoChange() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var changes = 0
        place.onChange = { changes += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.newOpening()
        turn()
        changes = 0
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 470))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        turn()
        XCTAssertEqual(place.offset, 480)
        XCTAssertEqual(changes, 0, "a step put back is no change")
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 460))
        XCTAssertEqual(changes, 0, "held until its notice could come")
        turn()
        XCTAssertEqual(place.offset, 460)
        XCTAssertEqual(changes, 1, "a step no notice came for stays, and is reported")
    }

    /// A key's step in the leftover momentum, then a step of the momentum in the same turn (#3466): the momentum's step
    /// is put back to where the key's left the feed, and the key's step stays and is reported.
    func testAKeysStepIsReportedThoughAMomentumStepFollowsInItsTurn() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var changes = 0
        place.onChange = { changes += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.newOpening()
        turn()
        changes = 0
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 460))
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 450))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 460, "the momentum's step is put back")
        XCTAssertEqual(changes, 0, "held until its notice could come")
        turn()
        XCTAssertEqual(place.offset, 460)
        XCTAssertEqual(changes, 1, "the key's step stays, and is reported")
    }

    /// Fix round 1 F5: a notice of the clip with no step, between a momentum step and its live notice, is no key's step:
    /// nothing more is reported for the momentum's step once its turn is over.
    func testANoticeWithNoStepKeepsNoLeftoverStep() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var changes = 0
        place.onChange = { changes += 1 }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.newOpening()
        turn()
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 460))
        NotificationCenter.default.post(name: NSView.boundsDidChangeNotification, object: scroll.contentView)
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 480, "the momentum's step is put back by its notice (fix round 2 G1)")
        let before = changes
        turn()
        XCTAssertEqual(changes, before, "the momentum's step is not reported as a key's")
    }

    /// Fix round 3 H2 (#3466): the last chat's momentum takes the new one to its end, and a notice with no step (a layout)
    /// comes before the momentum's own notice puts it back. Nothing is reported at the end the reader never reached:
    /// a report there reads the newest reply as read.
    func testALeftoverStepAtTheEndIsNotReportedBeforeItIsPutBack() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var seen: [CGFloat?] = []
        place.onChange = { seen.append(place.offset) }
        place.onReaderScroll = { seen.append(place.offset) }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        place.newOpening()
        turn()
        seen = []
        scroll.contentView.scroll(to: .zero)
        NotificationCenter.default.post(name: NSView.boundsDidChangeNotification, object: scroll.contentView)
        XCTAssertFalse(seen.contains { ($0 ?? 0) <= 1 }, "nothing told at the end before the put-back: \(seen)")
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 480, "put back")
        turn()
        XCTAssertFalse(seen.contains { ($0 ?? 0) <= 1 }, "nor after it: \(seen)")
    }

    /// What is left of a gesture is held off for `liveLasts` from the opening, not from the gesture's start (#3466).
    func testALeftoverGestureCountsItsFiveSecondsFromTheOpening() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var now: TimeInterval = 100
        place.clock = { now }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: scroll)
        now = 103
        place.newOpening()
        now = 106
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 470))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 480, "6 s after the gesture's start, 3 s after the opening: put back")
        turn()
        now = 108.5
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 470))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: scroll)
        XCTAssertEqual(place.offset, 470, "past 5 s from the opening the steps move the feed")
    }

    /// The feed leaves the screen while its view has no height: the layouts after that are handled as ever.
    func testAStoppedLandingLeavesThePlaceWorking() throws {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(500), name: "row")
        let scroll = try XCTUnwrap(place.scroll)
        scroll.setFrameSize(NSSize(width: 100, height: 0))
        place.show("row", hidden: 10) { _ in XCTFail("nobody waits for it") }
        turn()
        place.stopLanding()
        scroll.setFrameSize(NSSize(width: 100, height: 100))
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 480))
        turn()
        XCTAssertEqual(place.offset, 480)
        place.itemMoved(id2, to: frame(520))
        turn()
        XCTAssertEqual(place.offset, 500, "the text is held")
    }

    func testAJumpToARowByTheCallersScrollIsReported() {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 870))
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(place.offset, 870, "the caller's scroll stands")
        // This time the scroll does not bring it.
        place.willJump(to: "row") { ends.append($0) }
        place.scroll?.contentView.scroll(to: .zero)
        turn()
        XCTAssertEqual(ends, [.landed, .landed])
        XCTAssertEqual(place.offset, 850, "the row's top is at the view's top")
    }

    /// The feed leaves before the caller's scroll has been checked: nothing brings it to the row after that.
    func testAStoppedJumpToARowMovesNothing() {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        place.willJump(to: "row") { _ in XCTFail("nobody waits for it") }
        place.stopLanding()
        turn()
        XCTAssertEqual(place.offset, 480, "where it was")
    }

    /// The layout that the check of the row forces covers the feed. The run loop may lay the window out before the
    /// check, which proves nothing, so it is tried a few times.
    func testAJumpToARowStoppedInItsOwnLayoutMovesNothing() {
        for _ in 0..<10 {
            let (place, content) = open()
            place.itemAppeared(id2, frame: frame(900), name: "row")
            place.willJump(to: "row") { _ in XCTFail("nobody waits for it") }
            content.onLayout = { place.stopLanding() }
            content.needsLayout = true
            turn()
            XCTAssertEqual(place.offset, 480, "where it was")
        }
    }

    /// A row whose edge only touches the view's is not on screen.
    func testARowAtTheViewsEdgeIsNotLanded() {
        let (place, _) = open()
        place.itemAppeared(id2, frame: frame(900), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 800))
        turn()
        XCTAssertEqual(ends, [.landed])
        XCTAssertEqual(place.offset, 850, "the row's top is at the view's top")
    }

    /// The lazy stack has not laid out the rows for this offset yet: the nearest one above was never on screen.
    func testABlankViewHasNoTopmostRow() {
        let place = openRows(3, footer: 500, offset: 130)
        XCTAssertNil(place.topmost(among: ["newer", "row0", "row1", "row2"], newest: "newer"))
    }

    func testAViewThatChangesItsHeightIsReported() throws {
        let (place, _) = open()
        let scroll = try XCTUnwrap(place.scroll)
        var changes = 0
        place.onChange = { changes += 1 }
        scroll.setFrameSize(NSSize(width: 100, height: 60))
        XCTAssertEqual(scroll.contentView.bounds.height, 60)
        XCTAssertGreaterThan(changes, 0)
        place.scroll = nil
        changes = 0
        scroll.setFrameSize(NSSize(width: 100, height: 80))
        XCTAssertEqual(changes, 0, "a scroll view let go is not watched")
    }

    func testTheFirstChangeWithNoStepIsNotTheReadersScroll() throws {
        let place = openRows(3, offset: 0)
        let clip = try XCTUnwrap(place.scroll?.contentView)
        var (steps, changes) = (0, 0)
        place.onReaderScroll = { steps += 1 }
        place.onChange = { changes += 1 }
        NotificationCenter.default.post(name: NSView.boundsDidChangeNotification, object: clip)
        XCTAssertEqual(steps, 0)
        XCTAssertEqual(changes, 1)
        clip.scroll(to: NSPoint(x: 0, y: 20))
        XCTAssertEqual(steps, 1)
    }

    func testRowsThatComeAndGoAreReported() {
        let (place, _) = open()
        var changes = 0
        place.onChange = { changes += 1 }
        place.itemAppeared(id2, frame: frame(560), name: "row")
        XCTAssertEqual(changes, 1)
        place.itemAppeared(id2, frame: frame(560), name: "row")
        XCTAssertEqual(changes, 1, "it was there already")
        place.itemDisappeared(id2, name: "row")
        XCTAssertEqual(changes, 2)
        place.itemDisappeared(id2, name: "row")
        XCTAssertEqual(changes, 2, "it was gone already")
    }

    /// A frame may be known before the name it is asked for by: an answer in the footer gets its name later.
    func testANameForAKnownRowIsReported() {
        let (place, _) = open()
        var changes = 0
        place.onChange = { changes += 1 }
        place.itemAppeared(id, frame: frame(500), name: "row")
        XCTAssertEqual(changes, 1)
        place.itemAppeared(id, frame: frame(500), name: "row")
        XCTAssertEqual(changes, 1, "it has the name already")
    }

    func testAScrollAndALayoutChangeAreReported() {
        let (place, _) = open()
        var changes = 0
        place.onChange = { changes += 1 }
        place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: 490))
        XCTAssertEqual(changes, 1, "a scroll")
        place.itemMoved(id, to: frame(520))
        XCTAssertEqual(changes, 2, "a row moved")
        turn()
        XCTAssertGreaterThan(changes, 2, "the end of the pass")
    }

    /// A jump's own steps are not the reader's scrolling, so its end has to say that the feed is somewhere else.
    func testTheEndOfAJumpIsReported() {
        let (place, _) = open()
        var changes = 0
        place.onChange = { changes += 1 }
        place.willJump(toEnd: true)
        place.scroll?.contentView.scroll(to: .zero)
        XCTAssertEqual(changes, 0)
        turn()
        XCTAssertGreaterThan(changes, 0)
    }

    // MARK: - A bubble inside a row

    /// The view is 480...580: a row from 300 to `top` with a bubble in it, from `distance` under the row's top on.
    private func openInABubble(top: CGFloat, distance: CGFloat, height: CGFloat = 300) -> BottomUpPlace {
        let (place, _) = open()
        place.itemDisappeared(id)
        place.itemAppeared(id2, frame: tall(to: top), name: "row")
        place.bubblePlaced(id, row: "row", piece: "text#0", inRow: inRow(distance, height: height))
        return place
    }

    private func tall(to top: CGFloat) -> CGRect { CGRect(x: 0, y: 300, width: 100, height: top - 300) }

    private func inRow(_ distance: CGFloat, height: CGFloat = 300) -> CGRect {
        CGRect(x: 0, y: distance, width: 100, height: height)
    }

    /// What is above the bubble in its row got 100 pt shorter, and what is under it 30 pt taller: whichever tells first.
    func testABubbleAcrossTheTopEdgeIsHeld() {
        for rowFirst in [true, false] {
            let place = openInABubble(top: 900, distance: 200)
            if rowFirst { place.itemMoved(id2, to: tall(to: 830)) }
            place.bubblePlaced(id, row: "row", piece: "text#0", inRow: inRow(100))
            if !rowFirst { place.itemMoved(id2, to: tall(to: 830)) }
            XCTAssertEqual(place.offset, 510, "at once, row first: \(rowFirst)")
            turn()
            XCTAssertEqual(place.offset, 510, "row first: \(rowFirst)")
        }
    }

    /// The row moves as a whole: its bubble tells nothing, and the feed does not wait for it.
    func testARowThatOnlyMovesTakesItsBubbleAlong() {
        let place = openInABubble(top: 900, distance: 200)
        place.itemMoved(id2, to: tall(to: 860))
        XCTAssertEqual(place.offset, 440)
        turn()
        XCTAssertEqual(place.offset, 440)
    }

    /// The bubble begins in view, ends above it, or its row begins in view.
    func testOffTheTopEdgeTheRowIsHeld() {
        for (top, distance, height) in [(CGFloat(900), CGFloat(350), CGFloat(200)), (900, 20, 280), (570, 30, 200)] {
            let place = openInABubble(top: top, distance: distance, height: height)
            place.itemMoved(id2, to: tall(to: top + 30))
            place.bubblePlaced(id, row: "row", piece: "text#0", inRow: inRow(distance + 90, height: height))
            turn()
            XCTAssertEqual(place.offset, 510, "row to \(top), bubble \(distance) under its top")
        }
    }

    /// The bubble's view is built anew: known by its row and piece. Gone for good, it leaves the hold to its row.
    func testABubbleBuiltAnewIsHeldAndOneThatIsGoneGivesWayToItsRow() {
        for isBack in [true, false] {
            let place = openInABubble(top: 900, distance: 200)
            place.itemMoved(id2, to: tall(to: 850))
            if isBack { place.bubblePlaced(UUID(), row: "row", piece: "text#0", inRow: inRow(130)) }
            place.bubbleDisappeared(id, row: "row", piece: "text#0")
            turn()
            XCTAssertEqual(place.offset, isBack ? 500 : 430, "back: \(isBack)")
        }
    }

    /// The reading place and the search for a row know rows only.
    func testABubbleIsNoRow() {
        let place = openInABubble(top: 900, distance: 200)
        XCTAssertEqual(place.topmost(among: ["row", "text#0"], newest: "row")?.name, "row")
        XCTAssertNil(place.screensAway("text#0"))
    }
}
#endif
