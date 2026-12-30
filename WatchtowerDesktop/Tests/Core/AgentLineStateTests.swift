import WatchtowerInterface
import XCTest
@testable import WatchtowerCore

/// The Mac's mirror of Go `chatengine.lineRow` (`internal/chatengine/line_state_test.go` has the same table).
final class AgentLineStateTests: XCTestCase {
    private let utc = TimeZone(identifier: "UTC") ?? .current

    func testWordsAndKinds() {
        // swiftlint:disable:next large_tuple
        let cases: [(String, String, String, AgentAction.LineKind, String)] = [
            ("queued", "", "", .waiting, "waiting"),
            ("delivering", "", "agent_busy", .waiting, "waiting: the agent is busy"),
            ("queued", "", "agent_busy", .waiting, "waiting: the agent is busy"),
            ("queued", "", "needs_approval", .waiting, "waiting: the agent asks for a permission"),
            ("queued", "", "held_dialog", .waiting, "waiting: the agent asks for a permission"),
            ("queued", "", "prompt_has_text", .waiting, "waiting: the session's input holds unsent text"),
            ("delivered", "", "", .done, "delivered 12:31"),
            ("delivered", "typed_not_submitted", "", .waiting, "typed, not sent"),
            ("failed", "not_running", "", .failed, "not delivered: the session is not running"),
            ("failed", "not_found", "", .failed, "not delivered: the session is closed"),
            ("failed", "not_a_peer", "", .failed, "not delivered: the session is closed"),
            ("failed", "left_goal: the session left this goal", "", .failed, "not delivered: the session left this goal"),
            ("failed", "prompt_not_cleared", "", .failed, "not delivered: the session's input held unsent text"),
            ("failed", "expired", "", .failed, "not delivered: the session could not take it in time"),
            ("failed", "folder_gone", "", .failed, "not delivered: the session's folder is gone"),
            ("failed", "too_large", "", .failed, "not delivered: the line is too long"),
            ("failed", "cannot_type", "", .failed, "not delivered: the session cannot take typed lines"),
            ("failed", "delivery_unknown", "", .failed, "delivery not confirmed"),
            ("failed", "unknown_after_restart", "", .failed, "delivery not confirmed")
        ]
        for (state, reason, hold, kind, want) in cases {
            let line = AgentLineState(state: state, reason: reason, holdReason: hold,
                                      deliveredAt: state == "delivered" ? "2026-05-04T12:31:20.000Z" : nil)
            XCTAssertEqual(line.text(timeZone: utc), want, "\(state) \(reason) \(hold)")
            XCTAssertEqual(line.kind, kind, want)
            XCTAssertEqual(line.waits, state == "queued" || state == "delivering", want)
        }
        XCTAssertEqual(AgentLineState(state: "delivered", deliveredAt: "2026-05-04T12:31:20Z").text(timeZone: utc), "delivered 12:31")
        XCTAssertEqual(AgentLineState(state: "delivered", deliveredAt: "?").text(timeZone: utc), "delivered")
    }

    /// The panel and the phone say the same reasons (`WatchmanGoalProgress.lineNote`), with a typographic apostrophe.
    func testTheProgressRowsSayTheSameReasons() {
        let now = Date(timeIntervalSince1970: 1_796_000_000)
        func row(_ state: String, _ reason: String) -> String? {
            WatchmanGoalProgress.lineNote(
                .init(state: state, reason: reason, queuedAt: now.addingTimeInterval(-660)), at: now)
        }
        func curly(_ text: String) -> String { text.replacingOccurrences(of: "'", with: "’") }
        for hold in ["", "agent_busy", "needs_approval", "held_dialog", "prompt_has_text", "a newer reason"] {
            let card = AgentLineState(state: "queued", holdReason: hold).text()
            XCTAssertEqual(row("queued", hold), "Watchman’s line waits 11 min" + curly(card).dropFirst("waiting".count), hold)
        }
        for reason in ["not_running", "not_found", "not_a_peer", "left_goal: the session left this goal", "prompt_not_cleared",
                       "expired", "folder_gone", "too_large", "cannot_type"] {
            XCTAssertEqual(row("failed", reason), "Watchman’s line was " + curly(AgentLineState(state: "failed", reason: reason).text()))
        }
        for reason in ["delivery_unknown", "unknown_after_restart"] {
            XCTAssertEqual(row("failed", reason), "Watchman’s line: " + AgentLineState(state: "failed", reason: reason).text())
        }
    }

    /// Only an applied line of the goal chat has a message row.
    func testMessageIDOfTheAction() {
        func id(
            _ tool: String = "watchman_agent_line",
            surface: String = "watchman",
            status: String = "applied",
            result: String = #"{"message_id":9}"#
        ) -> Int64? {
            AgentLineState.messageID(of: AgentAction(id: 1, tool: tool, surface: surface, status: status, resultJSON: result))
        }
        XCTAssertEqual(id(), 9)
        XCTAssertNil(id("create_target"))
        XCTAssertNil(id(surface: "main"))
        XCTAssertNil(id(status: "failed"))
        XCTAssertNil(id(result: ""))
    }
}
