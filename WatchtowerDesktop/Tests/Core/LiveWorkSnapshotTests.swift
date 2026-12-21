import XCTest
@testable import WatchtowerCore

final class LiveWorkSnapshotTests: XCTestCase {
    func testAdapterKeepsEveryField() {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        let action = SessionLiveAction(tool: "Bash", summary: "go test", startedAt: now - 2)
        let last = SessionLiveAction(tool: "Read", summary: "a.go", startedAt: now - 9, completedAt: now - 8)
        let agent = SessionLiveAgent(ref: SessionFeedSubagent(toolUseID: "t1", type: "Explore", status: "running"))
        let live = SessionFeedLive(observedAt: now, conversation: "c1", turnAt: now - 60, turnActive: false,
                                   current: action, latest: last, agents: [agent], agentsState: "unknown",
                                   agentsMore: 3, steps: [last, action], stepsMore: 7)
        let snapshot = LiveWorkSnapshot(live)
        XCTAssertEqual(snapshot.observedAt, now)
        XCTAssertEqual(snapshot.conversation, "c1")
        XCTAssertEqual(snapshot.startedAt, now - 60)
        XCTAssertFalse(snapshot.active)
        XCTAssertEqual(snapshot.current, action)
        XCTAssertEqual(snapshot.latest, last)
        XCTAssertEqual(snapshot.agents, [agent])
        XCTAssertEqual(snapshot.agentsState, "unknown")
        XCTAssertEqual(snapshot.agentsMore, 3)
        XCTAssertEqual(snapshot.steps, [last, action])
        XCTAssertEqual(snapshot.stepsMore, 7)
    }
}
