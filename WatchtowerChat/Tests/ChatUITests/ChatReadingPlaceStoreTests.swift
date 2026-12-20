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
}
