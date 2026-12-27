import ChatWire
import Foundation
import WatchtowerChatText

/// One action of a message's menu (a long press on the phone, and VoiceOver's actions).
enum ChatMessageMenuItem: Hashable {
    /// The menu's, the phone's sheet's and the Mac chip's title for quoting a passage.
    static let askLabel = "Ask about this"

    case copy, ask, edit, regenerate
    /// The version shown when the item is chosen, by its message id.
    case previousVersion(Int64), nextVersion(Int64)

    var title: String {
        switch self {
        case .copy: ChatMessageRow.copyLabel
        case .ask: Self.askLabel
        case .edit: ChatMessageRow.editLabel
        case .regenerate: ChatMessageRow.regenerateLabel
        case .previousVersion: ChatBranchSwitcher.previousLabel
        case .nextVersion: ChatBranchSwitcher.nextLabel
        }
    }
}

/// What a message's menu offers and does: the same actions, under the same conditions, as the row's buttons, and none
/// that would do nothing.
@MainActor
enum ChatMessageMenu {
    /// The items in the menu's order; none for a message whose row shows no actions.
    static func items(
        message: ChatFeed.Message,
        rowActions: ChatRowActions,
        siblings: ChatFeed.Siblings,
        isTurnRunning: Bool
    ) -> [ChatMessageMenuItem] {
        // The phone's look shows the full actions on every reply that is not pending.
        guard ChatMessageRow.actionsShown(for: message, completeOnly: false, isTurnRunning: isTurnRunning,
                                          allowsRegenerate: rowActions.allowsRegenerate) != .none else { return [] }
        let isOwner = message.role == "user"
        var items: [ChatMessageMenuItem] = []
        if rowActions.allowsCopy, hasCopyText(message) { items.append(.copy) }
        if !isOwner, rowActions.quote != nil, !isBlank(message.text) { items.append(.ask) }
        guard !isTurnRunning else { return items }
        if isOwner, rowActions.allowsEdit, rowActions.canEdit?(message) ?? true { items.append(.edit) }
        if !isOwner, rowActions.allowsRegenerate, !ChatMessageRow.isQuotaStopped(message.errorCode),
           rowActions.canRegenerate?(message) ?? true { items.append(.regenerate) }
        if let id = version(-1, of: siblings) { items.append(.previousVersion(id)) }
        if let id = version(1, of: siblings) { items.append(.nextVersion(id)) }
        return items
    }

    /// The message id of the version `step` places away; nil at either end, and without the ids (an older Mac's page).
    private static func version(_ step: Int, of siblings: ChatFeed.Siblings) -> Int64? {
        guard siblings.count > 1, siblings.ids.count == siblings.count,
              let target = ChatBranchSwitcher.target(step, from: siblings.index, count: siblings.count) else { return nil }
        return siblings.ids[target - 1]
    }

    /// `copyText` is not empty. A row asks this at every update: a message with words, nearly every one, is told by them
    /// alone, and only one without has its parts looked through.
    private static func hasCopyText(_ message: ChatFeed.Message) -> Bool {
        guard message.role != "user" else { return !isBlank(copyText(message)) }
        return !isBlank(ChatQuestionParser.readableText(message.text)) || !copyText(message).isEmpty
    }

    private static func isBlank(_ text: String) -> Bool { text.allSatisfy(\.isWhitespace) }

    /// An owner message's own words; a reply's readable text, then the detail of its error and the text of its fallback
    /// cards, which cannot be selected on the phone.
    static func copyText(_ message: ChatFeed.Message) -> String {
        guard message.role != "user" else { return ChatOwnerText.displayParts(message.text).body }
        let parts = ChatMessageParts.parts(for: message)
        let words = ChatQuestionParser.readableText(message.text)
        let texts = [words]
            + parts.compactMap(errorDetail)
            + parts.compactMap { fallbackText($0, of: message, besides: words) }
        return texts
            .filter { !isBlank($0) }
            .joined(separator: "\n\n")
    }

    /// The detail an error's card shows under its phrase.
    private static func errorDetail(_ part: ChatPart) -> String? {
        guard part.kind == ChatPartKind.error,
              let payload = try? part.decodePayload(ChatErrorPayload.self) else { return nil }
        return ChatErrorText.detail(payload.message)
    }

    /// The text of a part drawn as its fallback card. What the copied `words` have already is not
    /// taken again: an artifact and a question are made from them, an unreadable text part may repeat them.
    private static func fallbackText(_ part: ChatPart, of message: ChatFeed.Message, besides words: String) -> String? {
        guard ![ChatPartKind.artifact, ChatPartKind.question].contains(part.kind),
              ChatPartRegistry.viewType(for: part, context: ChatPartContext(message: message)) == FallbackPartView.self
        else { return nil }
        guard part.kind == ChatPartKind.text else { return part.fallback.text }
        let text = ChatQuestionParser.readableText(part.fallback.text)
        return paragraphs(words).contains(paragraphs(text)) ? nil : text
    }

    /// The text's paragraphs, whatever its line breaks, without the space at their ends: a piece of a word or of a line
    /// is not a repeat, and neither is a line at another indent.
    private static func paragraphs(_ text: String) -> [String] {
        text.split(omittingEmptySubsequences: false, whereSeparator: \.isNewline)
            .split { $0.allSatisfy(\.isWhitespace) }
            .map { lines in
                var paragraph = lines.joined(separator: "\n")[...]
                while paragraph.last?.isWhitespace == true { paragraph.removeLast() }
                return String(paragraph)
            }
    }

    /// Does what `item` says to the message as it is now, not as it was when the menu opened.
    /// False, and nothing called, when the item is not in the current list or the message is gone.
    static func perform(
        _ item: ChatMessageMenuItem,
        messageID: Int64,
        messages: [ChatFeed.Message],
        rowActions: ChatRowActions,
        isTurnRunning: Bool,
        ask: (String) -> Void
    ) -> Bool {
        guard let message = messages.first(where: { $0.id == messageID }),
              items(message: message, rowActions: rowActions, siblings: message.siblings, isTurnRunning: isTurnRunning)
              .contains(item) else { return false }
        switch item {
        case .copy: rowActions.copy(copyText(message))
        case .ask: ask(message.text)
        case .edit: rowActions.edit(message)
        case .regenerate: rowActions.regenerate(message.id)
        case .previousVersion(let id), .nextVersion(let id): rowActions.selectBranch(id)
        }
        return true
    }
}
