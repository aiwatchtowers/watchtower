import ChatWire
import Foundation
import WatchtowerChatText

/// The composer's own send while its message is not in the feed yet (spec 2026-12-13-phone-live-feedback §5): the
/// feed draws it as a provisional owner bubble with its stage under it. Memory only; the engine writes the real row.
public struct ChatProvisionalTurn: Equatable {
    public static let sendingLine = "Sending…"
    public static let receivedLine = "Tower picked it up"

    public let clientKey: String
    public let text: String
    public let startedAt: Date
    /// The newest owner message id when it went (nil: none): an older row of the same text is not this send's.
    public let ownerMessageFloor: Int64?
    /// The owner message the applied echo named.
    public var userMessageID: Int64?

    public init(clientKey: String, text: String, startedAt: Date, ownerMessageFloor: Int64?, userMessageID: Int64? = nil) {
        self.clientKey = clientKey
        self.text = text
        self.startedAt = startedAt
        self.ownerMessageFloor = ownerMessageFloor
        self.userMessageID = userMessageID
    }

    /// The feed has the message the send became: by the applied echo's id once known, else an owner message newer
    /// than the floor whose text is this send's, as stored or as its bubble shows it (a skill's or a mention's
    /// composed message keeps the owner's words as its body, `ChatOwnerText.displayParts`). Pure.
    public static func isMatched(_ turn: Self, in messages: [ChatFeed.Message]) -> Bool {
        if let id = turn.userMessageID { return messages.contains { $0.id == id } }
        let floor = turn.ownerMessageFloor ?? 0
        let body = ChatOwnerText.displayParts(turn.text).body
        return messages.contains { message in
            message.role == "user" && message.id > floor
                && (message.text == turn.text || ChatOwnerText.displayParts(message.text).body == body)
        }
    }

    /// The line under the bubble. `waitingLine` is the shell's own words for a send that waits for its host (the
    /// phone's "Waiting for your Mac…"): ChatUI names no machine. Pure.
    public static func caption(_ stage: ChatSendStage, waitingLine: String?) -> String {
        switch stage {
        case .sending: sendingLine
        case .received: receivedLine
        case .waitingForHost: waitingLine ?? sendingLine
        }
    }
}
