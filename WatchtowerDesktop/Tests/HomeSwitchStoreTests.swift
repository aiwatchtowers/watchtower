import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// Home's switches are remembered per install; a value the store cannot
/// read is the switch's default, logged once and left in place (spec
/// "Switches", D8, D9, C8).
@MainActor
final class HomeSwitchStoreTests: XCTestCase {
    private var suiteNames: [String] = []

    override func tearDown() {
        for name in suiteNames { UserDefaults().removePersistentDomain(forName: name) }
        suiteNames = []
        super.tearDown()
    }

    private func suite() throws -> UserDefaults {
        let name = "HomeSwitchStoreTests.\(UUID().uuidString)"
        suiteNames.append(name)
        return try XCTUnwrap(UserDefaults(suiteName: name))
    }

    private static let keys = [HomeSwitchStore.waitingKey, HomeSwitchStore.dayKey, HomeSwitchStore.numbersKey]

    func testDefaults() throws {
        let defaults = try suite()
        var logged: [String] = []
        let store = HomeSwitchStore(defaults: defaults) { logged.append($0) }
        XCTAssertEqual(store.switches, HomeSwitches())
        XCTAssertEqual(store.switches, HomeSwitches(waiting: .new, day: .today, numbers: .today))
        for key in Self.keys { XCTAssertNil(defaults.object(forKey: key), key) }
        XCTAssertEqual(logged, Self.keys, "a fresh install logs each missing key once across two reads")
        XCTAssertEqual(HomeSwitchStore.waitingKey, "home.waiting.view")
        XCTAssertEqual(HomeSwitchStore.dayKey, "home.day.view")
        XCTAssertEqual(HomeSwitchStore.numbersKey, "home.numbers.view")
    }

    func testRemembered() throws {
        let defaults = try suite()
        let store = HomeSwitchStore(defaults: defaults)
        _ = store.switches
        store.write(HomeSwitches(waiting: .older))
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.waitingKey), "older")
        XCTAssertNil(defaults.object(forKey: HomeSwitchStore.dayKey), "a write with one change sets one key")
        XCTAssertNil(defaults.object(forKey: HomeSwitchStore.numbersKey))

        let picked = HomeSwitches(waiting: .older, day: .week, numbers: .week)
        store.write(picked)
        XCTAssertEqual(HomeSwitchStore(defaults: defaults).switches, picked)
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.dayKey), "week")
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.numbersKey), "week")

        // An unchanged switch is not written again, even if the stored value moved under it.
        defaults.set("tomorrow", forKey: HomeSwitchStore.dayKey)
        store.write(HomeSwitches(waiting: .new, day: .week, numbers: .week))
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.waitingKey), "new")
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.dayKey), "tomorrow")
    }

    func testUnknownValueReadsDefault() throws {
        let defaults = try suite()
        defaults.set("later", forKey: HomeSwitchStore.waitingKey)
        defaults.set(3, forKey: HomeSwitchStore.dayKey)
        var logged: [String] = []
        let store = HomeSwitchStore(defaults: defaults) { logged.append($0) }
        XCTAssertEqual(store.switches, HomeSwitches(waiting: .new, day: .today, numbers: .today))
        XCTAssertEqual(store.switches, HomeSwitches())
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.waitingKey), "later", "left in place")
        XCTAssertEqual(defaults.object(forKey: HomeSwitchStore.dayKey) as? Int, 3, "left in place")
        XCTAssertNil(defaults.object(forKey: HomeSwitchStore.numbersKey))
        XCTAssertEqual(logged, Self.keys, "once per bad or missing key across two reads")
    }
}
