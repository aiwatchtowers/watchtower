import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

final class SessionCloseResultTests: XCTestCase {
    private static let reasonCodes = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerKitTests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerKit
        .deletingLastPathComponent() // repository root
        .appendingPathComponent("internal/sessioncleanup/testdata/reason_codes.json")

    func testDecodesClosed() {
        let result = SessionCloseResult.decode(["outcome": .string("closed"), "summary": .string("Removed 2 items")])
        XCTAssertEqual(result, SessionCloseResult(outcome: .closed, summary: "Removed 2 items", kept: []))
    }

    func testDecodesKeptWithItems() {
        let item: JSONValue = .object([
            "kind": .string("worktree"), "name": .string("feature-x"),
            "reason": .string("uncommitted_changes"), "detail": .string("3 files")
        ])
        let result = SessionCloseResult.decode([
            "outcome": .string("kept"), "summary": .string("Kept 1"), "kept": .array([item])
        ])
        XCTAssertEqual(result?.outcome, .kept)
        XCTAssertEqual(
            result?.kept,
            [SessionCloseResult.KeptItem(
                kind: "worktree", name: "feature-x", reason: "uncommitted_changes", detail: "3 files"
            )]
        )
    }

    func testUnknownOutcomeIsKept() {
        XCTAssertEqual(SessionCloseResult.decode(["outcome": .string("exploded")])?.outcome, .kept)
        XCTAssertEqual(SessionCloseResult.decode([:])?.outcome, .kept)
    }

    func testNoResultIsNil() {
        XCTAssertNil(SessionCloseResult.decode(nil))
    }

    func testReasonWords() {
        XCTAssertEqual(CleanupReasonText.words("uncommitted_changes"), "uncommitted changes")
        XCTAssertEqual(CleanupReasonText.words("unpushed_commits"), "not pushed")
        XCTAssertEqual(CleanupReasonText.words("process_running"), "a process is still running")
        XCTAssertEqual(CleanupReasonText.words("brand_new_code"), "could not be removed")
    }

    func testEveryReasonCodeHasWords() throws {
        struct Codes: Decodable { let reasonCodes: [String] }
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let codes = try decoder.decode(Codes.self, from: Data(contentsOf: Self.reasonCodes)).reasonCodes
        XCTAssertFalse(codes.isEmpty)
        for code in codes {
            XCTAssertNotEqual(CleanupReasonText.words(code), CleanupReasonText.fallback, "no words for \(code)")
        }
    }

    /// The hub close's own codes for the kept row (`closeReasonReopened`, `closeReasonDeleteFailed` in
    /// `session_close.go`) have words, and never say "Mac".
    func testHubCloseReasonsHaveWords() {
        XCTAssertEqual(CleanupReasonText.words("reopened"), "it was reopened on your tower")
        XCTAssertEqual(CleanupReasonText.words("delete_failed"), "your tower could not delete it")
        XCTAssertEqual(CleanupReasonText.words("no_such_code"), CleanupReasonText.fallback)
    }
}
