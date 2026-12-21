import Foundation

/// What `<workspace>/dbkey.recovery` holds, for the key screen to pick its
/// variant (spec §5.8, §8). Go's `dbkey.Status.Recovery` words.
package enum RecoveryFileState: Equatable, Sendable {
    /// No recovery file.
    case absent
    /// A file whose header passes every rule and matches the sidecar's key
    /// id; `createdAt` is its RFC 3339 `created_at`.
    case ready(createdAt: String)
    /// A file that breaks a header rule.
    case corrupt
    /// A file that exists but cannot be read (permissions, an I/O error):
    /// not "damaged" (spec §8.1 Stage 3 additions, O16 m10). The key screen
    /// shows it as the damaged variant.
    case unreadable
    /// A well-formed file made for another key id.
    case otherKey
}

/// Reads `dbkey.recovery`'s header with the rules of Go's `dbkey.ReadRecovery`
/// (`internal/dbkey/recovery.go`; `internal/dbkey/testdata/recovery_fixture.json`
/// pins them), then checks its key id against the sidecar's. It never derives
/// or decrypts: only Go reads the secret (spec §5.8, Decision 11).
package enum DatabaseRecoveryFile {
    package static let fileName = "dbkey.recovery"

    /// The header Go writes (`RecoveryFormat`, `RecoveryKDF`, …).
    private static let format = 1
    private static let kdf = "pbkdf2-sha256"
    private static let aead = "aes-256-gcm"
    private static let iterations = 600_000...5_000_000
    private static let saltLength = 32
    private static let nonceLength = 12
    /// The sealed 32-byte DB key and its 16-byte tag.
    private static let ciphertextLength = 48

    /// The state of `directory/dbkey.recovery`. `sidecarKeyID` is the
    /// sidecar's key id; with none (no `dbkey.json`) the id is not compared,
    /// as Go's `Status` does. A file that exists but cannot be read is
    /// `.unreadable`, never `.absent` or `.corrupt`.
    package static func inspect(directory: URL, sidecarKeyID: String?) -> RecoveryFileState {
        let url = directory.appendingPathComponent(fileName)
        let data: Data
        do {
            data = try Data(contentsOf: url)
        } catch let error as CocoaError where error.code == .fileReadNoSuchFile {
            return .absent
        } catch {
            return .unreadable
        }
        guard let header = try? JSONDecoder().decode(Header.self, from: data), header.isValid else {
            return .corrupt
        }
        if let sidecarKeyID, !sidecarKeyID.isEmpty, header.keyID != sidecarKeyID {
            return .otherKey
        }
        return .ready(createdAt: header.createdAt)
    }

    /// The file's fields, decoded with Go's semantics: a missing or null
    /// field is its zero value, unknown fields are ignored, a wrong type
    /// fails.
    private struct Header: Decodable {
        let format: Int
        let keyID: String
        let kdf: String
        let iterations: Int
        let salt: String
        let aead: String
        let nonce: String
        let ciphertext: String
        let createdAt: String

        enum CodingKeys: String, CodingKey {
            case format
            case keyID = "key_id"
            case kdf, iterations, salt, aead, nonce, ciphertext
            case createdAt = "created_at"
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            format = try c.decodeIfPresent(Int.self, forKey: .format) ?? 0
            keyID = try c.decodeIfPresent(String.self, forKey: .keyID) ?? ""
            kdf = try c.decodeIfPresent(String.self, forKey: .kdf) ?? ""
            iterations = try c.decodeIfPresent(Int.self, forKey: .iterations) ?? 0
            salt = try c.decodeIfPresent(String.self, forKey: .salt) ?? ""
            aead = try c.decodeIfPresent(String.self, forKey: .aead) ?? ""
            nonce = try c.decodeIfPresent(String.self, forKey: .nonce) ?? ""
            ciphertext = try c.decodeIfPresent(String.self, forKey: .ciphertext) ?? ""
            createdAt = try c.decodeIfPresent(String.self, forKey: .createdAt) ?? ""
        }

        /// Go's `parseRecovery` checks, in its order.
        var isValid: Bool {
            format == DatabaseRecoveryFile.format
                && DatabaseKeySidecar.isValidKeyID(keyID)
                && kdf == DatabaseRecoveryFile.kdf
                && aead == DatabaseRecoveryFile.aead
                && DatabaseRecoveryFile.iterations.contains(iterations)
                && DatabaseKeySidecar.isRFC3339(createdAt)
                && DatabaseRecoveryFile.decodedLength(salt) == DatabaseRecoveryFile.saltLength
                && DatabaseRecoveryFile.decodedLength(nonce) == DatabaseRecoveryFile.nonceLength
                && DatabaseRecoveryFile.decodedLength(ciphertext) == DatabaseRecoveryFile.ciphertextLength
        }
    }

    /// The byte length of strict standard base64 (Go's
    /// `base64.StdEncoding.Strict()`: padded, no whitespace, zero pad bits),
    /// or nil. Strict means the canonical encoding, so the decoded bytes must
    /// encode back to the same text.
    private static func decodedLength(_ text: String) -> Int? {
        guard let data = Data(base64Encoded: text), data.base64EncodedString() == text else { return nil }
        return data.count
    }
}

/// The recovery phrase's text rules (spec §5.8): 24 characters of the RFC 4648
/// base32 alphabet, shown as six groups of four joined by `-`. Go's
/// `dbkey.NormalizePhrase` is the reference; the shared fixture pins both.
package enum RecoveryPhrase {
    /// A normalized phrase's length.
    package static let length = 24
    /// Characters per shown group.
    package static let groupLength = 4

    /// Drops spaces, tabs and dashes and uppercases ASCII letters; the 24
    /// characters of `A–Z` and `2–7` that must remain, or nil for anything
    /// else (a newline, another character, another length).
    package static func normalize(_ text: String) -> String? {
        var out: [UInt8] = []
        out.reserveCapacity(length)
        for byte in text.utf8 {
            switch byte {
            case UInt8(ascii: " "), UInt8(ascii: "\t"), UInt8(ascii: "-"):
                continue
            case UInt8(ascii: "a")...UInt8(ascii: "z"):
                out.append(byte - 0x20)
            case UInt8(ascii: "A")...UInt8(ascii: "Z"), UInt8(ascii: "2")...UInt8(ascii: "7"):
                out.append(byte)
            default:
                return nil
            }
            if out.count > length { return nil }
        }
        return out.count == length ? String(bytes: out, encoding: .ascii) : nil
    }

    /// `text` as the field shows it while it is typed: spaces, tabs and
    /// dashes dropped, ASCII letters uppercased, then a dash after every four
    /// characters. A normalized phrase becomes its six groups of four. Other
    /// characters stay visible, so a typo is seen rather than dropped.
    package static func grouped(_ text: String) -> String {
        var groups: [String] = []
        var current = ""
        for character in text {
            if character == " " || character == "\t" || character == "-" { continue }
            current.append(character.isASCII ? Character(character.uppercased()) : character)
            if current.count == groupLength {
                groups.append(current)
                current = ""
            }
        }
        if !current.isEmpty { groups.append(current) }
        return groups.joined(separator: "-")
    }

    // MARK: - The caret across a regroup

    /// How many characters other than space, tab and dash come before the
    /// UTF-16 `offset` in `text`: the caret's place that survives `grouped`.
    package static func significantCount(in text: String, before offset: Int) -> Int {
        text.utf16.prefix(max(0, offset)).filter { !isSeparator($0) }.count
    }

    /// The UTF-16 offset just after the `count`-th character other than a
    /// separator in `text` (0 for 0; the end when there are fewer).
    package static func offset(in text: String, afterSignificant count: Int) -> Int {
        guard count > 0 else { return 0 }
        var seen = 0
        for (index, unit) in text.utf16.enumerated() where !isSeparator(unit) {
            seen += 1
            if seen == count { return index + 1 }
        }
        return text.utf16.count
    }

    private static func isSeparator(_ unit: UTF16.CodeUnit) -> Bool {
        unit == UInt16(UInt8(ascii: " ")) || unit == UInt16(UInt8(ascii: "\t")) || unit == UInt16(UInt8(ascii: "-"))
    }
}
