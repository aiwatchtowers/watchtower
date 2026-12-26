import Foundation
import XCTest
@testable import WatchtowerCore

/// The header decides (spec §5.6): Go's `dbfile.Classify` rule
/// (`internal/dbfile/dbfile_test.go`) on the Swift side.
final class DatabaseFileStateTests: XCTestCase {
    private var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("wt-dbfile-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: dir)
    }

    private func file(_ bytes: [UInt8]) throws -> String {
        let url = dir.appendingPathComponent("watchtower.db")
        try Data(bytes).write(to: url)
        return url.path
    }

    private static let header = Array("SQLite format 3\u{0}".utf8)

    func testMissingFileIsAbsent() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: dir.appendingPathComponent("nope.db").path), .absent)
    }

    func testEmptyFileIsAbsent() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: file([])), .absent)
    }

    func testSQLiteHeaderIsPlaintext() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: file(Self.header + [0x10, 0x00, 0x01])), .plaintext)
    }

    func testExactlyTheHeaderIsPlaintext() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: file(Self.header)), .plaintext)
    }

    func testOtherBytesAreEncrypted() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: file(Array(repeating: 0xA5, count: 4096))), .encrypted)
    }

    func testShortFileIsEncrypted() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: file([0x01])), .encrypted)
        XCTAssertEqual(try DatabaseFileState.classify(path: file(Array(Self.header.prefix(15)))), .encrypted)
    }

    func testHeaderWithoutTheNulIsEncrypted() throws {
        XCTAssertEqual(try DatabaseFileState.classify(path: file(Array("SQLite format 3 more".utf8))), .encrypted)
    }

    /// An unreadable file is an error, never a guess.
    func testUnreadableIsAnError() throws {
        XCTAssertThrowsError(try DatabaseFileState.classify(path: dir.path))
    }
}
