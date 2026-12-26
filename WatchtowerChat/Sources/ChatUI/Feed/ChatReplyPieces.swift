import ChatWire

/// One piece of a reply as the feed draws it: its words sit in a bubble (`ChatUIStyle.replyBubble`), its cards, steps
/// and notes stand on the page.
struct ChatReplyPiece: Identifiable {
    enum Kind { case bubble, page }

    /// The part's own identity (`ChatMessageRow.partIDs`): a card keeps its view when an earlier one folds away.
    let id: String
    let kind: Kind
    let part: ChatPart
}

enum ChatReplyPieces {
    /// One piece per part, in the parts' order. A kind this build does not know stands on the page. Pure.
    static func split(_ parts: [ChatPart]) -> [ChatReplyPiece] {
        zip(ChatMessageRow.partIDs(parts), parts).map { id, part in
            ChatReplyPiece(id: id, kind: kind(of: part), part: part)
        }
    }

    private static func kind(of part: ChatPart) -> ChatReplyPiece.Kind {
        switch part.kind {
        case ChatPartKind.text, ChatPartKind.error: .bubble
        default: .page
        }
    }
}
