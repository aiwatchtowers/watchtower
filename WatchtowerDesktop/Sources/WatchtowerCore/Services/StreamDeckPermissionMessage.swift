import Foundation

/// One **Allow** or **Deny** of an agent's permission request pressed on the
/// Stream Deck, as the plugin sends it: version 3 of the message (spec
/// 2026-12-26 Stream Deck permissions §3). The tool name and the summary are
/// signed but never sent, so none of the request's text goes on the bus and a
/// press counts only for the text the deck read. `permission_examples` in
/// `streamdeck/testdata/answer-mac.json` holds signed examples both sides test.
package struct StreamDeckPermissionMessage: Codable, Equatable, Sendable {
    package enum Behavior: String, Codable, Sendable {
        case allow, deny
    }

    package let v: Int
    /// The key id, not the key.
    package let key: String
    /// The id in `permission_requests`.
    package let request: Int64
    /// The id in `terminal_sessions`.
    package let session: Int64
    package let behavior: Behavior
    package let nonce: String
    /// Unix seconds.
    package let at: Int64
    /// Lowercase hex HMAC-SHA256.
    package let mac: String

    package init(
        v: Int, key: String, request: Int64, session: Int64, behavior: Behavior, nonce: String, at: Int64, mac: String
    ) {
        self.v = v
        self.key = key
        self.request = request
        self.session = session
        self.behavior = behavior
        self.nonce = nonce
        self.at = at
        self.mac = mac
    }

    /// The message in a notification's object; nil when it is too big, not this
    /// shape or neither `allow` nor `deny`. It checks neither the version nor
    /// the MAC: read a press through `StreamDeckPress.parse`.
    package static func parse(_ raw: String) -> Self? { StreamDeckWire.decode(raw) }

    /// Whether `mac` signs this message together with the tool name and the
    /// summary as the database holds them, untrimmed. `key` is the 32 decoded
    /// bytes. The comparison takes constant time.
    package func hasValidMAC(key: Data, toolName: String, summary: String) -> Bool {
        StreamDeckWire.isValid(
            mac: mac,
            fields: [
                "watchtower-deck-permission", String(v), self.key, String(request), String(session),
                toolName, summary, behavior.rawValue, nonce, String(at)
            ],
            key: key)
    }
}
