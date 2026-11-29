import XCTest
@testable import WatchtowerCore

/// #2465: what a Workchat shows over a session whose agent is not up yet.
final class WorkchatStartPresentationTests: XCTestCase {
    private func status(at: String?, runMarked: Bool = false) -> SessionAgentStatus {
        SessionAgentStatus(sessionID: 1, workbenchID: 1, workbenchName: nil, title: "s",
                           state: .live(at == nil ? .running : .stopped), at: at, runMarked: runMarked)
    }

    func testNoRunYetIsStartingWhilePreparedElseNothing() {
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: true, live: false, status: nil), .starting)
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: false, status: nil), .none,
                       "an ended session shows its finished line, not a notice")
    }

    /// Live with no hook of the run — the trust or login prompt comes before
    /// any hook — or a status not read yet: the notice shows (a false notice
    /// is fine, a hidden blocked prompt is not).
    func testALiveRunThatHasNotReportedShowsTheNotice() {
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: true, live: true, status: nil), .waitingInTerminal)
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: true, status: nil), .waitingInTerminal)
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: true, status: status(at: nil)),
                       .waitingInTerminal)
    }

    /// The SessionStart mark or any hook state of the run: the agent is up,
    /// the same facts that let a held Workchat line go (`SessionControl.isIdle`).
    func testAReportedRunShowsNothing() {
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: true,
                                                       status: status(at: nil, runMarked: true)), .none)
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: true,
                                                       status: status(at: "2026-11-01T10:00:00Z")), .none)
    }
}
