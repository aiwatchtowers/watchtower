import Foundation
import XCTest
@testable import WatchtowerCore

/// The Go↔Swift recovery file contract (spec §5.8, §10): Go wrote
/// `internal/dbkey/testdata/recovery_fixture.json`; Swift reads each case's
/// header with its own rules and must reach Go's `want`, and normalizes each
/// phrase to Go's result. Generated test material; nothing is decrypted.
final class DatabaseRecoveryFixtureTests: XCTestCase {
    private struct Fixture: Decodable {
        let phrase: String
        let sidecar: DatabaseKeySidecar
        let file: String
        let cases: [Case]
        let phrases: [PhraseCase]
    }

    private struct Case: Decodable {
        let name: String
        let file: String
        let sidecarKeyID: String
        /// ready, corrupt or other_key.
        let want: String

        enum CodingKeys: String, CodingKey {
            case name, file
            case sidecarKeyID = "sidecar_key_id"
            case want
        }
    }

    private struct PhraseCase: Decodable {
        let input: String
        /// "" means not a phrase.
        let normalized: String
    }

    private var dirs: [URL] = []

    override func tearDownWithError() throws {
        for dir in dirs { try? FileManager.default.removeItem(at: dir) }
        dirs = []
        try super.tearDownWithError()
    }

    private func loadFixture() throws -> Fixture {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // Tests/Core
            .deletingLastPathComponent()             // Tests
            .deletingLastPathComponent()             // WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("internal/dbkey/testdata/recovery_fixture.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    private func workspace(recoveryFile: String?) throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("recovery-fx-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        dirs.append(dir)
        if let recoveryFile {
            try Data(recoveryFile.utf8).write(to: dir.appendingPathComponent(DatabaseRecoveryFile.fileName))
        }
        return dir
    }

    private static func word(_ state: RecoveryFileState) -> String {
        switch state {
        case .absent: "absent"
        case .ready: "ready"
        case .corrupt: "corrupt"
        case .unreadable: "unreadable"
        case .otherKey: "other_key"
        }
    }

    func testGoodFileIsReadyWithItsCreatedAt() throws {
        let fx = try loadFixture()
        let dir = try workspace(recoveryFile: fx.file)
        let createdAt = try XCTUnwrap(
            (try JSONSerialization.jsonObject(with: Data(fx.file.utf8)) as? [String: Any])?["created_at"] as? String
        )
        XCTAssertEqual(
            DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: fx.sidecar.keyID),
            .ready(createdAt: createdAt)
        )
        // No sidecar: the key id is not compared (Go's Status).
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: nil), .ready(createdAt: createdAt))
    }

    func testEveryCaseGivesGosWant() throws {
        let fx = try loadFixture()
        XCTAssertGreaterThanOrEqual(fx.cases.count, 3)
        XCTAssertTrue(fx.cases.contains { $0.want == "other_key" })
        XCTAssertTrue(fx.cases.contains { $0.want == "corrupt" })
        for c in fx.cases {
            let dir = try workspace(recoveryFile: c.file)
            let got = DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: c.sidecarKeyID)
            XCTAssertEqual(Self.word(got), c.want, c.name)
        }
    }

    func testNoFileIsAbsent() throws {
        let dir = try workspace(recoveryFile: nil)
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: "f7463f3c8dc2f890d00c83a15dcfed22"), .absent)
    }

    /// Present but unreadable is its own state, never "no file" (Go's
    /// `unreadable`, spec §8.1 Stage 3 additions, O16 m10).
    func testUnreadableFileIsUnreadable() throws {
        let fx = try loadFixture()
        let dir = try workspace(recoveryFile: nil)
        // A directory in the file's place cannot be read as a file.
        try FileManager.default.createDirectory(
            at: dir.appendingPathComponent(DatabaseRecoveryFile.fileName), withIntermediateDirectories: false
        )
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: fx.sidecar.keyID), .unreadable)
    }

    /// Go's strict base64: a non-canonical encoding (non-zero pad bits) or
    /// whitespace is corrupt.
    func testNonCanonicalBase64IsCorrupt() throws {
        let fx = try loadFixture()
        var fields = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(fx.file.utf8)) as? [String: Any])
        let nonce = try XCTUnwrap(fields["nonce"] as? String)   // 12 bytes: 16 characters, no padding
        fields["nonce"] = "\(nonce.prefix(8))\n\(nonce.dropFirst(8))"
        let data = try JSONSerialization.data(withJSONObject: fields)
        let dir = try workspace(recoveryFile: String(bytes: data, encoding: .utf8) ?? "")
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir, sidecarKeyID: fx.sidecar.keyID), .corrupt)

        var padded = fields
        let salt = try XCTUnwrap(fields["salt"] as? String)     // 32 bytes: ends in one "="
        XCTAssertTrue(salt.hasSuffix("="))
        // Flip the last data character's low bits: still decodes leniently,
        // but is not the canonical encoding.
        let chars = Array(salt)
        let last = chars[chars.count - 2]
        let alphabet = Array("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/")
        let index = try XCTUnwrap(alphabet.firstIndex(of: last))
        let flipped = alphabet[(index & ~0b11) | ((index & 0b11) ^ 0b01)]
        padded["salt"] = String(chars.dropLast(2)) + String(flipped) + "="
        let paddedData = try JSONSerialization.data(withJSONObject: padded)
        let dir2 = try workspace(recoveryFile: String(bytes: paddedData, encoding: .utf8) ?? "")
        XCTAssertEqual(DatabaseRecoveryFile.inspect(directory: dir2, sidecarKeyID: fx.sidecar.keyID), .corrupt)
    }

    func testFixturePhrasesNormalizeLikeGo() throws {
        let fx = try loadFixture()
        XCTAssertFalse(fx.phrases.isEmpty)
        for p in fx.phrases {
            XCTAssertEqual(RecoveryPhrase.normalize(p.input), p.normalized.isEmpty ? nil : p.normalized, p.input)
        }
        XCTAssertEqual(RecoveryPhrase.grouped(try XCTUnwrap(RecoveryPhrase.normalize(fx.phrase))), fx.phrase)
    }
}
