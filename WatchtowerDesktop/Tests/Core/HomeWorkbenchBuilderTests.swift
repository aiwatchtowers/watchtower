import XCTest
@testable import WatchtowerCore

/// Where a session's click on Home's Workbench block goes.
final class HomeWorkbenchBuilderTests: XCTestCase {
    private func session(
        _ id: Int64, workbench: Int64? = 1, name: String? = "acme", _ kind: SessionSwitcherPresentation.State.Kind
    ) -> SessionAgentStatus {
        SessionAgentStatus(
            sessionID: id, workbenchID: workbench, workbenchName: name, title: "Session \(id)",
            state: SessionSwitcherPresentation.State(kind: kind, live: true), at: nil
        )
    }

    func testShownKindsLeaveOutFinishedAndStopped() {
        for kind: SessionSwitcherPresentation.State.Kind in [.finished, .stopped, .running, .notStarted, .waitingOnAsk] {
            XCTAssertFalse(HomeWorkbenchBuilder.shownKinds.contains(kind), "\(kind)")
        }
        for kind: SessionSwitcherPresentation.State.Kind in [
            .needsApproval, .failed, .readyToCheck, .background, .specReview, .working
        ] {
            XCTAssertTrue(HomeWorkbenchBuilder.shownKinds.contains(kind), "\(kind)")
        }
    }

    func testLinks() {
        XCTAssertEqual(
            HomeWorkbenchBuilder.link(for: session(7, workbench: 3, .working)),
            .workbench(WorkbenchRoute(projectID: 3, pane: .terminal, subjectID: 7))
        )
        XCTAssertNil(HomeWorkbenchBuilder.link(for: session(7, workbench: nil, name: nil, .working)))
        XCTAssertEqual(
            HomeWorkbenchBuilder.link(for: session(7, workbench: 3, .readyToCheck)),
            .workbench(WorkbenchRoute(projectID: 3, pane: .review, subjectID: 7)),
            "a session ready to check opens in its Branch review"
        )
        for kind: SessionSwitcherPresentation.State.Kind in [.needsApproval, .failed, .background, .specReview] {
            XCTAssertEqual(
                HomeWorkbenchBuilder.link(for: session(7, workbench: 3, kind)),
                .workbench(WorkbenchRoute(projectID: 3, pane: .terminal, subjectID: 7)), "\(kind)"
            )
        }
    }
}
