import ChatWire
import Foundation

/// The feed's rows, built from the messages (pure): one row per message with its drawn parts, then the approvals no
/// part shows — the flat `feed.actions` of a Mac one version behind, whose messages carry no parts.
public enum ChatFeedLayout {
    public enum Row: Identifiable, Equatable {
        case message(ChatFeed.Message, parts: [ChatPart])
        case approvals([ChatFeed.Action])

        public var id: String {
            switch self {
            case .message(let message, _): ChatFeedLayout.rowID(message.id)
            case .approvals: "approvals"
            }
        }
    }

    /// The row id of the message with this id (what a scroll targets).
    public static func rowID(_ messageID: Int64) -> String { "m\(messageID)" }

    /// With a `cache`, only the messages that changed since its last pass are derived again.
    public static func rows(
        messages: [ChatFeed.Message], actions: [ChatFeed.Action], cache: ChatMessagePartsCache? = nil
    ) -> [Row] {
        let derived = cache?.parts(for: messages) ?? messages.map(ChatMessageParts.parts(for:))
        var shown = Set<Int64>()
        var rows: [Row] = []
        for (message, parts) in zip(messages, derived) {
            for part in parts where part.kind == ChatPartKind.approval {
                if let payload = try? part.decodePayload(ChatApprovalPayload.self) { shown.insert(payload.id) }
            }
            rows.append(.message(message, parts: parts))
        }
        let rest = actions.filter { !shown.contains($0.id) }
        if !rest.isEmpty { rows.append(.approvals(rest)) }
        return rows
    }

    /// A reply's parts once its answered actions are folded (spec 2026-12-06-chat-compact-action-cards goal 1).
    public struct Folded: Equatable {
        public let parts: [ChatPart]
        /// The settled actions, in the order of their cards; the steps part draws them as rows.
        public let settled: [SettledAction]
    }

    /// A folded action and its part's title: the row's fallback for a tool the catalog does not know, as the card's.
    public struct SettledAction: Identifiable, Equatable {
        public let action: ChatAgentAction
        public let fallbackTitle: String?
        public var id: Int64 { action.id }

        public init(action: ChatAgentAction, fallbackTitle: String? = nil) {
            self.action = action
            self.fallbackTitle = fallbackTitle
        }
    }

    /// Folds a final reply's settled actions into its steps: each approval part whose action (`resolve`: the screen's
    /// row, else the payload) is settled (`ActionHeadline.isSettled`) leaves the parts and joins `settled`; a reply
    /// with settled actions and no steps part gets an empty one where its first folded card was, so the "Worked"
    /// disclosure draws them. A reply still being written folds nothing (CHAT-02: a waiting card stays in view), nor
    /// does a card `keepsCard` holds out (the Mac's actions under review), nor a reply whose steps part does not decode
    /// (it draws its fallback, which would hide the rows: the cards stay). Pure; recomputed per render.
    public static func fold(
        _ parts: [ChatPart],
        final: Bool,
        resolve: (ChatApprovalPayload) -> ChatAgentAction,
        keepsCard: (ChatAgentAction) -> Bool = { _ in false }
    ) -> Folded {
        guard final, stepsDecode(parts) else { return Folded(parts: parts, settled: []) }
        var out: [ChatPart] = []
        var settled: [SettledAction] = []
        var firstFolded: Int?
        for part in parts {
            if part.kind == ChatPartKind.approval, let payload = try? part.decodePayload(ChatApprovalPayload.self) {
                let action = resolve(payload)
                if ActionHeadline.isSettled(action), !keepsCard(action) {
                    settled.append(SettledAction(action: action, fallbackTitle: payload.title.isEmpty ? nil : payload.title))
                    if firstFolded == nil { firstFolded = out.count }
                    continue
                }
            }
            out.append(part)
        }
        if let firstFolded, !out.contains(where: { $0.kind == ChatPartKind.steps }) {
            out.insert(emptyStepsPart, at: firstFolded)
        }
        return Folded(parts: out, settled: settled)
    }

    /// The feed's fold of one reply: final by the one rule (`ChatFeed.Message.isFinal`), each card's action as the
    /// screen resolves it (its loaded row, else the payload), a card the screen marks (the Mac's actions under review)
    /// kept a card.
    public static func fold(_ parts: [ChatPart], of message: ChatFeed.Message, services: ChatApprovalServices) -> Folded {
        fold(parts, final: message.isFinal,
             resolve: { services.resolve?($0) ?? ChatAgentAction(payload: $0) },
             keepsCard: { services.highlighted?($0) == true })
    }

    /// The reply's steps part, if it has one, reads as steps (`StepsPartView` draws it, not its fallback).
    static func stepsDecode(_ parts: [ChatPart]) -> Bool {
        parts.allSatisfy { part in
            part.kind != ChatPartKind.steps || (try? part.decodePayload(ChatStepsPayload.self)) != nil
        }
    }

    /// The steps part a reply with folded actions and no steps of its own draws them under.
    static let emptyStepsPart = ChatPart(kind: ChatPartKind.steps, payload: .object(["steps": .array([])]),
                                         fallback: ChatPartFallback(text: ""))

    /// A question card is answerable on the latest reply that nothing has answered yet, while no turn runs (a
    /// `system` line after it does not count).
    public static func isAnswerable(_ id: Int64, in messages: [ChatFeed.Message], isTurnRunning: Bool) -> Bool {
        guard !isTurnRunning, messages.last(where: { $0.role == "assistant" })?.id == id else { return false }
        return ownerReply(after: id, in: messages) == nil
    }

    /// The owner's words right after the reply with this id: what answered its card.
    public static func ownerReply(after id: Int64, in messages: [ChatFeed.Message]) -> String? {
        guard let index = messages.firstIndex(where: { $0.id == id }), messages[index].role == "assistant" else { return nil }
        return messages[(index + 1)...].first { $0.role == "user" }?.text
    }
}
