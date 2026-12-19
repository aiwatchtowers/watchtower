import Foundation
import XCTest
@testable import WatchtowerCore

/// `dbkey.json` (spec §5.1): the same accept and reject table as Go's
/// `TestReadSidecar_RoundTripAndRejects` (`internal/dbkey/dbkey_test.go`),
/// plus the `restored_at` timestamp cases checked against Go's
/// `time.Parse(time.RFC3339, …)`.
final class DatabaseKeySidecarTests: XCTestCase {
    private static let keyID = "0123456789abcdef0123456789abcdef"

    private var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("wt-dbkey-sidecar-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: dir)
    }

    private func write(_ body: String) throws {
        try Data(body.utf8).write(to: dir.appendingPathComponent("dbkey.json"))
    }

    private func body(kind: String = "mac", keyID: String = keyID, extra: String = "") -> String {
        #"{"format":1,"key_id":"\#(keyID)","kind":"\#(kind)","created_at":"2026-12-12T10:15:00Z"\#(extra)}"#
    }

    private func assertCorrupt(_ body: String, file: StaticString = #filePath, line: UInt = #line) throws {
        try write(body)
        XCTAssertThrowsError(try DatabaseKeySidecar.read(directory: dir), "accepted \(body)",
                             file: file, line: line) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .sidecarCorrupt, file: file, line: line)
        }
    }

    // MARK: - Go's table

    func testMissingFileIsNil() throws {
        XCTAssertNil(try DatabaseKeySidecar.read(directory: dir))
    }

    func testRoundTripMac() throws {
        let sidecar = DatabaseKeySidecar(format: 1, keyID: Self.keyID, kind: .mac,
                                         createdAt: "2026-12-12T10:15:00Z", restoredAt: nil)
        try JSONEncoder().encode(sidecar).write(to: dir.appendingPathComponent("dbkey.json"))
        XCTAssertEqual(try DatabaseKeySidecar.read(directory: dir), sidecar)
    }

    func testRoundTripDevWithRestoredAt() throws {
        let sidecar = DatabaseKeySidecar(format: 1, keyID: Self.keyID, kind: .dev,
                                         createdAt: "2026-12-12T10:15:00Z", restoredAt: "2026-12-13T08:00:00Z")
        try JSONEncoder().encode(sidecar).write(to: dir.appendingPathComponent("dbkey.json"))
        XCTAssertEqual(try DatabaseKeySidecar.read(directory: dir), sidecar)
    }

    func testRejectsBadJSON() throws {
        try assertCorrupt(#"{"format":1,"#)
    }

    func testRejectsFormat2() throws {
        try assertCorrupt(body().replacingOccurrences(of: #""format":1"#, with: #""format":2"#))
    }

    func testRejectsShortKeyID() throws {
        try assertCorrupt(body(keyID: "0123abcd"))
    }

    func testRejectsUppercaseKeyID() throws {
        try assertCorrupt(body(keyID: "0123456789ABCDEF0123456789ABCDEF"))
    }

    func testRejectsUnknownKind() throws {
        try assertCorrupt(body(kind: "x"))
    }

    func testRejectsMalformedRestoredAt() throws {
        try assertCorrupt(body(extra: #","restored_at":"yesterday""#))
    }

    // MARK: - Go's zero values: a missing or null field is Go's zero value

    func testRejectsMissingFormatKeyIDOrKind() throws {
        try assertCorrupt(#"{"key_id":"\#(Self.keyID)","kind":"mac","created_at":"x"}"#)
        try assertCorrupt(#"{"format":1,"kind":"mac","created_at":"x"}"#)
        try assertCorrupt(#"{"format":1,"key_id":"\#(Self.keyID)","created_at":"x"}"#)
        try assertCorrupt(#"{"format":null,"key_id":"\#(Self.keyID)","kind":"mac"}"#)
        try assertCorrupt("null")
        try assertCorrupt("[]")
        try assertCorrupt(#"{"format":"1","key_id":"\#(Self.keyID)","kind":"mac"}"#)
    }

    /// Go never validates `created_at` and reads a missing one as "".
    func testAcceptsMissingCreatedAtAsEmpty() throws {
        try write(#"{"format":1,"key_id":"\#(Self.keyID)","kind":"dev"}"#)
        let sidecar = try XCTUnwrap(try DatabaseKeySidecar.read(directory: dir))
        XCTAssertEqual(sidecar.createdAt, "")
        XCTAssertEqual(sidecar.kind, .dev)
    }

    /// Go's `omitempty` field: an empty or null `restored_at` is "not restored".
    func testEmptyOrNullRestoredAtIsNil() throws {
        try write(body(extra: #","restored_at":"""#))
        XCTAssertNil(try XCTUnwrap(try DatabaseKeySidecar.read(directory: dir)).restoredAt)
        try write(body(extra: #","restored_at":null"#))
        XCTAssertNil(try XCTUnwrap(try DatabaseKeySidecar.read(directory: dir)).restoredAt)
    }

    func testIgnoresUnknownFields() throws {
        try write(body(extra: #","note":"from a newer build""#))
        XCTAssertEqual(try DatabaseKeySidecar.read(directory: dir)?.keyID, Self.keyID)
    }

    func testEncodingOmitsNilRestoredAt() throws {
        let sidecar = DatabaseKeySidecar(format: 1, keyID: Self.keyID, kind: .mac,
                                         createdAt: "2026-12-12T10:15:00Z", restoredAt: nil)
        let object = try JSONSerialization.jsonObject(with: JSONEncoder().encode(sidecar)) as? [String: Any]
        XCTAssertEqual(Set(object?.keys ?? [:].keys), ["format", "key_id", "kind", "created_at"])
    }

    /// An unreadable dbkey.json is not "missing": it never reads as nil.
    func testUnreadableFileThrowsNotNil() throws {
        try FileManager.default.createDirectory(at: dir.appendingPathComponent("dbkey.json"),
                                                withIntermediateDirectories: false)
        XCTAssertThrowsError(try DatabaseKeySidecar.read(directory: dir)) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .sidecarCorrupt)
        }
    }

    // MARK: - restored_at: Go's time.Parse(time.RFC3339, …), probed on go1.27

    func testRestoredAtAcceptsWhatGoAccepts() {
        let accepted = [
            "2026-12-13T08:00:00Z", "2026-12-13T08:00:00.123Z", "2026-12-13T08:00:00,123Z",
            "2026-12-13T08:00:00+02:00", "2026-12-13T08:00:00-05:30", "2026-12-13T08:00:00-00:00",
            "2024-02-29T08:00:00Z", "0000-01-01T00:00:00Z", "9999-12-31T23:59:59Z",
            "2026-12-13T08:00:00+24:00", "2026-12-13T08:00:00+23:60",
            "2026-12-13T08:00:00.12345678901234567890Z"
        ]
        for value in accepted {
            XCTAssertTrue(DatabaseKeySidecar.isRFC3339(value), value)
        }
    }

    func testRestoredAtRejectsWhatGoRejects() {
        let rejected = [
            "", "yesterday", "2026-12-13", "2026-12-13T08:00:00", "2026-12-13t08:00:00Z",
            "2026-12-13T08:00:00z", "2026-12-13 08:00:00Z", " 2026-12-13T08:00:00Z", "+2026-12-13T08:00:00Z",
            "26-12-13T08:00:00Z", "2026-1-13T08:00:00Z", "2026-02-30T08:00:00Z", "2025-02-29T08:00:00Z",
            "2026-13-01T08:00:00Z", "2026-00-13T08:00:00Z", "2026-12-00T08:00:00Z", "2026-12-13T24:00:00Z",
            "2026-12-13T23:60:00Z", "2026-12-13T23:59:60Z", "2026-12-13T08:00:00+25:00",
            "2026-12-13T08:00:00+99:99", "2026-12-13T08:00:00+00:61", "2026-12-13T08:00:00+0200",
            "2026-12-13T08:00:00.Z", "2026-12-13T08:00:00.1", "2026-12-13T08:00:00.1x",
            "２０２６-12-13T08:00:00Z"
        ]
        for value in rejected {
            XCTAssertFalse(DatabaseKeySidecar.isRFC3339(value), value)
        }
    }
}
