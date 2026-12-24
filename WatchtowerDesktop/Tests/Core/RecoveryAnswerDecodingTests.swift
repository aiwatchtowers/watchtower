import Foundation
import XCTest
@testable import WatchtowerCore

/// Every `--json` line the recovery verbs print (`cmd/testdata/recovery_answers/`,
/// pinned by Go's tests) decodes into its Swift type.
final class RecoveryAnswerDecodingTests: XCTestCase {
    private static let goldensDir = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()   // Tests/Core
        .deletingLastPathComponent()   // Tests
        .deletingLastPathComponent()   // WatchtowerDesktop
        .deletingLastPathComponent()   // repo root
        .appendingPathComponent("cmd/testdata/recovery_answers")

    private static let successGoldens: Set<String> = [
        "create.json", "forget.json", "forget_absent.json", "unlock.json", "unlock_already.json"
    ]

    private func golden(_ name: String) throws -> Data {
        try Data(contentsOf: Self.goldensDir.appendingPathComponent(name))
    }

    func testSuccessGoldens() throws {
        let create = try JSONDecoder().decode(RecoveryCreateAnswer.self, from: golden("create.json"))
        XCTAssertTrue(create.ok)
        XCTAssertNotNil(RecoveryPhrase.normalize(create.phrase))
        XCTAssertEqual(create.createdAt, "2026-12-12T10:00:00Z")
        XCTAssertFalse(create.replaced)

        XCTAssertEqual(try JSONDecoder().decode(RecoveryForgetAnswer.self, from: golden("forget.json")).removed, true)
        XCTAssertEqual(try JSONDecoder().decode(RecoveryForgetAnswer.self, from: golden("forget_absent.json")).removed, false)
        XCTAssertEqual(
            try JSONDecoder().decode(RecoveryUnlockAnswer.self, from: golden("unlock.json")),
            RecoveryUnlockAnswer(ok: true, alreadyUnlocked: false)
        )
        XCTAssertEqual(
            try JSONDecoder().decode(RecoveryUnlockAnswer.self, from: golden("unlock_already.json")),
            RecoveryUnlockAnswer(ok: true, alreadyUnlocked: true)
        )
    }

    /// Every error golden names a code this build knows, and keeps its
    /// sentence.
    func testEveryErrorGoldenDecodesToAKnownCode() throws {
        let names = try FileManager.default.contentsOfDirectory(atPath: Self.goldensDir.path)
            .filter { $0.hasSuffix(".json") && !Self.successGoldens.contains($0) }
        XCTAssertGreaterThanOrEqual(names.count, 15)
        var seen: Set<RecoveryErrorCode> = []
        for name in names {
            let answer = try JSONDecoder().decode(RecoveryErrorAnswer.self, from: golden(name))
            XCTAssertFalse(answer.ok, name)
            XCTAssertNotEqual(answer.error, .unknown, name)
            XCTAssertFalse(answer.message.isEmpty, name)
            seen.insert(answer.error)
        }
        XCTAssertEqual(seen, Set(RecoveryErrorCode.allCases).subtracting([.unknown]), "a known code with no golden")
    }

    func testUnknownCodeDecodesToUnknown() throws {
        let line = #"{"ok":false,"error":"brand_new_code","message":"Something new."}"#
        let answer = try JSONDecoder().decode(RecoveryErrorAnswer.self, from: Data(line.utf8))
        XCTAssertEqual(answer.error, .unknown)
        XCTAssertEqual(answer.message, "Something new.")
    }

    // MARK: - The result line

    func testLastLineIsTheResult() throws {
        let stdout = Data(("note\n" + (String(bytes: try golden("unlock_already.json"), encoding: .utf8) ?? "")).utf8)
        let result = RecoveryAnswerLine.decode(RecoveryUnlockAnswer.self, stdout: stdout, exitCode: 0, stderr: "")
        XCTAssertEqual(try result.get(), RecoveryUnlockAnswer(ok: true, alreadyUnlocked: true))
    }

    func testErrorLineIsAnAnswer() throws {
        let result = RecoveryAnswerLine.decode(
            RecoveryUnlockAnswer.self, stdout: try golden("wrong_phrase.json"), exitCode: 1, stderr: "Error: …"
        )
        guard case .failure(.answer(let answer)) = result else { return XCTFail("\(result)") }
        XCTAssertEqual(answer.error, .wrongPhrase)
        XCTAssertEqual(answer.message, "That phrase doesn't open this recovery file. Check it and try again.")
    }

    /// No line, a garbled one, or a success line with a failing exit: never
    /// a success.
    func testNoResultLineIsALaunchFailure() {
        let cases: [(Data, Int32, String, String)] = [
            (Data(), 2, "unknown flag: --phrase-stdin\n", "Watchtower couldn't finish: unknown flag: --phrase-stdin"),
            (Data("garbage".utf8), 0, "", "Watchtower couldn't finish (exit code 0)."),
            (Data(#"{"ok":true,"already_unlocked":false}"#.utf8), 1, "", "Watchtower couldn't finish (exit code 1).")
        ]
        for (stdout, code, stderr, message) in cases {
            let result = RecoveryAnswerLine.decode(RecoveryUnlockAnswer.self, stdout: stdout, exitCode: code, stderr: stderr)
            XCTAssertEqual(result, .failure(.launch(message)))
        }
    }
}
