import Foundation

/// Keeps a queued owner message across an app restart: it comes back as an
/// unsent draft in that chat's composer.
@MainActor
package protocol EmbeddedDraftMirror: AnyObject {
    func save(_ text: String, for key: EmbeddedChatKey)
    func clear(for key: EmbeddedChatKey)
    func restore(for key: EmbeddedChatKey) -> String?
    /// The chat's row moved to `newKey` with its conversation: nothing is written under the old one any more.
    func forget(_ key: EmbeddedChatKey, movedTo newKey: EmbeddedChatKey)
    /// The context was deleted, or its chat may not be kept (a recording turned private): clears the texts of all its
    /// conversations, also those no engine holds.
    func clearContext(type: String, id: String)
}

extension EmbeddedDraftMirror {
    package func forget(_ key: EmbeddedChatKey, movedTo newKey: EmbeddedChatKey) { clear(for: key) }
    package func clearContext(type: String, id: String) {}
}

/// How much text one `chat.draft.save` may carry. The hub closes the link on a request over 1 MiB, and the client
/// would then send the same request again for ever.
package enum EmbeddedDraftLimit {
    /// Of the text as JSON (escapes counted); the rest of the 1 MiB is left for the request around it.
    package static let encodedBytes = (1 << 20) - (64 << 10)

    package static func fits(_ text: String) -> Bool { leading([text]).count == 1 }

    /// The leading whole texts that fit together, joined by a newline each.
    package static func leading(_ texts: [String]) -> [String] {
        let encoder = JSONEncoder()
        // The quotes around the whole; a text's own two stand for the escaped newline after it.
        var size = 2
        return Array(texts.prefix { text in
            guard let encoded = try? encoder.encode(text) else { return false }
            size += encoded.count
            return size - 2 <= encodedBytes
        })
    }
}
