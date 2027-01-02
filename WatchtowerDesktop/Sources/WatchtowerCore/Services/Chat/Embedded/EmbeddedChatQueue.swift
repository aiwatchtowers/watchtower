import Foundation
import WatchtowerChatText

/// A composer message sent while another turn runs: it waits in the engine and goes as its own turn. Not the queued
/// turn of `EmbeddedStreamGate`, which waits for a free slot.
package struct EmbeddedWaitingMessage: Identifiable, Equatable {
    package static let filesPreview = "Attached files"

    package let id: UUID
    /// What the owner typed, quotes left out.
    package let typed: String
    /// What the turn sends: the quotes ahead of the typed words.
    package let text: String
    package let quotes: [ChatQuoteDraft]
    /// Its files, set aside in the tray (`EmbeddedAttachmentTray.setAside`) until its turn starts.
    package let attachmentIDs: [Int64]
    /// `ChatTurnInput.ownerMessage`, taken at the press; 0 for words on their way back to the field.
    package let number: Int

    package init(
        id: UUID = UUID(), typed: String, text: String, quotes: [ChatQuoteDraft] = [], attachmentIDs: [Int64] = [], number: Int = 0
    ) {
        self.id = id
        self.typed = typed
        self.text = text
        self.quotes = quotes
        self.attachmentIDs = attachmentIDs
        self.number = number
    }

    /// The line the chat shows for it while it waits.
    package var preview: String {
        if !typed.isEmpty { return typed }
        return quotes.first?.quote ?? Self.filesPreview
    }
}
