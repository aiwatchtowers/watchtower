import XCTest
@testable import WatchtowerCore

/// The phrase's text rules, the same table as Go's
/// `TestPhrase_FormatAndNormalize` (`internal/dbkey/phrase_test.go`), and the
/// grouped form the field shows.
final class RecoveryPhraseTests: XCTestCase {
    private static let canon = "O5QXIY3IORXXOZLSFVVWK6JB"

    func testAccepts() {
        for input in [
            "O5QX-IY3I-ORXX-OZLS-FVVW-K6JB",
            "o5qx-iy3i-orxx-ozls-fvvw-k6jb",
            "o5qx iy3i orxx ozls fvvw k6jb",
            " \tO5QXIY3IORXXOZLSFVVWK6JB\t ",
            "O5-QX-IY3I--ORXXOZLS-fvvwK6JB"
        ] {
            XCTAssertEqual(RecoveryPhrase.normalize(input), Self.canon, input)
        }
    }

    func testRejects() {
        let cases: [(String, String)] = [
            ("zero", "O5QX-IY3I-ORXX-OZLS-FVVW-K6J0"),
            ("one", "O5QX-IY3I-ORXX-OZLS-FVVW-K6J1"),
            ("eight", "O5QX-IY3I-ORXX-OZLS-FVVW-K6J8"),
            ("nine", "O5QX-IY3I-ORXX-OZLS-FVVW-K6J9"),
            ("23 chars", "O5QX-IY3I-ORXX-OZLS-FVVW-K6J"),
            ("25 chars", "O5QX-IY3I-ORXX-OZLS-FVVW-K6JBA"),
            ("empty", ""),
            ("newline", "O5QX-IY3I-ORXX-OZLS-FVVW-K6JB\n"),
            ("underscore", "O5QX_IY3I_ORXX_OZLS_FVVW_K6JB"),
            ("non-ascii", "O5QX-IY3I-ORXX-OZLS-FVVW-K6JÉ")
        ]
        for (name, input) in cases {
            XCTAssertNil(RecoveryPhrase.normalize(input), name)
        }
    }

    func testGroupedFormatsSixGroupsOfFour() {
        XCTAssertEqual(RecoveryPhrase.grouped(Self.canon), "O5QX-IY3I-ORXX-OZLS-FVVW-K6JB")
        XCTAssertEqual(RecoveryPhrase.grouped("o5qx iy3i-orxxozls\tfvvw k6jb"), "O5QX-IY3I-ORXX-OZLS-FVVW-K6JB")
    }

    /// As it is typed: a partial phrase is grouped too, a dash only after a
    /// full group, and a character that is not allowed stays visible.
    func testGroupedWhileTyping() {
        XCTAssertEqual(RecoveryPhrase.grouped(""), "")
        XCTAssertEqual(RecoveryPhrase.grouped("o5q"), "O5Q")
        XCTAssertEqual(RecoveryPhrase.grouped("o5qx"), "O5QX")
        XCTAssertEqual(RecoveryPhrase.grouped("O5QX-"), "O5QX")
        XCTAssertEqual(RecoveryPhrase.grouped("o5qxi"), "O5QX-I")
        XCTAssertEqual(RecoveryPhrase.grouped("O5QX-I0"), "O5QX-I0")
        XCTAssertEqual(RecoveryPhrase.grouped("O5QX-IY3I-é"), "O5QX-IY3I-é")
        XCTAssertNil(RecoveryPhrase.normalize(RecoveryPhrase.grouped("O5QX-I0")))
    }

    /// The grouped text of a phrase always normalizes back to it.
    func testGroupedRoundTrips() {
        for input in ["o5qx iy3i orxx ozls fvvw k6jb", " \tO5QXIY3IORXXOZLSFVVWK6JB\t "] {
            XCTAssertEqual(RecoveryPhrase.normalize(RecoveryPhrase.grouped(input)), Self.canon)
        }
    }

    /// The caret's place survives a regroup: the same number of characters,
    /// separators aside, before it.
    func testCaretPlaceAcrossARegroup() {
        let raw = "AUHV-H5XQP-4E3D"            // X typed after "H5": caret at 8
        XCTAssertEqual(RecoveryPhrase.significantCount(in: raw, before: 8), 7)
        let grouped = RecoveryPhrase.grouped(raw)
        XCTAssertEqual(grouped, "AUHV-H5XQ-P4E3-D")
        XCTAssertEqual(RecoveryPhrase.offset(in: grouped, afterSignificant: 7), 8)

        XCTAssertEqual(RecoveryPhrase.offset(in: grouped, afterSignificant: 0), 0)
        XCTAssertEqual(RecoveryPhrase.offset(in: grouped, afterSignificant: 4), 4, "before the dash")
        XCTAssertEqual(RecoveryPhrase.offset(in: grouped, afterSignificant: 99), grouped.utf16.count)
        XCTAssertEqual(RecoveryPhrase.significantCount(in: grouped, before: 0), 0)
        XCTAssertEqual(RecoveryPhrase.significantCount(in: grouped, before: 999), 13)
    }
}
