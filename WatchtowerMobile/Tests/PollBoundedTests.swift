import XCTest
@testable import WatchtowerMobile

// The sleeper and the condition are named arguments here: they are what each test is about.
// swiftlint:disable trailing_closure

/// The bounded wait the phone suite uses: patient with work that needs real time, finite for a condition that never
/// holds. The tests inject the sleeper and count; only the last one reads a clock, and it checks a lower bound, so none
/// depends on the machine's speed.
@MainActor
final class PollBoundedTests: XCTestCase {
    /// Work that lands only after the yields (it needs real time) is awaited by the sleeping phase: the sleeper
    /// stands for the time passing, and the wait ends at the first look after it.
    func testWorkThatNeedsRealTimeIsAwaitedAfterTheYields() async throws {
        var done = false
        var evaluations = 0
        var sleeps = 0
        try await pollBounded(
            { evaluations += 1; return done }, "the work was not awaited", maxYields: 5,
            sleep: { sleeps += 1; done = true })
        XCTAssertEqual(sleeps, 1, "one sleep let the work land")
        XCTAssertEqual(evaluations, 5 + 1 + 1, "5 yields, the first look of the sleeping phase, the look after the sleep")
    }

    /// A condition that holds within the yields never reaches a sleep, whatever the sleeping budget: evaluated once
    /// per yield.
    func testAFastConditionNeverSleeps() async throws {
        var evaluations = 0
        var sleeps = 0
        try await pollBounded({ evaluations += 1; return evaluations == 4 }, "fast", maxYields: 10, sleep: { sleeps += 1 })
        XCTAssertEqual(evaluations, 4)
        XCTAssertEqual(sleeps, 0)
    }

    /// A condition that never holds fails with the helper's message and throws, once the yields and the sleeps are
    /// used up and after one last look. Only the helper's own failure is expected: every other assertion here counts.
    func testAConditionThatNeverHoldsFailsWithItsMessageAndThrows() async {
        var evaluations = 0
        var sleeps = 0
        let options = XCTExpectedFailure.Options()
        options.issueMatcher = { $0.type == .assertionFailure && $0.compactDescription.contains("the wait never ended") }
        XCTExpectFailure("the wait gives up with its message", options: options)
        do {
            try await pollBounded(
                { evaluations += 1; return false }, "the wait never ended", maxYields: 3, maxSleeps: 4,
                sleep: { sleeps += 1 })
            XCTFail("a wait that gave up must throw")
        } catch {
            XCTAssertTrue(error is CancellationError)
        }
        XCTAssertEqual(sleeps, 4)
        XCTAssertEqual(evaluations, 3 + 4 + 1, "yields, sleeps and the last look")
    }

    /// `awaitBounded` is the same wait without the failure, for a place off the main actor.
    func testAwaitBoundedReportsWhetherItRanOut() async {
        var evaluations = 0
        let gaveUp = await awaitBounded(maxYields: 2, maxSleeps: 2, sleep: {}, until: { evaluations += 1; return false })
        XCTAssertFalse(gaveUp)
        XCTAssertEqual(evaluations, 2 + 2 + 1)
        let held = await awaitBounded(maxYields: 2, maxSleeps: 2, sleep: {}, until: { true })
        XCTAssertTrue(held)
    }

    /// Without a sleeper of its own a wait really sleeps between looks (a sleep never ends early), so the sleeping
    /// phase gives other threads time.
    func testTheDefaultSleepTakesRealTime() async throws {
        var looks = 0
        let start = ContinuousClock.now
        try await pollBounded({ looks += 1; return looks == 2 }, "the second look", maxYields: 0)
        XCTAssertGreaterThanOrEqual(ContinuousClock.now - start, .milliseconds(10))
        XCTAssertEqual(looks, 2)
    }
}
// swiftlint:enable trailing_closure
