import XCTest
@testable import ChatUI

@MainActor
final class ChatReadingPlaceKeeperTests: XCTestCase {
    private typealias Reading = ChatReadingPlaceKeeper.Reading

    /// What a feed would measure now, and how often it was asked.
    private final class Feed {
        var reading: Reading?
        var reads = 0
        init(_ item: String) { reading = Reading(item: item, hidden: 10, newest: "m9", atEnd: false) }
    }

    private var suite = ""
    private var defaults = UserDefaults.standard
    private var clock = ManualSchedule()
    private let key = "chat:1"

    override func setUp() {
        super.setUp()
        suite = UUID().uuidString
        defaults = UserDefaults(suiteName: suite) ?? .standard
        clock = ManualSchedule()
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        super.tearDown()
    }

    private func makeStore() -> ChatReadingPlaceStore {
        ChatReadingPlaceStore(defaults: defaults, scope: "ws", schedule: clock.schedule)
    }

    private func makeKeeper(_ feed: Feed) -> ChatReadingPlaceKeeper {
        ChatReadingPlaceKeeper(schedule: clock.schedule, now: { [clock] in clock.date }, read: {
            feed.reads += 1
            return feed.reading
        })
    }

    /// A keeper that shows the chat, over a store with the record "old".
    private func openOverOldRecord(_ feed: Feed) -> (ChatReadingPlaceKeeper, ChatReadingPlaceStore) {
        let store = makeStore()
        store.keep(ChatReadingPlaceRecord(item: "old", hidden: 0, newest: "old", atEnd: false, savedAt: clock.date), for: key)
        let keeper = makeKeeper(feed)
        keeper.show(ChatReadingPlace(key: key, store: store))
        return (keeper, store)
    }

    private func capture(_ keeper: ChatReadingPlaceKeeper) {
        keeper.changed()
        clock.advance(ChatReadingPlaceKeeper.quiet)
    }

    func testAPlaceIsReadOnceAfterTheFeedIsQuiet() {
        let feed = Feed("m1")
        let store = makeStore()
        let keeper = makeKeeper(feed)
        keeper.show(ChatReadingPlace(key: key, store: store))
        for _ in 0..<100 {
            keeper.changed()
            clock.advance(0.01)
        }
        XCTAssertEqual(feed.reads, 0)
        clock.advance(0.3)
        XCTAssertEqual(feed.reads, 1)
        let record = store.record(for: key)
        XCTAssertEqual(record?.item, "m1")
        XCTAssertEqual(record?.hidden, 10)
        XCTAssertEqual(record?.newest, "m9")
        XCTAssertEqual(record?.atEnd, false)
        XCTAssertEqual(record?.savedAt, clock.date)
        clock.advance(5)
        XCTAssertEqual(feed.reads, 1)
    }

    /// An answer that grows for a long time: its reader's place must reach the disk before it ends.
    func testAFeedThatKeepsChangingIsReadEveryThreeSeconds() {
        let feed = Feed("m1")
        let store = makeStore()
        let keeper = makeKeeper(feed)
        keeper.show(ChatReadingPlace(key: key, store: store))
        var readAt: [TimeInterval] = []
        for step in 0..<100 {
            feed.reading?.hidden = CGFloat(step)
            let reads = feed.reads
            keeper.changed()
            clock.advance(0.1)
            if feed.reads > reads { readAt.append(clock.date.timeIntervalSince1970) }
        }
        XCTAssertEqual(readAt.count, 3)
        for (time, expected) in zip(readAt, [3.0, 6, 9]) { XCTAssertEqual(time, expected, accuracy: 0.35) }
        // The second capture, written 2 s after it; the third one's delay still runs.
        XCTAssertEqual(makeStore().record(for: key)?.hidden ?? 0, 60, accuracy: 3)
    }

    func testChangesThatStopBeforeThreeSecondsAreReadOnce() {
        let feed = Feed("m1")
        let (keeper, _) = openOverOldRecord(feed)
        for _ in 0..<25 {
            keeper.changed()
            clock.advance(0.1)
        }
        XCTAssertEqual(feed.reads, 0)
        clock.advance(5)
        XCTAssertEqual(feed.reads, 1)
    }

    /// The three seconds may end in the middle of a jump; the report at its end replaces what was read there.
    func testAPlaceReadInMidJumpIsReplacedAtItsEnd() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        feed.reading?.item = "on the way"
        for _ in 0..<31 {
            keeper.changed()
            clock.advance(0.1)
        }
        XCTAssertEqual(store.record(for: key)?.item, "on the way")
        feed.reading?.item = "there"
        capture(keeper)
        XCTAssertEqual(store.record(for: key)?.item, "there")
    }

    /// One timer looks at the time of the last change: a scroll step neither cancels nor schedules.
    func testAScrollStepDoesNotTouchTheTimer() {
        var timers = 0
        var cancels = 0
        let schedule: ChatPlaceSchedule = { [clock] seconds, work in
            timers += 1
            let cancel = clock.schedule(seconds, work)
            return {
                cancels += 1
                cancel()
            }
        }
        let keeper = ChatReadingPlaceKeeper(schedule: schedule, now: { [clock] in clock.date }, read: { nil })
        keeper.show(ChatReadingPlace(key: key, store: makeStore()))
        for _ in 0..<20 {
            keeper.changed()
            clock.advance(0.01)
        }
        XCTAssertEqual(timers, 1)
        XCTAssertEqual(cancels, 0)
    }

    /// The clock was set back by an hour: that is not an hour of waiting.
    func testAClockSetBackDoesNotHoldTheCapture() {
        let feed = Feed("m1")
        var back: TimeInterval = 0
        let store = makeStore()
        let keeper = ChatReadingPlaceKeeper(
            schedule: clock.schedule, now: { [clock] in clock.date.addingTimeInterval(-back) }, read: { feed.reading }
        )
        keeper.show(ChatReadingPlace(key: key, store: store))
        keeper.changed()
        back = 3_600
        clock.advance(0.3)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
    }

    func testAClockSetBackDoesNotHoldAFeedThatKeepsChanging() {
        let feed = Feed("m1")
        var back: TimeInterval = 0
        let keeper = ChatReadingPlaceKeeper(
            schedule: clock.schedule, now: { [clock] in clock.date.addingTimeInterval(-back) },
            read: {
                feed.reads += 1
                return feed.reading
            }
        )
        keeper.show(ChatReadingPlace(key: key, store: makeStore()))
        keeper.changed()
        back = 3_600
        for _ in 0..<20 {
            keeper.changed()
            clock.advance(0.1)
        }
        XCTAssertEqual(feed.reads, 1)
    }

    func testNothingIsKeptOutOfSight() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.isInSight = false
        keeper.changed()
        clock.advance(1)
        XCTAssertEqual(feed.reads, 0)
        XCTAssertEqual(store.record(for: key)?.item, "old")
    }

    func testGoingOutOfSightWritesTheLastCaptureAndDropsThePendingOne() {
        let feed = Feed("m1")
        let (keeper, _) = openOverOldRecord(feed)
        capture(keeper)
        feed.reading?.item = "m2"
        keeper.changed()
        keeper.isInSight = false
        XCTAssertEqual(makeStore().record(for: key)?.item, "m1")
        keeper.isInSight = true
        clock.advance(1)
        XCTAssertEqual(feed.reads, 1)
    }

    func testAWaitingPlaceCanBeReadAtOnce() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.captureWaiting()
        XCTAssertEqual(feed.reads, 0, "nothing waits")
        keeper.changed()
        keeper.captureWaiting()
        XCTAssertEqual(store.record(for: key)?.item, "m1")
        clock.advance(1)
        XCTAssertEqual(feed.reads, 1, "and not again when it was due")
    }

    func testAHeldPlaceIsNotReadAtOnce() {
        for hold in [ChatReadingPlaceKeeper.Hold.restoring, .unfinished] {
            let feed = Feed("m1")
            let (keeper, store) = openOverOldRecord(feed)
            keeper.changed()
            keeper.hold = hold
            keeper.changed()
            keeper.captureWaiting()
            XCTAssertEqual(feed.reads, 0, "\(hold)")
            XCTAssertEqual(store.record(for: key)?.item, "old", "\(hold)")
        }
    }

    func testNothingIsKeptDuringARestore() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.changed()
        keeper.hold = .restoring
        keeper.changed()
        clock.advance(1)
        XCTAssertEqual(feed.reads, 0)
        keeper.hold = .none
        clock.advance(1)
        XCTAssertEqual(feed.reads, 0)
        capture(keeper)
        XCTAssertEqual(feed.reads, 1)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
    }

    func testAnUnfinishedRestoreKeepsTheOldRecord() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.hold = .unfinished
        keeper.changed()
        clock.advance(1)
        XCTAssertEqual(feed.reads, 0)
        XCTAssertEqual(store.record(for: key)?.item, "old")
        keeper.readerActed()
        XCTAssertEqual(keeper.hold, .none)
        clock.advance(0.3)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
    }

    /// The host ends a restore the reader interrupts, and says whether it was finished.
    func testTheReaderDoesNotEndARestoreUnderWay() {
        let feed = Feed("m1")
        let (keeper, _) = openOverOldRecord(feed)
        keeper.hold = .restoring
        keeper.readerActed()
        clock.advance(1)
        XCTAssertEqual(keeper.hold, .restoring)
        XCTAssertEqual(feed.reads, 0)
    }

    func testFifteenSecondsAtTheEndInSightReplaceTheRecord() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.hold = .unfinished
        keeper.atEndChanged(true)
        clock.advance(14.9)
        XCTAssertEqual(store.record(for: key)?.item, "old")
        clock.advance(0.1)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
        XCTAssertEqual(keeper.hold, .none)
    }

    /// The feed was at its end before the restore gave up: nobody says so again.
    func testTheFifteenSecondsStartWhenTheRestoreEndsUnfinished() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.atEndChanged(true)
        keeper.hold = .restoring
        clock.advance(3)
        keeper.hold = .unfinished
        clock.advance(14.5)
        XCTAssertEqual(store.record(for: key)?.item, "old")
        clock.advance(0.5)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
    }

    /// An answer is being written as the 15 s end: the place is still read from a feed that is still.
    func testTheFifteenSecondsEndInAQuietFeedToo() {
        let feed = Feed("m1")
        let (keeper, _) = openOverOldRecord(feed)
        keeper.hold = .unfinished
        keeper.atEndChanged(true)
        clock.advance(14.75)
        keeper.changed()
        clock.advance(0.25)
        XCTAssertEqual(feed.reads, 0)
        clock.advance(0.1)
        XCTAssertEqual(feed.reads, 1)
    }

    func testTheFifteenSecondsMustBeInARow() {
        let breaks: [(String, (ChatReadingPlaceKeeper) -> Void, (ChatReadingPlaceKeeper) -> Void)] = [
            ("out of sight", { $0.isInSight = false }, { $0.isInSight = true }),
            ("away from the end", { $0.atEndChanged(false) }, { $0.atEndChanged(true) })
        ]
        for (name, leave, comeBack) in breaks {
            let feed = Feed("m1")
            let (keeper, store) = openOverOldRecord(feed)
            keeper.hold = .unfinished
            keeper.atEndChanged(true)
            clock.advance(10)
            leave(keeper)
            clock.advance(10)
            XCTAssertEqual(store.record(for: key)?.item, "old", name)
            comeBack(keeper)
            clock.advance(14.5)
            XCTAssertEqual(store.record(for: key)?.item, "old", name)
            clock.advance(0.5)
            XCTAssertEqual(store.record(for: key)?.item, "m1", name)
        }
    }

    func testLeavingBeforeTheQuietTimeKeepsTheLastCapture() {
        let feed = Feed("m1")
        let (keeper, _) = openOverOldRecord(feed)
        capture(keeper)
        feed.reading?.item = "m2"
        keeper.changed()
        clock.advance(0.1)
        keeper.leave()
        XCTAssertEqual(feed.reads, 1)
        XCTAssertEqual(makeStore().record(for: key)?.item, "m1")
        // The frames may be another chat's by now.
        keeper.changed()
        clock.advance(1)
        XCTAssertEqual(feed.reads, 1)
    }

    func testACrashLosesAtMostTwoSeconds() {
        let feed = Feed("m1")
        let store = makeStore()
        let keeper = makeKeeper(feed)
        keeper.show(ChatReadingPlace(key: key, store: store))
        capture(keeper)
        clock.advance(2.7)
        feed.reading?.item = "m2"
        capture(keeper)
        XCTAssertEqual(store.record(for: key)?.item, "m2")
        clock.advance(1)
        XCTAssertEqual(makeStore().record(for: key)?.item, "m1")
    }

    func testAQuickSwitchStoresNothingUnderTheWrongKey() {
        for changesAfterTheReturn in [false, true] {
            let feed = Feed("m1")
            let (keeper, store) = openOverOldRecord(feed)
            keeper.changed()
            clock.advance(0.1)
            keeper.show(ChatReadingPlace(key: "chat:2", store: store))
            clock.advance(0.1)
            keeper.show(ChatReadingPlace(key: key, store: store))
            if changesAfterTheReturn { keeper.changed() }
            clock.advance(1)
            XCTAssertNil(store.record(for: "chat:2"))
            XCTAssertEqual(store.record(for: key)?.item, changesAfterTheReturn ? "m1" : "old")
        }
    }

    func testAnotherChatWritesTheOldOneAndStartsWithNoHold() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        capture(keeper)
        keeper.hold = .unfinished
        keeper.show(ChatReadingPlace(key: "chat:2", store: store))
        XCTAssertEqual(makeStore().record(for: key)?.item, "m1")
        XCTAssertEqual(keeper.hold, .none)
    }

    /// SwiftUI may hand the same chat over again at any update.
    func testShowingTheSameChatAgainChangesNothing() {
        let feed = Feed("m1")
        let (keeper, store) = openOverOldRecord(feed)
        keeper.changed()
        keeper.show(ChatReadingPlace(key: key, store: store))
        clock.advance(0.3)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
        keeper.hold = .unfinished
        keeper.show(ChatReadingPlace(key: key, store: store))
        XCTAssertEqual(keeper.hold, .unfinished)
    }

    func testOneChatInTwoFeedsKeepsTheLastChange() {
        let store = makeStore()
        let first = Feed("m1")
        let second = Feed("m2")
        let window = makeKeeper(first)
        let panel = makeKeeper(second)
        window.show(ChatReadingPlace(key: key, store: store))
        panel.show(ChatReadingPlace(key: key, store: store))
        capture(window)
        capture(panel)
        window.leave()
        XCTAssertEqual(store.record(for: key)?.item, "m2")
        XCTAssertEqual(makeStore().record(for: key)?.item, "m2")
    }

    /// A new message is laid out in both feeds; the one whose reader did not move must not take the place back.
    func testAFeedWhosePlaceDidNotChangeLeavesTheOtherFeedsRecord() {
        let store = makeStore()
        let first = Feed("m1")
        let second = Feed("m2")
        let window = makeKeeper(first)
        let panel = makeKeeper(second)
        window.show(ChatReadingPlace(key: key, store: store))
        panel.show(ChatReadingPlace(key: key, store: store))
        capture(window)
        capture(panel)
        first.reading?.newest = "m10"
        capture(window)
        XCTAssertEqual(store.record(for: key)?.item, "m2")
        second.reading?.newest = "m10"
        capture(panel)
        XCTAssertEqual(store.record(for: key)?.newest, "m10", "its own record follows the newest row")
        first.reading?.hidden = 40
        capture(window)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
    }

    func testAFeedThatDidNotMoveBringsNoForgottenPlaceBack() {
        let (window, feed, store) = openTwoFeeds()
        store.forget(key)
        feed.reading?.newest = "m10"
        capture(window)
        XCTAssertNil(store.record(for: key))
        feed.reading?.hidden = 40
        capture(window)
        XCTAssertEqual(store.record(for: key)?.item, "m1", "its reader moved")
    }

    /// Two feeds of one chat; the second one wrote last, and the first one's row and distance are as it left them.
    private func openTwoFeeds() -> (ChatReadingPlaceKeeper, Feed, ChatReadingPlaceStore) {
        let store = makeStore()
        let first = Feed("m1")
        let window = makeKeeper(first)
        let panel = makeKeeper(Feed("m2"))
        window.show(ChatReadingPlace(key: key, store: store))
        panel.show(ChatReadingPlace(key: key, store: store))
        capture(window)
        capture(panel)
        XCTAssertEqual(store.record(for: key)?.item, "m2")
        return (window, first, store)
    }

    func testTheReadersActWinsOverTheOtherFeedInTheSamePlaceToo() {
        let (window, feed, store) = openTwoFeeds()
        feed.reading?.atEnd = true
        capture(window)
        XCTAssertEqual(store.record(for: key)?.item, "m2", "a layout change alone")
        window.readerActed()
        clock.advance(0.3)
        XCTAssertEqual(store.record(for: key)?.item, "m1")
        XCTAssertEqual(store.record(for: key)?.atEnd, true)
    }

    func testAPlaceAfterAHoldWinsOverTheOtherFeed() {
        let (restored, _, store) = openTwoFeeds()
        restored.hold = .restoring
        restored.hold = .none
        capture(restored)
        XCTAssertEqual(store.record(for: key)?.item, "m1", "a restore")

        let (stayed, _, other) = openTwoFeeds()
        stayed.hold = .unfinished
        stayed.atEndChanged(true)
        clock.advance(15)
        XCTAssertEqual(other.record(for: key)?.item, "m1", "fifteen seconds at the end")
    }

    func testTheSameReadingDoesNotPutTheWriteOff() {
        let feed = Feed("m1")
        let store = makeStore()
        let keeper = makeKeeper(feed)
        keeper.show(ChatReadingPlace(key: key, store: store))
        capture(keeper)
        let saved = store.record(for: key)
        for _ in 0..<5 {
            capture(keeper)
            clock.advance(0.2)
        }
        XCTAssertEqual(feed.reads, 6)
        XCTAssertEqual(store.record(for: key), saved)
        XCTAssertEqual(makeStore().record(for: key), saved)
    }

    func testNoPlaceMeansNoReading() {
        let feed = Feed("m1")
        let keeper = makeKeeper(feed)
        keeper.show(nil)
        keeper.changed()
        keeper.readerActed()
        keeper.hold = .unfinished
        keeper.atEndChanged(true)
        clock.advance(20)
        XCTAssertEqual(feed.reads, 0)
    }

    func testAFeedWithNothingToReadKeepsTheOldRecord() {
        let feed = Feed("m1")
        feed.reading = nil
        let (keeper, store) = openOverOldRecord(feed)
        capture(keeper)
        XCTAssertEqual(feed.reads, 1)
        XCTAssertEqual(store.record(for: key)?.item, "old")
    }
}
