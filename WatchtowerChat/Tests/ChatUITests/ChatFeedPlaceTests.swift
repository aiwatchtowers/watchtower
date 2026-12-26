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

    /// The same chat mounted again (`old == new`: SwiftUI shows a covered feed anew) is an opening, as a feed with no
    /// place is (#3466): its restore runs afresh, so a gesture begun before it is no reader's of this showing. A feed
    /// only covered and shown again is no opening (`ChatFeedGestureTests.testAGestureGoesOnOverAJumpToTheEndInTheSameChat`).
    func testTheSameChatMountedAgainEndsAGestureBegunBeforeIt() throws {
        let bench = try bench()
        XCTAssertFalse(bench.feed.ended(.landed))
        rest()
        let view = try XCTUnwrap(scrollView)
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: view)
        defer { NotificationCenter.default.post(name: NSScrollView.didEndLiveScrollNotification, object: view) }
        XCTAssertTrue(bench.scroll.isScrolledByReader)
        _ = bench.feed.change(from: shown(bench), to: shown(bench), at: bench.place, isOpening: false)
        XCTAssertTrue(bench.scroll.isScrolledByReader, "a change of the same chat leaves the gesture the reader's")
        _ = bench.feed.change(from: shown(bench), to: shown(bench), at: bench.place, isOpening: true)
        XCTAssertFalse(bench.scroll.isScrolledByReader, "mounted again: the gesture is over for it")
    }

    /// The reader's gesture on the Mac took the feed before it got to the place, with no step of its own (momentum left
    /// from the last chat, an end never told): where the feed stands is the opening's, so the record stays until a step
    /// of the reader's, as after the iPhone's finger.
    func testAGestureThatEndsTheLandingKeepsTheRecordUntilTheReadersStep() throws {
        let bench = try bench()
        let view = try XCTUnwrap(scrollView)
        bench.scroll.onReaderScroll = { bench.feed.reader(.scrolled) }
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: view)
        defer { NotificationCenter.default.post(name: NSScrollView.didEndLiveScrollNotification, object: view) }
        var ends: [BottomUpPlace.Landing] = []
        XCTAssertTrue(bench.scroll.show("m2", hidden: 0) { landing in
            ends.append(landing)
            XCTAssertFalse(bench.feed.ended(landing))
        }, "nothing for the caller to bring")
        RunLoop.main.run(until: Date().addingTimeInterval(0.05))
        XCTAssertEqual(ends, [.yielded])
        XCTAssertEqual(bench.scroll.offset, 400, "the feed did not move")
        rest()
        XCTAssertEqual(bench.kept, "m2", "the opening's spot is not the reader's place")
        view.contentView.scroll(to: NSPoint(x: 0, y: 300))
        rest()
        XCTAssertEqual(bench.kept, "m6", "the reader's step is")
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

    // MARK: - The read held above the end (#3456)

    /// A place or a hit holds the read through the landing and while the reader stays above; at the end it goes.
    func testAnOpeningAboveTheEndHoldsTheReadUntilTheEnd() throws {
        for (focus, answer) in [(nil, .place(item: "m2", hidden: 0)), (3, .focus(3))] as [(Int64?, ChatFeedPlace.Answer)] {
            let bench = try bench(focus: focus, expecting: answer)
            XCTAssertTrue(bench.feed.holdsRead, "on its way")
            XCTAssertFalse(bench.feed.ended(.landed))
            XCTAssertTrue(bench.feed.holdsRead, "landed above the end")
            bench.feed.reader(.scrolled)
            XCTAssertTrue(bench.feed.holdsRead, "a step that stays above")
            try XCTUnwrap(scrollView).contentView.scroll(to: .zero)
            XCTAssertFalse(bench.feed.holdsRead, "at the end")
        }
    }

    /// The landing is under way while the feed still stands at its end: that is not the reader reaching it.
    func testTheEndBeforeTheLandingDoesNotReleaseTheRead() throws {
        let bench = try bench()
        try XCTUnwrap(scrollView).contentView.scroll(to: .zero)
        XCTAssertTrue(bench.feed.holdsRead)
        XCTAssertFalse(bench.feed.ended(.landed))
        XCTAssertFalse(bench.feed.holdsRead, "it landed at the end")
    }

    /// No record, or one left at the end with nothing new: the feed opens at its end and holds nothing.
    func testAnOpeningAtTheEndHoldsNoRead() throws {
        for record in [nil, ChatReadingPlaceRecord(item: "m9", hidden: 0, newest: "m9", atEnd: true, savedAt: Date(timeIntervalSince1970: 0))] {
            let bench = try bench()
            bench.feed.leave()
            if let record { bench.store.keep(record, for: "b") }
            var told: [Bool] = []
            bench.feed.onHoldsRead = { told.append($0) }
            let other = ChatReadingPlace(key: "b", store: bench.store)
            XCTAssertEqual(bench.feed.change(from: nil, to: shown(bench, key: "b"), at: other, isOpening: true), .end)
            XCTAssertFalse(bench.feed.holdsRead)
            XCTAssertEqual(told, [false], "the last opening's hold goes")
        }
    }

    /// Pages on their way to the place hold the read; past the 3 s the feed stays at its end, which lets it go.
    func testPagesTowardThePlaceHoldTheReadUntilTheThreeSeconds() throws {
        let (bench, pages) = try askingAtOnce()
        XCTAssertTrue(bench.feed.holdsRead, "the place may still come")
        pages.waitForPage(1)
        clock.advance(3.1)
        _ = bench.feed.change(from: shown(bench, from: 5, hasEarlier: true), to: shown(bench, from: 4, hasEarlier: true),
                              at: bench.place, isOpening: false)
        XCTAssertFalse(bench.feed.holdsRead, "the opening stays at its end")
        pages.answer(.loaded)
    }

    /// Fix round 1 F2: a search hit not among the rows yet (its page is on the way) holds the read while the feed waits at
    /// its end; the host giving the hit up lets it go there.
    func testAHitStillLoadingHoldsTheRead() throws {
        let hit = try bench(focus: 30, expecting: .end)
        try XCTUnwrap(scrollView).contentView.scroll(to: .zero)
        XCTAssertTrue(hit.feed.holdsRead, "the hit may still take the feed up")
        _ = hit.feed.change(from: shown(hit, focus: 30), to: shown(hit, to: 30, focus: 30), at: hit.place, isOpening: false)
        XCTAssertTrue(hit.feed.holdsRead, "on its way to the hit")
        XCTAssertFalse(hit.feed.ended(.landed))
        try XCTUnwrap(scrollView).contentView.scroll(to: NSPoint(x: 0, y: 1))
        try XCTUnwrap(scrollView).contentView.scroll(to: .zero)
        XCTAssertFalse(hit.feed.holdsRead, "the reader is at the end after the hit")

        let given = try bench(focus: 30, expecting: .end)
        try XCTUnwrap(scrollView).contentView.scroll(to: .zero)
        XCTAssertTrue(given.feed.holdsRead)
        _ = given.feed.change(from: shown(given, focus: 30), to: shown(given), at: given.place, isOpening: false)
        XCTAssertFalse(given.feed.holdsRead, "the host gave the hit up, and the feed is at its end")
    }

    /// Fix round 1 F3: the feed covered on its way to the place keeps the read held; its layout at the end while nobody
    /// sees it is not the reader reaching the end.
    func testACoveredFeedAtItsEndKeepsTheReadHeld() throws {
        let bench = try bench()
        XCTAssertTrue(bench.feed.holdsRead)
        _ = bench.feed.change(from: shown(bench), to: shown(bench, isInSight: false), at: bench.place, isOpening: false)
        try XCTUnwrap(scrollView).contentView.scroll(to: .zero)
        XCTAssertTrue(bench.feed.holdsRead, "nobody saw the end")
        _ = bench.feed.change(from: shown(bench, isInSight: false), to: shown(bench), at: bench.place, isOpening: false)
        XCTAssertTrue(bench.feed.holdsRead, "back on its way to the place")
        bench.feed.reader(.jumped)
        XCTAssertFalse(bench.feed.holdsRead, "the reader went to the end in sight")
    }

    /// Fix round 1 F6: the deadline that fires at exactly the 3 s ends the loading too: the 3 s are over at their end.
    func testALoadingIsOverAtExactlyTheThreeSeconds() throws {
        let (bench, pages) = try askingAtOnce()
        var told: [Bool] = []
        bench.feed.onRestoringChanged = { [weak feed = bench.feed] in told.append(feed?.isRestoring == true) }
        pages.waitForPage(1)
        pages.answer(.loaded)
        clock.advance(ChatPlaceRestore.jumpWindow)
        XCTAssertFalse(bench.feed.isRestoring)
        XCTAssertEqual(told, [false])
    }

    /// #3463: the rows toward the place stall (the iPhone's Workchat draws a tail, the full chat never comes). At the 3 s
    /// the feed is no longer on its way, and the host hears it then, not at some later change.
    func testALoadingThatStallsIsOverAtTheThreeSeconds() throws {
        let (bench, pages) = try askingAtOnce()
        var told: [Bool] = []
        bench.feed.onRestoringChanged = { [weak feed = bench.feed] in told.append(feed?.isRestoring == true) }
        pages.waitForPage(1)
        pages.answer(.loaded)
        XCTAssertTrue(bench.feed.isRestoring)
        XCTAssertTrue(bench.feed.holdsRead)
        clock.advance(2.8)
        XCTAssertTrue(bench.feed.isRestoring, "within the 3 s")
        clock.advance(0.3)
        XCTAssertFalse(bench.feed.isRestoring)
        XCTAssertEqual(told, [false])
        XCTAssertFalse(bench.feed.holdsRead, "the opening stays at its end")
        XCTAssertEqual(pages.asked, 1)
    }

    /// The feed left before the 3 s: its deadline tells nothing.
    func testALeftLoadingTellsNothingAtTheThreeSeconds() throws {
        let (bench, pages) = try askingAtOnce()
        var told = 0
        bench.feed.onRestoringChanged = { told += 1 }
        pages.waitForPage(1)
        bench.feed.leave()
        pages.answer(.loaded)
        clock.advance(3.1)
        XCTAssertEqual(told, 0)
    }

    // MARK: - Pages after the 3 s

    /// A host's pages, each answered by hand.
    @MainActor
    private final class Pages {
        private(set) var asked = 0
        private var waiting: [CheckedContinuation<ChatEarlierOutcome, Never>] = []

        func load() async -> ChatEarlierOutcome {
            asked += 1
            return await withCheckedContinuation { waiting.append($0) }
        }

        func answer(_ outcome: ChatEarlierOutcome) {
            waiting.forEach { $0.resume(returning: outcome) }
            waiting = []
            turn()
        }

        /// Answers the page asked for first; the others stay on their way.
        func answerOldest(_ outcome: ChatEarlierOutcome) {
            waiting.removeFirst().resume(returning: outcome)
            turn()
        }

        /// Lets an answer reach the feed.
        func turn() {
            for _ in 0..<5 { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) }
        }

        func waitForPage(_ number: Int, line: UInt = #line) {
            let deadline = Date().addingTimeInterval(10)
            while asked < number, Date() < deadline { turn() }
            XCTAssertEqual(asked, number, line: line)
        }
    }

    /// The place, message 2, is further back than the rows from 6 on; the page before 5 was asked for after the 3 s.
    private func loadingLate() throws -> (bench: Bench, pages: Pages) {
        let bench = try bench()
        bench.feed.leave()
        let pages = Pages()
        bench.feed.loadPage = { await pages.load() }
        XCTAssertEqual(bench.feed.change(from: nil, to: shown(bench, from: 6, hasEarlier: true), at: bench.place, isOpening: true), .end)
        pages.waitForPage(1)
        clock.advance(3.1)
        XCTAssertEqual(bench.feed.change(from: shown(bench, from: 6, hasEarlier: true), to: shown(bench, from: 5, hasEarlier: true),
                                         at: bench.place, isOpening: false), .asUsual)
        pages.answer(.loaded)
        pages.waitForPage(2)
        return (bench, pages)
    }

    func testPagesAfterThreeSecondsStopWhenThePlaceIsLeft() throws {
        let stops: [(String, (Bench) -> Void)] = [
            ("scrolled", { $0.feed.reader(.scrolled) }),
            ("sent", { $0.feed.reader(.sent) }),
            ("typed", { $0.feed.reader(.typed) }),
            ("jumped", { $0.feed.reader(.jumped) }),
            ("15 s at the end", { _ in self.clock.advance(15) }),
            ("another feed of the chat kept its place", { bench in
                bench.store.keep(.init(item: "m8", hidden: 0, newest: "m9", atEnd: false, savedAt: self.clock.date), for: "a")
            }),
            ("the host dropped the place", { $0.feed.forget() })
        ]
        for (why, stop) in stops {
            let (bench, pages) = try loadingLate()
            stop(bench)
            pages.answer(.loaded)
            XCTAssertEqual(pages.asked, 2, why)
            XCTAssertEqual(bench.feed.change(from: shown(bench, from: 5, hasEarlier: true), to: shown(bench, from: 4, hasEarlier: true),
                                             at: bench.place, isOpening: false), .asUsual, why)
            pages.turn()
            XCTAssertEqual(pages.asked, 2, "\(why): nor for new rows")
        }
    }

    /// The page's rows come before its answer: with them there, only the end of the loading keeps the next page back.
    func testPagesAfterThreeSecondsStopWhenTheFeedIsLeftOrCovered() throws {
        for isLeft in [true, false] {
            let (bench, pages) = try loadingLate()
            _ = bench.feed.change(from: shown(bench, from: 5, hasEarlier: true),
                                  to: shown(bench, from: 4, hasEarlier: true, isInSight: isLeft), at: bench.place, isOpening: false)
            if isLeft { bench.feed.leave() }
            pages.answer(.loaded)
            XCTAssertEqual(pages.asked, 2, "left: \(isLeft)")
        }
    }

    /// The other chat loads toward a place of its own: the old chat's answer is not taken for its page's.
    func testAnotherChatTakesNoAnswerOfTheOldOnes() throws {
        let (bench, pages) = try loadingLate()
        let other = ChatReadingPlace(key: "b", store: bench.store)
        bench.store.keep(old, for: "b")
        XCTAssertEqual(bench.feed.change(from: shown(bench, from: 5, hasEarlier: true), to: shown(bench, key: "b", from: 5, hasEarlier: true),
                                         at: other, isOpening: false), .end)
        pages.waitForPage(3)
        _ = bench.feed.change(from: shown(bench, key: "b", from: 5, hasEarlier: true), to: shown(bench, key: "b", from: 4, hasEarlier: true),
                              at: other, isOpening: false)
        pages.answerOldest(.loaded)
        XCTAssertEqual(pages.asked, 3, "its own page has not answered")
        pages.answer(.loaded)
        XCTAssertEqual(pages.asked, 4, "now it has")
    }

    // MARK: - A page asked for and given up in the same update

    func testAPageGivenUpBeforeItIsSentIsNotAskedFor() throws {
        let covered: (Bench) -> Void = { bench in
            _ = bench.feed.change(from: self.shown(bench, from: 5, hasEarlier: true),
                                  to: self.shown(bench, from: 5, hasEarlier: true, isInSight: false), at: bench.place, isOpening: false)
        }
        let ends: [(String, (Bench) -> Void)] = [
            ("scrolled", { $0.feed.reader(.scrolled) }),
            ("typed", { $0.feed.reader(.typed) }),
            ("left", { $0.feed.leave() }),
            ("covered", covered)
        ]
        for (why, end) in ends {
            let (bench, pages) = try askingAtOnce()
            end(bench)
            pages.turn()
            XCTAssertEqual(pages.asked, 0, why)
        }
    }

    /// The feed left and opened again at once: only the new opening's page goes out.
    func testAnOpeningsUnsentPageDoesNotGoOutForTheNextOne() throws {
        let (bench, pages) = try askingAtOnce()
        bench.feed.leave()
        XCTAssertEqual(bench.feed.change(from: nil, to: shown(bench, from: 5, hasEarlier: true), at: bench.place, isOpening: true), .end)
        pages.waitForPage(1)
        pages.turn()
        XCTAssertEqual(pages.asked, 1)
        _ = bench.feed.change(from: shown(bench, from: 5, hasEarlier: true), to: shown(bench, from: 4, hasEarlier: true),
                              at: bench.place, isOpening: false)
        pages.answer(.loaded)
        XCTAssertEqual(pages.asked, 2, "and its loading goes on")
    }

    /// The opening asked for its first page, and nothing has run since.
    private func askingAtOnce() throws -> (bench: Bench, pages: Pages) {
        let bench = try bench()
        bench.feed.leave()
        let pages = Pages()
        bench.feed.loadPage = { await pages.load() }
        XCTAssertEqual(bench.feed.change(from: nil, to: shown(bench, from: 5, hasEarlier: true), at: bench.place, isOpening: true), .end)
        return (bench, pages)
    }

    /// The 15 s ended while the feed was being laid out: its capture waits a moment more, the pages do not.
    func testNoPageIsAskedForBetweenTheFifteenSecondsAndTheirCapture() throws {
        let (bench, pages) = try loadingLate()
        // They count from the opening, 3.1 s ago.
        clock.advance(11.8)
        let rows = shown(bench, from: 5, hasEarlier: true)
        XCTAssertEqual(bench.feed.change(from: rows, to: rows, at: bench.place, isOpening: false), .asUsual)
        clock.advance(0.15)
        XCTAssertEqual(bench.store.record(for: "a"), old, "not captured yet")
        _ = bench.feed.change(from: rows, to: shown(bench, from: 4, hasEarlier: true), at: bench.place, isOpening: false)
        pages.answer(.loaded)
        XCTAssertEqual(pages.asked, 2)
        rest()
        XCTAssertEqual(bench.kept, "m5")
    }

    /// A gesture begun in the last chat goes on in this one, which stays at its end after a restore that did not reach
    /// its place. Its steps are put back: they move nothing, so they neither end the 15 s at the end nor change the
    /// record. Its own report never left (`BottomUpPlace.noteUnclaimed`).
    func testAStepOfALeftoverGestureLeavesTheStayAndTheRecord() throws {
        let (bench, pages) = try loadingLate()
        let view = try XCTUnwrap(scrollView)
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: view)
        bench.scroll.newOpening()
        for step in [380, 360] as [CGFloat] {
            view.contentView.scroll(to: NSPoint(x: 0, y: step))
            NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: view)
            XCTAssertEqual(bench.scroll.offset, 400, "put back")
            pages.turn()
        }
        rest()
        XCTAssertEqual(bench.store.record(for: "a"), old)
        clock.advance(14)
        XCTAssertEqual(bench.kept, "m5", "the 15 s at the end ran on and replaced it")
        pages.answer(.loaded)
    }

    /// #3462: the feed landed and the keeper captured where it stands (m5), not the opening's row (m2). The tower's rows
    /// then leave both out, and the pages toward the place come after the 3 s: they look for the record the keeper
    /// holds, so the one that brings m5 back ends the loading and m5 stays the record.
    func testLatePagesLookForTheRecordCapturedBeforeTheyStarted() throws {
        let bench = try bench()
        XCTAssertFalse(bench.feed.ended(.landed))
        rest()
        XCTAssertEqual(bench.kept, "m5", "captured after the landing")
        let pages = Pages()
        bench.feed.loadPage = { await pages.load() }
        // Rows written before the opening, the place's out of them.
        XCTAssertEqual(bench.feed.change(from: shown(bench), to: shown(bench, from: 7, to: 12, hasEarlier: true), at: bench.place,
                                         isOpening: false), .end)
        pages.waitForPage(1)
        clock.advance(3.1)
        XCTAssertEqual(bench.feed.change(from: shown(bench, from: 7, to: 12, hasEarlier: true),
                                         to: shown(bench, from: 5, to: 12, hasEarlier: true), at: bench.place, isOpening: false), .asUsual)
        pages.answer(.loaded)
        pages.turn()
        XCTAssertEqual(pages.asked, 1, "m5 is among the rows")
        clock.advance(15)
        XCTAssertEqual(bench.kept, "m5")
    }

    func testAPageThatBringsThePlaceAfterThreeSecondsMovesNothing() throws {
        let (bench, pages) = try loadingLate()
        XCTAssertEqual(bench.feed.change(from: shown(bench, from: 5, hasEarlier: true), to: shown(bench, hasEarlier: true),
                                         at: bench.place, isOpening: false), .asUsual)
        XCTAssertFalse(bench.feed.isLanding)
        pages.answer(.loaded)
        XCTAssertEqual(pages.asked, 2)
        rest()
        XCTAssertEqual(bench.store.record(for: "a"), old)
        clock.advance(15)
        XCTAssertEqual(bench.kept, "m5", "15 s at the end replace it")
    }
}
#endif
