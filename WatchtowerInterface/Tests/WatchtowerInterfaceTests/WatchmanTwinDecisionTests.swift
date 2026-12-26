import WatchtowerInterface
import XCTest

final class WatchmanTwinDecisionTests: XCTestCase {
    /// Done, not a check or a stopped command, answered / approved / sent back: anything else is no twin decision.
    func testOnlyAFinishedTwinDecisionCounts() {
        let cases: [(state: String, kind: String, outcome: String, decided: Bool)] = [
            ("done", "ask", "answered", true), ("done", "review_doc", "approved", true), ("done", "review_code", "changes", true),
            ("queued", "ask", "", false), ("deciding", "ask", "", false), ("done", "ask", "parked", false),
            ("done", "ask", "handed", false), ("done", "ask", "owner_first", false), ("done", "ask", "superseded", false),
            ("done", "check", "answered", false), ("done", "guard", "answered", false), ("done", "guard", "parked", false)
        ]
        for one in cases {
            XCTAssertEqual(WatchmanTwinDecision.isDecision(state: one.state, kind: one.kind, outcome: one.outcome, choice: ""), one.decided, "\(one)")
        }
    }

    /// A permission prompt sent back to be rewritten is none, under its stored choice and the feed's title; the
    /// model's own allow or deny is, and so is another kind's answer that reads the same.
    func testAPromptSentBackIsNoDecision() {
        let cases: [(kind: String, choice: String, decided: Bool)] = [
            ("permission", "rewrite", false), ("permission", "Command sent back to rewrite", false),
            ("permission", "allow", true), ("permission", "deny", true), ("ask", "rewrite", true)
        ]
        for one in cases {
            XCTAssertEqual(
                WatchmanTwinDecision.isDecision(state: "done", kind: one.kind, outcome: "answered", choice: one.choice), one.decided, "\(one)")
        }
    }
}
