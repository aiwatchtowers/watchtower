import XCTest
@testable import ChatUI

@MainActor
final class ChatReadingPlaceStoreTests: XCTestCase {
    private var suite = ""
    private var defaults = UserDefaults.standard
    private var clock = ManualSchedule()
    private let scope = "ws"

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

    private var key: String { ChatReadingPlaceStore.defaultsKey(scope: scope) }

    private func makeStore(_ scope: String = "ws") -> ChatReadingPlaceStore {
        ChatReadingPlaceStore(defaults: defaults, scope: scope, schedule: clock.schedule)
    }

    private func record(_ item: String = "m1", savedAt: TimeInterval = 100) -> ChatReadingPlaceRecord {
        ChatReadingPlaceRecord(item: item, hidden: 12.5, newest: "m9", atEnd: false,
                               savedAt: Date(timeIntervalSince1970: savedAt))
    }

    func testTheKeyNamesTheScope() {
        XCTAssertEqual(ChatReadingPlaceStore.defaultsKey(scope: "ws"), "chat.readingPlaces.ws")
    }

    func testARecordSurvivesARestart() {
        let store = makeStore()
        store.keep(record(), for: "chat:1")
        clock.advance(2)
        XCTAssertEqual(makeStore().record(for: "chat:1"), record())
    }

    func testNothingIsWrittenBeforeTwoSeconds() {
        let store = makeStore()
        store.keep(record(), for: "chat:1")
        clock.advance(1.9)
        XCTAssertNil(defaults.data(forKey: key))
        store.keep(record("m2"), for: "chat:1")
        clock.advance(1.9)
        XCTAssertNil(defaults.data(forKey: key))
        clock.advance(0.1)
        XCTAssertEqual(makeStore().record(for: "chat:1")?.item, "m2")
    }

    func testAForgottenChatHasNoRecordAfterARestart() {
        let store = makeStore()
        store.keep(record(), for: "chat:1")
        store.keep(record("m2"), for: "chat:2")
        store.flush()
        store.forget("chat:1")
        XCTAssertNil(store.record(for: "chat:1"))
        clock.advance(2)
        XCTAssertNil(makeStore().record(for: "chat:1"))
        XCTAssertEqual(makeStore().record(for: "chat:2")?.item, "m2")
    }

    func testFlushWritesAtOnce() {
        let store = makeStore()
        store.keep(record(), for: "chat:1")
        store.flush()
        XCTAssertEqual(makeStore().record(for: "chat:1"), record())
        defaults.removeObject(forKey: key)
        store.flush()
        XCTAssertNil(defaults.data(forKey: key))
    }

    func testTheChatSavedLongestAgoGoesFirst() {
        let store = makeStore()
        for index in 0...ChatReadingPlaceStore.limit {
            store.keep(record(savedAt: Double(index)), for: "chat:\(index)")
        }
        XCTAssertNil(store.record(for: "chat:0"))
        XCTAssertNotNil(store.record(for: "chat:1"))
        store.keep(record(savedAt: 1000), for: "chat:1")
        store.keep(record(savedAt: 1001), for: "chat:new")
        XCTAssertNotNil(store.record(for: "chat:1"))
        XCTAssertNil(store.record(for: "chat:2"))
        store.flush()
        XCTAssertNotNil(makeStore().record(for: "chat:1"))
    }

    func testADamagedValueIsEmptyAndIsReplaced() {
        defaults.set(Data([1, 2, 3]), forKey: key)
        XCTAssertNil(makeStore().record(for: "chat:1"))
        defaults.set("not data", forKey: key)
        let store = makeStore()
        XCTAssertNil(store.record(for: "chat:1"))
        store.keep(record(), for: "chat:1")
        store.flush()
        XCTAssertEqual(makeStore().record(for: "chat:1"), record())
    }

    func testAClosedStoreRefusesWrites() {
        let store = makeStore()
        store.keep(record(), for: "chat:1")
        store.close()
        store.keep(record(), for: "chat:1")
        store.flush()
        clock.advance(2)
        XCTAssertNil(store.record(for: "chat:1"))
        XCTAssertNil(defaults.object(forKey: key))
    }

    func testScopesDoNotMix() {
        let one = makeStore("a")
        let two = makeStore("b")
        one.keep(record("x"), for: "chat:1")
        two.keep(record("y"), for: "chat:1")
        one.flush()
        two.flush()
        XCTAssertEqual(makeStore("a").record(for: "chat:1")?.item, "x")
        XCTAssertEqual(makeStore("b").record(for: "chat:1")?.item, "y")
    }

    func testARemovedScopeStartsEmptyAndItsOldStoreStaysClosed() {
        let stores = ChatReadingPlaceStores(defaults: defaults, schedule: clock.schedule)
        let old = stores.store(scope: scope)
        XCTAssertTrue(old === stores.store(scope: scope))
        old.keep(record("x"), for: "chat:1")
        old.flush()
        stores.remove(scope: scope)
        XCTAssertNil(defaults.object(forKey: key))
        let fresh = stores.store(scope: scope)
        XCTAssertNil(fresh.record(for: "chat:1"))
        fresh.keep(record("y"), for: "chat:1")
        old.keep(record("z"), for: "chat:1")
        old.flush()
        fresh.flush()
        XCTAssertEqual(makeStore().record(for: "chat:1")?.item, "y")
    }

    func testClosingAllClosesLaterStoresToo() {
        let stores = ChatReadingPlaceStores(defaults: defaults, schedule: clock.schedule)
        stores.closeAll()
        let store = stores.store(scope: scope)
        store.keep(record(), for: "chat:1")
        store.flush()
        XCTAssertNil(defaults.object(forKey: key))
    }

    func testFlushAllWritesEveryStore() {
        let stores = ChatReadingPlaceStores(defaults: defaults, schedule: clock.schedule)
        stores.store(scope: "a").keep(record(), for: "chat:1")
        stores.store(scope: "b").keep(record(), for: "chat:1")
        stores.flushAll()
        XCTAssertNotNil(defaults.data(forKey: ChatReadingPlaceStore.defaultsKey(scope: "a")))
        XCTAssertNotNil(defaults.data(forKey: ChatReadingPlaceStore.defaultsKey(scope: "b")))
    }

    func testARecordWithANonFiniteDistanceIsDropped() {
        let store = makeStore()
        store.keep(record("good"), for: "chat:1")
        var bad = record("bad")
        bad.hidden = .nan
        store.keep(bad, for: "chat:1")
        XCTAssertEqual(store.record(for: "chat:1"), record("good"), "the earlier record stays")
        bad.hidden = .infinity
        store.keep(bad, for: "chat:2")
        store.keep(record("other"), for: "chat:3")
        store.flush()
        let second = makeStore()
        XCTAssertEqual(second.record(for: "chat:1")?.item, "good")
        XCTAssertNil(second.record(for: "chat:2"))
        XCTAssertEqual(second.record(for: "chat:3")?.item, "other")
    }

    /// The view's top may be in the gap above the row. Further away only a corrupt value is.
    func testANegativeDistanceIsKeptUpToTheWidestGap() {
        let store = makeStore()
        for (hidden, kept) in [(-4.0, -4.0), (-5_000, -100)] {
            var negative = record()
            negative.hidden = hidden
            store.keep(negative, for: "chat:1")
            XCTAssertEqual(store.record(for: "chat:1")?.hidden, kept)
        }
    }

    func testACorruptDistanceOnDiskIsBoundedToo() {
        let json = #"{"chat:1":{"item":"m1","hidden":-5000,"newest":"m9","atEnd":false,"savedAt":0},"#
            + #""chat:2":{"item":"m1","hidden":-7,"newest":"m9","atEnd":false,"savedAt":0}}"#
        defaults.set(Data(json.utf8), forKey: key)
        let store = makeStore()
        XCTAssertEqual(store.record(for: "chat:1")?.hidden, -100)
        XCTAssertEqual(store.record(for: "chat:2")?.hidden, -7)
    }

    func testClosingTwiceLeavesASuccessorsRecords() {
        let stores = ChatReadingPlaceStores(defaults: defaults, schedule: clock.schedule)
        let old = stores.store(scope: scope)
        stores.remove(scope: scope)
        let next = stores.store(scope: scope)
        next.keep(record("y"), for: "chat:1")
        next.flush()
        old.close()
        XCTAssertEqual(makeStore().record(for: "chat:1")?.item, "y")
    }

    func testRemovingAnUnknownScopeClearsItsKey() {
        defaults.set(Data([1]), forKey: key)
        ChatReadingPlaceStores(defaults: defaults, schedule: clock.schedule).remove(scope: scope)
        XCTAssertNil(defaults.object(forKey: key))
    }

    /// A menu or a tracked list runs the main loop in another of its common modes. The one wait on a real timer.
    func testTheRealTimerFiresInEveryCommonModeUnlessCancelled() {
        let mode = RunLoop.Mode("ChatReadingPlaceStoreTests")
        CFRunLoopAddCommonMode(CFRunLoopGetMain(), CFRunLoopMode(mode.rawValue as CFString))
        var fired: [String] = []
        _ = ChatPlaceTimer.main(0.01) { fired.append("kept") }
        let cancel = ChatPlaceTimer.main(0.01) { fired.append("cancelled") }
        cancel()
        let end = Date().addingTimeInterval(0.1)
        while Date() < end { RunLoop.main.run(mode: mode, before: end) }
        XCTAssertEqual(fired, ["kept"])
    }
}
