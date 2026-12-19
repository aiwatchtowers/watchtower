import XCTest
@testable import WatchtowerMobile

/// The bounded wait the phone suite uses: patient with work that runs off the main actor, finite for a condition
/// that never holds. The budgets are counts, so none of these depends on the machine's speed.
@MainActor
final class PollBoundedTests: XCTestCase {
    private final class Flag: @unchecked Sendable {
        private let lock = NSLock()
        private var value = false
        var isSet: Bool { lock.withLock { value } }
        func set() { lock.withLock { value = true } }
    }

    /// Background work that takes real time (a pull on the cooperative pool, a paused CI machine) outlasts the
    /// yield budget; the sleeping phase waits it out.
    func testSlowBackgroundWorkOutlastsTheYieldBudgetAndIsAwaited() async throws {
        let done = Flag()
        let work = Task.detached {
            try? await Task.sleep(for: .milliseconds(300))
            done.set()
        }
        defer { work.cancel() }
        try await pollBounded({ done.isSet }, "the background work was not awaited", maxYields: 5)
        XCTAssertTrue(done.isSet)
    }

    /// A condition that already holds, or holds within the yields, never reaches a sleep: evaluated once per turn.
    func testAFastConditionIsEvaluatedOncePerYieldAndNeverSleeps() async throws {
        var evaluations = 0
        try await pollBounded({ evaluations += 1; return evaluations == 4 }, "fast", maxYields: 10, maxSleeps: 0)
        XCTAssertEqual(evaluations, 4)
    }

    /// A condition that never holds fails with its message and throws, after the yields and the sleeps are used up
    /// and one last look: bounded by the counts, whatever the speed.
    func testAConditionThatNeverHoldsFailsWithItsMessageAndThrows() async {
        var evaluations = 0
        XCTExpectFailure("the wait gives up with its message")
        do {
            try await pollBounded({ evaluations += 1; return false }, "never", maxYields: 3, maxSleeps: 4, sleepStep: .milliseconds(1))
            XCTFail("a wait that gave up must throw")
        } catch {
            XCTAssertTrue(error is CancellationError)
        }
        XCTAssertEqual(evaluations, 3 + 4 + 1, "yields, sleeps and the last look")
    }
}
