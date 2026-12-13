import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The workchat's live line (#2936, spec 2026-12-13 §3.1): pure, from the hook state and the chat's `activity`.
final class WorkchatLiveLineModelTests: XCTestCase {
    private let t0 = Date(timeIntervalSince1970: 1_700_000_000)

    private func make(
        _ kind: TerminalSessionState.Kind = .working,
        stateAt: Date? = nil,
        activity: SessionChat.Activity?,
        macOnline: Bool = true,
        fromKeptCopy: Bool = false,
        dataAt: Date? = nil
    ) -> WorkchatLiveLineModel? {
        WorkchatLiveLineModel.make(
            stateKind: kind, stateAt: stateAt, activity: activity, macOnline: macOnline, fromKeptCopy: fromKeptCopy, dataAt: dataAt
        )
    }

    private var working: SessionChat.Activity {
        .init(
            turnActive: true, turnAt: t0,
            current: .init(tool: "Bash", summary: "go test", startedAt: t0.addingTimeInterval(30)),
            latest: .init(tool: "Read", summary: "main.go", startedAt: t0.addingTimeInterval(10), completedAt: t0.addingTimeInterval(20))
        )
    }

    func testWorkingWithCurrentShowsTool() throws {
        let line = try XCTUnwrap(make(stateAt: t0, activity: working))
        XCTAssertEqual(line.kind, .tool("Bash", "go test"))
        XCTAssertEqual(line.since, t0.addingTimeInterval(30))
        XCTAssertNil(line.asOf)
        XCTAssertEqual(line.text, "Bash · go test")
        XCTAssertEqual(line.time(now: t0.addingTimeInterval(95)), "1:05")
    }

    func testWorkingNoCurrentShowsThinking() throws {
        let turnAt = t0.addingTimeInterval(5)
        let line = try XCTUnwrap(make(stateAt: t0, activity: .init(turnActive: true, turnAt: turnAt)))
        XCTAssertEqual(line.kind, .thinking)
        XCTAssertEqual(line.since, turnAt)
        XCTAssertEqual(line.text, "Thinking…")
    }

    /// An older Mac, a failed read, a subagent-less tail: the hook's Working, timed from its `state_at`.
    func testNoActivityFallsBackToHookState() throws {
        let line = try XCTUnwrap(make(stateAt: t0, activity: nil))
        XCTAssertEqual(line, WorkchatLiveLineModel(kind: .thinking, since: t0, asOf: nil))
        // The transcript has not shown the turn yet: the hook still says the agent works.
        XCTAssertEqual(make(stateAt: t0, activity: .init(turnActive: false))?.kind, .thinking)
    }

    func testBetweenToolsShowsLast() throws {
        let activity = SessionChat.Activity(turnActive: true, turnAt: t0, latest: working.latest)
        let line = try XCTUnwrap(make(stateAt: t0, activity: activity))
        XCTAssertEqual(line.kind, .last("Read", "main.go"))
        XCTAssertEqual(line.since, t0)
        XCTAssertEqual(line.text, "Last · Read · main.go")
    }

    /// A previous turn's last tool is no news: the new turn thinks.
    func testLastFromAnEarlierTurnShowsThinking() {
        let activity = SessionChat.Activity(turnActive: true, turnAt: t0.addingTimeInterval(60), latest: working.latest)
        XCTAssertEqual(make(stateAt: t0, activity: activity)?.kind, .thinking)
    }

    func testWaitingOrApprovalHidesRow() {
        XCTAssertNil(make(.waitingOnAsk, stateAt: t0, activity: working))
        XCTAssertNil(make(.needsApproval, stateAt: t0, activity: working))
    }

    func testIdleHidesRow() {
        for kind: TerminalSessionState.Kind in [.stopped, .finished, .running, .failed, .readyToCheck, .notStarted] {
            XCTAssertNil(make(kind, stateAt: t0, activity: working), kind.rawValue)
        }
    }

    func testMacAwayShowsAsOf() throws {
        let dataAt = t0.addingTimeInterval(40)
        let line = try XCTUnwrap(make(stateAt: t0, activity: working, macOnline: false, dataAt: dataAt))
        XCTAssertEqual(line.asOf, dataAt)
        XCTAssertEqual(line.time(now: dataAt.addingTimeInterval(120)), "as of \(LastSeen.phrase(dataAt, now: dataAt.addingTimeInterval(120)))")
        // No data time known (an unlinked Mac): the newest time the line carries.
        XCTAssertEqual(make(stateAt: t0, activity: working, macOnline: false)?.asOf, t0.addingTimeInterval(30))
    }

    func testKeptCopyLiveShowsAsOf() throws {
        let keptAt = t0.addingTimeInterval(50)
        let line = try XCTUnwrap(make(stateAt: t0, activity: working, fromKeptCopy: true, dataAt: keptAt))
        XCTAssertEqual(line.asOf, keptAt)
        XCTAssertEqual(line.kind, .tool("Bash", "go test"))
    }
}
