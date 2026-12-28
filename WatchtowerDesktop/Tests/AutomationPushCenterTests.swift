import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Go's side of the push queue: records every call and answers as the test
/// says. A held call waits for its gate. No process is spawned.
private final class PushGo: CLIRunnerProtocol, @unchecked Sendable {
    typealias Push = @Sendable ([String]) async throws -> String

    static let done = #"{"busy":false,"results":[]}"#
    static let busy = #"{"busy":true,"results":[]}"#
    static let refusal = CLIRunnerError.nonZeroExit(code: 1, stderr: "settling the recipe: main changed since you looked")
    static let failure = CLIRunnerError.nonZeroExit(code: 1, stderr: "pushing recipes: database is locked")

    private let lock = NSLock()
    private var calls: [[String]] = []
    private var recipes: [PushStatusFixture] = []
    private var push: Push = { _ in PushGo.done }
    private var statusHook: @Sendable () async throws -> Void = {}
    private var resolveError: Error?
    private var resolveHook: @Sendable () async throws -> Void = {}
    private var markError: Error?
    private var running = ["push": 0, "git-status": 0]
    private var most = ["push": 0, "git-status": 0]

    var invocations: [[String]] { lock.withLock { calls } }
    /// The push runs, `--notified` marks left out, without the fixed parts.
    var pushes: [[String]] {
        invocations.filter { $0[1] == "push" && !$0.contains("--notified") }.map { Array($0.dropFirst(2).dropLast()) }
    }
    var marks: [String] {
        invocations.filter { $0.contains("--notified") }.map { "\($0[3])@\($0[5])" }
    }
    var reads: Int { invocations.filter { $0[1] == "git-status" }.count }
    var resolves: [[String]] { invocations.filter { $0[1] == "push-resolve" }.map { Array($0.dropFirst(2)) } }
    /// The most runs of a verb that were ever under way together.
    func most(_ verb: String) -> Int { lock.withLock { most[verb] ?? 0 } }

    func onPush(_ answer: @escaping Push) { lock.withLock { push = answer } }
    func onStatus(_ hook: @escaping @Sendable () async throws -> Void) { lock.withLock { statusHook = hook } }
    func setRecipes(_ all: [PushStatusFixture]) { lock.withLock { recipes = all } }
    func failResolve(_ error: Error?) { lock.withLock { resolveError = error } }
    func onResolve(_ hook: @escaping @Sendable () async throws -> Void) { lock.withLock { resolveHook = hook } }
    func failMarks(_ error: Error?) { lock.withLock { markError = error } }

    func run(args: [String]) async throws -> Data {
        guard args.first == "automations" else { return Data("{}".utf8) }
        lock.withLock { calls.append(args) }
        switch args[1] {
        case "push" where args.contains("--notified"):
            if let error = lock.withLock({ markError }) { throw error }
            return Data(Self.done.utf8)
        case "push":
            return try await counted("push") { Data(try await lock.withLock { push }(args).utf8) }
        case "git-status":
            return try await counted("git-status") {
                try await lock.withLock { statusHook }()
                return PushStatusFixture.json(lock.withLock { recipes })
            }
        case "push-resolve":
            if let error = lock.withLock({ resolveError }) { throw error }
            try await lock.withLock { resolveHook }()
            return Data()
        default:
            return Data("{}".utf8)
        }
    }

    private func counted(_ verb: String, _ body: () async throws -> Data) async throws -> Data {
        lock.withLock {
            running[verb, default: 0] += 1
            most[verb] = max(most[verb] ?? 0, running[verb] ?? 0)
        }
        defer { lock.withLock { running[verb, default: 0] -= 1 } }
        return try await body()
    }
}

@MainActor
final class AutomationPushCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var dbPath = ""
    private var centers: [AutomationPushCenter] = []
    private let go = PushGo()
    private var polls = HandOpenedSleeps()
    private let pages = HandOpenedSleeps()
    private var clock = Date(timeIntervalSince1970: 1_790_000_000)
    private var notices: [AutomationPushNotifier.Notice] = []
    private var network: [AsyncStream<Bool>.Continuation] = []

    private let recipe = "/tmp/acme/.watchtower/automations/1-digest.md"
    private let second = "/tmp/acme/.watchtower/automations/1-mail.md"

    override func setUp() async throws {
        try await super.setUp()
        (pool, dbPath) = try TestDatabase.createPool()
        try await pool.write { db in
            _ = try TestDatabase.insertWorkbench(db)
            _ = try TestDatabase.insertAutomation(db, workbenchID: 1)
        }
    }

    override func tearDown() async throws {
        centers.forEach { $0.stop() }
        centers = []
        pool = nil
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    // MARK: - Helpers

    private func makeCenter() -> AutomationPushCenter {
        let polls = HandOpenedSleeps()
        self.polls = polls
        let pages = pages
        let center = AutomationPushCenter(
            dbPool: pool, cli: AutomationsCLI(runner: go),
            notifier: AutomationPushNotifier { [weak self] in self?.notices.append($0) },
            network: { [weak self] in
                let (stream, continuation) = AsyncStream.makeStream(of: Bool.self)
                self?.network.append(continuation)
                return stream
            },
            now: { [weak self] in self?.clock ?? Date() },
            sleep: { duration in
                await (duration == AutomationPushCenter.pageInterval ? pages : polls).sleep()
            }
        )
        centers.append(center)
        return center
    }

    /// Nothing under way: no run, no press, no read.
    private func settled(_ center: AutomationPushCenter) async {
        await untilObserved { !center.isPushing && center.acting.isEmpty && !center.isReading }
    }

    /// Started, and its launch run with its status read are over.
    private func started(_ center: AutomationPushCenter) async {
        center.start()
        await polls.untilCalled(1)
        await settled(center)
    }

    /// One more turn of the 3 s poll, until the loop sleeps again.
    private func poll() async {
        let before = polls.callCount
        polls.open()
        await polls.untilCalled(before + 1)
    }

    private func pollAndSettle(_ center: AutomationPushCenter) async {
        await poll()
        await settled(center)
    }

    private func put(_ rows: PushRowFixture...) async throws {
        try await pool.write { db in try rows.forEach { try $0.write(db) } }
    }

    private func setState(_ path: String, _ state: String, synced: Bool) -> PushGo.Push {
        let pool: DatabasePool = pool
        return { _ in
            try await pool.write { db in
                try db.execute(sql: "UPDATE automation_pushes SET state = ?, synced = ? WHERE path = ?",
                               arguments: [state, synced, path])
            }
            return PushGo.done
        }
    }

    // MARK: - Runs

    func testStartsWhenARowIsDue() async throws {
        let center = makeCenter()
        await started(center)
        XCTAssertEqual(go.pushes, [["--retry-now"]])

        go.onPush(setState(recipe, "pushed", synced: true))
        try await put(PushRowFixture(path: recipe))
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes, [["--retry-now"], []])

        // Waiting for its moment, then past it.
        let later = clock.addingTimeInterval(120)
        try await put(PushRowFixture(path: recipe, state: "waiting_network", nextAttemptAt: AutomationDates.format(later)))
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 2, "its moment has not come")
        clock = later
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 3)

        // Sent, but the folder is not in step with main yet.
        try await put(PushRowFixture(path: recipe, state: "pushed", generation: 2, synced: false))
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 4)
        XCTAssertEqual(go.pushes.last, [])
    }

    func testDoesNothingWithoutDueRows() async throws {
        let later = AutomationDates.format(clock.addingTimeInterval(60))
        try await put(
            PushRowFixture(path: "/w/a.md", state: "refused_hook"), PushRowFixture(path: "/w/b.md", state: "conflict"),
            PushRowFixture(path: "/w/c.md", state: "refused_remote"), PushRowFixture(path: "/w/d.md", state: "refused_setup"),
            PushRowFixture(path: "/w/e.md", state: "pushed", synced: true), PushRowFixture(path: "/w/f.md", state: "idle", synced: true),
            PushRowFixture(path: "/w/g.md", state: "waiting_network", nextAttemptAt: later)
        )
        let center = makeCenter()
        await started(center)
        let reads = go.reads
        for _ in 0..<3 { await pollAndSettle(center) }
        XCTAssertEqual(go.pushes, [["--retry-now"]], "the launch alone")
        XCTAssertEqual(go.reads, reads, "and no status read on a poll")
    }

    func testOneRunAtATime() async throws {
        let gate = AsyncGate()
        let settle = setState(recipe, "pushed", synced: true)
        go.onPush { args in
            await gate.wait()
            return try await settle(args)
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.isPushing }
        await polls.untilCalled(1)
        try await put(PushRowFixture(path: recipe))
        await poll()
        await poll()
        XCTAssertTrue(center.isPushing)
        XCTAssertLessThanOrEqual(go.pushes.count, 1)
        gate.release()
        await settled(center)
        await pollAndSettle(center)
        XCTAssertEqual(go.most("push"), 1)
        XCTAssertEqual(go.pushes, [["--retry-now"]], "the run under way took the row")
    }

    func testLaunchRunsOnceWithRetryNowEvenWithoutDueRows() async throws {
        // An empty queue.
        let empty = makeCenter()
        await started(empty)
        await pollAndSettle(empty)
        XCTAssertEqual(go.pushes, [["--retry-now"]])
        empty.stop()

        // Only refusals.
        try await put(PushRowFixture(path: recipe, state: "refused_remote"),
                      PushRowFixture(path: second, state: "refused_setup"))
        let refused = makeCenter()
        await started(refused)
        await pollAndSettle(refused)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--retry-now"]])
    }

    func testNetworkReturnPassesRetryNow() async throws {
        let center = makeCenter()
        await started(center)
        center.networkChanged(true)  // the monitor's first word
        center.networkChanged(true)
        center.networkChanged(false)
        await settled(center)
        XCTAssertEqual(go.pushes.count, 1, "nothing came back")
        center.networkChanged(true)
        await settled(center)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--retry-now"]])
        center.networkChanged(true)
        await settled(center)
        XCTAssertEqual(go.pushes.count, 2)

        // Through the signal itself.
        network.last?.yield(false)
        network.last?.yield(true)
        await untilObserved { center.isPushing }
        await settled(center)
        XCTAssertEqual(go.pushes.count, 3)
    }

    func testNetworkReturnDuringARunIsNotLost() async throws {
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.isPushing }
        center.networkChanged(false)
        center.networkChanged(true)
        gate.release()
        await settled(center)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--retry-now"]])
        XCTAssertEqual(go.most("push"), 1)
    }

    func testBusyIsNotAnError() async throws {
        go.onPush { _ in PushGo.busy }
        let center = makeCenter()
        await started(center)
        XCTAssertNil(center.lastError)
        // Go did nothing at all, so the launch's own pass is still owed.
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 1)
        clock += 30
        go.onPush { _ in PushGo.done }
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--retry-now"]])
        clock += 3600
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 2, "done once")
    }

    // MARK: - The brake (decision 10)

    /// After the run that has just ended: no start before each step is over,
    /// one start at its end; the last step repeats.
    private func assertBrake(_ center: AutomationPushCenter, line: UInt = #line) async {
        for step in [30, 120, 600, 1800, 1800] as [TimeInterval] {
            let before = go.pushes.count
            await pollAndSettle(center)
            XCTAssertEqual(go.pushes.count, before, "the next poll (\(step))", line: line)
            clock += step - 1
            await pollAndSettle(center)
            XCTAssertEqual(go.pushes.count, before, "a second early (\(step))", line: line)
            clock += 1
            await pollAndSettle(center)
            XCTAssertEqual(go.pushes.count, before + 1, "after \(step) s", line: line)
        }
    }

    func testFailedRunsBackOff() async throws {
        try await put(PushRowFixture(path: recipe))
        go.onPush { _ in throw PushGo.failure }
        let center = makeCenter()
        await started(center)
        XCTAssertEqual(center.lastError, "pushing recipes: database is locked")
        await assertBrake(center)
        go.onPush(setState(recipe, "pushed", synced: true))
        clock += 1800
        await pollAndSettle(center)
        XCTAssertNil(center.lastError, "a run that worked clears it")
    }

    func testBusyRunsBackOff() async throws {
        try await put(PushRowFixture(path: recipe))
        go.onPush { _ in PushGo.busy }
        let center = makeCenter()
        await started(center)
        await assertBrake(center)
    }

    func testRowsLeftDueBackOff() async throws {
        try await put(PushRowFixture(path: recipe, state: "pushed", synced: false))
        let center = makeCenter()
        await started(center)
        await assertBrake(center)
        XCTAssertNil(center.lastError)
    }

    func testANewSaveAPressAndTheNetworkSkipTheBackOff() async throws {
        try await put(PushRowFixture(path: recipe))
        go.onPush { _ in throw PushGo.failure }
        let center = makeCenter()
        await started(center)
        clock += 30
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 2, "now two minutes to wait")

        // Saved again.
        try await put(PushRowFixture(path: recipe, generation: 2))
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 3)
        // And its steps start over.
        clock += 30
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 4)

        await center.tryAgain(recipe)
        XCTAssertEqual(go.pushes.count, 5)
        XCTAssertEqual(go.pushes.last, ["--path", recipe])

        center.networkChanged(false)
        center.networkChanged(true)
        await settled(center)
        XCTAssertEqual(go.pushes.count, 6)
        XCTAssertEqual(go.pushes.last, ["--retry-now"])
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 6, "and then the brake holds again")
    }

    // MARK: - Stopping (ruling R2)

    func testStopEndsTheChild() async throws {
        let ended = HandOpenedSleeps()
        go.onPush { _ in
            await ended.sleep()
            throw CancellationError()
        }
        let center = makeCenter()
        center.start()
        let runs = await metWithinTurns { ended.callCount == 1 }
        XCTAssertTrue(runs, "the launch run started")
        center.stop()
        XCTAssertEqual(ended.cancelCount, 1, "the child was asked to stop")
        ended.open() // a lost cancel ends the child all the same
        await center.stopForQuit()
        XCTAssertFalse(center.isPushing)
        XCTAssertNil(center.lastError, "the owner's own quit is no failure")
        XCTAssertEqual(go.pushes.count, 1)
    }

    /// The child takes its time to finish: quit waits for it, and nothing
    /// starts meanwhile or afterwards.
    func testQuitWaitsAndNothingStartsWhileStopping() async throws {
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.isPushing }
        await polls.untilCalled(1)
        var quit = false
        let stopping = Task {
            await center.stopForQuit()
            quit = true
        }
        await polls.untilCancelled()
        await center.tryAgain(recipe)
        let settledChoice = await center.resolve(recipe, .restore)
        XCTAssertFalse(settledChoice)
        XCTAssertEqual(center.lastError, AutomationPushCenter.choiceNotSaved)
        center.start()
        XCTAssertFalse(quit, "the child still works")
        XCTAssertEqual(go.pushes.count, 1)
        XCTAssertEqual(go.resolves, [])
        gate.release()
        await stopping.value
        center.start()
        center.networkChanged(false)
        center.networkChanged(true)
        XCTAssertFalse(center.isPushing)
        XCTAssertEqual(go.pushes.count, 1)
    }

    /// Stopped and started again (features reloaded): the new launch run
    /// waits for the old child.
    func testARestartWaitsForTheOldRun() async throws {
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let center = makeCenter()
        center.start()
        await polls.untilCalled(1)
        center.stop()
        center.start()
        gate.release()
        await polls.untilCalled(2)
        await settled(center)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--retry-now"]])
        XCTAssertEqual(go.most("push"), 1)
    }

    // MARK: - What the next launch does (ruling R3)

    /// The app died in the middle of a run: the row is as Go left it, and
    /// the next launch's run takes it.
    func testALaunchAfterADeathInARunTakesTheRowAgain() async throws {
        try await put(PushRowFixture(path: recipe))
        go.onPush { _ in await parkUntilCancelled(); throw CancellationError() }
        let died = makeCenter()
        died.start()
        await untilObserved { died.isPushing }
        await died.stopForQuit()

        go.onPush(setState(recipe, "pushed", synced: true))
        let next = makeCenter()
        await started(next)
        XCTAssertEqual(go.pushes.last, ["--retry-now"])
        let state = try await pool.read { db in try AutomationPushQueries.fetchSnapshot(db).rows.first?.state }
        XCTAssertEqual(state, .pushed)
    }

    /// Told but not marked: told once more under the same key.
    func testALaunchAfterADeathBeforeTheMarkRepeatsTheKey() async throws {
        try await put(PushRowFixture(path: recipe, state: "refused_hook"))
        go.setRecipes([.refused(recipe)])
        go.failMarks(PushGo.failure)
        let died = makeCenter()
        await started(died)
        XCTAssertEqual(notices.count, 1)
        await died.stopForQuit()

        go.failMarks(nil)
        await started(makeCenter())
        XCTAssertEqual(notices.count, 2)
        XCTAssertEqual(Set(notices.map(\.key)).count, 1)
        XCTAssertEqual(go.marks.last, "\(recipe)@1")
    }

    /// The choice is in the queue, its push never started: it is a pending
    /// row like any other.
    func testALaunchAfterADeathBetweenTheChoiceAndItsPushSends() async throws {
        try await put(PushRowFixture(path: recipe, state: "conflict"))
        go.setRecipes([.refused(recipe, "conflict")])
        let pool: DatabasePool = pool, recipe = recipe, recorded = HandOpenedSleeps()
        go.onResolve { // what push-resolve leaves
            try await pool.write { try PushRowFixture(path: recipe, generation: 2).write($0) }
            recorded.open()
        }
        go.onPush { _ in await parkUntilCancelled(); throw CancellationError() }
        let died = makeCenter()
        died.start()
        await untilObserved { died.isPushing }
        let press = Task { await died.resolve(recipe, .keepMine(mainBlob: "b1", generation: 1)) }
        let begun = await metWithinTurns { self.go.resolves.count == 1 }
        XCTAssertTrue(begun)
        guard begun else { return await died.stopForQuit() }
        await recorded.sleep() // the row is written: Go took the choice
        // The run under way still has the lane: the choice's push has not started.
        await died.stopForQuit()
        let accepted = await press.value
        XCTAssertTrue(accepted, "Go took the choice")
        XCTAssertEqual(go.pushes, [["--retry-now"]])

        go.onPush(setState(recipe, "pushed", synced: true))
        let next = makeCenter()
        await started(next)
        let left = try await pool.read { db in try AutomationPushQueries.fetchSnapshot(db).rows.map(\.state) }
        XCTAssertEqual(left, [.pushed])
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--retry-now"]])
    }

    // MARK: - Statuses

    func testStatusesAreReadAgainWhenTheQueueOrAContentHashChanges() async throws {
        try await put(PushRowFixture(path: recipe, state: "conflict"))
        go.setRecipes([PushStatusFixture(path: recipe, state: "conflict", line: "In Git · differs from main")])
        let center = makeCenter()
        await started(center)
        XCTAssertEqual(center.statuses[recipe]?.line, "In Git · differs from main")
        var reads = go.reads
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, reads, "nothing changed")

        // Another process settled it.
        go.setRecipes([PushStatusFixture(path: recipe, state: "pushed", line: "In Git · on main")])
        try await put(PushRowFixture(path: recipe, state: "pushed", synced: true))
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, reads + 1)
        XCTAssertEqual(center.statuses[recipe]?.line, "In Git · on main")

        // The recipe's text changed in the folder.
        reads = go.reads
        try await pool.write { db in try db.execute(sql: "UPDATE automations SET content_hash = 'c2'") }
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, reads + 1)

        // A mark or a counter is not a change of what the page shows.
        try await pool.write { db in
            try db.execute(sql: "UPDATE automation_pushes SET notified_at = '2026-10-01T10:00:00Z', attempts = 3")
        }
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, reads + 1)
    }

    /// A pull in a terminal changes neither the queue nor the index: only
    /// the visible page's own read sees it.
    func testVisiblePageReadsStatusesEvery15Seconds() async throws {
        go.setRecipes([PushStatusFixture(path: recipe, line: "before")])
        let center = makeCenter()
        await started(center)
        let atRest = go.reads

        center.setPageVisible(true)
        await pages.untilCalled(1)
        XCTAssertEqual(go.reads, atRest + 1, "read when the page appears")
        go.setRecipes([PushStatusFixture(path: recipe, line: "after a pull")])
        pages.open()
        await pages.untilCalled(2)
        XCTAssertEqual(go.reads, atRest + 2)
        XCTAssertEqual(center.statuses[recipe]?.line, "after a pull")

        // A slow read: whatever asks meanwhile, no second one runs beside it.
        let gate = AsyncGate()
        go.onStatus { await gate.wait() }
        pages.open()
        await untilObserved { center.isReading }
        try await pool.write { db in try db.execute(sql: "UPDATE automations SET content_hash = 'c3'") }
        await poll()
        await poll()
        gate.release()
        await settled(center)
        await pages.untilCalled(3)
        XCTAssertEqual(go.most("git-status"), 1)
        XCTAssertLessThanOrEqual(go.reads, atRest + 4)

        let shown = go.reads
        center.setPageVisible(false)
        await pages.untilCancelled()
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, shown, "a hidden page reads nothing")
    }

    /// A window hidden or minimised keeps its page mounted: nothing is read
    /// for it, and once on the way back.
    func testAPageInAHiddenWindowReadsNothing() async throws {
        let center = makeCenter()
        await started(center)
        center.setPageVisible(true)
        await pages.untilCalled(1)
        let shown = go.reads
        center.setOnScreen(false)
        XCTAssertEqual(pages.cancelCount, 1)
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, shown)

        center.setOnScreen(true)
        let resumed = await metWithinTurns { self.pages.callCount == 2 }
        XCTAssertTrue(resumed)
        XCTAssertEqual(go.reads, shown + 1)

        // Left while hidden: the window's return reads nothing for it.
        center.setOnScreen(false)
        center.setPageVisible(false)
        center.setOnScreen(true)
        await pollAndSettle(center)
        XCTAssertEqual(go.reads, shown + 1)
    }

    /// The page was up before the features loaded: it reads once running.
    func testAPageShownBeforeTheStartReadsOnceRunning() async throws {
        let center = makeCenter()
        center.setPageVisible(true)
        XCTAssertEqual(go.reads, 0)
        await started(center)
        await pages.untilCalled(1)
        center.stop()
        await pages.untilCancelled()
    }

    /// Project setup drops what it knows from a write only for these.
    func testRefreshedIsTrueOnlyForAGoodReadOfItsOwn() async throws {
        go.setRecipes([PushStatusFixture(path: recipe)])
        let center = makeCenter()
        var good = await center.refreshed()
        XCTAssertFalse(good, "not ready: nothing was read")
        await started(center)
        good = await center.refreshed()
        XCTAssertTrue(good)
        go.onStatus { throw PushGo.failure }
        good = await center.refreshed()
        XCTAssertFalse(good, "the read failed")
        go.onStatus {}
        good = await center.refreshed()
        XCTAssertTrue(good)
        center.stop()
        good = await center.refreshed()
        XCTAssertFalse(good, "stopped: the old statuses only")
    }

    func testAFailedStatusReadKeepsTheLastOne() async throws {
        go.setRecipes([PushStatusFixture(path: recipe, line: "known")])
        let center = makeCenter()
        await started(center)
        go.onStatus { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "reading the queue: locked") }
        await center.refresh()
        XCTAssertEqual(center.statuses[recipe]?.line, "known")
        XCTAssertEqual(center.lastError, "reading the queue: locked")
        go.onStatus {}
        await center.refresh()
        XCTAssertNil(center.lastError)
    }

    /// The center keeps the statuses of a failed read; the page says only
    /// those that wait for the owner, until a read works again.
    func testAFailedStatusReadIsNoOnMain() async throws {
        go.setRecipes([PushStatusFixture(path: recipe, state: "pushed", line: "In Git · on main"), .refused(second)])
        let center = makeCenter()
        await started(center)
        XCTAssertEqual(RecipeGitPresentation.cardLine(center.shown(recipe)), "In Git · on main")
        go.onStatus { throw PushGo.failure }
        await center.refresh()
        XCTAssertNil(center.shown(recipe))
        XCTAssertNotNil(center.shown(second)?.banner)
        go.onStatus {}
        await center.refresh()
        XCTAssertEqual(RecipeGitPresentation.cardLine(center.shown(recipe)), "In Git · on main")
    }

    /// The notices need the queue too: when only that fails, the statuses
    /// just read are still the truth.
    func testAFailedQueueReadHidesNoStatus() async throws {
        go.setRecipes([PushStatusFixture(path: recipe, state: "pushed", line: "In Git · on main"), .refused(second)])
        try await put(PushRowFixture(path: second, state: "refused_hook"))
        let center = makeCenter()
        await started(center)
        try await pool.write { try $0.execute(sql: "ALTER TABLE automation_pushes RENAME COLUMN queued_at TO away") }
        await center.refresh()
        XCTAssertNotNil(center.lastError)
        XCTAssertNotNil(center.shown(recipe))
    }

    /// The deleted recipe's card spins only before the first read and during
    /// a press on it.
    func testTheDeletedCardSpinsOnlyWhileSomethingComes() async throws {
        let center = makeCenter()
        XCTAssertTrue(center.awaitsRecipe(recipe), "nothing was read yet")
        go.onStatus { throw PushGo.failure }
        await started(center)
        XCTAssertFalse(center.awaitsRecipe(recipe), "the error above the list says why")
        go.onStatus {}
        await center.refresh()
        XCTAssertFalse(center.awaitsRecipe(recipe), "read, and it is not there")
        let gate = AsyncGate()
        go.onResolve { await gate.wait() }
        let press = Task { await center.resolve(recipe, .restore) }
        await untilObserved { center.acting == [self.recipe] }
        XCTAssertTrue(center.awaitsRecipe(recipe))
        XCTAssertFalse(center.awaitsRecipe(second))
        gate.release()
        _ = await press.value
        XCTAssertFalse(center.awaitsRecipe(recipe))
    }

    // MARK: - Presses

    func testTryAgainSendsThePathAndReadsAgain() async throws {
        try await put(PushRowFixture(path: recipe, state: "refused_hook"))
        let center = makeCenter()
        await started(center)
        let reads = go.reads
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let press = Task { await center.tryAgain(recipe) }
        await untilObserved { center.acting == [self.recipe] }
        await center.tryAgain(recipe) // a second press of the same button
        gate.release()
        await press.value
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--path", recipe]])
        XCTAssertEqual(center.acting, [])
        XCTAssertGreaterThan(go.reads, reads)
        XCTAssertNil(center.lastError)
    }

    func testARefusedTryAgainReachesTheOwner() async throws {
        let center = makeCenter()
        await started(center)
        go.onPush { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "the recipe is refused by the check") }
        await center.tryAgain(recipe)
        XCTAssertEqual(center.lastError, "the recipe is refused by the check")
        // A status read that works does not hide it.
        await center.refresh()
        XCTAssertEqual(center.lastError, "the recipe is refused by the check")
        go.onPush { _ in PushGo.done }
        await center.tryAgain(recipe)
        XCTAssertNil(center.lastError)
    }

    /// Another process holds the queue: Go did nothing, so the press is
    /// repeated once the brake lets it.
    func testABusyPressIsNotLost() async throws {
        try await put(PushRowFixture(path: recipe, state: "refused_hook", op: "delete"))
        let center = makeCenter()
        await started(center)
        go.onPush { _ in PushGo.busy }
        await center.tryAgain(recipe)
        XCTAssertNil(center.lastError)
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 2)
        go.onPush { _ in PushGo.done }
        clock += 30
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--path", recipe], ["--path", recipe]])
        clock += 3600
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 3)
    }

    /// The steps of the automatic runs are not the press's: its first repeat
    /// comes after 30 s, however long they already wait.
    func testABusyPressStartsTheBackOffAtItsFirstStep() async throws {
        try await put(PushRowFixture(path: recipe))
        go.onPush { _ in throw PushGo.failure }
        let center = makeCenter()
        await started(center)
        for step in [30, 120] as [TimeInterval] {
            clock += step
            await pollAndSettle(center)
        }
        XCTAssertEqual(go.pushes.count, 3, "the next automatic run waits ten minutes")

        go.onPush { _ in PushGo.busy }
        await center.tryAgain(recipe)
        XCTAssertEqual(go.pushes.count, 4)
        clock += 30
        await pollAndSettle(center)
        XCTAssertEqual(go.pushes.count, 5)
        XCTAssertEqual(go.pushes.last, ["--path", recipe])
    }

    /// Try Again waits for the run under way and then goes first.
    func testAPressWaitsForTheRun() async throws {
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.isPushing }
        let press = Task { await center.tryAgain(recipe) }
        await untilObserved { center.acting == [self.recipe] }
        gate.release()
        await press.value
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--path", recipe]])
        XCTAssertEqual(go.most("push"), 1)
    }

    /// Recorded while the run is still under way: the new generation is what
    /// stops a push of the old one. Only Keep Mine's own push waits.
    func testAChoiceIsRecordedDuringARunAndItsPushWaits() async throws {
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.isPushing }
        let press = Task { await center.resolve(recipe, .keepMine(mainBlob: "b1", generation: 3)) }
        let recorded = await metWithinTurns { self.go.resolves.count == 1 }
        XCTAssertTrue(recorded, "the choice does not wait for the run")
        XCTAssertEqual(go.pushes, [["--retry-now"]])
        XCTAssertEqual(center.acting, [recipe], "its push is still owed")
        gate.release()
        let done = await press.value
        XCTAssertTrue(done)
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--path", recipe]])
        XCTAssertEqual(go.most("push"), 1)
        XCTAssertEqual(center.acting, [])
    }

    /// Restore has nothing to push, so nothing of it waits.
    func testRestoreDuringARunOfAnotherRecipeEndsBeforeIt() async throws {
        let gate = AsyncGate()
        go.onPush { _ in
            await gate.wait()
            return PushGo.done
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.isPushing }
        var restored = false
        let press = Task { restored = await center.resolve(second, .restore) }
        let ended = await metWithinTurns { restored && center.acting.isEmpty }
        XCTAssertTrue(ended)
        XCTAssertTrue(center.isPushing, "the run goes on")
        XCTAssertEqual(go.resolves, [[second, "--restore"]])
        gate.release()
        await press.value
        await settled(center)
        XCTAssertEqual(go.pushes, [["--retry-now"]])
    }

    /// "Still working" is true only while it does.
    func testStillAtWorkGoesWithThePressThatCausedIt() async throws {
        let gate = AsyncGate(), other = AsyncGate(), push = AsyncGate()
        let center = makeCenter()
        await started(center)
        go.onResolve { await gate.wait() }
        let press = Task { await center.resolve(recipe, .restore) }
        await untilObserved { center.acting == [self.recipe] }
        let refused = await center.resolve(recipe, .restore)
        XCTAssertFalse(refused)
        XCTAssertEqual(center.lastError, AutomationPushCenter.stillAtWork)
        gate.release()
        let done = await press.value
        XCTAssertTrue(done)
        XCTAssertNil(center.lastError, "it is done")

        // Another recipe's press that ends says nothing about this one.
        go.onResolve { await other.wait() }
        let long = Task { await center.resolve(recipe, .restore) }
        await untilObserved { center.acting == [self.recipe] }
        go.onPush { _ in
            await push.wait()
            return PushGo.done
        }
        let short = Task { await center.tryAgain(second) }
        await untilObserved { center.acting.count == 2 }
        await center.resolve(recipe, .restore)
        push.release()
        await short.value
        XCTAssertEqual(center.lastError, AutomationPushCenter.stillAtWork)
        other.release()
        _ = await long.value
        XCTAssertNil(center.lastError)
    }

    // MARK: - Where an error is said

    /// A press's failure is said under its own recipe's banner; without a
    /// banner there, above the list. Never both, never another recipe's.
    func testAPressFailureIsSaidAtItsRecipe() async throws {
        go.setRecipes([.refused(recipe), PushStatusFixture(path: second)])
        let center = makeCenter()
        await started(center)
        go.onPush { _ in throw PushGo.failure }
        await center.tryAgain(recipe)
        XCTAssertEqual(center.pressError(for: recipe), "pushing recipes: database is locked")
        XCTAssertNil(center.pressError(for: second))
        XCTAssertNil(center.pageError)

        await center.tryAgain(second)
        XCTAssertNil(center.pressError(for: recipe))
        XCTAssertEqual(center.pageError, "pushing recipes: database is locked", "no banner to say it under")
    }

    /// The failure goes once its recipe was saved again or reached main.
    func testAPressFailureGoesWhenItsRecipeMovesOn() async throws {
        for moved in [PushStatusFixture.refused(recipe, generation: 2), PushStatusFixture(path: recipe, state: "pushed")] {
            go.setRecipes([.refused(recipe)])
            go.onPush { _ in PushGo.done }
            let center = makeCenter()
            await started(center)
            go.onPush { _ in throw PushGo.failure }
            await center.tryAgain(recipe)
            await center.refresh()
            XCTAssertNotNil(center.pressError(for: recipe))
            go.setRecipes([moved])
            await center.refresh()
            XCTAssertNil(center.pressError(for: recipe))
            XCTAssertNil(center.pageError)
            await center.stopForQuit()
        }
    }

    /// What belongs to no recipe is never under one's banner.
    func testRunReadAndStartErrorsAreThePages() async throws {
        go.setRecipes([.refused(recipe)])
        let center = makeCenter()
        XCTAssertFalse(center.hasRead)
        await started(center)
        XCTAssertTrue(center.hasRead)
        go.onStatus { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "git-status: no such table") }
        await center.refresh()
        XCTAssertEqual(center.pageError, "git-status: no such table")
        center.cannotStart = AutomationPushCenter.confirmNotServed
        XCTAssertEqual(center.pageError, AutomationPushCenter.confirmNotServed)
        XCTAssertNil(center.pressError(for: recipe))
    }

    /// A press while nothing can run says so instead of doing nothing.
    func testAPressBeforeTheStartSaysWhy() async throws {
        let center = makeCenter()
        await center.tryAgain(recipe)
        XCTAssertEqual(center.pressError(for: recipe), AutomationPushCenter.choiceNotSaved)
        center.cannotStart = AutomationPushCenter.confirmNotServed
        await center.tryAgain(recipe)
        XCTAssertEqual(center.pressError(for: recipe), AutomationPushCenter.confirmNotServed)
        XCTAssertEqual(go.pushes, [])
    }

    /// The app quit with a press under way: the next launch shows what the
    /// row says, and the press itself is nobody's error.
    func testALaunchAfterAQuitInAPressShowsTheRow() async throws {
        let gate = AsyncGate()
        go.setRecipes([.refused(recipe)])
        let center = makeCenter()
        await started(center)
        go.onPush { _ in
            await gate.wait()
            throw CancellationError()
        }
        let press = Task { await center.tryAgain(recipe) }
        await untilObserved { center.acting == [self.recipe] }
        center.stop()
        XCTAssertEqual(center.acting, [])
        gate.release()
        await press.value
        XCTAssertNil(center.pressError(for: recipe))

        go.onPush { _ in PushGo.done }
        let next = makeCenter()
        await started(next)
        XCTAssertEqual(next.statuses[recipe]?.banner?.buttons, [.edit])
        XCTAssertEqual(next.acting, [])
        XCTAssertNil(next.pressError(for: recipe))
        XCTAssertNil(next.pageError)
        await next.stopForQuit()
    }

    /// The quit asks a choice being recorded to stop and waits for it, as for
    /// a push. Whether Go took it is not known then: never shown as accepted.
    func testStopWaitsForAChoiceUnderWay() async throws {
        let asked = HandOpenedSleeps(), gate = AsyncGate()
        go.onResolve {
            await asked.sleep()
            await gate.wait()
            try Task.checkCancellation()
        }
        let center = makeCenter()
        await started(center)
        let press = Task { await center.resolve(recipe, .keepMine(mainBlob: "b1", generation: 3)) }
        let recording = await metWithinTurns { asked.callCount == 1 }
        XCTAssertTrue(recording)
        center.stop()
        XCTAssertEqual(asked.cancelCount, 1, "asked to stop")
        asked.open()
        var quit = false
        let stopping = Task {
            await center.stopForQuit()
            quit = true
        }
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertFalse(quit, "the child still works")
        gate.release()
        await stopping.value
        let done = await press.value
        XCTAssertFalse(done)
        XCTAssertEqual(center.lastError, AutomationPushCenter.choiceNotSaved)
        XCTAssertEqual(go.pushes, [["--retry-now"]])
        XCTAssertEqual(center.acting, [])
    }

    func testKeepMineIsPushedAtOnce() async throws {
        let center = makeCenter()
        await started(center)
        let reads = go.reads
        let done = await center.resolve(recipe, .keepMine(mainBlob: "", generation: 3))
        XCTAssertTrue(done)
        XCTAssertEqual(go.resolves, [[recipe, "--keep", "mine", "--main-blob", "", "--generation", "3"]])
        XCTAssertEqual(go.pushes, [["--retry-now"], ["--path", recipe]])
        XCTAssertGreaterThan(go.reads, reads)
    }

    /// The choice is recorded; its push failed: the row waits like any other.
    func testKeepMineWhosePushFailsIsStillSettled() async throws {
        let center = makeCenter()
        await started(center)
        go.onPush { _ in throw PushGo.failure }
        let done = await center.resolve(recipe, .keepMine(mainBlob: "b1", generation: 3))
        XCTAssertTrue(done)
        XCTAssertEqual(center.lastError, "pushing recipes: database is locked")
    }

    func testUseMainAndRestorePushNothing() async throws {
        let center = makeCenter()
        await started(center)
        for choice in [PushChoice.takeMain(mainBlob: "b1", generation: 3), .restore] {
            let reads = go.reads
            let done = await center.resolve(recipe, choice)
            XCTAssertTrue(done)
            XCTAssertEqual(go.reads, reads + 1, "a Restore may have become a conflict")
        }
        XCTAssertEqual(go.pushes, [["--retry-now"]])
    }

    func testARefusedChoiceReachesTheOwner() async throws {
        let center = makeCenter()
        await started(center)
        let reads = go.reads
        go.failResolve(PushGo.refusal)
        let done = await center.resolve(recipe, .keepMine(mainBlob: "old", generation: 1))
        XCTAssertFalse(done)
        XCTAssertEqual(center.lastError, "settling the recipe: main changed since you looked")
        XCTAssertEqual(go.pushes, [["--retry-now"]], "nothing is pushed on a refusal")
        XCTAssertEqual(go.reads, reads + 1, "what he saw is out of date")
    }

    // MARK: - Notices

    /// The launch run may settle an old refusal: it is announced only when
    /// it is still there afterwards.
    func testNoNoticeBeforeTheLaunchRunEnds() async throws {
        try await put(PushRowFixture(path: recipe, state: "refused_remote"))
        go.setRecipes([.refused(recipe, "refused_remote")])
        let gate = AsyncGate()
        let settle = setState(recipe, "pushed", synced: true)
        go.onPush { args in
            await gate.wait()
            return try await settle(args)
        }
        let center = makeCenter()
        center.start()
        await untilObserved { center.statuses[self.recipe] != nil }
        XCTAssertEqual(notices, [])
        go.setRecipes([PushStatusFixture(path: recipe, state: "pushed")])
        gate.release()
        await settled(center)
        XCTAssertEqual(notices, [])
        XCTAssertEqual(go.marks, [])

        // Refused in a later run: told once, marked with what was read.
        go.onPush(setState(recipe, "refused_hook", synced: false))
        go.setRecipes([.refused(recipe, generation: 2)])
        try await put(PushRowFixture(path: recipe, generation: 2))
        await pollAndSettle(center)
        XCTAssertEqual(notices.map(\.path), [recipe])
        XCTAssertEqual(go.marks, ["\(recipe)@2"])
    }

    /// The owner saved again between the read and the notice: one more read,
    /// and a row that still moves is left for the next one.
    func testAChangedGenerationIsReadOnceMoreBeforeTheNotice() async throws {
        try await put(PushRowFixture(path: recipe, state: "refused_hook", generation: 2))
        go.setRecipes([.refused(recipe, generation: 1)])
        let center = makeCenter()
        await started(center)
        XCTAssertEqual(notices, [], "generation 1 is not the row any more")
        XCTAssertEqual(go.marks, [])
        let reads = go.reads
        go.setRecipes([.refused(recipe, generation: 2)])
        await center.refresh()
        XCTAssertEqual(go.reads, reads + 1)
        XCTAssertEqual(notices.count, 1)
        XCTAssertEqual(go.marks, ["\(recipe)@2"])
    }

    /// A recipe the owner was told about is saved again between the status
    /// read and the queue read: it speaks for its folder no longer, so the
    /// other one is announced, and its own next refusal is not.
    func testAToldRecipeSavedAgainMeanwhileLeavesOneNotice() async throws {
        var told = PushStatusFixture.refused(recipe, "refused_remote")
        told.needsNotice = false
        try await put(PushRowFixture(path: recipe, generation: 2),
                      PushRowFixture(path: second, state: "refused_remote"))
        go.onPush { _ in PushGo.done }
        go.setRecipes([told, .refused(second, "refused_remote")])
        let center = makeCenter()
        await started(center)
        XCTAssertEqual(notices.map(\.path), [second])
        XCTAssertEqual(go.marks, ["\(second)@1"])

        var announced = PushStatusFixture.refused(second, "refused_remote")
        announced.needsNotice = false
        go.setRecipes([.refused(recipe, "refused_remote", generation: 2), announced])
        try await put(PushRowFixture(path: recipe, state: "refused_remote", generation: 2))
        await center.refresh()
        XCTAssertEqual(notices.count, 1, "one notice for the folder")
        XCTAssertEqual(go.marks, ["\(second)@1", "\(recipe)@2"])
    }
}
