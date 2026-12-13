import Foundation
import XCTest
@testable import WatchtowerCore

/// The key screen's titles match the CLI's sentences
/// (`cmd/testdata/dbkey/key_error_sentences.json`, pinned by the Go side), so the
/// app and `watchtower` say the same thing. `.locked`'s §8.1 title is
/// deliberately shorter than the CLI's sentence and is not compared.
final class DatabaseKeyCopySentenceTests: XCTestCase {
    private func sentences() throws -> [String: String] {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // Tests/Core
            .deletingLastPathComponent()             // Tests
            .deletingLastPathComponent()             // WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("cmd/testdata/dbkey/key_error_sentences.json")
        return try JSONDecoder().decode([String: String].self, from: Data(contentsOf: url))
    }

    /// The text up to and including the first ". ", or the whole sentence.
    private func firstSentence(_ text: String) -> String {
        guard let end = text.range(of: ". ") else { return text }
        return String(text[..<end.lowerBound]) + "."
    }

    func testNotThisBuildIsTheNoEntitlementSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrNoEntitlement"])
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .notThisBuild).title, cli)
    }

    func testKeyLostTitleIsTheKeyMissingFirstSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrKeyMissing"])
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keyMissing).title, firstSentence(cli))
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .wrongKey).title, firstSentence(cli))
    }

    func testKeychainTitleIsTheKeychainFirstSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrKeychain"])
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keychain(status: -25293)).title, firstSentence(cli))
    }
}
