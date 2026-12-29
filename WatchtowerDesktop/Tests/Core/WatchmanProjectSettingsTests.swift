import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Progress report row (`checkin_every`) and the Sessions at once row (`parallel_sessions`): the value each shows,
/// the one call a pick makes, and a failed save's line.
@MainActor
final class WatchmanProjectSettingsTests: XCTestCase {
    private typealias Fixtures = WatchmanSetupFixtures

    private let setTwoHours = ["watchman", "settings", "set", "--workbench", "1", "--key", "checkin_every", "--value", "2h"]
    private let setFiveSessions = ["watchman", "settings", "set", "--workbench", "1", "--key", "parallel_sessions",
                                   "--value", "5"]

    func testCheckinEvery_HasMinuteValues() {
        XCTAssertEqual(WatchmanCheckinEvery.allCases.map(\.rawValue), ["off", "15m", "30m", "1h", "2h", "3h", "4h", "6h"])
        for value in WatchmanCheckinEvery.allCases { XCTAssertEqual(WatchmanCheckinEvery(stored: value.rawValue), value) }
    }

    /// A project without its own value reports every 30 min, the CLI's default; the project's own value wins.
    func testCheckinEvery_DefaultIs30m() async throws {
        XCTAssertEqual(WatchmanCheckinEvery.unset, .m30)
        XCTAssertEqual(WatchmanCheckinEvery(stored: ""), .m30)
        let settings = try JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(Fixtures.settings().utf8))
        XCTAssertEqual(settings.checkinEvery, "30m")
        XCTAssertEqual(settings.sources.checkinEvery, "default")
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings())
        XCTAssertEqual(model.checkinEvery, .m30)
        let own = await Fixtures.model(rows: Fixtures.rows(checkinEvery: "6h"), settings: Fixtures.settings())
        XCTAssertEqual(own.checkinEvery, .every6h)
    }

    /// A value from a newer tower reads as the default; an older CLI that prints none leaves it unknown.
    func testCheckinEvery_UnknownValueFallsBack() async throws {
        let unknown = await Fixtures.model(rows: Fixtures.rows(checkinEvery: "12h"), settings: Fixtures.settings())
        XCTAssertEqual(unknown.checkinEvery, .m30)
        let older = #"{"auto_merge": "all", "sources": {"auto_merge": "default"}, "pre_fill": {"auto_merge": "all", "hint": ""}}"#
        let decoded = try JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(older.utf8))
        XCTAssertNil(decoded.checkinEvery)
        XCTAssertNil(decoded.parallelSessions)
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: older)
        XCTAssertNil(model.checkinEvery)
        XCTAssertNil(model.parallelSessions)
    }

    func testCheckinPill_Minutes() {
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.m15), "15 min")
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.m30), "30 min")
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.every2h), "2 h")
        XCTAssertEqual(WatchmanSetupCopy.checkin(.m15), "Every 15 min")
        XCTAssertEqual(WatchmanSetupCopy.checkin(.m30), "Every 30 min")
    }

    func testParallelSessions_DefaultAndRange() async throws {
        XCTAssertEqual(WatchmanParallelSessions.allCases.map(\.rawValue), ["1", "2", "3", "4", "5", "6"])
        XCTAssertEqual(WatchmanParallelSessions.unset, .three)
        let settings = try JSONDecoder().decode(WatchmanProjectSettings.self, from: Data(Fixtures.settings().utf8))
        XCTAssertEqual(settings.parallelSessions, "3")
        XCTAssertEqual(settings.sources.parallelSessions, "default")
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings())
        XCTAssertEqual(model.parallelSessions, .three)
        let own = await Fixtures.model(rows: Fixtures.rows(parallelSessions: "6"), settings: Fixtures.settings())
        XCTAssertEqual(own.parallelSessions, .six)
        XCTAssertEqual(WatchmanSetupCopy.sessionsAtOnce, "Sessions at once")
    }

    func testParallelSessions_UnknownReadsAsThree() async {
        for stored in ["", "0", "7", "many"] {
            XCTAssertEqual(WatchmanParallelSessions(stored: stored), .three, stored)
        }
        let model = await Fixtures.model(rows: Fixtures.rows(parallelSessions: "9"), settings: Fixtures.settings())
        XCTAssertEqual(model.parallelSessions, .three)
    }

    /// The row's value comes from the project's own `parallel_sessions` row.
    func testParallelSessionsRowIsReadFromTheDatabase() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let id = try TestDatabase.insertWorkbench(db, name: "acme-web")
            XCTAssertNil(try WatchmanProjectSettingsQueries.rows(db, workbenchID: id)?.parallelSessions)
            try db.execute(sql: """
                INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at)
                VALUES (?, 'parallel_sessions', '5', '2026-12-09T12:00:00Z')
                """, arguments: [id])
            XCTAssertEqual(try WatchmanProjectSettingsQueries.rows(db, workbenchID: id)?.parallelSessions, "5")
        }
    }

    /// A pick writes that key alone, also the default's own value; a failure keeps the stored value under its line.
    func testSetCheckinEveryWritesOnlyTheKey() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings(), runner: runner)
        let saved = await model.setCheckinEvery(.every2h)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [setTwoHours])
        XCTAssertNil(model.checkinError)

        // The stand-in database still holds no row, so the reload shows the default again.
        runner.fail("set", stderr: "database is locked")
        let failed = await model.setCheckinEvery(.off)
        XCTAssertFalse(failed)
        XCTAssertEqual(model.checkinEvery, .m30)
        XCTAssertEqual(model.checkinError, "Couldn't save: database is locked")
        XCTAssertNil(model.mergeError, "each row has its own line")
    }

    /// A pick writes that key alone; a refused write and a call cut half-way keep the stored value.
    func testSetParallelSessionsWritesOnlyTheKey() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let model = await Fixtures.model(rows: Fixtures.rows(), settings: Fixtures.settings(), runner: runner)
        let saved = await model.setParallelSessions(.five)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [setFiveSessions])
        XCTAssertNil(model.sessionsError)

        runner.fail("set", stderr: "database is locked")
        let refused = await model.setParallelSessions(.one)
        XCTAssertFalse(refused)
        XCTAssertEqual(model.parallelSessions, .three)
        XCTAssertEqual(model.sessionsError, "Couldn't save: database is locked")
        XCTAssertNil(model.checkinError, "each row has its own line")

        runner.fail("set", CancellationError())
        let cut = await model.setParallelSessions(.six)
        XCTAssertFalse(cut)
        XCTAssertEqual(model.parallelSessions, .three)
        XCTAssertNotNil(model.sessionsError)
        XCTAssertFalse(model.isSaving)
    }

    func testMenuCopy() {
        XCTAssertEqual(WatchmanCheckinEvery.allCases.map(WatchmanSetupCopy.checkin),
                       ["Off", "Every 15 min", "Every 30 min", "Every hour", "Every 2 h", "Every 3 h", "Every 4 h",
                        "Every 6 h"])
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.every2h), "2 h")
        XCTAssertEqual(WatchmanSetupCopy.checkinPill(.off), "Off")
        XCTAssertEqual(WatchmanSetupCopy.progressReport, "Progress report")
        XCTAssertEqual(WatchmanSetupCopy.progressReportCaption,
                       "While a goal is handed over, Watchman checks the plan and writes a short report in the goal chat.")
    }
}
