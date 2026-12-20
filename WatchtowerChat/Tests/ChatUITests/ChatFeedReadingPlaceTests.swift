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

    // MARK: - The footer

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
