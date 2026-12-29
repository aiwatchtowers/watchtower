import ChatWire
import Foundation
import GRDB

/// What became of the line an applied `watchman_agent_line` queued: its `session_messages` row in the owner's words.
/// The Mac's goal chat draws its cards from `agent_actions`, so it reads the message row itself. The words and kinds
/// are Go's (`internal/chatengine/line_state.go`, `lineRow.text` and `kind`): a word changed here changes there, with
/// both table tests (`AgentLineStateTests`, `line_state_test.go`).
package struct AgentLineState: Codable, FetchableRecord, Equatable, Sendable {
    package let id: Int64
    package let state: String
    package let reason: String
    package let holdReason: String
    package let deliveredAt: String?

    package enum CodingKeys: String, CodingKey {
        case id, state, reason
        case holdReason = "hold_reason"
        case deliveredAt = "delivered_at"
    }

    package init(id: Int64 = 0, state: String, reason: String = "", holdReason: String = "", deliveredAt: String? = nil) {
        self.id = id
        self.state = state
        self.reason = reason
        self.holdReason = holdReason
        self.deliveredAt = deliveredAt
    }

    /// The message an applied agent line queued; nil for any other row.
    package static func messageID(of action: AgentAction) -> Int64? {
        guard action.tool == AgentAction.agentLineTool, action.surface == "watchman", action.status == "applied" else { return nil }
        struct Result: Decodable {
            let messageID: Int64
            enum CodingKeys: String, CodingKey { case messageID = "message_id" }
        }
        return try? JSONDecoder().decode(Result.self, from: Data(action.resultJSON.utf8)).messageID
    }

    /// The deliverer has not ended it: the state still changes.
    package var waits: Bool { state == "queued" || state == "delivering" }

    /// A line typed but not sent waits: the owner's Return sends it.
    package var kind: AgentAction.LineKind {
        switch state {
        case "delivered": reason == SessionMessage.typedNotSubmitted ? .waiting : .done
        case "failed": .failed
        default: .waiting
        }
    }

    package func text(timeZone: TimeZone = .current) -> String {
        switch state {
        case "delivered":
            guard reason != SessionMessage.typedNotSubmitted else { return "typed, not sent" }
            guard let at = deliveredAt.flatMap(TimeFormatting.parseISO) else { return "delivered" }
            let clock = DateFormatter()
            clock.locale = Locale(identifier: "en_US_POSIX")
            clock.timeZone = timeZone
            clock.dateFormat = "HH:mm"
            return "delivered " + clock.string(from: at)
        case "failed": return failedText
        default: return waitingText
        }
    }

    private var waitingText: String {
        switch holdReason {
        case "agent_busy": "waiting: the agent is busy"
        case "needs_approval", "held_dialog": "waiting: the agent asks for a permission"
        case "prompt_has_text": "waiting: the session's input holds unsent text"
        default: "waiting"
        }
    }

    private var failedText: String {
        switch reason {
        case "delivery_unknown", "unknown_after_restart": "delivery not confirmed"
        case "not_running": "not delivered: the session is not running"
        case "not_found", "not_a_peer": "not delivered: the session is closed"
        case "left_goal: the session left this goal": "not delivered: the session left this goal"
        case "prompt_not_cleared": "not delivered: the session's input held unsent text"
        case "expired": "not delivered: the session could not take it in time"
        case "folder_gone": "not delivered: the session's folder is gone"
        case "too_large": "not delivered: the line is too long"
        default: "not delivered: the session cannot take typed lines"
        }
    }
}
