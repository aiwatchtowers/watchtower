import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore

/// The Epic Progress item math: the status badge and the derived metrics.
@MainActor
final class EpicProgressItemTests: XCTestCase {
    private func progressItem(total: Int, done: Int, weekly: Int, monthly: Int) -> EpicProgressItem {
        EpicProgressItem(row: ContainerProgressRow(
            tracker: .jira, accountID: 1, kind: "epic", containerID: "PROJ-1", name: "Epic",
            totalIssues: total, doneIssues: done, inProgressIssues: 0,
            progressPct: total > 0 ? Double(done) / Double(total) : 0,
            weeklyResolvedCount: weekly, monthlyResolvedCount: monthly
        ))
    }

    func testEpicProgressBadge() {
        XCTAssertEqual(progressItem(total: 4, done: 4, weekly: 0, monthly: 0).statusBadge, .onTrack, "done")
        XCTAssertEqual(progressItem(total: 4, done: 1, weekly: 0, monthly: 0).statusBadge, .behind, "no velocity")
        XCTAssertEqual(progressItem(total: 4, done: 2, weekly: 0, monthly: 2).statusBadge, .atRisk, "quiet week")
        XCTAssertEqual(progressItem(total: 40, done: 2, weekly: 1, monthly: 4).statusBadge, .atRisk, "38 left at 1/wk")
        XCTAssertEqual(progressItem(total: 10, done: 6, weekly: 1, monthly: 4).statusBadge, .onTrack)
    }

    func testEpicProgressDerivedMetrics() throws {
        let item = progressItem(total: 10, done: 6, weekly: 2, monthly: 8)
        XCTAssertEqual(item.velocity, 2)
        XCTAssertEqual(try XCTUnwrap(item.forecastWeeks), 2)
        XCTAssertEqual(item.weeklyDeltaPct, 20)
        XCTAssertEqual(item.previousProgressPct, 0.4, accuracy: 0.001)
        XCTAssertNil(progressItem(total: 4, done: 1, weekly: 0, monthly: 0).forecastWeeks)
    }
}
