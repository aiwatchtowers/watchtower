import CryptoKit
import Foundation

/// One answer pressed on the Stream Deck, as the plugin sends it (spec
/// 2026-12-25 Stream Deck answers §4). The question's id and the option's
/// label are signed but never sent, so no ask text goes on the bus and an
/// answer cannot land on another option than the one the deck showed.
/// `streamdeck/testdata/answer-mac.json` holds signed examples both sides test.
package struct StreamDeckMessage: Codable, Equatable, Sendable {
    package let v: Int
    /// The key id, not the key.
    package let key: String
    package let ask: Int64
    package let project: Int64
    /// Zero-based index in the stored order of the ask's one question.
    package let option: Int
    package let nonce: String
    /// Unix seconds.
    package let at: Int64
    /// Lowercase hex HMAC-SHA256.
    package let mac: String

    /// The most a message may weigh, in UTF-8 bytes.
    package static let maxBytes = 4096

    /// The message in a notification's object; nil when it is too big or not
    /// this shape. It checks neither the version nor the MAC.
    package static func parse(_ raw: String) -> Self? { StreamDeckWire.decode(raw) }

    /// Whether `mac` signs this message together with the question id and the
    /// option label read from the database. `key` is the 32 decoded bytes. The
    /// comparison takes constant time.
    package func hasValidMAC(key: Data, questionID: String, label: String) -> Bool {
        StreamDeckWire.isValid(
            mac: mac,
            fields: [
                "watchtower-deck-answer", String(v), self.key, String(ask), String(project),
                questionID, String(option), label, nonce, String(at)
            ],
            key: key)
    }
}

/// What every version of the Stream Deck message shares: the size limit, the
/// field encoding under the MAC and the MAC's own text form.
enum StreamDeckWire {
    /// The JSON as `T`; nil when it is too big or not that shape.
    static func decode<T: Decodable>(_ raw: String) -> T? {
        guard raw.utf8.count <= StreamDeckMessage.maxBytes else { return nil }
        return try? JSONDecoder().decode(T.self, from: Data(raw.utf8))
    }

    /// Whether `mac` signs `fields` with `key`, in constant time. The first
    /// field names the kind of message, so a MAC never fits another kind.
    static func isValid(mac: String, fields: [String], key: Data) -> Bool {
        guard let code = decodeMAC(mac) else { return false }
        return HMAC<SHA256>.isValidAuthenticationCode(
            code, authenticating: signedBytes(fields), using: SymmetricKey(data: key))
    }

    /// Each field as `<UTF-8 byte length>:<bytes>`, so no two field lists give
    /// the same bytes.
    private static func signedBytes(_ fields: [String]) -> Data {
        var bytes = Data()
        for field in fields {
            bytes.append(contentsOf: "\(field.utf8.count):".utf8)
            bytes.append(contentsOf: field.utf8)
        }
        return bytes
    }

    /// Exactly 64 lowercase hex digits, or nil.
    private static func decodeMAC(_ hex: String) -> Data? {
        let digits = hex.utf8.compactMap { byte -> UInt8? in
            switch byte {
            case UInt8(ascii: "0")...UInt8(ascii: "9"): byte - UInt8(ascii: "0")
            case UInt8(ascii: "a")...UInt8(ascii: "f"): byte - UInt8(ascii: "a") + 10
            default: nil
            }
        }
        guard digits.count == 2 * SHA256.byteCount, hex.utf8.count == digits.count else { return nil }
        return Data(stride(from: 0, to: digits.count, by: 2).map { digits[$0] << 4 | digits[$0 + 1] })
    }
}
