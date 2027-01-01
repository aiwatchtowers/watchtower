import XCTest
@testable import WatchtowerCore

/// The words of a goal's fold in the sessions panel (spec 2026-12-31-watchman-sub-sessions-view, part 2).
final class GoalFoldPresentationTests: XCTestCase {
    private typealias Copy = GoalFoldPresentation

    func testTheLineCountsTheSessions() {
        XCTAssertNil(Copy.line(count: 0, waiting: 0), "nothing to fold: no line")
        XCTAssertEqual(Copy.line(count: 1, waiting: 0), "1 session")
        XCTAssertEqual(Copy.line(count: 2, waiting: 0), "2 sessions")
    }

    func testTheLineSaysHowManyWaitForTheOwner() {
        XCTAssertEqual(Copy.line(count: 1, waiting: 1), "1 session · 1 waiting for you")
        XCTAssertEqual(Copy.line(count: 3, waiting: 2), "3 sessions · 2 waiting for you")
        XCTAssertNil(Copy.line(count: 0, waiting: 1))
    }
}
