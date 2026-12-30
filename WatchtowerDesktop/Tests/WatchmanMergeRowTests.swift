import GRDB
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The merging menu's write (spec 2026-12-29-watchman-manager §5.8): the owner verb writes the rule, the row says only
/// what the database holds, and each way the command can end. The CLI is a fake that writes the test's database.
@MainActor
final class WatchmanMergeRowTests: XCTestCase {
    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var calls: [[String]] = []
        private var started: [CheckedContinuation<Void, Never>] = []
        private var over = false
        private let answer: @Sendable () async throws -> CLICapturedResult

        init(_ answer: @escaping @Sendable () async throws -> CLICapturedResult) { self.answer = answer }

        var invocations: [[String]] { lock.withLock { calls } }

        /// Until the command runs, or until `write` ended without it, so a write that runs nothing fails and does not hang.
        func untilCalled(by write: Task<Void, Never>) async {
            Task {
                await write.value
                resumeWaiting { over = true }
            }
            await withCheckedContinuation { continuation in
                let now = lock.withLock { () -> Bool in
                    let now = over || !calls.isEmpty
                    if !now { started.append(continuation) }
                    return now
                }
                if now { continuation.resume() }
            }
        }

        func run(args: [String]) async throws -> Data { try await capture(args: args, timeout: 0).stdout }

        func capture(args: [String], timeout _: TimeInterval) async throws -> CLICapturedResult {
            resumeWaiting { calls.append(args) }
            // A second one, which no test expects, must not wait at the first one's gate.
            guard invocations.count == 1 else { throw CLIRunnerError.binaryNotFound }
            return try await answer()
        }

        private func resumeWaiting(_ change: () -> Void) {
            let waiting = lock.withLock {
                change()
                defer { started = [] }
                return started
            }
            waiting.forEach { $0.resume() }
        }
    }

    private var pool: DatabasePool!
    private var path = ""
    private var goal: Int64 = 0
    private var session: Int64 = 0
    private let saved = CLICapturedResult(stdout: Data(#"{"ok":true}"#.utf8), exitCode: 0)
    private let refused = CLICapturedResult(
        stdout: Data(#"{"ok":false,"error":"target 4: this target has no goal"}"#.utf8), exitCode: 1)

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        (goal, session) = try await pool.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let goal = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: goal)
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            try TestDatabase.setSessionTarget(db, session: session, target: goal)
            return (goal, session)
        }
    }

    override func tearDown() async throws {
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    private func model(_ center: WatchmanCenter) -> WatchmanSessionViewModel {
        let pool: DatabasePool = pool
        center.readPanel = { session in try await pool.read { try WatchmanSessionSnapshot.read($0, session: session) } }
        return WatchmanSessionViewModel(sessionID: session, deps: WatchmanSessionView.deps(center, session: session))
    }

    private func store(_ cap: String) async throws {
        try await pool.write { [goal] in try TestDatabase.setMergeCap($0, target: goal, cap) }
    }

    private func text(_ model: WatchmanSessionViewModel) -> String? { model.panel?.merge.text }

    func testAChoiceRunsTheVerbAndShowsWhatWasStored() async throws {
        let (pool, goal, saved) = (try XCTUnwrap(pool), goal, saved)
        let runner = Runner {
            try await pool.write { try TestDatabase.setMergeCap($0, target: goal, "umbrella") }
            return saved
        }
        let center = WatchmanCenter(runner: runner)
        let model = model(center)
        await model.load()
        XCTAssertEqual(text(model), "Watchman merges everything, main included")
        await model.setMergeCap(.umbrella, on: goal)
        XCTAssertEqual(runner.invocations, [WatchmanGoalMerge.arguments(target: goal, cap: .umbrella)])
        XCTAssertEqual(text(model), "Watchman merges tasks, I merge into main")
        XCTAssertNil(model.mergeError)
        XCTAssertFalse(model.isSavingMerge)
    }

    /// Exit 1, no reply, a CLI that did not start: the old rule stays with one fixed line, never the command's words.
    func testARuleNotSavedKeepsTheOldOne() async throws {
        let refused = refused
        try await store("umbrella")
        let answers: [@Sendable () async throws -> CLICapturedResult] = [
            { refused },
            { CLICapturedResult(stdout: Data(), exitCode: 2, stderr: "panic: secret detail") },
            { CLICapturedResult(stdout: Data(), exitCode: -1) },
            { throw CLIRunnerError.binaryNotFound }
        ]
        for answer in answers {
            let center = WatchmanCenter(runner: Runner(answer))
            let model = model(center)
            await model.load()
            await model.setMergeCap(.off, on: goal)
            XCTAssertEqual(text(model), "Watchman merges tasks, I merge into main")
            XCTAssertEqual(model.mergeError, "Couldn't save who merges.")
            let row = try WatchmanMergeRow(model: model, target: goal, menu: XCTUnwrap(model.panel).merge).inspect()
            XCTAssertNoThrow(try row.find(text: "Couldn't save who merges."))
            model.dismissMergeError()
            XCTAssertNil(model.mergeError)
        }
    }

    /// The command wrote the rule and its reply was lost: the row says the new rule, and no error beside it.
    func testALostReplyOfASavedRuleIsNoError() async throws {
        let (pool, goal) = (try XCTUnwrap(pool), goal)
        let center = WatchmanCenter(runner: Runner {
            try await pool.write { try TestDatabase.setMergeCap($0, target: goal, "off") }
            return CLICapturedResult(stdout: Data(), exitCode: -1)
        })
        let model = model(center)
        await model.load()
        await model.setMergeCap(.off, on: goal)
        XCTAssertEqual(text(model), "I merge everything")
        XCTAssertNil(model.mergeError)
    }

    /// Watchman narrowed the rule while the owner's command ran: the row says the stored one, never the choice, and
    /// takes no second choice until it was read.
    func testTheRowNeverShowsAChoiceTheDatabaseDoesNotHold() async throws {
        let gate = AsyncGate()
        let saved = saved
        let runner = Runner {
            await gate.wait()
            return saved
        }
        let center = WatchmanCenter(runner: runner)
        let model = model(center)
        await model.load()
        let write = Task { [goal] in await model.setMergeCap(.umbrella, on: goal) }
        await runner.untilCalled(by: write)
        XCTAssertTrue(model.isSavingMerge)
        XCTAssertEqual(text(model), "Watchman merges everything, main included", "not before it is stored")
        await model.setMergeCap(.project, on: goal)
        XCTAssertEqual(runner.invocations.count, 1, "one choice at a time")
        try await store("off")
        gate.release()
        await write.value
        XCTAssertEqual(text(model), "I merge everything")
        XCTAssertFalse(model.isSavingMerge)
    }

    /// Nothing keeps the model once its write ended (the running call holds it until then), and a new one reads the
    /// stored rule.
    func testNothingKeepsTheModelAfterAWriteAndANewOneReadsTheRule() async throws {
        let gate = AsyncGate()
        let (pool, goal, saved) = (try XCTUnwrap(pool), goal, saved)
        let runner = Runner {
            await gate.wait()
            try await pool.write { try TestDatabase.setMergeCap($0, target: goal, "umbrella") }
            return saved
        }
        let center = WatchmanCenter(runner: runner)
        var closed: WatchmanSessionViewModel? = model(center)
        await closed?.load()
        weak let gone = closed
        let write: Task<Void, Never> = Task { [weak closed] in await closed?.setMergeCap(.umbrella, on: goal) }
        await runner.untilCalled(by: write)
        XCTAssertEqual(runner.invocations.count, 1, "the command is under way")
        closed = nil
        gate.release()
        await write.value
        XCTAssertNil(gone, "something kept the model after its write")
        XCTAssertTrue(center.savingMergeCaps.isEmpty)
        let reopened = model(center)
        await reopened.load()
        XCTAssertEqual(text(reopened), "Watchman merges tasks, I merge into main")
        XCTAssertFalse(reopened.isSavingMerge)
        XCTAssertNil(reopened.mergeError)
    }

    /// The app restarted while the command ran (the CLI finishes on its own): a new center knows of no write, says the
    /// rule that is stored, and the new one once it is.
    func testARestartMidWriteReadsTheStoredRule() async throws {
        let gate = AsyncGate()
        let (pool, goal, saved) = (try XCTUnwrap(pool), goal, saved)
        let runner = Runner {
            await gate.wait()
            try await pool.write { try TestDatabase.setMergeCap($0, target: goal, "umbrella") }
            return saved
        }
        let old = WatchmanCenter(runner: runner)
        let before = model(old)
        await before.load()
        let write = Task { await before.setMergeCap(.umbrella, on: goal) }
        await runner.untilCalled(by: write)
        XCTAssertEqual(runner.invocations.count, 1, "the command is under way")
        let new = WatchmanCenter(runner: Runner { saved })
        let restarted = model(new)
        await restarted.load()
        XCTAssertEqual(text(restarted), "Watchman merges everything, main included", "not stored yet")
        XCTAssertFalse(restarted.isSavingMerge)
        gate.release()
        await write.value
        await restarted.load()
        XCTAssertEqual(text(restarted), "Watchman merges tasks, I merge into main")
        XCTAssertNil(restarted.mergeError)
        // The views hold their center weakly: without these it is gone at the last use above.
        withExtendedLifetime((old, new)) {}
    }

    /// The panel moved to another goal with the menu open: the menu closes, and a press already made writes the goal it
    /// was made for.
    func testAChoiceIsForTheGoalTheMenuWasOpenedFor() async throws {
        let other = try await pool.write { [session] db in
            let project: Int64 = try XCTUnwrap(Int64.fetchOne(
                db, sql: "SELECT project_id FROM terminal_sessions WHERE id = ?", arguments: [session]))
            let other = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            try TestDatabase.insertWatchmanGoal(db, target: other)
            return other
        }
        let saved = saved
        let runner = Runner { saved }
        let center = WatchmanCenter(runner: runner)
        let model = model(center)
        await model.load()
        model.openMergeMenu(on: goal)
        await model.load()
        let opened = try XCTUnwrap(model.mergeMenu, "a reread of the same goal leaves it open")
        try await pool.write { [session] in try TestDatabase.setSessionTarget($0, session: session, target: other) }
        await model.load()
        XCTAssertEqual(model.panel?.targetID, other)
        XCTAssertNil(model.mergeMenu)
        await model.setMergeCap(.off, on: opened.id)
        XCTAssertEqual(runner.invocations, [WatchmanGoalMerge.arguments(target: goal, cap: .off)])
        model.openMergeMenu(on: goal)
        XCTAssertNil(model.mergeMenu, "a row drawn before the move opens nothing")
    }

    /// The view left and opened again, or another session on the goal, while the command runs: no second one that the
    /// first could overwrite.
    func testOneChoiceAtATimeForAGoalInEveryView() async throws {
        let gate = AsyncGate()
        let saved = saved
        let runner = Runner {
            await gate.wait()
            return saved
        }
        let center = WatchmanCenter(runner: runner)
        let (first, second) = (model(center), model(center))
        await first.load()
        await second.load()
        let write = Task { [goal] in await first.setMergeCap(.umbrella, on: goal) }
        await runner.untilCalled(by: write)
        XCTAssertTrue(second.isSavingMerge)
        await second.setMergeCap(.off, on: goal)
        XCTAssertEqual(runner.invocations, [WatchmanGoalMerge.arguments(target: goal, cap: .umbrella)])
        XCTAssertNil(second.mergeError, "refused, not failed")
        gate.release()
        await write.value
        XCTAssertFalse(first.isSavingMerge)
        XCTAssertFalse(second.isSavingMerge)
    }

    /// The reply was lost and the reread overtaken by the panel's own: the line goes once a read shows the rule stored.
    func testAnOvertakenRereadLeavesNoFalseError() async throws {
        let (pool, goal) = (try XCTUnwrap(pool), goal)
        let center = WatchmanCenter(runner: Runner {
            try await pool.write { try TestDatabase.setMergeCap($0, target: goal, "off") }
            return CLICapturedResult(stdout: Data(), exitCode: -1)
        })
        let reads = HeldReads()
        let session = session
        var deps = WatchmanSessionView.deps(center, session: session)
        deps.read = { session in
            await reads.next()
            return try await pool.read { try WatchmanSessionSnapshot.read($0, session: session) }
        }
        let model = WatchmanSessionViewModel(sessionID: session, deps: deps)
        await model.load()
        let write = Task { await model.setMergeCap(.off, on: goal) }
        await reads.reread.untilStarted(by: write)
        // A write that skips its reread: the poll below would take the reread's gate and never be let go.
        guard reads.count == 2 else {
            reads.reread.end.release()
            reads.poll.end.release()
            await write.value
            return XCTFail("\(reads.count) reads: the write never reread the panel")
        }
        let poll = Task { await model.load() }
        await reads.poll.untilStarted(by: poll)
        guard reads.count == 3 else {
            reads.reread.end.release()
            reads.poll.end.release()
            await write.value
            await poll.value
            return XCTFail("\(reads.count) reads: the reread or the panel's own never came")
        }
        reads.reread.end.release()
        await write.value
        XCTAssertNotNil(model.mergeError, "not known yet")
        reads.poll.end.release()
        await poll.value
        XCTAssertEqual(text(model), "I merge everything")
        XCTAssertNil(model.mergeError)
    }

    /// The first read goes through; the reread after the write and the panel's own wait until they are let go.
    private final class HeldReads: @unchecked Sendable {
        struct Held {
            let start = AsyncGate()
            let end = AsyncGate()

            /// Ends with `task` too, so a read that never comes fails the test and does not hang it.
            func untilStarted(by task: Task<Void, Never>) async {
                Task {
                    await task.value
                    start.release()
                }
                await start.wait()
            }
        }

        let reread = Held()
        let poll = Held()
        private let lock = NSLock()
        private var reads = 0
        var count: Int { lock.withLock { reads } }

        func next() async {
            let number = lock.withLock { () -> Int in
                reads += 1
                return reads
            }
            guard let held = [2: reread, 3: poll][number] else { return }
            held.start.release()
            await held.end.wait()
        }
    }

    /// The goal went away in between: the verb refuses, and there is no row and no line left behind.
    func testAGoalRemovedMeanwhileLeavesNoRow() async throws {
        let (pool, goal, refused) = (try XCTUnwrap(pool), goal, refused)
        let center = WatchmanCenter(runner: Runner {
            try await pool.write { try $0.execute(sql: "DELETE FROM watchman_goals WHERE target_id = ?", arguments: [goal]) }
            return refused
        })
        let model = model(center)
        await model.load()
        await model.setMergeCap(.off, on: goal)
        XCTAssertNil(model.panel)
        XCTAssertNil(model.mergeError)
        XCTAssertFalse(model.isSavingMerge)
    }

    /// Watchman reached the goal and narrowed its rule while the owner's command, which then stored nothing, ran: the
    /// row says the stored rule, never the choice.
    func testAGoalReachedMeanwhileShowsTheStoredRule() async throws {
        let gate = AsyncGate()
        let runner = Runner {
            await gate.wait()
            return CLICapturedResult(stdout: Data(), exitCode: 1)
        }
        let center = WatchmanCenter(runner: runner)
        let model = model(center)
        await model.load()
        let write = Task { [goal] in await model.setMergeCap(.umbrella, on: goal) }
        await runner.untilCalled(by: write)
        XCTAssertEqual(runner.invocations.count, 1, "the command is under way")
        try await pool.write { [goal] db in
            try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T09:00:00Z' WHERE target_id = ?",
                           arguments: [goal])
            try TestDatabase.setMergeCap(db, target: goal, "off")
        }
        gate.release()
        await write.value
        XCTAssertTrue(model.isReached)
        XCTAssertEqual(text(model), "I merge everything")
        XCTAssertEqual(model.mergeError, "Couldn't save who merges.")
        XCTAssertFalse(model.isSavingMerge)
        withExtendedLifetime(center) {}
    }

    /// The same reach, and the verb succeeds: the stored rule and no error.
    func testAChoiceSavedOnAGoalReachedMeanwhileShowsIt() async throws {
        let (pool, goal, saved) = (try XCTUnwrap(pool), goal, saved)
        let center = WatchmanCenter(runner: Runner {
            try await pool.write { db in
                try db.execute(sql: "UPDATE watchman_goals SET reached_at = '2026-12-10T09:00:00Z' WHERE target_id = ?",
                               arguments: [goal])
                try TestDatabase.setMergeCap(db, target: goal, "off")
            }
            return saved
        })
        let model = model(center)
        await model.load()
        await model.setMergeCap(.off, on: goal)
        XCTAssertTrue(model.isReached)
        XCTAssertEqual(text(model), "I merge everything")
        XCTAssertNil(model.mergeError)
    }

    /// The row and the open menu draw what the plan says; a press gives its rule.
    func testTheMenuDrawsItsEntries() throws {
        let menu = WatchmanGoalMerge(autoMerge: "all", cap: .umbrella, treeCap: .umbrella)
        var chosen: [WatchmanMergeCap] = []
        let choices = try WatchmanMergeChoices(menu: menu) { chosen.append($0) }.inspect()
        for (entry, mark) in zip(menu.entries, ["○", "✓", "○"]) {
            let row = try choices.find(WatchmanPanelRow.self) { try $0.actualView().text == entry.text }
            XCTAssertEqual(try row.actualView().mark, mark)
            try row.find(ViewType.Button.self).tap()
        }
        XCTAssertEqual(chosen, [.project, .umbrella, .off])
    }
}
