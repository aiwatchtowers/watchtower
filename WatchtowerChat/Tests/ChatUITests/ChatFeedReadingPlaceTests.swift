#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A chat opens at the place where its reader left it, over a real store. "The same text" is the same row at the same
/// height in the window, within 2 pt.
@MainActor
final class ChatFeedReadingPlaceTests: HostedFeedTestCase {
    private var hand = ManualSchedule()
    private var suites: [String] = []

    override func tearDown() {
        suites.forEach { UserDefaults().removePersistentDomain(forName: $0) }
        suites = []
        super.tearDown()
    }

    // MARK: - The bench

    /// The fixtures' messages are written an hour before the tests' time.
    private var now: Date { ChatUIFixtures.date.addingTimeInterval(3_600 + hand.date.timeIntervalSince1970) }

    private var clock: ChatPlaceClock {
        ChatPlaceClock(schedule: hand.schedule) { [hand] in
            ChatUIFixtures.date.addingTimeInterval(3_600 + hand.date.timeIntervalSince1970)
        }
    }

    private func makeStore() throws -> ChatReadingPlaceStore {
        let name = "ChatFeedReadingPlaceTests.\(UUID().uuidString)"
        suites.append(name)
        return ChatReadingPlaceStore(defaults: try XCTUnwrap(UserDefaults(suiteName: name)), scope: "test", schedule: hand.schedule)
    }

    private func source(_ messages: [ChatFeed.Message], _ store: ChatReadingPlaceStore?, key: String = "a") -> Source {
        let source = Source()
        source.messages = messages
        source.clock = clock
        source.readingPlace = store.map { ChatReadingPlace(key: key, store: $0) }
        source.onFocusApplied = { [weak source] in source?.focus = nil }
        return source
    }

    private func open(_ source: Source, _ follow: Follow = .anchored) throws -> Hosted {
        let frames = Frames()
        return try host(Feed(source: source, follow: follow, frames: frames), source: source, frames: frames)
    }

    /// The host takes the feed off the screen for good.
    private func close(_ feed: Hosted) {
        feed.window.contentView = NSView()
        settle()
    }

    /// The feed is laid out and its keeper has had the time to note where it is.
    private func rest() {
        settle()
        hand.advance(5)
        settle()
    }

    /// Written after the feed opened.
    private func live(_ id: Int64, lines: Int = 1) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: "assistant", text: Self.reply(id, lines: lines).text, status: "complete",
                         createdAt: now.addingTimeInterval(1))
    }

    private func assertTop(_ id: String, _ top: CGFloat, in feed: Hosted, _ why: String = "", line: UInt = #line) throws {
        XCTAssertEqual(try XCTUnwrap(feed.top(id), "\(id) is not laid out \(why)", line: line), top, accuracy: 2, why, line: line)
    }

    /// Sixty short messages and a reader 600 pt above the end, whose place is kept: the topmost row and its height.
    private func leaveAbove(_ feed: Hosted) throws -> (id: String, top: CGFloat) {
        scroll(feed, up: 600)
        rest()
        return try topmost(feed)
    }

    private func topmost(_ feed: Hosted) throws -> (id: String, top: CGFloat) {
        let shown = shown(feed, from: 0, to: 600)
        let first = try XCTUnwrap(shown.min { $0.value.minY < $1.value.minY })
        return (first.key, first.value.minY)
    }

    private func go(_ feed: Hosted, to offset: CGFloat) { scroll(feed, up: offset - feed.fromEnd) }

    private func isFollowing(_ feed: Hosted) throws -> Bool {
        setScreenReader(true)
        defer { setScreenReader(false) }
        settle()
        return try jumpButton(in: feed) == nil
    }

    // MARK: - Opening

    func testAChatOpensAtTheSameTextInsideALongAnswer() throws {
        let store = try makeStore()
        let messages = Self.messages(1...9) + [Self.reply(10, lines: 400), ChatUIFixtures.message(11, role: "user", text: "Next")]
        let first = try open(source(messages, store))
        let (answer, next) = (try XCTUnwrap(first.top("m10")), try XCTUnwrap(first.frames.byID["m11"]))
        scroll(first, up: (next.minY - answer) / 2)
        rest()
        let top = try XCTUnwrap(first.top("m10"))
        XCTAssertLessThan(top, -1_000, "in the middle of the answer")
        close(first)
        let again = try open(source(messages, store))
        try assertTop("m10", top, in: again)
        XCTAssertFalse(try isFollowing(again), "\"Jump to latest\" shows")
    }

    func testAPlaceInTheGapBetweenTwoRowsOpensAtTheSameText() throws {
        for follow in [Follow.anchored, .embedded] {
            let store = try makeStore()
            let first = try open(source(Self.messages(1...60), store), follow)
            let row = try leaveAbove(first)
            // The gap above the row is wider than this.
            let viewTop = first.window.frame.height - (first.window.contentView?.frame.height ?? 0)
            scroll(first, up: viewTop + 6 - row.top)
            rest()
            let top = try XCTUnwrap(first.top(row.id))
            XCTAssertEqual(top, viewTop + 6, accuracy: 1)
            XCTAssertEqual(store.record(for: "a")?.item, row.id, "\(follow): the view's top is in the gap above it")
            close(first)
            try assertTop(row.id, top, in: try open(source(Self.messages(1...60), store), follow), "\(follow)")
        }
    }

    func testTheFirstFrameIsAlreadyAtThePlace() throws {
        let long = Self.messages(1...9) + [Self.reply(10, lines: 400), ChatUIFixtures.message(11, role: "user", text: "Next")]
        for (messages, up) in [(long, CGFloat(3_000)), (Self.messages(1...200), 5_000)] {
            let store = try makeStore()
            let first = try open(source(messages, store))
            scroll(first, up: up)
            rest()
            let record = try XCTUnwrap(store.record(for: "a"))
            let offset = first.fromEnd
            let top = try XCTUnwrap(first.top(record.item))
            let drawn = shown(first, from: -10, to: 560)
            close(first)

            // One layout and one drawing, with nothing the main queue would add.
            let frames = Frames()
            let source = source(messages, store)
            let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled],
                                  backing: .buffered, defer: true)
            window.isReleasedWhenClosed = false
            windows.append(window)
            let view = NSHostingView(rootView: Feed(source: source, follow: .anchored, frames: frames))
            window.contentView = view
            view.layoutSubtreeIfNeeded()
            window.displayIfNeeded()
            let feed = Hosted(source: source, frames: frames, window: window, scroll: try XCTUnwrap(Self.scrollView(in: view)))
            XCTAssertGreaterThan(feed.fromEnd, 0, "not at the end")
            try assertTop(record.item, top, in: feed, "up \(up), was \(offset) now \(feed.fromEnd)")
            let shownNow = shown(feed, from: -10, to: 560)
            XCTAssertEqual(Set(shownNow.keys), Set(drawn.keys), "the same rows are drawn")
        }
    }

    func testAnUnchangedChatLeftAtTheEndOpensAtTheEnd() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        rest()
        XCTAssertEqual(store.record(for: "a")?.atEnd, true)
        close(first)
        let again = try open(source(Self.messages(1...60), store))
        XCTAssertEqual(again.fromEnd, 0, accuracy: 1)
        again.source.messages.append(live(61, lines: 20))
        settle()
        XCTAssertEqual(again.fromEnd, 0, accuracy: 1, "it follows")
    }

    /// Decision 455 (#3456): a chat that opens above its end, over a reply the reader has not seen, keeps that reply
    /// unread until the reader reaches the end; one that opens at its end lets it be read at once.
    func testAChatOpenedAboveANewReplyHoldsTheReadUntilTheEnd() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        _ = try leaveAbove(first)
        close(first)
        var holds: [Bool] = []
        let above = source(Self.messages(1...60) + [Self.reply(61, lines: 1)], store)
        above.onReadHold = { holds.append($0) }
        let again = try open(above)
        rest()
        XCTAssertGreaterThan(again.fromEnd, 100, "at the place")
        XCTAssertEqual(holds.last, true, "the new reply stays unread")
        scroll(again, up: 200)
        rest()
        XCTAssertEqual(holds.last, true, "still above the end")
        go(again, to: 0)
        rest()
        XCTAssertEqual(holds.last, false, "read at the end")
        close(again)

        let atEnd = try makeStore()
        let left = try open(source(Self.messages(1...60), atEnd))
        rest()
        close(left)
        var endHolds: [Bool] = []
        let end = source(Self.messages(1...60), atEnd)
        end.onReadHold = { endHolds.append($0) }
        let opened = try open(end)
        rest()
        XCTAssertEqual(opened.fromEnd, 0, accuracy: 1)
        XCTAssertFalse(endHolds.contains(true), "an opening at the end is read at once")
    }

    func testAnAnswerThatGrewOpensAtTheTextLastSeen() throws {
        let store = try makeStore()
        let messages = Self.messages(1...59)
        let writing = source(messages + [Self.reply(60, lines: 100)], store)
        writing.isTurnRunning = true
        let first = try open(writing)
        rest()
        XCTAssertEqual(first.fromEnd, 0, accuracy: 1)
        let top = try XCTUnwrap(first.top("m60"))
        close(first)
        let again = try open(source(messages + [Self.reply(60, lines: 200)], store))
        try assertTop("m60", top, in: again)
    }

    func testHiddenPointsAreClampedToAShorterRow() throws {
        let store = try makeStore()
        store.keep(ChatReadingPlaceRecord(item: "m30", hidden: 900, newest: "m60", atEnd: false, savedAt: now), for: "a")
        store.keep(ChatReadingPlaceRecord(item: "m60", hidden: 900, newest: "m60", atEnd: false, savedAt: now), for: "b")
        let middle = try open(source(Self.messages(1...60), store))
        let next = try XCTUnwrap(middle.top("m31"))
        // The window's title bar is above the view.
        let viewTop = middle.window.frame.height - (middle.window.contentView?.frame.height ?? 0)
        XCTAssertGreaterThanOrEqual(next, viewTop - 1)
        XCTAssertLessThan(next, viewTop + 40, "the row's end is at the view's top")
        let last = try open(source(Self.messages(1...60), store, key: "b"))
        XCTAssertEqual(last.fromEnd, 0, accuracy: 1)
    }

    func testAFeedBuiltAnewReturns() throws {
        for follow in [Follow.anchored, .embedded, .none] {
            let store = try makeStore()
            let first = try open(source(Self.messages(1...60), store), follow)
            let place = try leaveAbove(first)
            close(first)
            let again = try open(source(Self.messages(1...60), store), follow)
            try assertTop(place.id, place.top, in: again, "\(follow)")
        }
    }

    func testASwitchAwayAndBackReturns() throws {
        let store = try makeStore()
        let chatA = Self.messages(1...60)
        let chatB = Self.messages(101...160)
        let feed = try open(source(chatA, store))
        let place = try leaveAbove(feed)
        func show(_ messages: [ChatFeed.Message], conversation: Int64, key: String) {
            feed.source.conversation = conversation
            feed.source.messages = messages
            feed.source.readingPlace = ChatReadingPlace(key: key, store: store)
            rest()
        }
        show(chatB, conversation: 2, key: "b")
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "a chat never read opens at its end")
        XCTAssertEqual(store.record(for: "b")?.newest, "m160", "the other chat has a place of its own")
        show(chatA, conversation: 1, key: "a")
        try assertTop(place.id, place.top, in: feed)
        // The same chat in another feed.
        let other = try open(source(chatA, store))
        try assertTop(place.id, place.top, in: other)
    }

    /// Two feeds show one chat: the one that comes back into sight goes where the other was read last.
    func testAReturnGoesToThePlaceKeptMeanwhile() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        _ = try leaveAbove(first)
        first.source.isInSight = false
        settle()
        let second = try open(source(Self.messages(1...60), store))
        scroll(second, up: 500)
        rest()
        let place = try topmost(second)
        let kept = try XCTUnwrap(store.record(for: "a"))
        first.source.isInSight = true
        settle()
        try assertTop(place.id, place.top, in: first)
        rest()
        XCTAssertEqual(store.record(for: "a")?.item, kept.item)
        // And the first feed is the reader's again: what it shows is kept.
        scroll(first, up: 300)
        rest()
        XCTAssertNotEqual(store.record(for: "a")?.item, kept.item)
    }

    // MARK: - Missed rows

    func testMissedRowsThatComeAfterTheOpeningGoBelowThePlace() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        rest()
        close(first)
        let again = try open(source(Self.messages(1...60), store))
        let place = try topmost(again)
        hand.advance(60)
        again.source.messages.append(Self.reply(61, lines: 30))
        settle()
        try assertTop(place.id, place.top, in: again, "a minute late")
    }

    // MARK: - A search hit

    func testASearchHitWinsOnce() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        let place = try leaveAbove(first)
        close(first)
        let hit = source(Self.messages(1...60), store)
        hit.focus = 20
        var applied = 0
        hit.onFocusApplied = { [weak hit] in applied += 1; hit?.focus = nil }
        let feed = try open(hit)
        XCTAssertNotNil(shown(feed, from: 0, to: 600)["m20"], "the hit is on screen")
        XCTAssertEqual(applied, 1)
        hit.isInSight = false
        settle()
        hit.isInSight = true
        settle()
        XCTAssertEqual(applied, 1)
        try assertTop(place.id, place.top, in: feed, "nothing was captured at the hit")
    }

    func testASearchHitThatLoadsLateWinsOverThePlace() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(41...100), store))
        _ = try leaveAbove(first)
        close(first)
        let record = try XCTUnwrap(store.record(for: "a"))
        let hit = source(Self.messages(41...100), store)
        hit.focus = 10
        var applied = 0
        hit.onFocusApplied = { [weak hit] in applied += 1; hit?.focus = nil }
        let feed = try open(hit)
        rest()
        XCTAssertEqual(applied, 0, "it waits for its row")
        XCTAssertEqual(store.record(for: "a"), record, "the wait keeps nothing")
        hit.messages = Self.messages(1...100)
        settle()
        XCTAssertEqual(applied, 1)
        XCTAssertNotNil(shown(feed, from: 0, to: 600)["m10"], "the hit is on screen")
        rest()
        let top = try topmost(feed)
        close(feed)
        let again = try open(source(Self.messages(1...100), store))
        try assertTop(top.id, top.top, in: again, "from then on it is the place")
    }

    func testTheNextReturnAfterAFocusGivenUpRestoresThePlace() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(41...100), store))
        let place = try leaveAbove(first)
        close(first)
        let waiting = source(Self.messages(41...100), store)
        waiting.focus = 10
        waiting.onFocusAbandoned = { [weak waiting] in waiting?.focus = nil }
        let feed = try open(waiting)
        waiting.edits += 1
        rest()
        XCTAssertNil(waiting.focus)
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        waiting.isInSight = false
        settle()
        waiting.isInSight = true
        settle()
        try assertTop(place.id, place.top, in: feed)
    }

    func testASearchHitInAnOpenChatIsShown() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        var applied = 0
        feed.source.onFocusApplied = { [weak source = feed.source] in applied += 1; source?.focus = nil }
        feed.source.focus = 20
        settle()
        XCTAssertNotNil(shown(feed, from: 0, to: 600)["m20"])
        XCTAssertEqual(applied, 1)
    }

    /// #3460: the hit is the host's until its row lands. Covered on the way, the feed lands nowhere, so the hit stays
    /// and the return goes to it, not to the place from before.
    func testASearchHitCoveredBeforeItLandsIsKept() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        let place = try leaveAbove(first)
        close(first)
        let hit = source(Self.messages(1...60), store)
        var applied = 0
        hit.onFocusApplied = { [weak hit] in applied += 1; hit?.focus = nil }
        let feed = try open(hit)
        try assertTop(place.id, place.top, in: feed)
        hit.focus = 20
        // The jump is issued and its landing not yet checked: the check waits for the run loop.
        feed.window.contentView?.layoutSubtreeIfNeeded()
        hit.isInSight = false
        settle()
        XCTAssertEqual(applied, 0, "it never landed")
        XCTAssertEqual(hit.focus, 20)
        hit.isInSight = true
        settle()
        XCTAssertNotNil(shown(feed, from: 0, to: 600)["m20"], "the return goes to the hit")
        XCTAssertEqual(applied, 1)
    }

    /// Fix round 1 F1 (#3460): only a cover keeps a hit whose landing is under way. A send, Jump to latest or the
    /// reader's gesture (fix round 2 G3, G4) ends the landing, and the hit is let go with it: the next showing stays
    /// where the reader went, not at the hit. A landing the reader's gesture took is given up, not applied.
    func testAHitWhoseLandingTheReaderEndedIsLetGo() throws {
        let acts: [(String, (Hosted) -> Void)] = [
            ("send", { $0.source.ownSends += 1 }),
            ("jump", { $0.source.jumpToEnd += 1 }),
            ("gesture", { feed in
                // A step of the reader's gesture, told by its live-scroll notice, while the jump to the row is under way.
                let clip = feed.scroll.contentView
                NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: feed.scroll)
                clip.scroll(to: NSPoint(x: 0, y: max(0, clip.bounds.origin.y - 300)))
                NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: feed.scroll)
                feed.scroll.reflectScrolledClipView(clip)
                NotificationCenter.default.post(name: NSScrollView.didEndLiveScrollNotification, object: feed.scroll)
            })
        ]
        for (name, act) in acts {
            let store = try makeStore()
            let first = try open(source(Self.messages(1...60), store))
            _ = try leaveAbove(first)
            close(first)
            let hit = source(Self.messages(1...60), store)
            var applied = 0
            hit.onFocusApplied = { [weak hit] in applied += 1; hit?.focus = nil }
            hit.onFocusAbandoned = { [weak hit] in hit?.focus = nil }
            let feed = try open(hit)
            hit.focus = 20
            // The jump is issued and its landing not yet checked.
            feed.window.contentView?.layoutSubtreeIfNeeded()
            act(feed)
            settle()
            XCTAssertNil(hit.focus, "\(name): the hit is let go")
            if name == "gesture" { XCTAssertEqual(applied, 0, "the reader's gesture gives the hit up") }
            let left = feed.fromEnd
            hit.isInSight = false
            settle()
            hit.isInSight = true
            settle()
            if name == "gesture" {
                XCTAssertEqual(feed.fromEnd, left, accuracy: 1, "gesture: the return stays where the reader took it")
            } else {
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(name): the return stays at the end")
            }
        }
    }

    func testThePagersFocusIsNotASearchHit() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        let place = try leaveAbove(first)
        close(first)
        let record = try XCTUnwrap(store.record(for: "a"))
        let paged = source(Self.messages(1...60), store)
        paged.focusIsPager = true
        paged.focus = 20
        let feed = try open(paged)
        try assertTop(place.id, place.top, in: feed)
        rest()
        XCTAssertEqual(store.record(for: "a")?.item, record.item)
        XCTAssertEqual(try XCTUnwrap(store.record(for: "a")).hidden, record.hidden, accuracy: 1)
    }

    func testAFocusTheReaderLeftIsGivenUp() throws {
        let acts: [(String, (Hosted) throws -> Void)] = [
            ("scroll", { self.step($0, up: 300) }),
            ("send", { $0.source.ownSends += 1 }),
            ("typed letter", { $0.source.edits += 1 }),
            ("jump", { $0.source.jumpToEnd += 1 })
        ]
        for (name, act) in acts {
            let store = try makeStore()
            let first = try open(source(Self.messages(41...100), store))
            let place = try leaveAbove(first)
            close(first)
            let record = try XCTUnwrap(store.record(for: "a"))
            let waiting = source(Self.messages(41...100), store)
            waiting.focus = 10
            var abandoned = 0
            waiting.onFocusAbandoned = { abandoned += 1 }
            waiting.onFocusApplied = { XCTFail("\(name): the hit was given up") }
            let feed = try open(waiting)
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(name): it waits at the end")
            try act(feed)
            settle()
            XCTAssertEqual(abandoned, 1, name)
            let before = try topmost(feed)
            waiting.messages = Self.messages(1...100)
            rest()
            try assertTop(before.id, before.top, in: feed, "\(name): a late page moves nothing")
            XCTAssertEqual(abandoned, 1, name)
            XCTAssertEqual(store.record(for: "a"), record, "\(name): the old place stands")
            close(feed)
            let again = try open(source(Self.messages(41...100), store))
            try assertTop(place.id, place.top, in: again, name)
        }
    }

    // MARK: - Out of sight

    func testOutOfSightNothingMovesAndNothingIsKept() throws {
        for up in [CGFloat(0), 600] {
            let store = try makeStore()
            let feed = try open(source(Self.messages(1...60), store))
            if up > 0 { scroll(feed, up: up) }
            rest()
            let place = try topmost(feed)
            let record = try XCTUnwrap(store.record(for: "a"))
            feed.source.isInSight = false
            settle()
            feed.source.messages.append(live(61, lines: 20))
            rest()
            try assertTop(place.id, place.top, in: feed, "up \(up): a new row")
            feed.source.messages.append(live(62, lines: 20))
            feed.source.live = 62
            feed.source.isTurnRunning = true
            rest()
            try assertTop(place.id, place.top, in: feed, "up \(up): a started turn")
            XCTAssertEqual(store.record(for: "a"), record)
            feed.source.isInSight = true
            settle()
            try assertTop(place.id, place.top, in: feed, "up \(up): back in sight")
        }
    }

    /// The page a reader asked for comes when nobody sees the feed: their text holds by itself, so the pager's focus is
    /// answered there and then, and is no jump on the return.
    func testThePagersFocusOutOfSightIsLetGo() throws {
        for wasInSight in [false, true] {
            let store = try makeStore()
            let feed = try open(source(Self.messages(41...100), store))
            feed.source.focusIsPager = true
            feed.source.hasOrderedIDs = false
            var applied = 0
            feed.source.onFocusApplied = { [weak source = feed.source] in applied += 1; source?.focus = nil }
            let place = try leaveAbove(feed)
            if !wasInSight {
                feed.source.isInSight = false
                settle()
            }
            feed.source.isInSight = false
            feed.source.messages = Self.messages(1...100)
            feed.source.focus = 41
            rest()
            XCTAssertEqual(applied, 1)
            try assertTop(place.id, place.top, in: feed, "the page came")
            feed.source.isInSight = true
            rest()
            try assertTop(place.id, place.top, in: feed, "back in sight")
            feed.source.messages.append(live(101))
            rest()
            try assertTop(place.id, place.top, in: feed, "a later row")
            XCTAssertEqual(applied, 1)
        }
    }

    /// A chat is built before its window is known to be in view, so it goes to its end twice. The reader's first step up
    /// (a Page Up, a wheel's click) is theirs all the same.
    func testTheFirstStepAfterTheChatCameIntoSightIsKept() throws {
        let source = source(Self.messages(1...60), try makeStore())
        source.isInSight = false
        let feed = try open(source)
        source.isInSight = true
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        scroll(feed, up: 120)
        settle()
        XCTAssertEqual(feed.fromEnd, 120, accuracy: 1)
    }

    func testJumpToTheEndOutOfSightDropsThePlace() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        _ = try leaveAbove(feed)
        feed.source.isInSight = false
        settle()
        feed.source.jumpToEnd += 1
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        feed.source.messages.append(live(61, lines: 30))
        settle()
        feed.source.isInSight = true
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "it opens at the end")
    }

    /// The host shows the feed and asks for its end in one update.
    func testAJumpThatComesWithTheReturnGoesToTheEnd() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        _ = try leaveAbove(feed)
        feed.source.isInSight = false
        settle()
        feed.source.isInSight = true
        feed.source.jumpToEnd += 1
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
    }

    /// The chat closes before anything is captured at the end: the place the reader was led away from is gone.
    func testAJumpThatComesWithTheReturnDropsThePlace() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        _ = try leaveAbove(feed)
        feed.source.isInSight = false
        settle()
        feed.source.isInSight = true
        feed.source.jumpToEnd += 1
        settle()
        close(feed)
        let again = try open(source(Self.messages(1...60), store))
        XCTAssertEqual(again.fromEnd, 0, accuracy: 1)
    }

    func testAnOwnSendOutOfSightDropsThePlace() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        _ = try leaveAbove(feed)
        feed.source.isInSight = false
        settle()
        feed.source.ownSends += 1
        feed.source.messages.append(live(61))
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        feed.source.isInSight = true
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "it opens at the end")
    }

    /// The host takes the feed off the screen and puts the same one back, with its state.
    func testTheSameFeedShownAgainReturns() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        let view = try XCTUnwrap(feed.window.contentView)
        let place = try leaveAbove(feed)
        close(feed)
        feed.source.messages.append(Self.reply(61, lines: 30))
        rest()
        XCTAssertEqual(store.record(for: "a")?.newest, "m60", "nothing is kept off screen")
        feed.window.contentView = view
        settle()
        try assertTop(place.id, place.top, in: feed)
        rest()
        XCTAssertEqual(store.record(for: "a")?.newest, "m61", "its place is kept again")
        // With nothing new no change of the chat tells the feed that it is back.
        close(feed)
        rest()
        feed.window.contentView = view
        settle()
        let record = store.record(for: "a")
        scroll(feed, up: 400)
        rest()
        XCTAssertNotEqual(store.record(for: "a")?.item, record?.item, "the reader's next place is kept too")
    }

    // MARK: - The landing

    /// A pane that slides open has no height when its feed is mounted.
    func testAFeedWithNoHeightYetOpensAtThePlaceOnceItHasOne() throws {
        let store = try makeStore()
        let first = try open(source(Self.messages(1...60), store))
        let place = try leaveAbove(first)
        let record = try XCTUnwrap(store.record(for: "a"))
        close(first)
        let feed = try openWithNoHeight(source(Self.messages(1...60), store))
        rest()
        XCTAssertEqual(store.record(for: "a"), record, "there is nothing to keep yet")
        feed.window.setContentSize(NSSize(width: 800, height: 600))
        rest()
        try assertTop(place.id, place.top, in: feed)
        let after = try XCTUnwrap(store.record(for: "a"))
        XCTAssertEqual(after.item, record.item)
        XCTAssertEqual(after.hidden, record.hidden, accuracy: 2)
        scroll(feed, up: 300)
        rest()
        XCTAssertNotEqual(store.record(for: "a")?.item, record.item, "the reader's place is kept as ever")
    }

    func testARowThatGoesDuringTheLandingLeavesTheFeedAtItsEnd() throws {
        let store = try makeStore()
        store.keep(ChatReadingPlaceRecord(item: "m30", hidden: 0, newest: "m60", atEnd: false, savedAt: now), for: "a")
        let feed = try openWithNoHeight(source(Self.messages(1...60), store))
        feed.source.messages.removeAll { $0.id == 30 }
        settle()
        feed.window.setContentSize(NSSize(width: 800, height: 600))
        rest()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        XCTAssertTrue(try isFollowing(feed))
        XCTAssertEqual(store.record(for: "a")?.atEnd, true)
    }

    func testAnOwnSendEndsALandingThatWaitsForItsHeight() throws {
        let store = try makeStore()
        store.keep(ChatReadingPlaceRecord(item: "m30", hidden: 0, newest: "m60", atEnd: false, savedAt: now), for: "a")
        let feed = try openWithNoHeight(source(Self.messages(1...60), store))
        feed.source.ownSends += 1
        settle()
        feed.window.setContentSize(NSSize(width: 800, height: 600))
        rest()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        XCTAssertEqual(store.record(for: "a")?.atEnd, true, "captures go on")
    }

    private func openWithNoHeight(_ source: Source) throws -> Hosted {
        let frames = Frames()
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 0), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        windows.append(window)
        let view = NSHostingView(rootView: Feed(source: source, follow: .anchored, frames: frames))
        view.sizingOptions = []
        window.contentView = view
        window.setContentSize(NSSize(width: 800, height: 0))
        settle()
        let scroll = try XCTUnwrap(Self.scrollView(in: view))
        XCTAssertEqual(scroll.contentView.bounds.height, 0, "the bench")
        return Hosted(source: source, frames: frames, window: window, scroll: scroll)
    }

    // MARK: - The footer

    /// With the newest row more than two views away it is in the lazy stack, which does not lay it out.
    func testAReaderDeepInATallStackOfCardsStaysThere() throws {
        for count in [8, 20] {
            let store = try makeStore()
            let carded = source(Self.messages(1...60), store)
            carded.footer = (0..<count).map { Line(id: "card\($0)", height: 400) }
            let feed = try open(carded, .embedded)
            let height = CGFloat(count) * 400
            go(feed, to: height + 600)
            // The first big step out of a tall footer may not take.
            go(feed, to: height + 600)
            XCTAssertEqual(feed.fromEnd, height + 600, accuracy: 100, "the bench")
            rest()
            XCTAssertNotEqual(store.record(for: "a")?.item, "m60")
            go(feed, to: 900)
            // Any change draws the feed anew, and the newest row goes into the lazy stack.
            carded.isTurnRunning = true
            settle()
            carded.isTurnRunning = false
            settle()
            go(feed, to: 800)
            rest()
            XCTAssertNil(feed.top("m60"), "the bench: the newest row is not laid out")
            XCTAssertEqual(store.record(for: "a")?.item, "m60", "\(count) cards: the end of the newest row")
            let offset = feed.fromEnd
            carded.isInSight = false
            settle()
            carded.isInSight = true
            rest()
            XCTAssertEqual(feed.fromEnd, offset, accuracy: 2, "\(count) cards: nothing came, nothing moves")
            carded.isInSight = false
            settle()
            carded.messages.append(live(61, lines: 3))
            settle()
            carded.isInSight = true
            settle()
            let viewTop = feed.window.frame.height - (feed.window.contentView?.frame.height ?? 0)
            XCTAssertEqual(try XCTUnwrap(feed.top("m61")), viewTop, accuracy: 40, "\(count) cards: the missed row is at the top")
        }
    }

    func testTheEndOfALongAnswerInTheFooterIsFollowedAgain() throws {
        let store = try makeStore()
        let writing = source(Self.messages(1...60), store)
        writing.footer = [Line(id: "m61", height: 2_400)]
        writing.liveReplyName = "m61"
        writing.isTurnRunning = true
        let feed = try open(writing, .embedded)
        go(feed, to: 300)
        XCTAssertFalse(try isFollowing(feed))
        go(feed, to: 0)
        XCTAssertTrue(try isFollowing(feed), "no \"Jump to latest\" at the end")
        writing.footer = [Line(id: "m61", height: 2_600)]
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "it follows")
        rest()
        XCTAssertEqual(store.record(for: "a")?.atEnd, false, "the answer is still being written")
        writing.isInSight = false
        settle()
        writing.isInSight = true
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        XCTAssertTrue(try isFollowing(feed), "also after a return to that end")
    }

    /// #3459: Workchat's entries come before the session's state. Until the screen knows whether a turn runs, the
    /// newest row may still be written: the end is not kept over it, also when the chat closes meanwhile.
    func testNoEndIsKeptBeforeTheTurnIsKnown() throws {
        let store = try makeStore()
        let entries = source(Self.messages(1...60), store)
        entries.isTurnKnown = false
        let feed = try open(entries)
        rest()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        XCTAssertEqual(store.record(for: "a")?.atEnd, false, "the newest row may be half written")
        XCTAssertEqual(store.record(for: "a")?.newest, "m60")
        entries.isTurnRunning = true
        entries.isTurnKnown = true
        rest()
        XCTAssertEqual(store.record(for: "a")?.atEnd, false, "it is: a turn runs")
        entries.isTurnRunning = false
        rest()
        XCTAssertEqual(store.record(for: "a")?.atEnd, true, "the turn is over: the end is read")
        close(feed)

        // The chat closes before the state comes; the reply grows meanwhile. It opens at the text last seen.
        let closed = try makeStore()
        let messages = Self.messages(1...59)
        let early = source(messages + [Self.reply(60, lines: 100)], closed)
        early.isTurnKnown = false
        let left = try open(early)
        rest()
        let top = try XCTUnwrap(left.top("m60"))
        close(left)
        XCTAssertEqual(closed.record(for: "a")?.atEnd, false)
        let again = try open(source(messages + [Self.reply(60, lines: 200)], closed))
        try assertTop("m60", top, in: again)
    }

    func testAnAnswerInTheFooterStaysThePlaceWhenItBecomesARow() throws {
        let store = try makeStore()
        let writing = source(Self.messages(1...60), store)
        writing.footer = [Line(id: "m61", height: 2_000)]
        writing.liveReplyName = "m61"
        writing.isTurnRunning = true
        let first = try open(writing, .embedded)
        scroll(first, up: 700)
        rest()
        let record = try XCTUnwrap(store.record(for: "a"))
        XCTAssertEqual(record.item, "m61")
        XCTAssertEqual(record.newest, "m61")
        close(first)
        let again = try open(source(Self.messages(1...60) + [Self.reply(61, lines: 200)], store), .embedded)
        rest()
        let after = try XCTUnwrap(store.record(for: "a"))
        XCTAssertEqual(after.item, "m61")
        XCTAssertEqual(after.hidden, record.hidden, accuracy: 2)
        XCTAssertGreaterThan(again.fromEnd, 1)
    }

    /// The footer's first view is on screen before the host knows which message it will be.
    func testAnAnswerNamedLaterIsThePlace() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store), .embedded)
        feed.source.footer = [Line(id: "m61", height: 1_700)]
        settle()
        scroll(feed, up: 700)
        rest()
        XCTAssertEqual(store.record(for: "a")?.item, "m60")
        feed.source.liveReplyName = "m61"
        rest()
        XCTAssertEqual(store.record(for: "a")?.item, "m61")
    }

    func testACardThatFillsTheViewGivesTheEndOfTheLastRow() throws {
        let store = try makeStore()
        let footer = [Line(id: "card", height: 1_500), Line(id: "queued", height: 200)]
        let carded = source(Self.messages(1...60), store)
        carded.footer = footer
        let first = try open(carded, .embedded)
        scroll(first, up: 400)
        rest()
        XCTAssertEqual(store.record(for: "a")?.item, "m60")
        close(first)
        let same = source(Self.messages(1...60), store)
        same.footer = footer
        let again = try open(same, .embedded)
        let viewTop = again.window.frame.height - (again.window.contentView?.frame.height ?? 0)
        let card = try XCTUnwrap(again.top("card"))
        XCTAssertEqual(card, viewTop, accuracy: 30, "the first card is at the top")
        close(again)
        let bare = try open(source(Self.messages(1...60), store), .embedded)
        XCTAssertEqual(bare.fromEnd, 0, accuracy: 1, "the cards are gone")
    }

    func testTheNewestRowIsLaidOutUnderATallFooter() throws {
        let feed = try open(.embedded, messages: Self.messages(1...60), footer: [Line(id: "card", height: 1_500)])
        XCTAssertNotNil(feed.top("m60"))
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
    }

    // MARK: - The host

    func testALineUnderTheFeedLeavesItAtTheEnd() throws {
        let store = try makeStore()
        let feed = try open(source(Self.messages(1...60), store))
        rest()
        feed.window.setContentSize(NSSize(width: 800, height: 560))
        rest()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        XCTAssertEqual(store.record(for: "a")?.atEnd, true)
        feed.source.messages.append(live(61, lines: 20))
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "it follows")
    }

    func testAFeedWithoutAPlaceIsAsBefore() throws {
        let before = UserDefaults.standard.dictionaryRepresentation().keys.filter { $0.hasPrefix("chat.readingPlaces") }
        let first = try open(source(Self.messages(1...60), nil))
        scroll(first, up: 600)
        rest()
        close(first)
        let again = try open(source(Self.messages(1...60), nil))
        XCTAssertEqual(again.fromEnd, 0, accuracy: 1)
        let after = UserDefaults.standard.dictionaryRepresentation().keys.filter { $0.hasPrefix("chat.readingPlaces") }
        XCTAssertEqual(Set(before), Set(after))
        // Out of sight means nothing to a feed with no place.
        again.source.isInSight = false
        again.source.messages.append(live(61, lines: 20))
        settle()
        XCTAssertEqual(again.fromEnd, 0, accuracy: 1)
        scroll(again, up: 600)
        XCTAssertFalse(try isFollowing(again), "it is measured as ever")
    }

    /// Each letter the reader types changes `edits`: a feed that reads it itself would be built again for it.
    func testATypedLetterReachesOnlyTheWatcher() throws {
        let store = try makeStore()
        let source = source(Self.messages(1...20), store)
        _ = try open(source)
        var reads = 0
        source.onEditsRead = { reads += 1 }
        source.edits += 1
        settle()
        XCTAssertEqual(reads, 1)
    }
}
#endif
