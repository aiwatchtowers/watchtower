import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Progress report row (`checkin_every`): the value it shows, the one call a pick makes, and a failed save's line.
@MainActor
final class WatchmanProjectSettingsTests: XCTestCase {
    private typealias Fixtures = WatchmanSetupFixtures

    private let setTwoHours = ["watchman", "settings", "set", "--workbench", "1", "--key", "checkin_every", "--value", "2h"]

    /// A project without its own value reports every 2 h, the CLI's default; the project's own value wins.
    func testCheckinEveryDefault2h() async throws {
        let settings = try JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(Fixtures.settings().utf8))
        XCTAssertEqual(settings.checkinEvery, "2h")
        XCTAssertEqual(settings.sources.checkinEvery, "default")
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings())
        XCTAssertEqual(model.checkinEvery, .every2h)
        let own = await Fixtures.model(rows: Fixtures.rows(checkinEvery: "6h"), settings: Fixtures.settings())
        XCTAssertEqual(own.checkinEvery, .every6h)
    }

    /// A value this version does not know stands for off, as in Go; an older CLI that prints none leaves it unknown.
    func testCheckinEveryUnknownAndMissing() async throws {
        let unknown = await Fixtures.model(rows: Fixtures.rows(checkinEvery: "12h"), settings: Fixtures.settings())
        XCTAssertEqual(unknown.checkinEvery, .off)
        let older = #"{"auto_merge": "all", "sources": {"auto_merge": "default"}, "pre_fill": {"auto_merge": "all", "hint": ""}}"#
        let decoded = try JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(older.utf8))
        XCTAssertNil(decoded.checkinEvery)
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: older)
        XCTAssertNil(model.checkinEvery)
    }

    /// A pick writes that key alone, also the default's own value; a failure keeps the stored value under its line.
    func testSetCheckinEveryWritesOnlyTheKey() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings(), runner: runner)
        let saved = await model.setCheckinEvery(.every2h)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [setTwoHours])
        XCTAssertNil(model.checkinError)

        runner.fail("set", stderr: "database is locked")
        let failed = await model.setCheckinEvery(.off)
        XCTAssertFalse(failed)
        XCTAssertEqual(model.checkinEvery, .every2h)
        XCTAssertEqual(model.checkinError, "Couldn't save: database is locked")
        XCTAssertNil(model.mergeError, "each row has its own line")
    }

    func testMenuCopy() {
        XCTAssertEqual(WatchmanCheckinEvery.allCases.map(WatchmanSetupCopy.checkin),
                       ["Off", "Every hour", "Every 2 h", "Every 3 h", "Every 4 h", "Every 6 h"])
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.every2h), "2 h")
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.off), "Off")
        XCTAssertEqual(WatchmanSetupCopy.progressReport, "Progress report")
        XCTAssertEqual(WatchmanSetupCopy.progressReportCaption,
                       "While a goal is handed over, Watchman checks the plan and writes a short report in the goal chat.")
    }
}
