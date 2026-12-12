import WatchtowerInterface
import XCTest

final class WatchmanTwinDecisionTests: XCTestCase {
    /// Done, not a check, answered / approved / sent back: anything else is no twin decision.
    func testOnlyAFinishedTwinDecisionCounts() {
        let cases: [(state: String, kind: String, outcome: String, decided: Bool)] = [
            ("done", "ask", "answered", true), ("done", "review_doc", "approved", true), ("done", "review_code", "changes", true),
            ("queued", "ask", "", false), ("deciding", "ask", "", false), ("done", "ask", "parked", false),
            ("done", "ask", "handed", false), ("done", "ask", "owner_first", false), ("done", "ask", "superseded", false),
            ("done", "check", "answered", false)
        ]
        for one in cases {
            XCTAssertEqual(WatchmanTwinDecision.isDecision(state: one.state, kind: one.kind, outcome: one.outcome), one.decided, "\(one)")
        }
    }
}
