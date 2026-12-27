import ChatWire
import SwiftUI

/// One piece of a reply as the feed draws it: its words sit in a bubble (`ChatUIStyle.replyBubble`), its cards, steps
/// and notes stand on the page.
struct ChatReplyPiece: Identifiable {
    enum Kind { case bubble, page }

    /// The part's own identity (`ChatMessageRow.partIDs`): a card keeps its view when an earlier one folds away.
    let id: String
    let kind: Kind
    let part: ChatPart
    /// The part's own view, made once with what it says of itself (`ChatPartRegistry.resolve`).
    let view: AnyView
    /// This build cannot read the part: `view` is its fallback card.
    let isFallback: Bool
}

enum ChatReplyPieces {
    /// One piece per part, in the parts' order. A kind this build does not know stands on the page, and so does a
    /// part that draws its fallback, which is a card. Pure.
    static func split(_ parts: [ChatPart], context: ChatPartContext) -> [ChatReplyPiece] {
        zip(ChatMessageRow.partIDs(parts), parts).map { id, part in
            let (type, view) = ChatPartRegistry.resolve(part, context: context)
            let isFallback = type == FallbackPartView.self
            let isWords = [ChatPartKind.text, ChatPartKind.error].contains(part.kind)
            return ChatReplyPiece(id: id, kind: isWords && !isFallback ? .bubble : .page, part: part, view: view,
                                  isFallback: isFallback)
        }
    }
}
