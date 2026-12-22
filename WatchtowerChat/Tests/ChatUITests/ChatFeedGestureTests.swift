#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A trackpad gesture on the Mac over a hosted feed with a reading place: which of the feed's own moves wait for its end,
/// and which of them are dropped. The gesture is told as `NSScrollView` tells it, by its live scroll notifications, so
/// no login session is needed.
@MainActor
final class ChatFeedGestureTests: HostedFeedTestCase {
    private var hand = ManualSchedule()
    private var suites: [String] = []

    override func tearDown() {
        suites.forEach { UserDefaults().removePersistentDomain(forName: $0) }
        suites = []
        super.tearDown()
    }

    private func source(_ messages: [ChatFeed.Message]) throws -> Source {
        let name = "ChatFeedGestureTests.\(UUID().uuidString)"
        suites.append(name)
        let store = ChatReadingPlaceStore(defaults: try XCTUnwrap(UserDefaults(suiteName: name)), scope: "test",
                                          schedule: hand.schedule)
        let source = Source()
        source.messages = messages
        source.clock = ChatPlaceClock(schedule: hand.schedule) { [hand] in
            ChatUIFixtures.date.addingTimeInterval(3_600 + hand.date.timeIntervalSince1970)
        }
        source.readingPlace = ChatReadingPlace(key: "a", store: store)
        return source
    }

    private func open(_ source: Source) throws -> Hosted {
        let frames = Frames()
        return try host(Feed(source: source, follow: .anchored, frames: frames), source: source, frames: frames)
    }

    private func beginGesture(_ feed: Hosted) {
        NotificationCenter.default.post(name: NSScrollView.willStartLiveScrollNotification, object: feed.scroll)
    }

    private func endGesture(_ feed: Hosted) {
        NotificationCenter.default.post(name: NSScrollView.didEndLiveScrollNotification, object: feed.scroll)
    }

    /// Up and back down near the end in the gesture: the reader follows, 5 pt short of the end.
    private func nearTheEnd(_ feed: Hosted) {
        step(feed, up: 20)
        step(feed, up: -15)
        settle()
    }

    /// A step of momentum: AppKit tells it right after it moved the feed.
    private func momentum(_ feed: Hosted, up points: CGFloat) {
        let clip = feed.scroll.contentView
        clip.scroll(to: NSPoint(x: 0, y: max(0, clip.bounds.origin.y + points)))
        NotificationCenter.default.post(name: NSScrollView.didLiveScrollNotification, object: feed.scroll)
        feed.scroll.reflectScrolledClipView(clip)
        settle()
    }

    /// The reader flicks in one chat and picks another within the momentum: that chat opens at its place, and what is
    /// left of the flick moves it no more than it changes its place.
    func testAFlickInTheLastChatDoesNotMoveTheNextOne() throws {
        let chatA = Self.messages(1...60)
        let chatB = Self.messages(101...160)
        let source = try source(chatA)
        let store = try XCTUnwrap(source.readingPlace?.store)
        let feed = try open(source)
        func show(_ messages: [ChatFeed.Message], conversation: Int64, key: String) {
            source.conversation = conversation
            source.messages = messages
            source.readingPlace = ChatReadingPlace(key: key, store: store)
            settle()
        }
        show(chatB, conversation: 2, key: "b")
        scroll(feed, up: 600)
        hand.advance(5)
        settle()
        let place = try XCTUnwrap(shown(feed, from: 0, to: 600).min { $0.value.minY < $1.value.minY })
        let kept = try XCTUnwrap(store.record(for: "b"))
        show(chatA, conversation: 1, key: "a")
        hand.advance(5)
        settle()
        beginGesture(feed)
        momentum(feed, up: 200)
        show(chatB, conversation: 2, key: "b")
        XCTAssertEqual(try XCTUnwrap(feed.top(place.key), "the place is laid out"), place.value.minY, accuracy: 2,
                       "the chat opens at its place")
        momentum(feed, up: 40)
        momentum(feed, up: 40)
        XCTAssertEqual(try XCTUnwrap(feed.top(place.key)), place.value.minY, accuracy: 2, "the flick does not move it")
        hand.advance(5)
        settle()
        let now = try XCTUnwrap(store.record(for: "b"))
        XCTAssertEqual(now.item, kept.item)
        XCTAssertEqual(now.hidden, kept.hidden, accuracy: 1)
        // The reader's own gesture in it moves it, and is their place.
        beginGesture(feed)
        momentum(feed, up: 300)
        endGesture(feed)
        hand.advance(5)
        settle()
        XCTAssertNotEqual(store.record(for: "b")?.item, kept.item)
    }

    /// The pane is covered and shown again under the reader's gesture, and the feed goes to its end as an opening of the
    /// same chat. It is no other chat: the gesture is still the reader's, and moves the feed.
    func testAGestureGoesOnOverAJumpToTheEndInTheSameChat() throws {
        let source = try source(Self.messages(1...60))
        let feed = try open(source)
        hand.advance(5)
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
        beginGesture(feed)
        source.isInSight = false
        settle()
        source.isInSight = true
        settle()
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "shown again at its end")
        momentum(feed, up: 200)
        XCTAssertEqual(feed.fromEnd, 200, accuracy: 2, "the gesture moves the feed")
        endGesture(feed)
    }

    /// A feed without a reading place: the reader flicks in one chat and a search hit opens another, the switch coming
    /// as a jump to the hit. What is left of the flick does not move the hit.
    func testAFlickInTheLastChatDoesNotMoveASearchHitInTheNext() throws {
        let feed = try open(messages: Self.messages(1...60))
        beginGesture(feed)
        momentum(feed, up: 200)
        feed.source.conversation = 2
        feed.source.messages = Self.messages(101...160)
        feed.source.focus = 120
        settle()
        let hit = try XCTUnwrap(feed.top("m120"), "the hit is laid out")
        momentum(feed, up: 40)
        momentum(feed, up: 40)
        XCTAssertEqual(try XCTUnwrap(feed.top("m120")), hit, accuracy: 2, "the flick does not move it")
        endGesture(feed)
    }

    /// A row came under the gesture to a feed that follows; the pane is covered before the gesture ends. Nobody sees
    /// the feed then: the held move is not made. In sight it is.
    func testAMoveHeldForTheGestureDoesNotMoveAFeedOutOfSight() throws {
        for hides in [false, true] {
            let source = try source(Self.messages(1...60))
            let feed = try open(source)
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
            beginGesture(feed)
            nearTheEnd(feed)
            source.messages.append(Self.reply(61, lines: 3))
            settle()
            XCTAssertGreaterThan(feed.fromEnd, 1, "hides \(hides): the new row waits for the gesture")
            if hides {
                source.isInSight = false
                settle()
            }
            let held = feed.fromEnd
            endGesture(feed)
            settle()
            if hides {
                XCTAssertEqual(feed.fromEnd, held, accuracy: 1, "nothing moves a feed nobody sees")
            } else {
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "let go, the following feed goes to the row")
            }
        }
    }

    /// A turn started elsewhere under the gesture: who is moved is decided as without one (only a reader at the end),
    /// and when (once the gesture is over).
    func testATurnStartedUnderTheGestureMovesOnlyAReaderAtTheEndOnceLetGo() throws {
        for isAway in [false, true] {
            let source = try source(Self.messages(1...60))
            let feed = try open(source)
            if isAway {
                scroll(feed, up: 600)
                hand.advance(5)
                settle()
            }
            beginGesture(feed)
            nearTheEnd(feed)
            let before = feed.fromEnd
            let row = try XCTUnwrap(shown(feed, from: 0, to: 600).min { $0.value.minY < $1.value.minY }, "away \(isAway)")
            source.messages.append(Self.reply(61, lines: 3))
            source.live = 61
            source.isTurnRunning = true
            settle()
            XCTAssertGreaterThan(feed.fromEnd, before, "away \(isAway): the text is held under the gesture")
            endGesture(feed)
            settle()
            if isAway {
                XCTAssertGreaterThan(feed.fromEnd, 600, "a reader away from the end stays there")
                XCTAssertEqual(try XCTUnwrap(feed.top(row.key)), row.value.minY, accuracy: 2, "the same text")
            } else {
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "a reader at the end goes to the turn once let go")
            }
        }
    }
}
#endif
