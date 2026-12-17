import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// Answers `agents history` from a script. No process is spawned.
private final class ScriptedHistoryRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [[String]] = []
    private var answer: @Sendable ([String]) throws -> Data

    init(_ answer: @escaping @Sendable ([String]) throws -> Data) {
        self.answer = answer
    }

    var invocations: [[String]] { lock.withLock { calls } }

    func answer(_ next: @escaping @Sendable ([String]) throws -> Data) {
        lock.withLock { answer = next }
    }

    func run(args: [String]) async throws -> Data {
        let answer = lock.withLock {
            calls.append(args)
            return self.answer
        }
        return try answer(args)
    }
}

/// The waits between ticks, parked until the test ends them: a tick comes
/// when the test says so, never on a clock.
private final class HistoryTicks: @unchecked Sendable {
    private let lock = NSLock()
    private var parked: [CheckedContinuation<Void, Never>] = []
    private var started = 0

    var waits: Int { lock.withLock { started } }

    func sleep(_ duration: Duration) async {
        await withCheckedContinuation { continuation in
            lock.withLock {
                started += 1
                parked.append(continuation)
            }
        }
    }

    func tick() {
        let due = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
            defer { parked = [] }
            return parked
        }
        due.forEach { $0.resume() }
    }
}

@MainActor
final class AgentAnalyticsHistoryCenterTests: XCTestCase {
    private var centers: [AgentAnalyticsHistoryCenter] = []
    private var ticks: HistoryTicks!

    override func setUp() {
        super.setUp()
        ticks = HistoryTicks()
    }

    override func tearDown() {
        centers.forEach { $0.stop() }
        ticks.tick()
        super.tearDown()
    }

    private func makeCenter(_ runner: ScriptedHistoryRunner) -> AgentAnalyticsHistoryCenter {
        let ticks: HistoryTicks = self.ticks
        let center = AgentAnalyticsHistoryCenter(runner: runner) { await ticks.sleep($0) }
        centers.append(center)
        return center
    }

    nonisolated private static func fixture() -> Data {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .appendingPathComponent("Core/Fixtures/agent-history.json")
        return (try? Data(contentsOf: url)) ?? Data()
    }

    /// Yields the main actor until `condition` holds; no deadline.
    private func waitUntil(_ condition: @MainActor () -> Bool) async {
        while !condition() { await Task.yield() }
    }

    private func settle(_ center: AgentAnalyticsHistoryCenter) async {
        while let run = center.inFlightTask { await run.value }
    }

    private func isLoaded(_ center: AgentAnalyticsHistoryCenter) -> Bool {
        if case .loaded = center.state { return true }
        return false
    }

    func testAllRunsWithoutWorkbenchAndPickerChangeReloads() async {
        let runner = ScriptedHistoryRunner { _ in Self.fixture() }
        let center = makeCenter(runner)

        center.show(scope: .all, by: .week, agent: .all)
        await waitUntil { self.isLoaded(center) }
        XCTAssertEqual(runner.invocations, [["agents", "history", "--by", "week", "--json"]])
        XCTAssertTrue(center.isPolling)

        center.show(scope: .all, by: .week, agent: .all)
        await settle(center)
        XCTAssertEqual(runner.invocations.count, 1, "the same pickers run nothing")

        center.show(scope: .workbench(4), by: .month, agent: .kind(.codex))
        await waitUntil { runner.invocations.count == 2 }
        XCTAssertEqual(runner.invocations[1],
                       ["agents", "history", "--by", "month", "--json", "--workbench", "4", "--agent", "codex"])
    }

    func testRefusedVerbNeedsUpdate() async {
        let runner = ScriptedHistoryRunner { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: unknown command \"history\" for \"watchtower agents\"")
        }
        let center = makeCenter(runner)
        center.show(scope: .all, by: .day, agent: .all)
        await waitUntil { center.state == .needsUpdate }
    }

    /// A CLI whose `agents` takes arguments reads `history` as one and
    /// refuses the flag instead of the verb.
    func testRefusedByFlagNeedsUpdate() async {
        let runner = ScriptedHistoryRunner { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: unknown flag: --by")
        }
        let center = makeCenter(runner)
        center.show(scope: .all, by: .day, agent: .all)
        await waitUntil { center.state == .needsUpdate }
    }

    /// Needs-update is not retried every 60 s; `retry` and a picker change
    /// still run.
    func testNeedsUpdateSkipsTheTickButNotRetryOrShow() async {
        let runner = ScriptedHistoryRunner { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: unknown command \"history\"")
        }
        let center = makeCenter(runner)
        center.isTabOnScreen = { true }
        center.show(scope: .all, by: .day, agent: .all)
        await waitUntil { center.state == .needsUpdate && self.ticks.waits == 1 }
        await settle(center)

        ticks.tick()
        await waitUntil { self.ticks.waits == 2 }
        await settle(center)
        XCTAssertEqual(runner.invocations.count, 1, "the tick runs nothing while the CLI needs an update")

        center.retry()
        await waitUntil { runner.invocations.count == 2 }
        await settle(center)
        center.show(scope: .all, by: .week, agent: .all)
        await waitUntil { runner.invocations.count == 3 }
    }

    /// A failed run for other pickers never leaves the last pickers'
    /// totals standing under the new ones.
    func testFailedPickerChangeFailsInsteadOfKeepingOtherTotals() async {
        let runner = ScriptedHistoryRunner { _ in Self.fixture() }
        let center = makeCenter(runner)
        center.show(scope: .all, by: .day, agent: .all)
        await waitUntil { self.isLoaded(center) }

        runner.answer { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "boom") }
        center.show(scope: .workbench(3), by: .day, agent: .all)
        await waitUntil { if case .failed = center.state { true } else { false } }
        XCTAssertNil(center.staleError)
    }

    func testFailureBeforeAnyValueFailsAndAfterOneKeepsIt() async {
        let runner = ScriptedHistoryRunner { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "boom\nmore") }
        let center = makeCenter(runner)
        center.show(scope: .all, by: .day, agent: .all)
        await waitUntil { if case .failed = center.state { true } else { false } }

        runner.answer { _ in Self.fixture() }
        center.retry()
        await waitUntil { self.isLoaded(center) }
        XCTAssertNil(center.staleError)

        runner.answer { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "boom") }
        await settle(center)
        center.retry()
        await waitUntil { center.staleError != nil }
        XCTAssertTrue(isLoaded(center), "a failed reload of the same pickers keeps the last history")
    }

    func testTickRunsOnlyWhileShownAndOnScreen() async {
        let runner = ScriptedHistoryRunner { _ in Self.fixture() }
        let center = makeCenter(runner)
        var onScreen = false
        center.isTabOnScreen = { onScreen }

        center.show(scope: .all, by: .day, agent: .all)
        await waitUntil { runner.invocations.count == 1 && self.ticks.waits == 1 }
        await settle(center)
        ticks.tick()
        await waitUntil { self.ticks.waits == 2 }
        XCTAssertEqual(runner.invocations.count, 1, "no tick run while the tab is off screen")

        onScreen = true
        ticks.tick()
        await waitUntil { runner.invocations.count == 2 }

        center.hide()
        XCTAssertFalse(center.isPolling, "hidden: the loop stops")
    }

    func testReopeningStartsFromLoading() async {
        let runner = ScriptedHistoryRunner { _ in Self.fixture() }
        let center = makeCenter(runner)
        center.show(scope: .workbench(3), by: .day, agent: .all)
        await waitUntil { self.isLoaded(center) }
        center.hide()
        center.show(scope: .all, by: .day, agent: .all)
        XCTAssertEqual(center.state, .loading, "another screen never shows the last one's numbers")
        await waitUntil { self.isLoaded(center) }
    }

    /// The Analytics center owns the History runs: same tab gate, stopped
    /// with it when the app quits.
    func testAnalyticsCenterOwnsHistoryAndStopsIt() {
        let analytics = AgentAnalyticsCenter(runner: ScriptedHistoryRunner { _ in Self.fixture() }) { _ in }
        var onScreen = true
        analytics.isTabOnScreen = { onScreen }
        XCTAssertTrue(analytics.history.isTabOnScreen())
        onScreen = false
        XCTAssertFalse(analytics.history.isTabOnScreen())

        analytics.history.show(scope: .all, by: .day, agent: .all)
        XCTAssertTrue(analytics.history.isPolling)
        analytics.stop()
        XCTAssertFalse(analytics.history.isPolling)
    }
}
