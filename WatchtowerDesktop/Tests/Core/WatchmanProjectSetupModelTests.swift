import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The Watchman section's model: what it reads, its `settings set` calls,
/// and each failure's line.
@MainActor
final class WatchmanProjectSetupModelTests: XCTestCase {
    private typealias Fixtures = WatchmanSetupFixtures

    /// The rows the model reads, changed by a test as the CLI's write would.
    private final class Store: @unchecked Sendable {
        private let lock = NSLock()
        private var value: Result<WatchmanProjectRows?, Error>
        init(_ rows: WatchmanProjectRows?) { value = .success(rows) }
        func set(_ rows: WatchmanProjectRows?) { lock.withLock { value = .success(rows) } }
        func fail(_ error: Error) { lock.withLock { value = .failure(error) } }
        func read() throws -> WatchmanProjectRows? { try lock.withLock { value }.get() }
    }

    private func make(
        _ rows: WatchmanProjectRows? = Fixtures.rows(), settings: String = Fixtures.settings(), workbench: Int64 = 1
    ) async -> (model: WatchmanProjectSetupModel, runner: ScriptedSetupRunner, store: Store) {
        let runner = ScriptedSetupRunner(settings: settings)
        let store = Store(rows)
        let model = WatchmanProjectSetupModel(workbenchID: workbench, runner: runner) { _ in try store.read() }
        await model.load()
        return (model, runner, store)
    }

    private let setUmbrella = ["watchman", "settings", "set", "--workbench", "1", "--key", "auto_merge", "--value", "umbrella"]

    // MARK: - Reads

    func testLoadAsksForItsWorkbench() async {
        let (model, runner, _) = await make(Fixtures.rows(goal: "Ship billing"))
        XCTAssertEqual(runner.invocations, [["watchman", "settings", "get", "--workbench", "1", "--json"]])
        XCTAssertEqual(model.rows?.name, "acme-web")
        XCTAssertEqual(model.rows?.goal, "Ship billing")
        XCTAssertFalse(model.isLoading)
    }

    func testStoredMergeChoiceWins() async {
        let saved = await make(Fixtures.rows(autoMerge: "off"), settings: Fixtures.settings(autoMerge: "off", source: "project"))
        XCTAssertEqual(saved.model.mergeChoice, .off)
        let unread = WatchmanProjectSetupModel(workbenchID: 1, runner: ScriptedSetupRunner(settings: "")) { _ in nil }
        XCTAssertNil(unread.mergeChoice, "nothing is shown before anything is read")
    }

    /// A value this version does not know stands for off, as in Go.
    func testUnknownStoredValueReadsAsOff() async {
        let (model, _, _) = await make(Fixtures.rows(autoMerge: "someday"))
        XCTAssertEqual(model.mergeChoice, .off)
    }

    /// The default is the CLI's to name; unknown while it cannot be read.
    func testDefaultMergeComesFromTheCLI() async {
        let (model, runner, _) = await make()
        XCTAssertEqual(model.mergeChoice, .all)
        runner.fail("get", CLIRunnerError.binaryNotFound)
        let unread = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in Fixtures.rows() }
        await unread.load()
        XCTAssertNil(unread.mergeChoice)
    }

    func testLearningLineIsOptional() async {
        let without = await make().model
        XCTAssertNil(without.learningLine)
        let empty = await make(settings: Fixtures.settings(learningLine: "")).model
        XCTAssertNil(empty.learningLine)
        let with = await make(settings: Fixtures.settings(learningLine: "Learning… 340 of 1 850")).model
        XCTAssertEqual(with.learningLine, "Learning… 340 of 1 850")
    }

    /// No CLI when the section opens: the rows show with the line and no
    /// merge choice made for the owner; the next read fills it.
    func testCLIMissingOnOpen() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        runner.fail("get", CLIRunnerError.binaryNotFound)
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in Fixtures.rows() }
        await model.load()
        XCTAssertNotNil(model.rows)
        XCTAssertNil(model.mergeChoice)
        XCTAssertNotNil(model.settingsError)

        runner.succeed("get", stdout: Fixtures.settings())
        await model.load()
        XCTAssertNil(model.settingsError)
        XCTAssertEqual(model.mergeChoice, .all)
    }

    func testCLIFailureAndUnreadableReplyShowALine() async {
        let (model, runner, _) = await make()
        runner.fail("get", stderr: "database is locked\nmore")
        await model.load()
        XCTAssertEqual(model.settingsError, "Couldn't read the Watchman settings: database is locked")
        XCTAssertEqual(model.settings?.autoMerge, "all", "the last reply stays")
        runner.succeed("get", stdout: "not json")
        await model.load()
        XCTAssertNotNil(model.settingsError)
    }

    func testRowsReadFailureKeepsTheLastRows() async {
        let (model, _, store) = await make()
        store.fail(CLIRunnerError.nonZeroExit(code: 1, stderr: "disk I/O error"))
        await model.load()
        XCTAssertEqual(model.readError, "Couldn't read the project's setup: disk I/O error")
        XCTAssertNotNil(model.rows)
        store.set(Fixtures.rows())
        await model.load()
        XCTAssertNil(model.readError)
    }

    func testCancelledReadShowsNoError() async {
        let (model, runner, store) = await make()
        store.fail(CancellationError())
        runner.fail("get", CancellationError())
        await model.load()
        XCTAssertNil(model.readError)
        XCTAssertNil(model.settingsError)
        XCTAssertFalse(model.isLoading)
    }

    /// The view that started the newest read went away: the older read's
    /// answer is dropped, so the newest one still has to land.
    func testReadOutlivesTheViewThatStartedIt() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in Fixtures.rows() }
        runner.hold("get")
        let older = Task { await model.load() }
        await runner.untilCalled("get")
        let newer = Task { await model.load() }
        await runner.untilCalled("get", times: 2)
        newer.cancel()
        runner.release("get")
        await older.value
        await newer.value
        XCTAssertNotNil(model.settings)
        XCTAssertFalse(model.isLoading)
    }

    func testWorkbenchGone() async {
        let (model, runner, store) = await make()
        store.set(nil)
        await model.load()
        XCTAssertTrue(model.isGone)
        XCTAssertEqual(runner.calls("get").count, 1, "no CLI call for a workbench that is gone")
    }

    /// Two clicks while a save runs: one call.
    func testDoubleSetMergeRunsOnce() async {
        let (model, runner, _) = await make()
        runner.hold("set")
        let first = Task { await model.setMerge(.all) }
        await runner.untilCalled("set")
        XCTAssertTrue(model.isSaving)
        let second = await model.setMerge(.off)
        XCTAssertFalse(second)
        let review = await model.setReview(.plan, .me)
        XCTAssertFalse(review)
        runner.release("set")
        let saved = await first.value
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set").count, 1)
    }

    /// A read that started before a save returns after it: its old answer
    /// is dropped.
    func testReadFromBeforeASaveIsDropped() async {
        let (model, runner, store) = await make()
        runner.hold("get")
        let stale = Task { await model.load() }
        await runner.untilCalled("get", times: 2)
        store.set(Fixtures.rows(autoMerge: "umbrella"))
        runner.succeed("get", stdout: Fixtures.settings(autoMerge: "umbrella", source: "project"))
        let save = Task { await model.setMerge(.umbrella) }
        await runner.untilCalled("get", times: 3)
        XCTAssertEqual(model.rows?.autoMerge, "umbrella")
        runner.release("get")
        await stale.value
        _ = await save.value
        XCTAssertEqual(model.rows?.autoMerge, "umbrella")
        XCTAssertEqual(model.mergeChoice, .umbrella)
        XCTAssertEqual(model.settings?.autoMerge, "umbrella")
    }

    /// The view moved to another workbench while the first one's call runs:
    /// each workbench has its own model, so the late answer stays there.
    func testLateAnswerStaysInItsWorkbench() async {
        let (first, runner, _) = await make()
        runner.hold("set")
        runner.fail("set", stderr: "database is locked")
        let save = Task { await first.setMerge(.all) }
        await runner.untilCalled("set")
        let (second, _, _) = await make(Fixtures.rows(name: "acme-api"), settings: Fixtures.settings(workbench: 2), workbench: 2)
        runner.release("set")
        _ = await save.value
        XCTAssertNotNil(first.mergeError)
        XCTAssertNil(second.mergeError)
        XCTAssertNil(second.rows?.autoMerge)
    }

    // MARK: - The section

    func testSetMergeWritesOnlyTheKey() async {
        let (model, runner, store) = await make(Fixtures.rows(goal: "Ship billing"))
        // The default's own value is still written: the project now has one.
        store.set(Fixtures.rows(autoMerge: "all", goal: "Ship billing"))
        let saved = await model.setMerge(.all)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [Array(setUmbrella.dropLast()) + ["all"]])
        XCTAssertEqual(model.rows?.autoMerge, "all")

        runner.fail("set", stderr: "database is locked")
        let failed = await model.setMerge(.off)
        XCTAssertFalse(failed)
        XCTAssertEqual(model.mergeChoice, .all)
        XCTAssertEqual(model.mergeError, "Couldn't save: database is locked")
        XCTAssertNil(model.reviewError, "the approver rows have their own line")
    }

    func testFailedSetMergeReadsAgain() async {
        let (model, runner, store) = await make(Fixtures.rows(autoMerge: "all"))
        runner.fail("set", stderr: "", code: -1)
        store.set(Fixtures.rows(autoMerge: "off"))
        _ = await model.setMerge(.off)
        XCTAssertEqual(model.mergeChoice, .off)
        XCTAssertEqual(model.mergeError, "Couldn't save: timed out")
    }

    func testRemoveLimit() async {
        let (model, runner, store) = await make()
        store.set(Fixtures.rows(limits: []))
        await model.removeLimit(id: 4)
        XCTAssertEqual(runner.calls("remove"), [["watchman", "limits", "remove", "--id", "4"]])
        XCTAssertEqual(model.rows?.limits, [])
        XCTAssertNil(model.limitNote)
    }

    /// The limit is gone, but hooks may still read the old file: say it.
    func testRemoveLimitShowsTheSidecarWarning() async {
        let (model, runner, store) = await make()
        let warning = "warning: the arm sidecar was not rewritten (the daemon rewrites it at its next cycle): disk full"
        runner.succeed("remove", stderr: "some log line\n\(warning)\n")
        store.set(Fixtures.rows(limits: []))
        await model.removeLimit(id: 4)
        XCTAssertEqual(model.rows?.limits, [])
        XCTAssertEqual(model.limitNote, .warning(warning))
    }

    func testRemoveLimitFailureKeepsTheRow() async {
        let (model, runner, _) = await make()
        runner.fail("remove", stderr: "database is locked")
        await model.removeLimit(id: 4)
        XCTAssertEqual(model.rows?.limits.map(\.id), [4])
        XCTAssertEqual(model.limitNote, .error("Couldn't remove the limit: database is locked"))
        XCTAssertTrue(model.removing.isEmpty)
    }

    func testDoubleRemoveRunsOnce() async {
        let (model, runner, _) = await make()
        runner.hold("remove")
        let first = Task { await model.removeLimit(id: 4) }
        await runner.untilCalled("remove")
        await model.removeLimit(id: 4)
        runner.release("remove")
        await first.value
        XCTAssertEqual(runner.calls("remove").count, 1)
    }

    // MARK: - I merged it

    func testMergedReturnsTheRefusal() async {
        let (model, runner, _) = await make()
        let done = await model.merged(item: 12)
        XCTAssertNil(done)
        runner.fail("merged", stderr: "item 12: not in feature/billing yet")
        let refused = await model.merged(item: 12, anyway: true)
        XCTAssertEqual(refused, "item 12: not in feature/billing yet")
        XCTAssertEqual(runner.calls("merged"), [
            ["watchman", "merged", "--item", "12"], ["watchman", "merged", "--item", "12", "--anyway"]
        ])
    }

    // MARK: - The database read

    func testRowsComeFromTheDatabase() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let id = try TestDatabase.insertWorkbench(db, name: "acme-web")
            let other = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
            XCTAssertEqual(try WatchmanProjectSettingsQueries.rows(db, workbenchID: id),
                           WatchmanProjectRows(name: "acme-web", autoMerge: nil, goal: "", limits: []))
            try db.execute(sql: """
                INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at)
                VALUES (?, 'auto_merge', 'umbrella', '2026-12-09T12:00:00Z')
                """, arguments: [id])
            try db.execute(sql: """
                INSERT INTO watchman_instructions (scope, ref_id, text, updated_at)
                VALUES ('workbench', ?, 'Ship billing', '2026-12-09T12:00:00Z')
                """, arguments: [id])
            try db.execute(sql: """
                INSERT INTO watchman_extra_limits (kind, pattern, created_at, added_via) VALUES
                ('command', 'terraform apply', '2026-12-09T12:00:00Z', 'chat'),
                ('tool', 'create_page', '2026-11-20T12:00:00Z', NULL)
                """)
            try db.execute(sql: """
                INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES
                (?, 'review_design', 'me', '2026-12-09T12:00:00Z'), (?, 'review_plan', 'watchman', '2026-12-09T12:00:00Z'),
                (?, 'review_spec', 'someday', '2026-12-09T12:00:00Z')
                """, arguments: [id, id, other])
            let rows = try XCTUnwrap(WatchmanProjectSettingsQueries.rows(db, workbenchID: id))
            XCTAssertEqual(rows.reviews, [.design: .me, .plan: .watchman], "an unset one is missing")
            XCTAssertEqual(rows.autoMerge, "umbrella")
            XCTAssertEqual(rows.goal, "Ship billing")
            XCTAssertEqual(rows.limits.map(\.pattern), ["terraform apply", "create_page"])
            XCTAssertEqual(rows.limits.map(\.addedVia), ["chat", nil])
            let otherRows = try XCTUnwrap(WatchmanProjectSettingsQueries.rows(db, workbenchID: other))
            XCTAssertNil(otherRows.autoMerge, "a setting belongs to its project")
            XCTAssertEqual(otherRows.reviews, [.spec: .me], "an unlisted value reads me, as in Go")
            XCTAssertEqual(otherRows.limits.count, 2, "limits are for all projects")
            XCTAssertNil(try WatchmanProjectSettingsQueries.rows(db, workbenchID: 999))
        }
    }

    // MARK: - Who approves

    private let noReviews = Fixtures.settings(reviews: [:])

    /// A Project setup control sends its own key alone; a failed save shows
    /// its line and the stored value.
    func testRowSavesOneKey() async {
        let (model, runner, store) = await make(Fixtures.rows(autoMerge: "off", reviews: Fixtures.mockupReviews),
                                                settings: Fixtures.settings(reviews: Fixtures.mockupReviews))
        XCTAssertEqual(model.reviewer(.spec), .me)
        store.set(Fixtures.rows(autoMerge: "off", reviews: [.design: .me, .spec: .watchman, .plan: .watchman]))
        let saved = await model.setReview(.spec, .watchman)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [["watchman", "settings", "set", "--workbench", "1", "--key", "review_spec",
                                              "--value", "watchman"]])
        XCTAssertEqual(model.reviewer(.spec), .watchman)

        runner.fail("set", stderr: "database is locked")
        let failed = await model.setReview(.design, .watchman)
        XCTAssertFalse(failed)
        XCTAssertEqual(model.reviewer(.design), .me, "the stored value")
        XCTAssertEqual(model.reviewError, "Couldn't save: database is locked")
        XCTAssertNil(model.mergeError)
    }

    /// Unset in the project: no segment is selected, and picking Watchman
    /// (the default Go reads) saves it.
    func testUnsetRowSavesTheDefault() async {
        let (model, runner, store) = await make(Fixtures.rows(reviews: [:]), settings: noReviews)
        XCTAssertNil(model.reviewer(.plan))
        store.set(Fixtures.rows(reviews: [.plan: .watchman]))
        let saved = await model.setReview(.plan, .watchman)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [["watchman", "settings", "set", "--workbench", "1", "--key", "review_plan",
                                              "--value", "watchman"]])
        XCTAssertEqual(model.reviewer(.plan), .watchman)
        XCTAssertNil(model.reviewer(.spec))
    }
}
