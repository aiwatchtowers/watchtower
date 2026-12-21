#if os(macOS)
import AppKit
import XCTest
@testable import ChatUI

/// Who lets captures go on after a feed was sent to its place: every way the landing ends (`BottomUpPlace.Landing`).
@MainActor
final class ChatFeedPlaceTests: XCTestCase {
    private final class Document: NSView {
        override var isFlipped: Bool { true }
    }

    private var suite = ""
    private var clock = ManualSchedule()
    private var scrollView: NSScrollView?
    private let old = ChatReadingPlaceRecord(item: "m2", hidden: 0, newest: "m9", atEnd: false,
                                             savedAt: Date(timeIntervalSince1970: 0))

    override func setUp() {
        super.setUp()
        suite = UUID().uuidString
        clock = ManualSchedule()
    }

    override func tearDown() {
        UserDefaults().removePersistentDomain(forName: suite)
        scrollView = nil
        super.tearDown()
    }

    /// A feed of nine rows that stands at "m5", short of the place it was just sent to.
    private struct Bench {
        let feed: ChatFeedPlace
        let scroll: BottomUpPlace
        let store: ChatReadingPlaceStore
        let place: ChatReadingPlace
        @MainActor var kept: String? { store.record(for: "a")?.item }
    }

    private func bench(focus: Int64? = nil, expecting answer: ChatFeedPlace.Answer = .place(item: "m2", hidden: 0)) throws -> Bench {
        let store = ChatReadingPlaceStore(defaults: try XCTUnwrap(UserDefaults(suiteName: suite)), scope: "ws", schedule: clock.schedule)
        store.keep(old, for: "a")
        let view = NSScrollView(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        view.documentView = Document(frame: NSRect(x: 0, y: 0, width: 100, height: 900))
        scrollView = view
        let scroll = BottomUpPlace()
        scroll.scroll = view
        for row in 1...9 {
            scroll.itemAppeared(UUID(), frame: CGRect(x: 0, y: (9 - row) * 100, width: 100, height: 100), name: "m\(row)")
        }
        view.contentView.scroll(to: NSPoint(x: 0, y: 400))
        let feed = ChatFeedPlace(scroll: scroll, clock: ChatPlaceClock(schedule: clock.schedule) { [clock] in clock.date })
        let bench = Bench(feed: feed, scroll: scroll, store: store, place: ChatReadingPlace(key: "a", store: store))
        XCTAssertEqual(feed.change(from: nil, to: shown(bench, focus: focus), at: bench.place, isOpening: true), answer)
        return bench
    }

    private func shown(
        _ bench: Bench,
        key: String = "a",
        from first: Int64 = 1,
        to last: Int64 = 9,
        without gone: Int64? = nil,
        focus: Int64? = nil,
        hasEarlier: Bool = false,
        isInSight: Bool = true
    ) -> ChatFeedPlace.Shown {
        .init(key: key, store: ObjectIdentifier(bench.store), isInSight: isInSight, focus: focus,
              messages: (first...last).filter { $0 != gone }.map { .init(id: $0, writtenAt: Date(timeIntervalSince1970: -60)) },
              hasEarlier: hasEarlier, isTurnRunning: false, liveReplyName: nil)
    }

    private func rest() { clock.advance(1) }

    func testNothingIsKeptUntilTheFeedHasLanded() throws {
        for (focus, answer) in [(nil, .place(item: "m2", hidden: 0)), (3, .focus(3))] as [(Int64?, ChatFeedPlace.Answer)] {
            let bench = try bench(focus: focus, expecting: answer)
            rest()
            // The host lets the hit go as soon as the feed is sent there.
            _ = bench.feed.change(from: shown(bench, focus: focus), to: shown(bench), at: bench.place, isOpening: false)
            rest()
            XCTAssertEqual(bench.kept, "m2", "on its way")
            XCTAssertFalse(bench.feed.ended(.landed))
            rest()
            XCTAssertEqual(bench.kept, "m5", "where it landed")
        }
    }

    func testALandingThatFailedLeavesTheRecordToTheReader() throws {
        for (focus, answer) in [(nil, .place(item: "m2", hidden: 0)), (3, .focus(3))] as [(Int64?, ChatFeedPlace.Answer)] {
            let bench = try bench(focus: focus, expecting: answer)
            XCTAssertTrue(bench.feed.ended(.failed), "the feed is to go to its end")
            rest()
            XCTAssertEqual(bench.kept, "m2")
            bench.feed.reader(.scrolled)
            rest()
            XCTAssertEqual(bench.kept, "m5")
        }
    }

    func testAnotherJumpEndsTheWait() throws {
        let bench = try bench()
        XCTAssertFalse(bench.feed.ended(.interrupted))
        rest()
        XCTAssertEqual(bench.kept, "m5")
    }

    func testTheReaderEndsTheWait() throws {
        for act in [ChatPlaceRestore.ReaderAct.scrolled, .sent, .jumped] {
            let bench = try bench()
            bench.feed.reader(act)
            rest()
            XCTAssertEqual(bench.kept, "m5", "\(act)")
            XCTAssertFalse(bench.feed.ended(.failed), "\(act): too late to move the feed")
        }
        let bench = try bench()
        bench.feed.reader(.typed)
        rest()
        XCTAssertEqual(bench.kept, "m2", "a letter moves nothing")
    }

    func testARowThatGoesOnTheWaySendsTheFeedToItsEnd() throws {
        let bench = try bench()
        XCTAssertEqual(bench.feed.change(from: shown(bench), to: shown(bench, without: 2), at: bench.place, isOpening: false), .end)
        XCTAssertFalse(bench.feed.ended(.interrupted))
        rest()
        XCTAssertEqual(bench.kept, "m5", "captures go on")
        // In a page that may come again (the loaded rows no longer reach back to it) it is like an opening without the
        // row. With message 1 still loaded it would be gone for good (spec §5.4 rule 5).
        let paged = try self.bench()
        XCTAssertEqual(paged.feed.change(from: shown(paged), to: shown(paged, from: 3, hasEarlier: true), at: paged.place,
                                         isOpening: false), .end)
        rest()
        XCTAssertEqual(paged.kept, "m2")
    }

    func testAHitThatGoesOnTheWaySendsTheFeedToItsEnd() throws {
        let bench = try bench(focus: 3, expecting: .focus(3))
        XCTAssertEqual(bench.feed.change(from: shown(bench, focus: 3), to: shown(bench, without: 3), at: bench.place, isOpening: false),
                       .end)
        rest()
        XCTAssertEqual(bench.kept, "m2", "as after a hit that never came")
    }

    func testAFeedThatLeavesOnTheWayOpensAnew() throws {
        let bench = try bench()
        bench.feed.leave()
        rest()
        XCTAssertEqual(bench.kept, "m2")
        XCTAssertEqual(bench.feed.change(from: shown(bench), to: shown(bench), at: bench.place, isOpening: true),
                       .place(item: "m2", hidden: 0))
        XCTAssertFalse(bench.feed.ended(.landed))
        rest()
        XCTAssertEqual(bench.kept, "m5")
    }

    /// A covered pane does not move: its next return decides afresh.
    func testCoveringTheFeedStopsItsScroll() throws {
        let bench = try bench(focus: 3, expecting: .focus(3))
        bench.scroll.willJump(to: "m3") { _ in XCTFail("nobody waits for it") }
        _ = bench.feed.change(from: shown(bench, focus: 3), to: shown(bench, focus: 3, isInSight: false), at: bench.place,
                              isOpening: false)
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        XCTAssertEqual(bench.scroll.offset, 400)
    }

    func testAFeedCoveredOnTheWayOpensAnew() throws {
        let bench = try bench()
        let covered = shown(bench, isInSight: false)
        _ = bench.feed.change(from: shown(bench), to: covered, at: bench.place, isOpening: false)
        XCTAssertFalse(bench.feed.ended(.failed), "nobody sees it")
        rest()
        XCTAssertEqual(bench.kept, "m2")
        XCTAssertEqual(bench.feed.change(from: covered, to: shown(bench), at: bench.place, isOpening: false),
                       .place(item: "m2", hidden: 0))
        XCTAssertFalse(bench.feed.ended(.landed))
        rest()
        XCTAssertEqual(bench.kept, "m5")
    }

    /// The reader scrolled and opened a helper at once: the capture was still waiting.
    func testCoveringTheFeedKeepsThePlaceTheReaderJustReached() throws {
        let bench = try bench()
        bench.feed.reader(.scrolled)
        XCTAssertEqual(bench.kept, "m2", "not due yet")
        let covered = shown(bench, isInSight: false)
        XCTAssertEqual(bench.feed.change(from: shown(bench), to: covered, at: bench.place, isOpening: false), .nothing)
        XCTAssertEqual(bench.kept, "m5")
        XCTAssertEqual(bench.feed.change(from: covered, to: shown(bench), at: bench.place, isOpening: false), .here)
    }

    func testAHitIsNoPlaceUntilTheFeedHasRestedThere() throws {
        for rests in [false, true] {
            let bench = try bench(focus: 3, expecting: .focus(3))
            XCTAssertFalse(bench.feed.ended(.landed))
            if rests { rest() }
            scrollView?.contentView.scroll(to: NSPoint(x: 0, y: 500))
            bench.feed.reader(.scrolled)
            _ = bench.feed.change(from: shown(bench), to: shown(bench, isInSight: false), at: bench.place, isOpening: false)
            XCTAssertEqual(bench.kept, rests ? "m4" : "m2")
        }
    }

    /// The frames may already be those of the new rows, which nobody saw.
    func testCoveringTheFeedAsRowsComeKeepsTheOldRecord() throws {
        let bench = try bench()
        bench.feed.reader(.scrolled)
        _ = bench.feed.change(from: shown(bench), to: shown(bench, to: 10, isInSight: false), at: bench.place, isOpening: false)
        rest()
        XCTAssertEqual(bench.store.record(for: "a"), old)
    }

    func testAWaitingCaptureIsDroppedWithItsScreenOrItsChat() throws {
        let left = try bench()
        left.feed.reader(.scrolled)
        left.feed.leave()
        rest()
        XCTAssertEqual(left.store.record(for: "a"), old)

        let changed = try bench()
        changed.feed.reader(.scrolled)
        let other = ChatReadingPlace(key: "b", store: changed.store)
        _ = changed.feed.change(from: shown(changed), to: shown(changed, key: "b", isInSight: false), at: other, isOpening: false)
        rest()
        XCTAssertEqual(changed.store.record(for: "a"), old)
        XCTAssertNil(changed.store.record(for: "b"))
    }
}
#endif
