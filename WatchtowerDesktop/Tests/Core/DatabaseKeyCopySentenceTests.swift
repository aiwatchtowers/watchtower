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

    func testKeyFileExposedIsTheWholeSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrKeyFileExposed"])
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keyFileExposed).title, cli)
    }

    func testKeyLostTitleIsTheKeyMissingFirstSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrKeyMissing"])
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keyMissing).title, firstSentence(cli))
        // A wrong key keeps the screen's title; its body carries the
        // wrong-key sentence (testWrongKeyBodyFollowsTheWrongKeySentence).
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .wrongKey).title, firstSentence(cli))
    }

    /// The wrong-key body says what the CLI's sentence says after its first
    /// sentence: no phrase helps; Start fresh or Report a Problem.
    func testWrongKeyBodyFollowsTheWrongKeySentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrWrongKey"])
        let body = try XCTUnwrap(DatabaseKeyScreenModel(failure: .wrongKey).body)
        XCTAssertTrue(cli.contains("a recovery phrase can't help"), cli)
        XCTAssertTrue(body.contains("a recovery phrase can't help"), body)
        for name in ["Start fresh", "Report a Problem"] {
            XCTAssertTrue(cli.contains(name), "CLI: \(name)")
            XCTAssertTrue(body.contains(name), "body: \(name)")
        }
        XCTAssertFalse(cli.contains("recovery unlock"), "never points at the phrase")
    }

    /// The damaged body opens with the CLI's `damaged` sentence (spec §8.1,
    /// O15), and offers what the screen offers.
    func testDamagedBodyStartsWithTheDamagedSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrDatabaseDamaged"])
        let model = DatabaseKeyScreenModel(failure: .damaged)
        let body = try XCTUnwrap(model.body)
        XCTAssertEqual(cli, "The database file is damaged and can't be opened.")
        XCTAssertTrue(body.hasPrefix(cli.replacingOccurrences(of: "The database file", with: "This database file")), body)
        XCTAssertEqual(model.title, firstSentence(try XCTUnwrap(try sentences()["ErrKeyMissing"])))
        for name in ["Start fresh", "Report a Problem"] {
            XCTAssertTrue(body.contains(name), "body: \(name)")
        }
    }

    func testKeychainTitleIsTheKeychainFirstSentence() throws {
        let cli = try XCTUnwrap(try sentences()["ErrKeychain"])
        XCTAssertEqual(DatabaseKeyScreenModel(failure: .keychain(status: -25293)).title, firstSentence(cli))
    }
}
