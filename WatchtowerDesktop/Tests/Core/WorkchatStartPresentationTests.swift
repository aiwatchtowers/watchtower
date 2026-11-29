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

    /// A folder whose hooks never report (F5): an agent line of this run
    /// ends the wait; a line from before the run, an undated one or an
    /// unknown run start does not (the notice stays).
    func testAnAgentLineOfThisRunEndsTheWait() {
        let start = Date(timeIntervalSince1970: 1_000)
        let before = SessionFeedEntry(id: "a", kind: "agent", at: start.addingTimeInterval(-1), text: "old")
        let owner = SessionFeedEntry(id: "b", kind: "owner", at: start.addingTimeInterval(5), text: "hi")
        let undated = SessionFeedEntry(id: "c", kind: "agent", text: "?")
        let after = SessionFeedEntry(id: "d", kind: "agent", at: start.addingTimeInterval(5), text: "hello")
        XCTAssertFalse(WorkchatStartPresentation.agentSpoke(in: [before, owner, undated], since: start))
        XCTAssertFalse(WorkchatStartPresentation.agentSpoke(in: [after], since: nil))
        XCTAssertTrue(WorkchatStartPresentation.agentSpoke(in: [before, after], since: start))
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: true, status: status(at: nil),
                                                       agentSpokeThisRun: true), .none)
        XCTAssertEqual(WorkchatStartPresentation.phase(preparing: false, live: true, status: nil,
                                                       agentSpokeThisRun: false), .waitingInTerminal)
    }

    /// Round 3, item 3: the feed keeps its 3 s follow while the terminal
    /// may wait (the agent's first line ends the notice), and stops once
    /// the agent is up and idle.
    func testTheFeedIsFollowedWhileTheTerminalMayWait() {
        XCTAssertTrue(WorkchatStartPresentation.followsFeed(busy: false, phase: .waitingInTerminal))
        XCTAssertTrue(WorkchatStartPresentation.followsFeed(busy: true, phase: .none))
        XCTAssertFalse(WorkchatStartPresentation.followsFeed(busy: false, phase: .none))
        XCTAssertFalse(WorkchatStartPresentation.followsFeed(busy: false, phase: .starting), "no run to read yet")
    }
}
