#if os(macOS)
import AppKit
import XCTest
@testable import ChatUI

/// A feed that would move itself without end: how often it may, and what it says about it.
@MainActor
final class BottomUpSelfMovesTests: XCTestCase {
    private final class Document: NSView {
        override var isFlipped: Bool { true }
    }

    private var window: NSWindow?
    private var now: TimeInterval = 100
    private var reports: [String] = []

    override func tearDown() {
        window?.close()
        window = nil
        super.tearDown()
    }

    private func scrollView() -> NSScrollView {
        let scroll = NSScrollView(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        scroll.documentView = Document(frame: NSRect(x: 0, y: 0, width: 100, height: 3_000))
        return scroll
    }

    /// A reader 480 pt from the newest end, on a clock the test moves.
    private func open() -> BottomUpPlace {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 100, height: 100), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        self.window = window
        let scroll = scrollView()
        window.contentView?.addSubview(scroll)
        let place = BottomUpPlace()
        place.clock = { [weak self] in self?.now ?? 0 }
        place.report = { [weak self] in self?.reports.append($0) }
        place.scroll = scroll
        scroll.contentView.scroll(to: NSPoint(x: 0, y: 480))
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 500, width: 100, height: 50))
        return place
    }

    private func tell(_ name: Notification.Name, _ scroll: NSScrollView?) {
        NotificationCenter.default.post(name: name, object: scroll)
    }

    func testRelayoutsInARowAreHeldToOneASpell() {
        var limit = BottomUpRelayoutLimit()
        for _ in 0..<BottomUpRelayoutLimit.burst {
            XCTAssertEqual(limit.wait(at: 10), 0)
            limit.made(at: 10)
        }
        XCTAssertEqual(limit.wait(at: 10.25), 0.75, accuracy: 0.001)
        XCTAssertEqual(limit.wait(at: 11), 0)
        limit.made(at: 11)
        XCTAssertGreaterThan(limit.wait(at: 11.5), 0, "still in a row")
        limit.made(at: 13)
        XCTAssertEqual(limit.wait(at: 13), 0, "left alone for two spells, it starts anew")
    }

    /// Each relayout passes the newest end once, and the clock stands still: no spell goes by.
    func testAFeedWhoseRowsKeepComingBeforeTheStartIsLaidOutSoManyTimes() {
        let place = open()
        var relayouts = 0
        let observer = NotificationCenter.default.addObserver(
            forName: NSView.boundsDidChangeNotification, object: place.scroll?.contentView, queue: nil
        ) { _ in MainActor.assumeIsolated { if place.offset == 0 { relayouts += 1 } } }
        defer { NotificationCenter.default.removeObserver(observer) }
        for _ in 0..<30 {
            place.itemAppeared(UUID(), frame: CGRect(x: 0, y: -120, width: 100, height: 50))
            for _ in 0..<3 { RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005)) }
        }
        XCTAssertEqual(relayouts, BottomUpRelayoutLimit.burst)
        XCTAssertEqual(reports.count, 1, "the limit tells of a feed it holds back")
        XCTAssertTrue(reports.first?.contains("relayout=5 held=1 ") == true, reports.first ?? "")
    }

    /// The limit is spent, but the row that came before the start is gone again: nothing is held back.
    func testARelayoutNoLongerNeededIsNotReported() {
        let place = open()
        let row = UUID()
        for _ in 0..<BottomUpRelayoutLimit.burst {
            place.itemAppeared(row, frame: CGRect(x: 0, y: -120, width: 100, height: 50))
            for _ in 0..<3 { RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005)) }
            place.itemDisappeared(row)
        }
        place.itemAppeared(row, frame: CGRect(x: 0, y: -120, width: 100, height: 50))
        place.itemDisappeared(row)
        for _ in 0..<3 { RunLoop.main.run(mode: .default, before: Date().addingTimeInterval(0.005)) }
        XCTAssertEqual(reports, [])
    }

    func testAGestureIsOverAtItsEndOrOnceItIsSilent() throws {
        let place = open()
        XCTAssertFalse(place.isScrolledByReader)
        tell(NSScrollView.willStartLiveScrollNotification, place.scroll)
        XCTAssertTrue(place.isScrolledByReader)
        tell(NSScrollView.didEndLiveScrollNotification, place.scroll)
        XCTAssertFalse(place.isScrolledByReader)

        tell(NSScrollView.willStartLiveScrollNotification, place.scroll)
        now += BottomUpPlace.liveLasts - 1
        tell(NSScrollView.didLiveScrollNotification, place.scroll)
        now += BottomUpPlace.liveLasts - 1
        XCTAssertTrue(place.isScrolledByReader, "it moved the feed meanwhile")
        now += 1
        XCTAssertFalse(place.isScrolledByReader, "its end was never told")
        tell(NSScrollView.didLiveScrollNotification, place.scroll)
        XCTAssertFalse(place.isScrolledByReader, "a later step does not bring it back")
    }

    func testAGestureInAScrollViewThatWasReplacedIsOver() {
        let place = open()
        let old = place.scroll
        tell(NSScrollView.willStartLiveScrollNotification, old)
        let new = scrollView()
        window?.contentView?.addSubview(new)
        place.scroll = new
        XCTAssertFalse(place.isScrolledByReader)
        tell(NSScrollView.willStartLiveScrollNotification, old)
        XCTAssertFalse(place.isScrolledByReader, "the old one is not heard any more")
    }

    func testAStepToldWithoutAStartIsNoGesture() {
        let place = open()
        tell(NSScrollView.didLiveScrollNotification, place.scroll)
        XCTAssertFalse(place.isScrolledByReader)
    }

    func testAGestureIsOverWhenTheFeedLeavesItsWindow() throws {
        let place = open()
        let probe = BottomUpScrollFinder.Probe()
        probe.place = place
        try XCTUnwrap(place.scroll?.documentView).addSubview(probe)
        tell(NSScrollView.willStartLiveScrollNotification, place.scroll)
        XCTAssertTrue(place.isScrolledByReader)
        place.scroll?.removeFromSuperview()
        XCTAssertFalse(place.isScrolledByReader)
    }

    func testARelayoutWaitsForTheEndOfAGesture() {
        let place = open()
        tell(NSScrollView.willStartLiveScrollNotification, place.scroll)
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: -120, width: 100, height: 50))
        var moved = false
        let observer = NotificationCenter.default.addObserver(
            forName: NSView.boundsDidChangeNotification, object: place.scroll?.contentView, queue: nil
        ) { _ in MainActor.assumeIsolated { moved = true } }
        defer { NotificationCenter.default.removeObserver(observer) }
        RunLoop.main.run(until: Date().addingTimeInterval(0.25))
        XCTAssertFalse(moved, "the gesture goes on")
        tell(NSScrollView.didEndLiveScrollNotification, place.scroll)
        for _ in 0..<1_000 where !moved { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) }
        XCTAssertTrue(moved, "let go, the feed is laid out anew")
    }

    func testAFeedThatKeepsMovingIsReportedOnceInAWhile() {
        var moves = BottomUpSelfMoves()
        var lines: [String] = []
        for step in 0..<200 {
            if let line = moves.made(.pass, at: 10 + Double(step) * 0.04) { lines.append(line) }
        }
        XCTAssertEqual(lines, ["relayout=0 held=0 pass=40 jump=0 turn=0"], "eight seconds of it make one line")
        for step in 0..<60 {
            if let line = moves.made(.pass, at: 20 + Double(step) * 0.04) { lines.append(line) }
        }
        XCTAssertEqual(lines.count, 2)
    }

    func testMovesAtTheRateOfAStreamedReplyAreNotReported() {
        var moves = BottomUpSelfMoves()
        for step in 0..<200 { XCTAssertNil(moves.made(.pass, at: 10 + Double(step) * 0.14)) }
    }

    /// Whatever moves it: the offset that goes back and forth is enough, and the line has no text of a message.
    func testAnOffsetThatGoesBackAndForthIsReported() throws {
        let place = open()
        for step in 0..<20 {
            now += 0.05
            place.scroll?.contentView.scroll(to: NSPoint(x: 0, y: step.isMultiple(of: 2) ? 470 : 480))
        }
        XCTAssertEqual(reports.count, 1)
        let line = try XCTUnwrap(reports.first)
        XCTAssertNotNil(line.wholeMatch(of: #/([a-z]+=(-?\d+|true|false) ?)+/#), line)
        XCTAssertTrue(line.contains("turn=12"), line)
    }
}
#endif
