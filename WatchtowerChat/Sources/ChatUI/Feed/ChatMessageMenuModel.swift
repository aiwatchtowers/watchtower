import ChatWire
import Foundation
import Observation

/// Which piece of which message is lifted under the open menu. The menu's text and items are not kept: they are read from
/// the feed's current messages on each draw. Kept in memory only, so a new screen opens without a menu.
@MainActor
@Observable
final class ChatMessageMenuModel {
    struct Lifted: Equatable {
        let messageID: Int64
        let pieceID: String
        /// The text of a card's title or of the "Worked" line, drawn in place of the piece; nil lifts the piece itself.
        let title: String?
        let frame: CGRect
    }

    private(set) var lifted: Lifted?
    /// The reply that "Ask about this" quotes from, while its sheet is open: the text of then, so the sheet outlives the
    /// menu and the message.
    var passage: String?
    @ObservationIgnored private var size: CGSize?

    /// Opens the menu; ignored while one is open.
    func press(_ lifted: Lifted) {
        guard self.lifted == nil else { return }
        self.lifted = lifted
    }

    func close() {
        lifted = nil
    }

    /// Closes the menu of a message that is gone (its chat was deleted, another version is shown).
    func messagesChanged(_ messages: [ChatFeed.Message]) {
        guard let lifted, !messages.contains(where: { $0.id == lifted.messageID }) else { return }
        close()
    }

    /// Closes the menu when the chat's size changes: the lifted frame is no longer the bubble's. The first size is none.
    func sizeChanged(_ size: CGSize) {
        defer { self.size = size }
        guard let known = self.size, known != size else { return }
        close()
    }
}
