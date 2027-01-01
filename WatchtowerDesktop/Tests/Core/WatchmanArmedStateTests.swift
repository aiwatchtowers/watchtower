import XCTest
@testable import WatchtowerCore

/// `WatchmanArmedState.movedViews`: which open Watchman views follow their goal to another session.
final class WatchmanArmedStateTests: XCTestCase {
    private func state(_ goal: Int64?, umbrella: Int64? = nil, finished: Bool = false, on workbench: Int64 = 1) -> WatchmanArmedState {
        WatchmanArmedState(arming: .direct(since: nil), ownRow: true, goal: goal.map { _ in .init(met: 0, total: 1) },
                           isFinished: finished, goalTarget: goal, umbrella: umbrella, workbench: goal == nil ? nil : workbench)
    }

    private func moved(_ before: [Int64: WatchmanArmedState], _ now: [Int64: WatchmanArmedState]) -> [Int64: Int64] {
        WatchmanArmedState.movedViews(from: before, to: now)
    }

    func testALiveUmbrellasGoalNamesItsNewOne() {
        let before: [Int64: WatchmanArmedState] = [1: state(7), 2: state(7, umbrella: 1)]
        XCTAssertEqual(moved(before, [1: state(7, umbrella: 2), 2: state(7)]), [1: 2])
        XCTAssertEqual(moved(before, [1: state(7, umbrella: 3), 2: state(7, umbrella: 3), 3: state(7)]), [1: 3], "a new session")
        XCTAssertEqual(moved(before, before), [:])
        XCTAssertEqual(moved(before, [1: state(7), 2: state(8)]), [:], "a sub-session that left moves no view")
    }

    /// Finish and Take back have rules of their own.
    func testAnUmbrellaThatIsNotLiveOrNotWatchmansMovesNothing() {
        let before: [Int64: WatchmanArmedState] = [1: state(7), 2: state(7, umbrella: 1)]
        XCTAssertEqual(moved(before, [2: state(7)]), [:], "finished, deleted or taken back")
        XCTAssertEqual(moved(before, [1: state(nil, finished: true), 2: state(7)]), [:], "finished with its own row kept")
        XCTAssertEqual(moved(before, [:]), [:])
    }

    func testASessionThatLeavesAGoalHandsItsViewOn() {
        let before: [Int64: WatchmanArmedState] = [1: state(7), 2: state(7, umbrella: 1), 3: state(8)]
        XCTAssertEqual(moved(before, [1: state(8), 2: state(7), 3: state(8, umbrella: 1)]), [1: 2, 3: 1],
                       "two goals in one reading; 1 takes the other goal's view")
        XCTAssertEqual(moved(before, [1: state(8), 3: state(7)]), [1: 3, 3: 1], "they swap")
        XCTAssertEqual(moved(before, [1: state(nil), 2: state(7), 3: state(8)]), [1: 2], "still Watchman's, with no goal")
        XCTAssertEqual(moved([1: state(7)], [1: state(8)]), [:], "its old goal shows no view any more")
    }

    /// One goal over two workbenches has a view on each: a pane never follows to a session of the other one.
    func testAViewStaysOnItsWorkbench() {
        let before: [Int64: WatchmanArmedState] = [1: state(7), 2: state(7, on: 2)]
        XCTAssertEqual(moved(before, [1: state(8), 2: state(7, on: 2)]), [:])
        XCTAssertEqual(moved(before, [1: state(7, umbrella: 3), 2: state(7, umbrella: 4, on: 2), 3: state(7), 4: state(7, on: 2)]),
                       [1: 3, 2: 4])
    }

    /// Without a goal there is no Watchman view to follow.
    func testAGoallessSessionMovesNothing() {
        XCTAssertEqual(moved([1: state(nil)], [1: state(nil), 2: state(7)]), [:])
    }
}
