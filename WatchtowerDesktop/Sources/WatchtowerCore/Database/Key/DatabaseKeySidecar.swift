import Foundation

/// `<workspace>/dbkey.json`: which key opens the workspace's databases
/// (spec §5.1). It holds no secret. Go writes it; Swift only reads it, with
/// the rules of Go's `dbkey.ReadSidecar`.
package struct DatabaseKeySidecar: Codable, Equatable {
    package enum Kind: String, Codable {
        /// A key wrapped by a Secure Enclave key in the Keychain.
        case mac
        /// A key in `dbkey.dev`, for builds without the entitlement.
        case dev
    }

    /// The only `dbkey.json` format this build reads (Go's `SidecarFormat`).
    package static let currentFormat = 1
    package static let fileName = "dbkey.json"

    package var format: Int
    package var keyID: String
    package var kind: Kind
    /// RFC 3339 UTC. Go does not validate it, so neither does Swift.
    package var createdAt: String
    /// RFC 3339, set only when a recovery phrase unlocked the database on
    /// this Mac.
    package var restoredAt: String?

    enum CodingKeys: String, CodingKey {
        case format
        case keyID = "key_id"
        case kind
        case createdAt = "created_at"
        case restoredAt = "restored_at"
    }

    /// Reads `directory/dbkey.json`. A missing file is nil. A file that
    /// cannot be read or trusted throws `.sidecarCorrupt`, never nil.
    package static func read(directory: URL) throws -> Self? {
        let url = directory.appendingPathComponent(Self.fileName)
        let data: Data
        do {
            data = try Data(contentsOf: url)
        } catch let error as CocoaError where error.code == .fileReadNoSuchFile {
            return nil
        } catch {
            throw DatabaseKeyFailure.sidecarCorrupt
        }
        do {
            return try JSONDecoder().decode(Self.self, from: data)
        } catch {
            throw DatabaseKeyFailure.sidecarCorrupt
        }
    }
}

extension DatabaseKeySidecar {
    /// Decodes with Go's semantics: a missing or null field is Go's zero
    /// value, unknown fields are ignored, and the result passes Go's
    /// `parseSidecar` checks or throws `.sidecarCorrupt`.
    package init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        let format = try container.decodeIfPresent(Int.self, forKey: .format) ?? 0
        let keyID = try container.decodeIfPresent(String.self, forKey: .keyID) ?? ""
        let kind = try container.decodeIfPresent(String.self, forKey: .kind) ?? ""
        let createdAt = try container.decodeIfPresent(String.self, forKey: .createdAt) ?? ""
        let restoredAt = try container.decodeIfPresent(String.self, forKey: .restoredAt) ?? ""

        guard format == Self.currentFormat,
              Self.isValidKeyID(keyID),
              let parsedKind = Kind(rawValue: kind),
              restoredAt.isEmpty || Self.isRFC3339(restoredAt)
        else { throw DatabaseKeyFailure.sidecarCorrupt }

        self.init(format: format, keyID: keyID, kind: parsedKind, createdAt: createdAt,
                  restoredAt: restoredAt.isEmpty ? nil : restoredAt)
    }

    package func encode(to encoder: Encoder) throws {
        var container = encoder.container(keyedBy: CodingKeys.self)
        try container.encode(format, forKey: .format)
        try container.encode(keyID, forKey: .keyID)
        try container.encode(kind, forKey: .kind)
        try container.encode(createdAt, forKey: .createdAt)
        try container.encodeIfPresent(restoredAt, forKey: .restoredAt)
    }

    /// Go's `validKeyID`: 32 lowercase hex characters.
    static func isValidKeyID(_ id: String) -> Bool {
        let bytes = Array(id.utf8)
        return bytes.count == 32 && bytes.allSatisfy { (0x30...0x39).contains($0) || (0x61...0x66).contains($0) }
    }

    /// What Go's `time.Parse(time.RFC3339, …)` accepts:
    /// `YYYY-MM-DDThh:mm:ss[(.|,)digits](Z|±hh:mm)`, a real calendar date,
    /// hour 0–23, minute and second 0–59, offset hour 0–24 and minute 0–60.
    static func isRFC3339(_ value: String) -> Bool {
        let s = Array(value.utf8)
        func number(_ at: Int, _ width: Int) -> Int? {
            guard at + width <= s.count else { return nil }
            var result = 0
            for byte in s[at..<at + width] {
                guard (0x30...0x39).contains(byte) else { return nil }
                result = result * 10 + Int(byte - 0x30)
            }
            return result
        }
        guard s.count >= 20,
              let year = number(0, 4), s[4] == UInt8(ascii: "-"),
              let month = number(5, 2), s[7] == UInt8(ascii: "-"),
              let day = number(8, 2), s[10] == UInt8(ascii: "T"),
              let hour = number(11, 2), s[13] == UInt8(ascii: ":"),
              let minute = number(14, 2), s[16] == UInt8(ascii: ":"),
              let second = number(17, 2),
              (1...12).contains(month), hour < 24, minute < 60, second < 60
        else { return false }
        let leap = year.isMultiple(of: 4) && (!year.isMultiple(of: 100) || year.isMultiple(of: 400))
        let days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1]
        guard (1...days).contains(day) else { return false }

        var index = 19
        if s[index] == UInt8(ascii: ".") || s[index] == UInt8(ascii: ",") {
            index += 1
            let start = index
            while index < s.count, (0x30...0x39).contains(s[index]) { index += 1 }
            guard index > start else { return false }
        }
        guard index < s.count else { return false }
        if s[index] == UInt8(ascii: "Z") { return index + 1 == s.count }
        guard s[index] == UInt8(ascii: "+") || s[index] == UInt8(ascii: "-"),
              index + 6 == s.count,
              let offsetHour = number(index + 1, 2), s[index + 3] == UInt8(ascii: ":"),
              let offsetMinute = number(index + 4, 2)
        else { return false }
        return offsetHour <= 24 && offsetMinute <= 60
    }
}
