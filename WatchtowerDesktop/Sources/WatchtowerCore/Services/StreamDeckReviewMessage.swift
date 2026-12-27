import Foundation

/// One approval of a document review pressed on the Stream Deck, as the plugin
/// sends it: version 2 of the message (spec 2026-12-25 Stream Deck reviews §3).
/// The document type and the title are signed but never sent, so no ask text
/// goes on the bus and a press counts only for the review the deck showed.
/// `review_examples` in `streamdeck/testdata/answer-mac.json` holds signed
/// examples both sides test.
package struct StreamDeckReviewMessage: Codable, Equatable, Sendable {
    package let v: Int
    /// The key id, not the key.
    package let key: String
    package let ask: Int64
    package let project: Int64
    package let verdict: String
    package let nonce: String
    /// Unix seconds.
    package let at: Int64
    /// Lowercase hex HMAC-SHA256.
    package let mac: String

    /// The message in a notification's object; nil when it is too big or not
    /// this shape. It checks neither the version, the verdict nor the MAC: read
    /// a press through `StreamDeckPress.parse`.
    package static func parse(_ raw: String) -> Self? { StreamDeckWire.decode(raw) }

    /// Whether `mac` signs this message together with the document type and the
    /// title as the database holds them, untrimmed. `key` is the 32 decoded
    /// bytes. The comparison takes constant time.
    package func hasValidMAC(key: Data, docType: String, title: String) -> Bool {
        StreamDeckWire.isValid(
            mac: mac,
            fields: [
                "watchtower-deck-review", String(v), self.key, String(ask), String(project),
                docType, title, verdict, nonce, String(at)
            ],
            key: key)
    }
}

/// A press on the Stream Deck, of any version.
package enum StreamDeckPress: Equatable, Sendable {
    case answer(StreamDeckMessage)
    case review(StreamDeckReviewMessage)
    case permission(StreamDeckPermissionMessage)
    case automation(StreamDeckAutomationMessage)

    private struct Version: Decodable {
        let v: Int
    }

    /// Reads the version first, then that version's message; nil for an
    /// unknown version, another verdict than `approved`, and a message that is
    /// too big or not its version's shape. It does not check the MAC.
    package static func parse(_ raw: String) -> Self? {
        switch (StreamDeckWire.decode(raw) as Version?)?.v {
        case 1:
            return StreamDeckMessage.parse(raw).map(Self.answer)
        case 2:
            guard let message = StreamDeckReviewMessage.parse(raw), message.verdict == "approved" else { return nil }
            return .review(message)
        case 3:
            return StreamDeckPermissionMessage.parse(raw).map(Self.permission)
        case 4:
            return StreamDeckAutomationMessage.parse(raw).map(Self.automation)
        default:
            return nil
        }
    }
}
