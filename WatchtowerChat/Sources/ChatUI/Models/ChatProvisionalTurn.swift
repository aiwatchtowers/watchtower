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
    /// The skill the send picked, and its mentions still in the text (`<kind>:<id>`, in pick order): the engine
    /// composes them around the text (Go `chatstore.ComposeOwnerText`).
    public let skill: String?
    public let mentionTokens: [String]
    /// The owner message the applied echo named.
    public var userMessageID: Int64?
    /// The send's echo was applied (with or without naming its message): the host has it.
    public var isApplied: Bool

    public init(
        clientKey: String,
        text: String,
        startedAt: Date,
        ownerMessageFloor: Int64?,
        skill: String? = nil,
        mentionTokens: [String] = [],
        userMessageID: Int64? = nil,
        isApplied: Bool = false
    ) {
        self.clientKey = clientKey
        self.text = text
        self.startedAt = startedAt
        self.ownerMessageFloor = ownerMessageFloor
        self.skill = skill
        self.mentionTokens = mentionTokens
        self.userMessageID = userMessageID
        self.isApplied = isApplied || userMessageID != nil
    }

    /// The feed has the message the send became: by the applied echo's id once known, else an owner message newer
    /// than the floor that is this send as the engine composed it — its text as stored, or the same words, skill and
    /// mentions read back (`ChatOwnerText.displayParts`): a newer message from elsewhere with the same words but
    /// another skill or other mentions is not it. Pure.
    public static func isMatched(_ turn: Self, in messages: [ChatFeed.Message]) -> Bool {
        if let id = turn.userMessageID { return messages.contains { $0.id == id } }
        let floor = turn.ownerMessageFloor ?? 0
        let plain = turn.skill == nil && turn.mentionTokens.isEmpty
        let body = ChatOwnerText.displayParts(turn.text).body
        return messages.contains { message in
            guard message.role == "user", message.id > floor else { return false }
            if plain, message.text == turn.text { return true }
            let parts = ChatOwnerText.displayParts(message.text)
            return parts.body == body && parts.skill == turn.skill && parts.references.map(\.token) == turn.mentionTokens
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
